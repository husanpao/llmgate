package admit

import (
	"context"
	"sync"
	"sync/atomic"
	"time"
)

// Options 是 Limiter 的依赖与参数。零值即默认配置：
// 系统时钟、内存计数器、无预算 / 无限额 / 无套餐、queue_limit=32、queue_wait=30s、
// 出站限流开启且为排队模式（对齐 lg_config 默认值）。
type Options struct {
	Clock    Clock
	Counters CounterStore
	Limits   LimitProvider
	Budgets  BudgetProvider
	Spends   SpendStore
	Quota    QuotaProvider

	// QueueLimit / QueueWait 对应 queue_limit / queue_wait_ms（凭证并发排队）。
	QueueLimit int
	QueueWait  time.Duration

	// OutRate 是出站自适应限流配置。
	OutRate OutRateOptions

	// Sleep 仅用于测试注入；nil 时使用真实定时器。
	Sleep Sleeper

	// OnStoreError 接收限额 / 预算 / 套餐读取错误（fail-open：仍放行，但必须上报）。
	OnStoreError func(op string, err error)
}

// Limiter 是流控 / 准入管线。
type Limiter struct {
	clock    Clock
	counters CounterStore
	limits   LimitProvider
	budgets  BudgetProvider
	spends   SpendStore
	quota    QuotaProvider

	slots      slotTable
	conc       *ConcurrencyLimiter
	out        *OutRate
	queueWait  time.Duration
	sleep      Sleeper
	onStoreErr func(op string, err error)

	lastSweep atomic.Int64

	// rateMu 是限额检查的条带锁：保证 RPM / TPM 的「检查 + 计数」原子（不再允许并发超出）。
	rateMu [limitStripes]sync.Mutex
}

// Request 是一次准入请求。
type Request struct {
	KeyID           string       // 网关 Key id
	UserID          string       // 所属用户 id（空 = 不检查用户预算）
	Tags            []string     // 请求标签（命中 tag 预算）
	Route           string       // 对外路由名，用于 route / key_route 限额
	EstimatedTokens int          // 输入 token 估算（TPM 预扣）
	Target          Target       // 目标凭证 / 上游模型；CredentialID 为空时跳过并发与出站速率
	Idle            func() error // 排队期间的保活回调（可为 nil），返回非 nil 表示客户端断开
}

// Grant 是一次准入通过的凭据。必须调用 Release 归还槽位 / 名额（幂等）。
type Grant struct {
	limiter *Limiter

	minute int64
	est    int
	limits []Limit
	slotN  int
	slots  [4]LimitScope

	concCred string

	outCred     string
	outModel    string
	outReserved bool

	released atomic.Bool
}

// New 创建 Limiter。
func New(opts Options) *Limiter {
	if opts.Clock == nil {
		opts.Clock = SystemClock
	}
	if opts.Counters == nil {
		opts.Counters = NewMemoryCounters()
	}
	if opts.Spends == nil {
		opts.Spends = NewMemorySpends()
	}
	queueLimit := opts.QueueLimit
	if queueLimit <= 0 {
		queueLimit = 32
	}
	queueWait := opts.QueueWait
	if queueWait <= 0 {
		queueWait = 30 * time.Second
	}
	sleep := opts.Sleep
	if sleep == nil {
		sleep = realSleep
	}
	return &Limiter{
		clock:      opts.Clock,
		counters:   opts.Counters,
		limits:     opts.Limits,
		budgets:    opts.Budgets,
		spends:     opts.Spends,
		quota:      opts.Quota,
		conc:       NewConcurrencyLimiter(queueLimit, queueWait),
		out:        newOutRate(opts.Counters, opts.Clock, opts.OutRate),
		queueWait:  queueWait,
		sleep:      sleep,
		onStoreErr: opts.OnStoreError,
	}
}

// Admit 执行准入管线，顺序固定：预算（含套餐）→ 限额 → 并发 → 出站速率。
//
// 成功返回 Grant，调用方须在请求结束时调用 Release(实际 token 数)。
// 失败返回 Rejection（429/499 + Retry-After），且不占用任何槽位。
//
// 与 Erlang 一致的副作用：限额阶段已计数的 RPM 不会因后续阶段失败而回退；
// TPM 预扣会按实际用量 0 全额回补（lg_router:done/1 → lg_limiter:release(T, 0)）。
func (l *Limiter) Admit(ctx context.Context, req *Request) (*Grant, *Rejection) {
	g, rej := l.AdmitBudgetLimits(ctx, req)
	if rej != nil {
		return nil, rej
	}

	// 3) 凭证并发（FIFO 排队，满 / 超时拒绝）
	cred := req.Target.CredentialID
	if cred != "" && req.Target.MaxConcurrency > 0 {
		switch l.conc.Wait(ctx, cred, req.Target.MaxConcurrency, req.Idle) {
		case WaitGranted:
			g.concCred = cred
		case WaitFull:
			g.Release(0)
			return nil, concurrencyRejection(cred, true)
		case WaitClientClosed:
			g.Release(0)
			return nil, clientClosedRejection()
		default: // WaitTimeout
			g.Release(0)
			return nil, concurrencyRejection(cred, false)
		}
	}

	// 4) 出站速率（硬暂停 / Cap / 静态 max_rpm；queue 模式在窗口滚动后放行）
	reserved, retryMS, outcome := l.allowOutRate(ctx, req.Target, req.Idle, l.clock.NowMS())
	if outcome != outRateAllowed {
		g.Release(0)
		switch outcome {
		case outRateQueueTimeout:
			return nil, outRateRejection(cred, req.Target.UpstreamModel, retryMS, true)
		case outRateClientClosed:
			return nil, clientClosedRejection()
		default:
			return nil, outRateRejection(cred, req.Target.UpstreamModel, retryMS, false)
		}
	}
	g.outReserved = reserved
	return g, nil
}

// AdmitBudgetLimits 只执行前两阶段：预算（含套餐）与限额（RPM / TPM / max_parallel）。
//
// 多候选路由使用它做请求级准入，再对每个候选调用 AdmitCandidate
// （Erlang 的 lg_router:admit + 逐候选 lg_out_rate / lg_conc 顺序）。
func (l *Limiter) AdmitBudgetLimits(ctx context.Context, req *Request) (*Grant, *Rejection) {
	if ctx == nil {
		ctx = context.Background()
	}
	nowMS := l.clock.NowMS()
	l.maybeSweep(nowMS)

	// 1) 预算（key → user → tag）与套餐额度
	if rej := l.checkBudget(req.KeyID, req.UserID, req.Tags, nowMS); rej != nil {
		return nil, rej
	}
	if req.Target.CredentialID != "" {
		if rej := l.checkQuota(req.Target.CredentialID, nowMS); rej != nil {
			return nil, rej
		}
	}

	// 2) RPM / TPM 窗口 + max_parallel 槽位
	limits := l.limitsFor(req.KeyID, req.Route)
	ticket, rej := l.acquireLimits(limits, req.EstimatedTokens, nowMS)
	if rej != nil {
		return nil, rej
	}
	return &Grant{
		limiter:  l,
		minute:   ticket.minute,
		est:      ticket.est,
		limits:   ticket.limits,
		slots:    ticket.slots,
		slotN:    ticket.slotN,
		outCred:  req.Target.CredentialID,
		outModel: req.Target.UpstreamModel,
	}, nil
}

// Release 归还并发槽位 / 凭证名额，并按实际 token 补差 TPM（lg_limiter:release/2）。
// 幂等：重复调用只有第一次生效。
func (g *Grant) Release(actualTokens int) {
	if g == nil || !g.released.CompareAndSwap(false, true) {
		return
	}
	l := g.limiter
	if delta := actualTokens - g.est; delta != 0 {
		for i := range g.limits {
			if g.limits[i].TPM > 0 {
				l.counters.Add(BucketKey{Scope: g.limits[i].Scope, Kind: BucketTPM, Minute: g.minute}, int64(delta))
			}
		}
	}
	l.slots.free(g.slots[:g.slotN])
	if g.concCred != "" {
		l.conc.Release(g.concCred)
	}
}

// RecordOutbound 在真正发起上游请求时调用（lg_out_rate:record/1）。
// 若准入时已被出站限流预占计数，则不重复计数。
func (g *Grant) RecordOutbound() {
	if g == nil || g.outCred == "" || g.released.Load() {
		return
	}
	if g.outReserved {
		return
	}
	g.limiter.out.record(Target{CredentialID: g.outCred, UpstreamModel: g.outModel}, g.limiter.clock.NowMS())
}

// EstimatedTokens 返回准入时的 token 估算。
func (g *Grant) EstimatedTokens() int { return g.est }

// Released 返回是否已归还。
func (g *Grant) Released() bool { return g == nil || g.released.Load() }

// ---------------------------------------------------------------------------
// 出站速率阶段
// ---------------------------------------------------------------------------

type outRateOutcome uint8

const (
	outRateAllowed outRateOutcome = iota + 1
	outRateThrottled
	outRateQueueTimeout
	outRateClientClosed
)

// allowOutRate 对应 lg_out_rate:allow/2 与 wait/4：
// NoWait 时立即 429；queue 模式最多等待 min(RetryAfter, queue_wait_ms)，每 500ms 轮询一次。
func (l *Limiter) allowOutRate(ctx context.Context, t Target, idle func() error, nowMS int64) (bool, int64, outRateOutcome) {
	if t.CredentialID == "" {
		return false, 0, outRateAllowed
	}
	reserved, retryMS, ok := l.out.allow(t, nowMS)
	if ok {
		return reserved, 0, outRateAllowed
	}
	if l.out.opts.NoWait {
		return false, retryMS, outRateThrottled
	}

	deadline := nowMS + l.queueWait.Milliseconds()
	if retryMS < deadline-nowMS {
		deadline = nowMS + retryMS
	}
	for {
		remain := deadline - l.clock.NowMS()
		if remain <= 0 {
			return false, retryMS, outRateQueueTimeout
		}
		step := remain
		if step > 500 {
			step = 500
		}
		if err := l.sleep(ctx, time.Duration(step)*time.Millisecond); err != nil {
			return false, retryMS, outRateClientClosed
		}
		if idle != nil {
			if err := idle(); err != nil {
				return false, retryMS, outRateClientClosed
			}
		}
		if reserved, _, ok := l.out.allow(t, l.clock.NowMS()); ok {
			return reserved, 0, outRateAllowed
		}
	}
}

// CandidateGrant 是单个候选（凭证 × 上游模型）的并发名额。
// Release 只归还并发名额；出站速率的窗口计数不回退（与 Erlang 的预占语义一致）。
type CandidateGrant struct {
	limiter  *Limiter
	cred     string
	concHeld bool
	released atomic.Bool
}

// Release 归还候选的并发名额，幂等。
func (c *CandidateGrant) Release() {
	if c == nil || !c.released.CompareAndSwap(false, true) {
		return
	}
	if c.concHeld {
		c.limiter.conc.Release(c.cred)
	}
}

// AdmitCandidate 是逐候选准入（Erlang 顺序：出站速率 → 凭证并发）。
//
// 无上限时按 lg_out_rate:record/1 计入一次出站请求；有上限时由 allow 预占。
// 并发失败时出站计数不回退（Erlang 在同一位置先预占、后判并发）。
func (l *Limiter) AdmitCandidate(ctx context.Context, t Target, idle func() error) (*CandidateGrant, *Rejection) {
	if ctx == nil {
		ctx = context.Background()
	}
	if t.CredentialID == "" {
		return &CandidateGrant{limiter: l}, nil
	}
	nowMS := l.clock.NowMS()
	l.maybeSweep(nowMS)

	reserved, retryMS, outcome := l.allowOutRate(ctx, t, idle, nowMS)
	if outcome != outRateAllowed {
		switch outcome {
		case outRateQueueTimeout:
			return nil, outRateRejection(t.CredentialID, t.UpstreamModel, retryMS, true)
		case outRateClientClosed:
			return nil, clientClosedRejection()
		default:
			return nil, outRateRejection(t.CredentialID, t.UpstreamModel, retryMS, false)
		}
	}
	if !reserved {
		l.out.record(t, l.clock.NowMS())
	}

	cg := &CandidateGrant{limiter: l, cred: t.CredentialID}
	if t.MaxConcurrency > 0 {
		switch l.conc.Wait(ctx, t.CredentialID, t.MaxConcurrency, idle) {
		case WaitGranted:
			cg.concHeld = true
		case WaitFull:
			return nil, concurrencyRejection(t.CredentialID, true)
		case WaitClientClosed:
			return nil, clientClosedRejection()
		default:
			return nil, concurrencyRejection(t.CredentialID, false)
		}
	}
	return cg, nil
}

// ---------------------------------------------------------------------------
// 其余对外方法（集成与观测）
// ---------------------------------------------------------------------------

func (l *Limiter) limitsFor(keyID, route string) []Limit {
	if l.limits == nil {
		return nil
	}
	limits, err := l.limits.Limits(keyID, route)
	if err != nil {
		l.storeError("limits", err)
		return nil
	}
	return limits
}

func (l *Limiter) storeError(op string, err error) {
	if l.onStoreErr != nil {
		l.onStoreErr(op, err)
	}
}

func (l *Limiter) checkQuota(credentialID string, nowMS int64) *Rejection {
	if l.quota == nil {
		return nil
	}
	q, err := l.quota.Quota(credentialID)
	if err != nil {
		// fail-open：与 Erlang not_found（无约束）一致，错误由 OnStoreError 上报
		l.storeError("quota", err)
		return nil
	}
	if q.Kind != QuotaExhausted {
		return nil
	}
	retry := int64(60000) // 无重置时刻时按 lg_router_plan:exhausted_until/3 回退 now+60000
	if q.ResetsAtMS > 0 {
		// 重置时刻已过：保留负值，由 RetryAfterSeconds 收敛为 1s（与 Erlang 的 max(1, …) 一致）
		retry = q.ResetsAtMS - nowMS
	}
	return planRejection(credentialID, retry)
}

// maybeSweep 每 60s 至多清扫一次（lg_limiter / lg_out_rate 的 60s sweep），
// 避免调用方必须自带定时器。
func (l *Limiter) maybeSweep(nowMS int64) {
	last := l.lastSweep.Load()
	if last != 0 && nowMS-last < minuteMS {
		return
	}
	if l.lastSweep.CompareAndSwap(last, nowMS) {
		l.Sweep(nowMS)
	}
}

// Sweep 清理过期分钟桶与花费计数，调用方应按 60s 周期驱动
// （对应 lg_limiter / lg_out_rate 的 sweep 与 lg_budget 的每小时清扫）。
func (l *Limiter) Sweep(nowMS int64) {
	l.counters.SweepBefore(minuteOf(nowMS) - 2)
	if l.spends != nil {
		l.spends.SweepBefore(nowMS - 40*dayMS)
	}
}

// Inflight 返回凭证在途请求数（litegate_credential_inflight）。
func (l *Limiter) Inflight(credentialID string) int { return l.conc.Inflight(credentialID) }

// Queued 返回凭证排队数（litegate_credential_queued）。
func (l *Limiter) Queued(credentialID string) int { return l.conc.Queued(credentialID) }

// Parallel 返回限额作用域已占用的 max_parallel 槽位（测试 / 指标用）。
func (l *Limiter) Parallel(scope LimitScope) int { return l.slots.parallel(scope) }

// OutboundRate 返回目标的当前出站 QPM（lg_out_rate:rate/1）。
func (l *Limiter) OutboundRate(t Target) int { return l.out.Rate(t) }

// OutRateState 返回目标的学习状态（lg_out_rate:state/1）。
func (l *Limiter) OutRateState(t Target) OutRateState { return l.out.State(t) }

// OnRateLimit 是上游 429 回调（lg_out_rate:on_rate_limit/2）。
func (l *Limiter) OnRateLimit(t Target, retryAfterMS int64) { l.out.OnRateLimit(t, retryAfterMS) }

// OnSuccess 是上游成功回调（lg_out_rate:on_success/1）。
func (l *Limiter) OnSuccess(t Target) { l.out.OnSuccess(t) }

// ResetOutRate 清空目标的窗口与学习状态（lg_out_rate:reset/1）。
func (l *Limiter) ResetOutRate(t Target) { l.out.Reset(t) }

// ResetCredentialOutRate 清空凭证全部模型的窗口与学习状态（lg_out_rate:reset_credential/1）。
func (l *Limiter) ResetCredentialOutRate(credentialID string) { l.out.ResetCredential(credentialID) }

// OutboundSnapshot 返回全部目标的当前 QPM 快照（lg_out_rate:snapshot/0）。
func (l *Limiter) OutboundSnapshot() []TargetRate { return l.out.Snapshot() }

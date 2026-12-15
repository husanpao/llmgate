package admit

import (
	"math"
	"sort"
	"sync"
)

// OutRateOptions 是出站自适应限流的配置，字段零值即 Erlang 默认值。
type OutRateOptions struct {
	// Disabled 关闭出站限流（对应 out_rate_enabled = false）。注意 record 仍会计数。
	Disabled bool
	// Factor 是首次 429 建立 Cap 时的系数（out_rate_factor，默认 0.7）。
	Factor float64
	// MinRPM 是 Cap 下限（out_rate_min_rpm，默认 6）。
	MinRPM int
	// RecoveryMS 是无 429 后回升 / 解除的间隔（out_rate_recovery_ms，默认 120000）。
	RecoveryMS int64
	// NoWait 对应 out_rate_wait = fail：窗口滚动前直接 429。
	// 零值 false = queue，与 Erlang 默认一致。
	NoWait bool
}

func (o OutRateOptions) normalized() OutRateOptions {
	if o.Factor <= 0 {
		o.Factor = 0.7
	}
	if o.MinRPM <= 0 {
		o.MinRPM = 6
	}
	if o.RecoveryMS <= 0 {
		o.RecoveryMS = 120000
	}
	return o
}

// targetKey 是出站限流的最小作用域：{凭证, 上游模型}。
type targetKey struct {
	credential string
	model      string
}

// outState 对应 ETS lg_out_rate_state 的 9 元组；0 表示 Erlang 的 undefined。
type outState struct {
	cap         int
	pausedUntil int64
	streak      int
	last429At   int64
	observed    int
	lastCutAt   int64
	raisedAt    int64
}

// OutRateState 是学习状态的外部视图（控制台 / 测试用）。
type OutRateState struct {
	Cap         int
	PausedUntil int64
	Streak      int
	Last429At   int64
	Observed    int
	LastCutAt   int64
	RaisedAt    int64
}

// TargetRate 是快照条目。
type TargetRate struct {
	Credential    string
	UpstreamModel string
	QPM           int
}

// OutRate 是出站速率窗口 + AIMD 反馈节流，对应 lg_out_rate。
//
// 窗口计数落在 CounterStore（BucketOut），学习状态在进程内 map（Erlang 用 ETS）。
type OutRate struct {
	mu       sync.RWMutex
	states   map[targetKey]outState
	counters CounterStore
	clock    Clock
	opts     OutRateOptions

	// locks 按目标条带化，保证「放行即预占」的检查与计数原子（不超上限放行）。
	locks [counterShards]sync.Mutex
}

func newOutRate(c CounterStore, clock Clock, opts OutRateOptions) *OutRate {
	return &OutRate{
		states:   make(map[targetKey]outState),
		counters: c,
		clock:    clock,
		opts:     opts.normalized(),
	}
}

// Target 是一次准入对应的上游目标。
//
// MaxRPM / MaxConcurrency 来自凭证 options（0 = 未配置）。
// CredentialID 为空表示本次准入不做并发与出站速率检查（仅预算 / 限额）。
type Target struct {
	CredentialID   string
	UpstreamModel  string
	MaxRPM         int
	MaxConcurrency int
}

func (t Target) key() targetKey {
	return targetKey{credential: t.CredentialID, model: t.UpstreamModel}
}

func (t Target) scope() LimitScope {
	return LimitScope{Kind: ScopeTarget, KeyID: t.CredentialID, Route: t.UpstreamModel}
}

// allow 对应 lg_out_rate:allow/2 的检查分支：
// 判定顺序为 硬暂停 → 学习 Cap / 静态 max_rpm → 放行即预占。
// 返回：是否已预占计数、Retry-After 毫秒、是否放行。
func (o *OutRate) allow(t Target, nowMS int64) (reserved bool, retryMS int64, ok bool) {
	if o.opts.Disabled {
		return false, 0, true
	}
	o.mu.RLock()
	st, hasState := o.states[t.key()]
	o.mu.RUnlock()
	if hasState && st.pausedUntil > nowMS {
		return false, st.pausedUntil - nowMS, false
	}

	limit := effectiveLimit(st.cap, t.MaxRPM)
	if limit <= 0 {
		return false, 0, true
	}

	// 同一目标的检查与预占串行化：lg_out_rate 注释承诺「不会超过上限放行」，
	// ETS 版本存在竞态窗口，这里用条带锁严格保证。
	lock := &o.locks[bucketShard(BucketKey{Scope: t.scope(), Kind: BucketOut})]
	lock.Lock()
	defer lock.Unlock()

	bucket := BucketKey{Scope: t.scope(), Kind: BucketOut, Minute: minuteOf(nowMS)}
	o.counters.Add(bucket, 1)
	if roundedWindowValue(o.counters, t.scope(), BucketOut, nowMS) > limit {
		o.counters.Add(bucket, -1)
		return false, retryToNextMinute(nowMS), false
	}
	return true, 0, true
}

// effectiveLimit = min(学习 Cap, 凭证静态 max_rpm)，两者都没有时为 0（不限）。
func effectiveLimit(cap, maxRPM int) int {
	switch {
	case cap > 0 && maxRPM > 0:
		return minInt(cap, maxRPM)
	case cap > 0:
		return cap
	default:
		return maxRPM
	}
}

// Record 是热路径计数：对目标发起一次上游请求时 +1（lg_out_rate:record/1）。
// 与 allow 预占配对使用见 Grant.RecordOutbound；独立调用时总是计数（含 Disabled）。
func (o *OutRate) record(t Target, nowMS int64) {
	o.counters.Add(BucketKey{Scope: t.scope(), Kind: BucketOut, Minute: minuteOf(nowMS)}, 1)
}

// Rate 返回最近一分钟滑动窗口的出站 QPM（四舍五入，同 lg_out_rate:rate/1）。
func (o *OutRate) Rate(t Target) int {
	return roundedWindowValue(o.counters, t.scope(), BucketOut, o.clock.NowMS())
}

// Snapshot 返回全部目标的当前 QPM，按 {凭证, 模型} 排序。
func (o *OutRate) Snapshot() []TargetRate {
	o.mu.RLock()
	keys := make([]targetKey, 0, len(o.states))
	for k := range o.states {
		keys = append(keys, k)
	}
	o.mu.RUnlock()
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].credential != keys[j].credential {
			return keys[i].credential < keys[j].credential
		}
		return keys[i].model < keys[j].model
	})
	out := make([]TargetRate, 0, len(keys))
	for _, k := range keys {
		out = append(out, TargetRate{
			Credential:    k.credential,
			UpstreamModel: k.model,
			QPM: roundedWindowValue(o.counters,
				LimitScope{Kind: ScopeTarget, KeyID: k.credential, Route: k.model}, BucketOut, o.clock.NowMS()),
		})
	}
	return out
}

// State 返回目标的学习状态。
func (o *OutRate) State(t Target) OutRateState {
	o.mu.RLock()
	st := o.states[t.key()]
	o.mu.RUnlock()
	return OutRateState{
		Cap:         st.cap,
		PausedUntil: st.pausedUntil,
		Streak:      st.streak,
		Last429At:   st.last429At,
		Observed:    st.observed,
		LastCutAt:   st.lastCutAt,
		RaisedAt:    st.raisedAt,
	}
}

// OnRateLimit 是上游 429 回调：AIMD 下调（lg_out_rate:on_rate_limit/2）。
func (o *OutRate) OnRateLimit(t Target, retryAfterMS int64) {
	nowMS := o.clock.NowMS()
	observed := roundedWindowValue(o.counters, t.scope(), BucketOut, nowMS)
	if observed < 1 {
		observed = 1
	}
	o.mu.Lock()
	st := o.states[t.key()]
	st.observed = observed
	st = o.step429(st, retryAfterMS, nowMS)
	o.states[t.key()] = st
	o.mu.Unlock()
}

// OnSuccess 是上游成功回调：仅在 Cap 已建立时加性回升（lg_out_rate:on_success/1）。
func (o *OutRate) OnSuccess(t Target) {
	nowMS := o.clock.NowMS()
	o.mu.Lock()
	st, ok := o.states[t.key()]
	if ok && st.cap > 0 {
		if next := o.stepOK(st, nowMS); next != st {
			o.states[t.key()] = next
		}
	}
	o.mu.Unlock()
}

// Reset 清空目标窗口与学习状态（lg_out_rate:reset/1）。
func (o *OutRate) Reset(t Target) {
	o.mu.Lock()
	delete(o.states, t.key())
	o.mu.Unlock()
	o.counters.DeleteScope(t.scope())
}

// ResetCredential 清空某凭证全部模型的窗口与学习状态（lg_out_rate:reset_credential/1）。
func (o *OutRate) ResetCredential(credentialID string) {
	o.mu.Lock()
	for k := range o.states {
		if k.credential == credentialID {
			delete(o.states, k)
		}
	}
	o.mu.Unlock()
	o.counters.DeleteCredential(credentialID)
}

func (o *OutRate) step429(st outState, retryAfterMS, nowMS int64) outState {
	if st.lastCutAt != 0 && st.cap != 0 && nowMS-st.lastCutAt < o.cutGapMS() {
		// 同一波并发请求的 429：只更新 429 时间与暂停，不再减半
		st.last429At = nowMS
		return o.pause(st, retryAfterMS, nowMS)
	}
	return o.cut(st, retryAfterMS, nowMS)
}

func (o *OutRate) cut(st outState, retryAfterMS, nowMS int64) outState {
	if st.cap == 0 {
		st.cap = maxInt(o.opts.MinRPM, int(math.Round(float64(st.observed)*o.opts.Factor)))
	} else {
		st.cap = maxInt(o.opts.MinRPM, st.cap>>1)
	}
	st.streak++
	st.last429At = nowMS
	st.lastCutAt = nowMS
	st.raisedAt = 0
	return o.pause(st, retryAfterMS, nowMS)
}

func (o *OutRate) pause(st outState, retryAfterMS, nowMS int64) outState {
	if retryAfterMS > 0 {
		st.pausedUntil = nowMS + retryAfterMS
	}
	return st
}

// cutGapMS 是同一波 429 的去重窗口：min(1s, RecoveryMS/10)。
func (o *OutRate) cutGapMS() int64 {
	gap := o.opts.RecoveryMS / 10
	if gap > 1000 {
		gap = 1000
	}
	return gap
}

func (o *OutRate) stepOK(st outState, nowMS int64) outState {
	since := st.last429At
	if st.raisedAt > since {
		since = st.raisedAt
	}
	if since == 0 {
		since = nowMS
	}
	if nowMS-since < o.opts.RecoveryMS {
		return st
	}
	cap1 := st.cap + maxInt(1, int(math.Round(float64(st.cap)*0.1)))
	quiet := o.opts.RecoveryMS * 4
	if st.last429At != 0 {
		quiet = nowMS - st.last429At
	}
	if float64(cap1) >= float64(st.observed)*1.5 || (quiet >= o.opts.RecoveryMS*4 && cap1 >= st.observed) {
		return outState{}
	}
	st.cap = cap1
	st.streak = 0
	st.raisedAt = nowMS
	return st
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

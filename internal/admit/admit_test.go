package admit

import (
	"context"
	"math"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestRPMWindow(t *testing.T) {
	clk := newFakeClock(testBase)
	limits := NewMemoryLimits()
	keyScope := LimitScope{Kind: ScopeKey, KeyID: "k"}
	limits.Set(Limit{Scope: keyScope, RPM: 3})
	l := New(Options{Clock: clk, Limits: limits})
	req := &Request{KeyID: "k", Route: "r"}

	for i := 0; i < 3; i++ {
		mustGrant(t, l, context.Background(), req).Release(0)
	}
	rej := wantRejection(t, second(l.Admit(context.Background(), req)), ReasonRPM)
	if rej.RetryAfterMS != 30000 {
		t.Fatalf("Retry-After = %dms，期望 30000ms（对齐 60000 - now rem 60000）", rej.RetryAfterMS)
	}
	if got := rej.RetryAfterSeconds(); got != 30 {
		t.Fatalf("Retry-After 秒 = %d，期望 30", got)
	}

	// 其他作用域不受影响
	other := NewMemoryLimits()
	other.Set(Limit{Scope: LimitScope{Kind: ScopeKey, KeyID: "other"}, RPM: 3})
	l2 := New(Options{Clock: clk, Limits: other})
	mustGrant(t, l2, context.Background(), &Request{KeyID: "other", Route: "r"}).Release(0)

	// 进入下一分钟后按滑动窗口近似：3 × (1 - 0) = 3，仍然拒绝
	clk.Advance(30000)
	if _, rej := l.Admit(context.Background(), req); rej == nil || rej.Reason != ReasonRPM {
		t.Fatalf("分钟刚滚动时应仍被限流，实际 %v", rej)
	}

	// 再过 30s：3 × 0.5 = 1.5，放行一个；随后 2.5 + 1 > 3 拒绝
	clk.Advance(30000)
	mustGrant(t, l, context.Background(), req).Release(0)
	got := windowValue(l.counters, keyScope, BucketRPM, clk.NowMS())
	if math.Abs(got-2.5) > 1e-9 {
		t.Fatalf("滑动窗口 = %v，期望 2.5（上一分钟 3 × 0.5 + 本分钟 1）", got)
	}
	if _, rej := l.Admit(context.Background(), req); rej == nil || rej.Reason != ReasonRPM {
		t.Fatalf("2.5 + 1 > 3 应被拒绝，实际 %v", rej)
	}
}

// second 只取 Admit 的拒绝值，便于表驱动断言。
func second(_ *Grant, rej *Rejection) *Rejection { return rej }

func TestTPMPrefetchAndOversize(t *testing.T) {
	clk := newFakeClock(testBase)
	scope := LimitScope{Kind: ScopeRoute, Route: "r"}
	limits := NewMemoryLimits()
	limits.Set(Limit{Scope: scope, TPM: 1000})
	l := New(Options{Clock: clk, Limits: limits})
	req := &Request{Route: "r", EstimatedTokens: 600}

	g1 := mustGrant(t, l, context.Background(), req)
	rej := wantRejection(t, second(l.Admit(context.Background(), req)), ReasonTPM)
	if rej.RetryAfterMS != 30000 {
		t.Fatalf("Retry-After = %d，期望 30000", rej.RetryAfterMS)
	}

	// 实际只用 100：按“实际 − 估算”回补，腾出额度
	g1.Release(100)
	if v := windowValue(l.counters, scope, BucketTPM, clk.NowMS()); v >= 200 {
		t.Fatalf("回补后窗口 = %v，期望 < 200", v)
	}
	req.EstimatedTokens = 600
	mustGrant(t, l, context.Background(), req).Release(600)

	// 窗口为空时单个超大请求放行；随后即便 1 token 也被拒绝
	bigScope := LimitScope{Kind: ScopeRoute, Route: "big"}
	big := NewMemoryLimits()
	big.Set(Limit{Scope: bigScope, TPM: 10})
	l2 := New(Options{Clock: clk, Limits: big})
	mustGrant(t, l2, context.Background(), &Request{Route: "big", EstimatedTokens: 5000}).Release(5000)
	if _, rej := l2.Admit(context.Background(), &Request{Route: "big", EstimatedTokens: 1}); rej == nil || rej.Reason != ReasonTPM {
		t.Fatalf("窗口非空后应拒绝，实际 %v", rej)
	}
}

func TestTPMReconcileToOriginalMinute(t *testing.T) {
	clk := newFakeClock(testBase)
	scope := LimitScope{Kind: ScopeKey, KeyID: "k"}
	limits := NewMemoryLimits()
	limits.Set(Limit{Scope: scope, TPM: 100000})
	l := New(Options{Clock: clk, Limits: limits})

	m := minuteOf(testBase)
	g := mustGrant(t, l, context.Background(), &Request{KeyID: "k", EstimatedTokens: 500})
	if v := bucketCount(l, scope, BucketTPM, m); v != 500 {
		t.Fatalf("预扣桶 = %d，期望 500", v)
	}

	// 跨过窗口后按实际用量回补到“发起时的分钟桶”
	clk.Advance(61000)
	g.Release(900)
	if v := bucketCount(l, scope, BucketTPM, m); v != 900 {
		t.Fatalf("回补后发起分钟桶 = %d，期望 900（500 + 400）", v)
	}
	// 回补仍会影响上一分钟权重：900 × (1 - 31/60) = 435
	got := windowValue(l.counters, scope, BucketTPM, clk.NowMS())
	if math.Abs(got-435) > 1e-9 {
		t.Fatalf("窗口 = %v，期望 435", got)
	}
}

func TestParallelSlots(t *testing.T) {
	clk := newFakeClock(testBase)
	scope := LimitScope{Kind: ScopeKeyRoute, KeyID: "k", Route: "r"}
	limits := NewMemoryLimits()
	limits.Set(Limit{Scope: scope, MaxParallel: 2})
	l := New(Options{Clock: clk, Limits: limits})
	req := &Request{KeyID: "k", Route: "r"}

	g1 := mustGrant(t, l, context.Background(), req)
	g2 := mustGrant(t, l, context.Background(), req)
	if n := l.Parallel(scope); n != 2 {
		t.Fatalf("占用槽位 = %d，期望 2", n)
	}
	rej := wantRejection(t, second(l.Admit(context.Background(), req)), ReasonParallel)
	if rej.RetryAfterMS != 1000 {
		t.Fatalf("parallel Retry-After = %d，期望 1000", rej.RetryAfterMS)
	}
	if n := l.Parallel(scope); n != 2 {
		t.Fatalf("拒绝后槽位 = %d，期望仍为 2", n)
	}

	// 幂等：重复 Release 不多减
	g1.Release(0)
	g1.Release(0)
	g1.Release(0)
	if n := l.Parallel(scope); n != 1 {
		t.Fatalf("重复 Release 后槽位 = %d，期望 1", n)
	}
	g2.Release(0)
	if n := l.Parallel(scope); n != 0 {
		t.Fatalf("全部释放后槽位 = %d，期望 0", n)
	}
}

func TestAllOrNothing(t *testing.T) {
	clk := newFakeClock(testBase)
	a := LimitScope{Kind: ScopeKey, KeyID: "a"}
	b := LimitScope{Kind: ScopeRoute, Route: "b"}
	limits := NewMemoryLimits()
	limits.Set(Limit{Scope: a, MaxParallel: 5, RPM: 100})
	limits.Set(Limit{Scope: b, MaxParallel: 1})
	l := New(Options{Clock: clk, Limits: limits})

	req := &Request{KeyID: "a", Route: "b"}
	mustGrant(t, l, context.Background(), req)
	rpmBefore := windowValue(l.counters, a, BucketRPM, clk.NowMS())

	rej := wantRejection(t, second(l.Admit(context.Background(), req)), ReasonParallel)
	if rej.Scope != b.String() {
		t.Fatalf("命中作用域 = %s，期望 %s", rej.Scope, b)
	}
	// B 满：A 已占的槽位回滚，A 的 RPM 不计数
	if n := l.Parallel(a); n != 1 {
		t.Fatalf("A 槽位 = %d，期望 1（回滚失败）", n)
	}
	if v := windowValue(l.counters, a, BucketRPM, clk.NowMS()); v != rpmBefore {
		t.Fatalf("A 的 RPM 从 %v 变为 %v，期望不变", rpmBefore, v)
	}
}

func TestPipelineOrder(t *testing.T) {
	clk := newFakeClock(testBase)
	budgets := NewMemoryBudgets()
	limits := NewMemoryLimits()
	keyScope := LimitScope{Kind: ScopeKey, KeyID: "k"}
	limits.Set(Limit{Scope: keyScope, RPM: 1})
	budgets.Set(BudgetScope{Kind: BudgetKey, ID: "k"}, BudgetRule{Period: PeriodDay, MaxUSD: 0})

	l := New(Options{Clock: clk, Limits: limits, Budgets: budgets})
	req := &Request{KeyID: "k", Route: "r"}

	// 1) 预算最先判定：即使 RPM 也已用尽，预算优先，且不消耗 RPM
	wantRejection(t, second(l.Admit(context.Background(), req)), ReasonBudget)
	if n := bucketCount(l, keyScope, BucketRPM, minuteOf(testBase)); n != 0 {
		t.Fatalf("预算拒绝后 RPM 计数 = %d，期望 0", n)
	}

	// 2) 去掉预算后 RPM 生效
	budgets.Delete(BudgetScope{Kind: BudgetKey, ID: "k"})
	mustGrant(t, l, context.Background(), req).Release(0)
	wantRejection(t, second(l.Admit(context.Background(), req)), ReasonRPM)

	// 3) 限额通过后，凭证并发超时优先于出站速率（独立实例，避免 RPM 干扰）
	clk.Set(testBase + 10*60000) // 换一个干净窗口
	target := Target{CredentialID: "c1", UpstreamModel: "m1", MaxConcurrency: 1, MaxRPM: 1}
	concLimiter := New(Options{Clock: clk, QueueWait: 50 * time.Millisecond, OutRate: OutRateOptions{NoWait: true}})
	req2 := &Request{KeyID: "k", Route: "r", Target: target}
	held := mustGrant(t, concLimiter, context.Background(), req2)
	rej := wantRejection(t, second(concLimiter.Admit(context.Background(), req2)), ReasonConcurrency)
	if rej.RetryAfterMS != 1000 {
		t.Fatalf("并发 Retry-After = %d，期望 1000", rej.RetryAfterMS)
	}
	if n := concLimiter.Inflight("c1"); n != 1 {
		t.Fatalf("在途 = %d，期望 1（失败的排队不应占用）", n)
	}

	// 4) 并发通过后，出站速率拒绝（换一个凭证，避免复用上面的预占）
	held.Release(0)
	target2 := Target{CredentialID: "c2", UpstreamModel: "m2", MaxRPM: 1}
	req3 := &Request{KeyID: "k", Route: "r", Target: target2}
	first := mustGrant(t, concLimiter, context.Background(), req3) // MaxRPM=1 的一次预占
	rej = wantRejection(t, second(concLimiter.Admit(context.Background(), req3)), ReasonOutRate)
	if rej.RetryAfterMS != 30000 {
		t.Fatalf("出站 Retry-After = %d，期望 30000", rej.RetryAfterMS)
	}
	first.Release(0)
}

// 后一阶段拒绝时：RPM 不回退（与 Erlang 一致），TPM 按实际 0 全额回补，槽位归还。
func TestRejectionRollback(t *testing.T) {
	clk := newFakeClock(testBase)
	scope := LimitScope{Kind: ScopeKey, KeyID: "k"}
	limits := NewMemoryLimits()
	limits.Set(Limit{Scope: scope, RPM: 10, TPM: 1000, MaxParallel: 5})
	l := New(Options{Clock: clk, Limits: limits, QueueWait: 50 * time.Millisecond})

	target := Target{CredentialID: "c1", UpstreamModel: "m1", MaxConcurrency: 1}
	req := &Request{KeyID: "k", Route: "r", EstimatedTokens: 100, Target: target}
	held := mustGrant(t, l, context.Background(), req)

	rej := wantRejection(t, second(l.Admit(context.Background(), req)), ReasonConcurrency)
	if rej == nil {
		t.Fatal("期望并发超时")
	}
	m := minuteOf(testBase)
	if n := bucketCount(l, scope, BucketRPM, m); n != 2 {
		t.Fatalf("RPM 桶 = %d，期望 2（第一次 1 + 被拒请求仍计数 1）", n)
	}
	if n := bucketCount(l, scope, BucketTPM, m); n != 100 {
		t.Fatalf("TPM 桶 = %d，期望 100（被拒请求预扣已全额回补）", n)
	}
	if n := l.Parallel(scope); n != 1 {
		t.Fatalf("槽位 = %d，期望 1", n)
	}
	held.Release(100)
	if n := l.Parallel(scope); n != 0 {
		t.Fatalf("释放后槽位 = %d，期望 0", n)
	}
	if n := bucketCount(l, scope, BucketTPM, m); n != 100 {
		t.Fatalf("实际 = 估算时桶不变，实际 %d", n)
	}
}

// 逐候选准入：出站速率先于并发（Erlang lg_router_attempt 顺序），Release 幂等。
func TestAdmitCandidateOrderAndRelease(t *testing.T) {
	clk := newFakeClock(testBase)
	l := New(Options{Clock: clk, OutRate: OutRateOptions{NoWait: true}, QueueWait: 50 * time.Millisecond})
	tgt := Target{CredentialID: "c", UpstreamModel: "m", MaxRPM: 1, MaxConcurrency: 1}

	cg, rej := l.AdmitCandidate(context.Background(), tgt, nil)
	if rej != nil {
		t.Fatalf("首次候选准入失败: %v", rej)
	}
	_, rej = l.AdmitCandidate(context.Background(), tgt, nil)
	if rej == nil || rej.Reason != ReasonOutRate {
		t.Fatalf("期望先命中出站速率，实际 %v", rej)
	}
	if n := l.Inflight("c"); n != 1 {
		t.Fatalf("在途 = %d，期望 1（出站拒绝不应占并发）", n)
	}

	cg.Release()
	cg.Release()
	if n := l.Inflight("c"); n != 0 {
		t.Fatalf("释放后在途 = %d，期望 0", n)
	}

	// 只配并发：同时在途 1 时第二个候选等待超时
	concOnly := Target{CredentialID: "c2", UpstreamModel: "m2", MaxConcurrency: 1}
	held, rej := l.AdmitCandidate(context.Background(), concOnly, nil)
	if rej != nil {
		t.Fatalf("并发候选准入失败: %v", rej)
	}
	if _, rej = l.AdmitCandidate(context.Background(), concOnly, nil); rej == nil || rej.Reason != ReasonConcurrency {
		t.Fatalf("期望并发超时，实际 %v", rej)
	}
	held.Release()

	// 空目标：直接通过
	noTarget, rej := l.AdmitCandidate(context.Background(), Target{}, nil)
	if rej != nil {
		t.Fatalf("空目标应直接通过: %v", rej)
	}
	noTarget.Release()
}

func TestEstimateTokens(t *testing.T) {
	if got := EstimateTokens(); got != 0 {
		t.Fatalf("空文本 = %d，期望 0", got)
	}
	if got := EstimateTokens("hello world"); got != 3 {
		t.Fatalf("hello world = %d，期望 3", got)
	}
	if got := EstimateTokens("abcd", "你好世界"); got != 5 {
		t.Fatalf("abcd + 你好世界 = %d，期望 5", got)
	}
	body := []byte(`{"system":"abcd","messages":[{"content":[{"type":"text","text":"你好世界"}]}]}`)
	if got := EstimateRequestTokens(body); got != 5 {
		t.Fatalf("EstimateRequestTokens = %d，期望 5", got)
	}
	if got := EstimateRequestTokens([]byte(`{`)); got != 0 {
		t.Fatalf("非法 JSON = %d，期望 0", got)
	}
}

// 并发下 max_parallel 精确：100 个并发只放行 5 个。
func TestParallelConcurrentExact(t *testing.T) {
	clk := newFakeClock(testBase)
	scope := LimitScope{Kind: ScopeKey, KeyID: "k"}
	limits := NewMemoryLimits()
	limits.Set(Limit{Scope: scope, MaxParallel: 5})
	l := New(Options{Clock: clk, Limits: limits})

	const n = 100
	var wg sync.WaitGroup
	var granted, rejected int64
	var mu sync.Mutex
	var held []*Grant
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			g, rej := l.Admit(context.Background(), &Request{KeyID: "k", Route: "r"})
			if rej != nil {
				if rej.Reason == ReasonParallel {
					atomic.AddInt64(&rejected, 1)
				}
				return
			}
			atomic.AddInt64(&granted, 1)
			mu.Lock()
			held = append(held, g)
			mu.Unlock()
		}()
	}
	close(start)
	wg.Wait()
	if granted != 5 {
		t.Fatalf("放行 = %d，期望精确 5", granted)
	}
	if rejected != n-5 {
		t.Fatalf("拒绝 = %d，期望 %d", rejected, n-5)
	}
	if v := l.Parallel(scope); v != 5 {
		t.Fatalf("并发占用 = %d，期望精确 5", v)
	}
	for _, g := range held {
		g.Release(0)
	}
	if v := l.Parallel(scope); v != 0 {
		t.Fatalf("结束后槽位 = %d，期望 0", v)
	}
}

// 并发下 RPM 也不超限（有意收紧：Erlang 的检查与计数非原子，允许少量超出）。
func TestRPMConcurrentExact(t *testing.T) {
	clk := newFakeClock(testBase)
	scope := LimitScope{Kind: ScopeKey, KeyID: "k"}
	limits := NewMemoryLimits()
	limits.Set(Limit{Scope: scope, RPM: 50})
	l := New(Options{Clock: clk, Limits: limits})

	const n = 100
	var wg sync.WaitGroup
	var granted int64
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			g, rej := l.Admit(context.Background(), &Request{KeyID: "k", Route: "r"})
			if rej != nil {
				return
			}
			atomic.AddInt64(&granted, 1)
			g.Release(0)
		}()
	}
	close(start)
	wg.Wait()

	m := minuteOf(testBase)
	counted := bucketCount(l, scope, BucketRPM, m)
	if counted != granted {
		t.Fatalf("计数 = %d，放行 = %d，期望一致（无丢失更新）", counted, granted)
	}
	if granted != 50 {
		t.Fatalf("放行 = %d，期望精确 50", granted)
	}
	t.Logf("RPM=50，并发 %d：放行 %d，拒绝 %d，计数器与放行数一致", n, granted, n-granted)
}

package admit

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
)

func TestOutRateStaticMaxRPM(t *testing.T) {
	clk := newFakeClock(testBase)
	l := New(Options{Clock: clk, OutRate: OutRateOptions{NoWait: true}})
	tgt := Target{CredentialID: "c1", UpstreamModel: "m1", MaxRPM: 2}
	req := &Request{KeyID: "k", Target: tgt}

	g1 := mustGrant(t, l, context.Background(), req)
	g1.RecordOutbound() // allow 已预占，不重复计数
	if got := l.OutboundRate(tgt); got != 1 {
		t.Fatalf("QPM = %d，期望 1（record 不与 allow 重复计数）", got)
	}
	mustGrant(t, l, context.Background(), req)
	if got := l.OutboundRate(tgt); got != 2 {
		t.Fatalf("QPM = %d，期望 2", got)
	}
	rej := wantRejection(t, second(l.Admit(context.Background(), req)), ReasonOutRate)
	if rej.RetryAfterMS != 30000 {
		t.Fatalf("Retry-After = %d，期望 30000", rej.RetryAfterMS)
	}
	if got := l.OutboundRate(tgt); got != 2 {
		t.Fatalf("被拒后 QPM = %d，期望回滚为 2", got)
	}

	// 无上限的目标：允许通过，record 照常计数
	free := Target{CredentialID: "c1", UpstreamModel: "free"}
	g := mustGrant(t, l, context.Background(), &Request{KeyID: "k", Target: free})
	g.RecordOutbound()
	if got := l.OutboundRate(free); got != 1 {
		t.Fatalf("无上限目标 QPM = %d，期望 1", got)
	}
}

// 50 个并发同时判定：Cap=7 时只放行 7 个（不超上限）。
func TestOutRateConcurrentReserve(t *testing.T) {
	clk := newFakeClock(testBase)
	l := New(Options{Clock: clk, OutRate: OutRateOptions{NoWait: true}})
	tgt := Target{CredentialID: "c6", UpstreamModel: "m6", MaxRPM: 7}

	const n = 50
	var wg sync.WaitGroup
	var okCount, throttled int64
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			g, rej := l.Admit(context.Background(), &Request{KeyID: "k", Target: tgt})
			if rej != nil {
				if rej.Reason == ReasonOutRate {
					atomic.AddInt64(&throttled, 1)
				}
				return
			}
			atomic.AddInt64(&okCount, 1)
			g.Release(0)
		}()
	}
	close(start)
	wg.Wait()
	if okCount != 7 {
		t.Fatalf("放行 = %d，期望精确 7", okCount)
	}
	if throttled != n-7 {
		t.Fatalf("限流 = %d，期望 %d", throttled, n-7)
	}
	if got := l.OutboundRate(tgt); got != 7 {
		t.Fatalf("QPM = %d，期望 7", got)
	}
}

func TestOutRateAIMD(t *testing.T) {
	t.Run("首犯建立 Cap", func(t *testing.T) {
		clk := newFakeClock(testBase)
		l := New(Options{Clock: clk})
		tgt := Target{CredentialID: "c1", UpstreamModel: "m1"}
		for i := 0; i < 20; i++ {
			l.out.record(tgt, clk.NowMS())
		}
		l.OnRateLimit(tgt, 0)
		st := l.OutRateState(tgt)
		if st.Cap != 14 || st.Streak != 1 || st.Observed != 20 {
			t.Fatalf("state = %+v，期望 cap=14 streak=1 observed=20（20 × 0.7）", st)
		}
		if got := l.OutboundRate(tgt); got != 20 {
			t.Fatalf("QPM = %d，期望 20", got)
		}
	})

	t.Run("再犯减半", func(t *testing.T) {
		clk := newFakeClock(testBase)
		l := New(Options{Clock: clk, OutRate: OutRateOptions{RecoveryMS: 10}})
		tgt := Target{CredentialID: "c2", UpstreamModel: "m2"}
		for i := 0; i < 20; i++ {
			l.out.record(tgt, clk.NowMS())
		}
		l.OnRateLimit(tgt, 0)
		clk.Advance(5)
		l.OnRateLimit(tgt, 0)
		st := l.OutRateState(tgt)
		if st.Cap != 7 || st.Streak != 2 {
			t.Fatalf("state = %+v，期望 cap=7 streak=2（max(6, 14>>1)）", st)
		}
	})

	t.Run("同波 429 只下调一次", func(t *testing.T) {
		clk := newFakeClock(testBase)
		l := New(Options{Clock: clk})
		tgt := Target{CredentialID: "c2", UpstreamModel: "m3"}
		for i := 0; i < 40; i++ {
			l.out.record(tgt, clk.NowMS())
		}
		for i := 0; i < 10; i++ {
			l.OnRateLimit(tgt, 0)
		}
		st := l.OutRateState(tgt)
		if st.Cap != 28 || st.Streak != 1 {
			t.Fatalf("state = %+v，期望 cap=28 streak=1", st)
		}
	})

	t.Run("Cap 下限", func(t *testing.T) {
		clk := newFakeClock(testBase)
		l := New(Options{Clock: clk})
		tgt := Target{CredentialID: "c3", UpstreamModel: "m3"}
		for i := 0; i < 4; i++ {
			l.out.record(tgt, clk.NowMS())
		}
		l.OnRateLimit(tgt, 0)
		if st := l.OutRateState(tgt); st.Cap != 6 {
			t.Fatalf("cap = %d，期望 MinRPM 保底 6", st.Cap)
		}
	})

	t.Run("Retry-After 硬暂停", func(t *testing.T) {
		clk := newFakeClock(testBase)
		l := New(Options{Clock: clk, OutRate: OutRateOptions{NoWait: true}})
		tgt := Target{CredentialID: "c4", UpstreamModel: "m4"}
		l.OnRateLimit(tgt, 5000)
		st := l.OutRateState(tgt)
		if st.PausedUntil != testBase+5000 {
			t.Fatalf("paused_until = %d，期望 %d", st.PausedUntil, testBase+5000)
		}
		rej := wantRejection(t,
			second(l.Admit(context.Background(), &Request{KeyID: "k", Target: tgt})), ReasonOutRate)
		if rej.RetryAfterMS != 5000 {
			t.Fatalf("Retry-After = %d，期望 5000", rej.RetryAfterMS)
		}
	})

	t.Run("先 Retry-After 后普通 429", func(t *testing.T) {
		clk := newFakeClock(testBase)
		l := New(Options{Clock: clk, OutRate: OutRateOptions{RecoveryMS: 10}})
		tgt := Target{CredentialID: "c4", UpstreamModel: "m5"}
		for i := 0; i < 20; i++ {
			l.out.record(tgt, clk.NowMS())
		}
		l.OnRateLimit(tgt, 50)
		if st := l.OutRateState(tgt); st.Cap != 14 || st.Streak != 1 {
			t.Fatalf("state = %+v，期望 cap=14 streak=1", st)
		}
		clk.Advance(5)
		l.OnRateLimit(tgt, 0)
		if st := l.OutRateState(tgt); st.Cap != 7 || st.Streak != 2 {
			t.Fatalf("state = %+v，期望 cap=7 streak=2", st)
		}
	})

	t.Run("成功回升", func(t *testing.T) {
		clk := newFakeClock(testBase)
		l := New(Options{Clock: clk, OutRate: OutRateOptions{RecoveryMS: 1}})
		tgt := Target{CredentialID: "c5", UpstreamModel: "m5"}
		for i := 0; i < 20; i++ {
			l.out.record(tgt, clk.NowMS())
		}
		l.OnRateLimit(tgt, 0)
		clk.Advance(2)
		l.OnSuccess(tgt)
		if st := l.OutRateState(tgt); st.Cap != 15 {
			t.Fatalf("cap = %d，期望 15（14 + max(1, round(1.4))）", st.Cap)
		}
	})

	t.Run("持续成功后解除", func(t *testing.T) {
		clk := newFakeClock(testBase)
		l := New(Options{Clock: clk, OutRate: OutRateOptions{RecoveryMS: 2}})
		tgt := Target{CredentialID: "c5", UpstreamModel: "m6"}
		for i := 0; i < 20; i++ {
			l.out.record(tgt, clk.NowMS())
		}
		l.OnRateLimit(tgt, 0)

		released := false
		for i := 0; i < 30; i++ {
			clk.Advance(3)
			l.OnSuccess(tgt)
			if l.OutRateState(tgt).Cap == 0 {
				released = true
				break
			}
		}
		if !released {
			t.Fatalf("Cap 未解除，state = %+v", l.OutRateState(tgt))
		}
		if _, rej := l.Admit(context.Background(), &Request{
			KeyID: "k", Target: Target{CredentialID: "c5", UpstreamModel: "m6"}}); rej != nil {
			t.Fatalf("解除后应放行，实际 %v", rej)
		}
	})
}

func TestOutRateReset(t *testing.T) {
	clk := newFakeClock(testBase)
	l := New(Options{Clock: clk})
	k1 := Target{CredentialID: "c1", UpstreamModel: "m1"}
	k2 := Target{CredentialID: "c1", UpstreamModel: "m2"}
	k3 := Target{CredentialID: "c2", UpstreamModel: "m1"}
	for _, k := range []Target{k1, k2, k3} {
		for i := 0; i < 20; i++ {
			l.out.record(k, clk.NowMS())
		}
		l.OnRateLimit(k, 0)
	}

	l.ResetCredentialOutRate("c1")
	if got := l.OutboundRate(k1); got != 0 {
		t.Fatalf("c1/m1 QPM = %d，期望 0", got)
	}
	if got := l.OutboundRate(k2); got != 0 {
		t.Fatalf("c1/m2 QPM = %d，期望 0", got)
	}
	if st := l.OutRateState(k1); st.Cap != 0 {
		t.Fatalf("c1/m1 cap = %d，期望 0（无状态）", st.Cap)
	}
	if got := l.OutboundRate(k3); got != 20 {
		t.Fatalf("c2/m1 QPM = %d，期望 20（不受影响）", got)
	}
	if st := l.OutRateState(k3); st.Cap != 14 {
		t.Fatalf("c2/m1 cap = %d，期望 14", st.Cap)
	}

	l.ResetOutRate(k3)
	if got := l.OutboundRate(k3); got != 0 {
		t.Fatalf("reset 后 QPM = %d，期望 0", got)
	}
	if len(l.OutboundSnapshot()) != 0 {
		t.Fatalf("快照应为空，实际 %v", l.OutboundSnapshot())
	}
}

// queue 模式：等待到下一分钟边界后，滑动窗口仍把上一分钟按 100% 权重计入，
// 因此窗口已满时单次滚动仍会被限流 → 超时 429。与 Erlang lg_out_rate:wait/4 一致。
func TestOutRateQueueWaitQuirk(t *testing.T) {
	clk := newFakeClock(testBase)
	l := New(Options{Clock: clk, Sleep: clk.sleeper()})
	tgt := Target{CredentialID: "cq", UpstreamModel: "mq", MaxRPM: 1}
	req := &Request{KeyID: "k", Target: tgt}

	held := mustGrant(t, l, context.Background(), req)
	var idleCalls int
	req.Idle = func() error { idleCalls++; return nil }

	rej := wantRejection(t, second(l.Admit(context.Background(), req)), ReasonOutRate)
	if rej.Message != "Upstream target throttled; timed out waiting in queue" {
		t.Fatalf("文案 = %q", rej.Message)
	}
	if got := clk.NowMS(); got != testBase+30000 {
		t.Fatalf("等待到 now = %d，期望分钟边界 %d", got, testBase+30000)
	}
	if idleCalls == 0 {
		t.Fatal("排队期间应调用 idle 回调")
	}
	if got := l.OutboundRate(tgt); got != 1 {
		t.Fatalf("QPM = %d，期望 1", got)
	}
	held.Release(0)
}

// queue 模式的有效路径：硬暂停（Retry-After）到期后放行。
func TestOutRateQueueWaitsForPause(t *testing.T) {
	clk := newFakeClock(testBase)
	l := New(Options{Clock: clk, Sleep: clk.sleeper()})
	tgt := Target{CredentialID: "cp", UpstreamModel: "mp", MaxRPM: 10}
	l.OnRateLimit(tgt, 1000) // paused_until = now + 1000

	mustGrant(t, l, context.Background(), &Request{KeyID: "k", Target: tgt})
	if got := clk.NowMS(); got != testBase+1000 {
		t.Fatalf("now = %d，期望暂停到期 %d", got, testBase+1000)
	}
}

// queue 模式：超过 queue_wait_ms 仍未滚动 → 429（“timed out waiting in queue”）。
func TestOutRateQueueTimeout(t *testing.T) {
	clk := newFakeClock(testBase)
	l := New(Options{
		Clock:     clk,
		QueueWait: 100 * 1e6, // 100ms
		Sleep:     clk.sleeper(),
	})
	tgt := Target{CredentialID: "cq2", UpstreamModel: "mq2", MaxRPM: 1}
	req := &Request{KeyID: "k", Target: tgt}
	mustGrant(t, l, context.Background(), req)

	rej := wantRejection(t, second(l.Admit(context.Background(), req)), ReasonOutRate)
	if rej.RetryAfterMS != 30000 {
		t.Fatalf("Retry-After = %d，期望 30000", rej.RetryAfterMS)
	}
	if rej.Message != "Upstream target throttled; timed out waiting in queue" {
		t.Fatalf("文案 = %q", rej.Message)
	}
	if got := l.OutboundRate(tgt); got != 1 {
		t.Fatalf("QPM = %d，期望 1（排队失败不计数）", got)
	}
}

func TestRejectionHeaderAndType(t *testing.T) {
	rej := rateLimitedRejection(ReasonRPM, LimitScope{Kind: ScopeKey, KeyID: "k"}, 30000)
	if rej.Message != "Rate limit exceeded (rpm) for this API key" {
		t.Fatalf("文案 = %q", rej.Message)
	}
	if rej.Scope != "key:k" {
		t.Fatalf("scope = %q", rej.Scope)
	}
	if v, ok := rej.RetryAfterHeader(); !ok || v != "30" {
		t.Fatalf("Retry-After = %q/%v，期望 30/true", v, ok)
	}
	if rej.TypeFor("anthropic") != "rate_limit_error" {
		t.Fatalf("anthropic type = %q", rej.TypeFor("anthropic"))
	}

	brej := budgetRejection(BudgetScope{Kind: BudgetKey, ID: "k"}, 1500)
	if brej.Message != "Budget exceeded for this API key" {
		t.Fatalf("预算文案 = %q", brej.Message)
	}
	if brej.TypeFor("openai") != "insufficient_quota" {
		t.Fatalf("openai 预算 type = %q，期望 insufficient_quota", brej.TypeFor("openai"))
	}
	if brej.TypeFor("anthropic") != "rate_limit_error" {
		t.Fatalf("anthropic 预算 type = %q，期望 rate_limit_error", brej.TypeFor("anthropic"))
	}
	if got := brej.RetryAfterSeconds(); got != 2 {
		t.Fatalf("1500ms → %ds，期望 2（向上取整）", got)
	}

	crej := clientClosedRejection()
	if _, ok := crej.RetryAfterHeader(); ok {
		t.Fatal("499 不应带 Retry-After")
	}
	if crej.Status != 499 {
		t.Fatalf("client_closed 状态 = %d，期望 499", crej.Status)
	}
}

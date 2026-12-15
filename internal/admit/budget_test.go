package admit

import (
	"context"
	"testing"
	"time"
)

func ms(y int, m time.Month, d, h, mi int) int64 {
	return time.Date(y, m, d, h, mi, 0, 0, time.UTC).UnixMilli()
}

func TestBudgetPeriods(t *testing.T) {
	tm := ms(2026, time.September, 24, 15, 30) // 2026-09-24 是周四
	if got := PeriodStart(PeriodDay, tm); got != ms(2026, time.September, 24, 0, 0) {
		t.Fatalf("day start = %d", got)
	}
	if got := PeriodStart(PeriodWeek, tm); got != ms(2026, time.September, 21, 0, 0) {
		t.Fatalf("week start = %d，期望 2026-09-21（周一）", got)
	}
	if got := PeriodStart(PeriodMonth, tm); got != ms(2026, time.September, 1, 0, 0) {
		t.Fatalf("month start = %d", got)
	}
	if got := PeriodEnd(PeriodMonth, tm); got != ms(2026, time.October, 1, 0, 0) {
		t.Fatalf("month end = %d", got)
	}
	if got := PeriodEnd(PeriodMonth, ms(2026, time.December, 31, 23, 0)); got != ms(2027, time.January, 1, 0, 0) {
		t.Fatalf("跨年 month end = %d", got)
	}
	mon := ms(2026, time.September, 21, 0, 0)
	if got := PeriodStart(PeriodWeek, mon); got != mon {
		t.Fatalf("周一当天 week start = %d，期望 %d", got, mon)
	}
	if got := PeriodEnd(PeriodDay, tm); got != ms(2026, time.September, 25, 0, 0) {
		t.Fatalf("day end = %d", got)
	}
}

func TestBudgetCheckAndAdd(t *testing.T) {
	clk := newFakeClock(testBase)
	budgets := NewMemoryBudgets()
	l := New(Options{Clock: clk, Budgets: budgets})
	ctx := context.Background()
	req := &Request{KeyID: "k1", UserID: "u1"}

	if _, rej := l.Admit(ctx, req); rej != nil {
		t.Fatalf("无预算时应通过: %v", rej)
	}
	budgets.Set(BudgetScope{Kind: BudgetKey, ID: "k1"}, BudgetRule{Period: PeriodDay, MaxUSD: 1})
	budgets.Set(BudgetScope{Kind: BudgetUser, ID: "u1"}, BudgetRule{Period: PeriodMonth, MaxUSD: 5})

	l.AddSpend("k1", "u1", nil, 0.6)
	mustGrant(t, l, ctx, req).Release(0)

	l.AddSpend("k1", "u1", nil, 0.5)
	rej := wantRejection(t, second(l.Admit(ctx, req)), ReasonBudget)
	wantRetry := PeriodEnd(PeriodDay, testBase) - testBase
	if rej.RetryAfterMS != wantRetry {
		t.Fatalf("Retry-After = %d，期望 %d（到 UTC 日结束）", rej.RetryAfterMS, wantRetry)
	}
	if rej.Scope != "key:k1" {
		t.Fatalf("scope = %s，期望 key:k1", rej.Scope)
	}
	if spent := l.Spent(BudgetScope{Kind: BudgetKey, ID: "k1"}, PeriodDay); spent != 1.1 {
		t.Fatalf("spent = %v，期望 1.1", spent)
	}
	// 同一笔花费同时记入日 / 周 / 月
	if spent := l.Spent(BudgetScope{Kind: BudgetKey, ID: "k1"}, PeriodWeek); spent != 1.1 {
		t.Fatalf("week spent = %v，期望 1.1", spent)
	}
	if spent := l.Spent(BudgetScope{Kind: BudgetKey, ID: "k1"}, PeriodMonth); spent != 1.1 {
		t.Fatalf("month spent = %v，期望 1.1", spent)
	}

	// 调高 Key 预算后通过（用户预算仍未超）
	budgets.Set(BudgetScope{Kind: BudgetKey, ID: "k1"}, BudgetRule{Period: PeriodDay, MaxUSD: 10})
	mustGrant(t, l, ctx, req).Release(0)

	// 同用户的其他 Key 受用户预算约束
	l.AddSpend("k2", "u1", nil, 4)
	other := &Request{KeyID: "k2", UserID: "u1"}
	rej = wantRejection(t, second(l.Admit(ctx, other)), ReasonBudget)
	if rej.Scope != "user:u1" {
		t.Fatalf("scope = %s，期望 user:u1", rej.Scope)
	}
	wantRetry = PeriodEnd(PeriodMonth, testBase) - testBase
	if rej.RetryAfterMS != wantRetry {
		t.Fatalf("Retry-After = %d，期望 %d（到 UTC 月结束）", rej.RetryAfterMS, wantRetry)
	}

	budgets.Delete(BudgetScope{Kind: BudgetUser, ID: "u1"})
	mustGrant(t, l, ctx, other).Release(0)
}

func TestBudgetTags(t *testing.T) {
	clk := newFakeClock(testBase)
	budgets := NewMemoryBudgets()
	budgets.Set(BudgetScope{Kind: BudgetTag, ID: "team-a"}, BudgetRule{Period: PeriodDay, MaxUSD: 0.5})
	l := New(Options{Clock: clk, Budgets: budgets})
	ctx := context.Background()

	req := &Request{KeyID: "k", Tags: []string{"team-a"}}
	mustGrant(t, l, ctx, req).Release(0)
	l.AddSpend("k", "", []string{"team-a"}, 0.6)
	rej := wantRejection(t, second(l.Admit(ctx, req)), ReasonBudget)
	if rej.Scope != "tag:team-a" {
		t.Fatalf("scope = %s，期望 tag:team-a", rej.Scope)
	}
	if rej.TypeFor("openai") != "insufficient_quota" {
		t.Fatalf("tag 预算 type = %s", rej.TypeFor("openai"))
	}
}

func TestQuotaExhausted(t *testing.T) {
	clk := newFakeClock(testBase)
	quota := QuotaFunc(func(string) (QuotaState, error) {
		return QuotaState{Kind: QuotaExhausted, ResetsAtMS: testBase + 120000}, nil
	})
	l := New(Options{Clock: clk, Quota: quota})
	req := &Request{KeyID: "k", Target: Target{CredentialID: "c1", UpstreamModel: "m1"}}

	rej := wantRejection(t, second(l.Admit(context.Background(), req)), ReasonPlan)
	if rej.RetryAfterMS != 120000 {
		t.Fatalf("Retry-After = %d，期望 120000", rej.RetryAfterMS)
	}
	if rej.TypeFor("anthropic") != "rate_limit_error" {
		t.Fatalf("anthropic type = %s", rej.TypeFor("anthropic"))
	}

	// 无重置时刻：按 lg_router_plan:exhausted_until/3 回退 60s
	quota2 := QuotaFunc(func(string) (QuotaState, error) { return QuotaState{Kind: QuotaExhausted}, nil })
	l2 := New(Options{Clock: clk, Quota: quota2})
	rej = wantRejection(t, second(l2.Admit(context.Background(), req)), ReasonPlan)
	if rej.RetryAfterMS != 60000 {
		t.Fatalf("无重置时刻 Retry-After = %d，期望 60000", rej.RetryAfterMS)
	}

	// reserve 状态不拒绝（Erlang 只降低候选优先级）
	quota3 := QuotaFunc(func(string) (QuotaState, error) { return QuotaState{Kind: QuotaReserve}, nil })
	l3 := New(Options{Clock: clk, Quota: quota3})
	mustGrant(t, l3, context.Background(), req).Release(0)

	// 重置时刻已过：Retry-After 收敛为 1s
	quota4 := QuotaFunc(func(string) (QuotaState, error) {
		return QuotaState{Kind: QuotaExhausted, ResetsAtMS: testBase - 1000}, nil
	})
	l4 := New(Options{Clock: clk, Quota: quota4})
	rej = wantRejection(t, second(l4.Admit(context.Background(), req)), ReasonPlan)
	if rej.RetryAfterSeconds() != 1 {
		t.Fatalf("过期重置 Retry-After = %ds，期望 1", rej.RetryAfterSeconds())
	}
}

func TestAddSpendAtRebuild(t *testing.T) {
	clk := newFakeClock(testBase)
	l := New(Options{Clock: clk})
	// 2026-01-01 是周四：3 天前（2025-12-29，周一）落在同一周但上一个月
	inWeek := testBase - 3*dayMS
	l.AddSpendAt("k", "u", nil, 0.25, inWeek)
	if got := l.Spent(BudgetScope{Kind: BudgetKey, ID: "k"}, PeriodDay); got != 0 {
		t.Fatalf("日花费 = %v，期望 0", got)
	}
	if got := l.Spent(BudgetScope{Kind: BudgetKey, ID: "k"}, PeriodWeek); got != 0.25 {
		t.Fatalf("周花费 = %v，期望 0.25（周一跨月仍属本周）", got)
	}
	if got := l.Spent(BudgetScope{Kind: BudgetKey, ID: "k"}, PeriodMonth); got != 0 {
		t.Fatalf("月花费 = %v，期望 0（属上个月）", got)
	}
	// 零 / 负花费忽略
	l.AddSpendAt("k", "u", nil, 0, testBase)
	l.AddSpendAt("k", "u", nil, -1, testBase)
	if got := l.Spent(BudgetScope{Kind: BudgetKey, ID: "k"}, PeriodWeek); got != 0.25 {
		t.Fatalf("周花费 = %v，期望 0.25", got)
	}
}

func TestSweep(t *testing.T) {
	clk := newFakeClock(testBase)
	limits := NewMemoryLimits()
	scope := LimitScope{Kind: ScopeKey, KeyID: "k"}
	limits.Set(Limit{Scope: scope, TPM: 100000})
	l := New(Options{Clock: clk, Limits: limits})

	g := mustGrant(t, l, context.Background(), &Request{KeyID: "k", EstimatedTokens: 500})
	_ = g
	m := minuteOf(testBase)
	if bucketCount(l, scope, BucketTPM, m) != 500 {
		t.Fatal("预扣缺失")
	}

	// 3 分钟后清扫：只保留当前与前一分钟
	clk.Advance(3 * minuteMS)
	l.Sweep(clk.NowMS())
	if got := bucketCount(l, scope, BucketTPM, m); got != 0 {
		t.Fatalf("旧桶未被清理: %d", got)
	}
}

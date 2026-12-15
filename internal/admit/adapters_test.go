package admit

import (
	"context"
	"testing"
)

func TestAdaptersAndAccessors(t *testing.T) {
	clk := newFakeClock(testBase)
	limitFn := LimitFunc(func(keyID, route string) ([]Limit, error) {
		if keyID != "k" {
			return nil, nil
		}
		return []Limit{{Scope: LimitScope{Kind: ScopeKey, KeyID: keyID}, RPM: 1}}, nil
	})
	budgetFn := BudgetFunc(func(scope BudgetScope) (BudgetRule, bool, error) {
		return BudgetRule{Period: PeriodDay, MaxUSD: 1}, scope.Kind == BudgetUser, nil
	})
	quotaFn := QuotaFunc(func(string) (QuotaState, error) { return QuotaState{Kind: QuotaNormal}, nil })

	l := New(Options{Clock: clk, Limits: limitFn, Budgets: budgetFn, Quota: quotaFn})
	req := &Request{KeyID: "k", UserID: "u", Route: "r"}

	g := mustGrant(t, l, context.Background(), req)
	if g.EstimatedTokens() != 0 {
		t.Fatalf("估算 = %d，期望 0", g.EstimatedTokens())
	}
	if g.Released() {
		t.Fatal("尚未 Release")
	}
	g.Release(0)
	if !g.Released() {
		t.Fatal("Release 后应为已归还")
	}
	g.RecordOutbound() // 已归还：不应计数
	if got := l.OutboundRate(Target{CredentialID: "", UpstreamModel: ""}); got != 0 {
		t.Fatalf("QPM = %d，期望 0", got)
	}

	// nil Grant 安全
	var nilGrant *Grant
	nilGrant.Release(0)
	nilGrant.RecordOutbound()
	if !nilGrant.Released() {
		t.Fatal("nil Grant 应视为已归还")
	}

	if _, rej := l.Admit(context.Background(), req); rej == nil || rej.Reason != ReasonRPM {
		t.Fatalf("rpm 限额应生效，实际 %v", rej)
	}
	if n := l.Queued("none"); n != 0 {
		t.Fatalf("排队 = %d，期望 0", n)
	}

	// 预算适配器只对 user 生效
	l2 := New(Options{Clock: clk, Budgets: budgetFn})
	l2.AddSpend("k", "u", nil, 2)
	rej := wantRejection(t, second(l2.Admit(context.Background(), &Request{KeyID: "k", UserID: "u"})), ReasonBudget)
	if rej.Scope != "user:u" {
		t.Fatalf("scope = %s", rej.Scope)
	}

	// MemoryLimits.Delete
	mem := NewMemoryLimits()
	scope := LimitScope{Kind: ScopeRoute, Route: "r"}
	mem.Set(Limit{Scope: scope, RPM: 5})
	if limits, _ := mem.Limits("k", "r"); len(limits) != 1 {
		t.Fatal("期望命中 1 条")
	}
	mem.Delete(scope)
	if limits, _ := mem.Limits("k", "r"); len(limits) != 0 {
		t.Fatal("删除后应为空")
	}

	// 枚举与字符串
	if PeriodDay.String() != "day" || PeriodWeek.String() != "week" || PeriodMonth.String() != "month" {
		t.Fatal("周期字符串不符")
	}
	if WaitGranted.String() != "granted" || WaitTimeout.String() != "timeout" ||
		WaitFull.String() != "full" || WaitClientClosed.String() != "client_closed" {
		t.Fatal("等待结果字符串不符")
	}
	if ReasonBudget.String() != "budget" || ReasonClientClosed.String() != "client_closed" {
		t.Fatal("原因字符串不符")
	}
	if (&Rejection{Message: "x"}).Error() == "" {
		t.Fatal("Error 不应为空")
	}
	if got := EstimateRequestTokens([]byte(`{"state":{"q":"你好"},"questions":["abcd"]}`)); got == 0 {
		t.Fatal("state / questions 应计入估算")
	}
}

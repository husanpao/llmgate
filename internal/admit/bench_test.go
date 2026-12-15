package admit

import (
	"context"
	"math"
	"testing"
	"time"
)

func benchLimiter(b *testing.B, limits *MemoryLimits, out OutRateOptions) *Limiter {
	b.Helper()
	return New(Options{Clock: newFakeClock(testBase), Limits: limits, OutRate: out, QueueWait: 30 * time.Second})
}

// 无任何限额 / 预算：管线固定开销。
func BenchmarkAdmitUnlimited(b *testing.B) {
	l := New(Options{Clock: newFakeClock(testBase)})
	req := &Request{KeyID: "k", Route: "r"}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		g, rej := l.Admit(context.Background(), req)
		if rej != nil {
			b.Fatal(rej)
		}
		g.Release(0)
	}
}

// RPM + TPM + max_parallel + 凭证并发 + 出站上限（全部通过）。
func BenchmarkAdmitFullPipeline(b *testing.B) {
	limits := NewMemoryLimits()
	limits.Set(Limit{
		Scope:       LimitScope{Kind: ScopeKey, KeyID: "k"},
		RPM:         1 << 30,
		TPM:         math.MaxInt32,
		MaxParallel: 1 << 20,
	})
	target := Target{CredentialID: "c", UpstreamModel: "m", MaxConcurrency: 1 << 20, MaxRPM: 1 << 30}
	l := benchLimiter(b, limits, OutRateOptions{NoWait: true})
	req := &Request{KeyID: "k", Route: "r", EstimatedTokens: 100, Target: target}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		g, rej := l.Admit(context.Background(), req)
		if rej != nil {
			b.Fatal(rej)
		}
		g.Release(100)
	}
}

// 单一预算检查（3 个作用域）开销。
func BenchmarkAdmitWithBudgets(b *testing.B) {
	budgets := NewMemoryBudgets()
	budgets.Set(BudgetScope{Kind: BudgetKey, ID: "k"}, BudgetRule{Period: PeriodMonth, MaxUSD: 1e9})
	budgets.Set(BudgetScope{Kind: BudgetUser, ID: "u"}, BudgetRule{Period: PeriodMonth, MaxUSD: 1e9})
	l := New(Options{Clock: newFakeClock(testBase), Budgets: budgets})
	req := &Request{KeyID: "k", UserID: "u", Route: "r"}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		g, rej := l.Admit(context.Background(), req)
		if rej != nil {
			b.Fatal(rej)
		}
		g.Release(0)
	}
}

// 出站速率预占 + 归还（窗口写入路径）。
func BenchmarkOutRateReserve(b *testing.B) {
	l := New(Options{Clock: newFakeClock(testBase), OutRate: OutRateOptions{NoWait: true}})
	target := Target{CredentialID: "c", UpstreamModel: "m", MaxRPM: 1 << 30}
	o := l.out
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _, ok := o.allow(target, testBase)
		if !ok {
			b.Fatal("不应限流")
		}
	}
}

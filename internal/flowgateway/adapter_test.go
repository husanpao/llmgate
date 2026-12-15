package flowgateway

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/husanpao/llmgate/internal/admit"
	"github.com/husanpao/llmgate/internal/gateway"
	"github.com/husanpao/llmgate/internal/obs/metrics"
	"github.com/husanpao/llmgate/internal/routing"
	"github.com/husanpao/llmgate/internal/store"
)

func candidate(id, model string, opts map[string]any) routing.Candidate {
	return routing.Candidate{
		Route:         "r",
		Credential:    store.Credential{ID: id, Protocol: "openai", Options: opts},
		UpstreamModel: model,
	}
}

func newAdapter(t *testing.T, budgets admit.BudgetProvider, limits admit.LimitProvider) *Adapter {
	t.Helper()
	return New(Options{
		Metrics: metrics.New(),
		Admit:   admit.Options{Budgets: budgets, Limits: limits, QueueWait: 30 * time.Millisecond},
	})
}

func TestAdmitBudgetRejection(t *testing.T) {
	budgets := admit.NewMemoryBudgets()
	budgets.Set(admit.BudgetScope{Kind: admit.BudgetKey, ID: "k"}, admit.BudgetRule{Period: admit.PeriodDay, MaxUSD: 0})
	a := newAdapter(t, budgets, nil)

	_, err := a.Admit(context.Background(), gateway.AdmitRequest{
		KeyID: "k", Route: "r", Protocol: "openai", EstimatedTokens: 10,
	})
	var le *gateway.LimitError
	if !errors.As(err, &le) {
		t.Fatalf("期望 LimitError，实际 %v", err)
	}
	if le.Status != 429 || le.Type != "insufficient_quota" {
		t.Fatalf("LimitError = %+v，期望 429 / insufficient_quota", le)
	}
	if le.Message != "Budget exceeded for this API key" {
		t.Fatalf("message = %q", le.Message)
	}
	if le.RetryAfter <= 0 {
		t.Fatalf("RetryAfter = %d，期望 > 0", le.RetryAfter)
	}

	// Anthropic 协议下预算是 rate_limit_error
	_, err = a.Admit(context.Background(), gateway.AdmitRequest{
		KeyID: "k", Route: "r", Protocol: "anthropic",
	})
	if !errors.As(err, &le) || le.Type != "rate_limit_error" {
		t.Fatalf("anthropic 预算 type = %+v，期望 rate_limit_error", le)
	}
}

func TestAdmitLimitsAndRelease(t *testing.T) {
	limits := admit.NewMemoryLimits()
	scope := admit.LimitScope{Kind: admit.ScopeKey, KeyID: "k"}
	limits.Set(admit.Limit{Scope: scope, RPM: 1, TPM: 1000})
	a := newAdapter(t, nil, limits)
	ctx := context.Background()
	req := gateway.AdmitRequest{KeyID: "k", Route: "r", Protocol: "openai", EstimatedTokens: 600}

	release, err := a.Admit(ctx, req)
	if err != nil {
		t.Fatalf("首次准入失败: %v", err)
	}
	var le *gateway.LimitError
	if _, err = a.Admit(ctx, req); !errors.As(err, &le) || le.Status != 429 || le.Type != "rate_limit_error" {
		t.Fatalf("RPM 超限应返回 429 rate_limit_error，实际 %v", err)
	}
	if le.RetryAfter < 1 {
		t.Fatalf("RetryAfter = %d", le.RetryAfter)
	}

	// 实际用量 100：TPM 回补，下一分钟前仍可再进（RPM 已用尽，用另一个 Key 验证 TPM 回补）
	release(gateway.Usage{Input: 100})
	if got := a.Limiter().OutboundRate(admit.Target{}); got != 0 {
		t.Fatalf("空目标不应计数: %d", got)
	}
}

func TestAdmitTPMReconcile(t *testing.T) {
	limits := admit.NewMemoryLimits()
	scope := admit.LimitScope{Kind: admit.ScopeRoute, Route: "r"}
	limits.Set(admit.Limit{Scope: scope, TPM: 1000})
	a := newAdapter(t, nil, limits)
	ctx := context.Background()

	release, err := a.Admit(ctx, gateway.AdmitRequest{Route: "r", Protocol: "openai", EstimatedTokens: 600})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Admit(ctx, gateway.AdmitRequest{Route: "r", Protocol: "openai", EstimatedTokens: 600}); err == nil {
		t.Fatal("第二次应超 TPM")
	}
	release(gateway.Usage{Input: 100}) // 实际 100，回补 500
	if _, err := a.Admit(ctx, gateway.AdmitRequest{Route: "r", Protocol: "openai", EstimatedTokens: 600}); err != nil {
		t.Fatalf("回补后应放行: %v", err)
	}
}

// 逐候选顺序必须是 出站速率 → 并发（Erlang lg_router_attempt）。
func TestCandidateOrderOutRateBeforeConcurrency(t *testing.T) {
	a := newAdapter(t, nil, nil)
	ctx := context.Background()
	cand := candidate("c1", "m1", map[string]any{"max_rpm": float64(1), "max_concurrency": float64(1)})
	req := gateway.AdmitRequest{KeyID: "k", Route: "r", Protocol: "openai"}

	first, err := a.AdmitCandidate(ctx, req, cand)
	if err != nil {
		t.Fatalf("首次候选准入失败: %v", err)
	}
	// 出站速率已满、并发也满：必须报 out_rate（先判出站）
	_, err = a.AdmitCandidate(ctx, req, cand)
	var le *gateway.LimitError
	if !errors.As(err, &le) {
		t.Fatalf("期望 LimitError，实际 %v", err)
	}
	if le.Message != "Upstream target throttled by adaptive rate limiter" &&
		le.Message != "Upstream target throttled; timed out waiting in queue" {
		t.Fatalf("message = %q，期望出站速率拒绝", le.Message)
	}
	if a.Limiter().Inflight("c1") != 1 {
		t.Fatalf("在途 = %d，期望 1（第二次不应拿到并发名额）", a.Limiter().Inflight("c1"))
	}

	first(gateway.Usage{})
	if a.Limiter().Inflight("c1") != 0 {
		t.Fatalf("释放后在途 = %d，期望 0", a.Limiter().Inflight("c1"))
	}
}

func TestCandidateConcurrency(t *testing.T) {
	a := newAdapter(t, nil, nil)
	ctx := context.Background()
	cand := candidate("c2", "m2", map[string]any{"max_concurrency": 1})
	req := gateway.AdmitRequest{KeyID: "k", Route: "r", Protocol: "openai"}

	release, err := a.AdmitCandidate(ctx, req, cand)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	_, err = a.AdmitCandidate(ctx, req, cand)
	var le *gateway.LimitError
	if !errors.As(err, &le) || le.Type != "rate_limit_error" {
		t.Fatalf("期望并发 429，实际 %v", err)
	}
	if le.Message != "Upstream concurrency limit reached; timed out waiting in queue" {
		t.Fatalf("message = %q", le.Message)
	}
	if time.Since(start) < 20*time.Millisecond {
		t.Fatal("应等待 queue_wait 后才超时")
	}
	release(gateway.Usage{})
	if _, err := a.AdmitCandidate(ctx, req, cand); err != nil {
		t.Fatalf("释放后应通过: %v", err)
	}
}

func TestOptionInt(t *testing.T) {
	cases := []struct {
		opts map[string]any
		want int
	}{
		{nil, 0},
		{map[string]any{"max_rpm": float64(12)}, 12},
		{map[string]any{"max_rpm": int(7)}, 7},
		{map[string]any{"max_rpm": int64(9)}, 9},
		{map[string]any{"max_rpm": "5"}, 0},
		{map[string]any{"max_rpm": float64(-3)}, 0},
	}
	for _, c := range cases {
		if got := optionInt(c.opts, "max_rpm"); got != c.want {
			t.Fatalf("optionInt(%v) = %d，期望 %d", c.opts, got, c.want)
		}
	}
}

func TestStoreErrorFailOpen(t *testing.T) {
	var gotOp string
	limits := admit.LimitFunc(func(string, string) ([]admit.Limit, error) {
		return nil, errors.New("db down")
	})
	a := New(Options{
		Metrics: metrics.New(),
		Admit: admit.Options{
			Limits: limits,
			OnStoreError: func(op string, err error) {
				gotOp = op
			},
		},
	})
	release, err := a.Admit(context.Background(), gateway.AdmitRequest{
		KeyID: "k", Route: "r", Protocol: "openai", EstimatedTokens: 10,
	})
	if err != nil {
		t.Fatalf("存储失败应 fail-open，实际 %v", err)
	}
	release(gateway.Usage{})
	if gotOp != "limits" {
		t.Fatalf("OnStoreError op = %q，期望 limits", gotOp)
	}
}

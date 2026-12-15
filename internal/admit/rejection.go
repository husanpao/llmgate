package admit

import (
	"net/http"
	"strconv"
)

// Reason 是拒绝原因，覆盖 Erlang 各模块的 reason / kind。
type Reason uint8

const (
	// ReasonBudget 预算超出（lg_budget:check/2）。
	ReasonBudget Reason = iota + 1
	// ReasonPlan 套餐额度用尽（lg_router 的 plan_exhausted）。
	ReasonPlan
	// ReasonRPM 请求数超限（lg_limiter 的 rpm）。
	ReasonRPM
	// ReasonTPM token 数超限（lg_limiter 的 tpm）。
	ReasonTPM
	// ReasonParallel 并发槽位已满（lg_limiter 的 parallel）。
	ReasonParallel
	// ReasonConcurrency 凭证并发排队满 / 超时（lg_conc）。
	ReasonConcurrency
	// ReasonOutRate 出站自适应限流（lg_out_rate）。
	ReasonOutRate
	// ReasonClientClosed 排队等待期间客户端断开（T20 client_exit）。
	ReasonClientClosed
)

// String 返回与 Erlang reason 对应的名称，用于日志与指标标签。
func (r Reason) String() string {
	switch r {
	case ReasonBudget:
		return "budget"
	case ReasonPlan:
		return "plan"
	case ReasonRPM:
		return "rpm"
	case ReasonTPM:
		return "tpm"
	case ReasonParallel:
		return "parallel"
	case ReasonConcurrency:
		return "concurrency"
	case ReasonOutRate:
		return "out_rate"
	case ReasonClientClosed:
		return "client_closed"
	default:
		return "unknown"
	}
}

const (
	codeRateLimit       = "rate_limit_error"
	codeInsufficientQuo = "insufficient_quota"
	codeClientClosed    = "client_closed"
)

// Rejection 是统一的拒绝结果。
//
// 对应关系（lg_web_llm_error）：
//   - 限额 / 并发 / 出站速率：HTTP 429 + rate_limit_error；
//   - 预算 / 套餐：HTTP 429 + insufficient_quota（OpenAI）或 rate_limit_error（Anthropic）；
//   - 客户端断开：HTTP 499，无 Retry-After。
type Rejection struct {
	Status       int    // HTTP 状态码：429 / 499
	Code         string // error.type（协议对齐见 TypeFor）
	Reason       Reason // 语义原因
	Scope        string // 命中作用域，如 key:k1 / target:c1:gpt-4o
	Message      string // 客户端可见文案
	RetryAfterMS int64  // 建议重试间隔（毫秒）
}

// Error 让 Rejection 可直接当 error 使用（日志用）。
func (r *Rejection) Error() string {
	if r.RetryAfterMS > 0 {
		return r.Code + ": " + r.Message + " (retry after " + strconv.FormatInt(r.RetryAfterMS, 10) + "ms)"
	}
	return r.Code + ": " + r.Message
}

// RetryAfterSeconds 对应 lg_web_llm_error:retry_after/1：ceil(ms/1000)，最小 1。
func (r *Rejection) RetryAfterSeconds() int {
	if r.RetryAfterMS <= 0 {
		return 1
	}
	return int((r.RetryAfterMS + 999) / 1000)
}

// RetryAfterHeader 返回 HTTP Retry-After 头的值；仅 429 响应需要该头。
func (r *Rejection) RetryAfterHeader() (value string, ok bool) {
	if r.Status != http.StatusTooManyRequests {
		return "", false
	}
	return strconv.Itoa(r.RetryAfterSeconds()), true
}

// TypeFor 返回给定客户端协议下的 error.type。
// 预算 / 套餐在 Anthropic 协议下是 rate_limit_error（lg_web_llm_error:response/3）。
func (r *Rejection) TypeFor(protocol string) string {
	if r.Code == codeInsufficientQuo && protocol != "openai" {
		return codeRateLimit
	}
	return r.Code
}

func rateLimitedRejection(reason Reason, scope LimitScope, retryMS int64) *Rejection {
	return &Rejection{
		Status:       http.StatusTooManyRequests,
		Code:         codeRateLimit,
		Reason:       reason,
		Scope:        scope.String(),
		Message:      "Rate limit exceeded (" + reason.String() + ") for " + scope.Text(),
		RetryAfterMS: retryMS,
	}
}

func budgetRejection(scope BudgetScope, retryMS int64) *Rejection {
	return &Rejection{
		Status:       http.StatusTooManyRequests,
		Code:         codeInsufficientQuo,
		Reason:       ReasonBudget,
		Scope:        scope.String(),
		Message:      "Budget exceeded for " + scope.Text(),
		RetryAfterMS: retryMS,
	}
}

func planRejection(credentialID string, retryMS int64) *Rejection {
	return &Rejection{
		Status:       http.StatusTooManyRequests,
		Code:         codeInsufficientQuo,
		Reason:       ReasonPlan,
		Scope:        "credential:" + credentialID,
		Message:      "Subscription plan quota exhausted for all upstreams of this model",
		RetryAfterMS: retryMS,
	}
}

func concurrencyRejection(credentialID string, full bool) *Rejection {
	msg := "Upstream concurrency limit reached; timed out waiting in queue"
	if full {
		msg = "Upstream concurrency limit reached and the queue is full"
	}
	return &Rejection{
		Status:       http.StatusTooManyRequests,
		Code:         codeRateLimit,
		Reason:       ReasonConcurrency,
		Scope:        "credential:" + credentialID,
		Message:      msg,
		RetryAfterMS: 1000, // lg_router_attempt:concurrency_error/1
	}
}

func outRateRejection(credentialID, model string, retryMS int64, queueTimeout bool) *Rejection {
	msg := "Upstream target throttled by adaptive rate limiter"
	if queueTimeout {
		msg = "Upstream target throttled; timed out waiting in queue"
	}
	return &Rejection{
		Status:       http.StatusTooManyRequests,
		Code:         codeRateLimit,
		Reason:       ReasonOutRate,
		Scope:        "target:" + credentialID + ":" + model,
		Message:      msg,
		RetryAfterMS: retryMS,
	}
}

func clientClosedRejection() *Rejection {
	return &Rejection{
		Status:  499,
		Code:    codeClientClosed,
		Reason:  ReasonClientClosed,
		Message: "Client closed the connection before the upstream replied",
	}
}

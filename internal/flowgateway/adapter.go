// Package flowgateway adapts the flow-control engine (internal/admit) to the
// gateway's admission hook.
//
// It implements gateway.Admitter (budget + RPM/TPM/parallel, request level) and
// gateway.CandidateAdmitter (outbound rate → credential concurrency, per
// candidate, in the same order as lg_router_attempt). Storage misses are
// fail-open like the Erlang not_found path; read errors are counted and logged.
package flowgateway

import (
	"context"
	"encoding/json"
	"log/slog"

	"github.com/husanpao/llmgate/internal/admit"
	"github.com/husanpao/llmgate/internal/gateway"
	"github.com/husanpao/llmgate/internal/obs/metrics"
	"github.com/husanpao/llmgate/internal/routing"
)

// Options configures the adapter. Admit carries the engine dependencies
// (providers, clock, queue settings); zero value means "no limits configured".
type Options struct {
	Admit   admit.Options
	Metrics *metrics.Registry
	Logger  *slog.Logger
}

// Adapter bridges gateway admission to the flow-control engine.
type Adapter struct {
	limiter *admit.Limiter
	metrics *metrics.Registry
	log     *slog.Logger
}

// New builds the adapter and wires store-error reporting.
func New(o Options) *Adapter {
	log := o.Logger
	if log == nil {
		log = slog.Default()
	}
	ao := o.Admit
	prev := ao.OnStoreError
	ao.OnStoreError = func(op string, err error) {
		log.Warn("flow-control store read failed, failing open", "op", op, "error", err)
		if o.Metrics != nil {
			o.Metrics.Counter("litegate_admit_store_errors_total",
				metrics.Label{Key: "op", Value: op}).Inc()
		}
		if prev != nil {
			prev(op, err)
		}
	}
	return &Adapter{limiter: admit.New(ao), metrics: o.Metrics, log: log}
}

// Limiter exposes the engine for observation (tests, console).
func (a *Adapter) Limiter() *admit.Limiter { return a.limiter }

// Admit implements gateway.Admitter: budget, RPM/TPM and max_parallel for the
// whole request. Candidate-level limits are applied by AdmitCandidate.
func (a *Adapter) Admit(ctx context.Context, req gateway.AdmitRequest) (func(gateway.Usage), error) {
	grant, rej := a.limiter.AdmitBudgetLimits(ctx, a.request(req))
	if rej != nil {
		return nil, a.limitError(rej, req.Protocol)
	}
	return func(u gateway.Usage) { grant.Release(u.Total()) }, nil
}

// AdmitCandidate implements gateway.CandidateAdmitter: outbound rate first,
// then credential concurrency (lg_router_attempt order). The returned release
// returns the concurrency slot once the attempt (or stream) ends.
func (a *Adapter) AdmitCandidate(ctx context.Context, req gateway.AdmitRequest, cand routing.Candidate) (func(gateway.Usage), error) {
	grant, rej := a.limiter.AdmitCandidate(ctx, target(cand), nil)
	if rej != nil {
		return nil, a.limitError(rej, req.Protocol)
	}
	return func(gateway.Usage) { grant.Release() }, nil
}

// OnRateLimit feeds an upstream 429 back into the AIMD controller.
func (a *Adapter) OnRateLimit(cand routing.Candidate, retryAfterMS int64) {
	a.limiter.OnRateLimit(target(cand), retryAfterMS)
}

// OnSuccess feeds a successful upstream attempt back into the AIMD controller.
func (a *Adapter) OnSuccess(cand routing.Candidate) {
	a.limiter.OnSuccess(target(cand))
}

func (a *Adapter) request(req gateway.AdmitRequest) *admit.Request {
	return &admit.Request{
		KeyID:           req.KeyID,
		UserID:          req.UserID,
		Tags:            req.Tags,
		Route:           req.Route,
		EstimatedTokens: req.EstimatedTokens,
	}
}

// target reads the per-credential limits from the credential options
// (lg_credential.options.max_rpm / max_concurrency).
func target(cand routing.Candidate) admit.Target {
	return admit.Target{
		CredentialID:   cand.Credential.ID,
		UpstreamModel:  cand.UpstreamModel,
		MaxRPM:         optionInt(cand.Credential.Options, "max_rpm"),
		MaxConcurrency: optionInt(cand.Credential.Options, "max_concurrency"),
	}
}

func (a *Adapter) limitError(rej *admit.Rejection, protocol string) *gateway.LimitError {
	if a.metrics != nil {
		a.metrics.Counter("litegate_rate_limited_total",
			metrics.Label{Key: "reason", Value: rej.Reason.String()}).Inc()
	}
	return &gateway.LimitError{
		Status:     rej.Status,
		Type:       rej.TypeFor(protocol),
		Message:    rej.Message,
		RetryAfter: rej.RetryAfterSeconds(),
	}
}

// optionInt reads an integer option from a credential's JSON options map.
func optionInt(opts map[string]any, name string) int {
	if opts == nil {
		return 0
	}
	switch v := opts[name].(type) {
	case float64:
		if v > 0 {
			return int(v)
		}
	case int:
		if v > 0 {
			return v
		}
	case int64:
		if v > 0 {
			return int(v)
		}
	case json.Number:
		if n, err := v.Int64(); err == nil && n > 0 {
			return int(n)
		}
	}
	return 0
}

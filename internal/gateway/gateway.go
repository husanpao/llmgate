// Package gateway implements the proxied model endpoints (/v1/chat/completions,
// /v1/messages, /v1/responses, /v1/models): gateway key authentication, the
// protocol-specific error envelope, route selection, upstream calls and SSE
// forwarding. Protocol translation is delegated to internal/protocol.
package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/husanpao/llmgate/internal/alerts"
	"github.com/husanpao/llmgate/internal/auth"
	"github.com/husanpao/llmgate/internal/balance"
	"github.com/husanpao/llmgate/internal/catalog"
	"github.com/husanpao/llmgate/internal/classifier"
	"github.com/husanpao/llmgate/internal/config"
	"github.com/husanpao/llmgate/internal/dashboard"
	"github.com/husanpao/llmgate/internal/health"
	"github.com/husanpao/llmgate/internal/limits"
	"github.com/husanpao/llmgate/internal/live"
	"github.com/husanpao/llmgate/internal/middleware"
	"github.com/husanpao/llmgate/internal/obs/metrics"
	"github.com/husanpao/llmgate/internal/obs/otlp"
	"github.com/husanpao/llmgate/internal/plans"
	"github.com/husanpao/llmgate/internal/platform/secret"
	"github.com/husanpao/llmgate/internal/redact"
	"github.com/husanpao/llmgate/internal/routing"
	"github.com/husanpao/llmgate/internal/session"
	"github.com/husanpao/llmgate/internal/store"
	"github.com/husanpao/llmgate/internal/store/cache"
	"github.com/husanpao/llmgate/internal/store/logs"
)

// Usage is the normalized token accounting shared with the log store
// (lg_usage:usage()).
type Usage struct {
	Input      int
	Output     int
	CacheRead  int
	CacheWrite int
	Reasoning  int
}

// Total is the token count used for usage aggregates.
func (u Usage) Total() int { return u.Input + u.Output + u.CacheRead + u.CacheWrite }

// Map renders the usage for the request log.
func (u Usage) Map() map[string]any {
	return map[string]any{
		"input":       u.Input,
		"output":      u.Output,
		"cache_read":  u.CacheRead,
		"cache_write": u.CacheWrite,
		"reasoning":   u.Reasoning,
	}
}

// AdmitRequest describes one request to the flow-control hook.
type AdmitRequest struct {
	KeyID           string
	UserID          string
	Route           string
	Tags            []string
	EstimatedTokens int
	// Protocol is the client protocol ("openai" | "anthropic" | "responses"),
	// used to pick the error type (insufficient_quota only for openai).
	Protocol string
}

// Admitter is the flow-control integration point (rate limits, budgets and
// concurrency, implemented outside this package). Admit reserves capacity and
// returns a release function that is called exactly once with the final usage.
// A LimitError is rendered with the client protocol's error envelope.
type Admitter interface {
	Admit(ctx context.Context, req AdmitRequest) (release func(usage Usage), err error)
}

// CandidateAdmitter is an optional extension of Admitter: it reserves
// per-upstream capacity (outbound rate, then credential concurrency, like
// lg_router_attempt) right before one candidate attempt. The release function
// returns the concurrency slot; a LimitError means "skip this candidate" while
// others remain, or the client error when it is the last one.
type CandidateAdmitter interface {
	AdmitCandidate(ctx context.Context, req AdmitRequest, cand routing.Candidate) (release func(usage Usage), err error)
}

// LimitError reports a rejected request from the flow-control layer.
type LimitError struct {
	Status     int
	Type       string
	Message    string
	RetryAfter int
}

func (e *LimitError) Error() string { return e.Message }

// Deps are the gateway dependencies.
type Deps struct {
	Config    *config.Resolver
	Auth      *auth.Service
	Keyring   *secret.Keyring
	Routes    *routing.Table
	Logs      *logs.Writer
	Metrics   *metrics.Registry
	Logger    *slog.Logger
	Admitter  Admitter
	Catalog   *catalog.Service
	Limits    *limits.Service
	Plans     *plans.Service
	Balance   *balance.Service
	Live      *live.Hub
	Health    *health.Service
	Alerts    *alerts.Service
	Dashboard *dashboard.Hub
	// Middleware and Redact are wired for route-level request rewriting and
	// redaction; nil disables both.
	Middleware *middleware.Service
	Redact     *redact.Service
	// Cache is the response cache (route option cache_ttl_s); nil disables it.
	Cache *cache.Store
	// OTLP exports one trace per request; nil disables the pipeline.
	OTLP *otlp.Exporter
}

// Handler serves the /v1 endpoints.
type Handler struct {
	cfg      *config.Resolver
	auth     *auth.Service
	keyring  *secret.Keyring
	routes   *routing.Table
	logs     *logs.Writer
	metrics  *metrics.Registry
	log      *slog.Logger
	admitter Admitter
	catalog  *catalog.Service
	limits   *limits.Service
	plans    *plans.Service
	balance  *balance.Service
	live     *live.Hub
	health   *health.Service
	alerts   *alerts.Service
	dash     *dashboard.Hub
	mw       *middleware.Service
	redact   *redact.Service
	cache    *cache.Store
	otlp     *otlp.Exporter
	// classifier answers rule intent conditions (route options classifier /
	// intent_engine); nil only if the handler was built without a config.
	classifier *classifier.Service
	client     *http.Client
	// calls is the Realtime call registry used by the sideband socket.
	calls callRegistry
}

// New builds the handler.
func New(d Deps) *Handler {
	log := d.Logger
	if log == nil {
		log = slog.Default()
	}
	h := &Handler{
		cfg:      d.Config,
		auth:     d.Auth,
		keyring:  d.Keyring,
		routes:   d.Routes,
		logs:     d.Logs,
		metrics:  d.Metrics,
		log:      log,
		admitter: d.Admitter,
		catalog:  d.Catalog,
		limits:   d.Limits,
		plans:    d.Plans,
		balance:  d.Balance,
		live:     d.Live,
		health:   d.Health,
		alerts:   d.Alerts,
		dash:     d.Dashboard,
		mw:       d.Middleware,
		redact:   d.Redact,
		cache:    d.Cache,
		otlp:     d.OTLP,
		client:   newHTTPClient(),
	}
	if d.Config != nil {
		h.classifier = classifier.New(d.Config, h.judgeRoute, h.client)
	}
	return h
}

// ChatCompletions serves POST /v1/chat/completions.
func (h *Handler) ChatCompletions(w http.ResponseWriter, r *http.Request) {
	h.proxy(w, r, FormatOpenAI)
}

// Messages serves POST /v1/messages.
func (h *Handler) Messages(w http.ResponseWriter, r *http.Request) {
	h.proxy(w, r, FormatAnthropic)
}

// Responses serves POST /v1/responses.
func (h *Handler) Responses(w http.ResponseWriter, r *http.Request) {
	h.proxy(w, r, FormatResponses)
}

// requestState accumulates one proxied request for the final log entry.
type requestState struct {
	id        string
	startedAt int64
	format    Format
	stream    bool
	model     string
	route     string
	key       store.APIKey
	tags      []string
	client    string
	source    string
	attempts  []map[string]any
	// attemptsN counts tries for endpoints that do not record attempt lists.
	attemptsN int

	estimatedTokens int

	credential    string
	lastCredName  string
	upstreamModel string
	provider      string
	cost          float64
	usage         Usage
	finishReason  string
	ttftMs        int64
	hasTTFT       bool
	status        int
	errKind       string
	errMessage    string
	// Upstream failure details kept for the request log (error.code /
	// upstream_status / request_id / explain), like lg_llm_explain:log_info/2.
	errCode           any
	errUpstreamStatus int
	errRequestID      string
	errExplain        []map[string]any

	// kind is the request kind ("chat" for the model endpoints, the operation
	// name for /v1 ops); affinity is the session-stickiness outcome and
	// affinityPrev the previous target logged for the next request.
	kind         string
	affinity     string
	affinityPrev map[string]any
	// context is the prompt composition breakdown (chat only).
	context map[string]any

	// session is the conversation identity derived from the request
	// (lg_session); newTurn marks the first request of a user turn.
	session       string
	sessionSource string
	newTurn       bool

	// Response cache state (route option cache_ttl_s): cacheTTL is the resolved
	// TTL in seconds, noCache the client's cache-control opt-out, cacheHit marks
	// a served-from-cache request and savedUSD is what it would have cost.
	cacheTTL int64
	noCache  bool
	cacheHit bool
	savedUSD float64

	// modelRef is the catalog reference of the chosen target, used by the OTLP
	// cost details; traceparent is the client W3C header, if any.
	modelRef    []string
	traceparent string
	otlpSkip    bool

	// rule and routedTo mirror the rule-routing log fields (rule, routed_to);
	// intent is the classifier outcome when a rule needed one.
	rule      int
	ruleMatch bool
	routedTo  string
	intent    map[string]any

	// mwRun is the route's middleware chain; redactReverse maps placeholders to
	// the original values and redaction is the per-request log counters.
	mwRun         *middleware.Run
	redactReverse map[string]string
	redaction     map[string]any

	// Dashboard session stream: dashStarted gates start/delta/end events,
	// sessionPending coalesces token deltas (one frame per 100ms) and
	// sessionNoText stops echoing text once the per-request cap is reached.
	dashStarted    bool
	sessionLastMS  int64
	sessionChars   int
	sessionNoText  bool
	sessionPending strings.Builder
}

func (h *Handler) proxy(w http.ResponseWriter, r *http.Request, f Format) {
	state := &requestState{
		id:        logs.NextID(),
		startedAt: time.Now().UnixMilli(),
		format:    f,
		client:    "other",
		source:    "gateway",
		status:    200,
		kind:      "chat",
	}
	if p, ok := principalOf(r); ok {
		state.source = p.Source
	}
	w.Header().Set("x-request-id", state.id)

	if r.Method != http.MethodPost {
		h.fail(w, state, nil, &APIError{Status: http.StatusMethodNotAllowed,
			Type: "invalid_request_error", Message: "Method not allowed"}, false)
		return
	}
	key, apiErr := h.authenticate(r)
	if apiErr != nil {
		h.fail(w, state, nil, apiErr, false)
		return
	}
	state.key = key
	h.liveStart(state)

	body, apiErr := h.readBody(w, r)
	if apiErr != nil {
		h.fail(w, state, nil, apiErr, false)
		return
	}
	model, _ := body["model"].(string)
	if model == "" {
		h.fail(w, state, body, &APIError{Status: http.StatusBadRequest,
			Type: "invalid_request_error", Message: "Missing field: model"}, false)
		return
	}
	state.model = model
	state.route = model
	state.tags = mergeTags(r.Header.Get("x-litegate-tags"), bodyTags(f, body), key.Tags)
	stripTags(body)
	state.stream = isStream(body)
	// Session identity and turn detection drive rule routing, session affinity
	// and the session summaries (lg_web_llm:call/4 + lg_session).
	if sid, source, ok := session.ID(r.Header, body, key.ID); ok {
		state.session = sid
		state.sessionSource = source
	}
	state.newTurn = session.NewTurn(f.String(), body)

	// Middleware on_request runs on the matched route before routing, like
	// lg_web_llm:call/4; count_tokens and systemone never pass middleware.
	mwRoute := model
	var routeOpts map[string]any
	if rr, _, ok := h.routes.Match(model); ok {
		mwRoute = rr.Name
		routeOpts = rr.Options
	}
	if h.mw != nil {
		run := h.mw.BeginRun(mwRoute, middleware.Context{
			Route: mwRoute, Model: model, Format: f.String(), Stream: state.stream,
			Client: state.client, KeyName: key.Name, Tags: state.tags,
		})
		if h.mw.Has(run, "on_request") {
			res := h.mw.Request(run, body)
			if res.RejectStatus != 0 {
				h.fail(w, state, body, &APIError{Status: res.RejectStatus,
					Type: middlewareErrorType(res.RejectStatus), Message: res.RejectMessage}, state.stream)
				return
			}
			if res.Changed {
				body = res.Body
				if next, ok := body["model"].(string); ok && next != "" {
					model = next
					state.model = next
				}
				state.stream = isStream(body)
			}
		}
		state.mwRun = run
	}

	// Redaction opt-in: scope off / opt_in (key or route option) / all.
	if h.redact != nil && h.redactEnabled(key, routeOpts) {
		engine := h.redact.Engine()
		forward := map[string]string{}
		reverse := map[string]string{}
		stats := redact.NewStats()
		body = h.scanBody(engine, body, forward, reverse, &stats)
		if blocked := stats.BlockedKinds(); len(blocked) > 0 {
			h.fail(w, state, body, &APIError{Status: http.StatusBadRequest,
				Type: "invalid_request_error",
				Message: "Request blocked by the redaction policy (types: " +
					strings.Join(blocked, ", ") + ")"}, state.stream)
			return
		}
		state.redactReverse = reverse
		state.redaction = stats.Summary(engine)
		if state.redaction == nil {
			state.redactReverse = nil
		}
	}

	if f == FormatResponses {
		if prev, ok := body["previous_response_id"].(string); ok && prev != "" {
			h.fail(w, state, body, &APIError{Status: http.StatusBadRequest,
				Type: "invalid_request_error", Message: "Previous response `" + prev + "` not found"}, state.stream)
			return
		}
	}

	res, err := h.routes.Resolve(key, model)
	if err != nil {
		h.fail(w, state, body, routeAPIError(err, model), state.stream)
		return
	}
	state.route = res.Route.Name
	// Response cache opt-in: the route option plus the client's cache-control
	// opt-out (lg_web_llm:no_cache/1 + lg_router:cached/7).
	state.cacheTTL = cacheTTLSeconds(res.Route.Options)
	state.noCache = noCacheRequest(r)
	state.traceparent = r.Header.Get("traceparent")

	facts := routing.RuleFacts{
		Client:      f.String(),
		Tool:        state.client,
		Tags:        state.tags,
		Tokens:      estimateTokens(body),
		Images:      session.HasImages(body),
		Thinking:    session.Thinking(f.String(), body),
		TZOffsetMin: int(h.cfg.Int("timezone_offset_min")),
	}
	if h.classifier != nil {
		facts.Classify = func(intents []string) routing.IntentOutcome {
			classified := h.classifier.Classify(r.Context(), res.Route.Options,
				session.LastUserText(body, 4096), intents)
			state.intent = intentLog(classified)
			return routing.IntentOutcome{Intents: intents, Answer: classified.Answer}
		}
	}
	decision := routing.DecideRule(res.Route, facts)
	if decision.Matched || decision.Intent != nil {
		// Rule 0 means "classification ran but no rule matched", like the
		// reference's rule field.
		state.rule = decision.Index
		state.ruleMatch = true
	}
	state.routedTo = ""
	if decision.Use != "" && decision.Use != res.Route.Name {
		// routed_to is only logged when the "use" route exists and is enabled
		// (lg_router:apply_rule/6).
		if r2, ok := h.routes.Route(decision.Use); ok && r2.Enabled {
			state.routedTo = decision.Use
		}
	}
	candidates, err := h.routes.PlanWithRule(res, decision, int(h.cfg.Int("route_max_attempts")))
	if err != nil {
		h.fail(w, state, body, &APIError{Status: http.StatusInternalServerError,
			Type: "api_error", Message: "Internal server error"}, state.stream)
		return
	}
	// Session stickiness runs after rule routing: a new-turn rule with "use"
	// wins over the previous target (lg_router:sticky/4).
	if !(decision.Use != "" && state.newTurn) {
		mode, _ := res.Route.Options["affinity"].(string)
		var prev *routing.AffinityEntry
		candidates, state.affinity, prev = h.routes.Sticky(
			res.Route.Name, state.session, mode, state.newTurn, candidates)
		if prev != nil {
			state.affinityPrev = map[string]any{
				"credential": prev.Credential, "upstream_model": prev.Model, "cache_read": prev.CacheRead,
			}
		}
	}
	if h.live != nil {
		info := map[string]any{"route": state.route, "model": model}
		if state.ruleMatch {
			info["rule"] = decision.Index
		}
		if decision.Use != "" {
			info["routed_to"] = decision.Use
		}
		h.live.Decision(state.id, info)
	}
	if len(candidates) == 0 {
		h.fail(w, state, body, noTargetError(), state.stream)
		return
	}

	release, apiErr := h.admit(r.Context(), state, res.Route.Name, body)
	if apiErr != nil {
		h.fail(w, state, body, apiErr, state.stream)
		return
	}
	defer func() { release(state.usage) }()

	if key.MaxTokens != nil {
		clampMaxTokens(f, body, *key.MaxTokens)
	}

	clientHeaders := anthropicClientHeaders{
		Version: r.Header.Get("anthropic-version"),
		Beta:    r.Header.Get("anthropic-beta"),
	}
	h.dashStart(state)
	if state.stream {
		h.streamProxy(w, r, state, body, candidates, clientHeaders)
		return
	}
	h.syncProxy(w, r, state, body, candidates, clientHeaders)
}

func (h *Handler) admit(ctx context.Context, st *requestState, route string, body map[string]any) (func(Usage), *APIError) {
	if h.admitter == nil {
		return func(Usage) {}, nil
	}
	userID := ""
	if st.key.UserID != nil {
		userID = *st.key.UserID
	}
	st.estimatedTokens = estimateTokens(body)
	release, err := h.admitter.Admit(ctx, AdmitRequest{
		KeyID:           st.key.ID,
		UserID:          userID,
		Route:           route,
		Tags:            st.tags,
		EstimatedTokens: st.estimatedTokens,
		Protocol:        st.format.String(),
	})
	if err != nil {
		var le *LimitError
		if errors.As(err, &le) {
			return nil, &APIError{Status: le.Status, Type: le.Type, Message: le.Message, RetryAfter: le.RetryAfter}
		}
		h.log.Error("admission failed", "error", err)
		return nil, &APIError{Status: http.StatusInternalServerError, Type: "api_error",
			Message: "Internal server error"}
	}
	if release == nil {
		release = func(Usage) {}
	}
	return release, nil
}

// admitCandidate reserves per-candidate capacity when the admitter supports it.
// The returned release is never nil.
func (h *Handler) admitCandidate(ctx context.Context, st *requestState, cand routing.Candidate) (func(Usage), *APIError) {
	ca, ok := h.admitter.(CandidateAdmitter)
	if h.admitter == nil || !ok {
		return func(Usage) {}, nil
	}
	userID := ""
	if st.key.UserID != nil {
		userID = *st.key.UserID
	}
	release, err := ca.AdmitCandidate(ctx, AdmitRequest{
		KeyID:           st.key.ID,
		UserID:          userID,
		Route:           st.route,
		Tags:            st.tags,
		EstimatedTokens: st.estimatedTokens,
		Protocol:        st.format.String(),
	}, cand)
	if err != nil {
		var le *LimitError
		if errors.As(err, &le) {
			return nil, &APIError{Status: le.Status, Type: le.Type, Message: le.Message, RetryAfter: le.RetryAfter}
		}
		h.log.Error("candidate admission failed", "error", err)
		return nil, &APIError{Status: http.StatusInternalServerError, Type: "api_error",
			Message: "Internal server error"}
	}
	if release == nil {
		release = func(Usage) {}
	}
	return release, nil
}

// busyAttempt records a locally rejected candidate (no upstream call).
func busyAttempt(cand routing.Candidate, apiErr *APIError) map[string]any {
	return map[string]any{
		"route":          cand.Route,
		"credential":     cand.Credential.ID,
		"upstream_model": cand.UpstreamModel,
		"started_at":     time.Now().UnixMilli(),
		"duration_ms":    0,
		"ok":             false,
		"busy":           true,
		"kind":           "rate_limit",
		"status":         apiErr.Status,
	}
}

// attempt runs one candidate and reports the outcome. The caller decides whether
// to fall back based on err.
func (h *Handler) attemptSync(ctx context.Context, f Format, body map[string]any, cand routing.Candidate,
	clientHeaders anthropicClientHeaders, st *requestState) (int, []byte, string, *upstreamError, *APIError) {

	req, apiErr := h.prepare(f, body, cand, false, clientHeaders)
	if apiErr != nil {
		return 0, nil, "", nil, apiErr
	}
	timeout := time.Duration(h.cfg.Int("upstream_timeout_ms")) * time.Millisecond
	started := time.Now().UnixMilli()
	h.liveAttemptStart(st, cand)
	status, respBody, err := h.doJSON(ctx, req, timeout)
	info := attemptInfo(cand, status, err, time.Now().UnixMilli()-started, true)
	h.liveAttemptEnd(st, info)
	st.attempts = append(st.attempts, info)
	if cand.Credential.Provider != nil {
		st.provider = *cand.Credential.Provider
	}
	if err != nil {
		return status, nil, "", err, nil
	}
	if status < 200 || status >= 300 {
		upErr := classifyHTTP(status, respBody)
		upErr.SameProtocol = sameProtocol(f, cand.Credential)
		return status, nil, "", upErr, nil
	}
	out, shape, apiErr := convertResponse(f, cand, body, respBody, time.Now().Unix())
	if apiErr != nil {
		return status, nil, "", nil, apiErr
	}
	return status, out, shape, nil, nil
}

// syncProxy runs the non-streaming attempt loop with fallbacks and the
// whole-round retry for busy upstreams.
func (h *Handler) syncProxy(w http.ResponseWriter, r *http.Request, st *requestState,
	body map[string]any, cands []routing.Candidate, clientHeaders anthropicClientHeaders) {

	rounds := int(h.cfg.Int("patience_rounds"))
	wait := time.Duration(h.cfg.Int("patience_ms")) * time.Millisecond

	// Response cache lookup (lg_router:cached/7): only when the route enabled a
	// TTL and the client did not opt out. A hit never touches the upstream.
	cacheKeyStr := ""
	var cacheTTL time.Duration
	if h.cache != nil && st.cacheTTL > 0 && !st.noCache {
		cacheKeyStr = cacheKey(st.route, cacheKindChat, st.format.String(), body)
		if cacheKeyStr != "" {
			cacheTTL = time.Duration(st.cacheTTL) * time.Second
			if entry, ok := h.cache.Get(cacheKeyStr); ok {
				h.cacheMetric(st.route, "hit")
				h.serveCacheHit(w, st, body, entry)
				return
			}
			h.cacheMetric(st.route, "miss")
		}
	}

	var lastErr *upstreamError
	for round := 0; ; round++ {
		busy := true
		for i, cand := range cands {
			release, apiErr := h.admitCandidate(r.Context(), st, cand)
			if apiErr != nil {
				st.attempts = append(st.attempts, busyAttempt(cand, apiErr))
				lastErr = &upstreamError{Kind: "rate_limit", Status: apiErr.Status,
					Message: apiErr.Message, RetryAfterMs: int64(apiErr.RetryAfter) * 1000}
				h.log.Warn("route target throttled locally", "route", st.route,
					"credential", cand.Credential.ID, "model", cand.UpstreamModel,
					"reason", apiErr.Type, "remaining", len(cands)-i-1)
				if i < len(cands)-1 {
					continue
				}
				break
			}
			// Keep the attempted target on the state: the log's credential /
			// upstream_model and the failure explain host use it (lg_router_attempt).
			st.credential = cand.Credential.ID
			st.upstreamModel = cand.UpstreamModel
			status, out, shape, upErr, apiErr := h.attemptSync(r.Context(), st.format, body, cand, clientHeaders, st)
			release(st.usage)
			if apiErr != nil {
				h.fail(w, st, body, apiErr, false)
				return
			}
			if upErr == nil {
				st.credential = cand.Credential.ID
				st.upstreamModel = cand.UpstreamModel
				st.modelRef = cand.ModelRef
				st.usage = usageOf(shape, out)
				st.finishReason = finishReasonOf(shape, out)
				h.settle(nil, cand)
				st.status = status
				text := responseText(shape, out)
				if cacheKeyStr != "" && cacheableFinish(st.finishReason) {
					h.cache.Put(cacheKeyStr, cacheTTL, cache.Entry{
						Body:          append([]byte(nil), out...),
						Cost:          h.costOf(st),
						Credential:    st.credential,
						UpstreamModel: st.upstreamModel,
						FinishReason:  st.finishReason,
						Status:        status,
						Text:          text,
					})
				}
				h.playgroundHeaders(w, st)
				h.writeBody(w, redact.RestoreJSON(out, st.redactReverse), status)
				h.record(st, body, text)
				return
			}
			lastErr = upErr
			h.settle(upErr, cand)
			h.log.Warn("route target failed", "route", st.route, "credential", cand.Credential.ID,
				"model", cand.UpstreamModel, "kind", upErr.Kind, "remaining", len(cands)-i-1)
			if !upErr.Retryable && upErr.Kind != "auth" {
				busy = false
				break
			}
		}
		if lastErr != nil && !busyKind(lastErr.Kind) {
			busy = false
		}
		if !busy || round >= rounds || wait <= 0 || lastErr == nil {
			break
		}
		select {
		case <-r.Context().Done():
			h.fail(w, st, body, &APIError{Status: 499, Type: "api_error",
				Message: "Client closed the connection before the upstream replied"}, false)
			return
		case <-time.After(wait):
		}
	}
	apiErr := toAPIError(st.format, lastErr.SameProtocol, lastErr)
	h.fail(w, st, body, apiErr, false)
}

func sameProtocol(f Format, cred store.Credential) bool {
	return (f == FormatOpenAI && cred.Protocol == "openai") ||
		(f == FormatAnthropic && cred.Protocol == "anthropic")
}

func busyKind(kind string) bool {
	switch kind {
	case "server", "timeout", "network", "rate_limit":
		return true
	}
	return false
}

// settle updates the cooldown table and health counters after one attempt.
func (h *Handler) settle(err *upstreamError, cand routing.Candidate) {
	cd := h.routes.Cooldown()
	outcome := "ok"
	message := ""
	if err != nil {
		outcome = err.Kind
		message = err.Message
	}
	if h.health != nil {
		h.health.Record(health.Target{Credential: cand.Credential.ID, Model: cand.UpstreamModel},
			outcome, 0, message)
	}
	if h.alerts != nil {
		h.alerts.TargetResult(cand.Credential.ID, cand.UpstreamModel, outcome, message)
	}
	if err == nil {
		cd.Succeeded(cand.Credential.ID, cand.UpstreamModel)
		if h.plans != nil {
			h.plans.Touched(cand.Credential.ID)
		}
		if h.balance != nil {
			h.balance.Touched(cand.Credential.ID)
		}
		return
	}
	base := h.cfg.Int("route_cooldown_ms")
	cd.Mark(cand.Credential.ID, cand.UpstreamModel, err.Kind, base, err.RetryAfterMs)
	switch err.Kind {
	case "quota":
		if h.plans != nil {
			h.plans.Exhausted(cand.Credential.ID)
		}
	case "credit":
		if h.plans != nil {
			h.plans.Exhausted(cand.Credential.ID)
		}
		if h.balance != nil {
			h.balance.Exhausted(cand.Credential.ID)
		}
	case "rate_limit":
		if h.plans != nil {
			h.plans.QuotaError(cand.Credential.ID)
		}
	}
}

func attemptInfo(cand routing.Candidate, status int, err *upstreamError, duration int64, ok bool) map[string]any {
	info := map[string]any{
		"route":          cand.Route,
		"credential":     cand.Credential.ID,
		"upstream_model": cand.UpstreamModel,
		"started_at":     time.Now().UnixMilli() - duration,
		"duration_ms":    duration,
	}
	if ok && err == nil {
		info["ok"] = true
		return info
	}
	info["ok"] = false
	if err != nil {
		info["kind"] = err.Kind
		info["message"] = err.Message
	} else if status != 0 {
		info["kind"] = "bad_response"
	}
	return info
}

// fail records the request and writes the client error envelope.
// liveStart registers the in-flight request for the console.
func (h *Handler) liveStart(st *requestState) {
	if h.live == nil {
		return
	}
	user := ""
	if st.key.UserID != nil {
		user = *st.key.UserID
	}
	h.live.RequestStart(st.id, map[string]any{
		"route": st.route, "model": st.model, "client": st.client,
		"key_id": st.key.ID, "key_name": st.key.Name, "user_id": user,
	})
}

// dashStart registers the in-flight request for the dashboard's active-stream
// card and opens its real-time session stream; the matching Observe and end
// event happen in record on every exit path.
func (h *Handler) dashStart(st *requestState) {
	if h.dash == nil {
		return
	}
	user := ""
	if st.key.UserID != nil {
		user = *st.key.UserID
	}
	st.dashStarted = true
	h.dash.Begin(dashboard.Active{
		ID: st.id, UserID: user, Model: st.model, Route: st.route,
		Key: st.keyLabel(), UpstreamModel: st.upstreamModel, Stream: st.stream,
	})
	h.dash.Session(dashboard.SessionEvent{
		Kind: dashboard.SessionStart, RequestID: st.id, UserID: user,
		Model: st.model, Route: st.route, Key: st.keyLabel(), Stream: st.stream,
		UpstreamModel: st.upstreamModel, At: st.startedAt,
	})
}

func (h *Handler) dashObserve(st *requestState) {
	if h.dash == nil {
		return
	}
	user := ""
	if st.key.UserID != nil {
		user = *st.key.UserID
	}
	now := time.Now().UnixMilli()
	if st.dashStarted {
		h.flushSessionDelta(st, now)
		// Streaming upstreams may omit the usage chunk; keep the estimate the
		// delta frames already showed instead of overwriting it with 0.
		output := st.usage.Output
		if output == 0 {
			output = int(estimatedOutputTokens(st.sessionChars))
		}
		h.dash.Session(dashboard.SessionEvent{
			Kind: dashboard.SessionEnd, RequestID: st.id, UserID: user,
			Model: st.model, Route: st.route, Key: st.keyLabel(), Stream: st.stream,
			UpstreamModel: st.upstreamModel, Credential: st.credentialLabel(),
			Status: st.status, TTFTMs: st.ttftMs, Tokens: int64(output),
			InputTokens: int64(st.usage.Input), OutputTokens: int64(st.usage.Output),
			ElapsedMs: now - st.startedAt, CostUSD: st.cost, At: now,
			ErrorKind: st.errKind, ErrorMessage: st.errMessage,
		})
	}
	h.dash.Observe(dashboard.Request{
		ID: st.id, UserID: user, Route: st.route, Model: st.model,
		UpstreamModel: st.upstreamModel, Key: st.keyLabel(),
		Status: st.status, Stream: st.stream,
		DurationMs: now - st.startedAt,
		Input:      st.usage.Input, Output: st.usage.Output,
		CacheRead: st.usage.CacheRead, CacheWrite: st.usage.CacheWrite,
		CacheHit: st.cacheHit, TTFTMs: st.ttftMs,
		Cost: st.cost, At: now,
	})
}

// keyLabel names the API key in dashboard frames without exposing its secret.
func (st *requestState) keyLabel() string {
	if st.key.Name != "" {
		return st.key.Name
	}
	return st.key.ID
}

// credentialLabel names the answering target for admin session frames.
func (st *requestState) credentialLabel() string {
	if st.lastCredName != "" {
		return st.lastCredName
	}
	return st.credential
}

// Session delta coalescing: at most one frame per 100ms per request and at
// most dashboardTextLimit runes of generated text over the request lifetime.
const (
	dashboardDeltaIntervalMS = 100
	dashboardTextLimit       = 4096
)

// dashDelta queues generated text for the session stream. Called from the
// relay loop only when the hub has subscribers.
func (h *Handler) dashDelta(st *requestState, text string) {
	if h.dash == nil || !st.dashStarted || text == "" || st.sessionNoText {
		return
	}
	text = clipRunes(text, dashboardTextLimit-st.sessionChars)
	if text == "" {
		st.sessionNoText = true
		return
	}
	st.sessionPending.WriteString(text)
	st.sessionChars += utf8.RuneCountInString(text)
	if st.sessionChars >= dashboardTextLimit {
		st.sessionNoText = true
	}
	now := time.Now().UnixMilli()
	if now-st.sessionLastMS < dashboardDeltaIntervalMS {
		return
	}
	h.flushSessionDelta(st, now)
}

// flushSessionDelta publishes the buffered text as one delta event.
func (h *Handler) flushSessionDelta(st *requestState, now int64) {
	if h.dash == nil || !st.dashStarted || st.sessionPending.Len() == 0 {
		return
	}
	text := st.sessionPending.String()
	st.sessionPending.Reset()
	st.sessionLastMS = now
	user := ""
	if st.key.UserID != nil {
		user = *st.key.UserID
	}
	h.dash.Session(dashboard.SessionEvent{
		Kind: dashboard.SessionDelta, RequestID: st.id, UserID: user,
		Model: st.model, Route: st.route, Key: st.keyLabel(), Stream: true,
		UpstreamModel: st.upstreamModel, Credential: st.credentialLabel(),
		Status: st.status, ElapsedMs: now - st.startedAt,
		Tokens: estimatedOutputTokens(st.sessionChars), Delta: text, At: now,
	})
}

// estimatedOutputTokens approximates output tokens from the rune count of the
// streamed text (ceil(chars/4)); it is the fallback when usage is missing.
func estimatedOutputTokens(chars int) int64 {
	if chars <= 0 {
		return 0
	}
	return int64((chars + 3) / 4)
}

// sessionDeltaText extracts generated text from the client frames produced for
// one upstream event. It understands OpenAI chat deltas, Anthropic
// content_block_delta frames and Responses API "delta" strings, including raw
// SSE frames. Denied/thinking content is ignored.
func sessionDeltaText(frames [][]byte) string {
	var b strings.Builder
	for _, frame := range frames {
		for _, payload := range ssePayloads(frame) {
			var doc struct {
				Choices []struct {
					Delta struct {
						Content string `json:"content"`
					} `json:"delta"`
				} `json:"choices"`
				Delta json.RawMessage `json:"delta"`
			}
			if json.Unmarshal(payload, &doc) != nil {
				continue
			}
			for _, c := range doc.Choices {
				b.WriteString(c.Delta.Content)
			}
			if len(doc.Delta) == 0 {
				continue
			}
			switch doc.Delta[0] {
			case '"':
				var s string
				if json.Unmarshal(doc.Delta, &s) == nil {
					b.WriteString(s)
				}
			case '{':
				var d struct {
					Text string `json:"text"`
				}
				if json.Unmarshal(doc.Delta, &d) == nil {
					b.WriteString(d.Text)
				}
			}
		}
	}
	return b.String()
}

// ssePayloads returns the data payloads of an SSE frame, or the frame itself
// when it is a bare JSON body.
func ssePayloads(frame []byte) [][]byte {
	if !bytes.Contains(frame, []byte("data:")) {
		return [][]byte{frame}
	}
	out := make([][]byte, 0, 1)
	for _, line := range strings.Split(string(frame), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "" || data == "[DONE]" {
			continue
		}
		out = append(out, []byte(data))
	}
	return out
}

// clipRunes truncates s to limit runes.
func clipRunes(s string, limit int) string {
	if limit <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= limit {
		return s
	}
	return string(r[:limit])
}

func (h *Handler) liveAttemptStart(st *requestState, cand routing.Candidate) {
	if h.live == nil {
		return
	}
	h.live.AttemptStart(st.id, map[string]any{
		"route": cand.Route, "credential": cand.Credential.ID,
		"credential_name": cand.Credential.Name, "upstream_model": cand.UpstreamModel,
	})
	st.lastCredName = cand.Credential.Name
}

func (h *Handler) liveAttemptEnd(st *requestState, info map[string]any) {
	if h.live == nil {
		return
	}
	h.live.AttemptEnd(st.id, info)
}

// middlewareErrorType maps a rejection status to the protocol error type
// (lg_web_llm_error:response/3).
func middlewareErrorType(status int) string {
	switch {
	case status == 401:
		return "authentication_error"
	case status == 403:
		return "permission_error"
	case status == 429:
		return "rate_limit_error"
	case status >= 500:
		return "api_error"
	}
	return "invalid_request_error"
}

// redactEnabled reports whether redaction applies to this request.
func (h *Handler) redactEnabled(key store.APIKey, routeOpts map[string]any) bool {
	switch h.redact.Engine().Scope {
	case "off":
		return false
	case "all":
		return true
	}
	if v, ok := key.Options["redact"].(bool); ok && v {
		return true
	}
	if v, ok := routeOpts["redact"].(bool); ok && v {
		return true
	}
	return false
}

// restoreFrames replaces placeholders in client-facing SSE frames.
func (st *requestState) restoreFrames(frames [][]byte) [][]byte {
	if len(st.redactReverse) == 0 || len(frames) == 0 {
		return frames
	}
	for i, frame := range frames {
		frames[i] = redact.RestoreJSON(frame, st.redactReverse)
	}
	return frames
}

// scanBody runs the redaction pass, passing the body through unchanged if the
// engine panics.
func (h *Handler) scanBody(engine *redact.Engine, body map[string]any,
	forward, reverse map[string]string, stats *redact.Stats) (out map[string]any) {

	defer func() {
		if r := recover(); r != nil {
			h.log.Error("redaction pass failed", "error", r)
			if h.alerts != nil {
				h.alerts.RedactFailure("error", "rules")
			}
			out = body
		}
	}()
	if scrubbed, ok := engine.ScanValue(body, forward, reverse, stats).(map[string]any); ok {
		return scrubbed
	}
	return body
}

// budgetAlerts feeds the budget event after a priced request
// (lg_budget:add/3 → lg_alert:budget/4).
func (h *Handler) budgetAlerts(st *requestState) {
	if h.alerts == nil || h.limits == nil || st.cost <= 0 || !h.alerts.HasRules("budget") {
		return
	}
	scopes := []limits.Scope{{Type: "key", KeyID: st.key.ID}}
	if st.key.UserID != nil && *st.key.UserID != "" {
		scopes = append(scopes, limits.Scope{Type: "user", UserID: *st.key.UserID})
	}
	for _, tag := range st.tags {
		scopes = append(scopes, limits.Scope{Type: "tag", Tag: tag})
	}
	for _, scope := range scopes {
		status, ok, err := h.limits.BudgetStatus(scope)
		if err != nil || !ok {
			continue
		}
		max, _ := asFloat(status["max_usd"])
		inner, _ := status["status"].(map[string]any)
		spent, _ := asFloat(inner["spent_usd"])
		resets, _ := asInt(inner["resets_at"])
		period, _ := status["period"].(string)
		scopeMap, _ := status["scope"].(map[string]any)
		h.alerts.Budget(scopeMap, period, spent, max, int64(resets))
	}
}

func asFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case json.Number:
		n, err := x.Float64()
		return n, err == nil
	default:
		return 0, false
	}
}

// finishLive publishes request_end and books the spend against budgets.
func (h *Handler) finishLive(st *requestState) {
	if h.limits != nil && st.cost > 0 {
		user := ""
		if st.key.UserID != nil {
			user = *st.key.UserID
		}
		h.limits.Spend().Add(time.Now().UnixMilli(), st.key.ID, user, st.tags, st.cost)
		h.budgetAlerts(st)
	}
	if h.live == nil {
		return
	}
	user := ""
	if st.key.UserID != nil {
		user = *st.key.UserID
	}
	info := map[string]any{
		"route": st.route, "client": st.client, "key_name": st.key.Name,
		"key_id": st.key.ID, "user_id": user, "status": st.status,
		"attempts": len(st.attempts), "usage": st.usage.Map(), "cost": st.cost,
		"duration_ms": time.Now().UnixMilli() - st.startedAt,
	}
	if st.errMessage != "" {
		info["error"] = map[string]any{"kind": st.errKind, "message": st.errMessage}
	}
	if st.hasTTFT {
		info["ttft_ms"] = st.ttftMs
	}
	info["narrative"] = st.narrative()
	h.live.RequestEnd(st.id, info)
}

// narrative renders the Chinese live-view story of the last request
// (lg_live:info/1 narrative).
func (st *requestState) narrative() []map[string]any {
	out := []map[string]any{{
		"text": "客户端 " + st.client + " 请求了 " + st.route, "tone": "info",
	}}
	if st.status >= 400 && st.errMessage != "" {
		who := st.lastCredName
		if who == "" {
			who = st.credential
		}
		upstream := st.upstreamModel
		if upstream == "" {
			upstream = st.model
		}
		out = append(out, map[string]any{
			"text": who + "（" + upstream + "）拒绝了请求，客户端收到 " +
				itoa(st.status) + "：" + st.errMessage,
			"tone": "error",
		})
	}
	return out
}

func (h *Handler) fail(w http.ResponseWriter, st *requestState, body map[string]any, e *APIError, stream bool) {
	st.status = e.Status
	st.errKind = e.Type
	st.errMessage = e.Message
	st.errCode = e.VendorCode
	st.errUpstreamStatus = e.UpstreamStatus
	st.errRequestID = e.RequestID
	st.errExplain = h.explainNotes(st, e.ExplainKey)
	h.record(st, body, "")
	if e.RetryAfter > 0 {
		w.Header().Set("Retry-After", itoa(e.RetryAfter))
	}
	h.playgroundHeaders(w, st)
	w.Header().Set("content-type", "application/json")
	w.WriteHeader(e.Status)
	_, _ = w.Write(renderError(st.format, e))
}

// explainNotes renders the log explain note of one failure (lg_llm_explain:notes/2
// stored as {key, args}); network notes carry the credential's upstream host.
func (h *Handler) explainNotes(st *requestState, key string) []map[string]any {
	if key == "" {
		return nil
	}
	args := map[string]any{}
	if st.credential != "" && h.routes != nil {
		if cred, ok := h.routes.Credential(st.credential); ok {
			if host := urlHost(cred.BaseURL); host != "" {
				args["host"] = host
			}
		}
	}
	return []map[string]any{{"key": key, "args": args}}
}

func urlHost(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Host
}

func (h *Handler) writeBody(w http.ResponseWriter, body []byte, status int) {
	w.Header().Set("content-type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

// record stores the request log and increments the Prometheus series.
func (h *Handler) record(st *requestState, body map[string]any, text string) {
	st.cost = h.costOf(st)
	if st.kind == "chat" && body != nil {
		st.context = contextBreakdown(st.format, body)
	}
	h.rememberAffinity(st)
	doc := h.logDoc(st)
	messages := h.messages(st, body, text)
	if h.logs != nil {
		h.logs.Record(&logs.Entry{ID: st.id, Log: doc, Messages: messages})
	}
	h.finishLive(st)
	h.dashObserve(st)
	h.exportOTLP(st, doc, messages)
	if h.metrics == nil {
		return
	}
	format := st.format.String()
	labels := []metrics.Label{{Key: "route", Value: st.route}, {Key: "format", Value: format}}
	statusLabels := append(append([]metrics.Label{}, labels...), metrics.Label{Key: "status", Value: itoa(st.status)})
	h.metrics.Counter("litegate_requests_total", statusLabels...).Inc()
	h.metrics.Histogram("litegate_request_duration_seconds", labels...).Observe(time.Now().UnixMilli() - st.startedAt)
	if st.hasTTFT {
		h.metrics.Histogram("litegate_ttft_seconds", labels...).Observe(st.ttftMs)
	}
	if st.usage.Input > 0 {
		h.metrics.Counter("litegate_tokens_total",
			append(append([]metrics.Label{}, labels...), metrics.Label{Key: "type", Value: "input"})...).Add(int64(st.usage.Input))
	}
	if st.usage.Output > 0 {
		h.metrics.Counter("litegate_tokens_total",
			append(append([]metrics.Label{}, labels...), metrics.Label{Key: "type", Value: "output"})...).Add(int64(st.usage.Output))
	}
}

// rememberAffinity records the target that answered a chat request successfully
// (lg_router_attempt:remember/2).
func (h *Handler) rememberAffinity(st *requestState) {
	if h.routes == nil || st.session == "" || st.credential == "" || st.cacheHit ||
		st.status >= 400 || st.errMessage != "" {
		return
	}
	h.routes.AffinityPut(st.route, st.session, st.credential, st.upstreamModel, int64(st.usage.CacheRead))
}

// exportOTLP submits the finished request to the trace exporter
// (lg_web_llm_log:record/6 → lg_otlp:submit/3). Export failures stay inside the
// exporter and never change the client response.
func (h *Handler) exportOTLP(st *requestState, doc, messages map[string]any) {
	if h.otlp == nil || st.otlpSkip {
		return
	}
	out := make(map[string]any, len(doc)+4)
	for k, v := range doc {
		out[k] = v
	}
	if st.key.Name != "" {
		out["key_name"] = st.key.Name
	}
	if len(st.modelRef) == 2 {
		out["model_ref"] = st.modelRef
	}
	if st.ruleMatch {
		out["rule"] = st.rule
	}
	if st.routedTo != "" {
		out["routed_to"] = st.routedTo
	}
	h.otlp.Submit(out, messages, otlp.Extra{
		StartedAt:   st.startedAt,
		Traceparent: st.traceparent,
	})
}

// costOf prices one request from the catalog (lg_usage:cost/2).
func (h *Handler) costOf(st *requestState) float64 {
	if h.catalog == nil || st.provider == "" || st.upstreamModel == "" {
		return 0
	}
	price, ok, err := h.catalog.Pricing(st.provider, st.upstreamModel)
	if err != nil || !ok {
		return 0
	}
	u := st.usage
	return (float64(u.Input)*price.Input + float64(u.Output)*price.Output +
		float64(u.CacheRead)*price.CacheRead + float64(u.CacheWrite)*price.CacheWrite) / 1e6
}

func (h *Handler) logDoc(st *requestState) map[string]any {
	doc := map[string]any{
		"id":          st.id,
		"format":      st.format.String(),
		"stream":      st.stream,
		"status":      st.status,
		"source":      st.source,
		"route":       st.route,
		"model":       st.model,
		"key_id":      st.key.ID,
		"attempts":    len(st.attempts),
		"duration_ms": time.Now().UnixMilli() - st.startedAt,
		"usage":       st.usage.Map(),
		"cost":        st.cost,
		"client":      st.client,
	}
	if st.key.UserID != nil {
		doc["user_id"] = *st.key.UserID
	}
	if st.session != "" {
		doc["session"] = st.session
		doc["session_source"] = st.sessionSource
	}
	if st.ruleMatch {
		doc["rule"] = st.rule
	}
	if st.routedTo != "" {
		doc["routed_to"] = st.routedTo
	}
	if st.intent != nil {
		doc["intent"] = st.intent
	}
	if st.affinity != "" {
		doc["affinity"] = st.affinity
	}
	if st.affinityPrev != nil {
		doc["affinity_prev"] = st.affinityPrev
	}
	if st.context != nil {
		doc["context"] = st.context
	}
	if st.newTurn {
		doc["new_turn"] = true
	}
	if st.credential != "" {
		doc["credential"] = st.credential
		doc["upstream_model"] = st.upstreamModel
	}
	if st.finishReason != "" {
		doc["finish_reason"] = st.finishReason
	}
	if len(st.tags) > 0 {
		doc["tags"] = st.tags
	}
	if len(st.attempts) > 0 {
		doc["attempt_list"] = st.attempts
	}
	if st.redaction != nil {
		doc["redaction"] = st.redaction
	}
	if st.hasTTFT {
		doc["ttft_ms"] = st.ttftMs
	}
	if st.cacheHit {
		doc["cache_hit"] = true
		doc["saved_usd"] = st.savedUSD
	}
	if st.errMessage != "" {
		errObj := map[string]any{"kind": st.errKind, "message": st.errMessage}
		if st.errCode != nil {
			errObj["code"] = st.errCode
		}
		if st.errUpstreamStatus != 0 {
			errObj["upstream_status"] = st.errUpstreamStatus
		}
		if st.errRequestID != "" {
			errObj["request_id"] = st.errRequestID
		}
		if len(st.errExplain) > 0 {
			errObj["explain"] = st.errExplain
		}
		doc["error"] = errObj
	}
	return doc
}

// messages records the conversation when record_messages is enabled.
func (h *Handler) messages(st *requestState, body map[string]any, text string) map[string]any {
	if body == nil {
		return nil
	}
	request := map[string]any{}
	switch st.format {
	case FormatAnthropic:
		request["system"] = body["system"]
		request["messages"] = body["messages"]
	case FormatResponses:
		request["messages"] = []any{map[string]any{"role": "user", "content": body["input"]}}
	default:
		request["system"] = body["system"]
		request["messages"] = body["messages"]
	}
	return map[string]any{"request": request, "response": text}
}

// authenticate resolves the gateway key from Authorization or x-api-key.
func (h *Handler) authenticate(r *http.Request) (store.APIKey, *APIError) {
	if p, ok := principalOf(r); ok {
		return p.Key, nil
	}
	key := ""
	if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") || strings.HasPrefix(h, "bearer ") {
		key = strings.TrimSpace(h[len("Bearer "):])
	}
	if key == "" {
		key = r.Header.Get("x-api-key")
	}
	if key == "" {
		return store.APIKey{}, authError("missing")
	}
	k, err := h.auth.AuthenticateKey(key)
	if err != nil {
		kind := "invalid"
		var ae *auth.Error
		if errors.As(err, &ae) {
			kind = string(ae.Kind) + ":" + ae.Field
		}
		switch {
		case strings.HasSuffix(kind, ":disabled"):
			return store.APIKey{}, authError("disabled")
		case strings.HasSuffix(kind, ":expired"):
			return store.APIKey{}, authError("expired")
		default:
			return store.APIKey{}, authError("invalid")
		}
	}
	return k, nil
}

// readBody reads and decodes a JSON object body bounded by max_body_bytes.
func (h *Handler) readBody(w http.ResponseWriter, r *http.Request) (map[string]any, *APIError) {
	max := h.cfg.Int("max_body_bytes")
	limited := io.LimitReader(r.Body, max+1)
	data, err := io.ReadAll(limited)
	if err != nil {
		return nil, &APIError{Status: http.StatusBadRequest, Type: "invalid_request_error",
			Message: "Request body must be a JSON object"}
	}
	if int64(len(data)) > max {
		return nil, &APIError{Status: http.StatusRequestEntityTooLarge, Type: "invalid_request_error",
			Message: "Request body too large"}
	}
	body, ok := decodeObject(data)
	if !ok {
		return nil, &APIError{Status: http.StatusBadRequest, Type: "invalid_request_error",
			Message: "Request body must be a JSON object"}
	}
	return body, nil
}

// ---------------------------------------------------------------- helpers ----

func decodeObject(data []byte) (map[string]any, bool) {
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, false
	}
	obj, ok := v.(map[string]any)
	return obj, ok
}

func mustEncode(v any) []byte {
	out, err := encodeJSON(v)
	if err != nil {
		return []byte("{}")
	}
	return out
}

func isStream(body map[string]any) bool {
	v, _ := body["stream"].(bool)
	return v
}

// clampMaxTokens enforces the key's per-request output cap
// (lg_router:clamp_max_tokens/3).
func clampMaxTokens(f Format, body map[string]any, cap int64) {
	field := "max_tokens"
	switch f {
	case FormatResponses:
		field = "max_output_tokens"
	case FormatOpenAI:
		if _, ok := body["max_completion_tokens"]; ok {
			field = "max_completion_tokens"
		}
	}
	if n, ok := asInt(body[field]); ok {
		if int64(n) > cap {
			body[field] = cap
		}
		return
	}
	body[field] = cap
}

// defaultMaxTokens is the max_tokens injected into a native Anthropic request
// when the client omits it: the catalog output limit capped at 16384, else 4096
// (lg_router:default_max_tokens/1).
func (h *Handler) defaultMaxTokens(cand routing.Candidate) int64 {
	if len(cand.ModelRef) == 2 && h.catalog != nil {
		if info, ok, err := h.catalog.Model(cand.ModelRef[0], cand.ModelRef[1]); err == nil && ok {
			if lim, ok := info["limit"].(map[string]any); ok {
				if n, ok := asInt(lim["output"]); ok && n > 0 {
					if n > 16384 {
						n = 16384
					}
					return int64(n)
				}
			}
		}
	}
	return 4096
}

func asInt(v any) (int, bool) {
	switch x := v.(type) {
	case json.Number:
		n, err := x.Int64()
		if err != nil {
			return 0, false
		}
		return int(n), true
	case int:
		return x, true
	case int64:
		return int(x), true
	case float64:
		return int(x), true
	default:
		return 0, false
	}
}

// bodyTags reads metadata.tags (Anthropic metadata has no tags field).
func bodyTags(f Format, body map[string]any) []string {
	if f == FormatAnthropic {
		return nil
	}
	meta, ok := body["metadata"].(map[string]any)
	if !ok {
		return nil
	}
	switch tags := meta["tags"].(type) {
	case string:
		return strings.Split(tags, ",")
	case []any:
		out := make([]string, 0, len(tags))
		for _, v := range tags {
			if s, ok := v.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func stripTags(body map[string]any) {
	meta, ok := body["metadata"].(map[string]any)
	if !ok {
		return
	}
	delete(meta, "tags")
	if len(meta) == 0 {
		delete(body, "metadata")
	}
}

// mergeTags normalizes the three tag sources and keeps the first eight.
func mergeTags(header string, body []string, keyTags []string) []string {
	all := make([]string, 0, len(body)+len(keyTags)+2)
	if header != "" {
		all = append(all, strings.Split(header, ",")...)
	}
	all = append(all, body...)
	all = append(all, keyTags...)
	seen := map[string]bool{}
	out := make([]string, 0, len(all))
	for _, raw := range all {
		tag := strings.TrimSpace(raw)
		if tag == "" || len(tag) > 64 || seen[tag] || !validTag(tag) {
			continue
		}
		seen[tag] = true
		out = append(out, tag)
		if len(out) == 8 {
			break
		}
	}
	return out
}

func validTag(t string) bool {
	for _, c := range t {
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9':
		case c == '_' || c == '.' || c == ':' || c == '/' || c == '-':
		default:
			return false
		}
	}
	return true
}

// estimateTokens is a coarse prompt estimate for admission control: four bytes
// per token over the message payload.
func estimateTokens(body map[string]any) int {
	data := mustEncode(body)
	return len(data) / 4
}

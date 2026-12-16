package gateway

import (
	"bytes"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/husanpao/llmgate/internal/middleware"
	"github.com/husanpao/llmgate/internal/redact"
	"github.com/husanpao/llmgate/internal/routing"
	"github.com/husanpao/llmgate/internal/store/cache"
	"github.com/husanpao/llmgate/internal/store/logs"
)

// Ops serves the non-chat /v1 endpoints by proxying them to the selected
// upstream: embeddings, images, speech, systemone and the remaining paths under
// /v1 (lg_router:embeddings/images/speech/systemone). count_tokens is proxied to
// Anthropic-protocol targets and estimated locally when none is available.
func (h *Handler) Ops(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	state := &requestState{
		id:        logs.NextID(),
		startedAt: time.Now().UnixMilli(),
		format:    FormatOpenAI,
		client:    "other",
		source:    "gateway",
		status:    200,
	}
	if p, ok := principalOf(r); ok {
		state.source = p.Source
	}
	if path == "/v1/messages/count_tokens" {
		state.format = FormatAnthropic
		// count_tokens is not logged nor exported (lg_web_llm_log:record/6).
		state.otlpSkip = true
	}
	state.traceparent = r.Header.Get("traceparent")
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
	state.tags = mergeTags(r.Header.Get("x-litegate-tags"), nil, key.Tags)
	stripTags(body)
	h.dashStart(state)
	op := opForPath(path)

	// Middleware on_request applies to every chat kind; count_tokens and
	// systemone skip it (lg_web_llm:call/4).
	mwRoute := model
	var routeOpts map[string]any
	if rr, _, ok := h.routes.Match(model); ok {
		mwRoute = rr.Name
		routeOpts = rr.Options
	}
	if h.mw != nil && op != "count_tokens" && op != "systemone" {
		run := h.mw.BeginRun(mwRoute, middleware.Context{
			Route: mwRoute, Model: model, Format: state.format.String(),
			Client: state.client, KeyName: key.Name, Tags: state.tags,
		})
		if h.mw.Has(run, "on_request") {
			res := h.mw.Request(run, body)
			if res.RejectStatus != 0 {
				h.fail(w, state, body, &APIError{Status: res.RejectStatus,
					Type: middlewareErrorType(res.RejectStatus), Message: res.RejectMessage}, false)
				return
			}
			if res.Changed {
				body = res.Body
				if next, ok := body["model"].(string); ok && next != "" {
					model = next
					state.model = next
				}
			}
		}
		state.mwRun = run
	}

	// Redaction covers chat and count_tokens; other kinds never redact.
	if h.redact != nil && op == "count_tokens" && h.redactEnabled(key, routeOpts) {
		engine := h.redact.Engine()
		reverse := map[string]string{}
		stats := redact.NewStats()
		body = h.scanBody(engine, body, map[string]string{}, reverse, &stats)
		if blocked := stats.BlockedKinds(); len(blocked) > 0 {
			h.fail(w, state, body, &APIError{Status: http.StatusBadRequest,
				Type: "invalid_request_error",
				Message: "Request blocked by the redaction policy (types: " +
					strings.Join(blocked, ", ") + ")"}, false)
			return
		}
		state.redactReverse = reverse
		state.redaction = stats.Summary(engine)
		if state.redaction == nil {
			state.redactReverse = nil
		}
	}

	res, err := h.routes.Resolve(key, model)
	if err != nil {
		h.fail(w, state, body, routeAPIError(err, model), false)
		return
	}
	state.route = res.Route.Name
	state.cacheTTL = cacheTTLSeconds(res.Route.Options)
	state.noCache = noCacheRequest(r)
	strategy, _ := res.Route.Options["strategy"].(string)
	candidates, err := h.routes.Plan(res, int(h.cfg.Int("route_max_attempts")), strategy)
	if err != nil {
		h.fail(w, state, body, &APIError{Status: http.StatusInternalServerError,
			Type: "api_error", Message: "Internal server error"}, false)
		return
	}
	if len(candidates) == 0 {
		h.fail(w, state, body, noTargetError(), false)
		return
	}

	release, apiErr := h.admit(r.Context(), state, res.Route.Name, body)
	if apiErr != nil {
		h.fail(w, state, body, apiErr, false)
		return
	}
	defer func() { release(state.usage) }()

	wantProtocol := "openai"
	if op == "count_tokens" {
		wantProtocol = "anthropic"
	}
	filtered := make([]routing.Candidate, 0, len(candidates))
	for _, cand := range candidates {
		if cand.Credential.Protocol == wantProtocol {
			filtered = append(filtered, cand)
		}
	}
	if op == "count_tokens" && len(filtered) == 0 {
		// No Anthropic target: estimate locally (lg_router:count_tokens).
		tokens := estimateCountTokens(body)
		w.Header().Set("x-litegate-estimated", "true")
		writeJSONBody(w, http.StatusOK, map[string]any{"input_tokens": tokens})
		state.usage = Usage{Input: 0}
		h.record(state, body, "")
		return
	}
	if len(filtered) == 0 {
		h.fail(w, state, body, unsupportedError(op), false)
		return
	}

	// Embeddings share the response cache with chat (lg_router:embeddings
	// passes cache => embeddings); other operations never cache.
	cacheKeyStr := ""
	var cacheTTL time.Duration
	if h.cache != nil && op == cacheKindEmbeddings && state.cacheTTL > 0 && !state.noCache {
		cacheKeyStr = cacheKey(state.route, cacheKindEmbeddings, "openai", body)
		if cacheKeyStr != "" {
			cacheTTL = time.Duration(state.cacheTTL) * time.Second
			if entry, ok := h.cache.Get(cacheKeyStr); ok {
				h.cacheMetric(state.route, "hit")
				h.serveCacheHit(w, state, body, entry)
				return
			}
			h.cacheMetric(state.route, "miss")
		}
	}

	upstreamPath := opsPath(op, path)
	imageFormat := "url"
	if v, ok := body["response_format"].(string); ok && v == "b64_json" {
		imageFormat = "base64"
	}
	var lastErr *upstreamError
	for i, cand := range filtered {
		reqBody := cloneBody(body)
		reqBody["model"] = cand.UpstreamModel
		candPath := upstreamPath
		minimax := op == "images" && mediaAPI(cand) == "minimax"
		if minimax {
			reqBody = minimaxImageRequest(body, cand.UpstreamModel)
			candPath = "/image_generation"
		}
		status, respBody, contentType, upErr := h.postRaw(r, cand, op, candPath, reqBody, state.format)
		state.attemptsN++
		if upErr == nil && status >= 200 && status < 300 && minimax {
			respBody, contentType, upErr = minimaxImageResponse(respBody, imageFormat)
			if upErr != nil {
				status = upErr.Status
			}
		}
		if upErr != nil {
			lastErr = upErr
			h.settle(upErr, cand)
			if !upErr.Retryable && upErr.Kind != "auth" {
				break
			}
			if i < len(filtered)-1 {
				continue
			}
			break
		}
		if status >= 200 && status < 300 {
			state.credential = cand.Credential.ID
			state.lastCredName = cand.Credential.Name
			state.upstreamModel = cand.UpstreamModel
			state.modelRef = cand.ModelRef
			state.status = status
			h.settle(nil, cand)
			if cacheKeyStr != "" {
				h.cache.Put(cacheKeyStr, cacheTTL, cache.Entry{
					Body:          append([]byte(nil), respBody...),
					Cost:          h.costOf(state),
					Credential:    state.credential,
					UpstreamModel: state.upstreamModel,
					Status:        status,
				})
			}
			if contentType != "" {
				w.Header().Set("content-type", contentType)
			}
			h.playgroundHeaders(w, state)
			w.WriteHeader(status)
			if len(respBody) > 0 {
				_, _ = w.Write(redact.RestoreJSON(respBody, state.redactReverse))
			}
			h.record(state, body, "")
			return
		}
		upErr = classifyHTTP(status, respBody)
		upErr.SameProtocol = state.format == FormatOpenAI && cand.Credential.Protocol == "openai"
		lastErr = upErr
		h.settle(upErr, cand)
		if !upErr.Retryable && upErr.Kind != "auth" {
			break
		}
	}
	if lastErr == nil {
		lastErr = &upstreamError{Kind: "server", Status: http.StatusBadGateway,
			Message: "Upstream request failed"}
	}
	apiErr = toAPIError(state.format, lastErr.SameProtocol, lastErr)
	h.fail(w, state, body, apiErr, false)
}

func opForPath(path string) string {
	switch path {
	case "/v1/embeddings":
		return "embeddings"
	case "/v1/images/generations":
		return "images"
	case "/v1/audio/speech":
		return "speech"
	case "/v1/systemone":
		return "systemone"
	case "/v1/messages/count_tokens":
		return "count_tokens"
	}
	return "passthrough"
}

// opsPath maps an operation to the path appended to the credential base URL.
func opsPath(op, requestPath string) string {
	switch op {
	case "embeddings":
		return "/embeddings"
	case "images":
		return "/images/generations"
	case "speech":
		return "/audio/speech"
	case "systemone":
		return "/systemone"
	case "count_tokens":
		return "/count_tokens"
	default:
		// Unknown /v1 paths keep their own path, so upstream answers the 404.
		if strings.HasPrefix(requestPath, "/v1/") {
			return strings.TrimPrefix(requestPath, "/v1")
		}
		return requestPath
	}
}

// postRaw sends one candidate attempt for a raw operation.
func (h *Handler) postRaw(r *http.Request, cand routing.Candidate, op, path string, body map[string]any,
	clientFormat Format) (int, []byte, string, *upstreamError) {

	apiKey, err := h.credentialKey(cand.Credential)
	if err != nil {
		return 0, nil, "", &upstreamError{Kind: "internal", Status: 500,
			Message: "Credential key is not readable"}
	}
	base := strings.TrimSuffix(cand.Credential.BaseURL, "/")
	url := base + path
	if op == "count_tokens" {
		url = endpoint("anthropic", base) + "/count_tokens"
	} else if strings.HasSuffix(base, "/v1") && strings.HasPrefix(path, "/v1/") {
		url = base + strings.TrimPrefix(path, "/v1")
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return 0, nil, "", &upstreamError{Kind: "internal", Status: 500, Message: "Request encoding failed"}
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return 0, nil, "", &upstreamError{Kind: "network", Status: http.StatusBadGateway,
			Message: err.Error(), Retryable: true}
	}
	headers := authHeaders(cand.Credential, apiKey, clientFormat, anthropicClientHeaders{
		Version: r.Header.Get("anthropic-version"),
		Beta:    r.Header.Get("anthropic-beta"),
	})
	for _, hv := range headers {
		req.Header.Set(hv[0], hv[1])
	}
	timeout := time.Duration(h.cfg.Int("upstream_timeout_ms")) * time.Millisecond
	client := h.client
	if timeout > 0 {
		client = &http.Client{Timeout: timeout}
	}
	resp, err := client.Do(req)
	if err != nil {
		if r.Context().Err() != nil {
			return 0, nil, "", &upstreamError{Kind: "client_closed", Status: 499,
				Message: "Client closed the connection before the upstream replied"}
		}
		return 0, nil, "", netError(err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, nil, "", badResponseError("Upstream response read failed: " + err.Error())
	}
	contentType := resp.Header.Get("content-type")
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return resp.StatusCode, data, contentType, nil
	}
	upErr := classifyHTTP(resp.StatusCode, data)
	upErr.RequestID = resp.Header.Get("x-request-id")
	return resp.StatusCode, data, contentType, upErr
}

// estimateCountTokens is lg_tokens:estimate/2: every text character is grouped
// into four-byte tokens plus the four-token message overhead.
func estimateCountTokens(body map[string]any) int64 {
	var b strings.Builder
	if system, ok := body["system"].(string); ok {
		b.WriteString(system)
	}
	messages, _ := body["messages"].([]any)
	for _, item := range messages {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		b.WriteString(contentTextOf(m["content"]))
	}
	n := int64(len(b.String()))
	return (n+3)/4 + 4
}

func contentTextOf(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case []any:
		var b strings.Builder
		for _, item := range x {
			block, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if text, ok := block["text"].(string); ok {
				b.WriteString(text)
			}
		}
		return b.String()
	}
	return ""
}

// writeJSONBody writes one JSON document with sorted keys.
func writeJSONBody(w http.ResponseWriter, status int, body map[string]any) {
	data, err := encodeJSON(body)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("content-type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(data)
}

// mediaAPI selects the media dialect from the credential options (lg_media).
func mediaAPI(cand routing.Candidate) string {
	if v, ok := cand.Credential.Options["media_api"].(string); ok && v == "minimax" {
		return "minimax"
	}
	return "openai"
}

// minimaxImageRequest converts an OpenAI image request to MiniMax's dialect.
func minimaxImageRequest(body map[string]any, model string) map[string]any {
	format := "url"
	if v, ok := body["response_format"].(string); ok && v == "b64_json" {
		format = "base64"
	}
	n := any(1)
	if v, ok := body["n"]; ok && v != nil {
		n = v
	}
	prompt := ""
	if v, ok := body["prompt"].(string); ok {
		prompt = v
	}
	out := map[string]any{
		"model": model, "prompt": prompt, "n": n,
		"aspect_ratio": aspectRatio(body["size"]), "response_format": format,
	}
	return out
}

// aspectRatio maps an OpenAI size to the closest MiniMax aspect ratio.
func aspectRatio(size any) string {
	s, ok := size.(string)
	if !ok {
		return "1:1"
	}
	parts := strings.Split(strings.ToLower(s), "x")
	if len(parts) != 2 {
		return "1:1"
	}
	w, errW := strconv.Atoi(strings.TrimSpace(parts[0]))
	h, errH := strconv.Atoi(strings.TrimSpace(parts[1]))
	if errW != nil || errH != nil || w <= 0 || h <= 0 {
		return "1:1"
	}
	ratio := float64(w) / float64(h)
	best := "1:1"
	bestDelta := 1.0
	for _, item := range []struct {
		name  string
		ratio float64
	}{
		{"1:1", 1}, {"16:9", 16.0 / 9}, {"4:3", 4.0 / 3}, {"3:2", 1.5},
		{"2:3", 2.0 / 3}, {"3:4", 0.75}, {"9:16", 9.0 / 16}, {"21:9", 21.0 / 9},
	} {
		delta := math.Abs(item.ratio - ratio)
		if delta < bestDelta {
			best, bestDelta = item.name, delta
		}
	}
	return best
}

// minimaxImageResponse converts MiniMax's reply to the OpenAI shape and maps
// the business error carried inside a 200 response.
func minimaxImageResponse(data []byte, format string) ([]byte, string, *upstreamError) {
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, "", badResponseError("Upstream response is not valid JSON")
	}
	if base, ok := doc["base_resp"].(map[string]any); ok {
		if code, ok := asInt(base["status_code"]); ok && code != 0 {
			msg, _ := base["status_msg"].(string)
			upErr := minimaxError(code, msg)
			return nil, "", upErr
		}
	}
	inner, _ := doc["data"].(map[string]any)
	items := []any{}
	if format == "base64" {
		for _, raw := range asList(inner["image_base64"]) {
			items = append(items, map[string]any{"b64_json": raw})
		}
	} else {
		for _, raw := range asList(inner["image_urls"]) {
			items = append(items, map[string]any{"url": raw})
		}
	}
	out, err := encodeJSON(map[string]any{
		"created": time.Now().Unix(),
		"data":    items,
	})
	if err != nil {
		return nil, "", badResponseError("Upstream response encoding failed")
	}
	return out, "application/json", nil
}

// minimaxError maps a MiniMax business code to an upstream error
// (lg_media:minimax_error/2).
func minimaxError(code int, message string) *upstreamError {
	status := http.StatusBadGateway
	switch code {
	case 1004:
		status = http.StatusUnauthorized
	case 1008:
		status = http.StatusPaymentRequired
	case 1002, 1039, 2056:
		status = http.StatusTooManyRequests
	case 2013, 1026:
		status = http.StatusBadRequest
	}
	raw, _ := json.Marshal(map[string]any{"error": map[string]any{"message": message, "code": code}})
	return classifyHTTP(status, raw)
}

func asList(v any) []any {
	list, _ := v.([]any)
	return list
}

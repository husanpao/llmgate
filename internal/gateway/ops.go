package gateway

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/husanpao/llmgate/internal/routing"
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
		status:    200,
	}
	if path == "/v1/messages/count_tokens" {
		state.format = FormatAnthropic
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
	state.tags = mergeTags(r.Header.Get("x-litegate-tags"), nil, key.Tags)
	stripTags(body)

	res, err := h.routes.Resolve(key, model)
	if err != nil {
		h.fail(w, state, body, routeAPIError(err, model), false)
		return
	}
	state.route = res.Route.Name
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

	op := opForPath(path)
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

	upstreamPath := opsPath(op, path)
	var lastErr *upstreamError
	for i, cand := range filtered {
		reqBody := cloneBody(body)
		reqBody["model"] = cand.UpstreamModel
		status, respBody, contentType, upErr := h.postRaw(r, cand, op, upstreamPath, reqBody, state.format)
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
			state.upstreamModel = cand.UpstreamModel
			state.status = status
			h.settle(nil, cand)
			if contentType != "" {
				w.Header().Set("content-type", contentType)
			}
			w.WriteHeader(status)
			if len(respBody) > 0 {
				_, _ = w.Write(respBody)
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

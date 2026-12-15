package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/websocket"

	"github.com/husanpao/llmgate/internal/routing"
	"github.com/husanpao/llmgate/internal/store"
	"github.com/husanpao/llmgate/internal/store/logs"
)

// Realtime (OpenAI WebRTC): POST /v1/live creates a call by proxying the SDP
// offer to an upstream that serves the Realtime API, and GET /v1/live/{callId}
// is the sideband WebSocket relay (lg_web_realtime.erl, lg_provider:live/2).

const callTTL = time.Hour

type callRef struct {
	keyID      string
	credential string
	base       string
	expires    int64
}

type callRegistry struct {
	mu    sync.Mutex
	calls map[string]callRef
}

func (c *callRegistry) put(id string, ref callRef, now int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.calls == nil {
		c.calls = map[string]callRef{}
	}
	ref.expires = now + int64(callTTL/time.Millisecond)
	for k, v := range c.calls {
		if v.expires <= now {
			delete(c.calls, k)
		}
	}
	c.calls[id] = ref
}

func (c *callRegistry) get(id string, now int64) (callRef, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	ref, ok := c.calls[id]
	if !ok || ref.expires <= now {
		return callRef{}, false
	}
	return ref, true
}

// LiveCreate serves POST /v1/live.
func (h *Handler) LiveCreate(w http.ResponseWriter, r *http.Request) {
	st := &requestState{
		id:        logs.NextID(),
		startedAt: time.Now().UnixMilli(),
		format:    FormatOpenAI,
		client:    "other",
		source:    "gateway",
		stream:    true,
		status:    200,
	}
	w.Header().Set("x-request-id", st.id)
	if r.Method != http.MethodPost {
		h.fail(w, st, nil, &APIError{Status: http.StatusMethodNotAllowed,
			Type: "invalid_request_error", Message: "Method not allowed"}, false)
		return
	}
	key, apiErr := h.authenticate(r)
	if apiErr != nil {
		// lg_web_realtime always answers auth failures with "Invalid API key",
		// including a missing header.
		apiErr.Message = "Invalid API key"
		h.fail(w, st, nil, apiErr, false)
		return
	}
	st.key = key
	h.liveStart(st)

	raw, apiErr := h.readRaw(w, r)
	if apiErr != nil {
		h.fail(w, st, nil, apiErr, false)
		return
	}
	session, apiErr := parseLiveSession(r.Header.Get("Content-Type"), raw)
	if apiErr != nil {
		h.fail(w, st, nil, apiErr, false)
		return
	}
	model, _ := session["model"].(string)
	if model == "" {
		h.fail(w, st, session, &APIError{Status: http.StatusBadRequest,
			Type: "invalid_request_error", Message: "Missing field: model"}, false)
		return
	}
	st.model = model
	st.route = model

	res, err := h.routes.Resolve(key, model)
	if err != nil {
		// lg_web_realtime:error_type/1 maps every non-5xx/non-429 failure to
		// invalid_request_error, unlike the chat endpoints.
		apiErr := routeAPIError(err, model)
		apiErr.Type = "invalid_request_error"
		h.fail(w, st, session, apiErr, false)
		return
	}
	st.route = res.Route.Name
	cands, err := h.routes.Plan(res, int(h.cfg.Int("route_max_attempts")), "")
	if err != nil {
		h.fail(w, st, session, &APIError{Status: http.StatusInternalServerError,
			Type: "api_error", Message: "Internal server error"}, false)
		return
	}
	cands = nativeCandidates(cands)
	if len(cands) == 0 {
		h.fail(w, st, session, unsupportedError("live"), false)
		return
	}

	var lastErr *upstreamError
	for _, cand := range cands {
		status, body, headers, upErr := h.liveAttempt(r.Context(), cand, raw,
			r.Header.Get("Content-Type"))
		if upErr != nil {
			lastErr = upErr
			continue
		}
		callID, ok := callIDFromLocation(headers.Get("location"))
		if !ok {
			lastErr = &upstreamError{Kind: "server", Status: 502,
				Message: "Unexpected upstream response: missing Location header", Retryable: true}
			continue
		}
		st.credential = cand.Credential.ID
		st.lastCredName = cand.Credential.Name
		st.upstreamModel = cand.UpstreamModel
		st.status = status
		h.calls.put(callID, callRef{keyID: key.ID, credential: cand.Credential.ID,
			base: realtimeBase(cand.Credential)}, time.Now().UnixMilli())
		h.record(st, session, "")
		ct := headers.Get("content-type")
		if ct == "" {
			ct = "application/sdp"
		}
		w.Header().Set("content-type", ct)
		w.Header().Set("location", "/v1/live/"+callID)
		h.playgroundHeaders(w, st)
		w.WriteHeader(status)
		_, _ = w.Write(body)
		return
	}
	var apiErrOut *APIError
	if lastErr == nil {
		apiErrOut = noTargetError()
	} else {
		apiErrOut = toAPIError(FormatOpenAI, false, lastErr)
	}
	h.fail(w, st, session, apiErrOut, false)
}

// LiveSideband serves GET /v1/live/{callId}: a WebSocket relay to the upstream
// Realtime sideband of the same call.
func (h *Handler) LiveSideband(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		websocketError(w, http.StatusMethodNotAllowed, "invalid_request_error", "Method not allowed")
		return
	}
	key, apiErr := h.authenticate(r)
	if apiErr != nil {
		websocketError(w, apiErr.Status, "authentication_error", "Invalid API key")
		return
	}
	callID := strings.TrimPrefix(r.URL.Path, "/v1/live/")
	ref, ok := h.calls.get(callID, time.Now().UnixMilli())
	if !ok || ref.keyID != key.ID {
		websocketError(w, http.StatusNotFound, "not_found_error", "Realtime call not found")
		return
	}
	websocket.Handler(func(ws *websocket.Conn) {
		h.relaySideband(ws, ref, r)
	}).ServeHTTP(w, r)
}

// relaySideband opens the upstream sideband socket and pumps frames both ways.
func (h *Handler) relaySideband(ws *websocket.Conn, ref callRef, r *http.Request) {
	cred, ok := h.routes.Credential(ref.credential)
	if !ok {
		_ = ws.Close()
		return
	}
	apiKey, err := h.credentialKey(cred)
	if err != nil {
		_ = ws.Close()
		return
	}
	target := realtimeBase(cred) + "/live/" + url.PathEscape(strings.TrimPrefix(r.URL.Path, "/v1/live/"))
	target = wsScheme(target)
	cfg, err := websocket.NewConfig(target, "http://"+r.Host)
	if err != nil {
		_ = ws.Close()
		return
	}
	cfg.Header = http.Header{}
	if apiKey != "" {
		if cred.Protocol == "anthropic" {
			cfg.Header.Set("x-api-key", apiKey)
		} else {
			cfg.Header.Set("authorization", "Bearer "+apiKey)
		}
	}
	for _, kv := range cred.Headers {
		cfg.Header.Set(kv[0], kv[1])
	}
	up, err := websocket.DialConfig(cfg)
	if err != nil {
		_ = ws.Close()
		return
	}
	defer up.Close()
	defer ws.Close()

	done := make(chan struct{}, 2)
	pump := func(from, to *websocket.Conn) {
		for {
			var payload []byte
			if err := websocket.Message.Receive(from, &payload); err != nil {
				break
			}
			var out any = payload
			if isText(payload) {
				out = string(payload)
			}
			if err := websocket.Message.Send(to, out); err != nil {
				break
			}
		}
		done <- struct{}{}
	}
	go pump(ws, up)
	go pump(up, ws)
	<-done
}

func isText(b []byte) bool {
	for _, c := range b {
		if c < 0x20 && c != '\t' && c != '\n' && c != '\r' {
			return false
		}
	}
	return json.Valid(b) || strings.HasPrefix(strings.TrimSpace(string(b)), "{")
}

func wsScheme(base string) string {
	switch {
	case strings.HasPrefix(base, "https://"):
		return "wss://" + strings.TrimPrefix(base, "https://")
	case strings.HasPrefix(base, "http://"):
		return "ws://" + strings.TrimPrefix(base, "http://")
	default:
		return base
	}
}

func websocketError(w http.ResponseWriter, status int, typ, msg string) {
	WriteError(w, status, typ, msg)
}

// realtimeBase mirrors lg_provider:realtime_base/1.
func realtimeBase(cred store.Credential) string {
	base := cred.BaseURL
	if v, ok := cred.Options["live_base_url"].(string); ok && v != "" {
		base = v
	}
	return strings.TrimRight(base, "/")
}

// nativeCandidates keeps only credentials explicitly enabled for the Realtime
// API (lg_router:native_targets/2).
func nativeCandidates(cands []routing.Candidate) []routing.Candidate {
	out := make([]routing.Candidate, 0, len(cands))
	for _, cand := range cands {
		v, _ := cand.Credential.Options["responses_api"].(bool)
		if cand.Credential.Protocol == "openai" && v {
			out = append(out, cand)
		}
	}
	return out
}

// readRaw reads the request body without JSON decoding.
func (h *Handler) readRaw(w http.ResponseWriter, r *http.Request) ([]byte, *APIError) {
	limit := h.cfg.Int("max_body_bytes")
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil {
		return nil, &APIError{Status: http.StatusRequestEntityTooLarge,
			Type: "invalid_request_error", Message: "Request body too large"}
	}
	return data, nil
}

// parseLiveSession extracts the `session` multipart field and requires a model
// (lg_web_realtime:session/2).
func parseLiveSession(contentType string, raw []byte) (map[string]any, *APIError) {
	mediaType, params, err := mime.ParseMediaType(contentType)
	if err != nil || mediaType != "multipart/form-data" || params["boundary"] == "" {
		return nil, &APIError{Status: http.StatusBadRequest, Type: "invalid_request_error",
			Message: "Content-Type must be multipart/form-data"}
	}
	reader := multipart.NewReader(bytes.NewReader(raw), params["boundary"])
	var sessionJSON []byte
	for {
		part, err := reader.NextPart()
		if err != nil {
			break
		}
		if part.FormName() == "session" {
			sessionJSON, _ = io.ReadAll(part)
			break
		}
	}
	if sessionJSON == nil {
		return nil, &APIError{Status: http.StatusBadRequest, Type: "invalid_request_error",
			Message: "Missing multipart field: session"}
	}
	var session map[string]any
	if err := json.Unmarshal(sessionJSON, &session); err != nil {
		return nil, &APIError{Status: http.StatusBadRequest, Type: "invalid_request_error",
			Message: "Invalid session JSON"}
	}
	return session, nil
}

var liveModelPattern = regexp.MustCompile(`"model"[ \t]*:[ \t]*"[^"]+"`)

// rewriteLiveModel replaces the model inside the session JSON without touching
// the SDP (lg_provider:rewrite_live_model/2).
func rewriteLiveModel(raw []byte, model string) []byte {
	return liveModelPattern.ReplaceAll(raw, []byte(`"model":"`+model+`"`))
}

// liveAttempt posts the offer to {live_base}/live with the credential.
func (h *Handler) liveAttempt(ctx context.Context, cand routing.Candidate, raw []byte,
	contentType string) (int, []byte, http.Header, *upstreamError) {

	apiKey, err := h.credentialKey(cand.Credential)
	if err != nil {
		return 0, nil, nil, &upstreamError{Kind: "internal", Status: 500,
			Message: "Credential key is not readable"}
	}
	target := realtimeBase(cand.Credential) + "/live"
	body := rewriteLiveModel(raw, cand.UpstreamModel)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return 0, nil, nil, &upstreamError{Kind: "internal", Status: 500, Message: err.Error()}
	}
	for _, kv := range authHeaders(cand.Credential, apiKey, FormatOpenAI, anthropicClientHeaders{}) {
		req.Header.Set(kv[0], kv[1])
	}
	req.Header.Set("content-type", contentType)
	req.Header.Set("accept", "application/sdp")

	client := &http.Client{Timeout: time.Duration(h.cfg.Int("upstream_timeout_ms")) * time.Millisecond}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, nil, &upstreamError{Kind: "network", Status: 502,
			Message: "Upstream connection failed: " + err.Error(), Retryable: true}
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 400 {
		classified := classifyHTTP(resp.StatusCode, out)
		return resp.StatusCode, out, resp.Header, classified
	}
	return resp.StatusCode, out, resp.Header, nil
}

// callIDFromLocation picks the Realtime call id out of a Location header
// (lg_provider:call_id/1).
func callIDFromLocation(location string) (string, bool) {
	if location == "" {
		return "", false
	}
	if i := strings.IndexByte(location, '?'); i >= 0 {
		location = location[:i]
	}
	for _, seg := range strings.Split(location, "/") {
		if strings.HasPrefix(seg, "rtc_") && len(seg) > 4 {
			return seg, true
		}
		if isUUID(seg) {
			return seg, true
		}
	}
	return "", false
}

func isUUID(seg string) bool {
	if len(seg) != 36 {
		return false
	}
	for i, c := range seg {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if c != '-' {
				return false
			}
			continue
		}
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

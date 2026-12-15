package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/husanpao/llmgate/internal/store/logs"
)

// TestResponsesCrossProtocolErrorKeepsCodeInMessageOnly mirrors the golden
// /v1/responses upstream error: the vendor code stays in the explained message
// but the Responses envelope carries code/param as null.
func TestResponsesCrossProtocolErrorKeepsCodeInMessageOnly(t *testing.T) {
	env := newTestEnv(t)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("content-type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"code":400,"message":"'temperature' must be in [0.0, 2.0]","param":"temperature","type":"invalid_request_error"}}`))
	}))
	defer up.Close()
	env.addRoute(t, "gpt-test", "openai", up.URL, "up-model", nil)

	resp, body := env.post(t, "/v1/responses", map[string]any{
		"model": "gpt-test", "input": "hi", "temperature": 5,
	}, nil)
	if resp.StatusCode != 400 {
		t.Fatalf("status %d body %s", resp.StatusCode, body)
	}
	var obj map[string]any
	if err := json.Unmarshal(body, &obj); err != nil {
		t.Fatal(err)
	}
	errObj, _ := obj["error"].(map[string]any)
	if errObj["message"] != "upstream: 'temperature' must be in [0.0, 2.0] (HTTP 400, code 400)" {
		t.Fatalf("message: %s", body)
	}
	if errObj["code"] != nil || errObj["param"] != nil {
		t.Fatalf("responses envelope must not expose code/param: %s", body)
	}
	if errObj["type"] != "invalid_request_error" {
		t.Fatalf("type: %s", body)
	}
}

// TestAnthropicSameProtocolErrorBody proves a same-protocol Anthropic 4xx keeps
// the upstream body (which has no vendor code), so the message stays clean.
func TestAnthropicSameProtocolErrorBody(t *testing.T) {
	env := newTestEnv(t)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("content-type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"message":"'temperature' must be in [0.0, 2.0]","type":"invalid_request_error"},"type":"error"}`))
	}))
	defer up.Close()
	env.addRoute(t, "claude-test", "anthropic", up.URL, "up-model", nil)

	resp, body := env.post(t, "/v1/messages", map[string]any{
		"model": "claude-test", "max_tokens": 16, "temperature": 5,
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
	}, map[string]string{"anthropic-version": "2023-06-01"})
	if resp.StatusCode != 400 {
		t.Fatalf("status %d body %s", resp.StatusCode, body)
	}
	var obj map[string]any
	if err := json.Unmarshal(body, &obj); err != nil {
		t.Fatal(err)
	}
	errObj, _ := obj["error"].(map[string]any)
	if errObj["message"] != "upstream: 'temperature' must be in [0.0, 2.0] (HTTP 400)" {
		t.Fatalf("message: %s", body)
	}
	if _, ok := errObj["code"]; ok {
		t.Fatalf("anthropic error must not carry code: %s", body)
	}
}

// TestRuleRoutesAnthropicClientToUseRoute follows the golden route options:
// rules switch an Anthropic client to the native Anthropic route before the
// route's own OpenAI target.
func TestRuleRoutesAnthropicClientToUseRoute(t *testing.T) {
	env := newTestEnv(t)
	var openAIHit, anthropicHit bool
	openaiUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		openAIHit = true
		w.Header().Set("content-type", "application/json")
		_, _ = w.Write([]byte(`{"id":"x","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"openai"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
	}))
	defer openaiUp.Close()
	anthropicUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		anthropicHit = true
		w.Header().Set("content-type", "application/json")
		_, _ = w.Write([]byte(`{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"text","text":"anthropic"}],"model":"up-model","stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`))
	}))
	defer anthropicUp.Close()

	env.addRoute(t, "qwen4-35b-a3b", "openai", openaiUp.URL, "up-model", nil)
	env.addRoute(t, "qwen4-35b-a3b-anthropic", "anthropic", anthropicUp.URL, "up-model", nil)
	if _, err := env.routes.Update("qwen4-35b-a3b", map[string]any{
		"options": map[string]any{"rules": []any{
			map[string]any{"use": "qwen4-35b-a3b-anthropic", "when": map[string]any{"client": []any{"anthropic"}}},
		}},
	}); err != nil {
		t.Fatalf("update route: %v", err)
	}
	_, body := env.post(t, "/v1/messages", map[string]any{
		"model": "qwen4-35b-a3b", "max_tokens": 16,
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
	}, map[string]string{"anthropic-version": "2023-06-01"})
	if !anthropicHit || openAIHit {
		t.Fatalf("rule must route to the anthropic target (anthropic=%v openai=%v): %s",
			anthropicHit, openAIHit, body)
	}
}

// TestRulePlanKeepsFallbackWhenUsedRouteCannotServe checks a matched use rule
// whose route is missing falls back to the matched route's own plan.
func TestRulePlanKeepsFallbackWhenUsedRouteCannotServe(t *testing.T) {
	env := newTestEnv(t)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("content-type", "application/json")
		_, _ = w.Write([]byte(`{"id":"x","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
	}))
	defer up.Close()
	env.addRoute(t, "r1", "openai", up.URL, "up-model", nil)
	if _, err := env.routes.Update("r1", map[string]any{
		"options": map[string]any{"rules": []any{
			map[string]any{"use": "missing-route", "when": map[string]any{"client": []any{"openai"}}},
		}},
	}); err != nil {
		t.Fatalf("update route: %v", err)
	}
	resp, body := env.post(t, "/v1/chat/completions", map[string]any{
		"model": "r1", "messages": []any{map[string]any{"role": "user", "content": "hi"}},
	}, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
}

// TestSessionsFromDerivedIDs proves chat requests get a derived session, the
// log carries it and /api/sessions paginates with a cursor.
func TestSessionsFromDerivedIDs(t *testing.T) {
	env := newTestEnv(t)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("content-type", "application/json")
		_, _ = w.Write([]byte(`{"id":"x","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
	}))
	defer up.Close()
	env.addRoute(t, "r1", "openai", up.URL, "up-model", nil)

	ids := make([]string, 0, 3)
	for _, text := range []string{"first", "second", "third"} {
		resp, body := env.post(t, "/v1/chat/completions", map[string]any{
			"model": "r1", "messages": []any{map[string]any{"role": "user", "content": text}},
		}, nil)
		if resp.StatusCode != 200 {
			t.Fatalf("status %d: %s", resp.StatusCode, body)
		}
		ids = append(ids, resp.Header.Get("x-request-id"))
	}
	log, ok, err := env.logs.Log(ids[0])
	if err != nil || !ok {
		if ferr := env.logs.Flush(); ferr == nil {
			log, ok, err = env.logs.Log(ids[0])
		}
	}
	if err != nil || !ok {
		t.Fatalf("log: %v %v", ok, err)
	}
	sid, _ := log["session"].(string)
	if len(sid) != 32 || log["session_source"] != "derived" || log["new_turn"] != true {
		t.Fatalf("session fields: %v", log)
	}
	page, err := env.logs.Sessions(logs.LogQuery{Limit: 2})
	if err != nil {
		t.Fatalf("sessions: %v", err)
	}
	if page.NextCursor == nil {
		t.Fatalf("next_cursor must be set when more sessions exist: %d items", len(page.Items))
	}
	if _, ok := page.NextCursor.(string); !ok {
		t.Fatalf("next_cursor must be a string, got %T", page.NextCursor)
	}
}

// TestMinimaxImageConversion proves a credential with options.media_api =
// minimax speaks the MiniMax image API while the client still sees OpenAI.
func TestMinimaxImageConversion(t *testing.T) {
	env := newTestEnv(t)
	var seen map[string]any
	var seenPath string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPath = r.URL.Path
		data, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(data, &seen)
		w.Header().Set("content-type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"image_urls":["https://img.example/1.png"]},"base_resp":{"status_code":0,"status_msg":"ok"}}`))
	}))
	defer up.Close()
	env.addRoute(t, "img-test", "openai", up.URL, "image-01",
		map[string]any{"media_api": "minimax"})

	resp, body := env.post(t, "/v1/images/generations", map[string]any{
		"model": "img-test", "prompt": "a cat", "n": 1, "size": "1024x1024",
	}, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	if seenPath != "/image_generation" {
		t.Fatalf("upstream path %q", seenPath)
	}
	if seen["model"] != "image-01" || seen["prompt"] != "a cat" ||
		seen["aspect_ratio"] != "1:1" || seen["response_format"] != "url" {
		t.Fatalf("minimax request: %v", seen)
	}
	var out map[string]any
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatal(err)
	}
	items, _ := out["data"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["url"] != "https://img.example/1.png" {
		t.Fatalf("converted response: %s", body)
	}
	if _, ok := out["created"]; !ok {
		t.Fatalf("missing created: %s", body)
	}
}

// TestMiddlewareOnRequestRewritesModel proves a route's middleware chain runs
// before routing: model_map turns the requested route into another one.
func TestMiddlewareOnRequestRewritesModel(t *testing.T) {
	env := newTestEnv(t)
	hit := ""
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(data, &body)
		hit, _ = body["model"].(string)
		w.Header().Set("content-type", "application/json")
		_, _ = w.Write([]byte(`{"id":"x","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
	}))
	defer up.Close()
	env.addRoute(t, "client-route", "openai", up.URL, "client-model", nil)
	env.addRoute(t, "real-route", "openai", up.URL, "real-model", nil)
	if _, err := env.mw.Create(map[string]any{
		"name": "map", "impl": "model_map", "routes": []any{"client-route"}, "enabled": true,
		"options": map[string]any{"mapping": map[string]any{"client-route": "real-route"}},
	}); err != nil {
		t.Fatalf("create middleware: %v", err)
	}
	env.mw.Reload()

	resp, body := env.post(t, "/v1/chat/completions", map[string]any{
		"model": "client-route", "messages": []any{map[string]any{"role": "user", "content": "hi"}},
	}, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	if hit != "real-model" {
		t.Fatalf("upstream model = %q, want real-model", hit)
	}
}

// TestRedactionMasksRequestAndRestoresResponse proves the redaction step runs
// inside the gateway: the upstream sees placeholders and the client gets the
// original value back.
func TestRedactionMasksRequestAndRestoresResponse(t *testing.T) {
	env := newTestEnv(t)
	var upstreamText string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(data, &body)
		msgs, _ := body["messages"].([]any)
		if len(msgs) > 0 {
			msg := msgs[0].(map[string]any)
			upstreamText, _ = msg["content"].(string)
		}
		w.Header().Set("content-type", "application/json")
		_, _ = w.Write([]byte(`{"id":"x","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"` + upstreamText + `"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
	}))
	defer up.Close()
	env.addRoute(t, "redact-route", "openai", up.URL, "up-model", nil)
	if _, err := env.routes.Update("redact-route", map[string]any{
		"options": map[string]any{"redact": true},
	}); err != nil {
		t.Fatalf("update route: %v", err)
	}

	resp, body := env.post(t, "/v1/chat/completions", map[string]any{
		"model":    "redact-route",
		"messages": []any{map[string]any{"role": "user", "content": "mail me at user@example.com"}},
	}, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	if strings.Contains(upstreamText, "user@example.com") {
		t.Fatalf("upstream saw the raw email: %q", upstreamText)
	}
	if !strings.Contains(upstreamText, "[[LG_EMAIL_1]]") {
		t.Fatalf("upstream text %q", upstreamText)
	}
	if !strings.Contains(string(body), "user@example.com") {
		t.Fatalf("response not restored: %s", body)
	}
}

// TestAnthropicNativeMaxTokensDefaulted mirrors the golden
// /v1/messages max_tokens_defaulted case: the client omits max_tokens, the
// native Anthropic request still reaches the upstream with the 4096 default.
func TestAnthropicNativeMaxTokensDefaulted(t *testing.T) {
	env := newTestEnv(t)
	var seen map[string]any
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(data, &seen)
		w.Header().Set("content-type", "application/json")
		_, _ = w.Write([]byte(`{"id":"msg_1","type":"message","role":"assistant","model":"up-anthropic","content":[{"type":"text","text":"hi"}],"stop_reason":"end_turn","stop_sequence":null,"usage":{"input_tokens":1,"output_tokens":1}}`))
	}))
	defer up.Close()
	env.addRoute(t, "native-anthropic", "anthropic", up.URL, "up-anthropic", nil)

	resp, body := env.post(t, "/v1/messages", map[string]any{
		"model": "native-anthropic", "messages": []any{
			map[string]any{"role": "user", "content": "hi"},
		},
	}, map[string]string{"anthropic-version": "2023-06-01"})
	if resp.StatusCode != 200 {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	if seen["max_tokens"] != float64(4096) && seen["max_tokens"] != json.Number("4096") {
		t.Fatalf("max_tokens not defaulted: %v", seen)
	}
}

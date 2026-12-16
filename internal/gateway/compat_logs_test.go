package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func readLog(t *testing.T, env *testEnv, id string) map[string]any {
	t.Helper()
	if err := env.logs.Flush(); err != nil {
		t.Fatalf("flush logs: %v", err)
	}
	log, ok, err := env.logs.Log(id)
	if err != nil || !ok {
		t.Fatalf("log %s: ok=%v err=%v", id, ok, err)
	}
	return log
}

// TestLogAffinityAndContext locks the /api/logs fields found missing on the Go
// build: affinity / affinity_prev and the prompt context breakdown.
func TestLogAffinityAndContext(t *testing.T) {
	env := newTestEnv(t)
	upstreamBody := `{"id":"chatcmpl-1","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":2100,"completion_tokens":1,"prompt_tokens_details":{"cached_tokens":2000}}}`
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("content-type", "application/json")
		_, _ = w.Write([]byte(upstreamBody))
	}))
	defer up.Close()
	env.addRoute(t, "gpt-test", "openai", up.URL, "up-model", nil)

	body := map[string]any{
		"model": "gpt-test",
		"messages": []any{
			map[string]any{"role": "system", "content": "you are helpful"},
			map[string]any{"role": "user", "content": "first question"},
			map[string]any{"role": "assistant", "content": "an answer"},
			map[string]any{"role": "user", "content": []any{
				map[string]any{"type": "text", "text": "look at this"},
				map[string]any{"type": "image_url", "image_url": map[string]any{
					"url": "data:image/png;base64,xxxx",
				}},
			}},
		},
		"tools": []any{
			map[string]any{"type": "function", "function": map[string]any{
				"name": "lookup", "parameters": map[string]any{"type": "object"},
			}},
			map[string]any{"type": "function", "function": map[string]any{
				"name": "other", "parameters": map[string]any{"type": "object", "properties": map[string]any{}},
			}},
		},
	}
	headers := map[string]string{"x-litegate-session": "compat-session"}

	resp, out := env.post(t, "/v1/chat/completions", body, headers)
	if resp.StatusCode != 200 {
		t.Fatalf("first request: %d %s", resp.StatusCode, out)
	}
	firstID := resp.Header.Get("x-request-id")
	resp, out = env.post(t, "/v1/chat/completions", body, headers)
	if resp.StatusCode != 200 {
		t.Fatalf("second request: %d %s", resp.StatusCode, out)
	}
	secondID := resp.Header.Get("x-request-id")

	first := readLog(t, env, firstID)
	if first["affinity"] != "miss" {
		t.Fatalf("first affinity = %v", first["affinity"])
	}
	if _, ok := first["affinity_prev"]; ok {
		t.Fatalf("first request must not carry affinity_prev: %v", first["affinity_prev"])
	}
	ctx, ok := first["context"].(map[string]any)
	if !ok {
		t.Fatalf("context missing: %v", first)
	}
	if ctx["messages"] != float64(3) || ctx["images"] != float64(1500) {
		t.Fatalf("context = %+v", ctx)
	}
	for _, key := range []string{"system", "tools", "history", "input"} {
		if n, _ := ctx[key].(float64); n <= 0 {
			t.Fatalf("context.%s = %v", key, ctx[key])
		}
	}
	total := ctx["system"].(float64) + ctx["tools"].(float64) + ctx["history"].(float64) +
		ctx["input"].(float64) + ctx["images"].(float64)
	if ctx["total"] != total {
		t.Fatalf("context.total = %v, want %v", ctx["total"], total)
	}
	toolList, ok := ctx["tool_list"].([]any)
	if !ok || len(toolList) != 2 {
		t.Fatalf("context.tool_list = %+v", ctx["tool_list"])
	}
	seen := map[string]bool{}
	for _, item := range toolList {
		tool := item.(map[string]any)
		if tool["tokens"].(float64) <= float64(contextToolOverhead) {
			t.Fatalf("tool tokens = %+v", tool)
		}
		seen[tool["name"].(string)] = true
	}
	if !seen["lookup"] || !seen["other"] {
		t.Fatalf("tool names = %+v", toolList)
	}

	second := readLog(t, env, secondID)
	if second["affinity"] != "hit" {
		t.Fatalf("second affinity = %v", second["affinity"])
	}
	prev, ok := second["affinity_prev"].(map[string]any)
	if !ok || prev["upstream_model"] != "up-model" || prev["cache_read"] != float64(2000) ||
		prev["credential"] == "" {
		t.Fatalf("affinity_prev = %+v", second["affinity_prev"])
	}
}

// TestLogErrorCodeAndExplainHost locks error.code / upstream_status and the
// network explain note carrying args.host.
func TestLogErrorCodeAndExplainHost(t *testing.T) {
	env := newTestEnv(t)
	upstreamBody := `{"error":{"code":"bad","message":"wrong temperature","param":"temperature","type":"invalid_request_error"}}`
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("content-type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(upstreamBody))
	}))
	defer up.Close()
	env.addRoute(t, "gpt-test", "openai", up.URL, "up-model", nil)

	resp, out := env.post(t, "/v1/chat/completions", map[string]any{
		"model": "gpt-test", "messages": []any{map[string]any{"role": "user", "content": "hi"}},
	}, nil)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status %d: %s", resp.StatusCode, out)
	}
	log := readLog(t, env, resp.Header.Get("x-request-id"))
	errObj, ok := log["error"].(map[string]any)
	if !ok || errObj["code"] != "bad" || errObj["upstream_status"] != float64(400) {
		t.Fatalf("error = %+v", log["error"])
	}

	// A refused connection produces a network explain note with the host.
	env2 := newTestEnv(t)
	env2.addRoute(t, "gpt-blocked", "openai", "http://127.0.0.1:1", "up-model", nil)
	resp, out = env2.post(t, "/v1/chat/completions", map[string]any{
		"model": "gpt-blocked", "messages": []any{map[string]any{"role": "user", "content": "hi"}},
	}, nil)
	if resp.StatusCode < 500 {
		t.Fatalf("status %d: %s", resp.StatusCode, out)
	}
	log = readLog(t, env2, resp.Header.Get("x-request-id"))
	errObj, ok = log["error"].(map[string]any)
	if !ok {
		t.Fatalf("error missing: %s", mustJSON(log))
	}
	notes, ok := errObj["explain"].([]any)
	if !ok || len(notes) == 0 {
		t.Fatalf("explain = %+v", errObj["explain"])
	}
	note := notes[0].(map[string]any)
	args, _ := note["args"].(map[string]any)
	if note["key"] != "econnrefused" || args["host"] != "127.0.0.1:1" {
		t.Fatalf("explain note = %+v", note)
	}
}

func mustJSON(v any) string {
	data, _ := json.Marshal(v)
	return string(data)
}

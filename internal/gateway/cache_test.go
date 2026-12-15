package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/husanpao/llmgate/internal/store/logs"
)

// completionBody is a normal OpenAI completion used by the cache tests.
const completionBody = `{"id":"x","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"cached answer"},"finish_reason":"stop"}],"usage":{"prompt_tokens":7,"completion_tokens":3,"total_tokens":10}}`

// cacheEnv builds an env with one OpenAI route whose cache_ttl_s option is set.
func cacheEnv(t *testing.T, upstream http.HandlerFunc, ttl int) (*testEnv, *int64) {
	t.Helper()
	var calls int64
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt64(&calls, 1)
		upstream(w, r)
	}))
	t.Cleanup(up.Close)
	env := newTestEnv(t)
	env.addRoute(t, "gpt-cache", "openai", up.URL, "up-model", nil)
	if _, err := env.routes.Update("gpt-cache", map[string]any{
		"options": map[string]any{"cache_ttl_s": ttl},
	}); err != nil {
		t.Fatalf("update route: %v", err)
	}
	return env, &calls
}

func chatRequest(content string) map[string]any {
	return map[string]any{
		"model":    "gpt-cache",
		"messages": []any{map[string]any{"role": "user", "content": content}},
	}
}

// TestResponseCacheHit proves a second identical request is answered from the
// cache: no upstream call, the body is identical, x-litegate-cache is hit and the
// log records cache_hit with zeroed usage and cost (Erlang response_cache test).
func TestResponseCacheHit(t *testing.T) {
	env, calls := cacheEnv(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("content-type", "application/json")
		_, _ = io.WriteString(w, completionBody)
	}, 60)

	req := chatRequest("cache me")
	resp, first := env.post(t, "/v1/chat/completions", req, nil)
	if resp.StatusCode != 200 || resp.Header.Get("x-litegate-cache") != "" {
		t.Fatalf("first request: %d cache=%q body=%s", resp.StatusCode, resp.Header.Get("x-litegate-cache"), first)
	}
	// user is not part of the cache key.
	resp, second := env.post(t, "/v1/chat/completions", withUser(req, "someone"), nil)
	if resp.StatusCode != 200 || resp.Header.Get("x-litegate-cache") != "hit" {
		t.Fatalf("second request: %d cache=%q body=%s", resp.StatusCode, resp.Header.Get("x-litegate-cache"), second)
	}
	if string(first) != string(second) {
		t.Fatalf("cached body differs:\n%s\n%s", first, second)
	}
	if got := atomic.LoadInt64(calls); got != 1 {
		t.Fatalf("upstream calls = %d, want 1", got)
	}

	log := waitLog(t, env, resp)
	if log["cache_hit"] != true {
		t.Fatalf("log cache_hit = %v", log["cache_hit"])
	}
	if cost, _ := log["cost"].(float64); cost != 0 {
		t.Fatalf("cost = %v, want 0", log["cost"])
	}
	usage, _ := log["usage"].(map[string]any)
	if toInt(usage["input"]) != 0 || toInt(usage["output"]) != 0 {
		t.Fatalf("usage = %v, want zero", usage)
	}
	if _, ok := log["saved_usd"]; !ok {
		t.Fatalf("saved_usd missing: %v", log)
	}
	// The hourly usage aggregate counts the hit (usage page cache_hits).
	rows, err := env.logs.Usage(logs.UsageQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) == 0 || toInt(rows[0]["cache_hits"]) != 1 {
		t.Fatalf("usage cache_hits = %v", rows)
	}
}

// TestResponseCacheNoCacheHeader proves cache-control: no-cache bypasses both
// lookup and store.
func TestResponseCacheNoCacheHeader(t *testing.T) {
	env, calls := cacheEnv(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("content-type", "application/json")
		_, _ = io.WriteString(w, completionBody)
	}, 60)
	req := chatRequest("cache me")
	env.post(t, "/v1/chat/completions", req, nil)
	resp, _ := env.post(t, "/v1/chat/completions", req,
		map[string]string{"cache-control": "no-cache"})
	if resp.Header.Get("x-litegate-cache") != "" {
		t.Fatalf("no-cache request must not hit the cache")
	}
	if got := atomic.LoadInt64(calls); got != 2 {
		t.Fatalf("upstream calls = %d, want 2", got)
	}
}

// TestResponseCacheStreamBypasses proves streaming responses are never cached.
func TestResponseCacheStreamBypasses(t *testing.T) {
	env, calls := cacheEnv(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("content-type", "text/event-stream")
		w.WriteHeader(200)
		_, _ = io.WriteString(w,
			"data: {\"id\":\"x\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"s\"},\"finish_reason\":\"stop\"}]}\n\n"+
				"data: [DONE]\n\n")
	}, 60)
	req := chatRequest("stream me")
	req["stream"] = true
	for i := 0; i < 2; i++ {
		resp, body := env.post(t, "/v1/chat/completions", req, nil)
		if resp.Header.Get("x-litegate-cache") != "" {
			t.Fatalf("stream request %d must not hit the cache: %s", i, body)
		}
	}
	if got := atomic.LoadInt64(calls); got != 2 {
		t.Fatalf("upstream calls = %d, want 2", got)
	}
}

// TestResponseCacheTTLExpiry proves an expired row is treated as a miss.
func TestResponseCacheTTLExpiry(t *testing.T) {
	env, calls := cacheEnv(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("content-type", "application/json")
		_, _ = io.WriteString(w, completionBody)
	}, 60)
	req := chatRequest("cache me")
	env.post(t, "/v1/chat/completions", req, nil)
	if _, err := env.db.SQLDB().Exec(`UPDATE response_cache SET expires_at = 0`); err != nil {
		t.Fatal(err)
	}
	resp, _ := env.post(t, "/v1/chat/completions", req, nil)
	if resp.Header.Get("x-litegate-cache") != "" {
		t.Fatalf("expired entry must not hit")
	}
	if got := atomic.LoadInt64(calls); got != 2 {
		t.Fatalf("upstream calls = %d, want 2", got)
	}
}

// TestResponseCacheErrorNotStored proves upstream failures are not cached.
func TestResponseCacheErrorNotStored(t *testing.T) {
	env, calls := cacheEnv(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("content-type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, `{"error":{"message":"boom","type":"server_error"}}`)
	}, 60)
	req := chatRequest("fail")
	for i := 0; i < 2; i++ {
		resp, body := env.post(t, "/v1/chat/completions", req, nil)
		if resp.StatusCode != 500 {
			t.Fatalf("request %d status %d: %s", i, resp.StatusCode, body)
		}
		if resp.Header.Get("x-litegate-cache") != "" {
			t.Fatalf("error response must not be cached")
		}
	}
	if got := atomic.LoadInt64(calls); got < 2 {
		t.Fatalf("upstream calls = %d, want at least 2", got)
	}
}

// TestResponseCacheDifferentBodyMiss proves a changed request body is a miss.
func TestResponseCacheDifferentBodyMiss(t *testing.T) {
	env, calls := cacheEnv(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("content-type", "application/json")
		_, _ = io.WriteString(w, completionBody)
	}, 60)
	req := chatRequest("cache me")
	env.post(t, "/v1/chat/completions", req, nil)
	other := chatRequest("cache me")
	other["temperature"] = 0.5
	resp, _ := env.post(t, "/v1/chat/completions", other, nil)
	if resp.Header.Get("x-litegate-cache") != "" {
		t.Fatalf("different request must miss")
	}
	if got := atomic.LoadInt64(calls); got != 2 {
		t.Fatalf("upstream calls = %d, want 2", got)
	}
}

// TestResponseCacheEmbeddings proves embeddings share the cache.
func TestResponseCacheEmbeddings(t *testing.T) {
	env, calls := cacheEnv(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("content-type", "application/json")
		_, _ = io.WriteString(w, `{"object":"list","data":[{"object":"embedding","index":0,"embedding":[0.1,0.2]}],"model":"up-model","usage":{"prompt_tokens":2,"total_tokens":2}}`)
	}, 60)
	req := map[string]any{"model": "gpt-cache", "input": "hello"}
	env.post(t, "/v1/embeddings", req, nil)
	resp, body := env.post(t, "/v1/embeddings", req, nil)
	if resp.Header.Get("x-litegate-cache") != "hit" {
		t.Fatalf("embeddings hit missing: %d %s", resp.StatusCode, body)
	}
	if got := atomic.LoadInt64(calls); got != 1 {
		t.Fatalf("upstream calls = %d, want 1", got)
	}
}

// TestCacheTTLSecondsAndNoCache exercises the option and header parsing.
func TestCacheTTLSecondsAndNoCache(t *testing.T) {
	if cacheTTLSeconds(nil) != 0 {
		t.Fatal("nil options must disable the cache")
	}
	for _, v := range []any{-1, 0, "60", nil} {
		if got := cacheTTLSeconds(map[string]any{"cache_ttl_s": v}); got != 0 {
			t.Fatalf("cache_ttl_s %v = %d, want 0", v, got)
		}
	}
	if got := cacheTTLSeconds(map[string]any{"cache_ttl_s": float64(30)}); got != 30 {
		t.Fatalf("cache_ttl_s = %d, want 30", got)
	}
	for _, header := range []string{"no-cache", "private, no-store", "max-age=0, No-Cache"} {
		r, _ := http.NewRequest(http.MethodPost, "/", nil)
		r.Header.Set("cache-control", header)
		if !noCacheRequest(r) {
			t.Fatalf("%q must opt out", header)
		}
	}
	r, _ := http.NewRequest(http.MethodPost, "/", nil)
	r.Header.Set("cache-control", "max-age=60")
	if noCacheRequest(r) {
		t.Fatal("max-age must not opt out")
	}
}

// TestCacheKeyCanonicalization proves stream/user/metadata do not split the key
// while a real field does.
func TestCacheKeyCanonicalization(t *testing.T) {
	base := map[string]any{
		"model": "gpt", "temperature": json.Number("0.2"),
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
	}
	withIgnored := map[string]any{
		"model": "gpt", "temperature": json.Number("0.2"),
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
		"stream":   false, "user": "u1", "metadata": map[string]any{"tags": "a"}, "store": true,
	}
	key := cacheKey("gpt", cacheKindChat, "openai", base)
	if key == "" || key != cacheKey("gpt", cacheKindChat, "openai", withIgnored) {
		t.Fatalf("ignored fields must not change the key")
	}
	withIgnored["temperature"] = json.Number("0.3")
	if key == cacheKey("gpt", cacheKindChat, "openai", withIgnored) {
		t.Fatalf("temperature must change the key")
	}
	if key == cacheKey("gpt", cacheKindChat, "anthropic", base) {
		t.Fatalf("client must change the key")
	}
}

func withUser(req map[string]any, user string) map[string]any {
	out := make(map[string]any, len(req)+1)
	for k, v := range req {
		out[k] = v
	}
	out["user"] = user
	return out
}

// waitLog returns the stored log of the response's x-request-id.
func waitLog(t *testing.T, env *testEnv, resp *http.Response) map[string]any {
	t.Helper()
	id := resp.Header.Get("x-request-id")
	if err := env.logs.Flush(); err != nil {
		t.Fatal(err)
	}
	entry, ok, err := env.logs.Log(id)
	if err != nil || !ok {
		t.Fatalf("log %s: ok=%v err=%v", id, ok, err)
	}
	return entry
}

func toInt(v any) int64 {
	switch x := v.(type) {
	case int:
		return int64(x)
	case int64:
		return x
	case float64:
		return int64(x)
	case json.Number:
		n, _ := x.Int64()
		return n
	default:
		return 0
	}
}

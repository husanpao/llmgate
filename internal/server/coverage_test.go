package server

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// upstreamStub answers like a provider: chat completions, images, speech, SDP.
func upstreamStub(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/live"):
			w.Header().Set("location", "/live/rtc_abc")
			w.Header().Set("content-type", "application/sdp")
			_, _ = w.Write([]byte("v=0\r\n"))
		case strings.HasSuffix(r.URL.Path, "/images/generations"):
			w.Header().Set("content-type", "application/json")
			_, _ = w.Write([]byte(`{"created":1,"data":[{"url":"https://img/1.png"}]}`))
		case strings.HasSuffix(r.URL.Path, "/audio/speech"):
			w.Header().Set("content-type", "audio/mpeg")
			_, _ = w.Write([]byte("ID3"))
		default:
			w.Header().Set("content-type", "application/json")
			_, _ = w.Write([]byte(`{"id":"c1","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
		}
	}))
}

func (e *testEnv) createKey(t *testing.T) string {
	t.Helper()
	status, _, body := e.do(t, http.MethodPost, "/api/keys", map[string]any{
		"name": "gw", "allowed_routes": "all",
	})
	if status != 200 {
		t.Fatalf("create key: %d %s", status, body)
	}
	key, _ := decode(t, body)["key"].(string)
	if key == "" {
		t.Fatalf("key body: %s", body)
	}
	return key
}

func (e *testEnv) createRoute(t *testing.T, baseURL string, options map[string]any) {
	t.Helper()
	payload := map[string]any{
		"name": "pg-cred", "protocol": "openai", "base_url": baseURL, "api_key": "sk-test",
	}
	if options != nil {
		payload["options"] = options
	}
	status, _, body := e.do(t, http.MethodPost, "/api/credentials", payload)
	if status != 200 {
		t.Fatalf("credential: %d %s", status, body)
	}
	credID := decode(t, body)["id"].(string)
	status, _, body = e.do(t, http.MethodPost, "/api/routes", map[string]any{
		"name": "pg",
		"targets": []any{map[string]any{
			"credential": credID, "upstream_model": "up", "weight": float64(1), "enabled": true,
		}},
	})
	if status != 200 {
		t.Fatalf("route: %d %s", status, body)
	}
}

func (e *testEnv) gatewayPost(t *testing.T, path, key string, body any) (int, http.Header, string) {
	t.Helper()
	data, _ := json.Marshal(body)
	req, err := http.NewRequest(http.MethodPost, e.server.URL+path, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("content-type", "application/json")
	req.Header.Set("authorization", "Bearer "+key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, string(out)
}

// TestPlaygroundEndpoints covers the six console playground paths: the admin
// session replaces the gateway key and the responses expose the chosen target.
func TestPlaygroundEndpoints(t *testing.T) {
	env := newTestEnv(t, false)
	up := upstreamStub(t)
	defer up.Close()
	env.createRoute(t, up.URL, nil)

	cases := []struct {
		path string
		body map[string]any
		want string
	}{
		{"/api/playground/chat", map[string]any{"model": "pg",
			"messages": []any{map[string]any{"role": "user", "content": "hi"}}}, "chat.completion"},
		{"/api/playground/messages", map[string]any{"model": "pg", "max_tokens": 16,
			"messages": []any{map[string]any{"role": "user", "content": "hi"}}}, "assistant"},
		{"/api/playground/responses", map[string]any{"model": "pg", "input": "hi"}, "response"},
		{"/api/playground/images", map[string]any{"model": "pg", "prompt": "cat"}, "https://img/1.png"},
		{"/api/playground/systemone", map[string]any{"model": "pg", "input": map[string]any{}}, "chat.completion"},
	}
	for _, tc := range cases {
		status, headers, body := env.do(t, http.MethodPost, tc.path, tc.body)
		if status != 200 {
			t.Fatalf("%s: %d %s", tc.path, status, body)
		}
		if headers.Get("x-litegate-attempts") != "1" {
			t.Fatalf("%s attempts header %q", tc.path, headers.Get("x-litegate-attempts"))
		}
		if !strings.Contains(headers.Get("x-litegate-target"), "pg-cred") {
			t.Fatalf("%s target header %q", tc.path, headers.Get("x-litegate-target"))
		}
		if !strings.Contains(body, tc.want) {
			t.Fatalf("%s body: %s", tc.path, body)
		}
	}

	status, _, body := env.do(t, http.MethodPost, "/api/playground/speech", map[string]any{
		"model": "pg", "input": "hi", "voice": "alloy",
	})
	if status != 200 || body != "ID3" {
		t.Fatalf("speech: %d %q", status, body)
	}

	status, _, body = env.do(t, http.MethodGet, "/api/logs?limit=10", nil)
	if status != 200 {
		t.Fatalf("logs: %d %s", status, body)
	}
	found := false
	items, _ := decode(t, body)["items"].([]any)
	for _, item := range items {
		if item.(map[string]any)["source"] == "playground" {
			found = true
		}
	}
	if !found {
		t.Fatalf("playground logs missing source: %s", body)
	}
}

// TestPlaygroundRequiresAdmin proves the console identity gates playground.
func TestPlaygroundRequiresAdmin(t *testing.T) {
	env := newTestEnv(t, true)
	if _, err := env.auth.CreateUser(map[string]any{
		"username": "admin", "password": "admin-password", "role": "admin",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := env.auth.CreateUser(map[string]any{
		"username": "viewer", "password": "viewer-password", "role": "user",
	}); err != nil {
		t.Fatal(err)
	}

	status, _, body := env.do(t, http.MethodPost, "/api/playground/chat", map[string]any{"model": "x"})
	if status != 401 || !strings.Contains(body, "Login required") {
		t.Fatalf("anonymous: %d %s", status, body)
	}
	env.login(t, "viewer", "viewer-password")
	status, _, body = env.do(t, http.MethodPost, "/api/playground/chat", map[string]any{"model": "x"})
	if status != 403 || !strings.Contains(body, "Admin only") {
		t.Fatalf("viewer: %d %s", status, body)
	}
}

// TestLiveRealtime covers POST /v1/live and the sideband error paths: media is
// relayed upstream, the gateway only rewrites the Location and authenticates.
func TestLiveRealtime(t *testing.T) {
	env := newTestEnv(t, false)
	up := upstreamStub(t)
	defer up.Close()
	var seenModel string
	up.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/live") {
			data, _ := io.ReadAll(r.Body)
			seenModel = string(data)
			w.Header().Set("location", "/live/rtc_abc")
			w.Header().Set("content-type", "application/sdp")
			_, _ = w.Write([]byte("v=0\r\n"))
			return
		}
		w.WriteHeader(200)
	})
	env.createRoute(t, up.URL, map[string]any{"responses_api": true})
	key := env.createKey(t)

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("sdp", "v=0\r\no=- 0 0 IN IP4 127.0.0.1\r\n")
	_ = mw.WriteField("session", `{"model":"pg","instructions":"hi"}`)
	_ = mw.Close()

	req, err := http.NewRequest(http.MethodPost, env.server.URL+"/v1/live", &buf)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("content-type", mw.FormDataContentType())
	req.Header.Set("authorization", "Bearer "+key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || string(out) != "v=0\r\n" {
		t.Fatalf("create: %d %q", resp.StatusCode, out)
	}
	if resp.Header.Get("location") != "/v1/live/rtc_abc" {
		t.Fatalf("location %q", resp.Header.Get("location"))
	}
	if !strings.Contains(seenModel, `"model":"up"`) {
		t.Fatalf("session model not rewritten: %s", seenModel)
	}

	// Missing auth uses the realtime endpoint's fixed "Invalid API key" message.
	var anonBuf bytes.Buffer
	anonMW := multipart.NewWriter(&anonBuf)
	_ = anonMW.WriteField("sdp", "v=0\r\n")
	_ = anonMW.WriteField("session", `{"model":"pg"}`)
	_ = anonMW.Close()
	anonCreate, _ := http.NewRequest(http.MethodPost, env.server.URL+"/v1/live", &anonBuf)
	anonCreate.Header.Set("content-type", anonMW.FormDataContentType())
	anonResp, err := http.DefaultClient.Do(anonCreate)
	if err != nil {
		t.Fatal(err)
	}
	anonCreateBody, _ := io.ReadAll(anonResp.Body)
	_ = anonResp.Body.Close()
	if anonResp.StatusCode != 401 || !strings.Contains(string(anonCreateBody), `"Invalid API key"`) ||
		!strings.Contains(string(anonCreateBody), `"authentication_error"`) {
		t.Fatalf("anonymous create: %d %s", anonResp.StatusCode, anonCreateBody)
	}

	// An unknown model resolves to invalid_request_error (not not_found_error).
	var missBuf bytes.Buffer
	missMW := multipart.NewWriter(&missBuf)
	_ = missMW.WriteField("sdp", "v=0\r\n")
	_ = missMW.WriteField("session", `{"model":"does-not-exist"}`)
	_ = missMW.Close()
	missReq, _ := http.NewRequest(http.MethodPost, env.server.URL+"/v1/live", &missBuf)
	missReq.Header.Set("content-type", missMW.FormDataContentType())
	missReq.Header.Set("authorization", "Bearer "+key)
	missResp, err := http.DefaultClient.Do(missReq)
	if err != nil {
		t.Fatal(err)
	}
	missBody, _ := io.ReadAll(missResp.Body)
	_ = missResp.Body.Close()
	if missResp.StatusCode != 404 || !strings.Contains(string(missBody), `"invalid_request_error"`) ||
		strings.Contains(string(missBody), "not_found_error") {
		t.Fatalf("unknown model: %d %s", missResp.StatusCode, missBody)
	}

	sideband, err := http.NewRequest(http.MethodGet, env.server.URL+"/v1/live/rtc_missing", nil)
	if err != nil {
		t.Fatal(err)
	}
	sideband.Header.Set("authorization", "Bearer "+key)
	sbResp, err := http.DefaultClient.Do(sideband)
	if err != nil {
		t.Fatal(err)
	}
	sbBody, _ := io.ReadAll(sbResp.Body)
	_ = sbResp.Body.Close()
	if sbResp.StatusCode != 404 || !strings.Contains(string(sbBody), "Realtime call not found") {
		t.Fatalf("unknown call: %d %s", sbResp.StatusCode, sbBody)
	}
	anon, err := http.Get(env.server.URL + "/v1/live/rtc_abc")
	if err != nil {
		t.Fatal(err)
	}
	anonBody, _ := io.ReadAll(anon.Body)
	_ = anon.Body.Close()
	if anon.StatusCode != 401 || !strings.Contains(string(anonBody), "Invalid API key") {
		t.Fatalf("anonymous sideband: %d %s", anon.StatusCode, anonBody)
	}

	status, _, body := env.gatewayPost(t, "/v1/live", key, map[string]any{"model": "pg"})
	if status != 400 || !strings.Contains(body, "multipart/form-data") {
		t.Fatalf("non multipart: %d %s", status, body)
	}
}

// TestAlertCentreEndpoints covers channels, rules and history.
func TestAlertCentreEndpoints(t *testing.T) {
	env := newTestEnv(t, false)
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
	}))
	defer hook.Close()

	status, _, body := env.do(t, http.MethodPost, "/api/alerts/channels", map[string]any{
		"name": "hook", "type": "webhook", "url": hook.URL,
	})
	if status != 200 {
		t.Fatalf("channel create: %d %s", status, body)
	}
	chID := decode(t, body)["id"].(string)

	status, _, body = env.do(t, http.MethodGet, "/api/alerts/channels", nil)
	if status != 200 || len(decodeArray(t, body)) != 1 {
		t.Fatalf("channels: %d %s", status, body)
	}
	status, _, body = env.do(t, http.MethodPut, "/api/alerts/channels/"+chID, map[string]any{
		"name": "hook2",
	})
	if status != 200 || decode(t, body)["name"] != "hook2" {
		t.Fatalf("channel update: %d %s", status, body)
	}
	status, _, body = env.do(t, http.MethodPost, "/api/alerts/channels/"+chID+"/test", nil)
	if status != 200 {
		t.Fatalf("channel test: %d %s", status, body)
	}

	status, _, body = env.do(t, http.MethodPost, "/api/alerts/rules", map[string]any{
		"event": "upstream_down", "channels": []any{chID}, "threshold": float64(3),
	})
	if status != 200 {
		t.Fatalf("rule create: %d %s", status, body)
	}
	ruleID := decode(t, body)["id"].(string)
	status, _, body = env.do(t, http.MethodPut, "/api/alerts/rules/"+ruleID, map[string]any{
		"enabled": false,
	})
	if status != 200 || decode(t, body)["enabled"] != false {
		t.Fatalf("rule update: %d %s", status, body)
	}
	status, _, body = env.do(t, http.MethodGet, "/api/alerts/rules", nil)
	if status != 200 || len(decodeArray(t, body)) != 1 {
		t.Fatalf("rules: %d %s", status, body)
	}
	status, _, body = env.do(t, http.MethodGet, "/api/alerts/history", nil)
	if status != 200 {
		t.Fatalf("history: %d %s", status, body)
	}
	status, _, body = env.do(t, http.MethodDelete, "/api/alerts/rules/"+ruleID, nil)
	if status != 200 {
		t.Fatalf("rule delete: %d %s", status, body)
	}
	status, _, body = env.do(t, http.MethodDelete, "/api/alerts/channels/"+chID, nil)
	if status != 200 {
		t.Fatalf("channel delete: %d %s", status, body)
	}
}

// TestRedactEndpoints covers the redaction console API.
func TestRedactEndpoints(t *testing.T) {
	env := newTestEnv(t, false)
	for _, path := range []string{
		"/api/redact/config", "/api/redact/types", "/api/redact/summary",
		"/api/redact/requests", "/api/redact/values",
	} {
		status, _, body := env.do(t, http.MethodGet, path, nil)
		if status != 200 {
			t.Fatalf("%s: %d %s", path, status, body)
		}
	}
	status, _, body := env.do(t, http.MethodPost, "/api/redact/preview", map[string]any{
		"text": "mail me at user@example.com",
	})
	if status != 200 || !strings.Contains(body, "EMAIL") {
		t.Fatalf("preview: %d %s", status, body)
	}
	status, _, body = env.do(t, http.MethodPut, "/api/redact/config", map[string]any{
		"scope": "all",
	})
	if status != 200 {
		t.Fatalf("config save: %d %s", status, body)
	}
}

// TestRemainingAdminEndpoints covers the long tail of console endpoints.
func TestRemainingAdminEndpoints(t *testing.T) {
	env := newTestEnv(t, false)
	up := upstreamStub(t)
	defer up.Close()
	env.createRoute(t, up.URL, nil)

	for _, path := range []string{
		"/api/store", "/api/health", "/api/plans", "/api/balances", "/api/unfit",
		"/api/logs", "/api/sessions", "/api/usage", "/api/overview",
		"/api/catalog/providers", "/api/catalog/models", "/api/catalog/sync",
		"/api/backups", "/api/middleware", "/api/routes",
	} {
		status, _, body := env.do(t, http.MethodGet, path, nil)
		if status != 200 {
			t.Fatalf("%s: %d %s", path, status, body)
		}
	}

	for _, tc := range []struct{ path string }{
		{"/api/store/cleanup"}, {"/api/health/reset"}, {"/api/plans/refresh"},
		{"/api/balances/refresh"}, {"/api/middleware/plugins/rescan"},
		{"/api/catalog/sync"}, {"/api/unfit/forget"},
	} {
		status, _, body := env.do(t, http.MethodPost, tc.path, map[string]any{})
		if status != 200 {
			t.Fatalf("%s: %d %s", tc.path, status, body)
		}
	}

	status, _, body := env.do(t, http.MethodPost, "/api/health/probe", map[string]any{
		"credential": "missing", "model": "m",
	})
	if status != 200 {
		t.Fatalf("health probe: %d %s", status, body)
	}

	status, _, body = env.do(t, http.MethodPut, "/api/catalog/models/acme/m1", map[string]any{
		"name": "M1", "limit": map[string]any{"context": float64(10), "output": float64(5)},
	})
	if status != 200 {
		t.Fatalf("catalog model put: %d %s", status, body)
	}
	status, _, body = env.do(t, http.MethodGet, "/api/catalog/models/acme/m1", nil)
	if status != 200 || decode(t, body)["id"] != "m1" {
		t.Fatalf("catalog model get: %d %s", status, body)
	}
	status, _, body = env.do(t, http.MethodDelete, "/api/catalog/models/acme/m1", nil)
	if status != 200 {
		t.Fatalf("catalog model delete: %d %s", status, body)
	}

	status, _, body = env.do(t, http.MethodPut, "/api/settings/upstream_timeout_ms", map[string]any{
		"value": float64(5000),
	})
	if status != 200 || decode(t, body)["value"] != float64(5000) {
		t.Fatalf("setting: %d %s", status, body)
	}

	status, _, body = env.do(t, http.MethodPost, "/api/middleware/test", map[string]any{
		"impl": "word_guard", "format": "openai",
		"options": map[string]any{"words": []any{"secret"}, "mode": "reject"},
		"body": map[string]any{"model": "pg", "messages": []any{
			map[string]any{"role": "user", "content": "a secret"}}},
	})
	if status != 200 {
		t.Fatalf("middleware test: %d %s", status, body)
	}

	status, _, body = env.do(t, http.MethodPost, "/api/backups", map[string]any{"passphrase": "x"})
	if status != 200 && status != 400 {
		t.Fatalf("backup run: %d %s", status, body)
	}
	status, _, body = env.do(t, http.MethodDelete, "/api/backups/nope.zip", nil)
	if status != 400 && status != 404 {
		t.Fatalf("backup delete: %d %s", status, body)
	}

	status, _, body = env.do(t, http.MethodPost, "/api/otlp/test", nil)
	if status != 400 || !strings.Contains(body, "otlp_endpoint") {
		t.Fatalf("otlp without endpoint: %d %s", status, body)
	}
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
	}))
	defer collector.Close()
	status, _, body = env.do(t, http.MethodPut, "/api/settings/otlp_endpoint", map[string]any{
		"value": collector.URL,
	})
	if status != 200 {
		t.Fatalf("set endpoint: %d %s", status, body)
	}
	status, _, body = env.do(t, http.MethodPost, "/api/otlp/test", nil)
	if status != 200 || decode(t, body)["ok"] != true {
		t.Fatalf("otlp test: %d %s", status, body)
	}
	status, _, body = env.do(t, http.MethodPost, "/api/otlp/test-metric", nil)
	if status != 200 || decode(t, body)["ok"] != true {
		t.Fatalf("otlp metric test: %d %s", status, body)
	}

	status, _, body = env.do(t, http.MethodGet, "/api/logs/nope", nil)
	if status != 404 {
		t.Fatalf("log detail: %d %s", status, body)
	}
	status, _, body = env.do(t, http.MethodGet, "/api/sessions/nope", nil)
	if status != 404 {
		t.Fatalf("session detail: %d %s", status, body)
	}
}

// TestLiveStreamSSE covers GET /api/live/stream's first snapshot frame.
func TestLiveStreamSSE(t *testing.T) {
	env := newTestEnv(t, false)
	req, err := http.NewRequest(http.MethodGet, env.server.URL+"/api/live/stream", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(resp.Header.Get("content-type"), "text/event-stream") {
		t.Fatalf("stream: %d %s", resp.StatusCode, resp.Header.Get("content-type"))
	}
	buf := make([]byte, 512)
	n, _ := resp.Body.Read(buf)
	if !strings.Contains(string(buf[:n]), "event: state") {
		t.Fatalf("first frame: %q", buf[:n])
	}
}

// TestMiddlewareCrudAndCredentialFromProvider covers the middleware lifecycle
// and the catalog-driven credential shortcut.
func TestMiddlewareCrudAndCredentialFromProvider(t *testing.T) {
	env := newTestEnv(t, false)

	status, _, body := env.do(t, http.MethodPost, "/api/middleware", map[string]any{
		"name": "guard", "impl": "word_guard", "routes": []any{"pg"},
		"options": map[string]any{"words": []any{"x"}, "mode": "reject"}, "enabled": true,
	})
	if status != 200 {
		t.Fatalf("middleware create: %d %s", status, body)
	}
	id := decode(t, body)["id"].(string)
	status, _, body = env.do(t, http.MethodPut, "/api/middleware/"+id, map[string]any{
		"enabled": false,
	})
	if status != 200 || decode(t, body)["enabled"] != false {
		t.Fatalf("middleware update: %d %s", status, body)
	}
	status, _, body = env.do(t, http.MethodDelete, "/api/middleware/"+id, nil)
	if status != 200 {
		t.Fatalf("middleware delete: %d %s", status, body)
	}

	status, _, body = env.do(t, http.MethodPost, "/api/catalog/import", map[string]any{
		"acme": map[string]any{
			"name": "Acme", "npm": "@ai-sdk/openai-compatible", "api": "https://api.acme.test/v1",
			"models": map[string]any{"m1": map[string]any{"name": "M1"}},
		},
	})
	if status != 200 {
		t.Fatalf("catalog import: %d %s", status, body)
	}
	status, _, body = env.do(t, http.MethodPost, "/api/credentials/from-provider", map[string]any{
		"provider": "acme", "api_key": "sk-x", "name": "acme-cred",
	})
	if status != 200 || decode(t, body)["name"] != "acme-cred" {
		t.Fatalf("from-provider: %d %s", status, body)
	}

	// An unmapped SDK with a catalog API URL still produces an OpenAI credential
	// (the zhipuai golden case).
	status, _, body = env.do(t, http.MethodPost, "/api/catalog/import", map[string]any{
		"zhipuai": map[string]any{
			"name": "智谱 AI", "npm": "@zhipuai/ai-sdk-provider",
			"api": "https://open.bigmodel.cn/api/paas/v4", "models": map[string]any{},
		},
	})
	if status != 200 {
		t.Fatalf("zhipuai catalog import: %d %s", status, body)
	}
	status, _, body = env.do(t, http.MethodPost, "/api/credentials/from-provider", map[string]any{
		"provider": "zhipuai", "api_key": "sk-golden-tmp-prov", "name": "golden-tmp-cred-prov",
	})
	if status != 200 {
		t.Fatalf("zhipuai from-provider: %d %s", status, body)
	}
	zhipu := decode(t, body)
	if zhipu["protocol"] != "openai" || zhipu["base_url"] != "https://open.bigmodel.cn/api/paas/v4" ||
		zhipu["provider"] != "zhipuai" || zhipu["api_key_hint"] != "...prov" {
		t.Fatalf("zhipuai credential: %s", body)
	}
	if headers, ok := zhipu["headers"].(map[string]any); !ok || len(headers) != 0 {
		t.Fatalf("zhipuai headers: %s", body)
	}
	if options, ok := zhipu["options"].(map[string]any); !ok || len(options) != 0 {
		t.Fatalf("zhipuai options: %s", body)
	}
	// Without an explicit name the catalog display name is used.
	status, _, body = env.do(t, http.MethodPost, "/api/credentials/from-provider", map[string]any{
		"provider": "zhipuai",
	})
	if status != 200 || decode(t, body)["name"] != "智谱 AI" {
		t.Fatalf("zhipuai default name: %d %s", status, body)
	}
}

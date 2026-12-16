package gateway

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/husanpao/llmgate/internal/alerts"
	"github.com/husanpao/llmgate/internal/auth"
	"github.com/husanpao/llmgate/internal/config"
	"github.com/husanpao/llmgate/internal/credential"
	"github.com/husanpao/llmgate/internal/dashboard"
	"github.com/husanpao/llmgate/internal/middleware"
	"github.com/husanpao/llmgate/internal/obs/metrics"
	"github.com/husanpao/llmgate/internal/platform/secret"
	"github.com/husanpao/llmgate/internal/redact"
	"github.com/husanpao/llmgate/internal/routeadmin"
	"github.com/husanpao/llmgate/internal/routing"
	"github.com/husanpao/llmgate/internal/store/cache"
	"github.com/husanpao/llmgate/internal/store/logs"
	"github.com/husanpao/llmgate/internal/store/sqlite"
)

type testEnv struct {
	url        string
	key        string
	db         *sqlite.DB
	auth       *auth.Service
	creds      *credential.Service
	routes     *routeadmin.Service
	client     *http.Client
	routeTable *routing.Table
	logs       *logs.Writer
	mw         *middleware.Service
	redactSvc  *redact.Service
	alertsSvc  *alerts.Service
	dash       *dashboard.Hub
	h          *Handler
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	cfg := config.New(config.WithEnvLookup(func(string) (string, bool) { return "", false }))
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "litegate.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	cfg.AttachStore(db)
	keyring, err := secret.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	authSvc := auth.New(db)
	plain, _, err := authSvc.CreateKey(map[string]any{"name": "test"})
	if err != nil {
		t.Fatal(err)
	}
	registry := metrics.New()
	writer := logs.New(logs.Options{DB: db, Registry: registry,
		Soft: int(cfg.Int("store_queue_soft")), Hard: int(cfg.Int("store_queue_hard"))})
	t.Cleanup(func() { _ = writer.Close() })
	routeTable := routing.NewTable(db)
	creds := credential.New(db, keyring)
	routes := routeadmin.New(db)
	creds.SetOnChange(routeTable.Invalidate)
	routes.SetOnChange(routeTable.Invalidate)
	mw := middleware.New(db, cfg, nil)
	redactSvc := redact.New(cfg)
	alertsSvc := alerts.New(db, keyring, nil)
	dash := dashboard.New(dashboard.Options{})
	h := New(Deps{
		Config: cfg, Auth: authSvc, Keyring: keyring, Routes: routeTable,
		Logs: writer, Metrics: registry,
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
		Middleware: mw, Redact: redactSvc, Alerts: alertsSvc,
		Dashboard: dash,
		Cache:     cache.New(db.SQLDB()),
	})
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/chat/completions", h.ChatCompletions)
	mux.HandleFunc("/v1/messages", h.Messages)
	mux.HandleFunc("/v1/responses", h.Responses)
	mux.HandleFunc("/v1/models", h.Models)
	mux.HandleFunc("/v1/", h.Ops)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return &testEnv{url: srv.URL, key: plain, db: db, auth: authSvc, creds: creds, routes: routes,
		client: srv.Client(), routeTable: routeTable, logs: writer, mw: mw,
		redactSvc: redactSvc, alertsSvc: alertsSvc, dash: dash, h: h}
}

// addRoute creates a credential and a route pointing at the mock upstream.
func (e *testEnv) addRoute(t *testing.T, name, protocol, baseURL, upstreamModel string, opts map[string]any) {
	t.Helper()
	cred, err := e.creds.Create(map[string]any{
		"name": name + "-cred", "protocol": protocol, "base_url": baseURL, "api_key": "sk-test",
		"options": opts,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.routes.Create(map[string]any{
		"name": name,
		"targets": []any{map[string]any{
			"credential": cred.ID, "upstream_model": upstreamModel,
		}},
	}); err != nil {
		t.Fatal(err)
	}
}

func (e *testEnv) post(t *testing.T, path string, body any, headers map[string]string) (*http.Response, []byte) {
	t.Helper()
	return e.postWithKey(t, path, e.key, body, headers)
}

func (e *testEnv) postWithKey(t *testing.T, path, key string, body any, headers map[string]string) (*http.Response, []byte) {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, e.url+path, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("content-type", "application/json")
	req.Header.Set("authorization", "Bearer "+key)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, out
}

func TestModelsShapes(t *testing.T) {
	env := newTestEnv(t)
	env.addRoute(t, "gpt-test", "openai", "http://127.0.0.1:1", "up-model", nil)

	req, _ := http.NewRequest(http.MethodGet, env.url+"/v1/models", nil)
	req.Header.Set("authorization", "Bearer "+env.key)
	resp, err := env.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	var openai struct {
		Object string `json:"object"`
		Data   []struct {
			ID      string `json:"id"`
			Object  string `json:"object"`
			OwnedBy string `json:"owned_by"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &openai); err != nil {
		t.Fatal(err)
	}
	if openai.Object != "list" || len(openai.Data) != 1 || openai.Data[0].ID != "gpt-test" ||
		openai.Data[0].Object != "model" || openai.Data[0].OwnedBy != "litegate" {
		t.Fatalf("unexpected openai listing: %s", body)
	}

	req, _ = http.NewRequest(http.MethodGet, env.url+"/v1/models", nil)
	req.Header.Set("authorization", "Bearer "+env.key)
	req.Header.Set("anthropic-version", "2023-06-01")
	resp, err = env.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	var listed map[string]any
	if err := json.Unmarshal(body, &listed); err != nil {
		t.Fatal(err)
	}
	data, _ := listed["data"].([]any)
	if len(data) != 1 || listed["has_more"] != false || listed["last_id"] != "gpt-test" {
		t.Fatalf("unexpected anthropic listing: %s", body)
	}
	item := data[0].(map[string]any)
	if item["type"] != "model" || item["display_name"] != "gpt-test" {
		t.Fatalf("unexpected anthropic item: %v", item)
	}
	if created, _ := item["created_at"].(string); !strings.HasSuffix(created, "Z") || len(created) != 24 {
		t.Fatalf("unexpected created_at %q", created)
	}
}

func TestModelsAuthError(t *testing.T) {
	env := newTestEnv(t)
	req, _ := http.NewRequest(http.MethodGet, env.url+"/v1/models", nil)
	req.Header.Set("authorization", "Bearer lgk-wrong")
	resp, err := env.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	want := `{"error":{"code":null,"message":"Invalid API key","param":null,"type":"authentication_error"}}`
	if string(body) != want {
		t.Fatalf("got %s want %s", body, want)
	}
}

func TestChatPassthroughAndUpstreamShape(t *testing.T) {
	env := newTestEnv(t)
	upstreamBody := `{"id":"chatcmpl-1","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":1,"total_tokens":4},"system_fingerprint":"fp_123"}`
	var seen map[string]any
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			t.Errorf("path %s", r.URL.Path)
		}
		if got := r.Header.Get("authorization"); got != "Bearer sk-test" {
			t.Errorf("authorization %q", got)
		}
		data, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(data, &seen)
		w.Header().Set("content-type", "application/json")
		_, _ = w.Write([]byte(upstreamBody))
	}))
	defer up.Close()
	env.addRoute(t, "gpt-test", "openai", up.URL, "up-model", nil)

	resp, body := env.post(t, "/v1/chat/completions", map[string]any{
		"model": "gpt-test", "messages": []any{map[string]any{"role": "user", "content": "hello"}},
	}, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	if string(body) != upstreamBody {
		t.Fatalf("body not passed through: %s", body)
	}
	if resp.Header.Get("x-request-id") == "" {
		t.Fatal("missing x-request-id")
	}
	if seen["model"] != "up-model" {
		t.Fatalf("upstream model %v", seen["model"])
	}
}

func TestChatSameProtocol4xxExplained(t *testing.T) {
	env := newTestEnv(t)
	upstreamBody := `{"error":{"code":"bad","message":"wrong temperature","param":"temperature","type":"invalid_request_error"}}`
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("content-type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(upstreamBody))
	}))
	defer up.Close()
	env.addRoute(t, "gpt-test", "openai", up.URL, "up-model", nil)

	resp, body := env.post(t, "/v1/chat/completions", map[string]any{
		"model": "gpt-test", "messages": []any{}, "temperature": 2.5,
	}, nil)
	if resp.StatusCode != 400 {
		t.Fatalf("status %d body %s", resp.StatusCode, body)
	}
	var obj map[string]any
	if err := json.Unmarshal(body, &obj); err != nil {
		t.Fatal(err)
	}
	errObj := obj["error"].(map[string]any)
	if errObj["message"] != "upstream: wrong temperature (HTTP 400, code bad)" {
		t.Fatalf("message: %s", body)
	}
	if errObj["code"] != "bad" || errObj["param"] != "temperature" ||
		errObj["type"] != "invalid_request_error" {
		t.Fatalf("envelope: %s", body)
	}
}

func TestMessagesCrossProtocolErrorEnvelope(t *testing.T) {
	env := newTestEnv(t)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("content-type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"message":"bad request","type":"invalid_request_error"}}`))
	}))
	defer up.Close()
	env.addRoute(t, "claude-test", "openai", up.URL, "up-model", nil)

	resp, body := env.post(t, "/v1/messages", map[string]any{
		"model": "claude-test", "max_tokens": 16,
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
	}, nil)
	if resp.StatusCode != 400 {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	var obj map[string]any
	if err := json.Unmarshal(body, &obj); err != nil {
		t.Fatal(err)
	}
	errObj, _ := obj["error"].(map[string]any)
	if errObj["type"] != "invalid_request_error" || errObj["message"] != "upstream: bad request (HTTP 400)" {
		t.Fatalf("unexpected envelope: %s", body)
	}
	if _, ok := errObj["code"]; ok {
		t.Fatalf("anthropic envelope must not carry code: %s", body)
	}
	if obj["type"] != "error" {
		t.Fatalf("missing top-level type: %s", body)
	}
}

func TestAuthAndRoutingErrors(t *testing.T) {
	env := newTestEnv(t)
	// Missing key.
	req, _ := http.NewRequest(http.MethodPost, env.url+"/v1/chat/completions",
		strings.NewReader(`{"model":"x","messages":[]}`))
	resp, err := env.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 401 || !strings.Contains(string(body), `"Missing API key"`) {
		t.Fatalf("status %d body %s", resp.StatusCode, body)
	}

	// Unknown model.
	resp, body = env.post(t, "/v1/chat/completions", map[string]any{
		"model": "nope", "messages": []any{},
	}, nil)
	if resp.StatusCode != 404 || !strings.Contains(string(body), `"not_found_error"`) {
		t.Fatalf("status %d body %s", resp.StatusCode, body)
	}

	// Method not allowed.
	req, _ = http.NewRequest(http.MethodGet, env.url+"/v1/chat/completions", nil)
	req.Header.Set("authorization", "Bearer "+env.key)
	resp, err = env.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 405 || !strings.Contains(string(body), "Method not allowed") {
		t.Fatalf("status %d body %s", resp.StatusCode, body)
	}
}

func TestStreamPassthroughStripsInjectedUsage(t *testing.T) {
	env := newTestEnv(t)
	upstream := "data: {\"id\":\"1\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"},\"finish_reason\":null}]}\n\n" +
		"data: {\"id\":\"1\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
		"data: {\"id\":\"1\",\"choices\":[],\"usage\":{\"prompt_tokens\":1,\"completion_tokens\":2,\"total_tokens\":3}}\n\n" +
		"data: [DONE]\n\n"
	var seen map[string]any
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(data, &seen)
		w.Header().Set("content-type", "text/event-stream")
		w.WriteHeader(200)
		_, _ = io.WriteString(w, upstream)
	}))
	defer up.Close()
	env.addRoute(t, "gpt-test", "openai", up.URL, "up-model", nil)

	resp, body := env.post(t, "/v1/chat/completions", map[string]any{
		"model": "gpt-test", "stream": true,
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
	}, nil)
	if resp.StatusCode != 200 || resp.Header.Get("content-type") != "text/event-stream" {
		t.Fatalf("status %d ct %q", resp.StatusCode, resp.Header.Get("content-type"))
	}
	opts, _ := seen["stream_options"].(map[string]any)
	if opts["include_usage"] != true {
		t.Fatalf("usage injection missing: %v", seen["stream_options"])
	}
	text := string(body)
	if strings.Contains(text, `"usage"`) {
		t.Fatalf("injected usage chunk leaked: %s", text)
	}
	if strings.Count(text, "[DONE]") != 1 || !strings.HasSuffix(text, "data: [DONE]\n\n") {
		t.Fatalf("want exactly one trailing [DONE]: %s", text)
	}
	if !strings.Contains(text, `"content":"hi"`) {
		t.Fatalf("missing content frame: %s", text)
	}
}

func TestStreamCrossProtocolAnthropicToOpenAI(t *testing.T) {
	env := newTestEnv(t)
	upstream := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"model\":\"claude-up\",\"usage\":{\"input_tokens\":5,\"output_tokens\":0}}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hello\"}}\n\n" +
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":2}}\n\n" +
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" {
			t.Errorf("path %s", r.URL.Path)
		}
		w.Header().Set("content-type", "text/event-stream")
		w.WriteHeader(200)
		_, _ = io.WriteString(w, upstream)
	}))
	defer up.Close()
	env.addRoute(t, "claude-test", "anthropic", up.URL, "claude-up", nil)

	resp, body := env.post(t, "/v1/chat/completions", map[string]any{
		"model": "claude-test", "stream": true,
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
	}, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	text := string(body)
	if !strings.Contains(text, `"object":"chat.completion.chunk"`) || !strings.Contains(text, `"content":"hello"`) {
		t.Fatalf("unexpected stream: %s", text)
	}
	if !strings.Contains(text, `"finish_reason":"stop"`) {
		t.Fatalf("missing finish reason mapping: %s", text)
	}
	if strings.Count(text, "[DONE]") != 1 || !strings.HasSuffix(text, "data: [DONE]\n\n") {
		t.Fatalf("want exactly one [DONE]: %s", text)
	}
	if strings.Contains(text, "message_start") {
		t.Fatalf("anthropic events leaked: %s", text)
	}
}

func TestStreamAnthropicClientHasNoDone(t *testing.T) {
	env := newTestEnv(t)
	upstream := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"model\":\"claude-up\",\"usage\":{\"input_tokens\":1,\"output_tokens\":0}}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"yo\"}}\n\n" +
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("content-type", "text/event-stream")
		w.WriteHeader(200)
		_, _ = io.WriteString(w, upstream)
	}))
	defer up.Close()
	env.addRoute(t, "claude-test", "anthropic", up.URL, "claude-up", nil)

	resp, body := env.post(t, "/v1/messages", map[string]any{
		"model": "claude-test", "stream": true, "max_tokens": 8,
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
	}, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	if strings.Contains(string(body), "[DONE]") {
		t.Fatalf("anthropic stream must not carry [DONE]: %s", body)
	}
	if !strings.Contains(string(body), "content_block_delta") {
		t.Fatalf("raw frame not forwarded: %s", body)
	}
}

func TestResponsesNativePassthrough(t *testing.T) {
	env := newTestEnv(t)
	upstream := `{"id":"resp_1","object":"response","status":"completed","model":"gpt-up","output":[{"type":"message","id":"msg_1","status":"completed","role":"assistant","content":[{"type":"output_text","text":"hi","annotations":[]}]}],"usage":{"input_tokens":3,"output_tokens":1,"total_tokens":4}}`
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/responses" {
			t.Errorf("path %s", r.URL.Path)
		}
		w.Header().Set("content-type", "application/json")
		_, _ = w.Write([]byte(upstream))
	}))
	defer up.Close()
	env.addRoute(t, "gpt-test", "openai", up.URL, "up-model",
		map[string]any{"responses_api": true})

	resp, body := env.post(t, "/v1/responses", map[string]any{
		"model": "gpt-test", "input": "hi",
	}, nil)
	if resp.StatusCode != 200 || string(body) != upstream {
		t.Fatalf("status %d body %s", resp.StatusCode, body)
	}
}

func TestResponsesConvertedNonStream(t *testing.T) {
	env := newTestEnv(t)
	var seen map[string]any
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(data, &seen)
		w.Header().Set("content-type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-1","model":"up-model","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":1,"total_tokens":4}}`))
	}))
	defer up.Close()
	env.addRoute(t, "gpt-test", "openai", up.URL, "up-model", nil)

	resp, body := env.post(t, "/v1/responses", map[string]any{
		"model": "gpt-test", "input": "hello", "instructions": "be nice",
	}, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	var out map[string]any
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatal(err)
	}
	if out["object"] != "response" || out["status"] != "completed" {
		t.Fatalf("unexpected response object: %s", body)
	}
	output, _ := out["output"].([]any)
	if len(output) != 1 {
		t.Fatalf("output %v", output)
	}
	item := output[0].(map[string]any)
	parts, _ := item["content"].([]any)
	if parts[0].(map[string]any)["text"] != "hi" {
		t.Fatalf("unexpected output: %s", body)
	}
	usage, _ := out["usage"].(map[string]any)
	if usage["input_tokens"] != json.Number("3") && usage["input_tokens"] != float64(3) {
		t.Fatalf("usage %v", usage)
	}
	msgs, _ := seen["messages"].([]any)
	if len(msgs) != 2 || msgs[0].(map[string]any)["role"] != "system" {
		t.Fatalf("instructions not mapped: %v", seen["messages"])
	}
}

func TestResponsesConvertedStream(t *testing.T) {
	env := newTestEnv(t)
	upstream := "data: {\"id\":\"1\",\"model\":\"up-model\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"},\"finish_reason\":null}]}\n\n" +
		"data: {\"id\":\"1\",\"model\":\"up-model\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
		"data: [DONE]\n\n"
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("content-type", "text/event-stream")
		w.WriteHeader(200)
		_, _ = io.WriteString(w, upstream)
	}))
	defer up.Close()
	env.addRoute(t, "gpt-test", "openai", up.URL, "up-model", nil)

	resp, body := env.post(t, "/v1/responses", map[string]any{
		"model": "gpt-test", "input": "hi", "stream": true,
	}, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	text := string(body)
	if strings.Contains(text, "[DONE]") {
		t.Fatalf("responses stream must not carry [DONE]: %s", text)
	}
	if !strings.Contains(text, "event: response.completed") {
		t.Fatalf("missing response.completed: %s", text)
	}
	if !strings.Contains(text, `"delta":"hi"`) {
		t.Fatalf("missing text delta: %s", text)
	}
}

func TestClampMaxTokensAndTags(t *testing.T) {
	env := newTestEnv(t)
	var seen map[string]any
	var headerTags string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		headerTags = r.Header.Get("x-litegate-tags")
		data, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(data, &seen)
		w.Header().Set("content-type", "application/json")
		_, _ = w.Write([]byte(`{"id":"1","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`))
	}))
	defer up.Close()
	cred, err := env.creds.Create(map[string]any{
		"name": "c", "protocol": "openai", "base_url": up.URL, "api_key": "k",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.routes.Create(map[string]any{
		"name": "gpt-test",
		"targets": []any{map[string]any{
			"credential": cred.ID, "upstream_model": "up-model",
		}},
	}); err != nil {
		t.Fatal(err)
	}
	capped, _, err := env.auth.CreateKey(map[string]any{
		"name": "capped", "max_tokens": int64(5), "tags": []any{"keytag"},
	})
	if err != nil {
		t.Fatal(err)
	}

	resp, body := env.postWithKey(t, "/v1/chat/completions", capped, map[string]any{
		"model": "gpt-test", "max_tokens": 100,
		"metadata": map[string]any{"tags": []any{"bodytag", "bad tag"}},
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
	}, map[string]string{"x-litegate-tags": "headtag"})
	if resp.StatusCode != 200 {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	if seen["max_tokens"] != float64(5) && seen["max_tokens"] != json.Number("5") {
		t.Fatalf("max_tokens not clamped: %v", seen["max_tokens"])
	}
	if _, ok := seen["metadata"]; ok {
		t.Fatalf("metadata.tags leaked upstream: %v", seen)
	}
	if headerTags != "" {
		t.Fatalf("x-litegate-tags must not reach the upstream: %q", headerTags)
	}
	if err := env.logs.Flush(); err != nil {
		t.Fatal(err)
	}
	page, err := env.logs.Logs(logs.LogQuery{Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 {
		t.Fatalf("want one log entry, got %d", len(page.Items))
	}
	tags, _ := page.Items[0]["tags"].([]any)
	got := map[string]bool{}
	for _, tag := range tags {
		got[tag.(string)] = true
	}
	for _, want := range []string{"headtag", "bodytag", "keytag"} {
		if !got[want] {
			t.Fatalf("missing tag %q in %v", want, tags)
		}
	}
	if got["bad tag"] {
		t.Fatalf("invalid tag kept: %v", tags)
	}
}

func TestStreamingFramesAreFlushed(t *testing.T) {
	env := newTestEnv(t)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("content-type", "text/event-stream")
		w.WriteHeader(200)
		fl, _ := w.(http.Flusher)
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"a\"}}]}\n\n")
		fl.Flush()
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer up.Close()
	env.addRoute(t, "gpt-test", "openai", up.URL, "up-model", nil)

	req, _ := http.NewRequest(http.MethodPost, env.url+"/v1/chat/completions",
		strings.NewReader(`{"model":"gpt-test","stream":true,"messages":[]}`))
	req.Header.Set("authorization", "Bearer "+env.key)
	resp, err := env.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	scanner := bufio.NewScanner(resp.Body)
	if !scanner.Scan() {
		t.Fatal("no first line")
	}
	if !strings.HasPrefix(scanner.Text(), "data: ") {
		t.Fatalf("unexpected first line %q", scanner.Text())
	}
}

func TestDashboardObservesCompletedRequest(t *testing.T) {
	env := newTestEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	env.dash.Start(ctx)

	sub, err := env.dash.Subscribe("", "admin")
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	<-sub.Frames() // initial snapshot

	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("content-type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-1","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":1,"total_tokens":4}}`))
	}))
	defer up.Close()
	env.addRoute(t, "gpt-test", "openai", up.URL, "up-model", nil)

	resp, body := env.post(t, "/v1/chat/completions", map[string]any{
		"model": "gpt-test", "messages": []any{map[string]any{"role": "user", "content": "hello"}},
	}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}

	deadline := time.After(5 * time.Second)
	for {
		select {
		case <-deadline:
			t.Fatal("no dashboard delta with traffic")
		case frame := <-sub.Frames():
			var f struct {
				Type  string `json:"type"`
				Cards struct {
					QPS float64 `json:"qps"`
				} `json:"cards"`
				TopModels []struct {
					Model string `json:"model"`
				} `json:"top_models"`
			}
			if err := json.Unmarshal(frame, &f); err != nil {
				t.Fatal(err)
			}
			if f.Type == "delta" && f.Cards.QPS > 0 {
				if len(f.TopModels) == 0 || f.TopModels[0].Model != "up-model" {
					t.Fatalf("top_models must use upstream model: %+v", f.TopModels)
				}
				return
			}
		}
	}
}

func TestDashboardSessionStreamLifecycle(t *testing.T) {
	env := newTestEnv(t)
	sub, err := env.dash.Subscribe("root", "admin")
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	<-sub.Frames() // initial snapshot

	upstream := "data: {\"id\":\"1\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"},\"finish_reason\":null}]}\n\n" +
		"data: {\"id\":\"1\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
		"data: {\"id\":\"1\",\"choices\":[],\"usage\":{\"prompt_tokens\":1,\"completion_tokens\":2,\"total_tokens\":3}}\n\n" +
		"data: [DONE]\n\n"
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("content-type", "text/event-stream")
		w.WriteHeader(200)
		_, _ = io.WriteString(w, upstream)
	}))
	defer up.Close()
	env.addRoute(t, "gpt-test", "openai", up.URL, "up-model", nil)

	resp, body := env.post(t, "/v1/chat/completions", map[string]any{
		"model": "gpt-test", "stream": true,
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
	}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}

	var events []string
	var delta strings.Builder
	deadline := time.After(5 * time.Second)
	for {
		select {
		case <-deadline:
			t.Fatalf("session events incomplete: %v", events)
		case frame := <-sub.Frames():
			var f struct {
				Type    string                  `json:"type"`
				Session *dashboard.SessionFrame `json:"session"`
			}
			if err := json.Unmarshal(frame, &f); err != nil {
				t.Fatal(err)
			}
			if f.Type != "session" || f.Session == nil {
				continue
			}
			events = append(events, f.Session.Event)
			switch f.Session.Event {
			case dashboard.SessionStart:
				if f.Session.Model != "gpt-test" || f.Session.Route != "gpt-test" ||
					f.Session.Key != "test" || f.Session.RequestID == "" {
					t.Fatalf("start event: %+v", f.Session)
				}
			case dashboard.SessionFirstToken:
				if f.Session.TTFTMs <= 0 {
					t.Fatalf("first token without ttft: %+v", f.Session)
				}
			case dashboard.SessionDelta:
				delta.WriteString(f.Session.Delta)
			case dashboard.SessionEnd:
				if f.Session.Status != 200 || f.Session.OutputTokens != 2 || f.Session.ElapsedMs <= 0 {
					t.Fatalf("end event: %+v", f.Session)
				}
				if f.Session.UpstreamModel != "up-model" || f.Session.Credential == "" {
					t.Fatalf("end event target detail: %+v", f.Session)
				}
				if !strings.Contains(delta.String(), "hi") {
					t.Fatalf("delta text %q (events %v)", delta.String(), events)
				}
				return
			}
		}
	}
}

// TestDashboardSessionEndKeepsEstimatedTokens covers upstreams that omit the
// usage chunk: end must keep the cumulative delta estimate instead of 0.
func TestDashboardSessionEndKeepsEstimatedTokens(t *testing.T) {
	env := newTestEnv(t)
	sub, err := env.dash.Subscribe("root", "admin")
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	<-sub.Frames() // initial snapshot

	upstream := "data: {\"id\":\"1\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hello world\"},\"finish_reason\":null}]}\n\n" +
		"data: {\"id\":\"1\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
		"data: [DONE]\n\n"
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("content-type", "text/event-stream")
		w.WriteHeader(200)
		_, _ = io.WriteString(w, upstream)
	}))
	defer up.Close()
	env.addRoute(t, "gpt-test", "openai", up.URL, "up-model", nil)

	resp, body := env.post(t, "/v1/chat/completions", map[string]any{
		"model": "gpt-test", "stream": true,
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
	}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}

	var lastDelta int64
	deadline := time.After(5 * time.Second)
	for {
		select {
		case <-deadline:
			t.Fatal("no session end event")
		case frame := <-sub.Frames():
			var f struct {
				Type    string                  `json:"type"`
				Session *dashboard.SessionFrame `json:"session"`
			}
			if err := json.Unmarshal(frame, &f); err != nil {
				t.Fatal(err)
			}
			if f.Type != "session" || f.Session == nil {
				continue
			}
			switch f.Session.Event {
			case dashboard.SessionDelta:
				if f.Session.Tokens <= 0 {
					t.Fatalf("delta tokens: %+v", f.Session)
				}
				lastDelta = f.Session.Tokens
			case dashboard.SessionEnd:
				// "hello world" is 11 runes, so ceil(11/4) = 3.
				if lastDelta != 3 {
					t.Fatalf("last delta tokens = %d, want 3", lastDelta)
				}
				if f.Session.Tokens != 3 || f.Session.Tokens != lastDelta {
					t.Fatalf("end tokens = %d, want %d: %+v", f.Session.Tokens, lastDelta, f.Session)
				}
				if f.Session.OutputTokens != 0 {
					t.Fatalf("usage-less output_tokens should stay 0: %+v", f.Session)
				}
				return
			}
		}
	}
}

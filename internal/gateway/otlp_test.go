package gateway

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/husanpao/llmgate/internal/obs/metrics"
	"github.com/husanpao/llmgate/internal/obs/otlp"
)

// otlpCollector records OTLP trace requests.
type otlpCollector struct {
	mu     sync.Mutex
	spans  int
	status int
}

func (c *otlpCollector) handler(w http.ResponseWriter, r *http.Request) {
	data, _ := io.ReadAll(r.Body)
	var body struct {
		ResourceSpans []struct {
			ScopeSpans []struct {
				Spans []map[string]any `json:"spans"`
			} `json:"scopeSpans"`
		} `json:"resourceSpans"`
	}
	_ = json.Unmarshal(data, &body)
	c.mu.Lock()
	for _, rs := range body.ResourceSpans {
		for _, ss := range rs.ScopeSpans {
			c.spans += len(ss.Spans)
		}
	}
	status := c.status
	c.mu.Unlock()
	w.WriteHeader(status)
}

func (c *otlpCollector) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.spans
}

// TestOTLPPerRequestExport proves the gateway submits one trace per proxied
// request when otlp_enabled is set (not only the /api/otlp/test endpoint).
func TestOTLPPerRequestExport(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("content-type", "application/json")
		_, _ = io.WriteString(w, completionBody)
	}))
	defer up.Close()
	col := &otlpCollector{status: http.StatusOK}
	collector := httptest.NewServer(http.HandlerFunc(col.handler))
	defer collector.Close()

	env := newTestEnv(t)
	env.addRoute(t, "gpt-otlp", "openai", up.URL, "up-model", nil)
	exporter := otlp.New(otlp.Options{
		Config: func() otlp.Config {
			return otlp.Config{Enabled: true, Endpoint: collector.URL}
		},
		Metrics: metrics.New(),
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	defer exporter.Close()
	env.h.otlp = exporter

	resp, body := env.post(t, "/v1/chat/completions", otlpChatRequest("gpt-otlp", "trace me"), nil)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	exporter.Flush()
	if got := col.count(); got != 2 {
		t.Fatalf("exported spans = %d, want 2 (root + attempt)", got)
	}
}

// TestOTLPFailureDoesNotAffectRequest proves a failing collector never changes
// the client response or the stored log.
func TestOTLPFailureDoesNotAffectRequest(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("content-type", "application/json")
		_, _ = io.WriteString(w, completionBody)
	}))
	defer up.Close()
	col := &otlpCollector{status: http.StatusInternalServerError}
	collector := httptest.NewServer(http.HandlerFunc(col.handler))
	defer collector.Close()

	env := newTestEnv(t)
	env.addRoute(t, "gpt-otlp-fail", "openai", up.URL, "up-model", nil)
	exporter := otlp.New(otlp.Options{
		Config: func() otlp.Config {
			return otlp.Config{Enabled: true, Endpoint: collector.URL}
		},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	defer exporter.Close()
	env.h.otlp = exporter

	req := otlpChatRequest("gpt-otlp-fail", "still works")
	resp, body := env.post(t, "/v1/chat/completions", req, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	exporter.Flush()
	if got := col.count(); got != 4 {
		t.Fatalf("collector received %d spans, want 4 (root + attempt, retried once)", got)
	}
	log := waitLog(t, env, resp)
	if toInt(log["status"]) != 200 {
		t.Fatalf("log status = %v", log["status"])
	}
}

func otlpChatRequest(model, content string) map[string]any {
	return map[string]any{
		"model":    model,
		"messages": []any{map[string]any{"role": "user", "content": content}},
	}
}

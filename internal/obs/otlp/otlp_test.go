package otlp

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/husanpao/llmgate/internal/obs/metrics"
)

type captured struct {
	path    string
	headers http.Header
	body    map[string]any
}

type collector struct {
	mu     sync.Mutex
	reqs   []captured
	status int
}

func newCollector(t *testing.T) (*collector, *httptest.Server) {
	t.Helper()
	c := &collector{status: http.StatusOK}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(data, &body)
		c.mu.Lock()
		c.reqs = append(c.reqs, captured{path: r.URL.Path, headers: r.Header.Clone(), body: body})
		status := c.status
		c.mu.Unlock()
		w.WriteHeader(status)
	}))
	t.Cleanup(srv.Close)
	return c, srv
}

func (c *collector) requests() []captured {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]captured, len(c.reqs))
	copy(out, c.reqs)
	return out
}

func testLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func staticConfig(cfg Config) func() Config { return func() Config { return cfg } }

func testLog() map[string]any {
	return map[string]any{
		"id": "log1", "format": "openai", "stream": false, "status": 200,
		"route": "gpt", "model": "gpt", "key_id": "k1", "key_name": "main",
		"client": "openai", "duration_ms": json.Number("120"),
		"credential": "c2", "upstream_model": "up-1", "session": "s1",
		"tags":          []string{"alpha"},
		"usage":         map[string]any{"input": 10, "output": 5, "cache_read": 2, "cache_write": 1, "reasoning": 0},
		"cost":          0.0001,
		"finish_reason": "stop",
		"model_ref":     []string{"openai", "up-1"},
		"cache_hit":     false,
		"attempt_list": []map[string]any{
			{"route": "gpt", "credential": "c1", "upstream_model": "up-1",
				"started_at": 1000, "duration_ms": 50, "ok": false, "kind": "server", "message": "boom"},
			{"route": "gpt", "credential": "c2", "upstream_model": "up-1",
				"started_at": 1050, "duration_ms": 70, "ok": true},
		},
	}
}

func testExporter(srv *httptest.Server, cfg Config) *Exporter {
	return New(Options{
		Config:  staticConfig(cfg),
		Metrics: metrics.New(),
		Logger:  testLogger(),
		Pricing: func(provider, model string) (Prices, bool) {
			if provider != "openai" || model != "up-1" {
				return Prices{}, false
			}
			return Prices{Input: 1, Output: 2, CacheRead: 0.5, CacheWrite: 0.5}, true
		},
		Credential: func(id string) (CredentialInfo, bool) {
			if id == "c1" {
				return CredentialInfo{Name: "first", Provider: "openai", Protocol: "openai"}, true
			}
			if id == "c2" {
				return CredentialInfo{Name: "second", Protocol: "anthropic"}, true
			}
			return CredentialInfo{}, false
		},
	})
}

func spansOf(t *testing.T, c captured) []any {
	t.Helper()
	rs, _ := c.body["resourceSpans"].([]any)
	if len(rs) != 1 {
		t.Fatalf("resourceSpans = %v", c.body)
	}
	group, _ := rs[0].(map[string]any)
	scopes, _ := group["scopeSpans"].([]any)
	if len(scopes) != 1 {
		t.Fatalf("scopeSpans = %v", group)
	}
	scope, _ := scopes[0].(map[string]any)
	spans, _ := scope["spans"].([]any)
	return spans
}

func attrOf(span map[string]any, key string) (any, bool) {
	list, _ := span["attributes"].([]any)
	for _, item := range list {
		attr, ok := item.(map[string]any)
		if !ok || attr["key"] != key {
			continue
		}
		value, _ := attr["value"].(map[string]any)
		for _, k := range []string{"stringValue", "intValue", "boolValue", "doubleValue", "arrayValue"} {
			if v, ok := value[k]; ok {
				return v, true
			}
		}
	}
	return nil, false
}

// TestExporterSpans covers the whole trace: root span, both attempts, GenAI and
// Langfuse attributes, cost details, traceparent propagation and headers.
func TestExporterSpans(t *testing.T) {
	c, srv := newCollector(t)
	cfg := Config{Enabled: true, Endpoint: srv.URL, Bodies: true,
		Headers: "Authorization=Bearer%20tok, x-org=team"}
	e := testExporter(srv, cfg)
	defer e.Close()

	messages := map[string]any{
		"request":  map[string]any{"messages": []any{map[string]any{"role": "user", "content": "hi"}}},
		"response": "hello",
	}
	e.Submit(testLog(), messages, Extra{
		StartedAt:   1000,
		Traceparent: "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01",
	})
	e.Flush()

	reqs := c.requests()
	if len(reqs) != 1 || reqs[0].path != "/v1/traces" {
		t.Fatalf("requests = %+v", reqs)
	}
	if got := reqs[0].headers.Get("Authorization"); got != "Bearer tok" {
		t.Fatalf("authorization = %q", got)
	}
	if got := reqs[0].headers.Get("x-org"); got != "team" {
		t.Fatalf("x-org = %q", got)
	}
	spans := spansOf(t, reqs[0])
	if len(spans) != 3 {
		t.Fatalf("spans = %d, want 3", len(spans))
	}
	root, _ := spans[0].(map[string]any)
	if root["name"] != "litegate.request" {
		t.Fatalf("root name = %v", root["name"])
	}
	if root["traceId"] != "4bf92f3577b34da6a3ce929d0e0e4736" {
		t.Fatalf("traceId = %v", root["traceId"])
	}
	if root["parentSpanId"] != "00f067aa0ba902b7" {
		t.Fatalf("parentSpanId = %v", root["parentSpanId"])
	}
	if v, _ := attrOf(root, "litegate.request_id"); v != "log1" {
		t.Fatalf("request id attr = %v", v)
	}
	if v, _ := attrOf(root, "langfuse.trace.input"); !strings.Contains(v.(string), `"content":"hi"`) {
		t.Fatalf("trace input = %v", v)
	}
	if v, _ := attrOf(root, "langfuse.trace.output"); v != "hello" {
		t.Fatalf("trace output = %v", v)
	}
	if v, _ := attrOf(root, "langfuse.session.id"); v != "s1" {
		t.Fatalf("session = %v", v)
	}
	if v, ok := attrOf(root, "litegate.cache_hit"); !ok || v != false {
		t.Fatalf("cache_hit = %v", v)
	}

	first, _ := spans[1].(map[string]any)
	if first["name"] != "litegate.attempt" || first["parentSpanId"] != root["spanId"] {
		t.Fatalf("first attempt = %v", first)
	}
	if v, _ := attrOf(first, "litegate.outcome"); v != "server" {
		t.Fatalf("first outcome = %v", v)
	}
	if v, _ := attrOf(first, "gen_ai.system"); v != "openai" {
		t.Fatalf("first gen_ai.system = %v", v)
	}
	if _, ok := attrOf(first, "gen_ai.usage.input_tokens"); ok {
		t.Fatalf("failed attempt must not carry usage")
	}

	final, _ := spans[2].(map[string]any)
	if v, _ := attrOf(final, "litegate.outcome"); v != "ok" {
		t.Fatalf("final outcome = %v", v)
	}
	if v, _ := attrOf(final, "gen_ai.usage.input_tokens"); v != "10" {
		t.Fatalf("input tokens = %v", v)
	}
	if v, _ := attrOf(final, "gen_ai.response.finish_reasons"); v == nil {
		t.Fatalf("finish_reasons missing")
	}
	details, ok := attrOf(final, "langfuse.observation.cost_details")
	if !ok || !strings.Contains(details.(string), `"input"`) {
		t.Fatalf("cost details = %v", details)
	}
	if v, _ := attrOf(final, "langfuse.observation.model.name"); v != "up-1" {
		t.Fatalf("observation model = %v", v)
	}
}

// TestExporterBodiesDisabled proves otlp_bodies=false never exports content.
func TestExporterBodiesDisabled(t *testing.T) {
	c, srv := newCollector(t)
	e := testExporter(srv, Config{Enabled: true, Endpoint: srv.URL, Bodies: false})
	defer e.Close()
	e.Submit(testLog(), map[string]any{"request": map[string]any{"x": "y"}, "response": "hidden"},
		Extra{StartedAt: 1000})
	e.Flush()
	spans := spansOf(t, c.requests()[0])
	for _, item := range spans {
		span, _ := item.(map[string]any)
		for _, key := range []string{"langfuse.trace.input", "langfuse.trace.output",
			"langfuse.observation.input", "langfuse.observation.output"} {
			if _, ok := attrOf(span, key); ok {
				t.Fatalf("%v must be absent when bodies are off", key)
			}
		}
	}
}

// TestExporterDisabled proves nothing is sent while otlp_enabled is false.
func TestExporterDisabled(t *testing.T) {
	c, srv := newCollector(t)
	e := testExporter(srv, Config{Enabled: false, Endpoint: srv.URL})
	defer e.Close()
	e.Submit(testLog(), nil, Extra{})
	e.Flush()
	if len(c.requests()) != 0 {
		t.Fatalf("disabled exporter sent %d requests", len(c.requests()))
	}
}

// TestExporterRetriesOnce proves a failed export is retried exactly once and
// then dropped without blocking the caller.
func TestExporterRetriesOnce(t *testing.T) {
	c, srv := newCollector(t)
	c.status = http.StatusInternalServerError
	registry := metrics.New()
	e := New(Options{
		Config:  staticConfig(Config{Enabled: true, Endpoint: srv.URL}),
		Metrics: registry,
		Logger:  testLogger(),
	})
	defer e.Close()
	e.Submit(testLog(), nil, Extra{StartedAt: 1000})
	e.Flush()
	if got := len(c.requests()); got != 2 {
		t.Fatalf("requests = %d, want 2 (one retry)", got)
	}
	var buf bytes.Buffer
	if err := registry.Render(&buf); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "litegate_otlp_dropped_total 3") {
		t.Fatalf("dropped counter missing:\n%s", buf.String())
	}
}

// TestExporterStripsBodies proves the queue byte cap strips body attributes
// before dropping a span.
func TestExporterStripsBodies(t *testing.T) {
	c, srv := newCollector(t)
	e := testExporter(srv, Config{Enabled: true, Endpoint: srv.URL, Bodies: true, QueueMaxBytes: 3000})
	defer e.Close()
	long := strings.Repeat("x", 5000)
	messages := map[string]any{"request": map[string]any{"blob": long}, "response": long}
	e.Submit(testLog(), messages, Extra{StartedAt: 1000})
	e.Flush()
	spans := spansOf(t, c.requests()[0])
	root, _ := spans[0].(map[string]any)
	if _, ok := attrOf(root, "langfuse.trace.input"); ok {
		t.Fatalf("body should have been stripped")
	}
	if v, _ := attrOf(root, "litegate.request_id"); v != "log1" {
		t.Fatalf("non-body attributes must survive: %v", v)
	}
}

// TestMetricPoints covers counters, histograms and gauges on the wire.
func TestMetricPoints(t *testing.T) {
	c, srv := newCollector(t)
	e := testExporter(srv, Config{Endpoint: srv.URL})
	defer e.Close()

	registry := metrics.New()
	registry.Counter("litegate_requests_total", metrics.Label{Key: "status", Value: "200"}).Inc()
	registry.Histogram("litegate_request_duration_seconds").Observe(1500)
	registry.Gauge("litegate_active_streams").Set(1)
	e.opts.Metrics = registry

	e.pushMetrics(Config{Endpoint: srv.URL})
	reqs := c.requests()
	if len(reqs) != 1 || reqs[0].path != "/v1/metrics" {
		t.Fatalf("requests = %+v", reqs)
	}
	rms, _ := reqs[0].body["resourceMetrics"].([]any)
	scope, _ := rms[0].(map[string]any)["scopeMetrics"].([]any)[0].(map[string]any)
	list, _ := scope["metrics"].([]any)
	if len(list) != 3 {
		t.Fatalf("metrics = %d, want 3", len(list))
	}
	sum := metricNamed(t, list, "litegate_requests_total")
	if v, ok := sum["sum"].(map[string]any); !ok || v["aggregationTemporality"] != float64(2) {
		t.Fatalf("sum metric = %v", sum)
	}
	hist := metricNamed(t, list, "litegate_request_duration_seconds")
	if _, ok := hist["histogram"]; !ok {
		t.Fatalf("histogram missing: %v", hist)
	}
	if _, ok := metricNamed(t, list, "litegate_active_streams")["gauge"]; !ok {
		t.Fatalf("gauge missing")
	}
}

func metricNamed(t *testing.T, list []any, name string) map[string]any {
	t.Helper()
	for _, item := range list {
		m, _ := item.(map[string]any)
		if m["name"] == name {
			return m
		}
	}
	t.Fatalf("metric %s missing", name)
	return nil
}

// TestMetricDataPointShapes proves integral values use asInt and scaled values
// use asDouble.
func TestMetricDataPointShapes(t *testing.T) {
	c, srv := newCollector(t)
	e := testExporter(srv, Config{Endpoint: srv.URL})
	defer e.Close()
	registry := metrics.New()
	registry.Counter("litegate_requests_total", metrics.Label{Key: "status", Value: "200"}).Add(2)
	registry.Counter("litegate_cost_usd_total").Add(2500000)
	registry.Histogram("litegate_request_duration_seconds").Observe(1500)
	registry.Gauge("litegate_active_streams").Set(4)
	e.opts.Metrics = registry
	e.pushMetrics(Config{Endpoint: srv.URL})
	rms, _ := c.requests()[0].body["resourceMetrics"].([]any)
	scope, _ := rms[0].(map[string]any)["scopeMetrics"].([]any)[0].(map[string]any)
	list, _ := scope["metrics"].([]any)

	requests := metricNamed(t, list, "litegate_requests_total")
	points, _ := requests["sum"].(map[string]any)["dataPoints"].([]any)
	if point, _ := points[0].(map[string]any); point["asInt"] != "2" {
		t.Fatalf("counter point = %v", point)
	}
	cost := metricNamed(t, list, "litegate_cost_usd_total")
	costPoints, _ := cost["sum"].(map[string]any)["dataPoints"].([]any)
	if point, _ := costPoints[0].(map[string]any); point["asDouble"] != 2.5 {
		t.Fatalf("cost point = %v", point)
	}
	hist := metricNamed(t, list, "litegate_request_duration_seconds")
	hpoints, _ := hist["histogram"].(map[string]any)["dataPoints"].([]any)
	hp, _ := hpoints[0].(map[string]any)
	if hp["sum"] != 1.5 || hp["count"] != "1" {
		t.Fatalf("histogram point = %v", hp)
	}
	counts, _ := hp["bucketCounts"].([]any)
	if len(counts) != 12 || counts[len(counts)-1] != "1" {
		t.Fatalf("bucket counts = %v", counts)
	}
	active := metricNamed(t, list, "litegate_active_streams")
	gpoints, _ := active["gauge"].(map[string]any)["dataPoints"].([]any)
	if point, _ := gpoints[0].(map[string]any); point["asInt"] != "4" {
		t.Fatalf("gauge point = %v", point)
	}
}

// TestParseHeaders covers the percent-decoded `k=v` setting.
func TestParseHeaders(t *testing.T) {
	got := ParseHeaders("Authorization=Bearer%20abc, X-Org=team%2C1, bad, =empty")
	want := [][2]string{{"authorization", "Bearer abc"}, {"x-org", "team,1"}}
	if len(got) != len(want) {
		t.Fatalf("headers = %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("headers[%d] = %v, want %v", i, got[i], want[i])
		}
	}
}

// TestParseTraceparent covers the W3C validation rules.
func TestParseTraceparent(t *testing.T) {
	for _, bad := range []string{"", "00-00000000000000000000000000000000-00f067aa0ba902b7-01",
		"00-4bf92f3577b34da6a3ce929d0e0e4736-0000000000000000-01",
		"01-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"} {
		if _, _, ok := parseTraceparent(bad); ok {
			t.Fatalf("%q must be rejected", bad)
		}
	}
	id, parent, ok := parseTraceparent("00-4BF92F3577B34DA6A3CE929D0E0E4736-00F067AA0BA902B7-01")
	if !ok || id != "4bf92f3577b34da6a3ce929d0e0e4736" || parent != "00f067aa0ba902b7" {
		t.Fatalf("parse = %q %q %v", id, parent, ok)
	}
}

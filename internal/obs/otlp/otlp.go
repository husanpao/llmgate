// Package otlp exports one OpenTelemetry trace per proxied request and the
// Prometheus metrics to an OTLP/HTTP (JSON) collector, compatible with Langfuse's
// OTel ingestion.
//
// It mirrors lg_otlp and lg_otlp_metrics: a request produces the parent span
// litegate.request plus one litegate.attempt per upstream try (failed and
// fallback tries included); attributes use the GenAI conventions plus the
// Langfuse ones. Spans are batched (at most 100 or 1 s), a failed export is
// retried once and then dropped, and the queue is capped by bytes. Export
// failures never affect the client request.
package otlp

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/husanpao/llmgate/internal/obs/metrics"
)

// Tunables mirrored from lg_otlp.
const (
	batch          = 100
	flushInterval  = time.Second
	maxQueueSpans  = 10000
	maxBodyBytes   = 262144
	fixedSpanBytes = 2048
	defaultMaxByte = 67108864
)

// bodyKeys are the attributes dropped when the queue grows past half its byte
// cap (lg_otlp BODY_KEYS).
var bodyKeys = map[string]bool{
	"langfuse.trace.input":        true,
	"langfuse.trace.output":       true,
	"langfuse.observation.input":  true,
	"langfuse.observation.output": true,
}

// Config is the runtime OTLP configuration, re-read on every use so setting
// changes take effect without a restart.
type Config struct {
	Enabled         bool
	Endpoint        string
	Headers         string
	Bodies          bool
	QueueMaxBytes   int64
	MetricsEnabled  bool
	MetricsInterval time.Duration
}

// Prices is one catalog price row in micro-dollars per million tokens.
type Prices struct {
	Input      float64
	Output     float64
	CacheRead  float64
	CacheWrite float64
}

// CredentialInfo is the credential metadata attached to attempt spans.
type CredentialInfo struct {
	Name     string
	Provider string
	Protocol string
}

// Extra carries request facts that are not part of the stored log.
type Extra struct {
	StartedAt   int64
	EndedAt     int64
	Traceparent string
}

// Options are the exporter dependencies.
type Options struct {
	Config     func() Config
	Metrics    *metrics.Registry
	Pricing    func(provider, model string) (Prices, bool)
	Credential func(id string) (CredentialInfo, bool)
	Logger     *slog.Logger
	Client     *http.Client
	// Now is overridable in tests.
	Now func() time.Time
}

type queuedSpan struct {
	span map[string]any
	size int64
}

// Exporter batches and sends spans and metrics.
type Exporter struct {
	opts   Options
	client *http.Client
	now    func() time.Time

	mu    sync.Mutex
	queue []queuedSpan
	bytes int64

	wake        chan struct{}
	stop        chan struct{}
	done        chan struct{}
	metricsDone chan struct{}
	stopOnce    sync.Once
}

// New builds and starts the exporter. Call Close to flush and stop it.
func New(opts Options) *Exporter {
	log := opts.Logger
	if log == nil {
		log = slog.Default()
	}
	opts.Logger = log
	client := opts.Client
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	e := &Exporter{
		opts: opts, client: client, now: now,
		wake: make(chan struct{}, 1), stop: make(chan struct{}),
		done: make(chan struct{}), metricsDone: make(chan struct{}),
	}
	go e.loop()
	go e.metricsLoop()
	return e
}

// Close flushes pending spans and stops the background goroutines.
func (e *Exporter) Close() {
	e.stopOnce.Do(func() { close(e.stop) })
	<-e.done
	<-e.metricsDone
}

// Flush sends the queued spans immediately (tests and shutdown).
func (e *Exporter) Flush() { e.flush() }

// Submit builds the spans of one finished request and queues them. Build and
// export failures are logged and dropped, never returned.
func (e *Exporter) Submit(log map[string]any, messages map[string]any, extra Extra) {
	cfg := e.config()
	if !cfg.Enabled || strings.TrimSpace(cfg.Endpoint) == "" {
		return
	}
	var spans []map[string]any
	func() {
		defer func() {
			if r := recover(); r != nil {
				e.opts.Logger.Warn("otlp: building spans failed", "error", r)
				spans = nil
			}
		}()
		spans = buildSpans(e, cfg, log, messages, extra)
	}()
	if len(spans) == 0 {
		return
	}
	e.enqueue(spans, cfg)
}

func (e *Exporter) config() Config {
	if e.opts.Config == nil {
		return Config{}
	}
	return e.opts.Config()
}

func (e *Exporter) inc(name string, labels ...metrics.Label) {
	if e.opts.Metrics != nil {
		e.opts.Metrics.Counter(name, labels...).Add(1)
	}
}

func (e *Exporter) add(name string, n int64) {
	if n > 0 && e.opts.Metrics != nil {
		e.opts.Metrics.Counter(name).Add(n)
	}
}

func (e *Exporter) enqueue(spans []map[string]any, cfg Config) {
	maxBytes := cfg.QueueMaxBytes
	if maxBytes <= 0 {
		maxBytes = defaultMaxByte
	}
	threshold := maxBytes / 2
	dropped, stripped := int64(0), int64(0)

	e.mu.Lock()
	for _, span := range spans {
		size := spanSize(span)
		if e.bytes+size > threshold {
			if smaller := stripBody(span); spanSize(smaller) < size {
				span, size = smaller, spanSize(smaller)
				stripped++
			}
		}
		if e.bytes+size > maxBytes || len(e.queue) >= maxQueueSpans {
			dropped++
			continue
		}
		e.queue = append(e.queue, queuedSpan{span: span, size: size})
		e.bytes += size
	}
	pending := len(e.queue)
	e.mu.Unlock()

	e.add("litegate_otlp_dropped_total", dropped)
	e.add("litegate_otlp_stripped_total", stripped)
	if pending >= batch {
		select {
		case e.wake <- struct{}{}:
		default:
		}
	}
}

func (e *Exporter) loop() {
	defer close(e.done)
	ticker := time.NewTicker(flushInterval)
	defer ticker.Stop()
	for {
		select {
		case <-e.stop:
			e.flush()
			return
		case <-e.wake:
			e.flush()
		case <-ticker.C:
			e.flush()
		}
	}
}

func (e *Exporter) flush() {
	e.mu.Lock()
	queued := e.queue
	e.queue = nil
	e.bytes = 0
	e.mu.Unlock()
	if len(queued) == 0 {
		return
	}
	spans := make([]map[string]any, len(queued))
	for i, q := range queued {
		spans[i] = q.span
	}
	cfg := e.config()
	if strings.TrimSpace(cfg.Endpoint) == "" {
		e.add("litegate_otlp_dropped_total", int64(len(spans)))
		return
	}
	err := e.send(cfg, "/v1/traces", tracePayload(spans))
	if err != nil {
		err = e.send(cfg, "/v1/traces", tracePayload(spans)) // retry once
	}
	if err != nil {
		e.add("litegate_otlp_dropped_total", int64(len(spans)))
		e.opts.Logger.Warn("otlp: export failed", "spans", len(spans), "error", err)
		return
	}
	e.add("litegate_otlp_exported_total", int64(len(spans)))
}

func tracePayload(spans []map[string]any) map[string]any {
	return map[string]any{"resourceSpans": []any{map[string]any{
		"resource": map[string]any{"attributes": attrs(map[string]any{"service.name": "litegate"})},
		"scopeSpans": []any{map[string]any{
			"scope": map[string]any{"name": "litegate"},
			"spans": spans,
		}},
	}}}
}

func (e *Exporter) send(cfg Config, path string, body map[string]any) error {
	payload, err := json.Marshal(body)
	if err != nil {
		return err
	}
	endpoint := strings.TrimRight(strings.TrimSpace(cfg.Endpoint), "/")
	req, err := http.NewRequest(http.MethodPost, endpoint+path, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("content-type", "application/json")
	for _, kv := range ParseHeaders(cfg.Headers) {
		req.Header.Set(kv[0], kv[1])
	}
	resp, err := e.client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode >= 300 {
		return &statusError{status: resp.Status}
	}
	return nil
}

type statusError struct{ status string }

func (e *statusError) Error() string { return "collector returned " + e.status }

// ParseHeaders parses the `k=v, k2=v2` setting, percent-decoding values
// (lg_otlp:parse_headers/1).
func ParseHeaders(raw string) [][2]string {
	var out [][2]string
	for _, part := range strings.Split(raw, ",") {
		kv := strings.SplitN(part, "=", 2)
		if len(kv) != 2 {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(kv[0]))
		if key == "" {
			continue
		}
		value := strings.TrimSpace(kv[1])
		if decoded, err := url.PathUnescape(value); err == nil {
			value = decoded
		}
		out = append(out, [2]string{key, value})
	}
	return out
}

// spanSize estimates the queue footprint of one span: the body attribute bytes
// plus the fixed overhead (lg_otlp:span_size/1).
func spanSize(span map[string]any) int64 {
	size := int64(fixedSpanBytes)
	list, _ := span["attributes"].([]any)
	for _, item := range list {
		attr, ok := item.(map[string]any)
		if !ok {
			continue
		}
		key, _ := attr["key"].(string)
		if !bodyKeys[key] {
			continue
		}
		value, _ := attr["value"].(map[string]any)
		if text, ok := value["stringValue"].(string); ok {
			size += int64(len(text))
		}
	}
	return size
}

// stripBody drops the four body attributes (lg_otlp:strip_body/1).
func stripBody(span map[string]any) map[string]any {
	list, ok := span["attributes"].([]any)
	if !ok {
		return span
	}
	kept := make([]any, 0, len(list))
	for _, item := range list {
		attr, ok := item.(map[string]any)
		if !ok {
			continue
		}
		key, _ := attr["key"].(string)
		if bodyKeys[key] {
			continue
		}
		kept = append(kept, item)
	}
	out := make(map[string]any, len(span))
	for k, v := range span {
		out[k] = v
	}
	out["attributes"] = kept
	return out
}

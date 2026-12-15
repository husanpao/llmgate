// Package metrics implements the Prometheus exposition of the gateway.
//
// The metric names, help texts, histogram buckets and value scales are the ones
// the Erlang implementation declares in lg_metrics:defs/0, so existing
// dashboards keep working. Series are looked up by name and label set; callers
// on hot paths can cache the returned handles, which makes an increment a single
// atomic add with no allocation.
package metrics

import (
	"fmt"
	"io"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

// Type is the Prometheus metric type.
type Type uint8

const (
	// Counter is a monotonically increasing value.
	TypeCounter Type = iota
	// Histogram samples observations into cumulative buckets.
	TypeHistogram
	// Gauge is a value that can go up and down.
	TypeGauge
)

// Def describes one metric.
type Def struct {
	Name    string
	Help    string
	Type    Type
	Buckets []float64
	// Scale divides the stored integer on export (milliseconds to seconds,
	// micro-dollars to dollars).
	Scale float64
}

// Defs lists every metric in the order the reference module declares them.
var Defs = []Def{
	{Name: "litegate_requests_total", Type: TypeCounter,
		Help: "Proxy requests by route, endpoint format and HTTP status"},
	{Name: "litegate_request_duration_seconds", Type: TypeHistogram,
		Help:    "Proxy request duration",
		Buckets: []float64{0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 120, 300}, Scale: 1000},
	{Name: "litegate_ttft_seconds", Type: TypeHistogram,
		Help:    "Streaming time to first output token",
		Buckets: []float64{0.1, 0.25, 0.5, 1, 2, 5, 10, 30, 60}, Scale: 1000},
	{Name: "litegate_upstream_attempts_total", Type: TypeCounter,
		Help: "Upstream attempts by credential and outcome"},
	{Name: "litegate_tokens_total", Type: TypeCounter,
		Help: "Tokens by route and type (input, output, cache_read, cache_write)"},
	{Name: "litegate_cost_usd_total", Type: TypeCounter,
		Help: "Cost in USD by route", Scale: 1000000},
	{Name: "litegate_cache_requests_total", Type: TypeCounter,
		Help: "Response cache lookups by route and result (hit, miss)"},
	{Name: "litegate_rate_limited_total", Type: TypeCounter,
		Help: "Requests rejected by rate limits or budgets"},
	{Name: "litegate_active_streams", Type: TypeGauge,
		Help: "Streaming responses in progress"},
	{Name: "litegate_redactions_total", Type: TypeCounter,
		Help: "Secret values replaced with placeholders before forwarding upstream"},
	{Name: "litegate_redact_blocked_total", Type: TypeCounter,
		Help: "Requests rejected by the redaction policy (a type with action block), by type"},
	{Name: "litegate_redact_ner_total", Type: TypeCounter,
		Help: "Small-model PII detection for redaction by result (found, none, timeout, error) and action (pass, rules, blocked)"},
	{Name: "litegate_otlp_exported_total", Type: TypeCounter,
		Help: "Spans exported over OTLP"},
	{Name: "litegate_otlp_dropped_total", Type: TypeCounter,
		Help: "Spans dropped by the OTLP exporter (queue full or export failed)"},
	{Name: "litegate_otlp_stripped_total", Type: TypeCounter,
		Help: "Spans stripped of body content by the OTLP exporter (queue above 50% byte cap)"},
	{Name: "litegate_out_throttled_total", Type: TypeCounter,
		Help: "Requests throttled by the adaptive outbound rate limiter"},
	{Name: "litegate_store_degraded_total", Type: TypeCounter,
		Help: "Store writes degraded under backlog (level: soft drops messages, search docs and cache; hard keeps usage only; index drops search batches)"},
	{Name: "litegate_admit_store_errors_total", Type: TypeCounter,
		Help: "Flow-control store read errors (fail-open) by operation"},
	{Name: "litegate_store_write_errors_total", Type: TypeCounter,
		Help: "Store batch write errors by cask"},
	{Name: "litegate_upstream_timeouts_total", Type: TypeCounter,
		Help: "Upstream timeouts and size limits by phase (first_byte, idle, total, too_large)"},
	{Name: "litegate_client_closed_total", Type: TypeCounter,
		Help: "Requests ended because the client disconnected before completion"},
	{Name: "litegate_classifier_skipped_total", Type: TypeCounter,
		Help: "Intent classification skipped because the classifier circuit breaker is open"},
	{Name: "litegate_upstream_connections_total", Type: TypeCounter,
		Help: "Upstream connection checkouts by result (reused from pool, new)"},
	{Name: "litegate_alert_dropped_total", Type: TypeCounter,
		Help: "Alert notifications dropped because the sender queue is full"},
	{Name: "litegate_http_pool_idle_connections", Type: TypeGauge,
		Help: "Idle upstream connections by host"},
	{Name: "litegate_credential_inflight", Type: TypeGauge,
		Help: "Requests in flight per upstream credential"},
	{Name: "litegate_credential_queued", Type: TypeGauge,
		Help: "Requests queued per upstream credential"},
	{Name: "litegate_cooling_targets", Type: TypeGauge,
		Help: "Upstream targets in cooldown"},
	{Name: "litegate_out_qpm", Type: TypeGauge,
		Help: "Outbound requests per minute by credential and model"},
}

// Label is one label pair.
type Label struct {
	Key   string
	Value string
}

// Counter is a cached counter series.
type Counter struct{ v *atomic.Int64 }

// Inc adds one.
func (c *Counter) Inc() { c.v.Add(1) }

// Add adds n.
func (c *Counter) Add(n int64) { c.v.Add(n) }

// Histogram is a cached histogram series. Observations are integers in the
// metric's stored unit (milliseconds for the seconds histograms).
type Histogram struct {
	def *Def
	s   *histogramSample
}

// Observe records one value.
func (h *Histogram) Observe(v int64) {
	if h.s == nil {
		return
	}
	i := len(h.def.Buckets)
	for j, b := range h.def.Buckets {
		if float64(v) <= b*h.def.Scale {
			i = j
			break
		}
	}
	h.s.bucket[i].Add(1)
	h.s.sum.Add(v)
	h.s.count.Add(1)
}

// Gauge is a cached gauge series.
type Gauge struct{ v *atomic.Int64 }

// Set replaces the value.
func (g *Gauge) Set(v int64) { g.v.Store(v) }

// Add adds n.
func (g *Gauge) Add(n int64) { g.v.Add(n) }

// Inc adds one.
func (g *Gauge) Inc() { g.v.Add(1) }

// Dec subtracts one.
func (g *Gauge) Dec() { g.v.Add(-1) }

type counterSample struct {
	labels []Label
	v      atomic.Int64
}

type histogramSample struct {
	labels []Label
	sum    atomic.Int64
	count  atomic.Int64
	bucket []atomic.Int64
}

type gaugeSample struct {
	labels []Label
	v      atomic.Int64
}

type metricData struct {
	def        *Def
	mu         sync.RWMutex
	counters   map[string]*counterSample
	histograms map[string]*histogramSample
	gauges     map[string]*gaugeSample
}

// Registry holds every series.
type Registry struct {
	mu   sync.RWMutex
	data map[string]*metricData
}

// Default is the process-wide registry.
var Default = New()

// New builds an empty registry holding the built-in definitions.
func New() *Registry {
	r := &Registry{data: make(map[string]*metricData, len(Defs))}
	for i := range Defs {
		r.data[Defs[i].Name] = &metricData{def: &Defs[i]}
	}
	// The reference always exports active_streams (the ETS table size), so the
	// series exists before the first streaming request.
	r.Gauge("litegate_active_streams").Set(0)
	return r
}

func (r *Registry) metric(name string) *metricData {
	r.mu.RLock()
	m := r.data[name]
	r.mu.RUnlock()
	if m != nil {
		return m
	}
	// Unknown names are ignored rather than created: the exposition only shows
	// declared metrics, exactly like the reference implementation.
	return nil
}

func labelKey(labels []Label) string {
	if len(labels) == 0 {
		return ""
	}
	var b strings.Builder
	for _, l := range labels {
		b.WriteString(l.Key)
		b.WriteByte('=')
		b.WriteString(l.Value)
		b.WriteByte(0)
	}
	return b.String()
}

func sortedCopy(labels []Label) []Label {
	out := make([]Label, len(labels))
	copy(out, labels)
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

// Counter returns (creating on first use) the counter series.
func (r *Registry) Counter(name string, labels ...Label) *Counter {
	m := r.metric(name)
	if m == nil {
		return &Counter{v: new(atomic.Int64)}
	}
	key := labelKey(labels)
	m.mu.RLock()
	s := m.counters[key]
	m.mu.RUnlock()
	if s != nil {
		return &Counter{v: &s.v}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.counters == nil {
		m.counters = map[string]*counterSample{}
	}
	if s = m.counters[key]; s == nil {
		s = &counterSample{labels: sortedCopy(labels)}
		m.counters[key] = s
	}
	return &Counter{v: &s.v}
}

// Histogram returns (creating on first use) the histogram series.
func (r *Registry) Histogram(name string, labels ...Label) *Histogram {
	m := r.metric(name)
	if m == nil || m.def.Type != TypeHistogram {
		return &Histogram{}
	}
	key := labelKey(labels)
	m.mu.RLock()
	s := m.histograms[key]
	m.mu.RUnlock()
	if s == nil {
		m.mu.Lock()
		if m.histograms == nil {
			m.histograms = map[string]*histogramSample{}
		}
		if s = m.histograms[key]; s == nil {
			s = &histogramSample{
				labels: sortedCopy(labels),
				bucket: make([]atomic.Int64, len(m.def.Buckets)+1),
			}
			m.histograms[key] = s
		}
		m.mu.Unlock()
	}
	return &Histogram{def: m.def, s: s}
}

// Gauge returns (creating on first use) the gauge series.
func (r *Registry) Gauge(name string, labels ...Label) *Gauge {
	m := r.metric(name)
	if m == nil {
		return &Gauge{v: new(atomic.Int64)}
	}
	key := labelKey(labels)
	m.mu.RLock()
	s := m.gauges[key]
	m.mu.RUnlock()
	if s != nil {
		return &Gauge{v: &s.v}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.gauges == nil {
		m.gauges = map[string]*gaugeSample{}
	}
	if s = m.gauges[key]; s == nil {
		s = &gaugeSample{labels: sortedCopy(labels)}
		m.gauges[key] = s
	}
	return &Gauge{v: &s.v}
}

// gaugeOrder is the order lg_metrics renders the gauge callbacks in.
var gaugeOrder = []string{
	"litegate_active_streams",
	"litegate_http_pool_idle_connections",
	"litegate_credential_inflight",
	"litegate_credential_queued",
	"litegate_cooling_targets",
	"litegate_out_qpm",
}

// Render writes the Prometheus text exposition (version 0.0.4).
//
// Counters and histograms come out in name order, then the gauges, then the Go
// runtime gauges that replace the BEAM ones, exactly like lg_metrics:render/0.
func (r *Registry) Render(w io.Writer) error {
	bw := &errWriter{w: w}
	names := make([]string, 0, len(Defs))
	for i := range Defs {
		if Defs[i].Type != TypeGauge {
			names = append(names, Defs[i].Name)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		if err := r.renderMetric(bw, defOf(name)); err != nil {
			return err
		}
	}
	for _, name := range gaugeOrder {
		if err := r.renderMetric(bw, defOf(name)); err != nil {
			return err
		}
	}
	renderRuntime(bw)
	return bw.err
}

func defOf(name string) *Def {
	for i := range Defs {
		if Defs[i].Name == name {
			return &Defs[i]
		}
	}
	return nil
}

// Sample is one counter or gauge series in an OTLP snapshot. Value is already
// scaled to export units; Integral is true when the reference would expose it as
// an integer (no scale), which OTLP encodes as asInt instead of asDouble.
type Sample struct {
	Name     string
	Labels   []Label
	Value    float64
	Integral bool
}

// HistogramSample is one histogram series with cumulative bucket counts, the
// shape lg_otlp_metrics:points/1 consumes.
type HistogramSample struct {
	Name    string
	Labels  []Label
	Count   int64
	Sum     float64
	Buckets []HistogramBucket
}

// HistogramBucket is one cumulative bucket; Inf marks the open-ended bucket.
type HistogramBucket struct {
	Bound float64
	Count int64
	Inf   bool
}

// Snapshot is the metrics state exported over OTLP (lg_metrics:snapshot/0).
type Snapshot struct {
	Counters   []Sample
	Histograms []HistogramSample
	Gauges     []Sample
}

// Snapshot copies every series with values converted to export units, mirroring
// lg_metrics:snapshot/0: counter scale is applied, histogram sums are scaled and
// buckets are cumulative including the +Inf bucket.
func (r *Registry) Snapshot() Snapshot {
	var snap Snapshot
	names := make([]string, 0, len(Defs))
	for i := range Defs {
		names = append(names, Defs[i].Name)
	}
	sort.Strings(names)
	for _, name := range names {
		m := r.metric(name)
		if m == nil {
			continue
		}
		scale := m.def.Scale
		if scale == 0 {
			scale = 1
		}
		m.mu.RLock()
		switch m.def.Type {
		case TypeCounter:
			for _, k := range sortedKeys(m.counters) {
				s := m.counters[k]
				snap.Counters = append(snap.Counters, Sample{
					Name: name, Labels: s.labels,
					Value:    float64(s.v.Load()) / scale,
					Integral: scale == 1,
				})
			}
		case TypeGauge:
			for _, k := range sortedKeys(m.gauges) {
				s := m.gauges[k]
				snap.Gauges = append(snap.Gauges, Sample{
					Name: name, Labels: s.labels,
					Value: float64(s.v.Load()), Integral: true,
				})
			}
		case TypeHistogram:
			for _, k := range sortedKeys(m.histograms) {
				s := m.histograms[k]
				point := HistogramSample{
					Name: name, Labels: s.labels, Count: s.count.Load(),
					Sum: float64(s.sum.Load()) / scale,
				}
				cum := int64(0)
				for i, bound := range m.def.Buckets {
					cum += s.bucket[i].Load()
					point.Buckets = append(point.Buckets, HistogramBucket{Bound: bound, Count: cum})
				}
				cum += s.bucket[len(m.def.Buckets)].Load()
				point.Buckets = append(point.Buckets, HistogramBucket{Count: cum, Inf: true})
				snap.Histograms = append(snap.Histograms, point)
			}
		}
		m.mu.RUnlock()
	}
	return snap
}

func (r *Registry) renderMetric(w *errWriter, d *Def) error {
	m := r.metric(d.Name)
	if m == nil {
		return nil
	}
	typ := "counter"
	switch d.Type {
	case TypeHistogram:
		typ = "histogram"
	case TypeGauge:
		typ = "gauge"
	}
	w.printf("# HELP %s %s\n# TYPE %s %s\n", d.Name, d.Help, d.Name, typ)
	m.mu.RLock()
	defer m.mu.RUnlock()
	switch d.Type {
	case TypeCounter:
		for _, k := range sortedKeys(m.counters) {
			s := m.counters[k]
			w.printf("%s%s %d\n", d.Name, formatLabels(s.labels), s.v.Load())
		}
	case TypeGauge:
		for _, k := range sortedKeys(m.gauges) {
			s := m.gauges[k]
			w.printf("%s%s %d\n", d.Name, formatLabels(s.labels), s.v.Load())
		}
	case TypeHistogram:
		for _, k := range sortedKeys(m.histograms) {
			s := m.histograms[k]
			cum := int64(0)
			for i, b := range d.Buckets {
				cum += s.bucket[i].Load()
				w.printf("%s_bucket%s %d\n", d.Name,
					formatLabels(appendLabel(s.labels, "le", num(b))), cum)
			}
			cum += s.bucket[len(d.Buckets)].Load()
			w.printf("%s_bucket%s %d\n", d.Name, formatLabels(appendLabel(s.labels, "le", "+Inf")), cum)
			w.printf("%s_sum%s %s\n", d.Name, formatLabels(s.labels),
				num(scaleFloat(float64(s.sum.Load()), d.Scale)))
			w.printf("%s_count%s %d\n", d.Name, formatLabels(s.labels), s.count.Load())
		}
	}
	return nil
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func appendLabel(labels []Label, key, value string) []Label {
	out := make([]Label, len(labels)+1)
	copy(out, labels)
	out[len(labels)] = Label{Key: key, Value: value}
	return out
}

func formatLabels(labels []Label) string {
	if len(labels) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteByte('{')
	for i, l := range labels {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(l.Key)
		b.WriteString(`="`)
		b.WriteString(escape(l.Value))
		b.WriteByte('"')
	}
	b.WriteByte('}')
	return b.String()
}

func escape(v string) string {
	if !strings.ContainsAny(v, "\\\"\n") {
		return v
	}
	var b strings.Builder
	for _, r := range v {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '\n':
			b.WriteString(`\n`)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func scaleFloat(v, scale float64) float64 {
	if scale == 0 || scale == 1 {
		return v
	}
	return v / scale
}

func num(v float64) string {
	if v == float64(int64(v)) {
		return strconv.FormatInt(int64(v), 10)
	}
	return strconv.FormatFloat(v, 'g', -1, 64)
}

// renderRuntime replaces the BEAM gauges with the closest Go runtime values so
// the series names dashboards query stay present. Go has no ETS tables or atom
// table, so those two report zero; the run queue length is not exposed by the
// runtime scheduler.
func renderRuntime(w *errWriter) {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	types := []struct {
		name string
		v    uint64
	}{
		{"total", ms.Sys},
		{"processes", ms.StackInuse},
		{"binary", ms.HeapInuse},
		{"ets", 0},
		{"atom", 0},
		{"code", ms.HeapSys},
	}
	w.printf("# HELP litegate_vm_memory_bytes BEAM memory by type\n")
	w.printf("# TYPE litegate_vm_memory_bytes gauge\n")
	for _, t := range types {
		w.printf("litegate_vm_memory_bytes{type=\"%s\"} %d\n", t.name, t.v)
	}
	w.printf("# HELP litegate_vm_processes BEAM process count\n")
	w.printf("# TYPE litegate_vm_processes gauge\n")
	w.printf("litegate_vm_processes %d\n", runtime.NumGoroutine())
	w.printf("# HELP litegate_vm_run_queue Total run queue length\n")
	w.printf("# TYPE litegate_vm_run_queue gauge\n")
	w.printf("litegate_vm_run_queue 0\n")
}

type errWriter struct {
	w   io.Writer
	err error
}

func (e *errWriter) printf(format string, args ...any) {
	if e.err != nil {
		return
	}
	_, e.err = fmt.Fprintf(e.w, format, args...)
}

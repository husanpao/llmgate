package metrics

import (
	"strings"
	"testing"
)

func TestCounterAndGauge(t *testing.T) {
	r := New()
	c := r.Counter("litegate_requests_total", Label{"route", "gpt-4o"}, Label{"status", "200"})
	c.Inc()
	c.Add(2)
	g := r.Gauge("litegate_active_streams")
	g.Inc()
	g.Inc()
	g.Dec()

	var b strings.Builder
	if err := r.Render(&b); err != nil {
		t.Fatalf("render: %v", err)
	}
	out := b.String()
	for _, want := range []string{
		"# HELP litegate_requests_total Proxy requests by route, endpoint format and HTTP status",
		"# TYPE litegate_requests_total counter",
		`litegate_requests_total{route="gpt-4o",status="200"} 3`,
		"litegate_active_streams 1",
		"litegate_vm_processes ",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
}

func TestHistogramCumulativeBuckets(t *testing.T) {
	r := New()
	h := r.Histogram("litegate_request_duration_seconds", Label{"route", "r"})
	h.Observe(50)
	h.Observe(150)
	h.Observe(1200)
	h.Observe(500000)

	var b strings.Builder
	if err := r.Render(&b); err != nil {
		t.Fatalf("render: %v", err)
	}
	out := b.String()
	for _, want := range []string{
		`litegate_request_duration_seconds_bucket{route="r",le="0.1"} 1`,
		`litegate_request_duration_seconds_bucket{route="r",le="0.25"} 2`,
		`litegate_request_duration_seconds_bucket{route="r",le="2.5"} 3`,
		`litegate_request_duration_seconds_bucket{route="r",le="+Inf"} 4`,
		`litegate_request_duration_seconds_sum{route="r"} 501.4`,
		`litegate_request_duration_seconds_count{route="r"} 4`,
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
}

func TestUnknownMetricIgnored(t *testing.T) {
	r := New()
	r.Counter("not_a_metric", Label{"a", "b"}).Inc()
	var b strings.Builder
	if err := r.Render(&b); err != nil {
		t.Fatalf("render: %v", err)
	}
	if strings.Contains(b.String(), "not_a_metric") {
		t.Fatal("unknown metric must not be exported")
	}
}

func TestLabelEscaping(t *testing.T) {
	r := New()
	r.Counter("litegate_requests_total", Label{"route", `a"b\c`}).Inc()
	var b strings.Builder
	if err := r.Render(&b); err != nil {
		t.Fatalf("render: %v", err)
	}
	if !strings.Contains(b.String(), `route="a\"b\\c"`) {
		t.Fatalf("labels not escaped:\n%s", b.String())
	}
}

func BenchmarkCachedCounterInc(b *testing.B) {
	r := New()
	c := r.Counter("litegate_requests_total", Label{"route", "bench"}, Label{"status", "200"})
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		c.Inc()
	}
}

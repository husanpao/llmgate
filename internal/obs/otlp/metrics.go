package otlp

import (
	"strconv"
	"time"

	"github.com/husanpao/llmgate/internal/obs/metrics"
)

// metricsLoop pushes the Prometheus snapshot on the configured interval
// (lg_otlp_metrics gen_server). A push failure is only logged: the same
// cumulative values are resent next tick, so nothing is lost.
func (e *Exporter) metricsLoop() {
	defer close(e.metricsDone)
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	last := e.now()
	for {
		select {
		case <-e.stop:
			return
		case <-ticker.C:
			cfg := e.config()
			if !cfg.MetricsEnabled || cfg.Endpoint == "" || cfg.MetricsInterval <= 0 {
				last = e.now()
				continue
			}
			if e.now().Sub(last) >= cfg.MetricsInterval {
				e.pushMetrics(cfg)
				last = e.now()
			}
		}
	}
}

func (e *Exporter) pushMetrics(cfg Config) {
	if e.opts.Metrics == nil {
		return
	}
	points := metricPoints(e.opts.Metrics.Snapshot())
	if len(points) == 0 {
		return
	}
	body := map[string]any{"resourceMetrics": []any{map[string]any{
		"resource": map[string]any{"attributes": attrs(map[string]any{"service.name": "litegate"})},
		"scopeMetrics": []any{map[string]any{
			"scope":   map[string]any{"name": "litegate"},
			"metrics": points,
		}},
	}}}
	if err := e.send(cfg, "/v1/metrics", body); err != nil {
		e.opts.Logger.Warn("otlp metrics: export failed", "metrics", len(points), "error", err)
	}
}

// metricPoints converts a snapshot into OTLP metrics: counters are monotonic
// cumulative sums, histograms cumulative buckets and gauges are gauges
// (lg_otlp_metrics:points/1).
func metricPoints(snap metrics.Snapshot) []any {
	nano := strconv.FormatInt(time.Now().UnixNano(), 10)
	points := make([]any, 0, len(snap.Counters)+len(snap.Histograms)+len(snap.Gauges))
	for _, s := range snap.Counters {
		points = append(points, map[string]any{
			"name": s.Name,
			"sum": map[string]any{
				"dataPoints":             []any{dataPoint(s, nano)},
				"aggregationTemporality": 2,
				"isMonotonic":            true,
			},
		})
	}
	for _, h := range snap.Histograms {
		counts := make([]string, 0, len(h.Buckets))
		bounds := make([]float64, 0, len(h.Buckets))
		for _, b := range h.Buckets {
			counts = append(counts, strconv.FormatInt(b.Count, 10))
			if !b.Inf {
				bounds = append(bounds, b.Bound)
			}
		}
		points = append(points, map[string]any{
			"name": h.Name,
			"histogram": map[string]any{
				"dataPoints": []any{map[string]any{
					"attributes":     labelAttrs(h.Labels),
					"timeUnixNano":   nano,
					"count":          strconv.FormatInt(h.Count, 10),
					"sum":            h.Sum,
					"bucketCounts":   counts,
					"explicitBounds": bounds,
				}},
				"aggregationTemporality": 2,
			},
		})
	}
	for _, s := range snap.Gauges {
		points = append(points, map[string]any{
			"name":  s.Name,
			"gauge": map[string]any{"dataPoints": []any{dataPoint(s, nano)}},
		})
	}
	return points
}

func dataPoint(s metrics.Sample, nano string) map[string]any {
	dp := map[string]any{
		"attributes":   labelAttrs(s.Labels),
		"timeUnixNano": nano,
	}
	if s.Integral {
		dp["asInt"] = strconv.FormatInt(int64(s.Value), 10)
	} else {
		dp["asDouble"] = s.Value
	}
	return dp
}

func labelAttrs(labels []metrics.Label) []any {
	values := make(map[string]any, len(labels))
	for _, l := range labels {
		values[l.Key] = l.Value
	}
	return attrs(values)
}

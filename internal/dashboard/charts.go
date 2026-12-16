package dashboard

import (
	"sort"
	"time"
)

// ChartPoint is one one-second point of the dashboard chart series. The
// console renders requests, tokens, latency, errors, cost, cache hits and
// concurrency from these points.
type ChartPoint struct {
	TS           int64   `json:"ts"`
	Requests     int64   `json:"requests"`
	InputTokens  int64   `json:"input_tokens"`
	OutputTokens int64   `json:"output_tokens"`
	Tokens       int64   `json:"tokens"`
	Errors       int64   `json:"errors"`
	Requests4xx  int64   `json:"requests_4xx"`
	Requests5xx  int64   `json:"requests_5xx"`
	ErrorRate    float64 `json:"error_rate"`
	CostUSD      float64 `json:"cost_usd"`
	P50Ms        int64   `json:"p50_ms"`
	P95Ms        int64   `json:"p95_ms"`
	TTFTP95Ms    int64   `json:"ttft_p95_ms"`
	CacheHits    int64   `json:"cache_hits"`
	CacheRead    int64   `json:"cache_read_tokens"`
	Concurrency  int64   `json:"concurrency"`
	Streams      int64   `json:"streams"`
}

// ChartTotals aggregates the five-minute trend window behind the charts.
type ChartTotals struct {
	WindowS      int     `json:"window_s"`
	Requests     int64   `json:"requests"`
	InputTokens  int64   `json:"input_tokens"`
	OutputTokens int64   `json:"output_tokens"`
	Tokens       int64   `json:"tokens"`
	CacheRead    int64   `json:"cache_read_tokens"`
	CacheWrite   int64   `json:"cache_write_tokens"`
	Errors       int64   `json:"errors"`
	Requests4xx  int64   `json:"requests_4xx"`
	Requests5xx  int64   `json:"requests_5xx"`
	ErrorRate    float64 `json:"error_rate"`
	P50Ms        int64   `json:"p50_ms"`
	P95Ms        int64   `json:"p95_ms"`
	P99Ms        int64   `json:"p99_ms"`
	TTFTP95Ms    int64   `json:"ttft_p95_ms"`
	CostUSD      float64 `json:"cost_usd"`
	CacheHits    int64   `json:"cache_hits"`
	CacheHitRate float64 `json:"cache_hit_rate"`
	Inflight     int64   `json:"inflight"`
	Streams      int64   `json:"streams"`
}

// Charts is the chart payload of one snapshot/delta frame. Series holds the
// last chartWindowS one-second points (delta frames carry only the newest
// chartDeltaS points); consumers merge points by ts.
type Charts struct {
	WindowS int          `json:"window_s"`
	Series  []ChartPoint `json:"series"`
	Totals  ChartTotals  `json:"totals"`
}

// connSample is the per-second concurrency sample stored for the chart series.
// The key "" holds the global sample, other keys are user ids.
type connSample struct {
	Inflight int64
	Streams  int64
}

// chartsLocked builds the chart payload. Callers must hold h.mu.
func (h *Hub) chartsLocked(user string, admin bool, nowMS, fromMS int64, trend *series) *Charts {
	fromSec := fromMS / 1000
	nowSec := nowMS / 1000
	if fromSec < nowSec-int64(chartWindowS)-1 {
		fromSec = nowSec - int64(chartWindowS) - 1
	}
	points := make([]ChartPoint, 0, nowSec-fromSec+1)
	for sec := fromSec; sec <= nowSec; sec++ {
		p := ChartPoint{TS: sec * 1000}
		if b := h.buckets[sec]; b != nil {
			var agg series
			for k, s := range b.series {
				if !admin && k.User != user {
					continue
				}
				agg.add(s)
			}
			p.Requests = agg.Requests
			p.InputTokens = agg.Input
			p.OutputTokens = agg.Output
			p.Tokens = agg.Input + agg.Output
			p.Errors = agg.Errors
			p.ErrorRate = ratio(agg.Errors, agg.Requests)
			p.CostUSD = agg.Cost
			p.P50Ms = quantile(&agg, 0.50)
			p.P95Ms = quantile(&agg, 0.95)
			p.TTFTP95Ms = quantileHist(&agg.TTFT, 0.95)
			p.CacheHits = agg.CacheHits
			p.CacheRead = agg.CacheRead
			for k, s := range b.statuses {
				if !admin && k.User != user {
					continue
				}
				switch {
				case k.Status >= 500:
					p.Requests5xx += s.Requests
				case k.Status >= 400:
					p.Requests4xx += s.Requests
				}
			}
		}
		scopeKey := ""
		if !admin {
			scopeKey = user
		}
		if sample, ok := h.conns[sec][scopeKey]; ok {
			p.Concurrency = sample.Inflight
			p.Streams = sample.Streams
		} else if sec == nowSec {
			p.Concurrency, p.Streams = h.activeCountsLocked(user, admin)
		}
		points = append(points, p)
	}
	inflight, streams := h.activeCountsLocked(user, admin)
	var requests4xx, requests5xx int64
	trendFrom := nowSec - int64(trendWindow/time.Second)
	for sec, b := range h.buckets {
		if sec < trendFrom {
			continue
		}
		for k, s := range b.statuses {
			if !admin && k.User != user {
				continue
			}
			switch {
			case k.Status >= 500:
				requests5xx += s.Requests
			case k.Status >= 400:
				requests4xx += s.Requests
			}
		}
	}
	return &Charts{
		WindowS: chartWindowS,
		Series:  points,
		Totals: ChartTotals{
			WindowS:      int(trendWindow / time.Second),
			Requests:     trend.Requests,
			InputTokens:  trend.Input,
			OutputTokens: trend.Output,
			Tokens:       trend.Input + trend.Output,
			CacheRead:    trend.CacheRead,
			CacheWrite:   trend.CacheWrite,
			Errors:       trend.Errors,
			Requests4xx:  requests4xx,
			Requests5xx:  requests5xx,
			ErrorRate:    ratio(trend.Errors, trend.Requests),
			P50Ms:        quantile(trend, 0.50),
			P95Ms:        quantile(trend, 0.95),
			P99Ms:        quantile(trend, 0.99),
			TTFTP95Ms:    quantileHist(&trend.TTFT, 0.95),
			CostUSD:      trend.Cost,
			CacheHits:    trend.CacheHits,
			CacheHitRate: ratio(trend.CacheHits, trend.Requests),
			Inflight:     inflight,
			Streams:      streams,
		},
	}
}

// activeCountsLocked returns the in-flight and streaming request counts for a
// scope. Callers must hold h.mu.
func (h *Hub) activeCountsLocked(user string, admin bool) (int64, int64) {
	var inflight, streams int64
	for _, a := range h.active {
		if !admin && a.UserID != user {
			continue
		}
		inflight++
		if a.Stream {
			streams++
		}
	}
	return inflight, streams
}

// sampleConcurrencyLocked records the per-second concurrency samples used by
// the chart series. Callers must hold h.mu.
func (h *Hub) sampleConcurrencyLocked(sec int64) {
	sample := map[string]connSample{}
	var all connSample
	for _, a := range h.active {
		all.Inflight++
		if a.Stream {
			all.Streams++
		}
		per := sample[a.UserID]
		per.Inflight++
		if a.Stream {
			per.Streams++
		}
		sample[a.UserID] = per
	}
	sample[""] = all
	h.conns[sec] = sample
}

// topKeys renders the busiest API keys of the trend window.
func topKeys(keys map[string]*series) []map[string]any {
	type item struct {
		name string
		s    *series
	}
	items := make([]item, 0, len(keys))
	for name, s := range keys {
		if name == "" {
			continue
		}
		items = append(items, item{name, s})
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].s.Requests != items[j].s.Requests {
			return items[i].s.Requests > items[j].s.Requests
		}
		return items[i].name < items[j].name
	})
	if len(items) > 5 {
		items = items[:5]
	}
	out := make([]map[string]any, 0, len(items))
	for _, it := range items {
		out = append(out, map[string]any{
			"key": it.name, "requests": it.s.Requests,
			"tokens": it.s.Input + it.s.Output, "errors": it.s.Errors,
			"cost_usd": it.s.Cost,
		})
	}
	return out
}

// topStatuses renders the most frequent HTTP status codes of the trend window.
func topStatuses(statuses map[int]*series) []map[string]any {
	type item struct {
		code int
		s    *series
	}
	items := make([]item, 0, len(statuses))
	for code, s := range statuses {
		items = append(items, item{code, s})
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].s.Requests != items[j].s.Requests {
			return items[i].s.Requests > items[j].s.Requests
		}
		return items[i].code < items[j].code
	})
	if len(items) > 5 {
		items = items[:5]
	}
	out := make([]map[string]any, 0, len(items))
	for _, it := range items {
		out = append(out, map[string]any{
			"status": it.code, "requests": it.s.Requests, "errors": it.s.Errors,
		})
	}
	return out
}

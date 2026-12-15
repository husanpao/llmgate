package logs

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
)

// latBounds are the latency histogram upper bounds in milliseconds; the last
// bucket is open ended. The reference reuses them for TTFT percentiles too.
var latBounds = []int64{250, 500, 1000, 2000, 5000, 10000, 30000, 60000, 120000}

const bucketCount = 10 // len(latBounds) closed buckets plus the open one

// USAGE bounds for a query.
const dayMS = 86400000

// usageKey identifies one hourly row: either a dimension row (all of Tag and
// Client empty), a tag row (Tag set) or a client row (Client set).
type usageKey struct {
	Hour       int64
	KeyID      string
	UserID     string
	Route      string
	Credential string
	Model      string
	Tag        string
	Client     string
}

type usageCounters struct {
	Requests     int64
	Errors       int64
	Input        int64
	Output       int64
	CacheRead    int64
	CacheWrite   int64
	Cost         float64
	DurationMs   int64
	CacheHits    int64
	SavedUSD     float64
	Images       int64
	Chars        int64
	PlanRequests int64
	PlanUSD      float64
	Streams      int64
	Lat          [bucketCount]int64
	TTFT         [bucketCount]int64
}

func (u *usageCounters) add(o usageCounters) {
	u.Requests += o.Requests
	u.Errors += o.Errors
	u.Input += o.Input
	u.Output += o.Output
	u.CacheRead += o.CacheRead
	u.CacheWrite += o.CacheWrite
	u.Cost += o.Cost
	u.DurationMs += o.DurationMs
	u.CacheHits += o.CacheHits
	u.SavedUSD += o.SavedUSD
	u.Images += o.Images
	u.Chars += o.Chars
	u.PlanRequests += o.PlanRequests
	u.PlanUSD += o.PlanUSD
	u.Streams += o.Streams
	for i := range u.Lat {
		u.Lat[i] += o.Lat[i]
		u.TTFT[i] += o.TTFT[i]
	}
}

// latencyBucket counts how many bounds the value exceeds.
func latencyBucket(ms int64) int {
	n := 0
	for _, b := range latBounds {
		if ms > b {
			n++
		}
	}
	return n
}

// usageDelta derives the counters of one logged request (lg_store:usage_delta/1).
func usageDelta(log map[string]any) usageCounters {
	usage := mapField(log, "usage")
	duration := intField(log, "duration_ms")
	out := usageCounters{
		Requests:     1,
		Input:        intField(usage, "input"),
		Output:       intField(usage, "output"),
		CacheRead:    intField(usage, "cache_read"),
		CacheWrite:   intField(usage, "cache_write"),
		Cost:         floatField(log, "cost"),
		DurationMs:   duration,
		CacheHits:    boolToInt(boolField(log, "cache_hit")),
		SavedUSD:     floatField(log, "saved_usd"),
		Images:       intField(usage, "images"),
		Chars:        intField(usage, "chars"),
		PlanRequests: boolToInt(boolField(log, "plan")),
		PlanUSD:      floatField(log, "plan_usd"),
	}
	if log["error"] != nil {
		out.Errors = 1
	}
	out.Lat[latencyBucket(duration)] = 1
	// TTFT is only meaningful for streamed responses: for non-streaming requests
	// it equals the total duration and would bias the percentiles.
	if boolField(log, "stream") {
		if v, ok := log["ttft_ms"]; ok && v != nil {
			ttft := intField(log, "ttft_ms")
			out.Streams = 1
			out.TTFT[latencyBucket(ttft)] = 1
		}
	}
	return out
}

func boolToInt(v bool) int64 {
	if v {
		return 1
	}
	return 0
}

func encodeBuckets(b [bucketCount]int64) string {
	var sb strings.Builder
	for i, v := range b {
		if i > 0 {
			sb.WriteByte(',')
		}
		sb.WriteString(strconv.FormatInt(v, 10))
	}
	return sb.String()
}

func decodeBuckets(s string, out *[bucketCount]int64) {
	if s == "" {
		return
	}
	for i, part := range strings.Split(s, ",") {
		if i >= bucketCount {
			return
		}
		if n, err := strconv.ParseInt(part, 10, 64); err == nil {
			out[i] = n
		}
	}
}

// percentile estimates a quantile from the bucket counts with linear
// interpolation inside the bucket, matching lg_store:percentile/3.
func percentile(counts [bucketCount]int64, q float64) any {
	total := int64(0)
	for _, c := range counts {
		total += c
	}
	if total == 0 {
		return nil
	}
	target := q * float64(total)
	lower := []int64{0, 250, 500, 1000, 2000, 5000, 10000, 30000, 60000, 120000}
	cum := int64(0)
	for i, c := range counts {
		if c > 0 && float64(cum+c) >= target {
			if i+1 < len(lower) {
				lo, hi := float64(lower[i]), float64(lower[i+1])
				return int64(math.Round(lo + (hi-lo)*(target-float64(cum))/float64(c)))
			}
			return lower[i]
		}
		cum += c
	}
	return lower[len(lower)-1]
}

// UsageQuery is the parsed query string of GET /api/usage.
type UsageQuery struct {
	From, To                          int64
	KeyID, UserID, Route, Tag, Client string
	GroupBy                           []string
}

// Usage aggregates hourly rows. The result is one object per group and always
// carries every counter plus the latency percentiles, like lg_store:usage/1.
func (w *Writer) Usage(q UsageQuery) ([]map[string]any, error) {
	if err := w.Flush(); err != nil {
		return nil, err
	}
	now := nowMS()
	if q.To == 0 {
		q.To = now + 1
	}
	if q.From == 0 {
		q.From = q.To - dayMS
	}
	filters := map[string]string{}
	for k, v := range map[string]string{
		"key_id": q.KeyID, "user_id": q.UserID, "route": q.Route, "tag": q.Tag, "client": q.Client,
	} {
		if v != "" {
			filters[k] = v
		}
	}
	side := "dim"
	if _, ok := filters["tag"]; ok || contains(q.GroupBy, "tag") {
		side = "tag"
	} else if _, ok := filters["client"]; ok || contains(q.GroupBy, "client") {
		side = "client"
	}

	rows, err := w.loadUsageRows(q.From, q.To)
	if err != nil {
		return nil, err
	}
	groups := map[string]*usageCounters{}
	values := map[string]map[string]any{}
	for _, r := range rows {
		if !r.matchesSide(side) {
			continue
		}
		row := r.dimensionMap(side)
		if !matchesFilters(row, filters) {
			continue
		}
		gkey, gvals := groupOf(q.GroupBy, r)
		c := groups[gkey]
		if c == nil {
			c = &usageCounters{}
			groups[gkey] = c
			values[gkey] = gvals
		}
		c.add(r.counters)
	}
	keys := make([]string, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]map[string]any, 0, len(keys))
	for _, k := range keys {
		c := groups[k]
		row := map[string]any{}
		for field, v := range values[k] {
			row[field] = v
		}
		putCounters(row, *c)
		out = append(out, row)
	}
	return out, nil
}

func putCounters(row map[string]any, c usageCounters) {
	row["requests"] = c.Requests
	row["errors"] = c.Errors
	row["input"] = c.Input
	row["output"] = c.Output
	row["cache_read"] = c.CacheRead
	row["cache_write"] = c.CacheWrite
	row["cost"] = c.Cost
	row["duration_ms"] = c.DurationMs
	row["cache_hits"] = c.CacheHits
	row["saved_usd"] = c.SavedUSD
	row["images"] = c.Images
	row["chars"] = c.Chars
	row["plan_requests"] = c.PlanRequests
	row["plan_usd"] = c.PlanUSD
	row["streams"] = c.Streams
	row["p50_ms"] = percentile(c.Lat, 0.5)
	row["p95_ms"] = percentile(c.Lat, 0.95)
	row["ttft_p50_ms"] = percentile(c.TTFT, 0.5)
	row["ttft_p95_ms"] = percentile(c.TTFT, 0.95)
}

type usageRow struct {
	hour     int64
	keyID    string
	userID   string
	route    string
	cred     string
	model    string
	tag      string
	client   string
	counters usageCounters
}

func (r usageRow) matchesSide(side string) bool {
	switch side {
	case "tag":
		return r.tag != ""
	case "client":
		return r.client != ""
	default:
		return r.tag == "" && r.client == ""
	}
}

func (r usageRow) dimensionMap(side string) map[string]any {
	out := map[string]any{"hour": r.hour * 3600000}
	switch side {
	case "tag":
		out["tag"] = r.tag
	case "client":
		out["client"] = r.client
	default:
		out["key_id"] = nullable(r.keyID)
		out["user_id"] = nullable(r.userID)
		out["route"] = nullable(r.route)
		out["credential"] = nullable(r.cred)
		out["model"] = nullable(r.model)
	}
	return out
}

func nullable(v string) any {
	if v == "" {
		return nil
	}
	return v
}

func matchesFilters(row map[string]any, filters map[string]string) bool {
	for k, want := range filters {
		got, _ := row[k].(string)
		if got != want {
			return false
		}
	}
	return true
}

func groupOf(groupBy []string, r usageRow) (string, map[string]any) {
	if len(groupBy) == 0 {
		return "", map[string]any{}
	}
	var key strings.Builder
	vals := make(map[string]any, len(groupBy))
	for _, g := range groupBy {
		var v any
		switch g {
		case "hour":
			v = r.hour * 3600000
			key.WriteString(fmt.Sprintf("%020d", r.hour))
		case "day":
			v = (r.hour / 24) * dayMS
			key.WriteString(fmt.Sprintf("%020d", r.hour/24))
		case "key_id":
			v = nullable(r.keyID)
			key.WriteString(r.keyID)
		case "user_id":
			v = nullable(r.userID)
			key.WriteString(r.userID)
		case "route":
			v = nullable(r.route)
			key.WriteString(r.route)
		case "credential":
			v = nullable(r.cred)
			key.WriteString(r.cred)
		case "model":
			v = nullable(r.model)
			key.WriteString(r.model)
		case "tag":
			v = nullable(r.tag)
			key.WriteString(r.tag)
		case "client":
			v = nullable(r.client)
			key.WriteString(r.client)
		}
		vals[g] = v
		key.WriteByte(0)
	}
	return key.String(), vals
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

const usageColumns = `hour, key_id, user_id, route, credential, model, tag, client,
	` + usageCounterColumns

// usageCounterColumns are the aggregated values, in scan order.
const usageCounterColumns = `requests, errors, tokens_in, tokens_out, cache_read, cache_write, cost_usd,
	duration_ms, cache_hits, saved_usd, images, chars, plan_requests, plan_usd, streams,
	lat_buckets, ttft_buckets`

func (w *Writer) loadUsageRows(from, to int64) ([]usageRow, error) {
	rows, err := w.db.SQLDB().Query(
		`SELECT `+usageColumns+` FROM usage_hour WHERE hour >= ? AND hour <= ?`,
		hourOf(from), hourOf(to-1))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []usageRow
	for rows.Next() {
		var (
			r         usageRow
			lat, ttft string
		)
		if err := rows.Scan(&r.hour, &r.keyID, &r.userID, &r.route, &r.cred, &r.model, &r.tag, &r.client,
			&r.counters.Requests, &r.counters.Errors, &r.counters.Input, &r.counters.Output,
			&r.counters.CacheRead, &r.counters.CacheWrite, &r.counters.Cost, &r.counters.DurationMs,
			&r.counters.CacheHits, &r.counters.SavedUSD, &r.counters.Images, &r.counters.Chars,
			&r.counters.PlanRequests, &r.counters.PlanUSD, &r.counters.Streams, &lat, &ttft); err != nil {
			return nil, err
		}
		decodeBuckets(lat, &r.counters.Lat)
		decodeBuckets(ttft, &r.counters.TTFT)
		out = append(out, r)
	}
	return out, rows.Err()
}

// mergeUsageRows applies one delta batch inside a transaction. Rows are read
// and rewritten because bucket counters cannot be expressed as SQL arithmetic.
func mergeUsageRows(tx *sql.Tx, deltas map[usageKey]*usageCounters) error {
	for key, delta := range deltas {
		var (
			cur       usageCounters
			lat, ttft string
		)
		err := tx.QueryRow(`SELECT `+usageCounterColumns+` FROM usage_hour
			WHERE hour = ? AND key_id = ? AND user_id = ? AND route = ? AND credential = ?
			  AND model = ? AND tag = ? AND client = ?`,
			key.Hour, key.KeyID, key.UserID, key.Route, key.Credential, key.Model, key.Tag, key.Client).
			Scan(&cur.Requests, &cur.Errors, &cur.Input, &cur.Output, &cur.CacheRead,
				&cur.CacheWrite, &cur.Cost, &cur.DurationMs, &cur.CacheHits, &cur.SavedUSD,
				&cur.Images, &cur.Chars, &cur.PlanRequests, &cur.PlanUSD, &cur.Streams, &lat, &ttft)
		if err != nil {
			if err != sql.ErrNoRows {
				return err
			}
			cur = usageCounters{}
		} else {
			decodeBuckets(lat, &cur.Lat)
			decodeBuckets(ttft, &cur.TTFT)
		}
		cur.add(*delta)
		if _, err := tx.Exec(`INSERT INTO usage_hour (`+usageColumns+`)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(hour, key_id, user_id, route, credential, model, tag, client) DO UPDATE SET
			  requests = excluded.requests, errors = excluded.errors,
			  tokens_in = excluded.tokens_in, tokens_out = excluded.tokens_out,
			  cache_read = excluded.cache_read, cache_write = excluded.cache_write,
			  cost_usd = excluded.cost_usd, duration_ms = excluded.duration_ms,
			  cache_hits = excluded.cache_hits, saved_usd = excluded.saved_usd,
			  images = excluded.images, chars = excluded.chars,
			  plan_requests = excluded.plan_requests, plan_usd = excluded.plan_usd,
			  streams = excluded.streams, lat_buckets = excluded.lat_buckets,
			  ttft_buckets = excluded.ttft_buckets`,
			key.Hour, key.KeyID, key.UserID, key.Route, key.Credential, key.Model, key.Tag, key.Client,
			cur.Requests, cur.Errors, cur.Input, cur.Output, cur.CacheRead, cur.CacheWrite,
			cur.Cost, cur.DurationMs, cur.CacheHits, cur.SavedUSD, cur.Images, cur.Chars,
			cur.PlanRequests, cur.PlanUSD, cur.Streams, encodeBuckets(cur.Lat), encodeBuckets(cur.TTFT)); err != nil {
			return err
		}
	}
	return nil
}

func hourOf(ms int64) int64 { return ms / 3600000 }

// marshalJSON is a tiny wrapper that keeps the payload helpers readable.
func marshalJSON(v any) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

package redact

import (
	"encoding/json"
	"sort"
	"strings"
	"time"

	"github.com/husanpao/llmgate/internal/store/sqlite"
)

type flowEdge struct{ from, to string }

// SummaryQuery filters the redaction overview.
type SummaryQuery struct {
	From   *int64
	To     *int64
	FlowTo string // credential | model
}

// RequestsQuery filters the per-request list.
type RequestsQuery struct {
	From          *int64
	To            *int64
	Group         string
	Limit         int
	Cursor        string
	KeyID         string
	Credential    string
	UpstreamModel string
}

// ValuesQuery filters the per-value list.
type ValuesQuery struct {
	Kind   string
	Q      string
	Cursor string
	Limit  int
}

func nowMS() int64 { return time.Now().UnixMilli() }

type logRow struct {
	id         string
	ts         int64
	status     any
	keyID      string
	route      string
	model      string
	credential string
	client     string
	payload    map[string]any
}

func (r logRow) redaction() map[string]any {
	v, _ := r.payload["redaction"].(map[string]any)
	return v
}

// Summary aggregates the redaction counters over request logs.
func Summary(db *sqlite.DB, q SummaryQuery) map[string]any {
	to := nowMS()
	if q.To != nil {
		to = *q.To
	}
	from := to - 7*86400000
	if q.From != nil {
		from = *q.From
	}
	if q.FlowTo == "" {
		q.FlowTo = "credential"
	}
	rows := loadLogs(db, from, to)
	byType := map[string]int64{}
	byWarned := map[string]int64{}
	bySource := map[string]int64{}
	byDay := map[string]map[string]int64{}
	byKey := map[string]int64{}
	byCred := map[string]int64{}
	edges := map[flowEdge]int64{}
	var requests, total, warned int64
	for _, row := range rows {
		rx := row.redaction()
		if rx == nil {
			continue
		}
		types := int64Sum(rx["types"])
		warn := int64Sum(rx["warned"])
		if types+warn == 0 {
			continue
		}
		requests++
		total += types
		warned += warn
		addInts(byType, rx["types"])
		addInts(byWarned, rx["warned"])
		addInts(bySource, rx["sources"])
		day := time.UnixMilli((row.ts / 86400000) * 86400000).UTC().Format("2006-01-02")
		bucket := byDay[day]
		if bucket == nil {
			bucket = map[string]int64{"total": 0, "requests": 0}
			byDay[day] = bucket
		}
		bucket["total"] += types
		bucket["requests"]++
		if types > 0 {
			byKey[row.keyID] += types
			byCred[row.credential] += types
			target := row.credential
			if q.FlowTo == "model" {
				target, _ = row.payload["upstream_model"].(string)
				if target == "" {
					target = row.model
				}
			}
			edges[flowEdge{row.keyID, target}] += types
		}
	}
	days := make([]string, 0, len(byDay))
	for d := range byDay {
		days = append(days, d)
	}
	sort.Strings(days)
	dayList := make([]map[string]any, 0, len(days))
	for _, d := range days {
		dayList = append(dayList, map[string]any{
			"day": d, "total": byDay[d]["total"], "requests": byDay[d]["requests"],
		})
	}
	return map[string]any{
		"total": total, "requests": requests, "warned": warned,
		"values":        countValues(db, from, to),
		"by_type":       byType,
		"by_warned":     byWarned,
		"by_source":     bySource,
		"by_day":        dayList,
		"by_key":        top(byKey),
		"by_credential": top(byCred),
		"flows":         flows(edges, q.FlowTo),
		"from":          from,
		"to":            to,
	}
}

func loadLogs(db *sqlite.DB, from, to int64) []logRow {
	rows, err := db.SQLDB().Query(`SELECT id, ts, status, key_id, route, model, credential, client, payload
		FROM request_log WHERE ts >= ? AND ts <= ? ORDER BY ts DESC`, from, to)
	if err != nil {
		return nil
	}
	defer rows.Close()
	out := []logRow{}
	for rows.Next() {
		var r logRow
		var status *int64
		var payload string
		if err := rows.Scan(&r.id, &r.ts, &status, &r.keyID, &r.route, &r.model, &r.credential, &r.client, &payload); err != nil {
			continue
		}
		if status != nil {
			r.status = *status
		}
		r.payload = map[string]any{}
		_ = json.Unmarshal([]byte(payload), &r.payload)
		out = append(out, r)
	}
	return out
}

func int64Sum(v any) int64 {
	m, ok := v.(map[string]any)
	if !ok {
		return 0
	}
	var total int64
	for _, n := range m {
		switch x := n.(type) {
		case float64:
			total += int64(x)
		case int64:
			total += x
		}
	}
	return total
}

func addInts(dst map[string]int64, v any) {
	m, ok := v.(map[string]any)
	if !ok {
		return
	}
	for k, n := range m {
		switch x := n.(type) {
		case float64:
			dst[k] += int64(x)
		case int64:
			dst[k] += x
		}
	}
}

const topN = 8

func top(m map[string]int64) map[string]any {
	type pair struct {
		id string
		n  int64
	}
	list := make([]pair, 0, len(m))
	for id, n := range m {
		list = append(list, pair{id, n})
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].n != list[j].n {
			return list[i].n > list[j].n
		}
		return list[i].id < list[j].id
	})
	limit := topN
	if len(list) < limit {
		limit = len(list)
	}
	out := make([]map[string]any, 0, limit)
	var other int64
	for i, p := range list {
		if i < limit {
			out = append(out, map[string]any{"id": p.id, "total": p.n})
		} else {
			other += p.n
		}
	}
	return map[string]any{"top": out, "other": other}
}

func flows(edges map[flowEdge]int64, to string) map[string]any {
	fromTotals := map[string]int64{}
	toTotals := map[string]int64{}
	for e, n := range edges {
		fromTotals[e.from] += n
		toTotals[e.to] += n
	}
	keepFrom := keepNodes(fromTotals)
	keepTo := keepNodes(toTotals)
	node := func(id string, keep map[string]bool) string {
		if keep[id] {
			return id
		}
		return "other"
	}
	merged := map[[2]string]int64{}
	for e, n := range edges {
		key := [2]string{node(e.from, keepFrom), node(e.to, keepTo)}
		merged[key] += n
	}
	links := make([]map[string]any, 0, len(merged))
	for key, n := range merged {
		links = append(links, map[string]any{"from": key[0], "to": key[1], "total": n})
	}
	sort.Slice(links, func(i, j int) bool {
		a, b := links[i]["total"].(int64), links[j]["total"].(int64)
		if a != b {
			return a > b
		}
		if links[i]["from"].(string) != links[j]["from"].(string) {
			return links[i]["from"].(string) < links[j]["from"].(string)
		}
		return links[i]["to"].(string) < links[j]["to"].(string)
	})
	return map[string]any{
		"to": to, "links": links,
		"other": map[string]any{
			"from": sumExcept(fromTotals, keepFrom),
			"to":   sumExcept(toTotals, keepTo),
		},
	}
}

func keepNodes(totals map[string]int64) map[string]bool {
	topMap := top(totals)
	keep := map[string]bool{}
	for _, item := range topMap["top"].([]map[string]any) {
		keep[item["id"].(string)] = true
	}
	return keep
}

func sumExcept(totals map[string]int64, keep map[string]bool) int64 {
	var n int64
	for id, v := range totals {
		if !keep[id] {
			n += v
		}
	}
	return n
}

func countValues(db *sqlite.DB, from, to int64) int64 {
	var n int64
	_ = db.SQLDB().QueryRow(`SELECT COUNT(*) FROM redact_value WHERE last_seen >= ? AND first_seen <= ?`, from, to).Scan(&n)
	return n
}

// Requests lists request logs that carried redaction counters.
func Requests(db *sqlite.DB, q RequestsQuery) map[string]any {
	if q.Limit <= 0 {
		q.Limit = 50
	}
	if q.Limit > 500 {
		q.Limit = 500
	}
	to := nowMS()
	if q.To != nil {
		to = *q.To
	}
	from := to - 7*86400000
	if q.From != nil {
		from = *q.From
	}
	where := `ts >= ? AND ts <= ?`
	args := []any{from, to}
	if q.Cursor != "" {
		where += ` AND id < ?`
		args = append(args, q.Cursor)
	}
	if q.KeyID != "" {
		where += ` AND key_id = ?`
		args = append(args, q.KeyID)
	}
	if q.Credential != "" {
		where += ` AND credential = ?`
		args = append(args, q.Credential)
	}
	args = append(args, q.Limit+1)
	rows, err := db.SQLDB().Query(`SELECT id, ts, status, key_id, route, model, credential, client, payload
		FROM request_log WHERE `+where+` ORDER BY ts DESC, id DESC LIMIT ?`, args...)
	if err != nil {
		return map[string]any{"items": []any{}, "next_cursor": nil}
	}
	defer rows.Close()
	items := []map[string]any{}
	more := false
	for rows.Next() {
		if len(items) == q.Limit {
			more = true
			break
		}
		var r logRow
		var status *int64
		var payload string
		if err := rows.Scan(&r.id, &r.ts, &status, &r.keyID, &r.route, &r.model, &r.credential, &r.client, &payload); err != nil {
			continue
		}
		if status != nil {
			r.status = *status
		}
		r.payload = map[string]any{}
		_ = json.Unmarshal([]byte(payload), &r.payload)
		rx := r.redaction()
		if rx == nil || int64Sum(rx["types"])+int64Sum(rx["warned"]) == 0 {
			continue
		}
		if q.Group != "" && q.Group != "model" && !groupHit(rx, q.Group) {
			continue
		}
		upstream, _ := r.payload["upstream_model"].(string)
		if q.UpstreamModel != "" && upstream != q.UpstreamModel {
			continue
		}
		items = append(items, map[string]any{
			"id": r.id, "ts": r.ts, "status": r.status, "key_id": r.keyID,
			"route": r.route, "model": r.model, "credential": r.credential,
			"upstream_model": upstream, "client": r.client,
			"redacted": true, "redaction": rx,
		})
	}
	var cursor any
	if more && len(items) > 0 {
		cursor = items[len(items)-1]["id"]
	}
	return map[string]any{"items": items, "next_cursor": cursor}
}

func groupHit(rx map[string]any, group string) bool {
	groups, ok := rx["groups"].(map[string]any)
	if !ok {
		return true
	}
	v, ok := groups[group].(bool)
	return !ok || v
}

// Values lists the distinct recorded values (no plaintext).
func Values(db *sqlite.DB, q ValuesQuery) map[string]any {
	if q.Limit <= 0 {
		q.Limit = 50
	}
	if q.Limit > 500 {
		q.Limit = 500
	}
	where := `1 = 1`
	args := []any{}
	if q.Kind != "" {
		where += ` AND kind = ?`
		args = append(args, q.Kind)
	}
	if q.Cursor != "" {
		where += ` AND digest < ?`
		args = append(args, q.Cursor)
	}
	args = append(args, q.Limit+1)
	rows, err := db.SQLDB().Query(`SELECT digest, kind, first_seen, last_seen, hits
		FROM redact_value WHERE `+where+` ORDER BY last_seen DESC, digest LIMIT ?`, args...)
	if err != nil {
		return map[string]any{"items": []any{}, "next_cursor": nil}
	}
	defer rows.Close()
	items := []map[string]any{}
	more := false
	for rows.Next() {
		if len(items) == q.Limit {
			more = true
			break
		}
		var digest, kind string
		var first, last, hits int64
		if err := rows.Scan(&digest, &kind, &first, &last, &hits); err != nil {
			continue
		}
		if q.Q != "" && !containsFold(digest, q.Q) {
			continue
		}
		items = append(items, map[string]any{
			"id": digest[:minInt(16, len(digest))], "kind": kind, "head": "", "len": 0,
			"count": hits, "first_ts": first, "last_ts": last,
			"key_id": "", "credential": "", "route": "", "model": "",
		})
	}
	var cursor any
	if more && len(items) > 0 {
		cursor = rowsCursor(items[len(items)-1])
	}
	return map[string]any{"items": items, "next_cursor": cursor}
}

func rowsCursor(item map[string]any) string {
	return item["id"].(string)
}

func containsFold(haystack, needle string) bool {
	return len(needle) == 0 || strings.Contains(strings.ToLower(haystack), strings.ToLower(needle))
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

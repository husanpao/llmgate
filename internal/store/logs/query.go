package logs

import (
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"time"
)

func nowMS() int64 { return time.Now().UnixMilli() }

// LogQuery is the parsed query string of GET /api/logs.
type LogQuery struct {
	From, To    int64
	Limit       int
	Cursor      string
	KeyID       string
	Route       string
	UserID      string
	Tag         string
	Client      string
	Session     string
	Credential  string
	Upstream    string
	Query       string
	ErrorsOnly  bool
	Redacted    bool
	RedactGroup string
}

// Page is one page of logs or sessions.
type Page struct {
	Items      []map[string]any
	NextCursor any // string or nil
}

// maxLimit bounds the page size (lg_store:?MAX_LIMIT).
const maxLimit = 500

// Log returns one stored log document.
func (w *Writer) Log(id string) (map[string]any, bool, error) {
	raw, ok := normalizeID(id)
	if !ok {
		return nil, false, nil
	}
	return w.loadPayload(`SELECT payload FROM request_log WHERE id = ?`, raw)
}

// Messages returns the recorded conversation of one request.
func (w *Writer) Messages(id string) (map[string]any, bool, error) {
	raw, ok := normalizeID(id)
	if !ok {
		return nil, false, nil
	}
	var body string
	err := w.db.SQLDB().QueryRow(`SELECT body FROM log_message WHERE log_id = ?`, raw).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		return nil, false, err
	}
	return out, true, nil
}

// Logs pages through the request log, newest first.
func (w *Writer) Logs(q LogQuery) (*Page, error) {
	if err := w.FlushLogs(); err != nil {
		return nil, err
	}
	if q.Query != "" {
		return w.Search(q)
	}
	now := nowMS()
	if q.To == 0 {
		q.To = now + 1
	}
	limit := clampLimit(q.Limit, DefaultLimit, maxLimit)

	var (
		where []string
		args  []any
	)
	where = append(where, "ts >= ?", "ts < ?")
	args = append(args, q.From, q.To)
	for _, f := range []struct {
		column string
		value  string
	}{
		{"session", q.Session}, {"client", q.Client}, {"key_id", q.KeyID},
		{"route", q.Route}, {"user_id", q.UserID}, {"credential", q.Credential},
		{"upstream_model", q.Upstream},
	} {
		if f.value != "" {
			where = append(where, f.column+" = ?")
			args = append(args, f.value)
		}
	}
	if q.Tag != "" {
		where = append(where, "EXISTS (SELECT 1 FROM request_log_tag t WHERE t.log_id = request_log.id AND t.tag = ?)")
		args = append(args, q.Tag)
	}
	if q.ErrorsOnly {
		where = append(where, "error IS NOT NULL")
	}
	if q.Redacted {
		where = append(where, "redacted = 1")
	}

	keep := func(map[string]any) bool { return true }
	if q.Redacted {
		keep = func(log map[string]any) bool { return redactMatch(log["redaction"], q.RedactGroup) }
	}
	return w.scanLogs(strings.Join(where, " AND "), args, q.Cursor, limit, keep)
}

// redactMatch mirrors lg_store:redact_match/2: no redaction block never matches,
// "model" looks at the small-model sources and anything else at the rule groups.
func redactMatch(v any, group string) bool {
	redaction, ok := v.(map[string]any)
	if !ok {
		return false
	}
	if group == "" {
		return true
	}
	if group == "model" {
		return intField(mapField(redaction, "sources"), "model") > 0
	}
	return intField(mapField(redaction, "groups"), group) > 0
}

// scanLogs walks rows in id order (newest first) and stops after limit+1 hits.
// The extra row only signals that another page exists.
func (w *Writer) scanLogs(where string, args []any, cursor string, limit int, keep func(map[string]any) bool) (*Page, error) {
	query := `SELECT id, payload FROM request_log WHERE ` + where
	if id, ok := normalizeID(cursor); ok {
		query += ` AND id > ?`
		args = append(args, id)
	}
	query += ` ORDER BY id ASC`

	rows, err := w.db.SQLDB().Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	items := make([]map[string]any, 0, limit)
	last := ""
	more := false
	for rows.Next() {
		var id, payload string
		if err := rows.Scan(&id, &payload); err != nil {
			return nil, err
		}
		var log map[string]any
		if err := json.Unmarshal([]byte(payload), &log); err != nil {
			continue
		}
		if !keep(log) {
			continue
		}
		if len(items) == limit {
			more = true
			break
		}
		items = append(items, log)
		last = id
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	page := &Page{Items: items, NextCursor: nil}
	if more && len(items) > 0 {
		page.NextCursor = last
	}
	return page, nil
}

// Search runs the full-text query over recorded conversations. Results are
// ordered by relevance and are not paginated, like lg_store:search/1.
func (w *Writer) Search(q LogQuery) (*Page, error) {
	if err := w.FlushLogs(); err != nil {
		return nil, err
	}
	limit := clampLimit(q.Limit, SearchLimit, SearchMax)
	match := matchExpression(q.Query)
	if match == "" {
		return &Page{Items: []map[string]any{}, NextCursor: nil}, nil
	}

	var (
		where = []string{"log_search MATCH ?"}
		args  = []any{match}
	)
	for _, f := range []struct {
		column string
		value  string
	}{
		{"key_id", q.KeyID}, {"route", q.Route}, {"user_id", q.UserID},
	} {
		if f.value != "" {
			where = append(where, "log_search."+f.column+" = ?")
			args = append(args, f.value)
		}
	}
	if q.From != 0 {
		where = append(where, "log_search.ts >= ?")
		args = append(args, q.From)
	}
	if q.To != 0 {
		where = append(where, "log_search.ts <= ?")
		args = append(args, q.To-1)
	}

	query := `SELECT l.payload, bm25(log_search) FROM log_search
		JOIN request_log l ON l.id = log_search.log_id
		WHERE ` + strings.Join(where, " AND ") + ` ORDER BY bm25(log_search) LIMIT ?`
	args = append(args, limit)

	rows, err := w.db.SQLDB().Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]map[string]any, 0, limit)
	for rows.Next() {
		var (
			payload string
			rank    float64
		)
		if err := rows.Scan(&payload, &rank); err != nil {
			return nil, err
		}
		var log map[string]any
		if err := json.Unmarshal([]byte(payload), &log); err != nil {
			continue
		}
		// bm25() returns a negative score where lower is better; flip the sign so
		// higher means more relevant, matching the reference's score field.
		log["score"] = -rank
		items = append(items, log)
	}
	return &Page{Items: items, NextCursor: nil}, rows.Err()
}

// matchExpression quotes every whitespace separated term and ANDs them, so
// user input can never be parsed as an FTS operator.
func matchExpression(q string) string {
	fields := strings.Fields(strings.ToLower(q))
	terms := make([]string, 0, len(fields))
	for _, f := range fields {
		f = strings.ReplaceAll(f, `"`, `""`)
		terms = append(terms, `"`+f+`"`)
	}
	return strings.Join(terms, " AND ")
}

// Session returns one session summary.
func (w *Writer) Session(id string) (map[string]any, bool, error) {
	if err := w.FlushLogs(); err != nil {
		return nil, false, err
	}
	return w.loadPayload(`SELECT payload FROM session_summary WHERE id = ?`, id)
}

// Sessions lists session summaries by most recent activity.
func (w *Writer) Sessions(q LogQuery) (*Page, error) {
	if err := w.FlushLogs(); err != nil {
		return nil, err
	}
	now := nowMS()
	if q.To == 0 {
		q.To = now + 1
	}
	limit := clampLimit(q.Limit, DefaultLimit, maxLimit)

	where := []string{"last_ts >= ?", "last_ts < ?"}
	args := []any{q.From, q.To}
	for _, f := range []struct {
		column string
		value  string
	}{{"key_id", q.KeyID}, {"user_id", q.UserID}, {"client", q.Client}} {
		if f.value != "" {
			where = append(where, f.column+" = ?")
			args = append(args, f.value)
		}
	}
	if ts, sid, ok := parseSessionCursor(q.Cursor); ok {
		where = append(where, "(last_ts < ? OR (last_ts = ? AND id > ?))")
		args = append(args, ts, ts, sid)
	}
	query := `SELECT id, last_ts, payload FROM session_summary WHERE ` + strings.Join(where, " AND ") +
		` ORDER BY last_ts DESC, id ASC LIMIT ?`
	args = append(args, limit+1)

	rows, err := w.db.SQLDB().Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]map[string]any, 0, limit)
	var lastTS int64
	lastID := ""
	more := false
	for rows.Next() {
		var (
			id, payload string
			lastTSRow   int64
		)
		if err := rows.Scan(&id, &lastTSRow, &payload); err != nil {
			return nil, err
		}
		if len(items) == limit {
			more = true
			break
		}
		var s map[string]any
		if err := json.Unmarshal([]byte(payload), &s); err != nil {
			continue
		}
		items = append(items, s)
		lastTS, lastID = lastTSRow, id
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	page := &Page{Items: items, NextCursor: nil}
	if more && len(items) > 0 {
		page.NextCursor = sessionCursor(lastTS, lastID)
	}
	return page, nil
}

// sessionCursor encodes the position of the last session as the hex of the
// reference's recent-activity key: 'a', inverted timestamp, session id.
func sessionCursor(lastTS int64, sid string) string {
	var buf [9]byte
	buf[0] = 0x61
	inv := uint64(math.MaxUint64) - uint64(lastTS)
	for i := 0; i < 8; i++ {
		buf[1+i] = byte(inv >> (56 - 8*i))
	}
	return hex.EncodeToString(buf[:]) + hex.EncodeToString([]byte(sid))
}

func parseSessionCursor(cursor string) (int64, string, bool) {
	if cursor == "" {
		return 0, "", false
	}
	raw, err := hex.DecodeString(cursor)
	if err != nil || len(raw) <= 9 || raw[0] != 0x61 {
		return 0, "", false
	}
	inv := uint64(0)
	for _, b := range raw[1:9] {
		inv = inv<<8 | uint64(b)
	}
	return int64(math.MaxUint64 - inv), string(raw[9:]), true
}

func (w *Writer) loadPayload(query string, args ...any) (map[string]any, bool, error) {
	var payload string
	err := w.db.SQLDB().QueryRow(query, args...).Scan(&payload)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(payload), &out); err != nil {
		return nil, false, err
	}
	return out, true, nil
}

// normalizeID accepts the 24 hex character log id used on the wire.
func normalizeID(id string) (string, bool) {
	if len(id) != 24 {
		return "", false
	}
	if _, err := hex.DecodeString(id); err != nil {
		return "", false
	}
	return id, true
}

func clampLimit(v, def, max int) int {
	if v <= 0 {
		v = def
	}
	if v > max {
		v = max
	}
	return v
}

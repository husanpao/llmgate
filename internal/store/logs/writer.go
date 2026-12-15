package logs

import (
	"database/sql"
	"encoding/json"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/husanpao/llmgate/internal/obs/metrics"
	"github.com/husanpao/llmgate/internal/store/sqlite"
)

// Batching and retention constants mirrored from lg_store_writer and
// lg_store_janitor.
const (
	batchMax = 200
	batchMS  = 50
	usageMS  = 5000
)

// Options configures the writer.
type Options struct {
	DB       *sqlite.DB
	Registry *metrics.Registry
	Logger   *slog.Logger
	// Soft and Hard are store_queue_soft / store_queue_hard: above soft the
	// writer drops conversations and search documents, above hard it keeps only
	// the usage counters.
	Soft int
	Hard int
	// RecordMessages reads record_messages at write time so a runtime change
	// applies to the next request.
	RecordMessages func() bool
}

// Writer is the single goroutine that owns every runtime table.
//
// Requests are queued on a bounded channel. The queue length is the backlog the
// metrics and /health report; when it exceeds the configured limits the writer
// degrades instead of blocking the request path.
type Writer struct {
	db       *sqlite.DB
	reg      *metrics.Registry
	log      *slog.Logger
	soft     int
	hard     int
	recordOn func() bool

	queue  chan any
	done   chan struct{}
	closed atomic.Bool

	// lastError / consecutive drive /health; backlog mirrors len(queue).
	lastError   atomic.Int64
	consecutive atomic.Int64
	backlog     atomic.Int64

	// usage and sessions accumulate outside the queue: they are small, bounded by
	// (hour, dimension) and (session), and must survive a full queue.
	mu       sync.Mutex
	usage    map[usageKey]*usageCounters
	sessions map[string]map[string]any

	// degraded counters are created on first use: the reference only exports a
	// series after it was incremented.
	metricsMu    sync.Mutex
	degradedSoft *metrics.Counter
	degradedHard *metrics.Counter

	closeOnce sync.Once
}

// New starts the writer goroutine.
func New(opts Options) *Writer {
	log := opts.Logger
	if log == nil {
		log = slog.Default()
	}
	reg := opts.Registry
	if reg == nil {
		reg = metrics.Default
	}
	if opts.Soft <= 0 {
		opts.Soft = 5000
	}
	if opts.Hard <= opts.Soft {
		opts.Hard = 50000
	}
	record := opts.RecordMessages
	if record == nil {
		record = func() bool { return true }
	}
	w := &Writer{
		db:       opts.DB,
		reg:      reg,
		log:      log,
		soft:     opts.Soft,
		hard:     opts.Hard,
		recordOn: record,
		queue:    make(chan any, opts.Hard),
		done:     make(chan struct{}),
		usage:    map[usageKey]*usageCounters{},
		sessions: map[string]map[string]any{},
	}
	go w.loop()
	return w
}

// markDegraded counts one backpressure event for the given level.
func (w *Writer) markDegraded(hard bool) {
	w.metricsMu.Lock()
	counter := w.degradedSoft
	if hard {
		counter = w.degradedHard
	}
	if counter == nil {
		level := "soft"
		if hard {
			level = "hard"
		}
		counter = w.reg.Counter("litegate_store_degraded_total", metrics.Label{Key: "level", Value: level})
		if hard {
			w.degradedHard = counter
		} else {
			w.degradedSoft = counter
		}
	}
	w.metricsMu.Unlock()
	counter.Inc()
}

// Record queues one finished request.
//
// Usage and session counters are merged immediately: they are tiny aggregates
// that the reference also keeps when the queue is full. The log row itself is
// dropped above store_queue_hard and loses its conversation above
// store_queue_soft, exactly like lg_store_writer:record/3.
func (w *Writer) Record(e *Entry) {
	if e == nil || e.ID == "" || w.closed.Load() {
		return
	}
	ts, _ := ParseID(e.ID)
	if ts != 0 {
		if _, ok := e.Log["ts"]; !ok {
			e.Log["ts"] = ts
		}
	}
	if _, ok := e.Log["id"]; !ok {
		e.Log["id"] = e.ID
	}
	w.addUsage(e.Log)
	w.addSession(e.Log)

	level := w.level()
	if level == levelHard {
		w.markDegraded(true)
		return
	}
	if level == levelSoft {
		w.markDegraded(false)
		e.Messages = nil
	}
	if !w.recordOn() {
		e.Messages = nil
	}
	select {
	case w.queue <- e:
		w.backlog.Store(int64(len(w.queue)))
	default:
		// The channel is full even though len() reported a lower level a moment
		// ago: treat it as hard backpressure and keep the counters.
		w.markDegraded(true)
	}
}

type level uint8

const (
	levelNormal level = iota
	levelSoft
	levelHard
)

func (w *Writer) level() level {
	n := len(w.queue)
	w.backlog.Store(int64(n))
	if n >= w.hard {
		return levelHard
	}
	if n >= w.soft {
		return levelSoft
	}
	return levelNormal
}

// Flush writes buffered logs and merges the usage counters, so a query issued
// right after a request sees it (lg_store:flush/0).
func (w *Writer) Flush() error { return w.flush(true) }

// FlushLogs writes buffered log rows only (lg_store:flush/1 with logs).
func (w *Writer) FlushLogs() error { return w.flush(false) }

type flushRequest struct {
	usage bool
	reply chan error
}

// flush never fails a reader: a timed out or stopped writer returns nil and the
// caller serves the data it has, like the reference's catch exit:_ -> ok.
func (w *Writer) flush(usage bool) error {
	if w.closed.Load() {
		return nil
	}
	req := &flushRequest{usage: usage, reply: make(chan error, 1)}
	select {
	case w.queue <- req:
	case <-time.After(30 * time.Second):
		return nil
	case <-w.done:
		return nil
	}
	select {
	case err := <-req.reply:
		return err
	case <-time.After(30 * time.Second):
		return nil
	}
}

// Close drains the queue, merges the counters and stops the goroutine.
func (w *Writer) Close() error {
	var err error
	w.closeOnce.Do(func() {
		w.closed.Store(true)
		close(w.queue)
		<-w.done
		err = w.flushAfterClose()
	})
	return err
}

// flushAfterClose persists counters that arrived after the queue was closed.
func (w *Writer) flushAfterClose() error {
	if err := w.flushUsage(); err != nil {
		return err
	}
	return nil
}

func (w *Writer) loop() {
	defer close(w.done)
	timer := time.NewTimer(time.Hour)
	if !timer.Stop() {
		<-timer.C
	}
	var timerC <-chan time.Time
	usageTicker := time.NewTicker(usageMS * time.Millisecond)
	defer usageTicker.Stop()

	batch := make([]*Entry, 0, batchMax)
	stopTimer := func() {
		if timerC != nil {
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timerC = nil
		}
	}
	schedule := func() {
		if timerC == nil {
			timer.Reset(batchMS * time.Millisecond)
			timerC = timer.C
		}
	}

	for {
		select {
		case item, ok := <-w.queue:
			if !ok {
				stopTimer()
				w.writeLogs(batch)
				_ = w.flushUsage()
				return
			}
			switch v := item.(type) {
			case *Entry:
				batch = append(batch, v)
				if len(batch) >= batchMax {
					stopTimer()
					batch = w.writeLogs(batch)
				} else {
					schedule()
				}
			case *flushRequest:
				stopTimer()
				batch = w.writeLogs(batch)
				var err error
				if v.usage {
					err = w.flushUsage()
				}
				v.reply <- err
			}
		case <-timerC:
			timerC = nil
			batch = w.writeLogs(batch)
		case <-usageTicker.C:
			_ = w.flushUsage()
		}
	}
}

func (w *Writer) addUsage(log map[string]any) {
	delta := usageDelta(log)
	hour := hourOf(intField(log, "ts"))
	keys := make([]usageKey, 0, 4+len(tagsOf(log)))
	keys = append(keys, usageKey{
		Hour:       hour,
		KeyID:      stringField(log, "key_id"),
		UserID:     stringField(log, "user_id"),
		Route:      stringField(log, "route"),
		Credential: stringField(log, "credential"),
		Model:      stringField(log, "upstream_model"),
	})
	for _, t := range tagsOf(log) {
		keys = append(keys, usageKey{Hour: hour, Tag: t})
	}
	if c := stringField(log, "client"); c != "" {
		keys = append(keys, usageKey{Hour: hour, Client: c})
	}

	w.mu.Lock()
	defer w.mu.Unlock()
	for _, k := range keys {
		if cur, ok := w.usage[k]; ok {
			cur.add(delta)
			continue
		}
		d := delta
		w.usage[k] = &d
	}
}

// sessionDelta builds the per-request increment merged into the session summary
// (lg_store:session_delta/1).
func sessionDelta(log map[string]any) map[string]any {
	ts := intField(log, "ts")
	usage := mapField(log, "usage")
	d := map[string]any{
		"first_ts":    ts,
		"last_ts":     ts,
		"requests":    int64(1),
		"errors":      boolToInt(log["error"] != nil),
		"turns":       boolToInt(boolField(log, "new_turn")),
		"input":       intField(usage, "input"),
		"output":      intField(usage, "output"),
		"cache_read":  intField(usage, "cache_read"),
		"cache_write": intField(usage, "cache_write"),
		"cost":        floatField(log, "cost"),
		"plan_usd":    floatField(log, "plan_usd"),
		"duration_ms": intField(log, "duration_ms"),
		"routes":      nonEmpty(stringField(log, "route")),
		"models":      nonEmpty(stringField(log, "upstream_model")),
	}
	for _, k := range []string{"client", "key_id", "user_id", "session_source"} {
		if v := log[k]; v != nil {
			d[k] = v
		}
	}
	return d
}

func nonEmpty(v string) []any {
	if v == "" {
		return []any{}
	}
	return []any{v}
}

func (w *Writer) addSession(log map[string]any) {
	sid := stringField(log, "session")
	if sid == "" || len(sid) >= 256 {
		return
	}
	delta := sessionDelta(log)
	w.mu.Lock()
	defer w.mu.Unlock()
	if cur, ok := w.sessions[sid]; ok {
		w.sessions[sid] = mergeSession(cur, delta)
		return
	}
	w.sessions[sid] = delta
}

// mergeSession mirrors lg_store_writer:merge_session/2: timestamps take the
// outer value, numbers add, lists union (capped at 10) and everything else takes
// the newer side.
func mergeSession(a, b map[string]any) map[string]any {
	out := make(map[string]any, len(a)+len(b))
	for k, v := range a {
		out[k] = v
	}
	for k, y := range b {
		x, ok := out[k]
		if !ok {
			out[k] = y
			continue
		}
		switch k {
		case "first_ts":
			out[k] = minInt(toI64(x), toI64(y))
		case "last_ts":
			out[k] = maxInt(toI64(x), toI64(y))
		default:
			xn, xok := toNumber(x)
			yn, yok := toNumber(y)
			if xok && yok {
				out[k] = xn + yn
				continue
			}
			xl, xok := x.([]any)
			yl, yok := y.([]any)
			if xok && yok {
				merged := make([]any, 0, len(xl)+len(yl))
				merged = append(merged, xl...)
				for _, v := range yl {
					if !containsAny(xl, v) {
						merged = append(merged, v)
					}
				}
				if len(merged) > sessionListN {
					merged = merged[:sessionListN]
				}
				out[k] = merged
				continue
			}
			out[k] = y
		}
	}
	return out
}

func containsAny(list []any, v any) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func toNumber(v any) (float64, bool) {
	switch x := v.(type) {
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case float64:
		return x, true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	default:
		return 0, false
	}
}

func toI64(v any) int64 {
	switch x := v.(type) {
	case int:
		return int64(x)
	case int64:
		return x
	case float64:
		return int64(x)
	case json.Number:
		n, _ := x.Int64()
		return n
	default:
		return 0
	}
}

func minInt(a, b int64) int64 {
	if a < b {
		return a
	}
	return b
}

func maxInt(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

// writeLogs persists one batch in a single transaction and returns the empty
// batch buffer. A failed batch is dropped: retrying only grows the backlog, and
// the failure already shows up in the write error counter and /health.
func (w *Writer) writeLogs(batch []*Entry) []*Entry {
	if len(batch) == 0 {
		return batch
	}
	err := w.insertLogs(batch)
	if err == nil {
		w.writeOK()
	} else {
		w.writeError("logs", err)
	}
	return batch[:0]
}

func (w *Writer) insertLogs(batch []*Entry) error {
	tx, err := w.db.SQLDB().Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	insertLog, err := tx.Prepare(`INSERT INTO request_log
		(id, ts, route, model, provider, credential, key_id, user_id, session, client,
		 status, http_status, stream, duration_ms, tokens_in, tokens_out, cost_usd, payload,
		 error, tags, redacted, upstream_model)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET payload = excluded.payload`)
	if err != nil {
		return err
	}
	defer func() { _ = insertLog.Close() }()

	insertMsg, err := tx.Prepare(`INSERT INTO log_message (log_id, body) VALUES (?, ?)
		ON CONFLICT(log_id) DO UPDATE SET body = excluded.body`)
	if err != nil {
		return err
	}
	defer func() { _ = insertMsg.Close() }()

	delTags, err := tx.Prepare(`DELETE FROM request_log_tag WHERE log_id = ?`)
	if err != nil {
		return err
	}
	defer func() { _ = delTags.Close() }()

	insertTag, err := tx.Prepare(`INSERT OR REPLACE INTO request_log_tag (log_id, tag, ts) VALUES (?, ?, ?)`)
	if err != nil {
		return err
	}
	defer func() { _ = insertTag.Close() }()

	delSearch, err := tx.Prepare(`DELETE FROM log_search WHERE log_id = ?`)
	if err != nil {
		return err
	}
	defer func() { _ = delSearch.Close() }()

	insertSearch, err := tx.Prepare(`INSERT INTO log_search (body, log_id, ts, route, key_id, user_id)
		VALUES (?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer func() { _ = insertSearch.Close() }()

	for _, e := range batch {
		payload, err := marshalJSON(e.Log)
		if err != nil {
			continue
		}
		ts, _ := ParseID(e.ID)
		usage := mapField(e.Log, "usage")
		var errJSON any
		if v, ok := e.Log["error"]; ok && v != nil {
			if b, err := json.Marshal(v); err == nil {
				errJSON = string(b)
			}
		}
		tags := tagsOf(e.Log)
		tagsJSON, _ := json.Marshal(tags)
		if tagsJSON == nil {
			tagsJSON = []byte("[]")
		}
		_, redacted := e.Log["redaction"]
		if _, err := insertLog.Exec(e.ID, ts, e.Log["route"], e.Log["model"], e.Log["provider"],
			stringField(e.Log, "credential"), stringField(e.Log, "key_id"), stringField(e.Log, "user_id"),
			stringField(e.Log, "session"), stringField(e.Log, "client"),
			intField(e.Log, "status"), intField(e.Log, "http_status"), boolToInt(boolField(e.Log, "stream")),
			intField(e.Log, "duration_ms"), intField(usage, "input"), intField(usage, "output"),
			floatField(e.Log, "cost"), payload, errJSON, string(tagsJSON), boolToInt(redacted),
			stringField(e.Log, "upstream_model")); err != nil {
			return err
		}
		if e.Messages != nil {
			body, err := marshalJSON(e.Messages)
			if err != nil {
				continue
			}
			if _, err := insertMsg.Exec(e.ID, body); err != nil {
				return err
			}
			if _, err := delSearch.Exec(e.ID); err != nil {
				return err
			}
			if body := searchBody(e.Messages); body != "" {
				if _, err := insertSearch.Exec(body, e.ID, ts, stringField(e.Log, "route"),
					stringField(e.Log, "key_id"), stringField(e.Log, "user_id")); err != nil {
					return err
				}
			}
		}
		if _, err := delTags.Exec(e.ID); err != nil {
			return err
		}
		for _, t := range tags {
			if _, err := insertTag.Exec(e.ID, t, ts); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

// flushUsage merges the accumulated hourly rows and session summaries in one
// transaction; on success the in-memory deltas are cleared, on failure they are
// kept for the next attempt.
func (w *Writer) flushUsage() error {
	w.mu.Lock()
	if len(w.usage) == 0 && len(w.sessions) == 0 {
		w.mu.Unlock()
		return nil
	}
	usage := w.usage
	sessions := w.sessions
	w.usage = map[usageKey]*usageCounters{}
	w.sessions = map[string]map[string]any{}
	w.mu.Unlock()

	tx, err := w.db.SQLDB().Begin()
	if err != nil {
		w.restore(usage, sessions)
		return err
	}
	if err := mergeUsageRows(tx, usage); err != nil {
		_ = tx.Rollback()
		w.restore(usage, sessions)
		w.writeError("usage", err)
		return err
	}
	if err := mergeSessions(tx, sessions); err != nil {
		_ = tx.Rollback()
		w.restore(usage, sessions)
		w.writeError("sessions", err)
		return err
	}
	if err := tx.Commit(); err != nil {
		w.restore(usage, sessions)
		w.writeError("usage", err)
		return err
	}
	w.writeOK()
	return nil
}

func (w *Writer) restore(usage map[usageKey]*usageCounters, sessions map[string]map[string]any) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for k, v := range usage {
		if cur, ok := w.usage[k]; ok {
			cur.add(*v)
			continue
		}
		w.usage[k] = v
	}
	for sid, delta := range sessions {
		if cur, ok := w.sessions[sid]; ok {
			w.sessions[sid] = mergeSession(cur, delta)
			continue
		}
		w.sessions[sid] = delta
	}
}

func mergeSessions(tx *sql.Tx, sessions map[string]map[string]any) error {
	if len(sessions) == 0 {
		return nil
	}
	sel, err := tx.Prepare(`SELECT payload FROM session_summary WHERE id = ?`)
	if err != nil {
		return err
	}
	defer func() { _ = sel.Close() }()
	upsert, err := tx.Prepare(`INSERT INTO session_summary
		(id, first_ts, last_ts, requests, errors, key_id, user_id, client, payload)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
		  first_ts = excluded.first_ts, last_ts = excluded.last_ts,
		  requests = excluded.requests, errors = excluded.errors,
		  key_id = excluded.key_id, user_id = excluded.user_id,
		  client = excluded.client, payload = excluded.payload`)
	if err != nil {
		return err
	}
	defer func() { _ = upsert.Close() }()

	for sid, delta := range sessions {
		merged := delta
		var body string
		err := sel.QueryRow(sid).Scan(&body)
		switch {
		case err == nil:
			var old map[string]any
			if json.Unmarshal([]byte(body), &old) == nil {
				merged = mergeSession(old, delta)
			}
		case err != sql.ErrNoRows:
			return err
		}
		merged["id"] = sid
		payload, err := marshalJSON(merged)
		if err != nil {
			continue
		}
		if _, err := upsert.Exec(sid, intField(merged, "first_ts"), intField(merged, "last_ts"),
			intField(merged, "requests"), intField(merged, "errors"),
			stringField(merged, "key_id"), stringField(merged, "user_id"), stringField(merged, "client"),
			payload); err != nil {
			return err
		}
	}
	return nil
}

func (w *Writer) writeOK() {
	w.consecutive.Store(0)
}

func (w *Writer) writeError(cask string, err error) {
	w.reg.Counter("litegate_store_write_errors_total", metrics.Label{Key: "cask", Value: cask}).Inc()
	w.lastError.Store(time.Now().UnixMilli())
	w.consecutive.Add(1)
	w.log.Error("store write failed", "cask", cask, "error", err)
}

// Health mirrors lg_store_handles:health/0: degraded while writes keep failing
// or within five minutes of the last failure.
func (w *Writer) Health() (map[string]any, bool) {
	last := w.lastError.Load()
	n := w.consecutive.Load()
	degraded := n > 0 || (last > 0 && time.Now().UnixMilli()-last < 300000)
	if !degraded {
		return nil, false
	}
	return map[string]any{
		"last_write_error_ms": last,
		"consecutive_errors":  n,
		"backlog":             int64(len(w.queue)),
	}, true
}

// Backlog is the current queue length (metrics / tests).
func (w *Writer) Backlog() int { return len(w.queue) }

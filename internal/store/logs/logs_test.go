package logs

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/husanpao/llmgate/internal/obs/metrics"
	"github.com/husanpao/llmgate/internal/store/sqlite"
)

func newWriter(t *testing.T) (*Writer, *sqlite.DB) {
	t.Helper()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "litegate.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	w := New(Options{DB: db, Registry: metrics.New(), Soft: 5000, Hard: 50000})
	t.Cleanup(func() { _ = w.Close() })
	return w, db
}

// entry builds a stored log with the fields the console reads.
func entry(id string, mutate func(map[string]any)) *Entry {
	log := map[string]any{
		"format":         "openai",
		"stream":         false,
		"route":          "gpt-4o",
		"key_id":         "key_1",
		"credential":     "cred_1",
		"upstream_model": "gpt-4o",
		"status":         200,
		"usage":          map[string]any{"input": int64(10), "output": int64(5)},
		"cost":           0.25,
		"duration_ms":    int64(300),
		"tags":           []string{"prod"},
		"client":         "other",
		"session":        "sess_1",
	}
	if mutate != nil {
		mutate(log)
	}
	return &Entry{ID: id, Log: log, Messages: map[string]any{
		"request":  map[string]any{"messages": []any{map[string]any{"role": "user", "content": "Hello World"}}},
		"response": "Hi there",
	}}
}

func TestWriterPersistsAndQueries(t *testing.T) {
	w, db := newWriter(t)
	older := NextID()
	time.Sleep(2 * time.Millisecond)
	newest := NextID()
	w.Record(entry(older, nil))
	w.Record(entry(newest, func(log map[string]any) {
		log["error"] = map[string]any{"type": "upstream_error"}
		log["tags"] = []string{"prod", "ci"}
	}))
	if err := w.Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}

	page, err := w.Logs(LogQuery{})
	if err != nil {
		t.Fatalf("logs: %v", err)
	}
	if len(page.Items) != 2 {
		t.Fatalf("items = %d, want 2", len(page.Items))
	}
	if page.Items[0]["id"] != newest {
		t.Fatalf("newest first expected, got %v", page.Items[0]["id"])
	}
	if page.NextCursor != nil {
		t.Fatalf("unexpected cursor %v", page.NextCursor)
	}

	first, err := w.Logs(LogQuery{Limit: 1})
	if err != nil {
		t.Fatalf("logs page 1: %v", err)
	}
	if first.NextCursor != newest {
		t.Fatalf("cursor = %v, want %s", first.NextCursor, newest)
	}
	second, err := w.Logs(LogQuery{Limit: 1, Cursor: first.NextCursor.(string)})
	if err != nil {
		t.Fatalf("logs page 2: %v", err)
	}
	if len(second.Items) != 1 || second.Items[0]["id"] != older {
		t.Fatalf("page 2 = %v", second.Items)
	}

	byTag, err := w.Logs(LogQuery{Tag: "ci"})
	if err != nil {
		t.Fatalf("tag filter: %v", err)
	}
	if len(byTag.Items) != 1 || byTag.Items[0]["id"] != newest {
		t.Fatalf("tag filter = %v", byTag.Items)
	}

	errs, err := w.Logs(LogQuery{ErrorsOnly: true})
	if err != nil {
		t.Fatalf("errors only: %v", err)
	}
	if len(errs.Items) != 1 || errs.Items[0]["id"] != newest {
		t.Fatalf("errors only = %v", errs.Items)
	}

	found, ok, err := w.Log(newest)
	if err != nil || !ok {
		t.Fatalf("log: %v %v", ok, err)
	}
	if found["id"] != newest {
		t.Fatalf("log id = %v", found["id"])
	}
	if _, ok, _ := w.Log("deadbeef"); ok {
		t.Fatal("malformed id must not resolve")
	}
	msgs, ok, err := w.Messages(newest)
	if err != nil || !ok {
		t.Fatalf("messages: %v %v", ok, err)
	}
	if msgs["response"] != "Hi there" {
		t.Fatalf("messages = %v", msgs)
	}

	search, err := w.Logs(LogQuery{Query: "hello"})
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if len(search.Items) != 2 {
		t.Fatalf("search returned %d items", len(search.Items))
	}
	if _, ok := search.Items[0]["score"]; !ok {
		t.Fatalf("search item has no score: %v", search.Items[0])
	}

	sessions, err := w.Sessions(LogQuery{})
	if err != nil {
		t.Fatalf("sessions: %v", err)
	}
	if len(sessions.Items) != 1 {
		t.Fatalf("sessions = %d, want 1 (merged by session id)", len(sessions.Items))
	}
	session := sessions.Items[0]
	if session["id"] != "sess_1" || toI64(session["requests"]) != 2 {
		t.Fatalf("session summary = %v", session)
	}
	if got := session["routes"].([]any); len(got) != 1 || got[0] != "gpt-4o" {
		t.Fatalf("session routes = %v", session["routes"])
	}
	if _, ok, err := w.Session("sess_1"); err != nil || !ok {
		t.Fatalf("session lookup: %v %v", ok, err)
	}

	var rows int
	if err := db.SQLDB().QueryRow(`SELECT COUNT(*) FROM log_message`).Scan(&rows); err != nil {
		t.Fatalf("count messages: %v", err)
	}
	if rows != 2 {
		t.Fatalf("message rows = %d, want 2", rows)
	}
}

func TestUsageAggregation(t *testing.T) {
	w, _ := newWriter(t)
	w.Record(entry(NextID(), nil))
	w.Record(entry(NextID(), func(log map[string]any) {
		log["stream"] = true
		log["ttft_ms"] = int64(120)
		log["tags"] = []string{"prod", "ci"}
		log["route"] = "claude"
		log["error"] = map[string]any{"type": "upstream_error"}
	}))
	if err := w.Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}

	total, err := w.Usage(UsageQuery{})
	if err != nil {
		t.Fatalf("usage: %v", err)
	}
	if len(total) != 1 {
		t.Fatalf("usage rows = %d, want 1", len(total))
	}
	row := total[0]
	for field, want := range map[string]int64{
		"requests": 2, "errors": 1, "input": 20, "output": 10, "streams": 1,
	} {
		if got := toI64(row[field]); got != want {
			t.Fatalf("%s = %d, want %d", field, got, want)
		}
	}
	if _, ok := row["hour"]; ok {
		t.Fatalf("hour must only appear when grouped by it: %v", row)
	}
	if row["p50_ms"] == nil {
		t.Fatalf("p50 missing: %v", row)
	}

	byRoute, err := w.Usage(UsageQuery{GroupBy: []string{"route"}})
	if err != nil {
		t.Fatalf("usage by route: %v", err)
	}
	if len(byRoute) != 2 {
		t.Fatalf("route groups = %d, want 2", len(byRoute))
	}
	if byRoute[0]["route"] != "claude" || toI64(byRoute[0]["requests"]) != 1 {
		t.Fatalf("first route group = %v", byRoute[0])
	}

	byTag, err := w.Usage(UsageQuery{GroupBy: []string{"tag"}})
	if err != nil {
		t.Fatalf("usage by tag: %v", err)
	}
	if len(byTag) != 2 {
		t.Fatalf("tag groups = %d, want 2", len(byTag))
	}
	for _, group := range byTag {
		switch group["tag"] {
		case "prod":
			if toI64(group["requests"]) != 2 {
				t.Fatalf("prod requests = %v", group["requests"])
			}
		case "ci":
			if toI64(group["requests"]) != 1 {
				t.Fatalf("ci requests = %v", group["requests"])
			}
		default:
			t.Fatalf("unexpected tag %v", group["tag"])
		}
	}
}

func TestCleanupRemovesExpiredRows(t *testing.T) {
	w, db := newWriter(t)
	old := NewID(time.Now().Add(-48*time.Hour), 1)
	w.Record(entry(old, nil))
	w.Record(entry(NextID(), nil))
	if err := w.Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}
	stats, err := w.RunCleanup(1, 1)
	if err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	if toI64(stats["logs"]) != 1 {
		t.Fatalf("logs purged = %v", stats["logs"])
	}
	page, err := w.Logs(LogQuery{})
	if err != nil {
		t.Fatalf("logs: %v", err)
	}
	if len(page.Items) != 1 {
		t.Fatalf("remaining logs = %d, want 1", len(page.Items))
	}
	var messages int
	if err := db.SQLDB().QueryRow(`SELECT COUNT(*) FROM log_message`).Scan(&messages); err != nil {
		t.Fatalf("count: %v", err)
	}
	if messages != 1 {
		t.Fatalf("remaining conversations = %d, want 1", messages)
	}
	if status := w.CleanupStatus(); status == nil || toI64(status["logs"]) != 1 {
		t.Fatalf("cleanup status = %v", status)
	}
}

func TestBackpressureDropsPayloads(t *testing.T) {
	queue := make(chan any, 2)
	reg := metrics.New()
	w := &Writer{
		soft:     1,
		hard:     2,
		queue:    queue,
		reg:      reg,
		usage:    map[usageKey]*usageCounters{},
		sessions: map[string]map[string]any{},
		recordOn: func() bool { return true },
	}
	// One queued item reaches the soft limit: the conversation is dropped but the
	// log row is still queued and the counters are kept.
	queue <- &Entry{}
	softEntry := entry(NextID(), nil)
	w.Record(softEntry)
	if softEntry.Messages != nil {
		t.Fatal("soft backpressure must drop the conversation")
	}
	if len(queue) != 2 {
		t.Fatalf("queue = %d, want 2", len(queue))
	}

	// A full queue is the hard limit: only the usage counters survive.
	hardEntry := entry(NextID(), nil)
	w.Record(hardEntry)
	if len(queue) != 2 {
		t.Fatalf("hard backpressure must not enqueue, queue = %d", len(queue))
	}
	w.mu.Lock()
	usageRows := len(w.usage)
	sessionRows := len(w.sessions)
	w.mu.Unlock()
	if usageRows == 0 {
		t.Fatal("hard backpressure must keep the usage counters")
	}
	if sessionRows == 0 {
		t.Fatal("hard backpressure must keep the session counters")
	}
}

func TestHealthDegradesOnWriteError(t *testing.T) {
	w, _ := newWriter(t)
	if _, degraded := w.Health(); degraded {
		t.Fatal("fresh writer must be healthy")
	}
	w.writeError("logs", errTest)
	if info, degraded := w.Health(); !degraded || toI64(info["consecutive_errors"]) != 1 {
		t.Fatalf("health = %v %v", info, degraded)
	}
	w.writeOK()
	if info, _ := w.Health(); toI64(info["consecutive_errors"]) != 0 {
		t.Fatalf("consecutive errors = %v", info["consecutive_errors"])
	}
}

type testError struct{}

func (testError) Error() string { return "boom" }

var errTest = testError{}

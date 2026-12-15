package logs

import (
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/husanpao/llmgate/internal/obs/metrics"
	"github.com/husanpao/llmgate/internal/store/sqlite"
)

func benchWriter(b *testing.B) *Writer {
	b.Helper()
	db, err := sqlite.Open(filepath.Join(b.TempDir(), "litegate.db"))
	if err != nil {
		b.Fatalf("open db: %v", err)
	}
	b.Cleanup(func() { _ = db.Close() })
	w := New(Options{DB: db, Registry: metrics.New(), Soft: 100000, Hard: 200000,
		Logger: discardLogger()})
	b.Cleanup(func() { _ = w.Close() })
	return w
}

func benchEntry(i int) *Entry {
	return &Entry{
		ID: NewID(nowTime(), uint32(i)),
		Log: map[string]any{
			"format": "openai", "stream": true, "route": "gpt-4o", "key_id": "key_1",
			"credential": "cred_1", "upstream_model": "gpt-4o", "status": 200,
			"usage": map[string]any{"input": int64(120), "output": int64(64)},
			"cost":  0.0012, "duration_ms": int64(850), "ttft_ms": int64(220),
			"tags": []string{"bench"}, "client": "other", "session": "sess_bench",
		},
		Messages: map[string]any{
			"request":  map[string]any{"messages": []any{map[string]any{"role": "user", "content": "benchmark prompt"}}},
			"response": "benchmark answer",
		},
	}
}

// BenchmarkRecord measures the hot path: a queue send plus the aggregation of the
// usage and session counters, with no JSON work on the caller's goroutine.
func BenchmarkRecord(b *testing.B) {
	w := benchWriter(b)
	entries := make([]*Entry, 256)
	for i := range entries {
		entries[i] = benchEntry(i)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		w.Record(entries[i%len(entries)])
	}
}

// BenchmarkFlushBatch covers the write side: one transaction per 200 records.
func BenchmarkFlushBatch(b *testing.B) {
	w := benchWriter(b)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		for j := 0; j < batchMax; j++ {
			w.Record(benchEntry(i*batchMax + j))
		}
		b.StartTimer()
		if err := w.Flush(); err != nil {
			b.Fatalf("flush: %v", err)
		}
	}
}

// BenchmarkLogsPage measures a console query over an empty window.
func BenchmarkLogsPage(b *testing.B) {
	w := benchWriter(b)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := w.Logs(LogQuery{Limit: 50}); err != nil {
			b.Fatalf("logs: %v", err)
		}
	}
}

func BenchmarkUsageAggregate(b *testing.B) {
	w := benchWriter(b)
	for i := 0; i < 3600; i++ {
		w.Record(benchEntry(i))
	}
	if err := w.Flush(); err != nil {
		b.Fatalf("flush: %v", err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rows, err := w.Usage(UsageQuery{GroupBy: []string{"hour", "route"}})
		if err != nil {
			b.Fatalf("usage: %v", err)
		}
		if len(rows) == 0 {
			b.Fatal("no usage rows")
		}
	}
}

func discardLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func nowTime() time.Time { return time.Now() }

package health

import (
	"context"
	"testing"
	"time"
)

func TestSnapshotCountsAndCooldown(t *testing.T) {
	now := int64(1_700_000_000_000)
	svc := New(Options{
		Now:     func() int64 { return now },
		Targets: func() []Target { return []Target{{Credential: "c1", Model: "m"}} },
		Credentials: func() []CredentialInfo {
			return []CredentialInfo{{ID: "c1", Name: "main", Protocol: "openai", MaxConcurrency: 4}}
		},
		Inflight: func(string) int { return 2 },
		Queued:   func(string) int { return 1 },
	})
	svc.Record(Target{Credential: "c1", Model: "m"}, "ok", 100, "")
	svc.Record(Target{Credential: "c1", Model: "m"}, "ok", 300, "")
	svc.Record(Target{Credential: "c1", Model: "m"}, "timeout", 0, "read timeout")

	rows := svc.Snapshot()
	if len(rows) != 1 {
		t.Fatalf("rows = %v", rows)
	}
	row := rows[0]
	if row["ok"].(int64) != 2 || row["errors"].(int64) != 1 || row["avg_ms"].(int64) != 133 {
		t.Fatalf("counters = %v", row)
	}
	if row["success_rate"].(float64) != 2.0/3.0 {
		t.Fatalf("rate = %v", row["success_rate"])
	}
	concurrency := row["concurrency"].(map[string]any)
	if concurrency["inflight"] != 2 || concurrency["queued"] != 1 || concurrency["max"] != 4 {
		t.Fatalf("concurrency = %v", concurrency)
	}
	lastErr := row["last_error"].(map[string]any)
	if lastErr["kind"] != "timeout" || lastErr["message"] != "read timeout" {
		t.Fatalf("last_error = %v", lastErr)
	}

	now += 6 * 60 * 1000
	row = svc.Snapshot()[0]
	if row["ok"].(int64) != 0 || row["avg_ms"] != nil {
		t.Fatalf("window not pruned: %v", row)
	}
	if row["last_ok_at"] == nil {
		t.Fatalf("last success should survive the window: %v", row)
	}
}

func TestSnapshotErrorKindsAndNullConcurrency(t *testing.T) {
	svc := New(Options{
		Now:     func() int64 { return 1_700_000_000_000 },
		Targets: func() []Target { return []Target{{Credential: "c1", Model: "m"}} },
		Credentials: func() []CredentialInfo {
			return []CredentialInfo{{ID: "c1", Name: "main", Protocol: "openai"}}
		},
	})
	svc.Record(Target{Credential: "c1", Model: "m"}, "network", 0, "dial tcp: connection refused")
	row := svc.Snapshot()[0]
	kinds, ok := row["error_kinds"].(map[string]int64)
	if !ok || kinds["network"] != 1 {
		t.Fatalf("error_kinds = %v", row["error_kinds"])
	}
	if row["concurrency"] != nil {
		t.Fatalf("concurrency without max_concurrency = %v", row["concurrency"])
	}
}

func TestProbeResults(t *testing.T) {
	svc := New(Options{
		Now:         func() int64 { return time.Now().UnixMilli() },
		Credentials: func() []CredentialInfo { return []CredentialInfo{{ID: "c1"}} },
		Probe: func(_ context.Context, _ string) (string, string, int64) {
			return "ok", "", 12
		},
	})
	rows := svc.ProbeNow(context.Background(), nil)
	if len(rows) != 1 || rows[0]["result"] != "ok" || rows[0]["latency_ms"] != int64(12) {
		t.Fatalf("probe rows = %v", rows)
	}
}

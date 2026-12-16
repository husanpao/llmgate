package routing

import (
	"testing"

	"github.com/husanpao/llmgate/internal/store"
)

func affinityCandidates() []Candidate {
	return []Candidate{
		{Route: "r", Credential: store.Credential{ID: "a"}, UpstreamModel: "m"},
		{Route: "r", Credential: store.Credential{ID: "b"}, UpstreamModel: "m"},
	}
}

func TestStickyReordersAndReportsHit(t *testing.T) {
	table := NewTable(nil)
	table.AffinityPut("r", "s", "b", "m", 2048)

	cands, status, prev := table.Sticky("r", "s", "auto", true, affinityCandidates())
	if status != "hit" {
		t.Fatalf("status = %q, want hit", status)
	}
	if prev == nil || prev.Credential != "b" || prev.CacheRead != 2048 {
		t.Fatalf("prev = %+v", prev)
	}
	if cands[0].Credential.ID != "b" {
		t.Fatalf("sticky target not first: %+v", cands)
	}
}

func TestStickyMissAndOff(t *testing.T) {
	table := NewTable(nil)
	if _, status, prev := table.Sticky("r", "s", "auto", true, affinityCandidates()); status != "miss" || prev != nil {
		t.Fatalf("unknown session: %q %+v", status, prev)
	}
	table.AffinityPut("r", "s", "b", "m", 2048)
	if _, status, _ := table.Sticky("r", "s", "off", true, affinityCandidates()); status != "off" {
		t.Fatalf("mode off: %q", status)
	}
	if _, status, _ := table.Sticky("r", "", "auto", true, affinityCandidates()); status != "miss" {
		t.Fatalf("empty session: %q", status)
	}
}

func TestStickyCacheColdAndBrokenReasons(t *testing.T) {
	table := NewTable(nil)
	now := int64(1_000_000)
	table.aff.now = func() int64 { return now }
	table.AffinityPut("r", "s", "b", "m", 2048)

	now += int64(affinityCacheCold) + 1
	if _, status, _ := table.Sticky("r", "s", "auto", true, affinityCandidates()); status != "broken:cache_cold" {
		t.Fatalf("cold cache: %q", status)
	}
	// Within one turn the target is kept even when the cache may be cold.
	if _, status, _ := table.Sticky("r", "s", "auto", false, affinityCandidates()); status != "hit" {
		t.Fatalf("same turn: %q", status)
	}

	table.AffinityPut("r", "gone", "missing", "m", 0)
	if _, status, _ := table.Sticky("r", "gone", "auto", false, affinityCandidates()); status != "broken:target_gone" {
		t.Fatalf("target gone: %q", status)
	}

	table.SetAffinityUsable(func(Candidate) string { return "concurrency_full" })
	if _, status, _ := table.Sticky("r", "s", "auto", false, affinityCandidates()); status != "broken:concurrency_full" {
		t.Fatalf("unusable target: %q", status)
	}
}

func TestAffinityEntryExpiresAfterIdle(t *testing.T) {
	table := NewTable(nil)
	now := int64(2_000_000)
	table.aff.now = func() int64 { return now }
	table.AffinityPut("r", "s", "b", "m", 0)
	now += int64(affinityIdleMS)
	if _, ok := table.aff.get("r", "s"); ok {
		t.Fatal("idle entry must expire")
	}
	if _, status, prev := table.Sticky("r", "s", "auto", false, affinityCandidates()); status != "miss" || prev != nil {
		t.Fatalf("expired entry: %q %+v", status, prev)
	}
}

func TestCandidatesCarryTierAnsweringAndConcurrency(t *testing.T) {
	f := newFixture(t)
	limited, err := f.creds.Create(map[string]any{
		"name": "limited", "protocol": "openai", "base_url": "http://localhost:1",
		"api_key": "k", "options": map[string]any{"max_concurrency": float64(3)},
	})
	if err != nil {
		t.Fatal(err)
	}
	f.route(t, map[string]any{
		"name": "r",
		"targets": []any{
			target(limited.ID, "m", 1, 0),
		},
	})
	f.table.SetLiveStats(func(credID, model string) (int, int, int) {
		return 2, 1, 1
	})
	rows := f.table.Candidates("r")
	if len(rows) != 1 {
		t.Fatalf("rows = %+v", rows)
	}
	row := rows[0]
	if row["tier"] != "hot" || row["answering"] != 1 || row["state"] != "answering" {
		t.Fatalf("row = %+v", row)
	}
	conc, ok := row["concurrency"].(map[string]any)
	if !ok || conc["inflight"] != 2 || conc["queued"] != 1 || conc["max"] != 3 {
		t.Fatalf("concurrency = %+v", row["concurrency"])
	}

	// Without max_concurrency the row keeps a null concurrency object.
	f.route(t, map[string]any{
		"name":    "plain",
		"targets": []any{target(f.ids["c1"], "m", 1, 0)},
	})
	f.table.Invalidate()
	f.table.SetLiveStats(nil)
	plain := f.table.Candidates("plain")
	if len(plain) != 1 || plain[0]["concurrency"] != nil || plain[0]["answering"] != 0 ||
		plain[0]["state"] != "idle" || plain[0]["tier"] != "hot" {
		t.Fatalf("plain row = %+v", plain)
	}
}

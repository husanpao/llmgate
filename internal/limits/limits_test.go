package limits

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/husanpao/llmgate/internal/store/sqlite"
)

func newDB(t *testing.T) *sqlite.DB {
	t.Helper()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "limits.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestScopeFromMap(t *testing.T) {
	cases := []struct {
		in   map[string]any
		want Scope
		bad  bool
	}{
		{map[string]any{"type": "key", "key_id": "k1"}, Scope{Type: "key", KeyID: "k1"}, false},
		{map[string]any{"type": "route", "route": "r"}, Scope{Type: "route", Route: "r"}, false},
		{map[string]any{"type": "key_route", "key_id": "k", "route": "r"},
			Scope{Type: "key_route", KeyID: "k", Route: "r"}, false},
		{map[string]any{"type": "user", "user_id": "u"}, Scope{Type: "user", UserID: "u"}, false},
		{map[string]any{"type": "tag", "tag": "team-a"}, Scope{Type: "tag", Tag: "team-a"}, false},
		{map[string]any{"type": "tag", "tag": "bad tag"}, Scope{}, true},
		{map[string]any{"type": "nope"}, Scope{}, true},
		{map[string]any{"type": "key"}, Scope{}, true},
	}
	for _, tc := range cases {
		got, err := ScopeFromMap(tc.in)
		if tc.bad {
			if err == nil {
				t.Fatalf("want error for %v", tc.in)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Fatalf("%v: got %+v %v", tc.in, got, err)
		}
	}
}

func TestSetLimitAndFields(t *testing.T) {
	svc := New(newDB(t))
	scope := Scope{Type: "key", KeyID: "k1"}
	limit, deleted, err := svc.SetLimit(scope, map[string]any{
		"rpm": float64(60), "tpm": nil, "max_parallel": float64(2),
	})
	if err != nil || deleted {
		t.Fatal(err)
	}
	if rpm, ok := limit["rpm"].(*int64); !ok || *rpm != 60 {
		t.Fatalf("rpm: %#v", limit["rpm"])
	}
	fields, ok, err := svc.LimitFields(scope)
	if err != nil || !ok {
		t.Fatalf("fields: %v %v %v", fields, ok, err)
	}
	if parallel, ok := fields["max_parallel"].(*int64); !ok || *parallel != 2 {
		t.Fatalf("max_parallel: %#v", fields["max_parallel"])
	}
	if fields["tpm"] != (*int64)(nil) {
		t.Fatalf("tpm must be nil: %#v", fields["tpm"])
	}
	if limit["scope"].(map[string]any)["key_id"] != "k1" {
		t.Fatalf("scope: %#v", limit["scope"])
	}
	if _, _, err := svc.SetLimit(scope, map[string]any{"rpm": float64(0)}); err == nil {
		t.Fatal("zero rpm accepted")
	}
	if _, deleted, err := svc.SetLimit(scope, map[string]any{
		"rpm": nil, "tpm": nil, "max_parallel": nil,
	}); err != nil || !deleted {
		t.Fatalf("clearing must delete: %v %v", deleted, err)
	}
	all, err := svc.ListLimits()
	if err != nil || len(all) != 0 {
		t.Fatalf("limits left: %v %v", all, err)
	}
}

func TestBudgetStatusAndOverBudget(t *testing.T) {
	db := newDB(t)
	svc := New(db)
	scope := Scope{Type: "key", KeyID: "k1"}
	status, deleted, err := svc.SetBudget(scope, map[string]any{
		"period": "month", "max_usd": float64(10),
	})
	if err != nil || deleted {
		t.Fatal(err)
	}
	if status["max_usd"] != float64(10) || status["period"] != "month" {
		t.Fatalf("status: %v", status)
	}
	inner := status["status"].(map[string]any)
	if inner["spent_usd"] != float64(0) || inner["resets_at"] == nil {
		t.Fatalf("spent/reset: %v", inner)
	}
	svc.Spend().Add(time.Now().UnixMilli(), "k1", "", nil, 4)
	if got := inner["spent_usd"]; got != float64(0) {
		t.Fatalf("status is a snapshot: %v", got)
	}
	refreshed, ok, err := svc.BudgetStatus(scope)
	if err != nil || !ok {
		t.Fatal(err)
	}
	if spent := refreshed["status"].(map[string]any)["spent_usd"]; spent != float64(4) {
		t.Fatalf("spent: %v", spent)
	}
	if _, _, exceeded, err := svc.OverBudget("k1", "", nil); err != nil || exceeded {
		t.Fatalf("must not exceed yet: %v %v", exceeded, err)
	}
	svc.Spend().Add(time.Now().UnixMilli(), "k1", "", nil, 6)
	if _, reset, exceeded, err := svc.OverBudget("k1", "", nil); err != nil || !exceeded || reset <= time.Now().UnixMilli() {
		t.Fatalf("must exceed: %v %v %v", exceeded, reset, err)
	}
	if _, _, err := svc.SetBudget(scope, map[string]any{"period": "year", "max_usd": float64(1)}); err == nil {
		t.Fatal("bad period accepted")
	}
	if _, _, err := svc.SetBudget(scope, map[string]any{"period": "day", "max_usd": float64(-1)}); err == nil {
		t.Fatal("negative budget accepted")
	}
	if _, deleted, err := svc.SetBudget(scope, map[string]any{"max_usd": nil}); err != nil || !deleted {
		t.Fatalf("null max_usd must delete: %v %v", deleted, err)
	}
}

func TestKeyLimitsAndPurge(t *testing.T) {
	svc := New(newDB(t))
	if _, _, err := svc.SetLimit(Scope{Type: "key_route", KeyID: "k1", Route: "r1"},
		map[string]any{"rpm": float64(5)}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.SetLimit(Scope{Type: "key_route", KeyID: "k2", Route: "r1"},
		map[string]any{"rpm": float64(6)}); err != nil {
		t.Fatal(err)
	}
	keyLimits, err := svc.KeyLimits("r1")
	if err != nil || len(keyLimits) != 2 {
		t.Fatalf("key limits: %v %v", keyLimits, err)
	}
	applied, err := svc.LimitsFor("k1", "r1")
	if err != nil || len(applied) != 1 || applied[0].A != "k1" {
		t.Fatalf("limits for: %v %v", applied, err)
	}
	if err := svc.PurgeRoute("r1"); err != nil {
		t.Fatal(err)
	}
	if all, _ := svc.ListLimits(); len(all) != 0 {
		t.Fatalf("route purge left %v", all)
	}
	if _, _, err := svc.SetLimit(Scope{Type: "key", KeyID: "k1"}, map[string]any{"rpm": float64(1)}); err != nil {
		t.Fatal(err)
	}
	if err := svc.PurgeKey("k1"); err != nil {
		t.Fatal(err)
	}
	if all, _ := svc.ListLimits(); len(all) != 0 {
		t.Fatalf("key purge left %v", all)
	}
}

func TestPeriods(t *testing.T) {
	// 2026-12-15T10:20:30Z, a Tuesday.
	now := time.Date(2026, 12, 15, 10, 20, 30, 0, time.UTC).UnixMilli()
	day := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC).UnixMilli()
	week := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC).UnixMilli()
	month := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC).UnixMilli()
	if got := PeriodStart("day", now); got != day {
		t.Fatalf("day start: %d", got)
	}
	if got := PeriodStart("week", now); got != week {
		t.Fatalf("week start: %d", got)
	}
	if got := PeriodStart("month", now); got != month {
		t.Fatalf("month start: %d", got)
	}
	if got := PeriodEnd("day", now); got != day+86400000 {
		t.Fatalf("day end: %d", got)
	}
	if got := PeriodEnd("week", now); got != week+7*86400000 {
		t.Fatalf("week end: %d", got)
	}
	if got := PeriodEnd("month", now); got != time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC).UnixMilli() {
		t.Fatalf("month end: %d", got)
	}
}

func TestSpendRebuild(t *testing.T) {
	db := newDB(t)
	now := time.Now().UnixMilli()
	hour := PeriodStart("day", now) / 3600000 * 3600000
	_, err := db.SQLDB().Exec(`INSERT INTO usage_hour (hour, key_id, user_id, tag, cost_usd)
		VALUES (?, 'k1', 'u1', 'team', 0.5)`, hour)
	if err != nil {
		t.Fatal(err)
	}
	spend := NewSpend()
	if err := spend.Rebuild(db); err != nil {
		t.Fatal(err)
	}
	for _, scope := range [][2]string{{"key", "k1"}, {"user", "u1"}, {"tag", "team"}} {
		if got := spend.Spent(scope[0], scope[1], "month", now); got != 0.5 {
			t.Fatalf("%v spent: %v", scope, got)
		}
	}
}

package routing

import (
	"path/filepath"
	"testing"

	"github.com/husanpao/llmgate/internal/credential"
	"github.com/husanpao/llmgate/internal/platform/secret"
	"github.com/husanpao/llmgate/internal/routeadmin"
	"github.com/husanpao/llmgate/internal/store"
	"github.com/husanpao/llmgate/internal/store/sqlite"
)

type fixture struct {
	table  *Table
	creds  *credential.Service
	routes *routeadmin.Service
	ids    map[string]string // credential name -> id
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "r.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	keyring, err := secret.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{table: NewTable(db), creds: credential.New(db, keyring),
		routes: routeadmin.New(db), ids: map[string]string{}}
	for _, name := range []string{"c1", "c2", "c3"} {
		cred, err := f.creds.Create(map[string]any{
			"name": name, "protocol": "openai", "base_url": "http://localhost:1", "api_key": "k",
		})
		if err != nil {
			t.Fatal(err)
		}
		f.ids[name] = cred.ID
	}
	return f
}

func (f *fixture) route(t *testing.T, doc map[string]any) {
	t.Helper()
	if _, err := f.routes.Create(doc); err != nil {
		t.Fatal(err)
	}
}

func target(credName, model string, weight, priority int64) map[string]any {
	return map[string]any{
		"credential": credName, "upstream_model": model,
		"weight": weight, "priority": priority, "enabled": true,
	}
}

func key(id string, all bool, routes ...string) store.APIKey {
	return store.APIKey{ID: id, AllRoutes: all, AllowedRoutes: routes}
}

func TestResolveNamesAndVisibility(t *testing.T) {
	f := newFixture(t)
	f.route(t, map[string]any{
		"name": "gpt-4o", "aliases": []any{"best"},
		"targets": []any{target(f.ids["c1"], "up-4o", 1, 0)},
		"access":  []any{"key-a"},
	})
	f.route(t, map[string]any{
		"name": "claude*",
		"targets": []any{map[string]any{
			"credential": f.ids["c2"], "upstream_model": "*", "weight": 1, "enabled": true,
		}},
	})

	res, err := f.table.Resolve(key("key-a", true), "best")
	if err != nil || res.Route.Name != "gpt-4o" || res.Wildcard {
		t.Fatalf("alias resolve: %+v %v", res, err)
	}
	if _, err := f.table.Resolve(key("key-b", true), "gpt-4o"); err != ErrRouteForbidden {
		t.Fatalf("want forbidden, got %v", err)
	}
	if _, err := f.table.Resolve(key("key-a", false, "other"), "gpt-4o"); err != ErrRouteForbidden {
		t.Fatalf("want forbidden by allowed_routes, got %v", err)
	}
	res, err = f.table.Resolve(key("key-a", true), "claude-3-7-sonnet")
	if err != nil || !res.Wildcard || res.Rest != "-3-7-sonnet" {
		t.Fatalf("wildcard resolve: %+v %v", res, err)
	}
	if _, err := f.table.Resolve(key("key-a", true), "claude"); err != ErrRouteNotFound {
		t.Fatalf("bare prefix must not match: %v", err)
	}
	if _, err := f.table.Resolve(key("key-a", true), "nope"); err != ErrRouteNotFound {
		t.Fatalf("want not found, got %v", err)
	}
}

func TestLongestWildcardWins(t *testing.T) {
	f := newFixture(t)
	f.route(t, map[string]any{
		"name": "*",
		"targets": []any{map[string]any{
			"credential": f.ids["c1"], "upstream_model": "*", "weight": 1, "enabled": true,
		}},
	})
	f.route(t, map[string]any{
		"name": "gpt-*",
		"targets": []any{map[string]any{
			"credential": f.ids["c2"], "upstream_model": "*", "weight": 1, "enabled": true,
		}},
	})
	res, err := f.table.Resolve(key("k", true), "gpt-4o-mini")
	if err != nil || res.Route.Name != "gpt-*" || res.Rest != "4o-mini" {
		t.Fatalf("longest prefix not used: %+v %v", res, err)
	}
}

func TestModelsListingIncludesAliases(t *testing.T) {
	f := newFixture(t)
	f.route(t, map[string]any{
		"name": "gpt-4o", "aliases": []any{"best"},
		"targets": []any{target(f.ids["c1"], "up", 1, 0)},
	})
	f.route(t, map[string]any{
		"name": "private", "access": []any{"someone-else"},
		"targets": []any{target(f.ids["c1"], "up2", 1, 0)},
	})
	names, err := f.table.Models(key("me", true))
	if err != nil {
		t.Fatal(err)
	}
	if len(names) != 2 || names[0] != "best" || names[1] != "gpt-4o" {
		t.Fatalf("unexpected models: %v", names)
	}
	names, err = f.table.Models(key("me", false, "private"))
	if err != nil || len(names) != 0 {
		t.Fatalf("access filtering failed: %v %v", names, err)
	}
}

func TestPlanOrderNestingFallbackAndCap(t *testing.T) {
	f := newFixture(t)
	f.route(t, map[string]any{
		"name":    "nested",
		"targets": []any{target(f.ids["c3"], "nested-up", 1, 0)},
	})
	f.route(t, map[string]any{
		"name":    "backup",
		"targets": []any{target(f.ids["c3"], "backup-up", 1, 0)},
	})
	f.route(t, map[string]any{
		"name":      "main",
		"fallbacks": []any{"backup"},
		"options":   map[string]any{"strategy": "order"},
		"targets": []any{
			target(f.ids["c1"], "first", 1, 0),
			map[string]any{"route": "nested", "weight": int64(1), "enabled": true},
			target(f.ids["c1"], "first", 1, 0), // duplicate
		},
	})
	res, err := f.table.Resolve(key("k", true), "main")
	if err != nil {
		t.Fatal(err)
	}
	cands, err := f.table.Plan(res, 0, "order")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"c1/first", "c3/nested-up", "c3/backup-up"}
	if len(cands) != len(want) {
		t.Fatalf("got %d candidates: %+v", len(cands), cands)
	}
	for i, w := range want {
		got := credName(f, cands[i].Credential.ID) + "/" + cands[i].UpstreamModel
		if got != w {
			t.Fatalf("candidate %d = %s want %s", i, got, w)
		}
	}
	capped, err := f.table.Plan(res, 2, "order")
	if err != nil || len(capped) != 2 {
		t.Fatalf("cap not applied: %v %v", len(capped), err)
	}
}

func TestPlanWildcardSubstitutesModel(t *testing.T) {
	f := newFixture(t)
	f.route(t, map[string]any{
		"name": "claude-*",
		"targets": []any{map[string]any{
			"credential": f.ids["c1"], "upstream_model": "*", "weight": 1, "enabled": true,
		}},
	})
	res, err := f.table.Resolve(key("k", true), "claude-sonnet")
	if err != nil {
		t.Fatal(err)
	}
	cands, err := f.table.Plan(res, 0, "")
	if err != nil || len(cands) != 1 || cands[0].UpstreamModel != "sonnet" {
		t.Fatalf("wildcard substitution: %+v %v", cands, err)
	}
}

func TestPlanPutsCoolingTargetLast(t *testing.T) {
	f := newFixture(t)
	f.route(t, map[string]any{
		"name":    "main",
		"options": map[string]any{"strategy": "order"},
		"targets": []any{
			target(f.ids["c1"], "a", 1, 0),
			target(f.ids["c2"], "b", 1, 0),
		},
	})
	res, err := f.table.Resolve(key("k", true), "main")
	if err != nil {
		t.Fatal(err)
	}
	f.table.Cooldown().Mark(f.ids["c1"], "a", "server", 60000, 0)
	cands, err := f.table.Plan(res, 0, "order")
	if err != nil || len(cands) != 2 {
		t.Fatal(err)
	}
	if cands[0].UpstreamModel != "b" || cands[1].UpstreamModel != "a" {
		t.Fatalf("cooldown ordering wrong: %+v", cands)
	}
}

func TestCooldownScopes(t *testing.T) {
	now := int64(1000)
	c := NewCooldown(func() int64 { return now })
	c.Mark("cred", "model", "credit", 1000, 0)
	if !c.Cooling("cred", "other") {
		t.Fatal("credit cooldown must cover the credential")
	}
	now += creditCooldown.Milliseconds() + 1
	if c.Cooling("cred", "model") {
		t.Fatal("cooldown did not expire")
	}
	c.Mark("cred2", "m", "rate_limit", 1000, 5000)
	now += 1000
	if !c.Cooling("cred2", "m") || c.Cooling("cred2", "m2") {
		t.Fatal("rate limit must be model scoped and use Retry-After")
	}
}

func credName(f *fixture, id string) string {
	for n, got := range f.ids {
		if got == id {
			return n
		}
	}
	return id
}

func BenchmarkPlan(b *testing.B) {
	db, err := sqlite.Open(filepath.Join(b.TempDir(), "b.db"))
	if err != nil {
		b.Fatal(err)
	}
	defer db.Close()
	keyring, _ := secret.New(make([]byte, 32))
	creds := credential.New(db, keyring)
	routes := routeadmin.New(db)
	var ids []string
	for _, name := range []string{"a", "b", "c"} {
		cred, err := creds.Create(map[string]any{"name": name, "protocol": "openai",
			"base_url": "http://localhost:1", "api_key": "k"})
		if err != nil {
			b.Fatal(err)
		}
		ids = append(ids, cred.ID)
	}
	if _, err := routes.Create(map[string]any{
		"name": "main",
		"targets": []any{
			target(ids[0], "m1", 1, 0),
			target(ids[1], "m2", 1, 0),
			target(ids[2], "m3", 1, 1),
		},
	}); err != nil {
		b.Fatal(err)
	}
	table := NewTable(db)
	res, err := table.Resolve(store.APIKey{AllRoutes: true}, "main")
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := table.Plan(res, 8, ""); err != nil {
			b.Fatal(err)
		}
	}
}

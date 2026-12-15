package routeadmin

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/husanpao/llmgate/internal/store"
	"github.com/husanpao/llmgate/internal/store/sqlite"
)

func newService(t *testing.T) (*Service, *sqlite.DB) {
	t.Helper()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "litegate.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	cred := store.Credential{
		ID: "cred_1", Name: "up", Protocol: "openai", BaseURL: "https://api.openai.com/v1",
		Options: map[string]any{}, Enabled: true, CreatedAt: 1, UpdatedAt: 1,
	}
	if err := db.CreateCredential(cred); err != nil {
		t.Fatal(err)
	}
	return New(db), db
}

func target(model string) []any {
	return []any{map[string]any{"credential": "cred_1", "upstream_model": model}}
}

func TestCreateGetUpdateDelete(t *testing.T) {
	svc, _ := newService(t)

	created, err := svc.Create(map[string]any{
		"name":    "gpt-4o",
		"targets": target("gpt-4o"),
		"options": map[string]any{"strategy": "usage"},
		"aliases": []any{"gpt"},
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if created.Name != "gpt-4o" || !created.Enabled || created.Access != "all" {
		t.Fatalf("created: %+v", created)
	}
	if len(created.Aliases) != 1 || created.Aliases[0] != "gpt" {
		t.Fatalf("aliases: %v", created.Aliases)
	}
	if created.Targets[0].Weight != 1 || created.CreatedAt == 0 {
		t.Fatalf("target defaults: %+v", created)
	}

	got, err := svc.Get("gpt-4o")
	if err != nil || got.Name != "gpt-4o" {
		t.Fatalf("get: %v %+v", err, got)
	}

	updated, err := svc.Update("gpt-4o", map[string]any{
		"options": map[string]any{"loop_guard": true},
		"enabled": false,
	})
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if updated.Enabled || updated.Options["strategy"] != "usage" || updated.Options["loop_guard"] != true {
		t.Fatalf("update result: %+v", updated)
	}
	if len(updated.Targets) != 1 || len(updated.Aliases) != 1 {
		t.Fatalf("omitted fields must be kept: %+v", updated)
	}

	if err := svc.Delete("gpt-4o"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := svc.Get("gpt-4o"); !AsNotFound(err) {
		t.Fatalf("deleted route still visible: %v", err)
	}
	// Deleting an unknown route succeeds, like mnesia:delete/1.
	if err := svc.Delete("gpt-4o"); err != nil {
		t.Fatalf("delete unknown: %v", err)
	}
}

func TestCreateErrors(t *testing.T) {
	svc, _ := newService(t)

	if _, err := svc.Create(map[string]any{"targets": target("m")}); err == nil ||
		err.Error() != "Missing field: name" {
		t.Fatalf("missing name: %v", err)
	}
	if _, err := svc.Create(map[string]any{"name": "bad name", "targets": target("m")}); err == nil ||
		err.Error() != "Invalid field: name" {
		t.Fatalf("invalid name: %v", err)
	}
	if _, err := svc.Create(map[string]any{"name": "r"}); err == nil ||
		err.Error() != "Missing field: targets" {
		t.Fatalf("missing targets: %v", err)
	}
	if _, err := svc.Create(map[string]any{
		"name": "r", "targets": []any{map[string]any{"credential": "nope", "upstream_model": "m"}},
	}); err == nil || err.Error() != "Unknown credential: nope" {
		t.Fatalf("unknown credential: %v", err)
	}
	if _, err := svc.Create(map[string]any{
		"name": "r", "targets": target("m"), "options": map[string]any{"rules": "x"},
	}); err == nil || err.Error() != "Invalid field: options.rules" {
		t.Fatalf("deep option validation: %v", err)
	}

	if _, err := svc.Create(map[string]any{"name": "r", "targets": target("m")}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Create(map[string]any{"name": "r", "targets": target("m")}); !errors.Is(err, sqlite.ErrExists) {
		t.Fatalf("duplicate route: %v", err)
	}
	if _, err := svc.Create(map[string]any{
		"name": "other", "targets": target("m"), "aliases": []any{"r"},
	}); err == nil || err.Error() != "Alias already used by a route or another alias: r" {
		t.Fatalf("alias colliding with a route name: %v", err)
	}
}

func TestNestedTargetsAndGraph(t *testing.T) {
	svc, _ := newService(t)

	// d <- c <- b <- a is exactly three levels of nesting.
	if _, err := svc.Create(map[string]any{"name": "d", "targets": target("m")}); err != nil {
		t.Fatal(err)
	}
	for _, step := range [][2]string{{"c", "d"}, {"b", "c"}, {"a", "b"}} {
		if _, err := svc.Create(map[string]any{
			"name": step[0], "targets": []any{map[string]any{"route": step[1]}},
		}); err != nil {
			t.Fatalf("create %s: %v", step[0], err)
		}
	}
	if _, err := svc.Create(map[string]any{
		"name": "e", "targets": []any{map[string]any{"route": "a"}},
	}); err == nil || err.Error() != "Invalid field: nesting_too_deep" {
		t.Fatalf("depth 4: %v", err)
	}
	_, err := svc.Update("d", map[string]any{
		"targets": []any{map[string]any{"route": "a"}},
	})
	if err == nil || !strings.Contains(err.Error(), "route_cycle") {
		t.Fatalf("cycle: %v", err)
	}
}

func TestDeleteRefusedWhileReferenced(t *testing.T) {
	svc, _ := newService(t)

	if _, err := svc.Create(map[string]any{"name": "base", "targets": target("m")}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Create(map[string]any{
		"name": "child", "targets": target("m"), "fallbacks": []any{"base"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Create(map[string]any{
		"name": "judge", "targets": target("m"), "options": map[string]any{"classifier": "base"},
	}); err != nil {
		t.Fatal(err)
	}

	err := svc.Delete("base")
	var used *InUseError
	if !errors.As(err, &used) {
		t.Fatalf("expected in-use error, got %v", err)
	}
	if strings.Join(used.Routes, ",") != "child,judge" {
		t.Fatalf("in-use routes: %v", used.Routes)
	}
	if err := svc.Delete("judge"); err != nil {
		t.Fatalf("delete judge: %v", err)
	}
	if err := svc.Delete("child"); err != nil {
		t.Fatalf("delete child: %v", err)
	}
	if err := svc.Delete("base"); err != nil {
		t.Fatalf("delete base: %v", err)
	}
}

func TestWildcardRoute(t *testing.T) {
	svc, _ := newService(t)

	if _, err := svc.Create(map[string]any{"name": "plain", "targets": target("*")}); err == nil ||
		err.Error() != "Invalid field: upstream_model" {
		t.Fatalf("wildcard model on plain route: %v", err)
	}
	created, err := svc.Create(map[string]any{"name": "openrouter/*", "targets": target("*")})
	if err != nil {
		t.Fatalf("wildcard route: %v", err)
	}
	if created.Targets[0].UpstreamModel != "*" {
		t.Fatalf("wildcard target: %+v", created.Targets[0])
	}
	// A nested target may not be a wildcard route.
	if _, err := svc.Create(map[string]any{
		"name": "nest", "targets": []any{map[string]any{"route": "openrouter/*"}},
	}); err == nil || err.Error() != "Invalid field: targets" {
		t.Fatalf("nested wildcard: %v", err)
	}
}

func TestListIsSortedAndCarriesAliases(t *testing.T) {
	svc, _ := newService(t)

	for _, name := range []string{"b", "a"} {
		if _, err := svc.Create(map[string]any{
			"name": name, "targets": target("m"), "aliases": []any{name + "-alias"},
		}); err != nil {
			t.Fatal(err)
		}
	}
	list, err := svc.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].Name != "a" || list[1].Name != "b" {
		t.Fatalf("list order: %+v", list)
	}
	if len(list[0].Aliases) != 1 || list[0].Aliases[0] != "a-alias" {
		t.Fatalf("list aliases: %+v", list[0].Aliases)
	}
	if list[0].Options == nil {
		t.Fatal("options must decode to a map")
	}
}

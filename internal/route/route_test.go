package route

import (
	"encoding/json"
	"testing"
)

// fakeQuery resolves references from in-memory maps.
type fakeQuery struct {
	routes      map[string]bool
	disabled    map[string]bool
	credentials map[string]bool
	aliases     map[string]string
}

func (q *fakeQuery) RouteExists(name string) (bool, error) { return q.routes[name], nil }
func (q *fakeQuery) RouteEnabled(name string) (bool, error) {
	return q.routes[name] && !q.disabled[name], nil
}
func (q *fakeQuery) CredentialExists(id string) (bool, error) { return q.credentials[id], nil }
func (q *fakeQuery) AliasOwner(alias string) (string, bool, error) {
	owner, ok := q.aliases[alias]
	return owner, ok, nil
}

func query() *fakeQuery {
	return &fakeQuery{
		routes:      map[string]bool{},
		disabled:    map[string]bool{},
		credentials: map[string]bool{"cred_1": true},
		aliases:     map[string]string{},
	}
}

func targets(upstream string) []any {
	return []any{map[string]any{"credential": "cred_1", "upstream_model": upstream}}
}

func build(t *testing.T, input map[string]any, name string, q *fakeQuery) (Route, []string, error) {
	t.Helper()
	return Build(input, name, q, Options{CheckRefs: true})
}

func TestBuildValidatesTargets(t *testing.T) {
	q := query()
	if _, _, err := build(t, map[string]any{"targets": []any{}}, "r", q); err == nil ||
		err.Error() != "Invalid field: targets" {
		t.Fatalf("empty targets: %v", err)
	}
	if _, _, err := build(t, map[string]any{"targets": targets("m")}, "r", q); err != nil {
		t.Fatalf("valid target: %v", err)
	}
	if _, _, err := build(t, map[string]any{"targets": []any{map[string]any{
		"credential": "nope", "upstream_model": "m"}}}, "r", q); err == nil ||
		err.Error() != "Unknown credential: nope" {
		t.Fatalf("unknown credential: %v", err)
	}
	// "*" is only valid on wildcard routes.
	if _, _, err := build(t, map[string]any{"targets": targets("*")}, "r", q); err == nil ||
		err.Error() != "Invalid field: upstream_model" {
		t.Fatalf("wildcard model on plain route: %v", err)
	}
	if _, _, err := build(t, map[string]any{"targets": targets("*")}, "gpt-*", q); err != nil {
		t.Fatalf("wildcard route must accept *: %v", err)
	}
}

func TestBuildTargetDefaults(t *testing.T) {
	q := query()
	raw := `{"targets":[{"credential":"cred_1","upstream_model":"gpt-4o","model_ref":["openai","gpt-4o"],"weight":3,"priority":2,"enabled":false}],
		"access":["b","a","a"],"options":{"cache_ttl_s":60,"loop_guard":true},"enabled":true}`
	var input map[string]any
	if err := json.Unmarshal([]byte(raw), &input); err != nil {
		t.Fatal(err)
	}
	r, _, err := build(t, input, "r", q)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	target := r.Targets[0]
	if target.Weight != 3 || target.Priority != 2 || target.Enabled {
		t.Fatalf("target = %+v", target)
	}
	if len(target.ModelRef) != 2 || target.ModelRef[1] != "gpt-4o" {
		t.Fatalf("model_ref = %v", target.ModelRef)
	}
	access := r.Access.([]string)
	if len(access) != 2 || access[0] != "a" || access[1] != "b" {
		t.Fatalf("access = %v", access)
	}
	if r.Options["cache_ttl_s"] != float64(60) {
		t.Fatalf("options = %v", r.Options)
	}
}

func TestBuildRejectsUnknownOptions(t *testing.T) {
	q := query()
	_, _, err := build(t, map[string]any{"targets": targets("m"),
		"options": map[string]any{"nope": 1}}, "r", q)
	if err == nil || err.Error() != "Invalid field: options.nope" {
		t.Fatalf("error = %v", err)
	}
}

func TestBuildAliases(t *testing.T) {
	q := query()
	q.routes["taken"] = true
	q.aliases["used"] = "other"

	_, _, err := build(t, map[string]any{"targets": targets("m"), "aliases": []any{"taken"}}, "r", q)
	if err == nil || err.Error() != "Alias already used by a route or another alias: taken" {
		t.Fatalf("route alias clash: %v", err)
	}
	_, _, err = build(t, map[string]any{"targets": targets("m"), "aliases": []any{"used"}}, "r", q)
	if err == nil || err.Error() != "Alias already used by a route or another alias: used" {
		t.Fatalf("alias clash: %v", err)
	}
	_, _, err = build(t, map[string]any{"targets": targets("m"), "aliases": []any{"gpt*"}}, "r", q)
	if err == nil || err.Error() != "Invalid field: aliases" {
		t.Fatalf("wildcard alias: %v", err)
	}
	_, aliases, err := build(t, map[string]any{"targets": targets("m"),
		"aliases": []any{"b", "a", "a"}}, "r", q)
	if err != nil {
		t.Fatalf("aliases: %v", err)
	}
	if len(aliases) != 2 || aliases[0] != "a" || aliases[1] != "b" {
		t.Fatalf("aliases = %v", aliases)
	}
}

func TestCheckGraph(t *testing.T) {
	// Depth is the number of hops; the reference allows up to three.
	if err := CheckGraph(map[string][]string{"a": {"b"}, "b": {"c"}, "c": {"d"}, "d": {}}); err != nil {
		t.Fatalf("depth 3 must be allowed: %v", err)
	}
	err := CheckGraph(map[string][]string{"a": {"b"}, "b": {"c"}, "c": {"d"}, "d": {"e"}, "e": {}})
	if err == nil || err.Error() != "Invalid field: nesting_too_deep" {
		t.Fatalf("depth 4 error = %v", err)
	}
	err = CheckGraph(map[string][]string{"a": {"b"}, "b": {"a"}})
	if err == nil {
		t.Fatal("cycle must be rejected")
	}
}

func TestCheckName(t *testing.T) {
	for _, name := range []string{"gpt-4o", "vendor/*", "*"} {
		if !ValidName(name) {
			t.Fatalf("%q must be valid", name)
		}
	}
	for _, name := range []string{"", "a b", "a*b", "**", "a**"} {
		if ValidName(name) {
			t.Fatalf("%q must be invalid", name)
		}
	}
}

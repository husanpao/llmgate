package route

import (
	"strings"
	"testing"
)

func rule(rules ...any) map[string]any {
	return map[string]any{"rules": rules}
}

func TestStrategyOption(t *testing.T) {
	for _, value := range []string{"weighted", "order", "rotate", "usage", "smart", "pace"} {
		if !Strategy(value) {
			t.Fatalf("strategy %q must be valid", value)
		}
	}
	for _, value := range []any{"nope", 1, nil, []any{"usage"}} {
		if Strategy(value) {
			t.Fatalf("strategy %v must be invalid", value)
		}
	}
}

func TestClassifierOption(t *testing.T) {
	if !NonEmptyString("classifier-route") {
		t.Fatal("non-empty classifier must be valid")
	}
	for _, value := range []any{"", map[string]any{}, 1, nil} {
		if NonEmptyString(value) {
			t.Fatalf("classifier %v must be invalid", value)
		}
	}
}

func TestRulesOption(t *testing.T) {
	valid := []map[string]any{
		rule(),
		rule(map[string]any{"use": "a"}),
		rule(map[string]any{"skip": []any{"cred_1", "nested"}}),
		rule(map[string]any{"use": "a", "when": map[string]any{}}),
		rule(map[string]any{"use": "a", "when": map[string]any{"min_tokens": 10, "max_tokens": 20}}),
		rule(map[string]any{"use": "a", "when": map[string]any{"images": true, "thinking": false}}),
		rule(map[string]any{"use": "a", "when": map[string]any{"client": []any{"openai", "anthropic", "responses"}}}),
		rule(map[string]any{"use": "a", "when": map[string]any{"tool": []any{"claude-code", "codex"}}}),
		rule(map[string]any{"use": "a", "when": map[string]any{"tags": []any{"proj"}}}),
		rule(map[string]any{"use": "a", "when": map[string]any{"hours": "09:00-18:00"}}),
		rule(map[string]any{"use": "a", "when": map[string]any{"hours": "22:00-06:00"}}),
		rule(map[string]any{"use": "a", "when": map[string]any{"hours": "09:00-24:00"}}),
		rule(map[string]any{"use": "a", "when": map[string]any{"intent": "code"}}),
	}
	for i, input := range valid {
		merged, err := MergeOptions(RouteSpec, input, nil)
		if err != nil {
			t.Fatalf("valid rules %d rejected: %v", i, err)
		}
		if _, ok := merged["rules"]; !ok {
			t.Fatalf("rules %d missing after merge", i)
		}
	}

	invalid := []map[string]any{
		map[string]any{"rules": "nope"},
		rule(map[string]any{}),
		rule(map[string]any{"use": "a", "skip": []any{"b"}}),
		rule(map[string]any{"use": ""}),
		rule(map[string]any{"skip": []any{}}),
		rule(map[string]any{"skip": []any{1}}),
		rule(map[string]any{"use": "a", "extra": true}),
		rule(map[string]any{"use": "a", "when": map[string]any{"min_tokens": -1}}),
		rule(map[string]any{"use": "a", "when": map[string]any{"images": "yes"}}),
		rule(map[string]any{"use": "a", "when": map[string]any{"client": []any{}}}),
		rule(map[string]any{"use": "a", "when": map[string]any{"client": []any{"grpc"}}}),
		rule(map[string]any{"use": "a", "when": map[string]any{"tool": []any{}}}),
		rule(map[string]any{"use": "a", "when": map[string]any{"tool": []any{"a/b"}}}),
		rule(map[string]any{"use": "a", "when": map[string]any{"tags": []any{}}}),
		rule(map[string]any{"use": "a", "when": map[string]any{"hours": "24:00-24:00"}}),
		rule(map[string]any{"use": "a", "when": map[string]any{"hours": "09:00-18:60"}}),
		rule(map[string]any{"use": "a", "when": map[string]any{"hours": "9-18"}}),
		rule(map[string]any{"use": "a", "when": map[string]any{"intent": ""}}),
		rule(map[string]any{"use": "a", "when": map[string]any{"intent": strings.Repeat("x", 501)}}),
		rule(map[string]any{"use": "a", "when": map[string]any{"unknown": true}}),
	}
	for i, input := range invalid {
		if _, err := MergeOptions(RouteSpec, input, nil); err == nil ||
			!strings.Contains(err.Error(), "Invalid field: options.rules") {
			t.Fatalf("invalid rules %d: %v", i, err)
		}
	}

	many := make([]any, 17)
	for i := range many {
		many[i] = map[string]any{"use": "a"}
	}
	if _, err := MergeOptions(RouteSpec, rule(many...), nil); err == nil {
		t.Fatal("17 rules must be rejected")
	}
	ok := many[:16]
	if _, err := MergeOptions(RouteSpec, rule(ok...), nil); err != nil {
		t.Fatalf("16 rules must be accepted: %v", err)
	}
}

func TestPlanAndBalanceOptions(t *testing.T) {
	validPlans := []any{
		map[string]any{"kind": "minimax"},
		map[string]any{"kind": "glm", "reserve_pct": 0},
		map[string]any{"kind": "kimi", "reserve_pct": 100, "window_caps": map[string]any{"week": 80}},
	}
	for i, plan := range validPlans {
		if _, err := MergeOptions(CredentialSpec, map[string]any{"plan": plan}, nil); err != nil {
			t.Fatalf("valid plan %d: %v", i, err)
		}
	}
	invalidPlans := []any{
		map[string]any{"kind": "claude"},
		map[string]any{"kind": "glm", "reserve_pct": 101},
		map[string]any{"kind": "glm", "reserve_pct": -1},
		map[string]any{"kind": "glm", "window_caps": map[string]any{"week": 101}},
		map[string]any{"kind": "glm", "window_caps": map[string]any{"week": "80"}},
		map[string]any{"kind": "glm", "window_caps": map[string]any{"": 10}},
		map[string]any{"kind": "glm", "unknown": true},
		"glm",
	}
	for i, plan := range invalidPlans {
		if _, err := MergeOptions(CredentialSpec, map[string]any{"plan": plan}, nil); err == nil ||
			!strings.Contains(err.Error(), "Invalid field: options.plan") {
			t.Fatalf("invalid plan %d: %v", i, err)
		}
	}

	validBalances := []any{
		map[string]any{"kind": "deepseek"},
		map[string]any{"kind": "moonshot", "alert_below": 0},
		map[string]any{"kind": "openrouter", "alert_below": 12.5},
		map[string]any{"kind": "newapi", "alert_below": 3},
	}
	for i, balance := range validBalances {
		if _, err := MergeOptions(CredentialSpec, map[string]any{"balance": balance}, nil); err != nil {
			t.Fatalf("valid balance %d: %v", i, err)
		}
	}
	invalidBalances := []any{
		map[string]any{"kind": "stripe"},
		map[string]any{"kind": "deepseek", "alert_below": -1},
		map[string]any{"kind": "deepseek", "alert_below": "10"},
		map[string]any{"kind": "deepseek", "extra": 1},
	}
	for i, balance := range invalidBalances {
		if _, err := MergeOptions(CredentialSpec, map[string]any{"balance": balance}, nil); err == nil ||
			!strings.Contains(err.Error(), "Invalid field: options.balance") {
			t.Fatalf("invalid balance %d: %v", i, err)
		}
	}
}

func TestMergeOptionsIsPartial(t *testing.T) {
	existing := map[string]any{"cache_ttl_s": int64(60), "loop_guard": true}
	merged, err := MergeOptions(RouteSpec, map[string]any{"loop_guard": nil, "strategy": "order"}, existing)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := merged["loop_guard"]; ok {
		t.Fatal("null must delete the option")
	}
	if merged["cache_ttl_s"] != int64(60) || merged["strategy"] != "order" {
		t.Fatalf("merge: %v", merged)
	}
	if _, err := MergeOptions(RouteSpec, map[string]any{"nope": 1}, existing); err == nil ||
		err.Error() != "Invalid field: options.nope" {
		t.Fatalf("unknown option: %v", err)
	}
}

func TestBuildRejectsUnknownFields(t *testing.T) {
	q := query()
	_, _, err := Build(map[string]any{
		"targets": targets("m"),
		"rules":   []any{},
		"alias":   []any{"x"},
	}, "r", q, Options{CheckRefs: true})
	var invalid *Error
	if !asError(err, &invalid) {
		t.Fatalf("expected a route error, got %v", err)
	}
	if len(invalid.Unknown) != 2 || invalid.Unknown[0] != "alias" || invalid.Unknown[1] != "rules" {
		t.Fatalf("unknown fields: %v", invalid.Unknown)
	}
	if !strings.Contains(invalid.Msg, "Unknown top-level fields: alias, rules") {
		t.Fatalf("message: %s", invalid.Msg)
	}
}

func TestBuildUpdateKeepsOmittedFields(t *testing.T) {
	q := query()
	q.routes["base"] = true
	old, aliases, err := Build(map[string]any{
		"targets":   targets("gpt-4o"),
		"access":    []any{"key_2", "key_1"},
		"options":   map[string]any{"cache_ttl_s": 30, "strategy": "usage"},
		"aliases":   []any{"gpt-alias"},
		"fallbacks": []any{"base"},
	}, "r", q, Options{CheckRefs: true})
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	old.Aliases = aliases

	updated, gotAliases, err := Build(map[string]any{
		"options": map[string]any{"loop_guard": true},
	}, "r", q, Options{CheckRefs: true, Existing: &old})
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if len(updated.Targets) != 1 || updated.Targets[0].UpstreamModel != "gpt-4o" {
		t.Fatalf("targets must be kept: %+v", updated.Targets)
	}
	if len(updated.Fallbacks) != 1 || updated.Fallbacks[0] != "base" {
		t.Fatalf("fallbacks must be kept: %v", updated.Fallbacks)
	}
	if access, ok := updated.Access.([]string); !ok || len(access) != 2 {
		t.Fatalf("access must be kept: %v", updated.Access)
	}
	if updated.Options["cache_ttl_s"] != 30 || updated.Options["strategy"] != "usage" ||
		updated.Options["loop_guard"] != true {
		t.Fatalf("options must be merged: %v", updated.Options)
	}
	if len(gotAliases) != 1 || gotAliases[0] != "gpt-alias" {
		t.Fatalf("aliases must be kept: %v", gotAliases)
	}
}

func TestBuildClassifierReferenceRules(t *testing.T) {
	q := query()
	q.routes["judge"] = true
	q.disabled["off"] = true
	q.routes["off"] = true

	if _, _, err := Build(map[string]any{
		"targets": targets("m"),
		"options": map[string]any{"classifier": "judge"},
	}, "r", q, Options{CheckRefs: true}); err != nil {
		t.Fatalf("classifier: %v", err)
	}
	if _, _, err := Build(map[string]any{
		"targets": targets("m"),
		"options": map[string]any{"classifier": "off"},
	}, "r", q, Options{CheckRefs: true}); err == nil || err.Error() != "Route is disabled: off" {
		t.Fatalf("disabled classifier: %v", err)
	}
	if _, _, err := Build(map[string]any{
		"targets": targets("m"),
		"options": map[string]any{"decision_route": "missing"},
	}, "r", q, Options{CheckRefs: true}); err == nil || err.Error() != "Unknown route: missing" {
		t.Fatalf("unknown decision route: %v", err)
	}
	// The import first pass skips missing references but still rejects disabled
	// ones, exactly like lg_routes:check_classifier/1.
	if _, _, err := Build(map[string]any{
		"targets": targets("m"),
		"options": map[string]any{"decision_route": "missing"},
	}, "r", q, Options{CheckRefs: false}); err != nil {
		t.Fatalf("first import pass: %v", err)
	}
}

func TestCheckGraphLimits(t *testing.T) {
	if err := CheckGraph(map[string][]string{"a": {"b"}, "b": {"c"}, "c": {}}); err != nil {
		t.Fatalf("depth 2: %v", err)
	}
	if err := CheckGraph(map[string][]string{
		"a": {"b"}, "b": {"c"}, "c": {"d"}, "d": {"e"}, "e": {},
	}); err == nil || err.Error() != "Invalid field: nesting_too_deep" {
		t.Fatalf("depth 4: %v", err)
	}
	err := CheckGraph(map[string][]string{"a": {"b"}, "b": {"a"}})
	if err == nil || !strings.Contains(err.Error(), "route_cycle") {
		t.Fatalf("cycle: %v", err)
	}
}

func asError(err error, target **Error) bool {
	e, ok := err.(*Error)
	if ok {
		*target = e
	}
	return ok
}

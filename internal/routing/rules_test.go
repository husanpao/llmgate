package routing

import (
	"testing"

	"github.com/husanpao/llmgate/internal/route"
)

func ruleRoute(rules ...map[string]any) route.Route {
	list := make([]any, 0, len(rules))
	for _, rule := range rules {
		list = append(list, rule)
	}
	return route.Route{Name: "main", Options: map[string]any{"rules": list}}
}

func useRule(intent, use string) map[string]any {
	when := map[string]any{}
	if intent != "" {
		when["intent"] = intent
	}
	return map[string]any{"when": when, "use": use}
}

func TestDecideRuleMatchesIntentCaseInsensitively(t *testing.T) {
	r := ruleRoute(
		map[string]any{"when": map[string]any{"intent": "writing tests"}, "use": "strong"},
		useRule("", "fallback"),
	)
	var got []string
	facts := RuleFacts{Classify: func(intents []string) IntentOutcome {
		got = append([]string{}, intents...)
		return IntentOutcome{Answer: 1}
	}}
	decision := DecideRule(r, facts)
	if !decision.Matched || decision.Index != 1 || decision.Use != "strong" {
		t.Fatalf("decision: %+v", decision)
	}
	if decision.Intent == nil || decision.Intent.Answer != 1 || len(decision.Intent.Intents) != 1 ||
		decision.Intent.Intents[0] != "writing tests" {
		t.Fatalf("intent outcome: %+v", decision.Intent)
	}
	if len(got) != 1 || got[0] != "writing tests" {
		t.Fatalf("classifier intents: %v", got)
	}
}

func TestDecideRuleIntentMissFallsThrough(t *testing.T) {
	r := ruleRoute(
		map[string]any{"when": map[string]any{"intent": "writing tests"}, "use": "strong"},
		useRule("", "fallback"),
	)
	decision := DecideRule(r, RuleFacts{Classify: func([]string) IntentOutcome {
		return IntentOutcome{Answer: 0}
	}})
	if !decision.Matched || decision.Index != 2 || decision.Use != "fallback" {
		t.Fatalf("decision: %+v", decision)
	}
	if decision.Intent == nil || decision.Intent.Answer != 0 {
		t.Fatalf("classification outcome must be reported: %+v", decision.Intent)
	}
}

func TestDecideRuleIntentNeedsAllOtherConditions(t *testing.T) {
	r := ruleRoute(
		map[string]any{"when": map[string]any{"intent": "writing tests", "client": []any{"anthropic"}}, "use": "strong"},
		useRule("", "fallback"),
	)
	called := false
	decision := DecideRule(r, RuleFacts{Client: "openai", Classify: func([]string) IntentOutcome {
		called = true
		return IntentOutcome{Answer: 1}
	}})
	if called {
		t.Fatal("classifier must not run when another condition fails")
	}
	if !decision.Matched || decision.Index != 2 || decision.Intent != nil {
		t.Fatalf("decision: %+v", decision)
	}
}

func TestDecideRuleStopsCollectingAtFirstIntentFreeHit(t *testing.T) {
	r := ruleRoute(
		map[string]any{"when": map[string]any{"intent": "a"}, "use": "one"},
		map[string]any{"when": map[string]any{"intent": "b"}, "use": "two"},
		useRule("", "stop"),
		map[string]any{"when": map[string]any{"intent": "c"}, "use": "three"},
	)
	var got []string
	decision := DecideRule(r, RuleFacts{Classify: func(intents []string) IntentOutcome {
		got = append([]string{}, intents...)
		return IntentOutcome{Answer: 1}
	}})
	if len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Fatalf("intents must stop before the first intent-free hit: %v", got)
	}
	if !decision.Matched || decision.Index != 1 || decision.Use != "one" {
		t.Fatalf("decision: %+v", decision)
	}
}

func TestDecideRuleWithoutClassifierNeverMatchesIntent(t *testing.T) {
	r := ruleRoute(map[string]any{"when": map[string]any{"intent": "a"}, "use": "one"})
	decision := DecideRule(r, RuleFacts{})
	if decision.Matched || decision.Index != 0 {
		t.Fatalf("decision: %+v", decision)
	}
	if decision.Intent == nil || decision.Intent.Answer != 0 {
		t.Fatalf("classification attempt must be reported: %+v", decision.Intent)
	}
}

func TestDecideRuleIntentSkip(t *testing.T) {
	r := ruleRoute(map[string]any{
		"when": map[string]any{"intent": "expensive"},
		"skip": []any{"cred-1"},
	})
	decision := DecideRule(r, RuleFacts{Classify: func([]string) IntentOutcome {
		return IntentOutcome{Answer: 1}
	}})
	if !decision.Matched || decision.Index != 1 || len(decision.Skip) != 1 || decision.Skip[0] != "cred-1" {
		t.Fatalf("decision: %+v", decision)
	}
}

func TestDecideRuleDeduplicatesIntentsCaseInsensitively(t *testing.T) {
	r := ruleRoute(
		map[string]any{"when": map[string]any{"intent": "Tests"}, "use": "one"},
		map[string]any{"when": map[string]any{"intent": "tests"}, "use": "two"},
		useRule("", "fallback"),
	)
	var got []string
	decision := DecideRule(r, RuleFacts{Classify: func(intents []string) IntentOutcome {
		got = append([]string{}, intents...)
		return IntentOutcome{Answer: 1}
	}})
	if len(got) != 1 || got[0] != "Tests" {
		t.Fatalf("intents: %v", got)
	}
	if decision.Index != 1 || decision.Use != "one" {
		t.Fatalf("decision: %+v", decision)
	}
}

func TestDecideRuleIndexIsOneBased(t *testing.T) {
	r := ruleRoute(
		map[string]any{"when": map[string]any{"min_tokens": 1000}, "use": "long"},
		useRule("", "short"),
	)
	decision := DecideRule(r, RuleFacts{Tokens: 10})
	if !decision.Matched || decision.Index != 2 || decision.Use != "short" {
		t.Fatalf("decision: %+v", decision)
	}
}

func TestPlanWithRuleSkipAllKeepsCandidates(t *testing.T) {
	f := newFixture(t)
	f.route(t, map[string]any{
		"name":    "main",
		"targets": []any{target(f.ids["c1"], "a", 1, 0)},
	})
	res, err := f.table.Resolve(key("k", true), "main")
	if err != nil {
		t.Fatal(err)
	}
	all := RuleDecision{Matched: true, Index: 1, Skip: []string{f.ids["c1"]}}
	candidates, err := f.table.PlanWithRule(res, all, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(candidates) != 1 {
		t.Fatalf("skipping every candidate must keep the plan, got %+v", candidates)
	}
	none := RuleDecision{Matched: true, Index: 1}
	candidates, err = f.table.PlanWithRule(res, none, 0)
	if err != nil || len(candidates) != 1 {
		t.Fatalf("plain rule plan: %+v %v", candidates, err)
	}
}

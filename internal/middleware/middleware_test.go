package middleware

import (
	"io"
	"log/slog"
	"testing"
)

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestImplCatalogue(t *testing.T) {
	items := ImplInfo("zh")
	if len(items) != len(builtins) {
		t.Fatalf("impls = %d", len(items))
	}
	for _, item := range items {
		if item["impl"] == "" || item["title"] == "" || item["source"] != "builtin" {
			t.Fatalf("impl info: %v", item)
		}
	}
	en := ImplInfo("en")
	if en[0]["title"] == items[0]["title"] {
		t.Fatalf("english catalogue not localized")
	}
}

func TestValidateOptions(t *testing.T) {
	if err := validateOptions("word_guard", map[string]any{}); err == nil {
		t.Fatal("empty words must be rejected")
	}
	if err := validateOptions("param_override", map[string]any{"unset": []any{"model"}}); err == nil {
		t.Fatal("unsetting model must be rejected")
	}
	if err := validateOptions("remote", map[string]any{"node": "bad", "module": "m"}); err == nil {
		t.Fatal("bad node must be rejected")
	}
	if err := validateOptions("model_map", map[string]any{"mapping": map[string]any{"a": "b"}}); err != nil {
		t.Fatal(err)
	}
}

func TestHooksFor(t *testing.T) {
	if hooks := HooksFor("word_guard", map[string]any{"mode": "mask"}); len(hooks) != 2 ||
		hooks[0] != "on_event" || hooks[1] != "on_response" {
		t.Fatalf("mask hooks = %v", hooks)
	}
	if hooks := HooksFor("remote", map[string]any{"events": true}); len(hooks) != 3 {
		t.Fatalf("remote hooks = %v", hooks)
	}
	if hooks := HooksFor("unknown", nil); len(hooks) != 0 {
		t.Fatalf("unknown hooks = %v", hooks)
	}
}

func TestModelMapRewritesModel(t *testing.T) {
	svc := &Service{log: testLogger()}
	run := &Run{
		entries: []entry{{id: "1", impl: "model_map", options: map[string]any{
			"mapping": map[string]any{"gpt-4o": "fast"},
		}, hooks: []string{"on_request"}}},
		states: map[string]any{},
	}
	res := svc.Request(run, map[string]any{"model": "gpt-4o"})
	if !res.Changed || res.Body["model"] != "fast" {
		t.Fatalf("result = %+v", res)
	}
}

func TestWordGuardRejectsAndMasks(t *testing.T) {
	svc := &Service{log: testLogger()}
	body := map[string]any{"messages": []any{map[string]any{"role": "user", "content": "a secret word"}}}
	run := &Run{
		entries: []entry{{id: "1", impl: "word_guard",
			options: map[string]any{"words": []any{"secret"}, "mode": "reject"},
			hooks:   []string{"on_request"}}},
		states: map[string]any{},
	}
	res := svc.Request(run, body)
	if res.RejectStatus != 400 || res.RejectMessage == "" {
		t.Fatalf("reject = %+v", res)
	}

	maskRun := &Run{
		entries: []entry{{id: "2", impl: "word_guard",
			options: map[string]any{"words": []any{"secret"}, "mode": "mask"},
			hooks:   []string{"on_event", "on_response"}}},
		states: map[string]any{},
	}
	event := map[string]any{"event": "chunk", "data": map[string]any{
		"choices": []any{map[string]any{"delta": map[string]any{"content": "a secret"}}},
	}}
	out, keep := svc.Event(maskRun, event)
	if !keep {
		t.Fatal("event dropped")
	}
	delta := out["data"].(map[string]any)["choices"].([]any)[0].(map[string]any)["delta"].(map[string]any)
	if delta["content"] != "a ***" {
		t.Fatalf("masked event = %v", delta)
	}
	reply := svc.Response(maskRun, map[string]any{
		"choices": []any{map[string]any{"message": map[string]any{"content": "a secret"}}},
	})
	message := reply["choices"].([]any)[0].(map[string]any)["message"].(map[string]any)
	if message["content"] != "a ***" {
		t.Fatalf("masked reply = %v", message)
	}
}

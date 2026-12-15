package catalog

import (
	"reflect"
	"testing"
)

func TestDeepMerge(t *testing.T) {
	base := map[string]any{
		"name":  "Base",
		"limit": map[string]any{"context": 1000.0, "output": 100.0},
		"tags":  []any{"a"},
		"drop":  "gone",
	}
	over := map[string]any{
		"limit": map[string]any{"output": 200.0, "context": nil},
		"drop":  nil,
		"tags":  map[string]any{"nested": "replaces-scalar"},
		"added": true,
	}
	got := DeepMerge(base, over)
	want := map[string]any{
		"name":  "Base",
		"limit": map[string]any{"output": 200.0},
		"tags":  map[string]any{"nested": "replaces-scalar"},
		"added": true,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("merged = %#v, want %#v", got, want)
	}
	if _, ok := got["drop"]; ok {
		t.Fatal("drop should be removed")
	}
	// The inputs must not be mutated.
	if _, ok := base["limit"].(map[string]any)["output"]; !ok || base["limit"].(map[string]any)["output"] != 100.0 {
		t.Fatalf("base mutated: %#v", base["limit"])
	}
	if _, ok := base["drop"]; !ok {
		t.Fatal("base mutated: drop removed")
	}
}

func TestDeepMergeNilOver(t *testing.T) {
	base := map[string]any{"a": 1.0}
	if got := DeepMerge(base, nil); !reflect.DeepEqual(got, base) {
		t.Fatalf("merged = %#v", got)
	}
	if got := DeepMerge(nil, map[string]any{"b": 2.0}); !reflect.DeepEqual(got, map[string]any{"b": 2.0}) {
		t.Fatalf("merged = %#v", got)
	}
}

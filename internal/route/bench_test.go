package route

import "testing"

func benchInput() map[string]any {
	return map[string]any{
		"targets": []any{
			map[string]any{"credential": "cred_1", "upstream_model": "gpt-4o", "weight": 2},
			map[string]any{"credential": "cred_1", "upstream_model": "gpt-4o-mini"},
		},
		"fallbacks": []any{},
		"options": map[string]any{
			"cache_ttl_s": 60,
			"strategy":    "usage",
			"rules": []any{
				map[string]any{"use": "gpt-4o", "when": map[string]any{"min_tokens": 100, "hours": "09:00-18:00"}},
				map[string]any{"skip": []any{"cred_1"}, "when": map[string]any{"client": []any{"openai"}}},
			},
		},
	}
}

// BenchmarkBuildRoute measures one route document validation (the console write
// path and every configuration import).
func BenchmarkBuildRoute(b *testing.B) {
	q := query()
	input := benchInput()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if _, _, err := Build(input, "gpt-4o", q, Options{CheckRefs: true}); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkMergeOptions measures the deep option validation alone.
func BenchmarkMergeOptions(b *testing.B) {
	input := benchInput()["options"].(map[string]any)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if _, err := MergeOptions(RouteSpec, input, nil); err != nil {
			b.Fatal(err)
		}
	}
}

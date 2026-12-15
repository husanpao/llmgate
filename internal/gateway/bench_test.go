package gateway

import "testing"

func BenchmarkEncodeJSON(b *testing.B) {
	body := map[string]any{
		"id": "chatcmpl-1", "object": "chat.completion", "created": int64(1700000000),
		"model":       "gpt-4o",
		"choices":     []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": "hello"}, "finish_reason": "stop"}},
		"usage":       map[string]any{"prompt_tokens": 12, "completion_tokens": 3, "total_tokens": 15},
		"temperature": 0.7, "system_fingerprint": "fp_1",
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := encodeJSON(body); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkRenderError(b *testing.B) {
	e := &APIError{Status: 429, Type: "rate_limit_error", Message: "slow down"}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if len(renderError(FormatAnthropic, e)) == 0 {
			b.Fatal("empty body")
		}
	}
}

func BenchmarkClassifyHTTP(b *testing.B) {
	body := []byte(`{"error":{"message":"Rate limit reached for gpt-4o","type":"rate_limit_error","code":"rate_limit_exceeded"}}`)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if classifyHTTP(429, body).Kind != "rate_limit" {
			b.Fatal("classification changed")
		}
	}
}

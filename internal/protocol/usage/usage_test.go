package usage

import (
	"encoding/json"
	"testing"

	"github.com/husanpao/llmgate/internal/protocol/anthropic"
	"github.com/husanpao/llmgate/internal/protocol/openai"
)

func decodeOA(t *testing.T, s string) *openai.Usage {
	t.Helper()
	var u openai.Usage
	if err := json.Unmarshal([]byte(s), &u); err != nil {
		t.Fatalf("decode %s: %v", s, err)
	}
	return &u
}

func decodeAN(t *testing.T, s string) *anthropic.Usage {
	t.Helper()
	var u anthropic.Usage
	if err := json.Unmarshal([]byte(s), &u); err != nil {
		t.Fatalf("decode %s: %v", s, err)
	}
	return &u
}

func TestFromOpenAISubtractsCache(t *testing.T) {
	u := FromOpenAI(decodeOA(t, `{"prompt_tokens":100,"completion_tokens":20,
	  "prompt_tokens_details":{"cached_tokens":30,"cache_write_tokens":10},
	  "completion_tokens_details":{"reasoning_tokens":5}}`))
	want := Usage{Input: 60, Output: 20, CacheRead: 30, CacheWrite: 10, Reasoning: 5}
	if u != want {
		t.Fatalf("usage = %+v, want %+v", u, want)
	}
}

// DeepSeek reports cache hits as prompt_cache_hit_tokens instead of
// prompt_tokens_details.cached_tokens; the larger value wins.
func TestFromOpenAIDeepSeekCacheField(t *testing.T) {
	u := FromOpenAI(decodeOA(t, `{"prompt_tokens":50,"completion_tokens":1,"prompt_cache_hit_tokens":20}`))
	if u.Input != 30 || u.CacheRead != 20 {
		t.Fatalf("usage = %+v", u)
	}
}

func TestFromOpenAINil(t *testing.T) {
	if u := FromOpenAI(nil); u != Zero() {
		t.Fatalf("usage = %+v", u)
	}
}

func TestRoundTripAddition(t *testing.T) {
	an := decodeAN(t, `{"input_tokens":7,"output_tokens":3,"cache_read_input_tokens":2,
	  "cache_creation_input_tokens":1}`)
	u := FromAnthropic(an)
	if u.Input != 7 || u.Output != 3 || u.CacheRead != 2 || u.CacheWrite != 1 {
		t.Fatalf("usage = %+v", u)
	}
	oa := ToOpenAI(u)
	if oa.PromptTokens != 10 || oa.CompletionTokens != 3 || oa.TotalTokens != 13 || oa.CachedTokens != 2 {
		t.Fatalf("openai usage = %+v", oa)
	}
	back := FromOpenAI(oa)
	// OpenAI has no cache_write counter: to_openai folds it into prompt_tokens,
	// so reading the OpenAI shape back classifies it as plain input (this is
	// also what lg_usage does).
	if back.Input != 8 || back.CacheRead != 2 || back.CacheWrite != 0 {
		t.Fatalf("round trip = %+v", back)
	}
	if Total(u) != 13 {
		t.Fatalf("total = %d", Total(u))
	}
}

func TestMergeAnthropic(t *testing.T) {
	acc := decodeAN(t, `{"input_tokens":20,"cache_read_input_tokens":5,"output_tokens":1}`)
	next := decodeAN(t, `{"output_tokens":30}`)
	merged := MergeAnthropic(acc, next)
	if merged.InputTokens != 20 || merged.CacheReadInputTokens != 5 || merged.OutputTokens != 30 {
		t.Fatalf("merged = %+v", merged)
	}
	if !merged.HasInput || !merged.HasOutput {
		t.Fatalf("presence flags lost: %+v", merged)
	}
	if MergeAnthropic(nil, nil) != nil {
		t.Fatal("merging nil must return nil")
	}
}

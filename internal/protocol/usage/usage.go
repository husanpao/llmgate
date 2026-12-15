// Package usage normalizes token accounting between OpenAI and Anthropic
// semantics (Erlang module lg_usage).
//
// Normalized fields do not overlap:
//
//	input        input tokens that missed the cache
//	cache_read   input tokens served from cache
//	cache_write  input tokens written to cache
//	output       output tokens (reasoning included)
//	reasoning    the reasoning subset of output (accounting only)
//
// OpenAI semantics: prompt_tokens already contains the cached part, so it is
// subtracted. Anthropic semantics: input_tokens excludes cached tokens, so the
// parts are added directly.
package usage

import (
	"encoding/json"

	"github.com/husanpao/llmgate/internal/protocol/anthropic"
	"github.com/husanpao/llmgate/internal/protocol/openai"
)

// Usage is the normalized usage record.
type Usage struct {
	Input      int
	Output     int
	CacheRead  int
	CacheWrite int
	Reasoning  int
	Images     int
	Chars      int
}

// Zero returns an empty usage record.
func Zero() Usage { return Usage{} }

// FromOpenAI converts an OpenAI usage object.
func FromOpenAI(u *openai.Usage) Usage {
	if u == nil {
		return Zero()
	}
	cached := u.CachedTokens
	if u.PromptCacheHitTokens > cached {
		cached = u.PromptCacheHitTokens
	}
	written := u.CacheWriteTokens
	input := u.PromptTokens - cached - written
	if input < 0 {
		input = 0
	}
	return Usage{
		Input:      input,
		Output:     u.CompletionTokens,
		CacheRead:  cached,
		CacheWrite: written,
		Reasoning:  u.ReasoningTokens,
	}
}

// FromAnthropic converts an Anthropic usage object.
func FromAnthropic(u *anthropic.Usage) Usage {
	if u == nil {
		return Zero()
	}
	return Usage{
		Input:      u.InputTokens,
		Output:     u.OutputTokens,
		CacheRead:  u.CacheReadInputTokens,
		CacheWrite: u.CacheCreationInputTokens,
	}
}

// ToOpenAI renders the OpenAI shape emitted by litegate: prompt/completion/total
// plus the detail objects.
func ToOpenAI(u Usage) *openai.Usage {
	prompt := u.Input + u.CacheRead + u.CacheWrite
	return &openai.Usage{
		PromptTokens:     prompt,
		CompletionTokens: u.Output,
		TotalTokens:      prompt + u.Output,
		CachedTokens:     u.CacheRead,
		ReasoningTokens:  u.Reasoning,
	}
}

// ToAnthropic renders the Anthropic shape emitted by litegate: all four counters.
func ToAnthropic(u Usage) *anthropic.Usage {
	return &anthropic.Usage{
		InputTokens:              u.Input,
		OutputTokens:             u.Output,
		CacheReadInputTokens:     u.CacheRead,
		CacheCreationInputTokens: u.CacheWrite,
	}
}

// Total is the sum of all billable token counters.
func Total(u Usage) int { return u.Input + u.Output + u.CacheRead + u.CacheWrite }

// MergeAnthropic applies next onto acc the way lg_usage:merge_anthropic/2 does:
// every field present (non-null) in next overrides acc, absent fields keep the
// accumulated value. It is used for message_start + message_delta usage.
func MergeAnthropic(acc, next *anthropic.Usage) *anthropic.Usage {
	if next == nil {
		return acc
	}
	if acc == nil {
		acc = &anthropic.Usage{}
	}
	if next.HasInput {
		acc.InputTokens, acc.HasInput = next.InputTokens, true
	}
	if next.HasOutput {
		acc.OutputTokens, acc.HasOutput = next.OutputTokens, true
	}
	if next.HasCacheRead {
		acc.CacheReadInputTokens, acc.HasCacheRead = next.CacheReadInputTokens, true
	}
	if next.HasCacheCreation {
		acc.CacheCreationInputTokens, acc.HasCacheCreation = next.CacheCreationInputTokens, true
	}
	// Extra keys are not needed for accounting but are kept for completeness.
	if len(next.Extra) > 0 {
		if acc.Extra == nil {
			acc.Extra = make(map[string]json.RawMessage, len(next.Extra))
		}
		for k, v := range next.Extra {
			acc.Extra[k] = v
		}
	}
	return acc
}

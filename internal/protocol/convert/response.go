package convert

import (
	"encoding/json"

	"github.com/husanpao/llmgate/internal/protocol/anthropic"
	"github.com/husanpao/llmgate/internal/protocol/openai"
	"github.com/husanpao/llmgate/internal/protocol/usage"
)

// Anthropic Messages -> OpenAI Chat Completions (non-streaming).
//
// thinking blocks become reasoning_content, text blocks are concatenated
// without a separator, and tool_use blocks become tool_calls with the input
// re-encoded as a compact JSON string (litegate: lg_conv_resp).
func AnthropicResponseToOpenAI(resp *anthropic.MessageResponse, created int64) *openai.Response {
	if resp == nil {
		resp = &anthropic.MessageResponse{}
	}
	var text, thinking []byte
	calls := make([]openai.ToolCall, 0, 1)
	for i := range resp.Content {
		b := &resp.Content[i]
		switch b.Type {
		case anthropic.BlockText:
			text = append(text, b.Text...)
		case anthropic.BlockThinking:
			thinking = append(thinking, b.Thinking...)
		case anthropic.BlockToolUse:
			if b.Input == nil {
				continue // pattern requires "input", like lg_conv_resp
			}
			calls = append(calls, openai.ToolCall{
				ID:   b.ID,
				Type: "function",
				Function: &openai.FunctionCall{
					Name:      b.Name,
					Arguments: string(compactArgs(b.Input)),
				},
			})
		}
	}

	msg := &openai.Message{Role: openai.RoleAssistant}
	if len(text) == 0 && len(calls) > 0 {
		msg.Content = json.RawMessage("null")
	} else {
		msg.Content = jsonString(string(text))
	}
	if len(calls) > 0 {
		msg.ToolCalls = calls
	}
	if len(thinking) > 0 {
		msg.ReasoningContent = string(thinking)
	}

	return &openai.Response{
		ID:      resp.ID,
		Object:  "chat.completion",
		Created: created,
		Model:   resp.Model,
		Choices: []openai.Choice{{
			Index:        0,
			Message:      msg,
			FinishReason: FinishA2O(resp.StopReason),
			Logprobs:     json.RawMessage("null"),
		}},
		Usage: usage.ToOpenAI(usage.FromAnthropic(resp.Usage)),
	}
}

// OpenAIResponseToAnthropic converts a non-streaming Chat Completions response
// (first choice only), mirroring lg_conv_resp:openai_to_anthropic/1.
func OpenAIResponseToAnthropic(resp *openai.Response) *anthropic.MessageResponse {
	if resp == nil {
		resp = &openai.Response{}
	}
	var msg *openai.Message
	var finish *string
	if len(resp.Choices) > 0 {
		msg = resp.Choices[0].Message
		finish = resp.Choices[0].FinishReason
	}
	if msg == nil {
		msg = &openai.Message{}
	}

	blocks := make([]anthropic.ContentBlock, 0, 3)
	if msg.ReasoningContent != "" {
		blocks = append(blocks, anthropic.ContentBlock{
			Type:         anthropic.BlockThinking,
			Thinking:     msg.ReasoningContent,
			Signature:    "",
			HasSignature: true, // litegate always emits "signature" here
		})
	}
	if text, ok := msg.StringContent(); ok && text != "" {
		blocks = append(blocks, anthropic.ContentBlock{Type: anthropic.BlockText, Text: text})
	}
	for i := range msg.ToolCalls {
		call := &msg.ToolCalls[i]
		if call.Function == nil {
			continue
		}
		blocks = append(blocks, anthropic.ContentBlock{
			Type:  anthropic.BlockToolUse,
			ID:    call.ID,
			Name:  call.Function.Name,
			Input: decodeArgs(call.Function.Arguments),
		})
	}

	return &anthropic.MessageResponse{
		ID:           resp.ID,
		Type:         "message",
		Role:         "assistant",
		Model:        resp.Model,
		Content:      blocks,
		StopReason:   FinishO2A(finish),
		StopSequence: nil,
		Usage:        usage.ToAnthropic(usage.FromOpenAI(resp.Usage)),
	}
}

package gateway

import (
	"crypto/rand"
	"encoding/hex"
	"strings"
	"time"

	"github.com/husanpao/llmgate/internal/protocol/anthropic"
	"github.com/husanpao/llmgate/internal/protocol/convert"
	"github.com/husanpao/llmgate/internal/protocol/openai"
	"github.com/husanpao/llmgate/internal/protocol/usage"
	"github.com/husanpao/llmgate/internal/routing"
)

// Response shapes the log store and the usage extractor understand.
const (
	shapeOpenAI    = "openai"
	shapeAnthropic = "anthropic"
	shapeResponses = "responses"
)

// convertResponse renders the upstream reply in the client protocol. Same
// protocol bodies are forwarded byte for byte.
func convertResponse(f Format, cand routing.Candidate, clientBody map[string]any, body []byte, created int64) ([]byte, string, *APIError) {
	proto := cand.Credential.Protocol
	switch {
	case f == FormatOpenAI && proto == "openai":
		return body, shapeOpenAI, nil
	case f == FormatAnthropic && proto == "anthropic":
		return body, shapeAnthropic, nil
	case f == FormatOpenAI && proto == "anthropic":
		resp, err := convert.DecodeAnthropicResponse(body)
		if err != nil {
			return nil, "", badUpstream()
		}
		return convert.EncodeOpenAIResponse(convert.AnthropicResponseToOpenAI(resp, created)), shapeOpenAI, nil
	case f == FormatAnthropic && proto == "openai":
		resp, err := convert.DecodeOpenAIResponse(body)
		if err != nil {
			return nil, "", badUpstream()
		}
		out := convert.EncodeAnthropicResponse(convert.OpenAIResponseToAnthropic(resp))
		return stripAnthropicCacheCreation(out), shapeAnthropic, nil
	case f == FormatResponses:
		if isNativeResponses(cand.Credential) {
			return body, shapeResponses, nil
		}
		chatBody := body
		if proto == "anthropic" {
			resp, err := convert.DecodeAnthropicResponse(body)
			if err != nil {
				return nil, "", badUpstream()
			}
			chatBody = convert.EncodeOpenAIResponse(convert.AnthropicResponseToOpenAI(resp, created))
		}
		chat, ok := decodeObject(chatBody)
		if !ok {
			return nil, "", badUpstream()
		}
		resp := chatToResponse(chat, clientBody)
		out, err := encodeJSON(resp)
		if err != nil {
			return nil, "", badUpstream()
		}
		return out, shapeResponses, nil
	}
	return body, shapeOpenAI, nil
}

func badUpstream() *APIError {
	return &APIError{Status: 502, Type: "api_error", Message: "Invalid upstream response: not an object"}
}

// stripAnthropicCacheCreation drops the zero cache_creation_input_tokens field
// that the reference response for cross-protocol Messages calls does not carry.
func stripAnthropicCacheCreation(body []byte) []byte {
	obj, ok := decodeObject(body)
	if !ok {
		return body
	}
	usage, ok := obj["usage"].(map[string]any)
	if !ok {
		return body
	}
	delete(usage, "cache_creation_input_tokens")
	out, err := encodeJSON(obj)
	if err != nil {
		return body
	}
	return out
}

// usageOf normalizes the usage object of one response shape.
func usageOf(shape string, body []byte) Usage {
	obj, ok := decodeObject(body)
	if !ok {
		return Usage{}
	}
	switch shape {
	case shapeAnthropic:
		return fromProtocolUsage(usage.FromAnthropic(decodeAnthropicUsage(obj)))
	case shapeResponses:
		return responsesUsage(obj)
	default:
		return fromProtocolUsage(usage.FromOpenAI(decodeOpenAIUsage(obj)))
	}
}

func fromProtocolUsage(u usage.Usage) Usage {
	return Usage{Input: u.Input, Output: u.Output, CacheRead: u.CacheRead,
		CacheWrite: u.CacheWrite, Reasoning: u.Reasoning}
}

func decodeOpenAIUsage(obj map[string]any) *openai.Usage {
	u, ok := obj["usage"].(map[string]any)
	if !ok {
		return nil
	}
	out := &openai.Usage{}
	out.PromptTokens, _ = asInt(u["prompt_tokens"])
	out.CompletionTokens, _ = asInt(u["completion_tokens"])
	out.TotalTokens, _ = asInt(u["total_tokens"])
	out.PromptCacheHitTokens, _ = asInt(u["prompt_cache_hit_tokens"])
	if d, ok := u["prompt_tokens_details"].(map[string]any); ok {
		out.CachedTokens, _ = asInt(d["cached_tokens"])
		out.CacheWriteTokens, _ = asInt(d["cache_write_tokens"])
		out.HasCachedTokens = out.CachedTokens > 0
	}
	if d, ok := u["completion_tokens_details"].(map[string]any); ok {
		out.ReasoningTokens, _ = asInt(d["reasoning_tokens"])
	}
	return out
}

func decodeAnthropicUsage(obj map[string]any) *anthropic.Usage {
	u, ok := obj["usage"].(map[string]any)
	if !ok {
		return nil
	}
	out := &anthropic.Usage{}
	out.InputTokens, _ = asInt(u["input_tokens"])
	out.OutputTokens, _ = asInt(u["output_tokens"])
	out.CacheReadInputTokens, _ = asInt(u["cache_read_input_tokens"])
	out.CacheCreationInputTokens, _ = asInt(u["cache_creation_input_tokens"])
	out.HasInput = true
	out.HasOutput = true
	return out
}

// responsesUsage normalizes a Responses usage object: input_tokens includes the
// cached part (OpenAI semantics).
func responsesUsage(obj map[string]any) Usage {
	u, ok := obj["usage"].(map[string]any)
	if !ok {
		return Usage{}
	}
	in, _ := asInt(u["input_tokens"])
	cached := 0
	if d, ok := u["input_tokens_details"].(map[string]any); ok {
		cached, _ = asInt(d["cached_tokens"])
	}
	out, _ := asInt(u["output_tokens"])
	reasoning := 0
	if d, ok := u["output_tokens_details"].(map[string]any); ok {
		reasoning, _ = asInt(d["reasoning_tokens"])
	}
	input := in - cached
	if input < 0 {
		input = 0
	}
	return Usage{Input: input, Output: out, CacheRead: cached, Reasoning: reasoning}
}

// finishReasonOf reads the finish reason of a finished response.
func finishReasonOf(shape string, body []byte) string {
	obj, ok := decodeObject(body)
	if !ok {
		return ""
	}
	switch shape {
	case shapeAnthropic:
		v, _ := obj["stop_reason"].(string)
		return v
	case shapeResponses:
		if obj["status"] == "incomplete" {
			return "length"
		}
		if obj["status"] == "completed" {
			return "stop"
		}
		return ""
	default:
		choices, _ := obj["choices"].([]any)
		if len(choices) == 0 {
			return ""
		}
		choice, _ := choices[0].(map[string]any)
		v, _ := choice["finish_reason"].(string)
		return v
	}
}

// responseText extracts the assistant text for the request log.
func responseText(shape string, body []byte) string {
	obj, ok := decodeObject(body)
	if !ok {
		return ""
	}
	var b strings.Builder
	switch shape {
	case shapeAnthropic:
		blocks, _ := obj["content"].([]any)
		for _, item := range blocks {
			block, ok := item.(map[string]any)
			if !ok || block["type"] != "text" {
				continue
			}
			if text, ok := block["text"].(string); ok {
				b.WriteString(text)
			}
		}
	case shapeResponses:
		items, _ := obj["output"].([]any)
		for _, item := range items {
			entry, ok := item.(map[string]any)
			if !ok || entry["type"] != "message" {
				continue
			}
			parts, _ := entry["content"].([]any)
			for _, part := range parts {
				p, ok := part.(map[string]any)
				if !ok || p["type"] != "output_text" {
					continue
				}
				if text, ok := p["text"].(string); ok {
					b.WriteString(text)
				}
			}
		}
	default:
		choices, _ := obj["choices"].([]any)
		if len(choices) == 0 {
			return ""
		}
		choice, _ := choices[0].(map[string]any)
		msg, _ := choice["message"].(map[string]any)
		if text, ok := msg["content"].(string); ok {
			return text
		}
		if parts, ok := msg["content"].([]any); ok {
			for _, item := range parts {
				if p, ok := item.(map[string]any); ok {
					if text, ok := p["text"].(string); ok {
						b.WriteString(text)
					}
				}
			}
		}
	}
	return b.String()
}

// ---------------------------------------------------- Responses projection ----

const nsSep = "__"

// responsesToChat projects a Responses request onto Chat Completions
// (lg_conv_responses:request_to_chat/1).
func responsesToChat(req map[string]any, stream bool) (map[string]any, *APIError) {
	messages := make([]any, 0, 4)
	if instructions, ok := req["instructions"].(string); ok && instructions != "" {
		messages = append(messages, map[string]any{"role": "system", "content": instructions})
	}
	items, apiErr := inputItems(req)
	if apiErr != nil {
		return nil, apiErr
	}
	converted, apiErr := itemsToMessages(items)
	if apiErr != nil {
		return nil, apiErr
	}
	messages = append(messages, converted...)

	out := map[string]any{
		"model":    req["model"],
		"messages": messages,
	}
	if tools, ok := chatTools(req["tools"]); ok && len(tools) > 0 {
		out["tools"] = tools
		if choice := chatToolChoice(req["tool_choice"]); choice != nil {
			out["tool_choice"] = choice
		}
		if v, ok := req["parallel_tool_calls"].(bool); ok {
			out["parallel_tool_calls"] = v
		}
	}
	for _, key := range []string{"temperature", "top_p", "user"} {
		if v, ok := req[key]; ok && v != nil {
			out[key] = v
		}
	}
	if v, ok := req["max_output_tokens"]; ok && v != nil {
		out["max_tokens"] = v
	}
	if reasoning, ok := req["reasoning"].(map[string]any); ok {
		if effort, ok := reasoning["effort"].(string); ok && effort != "" {
			out["reasoning_effort"] = effort
		}
	}
	if text, ok := req["text"].(map[string]any); ok {
		if format, ok := text["format"].(map[string]any); ok {
			switch format["type"] {
			case "json_schema":
				schema := map[string]any{}
				for _, k := range []string{"name", "schema", "strict"} {
					if v, ok := format[k]; ok && v != nil {
						schema[k] = v
					}
				}
				if _, ok := schema["name"]; !ok {
					schema["name"] = "response"
				}
				out["response_format"] = map[string]any{"type": "json_schema", "json_schema": schema}
			case "json_object":
				out["response_format"] = map[string]any{"type": "json_object"}
			}
		}
	}
	if stream {
		out["stream"] = true
		out["stream_options"] = map[string]any{"include_usage": true}
	}
	return out, nil
}

// inputItems normalizes the Responses input (a string or an item list).
func inputItems(req map[string]any) ([]map[string]any, *APIError) {
	switch input := req["input"].(type) {
	case string:
		return []map[string]any{{"type": "message", "role": "user", "content": input}}, nil
	case []any:
		out := make([]map[string]any, 0, len(input))
		for _, raw := range input {
			item, ok := raw.(map[string]any)
			if !ok {
				return nil, unsupportedError("input item")
			}
			if _, ok := item["type"]; !ok {
				if _, ok := item["role"]; !ok {
					return nil, unsupportedError("input item")
				}
				item["type"] = "message"
			}
			out = append(out, item)
		}
		return out, nil
	}
	return nil, nil
}

func itemsToMessages(items []map[string]any) ([]any, *APIError) {
	out := make([]any, 0, len(items))
	pendingReasoning := ""
	for _, item := range items {
		switch item["type"] {
		case "message":
			role, _ := item["role"].(string)
			if role == "developer" {
				role = "system"
			}
			content, apiErr := messageContent(role, item["content"])
			if apiErr != nil {
				return nil, apiErr
			}
			msg := map[string]any{"role": role, "content": content}
			if role == "assistant" && pendingReasoning != "" {
				msg["reasoning_content"] = pendingReasoning
				pendingReasoning = ""
			}
			out = append(out, msg)
		case "function_call":
			name, _ := item["name"].(string)
			if ns, ok := item["namespace"].(string); ok && ns != "" {
				name = ns + nsSep + name
			}
			call := map[string]any{
				"id":       item["call_id"],
				"type":     "function",
				"function": map[string]any{"name": name, "arguments": stringOr(item["arguments"], "{}")},
			}
			appendCall(&out, call, pendingReasoning)
			pendingReasoning = ""
		case "custom_tool_call":
			call := map[string]any{
				"id":   item["call_id"],
				"type": "function",
				"function": map[string]any{
					"name":      item["name"],
					"arguments": mustEncode(map[string]any{"input": stringOr(item["input"], "")}),
				},
			}
			appendCall(&out, call, pendingReasoning)
			pendingReasoning = ""
		case "function_call_output", "custom_tool_call_output":
			out = append(out, map[string]any{
				"role":         "tool",
				"tool_call_id": item["call_id"],
				"content":      outputText(item["output"]),
			})
		case "reasoning":
			pendingReasoning += reasoningText(item)
		default:
			if t, ok := item["type"].(string); ok {
				return nil, unsupportedError("input item " + t)
			}
			return nil, unsupportedError("input item")
		}
	}
	return out, nil
}

// appendCall merges consecutive tool calls into one assistant message.
func appendCall(out *[]any, call map[string]any, reasoning string) {
	if n := len(*out); n > 0 {
		if prev, ok := (*out)[n-1].(map[string]any); ok && prev["role"] == "assistant" {
			calls, _ := prev["tool_calls"].([]any)
			prev["tool_calls"] = append(calls, call)
			return
		}
	}
	msg := map[string]any{"role": "assistant", "content": nil, "tool_calls": []any{call}}
	if reasoning != "" {
		msg["reasoning_content"] = reasoning
	}
	*out = append(*out, msg)
}

func messageContent(role string, content any) (any, *APIError) {
	switch c := content.(type) {
	case string:
		return c, nil
	case []any:
		parts := make([]any, 0, len(c))
		allText := true
		var text strings.Builder
		for _, raw := range c {
			part, ok := raw.(map[string]any)
			if !ok {
				return nil, unsupportedError("content part")
			}
			switch part["type"] {
			case "input_text", "output_text", "text":
				t := stringOr(part["text"], "")
				parts = append(parts, map[string]any{"type": "text", "text": t})
				text.WriteString(t)
			case "refusal":
				t := stringOr(part["refusal"], "")
				parts = append(parts, map[string]any{"type": "text", "text": t})
				text.WriteString(t)
			case "input_image":
				url, ok := part["image_url"].(string)
				if !ok {
					return nil, unsupportedError("input_image without image_url")
				}
				allText = false
				image := map[string]any{"url": url}
				if detail, ok := part["detail"].(string); ok {
					if detail == "auto" || detail == "high" || detail == "low" {
						image["detail"] = detail
					}
				}
				parts = append(parts, map[string]any{"type": "image_url", "image_url": image})
			case "input_file":
				file := map[string]any{}
				if v, ok := part["file_data"]; ok {
					file["file_data"] = v
				}
				if v, ok := part["filename"]; ok {
					file["filename"] = v
				}
				allText = false
				parts = append(parts, map[string]any{"type": "file", "file": file})
			default:
				if t, ok := part["type"].(string); ok {
					return nil, unsupportedError("content part " + t)
				}
				return nil, unsupportedError("content part")
			}
		}
		if role == "assistant" || allText {
			return text.String(), nil
		}
		return parts, nil
	default:
		return "", nil
	}
}

func chatTools(raw any) ([]any, bool) {
	list, ok := raw.([]any)
	if !ok {
		return nil, false
	}
	out := make([]any, 0, len(list))
	for _, item := range list {
		tool, ok := item.(map[string]any)
		if !ok {
			continue
		}
		switch tool["type"] {
		case "function":
			out = append(out, map[string]any{
				"type": "function",
				"function": map[string]any{
					"name":        tool["name"],
					"description": tool["description"],
					"parameters":  tool["parameters"],
					"strict":      tool["strict"],
				},
			})
		case "custom":
			desc := stringOr(tool["description"], "")
			if format, ok := tool["format"].(map[string]any); ok && format["type"] == "grammar" {
				if def, ok := format["definition"].(string); ok {
					desc += "\n\nThe input must follow this grammar:\n" + def
				}
			}
			out = append(out, map[string]any{
				"type": "function",
				"function": map[string]any{
					"name":        tool["name"],
					"description": desc,
					"parameters": map[string]any{
						"type":       "object",
						"properties": map[string]any{"input": map[string]any{"type": "string", "description": "The raw tool input"}},
						"required":   []any{"input"},
					},
				},
			})
		}
	}
	return out, true
}

func chatToolChoice(raw any) any {
	switch v := raw.(type) {
	case string:
		if v == "auto" || v == "none" || v == "required" {
			return v
		}
	case map[string]any:
		if v["type"] == "function" {
			return map[string]any{"type": "function", "function": map[string]any{"name": v["name"]}}
		}
	}
	return nil
}

// chatToResponse renders a Chat Completions reply as a Responses object
// (lg_conv_responses:chat_to_response/2).
func chatToResponse(chat, req map[string]any) map[string]any {
	msg := map[string]any{}
	finish := ""
	if choices, ok := chat["choices"].([]any); ok && len(choices) > 0 {
		if choice, ok := choices[0].(map[string]any); ok {
			msg, _ = choice["message"].(map[string]any)
			finish, _ = choice["finish_reason"].(string)
		}
	}
	text := stringOr(msg["content"], "")
	output := make([]any, 0, 3)
	if reasoning := stringOr(msg["reasoning_content"], ""); reasoning != "" {
		output = append(output, reasoningItem(newID("rs"), reasoning, "completed"))
	}
	if text != "" {
		output = append(output, messageItem(newID("msg"), text, "completed"))
	}
	if calls, ok := msg["tool_calls"].([]any); ok {
		for _, raw := range calls {
			call, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			fn, _ := call["function"].(map[string]any)
			output = append(output, functionCallItem(newID("fc"), stringOr(call["id"], newID("call")),
				stringOr(fn["name"], ""), stringOr(fn["arguments"], ""), "completed"))
		}
	}
	model := stringOr(chat["model"], stringOr(req["model"], ""))
	u := usageOf(shapeOpenAI, mustEncode(chat))
	return responsesObject(newID("resp"), req, model, output, finish, u)
}

func responsesObject(id string, req map[string]any, model string, output []any, finish string, u Usage) map[string]any {
	status := "completed"
	var incomplete any
	if finish == "length" {
		status = "incomplete"
		incomplete = map[string]any{"reason": "max_output_tokens"}
	}
	return map[string]any{
		"id":                   id,
		"object":               "response",
		"created_at":           nowSeconds(),
		"status":               status,
		"incomplete_details":   incomplete,
		"error":                nil,
		"model":                model,
		"output":               output,
		"usage":                usageOut(u),
		"instructions":         nullable(req["instructions"]),
		"previous_response_id": nullable(req["previous_response_id"]),
		"store":                valueOr(req["store"], true),
		"temperature":          nullable(req["temperature"]),
		"top_p":                nullable(req["top_p"]),
		"max_output_tokens":    nullable(req["max_output_tokens"]),
		"tools":                valueOr(req["tools"], []any{}),
		"tool_choice":          valueOr(req["tool_choice"], "auto"),
		"parallel_tool_calls":  valueOr(req["parallel_tool_calls"], true),
		"text":                 valueOr(req["text"], map[string]any{"format": map[string]any{"type": "text"}}),
		"reasoning":            nullable(req["reasoning"]),
		"metadata":             valueOr(req["metadata"], map[string]any{}),
	}
}

func usageOut(u Usage) map[string]any {
	in := u.Input + u.CacheRead + u.CacheWrite
	return map[string]any{
		"input_tokens":          in,
		"input_tokens_details":  map[string]any{"cached_tokens": u.CacheRead},
		"output_tokens":         u.Output,
		"output_tokens_details": map[string]any{"reasoning_tokens": u.Reasoning},
		"total_tokens":          in + u.Output,
	}
}

func messageItem(id, text, status string) map[string]any {
	return map[string]any{
		"type": "message", "id": id, "status": status, "role": "assistant",
		"content": []any{map[string]any{"type": "output_text", "text": text, "annotations": []any{}}},
	}
}

func reasoningItem(id, text, status string) map[string]any {
	return map[string]any{
		"type": "reasoning", "id": id, "status": status, "summary": []any{},
		"content":           []any{map[string]any{"type": "reasoning_text", "text": text}},
		"encrypted_content": nil,
	}
}

func functionCallItem(id, callID, name, args, status string) map[string]any {
	return map[string]any{
		"type": "function_call", "id": id, "call_id": callID, "name": name,
		"arguments": args, "status": status,
	}
}

func newID(prefix string) string {
	var raw [12]byte
	_, _ = rand.Read(raw[:])
	return prefix + "_" + hex.EncodeToString(raw[:])
}

func reasoningText(item map[string]any) string {
	var b strings.Builder
	for _, key := range []string{"content", "summary"} {
		parts, _ := item[key].([]any)
		for _, raw := range parts {
			part, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			if text, ok := part["text"].(string); ok {
				b.WriteString(text)
			}
		}
	}
	return b.String()
}

func outputText(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case []any:
		var b strings.Builder
		for _, item := range x {
			part, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if text, ok := part["text"].(string); ok {
				b.WriteString(text)
			}
		}
		return b.String()
	default:
		if v == nil {
			return ""
		}
		return string(mustEncode(v))
	}
}

func stringOr(v any, def string) string {
	if s, ok := v.(string); ok {
		return s
	}
	return def
}

func nullable(v any) any {
	if v == nil {
		return nil
	}
	return v
}

func valueOr(v any, def any) any {
	if v == nil {
		return def
	}
	return v
}

func nowSeconds() int64 { return time.Now().Unix() }

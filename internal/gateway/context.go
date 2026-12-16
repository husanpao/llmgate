package gateway

import (
	"bytes"
	"encoding/json"
	"sort"
	"strings"
	"unicode/utf8"
)

// Prompt composition of one chat request, mirroring lg_context:breakdown/2:
// system prompt, tool definitions, conversation history before the last
// assistant message, the current input, and images/documents at a fixed cost.
const (
	contextImageTokens  = 1500
	contextMsgOverhead  = 4
	contextToolOverhead = 8
	contextMaxTools     = 100
)

func contextBreakdown(f Format, body map[string]any) map[string]any {
	system, msgs := contextSplitSystem(f, body)
	history, input := contextSplitTurn(f, msgs)
	sysTokens, sysImages := contextTokens(system)
	hisTokens, hisImages := contextMsgTokens(history)
	inTokens, inImages := contextMsgTokens(input)

	type toolTokens struct {
		name   string
		tokens int
	}
	tools := make([]toolTokens, 0, len(contextList(body["tools"])))
	for _, tool := range contextList(body["tools"]) {
		tools = append(tools, toolTokens{
			name:   contextToolName(tool),
			tokens: contextToolOverhead + contextTextTokens(contextJSON(tool)),
		})
	}
	toolsTotal := 0
	for _, tool := range tools {
		toolsTotal += tool.tokens
	}
	sort.SliceStable(tools, func(i, j int) bool { return tools[i].tokens >= tools[j].tokens })
	if len(tools) > contextMaxTools {
		tools = tools[:contextMaxTools]
	}
	toolList := make([]map[string]any, 0, len(tools))
	for _, tool := range tools {
		toolList = append(toolList, map[string]any{"name": tool.name, "tokens": tool.tokens})
	}
	images := sysImages + hisImages + inImages
	return map[string]any{
		"system":    sysTokens,
		"tools":     toolsTotal,
		"history":   hisTokens,
		"input":     inTokens,
		"images":    images * contextImageTokens,
		"total":     sysTokens + toolsTotal + hisTokens + inTokens + images*contextImageTokens,
		"messages":  len(msgs),
		"tool_list": toolList,
	}
}

// contextSplitSystem splits the system prompt from the conversation messages
// (lg_context:split_system/2).
func contextSplitSystem(f Format, body map[string]any) ([]any, []any) {
	switch f {
	case FormatAnthropic:
		msgs := contextList(body["messages"])
		system := []any{}
		if v, ok := body["system"]; ok {
			system = append(system, v)
		}
		rest := make([]any, 0, len(msgs))
		for _, msg := range msgs {
			if contextIsSystem(msg) {
				system = append(system, contextField(msg, "content"))
				continue
			}
			rest = append(rest, msg)
		}
		return system, rest
	case FormatResponses:
		items := contextList(body["input"])
		if s, ok := body["input"].(string); ok {
			items = []any{map[string]any{"role": "user", "content": s}}
		}
		system := []any{}
		if v, ok := body["instructions"]; ok {
			system = append(system, v)
		}
		rest := make([]any, 0, len(items))
		for _, item := range items {
			if contextIsSystem(item) {
				system = append(system, contextField(item, "content"))
				continue
			}
			rest = append(rest, item)
		}
		return system, rest
	default:
		msgs := contextList(body["messages"])
		system := []any{}
		rest := make([]any, 0, len(msgs))
		for _, msg := range msgs {
			if contextIsSystem(msg) {
				system = append(system, contextField(msg, "content"))
				continue
			}
			rest = append(rest, msg)
		}
		return system, rest
	}
}

func contextIsSystem(v any) bool {
	msg, ok := v.(map[string]any)
	if !ok {
		return false
	}
	role, _ := msg["role"].(string)
	return role == "system" || role == "developer"
}

func contextField(v any, key string) any {
	msg, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	return msg[key]
}

// contextSplitTurn splits before the last assistant message: everything up to
// it is history, everything from it on is the current input
// (lg_context:split_turn/2).
func contextSplitTurn(f Format, msgs []any) ([]any, []any) {
	idx := -1
	for i, msg := range msgs {
		if contextAssistant(f, msg) {
			idx = i
		}
	}
	if idx < 0 {
		return nil, msgs
	}
	return msgs[:idx], msgs[idx:]
}

func contextAssistant(f Format, v any) bool {
	msg, ok := v.(map[string]any)
	if !ok {
		return false
	}
	if role, _ := msg["role"].(string); role == "assistant" {
		return true
	}
	if f != FormatResponses {
		return false
	}
	typ, _ := msg["type"].(string)
	switch typ {
	case "function_call", "custom_tool_call", "reasoning", "local_shell_call",
		"web_search_call", "computer_call":
		return true
	}
	return false
}

func contextMsgTokens(msgs []any) (int, int) {
	total, images := 0, 0
	for _, msg := range msgs {
		t, i := contextTokens(msg)
		total += t + contextMsgOverhead
		images += i
	}
	return total, images
}

// contextTokens walks one JSON value and counts text tokens plus images
// (lg_context:tokens/1). Structural keys and signatures are skipped.
func contextTokens(v any) (int, int) {
	texts := make([]string, 0, 8)
	images := 0
	contextWalk(v, &texts, &images)
	return contextTextTokens(strings.Join(texts, "\n")), images
}

var contextSkipKeys = map[string]bool{
	"type": true, "role": true, "id": true, "call_id": true, "tool_use_id": true,
	"tool_call_id": true, "signature": true, "encrypted_content": true,
	"cache_control": true, "status": true,
}

var contextImageTypes = map[string]bool{
	"image": true, "image_url": true, "input_image": true,
	"document": true, "input_file": true, "file": true,
}

func contextWalk(v any, texts *[]string, images *int) {
	switch value := v.(type) {
	case map[string]any:
		typ, _ := value["type"].(string)
		if contextImageTypes[typ] {
			*images++
			return
		}
		if typ == "redacted_thinking" {
			return
		}
		for key, item := range value {
			if contextSkipKeys[key] {
				continue
			}
			contextWalk(item, texts, images)
		}
	case []any:
		for _, item := range value {
			contextWalk(item, texts, images)
		}
	case string:
		if strings.HasPrefix(value, "data:") {
			*images++
			return
		}
		*texts = append(*texts, value)
	}
}

func contextToolName(v any) string {
	msg, ok := v.(map[string]any)
	if !ok {
		return "?"
	}
	if name, ok := msg["name"].(string); ok {
		return name
	}
	if fn, ok := msg["function"].(map[string]any); ok {
		if name, ok := fn["name"].(string); ok {
			return name
		}
	}
	if typ, ok := msg["type"].(string); ok {
		return typ
	}
	return "?"
}

func contextList(v any) []any {
	list, _ := v.([]any)
	return list
}

// contextJSON renders one value the way json:encode does: compact, UTF-8, no
// HTML escaping.
func contextJSON(v any) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return ""
	}
	return strings.TrimSuffix(buf.String(), "\n")
}

// contextTextTokens is lg_tokens:text/1: CJK code points cost one token each,
// every other UTF-8 byte costs a quarter token.
func contextTextTokens(s string) int {
	cjk, other := 0, 0
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			other++
			i++
			continue
		}
		if contextCJK(r) {
			cjk++
		} else {
			other += size
		}
		i += size
	}
	return cjk + (other+3)/4
}

func contextCJK(r rune) bool {
	return (r >= 0x2E80 && r <= 0x9FFF) ||
		(r >= 0xAC00 && r <= 0xD7AF) ||
		(r >= 0xF900 && r <= 0xFAFF) ||
		(r >= 0xFF00 && r <= 0xFFEF) ||
		(r >= 0x20000 && r <= 0x2FA1F)
}

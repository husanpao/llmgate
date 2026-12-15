// Package convert translates between the OpenAI Chat Completions and Anthropic
// Messages protocols (Erlang modules lg_conv_req / lg_conv_resp / lg_usage).
//
// Compatibility rules that are easy to get wrong and are therefore spelled out:
//
//   - Cross-protocol conversion drops parameters the target protocol cannot
//     express. Same-protocol traffic is never routed through this package: the
//     router forwards the original body, so vendor extensions survive.
//   - The "model" field is never written here. litegate sets it per selected
//     upstream target (a route may map one client model onto many upstream
//     models), so the caller is responsible for it.
//   - Content that cannot be expressed in the target protocol returns
//     *UnsupportedError, which the HTTP layer renders as a 400
//     "Unsupported by target protocol: <What>".
package convert

import (
	"encoding/json"
	"strings"

	"github.com/husanpao/llmgate/internal/protocol/anthropic"
	"github.com/husanpao/llmgate/internal/protocol/internal/jsonx"
	"github.com/husanpao/llmgate/internal/protocol/openai"
)

// DefaultMaxTokens is used when the client sends no positive max_tokens
// (lg_conv_req ?DEFAULT_MAX_TOKENS).
const DefaultMaxTokens = 4096

// Options tunes request conversion.
type Options struct {
	// DefaultMaxTokens overrides DefaultMaxTokens when > 0.
	DefaultMaxTokens int
}

func (o Options) defaultMaxTokens() int {
	if o.DefaultMaxTokens > 0 {
		return o.DefaultMaxTokens
	}
	return DefaultMaxTokens
}

// UnsupportedError reports content or a parameter that the target protocol
// cannot express. litegate classifies it as a 400 client error.
type UnsupportedError struct {
	What string
}

func (e *UnsupportedError) Error() string {
	return "unsupported by target protocol: " + e.What
}

func unsupported(what string) error { return &UnsupportedError{What: what} }

// ---------------------------------------------------------------------------
// OpenAI Chat Completions -> Anthropic Messages
// ---------------------------------------------------------------------------

// OpenAIToAnthropic converts a Chat Completions request body.
func OpenAIToAnthropic(req *openai.ChatRequest, opts Options) (*anthropic.MessagesRequest, error) {
	if req == nil {
		return nil, unsupported("empty request")
	}
	system := make([]anthropic.ContentBlock, 0, 2)
	rest := make([]anthropic.Message, 0, len(req.Messages))
	for i := range req.Messages {
		m := &req.Messages[i]
		if m.Role == openai.RoleSystem || m.Role == openai.RoleDeveloper {
			for _, t := range m.TextParts() {
				if t != "" {
					system = append(system, anthropic.ContentBlock{Type: anthropic.BlockText, Text: t})
				}
			}
			continue
		}
		msg, err := o2aMessage(m)
		if err != nil {
			return nil, err
		}
		rest = append(rest, msg)
	}

	body := &anthropic.MessagesRequest{
		Messages:  mergeRoles(rest),
		MaxTokens: intPtr(maxTokens(req, opts)),
	}
	if len(system) > 0 {
		body.System = encodeBlocks(system)
	}
	applyO2ASampling(req, body)
	applyO2AStop(req, body)
	if req.Stream {
		body.Stream = true
	}
	tools, err := o2aTools(req.Tools)
	if err != nil {
		return nil, err
	}
	if len(tools) > 0 {
		body.Tools = tools
	}
	if tc := o2aToolChoice(req, len(body.Tools) > 0); tc != nil {
		body.ToolChoice = tc
	}
	if req.User != "" {
		body.Metadata = &anthropic.Metadata{UserID: req.User}
	}
	applyO2AReasoning(req, body)
	return body, nil
}

func maxTokens(req *openai.ChatRequest, opts Options) int {
	if req.MaxCompletionTokens != nil && *req.MaxCompletionTokens > 0 {
		return *req.MaxCompletionTokens
	}
	if req.MaxTokens != nil && *req.MaxTokens > 0 {
		return *req.MaxTokens
	}
	return opts.defaultMaxTokens()
}

func o2aMessage(m *openai.Message) (anthropic.Message, error) {
	switch m.Role {
	case openai.RoleUser:
		blocks, err := o2aContent(m)
		if err != nil {
			return anthropic.Message{}, err
		}
		return anthropic.Message{Role: "user", Content: encodeBlocks(blocks)}, nil
	case openai.RoleAssistant:
		blocks := make([]anthropic.ContentBlock, 0, len(m.ToolCalls)+1)
		for _, t := range m.TextParts() {
			if t != "" {
				blocks = append(blocks, anthropic.ContentBlock{Type: anthropic.BlockText, Text: t})
			}
		}
		for i := range m.ToolCalls {
			call := &m.ToolCalls[i]
			// Tool calls without a function object are dropped, matching the
			// list-comprehension filter in lg_conv_req.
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
		return anthropic.Message{Role: "assistant", Content: encodeBlocks(blocks)}, nil
	case openai.RoleTool:
		res, err := o2aToolResult(m)
		if err != nil {
			return anthropic.Message{}, err
		}
		blocks := []anthropic.ContentBlock{{
			Type:      anthropic.BlockToolResult,
			ToolUseID: m.ToolCallID,
			Content:   res,
		}}
		return anthropic.Message{Role: "user", Content: encodeBlocks(blocks)}, nil
	default:
		return anthropic.Message{}, unsupported("message role " + m.Role)
	}
}

func o2aContent(m *openai.Message) ([]anthropic.ContentBlock, error) {
	if s, ok := m.StringContent(); ok {
		return []anthropic.ContentBlock{{Type: anthropic.BlockText, Text: s}}, nil
	}
	parts := m.ContentParts()
	blocks := make([]anthropic.ContentBlock, 0, len(parts))
	for i := range parts {
		b, err := o2aPart(&parts[i])
		if err != nil {
			return nil, err
		}
		blocks = append(blocks, b)
	}
	return blocks, nil
}

func o2aPart(p *openai.ContentPart) (anthropic.ContentBlock, error) {
	switch p.Type {
	case "text":
		return anthropic.ContentBlock{Type: anthropic.BlockText, Text: p.Text}, nil
	case "image_url":
		if p.ImageURL == nil {
			return anthropic.ContentBlock{}, unsupported("content part image_url")
		}
		src, err := mediaSource(p.ImageURL.URL)
		if err != nil {
			return anthropic.ContentBlock{}, err
		}
		return anthropic.ContentBlock{Type: anthropic.BlockImage, Source: src}, nil
	case "file":
		if p.File == nil {
			return anthropic.ContentBlock{}, unsupported("content part file")
		}
		src, err := mediaSource(p.File.FileData)
		if err != nil {
			return anthropic.ContentBlock{}, err
		}
		return anthropic.ContentBlock{Type: anthropic.BlockDocument, Source: src}, nil
	default:
		return anthropic.ContentBlock{}, unsupported("content part " + p.Type)
	}
}

// o2aToolResult renders a tool message body: a string, or the text parts of an
// array content.
func o2aToolResult(m *openai.Message) (json.RawMessage, error) {
	if s, ok := m.StringContent(); ok {
		return jsonString(s), nil
	}
	parts := m.ContentParts()
	blocks := make([]anthropic.ContentBlock, 0, len(parts))
	for i := range parts {
		b, err := o2aPart(&parts[i])
		if err != nil {
			return nil, err
		}
		blocks = append(blocks, b)
	}
	if len(blocks) == 0 {
		return jsonString(""), nil
	}
	return encodeBlocks(blocks), nil
}

// mediaSource parses a data URI or a plain URL into an Anthropic media source.
func mediaSource(s string) (*anthropic.Source, error) {
	if strings.HasPrefix(s, "data:") {
		rest := s[len("data:"):]
		comma := strings.IndexByte(rest, ',')
		if comma < 0 {
			return nil, unsupported("malformed data URI")
		}
		meta := rest[:comma]
		if semi := strings.IndexByte(meta, ';'); semi >= 0 {
			meta = meta[:semi]
		}
		return &anthropic.Source{Type: "base64", MediaType: meta, Data: rest[comma+1:]}, nil
	}
	return &anthropic.Source{Type: "url", URL: s}, nil
}

func applyO2ASampling(req *openai.ChatRequest, body *anthropic.MessagesRequest) {
	if req.Temperature != nil {
		t := *req.Temperature
		if t > 1.0 {
			t = 1.0 // Anthropic caps temperature at 1
		}
		body.Temperature = &t
	}
	if req.TopP != nil {
		v := *req.TopP
		body.TopP = &v
	}
	if req.TopK != nil {
		v := *req.TopK
		body.TopK = &v
	}
}

func applyO2AStop(req *openai.ChatRequest, body *anthropic.MessagesRequest) {
	if req.Stop.Set && len(req.Stop.Values) > 0 {
		body.StopSequences = append([]string(nil), req.Stop.Values...)
	}
}

func o2aTools(tools []openai.Tool) ([]anthropic.Tool, error) {
	if len(tools) == 0 {
		return nil, nil
	}
	out := make([]anthropic.Tool, 0, len(tools))
	for i := range tools {
		t := &tools[i]
		if t.Type != "function" || t.Function == nil {
			return nil, unsupported("tool type " + t.Type)
		}
		at := anthropic.Tool{Name: t.Function.Name}
		if t.Function.Description != "" {
			at.Description = t.Function.Description
		}
		if len(t.Function.Parameters) > 0 && !isJSONNull(t.Function.Parameters) {
			at.InputSchema = compactSchema(t.Function.Parameters)
		} else {
			at.InputSchema = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		out = append(out, at)
	}
	return out, nil
}

func o2aToolChoice(req *openai.ChatRequest, hasTools bool) *anthropic.ToolChoice {
	if !hasTools {
		return nil
	}
	var choice *anthropic.ToolChoice
	if len(req.ToolChoice) > 0 {
		if v, err := jsonx.Parse(req.ToolChoice); err == nil {
			switch v.Kind {
			case jsonx.String:
				switch v.Str {
				case "auto":
					choice = &anthropic.ToolChoice{Type: "auto"}
				case "required":
					choice = &anthropic.ToolChoice{Type: "any"}
				case "none":
					choice = &anthropic.ToolChoice{Type: "none"}
				}
			case jsonx.Object:
				if fn, ok := v.Get("function"); ok && fn.Kind == jsonx.Object {
					if name, ok := fn.Get("name"); ok && name.Kind == jsonx.String {
						choice = &anthropic.ToolChoice{Type: "tool", Name: name.Str}
					}
				}
			}
		}
	}
	if req.ParallelToolCalls != nil && !*req.ParallelToolCalls {
		if choice == nil {
			choice = &anthropic.ToolChoice{Type: "auto"}
		}
		if choice.Type != "none" {
			choice.HasDisableParallel = true
			choice.DisableParallelToolUse = true
		}
	}
	return choice
}

// applyO2AReasoning maps reasoning_effort onto an extended thinking budget. The
// budget must stay below max_tokens, and Anthropic rejects sampling parameters
// together with thinking, so temperature and top_k are dropped.
func applyO2AReasoning(req *openai.ChatRequest, body *anthropic.MessagesRequest) {
	var budget int
	switch req.ReasoningEffort {
	case "minimal":
		budget = 1024
	case "low":
		budget = 2048
	case "medium":
		budget = 8192
	case "high":
		budget = 24576
	default:
		return
	}
	body.Temperature = nil
	body.TopK = nil
	max := 0
	if body.MaxTokens != nil {
		max = *body.MaxTokens
	}
	if max < budget+1024 {
		max = budget + 1024
	}
	body.MaxTokens = intPtr(max)
	body.Thinking = &anthropic.Thinking{Type: "enabled", BudgetTokens: budget, HasBudget: true}
}

// mergeRoles merges adjacent messages with the same role: Anthropic requires
// alternating user/assistant turns. When merging, tool_result blocks move to the
// front so they directly follow the assistant tool_use turn.
func mergeRoles(msgs []anthropic.Message) []anthropic.Message {
	out := make([]anthropic.Message, 0, len(msgs))
	for i := range msgs {
		m := msgs[i]
		if n := len(out); n > 0 && out[n-1].Role == m.Role {
			prev := decodeBlocks(out[n-1].Content)
			cur := decodeBlocks(m.Content)
			merged := make([]anthropic.ContentBlock, 0, len(prev)+len(cur))
			merged = append(merged, prev...)
			merged = append(merged, cur...)
			out[n-1].Content = encodeBlocks(orderBlocks(merged))
			continue
		}
		out = append(out, m)
	}
	return out
}

func orderBlocks(blocks []anthropic.ContentBlock) []anthropic.ContentBlock {
	results := make([]anthropic.ContentBlock, 0, len(blocks))
	other := make([]anthropic.ContentBlock, 0, len(blocks))
	for i := range blocks {
		if blocks[i].Type == anthropic.BlockToolResult {
			results = append(results, blocks[i])
		} else {
			other = append(other, blocks[i])
		}
	}
	return append(results, other...)
}

// ---------------------------------------------------------------------------
// Anthropic Messages -> OpenAI Chat Completions
// ---------------------------------------------------------------------------

// AnthropicToOpenAI converts a Messages API request body.
func AnthropicToOpenAI(req *anthropic.MessagesRequest, _ Options) (*openai.ChatRequest, error) {
	if req == nil {
		return nil, unsupported("empty request")
	}
	var system []openai.Message
	if len(req.System) > 0 && !isJSONNull(req.System) {
		if req.System[0] == '"' {
			var s string
			if err := json.Unmarshal(req.System, &s); err == nil {
				if s != "" {
					system = append(system, openai.Message{Role: openai.RoleSystem, Content: jsonString(s)})
				}
			}
		} else {
			var blocks []anthropic.ContentBlock
			if err := json.Unmarshal(req.System, &blocks); err == nil && len(blocks) > 0 {
				texts := make([]string, 0, len(blocks))
				for i := range blocks {
					if blocks[i].Type == anthropic.BlockText {
						texts = append(texts, blocks[i].Text)
					}
				}
				system = append(system, openai.Message{Role: openai.RoleSystem, Content: jsonString(strings.Join(texts, "\n"))})
			}
		}
	}

	messages := make([]openai.Message, 0, len(req.Messages)+len(system))
	messages = append(messages, system...)
	for i := range req.Messages {
		converted, err := a2oMessage(&req.Messages[i])
		if err != nil {
			return nil, err
		}
		messages = append(messages, converted...)
	}

	body := &openai.ChatRequest{Messages: messages}
	if req.MaxTokens != nil {
		body.MaxTokens = intPtr(*req.MaxTokens)
	}
	if req.Temperature != nil {
		v := *req.Temperature
		body.Temperature = &v
	}
	if req.TopP != nil {
		v := *req.TopP
		body.TopP = &v
	}
	if len(req.StopSequences) > 0 {
		body.Stop = openai.Stop{Set: true, Values: append([]string(nil), req.StopSequences...)}
	}
	if req.Stream {
		body.Stream = true
		body.StreamOptions = &openai.StreamOptions{IncludeUsage: true}
	}
	if tools := a2oTools(req.Tools); len(tools) > 0 {
		body.Tools = tools
		if tc := a2oToolChoice(req.ToolChoice, true); tc != nil {
			body.ToolChoice = tc
			if req.ToolChoice.HasDisableParallel && req.ToolChoice.DisableParallelToolUse {
				body.ParallelToolCalls = boolPtr(false)
			}
		}
	}
	if req.Metadata != nil && req.Metadata.UserID != "" {
		body.User = req.Metadata.UserID
	}
	return body, nil
}

func a2oMessage(m *anthropic.Message) ([]openai.Message, error) {
	// String content passes through unchanged for any role.
	if len(m.Content) > 0 && m.Content[0] == '"' {
		var s string
		if err := json.Unmarshal(m.Content, &s); err != nil {
			return nil, unsupported("message content")
		}
		return []openai.Message{{Role: m.Role, Content: jsonString(s)}}, nil
	}
	var blocks []anthropic.ContentBlock
	if len(m.Content) > 0 && m.Content[0] == '[' {
		if err := json.Unmarshal(m.Content, &blocks); err != nil {
			return nil, unsupported("message content")
		}
	}

	switch m.Role {
	case "user":
		var toolMsgs []openai.Message
		others := make([]anthropic.ContentBlock, 0, len(blocks))
		for i := range blocks {
			b := &blocks[i]
			if b.Type == anthropic.BlockToolResult {
				toolMsgs = append(toolMsgs, openai.Message{
					Role:       openai.RoleTool,
					ToolCallID: b.ToolUseID,
					Content:    a2oToolResult(b),
				})
			} else {
				others = append(others, *b)
			}
		}
		var parts []openai.ContentPart
		for i := range others {
			p, err := a2oPart(&others[i])
			if err != nil {
				return nil, err
			}
			parts = append(parts, p...)
		}
		if len(parts) > 0 {
			toolMsgs = append(toolMsgs, openai.Message{Role: openai.RoleUser, Content: encodeParts(parts)})
		}
		return toolMsgs, nil
	case "assistant":
		texts := make([]string, 0, len(blocks))
		thinking := make([]string, 0, len(blocks))
		var calls []openai.ToolCall
		for i := range blocks {
			b := &blocks[i]
			switch b.Type {
			case anthropic.BlockText:
				texts = append(texts, b.Text)
			case anthropic.BlockThinking:
				thinking = append(thinking, b.Thinking)
			case anthropic.BlockToolUse:
				// Blocks without "input" do not match lg_conv_req's pattern and
				// are therefore dropped.
				if b.Input == nil {
					continue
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
		text := strings.Join(texts, "\n")
		msg := openai.Message{Role: openai.RoleAssistant}
		if text == "" && len(calls) > 0 {
			msg.Content = json.RawMessage("null")
		} else {
			msg.Content = jsonString(text)
		}
		if th := strings.Join(thinking, "\n"); th != "" {
			msg.ReasoningContent = th
		}
		msg.ToolCalls = calls
		return []openai.Message{msg}, nil
	case "system":
		texts := make([]string, 0, len(blocks))
		for i := range blocks {
			if blocks[i].Type == anthropic.BlockText {
				texts = append(texts, blocks[i].Text)
			}
		}
		return []openai.Message{{Role: openai.RoleSystem, Content: jsonString(strings.Join(texts, "\n"))}}, nil
	default:
		return nil, unsupported("message role " + m.Role)
	}
}

// a2oPart converts one non-tool_result block into zero or one OpenAI parts.
func a2oPart(b *anthropic.ContentBlock) ([]openai.ContentPart, error) {
	switch b.Type {
	case anthropic.BlockText:
		return []openai.ContentPart{{Type: "text", Text: b.Text}}, nil
	case anthropic.BlockImage:
		if b.Source == nil {
			return nil, unsupported("content block image")
		}
		url, err := sourceURL(b.Source)
		if err != nil {
			return nil, err
		}
		return []openai.ContentPart{{Type: "image_url", ImageURL: &openai.ImageURL{URL: url}}}, nil
	case anthropic.BlockDocument:
		if b.Source == nil || b.Source.Type != "base64" {
			return nil, unsupported("content block document")
		}
		url, err := sourceURL(b.Source)
		if err != nil {
			return nil, err
		}
		return []openai.ContentPart{{Type: "file", File: &openai.FileData{FileData: url}}}, nil
	case anthropic.BlockThinking, anthropic.BlockRedactedThinking:
		return nil, nil
	default:
		return nil, unsupported("content block " + b.Type)
	}
}

func a2oToolResult(b *anthropic.ContentBlock) json.RawMessage {
	if s, ok := b.StringContent(); ok {
		return jsonString(s)
	}
	blocks := b.Blocks()
	texts := make([]string, 0, len(blocks))
	for i := range blocks {
		if blocks[i].Type == anthropic.BlockText {
			texts = append(texts, blocks[i].Text)
		}
	}
	return jsonString(strings.Join(texts, "\n"))
}

func sourceURL(s *anthropic.Source) (string, error) {
	switch s.Type {
	case "base64":
		return "data:" + s.MediaType + ";base64," + s.Data, nil
	case "url":
		return s.URL, nil
	default:
		return "", unsupported("media source " + s.Type)
	}
}

func a2oTools(tools []anthropic.Tool) []openai.Tool {
	if len(tools) == 0 {
		return nil
	}
	out := make([]openai.Tool, 0, len(tools))
	for i := range tools {
		t := &tools[i]
		// Server-side tools (web_search and friends) carry a type; OpenAI has no
		// equivalent, so they are skipped. "custom" is a client tool.
		if t.Type != "" && t.Type != "custom" {
			continue
		}
		fn := &openai.FunctionDef{Name: t.Name}
		if t.Description != "" {
			fn.Description = t.Description
		}
		if len(t.InputSchema) > 0 && !isJSONNull(t.InputSchema) {
			fn.Parameters = compactSchema(t.InputSchema)
		}
		out = append(out, openai.Tool{Type: "function", Function: fn})
	}
	return out
}

func a2oToolChoice(tc *anthropic.ToolChoice, hasTools bool) json.RawMessage {
	if tc == nil || !hasTools {
		return nil
	}
	var choice string
	switch tc.Type {
	case "auto":
		choice = `"auto"`
	case "any":
		choice = `"required"`
	case "none":
		choice = `"none"`
	case "tool":
		return jsonx.Encode(func(w *jsonx.Writer) {
			w.BeginObject()
			w.KeyStr("type", "function")
			w.Key("function").BeginObject()
			w.KeyStr("name", tc.Name)
			w.EndObject()
			w.EndObject()
		})
	default:
		return nil
	}
	return json.RawMessage(choice)
}

// ---------------------------------------------------------------------------
// Shared helpers
// ---------------------------------------------------------------------------

func encodeBlocks(blocks []anthropic.ContentBlock) json.RawMessage {
	return jsonx.Encode(func(w *jsonx.Writer) {
		w.BeginArray()
		for i := range blocks {
			blocks[i].EncodeTo(w)
		}
		w.EndArray()
	})
}

func decodeBlocks(raw json.RawMessage) []anthropic.ContentBlock {
	if len(raw) == 0 || raw[0] != '[' {
		return nil
	}
	var blocks []anthropic.ContentBlock
	if json.Unmarshal(raw, &blocks) != nil {
		return nil
	}
	return blocks
}

func encodeParts(parts []openai.ContentPart) json.RawMessage {
	return jsonx.Encode(func(w *jsonx.Writer) {
		w.BeginArray()
		for i := range parts {
			parts[i].EncodeTo(w)
		}
		w.EndArray()
	})
}

func jsonString(s string) json.RawMessage {
	return jsonx.Encode(func(w *jsonx.Writer) { w.Str(s) })
}

// decodeArgs mirrors lg_conv_req:decode_args/1: tool arguments must become a JSON
// object; anything else (invalid JSON, arrays, scalars) becomes {}.
func decodeArgs(args string) json.RawMessage {
	if args == "" {
		return json.RawMessage(`{}`)
	}
	v, err := jsonx.Parse([]byte(args))
	if err != nil || v.Kind != jsonx.Object {
		return json.RawMessage(`{}`)
	}
	return compactArgs([]byte(args))
}

// compactArgs re-encodes tool input compactly, preserving the source key order.
// litegate uses json:encode/1 here, which is also compact.
func compactArgs(raw []byte) []byte {
	if len(raw) == 0 {
		return []byte(`{}`)
	}
	out, ok := jsonx.Compact(raw)
	if !ok {
		return []byte(`{}`)
	}
	return out
}

// compactSchema re-encodes a JSON schema compactly (litegate decodes the body and
// re-encodes it, so upstream never sees the client's whitespace).
func compactSchema(raw json.RawMessage) json.RawMessage {
	if out, ok := jsonx.Compact(raw); ok {
		return out
	}
	return raw
}

func isJSONNull(b json.RawMessage) bool {
	return len(b) == 4 && b[0] == 'n' && b[1] == 'u' && b[2] == 'l' && b[3] == 'l'
}

func intPtr(n int) *int { return &n }

func boolPtr(b bool) *bool { return &b }

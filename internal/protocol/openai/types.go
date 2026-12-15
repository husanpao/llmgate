// Package openai holds the OpenAI Chat Completions wire types used by the
// gateway.
//
// Decoding keeps every field the gateway does not understand in Extra, so a
// request or response can be inspected without losing vendor extensions
// (reasoning_content, cache_control, ...). Values that are forwarded unchanged
// are kept as json.RawMessage, never decoded into SDK types.
//
// Encoding is explicit and reflection-free (jsonx.Writer); object members come
// out key-sorted like litegate's Erlang encoder, so the order used inside each
// EncodeTo body is irrelevant.
package openai

import (
	"bytes"
	"encoding/json"
	"sort"

	"github.com/husanpao/llmgate/internal/protocol/internal/jsonx"
)

// Role values used by Chat Completions.
const (
	RoleSystem    = "system"
	RoleDeveloper = "developer"
	RoleUser      = "user"
	RoleAssistant = "assistant"
	RoleTool      = "tool"
)

// StreamOptions is the Chat Completions stream_options object.
type StreamOptions struct {
	IncludeUsage bool
	Extra        map[string]json.RawMessage
}

// Stop models the polymorphic "stop" field: absent, a single string, or a list.
type Stop struct {
	Set    bool
	Single bool
	Values []string
}

// ToolCall is one entry of message.tool_calls / delta.tool_calls.
type ToolCall struct {
	ID       string
	Type     string
	Function *FunctionCall
	// Index is present only in streaming deltas.
	Index    *int
	IndexSet bool
	Extra    map[string]json.RawMessage
}

// FunctionCall is the function object of a tool call.
type FunctionCall struct {
	Name      string
	Arguments string
	Extra     map[string]json.RawMessage
}

// ImageURL is the image_url content part payload.
type ImageURL struct {
	URL    string
	Detail string
}

// FileData is the file content part payload.
type FileData struct {
	FileData string
	Filename string
}

// ContentPart is one element of an array-valued message content.
type ContentPart struct {
	Type     string
	Text     string
	ImageURL *ImageURL
	File     *FileData
	// Raw keeps the original part so unknown part types survive a round trip.
	Raw   json.RawMessage
	Extra map[string]json.RawMessage
}

// Message is one Chat Completions message.
type Message struct {
	Role             string
	Content          json.RawMessage // string | []ContentPart | null
	Name             string
	ToolCallID       string
	ToolCalls        []ToolCall
	ReasoningContent string
	Extra            map[string]json.RawMessage
}

// FunctionDef is the function object of a tool definition.
type FunctionDef struct {
	Name        string
	Description string
	Parameters  json.RawMessage
	Strict      *bool
	Extra       map[string]json.RawMessage
}

// Tool is one Chat Completions tool definition.
type Tool struct {
	Type     string
	Function *FunctionDef
	Raw      json.RawMessage
	Extra    map[string]json.RawMessage
}

// ChatRequest is a Chat Completions request body.
type ChatRequest struct {
	Model               string
	Messages            []Message
	MaxTokens           *int
	MaxCompletionTokens *int
	Temperature         *float64
	TopP                *float64
	TopK                *int
	N                   *int
	Stream              bool
	StreamOptions       *StreamOptions
	Stop                Stop
	Tools               []Tool
	ToolChoice          json.RawMessage
	ParallelToolCalls   *bool
	User                string
	ReasoningEffort     string
	Extra               map[string]json.RawMessage
}

// Usage is the OpenAI usage object (both request-side accounting fields used by
// the gateway and forwarded detail objects).
type Usage struct {
	PromptTokens            int
	CompletionTokens        int
	TotalTokens             int
	CachedTokens            int
	PromptCacheHitTokens    int
	CacheWriteTokens        int
	ReasoningTokens         int
	HasPromptTokens         bool
	HasCompletionTokens     bool
	HasTotalTokens          bool
	HasCachedTokens         bool
	HasPromptCacheHitTokens bool
	HasCacheWriteTokens     bool
	HasReasoningTokens      bool
	Extra                   map[string]json.RawMessage
}

// Delta is a streaming delta object.
type Delta struct {
	Role             string
	Content          string
	HasContent       bool
	ReasoningContent string
	HasReasoning     bool
	ToolCalls        []ToolCall
	Extra            map[string]json.RawMessage
}

// Choice is one entry of choices in a non-streaming response.
type Choice struct {
	Index        int
	Message      *Message
	FinishReason *string
	Logprobs     json.RawMessage
}

// Response is a Chat Completions (chat.completion) response body.
type Response struct {
	ID      string
	Object  string
	Created int64
	Model   string
	Choices []Choice
	Usage   *Usage
	Extra   map[string]json.RawMessage
}

// Chunk is a Chat Completions streaming chunk (chat.completion.chunk).
type Chunk struct {
	ID      string
	Object  string
	Created int64
	Model   string
	Choices []ChunkChoice
	Usage   *Usage
	Extra   map[string]json.RawMessage
}

// ChunkChoice is one entry of choices in a streaming chunk.
type ChunkChoice struct {
	Index        int
	Delta        *Delta
	FinishReason *string
	Logprobs     json.RawMessage
}

// ---------------------------------------------------------------------------
// Decoding
// ---------------------------------------------------------------------------

// UnmarshalJSON decodes a request, keeping unknown top-level fields in Extra.
func (r *ChatRequest) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	var out ChatRequest
	decodeString(raw, "model", &out.Model)
	decodeInt(raw, "max_tokens", &out.MaxTokens)
	decodeInt(raw, "max_completion_tokens", &out.MaxCompletionTokens)
	decodeFloat(raw, "temperature", &out.Temperature)
	decodeFloat(raw, "top_p", &out.TopP)
	decodeInt(raw, "top_k", &out.TopK)
	decodeInt(raw, "n", &out.N)
	decodeBool(raw, "stream", &out.Stream)
	decodeString(raw, "user", &out.User)
	decodeString(raw, "reasoning_effort", &out.ReasoningEffort)
	decodeBoolPtr(raw, "parallel_tool_calls", &out.ParallelToolCalls)
	out.ToolChoice = raw["tool_choice"]
	out.Stop = decodeStop(raw["stop"])
	if v, ok := raw["stream_options"]; ok && !isNull(v) {
		var so StreamOptions
		if err := so.UnmarshalJSON(v); err != nil {
			return err
		}
		out.StreamOptions = &so
	}
	if v, ok := raw["messages"]; ok && !isNull(v) {
		if err := json.Unmarshal(v, &out.Messages); err != nil {
			return err
		}
	}
	if v, ok := raw["tools"]; ok && !isNull(v) {
		if err := json.Unmarshal(v, &out.Tools); err != nil {
			return err
		}
	}
	out.Extra = remaining(raw, "model", "messages", "max_tokens", "max_completion_tokens",
		"temperature", "top_p", "top_k", "n", "stream", "stream_options", "stop", "tools",
		"tool_choice", "parallel_tool_calls", "user", "reasoning_effort")
	*r = out
	return nil
}

// UnmarshalJSON decodes a stream_options object.
func (s *StreamOptions) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	s.IncludeUsage = false
	decodeBool(raw, "include_usage", &s.IncludeUsage)
	s.Extra = remaining(raw, "include_usage")
	return nil
}

// UnmarshalJSON decodes a message.
func (m *Message) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	var out Message
	decodeString(raw, "role", &out.Role)
	decodeString(raw, "name", &out.Name)
	decodeString(raw, "tool_call_id", &out.ToolCallID)
	decodeString(raw, "reasoning_content", &out.ReasoningContent)
	out.Content = raw["content"]
	if v, ok := raw["tool_calls"]; ok && !isNull(v) {
		if err := json.Unmarshal(v, &out.ToolCalls); err != nil {
			return err
		}
	}
	out.Extra = remaining(raw, "role", "content", "name", "tool_call_id", "tool_calls", "reasoning_content")
	*m = out
	return nil
}

// UnmarshalJSON decodes a tool call.
func (t *ToolCall) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	var out ToolCall
	decodeString(raw, "id", &out.ID)
	decodeString(raw, "type", &out.Type)
	if v, ok := raw["index"]; ok && !isNull(v) {
		var idx int
		if err := json.Unmarshal(v, &idx); err != nil {
			return err
		}
		out.Index = &idx
		out.IndexSet = true
	}
	if v, ok := raw["function"]; ok && !isNull(v) {
		var fn FunctionCall
		if err := json.Unmarshal(v, &fn); err != nil {
			return err
		}
		out.Function = &fn
	}
	out.Extra = remaining(raw, "id", "type", "index", "function")
	*t = out
	return nil
}

// UnmarshalJSON decodes a function call object.
func (f *FunctionCall) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	var out FunctionCall
	decodeString(raw, "name", &out.Name)
	decodeString(raw, "arguments", &out.Arguments)
	out.Extra = remaining(raw, "name", "arguments")
	*f = out
	return nil
}

// UnmarshalJSON decodes a tool definition. Non-function tools are kept raw so
// the converter can reject them with a precise error.
func (t *Tool) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	t.Raw = append(t.Raw[:0], data...)
	t.Type = ""
	decodeString(raw, "type", &t.Type)
	t.Function = nil
	if v, ok := raw["function"]; ok && !isNull(v) {
		var fn FunctionDef
		if err := fn.UnmarshalJSON(v); err != nil {
			return err
		}
		t.Function = &fn
	}
	t.Extra = remaining(raw, "type", "function")
	return nil
}

// UnmarshalJSON decodes a function definition.
func (f *FunctionDef) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	var out FunctionDef
	decodeString(raw, "name", &out.Name)
	decodeString(raw, "description", &out.Description)
	decodeBoolPtr(raw, "strict", &out.Strict)
	out.Parameters = raw["parameters"]
	out.Extra = remaining(raw, "name", "description", "parameters", "strict")
	*f = out
	return nil
}

// UnmarshalJSON decodes a content part, keeping unknown parts verbatim.
func (p *ContentPart) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	var out ContentPart
	out.Raw = append(out.Raw[:0], data...)
	decodeString(raw, "type", &out.Type)
	decodeString(raw, "text", &out.Text)
	if v, ok := raw["image_url"]; ok && !isNull(v) {
		var img ImageURL
		if err := img.UnmarshalJSON(v); err != nil {
			return err
		}
		out.ImageURL = &img
	}
	if v, ok := raw["file"]; ok && !isNull(v) {
		var fd FileData
		if err := fd.UnmarshalJSON(v); err != nil {
			return err
		}
		out.File = &fd
	}
	out.Extra = remaining(raw, "type", "text", "image_url", "file")
	*p = out
	return nil
}

// UnmarshalJSON decodes image_url, which may be an object or a bare string.
func (i *ImageURL) UnmarshalJSON(data []byte) error {
	data = bytes.TrimSpace(data)
	if len(data) > 0 && data[0] == '"' {
		var s string
		if err := json.Unmarshal(data, &s); err != nil {
			return err
		}
		i.URL = s
		i.Detail = ""
		return nil
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	i.URL, i.Detail = "", ""
	decodeString(raw, "url", &i.URL)
	decodeString(raw, "detail", &i.Detail)
	return nil
}

// UnmarshalJSON decodes the file payload.
func (f *FileData) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	f.FileData, f.Filename = "", ""
	decodeString(raw, "file_data", &f.FileData)
	decodeString(raw, "filename", &f.Filename)
	return nil
}

// UnmarshalJSON decodes a usage object.
func (u *Usage) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	var out Usage
	out.PromptTokens, out.HasPromptTokens = getInt(raw, "prompt_tokens")
	out.CompletionTokens, out.HasCompletionTokens = getInt(raw, "completion_tokens")
	out.TotalTokens, out.HasTotalTokens = getInt(raw, "total_tokens")
	out.PromptCacheHitTokens, out.HasPromptCacheHitTokens = getInt(raw, "prompt_cache_hit_tokens")
	if v, ok := raw["prompt_tokens_details"]; ok && !isNull(v) {
		var details map[string]json.RawMessage
		if err := json.Unmarshal(v, &details); err != nil {
			return err
		}
		out.CachedTokens, out.HasCachedTokens = getInt(details, "cached_tokens")
		out.CacheWriteTokens, out.HasCacheWriteTokens = getInt(details, "cache_write_tokens")
	}
	if v, ok := raw["completion_tokens_details"]; ok && !isNull(v) {
		var details map[string]json.RawMessage
		if err := json.Unmarshal(v, &details); err != nil {
			return err
		}
		out.ReasoningTokens, out.HasReasoningTokens = getInt(details, "reasoning_tokens")
	}
	out.Extra = remaining(raw, "prompt_tokens", "completion_tokens", "total_tokens",
		"prompt_cache_hit_tokens", "cache_write_tokens", "prompt_tokens_details", "completion_tokens_details")
	*u = out
	return nil
}

// UnmarshalJSON decodes a non-streaming response.
func (r *Response) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	var out Response
	decodeString(raw, "id", &out.ID)
	decodeString(raw, "object", &out.Object)
	decodeString(raw, "model", &out.Model)
	out.Created = getInt64(raw, "created")
	if v, ok := raw["choices"]; ok && !isNull(v) {
		if err := json.Unmarshal(v, &out.Choices); err != nil {
			return err
		}
	}
	if v, ok := raw["usage"]; ok && !isNull(v) {
		var u Usage
		if err := u.UnmarshalJSON(v); err != nil {
			return err
		}
		out.Usage = &u
	}
	out.Extra = remaining(raw, "id", "object", "created", "model", "choices", "usage")
	*r = out
	return nil
}

// UnmarshalJSON decodes one non-streaming choice.
func (c *Choice) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	var out Choice
	out.Index, _ = getInt(raw, "index")
	if v, ok := raw["message"]; ok && !isNull(v) {
		var m Message
		if err := m.UnmarshalJSON(v); err != nil {
			return err
		}
		out.Message = &m
	}
	out.FinishReason = decodeStringPtr(raw["finish_reason"])
	out.Logprobs = raw["logprobs"]
	*c = out
	return nil
}

// UnmarshalJSON decodes a streaming chunk.
func (c *Chunk) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	var out Chunk
	decodeString(raw, "id", &out.ID)
	decodeString(raw, "object", &out.Object)
	decodeString(raw, "model", &out.Model)
	out.Created = getInt64(raw, "created")
	if v, ok := raw["choices"]; ok && !isNull(v) {
		if err := json.Unmarshal(v, &out.Choices); err != nil {
			return err
		}
	}
	if v, ok := raw["usage"]; ok && !isNull(v) {
		var u Usage
		if err := u.UnmarshalJSON(v); err != nil {
			return err
		}
		out.Usage = &u
	}
	out.Extra = remaining(raw, "id", "object", "created", "model", "choices", "usage")
	*c = out
	return nil
}

// UnmarshalJSON decodes one streaming choice.
func (c *ChunkChoice) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	var out ChunkChoice
	out.Index, _ = getInt(raw, "index")
	if v, ok := raw["delta"]; ok && !isNull(v) {
		var d Delta
		if err := json.Unmarshal(v, &d); err != nil {
			return err
		}
		out.Delta = &d
	}
	out.FinishReason = decodeStringPtr(raw["finish_reason"])
	out.Logprobs = raw["logprobs"]
	*c = out
	return nil
}

// UnmarshalJSON decodes a streaming delta.
func (d *Delta) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	var out Delta
	decodeString(raw, "role", &out.Role)
	if v, ok := raw["content"]; ok && !isNull(v) {
		if err := json.Unmarshal(v, &out.Content); err == nil {
			out.HasContent = true
		}
	}
	if v, ok := raw["reasoning_content"]; ok && !isNull(v) {
		if err := json.Unmarshal(v, &out.ReasoningContent); err == nil {
			out.HasReasoning = true
		}
	}
	if v, ok := raw["tool_calls"]; ok && !isNull(v) {
		if err := json.Unmarshal(v, &out.ToolCalls); err != nil {
			return err
		}
	}
	out.Extra = remaining(raw, "role", "content", "reasoning_content", "tool_calls")
	*d = out
	return nil
}

// DecodeUsage reads a usage object from an already parsed JSON value. It is the
// reflection-free path used by the streaming hot loop; unknown members are not
// retained (use json.Unmarshal for the full DTO with Extra).
func DecodeUsage(v *jsonx.Value) *Usage {
	if v == nil || v.Kind != jsonx.Object {
		return nil
	}
	var u Usage
	for i := range v.Obj {
		m := &v.Obj[i]
		switch m.Key {
		case "prompt_tokens":
			u.PromptTokens, u.HasPromptTokens = intOf(&m.Val)
		case "completion_tokens":
			u.CompletionTokens, u.HasCompletionTokens = intOf(&m.Val)
		case "total_tokens":
			u.TotalTokens, u.HasTotalTokens = intOf(&m.Val)
		case "prompt_cache_hit_tokens":
			u.PromptCacheHitTokens, u.HasPromptCacheHitTokens = intOf(&m.Val)
		case "prompt_tokens_details":
			if m.Val.Kind == jsonx.Object {
				for j := range m.Val.Obj {
					d := &m.Val.Obj[j]
					switch d.Key {
					case "cached_tokens":
						u.CachedTokens, u.HasCachedTokens = intOf(&d.Val)
					case "cache_write_tokens":
						u.CacheWriteTokens, u.HasCacheWriteTokens = intOf(&d.Val)
					}
				}
			}
		case "completion_tokens_details":
			if m.Val.Kind == jsonx.Object {
				for j := range m.Val.Obj {
					d := &m.Val.Obj[j]
					if d.Key == "reasoning_tokens" {
						u.ReasoningTokens, u.HasReasoningTokens = intOf(&d.Val)
					}
				}
			}
		}
	}
	return &u
}

func intOf(v *jsonx.Value) (int, bool) {
	n, ok := v.Int()
	if !ok || n < 0 {
		return 0, false
	}
	return int(n), true
}

// ---------------------------------------------------------------------------
// Encoding (canonical order, no reflection)
// ---------------------------------------------------------------------------

// EncodeTo writes the message. Order: role, content, name, tool_call_id,
// tool_calls, reasoning_content, extra.
func (m *Message) EncodeTo(w *jsonx.Writer) {
	w.BeginObject()
	w.KeyStr("role", m.Role)
	if m.Content != nil {
		w.KeyRaw("content", m.Content)
	}
	if m.Name != "" {
		w.KeyStr("name", m.Name)
	}
	if m.ToolCallID != "" {
		w.KeyStr("tool_call_id", m.ToolCallID)
	}
	if len(m.ToolCalls) > 0 {
		w.Key("tool_calls").BeginArray()
		for i := range m.ToolCalls {
			m.ToolCalls[i].EncodeTo(w)
		}
		w.EndArray()
	}
	if m.ReasoningContent != "" {
		w.KeyStr("reasoning_content", m.ReasoningContent)
	}
	writeExtra(w, m.Extra)
	w.EndObject()
}

// EncodeTo writes a tool call. Order: index, id, type, function.
func (t *ToolCall) EncodeTo(w *jsonx.Writer) {
	w.BeginObject()
	if t.IndexSet && t.Index != nil {
		w.KeyInt("index", int64(*t.Index))
	}
	if t.ID != "" {
		w.KeyStr("id", t.ID)
	}
	if t.Type != "" {
		w.KeyStr("type", t.Type)
	}
	if t.Function != nil {
		w.Key("function").BeginObject()
		if t.Function.Name != "" {
			w.KeyStr("name", t.Function.Name)
		}
		if t.Function.Arguments != "" {
			w.KeyStr("arguments", t.Function.Arguments)
		}
		writeExtra(w, t.Function.Extra)
		w.EndObject()
	}
	writeExtra(w, t.Extra)
	w.EndObject()
}

// EncodeTo writes a content part. Order: type, then the payload of that type.
func (p *ContentPart) EncodeTo(w *jsonx.Writer) {
	switch p.Type {
	case "text", "image_url", "file":
	default:
		if p.Raw != nil {
			w.Raw(p.Raw)
			return
		}
	}
	w.BeginObject()
	w.KeyStr("type", p.Type)
	switch p.Type {
	case "text":
		w.KeyStr("text", p.Text)
	case "image_url":
		if p.ImageURL != nil {
			w.Key("image_url").BeginObject()
			w.KeyStr("url", p.ImageURL.URL)
			if p.ImageURL.Detail != "" {
				w.KeyStr("detail", p.ImageURL.Detail)
			}
			w.EndObject()
		}
	case "file":
		if p.File != nil {
			w.Key("file").BeginObject()
			if p.File.FileData != "" {
				w.KeyStr("file_data", p.File.FileData)
			}
			if p.File.Filename != "" {
				w.KeyStr("filename", p.File.Filename)
			}
			w.EndObject()
		}
	}
	writeExtra(w, p.Extra)
	w.EndObject()
}

// EncodeTo writes a tool definition. Order: type, function.
func (t *Tool) EncodeTo(w *jsonx.Writer) {
	if t.Raw != nil && t.Function == nil {
		w.Raw(t.Raw)
		return
	}
	w.BeginObject()
	w.KeyStr("type", t.Type)
	if t.Function != nil {
		w.Key("function").BeginObject()
		w.KeyStr("name", t.Function.Name)
		if t.Function.Description != "" {
			w.KeyStr("description", t.Function.Description)
		}
		if t.Function.Parameters != nil {
			w.KeyRaw("parameters", t.Function.Parameters)
		}
		if t.Function.Strict != nil {
			w.KeyBool("strict", *t.Function.Strict)
		}
		writeExtra(w, t.Function.Extra)
		w.EndObject()
	}
	writeExtra(w, t.Extra)
	w.EndObject()
}

// EncodeTo writes the usage in the shape litegate emits: prompt/completion/
// total plus the two detail objects (always present).
func (u *Usage) EncodeTo(w *jsonx.Writer) {
	w.BeginObject()
	w.KeyInt("prompt_tokens", int64(u.PromptTokens))
	w.KeyInt("completion_tokens", int64(u.CompletionTokens))
	w.KeyInt("total_tokens", int64(u.TotalTokens))
	w.Key("prompt_tokens_details").BeginObject()
	w.KeyInt("cached_tokens", int64(u.CachedTokens))
	w.EndObject()
	w.Key("completion_tokens_details").BeginObject()
	w.KeyInt("reasoning_tokens", int64(u.ReasoningTokens))
	w.EndObject()
	writeExtra(w, u.Extra)
	w.EndObject()
}

// EncodeTo writes a chat.completion response. Order: id, object, created,
// model, choices, usage.
func (r *Response) EncodeTo(w *jsonx.Writer) {
	w.BeginObject()
	w.KeyStr("id", r.ID)
	object := r.Object
	if object == "" {
		object = "chat.completion"
	}
	w.KeyStr("object", object)
	w.KeyInt("created", r.Created)
	w.KeyStr("model", r.Model)
	w.Key("choices").BeginArray()
	for i := range r.Choices {
		c := &r.Choices[i]
		w.BeginObject()
		w.KeyInt("index", int64(c.Index))
		if c.Message != nil {
			w.Key("message")
			c.Message.EncodeTo(w)
		}
		w.Key("finish_reason")
		if c.FinishReason == nil {
			w.Null()
		} else {
			w.Str(*c.FinishReason)
		}
		if c.Logprobs != nil && !isNull(c.Logprobs) {
			w.KeyRaw("logprobs", c.Logprobs)
		} else {
			w.KeyNull("logprobs")
		}
		w.EndObject()
	}
	w.EndArray()
	if r.Usage != nil {
		w.Key("usage")
		r.Usage.EncodeTo(w)
	}
	writeExtra(w, r.Extra)
	w.EndObject()
}

// EncodeTo writes a chat.completion.chunk. Order: id, object, created, model,
// choices, usage.
func (c *Chunk) EncodeTo(w *jsonx.Writer) {
	w.BeginObject()
	w.KeyStr("id", c.ID)
	object := c.Object
	if object == "" {
		object = "chat.completion.chunk"
	}
	w.KeyStr("object", object)
	w.KeyInt("created", c.Created)
	w.KeyStr("model", c.Model)
	w.Key("choices").BeginArray()
	for i := range c.Choices {
		cc := &c.Choices[i]
		w.BeginObject()
		w.KeyInt("index", int64(cc.Index))
		if cc.Delta != nil {
			w.Key("delta")
			cc.Delta.EncodeTo(w)
		}
		w.Key("finish_reason")
		if cc.FinishReason == nil {
			w.Null()
		} else {
			w.Str(*cc.FinishReason)
		}
		w.EndObject()
	}
	w.EndArray()
	if c.Usage != nil {
		w.Key("usage")
		c.Usage.EncodeTo(w)
	}
	writeExtra(w, c.Extra)
	w.EndObject()
}

// EncodeTo writes a streaming delta. Order: role, content, reasoning_content,
// tool_calls.
func (d *Delta) EncodeTo(w *jsonx.Writer) {
	w.BeginObject()
	if d.Role != "" {
		w.KeyStr("role", d.Role)
	}
	if d.HasContent {
		w.KeyStr("content", d.Content)
	}
	if d.HasReasoning {
		w.KeyStr("reasoning_content", d.ReasoningContent)
	}
	if len(d.ToolCalls) > 0 {
		w.Key("tool_calls").BeginArray()
		for i := range d.ToolCalls {
			d.ToolCalls[i].EncodeTo(w)
		}
		w.EndArray()
	}
	writeExtra(w, d.Extra)
	w.EndObject()
}

// EncodeTo writes a Chat Completions request. Order follows the OpenAI
// documentation; unknown fields from the source body are appended sorted.
func (r *ChatRequest) EncodeTo(w *jsonx.Writer) {
	w.BeginObject()
	if r.Model != "" {
		w.KeyStr("model", r.Model)
	}
	w.Key("messages").BeginArray()
	for i := range r.Messages {
		r.Messages[i].EncodeTo(w)
	}
	w.EndArray()
	if r.MaxTokens != nil {
		w.KeyInt("max_tokens", int64(*r.MaxTokens))
	}
	if r.MaxCompletionTokens != nil {
		w.KeyInt("max_completion_tokens", int64(*r.MaxCompletionTokens))
	}
	if r.Temperature != nil {
		w.Key("temperature").Float(*r.Temperature)
	}
	if r.TopP != nil {
		w.Key("top_p").Float(*r.TopP)
	}
	if r.TopK != nil {
		w.KeyInt("top_k", int64(*r.TopK))
	}
	if r.N != nil {
		w.KeyInt("n", int64(*r.N))
	}
	if r.Stream {
		w.KeyBool("stream", true)
	}
	if r.StreamOptions != nil {
		w.Key("stream_options").BeginObject()
		w.KeyBool("include_usage", r.StreamOptions.IncludeUsage)
		writeExtra(w, r.StreamOptions.Extra)
		w.EndObject()
	}
	if r.Stop.Set {
		w.Key("stop")
		if r.Stop.Single {
			if len(r.Stop.Values) > 0 {
				w.Str(r.Stop.Values[0])
			} else {
				w.Str("")
			}
		} else {
			w.BeginArray()
			for _, s := range r.Stop.Values {
				w.Str(s)
			}
			w.EndArray()
		}
	}
	if len(r.Tools) > 0 {
		w.Key("tools").BeginArray()
		for i := range r.Tools {
			r.Tools[i].EncodeTo(w)
		}
		w.EndArray()
	}
	if r.ToolChoice != nil && !isNull(r.ToolChoice) {
		w.KeyRaw("tool_choice", r.ToolChoice)
	}
	if r.ParallelToolCalls != nil {
		w.KeyBool("parallel_tool_calls", *r.ParallelToolCalls)
	}
	if r.User != "" {
		w.KeyStr("user", r.User)
	}
	if r.ReasoningEffort != "" {
		w.KeyStr("reasoning_effort", r.ReasoningEffort)
	}
	writeExtra(w, r.Extra)
	w.EndObject()
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

// writeExtra appends unknown fields sorted by key (deterministic output).
func writeExtra(w *jsonx.Writer, extra map[string]json.RawMessage) {
	if len(extra) == 0 {
		return
	}
	keys := make([]string, 0, len(extra))
	for k := range extra {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		w.KeyRaw(k, extra[k])
	}
}

func remaining(raw map[string]json.RawMessage, known ...string) map[string]json.RawMessage {
	if len(raw) == len(known) {
		return nil
	}
	out := make(map[string]json.RawMessage, len(raw))
	for k, v := range raw {
		out[k] = v
	}
	for _, k := range known {
		delete(out, k)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func isNull(b json.RawMessage) bool {
	return len(b) == 4 && b[0] == 'n' && b[1] == 'u' && b[2] == 'l' && b[3] == 'l'
}

func decodeString(raw map[string]json.RawMessage, key string, dst *string) {
	if v, ok := raw[key]; ok && !isNull(v) {
		_ = json.Unmarshal(v, dst)
	}
}

func decodeBool(raw map[string]json.RawMessage, key string, dst *bool) {
	if v, ok := raw[key]; ok && !isNull(v) {
		_ = json.Unmarshal(v, dst)
	}
}

func decodeBoolPtr(raw map[string]json.RawMessage, key string, dst **bool) {
	if v, ok := raw[key]; ok && !isNull(v) {
		var b bool
		if json.Unmarshal(v, &b) == nil {
			*dst = &b
		}
	}
}

func decodeInt(raw map[string]json.RawMessage, key string, dst **int) {
	if n, ok := getInt(raw, key); ok {
		v := int(n)
		*dst = &v
	}
}

func decodeFloat(raw map[string]json.RawMessage, key string, dst **float64) {
	if v, ok := raw[key]; ok && !isNull(v) {
		var f float64
		if json.Unmarshal(v, &f) == nil {
			*dst = &f
		}
	}
}

func getInt(raw map[string]json.RawMessage, key string) (int, bool) {
	v, ok := raw[key]
	if !ok || isNull(v) {
		return 0, false
	}
	var n int
	if json.Unmarshal(v, &n) != nil {
		return 0, false
	}
	return n, true
}

func getInt64(raw map[string]json.RawMessage, key string) int64 {
	v, ok := raw[key]
	if !ok || isNull(v) {
		return 0
	}
	var n int64
	if json.Unmarshal(v, &n) != nil {
		return 0
	}
	return n
}

func decodeStringPtr(v json.RawMessage) *string {
	if len(v) == 0 || isNull(v) {
		return nil
	}
	var s string
	if json.Unmarshal(v, &s) != nil {
		return nil
	}
	return &s
}

func decodeStop(v json.RawMessage) Stop {
	if len(v) == 0 || isNull(v) {
		return Stop{}
	}
	if v[0] == '"' {
		var s string
		if json.Unmarshal(v, &s) != nil {
			return Stop{}
		}
		return Stop{Set: true, Single: true, Values: []string{s}}
	}
	var list []string
	if json.Unmarshal(v, &list) != nil {
		return Stop{}
	}
	if len(list) == 0 {
		return Stop{}
	}
	return Stop{Set: true, Values: list}
}

// TextParts returns the text fragments of a message content (string content, or
// the text parts of an array content).
func (m *Message) TextParts() []string {
	return contentTextParts(m.Content)
}

// ContentParts decodes an array-valued content. It returns nil for string or
// null content.
func (m *Message) ContentParts() []ContentPart {
	if len(m.Content) == 0 {
		return nil
	}
	switch m.Content[0] {
	case '[':
		var parts []ContentPart
		if json.Unmarshal(m.Content, &parts) == nil {
			return parts
		}
	case '"':
		return nil
	}
	return nil
}

func contentTextParts(content json.RawMessage) []string {
	if len(content) == 0 || isNull(content) {
		return nil
	}
	switch content[0] {
	case '"':
		var s string
		if json.Unmarshal(content, &s) == nil {
			return []string{s}
		}
	case '[':
		var parts []ContentPart
		if json.Unmarshal(content, &parts) == nil {
			out := make([]string, 0, len(parts))
			for i := range parts {
				if parts[i].Type == "text" {
					out = append(out, parts[i].Text)
				}
			}
			return out
		}
	}
	return nil
}

// StringContent reports whether the content is a JSON string, and returns it.
func (m *Message) StringContent() (string, bool) {
	if len(m.Content) == 0 || isNull(m.Content) {
		return "", false
	}
	if m.Content[0] != '"' {
		return "", false
	}
	var s string
	if json.Unmarshal(m.Content, &s) != nil {
		return "", false
	}
	return s, true
}

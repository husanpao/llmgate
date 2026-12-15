// Package anthropic holds the Anthropic Messages API wire types used by the
// gateway.
//
// Content blocks are decoded into an explicit struct plus the untouched Raw
// bytes, so block types the gateway does not model can still be inspected and
// forwarded. Encoding is explicit (jsonx.Writer) and key-sorted, matching
// litegate's Erlang encoder; wire values that must not change (tool input, media
// data) stay json.RawMessage.
package anthropic

import (
	"encoding/json"
	"sort"

	"github.com/husanpao/llmgate/internal/protocol/internal/jsonx"
	"github.com/husanpao/llmgate/internal/protocol/sse"
)

// Content block types.
const (
	BlockText             = "text"
	BlockImage            = "image"
	BlockDocument         = "document"
	BlockToolUse          = "tool_use"
	BlockToolResult       = "tool_result"
	BlockThinking         = "thinking"
	BlockRedactedThinking = "redacted_thinking"
)

// Stop reasons.
const (
	StopEndTurn      = "end_turn"
	StopMaxTokens    = "max_tokens"
	StopStopSequence = "stop_sequence"
	StopToolUse      = "tool_use"
	StopPauseTurn    = "pause_turn"
	StopRefusal      = "refusal"
)

// Source is the media source of image/document blocks.
type Source struct {
	Type      string // base64 | url
	MediaType string
	Data      string
	URL       string
	Extra     map[string]json.RawMessage
}

// ContentBlock is one element of message content.
type ContentBlock struct {
	Type      string
	Text      string
	Thinking  string
	Signature string
	// HasSignature forces the "signature" member even when empty: litegate's
	// converted thinking blocks always carry it ("" for a provider signature the
	// gateway cannot map).
	HasSignature bool
	ID           string
	Name         string
	Input        json.RawMessage
	ToolUseID    string
	Content      json.RawMessage // string | []ContentBlock
	IsError      bool
	HasError     bool
	Source       *Source
	// CacheControl and any other vendor field are preserved verbatim.
	Extra map[string]json.RawMessage
	Raw   json.RawMessage
}

// Message is one Anthropic message. Content is either a JSON string or an array
// of content blocks.
type Message struct {
	Role    string
	Content json.RawMessage
	Extra   map[string]json.RawMessage
}

// Tool is an Anthropic tool definition.
type Tool struct {
	Type        string // empty for client tools, e.g. web_search_20250305 for server tools
	Name        string
	Description string
	InputSchema json.RawMessage
	Extra       map[string]json.RawMessage
	Raw         json.RawMessage
}

// ToolChoice is the tool_choice object.
type ToolChoice struct {
	Type                   string
	Name                   string
	DisableParallelToolUse bool
	HasDisableParallel     bool
}

// Metadata is the metadata object.
type Metadata struct {
	UserID string
}

// Thinking is the extended thinking configuration.
type Thinking struct {
	Type         string
	BudgetTokens int
	HasBudget    bool
}

// MessagesRequest is a Messages API request body.
type MessagesRequest struct {
	Model         string
	System        json.RawMessage // string | []ContentBlock
	Messages      []Message
	MaxTokens     *int
	Temperature   *float64
	TopP          *float64
	TopK          *int
	StopSequences []string
	Stream        bool
	Tools         []Tool
	ToolChoice    *ToolChoice
	Metadata      *Metadata
	Thinking      *Thinking
	Extra         map[string]json.RawMessage
}

// Usage is the Anthropic usage object.
type Usage struct {
	InputTokens              int
	OutputTokens             int
	CacheReadInputTokens     int
	CacheCreationInputTokens int
	HasInput                 bool
	HasOutput                bool
	HasCacheRead             bool
	HasCacheCreation         bool
	Extra                    map[string]json.RawMessage
}

// MessageResponse is a Messages API response body.
type MessageResponse struct {
	ID           string
	Type         string
	Role         string
	Model        string
	Content      []ContentBlock
	StopReason   *string
	StopSequence *string
	Usage        *Usage
	Extra        map[string]json.RawMessage
}

// ---------------------------------------------------------------------------
// Decoding
// ---------------------------------------------------------------------------

// UnmarshalJSON decodes a Messages request.
func (r *MessagesRequest) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	var out MessagesRequest
	decodeString(raw, "model", &out.Model)
	decodeInt(raw, "max_tokens", &out.MaxTokens)
	decodeFloat(raw, "temperature", &out.Temperature)
	decodeFloat(raw, "top_p", &out.TopP)
	decodeInt(raw, "top_k", &out.TopK)
	decodeBool(raw, "stream", &out.Stream)
	out.System = raw["system"]
	if v, ok := raw["messages"]; ok && !isNull(v) {
		if err := json.Unmarshal(v, &out.Messages); err != nil {
			return err
		}
	}
	if v, ok := raw["stop_sequences"]; ok && !isNull(v) {
		if err := json.Unmarshal(v, &out.StopSequences); err != nil {
			return err
		}
	}
	if v, ok := raw["tools"]; ok && !isNull(v) {
		if err := json.Unmarshal(v, &out.Tools); err != nil {
			return err
		}
	}
	if v, ok := raw["tool_choice"]; ok && !isNull(v) {
		var tc ToolChoice
		if err := tc.UnmarshalJSON(v); err != nil {
			return err
		}
		out.ToolChoice = &tc
	}
	if v, ok := raw["metadata"]; ok && !isNull(v) {
		var md Metadata
		if err := md.UnmarshalJSON(v); err != nil {
			return err
		}
		out.Metadata = &md
	}
	if v, ok := raw["thinking"]; ok && !isNull(v) {
		var th Thinking
		if err := th.UnmarshalJSON(v); err != nil {
			return err
		}
		out.Thinking = &th
	}
	out.Extra = remaining(raw, "model", "system", "messages", "max_tokens", "temperature",
		"top_p", "top_k", "stop_sequences", "stream", "tools", "tool_choice", "metadata", "thinking")
	*r = out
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
	out.Content = raw["content"]
	out.Extra = remaining(raw, "role", "content")
	*m = out
	return nil
}

// UnmarshalJSON decodes a content block.
func (b *ContentBlock) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	var out ContentBlock
	out.Raw = append(out.Raw[:0], data...)
	decodeString(raw, "type", &out.Type)
	decodeString(raw, "text", &out.Text)
	decodeString(raw, "thinking", &out.Thinking)
	decodeString(raw, "signature", &out.Signature)
	decodeString(raw, "id", &out.ID)
	decodeString(raw, "name", &out.Name)
	decodeString(raw, "tool_use_id", &out.ToolUseID)
	out.Input = raw["input"]
	out.Content = raw["content"]
	if v, ok := raw["is_error"]; ok && !isNull(v) {
		out.HasError = true
		_ = json.Unmarshal(v, &out.IsError)
	}
	if v, ok := raw["source"]; ok && !isNull(v) {
		var src Source
		if err := src.UnmarshalJSON(v); err != nil {
			return err
		}
		out.Source = &src
	}
	out.Extra = remaining(raw, "type", "text", "thinking", "signature", "id", "name",
		"input", "tool_use_id", "content", "is_error", "source")
	*b = out
	return nil
}

// IsStringContent reports whether the block content is a JSON string.
func (b *ContentBlock) IsStringContent() bool {
	return len(b.Content) > 0 && b.Content[0] == '"'
}

// StringContent returns the block content when it is a JSON string.
func (b *ContentBlock) StringContent() (string, bool) {
	if !b.IsStringContent() {
		return "", false
	}
	var s string
	if json.Unmarshal(b.Content, &s) != nil {
		return "", false
	}
	return s, true
}

// Blocks decodes an array-valued block content (tool_result content).
func (b *ContentBlock) Blocks() []ContentBlock {
	if len(b.Content) == 0 || b.Content[0] != '[' {
		return nil
	}
	var blocks []ContentBlock
	if json.Unmarshal(b.Content, &blocks) != nil {
		return nil
	}
	return blocks
}

// UnmarshalJSON decodes a media source.
func (s *Source) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	var out Source
	decodeString(raw, "type", &out.Type)
	decodeString(raw, "media_type", &out.MediaType)
	decodeString(raw, "data", &out.Data)
	decodeString(raw, "url", &out.URL)
	out.Extra = remaining(raw, "type", "media_type", "data", "url")
	*s = out
	return nil
}

// UnmarshalJSON decodes a tool definition.
func (t *Tool) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	var out Tool
	out.Raw = append(out.Raw[:0], data...)
	decodeString(raw, "type", &out.Type)
	decodeString(raw, "name", &out.Name)
	decodeString(raw, "description", &out.Description)
	out.InputSchema = raw["input_schema"]
	out.Extra = remaining(raw, "type", "name", "description", "input_schema")
	*t = out
	return nil
}

// UnmarshalJSON decodes a tool_choice object.
func (t *ToolChoice) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	t.Type, t.Name = "", ""
	t.DisableParallelToolUse, t.HasDisableParallel = false, false
	decodeString(raw, "type", &t.Type)
	decodeString(raw, "name", &t.Name)
	if v, ok := raw["disable_parallel_tool_use"]; ok && !isNull(v) {
		t.HasDisableParallel = true
		_ = json.Unmarshal(v, &t.DisableParallelToolUse)
	}
	return nil
}

// UnmarshalJSON decodes a metadata object.
func (m *Metadata) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	m.UserID = ""
	decodeString(raw, "user_id", &m.UserID)
	return nil
}

// UnmarshalJSON decodes a thinking configuration.
func (t *Thinking) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	t.Type, t.BudgetTokens, t.HasBudget = "", 0, false
	decodeString(raw, "type", &t.Type)
	if n, ok := getInt(raw, "budget_tokens"); ok {
		t.BudgetTokens, t.HasBudget = n, true
	}
	return nil
}

// UnmarshalJSON decodes a usage object.
func (u *Usage) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	var out Usage
	out.InputTokens, out.HasInput = getInt(raw, "input_tokens")
	out.OutputTokens, out.HasOutput = getInt(raw, "output_tokens")
	out.CacheReadInputTokens, out.HasCacheRead = getInt(raw, "cache_read_input_tokens")
	out.CacheCreationInputTokens, out.HasCacheCreation = getInt(raw, "cache_creation_input_tokens")
	out.Extra = remaining(raw, "input_tokens", "output_tokens",
		"cache_read_input_tokens", "cache_creation_input_tokens")
	*u = out
	return nil
}

// UnmarshalJSON decodes a Messages response.
func (r *MessageResponse) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	var out MessageResponse
	decodeString(raw, "id", &out.ID)
	decodeString(raw, "type", &out.Type)
	decodeString(raw, "role", &out.Role)
	decodeString(raw, "model", &out.Model)
	out.StopReason = decodeStringPtr(raw["stop_reason"])
	out.StopSequence = decodeStringPtr(raw["stop_sequence"])
	if v, ok := raw["content"]; ok && !isNull(v) {
		if err := json.Unmarshal(v, &out.Content); err != nil {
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
	out.Extra = remaining(raw, "id", "type", "role", "model", "content", "stop_reason", "stop_sequence", "usage")
	*r = out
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
		n, ok := m.Val.Int()
		if !ok {
			continue
		}
		if n < 0 {
			continue
		}
		switch m.Key {
		case "input_tokens":
			u.InputTokens, u.HasInput = int(n), true
		case "output_tokens":
			u.OutputTokens, u.HasOutput = int(n), true
		case "cache_read_input_tokens":
			u.CacheReadInputTokens, u.HasCacheRead = int(n), true
		case "cache_creation_input_tokens":
			u.CacheCreationInputTokens, u.HasCacheCreation = int(n), true
		}
	}
	return &u
}

// ---------------------------------------------------------------------------
// Encoding
// ---------------------------------------------------------------------------

// EncodeTo writes a content block. Order depends on the block type and follows
// the Anthropic documentation; unknown fields are appended sorted.
func (b *ContentBlock) EncodeTo(w *jsonx.Writer) {
	switch b.Type {
	case BlockText, BlockThinking, BlockToolUse, BlockToolResult, BlockImage, BlockDocument:
	default:
		// Unknown block type (redacted_thinking, server tool blocks, ...):
		// re-emit the source bytes untouched.
		if b.Raw != nil {
			w.Raw(b.Raw)
			return
		}
	}
	w.BeginObject()
	w.KeyStr("type", b.Type)
	switch b.Type {
	case BlockText:
		w.KeyStr("text", b.Text)
	case BlockThinking:
		w.KeyStr("thinking", b.Thinking)
		if b.HasSignature || b.Signature != "" {
			w.KeyStr("signature", b.Signature)
		}
	case BlockToolUse:
		w.KeyStr("id", b.ID)
		w.KeyStr("name", b.Name)
		if b.Input != nil {
			w.KeyRaw("input", b.Input)
		} else {
			w.Key("input").BeginObject().EndObject()
		}
	case BlockToolResult:
		w.KeyStr("tool_use_id", b.ToolUseID)
		if b.Content != nil {
			w.KeyRaw("content", b.Content)
		}
		if b.HasError {
			w.KeyBool("is_error", b.IsError)
		}
	case BlockImage, BlockDocument:
		if b.Source != nil {
			w.Key("source")
			b.Source.EncodeTo(w)
		}
	}
	writeExtra(w, b.Extra)
	w.EndObject()
}

// EncodeTo writes a media source.
func (s *Source) EncodeTo(w *jsonx.Writer) {
	w.BeginObject()
	w.KeyStr("type", s.Type)
	switch s.Type {
	case "base64":
		w.KeyStr("media_type", s.MediaType)
		w.KeyStr("data", s.Data)
	case "url":
		w.KeyStr("url", s.URL)
	}
	writeExtra(w, s.Extra)
	w.EndObject()
}

// EncodeTo writes the usage object (all four counters, like
// lg_usage:to_anthropic/1).
func (u *Usage) EncodeTo(w *jsonx.Writer) {
	w.BeginObject()
	w.KeyInt("input_tokens", int64(u.InputTokens))
	w.KeyInt("output_tokens", int64(u.OutputTokens))
	w.KeyInt("cache_read_input_tokens", int64(u.CacheReadInputTokens))
	w.KeyInt("cache_creation_input_tokens", int64(u.CacheCreationInputTokens))
	writeExtra(w, u.Extra)
	w.EndObject()
}

// EncodeTo writes a Messages response. Order: id, type, role, model, content,
// stop_reason, stop_sequence, usage.
func (r *MessageResponse) EncodeTo(w *jsonx.Writer) {
	w.BeginObject()
	w.KeyStr("id", r.ID)
	typ := r.Type
	if typ == "" {
		typ = "message"
	}
	w.KeyStr("type", typ)
	role := r.Role
	if role == "" {
		role = "assistant"
	}
	w.KeyStr("role", role)
	w.KeyStr("model", r.Model)
	w.Key("content").BeginArray()
	for i := range r.Content {
		r.Content[i].EncodeTo(w)
	}
	w.EndArray()
	w.Key("stop_reason")
	if r.StopReason == nil {
		w.Null()
	} else {
		w.Str(*r.StopReason)
	}
	w.Key("stop_sequence")
	if r.StopSequence == nil {
		w.Null()
	} else {
		w.Str(*r.StopSequence)
	}
	if r.Usage != nil {
		w.Key("usage")
		r.Usage.EncodeTo(w)
	}
	writeExtra(w, r.Extra)
	w.EndObject()
}

// EncodeTo writes a Messages request. Order: model, system, messages,
// max_tokens, temperature, top_p, top_k, stop_sequences, stream, tools,
// tool_choice, metadata, thinking.
func (r *MessagesRequest) EncodeTo(w *jsonx.Writer) {
	w.BeginObject()
	if r.Model != "" {
		w.KeyStr("model", r.Model)
	}
	if r.System != nil && !isNull(r.System) {
		w.KeyRaw("system", r.System)
	}
	w.Key("messages").BeginArray()
	for i := range r.Messages {
		w.BeginObject()
		w.KeyStr("role", r.Messages[i].Role)
		if r.Messages[i].Content != nil {
			w.KeyRaw("content", r.Messages[i].Content)
		}
		writeExtra(w, r.Messages[i].Extra)
		w.EndObject()
	}
	w.EndArray()
	if r.MaxTokens != nil {
		w.KeyInt("max_tokens", int64(*r.MaxTokens))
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
	if len(r.StopSequences) > 0 {
		w.Key("stop_sequences").BeginArray()
		for _, s := range r.StopSequences {
			w.Str(s)
		}
		w.EndArray()
	}
	if r.Stream {
		w.KeyBool("stream", true)
	}
	if len(r.Tools) > 0 {
		w.Key("tools").BeginArray()
		for i := range r.Tools {
			t := &r.Tools[i]
			w.BeginObject()
			if t.Type != "" {
				w.KeyStr("type", t.Type)
			}
			w.KeyStr("name", t.Name)
			if t.Description != "" {
				w.KeyStr("description", t.Description)
			}
			if t.InputSchema != nil {
				w.KeyRaw("input_schema", t.InputSchema)
			}
			writeExtra(w, t.Extra)
			w.EndObject()
		}
		w.EndArray()
	}
	if r.ToolChoice != nil {
		w.Key("tool_choice").BeginObject()
		w.KeyStr("type", r.ToolChoice.Type)
		if r.ToolChoice.Name != "" {
			w.KeyStr("name", r.ToolChoice.Name)
		}
		if r.ToolChoice.HasDisableParallel {
			w.KeyBool("disable_parallel_tool_use", r.ToolChoice.DisableParallelToolUse)
		}
		w.EndObject()
	}
	if r.Metadata != nil {
		w.Key("metadata").BeginObject()
		if r.Metadata.UserID != "" {
			w.KeyStr("user_id", r.Metadata.UserID)
		}
		w.EndObject()
	}
	if r.Thinking != nil {
		w.Key("thinking").BeginObject()
		w.KeyStr("type", r.Thinking.Type)
		if r.Thinking.HasBudget {
			w.KeyInt("budget_tokens", int64(r.Thinking.BudgetTokens))
		}
		w.EndObject()
	}
	writeExtra(w, r.Extra)
	w.EndObject()
}

// EncodeEvent builds one Anthropic SSE frame: "event: <name>\ndata: {...}\n\n"
// where the payload starts with "type": "<name>", matching lg_stream.
func EncodeEvent(name string, body func(w *jsonx.Writer)) []byte {
	w := jsonx.NewWriter()
	w.BeginObject()
	w.KeyStr("type", name)
	if body != nil {
		body(w)
	}
	w.EndObject()
	return sse.EncodeEvent(name, w.Bytes())
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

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

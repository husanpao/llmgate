// Package stream implements litegate's streaming state machine (Erlang module
// lg_stream): one SSE event in, client-format frames out, plus the accumulated
// result used for accounting.
//
// The four supported combinations are:
//
//	openai    -> openai     forward the original frame (optionally dropping the
//	                        gateway-injected usage chunk)
//	anthropic -> anthropic  forward the original frame; a leading "ping" before
//	                        message_start is dropped because some clients require
//	                        message_start to be the first event
//	anthropic -> openai     message_start / content_block_* / message_delta
//	                        become chat.completion.chunk frames
//	openai    -> anthropic  chunks become message_start / content_block_* /
//	                        message_delta / message_stop events
//
// Same-protocol frames are never re-encoded, so event names, key order and
// unknown fields stay byte-identical to the upstream. Cross-protocol frames are
// synthesized with key-sorted objects, matching Erlang's json:encode. Both halves
// are pinned by live_capture_test.go against traffic captured from a running
// gateway.
//
// Upstream failures that happen before the stream opens never reach this
// package: the live gateway answers them as JSON with the upstream status and no
// SSE body (captured in testdata/live/anthropic_upstream_400.json), so no
// message_start is emitted. Only error events that arrive inside the stream are
// converted here; that path is derived from lg_stream and still needs an upstream
// that emits "event: error" to be verified end to end.
//
// Not implemented in this package (deliberately, they are routing policy rather
// than protocol compatibility): repetition (loop) detection, reasoning runaway
// guard, think-tag splitting, structured-output rewriting and the Responses API
// projection. The states they need (output started, accumulated text) are
// exposed so they can be layered on without changing this code.
package stream

import (
	"encoding/json"
	"strconv"
	"time"

	"github.com/husanpao/llmgate/internal/protocol/anthropic"
	"github.com/husanpao/llmgate/internal/protocol/convert"
	"github.com/husanpao/llmgate/internal/protocol/internal/jsonx"
	"github.com/husanpao/llmgate/internal/protocol/openai"
	"github.com/husanpao/llmgate/internal/protocol/sse"
	"github.com/husanpao/llmgate/internal/protocol/usage"
)

// Format is the wire protocol of one side of the stream.
type Format uint8

const (
	// OpenAI is the Chat Completions SSE format.
	OpenAI Format = iota
	// Anthropic is the Messages SSE format.
	Anthropic
)

// Options configures a Stream.
type Options struct {
	Client   Format
	Upstream Format
	// IncludeUsage asks for the extra OpenAI usage chunk at the end
	// (stream_options.include_usage came from the client).
	IncludeUsage bool
	// StripUsage drops a usage-only chunk coming from the upstream. It is set
	// when the gateway injected that chunk itself for billing.
	StripUsage bool
	// MapOutput makes an OpenAI client emit chunk JSON objects instead of SSE
	// frames (used by the Responses API projection). [DONE] is not emitted.
	MapOutput bool
	// Created overrides the chunk "created" timestamp (unix seconds). 0 means
	// time.Now().
	Created int64
}

// Result is the accumulated outcome of one stream.
type Result struct {
	Usage        usage.Usage
	Text         string
	FinishReason string // "" means null (the upstream never sent a finish reason)
	HasFinish    bool
	Model        string
	ID           string
	// Error is the raw "error" object of the last error event, if any.
	Error json.RawMessage
}

// Event is one already-decoded upstream event for FeedEvent.
type Event struct {
	// Raw is the SSE frame to forward for same-protocol clients. Nil means the
	// event was rewritten and must be re-encoded from Doc.
	Raw     []byte
	Name    string
	HasName bool
	Doc     *jsonx.Value
}

type blockKind uint8

const (
	blockNone blockKind = iota
	blockText
	blockThinking
	blockTool
)

// Stream is the state machine. It is not safe for concurrent use.
type Stream struct {
	client     Format
	upstream   Format
	includeUse bool
	stripUse   bool
	outMap     bool

	id      string
	model   string
	created int64

	text      []byte
	output    bool
	finish    string
	hasFinish bool
	usageOA   *openai.Usage
	usageAN   *anthropic.Usage
	errRaw    json.RawMessage

	// anthropic -> openai: content block index -> OpenAI tool_calls index
	toolIdx map[int64]int

	// openai -> anthropic: currently open block and next block index
	started   bool
	block     blockKind
	blockTool int64
	nextBlock int
}

// New creates a stream state machine.
func New(opts Options) *Stream {
	created := opts.Created
	if created == 0 {
		created = time.Now().Unix()
	}
	return &Stream{
		client:     opts.Client,
		upstream:   opts.Upstream,
		includeUse: opts.IncludeUsage,
		stripUse:   opts.StripUsage,
		outMap:     opts.MapOutput,
		created:    created,
		toolIdx:    make(map[int64]int, 2),
	}
}

// Feed parses one SSE event and returns the frames to write to the client.
func (s *Stream) Feed(ev sse.Event) [][]byte {
	if !ev.HasData || ev.IsDone() {
		return nil
	}
	doc, err := jsonx.Parse(ev.Data)
	if err != nil {
		return nil
	}
	return s.FeedEvent(Event{Raw: ev.Raw, Name: ev.Name, HasName: ev.HasName, Doc: &doc})
}

// FeedEvent processes one already-decoded event.
func (s *Stream) FeedEvent(ev Event) [][]byte {
	if ev.Doc == nil || ev.Doc.Kind != jsonx.Object {
		return nil
	}
	if s.upstream == OpenAI && s.client == OpenAI {
		return s.handleOA(ev)
	}
	if s.upstream == Anthropic && s.client == Anthropic {
		return s.handleAA(ev)
	}
	if s.upstream == Anthropic {
		return s.handleAO(ev)
	}
	return s.handleOAtoAN(ev)
}

// Finish closes the stream and returns the remaining frames plus the result.
func (s *Stream) Finish() ([][]byte, Result) {
	switch {
	case s.client == OpenAI && s.upstream == OpenAI:
		return s.done(), s.result()
	case s.client == Anthropic && s.upstream == Anthropic:
		return nil, s.result()
	case s.client == OpenAI && s.upstream == Anthropic:
		var frames [][]byte
		if s.includeUse {
			frames = append(frames, s.frame(s.usageChunk()))
		}
		return append(frames, s.done()...), s.result()
	default:
		// openai upstream -> anthropic client
		frames := s.ensureStarted()
		frames = append(frames, s.closeBlock()...)
		st := s.finish
		var finishArg *string
		if s.hasFinish {
			finishArg = &st
		}
		frames = append(frames, s.anthropicEvent("message_delta", func(w *jsonx.Writer) {
			w.Key("delta").BeginObject()
			w.Key("stop_reason")
			if mapped := convert.FinishO2A(finishArg); mapped == nil {
				w.Null()
			} else {
				w.Str(*mapped)
			}
			w.KeyNull("stop_sequence")
			w.EndObject()
			w.Key("usage")
			usage.ToAnthropic(s.usage()).EncodeTo(w)
		}))
		frames = append(frames, s.anthropicEvent("message_stop", nil))
		return frames, s.result()
	}
}

// OutputStarted reports whether any real output (text, reasoning or a tool call)
// has been produced. Used for TTFT; a role-only first chunk does not count.
func (s *Stream) OutputStarted() bool { return s.output }

// Result returns the accumulated result without closing the stream.
func (s *Stream) Result() Result { return s.result() }

// ---------------------------------------------------------------------------
// openai -> openai
// ---------------------------------------------------------------------------

func (s *Stream) handleOA(ev Event) [][]byte {
	s.accOpenAI(ev.Doc)
	// A usage-only chunk {choices: [], usage: {...}} was injected by the gateway
	// for billing and must not reach a client that did not ask for usage.
	if s.stripUse {
		if choices, ok := ev.Doc.Get("choices"); ok && choices.Kind == jsonx.Array && len(choices.Arr) == 0 {
			if u, ok := ev.Doc.Get("usage"); ok && u.Kind == jsonx.Object {
				return nil
			}
		}
	}
	if s.outMap {
		return [][]byte{append([]byte(nil), ev.Doc.Raw...)}
	}
	return [][]byte{s.rawFrame(ev)}
}

// ---------------------------------------------------------------------------
// anthropic -> anthropic
// ---------------------------------------------------------------------------

func (s *Stream) handleAA(ev Event) [][]byte {
	typ, _ := ev.Doc.Get("type")
	eventType := typ.StringVal()
	// A ping before message_start is dropped (observed on Bailian's Anthropic
	// endpoint; official clients expect message_start to come first).
	if eventType == "ping" && !s.started {
		return nil
	}
	if eventType == "message_start" {
		s.started = true
	}
	s.accAnthropic(ev.Doc)
	return [][]byte{s.rawFrame(ev)}
}

// ---------------------------------------------------------------------------
// anthropic -> openai
// ---------------------------------------------------------------------------

func (s *Stream) handleAO(ev Event) [][]byte {
	typ, _ := ev.Doc.Get("type")
	switch typ.StringVal() {
	case "message_start":
		s.accAnthropic(ev.Doc)
		return [][]byte{s.frame(s.deltaChunk(func(w *jsonx.Writer) {
			w.KeyStr("role", openai.RoleAssistant)
			w.KeyStr("content", "")
		}))}
	case "content_block_start":
		cb, ok := ev.Doc.Get("content_block")
		if !ok || cb.Kind != jsonx.Object {
			return nil
		}
		if t, _ := cb.Get("type"); t.StringVal() != anthropic.BlockToolUse {
			return nil
		}
		idx, _ := ev.Doc.Get("index")
		blockIdx, _ := idx.Int()
		n := len(s.toolIdx)
		s.toolIdx[blockIdx] = n
		id := str(cb, "id")
		name := str(cb, "name")
		return [][]byte{s.frame(s.deltaChunk(func(w *jsonx.Writer) {
			w.Key("tool_calls").BeginArray().BeginObject()
			w.KeyInt("index", int64(n))
			w.KeyStr("id", id)
			w.KeyStr("type", "function")
			w.Key("function").BeginObject()
			w.KeyStr("name", name)
			w.KeyStr("arguments", "")
			w.EndObject()
			w.EndObject().EndArray()
		}))}
	case "content_block_delta":
		s.accAnthropic(ev.Doc)
		d, ok := ev.Doc.Get("delta")
		if !ok || d.Kind != jsonx.Object {
			return nil
		}
		dt, _ := d.Get("type")
		idxVal, _ := ev.Doc.Get("index")
		blockIdx, _ := idxVal.Int()
		switch dt.StringVal() {
		case "text_delta":
			t, _ := d.Get("text")
			return [][]byte{s.frame(s.deltaChunk(func(w *jsonx.Writer) {
				w.KeyStr("content", t.StringVal())
			}))}
		case "thinking_delta":
			t, _ := d.Get("thinking")
			return [][]byte{s.frame(s.deltaChunk(func(w *jsonx.Writer) {
				w.KeyStr("reasoning_content", t.StringVal())
			}))}
		case "input_json_delta":
			n, ok := s.toolIdx[blockIdx]
			if !ok {
				return nil
			}
			p, _ := d.Get("partial_json")
			return [][]byte{s.frame(s.deltaChunk(func(w *jsonx.Writer) {
				w.Key("tool_calls").BeginArray().BeginObject()
				w.KeyInt("index", int64(n))
				w.Key("function").BeginObject()
				w.KeyStr("arguments", p.StringVal())
				w.EndObject()
				w.EndObject().EndArray()
			}))}
		default:
			return nil
		}
	case "message_delta":
		s.accAnthropic(ev.Doc)
		reason := s.finish
		return [][]byte{s.frame(s.finishChunk(convert.FinishA2O(finishPtr(s.hasFinish, reason))))}
	case "error":
		errObj, ok := ev.Doc.Get("error")
		if !ok {
			return nil
		}
		s.errRaw = append(json.RawMessage(nil), errObj.Raw...)
		// litegate decodes the upstream error object and re-encodes it, so its
		// members come out key-sorted; keep the values (and unknown fields) as
		// they are.
		body, ok := jsonx.Compact(errObj.Raw)
		if !ok {
			body = errObj.Raw
		}
		payload := jsonx.Encode(func(w *jsonx.Writer) {
			w.BeginObject()
			w.Key("error").Raw(body)
			w.EndObject()
		})
		return [][]byte{s.frame(payload)}
	default:
		return nil
	}
}

// ---------------------------------------------------------------------------
// openai -> anthropic
// ---------------------------------------------------------------------------

func (s *Stream) handleOAtoAN(ev Event) [][]byte {
	if e, ok := ev.Doc.Get("error"); ok && e.Kind == jsonx.Object {
		msg := str(e, "message")
		if msg == "" {
			msg = "upstream error"
		}
		s.errRaw = append(json.RawMessage(nil), e.Raw...)
		return [][]byte{s.anthropicEvent("error", func(w *jsonx.Writer) {
			w.Key("error").BeginObject()
			w.KeyStr("type", "api_error")
			w.KeyStr("message", msg)
			w.EndObject()
		})}
	}

	s.accOpenAI(ev.Doc)
	frames := s.ensureStarted()
	var delta *jsonx.Value
	if choices, ok := ev.Doc.Get("choices"); ok && choices.Kind == jsonx.Array && len(choices.Arr) > 0 {
		if d, ok := choices.Arr[0].Get("delta"); ok && d.Kind == jsonx.Object {
			delta = d
		}
	}
	if delta == nil {
		return frames
	}
	return append(frames, s.o2aDelta(delta)...)
}

func (s *Stream) o2aDelta(d *jsonx.Value) [][]byte {
	var frames [][]byte
	if r, ok := d.Get("reasoning_content"); ok && r.Kind == jsonx.String && r.Str != "" {
		frames = append(frames, s.blockDelta(blockThinking, func(w *jsonx.Writer) {
			w.KeyStr("type", "thinking_delta")
			w.KeyStr("thinking", r.Str)
		})...)
	}
	if c, ok := d.Get("content"); ok && c.Kind == jsonx.String && c.Str != "" {
		frames = append(frames, s.blockDelta(blockText, func(w *jsonx.Writer) {
			w.KeyStr("type", "text_delta")
			w.KeyStr("text", c.Str)
		})...)
	}
	if calls, ok := d.Get("tool_calls"); ok && calls.Kind == jsonx.Array {
		for i := range calls.Arr {
			frames = append(frames, s.o2aTool(&calls.Arr[i])...)
		}
	}
	return frames
}

func (s *Stream) o2aTool(tc *jsonx.Value) [][]byte {
	if tc.Kind != jsonx.Object {
		return nil
	}
	var idx int64
	if v, ok := tc.Get("index"); ok {
		if n, ok := v.Int(); ok {
			idx = n
		}
	}
	fn, _ := tc.Get("function")
	var open [][]byte
	if !(s.block == blockTool && s.blockTool == idx) {
		id := str(tc, "id")
		if id == "" {
			id = "toolu_" + strconv.FormatInt(idx, 10)
		}
		name := ""
		if fn != nil {
			name = str(fn, "name")
		}
		open = s.openBlock(blockTool, idx, func(w *jsonx.Writer) {
			w.KeyStr("type", anthropic.BlockToolUse)
			w.KeyStr("id", id)
			w.KeyStr("name", name)
			w.Key("input").BeginObject().EndObject()
		})
	}
	args := ""
	if fn != nil {
		if a, ok := fn.Get("arguments"); ok && a.Kind == jsonx.String {
			args = a.Str
		}
	}
	if args == "" {
		return open
	}
	idxOut := s.nextBlock - 1
	return append(open, s.anthropicEvent("content_block_delta", func(w *jsonx.Writer) {
		w.KeyInt("index", int64(idxOut))
		w.Key("delta").BeginObject()
		w.KeyStr("type", "input_json_delta")
		w.KeyStr("partial_json", args)
		w.EndObject()
	}))
}

// blockDelta writes a text/thinking delta, opening (and closing the previous)
// content block if the kind changed.
func (s *Stream) blockDelta(kind blockKind, body func(w *jsonx.Writer)) [][]byte {
	if s.block == kind {
		idx := s.nextBlock - 1
		return [][]byte{s.anthropicEvent("content_block_delta", func(w *jsonx.Writer) {
			w.KeyInt("index", int64(idx))
			w.Key("delta")
			w.BeginObject()
			body(w)
			w.EndObject()
		})}
	}
	open := s.openBlock(kind, 0, func(w *jsonx.Writer) {
		switch kind {
		case blockText:
			w.KeyStr("type", anthropic.BlockText)
			w.KeyStr("text", "")
		case blockThinking:
			w.KeyStr("type", anthropic.BlockThinking)
			w.KeyStr("thinking", "")
		}
	})
	idx := s.nextBlock - 1
	return append(open, s.anthropicEvent("content_block_delta", func(w *jsonx.Writer) {
		w.KeyInt("index", int64(idx))
		w.Key("delta")
		w.BeginObject()
		body(w)
		w.EndObject()
	}))
}

// openBlock closes the current block and starts a new one, returning the
// content_block_stop (if any) followed by the content_block_start.
func (s *Stream) openBlock(kind blockKind, toolIdx int64, blockBody func(w *jsonx.Writer)) [][]byte {
	frames := s.closeBlock()
	idx := s.nextBlock
	s.block = kind
	s.blockTool = toolIdx
	s.nextBlock = idx + 1
	frames = append(frames, s.anthropicEvent("content_block_start", func(w *jsonx.Writer) {
		w.KeyInt("index", int64(idx))
		w.Key("content_block")
		w.BeginObject()
		blockBody(w)
		w.EndObject()
	}))
	return frames
}

// closeBlock closes the open content block, if any.
func (s *Stream) closeBlock() [][]byte {
	if s.block == blockNone {
		return nil
	}
	idx := s.nextBlock - 1
	s.block = blockNone
	return [][]byte{s.anthropicEvent("content_block_stop", func(w *jsonx.Writer) {
		w.KeyInt("index", int64(idx))
	})}
}

// ensureStarted emits message_start once, before the first translated chunk.
func (s *Stream) ensureStarted() [][]byte {
	if s.started {
		return nil
	}
	s.started = true
	return [][]byte{s.anthropicEvent("message_start", func(w *jsonx.Writer) {
		w.Key("message").BeginObject()
		w.KeyStr("id", s.id)
		w.KeyStr("type", "message")
		w.KeyStr("role", openai.RoleAssistant)
		w.KeyStr("model", s.model)
		w.Key("content").BeginArray().EndArray()
		w.KeyNull("stop_reason")
		w.KeyNull("stop_sequence")
		w.Key("usage").BeginObject()
		w.KeyInt("input_tokens", 0)
		w.KeyInt("output_tokens", 0)
		w.EndObject()
		w.EndObject()
	})}
}

// ---------------------------------------------------------------------------
// Accumulation
// ---------------------------------------------------------------------------

func (s *Stream) accOpenAI(doc *jsonx.Value) {
	if s.id == "" {
		s.id = str(doc, "id")
	}
	if s.model == "" {
		s.model = str(doc, "model")
	}
	if u, ok := doc.Get("usage"); ok && u.Kind == jsonx.Object {
		s.usageOA = openai.DecodeUsage(u)
	}
	choices, ok := doc.Get("choices")
	if !ok || choices.Kind != jsonx.Array || len(choices.Arr) == 0 {
		return
	}
	choice := &choices.Arr[0]
	if choice.Kind != jsonx.Object {
		return
	}
	delta, _ := choice.Get("delta")
	if delta != nil && delta.Kind == jsonx.Object {
		if c, ok := delta.Get("content"); ok && c.Kind == jsonx.String {
			s.text = append(s.text, c.Str...)
		}
		if tc, ok := delta.Get("tool_calls"); ok && tc.Kind == jsonx.Array && len(tc.Arr) > 0 {
			s.output = true
		}
		if deltaHasOutput(delta) {
			s.output = true
		}
	}
	if f, ok := choice.Get("finish_reason"); ok && f.Kind == jsonx.String {
		s.finish = f.Str
		s.hasFinish = true
	}
}

func deltaHasOutput(d *jsonx.Value) bool {
	for _, key := range [...]string{"content", "reasoning_content", "tool_calls"} {
		v, ok := d.Get(key)
		if !ok {
			continue
		}
		switch v.Kind {
		case jsonx.String:
			if v.Str != "" {
				return true
			}
		case jsonx.Array:
			if len(v.Arr) > 0 {
				return true
			}
		}
	}
	return false
}

func (s *Stream) accAnthropic(doc *jsonx.Value) {
	typ, _ := doc.Get("type")
	switch typ.StringVal() {
	case "message_start":
		if msg, ok := doc.Get("message"); ok && msg.Kind == jsonx.Object {
			s.id = str(msg, "id")
			s.model = str(msg, "model")
			if u, ok := msg.Get("usage"); ok && u.Kind == jsonx.Object {
				s.usageAN = usage.MergeAnthropic(s.usageAN, anthropic.DecodeUsage(u))
			}
		}
	case "content_block_delta":
		d, ok := doc.Get("delta")
		if !ok || d.Kind != jsonx.Object {
			return
		}
		dt, _ := d.Get("type")
		switch dt.StringVal() {
		case "text_delta":
			if t, ok := d.Get("text"); ok && t.Kind == jsonx.String {
				s.text = append(s.text, t.Str...)
				if t.Str != "" {
					s.output = true
				}
			}
		case "thinking_delta", "input_json_delta":
			s.output = true
		default:
			// signature_delta and anything else also count as first output.
			s.output = true
		}
	case "message_delta":
		if d, ok := doc.Get("delta"); ok && d.Kind == jsonx.Object {
			if r, ok := d.Get("stop_reason"); ok && r.Kind == jsonx.String {
				s.finish = r.Str
				s.hasFinish = true
			}
		}
		if u, ok := doc.Get("usage"); ok && u.Kind == jsonx.Object {
			s.usageAN = usage.MergeAnthropic(s.usageAN, anthropic.DecodeUsage(u))
		}
	case "error":
		if e, ok := doc.Get("error"); ok && e.Kind == jsonx.Object {
			s.errRaw = append(json.RawMessage(nil), e.Raw...)
		}
	}
}

func (s *Stream) usage() usage.Usage {
	if s.upstream == OpenAI {
		return usage.FromOpenAI(s.usageOA)
	}
	return usage.FromAnthropic(s.usageAN)
}

func (s *Stream) result() Result {
	return Result{
		Usage:        s.usage(),
		Text:         string(s.text),
		FinishReason: s.finish,
		HasFinish:    s.hasFinish,
		Model:        s.model,
		ID:           s.id,
		Error:        s.errRaw,
	}
}

// ---------------------------------------------------------------------------
// Frames
// ---------------------------------------------------------------------------

// done returns the terminator frames: [DONE] for frame output, nothing for map
// output.
func (s *Stream) done() [][]byte {
	if s.outMap {
		return nil
	}
	return [][]byte{sse.Done()}
}

// frame wraps an OpenAI payload as an SSE data frame, or passes it through when
// the caller asked for chunk objects.
func (s *Stream) frame(payload []byte) []byte {
	if s.outMap {
		return payload
	}
	return sse.Encode(payload)
}

// rawFrame returns the frame to forward for same-protocol traffic. A nil Raw
// means the event was rewritten, so it is re-encoded here.
func (s *Stream) rawFrame(ev Event) []byte {
	if ev.Raw != nil {
		return ev.Raw
	}
	if ev.HasName && s.upstream == Anthropic {
		return sse.EncodeEvent(ev.Name, ev.Doc.Raw)
	}
	return sse.Encode(ev.Doc.Raw)
}

// encodeChunk writes the common chunk envelope in the canonical order
// id, object, created, model, then body (choices and/or usage).
func (s *Stream) encodeChunk(body func(w *jsonx.Writer)) []byte {
	return jsonx.Encode(func(w *jsonx.Writer) {
		w.BeginObject()
		w.KeyStr("id", s.id)
		w.KeyStr("object", "chat.completion.chunk")
		w.KeyInt("created", s.created)
		w.KeyStr("model", s.model)
		body(w)
		w.EndObject()
	})
}

// deltaChunk builds choices[0] = {index, delta, finish_reason: null}.
func (s *Stream) deltaChunk(delta func(w *jsonx.Writer)) []byte {
	return s.encodeChunk(func(w *jsonx.Writer) {
		w.Key("choices").BeginArray().BeginObject()
		w.KeyInt("index", 0)
		w.Key("delta").BeginObject()
		delta(w)
		w.EndObject()
		w.KeyNull("finish_reason")
		w.EndObject().EndArray()
	})
}

// finishChunk builds choices[0] = {index, delta: {}, finish_reason}.
func (s *Stream) finishChunk(reason *string) []byte {
	return s.encodeChunk(func(w *jsonx.Writer) {
		w.Key("choices").BeginArray().BeginObject()
		w.KeyInt("index", 0)
		w.Key("delta").BeginObject().EndObject()
		w.Key("finish_reason")
		if reason == nil {
			w.Null()
		} else {
			w.Str(*reason)
		}
		w.EndObject().EndArray()
	})
}

// usageChunk builds choices: [] plus the usage object.
func (s *Stream) usageChunk() []byte {
	u := usage.ToOpenAI(s.usage())
	return s.encodeChunk(func(w *jsonx.Writer) {
		w.Key("choices").BeginArray().EndArray()
		w.Key("usage")
		u.EncodeTo(w)
	})
}

// anthropicEvent builds one Anthropic SSE frame with "type" as the first field.
func (s *Stream) anthropicEvent(name string, body func(w *jsonx.Writer)) []byte {
	return anthropic.EncodeEvent(name, body)
}

// ---------------------------------------------------------------------------
// Small helpers
// ---------------------------------------------------------------------------

func str(v *jsonx.Value, key string) string {
	if v == nil {
		return ""
	}
	m, ok := v.Get(key)
	if !ok {
		return ""
	}
	return m.StringVal()
}

func finishPtr(has bool, s string) *string {
	if !has {
		return nil
	}
	return &s
}

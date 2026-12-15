package gateway

import (
	"encoding/json"
	"strings"

	"github.com/husanpao/llmgate/internal/protocol/sse"
)

// nativeResponses accumulates a passthrough Responses stream (the upstream
// served /responses itself): events are forwarded verbatim, but usage and the
// final text still need to be recorded.
type nativeResponses struct {
	text         strings.Builder
	usage        Usage
	finishReason string
	hasOutput    bool
}

func (n *nativeResponses) outputStarted() bool { return n.hasOutput }

func (n *nativeResponses) feed(ev sse.Event) {
	if !ev.HasData {
		return
	}
	obj, ok := decodeObject(ev.Data)
	if !ok {
		return
	}
	switch obj["type"] {
	case "response.output_text.delta":
		if delta, ok := obj["delta"].(string); ok && delta != "" {
			n.text.WriteString(delta)
			n.hasOutput = true
		}
	case "response.completed", "response.incomplete":
		if resp, ok := obj["response"].(map[string]any); ok {
			n.usage = responsesUsage(resp)
			if model, ok := resp["model"].(string); ok {
				_ = model
			}
			if status, ok := resp["status"].(string); ok && status == "incomplete" {
				n.finishReason = "length"
			} else {
				n.finishReason = "stop"
			}
			if text := responseText(shapeResponses, mustEncode(resp)); text != "" {
				n.text.Reset()
				n.text.WriteString(text)
			}
		}
	}
}

// respStream projects Chat Completions chunks onto Responses API events
// (lg_resp_stream, converted mode).
type respStream struct {
	id    string
	req   map[string]any
	model string
	seq   int

	started bool
	open    string // "", "text", "reasoning", "tool"
	itemID  string
	itemIdx int
	next    int
	acc     strings.Builder

	toolCallID string
	toolName   string
	toolIdx    int

	done         []any
	finishReason string
	usage        Usage
	text         strings.Builder
}

func newRespStream(req map[string]any) *respStream {
	model, _ := req["model"].(string)
	return &respStream{id: newID("resp"), req: req, model: model}
}

// feedChunk consumes one Chat chunk (JSON object) and returns the events.
func (r *respStream) feedChunk(chunk []byte) [][]byte {
	obj, ok := decodeObject(chunk)
	if !ok {
		return nil
	}
	var out [][]byte
	if model, ok := obj["model"].(string); ok && model != "" {
		r.model = model
	}
	if choices, ok := obj["choices"].([]any); ok && len(choices) > 0 {
		if choice, ok := choices[0].(map[string]any); ok {
			if delta, ok := choice["delta"].(map[string]any); ok {
				out = append(out, r.reasoningDelta(stringOr(delta["reasoning_content"], ""))...)
				out = append(out, r.textDelta(stringOr(delta["content"], ""))...)
				if calls, ok := delta["tool_calls"].([]any); ok {
					for _, raw := range calls {
						if call, ok := raw.(map[string]any); ok {
							out = append(out, r.toolDelta(call)...)
						}
					}
				}
			}
			if finish, ok := choice["finish_reason"].(string); ok && finish != "" {
				r.finishReason = finish
			}
		}
	}
	if _, ok := obj["usage"].(map[string]any); ok && len(out) == 0 {
		r.usage = usageOf(shapeOpenAI, chunk)
	}
	return out
}

func (r *respStream) ensureStarted() [][]byte {
	if r.started {
		return nil
	}
	r.started = true
	resp := responsesObject(r.id, r.req, r.model, []any{}, "", Usage{})
	resp["status"] = "in_progress"
	resp["usage"] = nil
	return [][]byte{
		r.event("response.created", map[string]any{"response": resp}),
		r.event("response.in_progress", map[string]any{"response": resp}),
	}
}

func (r *respStream) reasoningDelta(delta string) [][]byte {
	if delta == "" {
		return nil
	}
	out := r.ensureStarted()
	if r.open != "reasoning" {
		out = append(out, r.closeOpen()...)
		r.itemID = newID("rs")
		r.itemIdx = r.next
		r.next++
		item := reasoningItem(r.itemID, "", "in_progress")
		item["content"] = []any{}
		out = append(out, r.event("response.output_item.added",
			map[string]any{"output_index": r.itemIdx, "item": item}))
		r.open = "reasoning"
		r.acc.Reset()
	}
	r.acc.WriteString(delta)
	out = append(out, r.event("response.reasoning_text.delta", map[string]any{
		"item_id": r.itemID, "output_index": r.itemIdx, "content_index": 0, "delta": delta,
	}))
	return out
}

func (r *respStream) textDelta(delta string) [][]byte {
	if delta == "" {
		return nil
	}
	out := r.ensureStarted()
	if r.open != "text" {
		out = append(out, r.closeOpen()...)
		r.itemID = newID("msg")
		r.itemIdx = r.next
		r.next++
		item := messageItem(r.itemID, "", "in_progress")
		item["content"] = []any{}
		out = append(out, r.event("response.output_item.added",
			map[string]any{"output_index": r.itemIdx, "item": item}))
		out = append(out, r.event("response.content_part.added", map[string]any{
			"item_id": r.itemID, "output_index": r.itemIdx, "content_index": 0,
			"part": map[string]any{"type": "output_text", "text": "", "annotations": []any{}},
		}))
		r.open = "text"
		r.acc.Reset()
	}
	r.acc.WriteString(delta)
	r.text.WriteString(delta)
	out = append(out, r.event("response.output_text.delta", map[string]any{
		"item_id": r.itemID, "output_index": r.itemIdx, "content_index": 0, "delta": delta,
	}))
	return out
}

func (r *respStream) toolDelta(call map[string]any) [][]byte {
	out := r.ensureStarted()
	index, _ := asInt(call["index"])
	if r.open != "tool" || index != r.toolIdx {
		out = append(out, r.closeOpen()...)
		r.toolIdx = index
		r.toolCallID = stringOr(call["id"], newID("call"))
		fn, _ := call["function"].(map[string]any)
		r.toolName = stringOr(fn["name"], "")
		r.itemID = newID("fc")
		r.itemIdx = r.next
		r.next++
		item := functionCallItem(r.itemID, r.toolCallID, r.toolName, "", "in_progress")
		out = append(out, r.event("response.output_item.added",
			map[string]any{"output_index": r.itemIdx, "item": item}))
		r.open = "tool"
		r.acc.Reset()
	}
	fn, _ := call["function"].(map[string]any)
	if args, ok := fn["arguments"].(string); ok && args != "" {
		r.acc.WriteString(args)
		out = append(out, r.event("response.function_call_arguments.delta", map[string]any{
			"item_id": r.itemID, "output_index": r.itemIdx, "delta": args,
		}))
	}
	return out
}

func (r *respStream) closeOpen() [][]byte {
	switch r.open {
	case "text":
		text := r.acc.String()
		item := messageItem(r.itemID, text, "completed")
		base := map[string]any{"item_id": r.itemID, "output_index": r.itemIdx, "content_index": 0}
		out := [][]byte{
			r.event("response.output_text.done", mergeMap(base, map[string]any{"text": text})),
			r.event("response.content_part.done", mergeMap(base, map[string]any{
				"part": map[string]any{"type": "output_text", "text": text, "annotations": []any{}},
			})),
			r.event("response.output_item.done", map[string]any{"output_index": r.itemIdx, "item": item}),
		}
		r.done = append(r.done, item)
		r.open = ""
		return out
	case "reasoning":
		text := r.acc.String()
		item := reasoningItem(r.itemID, text, "completed")
		out := [][]byte{
			r.event("response.reasoning_text.done", map[string]any{
				"item_id": r.itemID, "output_index": r.itemIdx, "content_index": 0, "text": text,
			}),
			r.event("response.output_item.done", map[string]any{"output_index": r.itemIdx, "item": item}),
		}
		r.done = append(r.done, item)
		r.open = ""
		return out
	case "tool":
		args := r.acc.String()
		item := functionCallItem(r.itemID, r.toolCallID, r.toolName, args, "completed")
		out := [][]byte{
			r.event("response.function_call_arguments.done", map[string]any{
				"item_id": r.itemID, "output_index": r.itemIdx, "arguments": args,
			}),
			r.event("response.output_item.done", map[string]any{"output_index": r.itemIdx, "item": item}),
		}
		r.done = append(r.done, item)
		r.open = ""
		return out
	}
	return nil
}

// finish closes the open item and emits response.completed / incomplete.
func (r *respStream) finish(u Usage) [][]byte {
	out := r.ensureStarted()
	out = append(out, r.closeOpen()...)
	r.usage = u
	resp := responsesObject(r.id, r.req, r.model, r.done, r.finishReason, u)
	eventType := "response.completed"
	if resp["status"] == "incomplete" {
		eventType = "response.incomplete"
	}
	out = append(out, r.event(eventType, map[string]any{"response": resp}))
	return out
}

// fail abandons the open item and ends with response.failed.
func (r *respStream) fail(code, message string, u Usage) [][]byte {
	out := r.ensureStarted()
	r.open = ""
	r.usage = u
	resp := responsesObject(r.id, r.req, r.model, r.done, "", u)
	resp["status"] = "failed"
	resp["error"] = map[string]any{"code": code, "message": message}
	out = append(out, r.event("response.failed", map[string]any{"response": resp}))
	return out
}

func (r *respStream) event(eventType string, payload map[string]any) []byte {
	payload["type"] = eventType
	payload["sequence_number"] = r.seq
	r.seq++
	body, err := encodeJSON(payload)
	if err != nil {
		body = []byte("{}")
	}
	return sseEncodeEvent(eventType, body)
}

func mergeMap(a, b map[string]any) map[string]any {
	out := make(map[string]any, len(a)+len(b))
	for k, v := range a {
		out[k] = v
	}
	for k, v := range b {
		out[k] = v
	}
	return out
}

// ensure json stays referenced when the compiler trims decodeObject helpers.
var _ = json.Valid

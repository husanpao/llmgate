package stream

import (
	"strings"
	"testing"

	"github.com/husanpao/llmgate/internal/protocol/internal/jsonx"
	"github.com/husanpao/llmgate/internal/protocol/sse"
)

// The fixtures in testdata/live were captured from a real LiteGate v1.7.4
// deployment (2026-12) with a temporary key against an OpenAI-protocol upstream.
// They pin the two things that cannot be derived from the Erlang source alone:
// the byte order of gateway-synthesized payloads and the re-encoding of tool
// arguments.

// TestLiveAnthropicStreamShape replays the captured Anthropic client stream.
func TestLiveAnthropicStreamShape(t *testing.T) {
	events, rest := sse.Parse(readFile(t, "live/anthropic_stream_from_openai_upstream.txt"))
	if len(rest) != 0 {
		t.Fatalf("capture has %d trailing bytes", len(rest))
	}
	if len(events) < 5 {
		t.Fatalf("capture has only %d events", len(events))
	}
	var types []string
	for _, ev := range events {
		if !ev.HasName {
			t.Fatalf("event without a name: %q", ev.Raw)
		}
		types = append(types, ev.Name)
	}
	if types[0] != "message_start" || types[len(types)-1] != "message_stop" {
		t.Fatalf("event sequence = %v", types)
	}
	allowed := map[string]bool{
		"message_start": true, "content_block_start": true, "content_block_delta": true,
		"content_block_stop": true, "message_delta": true, "message_stop": true,
	}
	seenDelta := false
	for _, name := range types {
		if !allowed[name] {
			t.Fatalf("unexpected event %q in %v", name, types)
		}
		if name == "content_block_delta" {
			seenDelta = true
		}
	}
	if !seenDelta {
		t.Fatal("capture has no content_block_delta")
	}
	// Anthropic clients must never see the OpenAI terminator.
	for _, ev := range events {
		if ev.IsDone() {
			t.Fatal("capture contains [DONE]")
		}
	}
	// Every synthesized payload is key-sorted by the Erlang json:encode call.
	for _, ev := range events {
		doc, err := jsonx.Parse(ev.Data)
		if err != nil {
			t.Fatalf("event %q data does not parse: %v", ev.Name, err)
		}
		checkSortedKeys(t, &doc, ev.Name)
	}
}

// TestLiveAnthropicStreamByteEqual replays an upstream chunk sequence equivalent
// to the captured request and requires the produced frames to equal the live
// gateway output byte for byte (same id/model/usage, key order and event names).
func TestLiveAnthropicStreamByteEqual(t *testing.T) {
	want := string(readFile(t, "live/anthropic_stream_from_openai_upstream.txt"))
	out, _ := runRaw(t, string(readFile(t, "live/anthropic_equivalent_openai_upstream.sse")), Options{
		Client: Anthropic, Upstream: OpenAI,
	})
	if string(out) != want {
		t.Fatalf("frames differ from the live gateway\n--- got ---\n%s\n--- live ---\n%s", out, want)
	}
}

// TestLiveOpenAIStreamByteEqual does the same for an OpenAI client talking to an
// Anthropic-protocol upstream: data-only frames, key order, role chunk, the
// empty finish delta, [DONE] and the absence of a usage chunk (the client did not
// ask for stream_options) must all match the live bytes.
func TestLiveOpenAIStreamByteEqual(t *testing.T) {
	want := string(readFile(t, "live/openai_stream_from_anthropic_upstream.txt"))
	out, _ := runRaw(t, string(readFile(t, "live/anthropic_equivalent_upstream_stream.sse")), Options{
		Client: OpenAI, Upstream: Anthropic, Created: 1797343794,
	})
	if string(out) != want {
		t.Fatalf("frames differ from the live gateway\n--- got ---\n%s\n--- live ---\n%s", out, want)
	}
}

// TestLiveAnthropicPassthroughIsRaw shows the other half of the contract: when
// client and upstream share a protocol nothing is re-encoded, so the upstream's
// own member order and its optional usage fields come through untouched.
func TestLiveAnthropicPassthroughIsRaw(t *testing.T) {
	raw := string(readFile(t, "live/anthropic_upstream_passthrough_stream.txt"))
	events, _ := sse.Parse([]byte(raw))
	if len(events) < 4 {
		t.Fatalf("capture has %d events", len(events))
	}
	first := string(events[0].Raw)
	if !strings.HasPrefix(first, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{") {
		t.Fatalf("upstream order not preserved: %q", first)
	}
	out, _ := runRaw(t, raw, Options{Client: Anthropic, Upstream: Anthropic})
	if string(out) != raw {
		t.Fatalf("passthrough altered the stream\n--- got ---\n%s\n--- live ---\n%s", out, raw)
	}
}

// TestLiveConvertedToolInputSorted is the decisive check for the key order of
// re-encoded tool arguments: the model emitted {"z":1,"a":2,"m":3} (see the
// OpenAI passthrough capture) while the converted Anthropic message contains
// {"a":2,"m":3,"z":1}.
func TestLiveConvertedToolInputSorted(t *testing.T) {
	raw := readFile(t, "live/anthropic_nonstream_tool.json")
	doc, err := jsonx.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	checkSortedKeys(t, &doc, "response")

	content, ok := doc.Get("content")
	if !ok || content.Kind != jsonx.Array {
		t.Fatalf("content = %+v", content)
	}
	var input *jsonx.Value
	for i := range content.Arr {
		block := &content.Arr[i]
		if typ, ok := block.Get("type"); ok && typ.StringVal() == "tool_use" {
			input, _ = block.Get("input")
		}
	}
	if input == nil {
		t.Fatal("capture has no tool_use block")
	}
	if got := memberKeys(input); got != "a,m,z" {
		t.Fatalf("tool input key order = %s, want a,m,z (sorted)", got)
	}
	// The passthrough capture proves the model itself used another order.
	oa := readFile(t, "live/openai_nonstream_tool.json")
	if !strings.Contains(string(oa), `{\"z\":1,\"a\":2,\"m\":3}`) {
		t.Fatalf("openai capture lost the upstream argument order: %s", oa)
	}
}

// TestLivePassthroughPreservesUpstreamOrder checks that same-protocol traffic is
// forwarded byte-identically: the upstream's field order and its extra fields
// (system_fingerprint) survive.
func TestLivePassthroughPreservesUpstreamOrder(t *testing.T) {
	raw := string(readFile(t, "live/openai_nonstream_tool.json"))
	for _, pair := range [][2]string{
		{`"id":`, `"object":`},
		{`"object":`, `"created":`},
		{`"created":`, `"model":`},
		{`"model":`, `"system_fingerprint":`},
		{`"system_fingerprint":`, `"choices":`},
	} {
		if strings.Index(raw, pair[0]) > strings.Index(raw, pair[1]) {
			t.Fatalf("upstream field order changed: %s must precede %s\n%s", pair[0], pair[1], raw)
		}
	}
	if !strings.Contains(raw, `"x_completion_tokens"`) && !strings.Contains(raw, `"system_fingerprint":null`) {
		t.Fatal("upstream-only field was dropped")
	}

	events, rest := sse.Parse(readFile(t, "live/openai_stream_passthrough.txt"))
	if len(rest) != 0 {
		t.Fatalf("stream capture has %d trailing bytes", len(rest))
	}
	if len(events) == 0 || !events[len(events)-1].IsDone() {
		t.Fatal("[DONE] must be the last frame")
	}
	for i := 0; i < len(events)-1; i++ {
		if events[i].IsDone() {
			t.Fatalf("[DONE] appears at frame %d of %d", i, len(events))
		}
	}
	// The first frame keeps the upstream key order (id before object).
	first := string(events[0].Data)
	if strings.Index(first, `"id"`) > strings.Index(first, `"object"`) {
		t.Fatalf("passthrough frame re-ordered keys: %s", first)
	}
}

func checkSortedKeys(t *testing.T, v *jsonx.Value, path string) {
	t.Helper()
	if v == nil {
		return
	}
	switch v.Kind {
	case jsonx.Object:
		prev := ""
		for i := range v.Obj {
			key := v.Obj[i].Key
			if i > 0 && key <= prev {
				t.Fatalf("%s: keys not sorted (%q after %q) in %s", path, key, prev, v.Raw)
			}
			prev = key
			checkSortedKeys(t, &v.Obj[i].Val, path+"."+key)
		}
	case jsonx.Array:
		for i := range v.Arr {
			checkSortedKeys(t, &v.Arr[i], path+"[]")
		}
	}
}

func memberKeys(v *jsonx.Value) string {
	if v == nil || v.Kind != jsonx.Object {
		return ""
	}
	keys := make([]string, 0, len(v.Obj))
	for i := range v.Obj {
		keys = append(keys, v.Obj[i].Key)
	}
	return strings.Join(keys, ",")
}

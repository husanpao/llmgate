package anthropic

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/husanpao/llmgate/internal/protocol/internal/jsonx"
	"github.com/husanpao/llmgate/internal/protocol/sse"
)

func TestContentBlockDecoding(t *testing.T) {
	raw := `{"type":"tool_use","id":"t1","name":"f","input":{"a":1},
	          "cache_control":{"type":"ephemeral"}}`
	var b ContentBlock
	if err := json.Unmarshal([]byte(raw), &b); err != nil {
		t.Fatal(err)
	}
	if b.Type != BlockToolUse || b.ID != "t1" || string(b.Input) != `{"a":1}` {
		t.Fatalf("block = %+v", b)
	}
	if string(b.Extra["cache_control"]) != `{"type":"ephemeral"}` {
		t.Fatalf("extra = %v", b.Extra)
	}
	got := jsonx.Encode(func(w *jsonx.Writer) { b.EncodeTo(w) })
	want := `{"cache_control":{"type":"ephemeral"},"id":"t1","input":{"a":1},"name":"f","type":"tool_use"}`
	if string(got) != want {
		t.Fatalf("encoded\n got: %s\nwant: %s", got, want)
	}
}

// Unknown block types are re-emitted byte-for-byte so signature-only blocks
// (redacted_thinking) survive a conversion untouched.
func TestUnknownBlockReEmitted(t *testing.T) {
	raw := json.RawMessage(`{"type":"redacted_thinking","data":"opaque","signature":"s"}`)
	b := ContentBlock{Type: BlockRedactedThinking, Raw: raw}
	got := jsonx.Encode(func(w *jsonx.Writer) { b.EncodeTo(w) })
	if string(got) != string(raw) {
		t.Fatalf("encoded = %s, want %s", got, raw)
	}
}

func TestToolResultBlock(t *testing.T) {
	raw := `{"type":"tool_result","tool_use_id":"t1","content":[{"type":"text","text":"r"}],"is_error":true}`
	var b ContentBlock
	if err := json.Unmarshal([]byte(raw), &b); err != nil {
		t.Fatal(err)
	}
	if !b.HasError || !b.IsError {
		t.Fatalf("is_error = %+v", b)
	}
	blocks := b.Blocks()
	if len(blocks) != 1 || blocks[0].Text != "r" {
		t.Fatalf("blocks = %+v", blocks)
	}
	got := jsonx.Encode(func(w *jsonx.Writer) { b.EncodeTo(w) })
	want := `{"content":[{"type":"text","text":"r"}],"is_error":true,"tool_use_id":"t1","type":"tool_result"}`
	if string(got) != want {
		t.Fatalf("encoded\n got: %s\nwant: %s", got, want)
	}
}

func TestEncodeEventOrder(t *testing.T) {
	got := EncodeEvent("content_block_delta", func(w *jsonx.Writer) {
		w.KeyInt("index", 0)
		w.Key("delta").BeginObject()
		w.KeyStr("type", "text_delta")
		w.KeyStr("text", "hi")
		w.EndObject()
	})
	want := "event: content_block_delta\ndata: {\"delta\":{\"text\":\"hi\",\"type\":\"text_delta\"},\"index\":0,\"type\":\"content_block_delta\"}\n\n"
	if string(got) != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
	events, rest := sse.Parse(got)
	if len(rest) != 0 || len(events) != 1 || events[0].Name != "content_block_delta" {
		t.Fatalf("frame does not parse: %+v", events)
	}
}

func TestToolChoiceDecoding(t *testing.T) {
	var tc ToolChoice
	if err := json.Unmarshal([]byte(`{"type":"auto","disable_parallel_tool_use":true}`), &tc); err != nil {
		t.Fatal(err)
	}
	if tc.Type != "auto" || !tc.HasDisableParallel || !tc.DisableParallelToolUse {
		t.Fatalf("tool_choice = %+v", tc)
	}
}

// TestRequestEncoding checks the canonical request order and that unknown fields
// (including vendor system blocks) are preserved.
func TestRequestEncoding(t *testing.T) {
	raw := `{"model":"m","system":"s","max_tokens":5,
	  "messages":[{"role":"user","content":"q","vendor":1}],
	  "thinking":{"type":"enabled","budget_tokens":1024},"vendor_top":true}`
	var req MessagesRequest
	if err := json.Unmarshal([]byte(raw), &req); err != nil {
		t.Fatal(err)
	}
	got := string(jsonx.Encode(func(w *jsonx.Writer) { req.EncodeTo(w) }))
	want := `{"max_tokens":5,"messages":[{"content":"q","role":"user","vendor":1}],"model":"m","system":"s","thinking":{"budget_tokens":1024,"type":"enabled"},"vendor_top":true}`
	if got != want {
		t.Fatalf("encoded\n got: %s\nwant: %s", got, want)
	}
	if !strings.Contains(got, `"vendor_top":true`) {
		t.Fatal("unknown top-level field lost")
	}
}

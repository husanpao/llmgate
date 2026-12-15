package stream

import (
	"bytes"
	"os"
	"strings"
	"testing"

	"github.com/husanpao/llmgate/internal/protocol/sse"
)

const created = int64(1700000000)

func readFile(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("../testdata/" + name)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return b
}

func runFile(t *testing.T, name string, opts Options) ([]byte, Result) {
	t.Helper()
	events, rest := sse.Parse(readFile(t, name))
	if len(rest) != 0 {
		t.Fatalf("%s: %d trailing bytes", name, len(rest))
	}
	s := New(opts)
	var out []byte
	for _, ev := range events {
		for _, f := range s.Feed(ev) {
			out = append(out, f...)
		}
	}
	tail, res := s.Finish()
	for _, f := range tail {
		out = append(out, f...)
	}
	return out, res
}

func runRaw(t *testing.T, input string, opts Options) ([]byte, Result) {
	t.Helper()
	events, rest := sse.Parse([]byte(input))
	if len(rest) != 0 {
		t.Fatalf("%d trailing bytes", len(rest))
	}
	s := New(opts)
	var out []byte
	for _, ev := range events {
		for _, f := range s.Feed(ev) {
			out = append(out, f...)
		}
	}
	tail, res := s.Finish()
	for _, f := range tail {
		out = append(out, f...)
	}
	return out, res
}

func compareGolden(t *testing.T, golden string, got []byte) {
	t.Helper()
	want := strings.TrimRight(string(readFile(t, golden)), "\n")
	gotStr := strings.TrimRight(string(got), "\n")
	if gotStr != want {
		t.Fatalf("output mismatch\n--- got ---\n%s\n--- want ---\n%s", gotStr, want)
	}
	if len(got) > 0 && !bytes.HasSuffix(got, []byte("\n\n")) {
		t.Fatalf("output must end with a blank line, got %q", got)
	}
}

// ---------------------------------------------------------------------------
// Golden scenarios
// ---------------------------------------------------------------------------

func TestTextAnthropicToOpenAI(t *testing.T) {
	out, res := runFile(t, "stream_text_anthropic_upstream.sse", Options{
		Client: OpenAI, Upstream: Anthropic, IncludeUsage: true, Created: created,
	})
	compareGolden(t, "stream_text_openai_client.golden", out)
	if res.Text != "Hello world" {
		t.Fatalf("text = %q", res.Text)
	}
	if !res.HasFinish || res.FinishReason != "end_turn" {
		t.Fatalf("finish = %q", res.FinishReason)
	}
	if res.Usage.Input != 12 || res.Usage.Output != 7 {
		t.Fatalf("usage = %+v", res.Usage)
	}
	if res.ID != "msg_1" || res.Model != "claude-x" {
		t.Fatalf("id/model = %q/%q", res.ID, res.Model)
	}
}

func TestToolOpenAIToAnthropic(t *testing.T) {
	out, res := runFile(t, "stream_tool_openai_upstream.sse", Options{
		Client: Anthropic, Upstream: OpenAI, Created: created,
	})
	compareGolden(t, "stream_tool_anthropic_client.golden", out)
	if res.Text != "" {
		t.Fatalf("text = %q (tool call only)", res.Text)
	}
	if res.FinishReason != "tool_calls" {
		t.Fatalf("finish = %q", res.FinishReason)
	}
}

func TestThinkOpenAIToAnthropic(t *testing.T) {
	out, res := runFile(t, "stream_think_openai_upstream.sse", Options{
		Client: Anthropic, Upstream: OpenAI, Created: created,
	})
	compareGolden(t, "stream_think_anthropic_client.golden", out)
	if res.Text != "Answer" {
		t.Fatalf("text = %q (reasoning must not be folded into text)", res.Text)
	}
}

func TestThinkAnthropicToOpenAI(t *testing.T) {
	out, res := runFile(t, "stream_think_anthropic_upstream.sse", Options{
		Client: OpenAI, Upstream: Anthropic, Created: created,
	})
	compareGolden(t, "stream_think_openai_client.golden", out)
	if res.Text != "Hi" {
		t.Fatalf("text = %q", res.Text)
	}
	if res.Usage.Input != 3 || res.Usage.Output != 5 {
		t.Fatalf("usage = %+v", res.Usage)
	}
}

// ---------------------------------------------------------------------------
// Same-protocol passthrough
// ---------------------------------------------------------------------------

// TestOpenAIPassthrough checks that frames are forwarded byte-identically,
// including unknown fields and the position of [DONE].
func TestOpenAIPassthrough(t *testing.T) {
	in := readFile(t, "stream_tool_openai_upstream.sse")
	out, _ := runRaw(t, string(in), Options{
		Client: OpenAI, Upstream: OpenAI, IncludeUsage: true, Created: created,
	})
	if !bytes.Equal(in, out) {
		t.Fatalf("passthrough changed bytes\n--- in ---\n%s\n--- out ---\n%s", in, out)
	}
}

func TestAnthropicPassthrough(t *testing.T) {
	in := readFile(t, "stream_think_anthropic_upstream.sse")
	out, _ := runRaw(t, string(in), Options{
		Client: Anthropic, Upstream: Anthropic, Created: created,
	})
	if !bytes.Equal(in, out) {
		t.Fatalf("passthrough changed bytes\n--- in ---\n%s\n--- out ---\n%s", in, out)
	}
}

// TestStripInjectedUsage drops the usage-only chunk the gateway injected.
func TestStripInjectedUsage(t *testing.T) {
	usageChunk := `data: {"id":"c1","model":"m","choices":[],"usage":{"prompt_tokens":1,"completion_tokens":2}}` + "\n\n"
	in := "data: {\"id\":\"c1\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"x\"}}]}\n\n" +
		usageChunk + "data: [DONE]\n\n"
	out, res := runRaw(t, in, Options{Client: OpenAI, Upstream: OpenAI, StripUsage: true})
	want := "data: {\"id\":\"c1\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"x\"}}]}\n\ndata: [DONE]\n\n"
	if string(out) != want {
		t.Fatalf("out = %q, want %q", out, want)
	}
	// The usage is still accounted even though the frame was dropped.
	if res.Usage.Input != 1 || res.Usage.Output != 2 {
		t.Fatalf("usage = %+v", res.Usage)
	}
}

// TestLeadingPingDropped mirrors lg_stream: an Anthropic upstream that opens with
// ping (Bailian) must still start the client stream with message_start.
func TestLeadingPingDropped(t *testing.T) {
	in := "event: ping\ndata: {\"type\":\"ping\"}\n\n" +
		"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"model\":\"q\",\"usage\":{\"input_tokens\":3}}}\n\n" +
		"event: ping\ndata: {\"type\":\"ping\"}\n\n" +
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":1}}\n\n" +
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	out, _ := runRaw(t, in, Options{Client: Anthropic, Upstream: Anthropic})
	events, rest := sse.Parse(out)
	if len(rest) != 0 {
		t.Fatalf("trailing bytes: %q", rest)
	}
	var types []string
	for _, ev := range events {
		types = append(types, ev.Name)
	}
	want := []string{"message_start", "ping", "message_delta", "message_stop"}
	if strings.Join(types, ",") != strings.Join(want, ",") {
		t.Fatalf("types = %v, want %v", types, want)
	}
}

// ---------------------------------------------------------------------------
// Error events
// ---------------------------------------------------------------------------

func TestAnthropicErrorToOpenAI(t *testing.T) {
	in := "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"busy\"}}\n\n"
	out, res := runRaw(t, in, Options{Client: OpenAI, Upstream: Anthropic})
	events, _ := sse.Parse(out)
	if len(events) != 2 {
		t.Fatalf("frames = %d, want 2 (error + [DONE])", len(events))
	}
	if string(events[0].Data) != `{"error":{"message":"busy","type":"overloaded_error"}}` {
		t.Fatalf("error frame = %s", events[0].Data)
	}
	if !events[1].IsDone() {
		t.Fatalf("last frame = %q, want [DONE]", events[1].Data)
	}
	if !strings.Contains(string(res.Error), "overloaded_error") {
		t.Fatalf("result error = %s", res.Error)
	}
}

func TestOpenAIErrorToAnthropic(t *testing.T) {
	in := "data: {\"error\":{\"message\":\"boom\",\"type\":\"server_error\"}}\n\n"
	out, _ := runRaw(t, in, Options{Client: Anthropic, Upstream: OpenAI})
	events, _ := sse.Parse(out)
	// lg_stream does not special-case the error event in finish/1: the client
	// still receives a well-formed (empty) message after the error frame.
	var types []string
	for _, ev := range events {
		types = append(types, ev.Name)
	}
	wantTypes := []string{"error", "message_start", "message_delta", "message_stop"}
	if strings.Join(types, ",") != strings.Join(wantTypes, ",") {
		t.Fatalf("events = %v, want %v", types, wantTypes)
	}
	want := `{"error":{"message":"boom","type":"api_error"},"type":"error"}`
	if string(events[0].Data) != want {
		t.Fatalf("error payload = %s, want %s", events[0].Data, want)
	}
}

// ---------------------------------------------------------------------------
// State machine details
// ---------------------------------------------------------------------------

// TestOpenAIToAnthropicEmptyStream mirrors openai_to_anthropic_empty_stream_test:
// an upstream that sends only [DONE] still produces a well-formed message.
func TestOpenAIToAnthropicEmptyStream(t *testing.T) {
	out, res := runRaw(t, "data: [DONE]\n\n", Options{Client: Anthropic, Upstream: OpenAI, Created: created})
	events, _ := sse.Parse(out)
	var types []string
	for _, ev := range events {
		types = append(types, ev.Name)
	}
	want := []string{"message_start", "message_delta", "message_stop"}
	if strings.Join(types, ",") != strings.Join(want, ",") {
		t.Fatalf("types = %v, want %v", types, want)
	}
	if !strings.Contains(string(events[1].Data), `"stop_reason":null`) {
		t.Fatalf("message_delta = %s", events[1].Data)
	}
	if res.HasFinish {
		t.Fatal("no finish reason was sent")
	}
}

// TestOpenAIToAnthropicToolIndexSwitch verifies that a new OpenAI tool index
// closes the previous tool_use block and opens a new one.
func TestOpenAIToAnthropicToolIndexSwitch(t *testing.T) {
	in := "data: {\"id\":\"c1\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[" +
		"{\"index\":0,\"id\":\"a\",\"function\":{\"name\":\"f\",\"arguments\":\"{}\"}}," +
		"{\"index\":1,\"id\":\"b\",\"function\":{\"name\":\"g\",\"arguments\":\"{}\"}}]}}]}\n\n" +
		"data: [DONE]\n\n"
	out, _ := runRaw(t, in, Options{Client: Anthropic, Upstream: OpenAI})
	events, _ := sse.Parse(out)
	var seq []string
	for _, ev := range events {
		seq = append(seq, ev.Name)
	}
	want := []string{
		"message_start",
		"content_block_start", "content_block_delta",
		"content_block_stop", "content_block_start", "content_block_delta",
		"content_block_stop", "message_delta", "message_stop",
	}
	if strings.Join(seq, ",") != strings.Join(want, ",") {
		t.Fatalf("sequence = %v\nwant %v", seq, want)
	}
	if !strings.Contains(string(events[4].Data), `"index":1`) || !strings.Contains(string(events[4].Data), `"id":"b"`) {
		t.Fatalf("second block = %s", events[4].Data)
	}
}

// TestAnthropicToolWithoutStartIndex checks the lg_stream rule: input_json_delta
// for a block index that never had a tool_use start is dropped.
func TestAnthropicToolWithoutStartIndex(t *testing.T) {
	in := "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":9," +
		"\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{}\"}}\n\n"
	out, _ := runRaw(t, in, Options{Client: OpenAI, Upstream: Anthropic})
	events, _ := sse.Parse(out)
	if len(events) != 1 || !events[0].IsDone() {
		t.Fatalf("out = %q, want only [DONE]", out)
	}
}

func TestOutputStarted(t *testing.T) {
	chunk := func(delta string) string { return "data: {\"choices\":[{\"index\":0,\"delta\":" + delta + "}]}\n\n" }
	cases := []struct {
		name  string
		input string
		want  bool
	}{
		{"role only", chunk(`{"role":"assistant","content":""}`), false},
		{"empty reasoning", chunk(`{"reasoning_content":""}`), false},
		{"content", chunk(`{"content":"hi"}`), true},
		{"reasoning", chunk(`{"reasoning_content":"hmm"}`), true},
		{"tool call", chunk(`{"tool_calls":[{"index":0}]}`), true},
	}
	for _, c := range cases {
		s := New(Options{Client: OpenAI, Upstream: OpenAI})
		events, _ := sse.Parse([]byte(c.input))
		for _, ev := range events {
			s.Feed(ev)
		}
		if got := s.OutputStarted(); got != c.want {
			t.Fatalf("%s: OutputStarted = %v, want %v", c.name, got, c.want)
		}
	}

	// Anthropic: message_start alone is not output, a thinking delta is.
	s := New(Options{Client: OpenAI, Upstream: Anthropic})
	start, _ := sse.Parse([]byte("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\"}}\n\n"))
	for _, ev := range start {
		s.Feed(ev)
	}
	if s.OutputStarted() {
		t.Fatal("message_start must not count as output")
	}
	think, _ := sse.Parse([]byte("event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0," +
		"\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"x\"}}\n\n"))
	for _, ev := range think {
		s.Feed(ev)
	}
	if !s.OutputStarted() {
		t.Fatal("thinking delta must count as output")
	}
}

// TestUsageMergeAnthropic checks message_start + message_delta usage merging
// (output_tokens is overridden, absent fields are kept).
func TestUsageMergeAnthropic(t *testing.T) {
	in := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"usage\":" +
		"{\"input_tokens\":20,\"cache_read_input_tokens\":5,\"output_tokens\":1}}}\n\n" +
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"max_tokens\"}," +
		"\"usage\":{\"output_tokens\":30}}\n\n"
	_, res := runRaw(t, in, Options{Client: OpenAI, Upstream: Anthropic, IncludeUsage: true})
	if res.Usage.Input != 20 || res.Usage.CacheRead != 5 || res.Usage.Output != 30 {
		t.Fatalf("usage = %+v", res.Usage)
	}
	if res.FinishReason != "max_tokens" {
		t.Fatalf("finish = %q", res.FinishReason)
	}
}

// TestMapOutput checks the Responses-API helper mode: chunk objects without SSE
// framing and no [DONE].
func TestMapOutput(t *testing.T) {
	name := "stream_text_anthropic_upstream.sse"
	opts := Options{Client: OpenAI, Upstream: Anthropic, IncludeUsage: true, MapOutput: true, Created: created}
	mapped := runFrames(t, name, opts)
	frames := runFrames(t, name, Options{
		Client: OpenAI, Upstream: Anthropic, IncludeUsage: true, Created: created,
	})
	var payloads [][]byte
	for _, f := range frames {
		ev, rest := sse.Parse(f)
		if len(rest) != 0 || len(ev) != 1 {
			t.Fatalf("frame %q did not parse into one event", f)
		}
		if ev[0].IsDone() {
			continue
		}
		payloads = append(payloads, ev[0].Data)
	}
	if len(mapped) != len(payloads) {
		t.Fatalf("payload count = %d, want %d", len(mapped), len(payloads))
	}
	for i := range mapped {
		if bytes.Contains(mapped[i], []byte("data:")) {
			t.Fatalf("map payload %d contains SSE framing: %q", i, mapped[i])
		}
		if !bytes.Equal(mapped[i], payloads[i]) {
			t.Fatalf("payload %d differs\n%s\n%s", i, mapped[i], payloads[i])
		}
	}
}

// runFrames collects the frames of a stream invocation without concatenating
// them, which is what a map-output consumer sees.
func runFrames(t *testing.T, name string, opts Options) [][]byte {
	t.Helper()
	events, rest := sse.Parse(readFile(t, name))
	if len(rest) != 0 {
		t.Fatalf("%s: %d trailing bytes", name, len(rest))
	}
	s := New(opts)
	var out [][]byte
	for _, ev := range events {
		out = append(out, s.Feed(ev)...)
	}
	tail, _ := s.Finish()
	return append(out, tail...)
}

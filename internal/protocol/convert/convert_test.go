package convert

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/husanpao/llmgate/internal/protocol/anthropic"
	"github.com/husanpao/llmgate/internal/protocol/internal/jsonx"
	"github.com/husanpao/llmgate/internal/protocol/openai"
)

func readFile(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("../testdata/" + name)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return b
}

func wantGolden(t *testing.T, name string, got []byte) {
	t.Helper()
	want := strings.TrimRight(string(readFile(t, name)), "\n")
	if string(got) != want {
		t.Fatalf("output mismatch\n got: %s\nwant: %s", got, want)
	}
}

func decodeOpenAIRequest(t *testing.T, name string) *openai.ChatRequest {
	t.Helper()
	var req openai.ChatRequest
	if err := json.Unmarshal(readFile(t, name), &req); err != nil {
		t.Fatalf("decode %s: %v", name, err)
	}
	return &req
}

func decodeAnthropicRequest(t *testing.T, name string) *anthropic.MessagesRequest {
	t.Helper()
	var req anthropic.MessagesRequest
	if err := json.Unmarshal(readFile(t, name), &req); err != nil {
		t.Fatalf("decode %s: %v", name, err)
	}
	return &req
}

func TestOpenAIToAnthropicBasic(t *testing.T) {
	body, err := OpenAIToAnthropic(decodeOpenAIRequest(t, "req_openai_basic.json"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	// The unconvertible parameter must be dropped, not forwarded.
	if body.Extra != nil {
		t.Fatalf("unexpected extra fields: %v", body.Extra)
	}
	got := jsonx.Encode(func(w *jsonx.Writer) { body.EncodeTo(w) })
	wantGolden(t, "req_openai_basic_to_anthropic.golden", got)
}

func TestOpenAIToAnthropicTools(t *testing.T) {
	body, err := OpenAIToAnthropic(decodeOpenAIRequest(t, "req_openai_tools.json"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	got := jsonx.Encode(func(w *jsonx.Writer) { body.EncodeTo(w) })
	wantGolden(t, "req_openai_tools_to_anthropic.golden", got)
}

func TestOpenAIToAnthropicDefaultMaxTokens(t *testing.T) {
	req := decodeOpenAIRequest(t, "req_openai_basic.json")
	req.MaxTokens = nil
	body, err := OpenAIToAnthropic(req, Options{DefaultMaxTokens: 777})
	if err != nil {
		t.Fatal(err)
	}
	if body.MaxTokens == nil || *body.MaxTokens != 777 {
		t.Fatalf("max_tokens = %v, want 777", body.MaxTokens)
	}
	body, err = OpenAIToAnthropic(req, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if body.MaxTokens == nil || *body.MaxTokens != DefaultMaxTokens {
		t.Fatalf("max_tokens = %v, want %d", body.MaxTokens, DefaultMaxTokens)
	}
}

func TestAnthropicToOpenAI(t *testing.T) {
	body, err := AnthropicToOpenAI(decodeAnthropicRequest(t, "req_anthropic.json"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	got := jsonx.Encode(func(w *jsonx.Writer) { body.EncodeTo(w) })
	wantGolden(t, "req_anthropic_to_openai.golden", got)
}

func TestAnthropicResponseToOpenAI(t *testing.T) {
	var resp anthropic.MessageResponse
	if err := json.Unmarshal(readFile(t, "resp_anthropic.json"), &resp); err != nil {
		t.Fatal(err)
	}
	out := AnthropicResponseToOpenAI(&resp, 1700000000)
	got := jsonx.Encode(func(w *jsonx.Writer) { out.EncodeTo(w) })
	wantGolden(t, "resp_anthropic_to_openai.golden", got)
}

func TestOpenAIResponseToAnthropic(t *testing.T) {
	var resp openai.Response
	if err := json.Unmarshal(readFile(t, "resp_openai.json"), &resp); err != nil {
		t.Fatal(err)
	}
	out := OpenAIResponseToAnthropic(&resp)
	got := jsonx.Encode(func(w *jsonx.Writer) { out.EncodeTo(w) })
	wantGolden(t, "resp_openai_to_anthropic.golden", got)
}

func TestUnsupportedContent(t *testing.T) {
	cases := []struct {
		req  string
		want string
	}{
		{`{"messages":[{"role":"user","content":[{"type":"input_audio"}]}]}`, "content part input_audio"},
		{`{"messages":[{"role":"function","content":"x"}]}`, "message role function"},
		{`{"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:no-comma"}}]}]}`, "malformed data URI"},
		{`{"messages":[],"tools":[{"type":"web_search"}]}`, "tool type web_search"},
	}
	for _, c := range cases {
		var req openai.ChatRequest
		if err := json.Unmarshal([]byte(c.req), &req); err != nil {
			t.Fatalf("decode %s: %v", c.req, err)
		}
		_, err := OpenAIToAnthropic(&req, Options{})
		var un *UnsupportedError
		if !errors.As(err, &un) || un.What != c.want {
			t.Fatalf("%s: err = %v, want unsupported %q", c.req, err, c.want)
		}
		if !strings.HasSuffix(err.Error(), c.want) {
			t.Fatalf("error text = %q", err.Error())
		}
	}
}

func TestAnthropicUnsupportedContent(t *testing.T) {
	// A server tool result has no OpenAI equivalent.
	var req anthropic.MessagesRequest
	data := `{"messages":[{"role":"user","content":[{"type":"server_tool_use"}]}]}`
	if err := json.Unmarshal([]byte(data), &req); err != nil {
		t.Fatal(err)
	}
	if _, err := AnthropicToOpenAI(&req, Options{}); err == nil {
		t.Fatal("expected unsupported error")
	}
}

func TestReasoningEffort(t *testing.T) {
	var req openai.ChatRequest
	data := `{"max_tokens":1000,"reasoning_effort":"low","temperature":0.2,
	          "messages":[{"role":"user","content":"hi"}]}`
	if err := json.Unmarshal([]byte(data), &req); err != nil {
		t.Fatal(err)
	}
	body, err := OpenAIToAnthropic(&req, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if body.Thinking == nil || body.Thinking.BudgetTokens != 2048 || body.Thinking.Type != "enabled" {
		t.Fatalf("thinking = %+v", body.Thinking)
	}
	if body.MaxTokens == nil || *body.MaxTokens != 3072 {
		t.Fatalf("max_tokens = %v, want 3072", body.MaxTokens)
	}
	if body.Temperature != nil || body.TopK != nil {
		t.Fatal("temperature/top_k must be dropped when thinking is enabled")
	}
}

func TestInlineSystemMessage(t *testing.T) {
	var req anthropic.MessagesRequest
	data := `{"max_tokens":10,"messages":[{"role":"user","content":"q"},
	          {"role":"system","content":[{"type":"text","text":"reminder"}]}]}`
	if err := json.Unmarshal([]byte(data), &req); err != nil {
		t.Fatal(err)
	}
	body, err := AnthropicToOpenAI(&req, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(body.Messages) != 2 || body.Messages[1].Role != openai.RoleSystem {
		t.Fatalf("messages = %+v", body.Messages)
	}
	if s, ok := body.Messages[1].StringContent(); !ok || s != "reminder" {
		t.Fatalf("system content = %q", s)
	}
}

// TestLiveNonStreamFromAnthropic replays an Anthropic-protocol upstream response
// equivalent to the captured one and requires the OpenAI shape the live gateway
// produced, byte for byte (including usage: prompt_tokens 46 = 23 input + 23
// cache_read, and completion_tokens_details.reasoning_tokens 0).
func TestLiveNonStreamFromAnthropic(t *testing.T) {
	var upstream anthropic.MessageResponse
	if err := json.Unmarshal(readFile(t, "live/anthropic_equivalent_upstream_response.json"), &upstream); err != nil {
		t.Fatal(err)
	}
	got := jsonx.Encode(func(w *jsonx.Writer) {
		AnthropicResponseToOpenAI(&upstream, 1797343783).EncodeTo(w)
	})
	want := strings.TrimSpace(string(readFile(t, "live/openai_nonstream_from_anthropic.json")))
	if string(got) != want {
		t.Fatalf("converted response differs from the live gateway\n got: %s\nlive: %s", got, want)
	}
}

// TestLiveNonStreamConversion compares the converter output shape with a
// response the live gateway produced for an equivalent upstream reply
// (testdata/live). Values differ between the two calls (ids, reasoning text,
// usage); member presence, member order and array lengths must match, which is
// what the key-sorted encoding decides.
func TestLiveNonStreamConversion(t *testing.T) {
	var upstream openai.Response
	if err := json.Unmarshal(readFile(t, "live/openai_nonstream_tool.json"), &upstream); err != nil {
		t.Fatal(err)
	}
	out := OpenAIResponseToAnthropic(&upstream)
	got := jsonx.Encode(func(w *jsonx.Writer) { out.EncodeTo(w) })

	gotDoc, err := jsonx.Parse(got)
	if err != nil {
		t.Fatal(err)
	}
	liveDoc, err := jsonx.Parse(readFile(t, "live/anthropic_nonstream_tool.json"))
	if err != nil {
		t.Fatal(err)
	}
	if gotShape, liveShape := shapeOf(&gotDoc), shapeOf(&liveDoc); gotShape != liveShape {
		t.Fatalf("converted response shape differs from the live gateway\n got: %s\nlive: %s\ngot json: %s", gotShape, liveShape, got)
	}
}

// shapeOf renders member names, member order and array lengths, dropping values.
func shapeOf(v *jsonx.Value) string {
	switch v.Kind {
	case jsonx.Object:
		var b strings.Builder
		b.WriteByte('{')
		for i := range v.Obj {
			b.WriteString(v.Obj[i].Key)
			b.WriteByte(':')
			b.WriteString(shapeOf(&v.Obj[i].Val))
			b.WriteByte(',')
		}
		b.WriteByte('}')
		return b.String()
	case jsonx.Array:
		var b strings.Builder
		b.WriteByte('[')
		for i := range v.Arr {
			b.WriteString(shapeOf(&v.Arr[i]))
			b.WriteByte(',')
		}
		b.WriteByte(']')
		return b.String()
	default:
		return "_"
	}
}

// TestUnknownFieldsSurvive checks the json.RawMessage contract: vendor fields on
// the DTO (message-level cache_control, top-level service_tier, ...) are kept and
// re-emitted rather than dropped by an SDK type.
func TestUnknownFieldsSurvive(t *testing.T) {
	data := `{"model":"m","service_tier":"flex","messages":[
	  {"role":"user","content":"hi","cache_control":{"type":"ephemeral"}},
	  {"role":"assistant","content":"yo","vendor_meta":{"x":1}}]}`
	var req openai.ChatRequest
	if err := json.Unmarshal([]byte(data), &req); err != nil {
		t.Fatal(err)
	}
	if string(req.Extra["service_tier"]) != `"flex"` {
		t.Fatalf("top-level extra lost: %v", req.Extra)
	}
	if string(req.Messages[0].Extra["cache_control"]) != `{"type":"ephemeral"}` {
		t.Fatalf("message extra lost: %v", req.Messages[0].Extra)
	}
	got := jsonx.Encode(func(w *jsonx.Writer) { req.EncodeTo(w) })
	for _, want := range []string{`"service_tier":"flex"`, `"cache_control":{"type":"ephemeral"}`, `"vendor_meta":{"x":1}`} {
		if !strings.Contains(string(got), want) {
			t.Fatalf("output lost %s\n%s", want, got)
		}
	}
}

func TestFinishMapping(t *testing.T) {
	cases := []struct{ in, want string }{
		{"end_turn", "stop"}, {"stop_sequence", "stop"}, {"pause_turn", "stop"},
		{"max_tokens", "length"}, {"tool_use", "tool_calls"}, {"refusal", "content_filter"},
		{"weird", "stop"},
	}
	for _, c := range cases {
		in := c.in
		if got := FinishA2O(&in); got == nil || *got != c.want {
			t.Fatalf("FinishA2O(%s) = %v, want %s", c.in, got, c.want)
		}
	}
	if FinishA2O(nil) != nil {
		t.Fatal("FinishA2O(nil) must be nil")
	}
	back := []struct{ in, want string }{
		{"stop", "end_turn"}, {"length", "max_tokens"}, {"tool_calls", "tool_use"},
		{"function_call", "tool_use"}, {"content_filter", "refusal"}, {"weird", "end_turn"},
	}
	for _, c := range back {
		in := c.in
		if got := FinishO2A(&in); got == nil || *got != c.want {
			t.Fatalf("FinishO2A(%s) = %v, want %s", c.in, got, c.want)
		}
	}
	if FinishO2A(nil) != nil {
		t.Fatal("FinishO2A(nil) must be nil")
	}
}

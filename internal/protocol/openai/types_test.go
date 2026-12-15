package openai

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/husanpao/llmgate/internal/protocol/internal/jsonx"
)

func TestChunkDecodeKeepsUnknownFields(t *testing.T) {
	raw := `{"id":"c1","object":"chat.completion.chunk","created":1,"model":"m",
	  "system_fingerprint":"fp_1",
	  "choices":[{"index":0,"delta":{"content":"hi","reasoning_content":"t","vendor":{"x":1}},
	              "finish_reason":null,"logprobs":null}],
	  "usage":{"prompt_tokens":3,"completion_tokens":1,"prompt_tokens_details":{"cached_tokens":1}}}`
	var c Chunk
	if err := json.Unmarshal([]byte(raw), &c); err != nil {
		t.Fatal(err)
	}
	if string(c.Extra["system_fingerprint"]) != `"fp_1"` {
		t.Fatalf("extra = %v", c.Extra)
	}
	if len(c.Choices) != 1 || c.Choices[0].Delta == nil {
		t.Fatalf("choices = %+v", c.Choices)
	}
	d := c.Choices[0].Delta
	if d.Content != "hi" || !d.HasContent || d.ReasoningContent != "t" || !d.HasReasoning {
		t.Fatalf("delta = %+v", d)
	}
	if string(d.Extra["vendor"]) != `{"x":1}` {
		t.Fatalf("delta extra = %v", d.Extra)
	}
	if c.Usage == nil || c.Usage.CachedTokens != 1 || c.Usage.PromptTokens != 3 {
		t.Fatalf("usage = %+v", c.Usage)
	}

	got := jsonx.Encode(func(w *jsonx.Writer) { c.EncodeTo(w) })
	want := `{"choices":[{"delta":{"content":"hi","reasoning_content":"t","vendor":{"x":1}},"finish_reason":null,"index":0}],"created":1,"id":"c1","model":"m","object":"chat.completion.chunk","system_fingerprint":"fp_1","usage":{"completion_tokens":1,"completion_tokens_details":{"reasoning_tokens":0},"prompt_tokens":3,"prompt_tokens_details":{"cached_tokens":1},"total_tokens":0}}`
	if string(got) != want {
		t.Fatalf("re-encoded chunk\n got: %s\nwant: %s", got, want)
	}
}

func TestMessageContentHelpers(t *testing.T) {
	var m Message
	if err := json.Unmarshal([]byte(`{"role":"user","content":[{"type":"text","text":"a"},
	  {"type":"image_url","image_url":{"url":"https://x"}},{"type":"text","text":"b"}]}`), &m); err != nil {
		t.Fatal(err)
	}
	if parts := m.TextParts(); len(parts) != 2 || parts[0] != "a" || parts[1] != "b" {
		t.Fatalf("text parts = %v", parts)
	}
	if _, ok := m.StringContent(); ok {
		t.Fatal("array content must not report as string content")
	}
	cps := m.ContentParts()
	if len(cps) != 3 || cps[1].ImageURL == nil || cps[1].ImageURL.URL != "https://x" {
		t.Fatalf("content parts = %+v", cps)
	}

	var s Message
	if err := json.Unmarshal([]byte(`{"role":"assistant","content":"plain"}`), &s); err != nil {
		t.Fatal(err)
	}
	if v, ok := s.StringContent(); !ok || v != "plain" {
		t.Fatalf("string content = %q", v)
	}

	var n Message
	if err := json.Unmarshal([]byte(`{"role":"assistant","content":null}`), &n); err != nil {
		t.Fatal(err)
	}
	if len(n.TextParts()) != 0 {
		t.Fatal("null content has no text parts")
	}
	if _, ok := n.StringContent(); ok {
		t.Fatal("null content is not a string")
	}
}

func TestImageURLAcceptsBareString(t *testing.T) {
	var p ContentPart
	if err := json.Unmarshal([]byte(`{"type":"image_url","image_url":"https://x/y.png"}`), &p); err != nil {
		t.Fatal(err)
	}
	if p.ImageURL == nil || p.ImageURL.URL != "https://x/y.png" {
		t.Fatalf("image url = %+v", p.ImageURL)
	}
}

func TestStopDecoding(t *testing.T) {
	cases := []struct {
		raw    string
		set    bool
		single bool
		values []string
	}{
		{`{}`, false, false, nil},
		{`{"stop":"END"}`, true, true, []string{"END"}},
		{`{"stop":["a","b"]}`, true, false, []string{"a", "b"}},
		{`{"stop":[]}`, false, false, nil},
		{`{"stop":null}`, false, false, nil},
	}
	for _, c := range cases {
		var r ChatRequest
		if err := json.Unmarshal([]byte(c.raw), &r); err != nil {
			t.Fatal(err)
		}
		if r.Stop.Set != c.set || r.Stop.Single != c.single || strings.Join(r.Stop.Values, "|") != strings.Join(c.values, "|") {
			t.Fatalf("%s: stop = %+v", c.raw, r.Stop)
		}
	}
}

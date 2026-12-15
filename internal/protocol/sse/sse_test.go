package sse

import (
	"bytes"
	"testing"
)

func TestParseBasic(t *testing.T) {
	events, rest := Parse([]byte("data: {\"a\":1}\n\nevent: ping\ndata: {}\n\ndata: part"))
	if len(events) != 2 {
		t.Fatalf("events = %d, want 2", len(events))
	}
	e := events[0]
	if e.HasName || !e.HasData || string(e.Data) != `{"a":1}` {
		t.Fatalf("first event = %+v", e)
	}
	if string(e.Raw) != "data: {\"a\":1}\n\n" {
		t.Fatalf("raw = %q", e.Raw)
	}
	if events[1].Name != "ping" || string(events[1].Data) != "{}" {
		t.Fatalf("second event = %+v", events[1])
	}
	if string(rest) != "data: part" {
		t.Fatalf("rest = %q", rest)
	}
}

func TestCRLFSplitAcrossChunks(t *testing.T) {
	b := NewBuffer()
	if evs := b.Feed([]byte("data: x\r")); len(evs) != 0 {
		t.Fatalf("unexpected events: %v", evs)
	}
	evs := b.Feed([]byte("\n\r\ndata: y\r\n\r\n"))
	if len(evs) != 2 {
		t.Fatalf("events = %d, want 2", len(evs))
	}
	if string(evs[0].Data) != "x" || string(evs[1].Data) != "y" {
		t.Fatalf("data = %q, %q", evs[0].Data, evs[1].Data)
	}
	if b.Buffered() != 0 {
		t.Fatalf("buffered = %d", b.Buffered())
	}
}

func TestCommentsAndMultiline(t *testing.T) {
	events, _ := Parse([]byte(": keepalive\n\ndata: a\ndata: b\nid: 7\n\ndata:nospace\n\n"))
	if len(events) != 2 {
		t.Fatalf("events = %d, want 2 (comment block must be dropped)", len(events))
	}
	if string(events[0].Data) != "a\nb" {
		t.Fatalf("multiline data = %q", events[0].Data)
	}
	if string(events[1].Data) != "nospace" {
		t.Fatalf("data without space = %q", events[1].Data)
	}
}

func TestEncode(t *testing.T) {
	if got := string(Encode([]byte("x"))); got != "data: x\n\n" {
		t.Fatalf("Encode = %q", got)
	}
	if got := string(EncodeEvent("e", []byte("x"))); got != "event: e\ndata: x\n\n" {
		t.Fatalf("EncodeEvent = %q", got)
	}
	if got := string(Done()); got != "data: [DONE]\n\n" {
		t.Fatalf("Done = %q", got)
	}
}

// TestSplitAnywhere feeds every possible two-way split point and byte-by-byte,
// then checks that the result matches a single-shot Parse (lg_sse_tests).
func TestSplitAnywhere(t *testing.T) {
	inputs := []string{
		"data: x\r\n\r\ndata: y\r\n\r\n",
		"data: x\n\r\ndata: y\r\n\ndata: z\n\n",
		"event: e\r\ndata: a\r\ndata: b\r\n\r\n: ping\r\n\r\ndata: tail",
		"data: a\r\rb\n\ndata: c\r\n",
		"\n\n\n\ndata: q\n\n\n",
	}
	for _, in := range inputs {
		want, wantRest := Parse([]byte(in))
		for i := 0; i <= len(in); i++ {
			got, buffered := feedAll([][]byte{[]byte(in[:i]), []byte(in[i:])})
			if len(got) != len(want) {
				t.Fatalf("%q split at %d: %d events, want %d", in, i, len(got), len(want))
			}
			for k := range want {
				if !bytes.Equal(got[k].Raw, want[k].Raw) || !bytes.Equal(got[k].Data, want[k].Data) {
					t.Fatalf("%q split at %d: event %d = %q, want %q", in, i, k, got[k].Raw, want[k].Raw)
				}
			}
			if buffered != len(wantRest) {
				t.Fatalf("%q split at %d: buffered %d, want %d", in, i, buffered, len(wantRest))
			}
		}
		// byte-by-byte
		parts := make([][]byte, 0, len(in))
		for i := 0; i < len(in); i++ {
			parts = append(parts, []byte(in[i:i+1]))
		}
		got, buffered := feedAll(parts)
		if len(got) != len(want) || buffered != len(wantRest) {
			t.Fatalf("%q byte-by-byte: %d events / %d buffered", in, len(got), buffered)
		}
	}
}

func TestCRLFBoundaries(t *testing.T) {
	cases := []struct {
		parts []string
		want  int
		raw   string
		buf   int
	}{
		{[]string{"data: x\r", "\n\r", "\n"}, 1, "data: x\n\n", 0},
		{[]string{"data: x\r\n", "\r\n"}, 1, "data: x\n\n", 0},
		{[]string{"data: x\n", "\r", "\n"}, 1, "data: x\n\n", 0},
		// a lone \r is not a line break: nothing completes
		{[]string{"data: x\r", "\r", "\n", "\r"}, 0, "", 11},
		// already emitted events are not counted in the buffer
		{[]string{"data: a\n\nda", "ta: b"}, 1, "data: a\n\n", 7},
	}
	for _, c := range cases {
		parts := make([][]byte, len(c.parts))
		for i := range c.parts {
			parts[i] = []byte(c.parts[i])
		}
		evs, buffered := feedAll(parts)
		if len(evs) != c.want {
			t.Fatalf("%v: %d events, want %d", c.parts, len(evs), c.want)
		}
		if c.want > 0 && string(evs[0].Raw) != c.raw {
			t.Fatalf("%v: raw = %q, want %q", c.parts, evs[0].Raw, c.raw)
		}
		if buffered != c.buf {
			t.Fatalf("%v: buffered %d, want %d", c.parts, buffered, c.buf)
		}
	}
}

// TestFieldParsing covers the field rules of lg_sse (first colon splits, one
// leading space is dropped, id/retry ignored, event name last wins).
func TestFieldParsing(t *testing.T) {
	evs, _ := Parse([]byte("event: a\nevent: b\ndata:  two\ndata: x:y\nretry: 10\n\n"))
	if len(evs) != 1 {
		t.Fatalf("events = %d", len(evs))
	}
	if evs[0].Name != "b" || !evs[0].HasName {
		t.Fatalf("name = %q (last event field wins)", evs[0].Name)
	}
	if string(evs[0].Data) != " two\nx:y" {
		t.Fatalf("data = %q", evs[0].Data)
	}
	if string(evs[0].Raw) != "event: a\nevent: b\ndata:  two\ndata: x:y\nretry: 10\n\n" {
		t.Fatalf("raw = %q", evs[0].Raw)
	}
}

// TestEventWithoutData checks that an event-only block is kept (lg_sse keeps it)
// while an id-only block is dropped.
func TestEventWithoutData(t *testing.T) {
	evs, _ := Parse([]byte("event: only\n\nid: 1\n\n"))
	if len(evs) != 1 {
		t.Fatalf("events = %d, want 1", len(evs))
	}
	if evs[0].HasData || evs[0].Name != "only" {
		t.Fatalf("event = %+v", evs[0])
	}
}

func TestIsDone(t *testing.T) {
	evs, _ := Parse(Done())
	if len(evs) != 1 || !evs[0].IsDone() {
		t.Fatalf("events = %+v", evs)
	}
}

// BenchmarkFeed2MB measures the incremental parser on a 2MB event delivered in
// 2000 chunks (the shape that used to be quadratic).
func BenchmarkFeed2MB(b *testing.B) {
	payload := bytes.Repeat([]byte("abcdefgh"), 256*1024)
	event := append([]byte("event: response.completed\r\ndata: {\"x\":\""), payload...)
	event = append(event, []byte("\"}\r\n\r\n")...)
	const chunks = 2000
	size := (len(event) + chunks - 1) / chunks
	parts := make([][]byte, 0, chunks)
	for i := 0; i < len(event); i += size {
		end := i + size
		if end > len(event) {
			end = len(event)
		}
		parts = append(parts, event[i:end])
	}
	b.SetBytes(int64(len(event)))
	b.ResetTimer()
	for n := 0; n < b.N; n++ {
		buf := NewBuffer()
		var count int
		for _, p := range parts {
			count += len(buf.Feed(p))
		}
		if count != 1 || buf.Buffered() != 0 {
			b.Fatalf("events = %d, buffered = %d", count, buf.Buffered())
		}
	}
}

func feedAll(parts [][]byte) ([]Event, int) {
	b := NewBuffer()
	var out []Event
	for _, p := range parts {
		out = append(out, b.Feed(p)...)
	}
	return out, b.Buffered()
}

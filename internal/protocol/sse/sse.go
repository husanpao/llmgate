// Package sse is a byte-faithful implementation of the Server-Sent Events
// framing used by litegate (Erlang module lg_sse).
//
// Two properties matter for protocol compatibility:
//
//   - Every parsed Event keeps Raw, the original block with line endings
//     normalized to \n and terminated by exactly one blank line. Same-protocol
//     forward paths emit Raw untouched, so event names, field order and unknown
//     fields of the upstream frame survive verbatim.
//   - Incremental parsing is linear in the number of bytes. A delimiter can
//     only start inside the last two buffered bytes, so Feed scans the new
//     chunk (plus that two byte seam) instead of rescanning the whole buffer.
//
// Delimiters follow the HTML/WHATWG event-stream rules as implemented by
// lg_sse: a blank line after \r\n normalization, i.e. \n\n, \n\r\n, \r\n\n or
// \r\n\r\n. A lone \r is not a line break.
package sse

import "bytes"

// Event is one parsed SSE block.
type Event struct {
	// Name is the value of the "event:" field; HasName reports whether the
	// field was present (an event may be named "" explicitly).
	Name    string
	HasName bool
	// Data is the value of the "data:" fields joined with \n; HasData reports
	// whether at least one data field was present ("data:" with no value counts).
	Data    []byte
	HasData bool
	// Raw is the whole block normalized to \n line endings and terminated by a
	// single blank line ("\n\n"). This is what same-protocol passthrough writes.
	Raw []byte
	// Comment reports a block that only contained comment lines (":..."); such
	// blocks are dropped by the parser and never returned, the field exists for
	// callers that build Events by hand.
	Comment bool
}

// IsDone reports the OpenAI terminator frame.
func (e *Event) IsDone() bool { return e.HasData && bytes.Equal(e.Data, donePayload) }

// Buffer is the incremental parser state.
type Buffer struct {
	buf  []byte
	scan int // offset already scanned for '\n'
}

// NewBuffer returns an empty parser state.
func NewBuffer() *Buffer { return &Buffer{} }

// Buffered returns the number of bytes of the not-yet-complete event. It is
// the value compared against sse_max_event_bytes upstream.
func (b *Buffer) Buffered() int { return len(b.buf) }

// Reset drops buffered bytes but keeps the allocation.
func (b *Buffer) Reset() {
	b.buf = b.buf[:0]
	b.scan = 0
}

// Feed appends data and returns the events completed by it. The returned Events
// own their memory; b may reuse its buffer afterwards.
func (b *Buffer) Feed(data []byte) []Event {
	if len(data) == 0 {
		return nil
	}
	b.buf = append(b.buf, data...)

	var events []Event
	pos := 0
	i := b.scan
	for {
		p := bytes.IndexByte(b.buf[i:], '\n')
		if p < 0 {
			i = len(b.buf)
			break
		}
		p += i
		j := p + 1
		if j >= len(b.buf) {
			i = p // need one more byte to classify the delimiter
			break
		}
		end := 0
		needMore := false
		switch b.buf[j] {
		case '\n':
			end = j + 1
		case '\r':
			if j+1 >= len(b.buf) {
				needMore = true
			} else if b.buf[j+1] == '\n' {
				end = j + 2
			}
		}
		if needMore {
			i = p
			break
		}
		if end == 0 {
			i = j // this \n does not open a delimiter; keep scanning after it
			continue
		}
		if ev, ok := parseBlock(b.buf[pos:end]); ok {
			events = append(events, ev)
		}
		pos = end
		i = end
	}

	if pos > 0 {
		n := copy(b.buf, b.buf[pos:])
		b.buf = b.buf[:n]
		b.scan = i - pos
		// Do not pin the largest event ever seen for the rest of a long stream.
		if cap(b.buf) > 64*1024 && len(b.buf)*8 < cap(b.buf) {
			fresh := make([]byte, len(b.buf))
			copy(fresh, b.buf)
			b.buf = fresh
		}
	} else {
		b.scan = i
	}
	return events
}

// Parse splits a finite buffer into events and the trailing incomplete bytes,
// mirroring lg_sse:parse/1.
func Parse(data []byte) ([]Event, []byte) {
	var events []Event
	pos := 0
	for pos < len(data) {
		end, ok := nextDelim(data, pos)
		if !ok {
			break
		}
		if ev, keep := parseBlock(data[pos:end]); keep {
			events = append(events, ev)
		}
		pos = end
	}
	rest := append([]byte(nil), data[pos:]...)
	return events, rest
}

// nextDelim returns the end offset (exclusive) of the first delimiter at or
// after from.
func nextDelim(b []byte, from int) (int, bool) {
	for {
		p := bytes.IndexByte(b[from:], '\n')
		if p < 0 {
			return 0, false
		}
		p += from
		j := p + 1
		if j >= len(b) {
			return 0, false
		}
		if b[j] == '\n' {
			return j + 1, true
		}
		if b[j] == '\r' && j+1 < len(b) && b[j+1] == '\n' {
			return j + 2, true
		}
		from = j
	}
}

// parseBlock normalizes one raw block (including its delimiter) and extracts the
// fields. ok is false for empty and comment-only blocks, which lg_sse drops.
func parseBlock(raw []byte) (Event, bool) {
	norm := normalize(raw)
	if len(norm) < 2 {
		return Event{}, false
	}
	block := norm[:len(norm)-2]

	var ev Event
	ev.Raw = norm
	sawField := false
	for len(block) > 0 {
		var line []byte
		if idx := bytes.IndexByte(block, '\n'); idx >= 0 {
			line = block[:idx]
			block = block[idx+1:]
		} else {
			line = block
			block = nil
		}
		if len(line) == 0 || line[0] == ':' {
			continue
		}
		name := line
		var value []byte
		if idx := bytes.IndexByte(line, ':'); idx >= 0 {
			name = line[:idx]
			value = line[idx+1:]
			if len(value) > 0 && value[0] == ' ' {
				value = value[1:]
			}
		}
		switch string(name) {
		case "event":
			ev.Name = string(value)
			ev.HasName = true
			sawField = true
		case "data":
			if ev.HasData {
				ev.Data = append(ev.Data, '\n')
				ev.Data = append(ev.Data, value...)
			} else {
				ev.Data = append([]byte(nil), value...)
				ev.HasData = true
			}
			sawField = true
		default:
			// id / retry and any extension field are not used by the gateway.
		}
	}
	if !sawField {
		return Event{}, false
	}
	return ev, true
}

// normalize converts \r\n to \n. A lone \r is left alone (it is content, not a
// line break). The input already ends with the delimiter, which normalizes to
// "\n\n", so callers derive the block by dropping the last two bytes.
func normalize(raw []byte) []byte {
	out := append([]byte(nil), raw...)
	if bytes.IndexByte(out, '\r') >= 0 {
		out = bytes.ReplaceAll(out, []byte("\r\n"), []byte("\n"))
	}
	return out
}

var donePayload = []byte("[DONE]")

// Encode writes a data-only frame (OpenAI style): "data: <payload>\n\n".
func Encode(data []byte) []byte {
	out := make([]byte, 0, len(data)+8)
	out = append(out, "data: "...)
	out = append(out, data...)
	return append(out, '\n', '\n')
}

// EncodeEvent writes a named frame (Anthropic style):
// "event: <name>\ndata: <payload>\n\n".
func EncodeEvent(name string, data []byte) []byte {
	out := make([]byte, 0, len(name)+len(data)+14)
	out = append(out, "event: "...)
	out = append(out, name...)
	out = append(out, '\n')
	out = append(out, "data: "...)
	out = append(out, data...)
	return append(out, '\n', '\n')
}

// Done returns "data: [DONE]\n\n".
func Done() []byte { return []byte("data: [DONE]\n\n") }

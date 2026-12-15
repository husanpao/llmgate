// Package jsonx contains the two JSON primitives the protocol layer needs:
// an Erlang-compatible writer and a small DOM reader that keeps the exact bytes
// of every value so unknown fields survive a round trip.
package jsonx

import (
	"bytes"
	"math"
	"sort"
	"strconv"
	"unicode/utf8"
)

const hexDigits = "0123456789abcdef"

// Writer emits compact JSON.
//
// Object members are written in lexicographic key order regardless of call
// order. That is what litegate produces: the Erlang gateway encodes maps with
// json:encode, which serializes maps:to_list/1, i.e. key order for maps of up to
// 32 entries. Verified against a live gateway (2026-12, v1.7.4): a converted
// Anthropic response emitted {"content":…,"id":…,…,"type":…,"usage":…} and a
// tool input arrived as {"a":2,"m":3,"z":1} although the upstream model produced
// {"z":1,"a":2,"m":3}. Sorting here makes synthesized frames byte-comparable
// with litegate's.
//
// Limitation: maps with more than 32 entries iterate in hash order in Erlang, so
// parity there is not achievable (and not meaningful); such payloads are usually
// upstream-supplied raw values anyway.
//
// The writer performs no reflection and no intermediate maps.
type Writer struct {
	buf   []byte
	stack []container
	key   bool // a key was just written, next call writes its value
}

type span struct {
	key   string
	start int // offset of the key inside buf
	end   int // offset just after the value
}

type container struct {
	array    bool
	first    bool
	body     int    // offset just after '{' or '['
	members  []span // object members completed so far
	keyStart int    // offset of the open member's key
	curKey   string
	hasKey   bool
}

// NewWriter returns an empty writer.
func NewWriter() *Writer {
	return &Writer{}
}

// Reset clears the writer but keeps the allocated buffer.
func (w *Writer) Reset() {
	w.buf = w.buf[:0]
	w.stack = w.stack[:0]
	w.key = false
}

// Bytes returns the encoded buffer. The slice is only valid until the next
// write.
func (w *Writer) Bytes() []byte { return w.buf }

func (w *Writer) valuePrefix() {
	if w.key {
		w.key = false
		return
	}
	if n := len(w.stack); n > 0 {
		top := &w.stack[n-1]
		if top.first {
			top.first = false
		} else {
			w.buf = append(w.buf, ',')
		}
	}
}

// BeginObject writes '{' and starts a new object.
func (w *Writer) BeginObject() *Writer {
	w.valuePrefix()
	w.buf = append(w.buf, '{')
	w.stack = append(w.stack, container{first: true, body: len(w.buf)})
	return w
}

// EndObject closes the current object, sorting its members by key.
func (w *Writer) EndObject() *Writer {
	n := len(w.stack)
	top := w.stack[n-1]
	if top.hasKey {
		top.members = append(top.members, span{key: top.curKey, start: top.keyStart, end: len(w.buf)})
	}
	w.stack = w.stack[:n-1]
	if len(top.members) > 1 {
		sort.SliceStable(top.members, func(i, j int) bool {
			return top.members[i].key < top.members[j].key
		})
		body := make([]byte, 0, len(w.buf)-top.body)
		for i, m := range top.members {
			if i > 0 {
				body = append(body, ',')
			}
			body = append(body, w.buf[m.start:m.end]...)
		}
		w.buf = append(w.buf[:top.body], body...)
	}
	w.buf = append(w.buf, '}')
	return w
}

// BeginArray writes '[' and starts a new array.
func (w *Writer) BeginArray() *Writer {
	w.valuePrefix()
	w.buf = append(w.buf, '[')
	w.stack = append(w.stack, container{array: true, first: true, body: len(w.buf)})
	return w
}

// EndArray closes the current array. Array order is preserved.
func (w *Writer) EndArray() *Writer {
	w.stack = w.stack[:len(w.stack)-1]
	w.buf = append(w.buf, ']')
	return w
}

// Key writes an object key (including the separating comma and colon).
func (w *Writer) Key(k string) *Writer {
	if n := len(w.stack); n > 0 {
		top := &w.stack[n-1]
		if top.hasKey {
			top.members = append(top.members, span{key: top.curKey, start: top.keyStart, end: len(w.buf)})
		}
		if top.first {
			top.first = false
		} else {
			w.buf = append(w.buf, ',')
		}
		top.keyStart = len(w.buf)
		top.curKey = k
		top.hasKey = true
	}
	w.buf = AppendString(w.buf, k)
	w.buf = append(w.buf, ':')
	w.key = true
	return w
}

// Str writes a JSON string value.
func (w *Writer) Str(s string) *Writer {
	w.valuePrefix()
	w.buf = AppendString(w.buf, s)
	return w
}

// Raw writes an already encoded JSON value verbatim. It is the escape hatch for
// json.RawMessage fields and for numbers kept in their original textual form.
func (w *Writer) Raw(b []byte) *Writer {
	w.valuePrefix()
	w.buf = append(w.buf, b...)
	return w
}

// Int writes an integer value.
func (w *Writer) Int(n int64) *Writer {
	w.valuePrefix()
	w.buf = strconv.AppendInt(w.buf, n, 10)
	return w
}

// Float writes a float value. Integral values keep a ".0" suffix, matching
// Erlang's json:encode (verified on the live gateway: `"cost":0.0`).
// Float writes a float the way Erlang's float_to_binary(F, [short]) does:
// shortest round-trip digits, a ".0" on integral values and exponents without
// sign padding or leading zeros ("0.7", "0.0", "20.0", "1.0e-7"). Observed on the
// live gateway: /api/health emits 0.8888888888888888 and 2.0, /api/live/state
// 20.3, /api/usage and log cost 0.0. The exponent band above 1e16 is the one
// place Erlang and Go disagree on notation (Erlang keeps fixed notation longer);
// no protocol payload reaches it - sampling parameters are client-floats near 0..2.
func (w *Writer) Float(f float64) *Writer {
	w.valuePrefix()
	w.buf = appendFloat(w.buf, f)
	return w
}

func appendFloat(dst []byte, f float64) []byte {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return append(dst, "null"...) // JSON cannot express these
	}
	var scratch [40]byte
	b := strconv.AppendFloat(scratch[:0], f, 'g', -1, 64)
	e := bytes.IndexAny(b, "eE")
	if e < 0 {
		dst = append(dst, b...)
		if bytes.IndexByte(b, '.') < 0 {
			dst = append(dst, '.', '0')
		}
		return dst
	}
	exp := b[e+1:]
	neg := false
	if len(exp) > 0 && (exp[0] == '+' || exp[0] == '-') {
		neg = exp[0] == '-'
		exp = exp[1:]
	}
	for len(exp) > 1 && exp[0] == '0' {
		exp = exp[1:]
	}
	dst = append(dst, b[:e]...)
	if bytes.IndexByte(b[:e], '.') < 0 {
		dst = append(dst, '.', '0')
	}
	dst = append(dst, 'e')
	if neg {
		dst = append(dst, '-')
	}
	return append(dst, exp...)
}

// Bool writes true or false.
func (w *Writer) Bool(b bool) *Writer {
	w.valuePrefix()
	if b {
		w.buf = append(w.buf, "true"...)
	} else {
		w.buf = append(w.buf, "false"...)
	}
	return w
}

// Null writes null.
func (w *Writer) Null() *Writer {
	w.valuePrefix()
	w.buf = append(w.buf, "null"...)
	return w
}

// KeyStr writes "k":"v".
func (w *Writer) KeyStr(k, v string) *Writer { return w.Key(k).Str(v) }

// KeyRaw writes "k":<raw>.
func (w *Writer) KeyRaw(k string, v []byte) *Writer { return w.Key(k).Raw(v) }

// KeyInt writes "k":n.
func (w *Writer) KeyInt(k string, n int64) *Writer { return w.Key(k).Int(n) }

// KeyBool writes "k":true|false.
func (w *Writer) KeyBool(k string, b bool) *Writer { return w.Key(k).Bool(b) }

// KeyNull writes "k":null.
func (w *Writer) KeyNull(k string) *Writer { return w.Key(k).Null() }

// AppendString appends s as a quoted JSON string.
func AppendString(dst []byte, s string) []byte {
	dst = append(dst, '"')
	start := 0
	for i := 0; i < len(s); {
		c := s[i]
		if c < utf8.RuneSelf {
			if c >= 0x20 && c != '"' && c != '\\' {
				i++
				continue
			}
			dst = append(dst, s[start:i]...)
			switch c {
			case '"':
				dst = append(dst, '\\', '"')
			case '\\':
				dst = append(dst, '\\', '\\')
			case '\n':
				dst = append(dst, '\\', 'n')
			case '\r':
				dst = append(dst, '\\', 'r')
			case '\t':
				dst = append(dst, '\\', 't')
			case '\b':
				dst = append(dst, '\\', 'b')
			case '\f':
				dst = append(dst, '\\', 'f')
			default:
				dst = append(dst, '\\', 'u', '0', '0', hexDigits[c>>4], hexDigits[c&0xf])
			}
			i++
			start = i
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			dst = append(dst, s[start:i]...)
			dst = append(dst, `\ufffd`...)
			i++
			start = i
			continue
		}
		i += size
	}
	dst = append(dst, s[start:]...)
	return append(dst, '"')
}

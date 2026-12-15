package jsonx

import (
	"errors"
	"strconv"
	"unicode/utf16"
	"unicode/utf8"
)

// Kind is the type of a parsed JSON value.
type Kind uint8

const (
	Null Kind = iota
	Bool
	Number
	String
	Array
	Object
)

// Member is one key/value pair of an object; order is preserved.
type Member struct {
	Key string
	Val Value
}

// Value is a parsed JSON value. Raw always holds the exact input bytes of the
// value, so callers that only need to forward it (unknown fields, tool
// arguments, usage objects) never re-encode.
type Value struct {
	Kind Kind
	Str  string  // String
	Num  string  // Number, original textual form
	Bool bool    // Bool
	Arr  []Value // Array
	Obj  []Member
	Raw  []byte
}

// ErrSyntax is returned for malformed input.
var ErrSyntax = errors.New("jsonx: invalid JSON")

const maxDepth = 256

// Compact re-encodes raw JSON without insignificant whitespace, keeping the
// member order of the input. It is used where litegate re-encodes a decoded
// value (for example tool call arguments).
func Compact(raw []byte) ([]byte, bool) {
	v, err := Parse(raw)
	if err != nil {
		return nil, false
	}
	w := NewWriter()
	writeValue(w, &v)
	return append([]byte(nil), w.Bytes()...), true
}

func writeValue(w *Writer, v *Value) {
	switch v.Kind {
	case Null:
		w.Null()
	case Bool:
		w.Bool(v.Bool)
	case Number:
		w.Raw([]byte(v.Num))
	case String:
		w.Str(v.Str)
	case Array:
		w.BeginArray()
		for i := range v.Arr {
			writeValue(w, &v.Arr[i])
		}
		w.EndArray()
	case Object:
		w.BeginObject()
		for i := range v.Obj {
			w.Key(v.Obj[i].Key)
			writeValue(w, &v.Obj[i].Val)
		}
		w.EndObject()
	}
}

// Encode builds a JSON value with fn and returns a copy of the bytes.
func Encode(fn func(w *Writer)) []byte {
	w := NewWriter()
	fn(w)
	return append([]byte(nil), w.Bytes()...)
}

// Parse decodes exactly one JSON value; trailing whitespace is allowed but any
// other trailing byte is rejected.
func Parse(b []byte) (Value, error) {
	p := parser{b: b}
	p.skipSpace()
	v, err := p.value(0)
	if err != nil {
		return Value{}, err
	}
	p.skipSpace()
	if p.i != len(p.b) {
		return Value{}, ErrSyntax
	}
	return v, nil
}

// Get returns the member value for key (last one wins, like most parsers).
func (v *Value) Get(key string) (*Value, bool) {
	if v == nil || v.Kind != Object {
		return nil, false
	}
	for i := len(v.Obj) - 1; i >= 0; i-- {
		if v.Obj[i].Key == key {
			return &v.Obj[i].Val, true
		}
	}
	return nil, false
}

// Int returns the value as int64 when it is an integer number.
func (v *Value) Int() (int64, bool) {
	if v == nil || v.Kind != Number {
		return 0, false
	}
	n, err := strconv.ParseInt(v.Num, 10, 64)
	if err != nil {
		return 0, false
	}
	return n, true
}

// StringVal returns the string value, or "" when the value is not a string.
func (v *Value) StringVal() string {
	if v == nil || v.Kind != String {
		return ""
	}
	return v.Str
}

type parser struct {
	b []byte
	i int
}

func (p *parser) skipSpace() {
	for p.i < len(p.b) {
		switch p.b[p.i] {
		case ' ', '\t', '\n', '\r':
			p.i++
		default:
			return
		}
	}
}

func (p *parser) value(depth int) (Value, error) {
	if depth > maxDepth {
		return Value{}, ErrSyntax
	}
	if p.i >= len(p.b) {
		return Value{}, ErrSyntax
	}
	start := p.i
	switch c := p.b[p.i]; {
	case c == '{':
		return p.object(depth, start)
	case c == '[':
		return p.array(depth, start)
	case c == '"':
		s, err := p.str()
		if err != nil {
			return Value{}, err
		}
		return Value{Kind: String, Str: s, Raw: p.b[start:p.i]}, nil
	case c == 't':
		if p.lit("true") {
			return Value{Kind: Bool, Bool: true, Raw: p.b[start:p.i]}, nil
		}
	case c == 'f':
		if p.lit("false") {
			return Value{Kind: Bool, Raw: p.b[start:p.i]}, nil
		}
	case c == 'n':
		if p.lit("null") {
			return Value{Kind: Null, Raw: p.b[start:p.i]}, nil
		}
	case c == '-' || (c >= '0' && c <= '9'):
		if err := p.number(); err != nil {
			return Value{}, err
		}
		return Value{Kind: Number, Num: string(p.b[start:p.i]), Raw: p.b[start:p.i]}, nil
	}
	return Value{}, ErrSyntax
}

func (p *parser) object(depth, start int) (Value, error) {
	p.i++ // '{'
	v := Value{Kind: Object}
	p.skipSpace()
	if p.i < len(p.b) && p.b[p.i] == '}' {
		p.i++
		v.Raw = p.b[start:p.i]
		return v, nil
	}
	for {
		p.skipSpace()
		if p.i >= len(p.b) || p.b[p.i] != '"' {
			return Value{}, ErrSyntax
		}
		key, err := p.str()
		if err != nil {
			return Value{}, err
		}
		p.skipSpace()
		if p.i >= len(p.b) || p.b[p.i] != ':' {
			return Value{}, ErrSyntax
		}
		p.i++
		p.skipSpace()
		val, err := p.value(depth + 1)
		if err != nil {
			return Value{}, err
		}
		v.Obj = append(v.Obj, Member{Key: key, Val: val})
		p.skipSpace()
		if p.i >= len(p.b) {
			return Value{}, ErrSyntax
		}
		switch p.b[p.i] {
		case ',':
			p.i++
		case '}':
			p.i++
			v.Raw = p.b[start:p.i]
			return v, nil
		default:
			return Value{}, ErrSyntax
		}
	}
}

func (p *parser) array(depth, start int) (Value, error) {
	p.i++ // '['
	v := Value{Kind: Array}
	p.skipSpace()
	if p.i < len(p.b) && p.b[p.i] == ']' {
		p.i++
		v.Raw = p.b[start:p.i]
		return v, nil
	}
	for {
		p.skipSpace()
		val, err := p.value(depth + 1)
		if err != nil {
			return Value{}, err
		}
		v.Arr = append(v.Arr, val)
		p.skipSpace()
		if p.i >= len(p.b) {
			return Value{}, ErrSyntax
		}
		switch p.b[p.i] {
		case ',':
			p.i++
		case ']':
			p.i++
			v.Raw = p.b[start:p.i]
			return v, nil
		default:
			return Value{}, ErrSyntax
		}
	}
}

func (p *parser) lit(s string) bool {
	if len(p.b)-p.i < len(s) || string(p.b[p.i:p.i+len(s)]) != s {
		return false
	}
	p.i += len(s)
	return true
}

func (p *parser) number() error {
	i := p.i
	if i < len(p.b) && p.b[i] == '-' {
		i++
	}
	if i >= len(p.b) {
		return ErrSyntax
	}
	switch c := p.b[i]; {
	case c == '0':
		i++
	case c >= '1' && c <= '9':
		for i < len(p.b) && p.b[i] >= '0' && p.b[i] <= '9' {
			i++
		}
	default:
		return ErrSyntax
	}
	if i < len(p.b) && p.b[i] == '.' {
		i++
		frac := 0
		for i < len(p.b) && p.b[i] >= '0' && p.b[i] <= '9' {
			i++
			frac++
		}
		if frac == 0 {
			return ErrSyntax
		}
	}
	if i < len(p.b) && (p.b[i] == 'e' || p.b[i] == 'E') {
		i++
		if i < len(p.b) && (p.b[i] == '+' || p.b[i] == '-') {
			i++
		}
		exp := 0
		for i < len(p.b) && p.b[i] >= '0' && p.b[i] <= '9' {
			i++
			exp++
		}
		if exp == 0 {
			return ErrSyntax
		}
	}
	p.i = i
	return nil
}

// str parses a JSON string and unescapes it. Unescaped strings are still
// copied into a Go string (strings are immutable), which guarantees the DOM
// never keeps a reference to the upstream read buffer.
func (p *parser) str() (string, error) {
	p.i++ // opening quote
	start := p.i
	// Fast path: no escapes.
	for p.i < len(p.b) {
		c := p.b[p.i]
		if c == '"' {
			s := string(p.b[start:p.i])
			p.i++
			return s, nil
		}
		if c == '\\' {
			break
		}
		if c < 0x20 {
			return "", ErrSyntax
		}
		p.i++
	}
	if p.i >= len(p.b) {
		return "", ErrSyntax
	}
	buf := make([]byte, 0, len(p.b)-start)
	buf = append(buf, p.b[start:p.i]...)
	for {
		if p.i >= len(p.b) {
			return "", ErrSyntax
		}
		c := p.b[p.i]
		switch {
		case c == '"':
			p.i++
			return string(buf), nil
		case c == '\\':
			p.i++
			if p.i >= len(p.b) {
				return "", ErrSyntax
			}
			switch p.b[p.i] {
			case '"':
				buf = append(buf, '"')
			case '\\':
				buf = append(buf, '\\')
			case '/':
				buf = append(buf, '/')
			case 'b':
				buf = append(buf, '\b')
			case 'f':
				buf = append(buf, '\f')
			case 'n':
				buf = append(buf, '\n')
			case 'r':
				buf = append(buf, '\r')
			case 't':
				buf = append(buf, '\t')
			case 'u':
				r, ok := hex4(p.b, p.i)
				if !ok {
					return "", ErrSyntax
				}
				p.i += 5 // 'u' + 4 hex digits
				if utf16.IsSurrogate(r) {
					// Try to combine with an immediately following \uXXXX low surrogate.
					if p.i+5 < len(p.b) && p.b[p.i] == '\\' && p.b[p.i+1] == 'u' {
						if r2, ok2 := hex4(p.b, p.i+1); ok2 {
							if dec := utf16.DecodeRune(r, r2); dec != utf8.RuneError {
								buf = utf8.AppendRune(buf, dec)
								p.i += 6
								continue
							}
						}
					}
					r = utf8.RuneError
				}
				buf = utf8.AppendRune(buf, r)
				continue
			default:
				return "", ErrSyntax
			}
			p.i++
		case c < 0x20:
			return "", ErrSyntax
		default:
			buf = append(buf, c)
			p.i++
		}
	}
}

// hex4 parses 4 hex digits at b[i] (i points at 'u').
func hex4(b []byte, i int) (rune, bool) {
	if i+4 >= len(b) {
		return 0, false
	}
	var r rune
	for k := 1; k <= 4; k++ {
		c := b[i+k]
		var d rune
		switch {
		case c >= '0' && c <= '9':
			d = rune(c - '0')
		case c >= 'a' && c <= 'f':
			d = rune(c-'a') + 10
		case c >= 'A' && c <= 'F':
			d = rune(c-'A') + 10
		default:
			return 0, false
		}
		r = r<<4 | d
	}
	return r, true
}

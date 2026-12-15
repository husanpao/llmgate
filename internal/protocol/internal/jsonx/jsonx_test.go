package jsonx

import (
	"math"
	"strings"
	"testing"
)

func TestWriterOrderAndEscapes(t *testing.T) {
	got := Encode(func(w *Writer) {
		w.BeginObject()
		w.KeyStr("id", "a")
		w.KeyInt("n", 7)
		w.Key("arr").BeginArray().Str("x\ny").Int(-1).Null().Bool(true).EndArray()
		w.Key("f").Float(1.0)
		w.Key("g").Float(0.25)
		w.Key("nested").BeginObject().KeyStr("k", `"quoted"`).EndObject()
		w.EndObject()
	})
	want := `{"arr":["x\ny",-1,null,true],"f":1.0,"g":0.25,"id":"a","n":7,"nested":{"k":"\"quoted\""}}`
	if string(got) != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

// TestFloatFormat pins the Erlang float_to_binary(F, [short]) style. The values
// marked "live" were read from the running gateway's own JSON output
// (/api/health, /api/usage, /api/live/state, /api/catalog/models); the exponent
// cases follow the same formatter but could not be produced by a reachable
// payload.
func TestFloatFormat(t *testing.T) {
	cases := []struct {
		in   float64
		want string
	}{
		{0, "0.0"},       // live: /api/usage cost
		{2, "2.0"},       // live: /api/health
		{-2, "-2.0"},     // live: catalog price
		{20.3, "20.3"},   // live: /api/live/state
		{0.003, "0.003"}, // live: catalog price
		{0.075, "0.075"}, // live: catalog price
		{0.7, "0.7"},     // converted temperature
		{0.8888888888888888, "0.8888888888888888"}, // live: /api/health
		{0.9285714285714286, "0.9285714285714286"}, // live: /api/health
		{1e-7, "1.0e-7"},
		{1e-5, "1.0e-5"},
		{1.5e-9, "1.5e-9"},
		{1e20, "1.0e20"},
	}
	for _, c := range cases {
		if got := string(Encode(func(w *Writer) { w.Float(c.in) })); got != c.want {
			t.Errorf("Float(%v) = %s, want %s", c.in, got, c.want)
		}
	}
	if got := string(Encode(func(w *Writer) { w.Float(math.NaN()) })); got != "null" {
		t.Errorf("NaN = %s, want null", got)
	}
}

func TestWriterUnionEscape(t *testing.T) {
	got := Encode(func(w *Writer) { w.Str("\x01\x1f\u00e9") })
	if !strings.Contains(string(got), `\u0001\u001f`) {
		t.Fatalf("control characters must be escaped: %s", got)
	}
	if !strings.Contains(string(got), "é") {
		t.Fatalf("non-ASCII must be kept as UTF-8: %s", got)
	}
}

func TestParseAndGet(t *testing.T) {
	v, err := Parse([]byte(`{"a":1,"b":[{"c":"x"}],"d":null,"e":"\u00e9\ud83d\ude00"}`))
	if err != nil {
		t.Fatal(err)
	}
	if n, ok := v.Get("a"); !ok || n.Kind != Number || n.Num != "1" {
		t.Fatalf("a = %+v", n)
	}
	b, _ := v.Get("b")
	if b.Kind != Array || len(b.Arr) != 1 {
		t.Fatalf("b = %+v", b)
	}
	c, _ := b.Arr[0].Get("c")
	if c.Str != "x" {
		t.Fatalf("c = %+v", c)
	}
	e, _ := v.Get("e")
	if e.Str != "é😀" {
		t.Fatalf("escape handling = %q", e.Str)
	}
	if _, ok := v.Get("zzz"); ok {
		t.Fatal("missing key must not resolve")
	}
}

func TestParseRejects(t *testing.T) {
	bad := []string{``, `{`, `[1,]`, `{"a"}`, `"unterminated`, `tru`, `01`, `{} {}`}
	for _, in := range bad {
		if _, err := Parse([]byte(in)); err == nil {
			t.Fatalf("%q must not parse", in)
		}
	}
}

func TestCompact(t *testing.T) {
	got, ok := Compact([]byte(" { \"b\" : 1 , \"a\" : [ 2, 3 ] } "))
	if !ok {
		t.Fatal("compact failed")
	}
	// Whitespace is removed and members are sorted, like litegate's re-encode.
	if string(got) != `{"a":[2,3],"b":1}` {
		t.Fatalf("compact = %s", got)
	}
}

func TestCompactInvalid(t *testing.T) {
	if _, ok := Compact([]byte("not json")); ok {
		t.Fatal("invalid input must not compact")
	}
}

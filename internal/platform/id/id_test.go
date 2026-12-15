package id

import (
	"strings"
	"testing"
	"time"
)

func TestNewShape(t *testing.T) {
	got := New("key")
	if !strings.HasPrefix(got, "key_") {
		t.Fatalf("prefix: %s", got)
	}
	body := strings.TrimPrefix(got, "key_")
	if len(body) != 26 {
		t.Fatalf("expected 26 base32 characters, got %d (%s)", len(body), body)
	}
	for _, r := range body {
		if !strings.ContainsRune(Alphabet, r) {
			t.Fatalf("character %q is not in the alphabet", r)
		}
	}
}

func TestNewIsTimeOrdered(t *testing.T) {
	first := New("log")
	time.Sleep(2 * time.Millisecond)
	second := New("log")
	if first >= second {
		t.Fatalf("identifiers must sort by creation time: %s >= %s", first, second)
	}
}

func TestNewIsUnique(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 200; i++ {
		id := New("k")
		if seen[id] {
			t.Fatalf("duplicate id: %s", id)
		}
		seen[id] = true
	}
}

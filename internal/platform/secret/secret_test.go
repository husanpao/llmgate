package secret

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testKeyring(t *testing.T) *Keyring {
	t.Helper()
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i)
	}
	k, err := New(key)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestEncryptRoundTrip(t *testing.T) {
	k := testKeyring(t)
	plain := "sk-upstream-secret"
	enc, err := k.Encrypt(plain)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(enc, "v1:") {
		t.Fatalf("ciphertext must start with v1:, got %q", enc)
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(enc, "v1:"))
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) < 12+16 {
		t.Fatalf("ciphertext too short: %d", len(raw))
	}
	got, err := k.Decrypt(enc)
	if err != nil {
		t.Fatal(err)
	}
	if got != plain {
		t.Fatalf("round trip: %q", got)
	}
	// A second encryption uses a fresh IV.
	enc2, _ := k.Encrypt(plain)
	if enc == enc2 {
		t.Fatal("IV must be random per encryption")
	}
}

func TestDecryptRejectsTampering(t *testing.T) {
	k := testKeyring(t)
	enc, err := k.Encrypt("value")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(enc, "v1:"))
	raw[len(raw)-1] ^= 0xff
	if _, err := k.Decrypt("v1:" + base64.StdEncoding.EncodeToString(raw)); err == nil {
		t.Fatal("tampered ciphertext must fail")
	}
	if _, err := k.Decrypt("v2:abc"); err == nil {
		t.Fatal("unknown format must fail")
	}
	if _, err := k.Decrypt("v1:!!!"); err == nil {
		t.Fatal("bad base64 must fail")
	}
}

func TestPasswordHashAndVerify(t *testing.T) {
	hash, err := HashPassword("correct-horse")
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(hash, "$")
	if len(parts) != 4 || parts[0] != "pbkdf2-sha256" || parts[1] != "210000" {
		t.Fatalf("unexpected hash format: %s", hash)
	}
	if !VerifyPassword("correct-horse", hash) {
		t.Fatal("verify failed")
	}
	if VerifyPassword("wrong", hash) {
		t.Fatal("wrong password accepted")
	}
	for _, bad := range []string{"", "pbkdf2-sha256$1$2$3", "bcrypt$x$y$z", "pbkdf2-sha256$0$a$b"} {
		if VerifyPassword("x", bad) {
			t.Fatalf("malformed hash accepted: %q", bad)
		}
	}
}

func TestRandomTokenShape(t *testing.T) {
	token, err := RandomToken("lgk-")
	if err != nil {
		t.Fatal(err)
	}
	// 4 byte prefix + base64url of 24 bytes without padding = 32 characters.
	if len(token) != 36 {
		t.Fatalf("gateway key length: %d (%q)", len(token), token)
	}
	if !strings.HasPrefix(token, "lgk-") {
		t.Fatalf("prefix: %q", token)
	}
	if strings.ContainsAny(token[4:], "+/=") {
		t.Fatalf("token must be base64url without padding: %q", token)
	}
	if token[:12] == "" {
		t.Fatal("prefix slice")
	}
}

func TestHashToken(t *testing.T) {
	if got := HashToken("abc"); got != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Fatalf("sha256 hex mismatch: %s", got)
	}
}

func TestMACPurposeSeparation(t *testing.T) {
	k := testKeyring(t)
	a := k.MAC("redact", []byte("value"))
	b := k.MAC("other", []byte("value"))
	if string(a) == string(b) {
		t.Fatal("different purposes must derive different digests")
	}
	if string(a) != string(k.MAC("redact", []byte("value"))) {
		t.Fatal("MAC must be deterministic")
	}
}

func TestLoadFromEnv(t *testing.T) {
	key := base64.StdEncoding.EncodeToString(make([]byte, 32))
	k, err := Load(func(name string) (string, bool) {
		if name == "LITEGATE_ENCRYPTION_KEY" {
			return key, true
		}
		return "", false
	}, t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := k.Encrypt("x"); err != nil {
		t.Fatal(err)
	}
	bad, _ := Load(func(string) (string, bool) { return "not-base64", true }, t.TempDir(), nil)
	if bad != nil {
		t.Fatal("invalid key must be rejected")
	}
}

func TestLoadCreatesSecretFile(t *testing.T) {
	dir := t.TempDir()
	var warned bool
	k, err := Load(func(string) (string, bool) { return "", false }, dir, func(string, ...any) { warned = true })
	if err != nil {
		t.Fatal(err)
	}
	if !warned {
		t.Fatal("generating the key must warn")
	}
	path := filepath.Join(dir, "secret.key")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("secret.key mode: %v", info.Mode().Perm())
	}
	// Reloading must reuse the same key.
	k2, err := Load(func(string) (string, bool) { return "", false }, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	enc, err := k.Encrypt("shared")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := k2.Decrypt(enc); err != nil || got != "shared" {
		t.Fatalf("reloaded key cannot decrypt: %v", err)
	}
}

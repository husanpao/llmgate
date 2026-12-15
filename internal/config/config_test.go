package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

type memStore struct {
	values map[string]json.RawMessage
}

func newMemStore() *memStore { return &memStore{values: map[string]json.RawMessage{}} }

func (m *memStore) Setting(key string) (json.RawMessage, bool, error) {
	v, ok := m.values[key]
	return v, ok, nil
}

func (m *memStore) SetSetting(key string, value json.RawMessage) error {
	m.values[key] = value
	return nil
}

func (m *memStore) DeleteSetting(key string) error {
	delete(m.values, key)
	return nil
}

func envMap(pairs map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) {
		v, ok := pairs[k]
		return v, ok
	}
}

// Every key of the reference implementation must be present exactly once.
func TestSpecsAreComplete(t *testing.T) {
	if len(Specs) != 87 {
		t.Fatalf("expected 87 configuration keys, got %d", len(Specs))
	}
	seen := map[string]bool{}
	for _, s := range Specs {
		if seen[s.Key] {
			t.Fatalf("duplicate key %q", s.Key)
		}
		seen[s.Key] = true
		if !sortable(s.Key) {
			t.Fatalf("keys must be sorted, %q breaks the order", s.Key)
		}
		switch s.Kind {
		case KindInt:
			if _, ok := s.Default.(int64); !ok {
				t.Fatalf("%q default is not int64", s.Key)
			}
		case KindFloat:
			if _, ok := s.Default.(float64); !ok {
				t.Fatalf("%q default is not float64", s.Key)
			}
		case KindBool:
			if _, ok := s.Default.(bool); !ok {
				t.Fatalf("%q default is not bool", s.Key)
			}
		case KindString, KindEnum:
			if _, ok := s.Default.(string); !ok {
				t.Fatalf("%q default is not string", s.Key)
			}
		}
	}
}

func sortable(key string) bool {
	for i := range Specs {
		if Specs[i].Key == key {
			if i == 0 {
				return true
			}
			return Specs[i-1].Key < key
		}
	}
	return false
}

func TestDefaultsMatchReference(t *testing.T) {
	r := New()
	cases := map[string]any{
		"http_port":           int64(4000),
		"http_bind":           "127.0.0.1",
		"console_auth":        false,
		"session_ttl_ms":      int64(604800000),
		"max_body_bytes":      int64(33554432),
		"user_agent":          "BeamAI LiteGate",
		"out_rate_factor":     0.7,
		"redact_ner_on_fail":  "rules",
		"alert_language":      "zh",
		"allow_insecure_bind": false,
	}
	for k, want := range cases {
		got := r.Get(k)
		if got != want {
			t.Fatalf("%s: got %#v, want %#v", k, got, want)
		}
	}
	if v, src := r.Lookup("console_auth"); v != false || src != SourceDefault {
		t.Fatalf("unexpected default resolution: %v %v", v, src)
	}
}

func TestEnvLayerAndTypes(t *testing.T) {
	r := New(WithEnvLookup(envMap(map[string]string{
		"LITEGATE_HTTP_PORT":       "8080",
		"LITEGATE_CONSOLE_AUTH":    "YES",
		"LITEGATE_OUT_RATE_FACTOR": "1",
		"LITEGATE_HTTP_BIND":       "0.0.0.0",
		"LITEGATE_ALERT_LANGUAGE":  "en",
	})))
	if got := r.Int("http_port"); got != 8080 {
		t.Fatalf("http_port: %d", got)
	}
	if !r.Bool("console_auth") {
		t.Fatal("console_auth should be true")
	}
	if got := r.Float("out_rate_factor"); got != 1 {
		t.Fatalf("out_rate_factor: %v", got)
	}
	if got := r.Str("http_bind"); got != "0.0.0.0" {
		t.Fatalf("http_bind: %s", got)
	}
	if _, src := r.Lookup("http_port"); src != SourceEnv {
		t.Fatalf("source: %s", src)
	}
}

func TestInvalidEnvFallsBack(t *testing.T) {
	r := New(WithEnvLookup(envMap(map[string]string{
		"LITEGATE_HTTP_PORT":    "not-a-number",
		"LITEGATE_CONSOLE_AUTH": "maybe",
	})))
	if got := r.Int("http_port"); got != 4000 {
		t.Fatalf("http_port: %d", got)
	}
	if r.Bool("console_auth") {
		t.Fatal("console_auth should fall back to false")
	}
	issues := r.CheckEnv()
	if len(issues) != 2 {
		t.Fatalf("expected 2 issues, got %v", issues)
	}
}

func TestFileLayerAndPrecedence(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	body := `{"http_port": 9000, "out_rate_factor": 2, "unknown_key": 1, "tls_enabled": "nope"}`
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	var warnings int
	r := New(
		WithEnvLookup(envMap(map[string]string{"LITEGATE_HTTP_PORT": "8000"})),
		WithLogger(func(string, ...any) { warnings++ }),
	)
	if err := r.LoadFile(path); err != nil {
		t.Fatal(err)
	}
	if got := r.Int("http_port"); got != 8000 {
		t.Fatalf("env must win over file: %d", got)
	}
	if got := r.Float("out_rate_factor"); got != 2 {
		t.Fatalf("file layer: %v", got)
	}
	if v, src := r.Lookup("out_rate_factor"); v != 2.0 || src != SourceApp {
		t.Fatalf("source: %v %v", v, src)
	}
	if warnings != 2 {
		t.Fatalf("expected warnings for unknown key and bad type, got %d", warnings)
	}
}

func TestRuntimeLayerWins(t *testing.T) {
	st := newMemStore()
	r := New(WithEnvLookup(envMap(map[string]string{"LITEGATE_HTTP_PORT": "8000"})))
	r.AttachStore(st)
	if err := r.Set("http_port", 8081); err != nil {
		t.Fatal(err)
	}
	if v, src := r.Lookup("http_port"); v != int64(8081) || src != SourceRuntime {
		t.Fatalf("runtime layer: %v %v", v, src)
	}
	if err := r.Unset("http_port"); err != nil {
		t.Fatal(err)
	}
	if v, src := r.Lookup("http_port"); v != int64(8000) || src != SourceEnv {
		t.Fatalf("after unset: %v %v", v, src)
	}
}

func TestCoerceRules(t *testing.T) {
	r := New()
	ok := []struct {
		key  string
		in   any
		want any
	}{
		{"http_port", json.Number("5"), int64(5)},
		{"http_port", 7, int64(7)},
		{"out_rate_factor", json.Number("5"), 5.0},
		{"out_rate_factor", 1, 1.0},
		{"console_auth", true, true},
		{"user_agent", "ua", "ua"},
		{"out_rate_wait", "fail", "fail"},
	}
	for _, c := range ok {
		got, err := r.Coerce(c.key, c.in)
		if err != nil {
			t.Fatalf("%s: %v", c.key, err)
		}
		if got != c.want {
			t.Fatalf("%s: got %#v, want %#v", c.key, got, c.want)
		}
	}
	bad := []struct {
		key string
		in  any
	}{
		{"http_port", json.Number("5.0")},
		{"http_port", "5"},
		{"http_port", 5.5},
		{"console_auth", "true"},
		{"user_agent", 5},
		{"out_rate_wait", "later"},
		{"session_ttl_ms", nil},
	}
	for _, c := range bad {
		if _, err := r.Coerce(c.key, c.in); err == nil {
			t.Fatalf("%s accepted %#v", c.key, c.in)
		}
	}
	if _, err := r.Coerce("nope", 1); err == nil {
		t.Fatal("unknown key must be rejected")
	}
}

func TestSetRejectsUnknownAndBadTypes(t *testing.T) {
	r := New()
	r.AttachStore(newMemStore())
	if err := r.Set("nope", 1); err == nil {
		t.Fatal("unknown key must fail")
	}
	if err := r.Set("http_port", "x"); err == nil {
		t.Fatal("bad type must fail")
	}
	plain := New()
	if err := plain.Set("http_port", 1); err == nil {
		t.Fatal("set without a store must fail")
	}
}

func TestDataDirIgnoresRuntimeLayer(t *testing.T) {
	r := New(WithEnvLookup(envMap(map[string]string{"LITEGATE_DATA_DIR": "/tmp/lg"})))
	if got := r.DataDir(); got != "/tmp/lg" {
		t.Fatalf("data dir: %s", got)
	}
	r.AttachStore(newMemStore())
	if err := r.Set("data_dir", "/elsewhere"); err != nil {
		t.Fatal(err)
	}
	if got := r.DataDir(); got != "/tmp/lg" {
		t.Fatalf("data dir must ignore the runtime layer: %s", got)
	}
}

func TestRestartAndReadOnlyKeys(t *testing.T) {
	if !IsRestartKey("http_port") || IsRestartKey("max_body_bytes") {
		t.Fatal("restart key set mismatch")
	}
	if !IsReadOnlyKey("data_dir") || IsReadOnlyKey("http_bind") {
		t.Fatal("read-only key set mismatch")
	}
	if len(RestartKeys) != 9 {
		t.Fatalf("expected 9 restart keys, got %d", len(RestartKeys))
	}
}

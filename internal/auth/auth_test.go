package auth

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/husanpao/llmgate/internal/store/sqlite"
)

func newService(t *testing.T, opts ...Option) *Service {
	t.Helper()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "litegate.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return New(db, opts...)
}

func TestCreateUserValidation(t *testing.T) {
	s := newService(t)
	cases := []struct {
		name string
		in   map[string]any
		kind Kind
	}{
		{"missing", map[string]any{}, KindMissing},
		{"short username", map[string]any{"username": "a", "password": "password1"}, KindInvalid},
		{"bad username", map[string]any{"username": "bad name", "password": "password1"}, KindInvalid},
		{"short password", map[string]any{"username": "alice", "password": "short"}, KindInvalid},
		{"bad role", map[string]any{"username": "alice", "password": "password1", "role": "root"}, KindInvalid},
		{"wrong types", map[string]any{"username": 1, "password": 2}, KindMissing},
	}
	for _, c := range cases {
		_, err := s.CreateUser(c.in)
		e, ok := AsError(err)
		if !ok || e.Kind != c.kind {
			t.Fatalf("%s: got %v", c.name, err)
		}
	}
	u, err := s.CreateUser(map[string]any{"username": "alice", "password": "password1"})
	if err != nil {
		t.Fatal(err)
	}
	if u.Role != "user" || !u.Enabled || !strings.HasPrefix(u.ID, "user_") {
		t.Fatalf("created user: %+v", u)
	}
	if _, err := s.CreateUser(map[string]any{"username": "alice", "password": "password1"}); err == nil {
		t.Fatal("duplicate username accepted")
	}
	if _, err := s.CreateUser(map[string]any{"username": "bob", "password": "password1", "role": "admin"}); err != nil {
		t.Fatal(err)
	}
	if !s.HasEnabledAdmin() {
		t.Fatal("admin not detected")
	}
}

func TestLoginAndSession(t *testing.T) {
	clock := time.Unix(1_700_000_000, 0)
	s := newService(t,
		WithClock(func() time.Time { return clock }),
		WithTTL(func() int64 { return 60_000 }),
	)
	if _, err := s.CreateUser(map[string]any{"username": "alice", "password": "password1"}); err != nil {
		t.Fatal(err)
	}

	token, user, err := s.Login("alice", "password1", "10.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(token, "lgs-") || user.Username != "alice" {
		t.Fatalf("login result: %s %+v", token, user)
	}
	got, err := s.Session(token)
	if err != nil || got.ID != user.ID {
		t.Fatalf("session: %v %+v", err, got)
	}

	if _, _, err := s.Login("alice", "wrong", "10.0.0.1"); err == nil {
		t.Fatal("wrong password accepted")
	}
	if _, _, err := s.Login("nobody", "password1", "10.0.0.1"); err == nil {
		t.Fatal("unknown user accepted")
	}

	// Expired sessions are rejected and removed.
	clock = clock.Add(61 * time.Second)
	if _, err := s.Session(token); err == nil {
		t.Fatal("expired session accepted")
	}
	if err := s.Logout(token); err != nil {
		t.Fatal(err)
	}
}

func TestPasswordChangeDropsSessions(t *testing.T) {
	s := newService(t)
	u, err := s.CreateUser(map[string]any{"username": "alice", "password": "password1"})
	if err != nil {
		t.Fatal(err)
	}
	token, _, err := s.Login("alice", "password1", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateUser(u.ID, map[string]any{"password": "newpassword"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Session(token); err == nil {
		t.Fatal("session must be dropped after password change")
	}
	if _, _, err := s.Login("alice", "newpassword", ""); err != nil {
		t.Fatal(err)
	}
	// Disabling the account also drops sessions and blocks login.
	if _, err := s.UpdateUser(u.ID, map[string]any{"enabled": false}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Login("alice", "newpassword", ""); err == nil {
		t.Fatal("disabled user logged in")
	}
	if _, err := s.UpdateUser("user_missing", map[string]any{"enabled": true}); err == nil {
		t.Fatal("unknown user updated")
	}
	if _, err := s.UpdateUser(u.ID, map[string]any{"password": "short"}); err == nil {
		t.Fatal("short password accepted")
	}
}

func TestLoginGuard(t *testing.T) {
	clock := time.Unix(1_700_000_000, 0)
	s := newService(t, WithClock(func() time.Time { return clock }))
	if _, err := s.CreateUser(map[string]any{"username": "alice", "password": "password1"}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if _, _, err := s.Login("alice", "wrong", "10.0.0.1"); err == nil {
			t.Fatal("wrong password accepted")
		}
	}
	_, _, err := s.Login("alice", "password1", "10.0.0.1")
	e, ok := AsError(err)
	if !ok || e.Kind != KindRateLimit || e.RetryAfter < 1 {
		t.Fatalf("expected rate limit, got %v", err)
	}
	// A different address is unaffected.
	if _, _, err := s.Login("alice", "password1", "10.0.0.2"); err != nil {
		t.Fatalf("other peer throttled: %v", err)
	}
	// The username is matched case-insensitively.
	if _, _, err := s.Login("ALICE", "wrong", "10.0.0.1"); err == nil {
		t.Fatal("expected throttle for normalised username")
	}
	clock = clock.Add(2 * time.Second)
	if _, _, err := s.Login("alice", "password1", "10.0.0.1"); err != nil {
		t.Fatalf("cooldown should have elapsed: %v", err)
	}
}

func TestEnsureAdmin(t *testing.T) {
	s := newService(t, WithEnv(func(string) (string, bool) { return "", false }))
	created, generated, password, err := s.EnsureAdmin()
	if err != nil {
		t.Fatal(err)
	}
	if !created || !generated || len(password) != 16 {
		t.Fatalf("generated password: %v %v %q", created, generated, password)
	}
	if _, _, err := s.Login("admin", password, ""); err != nil {
		t.Fatalf("initial admin cannot log in: %v", err)
	}
	// A second call is a no-op.
	created, generated, password, err = s.EnsureAdmin()
	if err != nil || created || generated || password != "" {
		t.Fatalf("second ensure: %v %v %q %v", created, generated, password, err)
	}

	env := newService(t, WithEnv(func(name string) (string, bool) {
		if name == "LITEGATE_ADMIN_PASSWORD" {
			return "from-the-environment", true
		}
		return "", false
	}))
	created, generated, password, err = env.EnsureAdmin()
	if err != nil || !created || generated || password != "" {
		t.Fatalf("env admin: %v %v %q %v", created, generated, password, err)
	}
	if _, _, err := env.Login("admin", "from-the-environment", ""); err != nil {
		t.Fatalf("env password rejected: %v", err)
	}
}

func TestKeys(t *testing.T) {
	s := newService(t)
	if _, _, err := s.CreateKey(map[string]any{}); err == nil {
		t.Fatal("key without a name accepted")
	}
	owner, err := s.CreateUser(map[string]any{"username": "alice", "password": "password1"})
	if err != nil {
		t.Fatal(err)
	}
	plain, k, err := s.CreateKey(map[string]any{
		"name":           "cli",
		"user_id":        owner.ID,
		"allowed_routes": []any{"gpt-4o", "claude", "gpt-4o"},
		"tags":           []any{"team", "team"},
		"options":        map[string]any{"redact": true},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.CreateKey(map[string]any{"name": "bad", "tags": []any{"bad tag"}}); err == nil {
		t.Fatal("invalid tag accepted")
	}
	if !strings.HasPrefix(plain, "lgk-") || len(plain) != 36 {
		t.Fatalf("plaintext key: %q", plain)
	}
	if k.Prefix != plain[:12] {
		t.Fatalf("prefix: %q", k.Prefix)
	}
	if k.Hash == plain {
		t.Fatal("plaintext must not be stored")
	}
	if len(k.AllowedRoutes) != 2 || k.AllowedRoutes[0] != "claude" || k.AllowedRoutes[1] != "gpt-4o" {
		t.Fatalf("allowed routes: %+v", k.AllowedRoutes)
	}
	if len(k.Tags) != 1 || k.Tags[0] != "team" {
		t.Fatalf("tags: %+v", k.Tags)
	}
	if k.Options["redact"] != true {
		t.Fatalf("options: %+v", k.Options)
	}

	authKey, err := s.AuthenticateKey(plain)
	if err != nil || authKey.ID != k.ID {
		t.Fatalf("authenticate: %v", err)
	}
	if _, err := s.AuthenticateKey("lgk-nope"); err == nil {
		t.Fatal("unknown key accepted")
	}

	updated, err := s.UpdateKey(k.ID, map[string]any{"enabled": false})
	if err != nil {
		t.Fatal(err)
	}
	if updated.Enabled {
		t.Fatal("enabled not updated")
	}
	if _, err := s.AuthenticateKey(plain); err == nil {
		t.Fatal("disabled key accepted")
	}
	if _, err := s.UpdateKey(k.ID, map[string]any{"options": map[string]any{"unknown": true}}); err == nil {
		t.Fatal("unknown option accepted")
	}
	if _, err := s.UpdateKey("key_missing", map[string]any{"enabled": true}); err == nil {
		t.Fatal("unknown key updated")
	}

	keys, err := s.ListKeys(owner.ID)
	if err != nil || len(keys) != 1 {
		t.Fatalf("list: %v %d", err, len(keys))
	}
	all, err := s.ListKeys("")
	if err != nil || len(all) != 1 {
		t.Fatalf("list all: %v %d", err, len(all))
	}
	if _, ok := KeyToMap(k)["key"]; ok {
		t.Fatal("plaintext leaked into the response shape")
	}
}

func TestNormalizeTags(t *testing.T) {
	tags := NormalizeTags([]string{"a", "a", "b c", "", strings.Repeat("x", 65), "ok", "1", "2", "3", "4", "5", "6", "7", "8", "9"})
	if len(tags) != 8 {
		t.Fatalf("expected 8 tags, got %v", tags)
	}
	for _, tag := range tags {
		if tag == "b c" || tag == "" || len(tag) > 64 {
			t.Fatalf("invalid tag kept: %q", tag)
		}
	}
}

package sqlite

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"github.com/husanpao/llmgate/internal/store"
)

func openTest(t *testing.T) *DB {
	t.Helper()
	db, err := Open(filepath.Join(t.TempDir(), "litegate.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// TestOpenFromDifferentWorkingDirectory guards the embedded migration lookup:
// the process working directory must not matter (and on Windows the fs paths
// must stay slash-separated).
func TestOpenFromDifferentWorkingDirectory(t *testing.T) {
	t.Chdir(t.TempDir())
	db, err := Open(filepath.Join(t.TempDir(), "data", "litegate.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	var version int
	if err := db.SQLDB().QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != 3 {
		t.Fatalf("user_version: %d", version)
	}
	if _, _, err := db.Setting("http_port"); err != nil {
		t.Fatalf("setting table not usable: %v", err)
	}
}

func TestMigrationsCreateEveryTable(t *testing.T) {
	db := openTest(t)
	want := []string{
		"meta", "setting", "catalog_provider", "catalog_model", "model_overlay",
		"credential", "route", "route_alias", "user", "api_key", "session",
		"limit_rule", "budget", "alert_channel", "alert_rule", "middleware",
		"unfit", "request_log", "log_message", "request_log_tag", "usage_hour",
		"alert_history", "redact_value", "search_doc", "session_summary", "log_search",
		"response_cache",
	}
	rows, err := db.SQLDB().Query(`SELECT name FROM sqlite_master WHERE type = 'table'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	have := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		have[name] = true
	}
	for _, name := range want {
		if !have[name] {
			t.Fatalf("missing table %q", name)
		}
	}
	var version int
	if err := db.SQLDB().QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != 3 {
		t.Fatalf("user_version: %d", version)
	}
	var journal string
	if err := db.SQLDB().QueryRow("PRAGMA journal_mode").Scan(&journal); err != nil {
		t.Fatal(err)
	}
	if journal != "wal" {
		t.Fatalf("journal_mode: %s", journal)
	}
}

func TestOpenIsIdempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "litegate.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetSetting("http_port", json.RawMessage("8080")); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	db2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()
	raw, ok, err := db2.Setting("http_port")
	if err != nil || !ok || string(raw) != "8080" {
		t.Fatalf("settings did not survive reopen: %v %v %s", ok, err, raw)
	}
}

func TestSettings(t *testing.T) {
	db := openTest(t)
	raw, ok, err := db.Setting("console_auth")
	if err != nil || ok {
		t.Fatalf("missing setting: %v %v", ok, err)
	}
	if err := db.SetSetting("console_auth", json.RawMessage("true")); err != nil {
		t.Fatal(err)
	}
	raw, ok, err = db.Setting("console_auth")
	if err != nil || !ok || string(raw) != "true" {
		t.Fatalf("setting: %v %v %s", ok, err, raw)
	}
	if err := db.DeleteSetting("console_auth"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := db.Setting("console_auth"); ok {
		t.Fatal("setting not deleted")
	}
}

func TestUserCRUD(t *testing.T) {
	db := openTest(t)
	u := store.User{ID: "user_1", Username: "alice", PasswordHash: "h", Role: "admin", Enabled: true, CreatedAt: 1}
	if err := db.CreateUser(u); err != nil {
		t.Fatal(err)
	}
	if err := db.CreateUser(u); !errors.Is(err, ErrExists) {
		t.Fatalf("duplicate username: %v", err)
	}
	got, err := db.UserByUsername("alice")
	if err != nil || got.ID != "user_1" || !got.Enabled {
		t.Fatalf("by username: %v %+v", err, got)
	}
	if _, err := db.UserByID("nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing user: %v", err)
	}
	u.Enabled = false
	u.Role = "user"
	if err := db.UpdateUser(u); err != nil {
		t.Fatal(err)
	}
	got, _ = db.UserByID("user_1")
	if got.Enabled || got.Role != "user" {
		t.Fatalf("update: %+v", got)
	}
	users, err := db.ListUsers()
	if err != nil || len(users) != 1 {
		t.Fatalf("list: %v %d", err, len(users))
	}
	if n, _ := db.CountUsers(); n != 1 {
		t.Fatalf("count: %d", n)
	}
	if err := db.DeleteUser("user_1"); err != nil {
		t.Fatal(err)
	}
	if n, _ := db.CountUsers(); n != 0 {
		t.Fatalf("count after delete: %d", n)
	}
}

func TestAPIKeys(t *testing.T) {
	db := openTest(t)
	maxTokens := int64(1000)
	owner := "user_1"
	k := store.APIKey{
		ID: "key_1", Hash: "hash1", Prefix: "lgk-abcdefg", Name: "cli",
		UserID: &owner, AllRoutes: false, AllowedRoutes: []string{"gpt-4o"},
		MaxTokens: &maxTokens, Enabled: true, Tags: []string{"team"},
		Options: map[string]any{"redact": true}, CreatedAt: 5,
	}
	if err := db.CreateAPIKey(k); err != nil {
		t.Fatal(err)
	}
	got, err := db.APIKeyByHash("hash1")
	if err != nil {
		t.Fatal(err)
	}
	if got.AllRoutes || len(got.AllowedRoutes) != 1 || got.AllowedRoutes[0] != "gpt-4o" {
		t.Fatalf("allowed routes: %+v", got)
	}
	if got.MaxTokens == nil || *got.MaxTokens != 1000 {
		t.Fatalf("max tokens: %+v", got.MaxTokens)
	}
	if got.Options["redact"] != true {
		t.Fatalf("options: %+v", got.Options)
	}
	if got.UserID == nil || *got.UserID != owner {
		t.Fatalf("user id: %+v", got.UserID)
	}
	byUser, err := db.ListAPIKeysByUser(owner)
	if err != nil || len(byUser) != 1 {
		t.Fatalf("by user: %v %d", err, len(byUser))
	}
	got.AllRoutes = true
	got.AllowedRoutes = nil
	if err := db.UpdateAPIKey(got); err != nil {
		t.Fatal(err)
	}
	got2, _ := db.APIKeyByID("key_1")
	if !got2.AllRoutes {
		t.Fatal("allowed_routes=all not persisted")
	}
	if err := db.DeleteAPIKey("key_1"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.APIKeyByID("key_1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("after delete: %v", err)
	}
}

func TestSessions(t *testing.T) {
	db := openTest(t)
	if err := db.CreateSession(store.Session{Hash: "h1", UserID: "u1", ExpiresAt: 100}); err != nil {
		t.Fatal(err)
	}
	if err := db.CreateSession(store.Session{Hash: "h2", UserID: "u2", ExpiresAt: 500}); err != nil {
		t.Fatal(err)
	}
	got, err := db.SessionByHash("h1")
	if err != nil || got.UserID != "u1" {
		t.Fatalf("session: %v %+v", err, got)
	}
	if _, err := db.SessionByHash("nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing session: %v", err)
	}
	n, err := db.DeleteExpiredSessions(200)
	if err != nil || n != 1 {
		t.Fatalf("expired: %v %d", err, n)
	}
	if err := db.DeleteSessionsForUser("u2"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SessionByHash("h2"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("after user delete: %v", err)
	}
}

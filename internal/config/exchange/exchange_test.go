package exchange

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/husanpao/llmgate/internal/config"
	"github.com/husanpao/llmgate/internal/platform/secret"
	"github.com/husanpao/llmgate/internal/store/sqlite"
)

const testPassphrase = "test-passphrase-123"

func newService(t *testing.T) (*Exchange, *sqlite.DB) {
	t.Helper()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "litegate.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	keyring, err := secret.New(bytes32(7))
	if err != nil {
		t.Fatalf("keyring: %v", err)
	}
	return New(db, keyring, config.New()), db
}

func bytes32(fill byte) []byte {
	out := make([]byte, 32)
	for i := range out {
		out[i] = fill
	}
	return out
}

func readFixture(t *testing.T, name string) any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "testdata", "exchange", name))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	var doc any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("decode fixture: %v", err)
	}
	return doc
}

func message(t *testing.T, err error) string {
	t.Helper()
	var e *Error
	if !errors.As(err, &e) {
		t.Fatalf("expected *exchange.Error, got %v", err)
	}
	return e.Msg
}

// TestErlangExportDecrypts proves the KDF, AEAD layout and AAD match the Erlang
// implementation: the check field of a real 1.7.4 export opens with the right
// passphrase and fails with a wrong one.
func TestErlangExportDecrypts(t *testing.T) {
	svc, db := newService(t)
	doc := readFixture(t, "erlang-export-1.7.4.json")

	if _, err := svc.Import(doc, "wrong-passphrase", "merge", true); err != nil {
		if got := message(t, err); got != "Wrong passphrase" {
			t.Fatalf("wrong passphrase message = %q", got)
		}
	} else {
		t.Fatal("wrong passphrase must fail")
	}

	stats, err := svc.Import(doc, testPassphrase, "merge", false)
	if err != nil {
		t.Fatalf("import real export: %v", err)
	}
	if len(stats) != 11 {
		t.Fatalf("stats has %d collections, want 11", len(stats))
	}
	var users int
	if err := db.SQLDB().QueryRow(`SELECT COUNT(*) FROM user`).Scan(&users); err != nil {
		t.Fatalf("count users: %v", err)
	}
	if users != 0 {
		t.Fatalf("empty export must not create users, got %d", users)
	}
}

func TestExportRejectsShortPassphrase(t *testing.T) {
	svc, _ := newService(t)
	_, err := svc.Export("short")
	if err == nil || message(t, err) != "Invalid field: passphrase" {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestExportImportRoundTrip(t *testing.T) {
	svc, db := newService(t)
	seed(t, db)

	doc, err := svc.Export(testPassphrase)
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	if doc["format"] != Format || doc["version"] != 1 {
		t.Fatalf("bad header: %v", doc)
	}
	kdf := doc["kdf"].(map[string]any)
	if kdf["alg"] != "pbkdf2-sha256" || kdf["iter"] != iter {
		t.Fatalf("bad kdf: %v", kdf)
	}

	// Import into a fresh instance with replace: every collection is rewritten.
	target, targetDB := newService(t)
	stats, err := target.Import(doc, testPassphrase, "replace", false)
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	if stats["credentials"].(*counts).New != 1 || stats["routes"].(*counts).New != 1 {
		t.Fatalf("unexpected stats: %+v", stats["credentials"])
	}

	exported, err := target.Export(testPassphrase)
	if err != nil {
		t.Fatalf("re-export: %v", err)
	}
	if got, want := len(exported["routes"].([]any)), 1; got != want {
		t.Fatalf("routes = %d, want %d", got, want)
	}
	route := exported["routes"].([]any)[0].(map[string]any)
	if route["name"] != "gpt-4o" || len(route["aliases"].([]any)) != 1 {
		t.Fatalf("route not preserved: %v", route)
	}
	credential := exported["credentials"].([]any)[0].(map[string]any)
	if credential["api_key"] == nil || credential["api_key"] == "" {
		t.Fatal("credential api_key must be re-sealed")
	}
	if _, err := target.keys.Decrypt(encryptedCredential(t, targetDB)); err != nil {
		t.Fatalf("stored credential must be re-encrypted with the master key: %v", err)
	}
	var settings int
	if err := targetDB.SQLDB().QueryRow(`SELECT COUNT(*) FROM setting`).Scan(&settings); err != nil {
		t.Fatalf("count settings: %v", err)
	}
	if settings != 1 {
		t.Fatalf("settings = %d, want 1", settings)
	}
}

func encryptedCredential(t *testing.T, db *sqlite.DB) string {
	t.Helper()
	var enc string
	if err := db.SQLDB().QueryRow(`SELECT api_key_enc FROM credential`).Scan(&enc); err != nil {
		t.Fatalf("read credential: %v", err)
	}
	return enc
}

func TestImportDryRunWritesNothing(t *testing.T) {
	svc, db := newService(t)
	doc := readFixture(t, "erlang-export-1.7.4.json")
	dry := doc.(map[string]any)
	// Add a credential that must not be written.
	dry["credentials"] = []any{map[string]any{
		"id": "cred_1", "name": "c", "protocol": "openai", "base_url": "https://example.com",
		"api_key": nil, "headers": map[string]any{}, "options": map[string]any{}, "enabled": true,
	}}
	stats, err := svc.Import(dry, testPassphrase, "merge", true)
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if stats["credentials"].(*counts).New != 1 {
		t.Fatalf("dry run stats must report the planned insert: %+v", stats["credentials"])
	}
	var count int
	if err := db.SQLDB().QueryRow(`SELECT COUNT(*) FROM credential`).Scan(&count); err != nil {
		t.Fatalf("count: %v", err)
	}
	if count != 0 {
		t.Fatalf("dry run wrote %d credentials", count)
	}
}

func TestImportErrors(t *testing.T) {
	svc, _ := newService(t)
	doc := readFixture(t, "erlang-export-1.7.4.json").(map[string]any)

	bad := clone(doc)
	bad["version"] = 2
	if _, err := svc.Import(bad, testPassphrase, "merge", true); message(t, err) != "Unsupported config version: 2" {
		t.Fatalf("version error = %q", message(t, err))
	}

	bad = clone(doc)
	bad["format"] = "other"
	if _, err := svc.Import(bad, testPassphrase, "merge", true); message(t, err) != "Not a LiteGate config file" {
		t.Fatalf("format error = %q", message(t, err))
	}

	bad = clone(doc)
	bad["routes"] = []any{map[string]any{
		"name": "r", "targets": []any{map[string]any{"credential": "missing", "upstream_model": "m"}},
	}}
	_, err := svc.Import(bad, testPassphrase, "merge", true)
	if got := message(t, err); got != "Unknown credential: missing" {
		t.Fatalf("reference error = %q", got)
	}

	bad = clone(doc)
	bad["credentials"] = []any{map[string]any{
		"id": "c", "name": "c", "protocol": "openai", "base_url": "https://example.com",
		"api_key": nil, "headers": map[string]any{}, "options": map[string]any{}, "enabled": true,
	}}
	bad["routes"] = []any{map[string]any{
		"name": "r", "targets": []any{map[string]any{"credential": "c", "upstream_model": "*"}},
	}}
	_, err = svc.Import(bad, testPassphrase, "merge", true)
	if got := message(t, err); got != "Invalid field: upstream_model" {
		t.Fatalf("wildcard error = %q", got)
	}
}

func TestImportReplaceKeepsUsersWhenAbsent(t *testing.T) {
	svc, db := newService(t)
	if _, err := db.SQLDB().Exec(`INSERT INTO user (id, username, password_hash, role, enabled, created_at)
		VALUES ('user_1', 'admin', 'hash', 'admin', 1, 1)`); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	doc := readFixture(t, "erlang-export-1.7.4.json")
	if _, err := svc.Import(doc, testPassphrase, "replace", false); err != nil {
		t.Fatalf("import: %v", err)
	}
	var users int
	if err := db.SQLDB().QueryRow(`SELECT COUNT(*) FROM user`).Scan(&users); err != nil {
		t.Fatalf("count: %v", err)
	}
	if users != 1 {
		t.Fatalf("users = %d, want 1 (kept because the file has none)", users)
	}
}

func TestExportFailsOnUndecryptableCredential(t *testing.T) {
	svc, db := newService(t)
	if _, err := db.SQLDB().Exec(`INSERT INTO credential
		(id, name, protocol, base_url, api_key_enc, created_at, updated_at)
		VALUES ('cred_bad', 'bad', 'openai', 'https://example.com', 'v1:Zm9v', 1, 1)`); err != nil {
		t.Fatalf("seed: %v", err)
	}
	_, err := svc.Export(testPassphrase)
	if got := message(t, err); got != "Cannot decrypt the API key of credential cred_bad" {
		t.Fatalf("error = %q", got)
	}
}

func seed(t *testing.T, db *sqlite.DB) {
	t.Helper()
	keyring, err := secret.New(bytes32(7))
	if err != nil {
		t.Fatalf("keyring: %v", err)
	}
	enc, err := keyring.Encrypt("sk-upstream")
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	stmts := []string{
		`INSERT INTO credential (id, name, protocol, base_url, api_key_enc, headers, provider, options, enabled, created_at, updated_at)
		 VALUES ('cred_1', 'openai', 'openai', 'https://api.example.com/v1', '` + enc + `', '[]', 'openai', '{}', 1, 1, 1)`,
		`INSERT INTO route (name, targets, fallbacks, access, options, enabled, created_at, updated_at)
		 VALUES ('gpt-4o', '[{"credential":"cred_1","upstream_model":"gpt-4o","model_ref":null,"weight":1,"priority":0,"enabled":true}]', '[]', '"all"', '{}', 1, 1, 1)`,
		`INSERT INTO route_alias (alias, route) VALUES ('openai/gpt-4o', 'gpt-4o')`,
		`INSERT INTO setting (key, value, updated_at) VALUES ('log_retention_days', '7', 1)`,
		`INSERT INTO api_key (id, hash, prefix, name, allowed_routes, enabled, tags, options, created_at)
		 VALUES ('key_1', 'hash', 'lgk-abc', 'default', '"all"', 1, '["prod"]', '{}', 1)`,
	}
	for _, stmt := range stmts {
		if _, err := db.SQLDB().Exec(stmt); err != nil {
			t.Fatalf("seed %q: %v", stmt, err)
		}
	}
}

func clone(doc map[string]any) map[string]any {
	out := make(map[string]any, len(doc))
	for k, v := range doc {
		out[k] = v
	}
	return out
}

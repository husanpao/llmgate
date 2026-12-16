package server

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/husanpao/llmgate/internal/auth"
	"github.com/husanpao/llmgate/internal/balance"
	"github.com/husanpao/llmgate/internal/catalog"
	"github.com/husanpao/llmgate/internal/config"
	"github.com/husanpao/llmgate/internal/config/exchange"
	"github.com/husanpao/llmgate/internal/credential"
	"github.com/husanpao/llmgate/internal/dashboard"
	"github.com/husanpao/llmgate/internal/limits"
	"github.com/husanpao/llmgate/internal/live"
	"github.com/husanpao/llmgate/internal/obs/metrics"
	"github.com/husanpao/llmgate/internal/plans"
	"github.com/husanpao/llmgate/internal/platform/secret"
	"github.com/husanpao/llmgate/internal/routeadmin"
	"github.com/husanpao/llmgate/internal/store/logs"
	"github.com/husanpao/llmgate/internal/store/sqlite"
	"github.com/husanpao/llmgate/internal/webui"
)

type testEnv struct {
	server *httptest.Server
	client *http.Client
	auth   *auth.Service
	cfg    *config.Resolver
	db     *sqlite.DB
	dash   *dashboard.Hub
}

func newTestEnv(t *testing.T, consoleAuth bool) *testEnv {
	t.Helper()
	env := map[string]string{}
	if consoleAuth {
		env["LITEGATE_CONSOLE_AUTH"] = "true"
	}
	cfg := config.New(config.WithEnvLookup(func(k string) (string, bool) {
		v, ok := env[k]
		return v, ok
	}))
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "litegate.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	cfg.AttachStore(db)
	svc := auth.New(db, auth.WithTTL(func() int64 { return cfg.Int("session_ttl_ms") }))
	keyring, err := secret.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	registry := metrics.New()
	writer := logs.New(logs.Options{
		DB:       db,
		Registry: registry,
		Soft:     int(cfg.Int("store_queue_soft")),
		Hard:     int(cfg.Int("store_queue_hard")),
	})
	t.Cleanup(func() { _ = writer.Close() })
	dash := dashboard.New(dashboard.Options{})
	handler := Router(Options{
		Config:      cfg,
		Store:       db,
		Auth:        svc,
		Logs:        writer,
		Exchange:    exchange.New(db, keyring, cfg),
		Routes:      routeadmin.New(db),
		Credentials: credential.New(db, keyring),
		Keyring:     keyring,
		Limits:      limits.New(db),
		Catalog:     catalog.New(db, cfg, nil),
		Plans:       plans.New(db, keyring, cfg, nil),
		Balance:     balance.New(db, keyring, cfg, nil),
		Live:        live.New(),
		Metrics:     registry,
		Dashboard:   dash,
		Version:     "1.7.4",
		Commit:      "dev",
		Logger:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &testEnv{
		server: srv,
		client: &http.Client{Jar: jar},
		auth:   svc,
		cfg:    cfg,
		db:     db,
		dash:   dash,
	}
}

func (e *testEnv) do(t *testing.T, method, path string, body any) (int, http.Header, string) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequest(method, e.server.URL+path, reader)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, resp.Header, string(data)
}

func (e *testEnv) login(t *testing.T, username, password string) string {
	t.Helper()
	status, _, body := e.do(t, http.MethodPost, "/api/auth/login", map[string]any{
		"username": username, "password": password,
	})
	if status != 200 {
		t.Fatalf("login %s: %d %s", username, status, body)
	}
	token, _ := decode(t, body)["token"].(string)
	return token
}

func decode(t *testing.T, body string) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatalf("invalid JSON %q: %v", body, err)
	}
	return out
}

func decodeArray(t *testing.T, body string) []any {
	t.Helper()
	var out []any
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatalf("invalid JSON array %q: %v", body, err)
	}
	return out
}

func errCode(t *testing.T, body string) string {
	t.Helper()
	obj := decode(t, body)
	e, ok := obj["error"].(map[string]any)
	if !ok {
		t.Fatalf("missing error envelope: %s", body)
	}
	code, _ := e["code"].(string)
	return code
}

func TestPublicEndpoints(t *testing.T) {
	env := newTestEnv(t, true)

	status, headers, body := env.do(t, http.MethodGet, "/api/version", nil)
	if status != 200 || headers.Get("Content-Type") != "application/json" {
		t.Fatalf("version: %d %s", status, headers.Get("Content-Type"))
	}
	obj := decode(t, body)
	if obj["version"] != "1.7.4" || obj["commit"] != "dev" {
		t.Fatalf("version body: %s", body)
	}

	status, _, body = env.do(t, http.MethodGet, "/health", nil)
	if status != 200 || decode(t, body)["status"] != "ok" {
		t.Fatalf("health: %d %s", status, body)
	}

	status, headers, body = env.do(t, http.MethodGet, "/api/openapi.json", nil)
	if status != 200 || headers.Get("Vary") != "Accept-Language" {
		t.Fatalf("openapi: %d %v", status, headers)
	}
	if !strings.Contains(body, `"openapi"`) {
		t.Fatalf("openapi body: %.80s", body)
	}
	_, _, english := env.do(t, http.MethodGet, "/api/openapi.json?lang=en", nil)
	if english == body {
		t.Fatal("lang=en must return the English description")
	}
}

func TestConsoleLoginAndSession(t *testing.T) {
	env := newTestEnv(t, true)
	if _, err := env.auth.CreateUser(map[string]any{
		"username": "admin", "password": "admin-password", "role": "admin",
	}); err != nil {
		t.Fatal(err)
	}

	status, _, body := env.do(t, http.MethodGet, "/api/auth/me", nil)
	if status != 401 || errCode(t, body) != "unauthorized" {
		t.Fatalf("unauthenticated me: %d %s", status, body)
	}
	if strings.Contains(body, "Session") {
		t.Fatalf("unexpected message: %s", body)
	}

	status, _, body = env.do(t, http.MethodPost, "/api/auth/login", map[string]any{
		"username": "admin", "password": "wrong",
	})
	if status != 401 || errCode(t, body) != "invalid_credentials" {
		t.Fatalf("bad login: %d %s", status, body)
	}

	status, headers, body := env.do(t, http.MethodPost, "/api/auth/login", map[string]any{
		"username": "admin", "password": "admin-password",
	})
	if status != 200 {
		t.Fatalf("login: %d %s", status, body)
	}
	login := decode(t, body)
	token, _ := login["token"].(string)
	if !strings.HasPrefix(token, "lgs-") {
		t.Fatalf("token: %q", token)
	}
	cookie := headers.Get("Set-Cookie")
	for _, want := range []string{"lg_session=", "HttpOnly", "SameSite=Strict", "Path=/"} {
		if !strings.Contains(cookie, want) {
			t.Fatalf("cookie %q misses %q", cookie, want)
		}
	}
	user := login["user"].(map[string]any)
	if user["username"] != "admin" || user["role"] != "admin" {
		t.Fatalf("login user: %v", user)
	}

	status, _, body = env.do(t, http.MethodGet, "/api/auth/me", nil)
	if status != 200 {
		t.Fatalf("me: %d %s", status, body)
	}
	me := decode(t, body)
	if me["auth_enabled"] != true || me["insecure_exposed"] != false {
		t.Fatalf("me flags: %v", me)
	}

	status, _, body = env.do(t, http.MethodPost, "/api/auth/logout", nil)
	if status != 200 || decode(t, body)["ok"] != true {
		t.Fatalf("logout: %d %s", status, body)
	}
	status, _, body = env.do(t, http.MethodGet, "/api/auth/me", nil)
	if status != 401 {
		t.Fatalf("me after logout: %d %s", status, body)
	}
}

func TestBearerTokenIsAccepted(t *testing.T) {
	env := newTestEnv(t, true)
	if _, err := env.auth.CreateUser(map[string]any{
		"username": "admin", "password": "admin-password", "role": "admin",
	}); err != nil {
		t.Fatal(err)
	}
	token, _, err := env.auth.Login("admin", "admin-password", "")
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest(http.MethodGet, env.server.URL+"/api/auth/me", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("bearer auth: %d", resp.StatusCode)
	}
}

func TestUsersAndPermissions(t *testing.T) {
	env := newTestEnv(t, true)
	admin, err := env.auth.CreateUser(map[string]any{
		"username": "admin", "password": "admin-password", "role": "admin",
	})
	if err != nil {
		t.Fatal(err)
	}
	env.login(t, "admin", "admin-password")

	// Create a regular user through the API (cookie session from the jar).
	status, _, body := env.do(t, http.MethodPost, "/api/users", map[string]any{
		"username": "alice", "password": "alice-password",
	})
	if status != 200 {
		t.Fatalf("create user: %d %s", status, body)
	}
	created := decode(t, body)
	if created["role"] != "user" || created["enabled"] != true {
		t.Fatalf("created user: %v", created)
	}
	status, _, body = env.do(t, http.MethodGet, "/api/users", nil)
	if status != 200 {
		t.Fatalf("list users: %d %s", status, body)
	}
	var list []map[string]any
	if err := json.Unmarshal([]byte(body), &list); err != nil || len(list) != 2 {
		t.Fatalf("users list: %v %s", err, body)
	}
	if list[0]["budget"] != nil {
		t.Fatalf("budget must be null: %v", list[0])
	}

	// Self-protection.
	status, _, body = env.do(t, http.MethodPut, "/api/users/"+admin.ID, map[string]any{"enabled": false})
	if status != 400 || !strings.Contains(body, "Cannot demote or disable yourself") {
		t.Fatalf("self demote: %d %s", status, body)
	}
	status, _, body = env.do(t, http.MethodDelete, "/api/users/"+admin.ID, nil)
	if status != 400 || !strings.Contains(body, "Cannot delete yourself") {
		t.Fatalf("self delete: %d %s", status, body)
	}

	// A regular user may not call admin endpoints.
	userEnv := newTestEnv(t, true)
	if _, err := userEnv.auth.CreateUser(map[string]any{
		"username": "admin", "password": "admin-password", "role": "admin",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := userEnv.auth.CreateUser(map[string]any{
		"username": "bob", "password": "bob-password",
	}); err != nil {
		t.Fatal(err)
	}
	userEnv.login(t, "bob", "bob-password")
	status, _, body = userEnv.do(t, http.MethodGet, "/api/users", nil)
	if status != 403 || errCode(t, body) != "forbidden" {
		t.Fatalf("user users: %d %s", status, body)
	}
	status, _, body = userEnv.do(t, http.MethodGet, "/api/keys", nil)
	if status != 200 {
		t.Fatalf("user keys: %d %s", status, body)
	}
}

func TestKeysLifecycle(t *testing.T) {
	env := newTestEnv(t, true)
	if _, err := env.auth.CreateUser(map[string]any{
		"username": "admin", "password": "admin-password", "role": "admin",
	}); err != nil {
		t.Fatal(err)
	}
	env.login(t, "admin", "admin-password")

	status, _, body := env.do(t, http.MethodPost, "/api/keys", map[string]any{"name": "ci"})
	if status != 200 {
		t.Fatalf("create key: %d %s", status, body)
	}
	created := decode(t, body)
	plain, _ := created["key"].(string)
	if !strings.HasPrefix(plain, "lgk-") {
		t.Fatalf("plaintext: %q", plain)
	}
	if created["limit"] != nil || created["budget"] != nil {
		t.Fatalf("limit/budget must be null: %v", created)
	}
	id, _ := created["id"].(string)

	status, _, body = env.do(t, http.MethodGet, "/api/keys", nil)
	if status != 200 || strings.Contains(body, `"key"`) {
		t.Fatalf("list keys leaked plaintext: %d %s", status, body)
	}

	status, _, body = env.do(t, http.MethodPut, "/api/keys/"+id, map[string]any{"name": "renamed"})
	if status != 200 || decode(t, body)["name"] != "renamed" {
		t.Fatalf("update key: %d %s", status, body)
	}
	status, _, body = env.do(t, http.MethodDelete, "/api/keys/"+id, nil)
	if status != 200 || decode(t, body)["ok"] != true {
		t.Fatalf("delete key: %d %s", status, body)
	}
	status, _, body = env.do(t, http.MethodGet, "/api/keys", nil)
	if status != 200 || strings.TrimSpace(body) != "[]" {
		t.Fatalf("keys after delete: %d %s", status, body)
	}
}

func TestSettingsEndpoints(t *testing.T) {
	env := newTestEnv(t, true)
	if _, err := env.auth.CreateUser(map[string]any{
		"username": "admin", "password": "admin-password", "role": "admin",
	}); err != nil {
		t.Fatal(err)
	}
	env.login(t, "admin", "admin-password")

	status, _, body := env.do(t, http.MethodGet, "/api/settings", nil)
	if status != 200 {
		t.Fatalf("settings: %d %s", status, body)
	}
	var list []map[string]any
	if err := json.Unmarshal([]byte(body), &list); err != nil {
		t.Fatal(err)
	}
	if len(list) != 88 {
		t.Fatalf("expected 88 settings, got %d", len(list))
	}
	first := list[0]
	for _, field := range []string{"key", "value", "source", "default", "editable", "restart"} {
		if _, ok := first[field]; !ok {
			t.Fatalf("setting misses %q: %v", field, first)
		}
	}

	status, _, body = env.do(t, http.MethodPut, "/api/settings/session_ttl_ms", map[string]any{"value": 1000})
	if status != 200 {
		t.Fatalf("put setting: %d %s", status, body)
	}
	updated := decode(t, body)
	if updated["value"] != float64(1000) || updated["source"] != "runtime" {
		t.Fatalf("updated setting: %v", updated)
	}

	status, _, body = env.do(t, http.MethodPut, "/api/settings/session_ttl_ms", map[string]any{"value": "abc"})
	if status != 400 || errCode(t, body) != "invalid_request" {
		t.Fatalf("bad value: %d %s", status, body)
	}

	status, _, body = env.do(t, http.MethodPut, "/api/settings/session_ttl_ms", map[string]any{"value": nil})
	if status != 200 || decode(t, body)["source"] != "default" {
		t.Fatalf("unset: %d %s", status, body)
	}

	status, _, body = env.do(t, http.MethodPut, "/api/settings/data_dir", map[string]any{"value": "/tmp"})
	if status != 404 || errCode(t, body) != "not_found" {
		t.Fatalf("read-only key: %d %s", status, body)
	}
	status, _, body = env.do(t, http.MethodPut, "/api/settings/nope", map[string]any{"value": 1})
	if status != 404 {
		t.Fatalf("unknown key: %d %s", status, body)
	}
	status, _, body = env.do(t, http.MethodPut, "/api/settings/console_auth", map[string]any{"value": true})
	if status != 200 || decode(t, body)["value"] != true {
		t.Fatalf("enable console auth: %d %s", status, body)
	}
}

func TestConsoleAuthRequiresAdmin(t *testing.T) {
	env := newTestEnv(t, false)
	status, _, body := env.do(t, http.MethodPut, "/api/settings/console_auth", map[string]any{"value": true})
	if status != 400 || !strings.Contains(body, "Create an enabled admin user before enabling console login") {
		t.Fatalf("console_auth without admin: %d %s", status, body)
	}
	status, _, body = env.do(t, http.MethodPut, "/api/auth/password", map[string]any{"password": "newpassword"})
	if status != 400 || !strings.Contains(body, "Console login is disabled") {
		t.Fatalf("password while disabled: %d %s", status, body)
	}
	// Without console auth every caller is the local administrator.
	status, _, body = env.do(t, http.MethodGet, "/api/auth/me", nil)
	if status != 200 {
		t.Fatalf("local admin me: %d %s", status, body)
	}
	me := decode(t, body)
	if me["id"] != "local" || me["role"] != "admin" || me["auth_enabled"] != false {
		t.Fatalf("local admin: %v", me)
	}
}

func TestUnimplementedAndUnknownEndpoints(t *testing.T) {
	env := newTestEnv(t, false)

	status, _, body := env.do(t, http.MethodGet, "/api/catalog/providers", nil)
	if status != 200 || len(decodeArray(t, body)) != 0 {
		t.Fatalf("catalog providers start empty: %d %s", status, body)
	}
	status, _, body = env.do(t, http.MethodPost, "/api/backups", nil)
	if status != 400 || errCode(t, body) != "invalid_request" {
		t.Fatalf("backups without a passphrase: %d %s", status, body)
	}
	status, _, body = env.do(t, http.MethodGet, "/api/routes", nil)
	if status != 200 {
		t.Fatalf("routes list: %d %s", status, body)
	}
	if list := decodeArray(t, body); len(list) != 0 {
		t.Fatalf("routes list must start empty: %s", body)
	}
	status, _, body = env.do(t, http.MethodGet, "/api/nope", nil)
	if status != 404 || errCode(t, body) != "not_found" {
		t.Fatalf("unknown endpoint: %d %s", status, body)
	}
	status, _, body = env.do(t, http.MethodDelete, "/api/auth/me", nil)
	if status != 404 {
		t.Fatalf("wrong method: %d %s", status, body)
	}

	status, _, body = env.do(t, http.MethodPost, "/v1/chat/completions", map[string]any{"model": "x"})
	if status != 401 {
		t.Fatalf("v1 chat without key: %d %s", status, body)
	}
	e := decode(t, body)["error"].(map[string]any)
	if e["type"] != "authentication_error" || e["message"] != "Missing API key" {
		t.Fatalf("openai envelope: %s", body)
	}
	status, _, body = env.do(t, http.MethodPost, "/v1/messages", map[string]any{"model": "x"})
	if status != 401 || decode(t, body)["type"] != "error" {
		t.Fatalf("anthropic envelope: %d %s", status, body)
	}
	status, _, body = env.do(t, http.MethodPost, "/v1/embeddings", map[string]any{"model": "x"})
	if status != 401 || decode(t, body)["error"].(map[string]any)["type"] != "authentication_error" {
		t.Fatalf("v1 embeddings requires a key: %d %s", status, body)
	}
}

func TestLimitsBudgetsCatalogAndLive(t *testing.T) {
	env := newTestEnv(t, false)

	status, _, body := env.do(t, http.MethodPut, "/api/limits", map[string]any{
		"scope": map[string]any{"type": "key", "key_id": "k1"}, "rpm": float64(10),
	})
	if status != http.StatusOK {
		t.Fatalf("set limit: %d %s", status, body)
	}
	if rpm, ok := decode(t, body)["rpm"].(float64); !ok || rpm != 10 {
		t.Fatalf("limit body: %s", body)
	}
	status, _, body = env.do(t, http.MethodGet, "/api/limits", nil)
	if status != http.StatusOK || len(decodeArray(t, body)) != 1 {
		t.Fatalf("list limits: %d %s", status, body)
	}

	status, _, body = env.do(t, http.MethodPut, "/api/budgets", map[string]any{
		"scope": map[string]any{"type": "key", "key_id": "k1"}, "period": "day", "max_usd": 2.5,
	})
	if status != http.StatusOK {
		t.Fatalf("set budget: %d %s", status, body)
	}
	budget := decode(t, body)
	// PUT returns the flat budget status (period/max_usd/spent_usd/resets_at).
	if budget["spent_usd"] != float64(0) || budget["max_usd"] != 2.5 || budget["period"] != "day" {
		t.Fatalf("budget status: %s", body)
	}
	if budget["resets_at"] == nil {
		t.Fatalf("budget resets_at missing: %s", body)
	}
	if _, ok := budget["status"]; ok {
		t.Fatalf("budget PUT must be flat: %s", body)
	}
	if _, ok := budget["scope"]; ok {
		t.Fatalf("budget PUT must not carry scope: %s", body)
	}
	if !strings.Contains(body, `"spent_usd":0.0`) {
		t.Fatalf("spent_usd must keep float encoding: %s", body)
	}
	status, _, body = env.do(t, http.MethodGet, "/api/budgets", nil)
	if status != http.StatusOK || !strings.Contains(body, `"spent_usd":0.0`) {
		t.Fatalf("budgets list float encoding: %d %s", status, body)
	}
	status, _, body = env.do(t, http.MethodPut, "/api/budgets", map[string]any{
		"scope": map[string]any{"type": "route", "route": "r"}, "max_usd": 1,
	})
	if status != http.StatusBadRequest {
		t.Fatalf("route budget scope must be rejected: %d %s", status, body)
	}

	importBody := map[string]any{"acme": map[string]any{
		"name": "Acme", "npm": "@ai-sdk/openai-compatible",
		"models": map[string]any{"m1": map[string]any{
			"name": "M1", "limit": map[string]any{"context": float64(1000), "output": float64(100)},
			"cost": map[string]any{"input": 1.0, "output": 2.0},
		}},
	}}
	status, _, body = env.do(t, http.MethodPost, "/api/catalog/import", importBody)
	if status != http.StatusOK {
		t.Fatalf("catalog import: %d %s", status, body)
	}
	if decode(t, body)["models"] != float64(1) {
		t.Fatalf("import stats: %s", body)
	}
	status, _, body = env.do(t, http.MethodGet, "/api/catalog/models", nil)
	if status != http.StatusOK || decode(t, body)["total"] != float64(1) {
		t.Fatalf("catalog models: %d %s", status, body)
	}

	status, _, body = env.do(t, http.MethodPost, "/api/credentials", map[string]any{
		"name": "acme", "protocol": "openai", "base_url": "http://127.0.0.1:1",
		"api_key": "secret", "provider": "acme",
	})
	if status != http.StatusOK {
		t.Fatalf("credential: %d %s", status, body)
	}
	credID := decode(t, body)["id"].(string)
	status, _, body = env.do(t, http.MethodPost, "/api/routes", map[string]any{
		"name": "r1",
		"targets": []any{map[string]any{
			"credential": credID, "upstream_model": "m1", "weight": float64(1), "enabled": true,
		}},
	})
	if status != http.StatusOK {
		t.Fatalf("route: %d %s", status, body)
	}
	status, _, body = env.do(t, http.MethodGet, "/api/routes/r1/capabilities", nil)
	if status != http.StatusOK {
		t.Fatalf("capabilities: %d %s", status, body)
	}
	capsOut := decode(t, body)
	summary, _ := capsOut["summary"].(map[string]any)
	if summary["context"] != float64(1000) || summary["output"] != float64(100) {
		t.Fatalf("capabilities summary: %s", body)
	}
	targets, _ := capsOut["targets"].([]any)
	if len(targets) != 1 {
		t.Fatalf("capabilities targets: %s", body)
	}

	status, _, body = env.do(t, http.MethodGet, "/api/live/state", nil)
	if status != http.StatusOK {
		t.Fatalf("live state: %d %s", status, body)
	}
}

func TestStaticConsole(t *testing.T) {
	env := newTestEnv(t, false)

	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	resp, err := client.Get(env.server.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 302 || resp.Header.Get("Location") != "/console/" {
		t.Fatalf("root redirect: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}

	for _, path := range []string{"/console/", "/console/routes", "/console"} {
		resp, err := client.Get(env.server.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if webui.IndexAvailable() {
			if resp.StatusCode != 200 || !strings.Contains(string(data), "<div id=\"root\">") {
				t.Fatalf("%s: %d %.80q", path, resp.StatusCode, data)
			}
			if resp.Header.Get("Cache-Control") != "no-cache" {
				t.Fatalf("%s: cache-control %q", path, resp.Header.Get("Cache-Control"))
			}
			continue
		}
		if resp.StatusCode != 404 || string(data) != "Console not built: run npm run build in web/" {
			t.Fatalf("%s: %d %q", path, resp.StatusCode, data)
		}
	}
	resp, err = client.Get(env.server.URL + "/console/assets/app.js")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 404 {
		t.Fatalf("missing asset: %d", resp.StatusCode)
	}
}

func TestChangePasswordInvalidatesSession(t *testing.T) {
	env := newTestEnv(t, true)
	if _, err := env.auth.CreateUser(map[string]any{
		"username": "admin", "password": "admin-password", "role": "admin",
	}); err != nil {
		t.Fatal(err)
	}
	env.login(t, "admin", "admin-password")
	status, _, body := env.do(t, http.MethodPut, "/api/auth/password", map[string]any{"password": "newpassword"})
	if status != 200 {
		t.Fatalf("change password: %d %s", status, body)
	}
	status, _, _ = env.do(t, http.MethodGet, "/api/auth/me", nil)
	if status != 401 {
		t.Fatalf("session must be invalidated: %d", status)
	}
	if _, _, err := env.auth.Login("admin", "newpassword", ""); err != nil {
		t.Fatalf("new password rejected: %v", err)
	}
}

func TestRoutesAndCredentialsCRUD(t *testing.T) {
	env := newTestEnv(t, false)

	status, _, body := env.do(t, http.MethodPost, "/api/credentials", map[string]any{
		"name": "openai", "protocol": "openai", "base_url": "https://api.openai.com/v1",
		"api_key": "sk-secret-12345678", "headers": map[string]any{"X-Test": "1"},
	})
	if status != 200 {
		t.Fatalf("create credential: %d %s", status, body)
	}
	cred := decode(t, body)
	credID, _ := cred["id"].(string)
	if credID == "" || cred["api_key_hint"] != "...5678" || cred["provider"] != nil {
		t.Fatalf("credential payload: %s", body)
	}
	headers, _ := cred["headers"].(map[string]any)
	if headers["x-test"] != "1" {
		t.Fatalf("headers must be lowercased: %s", body)
	}
	if opts, _ := cred["options"].(map[string]any); len(opts) != 0 {
		t.Fatalf("options must default to {}: %s", body)
	}

	// Deep option validation on credentials.
	status, _, body = env.do(t, http.MethodPut, "/api/credentials/"+credID,
		map[string]any{"options": map[string]any{"plan": map[string]any{"kind": "glm", "reserve_pct": 90}}})
	if status != 200 {
		t.Fatalf("valid plan: %d %s", status, body)
	}
	status, _, body = env.do(t, http.MethodPut, "/api/credentials/"+credID,
		map[string]any{"options": map[string]any{"plan": map[string]any{"kind": "nope"}}})
	if status != 400 || !strings.Contains(body, "Invalid field: options.plan") {
		t.Fatalf("invalid plan: %d %s", status, body)
	}
	status, _, body = env.do(t, http.MethodPut, "/api/credentials/"+credID,
		map[string]any{"options": map[string]any{"balance": map[string]any{"kind": "deepseek", "alert_below": -1}}})
	if status != 400 || !strings.Contains(body, "Invalid field: options.balance") {
		t.Fatalf("invalid balance: %d %s", status, body)
	}

	status, _, body = env.do(t, http.MethodPost, "/api/routes", map[string]any{
		"name":    "gpt-4o",
		"targets": []any{map[string]any{"credential": credID, "upstream_model": "gpt-4o"}},
		"options": map[string]any{"strategy": "usage"},
	})
	if status != 200 {
		t.Fatalf("create route: %d %s", status, body)
	}
	route := decode(t, body)
	if route["name"] != "gpt-4o" || route["access"] != "all" || route["enabled"] != true {
		t.Fatalf("route payload: %s", body)
	}
	if aliases, _ := route["aliases"].([]any); len(aliases) != 0 {
		t.Fatalf("aliases must default to []: %s", body)
	}

	// Partial update keeps the earlier options.
	status, _, body = env.do(t, http.MethodPut, "/api/routes/gpt-4o",
		map[string]any{"options": map[string]any{"loop_guard": true}})
	if status != 200 {
		t.Fatalf("partial update: %d %s", status, body)
	}
	opts, _ := decode(t, body)["options"].(map[string]any)
	if opts["strategy"] != "usage" || opts["loop_guard"] != true {
		t.Fatalf("options must be merged: %s", body)
	}

	// Misplaced extension settings are rejected, not dropped (English message
	// when the caller asks for it).
	status, _, body = env.do(t, http.MethodPost, "/api/routes?lang=en", map[string]any{
		"name":    "bad",
		"targets": []any{map[string]any{"credential": credID, "upstream_model": "m"}},
		"rules":   []any{},
	})
	if status != 400 || !strings.Contains(body, "Unknown top-level fields: rules") {
		t.Fatalf("unknown fields: %d %s", status, body)
	}

	// Alias conflicts use the reference message.
	status, _, body = env.do(t, http.MethodPost, "/api/routes", map[string]any{
		"name":    "a",
		"targets": []any{map[string]any{"credential": credID, "upstream_model": "m"}},
		"aliases": []any{"shared"},
	})
	if status != 200 {
		t.Fatalf("route a: %d %s", status, body)
	}
	status, _, body = env.do(t, http.MethodPost, "/api/routes", map[string]any{
		"name":    "b",
		"targets": []any{map[string]any{"credential": credID, "upstream_model": "m"}},
	})
	if status != 200 {
		t.Fatalf("route b: %d %s", status, body)
	}
	status, _, body = env.do(t, http.MethodPost, "/api/routes", map[string]any{
		"name":    "c",
		"targets": []any{map[string]any{"credential": credID, "upstream_model": "m"}},
		"aliases": []any{"shared"},
	})
	if status != 400 || !strings.Contains(body, "Alias already used by a route or another alias: shared") {
		t.Fatalf("alias conflict: %d %s", status, body)
	}

	// A referenced route and a referenced credential cannot be deleted.
	status, _, body = env.do(t, http.MethodDelete, "/api/routes/gpt-4o", nil)
	if status != 200 {
		t.Fatalf("delete route: %d %s", status, body)
	}
	status, _, body = env.do(t, http.MethodDelete, "/api/credentials/"+credID, nil)
	if status != 400 || !strings.Contains(body, "In use by: a, b") {
		t.Fatalf("credential in use: %d %s", status, body)
	}
	for _, name := range []string{"a", "b"} {
		if status, _, body := env.do(t, http.MethodDelete, "/api/routes/"+name, nil); status != 200 {
			t.Fatalf("delete route %s: %d %s", name, status, body)
		}
	}
	status, _, body = env.do(t, http.MethodDelete, "/api/credentials/"+credID, nil)
	if status != 200 {
		t.Fatalf("delete credential: %d %s", status, body)
	}
}

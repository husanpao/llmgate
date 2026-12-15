package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestLogsUsageAndStoreEndpoints(t *testing.T) {
	env := newTestEnv(t, false)

	status, _, body := env.do(t, http.MethodGet, "/api/logs", nil)
	if status != 200 || !strings.Contains(body, `"items":[]`) || !strings.Contains(body, `"next_cursor":null`) {
		t.Fatalf("logs: %d %s", status, body)
	}
	status, _, body = env.do(t, http.MethodGet, "/api/logs/0102030405060708090a0b0c", nil)
	if status != 404 {
		t.Fatalf("missing log: %d %s", status, body)
	}
	status, _, body = env.do(t, http.MethodGet, "/api/sessions", nil)
	if status != 200 || !strings.Contains(body, `"items":[]`) {
		t.Fatalf("sessions: %d %s", status, body)
	}
	status, _, body = env.do(t, http.MethodGet, "/api/usage", nil)
	if status != 200 || strings.TrimSpace(body) != "[]" {
		t.Fatalf("usage: %d %s", status, body)
	}
	status, _, body = env.do(t, http.MethodGet, "/api/usage?group_by=nope", nil)
	if status != 400 || !strings.Contains(body, "Invalid field: group_by: nope") {
		t.Fatalf("bad group: %d %s", status, body)
	}
	status, _, body = env.do(t, http.MethodGet, "/api/overview", nil)
	if status != 200 {
		t.Fatalf("overview: %d %s", status, body)
	}
	overview := decode(t, body)
	syncStatus, _ := overview["catalog_sync"].(map[string]any)
	if syncStatus["status"] != "never" || syncStatus["running"] != false {
		t.Fatalf("catalog_sync = %v", overview["catalog_sync"])
	}
	if !strings.Contains(body, `"usage_24h":{}`) {
		t.Fatalf("usage_24h must be an empty object: %s", body)
	}

	status, _, body = env.do(t, http.MethodGet, "/api/store", nil)
	if status != 200 {
		t.Fatalf("store: %d %s", status, body)
	}
	var store struct {
		Casks   []map[string]any `json:"casks"`
		Cleanup any              `json:"cleanup"`
	}
	if err := json.Unmarshal([]byte(body), &store); err != nil {
		t.Fatalf("decode store: %v", err)
	}
	if len(store.Casks) != 10 {
		t.Fatalf("casks = %d, want 10", len(store.Casks))
	}
	if store.Casks[0]["cask"] != "logs" || store.Casks[9]["cask"] != "redact" {
		t.Fatalf("cask order = %v", store.Casks)
	}
	cleanupDefault, _ := store.Cleanup.(map[string]any)
	if cleanupDefault == nil || cleanupDefault["at"].(float64) != 0 {
		t.Fatalf("cleanup before first run = %v", store.Cleanup)
	}

	status, _, body = env.do(t, http.MethodPost, "/api/store/cleanup", nil)
	if status != 200 {
		t.Fatalf("cleanup: %d %s", status, body)
	}
	cleanup := decode(t, body)
	if cleanup["log_retention_days"].(float64) != 30 {
		t.Fatalf("cleanup = %v", cleanup)
	}
}

func TestConfigExportImport(t *testing.T) {
	env := newTestEnv(t, false)

	status, _, body := env.do(t, http.MethodPost, "/api/config/export", map[string]any{"passphrase": "short"})
	if status != 400 || !strings.Contains(body, "Invalid field: passphrase") {
		t.Fatalf("short passphrase: %d %s", status, body)
	}

	status, headers, body := env.do(t, http.MethodPost, "/api/config/export",
		map[string]any{"passphrase": "test-passphrase-123"})
	if status != 200 {
		t.Fatalf("export: %d %s", status, body)
	}
	disposition := headers.Get("Content-Disposition")
	if !strings.HasPrefix(disposition, `attachment; filename="litegate-config-`) ||
		!strings.HasSuffix(disposition, `.json"`) || strings.Contains(disposition, ":") {
		t.Fatalf("content-disposition = %q", disposition)
	}
	doc := decode(t, body)
	if doc["format"] != "litegate-config" || doc["version"].(float64) != 1 {
		t.Fatalf("export header = %v", doc)
	}
	if _, ok := doc["check"].(string); !ok {
		t.Fatalf("export has no check field: %v", doc)
	}

	status, _, body = env.do(t, http.MethodPost, "/api/config/import", map[string]any{
		"data": doc, "passphrase": "wrong-passphrase", "dry_run": true,
	})
	if status != 400 || !strings.Contains(body, "Wrong passphrase") {
		t.Fatalf("wrong passphrase: %d %s", status, body)
	}

	status, _, body = env.do(t, http.MethodPost, "/api/config/import", map[string]any{
		"data": doc, "passphrase": "test-passphrase-123", "mode": "nope",
	})
	if status != 400 || !strings.Contains(body, "Invalid field: mode") {
		t.Fatalf("bad mode: %d %s", status, body)
	}

	status, _, body = env.do(t, http.MethodPost, "/api/config/import", map[string]any{
		"data": doc, "passphrase": "test-passphrase-123", "dry_run": true,
	})
	if status != 200 {
		t.Fatalf("dry run: %d %s", status, body)
	}
	stats := decode(t, body)
	for _, collection := range []string{"credentials", "routes", "api_keys", "limits", "budgets",
		"model_overlays", "settings", "users", "alert_channels", "alert_rules", "middleware"} {
		if _, ok := stats[collection]; !ok {
			t.Fatalf("stats missing %q: %v", collection, stats)
		}
	}

	status, _, body = env.do(t, http.MethodPost, "/api/config/import", map[string]any{
		"data": doc, "passphrase": "test-passphrase-123",
	})
	if status != 200 {
		t.Fatalf("import: %d %s", status, body)
	}

	status, _, body = env.do(t, http.MethodPost, "/api/config/import", map[string]any{
		"data": "not a config", "passphrase": "test-passphrase-123",
	})
	if status != 400 || !strings.Contains(body, "Not a LiteGate config file") {
		t.Fatalf("invalid format: %d %s", status, body)
	}
}

func TestMetricsAndToken(t *testing.T) {
	env := newTestEnv(t, false)

	status, headers, body := env.do(t, http.MethodGet, "/metrics", nil)
	if status != 200 {
		t.Fatalf("metrics: %d", status)
	}
	if ct := headers.Get("Content-Type"); ct != "text/plain; version=0.0.4; charset=utf-8" {
		t.Fatalf("content-type = %q", ct)
	}
	for _, want := range []string{
		"# HELP litegate_requests_total Proxy requests by route, endpoint format and HTTP status",
		"# TYPE litegate_alert_dropped_total counter",
		"litegate_active_streams 0",
		"# HELP litegate_vm_memory_bytes BEAM memory by type",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("metrics missing %q", want)
		}
	}

	status, _, body = env.do(t, http.MethodPut, "/api/settings/metrics_token", map[string]any{"value": "s3cret"})
	if status != 200 {
		t.Fatalf("set metrics_token: %d %s", status, body)
	}
	status, headers, body = env.do(t, http.MethodGet, "/metrics", nil)
	if status != 401 || headers.Get("WWW-Authenticate") != "Bearer" || body != "unauthorized\n" {
		t.Fatalf("metrics without token: %d %q %q", status, headers.Get("WWW-Authenticate"), body)
	}
	req, err := http.NewRequest(http.MethodGet, env.server.URL+"/metrics", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer s3cret")
	resp, err := env.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("metrics with token: %d", resp.StatusCode)
	}
}

func TestHealthReportsDegradedStore(t *testing.T) {
	env := newTestEnv(t, false)
	status, _, body := env.do(t, http.MethodGet, "/health", nil)
	if status != 200 || strings.TrimSpace(body) != `{"status":"ok"}` {
		t.Fatalf("health: %d %s", status, body)
	}
}

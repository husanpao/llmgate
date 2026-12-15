package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"github.com/husanpao/llmgate/internal/config"
	"github.com/husanpao/llmgate/internal/store/sqlite"
)

func newService(t *testing.T, env map[string]string) (*Service, *sqlite.DB) {
	t.Helper()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "litegate.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	cfg := config.New(config.WithEnvLookup(func(k string) (string, bool) {
		v, ok := env[k]
		return v, ok
	}))
	return New(db, cfg, slog.New(slog.NewTextHandler(io.Discard, nil))), db
}

// fixture mirrors the models.dev shape used by lg_catalog_tests.
func fixture() map[string]any {
	return map[string]any{
		"anthropic": map[string]any{
			"id":   "anthropic",
			"name": "Anthropic",
			"npm":  "@ai-sdk/anthropic",
			"env":  []any{"ANTHROPIC_API_KEY"},
			"models": map[string]any{
				"claude-haiku-4-5": map[string]any{
					"id":    "claude-haiku-4-5",
					"name":  "Claude Haiku 4.5",
					"limit": map[string]any{"context": 200000, "output": 64000},
					"cost": map[string]any{
						"input": 1, "output": 5, "cache_read": 0.1, "cache_write": 1.25,
					},
				},
			},
		},
		"deepseek": map[string]any{
			"id":   "deepseek",
			"name": "DeepSeek",
			"npm":  "@ai-sdk/openai-compatible",
			"api":  "https://api.deepseek.com",
			"models": map[string]any{
				"deepseek-chat": map[string]any{
					"name": "DeepSeek Chat",
					"cost": map[string]any{"input": 0.27, "output": 1.1},
				},
				"deepseek-old": map[string]any{"name": "Old"},
			},
		},
		"bedrock": map[string]any{
			"name":   "Bedrock",
			"npm":    "@ai-sdk/amazon-bedrock",
			"models": map[string]any{},
		},
	}
}

func importData(t *testing.T, svc *Service, data map[string]any) map[string]any {
	t.Helper()
	body, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	stats, err := svc.Import(context.Background(), body)
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	return stats
}

func TestImportAndLookup(t *testing.T) {
	svc, db := newService(t, nil)
	stats := importData(t, svc, fixture())
	if stats["providers"] != 3 || stats["models"] != 3 || stats["changed_models"] != 3 ||
		stats["changed_providers"] != 3 || stats["removed_models"] != 0 || stats["status"] != "ok" {
		t.Fatalf("stats = %#v", stats)
	}

	m, ok, err := svc.Model("anthropic", "claude-haiku-4-5")
	if err != nil || !ok {
		t.Fatalf("model: %v %v", ok, err)
	}
	if m["name"] != "Claude Haiku 4.5" || m["source"] != "synced" ||
		m["provider"] != "anthropic" || m["id"] != "claude-haiku-4-5" {
		t.Fatalf("model = %#v", m)
	}
	var stored string
	if err := db.SQLDB().QueryRow(
		`SELECT info FROM catalog_model WHERE provider = ? AND model_id = ?`,
		"anthropic", "claude-haiku-4-5").Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stored, `"id"`) {
		t.Fatalf("stored info keeps the id field: %s", stored)
	}

	models, err := svc.Models("deepseek")
	if err != nil || len(models) != 2 {
		t.Fatalf("models = %v, %v", models, err)
	}
	if models[0]["id"] != "deepseek-chat" || models[1]["id"] != "deepseek-old" {
		t.Fatalf("models not sorted: %#v", models)
	}
	all, err := svc.Models("")
	if err != nil || len(all) != 3 {
		t.Fatalf("all models = %d, %v", len(all), err)
	}

	providers, err := svc.Providers()
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, len(providers))
	for i, p := range providers {
		ids[i] = p["id"].(string)
	}
	if strings.Join(ids, ",") != "anthropic,bedrock,deepseek" {
		t.Fatalf("provider order = %v", ids)
	}

	bedrock, ok, err := svc.Provider("bedrock")
	if err != nil || !ok {
		t.Fatalf("provider: %v %v", ok, err)
	}
	if bedrock["protocol"] != nil || bedrock["api"] != nil || bedrock["npm"] != "@ai-sdk/amazon-bedrock" {
		t.Fatalf("bedrock = %#v", bedrock)
	}
	if env, ok := bedrock["env"].([]any); !ok || len(env) != 0 {
		t.Fatalf("bedrock env = %#v", bedrock["env"])
	}
	if bedrock["synced_at"].(int64) == 0 {
		t.Fatalf("synced_at = %v", bedrock["synced_at"])
	}

	anthropic, ok, err := svc.Provider("anthropic")
	if err != nil || !ok {
		t.Fatalf("provider: %v %v", ok, err)
	}
	if anthropic["protocol"] != "anthropic" || anthropic["source"] != "synced" {
		t.Fatalf("anthropic = %#v", anthropic)
	}
	if env := anthropic["env"].([]any); len(env) != 1 || env[0] != "ANTHROPIC_API_KEY" {
		t.Fatalf("anthropic env = %#v", env)
	}
	if _, ok, err := svc.Provider("nope"); err != nil || ok {
		t.Fatalf("unknown provider: %v %v", ok, err)
	}

	st := svc.Status()
	if st["status"] != "ok" || st["running"] != false || st["source"] != "import" || st["models"] != float64(3) {
		t.Fatalf("status = %#v", st)
	}
}

func TestImportSkipsUnchangedAndRemovesStale(t *testing.T) {
	svc, db := newService(t, nil)
	importData(t, svc, fixture())

	var before int64
	if err := db.SQLDB().QueryRow(
		`SELECT synced_at FROM catalog_model WHERE provider = ? AND model_id = ?`,
		"anthropic", "claude-haiku-4-5").Scan(&before); err != nil {
		t.Fatal(err)
	}

	stats := importData(t, svc, fixture())
	if stats["changed_models"] != 0 || stats["changed_providers"] != 0 || stats["removed_models"] != 0 {
		t.Fatalf("resync stats = %#v", stats)
	}
	var after int64
	if err := db.SQLDB().QueryRow(
		`SELECT synced_at FROM catalog_model WHERE provider = ? AND model_id = ?`,
		"anthropic", "claude-haiku-4-5").Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatalf("unchanged model rewritten: %d -> %d", before, after)
	}

	trimmed := fixture()
	delete(trimmed, "bedrock")
	deepseek := trimmed["deepseek"].(map[string]any)
	delete(deepseek["models"].(map[string]any), "deepseek-old")
	stats = importData(t, svc, trimmed)
	if stats["removed_models"] != 1 || stats["removed_providers"] != 1 ||
		stats["changed_models"] != 0 || stats["providers"] != 2 || stats["models"] != 2 {
		t.Fatalf("trim stats = %#v", stats)
	}
	if _, ok, err := svc.Model("deepseek", "deepseek-old"); err != nil || ok {
		t.Fatalf("stale model still there: %v %v", ok, err)
	}
	if _, ok, err := svc.Provider("bedrock"); err != nil || ok {
		t.Fatalf("stale provider still there: %v %v", ok, err)
	}
}

func TestImportRejectsInvalid(t *testing.T) {
	cases := []struct {
		name string
		body string
		want error
	}{
		{"bad json", "{not json", nil},
		{"null", "null", nil},
		{"empty", "{}", ErrEmptyCatalog},
		{"not a provider", `{"a": 1}`, ErrNotCatalog},
		{"no models", `{"a": {"name": "A"}}`, ErrNotCatalog},
		{"models not object", `{"a": {"models": []}}`, ErrNotCatalog},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, _ := newService(t, nil)
			_, err := svc.Import(context.Background(), []byte(tc.body))
			if err == nil {
				t.Fatal("want error")
			}
			if tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			st := svc.Status()
			if st["status"] != "error" || st["running"] != false {
				t.Fatalf("status = %#v", st)
			}
			if msg, ok := st["error"].(string); !ok || msg == "" {
				t.Fatalf("status error = %#v", st["error"])
			}
			if models, err := svc.Models(""); err != nil || len(models) != 0 {
				t.Fatalf("catalog written on failure: %d %v", len(models), err)
			}
		})
	}
}

func TestOverlayOverridesAndNullDeletes(t *testing.T) {
	svc, _ := newService(t, nil)
	importData(t, svc, fixture())

	err := svc.PutOverlay("anthropic", "claude-haiku-4-5", map[string]any{
		"name":     "Haiku (company)",
		"cost":     map[string]any{"input": 2.0, "cache_write": nil},
		"id":       "ignored",
		"provider": "ignored",
		"source":   "ignored",
	})
	if err != nil {
		t.Fatal(err)
	}

	m, ok, err := svc.Model("anthropic", "claude-haiku-4-5")
	if err != nil || !ok {
		t.Fatalf("model: %v %v", ok, err)
	}
	if m["source"] != "overridden" || m["name"] != "Haiku (company)" {
		t.Fatalf("model = %#v", m)
	}
	if got := m["limit"].(map[string]any)["context"]; got != 200000.0 {
		t.Fatalf("limit lost: %#v", m["limit"])
	}
	cost := m["cost"].(map[string]any)
	if _, ok := cost["cache_write"]; ok {
		t.Fatalf("null did not delete cache_write: %#v", cost)
	}
	if cost["input"] != 2.0 || cost["output"] != 5.0 || cost["cache_read"] != 0.1 {
		t.Fatalf("cost = %#v", cost)
	}

	p, ok, err := svc.Pricing("anthropic", "claude-haiku-4-5")
	if err != nil || !ok {
		t.Fatalf("pricing: %v %v", ok, err)
	}
	if p.Input != 2 || p.Output != 5 || p.CacheRead != 0.1 || p.CacheWrite != 2 ||
		p.Image != 0 || p.TTS != 0 {
		t.Fatalf("pricing = %#v", p)
	}

	over, ok, err := svc.Overlay("anthropic", "claude-haiku-4-5")
	if err != nil || !ok {
		t.Fatalf("overlay: %v %v", ok, err)
	}
	if len(over) != 2 {
		t.Fatalf("overlay not cleaned: %#v", over)
	}
	for _, k := range []string{"id", "provider", "source"} {
		if _, ok := over[k]; ok {
			t.Fatalf("overlay keeps %q: %#v", k, over)
		}
	}

	// L0 is untouched by an override.
	if base, ok, err := svc.Model("deepseek", "deepseek-chat"); err != nil || !ok ||
		base["source"] != "synced" {
		t.Fatalf("other model = %#v %v %v", base, ok, err)
	}

	if err := svc.DeleteOverlay("anthropic", "claude-haiku-4-5"); err != nil {
		t.Fatal(err)
	}
	if m, ok, err := svc.Model("anthropic", "claude-haiku-4-5"); err != nil || !ok || m["source"] != "synced" {
		t.Fatalf("after delete = %#v %v %v", m, ok, err)
	}
	if _, ok, err := svc.Overlay("anthropic", "claude-haiku-4-5"); err != nil || ok {
		t.Fatalf("overlay still there: %v %v", ok, err)
	}
	// Deleting an unknown override succeeds.
	if err := svc.DeleteOverlay("nope", "nope"); err != nil {
		t.Fatal(err)
	}
}

func TestOverlayKeepsCreatedAt(t *testing.T) {
	svc, db := newService(t, nil)
	if err := svc.PutOverlay("p", "m", map[string]any{"name": "first"}); err != nil {
		t.Fatal(err)
	}
	var created, updated int64
	if err := db.SQLDB().QueryRow(
		`SELECT created_at, updated_at FROM model_overlay WHERE provider = ? AND model_id = ?`,
		"p", "m").Scan(&created, &updated); err != nil {
		t.Fatal(err)
	}
	if err := svc.PutOverlay("p", "m", map[string]any{"name": "second"}); err != nil {
		t.Fatal(err)
	}
	var created2, updated2 int64
	if err := db.SQLDB().QueryRow(
		`SELECT created_at, updated_at FROM model_overlay WHERE provider = ? AND model_id = ?`,
		"p", "m").Scan(&created2, &updated2); err != nil {
		t.Fatal(err)
	}
	if created2 != created {
		t.Fatalf("created_at changed: %d -> %d", created, created2)
	}
	if updated2 < updated {
		t.Fatalf("updated_at went backwards: %d -> %d", updated, updated2)
	}
	if over, _, _ := svc.Overlay("p", "m"); over["name"] != "second" {
		t.Fatalf("overlay = %#v", over)
	}
}

func TestOverlayCustomModel(t *testing.T) {
	svc, _ := newService(t, nil)
	importData(t, svc, fixture())

	if err := svc.PutOverlay("my-vllm", "qwen3-32b", map[string]any{
		"name":   "Qwen3 32B",
		"source": "ignored",
	}); err != nil {
		t.Fatal(err)
	}
	m, ok, err := svc.Model("my-vllm", "qwen3-32b")
	if err != nil || !ok {
		t.Fatalf("model: %v %v", ok, err)
	}
	if m["source"] != "custom" || m["name"] != "Qwen3 32B" || m["provider"] != "my-vllm" {
		t.Fatalf("model = %#v", m)
	}
	over, ok, err := svc.Overlay("my-vllm", "qwen3-32b")
	if err != nil || !ok || over["name"] != "Qwen3 32B" || len(over) != 1 {
		t.Fatalf("overlay = %#v %v %v", over, ok, err)
	}

	providers, err := svc.Providers()
	if err != nil {
		t.Fatal(err)
	}
	var custom map[string]any
	for _, p := range providers {
		if p["id"] == "my-vllm" {
			custom = p
		}
	}
	if custom == nil || custom["source"] != "custom" || custom["name"] != "my-vllm" || len(custom) != 3 {
		t.Fatalf("custom provider = %#v", custom)
	}
	// A custom provider is not an L0 provider.
	if _, ok, err := svc.Provider("my-vllm"); err != nil || ok {
		t.Fatalf("Provider(custom) = %v %v", ok, err)
	}
	if models, err := svc.Models("my-vllm"); err != nil || len(models) != 1 {
		t.Fatalf("custom models = %d %v", len(models), err)
	}

	if err := svc.PutOverlay("", "x", nil); err == nil {
		t.Fatal("empty provider accepted")
	}
	if err := svc.PutOverlay("x", "", nil); err == nil {
		t.Fatal("empty id accepted")
	}
}

func TestPricingFallback(t *testing.T) {
	svc, _ := newService(t, nil)
	importData(t, svc, fixture())

	p, ok, err := svc.Pricing("deepseek", "deepseek-chat")
	if err != nil || !ok {
		t.Fatalf("pricing: %v %v", ok, err)
	}
	want := Pricing{Input: 0.27, Output: 1.1, CacheRead: 0.27, CacheWrite: 0.27}
	if p != want {
		t.Fatalf("pricing = %#v, want %#v", p, want)
	}

	free, ok, err := svc.Pricing("deepseek", "deepseek-old")
	if err != nil || !ok {
		t.Fatalf("pricing: %v %v", ok, err)
	}
	if free != (Pricing{}) {
		t.Fatalf("costless model = %#v", free)
	}

	if _, ok, err := svc.Pricing("x", "y"); err != nil || ok {
		t.Fatalf("unknown pricing = %v %v", ok, err)
	}
}

func TestProtocolMapping(t *testing.T) {
	svc, _ := newService(t, nil)
	importData(t, svc, fixture())

	proto, base, ok, err := svc.Protocol("anthropic")
	if err != nil || !ok || proto != "anthropic" || base != "https://api.anthropic.com" {
		t.Fatalf("anthropic = %q %q %v %v", proto, base, ok, err)
	}
	proto, base, ok, err = svc.Protocol("deepseek")
	if err != nil || !ok || proto != "openai" || base != "https://api.deepseek.com" {
		t.Fatalf("deepseek = %q %q %v %v", proto, base, ok, err)
	}
	if _, _, ok, err := svc.Protocol("bedrock"); err != nil || ok {
		t.Fatalf("bedrock = %v %v", ok, err)
	}
	if _, _, ok, err := svc.Protocol("nope"); err != nil || ok {
		t.Fatalf("unknown = %v %v", ok, err)
	}

	cases := []struct {
		npm  string
		ok   bool
		prot string
		url  string
	}{
		{"@ai-sdk/google", true, "openai", "https://generativelanguage.googleapis.com/v1beta/openai"},
		{"@ai-sdk/openai-compatible", true, "openai", ""},
		{"@openrouter/ai-sdk-provider", true, "openai", "https://openrouter.ai/api/v1"},
		{"@ai-sdk/groq", true, "openai", "https://api.groq.com/openai/v1"},
		{"venice-ai-sdk-provider", true, "openai", "https://api.venice.ai/api/v1"},
		{"@ai-sdk/amazon-bedrock", false, "", ""},
		{"", false, "", ""},
	}
	for _, tc := range cases {
		prot, url, ok := protocolFromNPM(tc.npm)
		if ok != tc.ok || prot != tc.prot || url != tc.url {
			t.Fatalf("protocol(%q) = %q %q %v", tc.npm, prot, url, ok)
		}
	}
}

func TestStatusNever(t *testing.T) {
	svc, _ := newService(t, nil)
	st := svc.Status()
	if st["status"] != "never" || st["running"] != false || len(st) != 2 {
		t.Fatalf("status = %#v", st)
	}
}

package credential

import (
	"path/filepath"
	"testing"

	"github.com/husanpao/llmgate/internal/platform/secret"
	"github.com/husanpao/llmgate/internal/store/sqlite"
)

func newService(t *testing.T) (*Service, *sqlite.DB) {
	t.Helper()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "litegate.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	keys, err := secret.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	return New(db, keys), db
}

func create(t *testing.T, svc *Service) map[string]any {
	t.Helper()
	c, err := svc.Create(map[string]any{
		"name":     "openai",
		"protocol": "openai",
		"base_url": "https://api.openai.com/v1",
		"api_key":  "sk-abcdefgh1234",
		"headers":  map[string]any{"X-Test": "1", "X-Bad": 2},
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	return svc.ToMap(c)
}

func TestCreateAndToMap(t *testing.T) {
	svc, _ := newService(t)
	got := create(t, svc)

	if got["name"] != "openai" || got["protocol"] != "openai" || got["enabled"] != true {
		t.Fatalf("payload: %v", got)
	}
	if got["api_key_hint"] != "...1234" {
		t.Fatalf("hint: %v", got["api_key_hint"])
	}
	headers, _ := got["headers"].(map[string]any)
	if len(headers) != 1 || headers["x-test"] != "1" {
		t.Fatalf("headers: %v", got["headers"])
	}
	if got["provider"] != nil {
		t.Fatalf("provider must be null: %v", got["provider"])
	}
	if options, _ := got["options"].(map[string]any); len(options) != 0 {
		t.Fatalf("options: %v", got["options"])
	}
}

func TestCreateRequiresFields(t *testing.T) {
	svc, _ := newService(t)

	cases := []struct {
		in   map[string]any
		want string
	}{
		{map[string]any{"protocol": "openai", "base_url": "https://x"}, "Missing field: name"},
		{map[string]any{"name": "n", "base_url": "https://x"}, "Missing field: protocol"},
		{map[string]any{"name": "n", "protocol": "openai"}, "Missing field: base_url"},
		{map[string]any{"name": "", "protocol": "openai", "base_url": "https://x"}, "Invalid field: name"},
		{map[string]any{"name": "n", "protocol": "grpc", "base_url": "https://x"}, "Invalid field: protocol"},
		{map[string]any{"name": "n", "protocol": "openai", "base_url": "ftp://x"}, "Invalid field: base_url"},
		{map[string]any{"name": "n", "protocol": "openai", "base_url": "https://x", "headers": []any{}}, "Invalid field: headers"},
		{map[string]any{"name": "n", "protocol": "openai", "base_url": "https://x", "enabled": "yes"}, "Invalid field: enabled"},
		{map[string]any{"name": "n", "protocol": "openai", "base_url": "https://x", "options": []any{}}, "Invalid field: options"},
		{map[string]any{"name": "n", "protocol": "openai", "base_url": "https://x",
			"options": map[string]any{"plan": map[string]any{"kind": "nope"}}}, "Invalid field: options.plan"},
		{map[string]any{"name": "n", "protocol": "openai", "base_url": "https://x",
			"options": map[string]any{"balance": map[string]any{"kind": "stripe"}}}, "Invalid field: options.balance"},
	}
	for i, c := range cases {
		_, err := svc.Create(c.in)
		if err == nil || Describe(err.(*Error)) != c.want {
			t.Fatalf("case %d: got %v want %s", i, err, c.want)
		}
	}
}

func TestUpdateKeepsOrClearsKey(t *testing.T) {
	svc, _ := newService(t)
	created, err := svc.Create(map[string]any{
		"name": "n", "protocol": "openai", "base_url": "https://x", "api_key": "sk-abcdefgh1234",
	})
	if err != nil {
		t.Fatal(err)
	}
	updated, err := svc.Update(created.ID, map[string]any{
		"name":    "renamed",
		"options": map[string]any{"max_rpm": 60},
	})
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if updated.Name != "renamed" || updated.Options["max_rpm"] != 60 {
		t.Fatalf("update result: %+v", updated)
	}
	if hint := svc.ToMap(updated)["api_key_hint"]; hint != "...1234" {
		t.Fatalf("key must be kept: %v", hint)
	}
	cleared, err := svc.Update(created.ID, map[string]any{"api_key": nil})
	if err != nil {
		t.Fatal(err)
	}
	if hint := svc.ToMap(cleared)["api_key_hint"]; hint != nil {
		t.Fatalf("key must be cleared: %v", hint)
	}
	if _, err := svc.Update("cred_nope", map[string]any{"name": "x"}); err == nil ||
		Describe(err.(*Error)) != "Not found" {
		t.Fatalf("missing credential: %v", err)
	}
}

func TestDeleteRefusedWhileUsedByRoute(t *testing.T) {
	svc, db := newService(t)
	created, err := svc.Create(map[string]any{
		"name": "n", "protocol": "openai", "base_url": "https://x",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQLDB().Exec(`INSERT INTO route
		(name, targets, fallbacks, access, options, enabled, created_at, updated_at)
		VALUES ('r', ?, '[]', '"all"', '{}', 1, 1, 1)`,
		`[{"credential":"`+created.ID+`","upstream_model":"m","model_ref":null,"weight":1,"priority":0,"enabled":true}]`,
	); err != nil {
		t.Fatal(err)
	}
	err = svc.Delete(created.ID)
	if err == nil || Describe(err.(*Error)) != "In use by: r" {
		t.Fatalf("in-use delete: %v", err)
	}
	if _, err := db.SQLDB().Exec(`DELETE FROM route`); err != nil {
		t.Fatal(err)
	}
	if err := svc.Delete(created.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	// Deleting an unknown credential succeeds, like mnesia:delete/1.
	if err := svc.Delete(created.ID); err != nil {
		t.Fatalf("delete unknown: %v", err)
	}
}

func TestFromProviderUsesCatalog(t *testing.T) {
	svc, db := newService(t)

	_, err := svc.FromProvider("anthropic", nil, nil)
	if err == nil || Describe(err.(*Error)) != "Provider protocol not supported: anthropic" {
		t.Fatalf("unknown provider: %v", err)
	}

	if _, err := db.SQLDB().Exec(`INSERT INTO catalog_provider
		(id, name, npm, api, env, synced_at) VALUES (?, ?, ?, ?, '[]', 1)`,
		"anthropic", "Anthropic", "@ai-sdk/anthropic", nil); err != nil {
		t.Fatal(err)
	}
	created, err := svc.FromProvider("anthropic", nil, nil)
	if err != nil {
		t.Fatalf("from provider: %v", err)
	}
	if created.Protocol != "anthropic" || created.BaseURL != "https://api.anthropic.com" ||
		created.Name != "Anthropic" || created.Provider == nil || *created.Provider != "anthropic" {
		t.Fatalf("created: %+v", created)
	}

	// Providers whose npm is unmapped but that expose an OpenAI-compatible API
	// (zhipuai) fall back to that URL; the default name is the catalog display
	// name.
	if _, err := db.SQLDB().Exec(`INSERT INTO catalog_provider
		(id, name, npm, api, env, synced_at) VALUES (?, ?, ?, ?, '[]', 1)`,
		"zhipuai", "智谱 AI", "@zhipuai/ai-sdk-provider",
		"https://open.bigmodel.cn/api/paas/v4"); err != nil {
		t.Fatal(err)
	}
	zhipu, err := svc.FromProvider("zhipuai", nil, nil)
	if err != nil {
		t.Fatalf("zhipuai from provider: %v", err)
	}
	if zhipu.Protocol != "openai" || zhipu.BaseURL != "https://open.bigmodel.cn/api/paas/v4" ||
		zhipu.Name != "智谱 AI" || zhipu.Provider == nil || *zhipu.Provider != "zhipuai" {
		t.Fatalf("zhipuai credential: %+v", zhipu)
	}

	key := "sk-test-123456789"
	named := "custom"
	withKey, err := svc.FromProvider("anthropic", &key, &named)
	if err != nil {
		t.Fatal(err)
	}
	if withKey.Name != "custom" || svc.ToMap(withKey)["api_key_hint"] != "...6789" {
		t.Fatalf("named credential: %+v", withKey)
	}
}

func TestBalanceSuggest(t *testing.T) {
	cases := map[string]any{
		"https://api.deepseek.com/v1":   "deepseek",
		"https://api.moonshot.cn/v1":    "moonshot",
		"https://api.moonshot.ai/v1":    "moonshot",
		"https://openrouter.ai/api/v1":  "openrouter",
		"https://api.openai.com/v1":     nil,
		"https://API.DEEPSEEK.COM/user": "deepseek",
	}
	for baseURL, want := range cases {
		if got := BalanceSuggest(baseURL); got != want {
			t.Fatalf("%s: got %v want %v", baseURL, got, want)
		}
	}
	if got := BalanceSuggest("://bad"); got != nil {
		t.Fatalf("invalid URL: %v", got)
	}
}

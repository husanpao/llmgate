package exchange

import (
	"encoding/json"
	"testing"

	"github.com/husanpao/llmgate/internal/platform/secret"
	"github.com/husanpao/llmgate/internal/routeadmin"
)

// TestReplaceImportKeepsRouteRules reproduces the golden seed: a route with
// options.rules exported from the reference, imported with mode=replace into a
// fresh instance, must still carry the rules when read back.
func TestReplaceImportKeepsRouteRules(t *testing.T) {
	svc, db := newService(t)
	keyring, err := secret.New(bytes32(7))
	if err != nil {
		t.Fatalf("keyring: %v", err)
	}
	enc, err := keyring.Encrypt("sk-upstream")
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	rules := `{"rules":[{"use":"qwen4-35b-a3b-anthropic","when":{"client":["anthropic"]}}]}`
	stmts := []string{
		`INSERT INTO credential (id, name, protocol, base_url, api_key_enc, headers, provider, options, enabled, created_at, updated_at)
		 VALUES ('cred_openai', 'openai', 'openai', 'https://api.example.com/v1', '` + enc + `', '[]', 'openai', '{}', 1, 1, 1)`,
		`INSERT INTO credential (id, name, protocol, base_url, api_key_enc, headers, provider, options, enabled, created_at, updated_at)
		 VALUES ('cred_anthropic', 'anthropic', 'anthropic', 'https://api.example.com', '` + enc + `', '[]', 'anthropic', '{}', 1, 1, 1)`,
		`INSERT INTO route (name, targets, fallbacks, access, options, enabled, created_at, updated_at)
		 VALUES ('qwen4-35b-a3b', '[{"credential":"cred_openai","upstream_model":"qwen4-35b-a3b","model_ref":null,"weight":1,"priority":0,"enabled":true}]', '[]', '"all"', '` + rules + `', 1, 1, 1)`,
		`INSERT INTO route (name, targets, fallbacks, access, options, enabled, created_at, updated_at)
		 VALUES ('qwen4-35b-a3b-anthropic', '[{"credential":"cred_anthropic","upstream_model":"qwen4-35b-a3b","model_ref":null,"weight":1,"priority":0,"enabled":true}]', '[]', '"all"', '{}', 1, 1, 1)`,
		`INSERT INTO route_alias (alias, route) VALUES ('seppia/Qwen4-35B-A3B', 'qwen4-35b-a3b')`,
	}
	for _, stmt := range stmts {
		if _, err := db.SQLDB().Exec(stmt); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}

	doc, err := svc.Export(testPassphrase)
	if err != nil {
		t.Fatalf("export: %v", err)
	}

	target, targetDB := newService(t)
	if _, err := target.Import(doc, testPassphrase, "replace", false); err != nil {
		t.Fatalf("import: %v", err)
	}

	var raw string
	if err := targetDB.SQLDB().QueryRow(`SELECT options FROM route WHERE name = ?`,
		"qwen4-35b-a3b").Scan(&raw); err != nil {
		t.Fatalf("read options: %v", err)
	}
	var options map[string]any
	if err := json.Unmarshal([]byte(raw), &options); err != nil {
		t.Fatalf("decode options: %v", err)
	}
	if _, ok := options["rules"]; !ok {
		t.Fatalf("rules lost on import, options = %s", raw)
	}

	got, err := routeadmin.New(targetDB).Get("qwen4-35b-a3b")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if _, ok := got.Options["rules"]; !ok {
		t.Fatalf("rules missing on read back: %#v", got.Options)
	}
}

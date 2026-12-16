package server

import (
	"net/http"
	"testing"
)

// TestCredentialHealthAndLiveCompatibilityFields locks the console fields the
// Go build was missing: options.max_concurrency on credentials, per-target
// concurrency in /api/health and tier/answering/concurrency in /api/live/state.
func TestCredentialHealthAndLiveCompatibilityFields(t *testing.T) {
	env := newTestEnv(t, false)

	status, _, body := env.do(t, http.MethodPost, "/api/credentials", map[string]any{
		"name": "limited", "protocol": "openai", "base_url": "http://127.0.0.1:1",
		"api_key": "sk-test", "options": map[string]any{"max_concurrency": float64(4)},
	})
	if status != http.StatusOK {
		t.Fatalf("create credential: %d %s", status, body)
	}
	credID, _ := decode(t, body)["id"].(string)
	if credID == "" {
		t.Fatalf("credential id missing: %s", body)
	}

	status, _, body = env.do(t, http.MethodGet, "/api/credentials", nil)
	if status != http.StatusOK {
		t.Fatalf("list credentials: %d %s", status, body)
	}
	creds := decodeArray(t, body)
	if len(creds) != 1 {
		t.Fatalf("credentials = %s", body)
	}
	options, ok := creds[0].(map[string]any)["options"].(map[string]any)
	if !ok || options["max_concurrency"] != float64(4) {
		t.Fatalf("options.max_concurrency = %+v", creds[0])
	}

	status, _, body = env.do(t, http.MethodPost, "/api/routes", map[string]any{
		"name": "r1",
		"targets": []any{map[string]any{
			"credential": credID, "upstream_model": "m1", "weight": float64(1), "enabled": true,
		}},
	})
	if status != http.StatusOK {
		t.Fatalf("create route: %d %s", status, body)
	}

	status, _, body = env.do(t, http.MethodGet, "/api/health", nil)
	if status != http.StatusOK {
		t.Fatalf("admin health: %d %s", status, body)
	}
	targets, _ := decode(t, body)["targets"].([]any)
	if len(targets) != 1 {
		t.Fatalf("health targets = %s", body)
	}
	target := targets[0].(map[string]any)
	conc, ok := target["concurrency"].(map[string]any)
	if !ok || conc["max"] != float64(4) || conc["inflight"] != float64(0) || conc["queued"] != float64(0) {
		t.Fatalf("health concurrency = %+v", target["concurrency"])
	}
	if _, ok := target["error_kinds"].(map[string]any); !ok {
		t.Fatalf("error_kinds must be an object: %s", body)
	}

	status, _, body = env.do(t, http.MethodGet, "/api/live/state?route=r1", nil)
	if status != http.StatusOK {
		t.Fatalf("live state: %d %s", status, body)
	}
	liveTargets, _ := decode(t, body)["targets"].([]any)
	if len(liveTargets) != 1 {
		t.Fatalf("live targets = %s", body)
	}
	liveTarget := liveTargets[0].(map[string]any)
	if liveTarget["tier"] != "hot" || liveTarget["answering"] != float64(0) ||
		liveTarget["state"] != "idle" {
		t.Fatalf("live target = %+v", liveTarget)
	}
	liveConc, ok := liveTarget["concurrency"].(map[string]any)
	if !ok || liveConc["max"] != float64(4) {
		t.Fatalf("live concurrency must stay an object: %+v", liveTarget["concurrency"])
	}
}

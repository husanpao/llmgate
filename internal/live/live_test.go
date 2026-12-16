package live

import "testing"

func TestAnsweringCountsAttemptingRequests(t *testing.T) {
	hub := New()
	hub.RequestStart("r1", map[string]any{"route": "route", "client": "other"})
	hub.AttemptStart("r1", map[string]any{
		"route": "route", "credential": "cred", "upstream_model": "model",
	})
	if n := hub.Answering("cred", "model"); n != 1 {
		t.Fatalf("answering = %d, want 1", n)
	}
	if n := hub.Answering("other", "model"); n != 0 {
		t.Fatalf("other target answering = %d", n)
	}
	hub.AttemptEnd("r1", map[string]any{"ok": false})
	if n := hub.Answering("cred", "model"); n != 0 {
		t.Fatalf("answering after failed attempt = %d", n)
	}
}

func TestStateTargetsKeepConcurrencyObject(t *testing.T) {
	hub := New()
	hub.SetTargets(func(route string) []map[string]any {
		return []map[string]any{{
			"route": route, "credential": "cred", "upstream_model": "model",
			"tier": "hot", "state": "idle", "answering": 0,
			"concurrency": map[string]any{"inflight": 1, "queued": 0, "max": 2},
		}}
	})
	state := hub.State("route")
	targets, _ := state["targets"].([]map[string]any)
	if len(targets) != 1 {
		t.Fatalf("targets = %+v", state["targets"])
	}
	conc, ok := targets[0]["concurrency"].(map[string]any)
	if !ok || conc["max"] != 2 {
		t.Fatalf("concurrency must stay an object: %+v", targets[0]["concurrency"])
	}
	if targets[0]["tier"] != "hot" || targets[0]["answering"] != 0 {
		t.Fatalf("target row = %+v", targets[0])
	}
}

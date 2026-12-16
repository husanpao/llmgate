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

// TestPublishedEventsDoNotShareActiveState pins the request_start fix: the
// event map must not alias the active-request entry that Decision and
// AttemptStart mutate in place (concurrent map iteration and map write).
func TestPublishedEventsDoNotShareActiveState(t *testing.T) {
	hub := New()
	events, _, cancel := hub.Subscribe()
	defer cancel()

	info := map[string]any{"route": "r1", "model": "m1", "client": "other"}
	hub.RequestStart("req-1", info)
	ev := <-events
	if ev.Type != "request_start" || ev.Data["route"] != "r1" {
		t.Fatalf("start event: %+v", ev)
	}
	info["route"] = "mutated"
	if ev.Data["route"] != "r1" {
		t.Fatalf("event aliases caller info: %+v", ev.Data)
	}

	hub.Decision("req-1", map[string]any{"route": "r2"})
	<-events // decision event
	hub.AttemptStart("req-1", map[string]any{
		"credential": "cred", "upstream_model": "model",
	})
	<-events // attempt_start event

	if ev.Data["route"] != "r1" {
		t.Fatalf("request_start shares active state: %+v", ev.Data)
	}
	if ev.Data["state"] != "waiting" {
		t.Fatalf("request_start state mutated: %+v", ev.Data)
	}
}

package dashboard

import (
	"encoding/json"
	"testing"
	"time"
)

func TestScopeIsolationAndCards(t *testing.T) {
	now := time.Unix(1700000000, 0)
	h := New(Options{Now: func() time.Time { return now }})
	at := now.UnixMilli() - 100

	h.Begin("live", "u1", true)
	h.Observe(Request{ID: "a", UserID: "u1", Route: "r1", Model: "m1", Status: 200,
		DurationMs: 120, Input: 10, Output: 5, Cost: 0.01, At: at})
	h.Observe(Request{ID: "b", UserID: "u2", Route: "r2", Model: "m2", Status: 500,
		DurationMs: 3000, Input: 20, Output: 0, Cost: 0.02, At: at})

	h.mu.Lock()
	admin := h.scopeLocked("", true, now.UnixMilli(), now.UnixMilli()-1000)
	user := h.scopeLocked("u1", false, now.UnixMilli(), now.UnixMilli()-1000)
	h.mu.Unlock()

	if admin.Cards["qps"] != float64(2) || user.Cards["qps"] != float64(1) {
		t.Fatalf("qps admin=%v user=%v", admin.Cards["qps"], user.Cards["qps"])
	}
	if admin.Cards["error_rate"] != float64(0.5) {
		t.Fatalf("error rate: %v", admin.Cards["error_rate"])
	}
	if user.Cards["active_streams"] != int64(1) {
		t.Fatalf("active streams: %v", user.Cards["active_streams"])
	}
	if len(admin.TopRoutes) != 2 || len(user.TopRoutes) != 1 || user.TopRoutes[0]["route"] != "r1" {
		t.Fatalf("top routes admin=%v user=%v", admin.TopRoutes, user.TopRoutes)
	}
	if len(admin.TopModels) != 2 || len(user.TopModels) != 1 || user.TopModels[0]["model"] != "m1" {
		t.Fatalf("top models admin=%v user=%v", admin.TopModels, user.TopModels)
	}
	if len(user.Recent) != 1 || user.Recent[0]["route"] != "r1" {
		t.Fatalf("recent: %v", user.Recent)
	}
}

func TestSubscribeSnapshotAndAlertIsolation(t *testing.T) {
	now := time.Unix(1700000000, 0)
	h := New(Options{Now: func() time.Time { return now }})
	admin, err := h.Subscribe("root", "admin")
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	user, err := h.Subscribe("u1", "user")
	if err != nil {
		t.Fatal(err)
	}
	defer user.Close()

	var snapshot Frame
	decodeFrame(t, <-admin.Frames(), &snapshot)
	if snapshot.Type != "snapshot" || snapshot.Scope != "admin" || snapshot.Cards == nil {
		t.Fatalf("admin snapshot: %+v", snapshot)
	}

	h.PublishAlert("warning", "upstream_down", "upstream failed", map[string]any{"route": "r1"})
	var alert Frame
	decodeFrame(t, <-admin.Frames(), &alert)
	if alert.Type != "alert" || alert.Code != "upstream_down" {
		t.Fatalf("alert frame: %+v", alert)
	}
	select {
	case frame := <-user.Frames():
		var f Frame
		decodeFrame(t, frame, &f)
		if f.Type == "alert" {
			t.Fatalf("user received admin alert: %+v", f)
		}
	case <-time.After(100 * time.Millisecond):
	}
}

func TestConnectionLimits(t *testing.T) {
	h := New(Options{})
	var subs []*Subscriber
	for i := 0; i < maxPerUser; i++ {
		s, err := h.Subscribe("u1", "user")
		if err != nil {
			t.Fatalf("subscribe %d: %v", i, err)
		}
		subs = append(subs, s)
	}
	if _, err := h.Subscribe("u1", "user"); err == nil {
		t.Fatal("per-user limit not enforced")
	}
	for _, s := range subs {
		s.Close()
	}
}

func TestGlobalConnectionLimit(t *testing.T) {
	h := New(Options{})
	for i := 0; i < maxConns; i++ {
		if _, err := h.Subscribe("user-"+itoa(uint64(i)), "user"); err != nil {
			t.Fatalf("subscribe %d: %v", i, err)
		}
	}
	if _, err := h.Subscribe("one-more", "user"); err != ErrTooMany {
		t.Fatalf("global limit: %v", err)
	}
}

func TestFrameBudgetAndQuantiles(t *testing.T) {
	now := time.Unix(1700000000, 0)
	h := New(Options{Now: func() time.Time { return now }})
	for i := 0; i < 200; i++ {
		h.Observe(Request{ID: itoa(uint64(i)), UserID: "u1", Route: "r1", Model: "m1",
			Status: 200, DurationMs: int64(i * 20), Input: 10, Output: 5, Cost: 0.001, At: now.UnixMilli()})
	}
	sub, err := h.Subscribe("u1", "user")
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	frame := <-sub.Frames()
	if len(frame) > 32*1024 {
		t.Fatalf("snapshot frame too large: %d bytes", len(frame))
	}
	h.mu.Lock()
	data := h.scopeLocked("u1", false, now.UnixMilli(), 0)
	h.mu.Unlock()
	p99 := data.Cards["p99_ms"].(int64)
	t.Logf("snapshot=%d bytes p99=%dms", len(frame), p99)
	if p99 < 3000 || p99 > 5000 {
		t.Fatalf("p99 estimate: %d", p99)
	}
}

func BenchmarkTick100Connections(b *testing.B) {
	now := time.Unix(1700000000, 0)
	h := New(Options{Now: func() time.Time { return now }})
	for i := 0; i < maxConns; i++ {
		if _, err := h.Subscribe("user-"+itoa(uint64(i)), "user"); err != nil {
			b.Fatal(err)
		}
	}
	for i := 0; i < 500; i++ {
		h.Observe(Request{ID: itoa(uint64(i)), UserID: "user-1", Route: "r1", Model: "m1",
			Status: 200, DurationMs: 500, Input: 10, Output: 5, Cost: 0.001, At: now.UnixMilli()})
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		h.tick()
	}
}

func decodeFrame(t *testing.T, body []byte, out *Frame) {
	t.Helper()
	if err := json.Unmarshal(body, out); err != nil {
		t.Fatalf("invalid frame %s: %v", body, err)
	}
}

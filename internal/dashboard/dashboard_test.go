package dashboard

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestScopeIsolationAndCards(t *testing.T) {
	now := time.Unix(1700000000, 0)
	h := New(Options{Now: func() time.Time { return now }})
	at := now.UnixMilli() - 100

	h.Begin(Active{ID: "live", UserID: "u1", Stream: true})
	h.Observe(Request{ID: "a", UserID: "u1", Route: "r1", Model: "m1", Status: 200,
		DurationMs: 120, Input: 10, Output: 5, Cost: 0.01, At: at})
	h.Observe(Request{ID: "b", UserID: "u2", Route: "r2", Model: "m2", Status: 500,
		DurationMs: 3000, Input: 20, Output: 0, Cost: 0.02, At: at})

	h.mu.Lock()
	admin := h.scopeLocked("", true, now.UnixMilli(), now.UnixMilli()-1000, now.UnixMilli()-chartWindowS*1000)
	user := h.scopeLocked("u1", false, now.UnixMilli(), now.UnixMilli()-1000, now.UnixMilli()-chartWindowS*1000)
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
	data := h.scopeLocked("u1", false, now.UnixMilli(), 0, now.UnixMilli()-chartWindowS*1000)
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

func TestChartsSeriesAndTopDimensions(t *testing.T) {
	now := time.Unix(1700000000, 0)
	h := New(Options{Now: func() time.Time { return now }})
	at := now.UnixMilli()
	for i := 0; i < 4; i++ {
		h.Observe(Request{ID: "a" + itoa(uint64(i)), UserID: "u1", Route: "r1", Model: "m1",
			UpstreamModel: "up-m1",
			Key:           "key-a", Status: 200, DurationMs: 120, Input: 10, Output: 5,
			CacheRead: 2, CacheHit: i == 0, TTFTMs: 60, Cost: 0.01, At: at})
	}
	h.Observe(Request{ID: "b", UserID: "u2", Route: "r2", Model: "m2", UpstreamModel: "up-m2",
		Key: "key-b", Status: 500, DurationMs: 3000, Input: 1, Output: 1, TTFTMs: 120,
		Cost: 0.02, At: at})
	h.Begin(Active{ID: "live", UserID: "u1", Stream: true})
	h.tick()

	h.mu.Lock()
	admin := h.scopeLocked("", true, at, at-1000, at-chartWindowS*1000)
	user := h.scopeLocked("u1", false, at, at-1000, at-chartWindowS*1000)
	h.mu.Unlock()

	if admin.Charts == nil || len(admin.Charts.Series) != chartWindowS+1 {
		t.Fatalf("admin charts: %+v", admin.Charts)
	}
	last := admin.Charts.Series[len(admin.Charts.Series)-1]
	if last.Requests != 5 || last.Tokens != 62 || last.Errors != 1 || last.CacheHits != 1 {
		t.Fatalf("last point: %+v", last)
	}
	if last.InputTokens != 41 || last.OutputTokens != 21 {
		t.Fatalf("token split: %+v", last)
	}
	if last.Requests5xx != 1 || last.Requests4xx != 0 {
		t.Fatalf("status split: %+v", last)
	}
	if last.TTFTP95Ms == 0 {
		t.Fatalf("ttft p95 missing: %+v", last)
	}
	if last.Concurrency != 1 || last.Streams != 1 {
		t.Fatalf("concurrency: %+v", last)
	}
	totals := admin.Charts.Totals
	if totals.Requests != 5 || totals.CacheHits != 1 || totals.CacheHitRate != 0.2 {
		t.Fatalf("totals: %+v", totals)
	}
	if totals.Requests5xx != 1 || totals.Requests4xx != 0 || totals.TTFTP95Ms == 0 {
		t.Fatalf("totals status/ttft: %+v", totals)
	}
	if len(admin.TopKeys) != 2 || admin.TopKeys[0]["key"] != "key-a" {
		t.Fatalf("top keys: %+v", admin.TopKeys)
	}
	if len(admin.TopModels) != 2 || admin.TopModels[0]["model"] != "up-m1" {
		t.Fatalf("top models must use upstream model: %+v", admin.TopModels)
	}
	if len(admin.TopStatuses) != 2 || admin.TopStatuses[0]["status"] != 200 {
		t.Fatalf("top statuses: %+v", admin.TopStatuses)
	}
	if user.Charts == nil || user.Charts.Totals.Requests != 4 || user.TopKeys[0]["key"] != "key-a" {
		t.Fatalf("user charts: %+v keys=%+v", user.Charts, user.TopKeys)
	}
	if len(user.TopStatuses) != 1 || user.TopStatuses[0]["status"] != 200 {
		t.Fatalf("user statuses: %+v", user.TopStatuses)
	}

	sub, err := h.Subscribe("root", "admin")
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	var frame Frame
	decodeFrame(t, <-sub.Frames(), &frame)
	if frame.Type != "snapshot" || frame.Charts == nil || len(frame.TopKeys) == 0 {
		t.Fatalf("snapshot: type=%s charts=%v keys=%v", frame.Type, frame.Charts, frame.TopKeys)
	}
	if len(frame.Charts.Series) != chartWindowS+1 || frame.Cards["qps"] != float64(5) {
		t.Fatalf("snapshot charts: %+v cards=%v", frame.Charts, frame.Cards)
	}
}

func TestSessionFramesIsolationAndLatency(t *testing.T) {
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
	<-admin.Frames()
	<-user.Frames()

	start := time.Now()
	h.Session(SessionEvent{Kind: SessionStart, RequestID: "req-1", UserID: "u1",
		Model: "m1", Route: "r1", Key: "k1"})
	h.Session(SessionEvent{Kind: SessionDelta, RequestID: "req-1", UserID: "u1",
		Delta: "hello", Tokens: 1})
	h.Session(SessionEvent{Kind: SessionEnd, RequestID: "req-1", UserID: "u1",
		Status: 200, Tokens: 3, ElapsedMs: 12})
	h.Session(SessionEvent{Kind: SessionStart, RequestID: "req-2", UserID: "u2",
		Model: "m2", Route: "r2", Key: "k2"})
	if d := time.Since(start); d > 50*time.Millisecond {
		t.Fatalf("session publish latency %s", d)
	}

	var f Frame
	for i, want := range []string{SessionStart, SessionDelta, SessionEnd} {
		decodeFrame(t, <-admin.Frames(), &f)
		if f.Type != "session" || f.Session == nil || f.Session.Event != want ||
			f.Session.RequestID != "req-1" {
			t.Fatalf("admin frame %d: %+v", i, f)
		}
	}
	decodeFrame(t, <-admin.Frames(), &f)
	if f.Session == nil || f.Session.RequestID != "req-2" {
		t.Fatalf("admin frame req-2: %+v", f)
	}

	decodeFrame(t, <-user.Frames(), &f)
	if f.Session == nil || f.Session.Event != SessionStart || f.Session.Key != "k1" {
		t.Fatalf("user start: %+v", f)
	}
	decodeFrame(t, <-user.Frames(), &f)
	if f.Session == nil || f.Session.Delta != "hello" || f.Session.Tokens != 1 {
		t.Fatalf("user delta: %+v", f)
	}
	decodeFrame(t, <-user.Frames(), &f)
	if f.Session == nil || f.Session.Event != SessionEnd || f.Session.Status != 200 {
		t.Fatalf("user end: %+v", f)
	}
	select {
	case frame := <-user.Frames():
		t.Fatalf("user received a foreign session frame: %s", frame)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestSessionDeltaIsClipped(t *testing.T) {
	now := time.Unix(1700000000, 0)
	h := New(Options{Now: func() time.Time { return now }})
	sub, err := h.Subscribe("root", "admin")
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	<-sub.Frames()

	h.Session(SessionEvent{Kind: SessionDelta, RequestID: "req", UserID: "u1",
		Delta: strings.Repeat("x", sessionTextLimit+40)})
	var f Frame
	decodeFrame(t, <-sub.Frames(), &f)
	if f.Session == nil || !f.Session.Truncated {
		t.Fatalf("delta not clipped: %+v", f.Session)
	}
	if got := len([]rune(f.Session.Delta)); got != sessionTextLimit+1 {
		t.Fatalf("clipped length %d", got)
	}
}

func TestSessionRateLimit(t *testing.T) {
	now := time.Unix(1700000000, 0)
	h := New(Options{Now: func() time.Time { return now }})
	sub, err := h.Subscribe("u1", "user")
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	<-sub.Frames()

	h.mu.Lock()
	sub.sessionSec = now.Unix()
	sub.sessionCount = maxSessionPerSec
	h.mu.Unlock()
	h.Session(SessionEvent{Kind: SessionDelta, RequestID: "rate-1", UserID: "u1", Delta: "x"})
	if sub.sessionDropped != 1 {
		t.Fatalf("rate limit drops: %d", sub.sessionDropped)
	}
	select {
	case frame := <-sub.Frames():
		t.Fatalf("rate-limited frame delivered: %s", frame)
	default:
	}

	now = now.Add(time.Second)
	h.Session(SessionEvent{Kind: SessionDelta, RequestID: "rate-2", UserID: "u1", Delta: "y"})
	var f Frame
	decodeFrame(t, <-sub.Frames(), &f)
	if f.Session == nil || f.Session.RequestID != "rate-2" || f.SessionDropped != 1 {
		t.Fatalf("frame after budget reset: %+v", f)
	}
}

func TestSessionBackpressureKeepsSubscriber(t *testing.T) {
	now := time.Unix(1700000000, 0)
	h := New(Options{Now: func() time.Time { return now }})
	sub, err := h.Subscribe("u1", "user")
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	<-sub.Frames()

	for i := 0; i < queueSize+20; i++ {
		h.Session(SessionEvent{Kind: SessionDelta, RequestID: "burst-" + itoa(uint64(i)),
			UserID: "u1", Delta: "x"})
	}
	if sub.sessionDropped == 0 {
		t.Fatal("backlog did not drop session frames")
	}
	if len(h.subs) != 1 {
		t.Fatalf("slow subscriber evicted: %d", len(h.subs))
	}
	for len(sub.Frames()) > 0 {
		<-sub.Frames()
	}
	h.Resync(sub)
	var f Frame
	decodeFrame(t, <-sub.Frames(), &f)
	if f.Type != "snapshot" || f.SessionDropped == 0 {
		t.Fatalf("resync frame: %+v", f)
	}
}

func TestSessionUserTextFiltered(t *testing.T) {
	now := time.Unix(1700000000, 0)
	h := New(Options{Now: func() time.Time { return now }, HideUserText: func() bool { return true }})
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
	<-admin.Frames()
	<-user.Frames()

	h.Session(SessionEvent{Kind: SessionDelta, RequestID: "req-1", UserID: "u1",
		Delta: "secret text", Tokens: 3, Credential: "cred-x"})

	var f Frame
	f = Frame{}
	decodeFrame(t, <-admin.Frames(), &f)
	if f.Session == nil || f.Session.Delta != "secret text" || f.Session.Credential != "cred-x" ||
		f.Session.User != "u1" {
		t.Fatalf("admin frame: %+v", f.Session)
	}
	f = Frame{}
	decodeFrame(t, <-user.Frames(), &f)
	if f.Session == nil || f.Session.Delta != "" || f.Session.Truncated ||
		f.Session.Credential != "" || f.Session.User != "" {
		t.Fatalf("user frame must hide text and internals: %+v", f.Session)
	}
	if f.Session.Tokens != 3 {
		t.Fatalf("user progress tokens must stay: %+v", f.Session)
	}

	// Default keeps text for users (backward compatible).
	h2 := New(Options{Now: func() time.Time { return now }})
	u2, err := h2.Subscribe("u1", "user")
	if err != nil {
		t.Fatal(err)
	}
	defer u2.Close()
	<-u2.Frames()
	h2.Session(SessionEvent{Kind: SessionDelta, RequestID: "req-2", UserID: "u1", Delta: "visible"})
	f = Frame{}
	decodeFrame(t, <-u2.Frames(), &f)
	if f.Session == nil || f.Session.Delta != "visible" {
		t.Fatalf("default should keep user text: %+v", f.Session)
	}
}

func TestActiveSessionsInSnapshot(t *testing.T) {
	now := time.Unix(1700000000, 0)
	h := New(Options{Now: func() time.Time { return now }})
	h.Begin(Active{ID: "req-live", UserID: "u1", Model: "m1", Route: "r1",
		Key: "k1", UpstreamModel: "up-1", Stream: true})

	admin, err := h.Subscribe("root", "admin")
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	var f Frame
	decodeFrame(t, <-admin.Frames(), &f)
	if len(f.Sessions) != 1 || f.Sessions[0]["request_id"] != "req-live" ||
		f.Sessions[0]["upstream_model"] != "up-1" {
		t.Fatalf("admin sessions: %+v", f.Sessions)
	}

	user, err := h.Subscribe("u1", "user")
	if err != nil {
		t.Fatal(err)
	}
	defer user.Close()
	f = Frame{}
	decodeFrame(t, <-user.Frames(), &f)
	if len(f.Sessions) != 1 || f.Sessions[0]["request_id"] != "req-live" {
		t.Fatalf("own sessions: %+v", f.Sessions)
	}

	other, err := h.Subscribe("u2", "user")
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	f = Frame{}
	decodeFrame(t, <-other.Frames(), &f)
	if len(f.Sessions) != 0 {
		t.Fatalf("foreign sessions leaked: %+v", f.Sessions)
	}
}

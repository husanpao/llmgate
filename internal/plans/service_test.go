package plans

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/husanpao/llmgate/internal/config"
	"github.com/husanpao/llmgate/internal/platform/secret"
	"github.com/husanpao/llmgate/internal/store"
	"github.com/husanpao/llmgate/internal/store/sqlite"
)

func newTestService(t *testing.T) (*Service, *sqlite.DB, *secret.Keyring) {
	t.Helper()
	return newServiceWithEnv(t, map[string]string{
		"LITEGATE_PLAN_POLL_INTERVAL_MS":       "0",
		"LITEGATE_UPSTREAM_CONNECT_TIMEOUT_MS": "2000",
	})
}

func newServiceWithEnv(t *testing.T, env map[string]string) (*Service, *sqlite.DB, *secret.Keyring) {
	t.Helper()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	keyring, err := secret.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.New(config.WithEnvLookup(func(key string) (string, bool) {
		v, ok := env[key]
		return v, ok
	}))
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	return New(db, keyring, cfg, log), db, keyring
}

func addCredential(t *testing.T, db *sqlite.DB, keyring *secret.Keyring, id, name, baseURL string, plan map[string]any) {
	t.Helper()
	enc, err := keyring.Encrypt("secret-key")
	if err != nil {
		t.Fatal(err)
	}
	cred := store.Credential{
		ID:        id,
		Name:      name,
		Protocol:  "openai",
		BaseURL:   baseURL,
		APIKeyEnc: &enc,
		Options:   map[string]any{"plan": plan},
		Enabled:   true,
		CreatedAt: 1,
		UpdatedAt: 1,
	}
	if err := db.CreateCredential(cred); err != nil {
		t.Fatal(err)
	}
}

func TestValidate(t *testing.T) {
	svc, _, _ := newTestService(t)
	cases := []struct {
		name string
		plan map[string]any
		want bool
	}{
		{"minimal", map[string]any{"kind": "minimax"}, true},
		{"glm full", map[string]any{"kind": "glm", "reserve_pct": float64(20),
			"window_caps": map[string]any{"5h": float64(80)}}, true},
		{"kimi", map[string]any{"kind": "kimi", "reserve_pct": float64(0)}, true},
		{"unknown kind", map[string]any{"kind": "other"}, false},
		{"kind not string", map[string]any{"kind": float64(1)}, false},
		{"missing kind", map[string]any{"reserve_pct": float64(1)}, false},
		{"extra key", map[string]any{"kind": "glm", "extra": true}, false},
		{"reserve too high", map[string]any{"kind": "glm", "reserve_pct": float64(101)}, false},
		{"reserve negative", map[string]any{"kind": "glm", "reserve_pct": float64(-1)}, false},
		{"reserve fractional", map[string]any{"kind": "glm", "reserve_pct": 12.5}, false},
		{"caps not a map", map[string]any{"kind": "glm", "window_caps": "x"}, false},
		{"cap too high", map[string]any{"kind": "glm", "window_caps": map[string]any{"5h": float64(101)}}, false},
		{"cap fractional", map[string]any{"kind": "glm", "window_caps": map[string]any{"5h": 1.5}}, false},
		{"nil", nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := svc.Validate(tc.plan); got != tc.want {
				t.Fatalf("Validate(%v) = %v, want %v", tc.plan, got, tc.want)
			}
		})
	}
}

func TestParseMinimax(t *testing.T) {
	body := `{"model_remains":[
		{"model_name":"other","current_interval_remaining_percent":90},
		{"model_name":"general","current_interval_remaining_percent":25,
		 "current_weekly_remaining_percent":80,"end_time":1700000000000,
		 "weekly_end_time":1700600000000}]}`
	q, err := parseQuota("minimax", []byte(body))
	if err != nil {
		t.Fatal(err)
	}
	if len(q.Windows) != 2 {
		t.Fatalf("windows: %+v", q.Windows)
	}
	if q.Windows[0].Name != "5h" || q.Windows[0].UsedPct != 75 {
		t.Fatalf("5h window: %+v", q.Windows[0])
	}
	if q.Windows[0].ResetsAt == nil || *q.Windows[0].ResetsAt != 1700000000000 {
		t.Fatalf("5h reset: %+v", q.Windows[0].ResetsAt)
	}
	if q.Windows[1].Name != "week" || q.Windows[1].UsedPct != 20 || q.Windows[1].ResetsAt == nil {
		t.Fatalf("week window: %+v", q.Windows[1])
	}
}

func TestParseGLM(t *testing.T) {
	body := `{"success":true,"data":{"level":"pro","limits":[
		{"type":"TOKENS_LIMIT","percentage":42.5,"nextResetTime":1700000000000,"number":3,"unit":3},
		{"type":"OTHER","percentage":99,"number":1,"unit":6}]}}`
	q, err := parseQuota("glm", []byte(body))
	if err != nil {
		t.Fatal(err)
	}
	if q.Level == nil || *q.Level != "pro" {
		t.Fatalf("level: %+v", q.Level)
	}
	if len(q.Windows) != 1 {
		t.Fatalf("windows: %+v", q.Windows)
	}
	w := q.Windows[0]
	if w.Name != "3h" || w.UsedPct != 42.5 || w.ResetsAt == nil || *w.ResetsAt != 1700000000000 {
		t.Fatalf("window: %+v", w)
	}
}

func TestParseKimi(t *testing.T) {
	body := `{"limits":[{"window":{"duration":"300","timeUnit":"MINUTE"},
		"detail":{"limit":"200","used":"50","resetTime":"2026-01-02T03:04:05Z"}}],
		"usage":{"limit":1000,"used":250,"resetTime":"2026-01-09T03:04:05Z"}}`
	q, err := parseQuota("kimi", []byte(body))
	if err != nil {
		t.Fatal(err)
	}
	if len(q.Windows) != 2 {
		t.Fatalf("windows: %+v", q.Windows)
	}
	if q.Windows[0].Name != "5h" || q.Windows[0].UsedPct != 25 {
		t.Fatalf("limit window: %+v", q.Windows[0])
	}
	want, err := time.Parse(time.RFC3339, "2026-01-02T03:04:05Z")
	if err != nil {
		t.Fatal(err)
	}
	if q.Windows[0].ResetsAt == nil || *q.Windows[0].ResetsAt != want.UnixMilli() {
		t.Fatalf("reset: %+v", q.Windows[0].ResetsAt)
	}
	if q.Windows[1].Name != "week" || q.Windows[1].UsedPct != 25 {
		t.Fatalf("week window: %+v", q.Windows[1])
	}
}

func TestParseErrors(t *testing.T) {
	cases := []struct {
		name string
		kind string
		body string
		want string
	}{
		{"invalid json", "minimax", "{", "invalid JSON"},
		{"minimax error", "minimax", `{"base_resp":{"status_msg":"denied"}}`, "denied"},
		{"minimax empty", "minimax", `{"model_remains":[]}`, "no quota entries"},
		{"glm error", "glm", `{"msg":"bad key"}`, "bad key"},
		{"kimi unexpected", "kimi", `{"ok":true}`, "unexpected response"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseQuota(tc.kind, []byte(tc.body))
			if err == nil || err.Error() != tc.want {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestComputeState(t *testing.T) {
	now := time.Now().UnixMilli()
	soon := now + 60000
	later := now + 120000
	past := now - 1000
	ptr := func(v int64) *int64 { return &v }
	cases := []struct {
		name    string
		windows []Window
		reserve float64
		caps    map[string]any
		kind    string
		reset   *int64
	}{
		{"normal", []Window{{Name: "5h", UsedPct: 50}, {Name: "week", UsedPct: 20}}, 10,
			map[string]any{"5h": float64(80)}, "normal", nil},
		{"exhausted takes latest reset",
			[]Window{{Name: "5h", UsedPct: 100, ResetsAt: ptr(soon)}, {Name: "week", UsedPct: 100, ResetsAt: ptr(later)}},
			0, nil, "exhausted", ptr(later)},
		{"expired window ignored",
			[]Window{{Name: "5h", UsedPct: 100, ResetsAt: ptr(past)}}, 0, nil, "normal", nil},
		{"reserve by percentage",
			[]Window{{Name: "5h", UsedPct: 95}}, 10, nil, "reserve", nil},
		{"reserve by caps",
			[]Window{{Name: "5h", UsedPct: 80}}, 0, map[string]any{"5h": float64(80)}, "reserve", nil},
		{"below caps", []Window{{Name: "5h", UsedPct: 79}}, 0, map[string]any{"5h": float64(80)}, "normal", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := computeState(tc.windows, tc.reserve, tc.caps)
			if got.Kind != tc.kind {
				t.Fatalf("kind = %q, want %q", got.Kind, tc.kind)
			}
			switch {
			case tc.reset == nil && got.ResetAt != nil:
				t.Fatalf("reset = %d, want nil", *got.ResetAt)
			case tc.reset != nil && (got.ResetAt == nil || *got.ResetAt != *tc.reset):
				t.Fatalf("reset = %v, want %d", got.ResetAt, *tc.reset)
			}
		})
	}
}

func TestStateUnknownCredential(t *testing.T) {
	svc, _, _ := newTestService(t)
	if got := svc.State("missing"); got.Kind != kindNormal {
		t.Fatalf("state = %+v", got)
	}
}

func TestRefreshAndStatus(t *testing.T) {
	var gotPath, gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		io.WriteString(w, `{"model_remains":[{"model_name":"general",
			"current_interval_remaining_percent":50,"current_weekly_remaining_percent":80,
			"end_time":1700000000000,"weekly_end_time":1700600000000}]}`)
	}))
	defer srv.Close()

	svc, db, keyring := newTestService(t)
	addCredential(t, db, keyring, "cred-1", "MiniMax", srv.URL,
		map[string]any{"kind": "minimax", "reserve_pct": float64(20)})

	all := svc.All()
	if len(all) != 1 {
		t.Fatalf("All: %+v", all)
	}
	row := all[0]
	if row["refreshing"] != false || row["kind"] != "minimax" || row["state"] != "normal" {
		t.Fatalf("unqueried row: %+v", row)
	}
	if row["fetched_at"] != nil || row["error"] != nil || row["checked_at"] != nil {
		t.Fatalf("unqueried cache fields: %+v", row)
	}

	svc.Refresh([]string{"cred-1"})

	if gotPath != "/v1/token_plan/remains" {
		t.Fatalf("path = %q", gotPath)
	}
	if gotAuth != "Bearer secret-key" {
		t.Fatalf("authorization = %q", gotAuth)
	}
	status, ok := svc.Status("cred-1")
	if !ok {
		t.Fatal("missing status")
	}
	if status["state"] != "normal" || status["kind"] != "minimax" {
		t.Fatalf("status: %+v", status)
	}
	windows, ok := status["windows"].([]Window)
	if !ok || len(windows) != 2 {
		t.Fatalf("windows: %+v", status["windows"])
	}
	if windows[0].Name != "5h" || windows[0].UsedPct != 50 {
		t.Fatalf("window: %+v", windows[0])
	}
	if status["fetched_at"] == nil || status["checked_at"] == nil || status["error"] != nil {
		t.Fatalf("cache fields: %+v", status)
	}
	if svc.State("cred-1").Kind != kindNormal {
		t.Fatalf("state = %+v", svc.State("cred-1"))
	}
}

func TestRefreshDedupe(t *testing.T) {
	var mu sync.Mutex
	active, maxActive, requests := 0, 0, 0
	started := make(chan struct{}, 4)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		active++
		requests++
		if active > maxActive {
			maxActive = active
		}
		mu.Unlock()
		started <- struct{}{}
		<-release
		mu.Lock()
		active--
		mu.Unlock()
		io.WriteString(w, `{"model_remains":[{"model_name":"general",
			"current_interval_remaining_percent":50,"current_weekly_remaining_percent":80}]}`)
	}))
	defer srv.Close()

	svc, db, keyring := newTestService(t)
	addCredential(t, db, keyring, "cred-1", "MiniMax", srv.URL, map[string]any{"kind": "minimax"})

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		svc.Refresh(nil)
	}()
	<-started

	wg.Add(1)
	go func() {
		defer wg.Done()
		svc.Refresh(nil)
	}()
	// The second refresh must wait for the first instead of starting a query.
	time.Sleep(50 * time.Millisecond)
	select {
	case <-started:
		t.Fatal("second query started concurrently")
	default:
	}

	close(release)
	wg.Wait()

	mu.Lock()
	gotMax, gotRequests := maxActive, requests
	mu.Unlock()
	if gotMax != 1 {
		t.Fatalf("max concurrent queries = %d", gotMax)
	}
	if gotRequests != 2 {
		t.Fatalf("requests = %d, want 2 (in-flight query plus forced rerun)", gotRequests)
	}
	if _, ok := svc.Status("cred-1"); !ok {
		t.Fatal("status missing after refresh")
	}
}

func TestRefreshTimeout(t *testing.T) {
	old := refreshGrace
	refreshGrace = 20 * time.Millisecond
	defer func() { refreshGrace = old }()

	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
		io.WriteString(w, `{"model_remains":[{"model_name":"general",
			"current_interval_remaining_percent":50,"current_weekly_remaining_percent":80}]}`)
	}))
	defer srv.Close()

	svc, db, keyring := newServiceWithEnv(t, map[string]string{
		"LITEGATE_PLAN_POLL_INTERVAL_MS":       "0",
		"LITEGATE_UPSTREAM_CONNECT_TIMEOUT_MS": "0",
	})
	addCredential(t, db, keyring, "cred-1", "MiniMax", srv.URL, map[string]any{"kind": "minimax"})

	begin := time.Now()
	svc.Refresh(nil)
	if elapsed := time.Since(begin); elapsed > 2*time.Second {
		t.Fatalf("Refresh blocked for %s", elapsed)
	}
	all := svc.All()
	if len(all) != 1 || all[0]["refreshing"] != true {
		t.Fatalf("row while refreshing: %+v", all)
	}

	close(release)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		all = svc.All()
		if len(all) == 1 && all[0]["refreshing"] == false {
			if _, ok := svc.Status("cred-1"); !ok {
				t.Fatal("status missing after late result")
			}
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("refresh flag never cleared")
}

func TestQuotaURL(t *testing.T) {
	cases := map[string]string{
		"minimax": "/v1/token_plan/remains",
		"glm":     "/api/monitor/usage/quota/limit",
		"kimi":    "/coding/v1/usages",
	}
	for kind, path := range cases {
		u, err := quotaURL(kind, "https://example.com:8443/v1")
		if err != nil {
			t.Fatal(err)
		}
		if u != "https://example.com:8443"+path {
			t.Fatalf("%s url = %q", kind, u)
		}
	}
	if _, err := quotaURL("minimax", ""); err == nil {
		t.Fatal("expected error for empty base URL")
	}
}

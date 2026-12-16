package server

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/husanpao/llmgate/internal/dashboard"
	"github.com/husanpao/llmgate/internal/store"
	"golang.org/x/net/websocket"
)

func TestDashboardSSEScopes(t *testing.T) {
	env := newTestEnv(t, true)
	_, adminToken := createAndLogin(t, env, "root", "root-password", "admin")
	_, userToken := createAndLogin(t, env, "alice", "alice-password", "user")

	event, data := readDashboardSSE(t, env, adminToken)
	if event != "snapshot" || !strings.Contains(data, `"scope":"admin"`) || !strings.Contains(data, `"cards"`) {
		t.Fatalf("admin SSE: %s %s", event, data)
	}
	event, data = readDashboardSSE(t, env, userToken)
	if event != "snapshot" || !strings.Contains(data, `"scope":"user"`) {
		t.Fatalf("user SSE: %s %s", event, data)
	}
}

func TestDashboardWebSocketSnapshot(t *testing.T) {
	env := newTestEnv(t, false)
	url := "ws" + strings.TrimPrefix(env.server.URL, "http") + "/api/dashboard/ws"
	conn, err := websocket.Dial(url, "", env.server.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	var frame struct {
		Type  string         `json:"type"`
		Scope string         `json:"scope"`
		Cards map[string]any `json:"cards"`
	}
	if err := websocket.JSON.Receive(conn, &frame); err != nil {
		t.Fatal(err)
	}
	if frame.Type != "snapshot" || frame.Scope != "admin" || frame.Cards == nil {
		t.Fatalf("frame: %+v", frame)
	}
}

func TestDashboardWebSocketSessionFrameLatency(t *testing.T) {
	env := newTestEnv(t, false)
	url := "ws" + strings.TrimPrefix(env.server.URL, "http") + "/api/dashboard/ws"
	conn, err := websocket.Dial(url, "", env.server.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	var snapshot struct {
		Type   string `json:"type"`
		Charts struct {
			Series []map[string]any `json:"series"`
		} `json:"charts"`
	}
	if err := websocket.JSON.Receive(conn, &snapshot); err != nil {
		t.Fatal(err)
	}
	if snapshot.Type != "snapshot" || len(snapshot.Charts.Series) == 0 {
		t.Fatalf("snapshot without charts: %+v", snapshot)
	}

	start := time.Now()
	env.dash.Session(dashboard.SessionEvent{
		Kind: dashboard.SessionDelta, RequestID: "req-ws", UserID: "local",
		Model: "m1", Route: "r1", Key: "k1", Delta: "hello", Tokens: 1, ElapsedMs: 2,
	})
	var frame struct {
		Type    string                  `json:"type"`
		Session *dashboard.SessionFrame `json:"session"`
	}
	if err := websocket.JSON.Receive(conn, &frame); err != nil {
		t.Fatal(err)
	}
	if frame.Type != "session" || frame.Session == nil || frame.Session.RequestID != "req-ws" {
		t.Fatalf("session frame: %+v", frame)
	}
	if latency := time.Since(start); latency > 250*time.Millisecond {
		t.Fatalf("WS session frame latency %s", latency)
	}
}

func TestDashboardSessionScopeOverSSE(t *testing.T) {
	env := newTestEnv(t, true)
	_, adminToken := createAndLogin(t, env, "root", "root-password", "admin")
	alice, aliceToken := createAndLogin(t, env, "alice", "alice-password", "user")
	bob, bobToken := createAndLogin(t, env, "bob", "bob-password", "user")

	adminReader := openDashboardSSE(t, env, adminToken)
	aliceReader := openDashboardSSE(t, env, aliceToken)
	bobReader := openDashboardSSE(t, env, bobToken)
	for _, reader := range []*bufio.Reader{adminReader, aliceReader, bobReader} {
		if event, _ := readDashboardEvent(t, reader); event != "snapshot" {
			t.Fatalf("expected snapshot, got %s", event)
		}
	}

	env.dash.Session(dashboard.SessionEvent{Kind: dashboard.SessionStart, RequestID: "alice-req",
		UserID: alice.ID, Model: "m1", Route: "r1", Key: "alice-key"})
	env.dash.Session(dashboard.SessionEvent{Kind: dashboard.SessionStart, RequestID: "bob-req",
		UserID: bob.ID, Model: "m2", Route: "r2", Key: "bob-key"})

	for _, want := range []string{"alice-req", "bob-req"} {
		event, data := readDashboardEvent(t, adminReader)
		if event != "session" || !strings.Contains(data, want) {
			t.Fatalf("admin event %s: %s", event, data)
		}
	}
	event, data := readDashboardEvent(t, aliceReader)
	if event != "session" || !strings.Contains(data, "alice-req") {
		t.Fatalf("alice event %s: %s", event, data)
	}
	if strings.Contains(data, "bob-req") {
		t.Fatalf("alice saw bob's event: %s", data)
	}
	event, data = readDashboardEvent(t, bobReader)
	if event != "session" || !strings.Contains(data, "bob-req") {
		t.Fatalf("bob event %s: %s", event, data)
	}
}

func createAndLogin(t *testing.T, env *testEnv, username, password, role string) (store.User, string) {
	t.Helper()
	u, err := env.auth.CreateUser(map[string]any{
		"username": username, "password": password, "role": role,
	})
	if err != nil {
		t.Fatal(err)
	}
	return u, env.login(t, username, password)
}

func readDashboardSSE(t *testing.T, env *testEnv, token string) (string, string) {
	t.Helper()
	return readDashboardEvent(t, openDashboardSSE(t, env, token))
}

func openDashboardSSE(t *testing.T, env *testEnv, token string) *bufio.Reader {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, env.server.URL+"/api/dashboard/stream", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := env.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stream status: %d", resp.StatusCode)
	}
	t.Cleanup(func() {
		cancel()
		_ = resp.Body.Close()
	})
	return bufio.NewReader(resp.Body)
}

func readDashboardEvent(t *testing.T, reader *bufio.Reader) (string, string) {
	t.Helper()
	var event, data string
	for i := 0; i < 8; i++ {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("read SSE: %v", err)
		}
		line = strings.TrimRight(line, "\r\n")
		switch {
		case strings.HasPrefix(line, "event: "):
			event = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			data = strings.TrimPrefix(line, "data: ")
		}
		if event != "" && data != "" {
			break
		}
	}
	if !json.Valid([]byte(data)) {
		t.Fatalf("invalid SSE data: %q", data)
	}
	return event, data
}

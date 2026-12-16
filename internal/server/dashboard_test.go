package server

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/websocket"
)

func TestDashboardSSEScopes(t *testing.T) {
	env := newTestEnv(t, true)
	adminToken := createAndLogin(t, env, "root", "root-password", "admin")
	userToken := createAndLogin(t, env, "alice", "alice-password", "user")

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

func createAndLogin(t *testing.T, env *testEnv, username, password, role string) string {
	t.Helper()
	if _, err := env.auth.CreateUser(map[string]any{
		"username": username, "password": password, "role": role,
	}); err != nil {
		t.Fatal(err)
	}
	return env.login(t, username, password)
}

func readDashboardSSE(t *testing.T, env *testEnv, token string) (string, string) {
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
	reader := bufio.NewReader(resp.Body)
	var event, data string
	for i := 0; i < 6; i++ {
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

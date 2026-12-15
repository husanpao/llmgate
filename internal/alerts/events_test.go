package alerts

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/husanpao/llmgate/internal/platform/secret"
	"github.com/husanpao/llmgate/internal/store/sqlite"
)

func newAlertService(t *testing.T) *Service {
	t.Helper()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "litegate.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	keyring, err := secret.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	return New(db, keyring, slog.Default())
}

// TestBudgetEventFiresOncePerPeriod covers the budget event added for M5: the
// webhook sees one notification when the threshold is reached and no repeat.
func TestBudgetEventFiresOncePerPeriod(t *testing.T) {
	var (
		mu     sync.Mutex
		events []map[string]any
	)
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(data, &body)
		mu.Lock()
		events = append(events, body)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer hook.Close()

	svc := newAlertService(t)
	ch, err := svc.CreateChannel(map[string]any{
		"name": "hook", "type": "webhook", "url": hook.URL, "enabled": true,
	})
	if err != nil {
		t.Fatalf("channel: %v", err)
	}
	if _, err := svc.CreateRule(map[string]any{
		"event": "budget", "threshold": float64(80), "channels": []any{ch.ID}, "enabled": true,
	}); err != nil {
		t.Fatalf("rule: %v", err)
	}

	scope := map[string]any{"key": "key_1"}
	svc.Budget(scope, "daily", 85, 100, 42)
	svc.Budget(scope, "daily", 90, 100, 42)

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(events)
		mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(events) != 1 {
		t.Fatalf("notifications = %d, want 1: %v", len(events), events)
	}
	if got, _ := events[0]["event"].(string); got != "budget" {
		t.Fatalf("event = %q", got)
	}
}

// TestLoginFailureNeedsThreeAttempts covers the login brute-force event.
func TestLoginFailureNeedsThreeAttempts(t *testing.T) {
	hits := 0
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.WriteHeader(http.StatusOK)
	}))
	defer hook.Close()
	svc := newAlertService(t)
	ch, err := svc.CreateChannel(map[string]any{
		"name": "hook", "type": "webhook", "url": hook.URL, "enabled": true,
	})
	if err != nil {
		t.Fatalf("channel: %v", err)
	}
	if _, err := svc.CreateRule(map[string]any{
		"event": "login_brute_force", "channels": []any{ch.ID}, "enabled": true,
	}); err != nil {
		t.Fatalf("rule: %v", err)
	}
	svc.LoginFailure("admin", "127.0.0.1", 2)
	svc.LoginFailure("admin", "127.0.0.1", 3)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		history, err := svc.History(10)
		if err != nil {
			t.Fatalf("history: %v", err)
		}
		if len(history) > 0 {
			if got, _ := history[0]["event"].(string); got != "login_brute_force" {
				t.Fatalf("event = %q", got)
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("no login_brute_force history entry (hasRules=%v webhookHits=%d)", svc.HasRules("login_brute_force"), hits)
}

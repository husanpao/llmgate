package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func big(n int) map[string]any {
	models := make(map[string]any, n)
	for i := 1; i <= n; i++ {
		models[fmt.Sprintf("m%d", i)] = map[string]any{"name": "M"}
	}
	return map[string]any{"big": map[string]any{"name": "Big", "models": models}}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	body, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func TestSyncOverHTTP(t *testing.T) {
	type headers struct{ accept, agent string }
	seen := make(chan headers, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- headers{r.Header.Get("Accept"), r.Header.Get("User-Agent")}
		_, _ = w.Write(mustJSON(t, fixture()))
	}))
	defer srv.Close()

	svc, _ := newService(t, map[string]string{"LITEGATE_CATALOG_URL": srv.URL})
	stats, err := svc.Sync(context.Background())
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if stats["models"] != 3 || stats["status"] != "ok" {
		t.Fatalf("stats = %#v", stats)
	}
	got := <-seen
	if got.accept != "application/json" || got.agent != "BeamAI LiteGate" {
		t.Fatalf("headers = %#v", got)
	}

	st := svc.Status()
	if st["status"] != "ok" || st["running"] != false || st["source"] != srv.URL {
		t.Fatalf("status = %#v", st)
	}
	if _, ok := st["at"].(float64); !ok {
		t.Fatalf("at = %#v", st["at"])
	}
	if _, ok := st["duration_ms"].(float64); !ok {
		t.Fatalf("duration_ms = %#v", st["duration_ms"])
	}
}

func TestSyncBusyAndRunningStatus(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		once.Do(func() { close(started) })
		<-release
		_, _ = w.Write(mustJSON(t, fixture()))
	}))
	defer srv.Close()

	svc, _ := newService(t, map[string]string{"LITEGATE_CATALOG_URL": srv.URL})
	done := make(chan error, 1)
	go func() {
		_, err := svc.Sync(context.Background())
		done <- err
	}()

	<-started
	st := svc.Status()
	if st["status"] != "running" || st["running"] != true || st["source"] != srv.URL {
		t.Fatalf("running status = %#v", st)
	}
	if _, err := svc.Sync(context.Background()); !errors.Is(err, ErrBusy) {
		t.Fatalf("concurrent sync = %v", err)
	}
	body := mustJSON(t, fixture())
	if _, err := svc.Import(context.Background(), body); !errors.Is(err, ErrBusy) {
		t.Fatalf("concurrent import = %v", err)
	}
	// Overlay writes stay available during a sync.
	if err := svc.PutOverlay("p", "m", map[string]any{"name": "N"}); err != nil {
		t.Fatalf("overlay during sync: %v", err)
	}

	close(release)
	if err := <-done; err != nil {
		t.Fatalf("sync: %v", err)
	}
	if st := svc.Status(); st["status"] != "ok" || st["running"] != false {
		t.Fatalf("final status = %#v", st)
	}
}

func TestSyncHTTPStatusError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer srv.Close()

	svc, _ := newService(t, map[string]string{"LITEGATE_CATALOG_URL": srv.URL})
	if _, err := svc.Sync(context.Background()); err == nil || !strings.Contains(err.Error(), "500") {
		t.Fatalf("err = %v", err)
	}
	st := svc.Status()
	if st["status"] != "error" || st["running"] != false {
		t.Fatalf("status = %#v", st)
	}
	if msg, _ := st["error"].(string); !strings.Contains(msg, "500") {
		t.Fatalf("status error = %#v", st["error"])
	}
}

func TestSyncTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(300 * time.Millisecond)
		_, _ = w.Write(mustJSON(t, fixture()))
	}))
	defer srv.Close()

	svc, _ := newService(t, map[string]string{
		"LITEGATE_CATALOG_URL":              srv.URL,
		"LITEGATE_CATALOG_FETCH_TIMEOUT_MS": "50",
	})
	start := time.Now()
	if _, err := svc.Sync(context.Background()); err == nil {
		t.Fatal("want timeout error")
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("timeout not applied: %v", elapsed)
	}
	if st := svc.Status(); st["status"] != "error" {
		t.Fatalf("status = %#v", st)
	}
}

func TestSyncAbortsMassRemoval(t *testing.T) {
	var mu sync.Mutex
	payload := mustJSON(t, big(2))
	set := func(data map[string]any) {
		body := mustJSON(t, data)
		mu.Lock()
		payload = body
		mu.Unlock()
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		body := payload
		mu.Unlock()
		_, _ = w.Write(body)
	}))
	defer srv.Close()

	svc, _ := newService(t, map[string]string{"LITEGATE_CATALOG_URL": srv.URL})
	importData(t, svc, big(20))

	_, err := svc.Sync(context.Background())
	var tooMany *TooManyRemovalsError
	if !errors.As(err, &tooMany) {
		t.Fatalf("err = %v", err)
	}
	if tooMany.RemovedModels != 18 || tooMany.ExistingModels != 20 || tooMany.NewModels != 2 {
		t.Fatalf("error = %#v", tooMany)
	}
	if models, err := svc.Models(""); err != nil || len(models) != 20 {
		t.Fatalf("catalog changed by aborted sync: %d %v", len(models), err)
	}
	st := svc.Status()
	if st["status"] != "error" {
		t.Fatalf("status = %#v", st)
	}
	if msg, _ := st["error"].(string); !strings.Contains(msg, "too_many_removals") {
		t.Fatalf("status error = %v", st["error"])
	}

	// 25% removal is fine.
	set(big(15))
	stats, err := svc.Sync(context.Background())
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if stats["removed_models"] != 5 || stats["models"] != 15 {
		t.Fatalf("stats = %#v", stats)
	}
	if models, err := svc.Models(""); err != nil || len(models) != 15 {
		t.Fatalf("models = %d %v", len(models), err)
	}

	// A manual import is an explicit intent and ignores the ratio.
	stats = importData(t, svc, big(1))
	if stats["removed_models"] != 14 || stats["models"] != 1 {
		t.Fatalf("import stats = %#v", stats)
	}
}

func TestImportPreservesOverlays(t *testing.T) {
	svc, _ := newService(t, nil)
	importData(t, svc, fixture())
	if err := svc.PutOverlay("anthropic", "claude-haiku-4-5", map[string]any{"name": "Mine"}); err != nil {
		t.Fatal(err)
	}
	importData(t, svc, big(3))

	// The model left L0 but the override survives as a custom model.
	m, ok, err := svc.Model("anthropic", "claude-haiku-4-5")
	if err != nil || !ok || m["source"] != "custom" || m["name"] != "Mine" {
		t.Fatalf("model = %#v %v %v", m, ok, err)
	}
	providers, err := svc.Providers()
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, p := range providers {
		if p["id"] == "anthropic" && p["source"] == "custom" {
			found = true
		}
	}
	if !found {
		t.Fatalf("custom provider missing: %#v", providers)
	}
}

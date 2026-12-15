package server

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/husanpao/llmgate/internal/auth"
	"github.com/husanpao/llmgate/internal/balance"
	"github.com/husanpao/llmgate/internal/catalog"
	"github.com/husanpao/llmgate/internal/config"
	"github.com/husanpao/llmgate/internal/config/exchange"
	"github.com/husanpao/llmgate/internal/credential"
	"github.com/husanpao/llmgate/internal/limits"
	"github.com/husanpao/llmgate/internal/live"
	"github.com/husanpao/llmgate/internal/obs/metrics"
	"github.com/husanpao/llmgate/internal/plans"
	"github.com/husanpao/llmgate/internal/platform/secret"
	"github.com/husanpao/llmgate/internal/routeadmin"
	"github.com/husanpao/llmgate/internal/store/logs"
	"github.com/husanpao/llmgate/internal/store/sqlite"
)

// TestRunServesHealth is the startup smoke test: Run must listen and answer
// /health without any background service blocking the main goroutine.
func TestRunServesHealth(t *testing.T) {
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := free.Addr().(*net.TCPAddr).Port
	_ = free.Close()

	env := map[string]string{
		"LITEGATE_HTTP_BIND": "127.0.0.1",
		"LITEGATE_HTTP_PORT": fmt.Sprint(port),
	}
	cfg := config.New(config.WithEnvLookup(func(k string) (string, bool) {
		v, ok := env[k]
		return v, ok
	}))
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "litegate.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	cfg.AttachStore(db)
	keyring, err := secret.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	registry := metrics.New()
	writer := logs.New(logs.Options{
		DB: db, Registry: registry,
		Soft: int(cfg.Int("store_queue_soft")), Hard: int(cfg.Int("store_queue_hard")),
	})
	t.Cleanup(func() { _ = writer.Close() })
	opts := Options{
		Config:      cfg,
		Store:       db,
		Auth:        auth.New(db),
		Logs:        writer,
		Exchange:    exchange.New(db, keyring, cfg),
		Routes:      routeadmin.New(db),
		Credentials: credential.New(db, keyring),
		Keyring:     keyring,
		Limits:      limits.New(db),
		Catalog:     catalog.New(db, cfg, nil),
		Plans:       plans.New(db, keyring, cfg, nil),
		Balance:     balance.New(db, keyring, cfg, nil),
		Live:        live.New(),
		Metrics:     registry,
		Version:     "test",
		Commit:      "test",
		Logger:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	srv, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
		}
	})

	url := fmt.Sprintf("http://127.0.0.1:%d/health", port)
	client := &http.Client{Timeout: time.Second}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := client.Get(url)
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("server did not answer %s within 5s", url)
}

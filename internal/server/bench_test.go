package server

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/husanpao/llmgate/internal/auth"
	"github.com/husanpao/llmgate/internal/config"
	"github.com/husanpao/llmgate/internal/store/sqlite"
)

// discardWriter isolates handler cost from httptest recording overhead.
type discardWriter struct {
	header http.Header
	status int
}

func (d *discardWriter) Header() http.Header {
	if d.header == nil {
		d.header = http.Header{}
	}
	return d.header
}

func (d *discardWriter) Write(p []byte) (int, error) { return len(p), nil }

func (d *discardWriter) WriteHeader(status int) { d.status = status }

func (d *discardWriter) Flush() {}

func newBenchHandler(b *testing.B, consoleAuth bool) (http.Handler, string) {
	b.Helper()
	env := map[string]string{}
	if consoleAuth {
		env["LITEGATE_CONSOLE_AUTH"] = "true"
	}
	cfg := config.New(config.WithEnvLookup(func(k string) (string, bool) {
		v, ok := env[k]
		return v, ok
	}))
	db, err := sqlite.Open(filepath.Join(b.TempDir(), "bench.db"))
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = db.Close() })
	cfg.AttachStore(db)
	svc := auth.New(db)
	handler := Router(Options{
		Config:  cfg,
		Store:   db,
		Auth:    svc,
		Version: "1.7.4",
		Commit:  "bench",
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	token := ""
	if consoleAuth {
		if _, err := svc.CreateUser(map[string]any{
			"username": "admin", "password": "admin-password", "role": "admin",
		}); err != nil {
			b.Fatal(err)
		}
		token, _, err = svc.Login("admin", "admin-password", "")
		if err != nil {
			b.Fatal(err)
		}
	}
	return handler, token
}

func benchRequest(b *testing.B, handler http.Handler, method, path, token string) {
	req := httptest.NewRequest(method, path, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := &discardWriter{}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		w.status = 0
		handler.ServeHTTP(w, req)
		if w.status != http.StatusOK {
			b.Fatalf("%s %s: status %d", method, path, w.status)
		}
	}
}

func BenchmarkVersion(b *testing.B) {
	handler, _ := newBenchHandler(b, false)
	benchRequest(b, handler, http.MethodGet, "/api/version", "")
}

func BenchmarkHealth(b *testing.B) {
	handler, _ := newBenchHandler(b, false)
	benchRequest(b, handler, http.MethodGet, "/health", "")
}

func BenchmarkSettingsList(b *testing.B) {
	handler, token := newBenchHandler(b, true)
	benchRequest(b, handler, http.MethodGet, "/api/settings", token)
}

func BenchmarkKeysList(b *testing.B) {
	handler, token := newBenchHandler(b, true)
	benchRequest(b, handler, http.MethodGet, "/api/keys", token)
}

func BenchmarkNotFound(b *testing.B) {
	handler, token := newBenchHandler(b, true)
	req := httptest.NewRequest(http.MethodGet, "/api/logs", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := &discardWriter{}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		w.status = 0
		handler.ServeHTTP(w, req)
		if w.status != http.StatusNotImplemented {
			b.Fatalf("status %d", w.status)
		}
	}
}

package main

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// TestBinaryStartsFromTempWorkingDirectory builds the real binary and starts it
// from an unrelated working directory, which is how users run it (for example
// from bin/ on Windows). It guards against runtime reads of repo-relative files
// such as the SQL migrations.
func TestBinaryStartsFromTempWorkingDirectory(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and starts the binary")
	}
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go toolchain not available")
	}

	root := repoRoot(t)
	bin := filepath.Join(t.TempDir(), "litegate")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	build := exec.Command("go", "build", "-o", bin, "./cmd/litegate")
	build.Dir = root
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}

	work := t.TempDir()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()

	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "LITEGATE_") {
			env = append(env, kv)
		}
	}
	env = append(env,
		"LITEGATE_HTTP_BIND=127.0.0.1",
		fmt.Sprintf("LITEGATE_HTTP_PORT=%d", port),
		"LITEGATE_DATA_DIR="+filepath.Join(work, "data"),
		"LITEGATE_CONSOLE_AUTH=false",
	)

	var logs bytes.Buffer
	cmd := exec.Command(bin)
	cmd.Dir = work
	cmd.Env = env
	cmd.Stdout = &logs
	cmd.Stderr = &logs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	})

	url := fmt.Sprintf("http://127.0.0.1:%d/health", port)
	client := &http.Client{Timeout: time.Second}
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := client.Get(url)
		if err == nil {
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK && strings.Contains(string(body), `"status":"ok"`) {
				return
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("binary did not answer %s within 20s; logs:\n%s", url, logs.String())
}

// repoRoot walks up from the test's working directory to the module root.
func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("go.mod not found above the test working directory")
		}
		dir = parent
	}
}

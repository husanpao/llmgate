package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestLiveStreamConcurrentSubscribers runs real gateway traffic while several
// admin SSE subscribers decode live events. It covers the concurrent map
// iteration/write between the active registry, the publishers and the
// per-subscriber payload rendering of GET /api/live/stream.
func TestLiveStreamConcurrentSubscribers(t *testing.T) {
	env := newTestEnv(t, false)
	up := upstreamStub(t)
	defer up.Close()
	env.createRoute(t, up.URL, nil)
	key := env.createKey(t)

	const subscribers = 3
	const workers = 6
	const perWorker = 4

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	type result struct {
		starts, ends int
		err          error
	}
	results := make(chan result, subscribers)

	for i := 0; i < subscribers; i++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, env.server.URL+"/api/live/stream", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("live stream status: %d", resp.StatusCode)
		}
		reader := bufio.NewReader(resp.Body)
		if event, _, err := readLiveFrame(reader); err != nil || event != "state" {
			t.Fatalf("first live frame: %q %v", event, err)
		}
		go func(reader *bufio.Reader) {
			var out result
			for {
				event, payload, err := readLiveFrame(reader)
				if err != nil {
					if ctx.Err() == nil {
						out.err = err
					}
					results <- out
					return
				}
				// Read the fields the console renders; the frame was already
				// unmarshalled, which is where the shared-map crash surfaced.
				_ = payload["request_id"]
				_ = payload["route"]
				switch event {
				case "request_start":
					out.starts++
				case "request_end":
					out.ends++
				}
			}
		}(reader)
	}

	var wg sync.WaitGroup
	failures := make(chan error, workers*perWorker)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < perWorker; j++ {
				if err := liveTraffic(env, key); err != nil {
					failures <- err
				}
			}
		}()
	}
	wg.Wait()
	close(failures)
	for err := range failures {
		t.Fatalf("traffic: %v", err)
	}

	time.Sleep(200 * time.Millisecond)
	cancel()
	for i := 0; i < subscribers; i++ {
		res := <-results
		if res.err != nil {
			t.Fatalf("subscriber failed: %v", res.err)
		}
		if res.starts == 0 || res.ends == 0 {
			t.Fatalf("subscriber missed events: %+v", res)
		}
	}
}

// liveTraffic issues one gateway request against the mock upstream.
func liveTraffic(env *testEnv, key string) error {
	data, err := json.Marshal(map[string]any{
		"model":    "pg",
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
	})
	if err != nil {
		return err
	}
	req, err := http.NewRequest(http.MethodPost, env.server.URL+"/v1/chat/completions", bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("content-type", "application/json")
	req.Header.Set("authorization", "Bearer "+key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("status %d", resp.StatusCode)
	}
	return nil
}

// readLiveFrame returns the next SSE event name and JSON payload.
func readLiveFrame(reader *bufio.Reader) (string, map[string]any, error) {
	var event string
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return "", nil, err
		}
		line = strings.TrimRight(line, "\r\n")
		switch {
		case strings.HasPrefix(line, "event: "):
			event = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			var payload map[string]any
			if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &payload); err != nil {
				return event, nil, err
			}
			return event, payload, nil
		}
	}
}

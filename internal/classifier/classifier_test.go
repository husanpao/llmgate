package classifier

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type mapSettings map[string]any

func (m mapSettings) Int(key string) int64 {
	switch v := m[key].(type) {
	case int:
		return int64(v)
	case int64:
		return v
	case float64:
		return int64(v)
	default:
		return 0
	}
}

func (m mapSettings) Float(key string) float64 {
	switch v := m[key].(type) {
	case float64:
		return v
	case int:
		return float64(v)
	default:
		return 0
	}
}

func (m mapSettings) Bool(key string) bool { v, _ := m[key].(bool); return v }

func (m mapSettings) Str(key string) string { v, _ := m[key].(string); return v }

func baseSettings() mapSettings {
	return mapSettings{
		"intent_timeout_ms":   500,
		"laya_timeout_ms":     500,
		"slm_timeout_ms":      500,
		"decision_timeout_ms": 500,
		"laya_min_prob":       0.7,
		"slm_min_prob":        0.6,
		"decision_min_prob":   0.7,
		"laya_enabled":        true,
		"slm_enabled":         false,
	}
}

func TestClassifyLLMCachesAnswer(t *testing.T) {
	var calls atomic.Int32
	svc := New(baseSettings(), func(context.Context, string, string, map[string]any, time.Duration) (string, error) {
		calls.Add(1)
		return "2", nil
	}, nil)
	result := svc.Classify(context.Background(), map[string]any{"classifier": "judge"},
		"write tests", []string{"chat", "writing tests"})
	if result.Answer != 2 || result.Classifier != "judge" || result.Error != "" {
		t.Fatalf("result: %+v", result)
	}
	cached := svc.Classify(context.Background(), map[string]any{"classifier": "judge"},
		"write tests", []string{"chat", "writing tests"})
	if !cached.Cached || cached.Answer != 2 {
		t.Fatalf("cached result: %+v", cached)
	}
	if calls.Load() != 1 {
		t.Fatalf("classifier calls = %d", calls.Load())
	}
}

func TestClassifyLLMErrorIsNotCached(t *testing.T) {
	var calls atomic.Int32
	svc := New(baseSettings(), func(context.Context, string, string, map[string]any, time.Duration) (string, error) {
		calls.Add(1)
		return "", context.DeadlineExceeded
	}, nil)
	for i := 0; i < 2; i++ {
		result := svc.Classify(context.Background(), map[string]any{"classifier": "judge"},
			"question", []string{"chat"})
		if result.Error == "" {
			t.Fatalf("expected an error result: %+v", result)
		}
	}
	if calls.Load() != 2 {
		t.Fatalf("errors must not be cached, calls = %d", calls.Load())
	}
}

func TestClassifyBreakerOpensAndProbes(t *testing.T) {
	settings := baseSettings()
	var calls atomic.Int32
	svc := New(settings, func(context.Context, string, string, map[string]any, time.Duration) (string, error) {
		calls.Add(1)
		return "", context.DeadlineExceeded
	}, nil)
	now := time.Now()
	svc.now = func() time.Time { return now }
	opts := map[string]any{"classifier": "judge"}
	for i := 0; i < 3; i++ {
		result := svc.Classify(context.Background(), opts, "q", []string{"a"})
		if result.Error == "" {
			t.Fatalf("call %d must fail: %+v", i, result)
		}
	}
	opened := svc.Classify(context.Background(), opts, "q", []string{"a"})
	if opened.Error != "classifier circuit open" {
		t.Fatalf("circuit must open: %+v", opened)
	}
	if calls.Load() != 3 {
		t.Fatalf("open circuit must not call the judge, calls = %d", calls.Load())
	}
	now = now.Add(breakerOpenMs + time.Second)
	probe := svc.Classify(context.Background(), opts, "q", []string{"a"})
	if probe.Error == "classifier circuit open" {
		t.Fatalf("half-open must let one probe through: %+v", probe)
	}
	if calls.Load() != 4 {
		t.Fatalf("probe calls = %d", calls.Load())
	}
	reopened := svc.Classify(context.Background(), opts, "q", []string{"a"})
	if reopened.Error != "classifier circuit open" {
		t.Fatalf("failed probe must reopen: %+v", reopened)
	}
}

func TestClassifySingleFlight(t *testing.T) {
	var calls atomic.Int32
	svc := New(baseSettings(), func(ctx context.Context, _ string, _ string, _ map[string]any, _ time.Duration) (string, error) {
		calls.Add(1)
		time.Sleep(50 * time.Millisecond)
		return "1", nil
	}, nil)
	opts := map[string]any{"classifier": "judge"}
	const workers = 4
	var wg sync.WaitGroup
	results := make([]Result, workers)
	start := make(chan struct{})
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			results[i] = svc.Classify(context.Background(), opts, "same question", []string{"a"})
		}(i)
	}
	close(start)
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatalf("concurrent identical classifications must share one call, calls = %d", calls.Load())
	}
	shared := 0
	for _, result := range results {
		if result.Answer != 1 {
			t.Fatalf("result: %+v", result)
		}
		if result.Shared {
			shared++
		}
	}
	if shared == 0 {
		t.Fatal("waiters must be marked shared")
	}
}

func TestClassifyLaya(t *testing.T) {
	var gotPath string
	var gotBody map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		_, _ = w.Write([]byte(`{"answers":{"i1":{"noul":0.2},"i2":{"noul":0.91}}}`))
	}))
	defer server.Close()
	settings := baseSettings()
	settings["laya_url"] = server.URL
	svc := New(settings, nil, server.Client())
	result := svc.Classify(context.Background(), map[string]any{"intent_engine": "laya"},
		"read a file", []string{"ui", "read file"})
	if result.Answer != 2 || result.Classifier != "laya" || result.Error != "" {
		t.Fatalf("result: %+v", result)
	}
	if gotPath != "/v1/systemone" {
		t.Fatalf("path = %q", gotPath)
	}
	questions, _ := gotBody["questions"].(map[string]any)
	if _, ok := questions["i2"]; !ok {
		t.Fatalf("questions: %v", gotBody)
	}
}

func TestClassifyLayaDisabledFallsBack(t *testing.T) {
	settings := baseSettings()
	settings["laya_enabled"] = false
	svc := New(settings, func(context.Context, string, string, map[string]any, time.Duration) (string, error) {
		return "1", nil
	}, nil)
	result := svc.Classify(context.Background(),
		map[string]any{"intent_engine": "laya", "classifier": "judge"}, "q", []string{"a"})
	if result.Answer != 1 || result.Classifier != "judge" {
		t.Fatalf("result: %+v", result)
	}
}

func TestClassifySLM(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/v1/chat/completions") {
			t.Errorf("path = %q", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"choices":[{"logprobs":{"content":[{"top_logprobs":[
			{"token":"B","logprob":0},{"token":"A","logprob":-9}]}]}}]}`))
	}))
	defer server.Close()
	settings := baseSettings()
	settings["slm_enabled"] = true
	settings["slm_url"] = server.URL
	svc := New(settings, nil, server.Client())
	result := svc.Classify(context.Background(), map[string]any{"intent_engine": "slm"},
		"question", []string{"a", "b"})
	if result.Answer != 2 || result.Classifier != "slm" || result.Error != "" {
		t.Fatalf("result: %+v", result)
	}
}

func TestClassifySystemOne(t *testing.T) {
	var kind, route string
	svc := New(baseSettings(), func(_ context.Context, gotKind, gotRoute string, body map[string]any, _ time.Duration) (string, error) {
		kind, route = gotKind, gotRoute
		if body["questions"] == nil {
			t.Fatalf("systemone body: %v", body)
		}
		return `{"answers":{"intent":{"choice":"i1","probabilities":{"i1":0.9,"other":0.1}}}}`, nil
	}, nil)
	result := svc.Classify(context.Background(), map[string]any{
		"intent_engine": "systemone", "decision_route": "dec", "decision_style": "choice",
	}, "question", []string{"a", "b"})
	if result.Answer != 1 || result.Classifier != "dec" || result.Error != "" {
		t.Fatalf("result: %+v", result)
	}
	if kind != RouteSystemOne || route != "dec" {
		t.Fatalf("route call: kind=%q route=%q", kind, route)
	}
}

func TestClassifyNoClassifier(t *testing.T) {
	svc := New(baseSettings(), nil, nil)
	result := svc.Classify(context.Background(), map[string]any{}, "q", []string{"a"})
	if result.Error != "no classifier" {
		t.Fatalf("result: %+v", result)
	}
}

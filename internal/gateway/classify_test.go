package gateway

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func openAIContent(text string) string {
	return `{"id":"x","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"` +
		text + `"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`
}

func TestIntentRuleRoutesToClassifierAnswer(t *testing.T) {
	env := newTestEnv(t)
	var judgeHit, strongHit, mainHit bool
	judgeUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		judgeHit = true
		w.Header().Set("content-type", "application/json")
		_, _ = w.Write([]byte(openAIContent("1")))
	}))
	defer judgeUp.Close()
	strongUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		strongHit = true
		w.Header().Set("content-type", "application/json")
		_, _ = w.Write([]byte(openAIContent("strong")))
	}))
	defer strongUp.Close()
	mainUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mainHit = true
		w.Header().Set("content-type", "application/json")
		_, _ = w.Write([]byte(openAIContent("main")))
	}))
	defer mainUp.Close()

	env.addRoute(t, "judge", "openai", judgeUp.URL, "judge-model", nil)
	env.addRoute(t, "strong", "openai", strongUp.URL, "strong-model", nil)
	env.addRoute(t, "main", "openai", mainUp.URL, "main-model", nil)
	if _, err := env.routes.Update("main", map[string]any{
		"options": map[string]any{
			"classifier": "judge",
			"rules": []any{
				map[string]any{"when": map[string]any{"intent": "writing tests"}, "use": "strong"},
			},
		},
	}); err != nil {
		t.Fatalf("update route: %v", err)
	}

	resp, body := env.post(t, "/v1/chat/completions", map[string]any{
		"model": "main",
		"messages": []any{
			map[string]any{"role": "user", "content": "please write tests for this function"},
		},
	}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	if !judgeHit || !strongHit || mainHit {
		t.Fatalf("rule must route to strong (judge=%v strong=%v main=%v)", judgeHit, strongHit, mainHit)
	}

	if err := env.logs.Flush(); err != nil {
		t.Fatal(err)
	}
	log, ok, err := env.logs.Log(resp.Header.Get("x-request-id"))
	if err != nil || !ok {
		t.Fatalf("log: %v %v", ok, err)
	}
	if log["rule"] != float64(1) {
		t.Fatalf("rule = %v", log["rule"])
	}
	if log["routed_to"] != "strong" {
		t.Fatalf("routed_to = %v", log["routed_to"])
	}
	intent, _ := log["intent"].(map[string]any)
	if intent == nil || intent["answer"] != float64(1) || intent["classifier"] != "judge" {
		t.Fatalf("intent = %v", log["intent"])
	}
	if _, bad := intent["error"]; bad {
		t.Fatalf("unexpected intent error: %v", intent)
	}
}

func TestIntentClassifierFailureRoutesNormally(t *testing.T) {
	env := newTestEnv(t)
	judgeUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("content-type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":{"message":"judge down"}}`))
	}))
	defer judgeUp.Close()
	var mainHit bool
	mainUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mainHit = true
		w.Header().Set("content-type", "application/json")
		_, _ = w.Write([]byte(openAIContent("main")))
	}))
	defer mainUp.Close()

	env.addRoute(t, "judge", "openai", judgeUp.URL, "judge-model", nil)
	env.addRoute(t, "main", "openai", mainUp.URL, "main-model", nil)
	if _, err := env.routes.Update("main", map[string]any{
		"options": map[string]any{
			"classifier": "judge",
			"rules": []any{
				map[string]any{"when": map[string]any{"intent": "writing tests"}, "use": "missing"},
			},
		},
	}); err != nil {
		t.Fatalf("update route: %v", err)
	}

	resp, body := env.post(t, "/v1/chat/completions", map[string]any{
		"model": "main",
		"messages": []any{
			map[string]any{"role": "user", "content": "please write tests"},
		},
	}, nil)
	if resp.StatusCode != http.StatusOK || !mainHit {
		t.Fatalf("request must fall back to the main route: %d %s", resp.StatusCode, body)
	}

	if err := env.logs.Flush(); err != nil {
		t.Fatal(err)
	}
	log, ok, err := env.logs.Log(resp.Header.Get("x-request-id"))
	if err != nil || !ok {
		t.Fatalf("log: %v %v", ok, err)
	}
	if log["rule"] != float64(0) {
		t.Fatalf("classification without a hit must log rule 0, got %v", log["rule"])
	}
	intent, _ := log["intent"].(map[string]any)
	if intent == nil || intent["error"] == nil {
		t.Fatalf("intent error must be logged: %v", log["intent"])
	}
}

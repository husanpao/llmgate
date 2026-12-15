package gateway

import (
	"encoding/json"
	"testing"
)

func TestExplainUpstreamMessage(t *testing.T) {
	e := &upstreamError{
		Kind: "client", Status: 404, UpstreamStatus: 404,
		Message: "no route for POST /v1/embeddings", VendorCode: int64(404),
	}
	api := toAPIError(FormatOpenAI, true, e)
	if api.Status != 404 || api.Type != "not_found_error" {
		t.Fatalf("status/type: %+v", api)
	}
	if api.Message != "upstream: no route for POST /v1/embeddings (HTTP 404, code 404)" {
		t.Fatalf("message: %q", api.Message)
	}
	var body map[string]any
	if err := json.Unmarshal(renderError(FormatOpenAI, api), &body); err != nil {
		t.Fatal(err)
	}
	errObj := body["error"].(map[string]any)
	if errObj["code"] != float64(404) || errObj["param"] != nil {
		t.Fatalf("envelope: %v", errObj)
	}
}

func TestExplainAnthropicVendorMessage(t *testing.T) {
	e := &upstreamError{
		Kind: "client", Status: 400, UpstreamStatus: 400,
		Message: "'temperature' must be in [0.0, 2.0]", Param: "temperature",
	}
	api := toAPIError(FormatAnthropic, true, e)
	if api.Message != "upstream: 'temperature' must be in [0.0, 2.0] (HTTP 400)" {
		t.Fatalf("message: %q", api.Message)
	}
	raw := string(renderError(FormatAnthropic, api))
	var body map[string]any
	if err := json.Unmarshal([]byte(raw), &body); err != nil {
		t.Fatal(err)
	}
	if body["type"] != "error" {
		t.Fatalf("envelope: %s", raw)
	}
}

func TestEstimateCountTokens(t *testing.T) {
	body := map[string]any{
		"model": "claude",
		"messages": []any{
			map[string]any{"role": "user", "content": "hello world"},
		},
	}
	if got := estimateCountTokens(body); got != 7 {
		t.Fatalf("estimate = %d, want 7", got)
	}
}

func TestOpsPath(t *testing.T) {
	cases := map[string]string{
		"/v1/embeddings":            "embeddings",
		"/v1/images/generations":    "images",
		"/v1/audio/speech":          "speech",
		"/v1/systemone":             "systemone",
		"/v1/messages/count_tokens": "count_tokens",
	}
	for path, want := range cases {
		if got := opForPath(path); got != want {
			t.Fatalf("%s => %s, want %s", path, got, want)
		}
	}
}

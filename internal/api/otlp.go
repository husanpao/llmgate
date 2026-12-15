package api

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// OTLPTest implements POST /api/otlp/test: it sends one span to
// {otlp_endpoint}/v1/traces so the console can check the export chain
// (lg_otlp:test/0).
func (a *API) OTLPTest(w http.ResponseWriter, r *http.Request) {
	endpoint := strings.TrimRight(strings.TrimSpace(a.cfg.Str("otlp_endpoint")), "/")
	if endpoint == "" {
		writeError(w, http.StatusBadRequest, "invalid_request", "Set otlp_endpoint first")
		return
	}
	now := time.Now().UnixNano()
	span := map[string]any{
		"traceId": hexID(16), "spanId": hexID(8), "name": "litegate.test", "kind": 1,
		"startTimeUnixNano": strconv.FormatInt(now-1000000, 10),
		"endTimeUnixNano":   strconv.FormatInt(now, 10),
		"attributes": []any{map[string]any{
			"key": "litegate.test", "value": map[string]any{"boolValue": true},
		}},
		"status": map[string]any{"code": 1},
	}
	body := map[string]any{"resourceSpans": []any{map[string]any{
		"resource":   resourceAttrs(),
		"scopeSpans": []any{map[string]any{"scope": map[string]any{"name": "litegate"}, "spans": []any{span}}},
	}}}
	a.sendOTLP(w, endpoint+"/v1/traces", body)
}

// OTLPTestMetric implements POST /api/otlp/test-metric
// (lg_otlp_metrics:test/0).
func (a *API) OTLPTestMetric(w http.ResponseWriter, r *http.Request) {
	endpoint := strings.TrimRight(strings.TrimSpace(a.cfg.Str("otlp_endpoint")), "/")
	if endpoint == "" {
		writeError(w, http.StatusBadRequest, "invalid_request", "Set otlp_endpoint first")
		return
	}
	now := time.Now().UnixNano()
	body := map[string]any{"resourceMetrics": []any{map[string]any{
		"resource": resourceAttrs(),
		"scopeMetrics": []any{map[string]any{
			"scope": map[string]any{"name": "litegate"},
			"metrics": []any{map[string]any{
				"name": "litegate.otlp.test",
				"gauge": map[string]any{"dataPoints": []any{map[string]any{
					"timeUnixNano": strconv.FormatInt(now, 10),
					"asInt":        "1",
				}}},
			}},
		}},
	}}}
	a.sendOTLP(w, endpoint+"/v1/metrics", body)
}

func (a *API) sendOTLP(w http.ResponseWriter, target string, body map[string]any) {
	payload, err := json.Marshal(body)
	if err != nil {
		a.internal(w, err)
		return
	}
	req, err := http.NewRequest(http.MethodPost, target, bytes.NewReader(payload))
	if err != nil {
		writeError(w, http.StatusBadGateway, "otlp_failed", err.Error())
		return
	}
	req.Header.Set("content-type", "application/json")
	for _, kv := range otlpHeaders(a.cfg.Str("otlp_headers")) {
		req.Header.Set(kv[0], kv[1])
	}
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		writeError(w, http.StatusBadGateway, "otlp_failed", err.Error())
		return
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			msg = resp.Status
		}
		writeError(w, http.StatusBadGateway, "otlp_failed", msg)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// otlpHeaders parses the `k=v, k2=v2` setting, percent-decoding the values
// (lg_otlp:parse_headers/1).
func otlpHeaders(raw string) [][2]string {
	out := [][2]string{}
	for _, part := range strings.Split(raw, ",") {
		kv := strings.SplitN(part, "=", 2)
		if len(kv) != 2 {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(kv[0]))
		if key == "" {
			continue
		}
		value := strings.TrimSpace(kv[1])
		if decoded, err := url.QueryUnescape(value); err == nil {
			value = decoded
		}
		out = append(out, [2]string{key, value})
	}
	return out
}

func resourceAttrs() map[string]any {
	return map[string]any{"attributes": []any{map[string]any{
		"key": "service.name", "value": map[string]any{"stringValue": "litegate"},
	}}}
}

func hexID(n int) string {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return strings.Repeat("0", n*2)
	}
	return hex.EncodeToString(buf)
}

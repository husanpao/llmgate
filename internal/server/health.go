package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"
)

// optionInt reads an integer option from a credential options map.
func optionInt(options map[string]any, key string) int64 {
	if options == nil {
		return 0
	}
	switch v := options[key].(type) {
	case float64:
		return int64(v)
	case int64:
		return v
	case int:
		return int64(v)
	}
	return 0
}

// numInt converts a decoded JSON/SQLite number.
func numInt(v any) int64 {
	switch x := v.(type) {
	case float64:
		return int64(x)
	case int64:
		return x
	case int:
		return int64(x)
	}
	return 0
}

// numFloat converts a decoded JSON/SQLite number.
func numFloat(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case int64:
		return float64(x)
	case int:
		return float64(x)
	}
	return 0
}

// probeCredential checks one upstream by listing its models (lg_provider:probe).
func probeCredential(ctx context.Context, opts Options, credID string) (string, string, int64) {
	fail := func(kind, message string) (string, string, int64) {
		return kind, message, 0
	}
	if opts.Credentials == nil {
		return fail("error", "credentials are not configured")
	}
	cred, err := opts.Credentials.Get(credID)
	if err != nil {
		return fail("not_found", "credential not found")
	}
	base := strings.TrimSuffix(cred.BaseURL, "/")
	if base == "" {
		return fail("error", "credential has no base_url")
	}
	path := "/models"
	if cred.Protocol == "anthropic" {
		path = "/v1/models"
		if strings.HasSuffix(base, "/v1") {
			path = "/models"
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
	if err != nil {
		return fail("error", err.Error())
	}
	if cred.APIKeyEnc != nil && opts.Keyring != nil {
		if key, err := opts.Keyring.Decrypt(*cred.APIKeyEnc); err == nil {
			if cred.Protocol == "anthropic" {
				req.Header.Set("x-api-key", key)
				req.Header.Set("anthropic-version", "2023-06-01")
			} else {
				req.Header.Set("Authorization", "Bearer "+key)
			}
		}
	}
	for _, h := range cred.Headers {
		if len(h) == 2 {
			req.Header.Set(h[0], h[1])
		}
	}
	timeout := time.Duration(opts.Config.Int("upstream_connect_timeout_ms")) * time.Millisecond
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	client := &http.Client{Timeout: timeout}
	started := time.Now()
	resp, err := client.Do(req)
	latency := time.Since(started).Milliseconds()
	if err != nil {
		return fail("network", err.Error())
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var payload map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&payload)
		message := "HTTP " + resp.Status
		if e, ok := payload["error"].(map[string]any); ok {
			if m, ok := e["message"].(string); ok && m != "" {
				message = m
			}
		}
		return "http", message, latency
	}
	return "ok", "", latency
}

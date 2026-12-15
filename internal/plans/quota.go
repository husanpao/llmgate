package plans

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/husanpao/llmgate/internal/platform/secret"
	"github.com/husanpao/llmgate/internal/store"
)

var (
	errNoKey            = errors.New("credential has no API key")
	errKeyUndecryptable = errors.New("credential key cannot be decrypted")
)

func quotaURL(kind, baseURL string) (string, error) {
	var path string
	switch kind {
	case "minimax":
		path = "/v1/token_plan/remains"
	case "glm":
		path = "/api/monitor/usage/quota/limit"
	case "kimi":
		path = "/coding/v1/usages"
	default:
		return "", errors.New("unknown plan kind")
	}
	u, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", errors.New("invalid base URL")
	}
	return u.Scheme + "://" + u.Host + path, nil
}

func (s *Service) fetchQuota(ctx context.Context, kind string, cred store.Credential) (Quota, error) {
	key, err := decryptKey(s.keyring, cred)
	if err != nil {
		return Quota{}, err
	}
	endpoint, err := quotaURL(kind, cred.BaseURL)
	if err != nil {
		return Quota{}, err
	}
	if timeout := time.Duration(s.cfg.Int("upstream_connect_timeout_ms")) * time.Millisecond; timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return Quota{}, err
	}
	req.Header.Set("authorization", "Bearer "+key)
	req.Header.Set("accept", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return Quota{}, errors.New("timeout")
		}
		return Quota{}, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return Quota{}, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return Quota{}, errors.New("HTTP " + strconv.Itoa(resp.StatusCode) + ": " + truncate(body))
	}
	return parseQuota(kind, body)
}

func decryptKey(keyring *secret.Keyring, cred store.Credential) (string, error) {
	if cred.APIKeyEnc == nil {
		return "", errNoKey
	}
	key, err := keyring.Decrypt(*cred.APIKeyEnc)
	if err != nil {
		return "", errKeyUndecryptable
	}
	return key, nil
}

func parseQuota(kind string, body []byte) (Quota, error) {
	var raw map[string]any
	if err := json.Unmarshal(body, &raw); err != nil {
		return Quota{}, errors.New("invalid JSON")
	}
	switch kind {
	case "minimax":
		return parseMinimax(raw)
	case "glm":
		return parseGLM(raw)
	case "kimi":
		return parseKimi(raw)
	}
	return Quota{}, errors.New("unexpected response")
}

func parseMinimax(raw map[string]any) (Quota, error) {
	if list, ok := raw["model_remains"].([]any); ok {
		var chosen map[string]any
		for _, item := range list {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if chosen == nil {
				chosen = m
			}
			if m["model_name"] == "general" {
				chosen = m
				break
			}
		}
		if chosen == nil {
			return Quota{}, errors.New("no quota entries")
		}
		windows := []Window{}
		if v, ok := number(chosen["current_interval_remaining_percent"]); ok {
			windows = append(windows, Window{
				Name:     "5h",
				UsedPct:  clampPct(100 - v),
				ResetsAt: millis(chosen["end_time"]),
			})
		}
		if v, ok := number(chosen["current_weekly_remaining_percent"]); ok {
			windows = append(windows, Window{
				Name:     "week",
				UsedPct:  clampPct(100 - v),
				ResetsAt: millis(chosen["weekly_end_time"]),
			})
		}
		return Quota{Windows: windows}, nil
	}
	if resp, ok := raw["base_resp"].(map[string]any); ok {
		if msg, ok := resp["status_msg"].(string); ok {
			return Quota{}, errors.New(msg)
		}
	}
	return Quota{}, errors.New("unexpected response")
}

func parseGLM(raw map[string]any) (Quota, error) {
	if success, _ := raw["success"].(bool); success {
		if data, ok := raw["data"].(map[string]any); ok {
			if limits, ok := data["limits"].([]any); ok {
				q := Quota{Level: levelOf(data["level"]), Windows: []Window{}}
				for _, item := range limits {
					m, ok := item.(map[string]any)
					if !ok || m["type"] != "TOKENS_LIMIT" {
						continue
					}
					used, _ := number(m["percentage"])
					q.Windows = append(q.Windows, Window{
						Name:     glmName(m),
						UsedPct:  clampPct(used),
						ResetsAt: millis(m["nextResetTime"]),
					})
				}
				return q, nil
			}
		}
	}
	if msg, ok := raw["msg"].(string); ok {
		return Quota{}, errors.New(msg)
	}
	return Quota{}, errors.New("unexpected response")
}

func parseKimi(raw map[string]any) (Quota, error) {
	_, hasUsage := raw["usage"]
	_, hasLimits := raw["limits"]
	if !hasUsage && !hasLimits {
		return Quota{}, errors.New("unexpected response")
	}
	windows := []Window{}
	if list, ok := raw["limits"].([]any); ok {
		for _, item := range list {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			window, _ := m["window"].(map[string]any)
			detail, _ := m["detail"].(map[string]any)
			if w, ok := kimiWindow(kimiName(window), detail); ok {
				windows = append(windows, w)
			}
		}
	}
	if usage, ok := raw["usage"].(map[string]any); ok {
		if w, ok := kimiWindow("week", usage); ok {
			windows = append(windows, w)
		}
	}
	return Quota{Windows: windows}, nil
}

func kimiName(window map[string]any) string {
	duration := 0.0
	if window != nil {
		duration, _ = numValue(window["duration"])
	}
	unit, _ := window["timeUnit"].(string)
	var n float64
	var suffix string
	switch {
	case strings.Contains(unit, "MINUTE"):
		switch {
		case duration > 0 && math.Mod(duration, 1440) == 0:
			n, suffix = duration/1440, "d"
		case duration > 0 && math.Mod(duration, 60) == 0:
			n, suffix = duration/60, "h"
		default:
			n, suffix = duration, "m"
		}
	case strings.Contains(unit, "HOUR"):
		n, suffix = duration, "h"
	case strings.Contains(unit, "DAY"):
		n, suffix = duration, "d"
	default:
		n = duration
	}
	return strconv.FormatInt(int64(math.Round(n)), 10) + suffix
}

func kimiWindow(name string, detail map[string]any) (Window, bool) {
	if detail == nil {
		return Window{}, false
	}
	limit, _ := numValue(detail["limit"])
	if limit <= 0 {
		return Window{}, false
	}
	used, ok := numValue(detail["used"])
	if !ok {
		remaining, _ := numValue(detail["remaining"])
		used = limit - remaining
	}
	var reset *int64
	for _, key := range []string{"resetTime", "resetAt", "reset_at", "reset_time"} {
		if ts := millis(detail[key]); ts != nil {
			reset = ts
			break
		}
	}
	return Window{Name: name, UsedPct: clampPct(used / limit * 100), ResetsAt: reset}, true
}

func glmName(limit map[string]any) string {
	n := int64(1)
	if v, ok := integer(limit["number"]); ok {
		n = v
	}
	unit, _ := integer(limit["unit"])
	var suffix string
	switch unit {
	case 3:
		suffix = "h"
	case 4:
		suffix = "d"
	case 5:
		suffix = "mo"
	case 6:
		suffix = "w"
	default:
		suffix = "u" + strconv.FormatInt(unit, 10)
	}
	return strconv.FormatInt(n, 10) + suffix
}

// numValue accepts numbers and numeric strings (some upstreams quote them).
func numValue(v any) (float64, bool) {
	if f, ok := number(v); ok {
		return f, true
	}
	s, ok := v.(string)
	if !ok {
		return 0, false
	}
	if f, err := strconv.ParseFloat(strings.TrimSpace(s), 64); err == nil {
		return f, true
	}
	return 0, false
}

// millis normalises a reset timestamp: millisecond numbers or RFC3339 strings.
func millis(v any) *int64 {
	var n int64
	switch x := v.(type) {
	case float64:
		n = int64(x)
	case int64:
		n = x
	case int:
		n = int64(x)
	case json.Number:
		if i, err := x.Int64(); err == nil {
			n = i
		} else if f, err := x.Float64(); err == nil {
			n = int64(f)
		} else {
			return nil
		}
	case string:
		s := strings.TrimSpace(x)
		if s == "" {
			return nil
		}
		if i, err := strconv.ParseInt(s, 10, 64); err == nil {
			n = i
		} else if f, err := strconv.ParseFloat(s, 64); err == nil {
			n = int64(f)
		} else if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
			n = t.UnixMilli()
		} else {
			return nil
		}
	default:
		return nil
	}
	return &n
}

func levelOf(v any) *string {
	if s, ok := v.(string); ok {
		return &s
	}
	return nil
}

func clampPct(v float64) float64 {
	return math.Max(0, math.Min(100, v))
}

func truncate(body []byte) string {
	const max = 200
	if len(body) > max {
		return string(body[:max])
	}
	return string(body)
}

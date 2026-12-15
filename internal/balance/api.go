package balance

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/husanpao/llmgate/internal/platform/secret"
	"github.com/husanpao/llmgate/internal/store"
)

const newAPIUnit = 500000

var (
	errNoKey            = errors.New("credential has no API key")
	errKeyUndecryptable = errors.New("credential key cannot be decrypted")
)

func hostOf(baseURL string) string {
	u, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

func balanceURL(kind, baseURL string) (string, error) {
	if kind == "openrouter" {
		return "https://openrouter.ai/api/v1/credits", nil
	}
	var path string
	switch kind {
	case "deepseek":
		path = "/user/balance"
	case "moonshot":
		path = "/v1/users/me/balance"
	case "newapi":
		path = "/api/usage/token"
	default:
		return "", errors.New("unknown balance kind")
	}
	u, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", errors.New("invalid base URL")
	}
	return u.Scheme + "://" + u.Host + path, nil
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

func (s *Service) fetchBalance(ctx context.Context, kind string, cred store.Credential) (Status, error) {
	key, err := decryptKey(s.keyring, cred)
	if err != nil {
		return Status{}, err
	}
	endpoint, err := balanceURL(kind, cred.BaseURL)
	if err != nil {
		return Status{}, err
	}
	if timeout := time.Duration(s.cfg.Int("upstream_connect_timeout_ms")) * time.Millisecond; timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return Status{}, err
	}
	req.Header.Set("authorization", "Bearer "+key)
	req.Header.Set("accept", "application/json")
	for _, h := range cred.Headers {
		req.Header.Set(h[0], h[1])
	}
	resp, err := s.client.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return Status{}, errors.New("timeout")
		}
		return Status{}, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return Status{}, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return Status{}, errors.New("HTTP " + strconv.Itoa(resp.StatusCode) + ": " + truncate(body))
	}
	return parseBalance(kind, body, cred.BaseURL)
}

func parseBalance(kind string, body []byte, baseURL string) (Status, error) {
	var raw map[string]any
	if err := json.Unmarshal(body, &raw); err != nil {
		return Status{}, errors.New("invalid JSON")
	}
	data, _ := raw["data"].(map[string]any)
	switch kind {
	case "deepseek":
		if infos, ok := raw["balance_infos"].([]any); ok {
			details := []Detail{}
			for _, item := range infos {
				m, ok := item.(map[string]any)
				if !ok {
					continue
				}
				currency := "CNY"
				if s, ok := m["currency"].(string); ok && s != "" {
					currency = s
				}
				amount, _ := numValue(m["total_balance"])
				details = append(details, Detail{Currency: currency, Amount: amount})
			}
			if len(details) == 0 {
				return Status{}, errors.New("no balance entries")
			}
			// Non-zero currencies first, then by currency code.
			sort.SliceStable(details, func(i, j int) bool {
				zi, zj := details[i].Amount == 0, details[j].Amount == 0
				if zi != zj {
					return !zi
				}
				return details[i].Currency < details[j].Currency
			})
			return balanceStatus(details), nil
		}
	case "moonshot":
		if data != nil {
			if v, ok := data["available_balance"]; ok {
				currency := "USD"
				if strings.Contains(baseURL, "moonshot.cn") {
					currency = "CNY"
				}
				amount, _ := numValue(v)
				return balanceStatus([]Detail{{Currency: currency, Amount: amount}}), nil
			}
		}
	case "openrouter":
		if data != nil {
			if v, ok := data["total_credits"]; ok {
				credits, _ := numValue(v)
				usage, _ := numValue(data["total_usage"])
				return balanceStatus([]Detail{{Currency: "USD", Amount: credits - usage}}), nil
			}
		}
	case "newapi":
		if data != nil {
			if v, ok := data["total_available"]; ok {
				available, _ := numValue(v)
				return balanceStatus([]Detail{{Currency: "USD", Amount: available / newAPIUnit}}), nil
			}
		}
	}
	if success, ok := raw["success"].(bool); ok && !success {
		if msg, ok := raw["message"].(string); ok {
			return Status{}, errors.New(msg)
		}
	}
	if e, ok := raw["error"].(map[string]any); ok {
		if msg, ok := e["message"].(string); ok {
			return Status{}, errors.New(msg)
		}
	}
	return Status{}, errors.New("unexpected response")
}

func balanceStatus(details []Detail) Status {
	amount, currency := details[0].Amount, details[0].Currency
	return Status{Amount: &amount, Currency: &currency, Details: details}
}

// numValue accepts numbers and numeric strings.
func numValue(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case int32:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(n), 64)
		return f, err == nil
	}
	return 0, false
}

func truncate(body []byte) string {
	const max = 200
	if len(body) > max {
		return string(body[:max])
	}
	return string(body)
}

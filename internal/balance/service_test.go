package balance

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"

	"github.com/husanpao/llmgate/internal/config"
	"github.com/husanpao/llmgate/internal/platform/secret"
	"github.com/husanpao/llmgate/internal/store"
	"github.com/husanpao/llmgate/internal/store/sqlite"
)

func newTestService(t *testing.T) (*Service, *sqlite.DB, *secret.Keyring) {
	t.Helper()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	keyring, err := secret.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.New(config.WithEnvLookup(func(key string) (string, bool) {
		switch key {
		case "LITEGATE_BALANCE_POLL_INTERVAL_MS":
			return "0", true
		case "LITEGATE_UPSTREAM_CONNECT_TIMEOUT_MS":
			return "2000", true
		}
		return "", false
	}))
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	return New(db, keyring, cfg, log), db, keyring
}

func addCredential(t *testing.T, db *sqlite.DB, keyring *secret.Keyring, id, name, baseURL string,
	opt map[string]any, headers [][2]string) {
	t.Helper()
	enc, err := keyring.Encrypt("secret-key")
	if err != nil {
		t.Fatal(err)
	}
	cred := store.Credential{
		ID:        id,
		Name:      name,
		Protocol:  "openai",
		BaseURL:   baseURL,
		APIKeyEnc: &enc,
		Headers:   headers,
		Options:   map[string]any{"balance": opt},
		Enabled:   true,
		CreatedAt: 1,
		UpdatedAt: 1,
	}
	if err := db.CreateCredential(cred); err != nil {
		t.Fatal(err)
	}
}

func TestValidate(t *testing.T) {
	svc, _, _ := newTestService(t)
	cases := []struct {
		name string
		opt  map[string]any
		want bool
	}{
		{"deepseek", map[string]any{"kind": "deepseek"}, true},
		{"moonshot alert", map[string]any{"kind": "moonshot", "alert_below": float64(10)}, true},
		{"alert zero", map[string]any{"kind": "openrouter", "alert_below": float64(0)}, true},
		{"alert negative", map[string]any{"kind": "newapi", "alert_below": float64(-1)}, false},
		{"alert string", map[string]any{"kind": "newapi", "alert_below": "5"}, false},
		{"unknown kind", map[string]any{"kind": "other"}, false},
		{"kind not string", map[string]any{"kind": float64(1)}, false},
		{"missing kind", map[string]any{"alert_below": float64(1)}, false},
		{"extra key", map[string]any{"kind": "deepseek", "extra": true}, false},
		{"nil", nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := svc.Validate(tc.opt); got != tc.want {
				t.Fatalf("Validate(%v) = %v, want %v", tc.opt, got, tc.want)
			}
		})
	}
}

func TestSuggest(t *testing.T) {
	svc, _, _ := newTestService(t)
	cases := map[string]string{
		"https://api.deepseek.com":        "deepseek",
		"https://api.deepseek.com/v1":     "deepseek",
		"https://api.deepseek.com:443/v1": "deepseek",
		"https://api.moonshot.cn/v1":      "moonshot",
		"https://api.moonshot.ai/v1":      "moonshot",
		"https://openrouter.ai/api/v1":    "openrouter",
		"https://API.DeepSeek.com":        "deepseek",
		"https://example.com/v1":          "",
		"not a url":                       "",
		"":                                "",
	}
	for base, want := range cases {
		if got := svc.Suggest(base); got != want {
			t.Fatalf("Suggest(%q) = %q, want %q", base, got, want)
		}
	}
}

func TestParseBalance(t *testing.T) {
	cases := []struct {
		name     string
		kind     string
		body     string
		baseURL  string
		amount   float64
		currency string
		details  []Detail
	}{
		{
			name:     "deepseek non-zero first",
			kind:     "deepseek",
			body:     `{"balance_infos":[{"currency":"CNY","total_balance":"0"},{"currency":"USD","total_balance":"12.5"}]}`,
			amount:   12.5,
			currency: "USD",
			details:  []Detail{{Currency: "USD", Amount: 12.5}, {Currency: "CNY", Amount: 0}},
		},
		{
			name:     "moonshot cn",
			kind:     "moonshot",
			body:     `{"data":{"available_balance":"5.25"}}`,
			baseURL:  "https://api.moonshot.cn/v1",
			amount:   5.25,
			currency: "CNY",
			details:  []Detail{{Currency: "CNY", Amount: 5.25}},
		},
		{
			name:     "moonshot ai",
			kind:     "moonshot",
			body:     `{"data":{"available_balance":7}}`,
			baseURL:  "https://api.moonshot.ai/v1",
			amount:   7,
			currency: "USD",
			details:  []Detail{{Currency: "USD", Amount: 7}},
		},
		{
			name:     "openrouter",
			kind:     "openrouter",
			body:     `{"data":{"total_credits":10.5,"total_usage":4.25}}`,
			amount:   6.25,
			currency: "USD",
			details:  []Detail{{Currency: "USD", Amount: 6.25}},
		},
		{
			name:     "newapi",
			kind:     "newapi",
			body:     `{"data":{"total_available":"1000000"}}`,
			amount:   2,
			currency: "USD",
			details:  []Detail{{Currency: "USD", Amount: 2}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st, err := parseBalance(tc.kind, []byte(tc.body), tc.baseURL)
			if err != nil {
				t.Fatal(err)
			}
			if st.Amount == nil || *st.Amount != tc.amount {
				t.Fatalf("amount = %v, want %v", st.Amount, tc.amount)
			}
			if st.Currency == nil || *st.Currency != tc.currency {
				t.Fatalf("currency = %v, want %v", st.Currency, tc.currency)
			}
			if len(st.Details) != len(tc.details) {
				t.Fatalf("details = %+v", st.Details)
			}
			for i, want := range tc.details {
				if st.Details[i] != want {
					t.Fatalf("details[%d] = %+v, want %+v", i, st.Details[i], want)
				}
			}
		})
	}
}

func TestParseErrors(t *testing.T) {
	cases := []struct {
		name    string
		kind    string
		body    string
		baseURL string
		want    string
	}{
		{"invalid json", "deepseek", "{", "", "invalid JSON"},
		{"no entries", "deepseek", `{"balance_infos":[]}`, "", "no balance entries"},
		{"success false", "moonshot", `{"success":false,"message":"bad key"}`, "", "bad key"},
		{"error message", "openrouter", `{"error":{"message":"unauthorized"}}`, "", "unauthorized"},
		{"unexpected", "newapi", `{"data":{}}`, "", "unexpected response"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseBalance(tc.kind, []byte(tc.body), tc.baseURL)
			if err == nil || err.Error() != tc.want {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestRefreshAndStatus(t *testing.T) {
	var gotPath, gotAuth, gotExtra string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		gotExtra = r.Header.Get("x-extra")
		io.WriteString(w, `{"balance_infos":[{"currency":"CNY","total_balance":"0"},
			{"currency":"USD","total_balance":"9.5"}]}`)
	}))
	defer srv.Close()

	svc, db, keyring := newTestService(t)
	addCredential(t, db, keyring, "cred-1", "DeepSeek", srv.URL,
		map[string]any{"kind": "deepseek", "alert_below": float64(5)},
		[][2]string{{"x-extra", "yes"}})

	all := svc.All()
	if len(all) != 1 {
		t.Fatalf("All: %+v", all)
	}
	row := all[0]
	if row["amount"] != nil || row["currency"] != nil || row["fetched_at"] != nil ||
		row["checked_at"] != nil || row["error"] != nil {
		t.Fatalf("unqueried fields: %+v", row)
	}
	if details, ok := row["details"].([]Detail); !ok || len(details) != 0 {
		t.Fatalf("details: %+v", row["details"])
	}
	if row["kind"] != "deepseek" || row["alert_below"] != float64(5) || row["refreshing"] != false {
		t.Fatalf("row: %+v", row)
	}

	svc.Refresh(nil)

	if gotPath != "/user/balance" {
		t.Fatalf("path = %q", gotPath)
	}
	if gotAuth != "Bearer secret-key" || gotExtra != "yes" {
		t.Fatalf("headers: auth=%q extra=%q", gotAuth, gotExtra)
	}
	status, ok := svc.Status("cred-1")
	if !ok {
		t.Fatal("missing status")
	}
	if status["amount"] != 9.5 || status["currency"] != "USD" || status["error"] != nil {
		t.Fatalf("status: %+v", status)
	}
	details, ok := status["details"].([]Detail)
	if !ok || len(details) != 2 || details[0].Currency != "USD" || details[1].Currency != "CNY" {
		t.Fatalf("details: %+v", status["details"])
	}
	if status["fetched_at"] == nil || status["checked_at"] == nil {
		t.Fatalf("timestamps: %+v", status)
	}
}

func TestEmptyAndRecoveredCallbacks(t *testing.T) {
	zero := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"balance_infos":[{"currency":"USD","total_balance":"0"}]}`)
	}))
	defer zero.Close()
	positive := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"balance_infos":[{"currency":"USD","total_balance":"3"}]}`)
	}))
	defer positive.Close()

	svc, db, keyring := newTestService(t)
	addCredential(t, db, keyring, "empty", "Empty", zero.URL,
		map[string]any{"kind": "deepseek"}, nil)
	addCredential(t, db, keyring, "full", "Full", positive.URL,
		map[string]any{"kind": "deepseek"}, nil)

	var mu sync.Mutex
	var empty, recovered []string
	svc.OnEmpty(func(id string) {
		mu.Lock()
		empty = append(empty, id)
		mu.Unlock()
	})
	svc.OnRecovered(func(id string) {
		mu.Lock()
		recovered = append(recovered, id)
		mu.Unlock()
	})

	svc.Refresh(nil)

	mu.Lock()
	defer mu.Unlock()
	if len(empty) != 1 || empty[0] != "empty" {
		t.Fatalf("empty callbacks: %v", empty)
	}
	if len(recovered) != 1 || recovered[0] != "full" {
		t.Fatalf("recovered callbacks: %v", recovered)
	}
}

func TestBalanceURL(t *testing.T) {
	cases := map[string]string{
		"deepseek":   "https://example.com:8443/user/balance",
		"moonshot":   "https://example.com:8443/v1/users/me/balance",
		"newapi":     "https://example.com:8443/api/usage/token",
		"openrouter": "https://openrouter.ai/api/v1/credits",
	}
	for kind, want := range cases {
		got, err := balanceURL(kind, "https://example.com:8443/v1")
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Fatalf("%s url = %q, want %q", kind, got, want)
		}
	}
	if _, err := balanceURL("deepseek", ""); err == nil {
		t.Fatal("expected error for empty base URL")
	}
}

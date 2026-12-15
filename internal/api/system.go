package api

import (
	"crypto/sha256"
	"crypto/subtle"
	"net"
	"net/http"
	"strings"

	"github.com/husanpao/llmgate/internal/api/openapi"
	"github.com/husanpao/llmgate/internal/auth"
)

// Login implements POST /api/auth/login.
func (a *API) Login(w http.ResponseWriter, r *http.Request) {
	body, ok := a.readJSON(w, r)
	if !ok {
		return
	}
	username, uOK := body["username"].(string)
	password, pOK := body["password"].(string)
	if !uOK || !pOK {
		writeError(w, http.StatusUnauthorized, "invalid_credentials", "Invalid username or password")
		return
	}
	token, user, err := a.auth.Login(username, password, clientIP(r))
	if err != nil {
		// Brute-force alert: fired once the per-user/IP cooldown begins
		// (lg_login_guard → lg_alert:login_brute_force/3).
		if a.alerts != nil {
			ip := clientIP(r)
			if n := a.auth.Guard().Count(username, ip); n >= 3 {
				a.alerts.LoginFailure(username, ip, n)
			}
		}
		a.fail(w, err)
		return
	}
	ttlSeconds := int(a.cfg.Int("session_ttl_ms") / 1000)
	http.SetCookie(w, &http.Cookie{
		Name:     "lg_session",
		Value:    token,
		Path:     "/",
		MaxAge:   ttlSeconds,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"user":  auth.UserToMap(user),
		"token": token,
	})
}

// Logout implements POST /api/auth/logout.
func (a *API) Logout(w http.ResponseWriter, r *http.Request) {
	_ = a.auth.Logout(sessionToken(r))
	http.SetCookie(w, &http.Cookie{
		Name:   "lg_session",
		Value:  "",
		Path:   "/",
		MaxAge: -1,
	})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// Me implements GET /api/auth/me.
func (a *API) Me(w http.ResponseWriter, r *http.Request) {
	user, _ := UserFrom(r.Context())
	out := auth.UserToMap(user)
	out["auth_enabled"] = a.cfg.Bool("console_auth")
	out["insecure_exposed"] = insecureExposed(a.cfg.Bool("console_auth"), a.cfg.Str("http_bind"))
	writeJSON(w, http.StatusOK, out)
}

// ChangePassword implements PUT /api/auth/password.
func (a *API) ChangePassword(w http.ResponseWriter, r *http.Request) {
	user, _ := UserFrom(r.Context())
	if user.ID == auth.LocalAdminID {
		badRequest(w, "Console login is disabled")
		return
	}
	body, ok := a.readJSON(w, r)
	if !ok {
		return
	}
	params := map[string]any{}
	if v, ok := body["password"]; ok {
		params["password"] = v
	}
	updated, err := a.auth.UpdateUser(user.ID, params)
	if err != nil {
		a.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, auth.UserToMap(updated))
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// insecureExposed mirrors lg_api:insecure_exposed/0: the console is reachable
// without login from a non-loopback address.
func insecureExposed(consoleAuth bool, bind string) bool {
	return !consoleAuth && !loopbackHost(bind)
}

func loopbackHost(bind string) bool {
	ip := net.ParseIP(strings.TrimSpace(bind))
	if ip == nil {
		return false
	}
	return ip.IsLoopback()
}

// Version implements GET /api/version.
func (a *API) Version(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(a.versionBody)
}

// OpenAPIDoc implements GET /api/openapi.json (no login required).
func (a *API) OpenAPIDoc(w http.ResponseWriter, r *http.Request) {
	doc := openapi.Doc(lang(r))
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Vary", "Accept-Language")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(doc)
}

// lang picks the interface language: ?lang= first, then the first
// Accept-Language entry; anything not starting with "en" is Chinese.
func lang(r *http.Request) string {
	if v := strings.TrimSpace(r.URL.Query().Get("lang")); v != "" {
		return parseLang(v)
	}
	return parseLang(r.Header.Get("Accept-Language"))
}

func parseLang(v string) string {
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(v)), "en") {
		return "en"
	}
	return "zh"
}

// Health implements GET /health.
//
// A store write failure is reported as degraded but keeps the 200 status: the
// gateway still proxies requests, only logs and usage may be lost.
func (a *API) Health(w http.ResponseWriter, _ *http.Request) {
	if err := a.db.Ping(); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"status": "unavailable"})
		return
	}
	if a.logs != nil {
		if store, degraded := a.logs.Health(); degraded {
			writeJSON(w, http.StatusOK, map[string]any{"status": "degraded", "store": store})
			return
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(a.healthBody)
}

// Metrics implements GET /metrics (Prometheus text format). When metrics_token
// is set the caller must present it as a bearer token; the comparison hashes both
// sides so it is length independent.
func (a *API) Metrics(w http.ResponseWriter, r *http.Request) {
	token := a.cfg.Str("metrics_token")
	if token != "" && !bearerEqual(r, token) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte("unauthorized\n"))
		return
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	if err := a.metrics.Render(w); err != nil {
		a.log.Warn("rendering metrics failed", "error", err)
	}
}

func bearerEqual(r *http.Request, token string) bool {
	header := r.Header.Get("Authorization")
	if !strings.HasPrefix(header, "Bearer ") {
		return false
	}
	given := strings.TrimPrefix(header, "Bearer ")
	want := sha256.Sum256([]byte(token))
	got := sha256.Sum256([]byte(given))
	return subtle.ConstantTimeCompare(got[:], want[:]) == 1
}

// V1NotImplemented answers proxied endpoints in the client protocol's error
// envelope until the gateway pipeline lands.
func (a *API) V1NotImplemented(w http.ResponseWriter, r *http.Request) {
	message := "Endpoint not implemented yet: " + r.Method + " " + r.URL.Path
	if strings.HasPrefix(r.URL.Path, "/v1/messages") {
		writeJSON(w, http.StatusNotImplemented, map[string]any{
			"type": "error",
			"error": map[string]any{
				"type":    "api_error",
				"message": message,
			},
		})
		return
	}
	writeJSON(w, http.StatusNotImplemented, map[string]any{
		"error": map[string]any{
			"message": message,
			"type":    "api_error",
			"param":   nil,
			"code":    "not_implemented",
		},
	})
}

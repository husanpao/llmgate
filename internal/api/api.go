// Package api implements the console management API under /api.
//
// Authentication mirrors the Erlang implementation: when console_auth is false
// every caller is the local administrator; otherwise a session token is read
// from the lg_session cookie or an "Authorization: Bearer lgs-..." header.
package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/husanpao/llmgate/internal/alerts"
	"github.com/husanpao/llmgate/internal/api/openapi"
	"github.com/husanpao/llmgate/internal/auth"
	"github.com/husanpao/llmgate/internal/backup"
	"github.com/husanpao/llmgate/internal/balance"
	"github.com/husanpao/llmgate/internal/caps"
	"github.com/husanpao/llmgate/internal/catalog"
	"github.com/husanpao/llmgate/internal/config"
	"github.com/husanpao/llmgate/internal/config/exchange"
	"github.com/husanpao/llmgate/internal/credential"
	"github.com/husanpao/llmgate/internal/dashboard"
	"github.com/husanpao/llmgate/internal/health"
	"github.com/husanpao/llmgate/internal/limits"
	"github.com/husanpao/llmgate/internal/live"
	"github.com/husanpao/llmgate/internal/middleware"
	"github.com/husanpao/llmgate/internal/obs/metrics"
	"github.com/husanpao/llmgate/internal/plans"
	"github.com/husanpao/llmgate/internal/redact"
	"github.com/husanpao/llmgate/internal/routeadmin"
	"github.com/husanpao/llmgate/internal/routing"
	"github.com/husanpao/llmgate/internal/store"
	"github.com/husanpao/llmgate/internal/store/logs"
	"github.com/husanpao/llmgate/internal/store/sqlite"
)

// Options configures the API.
type Options struct {
	Config      *config.Resolver
	Store       *sqlite.DB
	Auth        *auth.Service
	Logs        *logs.Writer
	Exchange    *exchange.Exchange
	Routes      *routeadmin.Service
	Credentials *credential.Service
	Metrics     *metrics.Registry
	Limits      *limits.Service
	Catalog     *catalog.Service
	Plans       *plans.Service
	Balance     *balance.Service
	Live        *live.Hub
	Dashboard   *dashboard.Hub
	Caps        *caps.Service
	Health      *health.Service
	Alerts      *alerts.Service
	Backups     *backup.Service
	Middleware  *middleware.Service
	Redact      *redact.Service
	RoutesTable *routing.Table
	Version     string
	Commit      string
	Logger      *slog.Logger
}

// API serves the management endpoints.
type API struct {
	cfg         *config.Resolver
	db          *sqlite.DB
	auth        *auth.Service
	logs        *logs.Writer
	exchange    *exchange.Exchange
	routes      *routeadmin.Service
	credentials *credential.Service
	metrics     *metrics.Registry
	limits      *limits.Service
	catalog     *catalog.Service
	plans       *plans.Service
	balance     *balance.Service
	live        *live.Hub
	dashboard   *dashboard.Hub
	caps        *caps.Service
	health      *health.Service
	alerts      *alerts.Service
	backups     *backup.Service
	middleware  *middleware.Service
	redact      *redact.Service
	routesTable *routing.Table
	version     string
	commit      string
	log         *slog.Logger

	// documented maps "METHOD segment-count" to path templates so the
	// not-implemented check never scans the whole document per request.
	documented map[string][]string
	// versionBody and healthBody are marshalled once: these endpoints are hit
	// by health checks and the console shell on every page load.
	versionBody []byte
	healthBody  []byte
}

// New builds the API.
func New(opts Options) *API {
	log := opts.Logger
	if log == nil {
		log = slog.Default()
	}
	versionBody, err := json.Marshal(struct {
		Version string `json:"version"`
		Commit  string `json:"commit"`
	}{Version: opts.Version, Commit: opts.Commit})
	if err != nil {
		versionBody = []byte(`{"version":"unknown","commit":"dev"}`)
	}
	reg := opts.Metrics
	if reg == nil {
		reg = metrics.Default
	}
	return &API{
		cfg:         opts.Config,
		db:          opts.Store,
		auth:        opts.Auth,
		logs:        opts.Logs,
		exchange:    opts.Exchange,
		routes:      opts.Routes,
		credentials: opts.Credentials,
		metrics:     reg,
		limits:      opts.Limits,
		catalog:     opts.Catalog,
		plans:       opts.Plans,
		balance:     opts.Balance,
		live:        opts.Live,
		dashboard:   opts.Dashboard,
		caps:        opts.Caps,
		health:      opts.Health,
		alerts:      opts.Alerts,
		backups:     opts.Backups,
		middleware:  opts.Middleware,
		redact:      opts.Redact,
		routesTable: opts.RoutesTable,
		version:     opts.Version,
		commit:      opts.Commit,
		log:         log,
		documented:  documentedIndex(),
		versionBody: versionBody,
		healthBody:  []byte(`{"status":"ok"}`),
	}
}

type ctxKey int

const userCtxKey ctxKey = iota

// UserFrom returns the authenticated console user.
func UserFrom(ctx context.Context) (store.User, bool) {
	u, ok := ctx.Value(userCtxKey).(store.User)
	return u, ok
}

// Authenticate resolves the console identity. It writes the error response and
// returns ok=false when no valid session is present.
func (a *API) Authenticate(w http.ResponseWriter, r *http.Request) (store.User, bool) {
	if !a.cfg.Bool("console_auth") {
		return auth.LocalAdmin(), true
	}
	token := sessionToken(r)
	if token == "" {
		writeError(w, http.StatusUnauthorized, "unauthorized", "Login required")
		return store.User{}, false
	}
	u, err := a.auth.Session(token)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "Session expired")
		return store.User{}, false
	}
	return u, true
}

// Middleware authenticates the caller, enforces the path permission list and
// stores the user in the request context.
func (a *API) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, ok := a.Authenticate(w, r)
		if !ok {
			return
		}
		if !authorized(u, r.URL.Path) {
			writeError(w, http.StatusForbidden, "forbidden", "Admin only")
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), userCtxKey, u)))
	})
}

// PlaygroundAdmin resolves the console admin behind a playground request
// without writing a response (lg_api:console_admin/1). status is non-zero on
// failure and carries the message to render.
func (a *API) PlaygroundAdmin(r *http.Request) (store.User, int, string) {
	if !a.cfg.Bool("console_auth") {
		return auth.LocalAdmin(), 0, ""
	}
	token := sessionToken(r)
	if token == "" {
		return store.User{}, http.StatusUnauthorized, "Login required"
	}
	u, err := a.auth.Session(token)
	if err != nil {
		return store.User{}, http.StatusUnauthorized, "Session expired"
	}
	if u.Role != "admin" {
		return store.User{}, http.StatusForbidden, "Admin only"
	}
	return u, 0, ""
}

// authorized mirrors lg_api:authorized/2: admins may call anything, users are
// limited to their own console resources.
func authorized(u store.User, path string) bool {
	if u.Role == "admin" {
		return true
	}
	rest := strings.TrimPrefix(path, "/api/")
	first := rest
	if i := strings.IndexByte(rest, '/'); i >= 0 {
		first = rest[:i]
	}
	switch first {
	case "auth", "keys", "logs", "sessions", "usage", "overview", "dashboard":
		return true
	}
	return false
}

func sessionToken(r *http.Request) string {
	if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer lgs-") {
		return strings.TrimPrefix(h, "Bearer ")
	}
	if c, err := r.Cookie("lg_session"); err == nil && c.Value != "" {
		return c.Value
	}
	return ""
}

// readJSON decodes a JSON object body, bounded by max_body_bytes.
func (a *API) readJSON(w http.ResponseWriter, r *http.Request) (map[string]any, bool) {
	limit := a.cfg.Int("max_body_bytes")
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "Invalid JSON body")
		return nil, false
	}
	dec := json.NewDecoder(strings.NewReader(string(body)))
	dec.UseNumber()
	var out any
	if err := dec.Decode(&out); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "Invalid JSON body")
		return nil, false
	}
	obj, ok := out.(map[string]any)
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid_request", "Invalid JSON body")
		return nil, false
	}
	return obj, true
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	buf := jsonBufPool.Get().(*bytes.Buffer)
	buf.Reset()
	defer jsonBufPool.Put(buf)
	enc := json.NewEncoder(buf)
	// The reference encoder emits <, > and & literally; escaping them would make
	// log payloads differ byte for byte.
	enc.SetEscapeHTML(false)
	if err := enc.Encode(body); err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":{"code":"internal_error","message":"Internal server error"}}`))
		return
	}
	data := bytes.TrimRight(buf.Bytes(), "\n")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(data)
}

var jsonBufPool = sync.Pool{New: func() any { return new(bytes.Buffer) }}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]any{
		"error": map[string]any{"code": code, "message": message},
	})
}

// fail maps an auth error to the console error envelope.
func (a *API) fail(w http.ResponseWriter, err error) {
	if e, ok := auth.AsError(err); ok {
		switch e.Kind {
		case auth.KindNotFound:
			writeError(w, http.StatusNotFound, "not_found", "Not found")
		case auth.KindBadCreds:
			writeError(w, http.StatusUnauthorized, "invalid_credentials", "Invalid username or password")
		case auth.KindRateLimit:
			w.Header().Set("Retry-After", itoa(e.RetryAfter))
			writeError(w, http.StatusTooManyRequests, "rate_limited",
				"Too many attempts; retry after "+itoa(e.RetryAfter)+" seconds")
		default:
			writeError(w, http.StatusBadRequest, "invalid_request", describe(e))
		}
		return
	}
	a.log.Error("api request failed", "error", err)
	writeError(w, http.StatusInternalServerError, "internal_error", "Internal server error")
}

func describe(e *auth.Error) string {
	switch e.Kind {
	case auth.KindMissing:
		return "Missing field: " + e.Field
	case auth.KindInvalid:
		return "Invalid field: " + e.Field
	case auth.KindExists:
		return "Already exists"
	default:
		return e.Error()
	}
}

func badRequest(w http.ResponseWriter, message string) {
	writeError(w, http.StatusBadRequest, "invalid_request", message)
}

// internal logs an unexpected failure and answers with the generic envelope.
func (a *API) internal(w http.ResponseWriter, err error) {
	a.log.Error("api request failed", "error", err)
	writeError(w, http.StatusInternalServerError, "internal_error", "Internal server error")
}

// nowMS is the millisecond clock the API reports.
func nowMS() int64 { return time.Now().UnixMilli() }

func notFound(w http.ResponseWriter) {
	writeError(w, http.StatusNotFound, "not_found", "Not found")
}

// NotImplemented answers documented endpoints that later milestones implement.
func (a *API) NotImplemented(w http.ResponseWriter, r *http.Request) {
	if a.isDocumented(r.Method, r.URL.Path) {
		writeError(w, http.StatusNotImplemented, "not_implemented",
			"Endpoint not implemented yet: "+r.Method+" "+r.URL.Path)
		return
	}
	notFound(w)
}

func documentedIndex() map[string][]string {
	index := map[string][]string{}
	for pattern := range openapi.Endpoints() {
		method, path, ok := strings.Cut(pattern, " ")
		if !ok {
			continue
		}
		segments := len(strings.Split(strings.Trim(path, "/"), "/"))
		key := method + " " + itoa(segments)
		index[key] = append(index[key], path)
	}
	return index
}

func (a *API) isDocumented(method, path string) bool {
	segments := len(strings.Split(strings.Trim(path, "/"), "/"))
	for _, pattern := range a.documented[method+" "+itoa(segments)] {
		if matchPath(pattern, path) {
			return true
		}
	}
	return false
}

func matchPath(pattern, path string) bool {
	ps := strings.Split(strings.Trim(pattern, "/"), "/")
	as := strings.Split(strings.Trim(path, "/"), "/")
	if len(ps) != len(as) {
		return false
	}
	for i := range ps {
		if strings.HasPrefix(ps[i], "{") && strings.HasSuffix(ps[i], "}") {
			if as[i] == "" {
				return false
			}
			continue
		}
		if ps[i] != as[i] {
			return false
		}
	}
	return true
}

// Fallback handles requests that matched no registered route. Requests under
// /api still go through authentication and the permission list, exactly like the
// dispatcher, so a missing endpoint never bypasses the 401/403 checks.
func (a *API) Fallback(w http.ResponseWriter, r *http.Request) {
	if !strings.HasPrefix(r.URL.Path, "/api") {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte("Not Found"))
		return
	}
	u, ok := a.Authenticate(w, r)
	if !ok {
		return
	}
	if !authorized(u, r.URL.Path) {
		writeError(w, http.StatusForbidden, "forbidden", "Admin only")
		return
	}
	a.NotImplemented(w, r)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

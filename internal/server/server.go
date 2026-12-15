// Package server wires the HTTP surface: console API, gateway stubs, health
// checks and the static console.
package server

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"golang.org/x/net/netutil"

	"github.com/husanpao/llmgate/internal/admit"
	"github.com/husanpao/llmgate/internal/api"
	"github.com/husanpao/llmgate/internal/auth"
	"github.com/husanpao/llmgate/internal/balance"
	"github.com/husanpao/llmgate/internal/caps"
	"github.com/husanpao/llmgate/internal/catalog"
	"github.com/husanpao/llmgate/internal/config"
	"github.com/husanpao/llmgate/internal/config/exchange"
	"github.com/husanpao/llmgate/internal/credential"
	"github.com/husanpao/llmgate/internal/flowgateway"
	"github.com/husanpao/llmgate/internal/gateway"
	"github.com/husanpao/llmgate/internal/limits"
	"github.com/husanpao/llmgate/internal/live"
	"github.com/husanpao/llmgate/internal/obs/metrics"
	"github.com/husanpao/llmgate/internal/plans"
	"github.com/husanpao/llmgate/internal/platform/secret"
	"github.com/husanpao/llmgate/internal/routeadmin"
	"github.com/husanpao/llmgate/internal/routing"
	"github.com/husanpao/llmgate/internal/store/logs"
	"github.com/husanpao/llmgate/internal/store/sqlite"
	"github.com/husanpao/llmgate/internal/webui"
)

// Options are the server dependencies.
type Options struct {
	Config      *config.Resolver
	Store       *sqlite.DB
	Auth        *auth.Service
	Logs        *logs.Writer
	Exchange    *exchange.Exchange
	Routes      *routeadmin.Service
	Credentials *credential.Service
	Keyring     *secret.Keyring
	Limits      *limits.Service
	Catalog     *catalog.Service
	Plans       *plans.Service
	Balance     *balance.Service
	Live        *live.Hub
	Metrics     *metrics.Registry
	Version     string
	Commit      string
	Logger      *slog.Logger
}

// Server owns the listeners.
type Server struct {
	cfg  *config.Resolver
	log  *slog.Logger
	main *http.Server
	tls  *http.Server

	clearLn net.Listener
	tlsLn   net.Listener
}

// New validates the listen configuration and prepares the servers.
func New(opts Options) (*Server, error) {
	log := opts.Logger
	if log == nil {
		log = slog.Default()
	}
	handler := router(opts, log)

	s := &Server{
		cfg: opts.Config,
		log: log,
	}
	// idle_timeout must stay above the upstream timeout: a non-streaming
	// request keeps the connection quiet while waiting for the upstream.
	idle := time.Duration(opts.Config.Int("upstream_timeout_ms")+60000) * time.Millisecond
	s.main = &http.Server{
		Handler:           handler,
		IdleTimeout:       idle,
		ReadHeaderTimeout: 30 * time.Second,
	}
	s.tls = &http.Server{
		Handler:           handler,
		IdleTimeout:       idle,
		ReadHeaderTimeout: 30 * time.Second,
	}
	return s, nil
}

// Router exposes the HTTP handler (tests).
func Router(opts Options) http.Handler {
	log := opts.Logger
	if log == nil {
		log = slog.Default()
	}
	return router(opts, log)
}

func router(opts Options, log *slog.Logger) http.Handler {
	// The gateway reads routes and credentials from an in-memory snapshot; the
	// management API invalidates it after every write.
	routingTable := routing.NewTable(opts.Store)
	if opts.Routes != nil {
		opts.Routes.SetOnChange(routingTable.Invalidate)
	}
	if opts.Credentials != nil {
		opts.Credentials.SetOnChange(routingTable.Invalidate)
	}
	if opts.Plans != nil {
		routingTable.SetPlanState(func(credID string) (string, *int64) {
			state := opts.Plans.State(credID)
			return state.Kind, state.ResetAt
		})
	}
	if opts.Live != nil {
		opts.Live.SetTargets(routingTable.Candidates)
	}
	var capsSvc *caps.Service
	if opts.Catalog != nil {
		capsSvc = caps.New(routingTable, opts.Catalog)
	}

	// Flow control: budgets / limits / concurrency / outbound rate. Providers are
	// optional (nothing configured = unlimited, like lg_db not_found), and the
	// console budget view reads the same spend counters the engine enforces.
	var quota admit.QuotaProvider = admit.QuotaFunc(func(string) (admit.QuotaState, error) {
		return admit.QuotaState{Kind: admit.QuotaNormal}, nil
	})
	if opts.Plans != nil {
		quota = admit.QuotaFunc(func(credID string) (admit.QuotaState, error) {
			state := opts.Plans.State(credID)
			switch state.Kind {
			case "exhausted":
				if state.ResetAt != nil {
					return admit.QuotaState{Kind: admit.QuotaExhausted, ResetsAtMS: *state.ResetAt}, nil
				}
				return admit.QuotaState{Kind: admit.QuotaExhausted}, nil
			case "reserve":
				return admit.QuotaState{Kind: admit.QuotaReserve}, nil
			default:
				return admit.QuotaState{Kind: admit.QuotaNormal}, nil
			}
		})
	}
	admitOpts := admit.Options{
		Quota:      quota,
		QueueLimit: int(opts.Config.Int("queue_limit")),
		QueueWait:  time.Duration(opts.Config.Int("queue_wait_ms")) * time.Millisecond,
	}
	if opts.Limits != nil {
		admitOpts.Limits = opts.Limits
		admitOpts.Budgets = opts.Limits
		admitOpts.Spends = opts.Limits
	}
	admitter := flowgateway.New(flowgateway.Options{
		Admit:   admitOpts,
		Metrics: opts.Metrics,
		Logger:  log,
	})

	a := api.New(api.Options{
		Config:      opts.Config,
		Store:       opts.Store,
		Auth:        opts.Auth,
		Logs:        opts.Logs,
		Exchange:    opts.Exchange,
		Routes:      opts.Routes,
		Credentials: opts.Credentials,
		Metrics:     opts.Metrics,
		Limits:      opts.Limits,
		Catalog:     opts.Catalog,
		Plans:       opts.Plans,
		Balance:     opts.Balance,
		Live:        opts.Live,
		Caps:        capsSvc,
		Version:     opts.Version,
		Commit:      opts.Commit,
		Logger:      log,
	})
	console := webui.Handler()

	gw := gateway.New(gateway.Deps{
		Config:   opts.Config,
		Auth:     opts.Auth,
		Keyring:  opts.Keyring,
		Routes:   routingTable,
		Logs:     opts.Logs,
		Metrics:  opts.Metrics,
		Logger:   log,
		Admitter: admitter,
		Catalog:  opts.Catalog,
		Limits:   opts.Limits,
		Plans:    opts.Plans,
		Balance:  opts.Balance,
		Live:     opts.Live,
	})

	r := chi.NewRouter()
	r.Use(recoverer(log), accessLog(log))
	r.NotFound(a.Fallback)
	r.MethodNotAllowed(a.Fallback)

	r.HandleFunc("/health", a.Health)
	r.HandleFunc("/metrics", a.Metrics)
	r.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", "/console/")
		w.WriteHeader(http.StatusFound)
	})
	r.Handle("/console", console)
	r.Handle("/console/*", console)

	r.Get("/api/version", a.Version)
	r.Get("/api/openapi.json", a.OpenAPIDoc)
	r.Post("/api/auth/login", a.Login)
	r.Post("/api/auth/logout", a.Logout)
	r.Group(func(r chi.Router) {
		r.Use(a.Middleware)
		r.Get("/api/auth/me", a.Me)
		r.Put("/api/auth/password", a.ChangePassword)
		r.Get("/api/users", a.ListUsers)
		r.Post("/api/users", a.CreateUser)
		r.Put("/api/users/{id}", a.UpdateUser)
		r.Delete("/api/users/{id}", a.DeleteUser)
		r.Get("/api/keys", a.ListKeys)
		r.Post("/api/keys", a.CreateKey)
		r.Put("/api/keys/{id}", a.UpdateKey)
		r.Delete("/api/keys/{id}", a.DeleteKey)
		r.Get("/api/routes", a.ListRoutes)
		r.Post("/api/routes", a.CreateRoute)
		r.Get("/api/routes/{name}", a.GetRoute)
		r.Get("/api/routes/{name}/capabilities", a.RouteCapabilities)
		r.Put("/api/routes/{name}", a.UpdateRoute)
		r.Delete("/api/routes/{name}", a.DeleteRoute)
		r.Get("/api/credentials", a.ListCredentials)
		r.Post("/api/credentials", a.CreateCredential)
		r.Post("/api/credentials/from-provider", a.CredentialFromProvider)
		r.Get("/api/credentials/{id}", a.GetCredential)
		r.Put("/api/credentials/{id}", a.UpdateCredential)
		r.Delete("/api/credentials/{id}", a.DeleteCredential)
		r.Get("/api/settings", a.Settings)
		r.Put("/api/settings/{key}", a.UpdateSetting)
		r.Get("/api/logs", a.ListLogs)
		r.Get("/api/logs/{id}", a.GetLog)
		r.Get("/api/sessions", a.ListSessions)
		r.Get("/api/sessions/{id}", a.GetSession)
		r.Get("/api/usage", a.Usage)
		r.Get("/api/overview", a.Overview)
		r.Get("/api/store", a.StoreStatus)
		r.Post("/api/store/cleanup", a.StoreCleanup)
		r.Get("/api/limits", a.Limits)
		r.Put("/api/limits", a.SetLimit)
		r.Get("/api/budgets", a.Budgets)
		r.Put("/api/budgets", a.SetBudget)
		r.Get("/api/catalog/providers", a.CatalogProviders)
		r.Get("/api/catalog/models", a.CatalogModels)
		r.Get("/api/catalog/models/{provider}/{model}", a.CatalogModel)
		r.Put("/api/catalog/models/{provider}/{model}", a.PutCatalogModel)
		r.Delete("/api/catalog/models/{provider}/{model}", a.DeleteCatalogModel)
		r.Get("/api/catalog/sync", a.CatalogSyncStatus)
		r.Post("/api/catalog/sync", a.CatalogSync)
		r.Post("/api/catalog/import", a.CatalogImport)
		r.Get("/api/plans", a.Plans)
		r.Post("/api/plans/refresh", a.PlansRefresh)
		r.Get("/api/balances", a.Balances)
		r.Post("/api/balances/refresh", a.BalancesRefresh)
		r.Get("/api/live/state", a.LiveState)
		r.Get("/api/live/stream", a.LiveStream)
		r.Post("/api/config/export", a.ConfigExport)
		r.Post("/api/config/import", a.ConfigImport)
		r.HandleFunc("/api/*", a.NotImplemented)
	})

	r.HandleFunc("/v1/chat/completions", gw.ChatCompletions)
	r.HandleFunc("/v1/messages", gw.Messages)
	r.HandleFunc("/v1/responses", gw.Responses)
	r.HandleFunc("/v1/models", gw.Models)
	r.HandleFunc("/v1", a.V1NotImplemented)
	r.HandleFunc("/v1/*", a.V1NotImplemented)
	return r
}

// Run listens and blocks until ctx is cancelled, then drains in-flight
// requests for at most shutdown_drain_ms.
func (s *Server) Run(ctx context.Context) error {
	bind := s.cfg.Str("http_bind")
	ip := net.ParseIP(strings.TrimSpace(bind))
	if ip == nil {
		return fmt.Errorf("invalid config http_bind: %q", bind)
	}
	if err := checkBindSecurity(ip, s.cfg.Bool("console_auth"), s.cfg.Bool("allow_insecure_bind")); err != nil {
		return err
	}
	port := s.cfg.Int("http_port")
	ln, err := net.Listen("tcp", net.JoinHostPort(bind, fmt.Sprint(port)))
	if err != nil {
		return fmt.Errorf("listen on %s:%d: %w", bind, port, err)
	}
	s.clearLn = netutil.LimitListener(ln, int(s.cfg.Int("http_max_connections")))
	s.log.Info("LiteGate listening", "bind", bind, "port", port)

	errCh := make(chan error, 2)
	go func() {
		if err := s.main.Serve(s.clearLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	if s.cfg.Bool("tls_enabled") {
		if err := s.startTLS(bind); err != nil {
			return err
		}
		go func() {
			if err := s.tls.ServeTLS(s.tlsLn, "", ""); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errCh <- err
			}
		}()
	}

	select {
	case <-ctx.Done():
		drain := time.Duration(s.cfg.Int("shutdown_drain_ms")) * time.Millisecond
		s.log.Info("draining HTTP listeners", "wait_ms", drain.Milliseconds())
		shutdownCtx, cancel := context.WithTimeout(context.Background(), drain)
		defer cancel()
		if err := s.main.Shutdown(shutdownCtx); err != nil {
			s.log.Warn("HTTP drain timed out", "error", err)
		}
		if s.tlsLn != nil {
			_ = s.tls.Shutdown(shutdownCtx)
		}
		return nil
	case err := <-errCh:
		return err
	}
}

func (s *Server) startTLS(bind string) error {
	cert := s.cfg.Str("tls_cert_file")
	key := s.cfg.Str("tls_key_file")
	if cert == "" || key == "" {
		return errors.New("tls_cert_file and tls_key_file are required")
	}
	pair, err := tls.LoadX509KeyPair(cert, key)
	if err != nil {
		return fmt.Errorf("load TLS key pair: %w", err)
	}
	port := s.cfg.Int("tls_port")
	ln, err := net.Listen("tcp", net.JoinHostPort(bind, fmt.Sprint(port)))
	if err != nil {
		return fmt.Errorf("listen on TLS port %d: %w", port, err)
	}
	s.tlsLn = netutil.LimitListener(ln, int(s.cfg.Int("http_max_connections")))
	s.tls.TLSConfig = &tls.Config{Certificates: []tls.Certificate{pair}, MinVersion: tls.VersionTLS12}
	s.log.Info("LiteGate TLS listening", "bind", bind, "port", port)
	return nil
}

// checkBindSecurity refuses to expose the unauthenticated console on a
// non-loopback address unless explicitly allowed.
func checkBindSecurity(ip net.IP, consoleAuth, allowInsecure bool) error {
	if consoleAuth || ip.IsLoopback() {
		return nil
	}
	if allowInsecure {
		slog.Warn("console auth is disabled and HTTP is bound to a non-loopback address (allow_insecure_bind=true)")
		return nil
	}
	return fmt.Errorf("refusing to start: HTTP is bound to a non-loopback address (%s) but console_auth is disabled. "+
		"Either enable console_auth (set to true and create an admin user), bind to 127.0.0.1, "+
		"or explicitly set allow_insecure_bind=true to accept the risk", ip)
}

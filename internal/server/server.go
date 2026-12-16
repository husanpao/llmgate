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
	"github.com/husanpao/llmgate/internal/alerts"
	"github.com/husanpao/llmgate/internal/api"
	"github.com/husanpao/llmgate/internal/auth"
	"github.com/husanpao/llmgate/internal/backup"
	"github.com/husanpao/llmgate/internal/balance"
	"github.com/husanpao/llmgate/internal/caps"
	"github.com/husanpao/llmgate/internal/catalog"
	"github.com/husanpao/llmgate/internal/config"
	"github.com/husanpao/llmgate/internal/config/exchange"
	"github.com/husanpao/llmgate/internal/credential"
	"github.com/husanpao/llmgate/internal/dashboard"
	"github.com/husanpao/llmgate/internal/flowgateway"
	"github.com/husanpao/llmgate/internal/gateway"
	"github.com/husanpao/llmgate/internal/health"
	"github.com/husanpao/llmgate/internal/limits"
	"github.com/husanpao/llmgate/internal/live"
	"github.com/husanpao/llmgate/internal/middleware"
	"github.com/husanpao/llmgate/internal/obs/metrics"
	"github.com/husanpao/llmgate/internal/obs/otlp"
	"github.com/husanpao/llmgate/internal/plans"
	"github.com/husanpao/llmgate/internal/platform/secret"
	"github.com/husanpao/llmgate/internal/redact"
	"github.com/husanpao/llmgate/internal/routeadmin"
	"github.com/husanpao/llmgate/internal/routing"
	"github.com/husanpao/llmgate/internal/store"
	"github.com/husanpao/llmgate/internal/store/cache"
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
	OTLP        *otlp.Exporter
	Version     string
	Commit      string
	Logger      *slog.Logger
	// Dashboard optionally injects the in-memory dashboard hub (tests); when
	// nil the server builds one from Logs and Health.
	Dashboard *dashboard.Hub
}

// Server owns the listeners.
type Server struct {
	cfg  *config.Resolver
	log  *slog.Logger
	logs *logs.Writer
	main *http.Server
	tls  *http.Server
	dash *dashboard.Hub

	clearLn net.Listener
	tlsLn   net.Listener
}

// New validates the listen configuration and prepares the servers.
func New(opts Options) (*Server, error) {
	log := opts.Logger
	if log == nil {
		log = slog.Default()
	}
	handler, dash := router(opts, log)

	s := &Server{
		cfg:  opts.Config,
		log:  log,
		logs: opts.Logs,
		dash: dash,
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
	handler, _ := router(opts, log)
	return handler
}

func router(opts Options, log *slog.Logger) (http.Handler, *dashboard.Hub) {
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
	limiter := admitter.Limiter()

	// Session affinity usability (lg_affinity:usable/2): a sticky target is
	// skipped while its plan window is full or its concurrency queue is backed up.
	routingTable.SetAffinityUsable(func(c routing.Candidate) string {
		if opts.Plans != nil && opts.Plans.WindowFull(c.Credential.ID) {
			return "plan_window_full"
		}
		max := int(optionInt(c.Credential.Options, "max_concurrency"))
		if max > 0 && limiter.Inflight(c.Credential.ID) >= max && limiter.Queued(c.Credential.ID) > 0 {
			return "concurrency_full"
		}
		return ""
	})
	// The live target rows show per-target concurrency and how many requests are
	// answering there (lg_live:targets/2).
	if opts.Live != nil {
		routingTable.SetLiveStats(func(credID, model string) (int, int, int) {
			return limiter.Inflight(credID), limiter.Queued(credID), opts.Live.Answering(credID, model)
		})
	}

	alertsSvc := alerts.New(opts.Store, opts.Keyring, log)
	if opts.Plans != nil {
		opts.Plans.OnStatus(func(credID, name string, windows []map[string]any) {
			alertsSvc.PlanStatus(credID, name, windows)
		})
	}
	if opts.Balance != nil {
		opts.Balance.OnStatus(func(credID, name string, amount float64, currency string, alertBelow float64) {
			alertsSvc.BalanceStatus(credID, name, amount, currency, alertBelow)
		})
	}
	if opts.Catalog != nil {
		opts.Catalog.OnSync(func(status map[string]any) {
			if status["status"] != "error" {
				return
			}
			msg, _ := status["error"].(string)
			at, _ := status["at"].(int64)
			alertsSvc.CatalogFailed(msg, at, status["source"])
		})
	}
	backupSvc := backup.New(backup.Options{
		Config: opts.Config, Store: opts.Store, Logger: log,
		Export: func(passphrase string) (map[string]any, error) {
			if opts.Exchange == nil {
				return nil, fmt.Errorf("exchange is not configured")
			}
			return opts.Exchange.Export(passphrase)
		},
	})
	middlewareSvc := middleware.New(opts.Store, opts.Config, log)
	redactSvc := redact.New(opts.Config)

	// Health snapshot: configured targets, the cooldown table, plan quota and
	// live concurrency counters (ignored when max_concurrency is not set).
	healthSvc := health.New(health.Options{
		Targets: func() []health.Target {
			out := []health.Target{}
			for _, rt := range routingTable.Routes() {
				for _, t := range rt.Targets {
					if t.Credential != "" && t.UpstreamModel != "" && t.ModelRef == nil && t.Route == "" {
						out = append(out, health.Target{Credential: t.Credential, Model: t.UpstreamModel})
					}
				}
			}
			return out
		},
		Credentials: func() []health.CredentialInfo {
			out := []health.CredentialInfo{}
			if opts.Credentials == nil {
				return out
			}
			list, err := opts.Credentials.List()
			if err != nil {
				return out
			}
			for _, c := range list {
				out = append(out, health.CredentialInfo{
					ID: c.ID, Name: c.Name, Protocol: c.Protocol,
					MaxConcurrency: int(optionInt(c.Options, "max_concurrency")),
				})
			}
			return out
		},
		Cooldown: routingTable.Cooldown(),
		PlanState: func(credID string) any {
			if opts.Plans == nil {
				return nil
			}
			for _, item := range opts.Plans.All() {
				if item["credential"] == credID {
					return opts.Plans.State(credID).Kind
				}
			}
			return nil
		},
		Inflight: admitter.Limiter().Inflight,
		Queued:   admitter.Limiter().Queued,
		Probe: func(ctx context.Context, credID string) (string, string, int64) {
			return probeCredential(ctx, opts, credID)
		},
	})

	dash := opts.Dashboard
	if dash == nil {
		dash = dashboard.New(dashboard.Options{
			Summary24h: func() (int64, float64) {
				if opts.Logs == nil {
					return 0, 0
				}
				rows, err := opts.Logs.Usage(logs.UsageQuery{})
				if err != nil || len(rows) == 0 {
					return 0, 0
				}
				return numInt(rows[0]["requests"]), numFloat(rows[0]["cost"])
			},
			Health: healthSvc.Snapshot,
			// live_text_for_users=false hides generated text from non-admin
			// dashboard connections; admins keep seeing it.
			HideUserText: func() bool {
				return !opts.Config.Bool("live_text_for_users")
			},
		})
	}
	alertsSvc.SetObserver(func(event, level, title, text string, data map[string]any) {
		message := title
		if text != "" {
			if message != "" {
				message += ": "
			}
			message += text
		}
		dash.PublishAlert(level, event, message, data)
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
		Dashboard:   dash,
		Caps:        capsSvc,
		Health:      healthSvc,
		Alerts:      alertsSvc,
		Backups:     backupSvc,
		Middleware:  middlewareSvc,
		Redact:      redactSvc,
		RoutesTable: routingTable,
		Version:     opts.Version,
		Commit:      opts.Commit,
		Logger:      log,
	})
	console := webui.Handler()

	gw := gateway.New(gateway.Deps{
		Config:     opts.Config,
		Auth:       opts.Auth,
		Keyring:    opts.Keyring,
		Routes:     routingTable,
		Logs:       opts.Logs,
		Metrics:    opts.Metrics,
		Logger:     log,
		Admitter:   admitter,
		Catalog:    opts.Catalog,
		Limits:     opts.Limits,
		Plans:      opts.Plans,
		Balance:    opts.Balance,
		Live:       opts.Live,
		Health:     healthSvc,
		Alerts:     alertsSvc,
		Dashboard:  dash,
		Middleware: middlewareSvc,
		Redact:     redactSvc,
		Cache:      cache.New(opts.Store.SQLDB()),
		OTLP:       opts.OTLP,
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
		r.Get("/api/dashboard/ws", a.DashboardWS)
		r.Get("/api/dashboard/stream", a.DashboardStream)
		r.Get("/api/health", a.AdminHealth)
		r.Post("/api/health/reset", a.HealthReset)
		r.Post("/api/health/probe", a.HealthProbe)
		r.Get("/api/unfit", a.Unfit)
		r.Post("/api/unfit/forget", a.UnfitForget)
		r.Get("/api/backups", a.Backups)
		r.Post("/api/backups", a.BackupRun)
		r.Delete("/api/backups/{name}", a.BackupDelete)
		r.Get("/api/alerts/channels", a.AlertChannels)
		r.Post("/api/alerts/channels", a.AlertChannelCreate)
		r.Put("/api/alerts/channels/{id}", a.AlertChannelUpdate)
		r.Delete("/api/alerts/channels/{id}", a.AlertChannelDelete)
		r.Post("/api/alerts/channels/{id}/test", a.AlertChannelTest)
		r.Get("/api/alerts/rules", a.AlertRules)
		r.Post("/api/alerts/rules", a.AlertRuleCreate)
		r.Put("/api/alerts/rules/{id}", a.AlertRuleUpdate)
		r.Delete("/api/alerts/rules/{id}", a.AlertRuleDelete)
		r.Get("/api/alerts/history", a.AlertHistory)
		r.Get("/api/middleware", a.MiddlewareList)
		r.Post("/api/middleware", a.MiddlewareCreate)
		r.Put("/api/middleware/{id}", a.MiddlewareUpdate)
		r.Delete("/api/middleware/{id}", a.MiddlewareDelete)
		r.Post("/api/middleware/plugins/rescan", a.MiddlewareRescan)
		r.Post("/api/middleware/test", a.MiddlewareTest)
		r.Get("/api/redact/config", a.RedactConfig)
		r.Put("/api/redact/config", a.RedactConfigSave)
		r.Get("/api/redact/summary", a.RedactSummary)
		r.Get("/api/redact/requests", a.RedactRequests)
		r.Get("/api/redact/values", a.RedactValues)
		r.Get("/api/redact/types", a.RedactTypes)
		r.Post("/api/redact/preview", a.RedactPreview)
		r.Post("/api/config/export", a.ConfigExport)
		r.Post("/api/config/import", a.ConfigImport)
		r.Post("/api/otlp/test", a.OTLPTest)
		r.Post("/api/otlp/test-metric", a.OTLPTestMetric)
		r.HandleFunc("/api/*", a.NotImplemented)
	})

	// Console playground: the admin session replaces the gateway key and the
	// request runs the full routing chain (lg_web_llm playground source).
	playground := func(target http.HandlerFunc, path string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			user, status, msg := a.PlaygroundAdmin(r)
			if status != 0 {
				gateway.WriteError(w, status, "authentication_error", msg)
				return
			}
			key := store.APIKey{
				ID: "playground", Prefix: "playground", Name: "Playground",
				UserID: &user.ID, AllRoutes: true, Unrestricted: true, Enabled: true,
			}
			ctx := gateway.WithPrincipal(r.Context(), gateway.Principal{Key: key, Source: "playground"})
			next := r.Clone(ctx)
			next.URL.Path = path
			target(w, next)
		}
	}
	r.Post("/api/playground/chat", playground(gw.ChatCompletions, "/v1/chat/completions"))
	r.Post("/api/playground/messages", playground(gw.Messages, "/v1/messages"))
	r.Post("/api/playground/responses", playground(gw.Responses, "/v1/responses"))
	r.Post("/api/playground/images", playground(gw.Ops, "/v1/images/generations"))
	r.Post("/api/playground/speech", playground(gw.Ops, "/v1/audio/speech"))
	r.Post("/api/playground/systemone", playground(gw.Ops, "/v1/systemone"))

	r.HandleFunc("/v1/live", gw.LiveCreate)
	r.HandleFunc("/v1/live/{callId}", gw.LiveSideband)
	r.HandleFunc("/v1/chat/completions", gw.ChatCompletions)
	r.HandleFunc("/v1/messages", gw.Messages)
	r.HandleFunc("/v1/responses", gw.Responses)
	r.HandleFunc("/v1/models", gw.Models)
	r.HandleFunc("/v1", gw.Ops)
	r.HandleFunc("/v1/*", gw.Ops)
	return r, dash
}

// Run listens and blocks until ctx is cancelled, then drains in-flight
// requests for at most shutdown_drain_ms.
func (s *Server) Run(ctx context.Context) error {
	if s.dash != nil {
		s.dash.Start(ctx)
	}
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

	// Logs written by earlier builds carry no session identity; derive it once
	// the listener is up so /api/sessions shows the traffic already stored.
	if s.logs != nil {
		go func() {
			if err := s.logs.BackfillSessions(); err != nil {
				s.log.Warn("session backfill failed", "error", err)
			}
		}()
	}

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

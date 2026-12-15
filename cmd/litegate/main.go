// Command litegate is the single binary of the gateway: it serves the console
// API, the console single page app and (in later milestones) the proxied model
// endpoints.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/pprof"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/husanpao/llmgate/internal/auth"
	"github.com/husanpao/llmgate/internal/balance"
	"github.com/husanpao/llmgate/internal/buildinfo"
	"github.com/husanpao/llmgate/internal/catalog"
	"github.com/husanpao/llmgate/internal/config"
	"github.com/husanpao/llmgate/internal/config/exchange"
	"github.com/husanpao/llmgate/internal/credential"
	"github.com/husanpao/llmgate/internal/limits"
	"github.com/husanpao/llmgate/internal/live"
	"github.com/husanpao/llmgate/internal/obs/metrics"
	"github.com/husanpao/llmgate/internal/plans"
	"github.com/husanpao/llmgate/internal/platform/secret"
	"github.com/husanpao/llmgate/internal/routeadmin"
	"github.com/husanpao/llmgate/internal/server"
	"github.com/husanpao/llmgate/internal/store/logs"
	"github.com/husanpao/llmgate/internal/store/sqlite"
)

func main() {
	if err := run(); err != nil {
		slog.Error("startup failed", "error", err)
		os.Exit(1)
	}
}

func run() error {
	configPath := flag.String("config", "", "path to a JSON config file (equivalent of sys.config)")
	showVersion := flag.Bool("version", false, "print version and exit")
	pprofAddr := flag.String("pprof", "", "serve /debug/pprof on this address (e.g. 127.0.0.1:6060)")
	flag.Parse()

	if *showVersion {
		fmt.Printf("litegate %s (%s)\n", buildinfo.Version, buildinfo.Commit)
		return nil
	}

	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: logLevel()}))
	slog.SetDefault(logger)

	if *pprofAddr != "" {
		go servePprof(*pprofAddr, logger)
	}

	cfg := config.New(config.WithLogger(func(format string, args ...any) {
		logger.Warn(fmt.Sprintf(format, args...))
	}))
	if *configPath != "" {
		if err := cfg.LoadFile(*configPath); err != nil {
			return err
		}
	}
	cfg.CheckEnv()

	dataDir := cfg.DataDir()
	keyring, err := secret.Load(os.LookupEnv, dataDir, func(format string, args ...any) {
		logger.Warn(fmt.Sprintf(format, args...))
	})
	if err != nil {
		return fmt.Errorf("crypto: %w", err)
	}

	db, err := sqlite.Open(filepath.Join(dataDir, "litegate.db"))
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}
	defer func() { _ = db.Close() }()
	cfg.AttachStore(db)

	registry := metrics.New()
	writer := logs.New(logs.Options{
		DB:       db,
		Registry: registry,
		Logger:   logger,
		Soft:     int(cfg.Int("store_queue_soft")),
		Hard:     int(cfg.Int("store_queue_hard")),
		RecordMessages: func() bool {
			return cfg.Bool("record_messages")
		},
	})
	defer func() {
		if err := writer.Close(); err != nil {
			logger.Error("closing the store writer failed", "error", err)
		}
	}()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	exchangeSvc := exchange.New(db, keyring, cfg)
	routeSvc := routeadmin.New(db)
	credentialSvc := credential.New(db, keyring)
	catalogSvc := catalog.New(db, cfg, logger)
	limitsSvc := limits.New(db)
	plansSvc := plans.New(db, keyring, cfg, logger)
	balanceSvc := balance.New(db, keyring, cfg, logger)
	liveHub := live.New()
	go catalogSvc.Start(ctx)
	plansSvc.Start(ctx)
	balanceSvc.Start(ctx)

	svc := auth.New(db,
		auth.WithTTL(func() int64 { return cfg.Int("session_ttl_ms") }),
		auth.WithLogger(func(format string, args ...any) {
			logger.Info(fmt.Sprintf(format, args...))
		}),
	)

	if cfg.Bool("console_auth") {
		created, generated, password, err := svc.EnsureAdmin()
		if err != nil {
			return fmt.Errorf("initial admin: %w", err)
		}
		if created {
			if generated {
				logger.Warn("created initial admin user: admin / password printed below (change it after login)",
					"username", "admin", "password", password)
			} else {
				logger.Info("created initial admin user", "username", "admin")
			}
		}
	}

	srv, err := server.New(server.Options{
		Config:      cfg,
		Store:       db,
		Auth:        svc,
		Logs:        writer,
		Exchange:    exchangeSvc,
		Routes:      routeSvc,
		Credentials: credentialSvc,
		Keyring:     keyring,
		Limits:      limitsSvc,
		Catalog:     catalogSvc,
		Plans:       plansSvc,
		Balance:     balanceSvc,
		Live:        liveHub,
		Metrics:     registry,
		Version:     buildinfo.Version,
		Commit:      buildinfo.Commit,
		Logger:      logger,
	})
	if err != nil {
		return err
	}

	go writer.StartJanitor(ctx.Done(),
		func() int64 { return cfg.Int("log_retention_days") },
		func() int64 { return cfg.Int("usage_retention_days") })
	go janitor(ctx, svc, logger)
	return srv.Run(ctx)
}

// logLevel maps LITEGATE_LOG_LEVEL to a slog level. It is read once at startup;
// the default info level keeps the per-request access log (debug) off the hot
// path.
func logLevel() slog.Level {
	switch os.Getenv("LITEGATE_LOG_LEVEL") {
	case "debug":
		return slog.LevelDebug
	case "warn":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

// servePprof exposes the standard profiler on a separate listener so the main
// port keeps the reference behaviour (no /debug routes).
func servePprof(addr string, log *slog.Logger) {
	mux := http.NewServeMux()
	mux.HandleFunc("/debug/pprof/", pprof.Index)
	mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	log.Info("pprof listening", "addr", addr)
	if err := http.ListenAndServe(addr, mux); err != nil {
		log.Error("pprof listener stopped", "error", err)
	}
}

// janitor sweeps login guard entries every minute and expired sessions daily.
func janitor(ctx context.Context, svc *auth.Service, log *slog.Logger) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	lastSessionSweep := time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			svc.Guard().Sweep()
			if time.Since(lastSessionSweep) >= 24*time.Hour {
				if n, err := svc.SweepExpiredSessions(); err != nil {
					log.Warn("sweeping expired sessions failed", "error", err)
				} else if n > 0 {
					log.Info("removed expired sessions", "count", n)
				}
				lastSessionSweep = time.Now()
			}
		}
	}
}

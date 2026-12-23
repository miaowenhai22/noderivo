package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/miaonex/noderivo/internal/gateway"
	"github.com/miaonex/noderivo/server/internal/config"
	"github.com/miaonex/noderivo/server/internal/database"
	"github.com/miaonex/noderivo/server/internal/httpapi"
	"github.com/miaonex/noderivo/server/internal/store"
)

var (
	version   = "dev"
	gitCommit = "unknown"
	buildTime = "unknown"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "reset-admin-password" {
		if err := recoverAdmin(os.Args[2:]); err != nil {
			slog.Error("admin recovery failed", "error", err)
			os.Exit(1)
		}
		return
	}

	if err := run(os.Args[1:]); err != nil {
		slog.Error("startup or runtime failure", "error", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	opts, err := optionsFor(args)
	if err != nil {
		return err
	}
	if opts.version {
		fmt.Println("noderivo-server", version)
		return nil
	}
	if opts.check {
		return opts.health()
	}
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	var services []*http.Server
	if opts.gateway {
		key := os.Getenv("NODERIVO_GATEWAY_KEY")
		if len(key) < 32 {
			return errors.New("NODERIVO_GATEWAY_KEY must contain at least 32 characters")
		}
		h, err := gateway.NewRuntime(ctx, key, os.Getenv("NODERIVO_PEER_FILE"))
		if err != nil {
			return err
		}
		if zone := os.Getenv("NODERIVO_ACCESS_ZONE"); zone != "" {
			h, err = httpapi.NewBrowserGateway(ctx, os.Getenv("NODERIVO_CONTROLLER_ORIGIN"), os.Getenv("NODERIVO_CONSOLE_ORIGIN"), zone, os.Getenv("NODERIVO_RELAY_ORIGIN"), key, h)
			if err != nil {
				return err
			}
		}
		services = append(services, newHTTP(opts.gwAddr, h))
	}
	if opts.web {
		h, err := opts.frontend(embeddedUI)
		if err != nil {
			return err
		}
		services = append(services, newHTTP(opts.webAddr, h))
	}
	listeners, err := bindAll(opts.addresses())
	if err != nil {
		return err
	}
	defer closeAll(listeners)
	if opts.controller {
		srv, closeDB, err := controllerServer(ctx, slog.New(slog.NewJSONHandler(os.Stdout, nil)))
		if err != nil {
			return err
		}
		defer closeDB()
		defer cancel()
		services = append(services, srv)
	}
	return serveAll(ctx, services, listeners)
}

func controllerServer(ctx context.Context, logger *slog.Logger) (*http.Server, func(), error) {
	cfg, err := config.Load()
	if err != nil {
		logger.Error("configuration error", "error", err)
		return nil, nil, errors.New("controller initialization failed")
	}
	pool, err := pgxpool.New(ctx, cfg.DatabaseURL)
	if err != nil {
		logger.Error("database configuration error", "error", err)
		return nil, nil, errors.New("controller initialization failed")
	}
	ready := false
	defer func() {
		if !ready {
			pool.Close()
		}
	}()
	if err := waitForDatabase(ctx, pool, 30*time.Second); err != nil {
		logger.Error("database unavailable", "error", err)
		return nil, nil, errors.New("controller initialization failed")
	}
	st := store.NewPostgres(pool)
	api := httpapi.New(st, logger, cfg.AdminUsername, cfg.AdminPasswordHash, cfg.SessionTTL, cfg.CookieSecure, cfg.OfflineThreshold, cfg.DataStaleThreshold)
	if err := api.SetSocketTargetsJSON(os.Getenv("NODERIVO_RESOURCE_SOCKET_TARGETS")); err != nil {
		logger.Error("resource socket configuration error", "error", err)
		return nil, nil, errors.New("controller initialization failed")
	}
	api.SetOwnerRecoveryEnabled(os.Getenv("NODERIVO_ALLOW_OWNER_RECOVERY") == "true")
	api.SetTrustedProxyCIDRs(cfg.TrustedProxyCIDRs)
	api.SetAgentReleaseVersion(version)
	api.SetBuildInfo(version, gitCommit, buildTime)
	if err := api.SetAccessConfig(cfg.ConsoleOrigin, cfg.AccessZone); err != nil {
		logger.Error("access origin configuration error", "error", err)
		return nil, nil, errors.New("controller initialization failed")
	}
	if err := api.ConfigureOfficialQuota(os.Getenv); err != nil {
		logger.Error("gateway quota configuration error", "error", err)
		return nil, nil, errors.New("controller initialization failed")
	}
	if err := api.ConfigurePublicAccounts(os.Getenv); err != nil {
		logger.Error("public accounts configuration error", "error", err)
		return nil, nil, errors.New("controller initialization failed")
	}
	if err := api.LoadGateways(os.Getenv("NODERIVO_GATEWAYS_FILE")); err != nil {
		logger.Error("gateway configuration error", "error", err)
		return nil, nil, errors.New("controller initialization failed")
	}
	if err := api.ConfigureScheduling(os.Getenv); err != nil {
		return nil, nil, err
	}
	if err := database.Migrate(ctx, pool, cfg.AdminUsername, cfg.AdminPasswordHash); err != nil {
		logger.Error("migration failed", "error", err)
		return nil, nil, errors.New("controller initialization failed")
	}
	reconciledAudits, err := st.ReconcileTunnelAuditsAfterRestart(ctx)
	if err != nil {
		logger.Error("tunnel audit reconciliation failed", "error", err)
		return nil, nil, errors.New("controller initialization failed")
	}
	if reconciledAudits > 0 {
		logger.Info("reconciled tunnel audits after restart", "count", reconciledAudits)
	}
	reconciledWebAudits, err := st.ReconcileWebAccessAuditsAfterRestart(ctx)
	if err != nil {
		logger.Error("web transport audit reconciliation failed", "error", err)
		return nil, nil, errors.New("controller initialization failed")
	}
	if reconciledWebAudits > 0 {
		logger.Info("reconciled web transport audits after restart", "count", reconciledWebAudits)
	}
	go cleanupSessions(ctx, st, logger)
	go api.RunAccessCleanup(ctx)
	go reconcileProblems(ctx, st, logger, cfg.OfflineCheckInterval, cfg.OfflineThreshold, cfg.DataStaleThreshold)

	ready = true
	return &http.Server{Addr: cfg.ListenAddr, Handler: api.Handler(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 15 * time.Second, IdleTimeout: 60 * time.Second}, pool.Close, nil
}

func reconcileProblems(ctx context.Context, st *store.Postgres, logger *slog.Logger, interval, offlineThreshold, staleThreshold time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if err := st.ReconcileProblems(ctx, offlineThreshold, staleThreshold); err != nil && ctx.Err() == nil {
			logger.Warn("problem reconciliation failed", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func cleanupSessions(ctx context.Context, st *store.Postgres, logger *slog.Logger) {
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := st.CleanupPublicAccounts(ctx); err != nil {
				logger.Warn("email link cleanup failed", "error", err)
			}
			if err := st.DeleteExpiredSessions(ctx); err != nil {
				logger.Warn("expired session cleanup failed", "error", err)
			}
		}
	}
}

func waitForDatabase(ctx context.Context, pool *pgxpool.Pool, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	var lastErr error
	for time.Now().Before(deadline) {
		if err := pool.Ping(ctx); err == nil {
			return nil
		} else {
			lastErr = err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	return lastErr
}

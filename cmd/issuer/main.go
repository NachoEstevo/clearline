package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/NachoEstevo/clearline/internal/authorization"
	"github.com/NachoEstevo/clearline/internal/httpapi"
	"github.com/NachoEstevo/clearline/internal/ledger"
	"github.com/NachoEstevo/clearline/internal/postgres"
	"github.com/NachoEstevo/clearline/internal/webhooks"
)

func main() {
	mode := "api"
	if len(os.Args) > 1 {
		mode = os.Args[1]
	}

	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	if mode != "api" && mode != "worker" {
		logger.Error("unknown mode; expected api or worker", "mode", mode)
		os.Exit(2)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cfg, err := postgres.ConfigFromEnv()
	if err != nil {
		logger.Error("invalid database config", "error", err)
		os.Exit(1)
	}

	pools, err := postgres.OpenPools(ctx, cfg)
	if err != nil {
		logger.Error("failed to open postgres pools", "error", err)
		os.Exit(1)
	}
	defer pools.Close()

	applied, err := postgres.Migrate(ctx, pools.Worker)
	if err != nil {
		logger.Error("migration failed", "error", err)
		os.Exit(1)
	}
	if err := ledger.EnsureSystemAccounts(ctx, pools.Worker, []ledger.Currency{ledger.USD, ledger.EUR, ledger.GBP}); err != nil {
		logger.Error("system account bootstrap failed", "error", err)
		os.Exit(1)
	}
	logger.Info("database ready", "migrations_applied", applied)

	switch mode {
	case "api":
		runAPI(ctx, logger, pools)
	case "worker":
		runWorker(ctx, logger, pools)
	}
}

func runAPI(ctx context.Context, logger *slog.Logger, pools *postgres.Pools) {
	addr := os.Getenv("API_ADDR")
	if addr == "" {
		addr = ":8080"
	}

	srv := &http.Server{
		Addr:              addr,
		Handler:           httpapi.NewHandler(pools, logger),
		ReadHeaderTimeout: 5 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		logger.Info("clearline api listening", "addr", addr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case <-ctx.Done():
		logger.Info("shutting down api server")
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
	case err := <-errCh:
		if err != nil {
			logger.Error("api server error", "error", err)
			os.Exit(1)
		}
	}
}

func runWorker(ctx context.Context, logger *slog.Logger, pools *postgres.Pools) {
	if err := pools.Worker.Ping(ctx); err != nil {
		logger.Error("worker pool ping failed", "error", err)
		os.Exit(1)
	}
	logger.Info("clearline worker ready (hold expiry sweeper + outbox webhook dispatcher active)")

	sweepHolds := func() {
		sweepCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		released, err := authorization.ExpireStaleHolds(sweepCtx, pools.Worker, 100)
		if err != nil {
			if ctx.Err() == nil {
				logger.Error("hold expiry sweep error", "error", err)
			}
			return
		}
		if len(released) > 0 {
			logger.Info("expired stale holds", "count", len(released))
		}
	}

	whClient := &http.Client{Timeout: 5 * time.Second}
	pumpWebhooks := func() {
		whCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		if _, err := webhooks.FanOutOutbox(whCtx, pools.Worker, 100); err != nil && ctx.Err() == nil {
			logger.Error("outbox fanout error", "error", err)
			return
		}
		stats, err := webhooks.DeliverDueBatch(whCtx, pools.Worker, whClient, webhooks.DeliverOptions{Limit: 50})
		if err != nil {
			if ctx.Err() == nil {
				logger.Error("webhook delivery batch error", "error", err)
			}
			return
		}
		if stats.Delivered > 0 || stats.DeadLettered > 0 || stats.Retried > 0 {
			logger.Info("webhook delivery cycle",
				"claimed", stats.Claimed,
				"delivered", stats.Delivered,
				"retried", stats.Retried,
				"dead_lettered", stats.DeadLettered,
			)
		}
	}

	sweepHolds()
	pumpWebhooks()

	holdTicker := time.NewTicker(30 * time.Second)
	defer holdTicker.Stop()
	whTicker := time.NewTicker(2 * time.Second)
	defer whTicker.Stop()

	for {
		select {
		case <-ctx.Done():
			logger.Info("shutting down worker")
			return
		case <-holdTicker.C:
			sweepHolds()
		case <-whTicker.C:
			pumpWebhooks()
		}
	}
}

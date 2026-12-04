package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/NachoEstevo/clearline/internal/ledger"
	"github.com/NachoEstevo/clearline/internal/postgres"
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

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		pingCtx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()

		if err := pools.Auth.Ping(pingCtx); err != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "unhealthy", "db": err.Error()})
			return
		}
		if err := pools.Worker.Ping(pingCtx); err != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "unhealthy", "db": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "db": "connected"})
	})

	srv := &http.Server{
		Addr:              addr,
		Handler:           mux,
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
	logger.Info("clearline worker ready (Milestone 3 clearing/outbox workers pending)")
	<-ctx.Done()
	logger.Info("shutting down worker")
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

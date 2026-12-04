package postgres

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	DefaultDatabaseURL    = "postgres://clearline:clearline@localhost:5432/clearline?sslmode=disable"
	DefaultAuthMaxConns   = int32(16)
	DefaultWorkerMaxConns = int32(8)
)

// Config holds PostgreSQL connection pool settings.
type Config struct {
	DatabaseURL    string
	AuthMaxConns   int32
	WorkerMaxConns int32
}

// ConfigFromEnv loads PostgreSQL configuration from environment variables with safe local defaults.
func ConfigFromEnv() (Config, error) {
	cfg := Config{
		DatabaseURL:    getenvOr("DATABASE_URL", DefaultDatabaseURL),
		AuthMaxConns:   DefaultAuthMaxConns,
		WorkerMaxConns: DefaultWorkerMaxConns,
	}

	if raw := os.Getenv("AUTH_DB_MAX_CONNS"); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 32)
		if err != nil || v <= 0 {
			return Config{}, fmt.Errorf("invalid AUTH_DB_MAX_CONNS %q", raw)
		}
		cfg.AuthMaxConns = int32(v)
	}
	if raw := os.Getenv("WORKER_DB_MAX_CONNS"); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 32)
		if err != nil || v <= 0 {
			return Config{}, fmt.Errorf("invalid WORKER_DB_MAX_CONNS %q", raw)
		}
		cfg.WorkerMaxConns = int32(v)
	}

	return cfg, nil
}

// Pools isolates latency-sensitive authorization traffic from background clearing,
// hold-expiry sweeps, and outbox delivery workers (ADR-001).
type Pools struct {
	Auth   *pgxpool.Pool
	Worker *pgxpool.Pool
}

// OpenPools opens and verifies both isolated PostgreSQL connection pools.
func OpenPools(ctx context.Context, cfg Config) (*Pools, error) {
	if cfg.DatabaseURL == "" {
		cfg.DatabaseURL = DefaultDatabaseURL
	}
	if cfg.AuthMaxConns <= 0 {
		cfg.AuthMaxConns = DefaultAuthMaxConns
	}
	if cfg.WorkerMaxConns <= 0 {
		cfg.WorkerMaxConns = DefaultWorkerMaxConns
	}

	authPool, err := openSinglePool(ctx, cfg.DatabaseURL, cfg.AuthMaxConns, "clearline-auth")
	if err != nil {
		return nil, fmt.Errorf("open auth_pool: %w", err)
	}

	workerPool, err := openSinglePool(ctx, cfg.DatabaseURL, cfg.WorkerMaxConns, "clearline-worker")
	if err != nil {
		authPool.Close()
		return nil, fmt.Errorf("open worker_pool: %w", err)
	}

	return &Pools{
		Auth:   authPool,
		Worker: workerPool,
	}, nil
}

func openSinglePool(ctx context.Context, dsn string, maxConns int32, appName string) (*pgxpool.Pool, error) {
	poolCfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse database url: %w", err)
	}
	poolCfg.MaxConns = maxConns
	poolCfg.MinConns = 1
	poolCfg.MaxConnLifetime = 30 * time.Minute
	poolCfg.MaxConnIdleTime = 5 * time.Minute
	if poolCfg.ConnConfig.RuntimeParams == nil {
		poolCfg.ConnConfig.RuntimeParams = map[string]string{}
	}
	poolCfg.ConnConfig.RuntimeParams["application_name"] = appName

	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		return nil, fmt.Errorf("create pool: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping database: %w", err)
	}
	return pool, nil
}

// Close closes both connection pools cleanly.
func (p *Pools) Close() {
	if p == nil {
		return
	}
	if p.Auth != nil {
		p.Auth.Close()
	}
	if p.Worker != nil {
		p.Worker.Close()
	}
}

// WithAuthTx runs fn inside a READ COMMITTED transaction on the auth pool,
// enforcing SET LOCAL lock_timeout and statement_timeout so timeouts never leak
// across pooled connections.
func WithAuthTx(ctx context.Context, pool *pgxpool.Pool, lockTimeout, stmtTimeout time.Duration, fn func(pgx.Tx) error) error {
	return withTxTimeout(ctx, pool, pgx.ReadCommitted, lockTimeout, stmtTimeout, fn)
}

// WithWorkerTx runs fn inside a READ COMMITTED transaction on the worker pool
// with bounded SET LOCAL timeouts.
func WithWorkerTx(ctx context.Context, pool *pgxpool.Pool, fn func(pgx.Tx) error) error {
	return withTxTimeout(ctx, pool, pgx.ReadCommitted, 5*time.Second, 30*time.Second, fn)
}

func withTxTimeout(
	ctx context.Context,
	pool *pgxpool.Pool,
	iso pgx.TxIsoLevel,
	lockTimeout time.Duration,
	stmtTimeout time.Duration,
	fn func(pgx.Tx) error,
) error {
	lockMs, err := durationToPGMillis(lockTimeout)
	if err != nil {
		return fmt.Errorf("lockTimeout: %w", err)
	}
	stmtMs, err := durationToPGMillis(stmtTimeout)
	if err != nil {
		return fmt.Errorf("stmtTimeout: %w", err)
	}

	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: iso})
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if lockMs > 0 {
		if _, err := tx.Exec(ctx, fmt.Sprintf("SET LOCAL lock_timeout = '%dms'", lockMs)); err != nil {
			return fmt.Errorf("set local lock_timeout: %w", err)
		}
	}
	if stmtMs > 0 {
		if _, err := tx.Exec(ctx, fmt.Sprintf("SET LOCAL statement_timeout = '%dms'", stmtMs)); err != nil {
			return fmt.Errorf("set local statement_timeout: %w", err)
		}
	}

	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit tx: %w", err)
	}
	return nil
}

// durationToPGMillis rounds any positive sub-millisecond duration up to 1ms so
// PostgreSQL never interprets a positive timeout as '0ms' (disabled).
func durationToPGMillis(d time.Duration) (int64, error) {
	if d < 0 {
		return 0, fmt.Errorf("duration must be non-negative, got %s", d)
	}
	if d == 0 {
		return 0, nil
	}
	ms := d.Milliseconds()
	if ms == 0 || d%time.Millisecond != 0 {
		ms++
	}
	return ms, nil
}

// WithReadOnlySnapshot runs fn inside a single REPEATABLE READ READ ONLY
// transaction so multi-query invariant audits read one consistent snapshot.
func WithReadOnlySnapshot(ctx context.Context, pool *pgxpool.Pool, fn func(pgx.Tx) error) error {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{
		IsoLevel:   pgx.RepeatableRead,
		AccessMode: pgx.ReadOnly,
	})
	if err != nil {
		return fmt.Errorf("begin read-only snapshot: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, "SET LOCAL statement_timeout = '15000ms'"); err != nil {
		return fmt.Errorf("set local snapshot timeout: %w", err)
	}
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func getenvOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

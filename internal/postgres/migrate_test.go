package postgres_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/NachoEstevo/clearline/internal/postgres"
	"github.com/jackc/pgx/v5"
)

func TestMigrateFreshAndConcurrentIdempotent(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	cfg, err := postgres.ConfigFromEnv()
	if err != nil {
		t.Fatalf("ConfigFromEnv: %v", err)
	}

	pools, err := postgres.OpenPools(ctx, cfg)
	if err != nil {
		t.Fatalf("OpenPools (ensure Postgres 16 is running): %v", err)
	}
	defer pools.Close()

	// Ensure migrations are applied cleanly on the connected database.
	if _, err := postgres.Migrate(ctx, pools.Worker); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	// Verify concurrent migrators serialize cleanly on the advisory lock without errors.
	const runners = 4
	var wg sync.WaitGroup
	errs := make(chan error, runners)
	for i := 0; i < runners; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			applied, mErr := postgres.Migrate(ctx, pools.Worker)
			if mErr != nil {
				errs <- mErr
				return
			}
			if len(applied) != 0 {
				errs <- mErr
			}
		}()
	}
	wg.Wait()
	close(errs)
	for mErr := range errs {
		if mErr != nil {
			t.Fatalf("concurrent Migrate error: %v", mErr)
		}
	}

	var count int
	if err := pools.Auth.QueryRow(ctx, "SELECT COUNT(*) FROM public.currencies").Scan(&count); err != nil {
		t.Fatalf("query currencies: %v", err)
	}
	if count < 5 {
		t.Fatalf("expected >= 5 seeded currencies, got %d", count)
	}
}

func TestWithAuthTxSubMillisecondTimeoutRoundsUp(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	cfg, err := postgres.ConfigFromEnv()
	if err != nil {
		t.Fatalf("ConfigFromEnv: %v", err)
	}
	pools, err := postgres.OpenPools(ctx, cfg)
	if err != nil {
		t.Fatalf("OpenPools: %v", err)
	}
	defer pools.Close()

	err = postgres.WithAuthTx(ctx, pools.Auth, 500*time.Microsecond, 500*time.Microsecond, func(tx pgx.Tx) error {
		var lockTimeout, stmtTimeout string
		if err := tx.QueryRow(ctx, "SHOW lock_timeout").Scan(&lockTimeout); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, "SHOW statement_timeout").Scan(&stmtTimeout); err != nil {
			return err
		}
		if lockTimeout != "1ms" {
			t.Fatalf("expected sub-ms lock_timeout rounded up to 1ms, got %q", lockTimeout)
		}
		if stmtTimeout != "1ms" {
			t.Fatalf("expected sub-ms statement_timeout rounded up to 1ms, got %q", stmtTimeout)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("WithAuthTx: %v", err)
	}
}

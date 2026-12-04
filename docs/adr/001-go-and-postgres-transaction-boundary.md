# ADR-001: Single Go Binary + PostgreSQL 16 Transaction Boundary (No Redis, No Polyglot Split in V1)

- **Status:** Accepted
- **Date:** 2026-12-04

## Context
Clearline requires sub-50ms authorization latency, strict ACID balance conservation under concurrency, asynchronous clearing/reconciliation, and outbox webhook delivery. We evaluated four backend options: (1) Go + Rust polyglot, (2) Go only (`net/http`/`chi` + `pgx/v5`), (3) Rust only (`axum` + `sqlx`), and (4) TypeScript (`Fastify` + `Kysely`), as well as whether to include Redis in V1.

## Decision
1. **Single Go Module & Single Binary (`cmd/issuer`) with `api` and `worker` modes**, plus **`cmd/lab`** sharing the same domain packages (`internal/authorization`, `internal/ledger`, `internal/fx`, `internal/clearing`, `internal/reconciliation`).
2. **PostgreSQL 16 as the sole stateful store in V1** (no Redis), using isolated connection pools (`auth_pool` vs. `worker_pool`) and `SET LOCAL lock_timeout` / `statement_timeout`.
3. **Authorization use case owns the DB transaction:** Hold creation, spend-window updates, HTTP + network idempotency, and outbox event insertion commit in one PostgreSQL transaction.

## Tradeoffs & Alternatives Rejected
- **Why not Go + Rust polyglot?** When PostgreSQL arbitrates contested balances via row locks, splitting into two backend languages adds FFI/RPC serialization overhead and weakens atomic transaction boundaries without a measured CPU bottleneck or second consumer justifying Rust.
- **Why not Redis in V1?** Combining Redis + PostgreSQL for idempotency or spend caps introduces split-brain failure modes and doubles operational surface area. A single PostgreSQL `READ COMMITTED` transaction with `pg_try_advisory_xact_lock` and `account_balances` row locking achieves `<25ms` local p99 with zero split-brain risk.

## When This Decision Changes (Scale-Out Thresholds)
- Add **Redis** when high-frequency card-testing/velocity spam exceeds PostgreSQL connection capacity (`>2,000` unauthenticated/blocked auth attempts/sec) so edge Lua sliding windows shed burst traffic before acquiring DB connections.
- Consider **x32 account striping** on system fee/settlement accounts only after `pg_stat_activity` / lock-wait profiling identifies a hot global balance row on the clearing path.
- Consider **microservices / TigerBeetle** only when single-primary PostgreSQL WAL throughput saturates (`>10,000` sustained ledger TPS).

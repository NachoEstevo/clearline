// Package postgres provides isolated PostgreSQL 16 connection pools
// (auth_pool for latency-sensitive authorizations vs. worker_pool for clearing,
// sweeps, and outbox delivery), SET LOCAL lock/statement timeout helpers, and
// REPEATABLE READ snapshot runners for global invariant verification.
package postgres

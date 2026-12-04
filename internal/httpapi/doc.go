// Package httpapi implements Clearline's REST API handlers, OpenAPI contract
// alignment, and HTTP-layer idempotency middleware using PostgreSQL
// non-blocking transaction-scoped advisory locks (pg_try_advisory_xact_lock)
// and canonical SHA-256 request fingerprinting.
package httpapi

# Integration & Concurrency Test Suite

Independent PostgreSQL 16 integration tests using real concurrent connections (`auth_pool` and `worker_pool`) without mocks on the financial core.

## Planned Suites (Milestones 1–3)
- `ledger_invariants_test.go`: Verifies immutability triggers, per-currency zero-sum constraints, and explicit rejection of balanced post-commit appends to sealed journals.
- `auth_concurrency_test.go`: Executes 200-way double-spend barriers, opposing-currency Auto-FX + expiry deadlock torture (`0` PG `40P01` errors), and dual-layer idempotency (`409` / `422` / network-identity replay).
- `clearing_recon_test.go`: Tests resumable mid-batch crash recovery (resume after line 501), 3-way reconciliation against independent network advice & bank statement movements, and optimistic-locked HITL `suspense_items` resolution.
- `webhook_delivery_test.go`: Tests post-receiver-acceptance crash recovery proving 2 deliveries result in 1 receiver-side effect via durable receiver deduplication.

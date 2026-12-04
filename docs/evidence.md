# Verification, Chaos Scenarios & Evidence Criteria

> **Status:** **Milestone 1 Verified** (PostgreSQL 16 schema, sealed double-entry ledger, 6 `REPEATABLE READ` invariants, and Acme Treasury seed verified locally). Milestones 2–4 runtime scenarios remain marked pending below.

---

## 1. The 6 Atomic SQL Invariant Proofs (`REPEATABLE READ READ ONLY`)

To avoid phantom inconsistencies when auditing under concurrent traffic, all six checks execute inside a **single** `BEGIN TRANSACTION ISOLATION LEVEL REPEATABLE READ READ ONLY` snapshot (`internal/ledger/invariants.go`):

1. **Global Per-Currency Zero-Sum:** For every `currency` in `ledger_entries`, `SUM(CASE WHEN direction = 'DEBIT' THEN amount ELSE -amount END) = 0`.
2. **Per-Journal Conservation & Sealing:** Zero `ledger_transactions` exist with `< 2` entries, unbalanced currency legs, or `sealed IS NOT TRUE`.
3. **Materialized Balance & Sequence Fidelity:** Auditing from `accounts`, every account has a coupled `account_balances` row matching `SUM(ledger_entries)`, gapless `account_sequence` (`1..N`), and exact per-entry `resulting_posted_balance` history.
4. **Operational Hold Conservation:** Every `account_balances.pending_debit_total == SUM(card_authorizations.remaining_hold_amount_minor WHERE status IN ('AUTHORIZED', 'PARTIALLY_CAPTURED'))`.
5. **FBO Safeguarding Floor:** Zero `enforce_non_negative_posted = TRUE` accounts have negative posted balances.
6. **Suspense & 3-Way Batch Conservation:** `2990:RECON_SUSPENSE:{ccy}` net balance equals `SUM(suspense_items.remaining_amount_minor WHERE status IN ('OPEN', 'INVESTIGATING'))` (isolated from `FX_ROUNDING_PNL`), and every `FINALIZED` clearing batch matches `declared_net_settlement_minor`.

---

## 2. Observed Milestone 1 Verification Results

* **Environment:** Windows 11 (`windows/amd64`), Go `go1.27.4`, Docker PostgreSQL `16-alpine` (`clearline-postgres`).
* **Reproduce locally:**
  ```powershell
  .\scripts\dev.ps1 up
  .\scripts\dev.ps1 check
  .\scripts\dev.ps1 seed
  .\scripts\dev.ps1 audit
  ```

| Suite / Command | Scope Verified | Observed Result |
| :--- | :--- | :--- |
| `go test ./internal/ledger/...` | Unit validation (`int64` overflow safety, multi-currency zero-sum, checked subtraction) | **PASS** (`0.314s`) |
| `go test ./internal/postgres/...` | Fresh migration idempotency (4 concurrent advisory-locked runners), sub-ms `SET LOCAL` timeout rounding | **PASS** (`0.132s`) |
| `go test ./tests/integration/...` | Multi-currency FX + `FX_ROUNDING_PNL` isolation, unbalanced seal rejection, entry-time currency mismatch, `UPDATE`/`DELETE`/`TRUNCATE` & balanced-append seal attack rejection, `ON CONFLICT DO NOTHING` balance safety, FBO floor + overdraft split, `DESC` reversal + SQL symmetry check, synchronized account-freeze locking, and 50-goroutine opposing-leg concurrency stress (`0` PG `40P01` deadlocks) | **PASS** (`1.102s`) |
| `go run ./cmd/lab seed` (2 consecutive runs) | Idempotent Acme Global Treasury bootstrap (`USD $100,000.00`, `EUR 50,000.00`, `GBP 25,000.00`, Issuer Capital `$50,000.00`, sample `€100 -> $110.56` FX clearing leaving `USD 9988944`) | **PASS** (idempotent on rerun) |
| `go run ./cmd/lab invariant-audit` | All 6 `REPEATABLE READ READ ONLY` SQL proofs against seeded + test database | **PASS** (`6/6`, `violations=0`, `16ms`) |
| `go run ./cmd/issuer api` -> `GET /healthz` | Isolated `auth_pool` + `worker_pool` readiness probe | **HTTP 200** `{"db":"connected","status":"ok"}` |

---

## 3. Deterministic Chaos & Crash-Recovery Suite (`cmd/lab`)

1. **`sealed-gl-append-attack` (Verified in Milestone 1):** Automated integration proof (`TestLedgerImmutabilitySealedAppendAndOnConflictSafety`) confirming PostgreSQL rejects `UPDATE`, `DELETE`, `TRUNCATE`, direct `account_balances` posted mutations, and **balanced post-commit appends** to sealed journals (`created_xid` + `sealed` guard).
2. **`double-spend-storm` (Pending Milestone 2):** 200 concurrent `$100.00` authorization requests against a single `$100.00` pocket released at a barrier (`1` approved, `199` declined, `0` PG `40P01` deadlocks, `6/6` invariants green).
3. **`idempotency-race-tamper` (Pending Milestone 2):** 25 concurrent in-flight duplicates (`409 Conflict`), post-commit replay, `+1` cent payload tamper (`422`), and network retry under a fresh HTTP `Idempotency-Key` recovering the canonical network decision.
4. **`deadlock-torture` (Pending Milestone 2):** Opposing cross-currency Auto-FX swipes (`EUR -> USD` vs. `USD -> EUR`) racing concurrent reversals and hold expiries (`0` PG `40P01`).
5. **`clearing-crash-3way` (Pending Milestone 3):** Resumable mid-batch crash after line 501, 3-way tie-out against `sample-settlement-advice.json` and `sample-bank-statement.json`, and HITL `suspense_items` compensating entries.
6. **`webhook-crash-dedup` (Pending Milestone 3):** Post-accept worker crash before local DB `DELIVERED` ack proving 2 deliveries -> 1 durable receiver-side effect.

---

## 4. Latency Acceptance Criterion (Sustained Load — Milestone 2+)

A 200-request single-account race proves **correctness under serialization**, not sustained throughput. Beginning in Milestone 2, sustained latency will be measured and published under an explicit boundary:

- **Measurement Boundary:** API HTTP ingress through committed PostgreSQL authorization response (`total_ms`, `db_tx_ms`, `lock_wait_ms`), reported at `p50 / p95 / p99`.
- **Target:** `p99 <= 50 ms` across mixed-card sustained load (100–250 RPS across 1,000 active cards with active background clearing batches) on documented hardware.
- **Published Artifacts:** Exact `cmd/lab` benchmark command, CPU/RAM/disk profile, connection pool sizes (`auth_pool` vs `worker_pool`), skew distribution, timeout count, and `pg_stat_activity` lock-wait summary.

---

## 5. Known Limits & Non-Goals (V1)

- Single-node PostgreSQL 16 vertical boundary (cross-shard horizontal ledger partitioning and x32 account striping are documented in ADRs rather than implemented in V1).
- Simulated ISO-style JSON gateway, network files, and sponsor bank statements (no live scheme certification or PCI-DSS cardholder PAN vault).
- Public webhook lab restricted to the built-in mock receiver; arbitrary external egress requires dedicated proxy controls ([ADR-005](adr/005-webhook-delivery-deduplication-and-egress.md)).

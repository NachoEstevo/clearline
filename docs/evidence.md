# Verification, Chaos Scenarios & Evidence Criteria

> **Status:** Foundation stage — no runtime benchmarks or live test passes are claimed yet. Each milestone adds real PostgreSQL 16 integration tests and reproducible `cmd/lab` executions recorded here with exact hardware, commands, and outputs.

---

## 1. The 6 Atomic SQL Invariant Proofs (`REPEATABLE READ READ ONLY`)

To avoid phantom inconsistencies when auditing under concurrent traffic, all six checks execute inside a **single** `BEGIN TRANSACTION ISOLATION LEVEL REPEATABLE READ READ ONLY` snapshot:

1. **Global Per-Currency Zero-Sum:** For every `currency` in `ledger_entries`, `SUM(CASE WHEN direction = 'DEBIT' THEN amount ELSE -amount END) = 0`.
2. **Per-Journal Conservation & Sealing:** Zero `ledger_transactions` exist with `< 2` entries, unbalanced currency legs, or unsealed state.
3. **Materialized Balance Projection Fidelity:** Every `account_balances` row satisfies `posted_debit_total == SUM(DEBIT ledger_entries)` and `posted_credit_total == SUM(CREDIT ledger_entries)`.
4. **Operational Hold Conservation:** Every `account_balances.pending_debit_total == SUM(card_authorizations.remaining_hold_amount WHERE status IN ('AUTHORIZED', 'PARTIALLY_CAPTURED'))`.
5. **FBO Safeguarding Floor:** Zero `2010:CUST_OPERATING` rows have `(posted_credit_total - posted_debit_total) < 0`.
6. **Suspense & 3-Way Batch Conservation:** `RECON_SUSPENSE` net balance equals `SUM(suspense_items.remaining_amount WHERE status IN ('OPEN', 'INVESTIGATING'))`, and every `FINALIZED` clearing batch matches its linked network settlement advice.

---

## 2. Deterministic Chaos & Crash-Recovery Suite (`cmd/lab`)

1. **`double-spend-storm` (Milestone 2):** 200 concurrent `$100.00` authorization requests against a single `$100.00` pocket released at a barrier. Proves `1` approved, `199` declined, `0` PG `40P01` deadlocks, `$0.00` available, and `6/6` invariants green.
2. **`idempotency-race-tamper` (Milestone 2):**
   - 25 concurrent requests sharing one HTTP `Idempotency-Key` (`1` primary, `24` immediate `409 Conflict`).
   - Replays after commit (`200` cached) and mutated `+1` cent payload (`422 Unprocessable Entity`).
   - Network retransmission carrying a **new** HTTP `Idempotency-Key` but the same `(network, network_auth_id)` recovers the original canonical decision.
3. **`deadlock-torture` (Milestone 2):** Opposing cross-currency Auto-FX swipes (`EUR -> USD` vs. `USD -> EUR`) racing concurrent reversals and hold expiries on the same org/cards. Proves `0` PG `40P01` deadlocks and `0` drift on `pending_debit_total` or `card_spend_windows`.
4. **`sealed-gl-append-attack` (Milestone 1):** Direct SQL attempt to `UPDATE`, `DELETE`, or post a **balanced** post-commit `DR/CR` pair onto an already-committed `ledger_transaction_id`. Proves database triggers reject all three.
5. **`clearing-crash-3way` (Milestone 3):** Simulates a mid-batch worker crash after line 501, re-runs the same `file_sha256` batch to completion without duplicating lines 1–501, and verifies 3-way tie-out against `sample-settlement-advice.json` and `sample-bank-statement.json` plus HITL `suspense_items` resolution.
6. **`webhook-crash-dedup` (Milestone 3):** Forces a worker crash **after** the mock receiver accepts HTTP `200` and **before** the worker writes local DB `DELIVERED` acknowledgement. Proves retry delivers twice with the identical `event_id` while durable receiver deduplication records exactly **1** side effect.

---

## 3. Latency Acceptance Criterion (Sustained Load, Not Just Race Tests)

A 200-request single-account race proves **correctness under serialization**, not sustained throughput. Beginning in Milestone 2, sustained latency will be measured and published under an explicit boundary:

- **Measurement Boundary:** API HTTP ingress through committed PostgreSQL authorization response (`total_ms`, `db_tx_ms`, `lock_wait_ms`), reported at `p50 / p95 / p99`.
- **Target:** `p99 <= 50 ms` across mixed-card sustained load (e.g., 100–250 RPS across 1,000 active cards with active background clearing batches) on documented local hardware.
- **Published Artifacts:** Exact `cmd/lab` benchmark command, CPU/RAM/disk profile, connection pool sizes (`auth_pool` vs `worker_pool`), skew distribution, timeout count, and `pg_stat_activity` lock-wait summary.

---

## 4. Known Limits & Non-Goals (V1)

- Single-node PostgreSQL 16 vertical boundary (cross-shard horizontal ledger partitioning and x32 account striping are documented in ADRs rather than implemented in V1).
- Simulated ISO-style JSON gateway, network files, and sponsor bank statements (no live scheme certification or PCI-DSS cardholder PAN vault).
- Public webhook lab restricted to the built-in mock receiver; arbitrary external egress requires dedicated proxy controls ([ADR-005](adr/005-webhook-delivery-deduplication-and-egress.md)).

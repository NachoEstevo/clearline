# Verification, Chaos Scenarios & Evidence Criteria

> **Status:** **Milestones 1–4 Verified** (PostgreSQL 16 sealed double-entry ledger, real-time card authorization, Auto-FX + cumulative partial-capture math, dual-layer idempotency, resumable T+1 clearing, 3-way reconciliation & HITL suspense workbench, Claim-Commit-HTTP-Update outbox webhooks, Wise-inspired Next.js operator console, `1,000`-card HTTP sustained benchmark at `179.7 RPS` / `p99=39.47ms`, and all 6 `REPEATABLE READ` invariants verified locally).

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

## 2. Observed Milestone 1–3 Verification Results

* **Environment:** Windows 11 (`windows/amd64`), AMD Ryzen 7 9700X (8C/16T), `61.7 GB` RAM, Go `go1.27.4`, Node `v22.13.0` (`pnpm 9.15.4`), Docker PostgreSQL `16.10` (`clearline-postgres`).
* **Reproduce locally:**
  ```powershell
  .\scripts\dev.ps1 up
  .\scripts\dev.ps1 check
  .\scripts\dev.ps1 seed
  go run ./cmd/lab double-spend-storm
  go run ./cmd/lab idempotency-race-tamper
  go run ./cmd/lab deadlock-torture
  go run ./cmd/lab clearing-crash-3way
  go run ./cmd/lab webhook-crash-dedup
  .\scripts\dev.ps1 bench
  .\scripts\dev.ps1 audit
  ```

| Suite / Command | Scope Verified | Observed Result |
| :--- | :--- | :--- |
| `go test -count=1 ./internal/fx/...` | 50bps EUR->USD + 2% volatility buffer, ISO-4217 scaling (`JPY` exp `0`, `KWD` exp `3`), zero-markup `FX_ROUNDING_PNL` dust, `4c+1c` monotone spread regression, 3-part cumulative split == single capture, overflow guards | **PASS** (`0.364s`) |
| `go test -count=1 ./internal/ledger/...` | Unit validation (`int64` overflow safety, multi-currency zero-sum, checked addition/subtraction) | **PASS** (`0.361s`) |
| `go test -count=1 ./internal/postgres/...` | Fresh migration idempotency (`0001..0005`, concurrent advisory-locked runners), sub-ms `SET LOCAL` timeout rounding | **PASS** (`0.158s`) |
| `go test -count=1 ./internal/webhooks/...` | Stripe-style `t=...,v1=...` dual-key rotation HMAC verification, tamper/replay skew rejection, ADR-005 loopback egress allowlist | **PASS** (`0.419s`) |
| `go test -count=1 ./tests/integration/...` | All 17 live Postgres integration tests (Milestones 1–3: sealed GL attacks, FBO floor + overdraft, policy/Auto-FX, `200x` double-spend storm, `25x` idempotency race/tamper, `40x` opposing Auto-FX torture, `testdata/` fixture resumable mid-batch clearing & 3-way tie-out, unmatched forced-post + `ErrVersionConflict` + HITL resolution, declined auth forced-post + FX over-capture + duplicate ARN `DISPUTE_RECEIVABLE`, webhook post-accept crash dedup + outage->DLQ->replay, HTTP API + CORS + `503` outage) | **PASS** (`4.611s`) |
| `pnpm --dir web typecheck && pnpm --dir web build` | TypeScript strict typecheck + Next.js 15 production build for Wise-inspired console (`web/src/`) | **PASS** (`2.5s` build) |
| `go run ./cmd/lab seed` | Idempotent Acme Global Treasury bootstrap (`USD 9988944`, `EUR 5000000`, `GBP 2500000`, 3 virtual cards + webhook endpoints) | **PASS** |
| `go run ./cmd/lab clearing-crash-3way` | 6-record clearing crash at line 3 (`PROCESSING`) -> resume (`FINALIZED`, net `55334`) -> 3-way tie-out (`Matched=true`) -> HITL `POST_TO_CARDHOLDER` (`hitl_resolved=1`) + `6/6` invariants | **PASS** (`305ms`, `6/6` invariants) |
| `go run ./cmd/lab webhook-crash-dedup` | Post-accept HTTP `200` worker crash -> lease expiry -> redelivery (`delivery_count=2` on 1 receipt row) + `503` outage -> `FAILED_DLQ` -> `ReplayDelivery` preserving `outbox_event_id` (`replay_receipt_delivery_count=1`) + `6/6` invariants | **PASS** (`139ms`, `6/6` invariants) |
| `go run ./cmd/lab sustained-benchmark` | HTTP `POST /v1/authorizations` open-loop benchmark: `1,000` USD-funded cards across `100` orgs at `180 RPS` target (`30%` Auto-FX `EUR/GBP -> USD`) + `2` overlapping clearing batches (`10.02s`) | **PASS** (`179.7 RPS`, `1800` approved, `540` Auto-FX, `p50=10.4ms`, `p95=18.22ms`, `p99=39.47ms`, `0` deadlocks/5xx, `6/6` in `30ms`) |
| `go run ./cmd/lab invariant-audit` | All 6 `REPEATABLE READ READ ONLY` SQL proofs | **PASS** (`6/6`, `violations=0`, `18ms`) |

---

## 3. Deterministic Chaos & Crash-Recovery Suite (`cmd/lab`)

1. **`sealed-gl-append-attack` (Verified in Milestone 1):** Proves PostgreSQL rejects `UPDATE`, `DELETE`, `TRUNCATE`, direct `account_balances` posted mutations, and **balanced post-commit appends** to sealed journals (`created_xid` + `sealed` guard).
2. **`double-spend-storm` (Verified in Milestone 2):** Proves 200 concurrent `$100.00` swipes against a single `$100.00` pocket produce `1` approval, `199` declines, `0` deadlocks, and `$0.00` available (`approved=1, declined=199, deadlocks=0`, single-card serialized `p99=1087ms`).
3. **`idempotency-race-tamper` (Verified in Milestone 2):** Proves `25x` in-flight `409 Conflict` (`in_flight_conflicts=24`), `+1c` tamper `422`, and canonical network-identity recovery under a new HTTP `Idempotency-Key`.
4. **`deadlock-torture` (Verified in Milestone 2):** Proves `40` opposing `GBP -> EUR` / `GBP -> USD` Auto-FX fallback swipes racing hold reversals (`reversed=10`) and expiry sweeps (`expired=10`) produce `0` PG `40P01` deadlocks.
5. **`clearing-crash-3way` (Verified in Milestone 3):** Resumable mid-batch crash (`mid_status=PROCESSING`, `mid_processed=3`) -> resume (`FINALIZED`), 3-way tie-out (`three_way_matched=true`), and HITL `suspense_items` resolution (`310ms`, `6/6` invariants).
6. **`webhook-crash-dedup` (Verified in Milestone 3):** Post-accept worker crash before local DB `DELIVERED` ack proving 2 deliveries -> 1 durable receiver-side effect (`crash_receipt_delivery_count=2`), plus `503` -> `FAILED_DLQ` -> replay preserving `outbox_event_id` (`177ms`, `6/6` invariants).

---

## 4. Latency Acceptance Criterion & Measured Benchmark (Sustained Multi-Card Load)

Note that `double-spend-storm` intentionally points all 200 concurrent requests at **one single card and pocket**, measuring serialization queue time (`p99=1087ms` behind `auth_pool=16`), not disjoint steady-state latency. Sustained multi-card latency was measured directly using `go run ./cmd/lab sustained-benchmark`:

- **Target:** `p99 <= 50 ms` across mixed-card sustained load (`100–250 RPS` across `1,000` active cards with active background clearing batches).
- **Hardware / Environment:** AMD Ryzen 7 9700X (8C/16T), `61.7 GB` RAM, Windows 11 (`windows/amd64`), Go `go1.27.4`, PostgreSQL `16.10` (`clearline-postgres` Docker).
- **Measured Result (`internal/chaos/benchmark.go` — `RunSustainedBenchmark`):**
  - Measurement Boundary: **Open-loop `POST /v1/authorizations` HTTP boundary** (`scheduled arrival -> JSON decode -> PostgreSQL COMMIT -> HTTP 200`, keep-alive client)
  - Provisioned: **`100` organizations / `1,000` active cards** (USD-only operating pockets so all EUR/GBP swipes execute full Auto-FX fallback)
  - Load Window: **`10.02s`** sustained @ `180 RPS` target (`70%` domestic USD, `30%` cross-border EUR/GBP Auto-FX) with **`2` clearing batches** completing concurrently *inside* the active load window
  - Outcomes: **`1,800` / `1,800` approved** (`540` Auto-FX approvals), **`0` declines**, **`0` 5xx/deadlocks**, **`0` errors**, **`179.7 RPS`** achieved
  - End-to-End HTTP Latency: **`p50 = 10.4 ms`**, **`p95 = 18.22 ms`**, **`p99 = 39.47 ms`** (`< 50 ms` target passed)
  - Post-Run `REPEATABLE READ` Audit: **`6/6 PASS` (`0` violations in `30ms`)**

---

## 5. Known Limits & Non-Goals (V1)

- Single-node PostgreSQL 16 vertical boundary (cross-shard horizontal ledger partitioning and x32 account striping are documented in ADRs rather than implemented in V1).
- Simulated ISO-style JSON gateway, network files, and sponsor bank statements (no live scheme certification or PCI-DSS cardholder PAN vault).
- Public webhook lab restricted to the built-in mock receiver; arbitrary external egress requires dedicated proxy controls ([ADR-005](adr/005-webhook-delivery-deduplication-and-egress.md)).

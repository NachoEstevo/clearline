# Verification, Chaos Scenarios & Evidence Criteria

> **Status:** **Milestone 2 Verified** (PostgreSQL 16 sealed double-entry ledger, real-time card authorization, Auto-FX + cumulative partial-capture math, dual-layer idempotency, 6 `REPEATABLE READ` invariants, and Chaos Scenarios 1–3 verified locally). Milestones 3–4 scenarios remain pending below.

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

## 2. Observed Milestone 1 & 2 Verification Results

* **Environment:** Windows 11 (`windows/amd64`), Go `go1.27.4`, Docker PostgreSQL `16-alpine` (`clearline-postgres`).
* **Reproduce locally:**
  ```powershell
  .\scripts\dev.ps1 up
  .\scripts\dev.ps1 check
  .\scripts\dev.ps1 seed
  go run ./cmd/lab double-spend-storm
  go run ./cmd/lab idempotency-race-tamper
  go run ./cmd/lab deadlock-torture
  .\scripts\dev.ps1 audit
  ```

| Suite / Command | Scope Verified | Observed Result |
| :--- | :--- | :--- |
| `go test ./internal/fx/...` | 50bps EUR->USD + 2% volatility buffer, ISO-4217 scaling (`JPY` exp `0`, `KWD` exp `3`), zero-markup `FX_ROUNDING_PNL` dust, `4c+1c` monotone spread regression, 3-part cumulative split == single capture, overflow guards | **PASS** (`0.464s`) |
| `go test ./internal/ledger/...` | Unit validation (`int64` overflow safety, multi-currency zero-sum, checked addition/subtraction) | **PASS** (`0.464s`) |
| `go test ./internal/postgres/...` | Fresh migration idempotency (`0001..0004`, 4 concurrent advisory-locked runners), sub-ms `SET LOCAL` timeout rounding | **PASS** (`0.214s`) |
| `go test ./tests/integration/...` | All 13 live Postgres integration tests (sealed GL attacks, FBO floor + overdraft split, DESC reversal symmetry, policy blocks & window credit-back, Auto-FX fallback, `200x` double-spend storm, `25x` idempotency race/tamper/network retry, `40x` opposing `GBP->EUR`/`GBP->USD` Auto-FX + overlapping expiry torture, HTTP API `200`/`409`+`Retry-After`/`422`/`Idempotent-Replayed`) | **PASS** (`3.846s`) |
| `go run ./cmd/lab seed` | Idempotent Acme Global Treasury bootstrap (`USD 9988944`, `EUR 5000000`, `GBP 2500000` + 3 virtual cards) | **PASS** |
| `go run ./cmd/lab double-spend-storm` | `200` concurrent `$100` swipes against one `$100` pocket (`auth_pool=16`) | **PASS** (`approved=1`, `declined=199`, `deadlocks=0`, `errors=0`, `posted=10000`, `pending=10000`, `available=0`, `6/6` invariants in `13ms`; single-card serialized queue `p50=603ms`, `p95=1049ms`, `p99=1087ms`) |
| `go run ./cmd/lab idempotency-race-tamper` | `25x` service-layer in-flight advisory-lock contention, `+1c` tamper, immutable replay on both HTTP & network paths after `5000` reversal (`409` HTTP status also verified in `TestHTTPAuthorizationsEndpointIncluding409And422`) | **PASS** (`primary_approved=true`, `in_flight_conflicts=24`, `tamper_422=true`, `after_reversal_http_replay=true`, `net_replay=true`) |
| `go run ./cmd/lab deadlock-torture` | `40` opposing `GBP->EUR` / `GBP->USD` Auto-FX swipes racing `ReverseAuthorization` & overlapping `ExpireStaleHolds` | **PASS** (`eur_fx=20`, `usd_fx=20`, `reversed=10`, `expired=10`, `deadlocks(40P01)=0`, `errors=0`, `6/6` invariants green) |
| `go run ./cmd/lab invariant-audit` | All 6 `REPEATABLE READ READ ONLY` SQL proofs | **PASS** (`6/6`, `violations=0`, `17ms`) |

---

## 3. Deterministic Chaos & Crash-Recovery Suite (`cmd/lab`)

1. **`sealed-gl-append-attack` (Verified in Milestone 1):** Proves PostgreSQL rejects `UPDATE`, `DELETE`, `TRUNCATE`, direct `account_balances` posted mutations, and **balanced post-commit appends** to sealed journals (`created_xid` + `sealed` guard).
2. **`double-spend-storm` (Verified in Milestone 2):** Proves 200 concurrent `$100.00` swipes against a single `$100.00` pocket produce `1` approval, `199` declines, `0` deadlocks, and `$0.00` available.
3. **`idempotency-race-tamper` (Verified in Milestone 2):** Proves `25x` in-flight `409 Conflict`, `+1c` tamper `422`, and canonical network-identity recovery under a new HTTP `Idempotency-Key`.
4. **`deadlock-torture` (Verified in Milestone 2):** Proves opposing `EUR -> USD` / `USD -> EUR` Auto-FX fallback swipes racing hold reversals and expiry sweeps produce `0` PG `40P01` deadlocks.
5. **`clearing-crash-3way` (Pending Milestone 3):** Resumable mid-batch crash after line 501, 3-way tie-out against `sample-settlement-advice.json` and `sample-bank-statement.json`, and HITL `suspense_items` compensating entries.
6. **`webhook-crash-dedup` (Pending Milestone 3):** Post-accept worker crash before local DB `DELIVERED` ack proving 2 deliveries -> 1 durable receiver-side effect.

---

## 4. Latency Acceptance Criterion (Sustained Multi-Card Load)

Note that `double-spend-storm` intentionally points all 200 concurrent requests at **one single card and pocket**, measuring serialization queue time (`p99=1087ms` behind `auth_pool=16`), not disjoint steady-state latency. Sustained multi-card latency under Milestone 2/4 will be measured separately:

- **Measurement Boundary:** API HTTP ingress through committed PostgreSQL authorization response (`total_ms`, `db_tx_ms`, `lock_wait_ms`), reported at `p50 / p95 / p99`.
- **Target:** `p99 <= 50 ms` across mixed-card sustained load (100–250 RPS across 1,000 active cards with active background clearing batches) on documented hardware.

---

## 5. Known Limits & Non-Goals (V1)

- Single-node PostgreSQL 16 vertical boundary (cross-shard horizontal ledger partitioning and x32 account striping are documented in ADRs rather than implemented in V1).
- Simulated ISO-style JSON gateway, network files, and sponsor bank statements (no live scheme certification or PCI-DSS cardholder PAN vault).
- Public webhook lab restricted to the built-in mock receiver; arbitrary external egress requires dedicated proxy controls ([ADR-005](adr/005-webhook-delivery-deduplication-and-egress.md)).

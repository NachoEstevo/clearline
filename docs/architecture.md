# Clearline Architecture Specification (RFC v3)

Clearline is a **single-Go-module, PostgreSQL 16-backed** corporate card issuing, real-time authorization, sealed double-entry ledger, and 3-way clearing reconciliation platform.

---

## 1. System Topology & Runtime Boundaries

Clearline deploys as a **strict modular monolith** with one Go binary (`cmd/issuer`) supporting two process modes (`api` and `worker`), plus a deterministic chaos/audit runner (`cmd/lab`), backed by **PostgreSQL 16** (no Redis in V1; see [ADR-001](adr/001-go-and-postgres-transaction-boundary.md)).

- **`issuer api` (`auth_pool`):** Handles real-time card authorizations, card controls, read APIs, and HITL break resolution. Uses an isolated connection pool (`AUTH_DB_MAX_CONNS=16`) with `SET LOCAL lock_timeout` and `SET LOCAL statement_timeout`.
- **`issuer worker` (`worker_pool`):** Runs resumable clearing batch ingestion, 3-way reconciliation, hold expiry sweeps, and outbox webhook delivery on a separate connection pool (`WORKER_DB_MAX_CONNS=8`) so batch spikes never starve authorization connections.
- **`cmd/lab`:** Runs independent concurrency barriers, crash-recovery fault injections, and `REPEATABLE READ READ ONLY` invariant audits against live HTTP and PostgreSQL.

---

## 2. Chart of Accounts (Issuer Perspective)

Every leaf account is strictly **single-currency (ISO-4217)** with an immutable `normal_balance` (`DEBIT` for Asset/Expense, `CREDIT` for Liability/Equity/Revenue, or unrestricted `CONTRA` for FX Bridge and Recon Suspense).

| Code | Account Name | Category | Normal Balance | Purpose |
| :--- | :--- | :--- | :---: | :--- |
| `1010` | `FBO_CASH:{ccy}` | `ASSET` | `DEBIT` | Segregated sponsor-bank FBO cash backing customer deposits 1:1 |
| `1020` | `ISSUER_OPERATING_CASH:{ccy}` | `ASSET` | `DEBIT` | Corporate issuer cash used to cover customer clearing shortfalls into FBO |
| `1210` | `CUST_OVERDRAFT_RECEIVABLE:{org}:{ccy}` | `ASSET` | `DEBIT` | Unfunded clearing shortfall owed back by customer (auto-swept on next deposit) |
| `1220` | `DISPUTE_RECEIVABLE:{net}:{ccy}` | `ASSET` | `DEBIT` | Separately evidenced duplicate network charges awaiting chargeback recovery |
| `2010` | `CUST_OPERATING:{org}:{ccy}` | `LIABILITY` | `CREDIT` | Customer treasury pocket; **enforces hard posted floor `>= 0`** |
| `2110` | `CARD_SETTLEMENT_PAYABLE:{net}:{ccy}` | `LIABILITY` | `CREDIT` | Net cleared obligations owed to Visa/Mastercard awaiting daily FBO wire |
| `2900` | `FX_BRIDGE:{ccy}` | `TRADING` | `CONTRA` | Cross-currency bridge zeroed when treasury FX execution settles |
| `2990` | `RECON_SUSPENSE:{ccy}` | `SUSPENSE` | `CONTRA` | Explicit accounting home for unmatched/excess clearing variances (debit or credit) |
| `4010` | `FX_SPREAD_REVENUE:{ccy}` | `REVENUE` | `CREDIT` | Customer FX markup earned at T0 locked pricing |
| `4020` | `FX_EXECUTION_GAIN:{ccy}` | `REVENUE` | `CREDIT` | Positive treasury execution slippage when closing `FX_BRIDGE` |
| `4110` | `INTERCHANGE_REVENUE:{ccy}` | `REVENUE` | `CREDIT` | Issuer interchange revenue earned on settled presentments |
| `5020` | `FX_EXECUTION_LOSS:{ccy}` | `EXPENSE` | `DEBIT` | Negative treasury execution slippage / T0-vs-T+1 FX drift loss |
| `5030` | `FX_ROUNDING_PNL:{ccy}` | `EXPENSE` | `CONTRA` | Explicit 1-minor-unit residual rounding bucket (e.g., zero-markup edge cases) |

*(Note: High-fan-in x32 account striping is intentionally deferred until lock-wait profiling justifies it; see [ADR-002](adr/002-operational-holds-and-posted-ledger.md) and Milestone 1 benchmarks.)*

---

## 3. Operational Holds & Sealed Posted-Only Ledger (Option A)

Clearline separates **contingent encumbrances (holds)** from **GAAP accounting truth (posted journals)** ([ADR-002](adr/002-operational-holds-and-posted-ledger.md)):

1. **Authorization Time (T+0):** Inserts/updates `card_authorizations` (`remaining_hold_amount >= 0`) and atomically increments `account_balances.pending_debit_total`. **Zero rows are written to `ledger_transactions` or `ledger_entries`.**
2. **Spendable Availability Formula:**
   $$\text{available\_balance} = (\text{posted\_credit\_total} - \text{posted\_debit\_total}) - \text{pending\_debit\_total} - \text{overdraft\_receivable\_balance}$$
   `pending_credit_total` is never added to spendable availability (prevents uncollected credit kiting).
3. **Sealed Immutable Ledger:**
   - `BEFORE UPDATE OR DELETE` triggers block any mutation on `ledger_transactions` and `ledger_entries`.
   - `ledger_transactions` records `created_xid = pg_current_xact_id()` and `sealed_at`. An `AFTER INSERT` trigger on `ledger_entries` rejects any insert whose transaction's `created_xid != pg_current_xact_id()`, closing the **balanced post-commit append** loophole.
   - `DEFERRABLE INITIALLY DEFERRED` constraint triggers on **both** `ledger_transactions` and `ledger_entries` verify `COUNT(*) >= 2` and `SUM(signed_amount) == 0` grouped by `(transaction_id, currency)` at `COMMIT`.
   - `ledger_entries` enforces `CHECK (amount > 0)` and composite `FOREIGN KEY (account_id, currency) REFERENCES accounts(id, currency)`.

---

## 4. Global Lock Ordering & Concurrency Control (`READ COMMITTED`)

Every write transaction in Clearline acquires row locks in **one strict total order** to make PostgreSQL deadlocks (`40P01`) mathematically impossible:

1. **Pre-Lock Deterministic Row Creation:** Create missing `card_spend_windows` bucket rows (`INSERT ... ON CONFLICT DO NOTHING`) *before* acquiring locks so `READ COMMITTED` `FOR UPDATE` never misses nonexistent rows.
2. **Level 1 — HTTP Idempotency:** Non-blocking `pg_try_advisory_xact_lock(hashtextextended(org || ':' || endpoint || ':' || key, 0))`.
3. **Level 2 — Spend Windows:** `SELECT ... FROM card_spend_windows WHERE ... ORDER BY card_id, window_type, window_start ASC FOR UPDATE`. (Reversals and expiries read the original `spend_window_keys` from `card_authorizations` unlocked first, then lock in this same order so limits are credited back to the original window.)
4. **Level 3 — Card Authorizations:** `SELECT ... FROM card_authorizations WHERE id = ANY($1) ORDER BY id ASC FOR UPDATE`.
5. **Level 4 — Account Balances:** `SELECT ... FROM account_balances WHERE account_id = ANY($1) ORDER BY is_system_account ASC, account_id ASC FOR UPDATE`.
   - **Auto-FX Multi-Pocket Safety:** Lock only the card's *eligible* configured funding pockets in one sorted query (`ORDER BY is_system_account ASC, account_id ASC`) rather than blindly locking every pocket in the organization, then re-check availability under lock.

---

## 5. Dual-Layer Idempotency

Clearline separates **HTTP request idempotency** from **card-network event identity**:

- **Layer 1 (HTTP Scope):** `pg_try_advisory_xact_lock` detects concurrent in-flight duplicates immediately and returns **`409 Conflict` (`Retry-After: 1`)** without colliding with `SET LOCAL lock_timeout`. Completed keys compare canonical JSON `SHA-256` (`422 Unprocessable Entity` on mismatch; exact cached replay on match). Both `APPROVED` and `DECLINED` decisions commit with their idempotency record.
- **Layer 2 (Durable Domain Identity):** Even if a network gateway retries with a brand-new HTTP `Idempotency-Key` after an ambiguous timeout, `UNIQUE (network, network_auth_id)` and `UNIQUE (network, clearing_id)` recover the canonical persisted decision without re-evaluating balances or double-posting.

---

## 6. Multi-Currency Auto-FX & Cumulative Partial-Capture Allocation

- **Funding Selection:** Atomic single-pocket fallback (`matching merchant currency -> org base currency -> configured fallback pocket`) with a **2% FX volatility buffer** on cross-currency holds (reserves availability only; released once on `FINAL` clearing/reversal/expiry).
- **Exact Integer Arithmetic:** Uses Go `math/big.Int` with $10^8$ scaled rates and explicit ISO-4217 exponent scaling:
  $$\text{numerator} = \text{src\_minor} \times \text{rate\_scaled} \times 10^{\text{dst\_exp}}, \quad \text{denominator} = 10^8 \times 10^{\text{src\_exp}}$$
- **Cumulative T0 Allocation:** `card_authorizations` persists `fx_quote_id`, `mid_rate_scaled`, `customer_rate_scaled`, `spread_bps`, `merchant_currency`, `funding_currency`, and `authorized_amount_minor`. For partial captures, Clearline computes `allocated(cumulative_captured) - previously_allocated` so splitting a capture never multiplies rounding pennies ([ADR-003](adr/003-fx-pricing-cumulative-allocation-and-settlement.md)).
- **Residual Rounding:** `customer_debit = ceilDiv(...)`, `fx_bridge = roundHalfEven(...)`, and `fx_spread = customer_debit - fx_bridge` (routing any zero-markup 1-unit rounding remainder explicitly to `FX_ROUNDING_PNL`), guaranteeing per-currency zero-sum by construction.

---

## 7. Resumable Clearing & 3-Way Reconciliation

1. **Resumable Batch Staging:** Batches are keyed by `UNIQUE (file_sha256)`. Re-running an incomplete batch resumes remaining `STAGED` lines (1 short ACID transaction per line) and finalizes the batch once; an already `FINALIZED` batch is an idempotent no-op.
2. **True 3-Way Tie-Out:** Reconciles across **Internal Ledger** <-> **Independent Network Settlement Advice** (gross debits, gross credits, count, fees, net) <-> **Independent Bank Statement Movement** (by currency & value date) ([ADR-004](adr/004-three-way-reconciliation-and-fbo-safeguarding.md)).
3. **5 Canonical Break Classes:** `OVER_CAPTURE_TIP`, `UNMATCHED_FORCED_POST`, `DUPLICATE_PRESENTMENT`, `EXPIRED_AUTH_CLEARED`, `FX_VARIANCE_EXCEEDED`.
   - Economic replays emit `0` postings; separately evidenced duplicate network charges book `DR DISPUTE_RECEIVABLE / CR CARD_SETTLEMENT_PAYABLE` (zero customer double-debit).
4. **HITL Investigation Workbench:** Open items track via `suspense_items` with optimistic `version` locking so two analysts can never double-resolve the same variance.

---

## 8. Transactional Outbox & Webhook Delivery

- **Claim-Commit -> HTTP Outside TX -> Fenced Update:** `worker` claims due rows from `webhook_deliveries` using `FOR UPDATE SKIP LOCKED` with a 30s `lease_token`, commits immediately, performs HTTP `POST` outside PostgreSQL, and updates delivery status fenced by `WHERE lease_token = $t` ([ADR-005](adr/005-webhook-delivery-deduplication-and-egress.md)).
- **Deduplication & Replay:** Preserves exact `event_id` and payload across retries and DLQ replay while generating fresh `t` + HMAC-SHA256 `v1=` signatures (supporting dual-secret rotation). The public lab targets the built-in deduplicating mock receiver.

---

## 9. Phased Execution Roadmap

1. **Milestone 1 — Core Ledger, Sealed Schema & Invariants:** SQL migrations (`0001+`), `internal/postgres`, `internal/ledger`, `6` `REPEATABLE READ` invariant checks, Acme Global Treasury seed, unit & integration tests.
2. **Milestone 2 — Card Auth, Auto-FX, Idempotency & Concurrency Lab:** `internal/authorization`, `internal/fx`, `internal/httpapi`, dual-layer idempotency, Chaos Scenarios 1–3 (`200x` double-spend, `25x` idempotency/tamper, opposing-FX + expiry deadlock torture).
3. **Milestone 3 — Resumable Clearing, 3-Way Recon & Outbox Worker:** `internal/clearing`, `internal/reconciliation`, `internal/webhooks`, `cmd/issuer worker`, Chaos Scenarios 4–5 (mid-batch crash resume + 3-way tie-out, post-accept webhook crash dedup).
4. **Milestone 4 — Next.js Operator Console & Benchmarks:** 4-screen Mercury/Stripe-grade UI in `web/`, Persistent 6/6 Invariant Strip, Guided Demo Strip, and measured sustained-load latency report in `docs/evidence.md`.

# Clearline

**Multi-Currency Corporate Card Issuing, Real-Time Authorization, Sealed Double-Entry Ledger & 3-Way Clearing Reconciliation**

Built with **Go**, **PostgreSQL 16**, and **Next.js** *(Wise-inspired Operator Console)*.

> **Build Stage:** **Complete (Milestones 1–4 Verified)** — Sealed PostgreSQL 16 double-entry core, real-time card authorization & Auto-FX engine, resumable T+1 clearing & 3-way reconciliation workbench, Claim-Commit-HTTP-Update outbox webhooks, Wise-inspired Next.js operator console, and 1,000-card HTTP sustained benchmark (`179.7 RPS`, `p99 = 39.47ms`, `0` deadlocks).

---

## 1. Watch a Card Authorization Race

Two corporate cards tied to the same **\$100.00 USD** (`10000` minor units) operating pocket attempt to authorize **\$80.00** (`8000`) at the exact same millisecond:

| Request | `Idempotency-Key` | Lock Acquired (Deterministic Order) | Available Balance Evaluated Under `FOR UPDATE` | Outcome | Resulting Balances (`Posted / Held / Available`) |
| :--- | :--- | :--- | :---: | :--- | :--- |
| **Card A (`$80.00`)** | `auth_req_a_01` | `card_spend_windows` -> `account_balances` | `$100.00 >= $80.00` | **`APPROVED` (`00`)** | `$100.00 / $80.00 / $20.00` |
| **Card B (`$80.00`)** | `auth_req_b_01` | Blocks behind Card A, wakes via PG `EvalPlanQual` | `$20.00 < $80.00` | **`DECLINED` (`51`)** | `$100.00 / $80.00 / $20.00` |

* **Zero ledger rows written at authorization:** Clearline uses **operational holds** (`card_authorizations.remaining_hold_amount` + `account_balances.pending_debit_total`), keeping the posted General Ledger strictly immutable and avoiding global settlement lock contention on the hot path.
* **Both decisions commit idempotently:** If Card B retries with the same `Idempotency-Key` (even after a top-up), it receives the exact persisted `DECLINED` decision; if it retries concurrently while in flight, `pg_try_advisory_xact_lock` immediately returns `409 Conflict`.

---

## 2. Follow the Money (T+0 Auth -> T+1 Clearing -> 3-Way Bank Tie-Out)

1. **Duplicate Network Capture Guard:** When Visa clears the winning **\$80.00** transaction (`CLR-1001`, `network_tx_id: vis_tx_0001`), Clearline atomically releases the `$80.00` operational hold, seals **one** balanced journal (`DR CUST_OPERATING $80.00` / `CR CARD_SETTLEMENT_PAYABLE $80.00`, plus `$1.40` interchange revenue), and leaves the customer pocket at **`$20.00` Posted / `$0.00` Held / `$20.00` Available**.
2. **Separately Evidenced Duplicate Charge (`CLR-1005`):** If a second distinct clearing line arrives later for the same economic event, Clearline **never double-debits the customer** and never drops the dollar from network settlement—it books `DR DISPUTE_RECEIVABLE $80.00` / `CR CARD_SETTLEMENT_PAYABLE $80.00` and opens a `DUPLICATE_PRESENTMENT` chargeback break.
3. **3-Way Reconciliation:** Every batch ties out across three independent artifacts ([`testdata/network/sample-clearing-batch.json`](testdata/network/sample-clearing-batch.json), [`testdata/network/sample-settlement-advice.json`](testdata/network/sample-settlement-advice.json), [`testdata/bank/sample-bank-statement.json`](testdata/bank/sample-bank-statement.json)):
   - Internal Ledger `CARD_SETTLEMENT_PAYABLE` (`$504.23` net)
   - Network Settlement Advice (`$538.50` gross presentments - `$25.00` refunds - `$9.27` interchange = **`$504.23`**)
   - Sponsor Bank FBO Wire Movement (`BNK-WIRE-9001`: `-$504.23` out of `1010:FBO_CASH:USD`)

---

## Operator Console Preview

Built with Next.js 15, React 19, Tailwind CSS, and `transitions.dev` micro-interactions over live Clearline API endpoints:

| Multi-Currency Accounts & POS Simulator | T+1 Settlement & 3-Way Break Workbench |
| :---: | :---: |
| ![Clearline Accounts Console](docs/screenshots/accounts-console.png) | ![Clearline Settlement & Reconciliation](docs/screenshots/settlement-recon.png) |

| Deterministic Chaos Lab & Outbox Dedup |
| :---: |
| ![Clearline Chaos Lab & Outbox](docs/screenshots/chaos-lab.png) |

---

## 3. Run It Locally

### Windows (PowerShell)
```powershell
# 1. Start PostgreSQL 16 (requires Docker Desktop running)
.\scripts\dev.ps1 up

# 2. Verify Go toolchain, vet, build, and all tests
.\scripts\dev.ps1 check

# 3. Seed Acme Global Treasury + 3 virtual cards + local webhook endpoints
.\scripts\dev.ps1 seed

# 4. Install frontend dependencies once, then run the Wise-inspired Operator Console
pnpm --dir web install
.\scripts\dev.ps1 api      # HTTP API & mock webhook receiver on :8080
.\scripts\dev.ps1 worker   # Hold expiry sweeper + outbox webhook dispatcher
.\scripts\dev.ps1 web      # Next.js 15 UI on http://localhost:3000

# 5. List/run Chaos Lab scenarios, run the 1,000-card HTTP benchmark, or run the 6-query audit
.\scripts\dev.ps1 lab
go run ./cmd/lab clearing-crash-3way
.\scripts\dev.ps1 bench
.\scripts\dev.ps1 audit
```

### Make (Linux / macOS / WSL)
```bash
make up
make vet && make build && make test
make lab
```

---

## 4. Architecture & Guarantees

```mermaid
flowchart LR
    POS["Card Network / POS Simulator"] -->|POST /v1/authorizations| API["Go Issuer Binary (api mode)"]
    API -->|auth_pool + SET LOCAL lock_timeout| PG[("PostgreSQL 16 (Sealed GL, Holds, Outbox)")]
    NET["Clearing Batch + Settlement Advice"] -->|Resumable Stage/Post| WRK["Go Issuer Binary (worker mode)"]
    WRK -->|worker_pool + SKIP LOCKED| PG
    BANK["Independent FBO Bank Statement"] --> RECON["3-Way Reconciliation & HITL Suspense"]
    RECON --> PG
    WRK -->|Claim -> HTTP Outside TX -> Fenced Update| WH["Mock Deduplicating Webhook Receiver"]
    UI["Next.js Operator Console (Milestone 4)"] --> API
```

### Six Database-Enforced & Snapshot-Verified Invariants
Every invariant is audited inside a single `BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY` transaction:
1. **Per-Currency Zero-Sum GL:** `SUM(DEBIT) - SUM(CREDIT) == 0` for every ISO-4217 currency in `ledger_entries`.
2. **Sealed Non-Empty Journals:** Every `ledger_transaction` has `>= 2` legs, balances per currency, and rejects post-commit balanced appends (`created_xid` seal + `UPDATE`/`DELETE` triggers).
3. **Zero-Drift Balance Projection:** `account_balances.posted_*_total == SUM(ledger_entries)` for every account.
4. **Hold Conservation:** `account_balances.pending_debit_total == SUM(active card_authorizations.remaining_hold_amount)`.
5. **FBO Safeguarding Floor:** `CUST_OPERATING` never drops below `0`; unavoidable clearing shortfalls route to `CUST_OVERDRAFT_RECEIVABLE` (`ASSET`) backed by `ISSUER_OPERATING_CASH`.
6. **Suspense & 3-Way Tie-Out:** `RECON_SUSPENSE` matches open `suspense_items`, and finalized clearing batches tie to network advice and FBO bank wires.

---

## 5. Evidence, Documentation & Limits

| Document | Purpose |
| :--- | :--- |
| [Architecture Specification (RFC v3)](docs/architecture.md) | Complete system design, Chart of Accounts, global lock hierarchy, FX cumulative allocation, and Milestone 1–4 roadmap |
| [Double-Entry Posting Rules](docs/posting-rules.md) | Penny-exact worked journals for auth/capture, partial FX captures, rounding dust, overdraft safeguarding, duplicates, and suspense |
| [Verification, Chaos & Evidence](docs/evidence.md) | The 6 `REPEATABLE READ` SQL proofs, 6 deterministic chaos/crash scenarios, p99 benchmark boundary, and scope limits |
| [OpenAPI 3.1 Contract](api/openapi.yaml) | HTTP endpoints, idempotency headers, string-encoded integer minor units |
| [ADRs 001–005](docs/adr/001-go-and-postgres-transaction-boundary.md) | Architecture Decision Records covering Postgres transaction boundaries, operational holds, FX pricing, 3-way recon & FBO, and webhooks |

### Honest Simulation Boundaries
* **Simulated External Rails:** Card network messages (ISO-style JSON), clearing batches, settlement advices, FBO bank statements, and the webhook receiver are local/deterministic simulations—Clearline does not connect to live Visa/Mastercard BINs or sponsor bank Fedwire APIs.
* **Supported Card Lifecycle:** Single-message-free dual-message flow (`AUTHORIZED`, `PARTIALLY_CAPTURED`, `CAPTURED`, `REVERSED`, `EXPIRED`, `DECLINED`, `FORCED_POST`). Incremental auth and live Redis rate-limiting are documented in ADRs for scale-out beyond V1.

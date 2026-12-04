# SQL Migrations

Forward-only, numbered raw SQL migrations (`0001_...sql`, `0002_...sql`, ...) applied in strict ascending order during Milestone 1+.

## Database-Enforced Financial Invariants
1. **Strict Minor Units:** All monetary quantities use PostgreSQL `BIGINT` minor units (never `FLOAT` or `REAL`).
2. **Append-Only Sealed Ledger:** `BEFORE UPDATE OR DELETE` triggers block mutations on `ledger_transactions` and `ledger_entries`. Each transaction is sealed atomically upon commit (`created_xid = pg_current_xact_id()`, `sealed_at`), rejecting late post-commit appends to previously committed journals.
3. **Per-Currency Zero-Sum Conservation:** `DEFERRABLE INITIALLY DEFERRED` constraint triggers on **both** `ledger_transactions` and `ledger_entries` verify `SUM(signed_amount) == 0` and `COUNT(*) >= 2` grouped by `(transaction_id, currency)` at `COMMIT`.
4. **FBO Safeguarding Floor:** `CUST_OPERATING` liability accounts enforce a hard non-negative posted balance floor (`>= 0`); unavoidable clearing shortfalls route to `CUST_OVERDRAFT_RECEIVABLE` (`ASSET`).

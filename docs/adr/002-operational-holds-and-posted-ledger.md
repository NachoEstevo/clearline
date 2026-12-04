# ADR-002: Operational Holds + Sealed Posted-Only Immutable Ledger (Option A)

- **Status:** Accepted
- **Date:** 2026-12-04

## Context
Dual-message card issuing creates temporary encumbrances (`AUTHORIZED` holds) that frequently differ from final settlement (`CLEARED`) due to restaurant tips, partial captures, 7-day expiries, and cross-currency FX drift. We compared:
- **Option A:** Operational `card_authorizations (remaining_hold_amount)` + `account_balances.pending_debit_total` + strictly Posted-Only immutable GL.
- **Option B:** Two-phase `PENDING` / `POSTED` ledger rows (mutating or archiving rows at clearing).
- **Option C:** Dual customer sub-accounts (`OPERATING` <-> `CARD_HOLD`) posted into the GL at authorization time.

## Decision
Adopt **Option A** with **database-enforced sealing** on the General Ledger:
1. Authorizations mutate only `card_authorizations` and `account_balances.pending_debit_total` (zero GL writes at T0).
2. Clearing, refunds, and reconciliation adjustments write exclusively to `ledger_transactions` and `ledger_entries`.
3. `ledger_transactions` and `ledger_entries` prohibit `UPDATE` and `DELETE` via triggers, enforce per-currency zero-sum (`SUM(DR) == SUM(CR)` and `COUNT(*) >= 2`) via `DEFERRABLE INITIALLY DEFERRED` triggers on **both** tables, and seal every journal using `created_xid = pg_current_xact_id()` so post-commit balanced appends to old journals are rejected at the database layer.

## Tradeoffs
- **Pros:** Keeps the authorization hot path to customer-scoped row locks (never locking global `CARD_SETTLEMENT_PAYABLE` or `FX_BRIDGE` at T0), preserves GAAP purity of the GL, and handles partial captures/expiries cleanly via `remaining_hold_amount`.
- **Cons:** Requires verifying that `account_balances.pending_debit_total` never drifts from `SUM(active card_authorizations.remaining_hold_amount)`. Mitigated via strict single-repository mutations and Invariant #4 inside our `REPEATABLE READ` audit snapshot.

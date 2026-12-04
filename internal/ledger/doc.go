// Package ledger is the sole writer to the sealed, posted-only immutable
// double-entry general ledger. It enforces integer minor units, per-currency
// zero-sum journal creation and atomic sealing, and coupled updates to
// account_balances projections.
package ledger

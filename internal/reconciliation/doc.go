// Package reconciliation performs 3-way matching across the internal ledger,
// independent network settlement advice, and FBO bank statement movements.
// It classifies the 5 canonical break classes, tracks open exposure in
// suspense_items with optimistic version locking, and posts audited
// compensating journal entries.
package reconciliation

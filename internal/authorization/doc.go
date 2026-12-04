// Package authorization owns real-time card authorization decisions,
// operational hold creation, spend-window enforcement, global lock ordering,
// and domain SQL queries for card_authorizations and card_spend_windows.
//
// Authorizations operate strictly under Option A (operational holds +
// account_balances.pending_debit_total) and never write to the posted GL.
package authorization

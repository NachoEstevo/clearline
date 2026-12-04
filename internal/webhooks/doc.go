// Package webhooks implements transactional outbox fan-out, Claim-Commit ->
// HTTP POST -> Fenced Update delivery using FOR UPDATE SKIP LOCKED leases,
// Stripe-style dual-key HMAC-SHA256 signatures, DLQ replay, and the built-in
// deduplicating mock receiver for crash-recovery testing.
package webhooks

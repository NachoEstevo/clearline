# ADR-005: Transactional Outbox Delivery, Receiver Deduplication, and Egress Controls

- **Status:** Accepted
- **Date:** 2026-12-04

## Context
Emitting webhooks directly during authorization or clearing causes dual-write inconsistencies and violates `<50ms` latency budgets. Holding PostgreSQL `FOR UPDATE SKIP LOCKED` transactions open during outbound HTTP calls exhausts DB pools and stalls `VACUUM`. Furthermore, even with DB lease fencing, a worker crash *after* the receiver accepts HTTP `200` and *before* local DB acknowledgement causes at-least-once redelivery.

## Decision
1. **Claim-Commit -> HTTP Outside TX -> Fenced Update:** `worker` claims due `webhook_deliveries` rows via `FOR UPDATE SKIP LOCKED` stamping a 30s `lease_token` and commits immediately; performs HTTP `POST` (5s timeout, redirects disabled) outside any DB transaction; updates status in a second short transaction fenced by `WHERE lease_token = $1`.
2. **Idempotent Delivery Contract:** Preserve the exact `event_id` and raw JSON payload across automatic retries and DLQ replays while minting a fresh timestamp `t` and Stripe-style `X-Signature: t=...,v1=...` HMAC-SHA256 signature (supporting dual-secret rotation).
3. **End-to-End Crash Proof:** The built-in mock receiver persists `event_id` durably (`UNIQUE`) so post-accept worker crashes produce `2` deliveries and `1` receiver side effect.
4. **Egress Scope in V1:** The public Chaos Lab restricts outbound deliveries to the built-in mock receiver with private-CIDR/redirect rejection.

## V2 Production Hardening
When delivering to arbitrary customer-supplied URLs in production, route outbound webhook traffic through a dedicated egress proxy (e.g., Smokescreen/Envoy) that performs DNS resolution and CIDR enforcement at socket-connect time to prevent DNS-rebinding SSRF attacks.

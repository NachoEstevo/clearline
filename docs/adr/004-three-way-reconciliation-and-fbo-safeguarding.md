# ADR-004: Resumable Clearing, 3-Way Reconciliation, and FBO Safeguarding

- **Status:** Accepted
- **Date:** 2026-12-04

## Context
Card-network clearing presentments (`T+1/T+2`) are non-declinable financial obligations. Naive reconciliation designs fail in three ways: (1) rejecting a partially processed file on retry strands lines `501..N`; (2) dropping duplicate presentments or validating only against clearing-file net totals masks FBO wire breaks; and (3) allowing `CUST_OPERATING` to go negative commingles other customers' FBO deposits to fund an insolvent customer's forced-post.

## Decision
1. **Resumable Two-Stage Clearing:** Stage batches keyed by `file_sha256` (`STAGED -> PROCESSING -> FINALIZED`). Re-running an interrupted batch resumes remaining `STAGED` records (each in its own short ACID transaction) and finalizes once; `FINALIZED` batches no-op idempotently.
2. **True 3-Way Reconciliation:** Tie out (a) Internal GL (`CARD_SETTLEMENT_PAYABLE`, `INTERCHANGE_REVENUE`, `FBO_CASH`), (b) Independent Network Settlement Advice (gross debits, gross credits, counts, fees, net), and (c) Independent Bank Statement Wire Movements by currency and value date.
3. **Explicit Duplicate & Suspense Accounting:**
   - Economic event replays post `0` entries.
   - Separately evidenced duplicate network charges included in the network wire book `DR DISPUTE_RECEIVABLE / CR CARD_SETTLEMENT_PAYABLE` (never double-debiting the customer).
   - Unmatched/excess variances book to `RECON_SUSPENSE` and create an optimistic-locked (`version`) `suspense_items` record for audited HITL resolution.
4. **FBO Safeguarding Floor (`>= 0`):** `CUST_OPERATING` never goes negative. Any unavoidable clearing shortfall posts to `CUST_OVERDRAFT_RECEIVABLE` (`ASSET`), matched by an explicit `DR FBO_CASH / CR ISSUER_OPERATING_CASH` funding entry so FBO cash remains 100% segregated.

## Tradeoffs
Adds `CUST_OVERDRAFT_RECEIVABLE`, `DISPUTE_RECEIVABLE`, and `suspense_items` workflow complexity, which directly reflects authentic institutional ledger/reconciliation practice.

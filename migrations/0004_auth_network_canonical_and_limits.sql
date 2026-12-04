-- Migration 0004: Store canonical request hash, immutable initial decision
-- response, and remaining limit reservation on card_authorizations.

ALTER TABLE public.card_authorizations
    ADD COLUMN canonical_request_hash       BYTEA NULL,
    ADD COLUMN initial_decision_response    JSONB NULL,
    ADD COLUMN remaining_limit_amount_minor BIGINT NOT NULL DEFAULT 0 CHECK (remaining_limit_amount_minor >= 0);

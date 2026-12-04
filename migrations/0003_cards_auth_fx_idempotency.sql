-- Migration 0003: Cards, Spend Windows, FX Quotes, Expanded Card Authorizations,
-- HTTP Idempotency Keys, and Transactional Outbox Events (Milestone 2).

CREATE TABLE public.fx_quotes (
    id                 UUID PRIMARY KEY,
    base_currency      CHAR(3) NOT NULL REFERENCES public.currencies(code),
    quote_currency     CHAR(3) NOT NULL REFERENCES public.currencies(code),
    mid_rate_scaled    BIGINT NOT NULL CHECK (mid_rate_scaled > 0), -- scaled by 10^8
    default_spread_bps INT NOT NULL DEFAULT 50 CHECK (default_spread_bps >= 0),
    quoted_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at         TIMESTAMPTZ NOT NULL,
    UNIQUE (base_currency, quote_currency),
    CHECK (base_currency <> quote_currency)
);

INSERT INTO public.fx_quotes (id, base_currency, quote_currency, mid_rate_scaled, default_spread_bps, expires_at) VALUES
    ('0193a001-0000-7000-8000-000000000001', 'EUR', 'USD', 110001000,   50, now() + interval '365 days'),
    ('0193a001-0000-7000-8000-000000000002', 'USD', 'EUR', 90908000,    50, now() + interval '365 days'),
    ('0193a001-0000-7000-8000-000000000003', 'GBP', 'USD', 127500000,   50, now() + interval '365 days'),
    ('0193a001-0000-7000-8000-000000000004', 'USD', 'GBP', 78431373,    50, now() + interval '365 days'),
    ('0193a001-0000-7000-8000-000000000005', 'EUR', 'GBP', 86275000,    50, now() + interval '365 days'),
    ('0193a001-0000-7000-8000-000000000006', 'GBP', 'EUR', 115908000,   50, now() + interval '365 days'),
    ('0193a001-0000-7000-8000-000000000007', 'JPY', 'USD', 666667,      50, now() + interval '365 days'),
    ('0193a001-0000-7000-8000-000000000008', 'USD', 'JPY', 15000000000, 50, now() + interval '365 days'),
    ('0193a001-0000-7000-8000-000000000009', 'KWD', 'USD', 326000000,   50, now() + interval '365 days'),
    ('0193a001-0000-7000-8000-000000000010', 'USD', 'KWD', 30674847,    50, now() + interval '365 days')
ON CONFLICT (base_currency, quote_currency) DO NOTHING;

CREATE TABLE public.cards (
    id                  UUID PRIMARY KEY,
    organization_id     UUID NOT NULL,
    cardholder_name     TEXT NOT NULL,
    last4               CHAR(4) NOT NULL,
    base_currency       CHAR(3) NOT NULL REFERENCES public.currencies(code),
    fallback_currencies CHAR(3)[] NOT NULL DEFAULT ARRAY['USD', 'EUR', 'GBP']::CHAR(3)[],
    limit_currency      CHAR(3) NOT NULL REFERENCES public.currencies(code),
    per_tx_limit_minor  BIGINT NOT NULL CHECK (per_tx_limit_minor > 0),
    daily_limit_minor   BIGINT NOT NULL CHECK (daily_limit_minor > 0),
    monthly_limit_minor BIGINT NOT NULL CHECK (monthly_limit_minor > 0),
    blocked_mccs        TEXT[] NOT NULL DEFAULT ARRAY[]::TEXT[],
    blocked_countries   CHAR(2)[] NOT NULL DEFAULT ARRAY[]::CHAR(2)[],
    status              TEXT NOT NULL DEFAULT 'ACTIVE' CHECK (status IN ('ACTIVE', 'FROZEN', 'CANCELLED')),
    created_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (organization_id, id)
);

CREATE INDEX idx_cards_org ON public.cards (organization_id);

CREATE TABLE public.card_spend_windows (
    card_id      UUID NOT NULL REFERENCES public.cards(id),
    window_type  TEXT NOT NULL CHECK (window_type IN ('DAILY', 'MONTHLY')),
    window_start TIMESTAMPTZ NOT NULL,
    currency     CHAR(3) NOT NULL REFERENCES public.currencies(code),
    spent_minor  BIGINT NOT NULL DEFAULT 0 CHECK (spent_minor >= 0),
    PRIMARY KEY (card_id, window_type, window_start)
);

-- Add columns nullable first so a populated Milestone 1 database upgrades cleanly.
ALTER TABLE public.card_authorizations
    ALTER COLUMN funding_account_id DROP NOT NULL,
    ALTER COLUMN funding_currency DROP NOT NULL,
    ADD COLUMN organization_id UUID NULL,
    ADD COLUMN merchant_id TEXT NULL,
    ADD COLUMN mcc CHAR(4) NULL,
    ADD COLUMN merchant_country CHAR(2) NULL,
    ADD COLUMN decision TEXT NULL,
    ADD COLUMN response_code CHAR(2) NULL,
    ADD COLUMN decline_reason TEXT NULL,
    ADD COLUMN auth_code TEXT NULL,
    ADD COLUMN fx_quote_id UUID NULL REFERENCES public.fx_quotes(id),
    ADD COLUMN mid_rate_scaled BIGINT NOT NULL DEFAULT 100000000 CHECK (mid_rate_scaled > 0),
    ADD COLUMN customer_rate_scaled BIGINT NOT NULL DEFAULT 100000000 CHECK (customer_rate_scaled > 0),
    ADD COLUMN spread_bps INT NOT NULL DEFAULT 0 CHECK (spread_bps >= 0),
    ADD COLUMN volatility_buffer_minor BIGINT NOT NULL DEFAULT 0 CHECK (volatility_buffer_minor >= 0),
    ADD COLUMN captured_merchant_amount_minor BIGINT NOT NULL DEFAULT 0 CHECK (captured_merchant_amount_minor >= 0),
    ADD COLUMN allocated_customer_minor BIGINT NOT NULL DEFAULT 0 CHECK (allocated_customer_minor >= 0),
    ADD COLUMN allocated_bridge_minor BIGINT NOT NULL DEFAULT 0 CHECK (allocated_bridge_minor >= 0),
    ADD COLUMN allocated_spread_minor BIGINT NOT NULL DEFAULT 0 CHECK (allocated_spread_minor >= 0),
    ADD COLUMN allocated_rounding_minor BIGINT NOT NULL DEFAULT 0,
    ADD COLUMN limit_currency CHAR(3) NULL REFERENCES public.currencies(code),
    ADD COLUMN limit_amount_minor BIGINT NOT NULL DEFAULT 0 CHECK (limit_amount_minor >= 0),
    ADD COLUMN daily_window_start TIMESTAMPTZ NULL,
    ADD COLUMN monthly_window_start TIMESTAMPTZ NULL,
    ADD COLUMN version BIGINT NOT NULL DEFAULT 0 CHECK (version >= 0);

-- Backfill any pre-existing Milestone 1 rows safely before applying NOT NULL / FK constraints.
INSERT INTO public.cards (
    id, organization_id, cardholder_name, last4, base_currency,
    limit_currency, per_tx_limit_minor, daily_limit_minor, monthly_limit_minor, status
)
SELECT DISTINCT
    ca.card_id,
    COALESCE(a.organization_id, '00000000-0000-0000-0000-000000000000'::uuid),
    'Migrated Card',
    '0000',
    ca.funding_currency,
    ca.funding_currency,
    100000000,
    100000000,
    1000000000,
    'ACTIVE'
FROM public.card_authorizations ca
JOIN public.accounts a ON a.id = ca.funding_account_id
ON CONFLICT (id) DO NOTHING;

UPDATE public.card_authorizations ca
SET
    organization_id = c.organization_id,
    merchant_id = COALESCE(ca.merchant_id, 'migrated_merchant'),
    mcc = COALESCE(ca.mcc, '0000'),
    merchant_country = COALESCE(ca.merchant_country, 'US'),
    decision = CASE WHEN ca.status = 'DECLINED' THEN 'DECLINED' ELSE 'APPROVED' END,
    response_code = CASE WHEN ca.status = 'DECLINED' THEN '51' ELSE '00' END
FROM public.cards c
WHERE c.id = ca.card_id
  AND ca.organization_id IS NULL;

ALTER TABLE public.card_authorizations
    ALTER COLUMN organization_id SET NOT NULL,
    ALTER COLUMN merchant_id SET NOT NULL,
    ALTER COLUMN mcc SET NOT NULL,
    ALTER COLUMN merchant_country SET NOT NULL,
    ALTER COLUMN decision SET NOT NULL,
    ALTER COLUMN response_code SET NOT NULL,
    ADD CONSTRAINT chk_card_auth_decision CHECK (decision IN ('APPROVED', 'DECLINED')),
    ADD CONSTRAINT chk_decision_status_consistency CHECK ((decision = 'DECLINED') = (status = 'DECLINED')),
    ADD CONSTRAINT fk_card_authorizations_org_card FOREIGN KEY (organization_id, card_id)
        REFERENCES public.cards(organization_id, id),
    ADD CONSTRAINT chk_non_declined_requires_funding_pocket CHECK (
        status = 'DECLINED' OR (funding_account_id IS NOT NULL AND funding_currency IS NOT NULL)
    );

CREATE INDEX idx_card_authorizations_expiry
    ON public.card_authorizations (expires_at)
    WHERE status IN ('AUTHORIZED', 'PARTIALLY_CAPTURED');

CREATE INDEX idx_card_authorizations_card_created
    ON public.card_authorizations (card_id, created_at DESC);

CREATE TABLE public.card_authorization_events (
    id               UUID PRIMARY KEY,
    authorization_id UUID NOT NULL REFERENCES public.card_authorizations(id),
    event_type       TEXT NOT NULL,
    delta_hold_minor BIGINT NOT NULL,
    metadata         JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX idx_card_auth_events_auth ON public.card_authorization_events (authorization_id, created_at ASC);

CREATE TABLE public.idempotency_keys (
    organization_id UUID NOT NULL,
    endpoint        TEXT NOT NULL,
    idempotency_key TEXT NOT NULL,
    request_hash    BYTEA NOT NULL,
    response_status SMALLINT NOT NULL,
    response_body   JSONB NOT NULL,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at      TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (organization_id, endpoint, idempotency_key)
);

CREATE INDEX idx_idempotency_keys_expires_at ON public.idempotency_keys (expires_at);

CREATE TABLE public.outbox_events (
    id              UUID PRIMARY KEY,
    organization_id UUID NOT NULL,
    aggregate_type  TEXT NOT NULL,
    aggregate_id    UUID NOT NULL,
    event_type      TEXT NOT NULL,
    payload         JSONB NOT NULL,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    dispatched_at   TIMESTAMPTZ NULL
);

CREATE INDEX idx_outbox_events_pending
    ON public.outbox_events (created_at ASC)
    WHERE dispatched_at IS NULL;

-- Migration 0005: Resumable Clearing Records, 3-Way Reconciliation Breaks,
-- Independent Network Advice & Bank Movements, Audit Events, and Outbox Webhooks (Milestone 3).

ALTER TABLE public.suspense_items
    ADD COLUMN direction       TEXT NOT NULL DEFAULT 'DEBIT' CHECK (direction IN ('DEBIT', 'CREDIT')),
    ADD COLUMN organization_id UUID NULL,
    ADD COLUMN card_id         UUID NULL REFERENCES public.cards(id);

ALTER TABLE public.clearing_batches
    ADD COLUMN excluded_net_settlement_minor BIGINT NOT NULL DEFAULT 0;

ALTER TABLE public.card_authorizations
    DROP CONSTRAINT chk_decision_status_consistency,
    ADD CONSTRAINT chk_decision_status_consistency CHECK (
        (decision = 'DECLINED' AND status IN ('DECLINED', 'FORCED_POST'))
        OR (decision = 'APPROVED' AND status <> 'DECLINED')
    );

CREATE TABLE public.clearing_records (
    id                       UUID PRIMARY KEY,
    batch_id                 UUID NOT NULL REFERENCES public.clearing_batches(id),
    line_number              INT NOT NULL CHECK (line_number > 0),
    clearing_id              TEXT NOT NULL,
    network                  TEXT NOT NULL,
    network_tx_id            TEXT NOT NULL,
    arn                      TEXT NOT NULL,
    auth_code                TEXT NULL,
    card_id                  UUID NULL REFERENCES public.cards(id),
    merchant_id              TEXT NOT NULL,
    mcc                      CHAR(4) NOT NULL,
    merchant_amount_minor    BIGINT NOT NULL,
    merchant_currency        CHAR(3) NOT NULL REFERENCES public.currencies(code),
    settlement_amount_minor  BIGINT NOT NULL,
    settlement_currency      CHAR(3) NOT NULL REFERENCES public.currencies(code),
    interchange_fee_minor    BIGINT NOT NULL DEFAULT 0,
    clearing_timestamp       TIMESTAMPTZ NOT NULL,
    record_type              TEXT NOT NULL CHECK (record_type IN ('PRESENTMENT', 'REFUND', 'REVERSAL')),
    partial_indicator        TEXT NOT NULL CHECK (partial_indicator IN ('FINAL', 'PARTIAL')),
    payload_sha256           BYTEA NOT NULL,
    status                   TEXT NOT NULL DEFAULT 'STAGED' CHECK (
        status IN ('STAGED', 'POSTED', 'SUSPENDED', 'DUPLICATE_IGNORED', 'QUARANTINED')
    ),
    matched_authorization_id UUID NULL REFERENCES public.card_authorizations(id),
    ledger_transaction_id    UUID NULL REFERENCES public.ledger_transactions(id),
    processed_at             TIMESTAMPTZ NULL,
    created_at               TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (batch_id, line_number)
);

CREATE INDEX idx_clearing_records_staged
    ON public.clearing_records (batch_id, line_number ASC)
    WHERE status = 'STAGED';

CREATE INDEX idx_clearing_records_network_id
    ON public.clearing_records (network, clearing_id);

CREATE INDEX idx_clearing_records_arn
    ON public.clearing_records (network, arn, record_type);

CREATE TABLE public.reconciliation_breaks (
    id                    UUID PRIMARY KEY,
    clearing_record_id    UUID NULL REFERENCES public.clearing_records(id),
    suspense_item_id      UUID NULL REFERENCES public.suspense_items(id),
    authorization_id      UUID NULL REFERENCES public.card_authorizations(id),
    break_code            TEXT NOT NULL CHECK (
        break_code IN (
            'OVER_CAPTURE_TIP',
            'UNMATCHED_FORCED_POST',
            'DUPLICATE_PRESENTMENT',
            'EXPIRED_AUTH_CLEARED',
            'FX_VARIANCE_EXCEEDED',
            'BATCH_CONTROL_TOTAL_MISMATCH'
        )
    ),
    severity              TEXT NOT NULL CHECK (severity IN ('INFO', 'MEDIUM', 'HIGH', 'CRITICAL')),
    status                TEXT NOT NULL CHECK (
        status IN (
            'OPEN',
            'INVESTIGATING',
            'RESOLVED_AUTO',
            'RESOLVED_POSTED',
            'RESOLVED_CHARGEBACK',
            'RESOLVED_WRITEOFF',
            'DISMISSED'
        )
    ),
    currency              CHAR(3) NOT NULL REFERENCES public.currencies(code),
    variance_amount_minor BIGINT NOT NULL,
    details               JSONB NOT NULL DEFAULT '{}'::jsonb,
    resolution_journal_id UUID NULL REFERENCES public.ledger_transactions(id),
    version               BIGINT NOT NULL DEFAULT 0 CHECK (version >= 0),
    created_at            TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at            TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX idx_recon_breaks_status ON public.reconciliation_breaks (status, created_at DESC);

CREATE TABLE public.network_settlement_advices (
    id                         UUID PRIMARY KEY,
    advice_id                  TEXT NOT NULL UNIQUE,
    network                    TEXT NOT NULL,
    batch_id                   TEXT NOT NULL,
    value_date                 DATE NOT NULL,
    settlement_currency        CHAR(3) NOT NULL REFERENCES public.currencies(code),
    record_count               INT NOT NULL,
    gross_presentments_minor   BIGINT NOT NULL,
    gross_refunds_minor        BIGINT NOT NULL,
    net_principal_minor        BIGINT NOT NULL,
    net_interchange_minor      BIGINT NOT NULL,
    net_settlement_wire_minor  BIGINT NOT NULL,
    wire_reference             TEXT NOT NULL,
    created_at                 TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE public.bank_statement_movements (
    id             UUID PRIMARY KEY,
    statement_id   TEXT NOT NULL,
    movement_id    TEXT NOT NULL UNIQUE,
    wire_reference TEXT NOT NULL,
    direction      TEXT NOT NULL CHECK (direction IN ('DEBIT', 'CREDIT')),
    amount_minor   BIGINT NOT NULL CHECK (amount_minor > 0),
    currency       CHAR(3) NOT NULL REFERENCES public.currencies(code),
    value_date     DATE NOT NULL,
    counterparty   TEXT NOT NULL,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE public.audit_events (
    id                    UUID PRIMARY KEY,
    actor_id              TEXT NOT NULL,
    entity_type           TEXT NOT NULL,
    entity_id             UUID NOT NULL,
    action                TEXT NOT NULL,
    reason_code           TEXT NOT NULL,
    note                  TEXT NULL,
    ledger_transaction_id UUID NULL REFERENCES public.ledger_transactions(id),
    before_snapshot       JSONB NOT NULL DEFAULT '{}'::jsonb,
    after_snapshot        JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at            TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE public.webhook_endpoints (
    id                   UUID PRIMARY KEY,
    organization_id      UUID NOT NULL,
    url                  TEXT NOT NULL,
    primary_secret       TEXT NOT NULL,
    previous_secret      TEXT NULL,
    enabled              BOOLEAN NOT NULL DEFAULT TRUE,
    consecutive_failures INT NOT NULL DEFAULT 0 CHECK (consecutive_failures >= 0),
    circuit_open_until   TIMESTAMPTZ NULL,
    created_at           TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE public.webhook_deliveries (
    id              UUID PRIMARY KEY,
    outbox_event_id UUID NOT NULL REFERENCES public.outbox_events(id),
    endpoint_id     UUID NOT NULL REFERENCES public.webhook_endpoints(id),
    status          TEXT NOT NULL CHECK (status IN ('PENDING', 'IN_FLIGHT', 'DELIVERED', 'FAILED_DLQ')),
    attempt_count   INT NOT NULL DEFAULT 0 CHECK (attempt_count >= 0),
    next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    lease_token     UUID NULL,
    lease_expires_at TIMESTAMPTZ NULL,
    last_http_code  INT NULL,
    last_error      TEXT NULL,
    delivered_at    TIMESTAMPTZ NULL,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (outbox_event_id, endpoint_id)
);

CREATE INDEX idx_webhook_deliveries_due
    ON public.webhook_deliveries (next_attempt_at ASC)
    WHERE status IN ('PENDING', 'IN_FLIGHT');

CREATE TABLE public.mock_webhook_receipts (
    id                 UUID PRIMARY KEY,
    event_id           UUID NOT NULL UNIQUE,
    event_type         TEXT NOT NULL,
    signature_verified BOOLEAN NOT NULL,
    delivery_count     INT NOT NULL DEFAULT 1 CHECK (delivery_count >= 1),
    payload            JSONB NOT NULL,
    received_at        TIMESTAMPTZ NOT NULL DEFAULT now()
);

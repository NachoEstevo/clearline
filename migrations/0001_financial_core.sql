-- Clearline Financial Core Schema (Milestone 1)
-- Enforces:
--   1. Integer minor units (BIGINT) & ISO-4217 currency isolation
--   2. Append-only sealed General Ledger (blocks UPDATE, DELETE, TRUNCATE, and post-seal appends)
--   3. Single-pass O(N) per-currency zero-sum conservation at journal seal + COMMIT seal check
--   4. Atomic trigger-coupled account_balances updates (zero drift even on raw SQL inserts)
--   5. FBO safeguarding non-negative posted balance floor

CREATE TABLE IF NOT EXISTS schema_migrations (
    version    TEXT PRIMARY KEY,
    applied_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE currencies (
    code                CHAR(3) PRIMARY KEY,
    minor_unit_exponent SMALLINT NOT NULL CHECK (minor_unit_exponent BETWEEN 0 AND 8)
);

INSERT INTO currencies (code, minor_unit_exponent) VALUES
    ('USD', 2),
    ('EUR', 2),
    ('GBP', 2),
    ('JPY', 0),
    ('KWD', 3)
ON CONFLICT (code) DO NOTHING;

CREATE TYPE account_category AS ENUM (
    'ASSET',
    'LIABILITY',
    'EQUITY',
    'REVENUE',
    'EXPENSE',
    'TRADING',
    'SUSPENSE'
);

CREATE TYPE entry_direction AS ENUM ('DEBIT', 'CREDIT');
CREATE TYPE normal_balance_policy AS ENUM ('DEBIT', 'CREDIT', 'CONTRA');

CREATE TABLE accounts (
    id                          UUID PRIMARY KEY,
    code                        TEXT NOT NULL UNIQUE,
    organization_id             UUID NULL,
    category                    account_category NOT NULL,
    normal_balance              normal_balance_policy NOT NULL,
    currency                    CHAR(3) NOT NULL REFERENCES currencies(code),
    is_system_account           BOOLEAN NOT NULL DEFAULT FALSE,
    enforce_non_negative_posted BOOLEAN NOT NULL DEFAULT FALSE,
    status                      TEXT NOT NULL DEFAULT 'ACTIVE' CHECK (status IN ('ACTIVE', 'FROZEN', 'CLOSED')),
    created_at                  TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (id, currency),
    UNIQUE (id, currency, normal_balance, is_system_account, enforce_non_negative_posted),
    CONSTRAINT chk_account_category_normal_balance CHECK (
        (category IN ('ASSET', 'EXPENSE') AND normal_balance = 'DEBIT') OR
        (category IN ('LIABILITY', 'EQUITY', 'REVENUE') AND normal_balance = 'CREDIT') OR
        (category IN ('TRADING', 'SUSPENSE') AND normal_balance = 'CONTRA')
    ),
    CONSTRAINT chk_non_negative_requires_directional_normal CHECK (
        NOT enforce_non_negative_posted OR normal_balance IN ('DEBIT', 'CREDIT')
    )
);

-- Separated from accounts metadata to isolate hot balance row locks and MVCC bloat.
-- Five-column composite FK guarantees balance metadata can never disagree with accounts.
CREATE TABLE account_balances (
    account_id                  UUID PRIMARY KEY,
    currency                    CHAR(3) NOT NULL,
    normal_balance              normal_balance_policy NOT NULL,
    is_system_account           BOOLEAN NOT NULL DEFAULT FALSE,
    enforce_non_negative_posted BOOLEAN NOT NULL DEFAULT FALSE,
    posted_debit_total          BIGINT NOT NULL DEFAULT 0 CHECK (posted_debit_total >= 0),
    posted_credit_total         BIGINT NOT NULL DEFAULT 0 CHECK (posted_credit_total >= 0),
    pending_debit_total         BIGINT NOT NULL DEFAULT 0 CHECK (pending_debit_total >= 0),
    pending_credit_total        BIGINT NOT NULL DEFAULT 0 CHECK (pending_credit_total >= 0),
    version                     BIGINT NOT NULL DEFAULT 0 CHECK (version >= 0),
    updated_at                  TIMESTAMPTZ NOT NULL DEFAULT now(),
    FOREIGN KEY (account_id, currency, normal_balance, is_system_account, enforce_non_negative_posted)
        REFERENCES accounts(id, currency, normal_balance, is_system_account, enforce_non_negative_posted),
    CONSTRAINT chk_non_negative_posted_floor CHECK (
        NOT enforce_non_negative_posted OR (
            (normal_balance = 'CREDIT' AND posted_credit_total >= posted_debit_total) OR
            (normal_balance = 'DEBIT' AND posted_debit_total >= posted_credit_total)
        )
    )
);

CREATE INDEX idx_account_balances_lock_order
    ON account_balances (is_system_account ASC, account_id ASC);

CREATE TABLE ledger_transactions (
    id                      UUID PRIMARY KEY,
    idempotency_key         TEXT NULL UNIQUE,
    transaction_type        TEXT NOT NULL,
    reference_type          TEXT NOT NULL,
    reference_id            TEXT NOT NULL,
    reverses_transaction_id UUID NULL UNIQUE REFERENCES ledger_transactions(id),
    created_xid             xid8 NOT NULL DEFAULT pg_current_xact_id(),
    sealed                  BOOLEAN NOT NULL DEFAULT FALSE,
    sealed_at               TIMESTAMPTZ NULL,
    effective_at            TIMESTAMPTZ NOT NULL,
    posted_at               TIMESTAMPTZ NOT NULL DEFAULT now(),
    metadata                JSONB NOT NULL DEFAULT '{}'::jsonb
);

CREATE TABLE ledger_entries (
    id                       UUID PRIMARY KEY,
    transaction_id           UUID NOT NULL REFERENCES ledger_transactions(id),
    account_id               UUID NOT NULL,
    currency                 CHAR(3) NOT NULL,
    direction                entry_direction NOT NULL,
    amount                   BIGINT NOT NULL CHECK (amount > 0),
    account_sequence         BIGINT NOT NULL CHECK (account_sequence > 0),
    resulting_posted_balance BIGINT NOT NULL,
    created_at               TIMESTAMPTZ NOT NULL DEFAULT now(),
    FOREIGN KEY (account_id, currency) REFERENCES accounts(id, currency),
    UNIQUE (account_id, account_sequence)
);

CREATE INDEX idx_ledger_entries_tx ON ledger_entries (transaction_id);
CREATE INDEX idx_ledger_entries_currency ON ledger_entries (currency);

-- Foundational operational/reconciliation tables (expanded in Milestones 2 & 3)
-- Created here so all 6 REPEATABLE READ global invariants verify real schema from Milestone 1.
CREATE TABLE card_authorizations (
    id                          UUID PRIMARY KEY,
    network                     TEXT NOT NULL,
    network_auth_id             TEXT NOT NULL,
    card_id                     UUID NOT NULL,
    funding_account_id          UUID NOT NULL,
    merchant_currency           CHAR(3) NOT NULL REFERENCES currencies(code),
    merchant_amount_minor       BIGINT NOT NULL CHECK (merchant_amount_minor > 0),
    funding_currency            CHAR(3) NOT NULL,
    authorized_amount_minor     BIGINT NOT NULL CHECK (authorized_amount_minor > 0),
    remaining_hold_amount_minor BIGINT NOT NULL CHECK (remaining_hold_amount_minor >= 0),
    status                      TEXT NOT NULL CHECK (
        status IN (
            'AUTHORIZED',
            'PARTIALLY_CAPTURED',
            'CAPTURED',
            'REVERSED',
            'EXPIRED',
            'DECLINED',
            'FORCED_POST'
        )
    ),
    expires_at                  TIMESTAMPTZ NOT NULL,
    created_at                  TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at                  TIMESTAMPTZ NOT NULL DEFAULT now(),
    FOREIGN KEY (funding_account_id, funding_currency) REFERENCES accounts(id, currency),
    UNIQUE (network, network_auth_id),
    CONSTRAINT chk_declined_auth_zero_hold CHECK (
        status <> 'DECLINED' OR remaining_hold_amount_minor = 0
    )
);

CREATE TABLE clearing_batches (
    id                             UUID PRIMARY KEY,
    batch_id                       TEXT NOT NULL UNIQUE,
    network                        TEXT NOT NULL,
    settlement_date                DATE NOT NULL,
    settlement_currency            CHAR(3) NOT NULL REFERENCES currencies(code),
    file_sha256                    TEXT NOT NULL UNIQUE,
    record_count                   INT NOT NULL CHECK (record_count >= 0),
    declared_gross_debits_minor    BIGINT NOT NULL,
    declared_gross_credits_minor   BIGINT NOT NULL,
    declared_net_interchange_minor BIGINT NOT NULL,
    declared_net_settlement_minor  BIGINT NOT NULL,
    posted_net_settlement_minor    BIGINT NOT NULL DEFAULT 0,
    status                         TEXT NOT NULL CHECK (
        status IN ('STAGED', 'PROCESSING', 'FINALIZED', 'QUARANTINED')
    ),
    finalized_at                   TIMESTAMPTZ NULL,
    created_at                     TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE suspense_items (
    id                     UUID PRIMARY KEY,
    clearing_record_id     TEXT NOT NULL UNIQUE,
    currency               CHAR(3) NOT NULL REFERENCES currencies(code),
    break_code             TEXT NOT NULL,
    original_amount_minor  BIGINT NOT NULL CHECK (original_amount_minor > 0),
    remaining_amount_minor BIGINT NOT NULL CHECK (remaining_amount_minor >= 0),
    status                 TEXT NOT NULL CHECK (
        status IN (
            'OPEN',
            'INVESTIGATING',
            'RESOLVED_POSTED',
            'RESOLVED_CHARGEBACK',
            'RESOLVED_WRITEOFF',
            'DISMISSED'
        )
    ),
    version                BIGINT NOT NULL DEFAULT 0 CHECK (version >= 0),
    created_at             TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at             TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- =============================================================================
-- Database-Enforced Ledger Immutability, Sealing, Balance Coupling & Zero-Sum
-- All functions pin search_path and schema-qualify tables to prevent hijacking.
-- =============================================================================

CREATE OR REPLACE FUNCTION public.reject_ledger_mutation()
RETURNS TRIGGER
SET search_path = pg_catalog, public
AS $$
BEGIN
    RAISE EXCEPTION 'Ledger table % is strictly append-only; % is prohibited', TG_TABLE_NAME, TG_OP;
END;
$$ LANGUAGE plpgsql;

CREATE TRIGGER trg_ledger_entries_immutable
    BEFORE UPDATE OR DELETE ON public.ledger_entries
    FOR EACH ROW EXECUTE FUNCTION public.reject_ledger_mutation();

CREATE TRIGGER trg_ledger_transactions_no_delete
    BEFORE DELETE ON public.ledger_transactions
    FOR EACH ROW EXECUTE FUNCTION public.reject_ledger_mutation();

CREATE TRIGGER trg_ledger_transactions_no_truncate
    BEFORE TRUNCATE ON public.ledger_transactions
    FOR EACH STATEMENT EXECUTE FUNCTION public.reject_ledger_mutation();

CREATE TRIGGER trg_ledger_entries_no_truncate
    BEFORE TRUNCATE ON public.ledger_entries
    FOR EACH STATEMENT EXECUTE FUNCTION public.reject_ledger_mutation();

CREATE TRIGGER trg_account_balances_no_truncate
    BEFORE TRUNCATE ON public.account_balances
    FOR EACH STATEMENT EXECUTE FUNCTION public.reject_ledger_mutation();

-- Force unsealed initial state and current cluster xid on insert.
CREATE OR REPLACE FUNCTION public.init_ledger_transaction_seal()
RETURNS TRIGGER
SET search_path = pg_catalog, public
AS $$
BEGIN
    NEW.created_xid := pg_current_xact_id();
    NEW.sealed := FALSE;
    NEW.sealed_at := NULL;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

CREATE TRIGGER trg_init_ledger_transaction_seal
    BEFORE INSERT ON public.ledger_transactions
    FOR EACH ROW EXECUTE FUNCTION public.init_ledger_transaction_seal();

-- Only allow the single one-way transition (sealed: FALSE -> TRUE) within the
-- exact originating transaction. Once sealed = TRUE, row is permanently immutable.
CREATE OR REPLACE FUNCTION public.guard_ledger_transaction_update()
RETURNS TRIGGER
SET search_path = pg_catalog, public
AS $$
BEGIN
    IF OLD.sealed = FALSE
       AND NEW.sealed = TRUE
       AND OLD.created_xid = pg_current_xact_id()
       AND NEW.id = OLD.id
       AND NEW.idempotency_key IS NOT DISTINCT FROM OLD.idempotency_key
       AND NEW.transaction_type = OLD.transaction_type
       AND NEW.reference_type = OLD.reference_type
       AND NEW.reference_id = OLD.reference_id
       AND NEW.reverses_transaction_id IS NOT DISTINCT FROM OLD.reverses_transaction_id
       AND NEW.created_xid = OLD.created_xid
       AND NEW.effective_at = OLD.effective_at
       AND NEW.posted_at = OLD.posted_at
       AND NEW.metadata = OLD.metadata
    THEN
        NEW.sealed_at := now();
        RETURN NEW;
    END IF;

    RAISE EXCEPTION 'Ledger transaction % is sealed or update violates append-only immutability', OLD.id;
END;
$$ LANGUAGE plpgsql;

CREATE TRIGGER trg_ledger_transactions_immutable_update
    BEFORE UPDATE ON public.ledger_transactions
    FOR EACH ROW EXECUTE FUNCTION public.guard_ledger_transaction_update();

-- Validate parent seal + account status/currency and stamp sequence/snapshot BEFORE INSERT
-- (no table writes here so ON CONFLICT DO NOTHING cannot mutate balances).
CREATE OR REPLACE FUNCTION public.prepare_ledger_entry_and_verify_seal()
RETURNS TRIGGER
SET search_path = pg_catalog, public
AS $$
DECLARE
    v_created_xid xid8;
    v_sealed BOOLEAN;
    v_status TEXT;
    v_acc_currency CHAR(3);
    v_normal public.normal_balance_policy;
    v_debit_total BIGINT;
    v_credit_total BIGINT;
    v_version BIGINT;
BEGIN
    SELECT created_xid, sealed INTO v_created_xid, v_sealed
    FROM public.ledger_transactions
    WHERE id = NEW.transaction_id;

    IF v_created_xid IS NULL THEN
        RAISE EXCEPTION 'Parent ledger_transaction % not found', NEW.transaction_id;
    END IF;

    IF v_sealed OR v_created_xid <> pg_current_xact_id() THEN
        RAISE EXCEPTION 'Cannot append entry to sealed ledger_transaction %', NEW.transaction_id;
    END IF;

    SELECT status, currency INTO v_status, v_acc_currency
    FROM public.accounts
    WHERE id = NEW.account_id;

    IF v_status IS NULL THEN
        RAISE EXCEPTION 'Account % not found', NEW.account_id;
    END IF;
    IF v_status <> 'ACTIVE' THEN
        RAISE EXCEPTION 'Account % is %, cannot post entry', NEW.account_id, v_status;
    END IF;
    IF v_acc_currency <> NEW.currency THEN
        RAISE EXCEPTION 'Currency mismatch on account %: expected %, got %', NEW.account_id, v_acc_currency, NEW.currency;
    END IF;

    SELECT normal_balance, posted_debit_total, posted_credit_total, version
    INTO v_normal, v_debit_total, v_credit_total, v_version
    FROM public.account_balances
    WHERE account_id = NEW.account_id
    FOR UPDATE;

    IF NOT FOUND THEN
        RAISE EXCEPTION 'Account balance row missing for account %', NEW.account_id;
    END IF;

    IF NEW.direction = 'DEBIT' THEN
        v_debit_total := v_debit_total + NEW.amount;
    ELSE
        v_credit_total := v_credit_total + NEW.amount;
    END IF;

    NEW.account_sequence := v_version + 1;
    IF v_normal = 'CREDIT' THEN
        NEW.resulting_posted_balance := v_credit_total - v_debit_total;
    ELSE
        NEW.resulting_posted_balance := v_debit_total - v_credit_total;
    END IF;

    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

CREATE TRIGGER trg_prepare_ledger_entry_and_verify_seal
    BEFORE INSERT ON public.ledger_entries
    FOR EACH ROW EXECUTE FUNCTION public.prepare_ledger_entry_and_verify_seal();

-- Apply balance changes AFTER INSERT only when the row is actually committed into
-- ledger_entries (skipped rows from ON CONFLICT DO NOTHING never fire AFTER INSERT).
CREATE OR REPLACE FUNCTION public.apply_ledger_entry_to_balance()
RETURNS TRIGGER
SET search_path = pg_catalog, public
AS $$
BEGIN
    PERFORM set_config('clearline.posting_balance_update', 'on', true);

    UPDATE public.account_balances
    SET
        posted_debit_total  = posted_debit_total + CASE WHEN NEW.direction = 'DEBIT' THEN NEW.amount ELSE 0 END,
        posted_credit_total = posted_credit_total + CASE WHEN NEW.direction = 'CREDIT' THEN NEW.amount ELSE 0 END,
        version             = version + 1,
        updated_at          = now()
    WHERE account_id = NEW.account_id;

    PERFORM set_config('clearline.posting_balance_update', 'off', true);

    IF NOT FOUND THEN
        RAISE EXCEPTION 'Account balance row missing for account %', NEW.account_id;
    END IF;

    RETURN NULL;
END;
$$ LANGUAGE plpgsql;

CREATE TRIGGER trg_apply_ledger_entry_to_balance
    AFTER INSERT ON public.ledger_entries
    FOR EACH ROW EXECUTE FUNCTION public.apply_ledger_entry_to_balance();

-- Prevent accidental direct updates to posted totals or sequence version outside
-- the ledger_entries trigger path (pending hold columns remain updatable).
CREATE OR REPLACE FUNCTION public.guard_account_balances_posted_totals()
RETURNS TRIGGER
SET search_path = pg_catalog, public
AS $$
BEGIN
    IF (NEW.posted_debit_total <> OLD.posted_debit_total
        OR NEW.posted_credit_total <> OLD.posted_credit_total
        OR NEW.version <> OLD.version)
       AND current_setting('clearline.posting_balance_update', true) IS DISTINCT FROM 'on'
    THEN
        RAISE EXCEPTION 'Direct update to posted totals or version on account_balances is prohibited; post via ledger_entries';
    END IF;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

CREATE TRIGGER trg_guard_account_balances_posted_totals
    BEFORE UPDATE ON public.account_balances
    FOR EACH ROW EXECUTE FUNCTION public.guard_account_balances_posted_totals();

-- Validate per-currency zero-sum conservation ONCE at seal time (O(N), not quadratic).
CREATE OR REPLACE FUNCTION public.validate_journal_on_seal()
RETURNS TRIGGER
SET search_path = pg_catalog, public
AS $$
DECLARE
    v_total_legs BIGINT;
BEGIN
    SELECT COUNT(*) INTO v_total_legs
    FROM public.ledger_entries
    WHERE transaction_id = NEW.id;

    IF v_total_legs < 2 THEN
        RAISE EXCEPTION 'Ledger transaction % has fewer than 2 entries (%)', NEW.id, v_total_legs;
    END IF;

    IF EXISTS (
        SELECT 1
        FROM public.ledger_entries
        WHERE transaction_id = NEW.id
        GROUP BY currency
        HAVING SUM(CASE WHEN direction = 'DEBIT' THEN amount::numeric ELSE -(amount::numeric) END) <> 0
            OR COUNT(*) < 2
    ) THEN
        RAISE EXCEPTION 'Unbalanced or single-leg currency posting in ledger transaction %', NEW.id;
    END IF;

    RETURN NULL;
END;
$$ LANGUAGE plpgsql;

CREATE TRIGGER trg_validate_journal_on_seal
    AFTER UPDATE OF sealed ON public.ledger_transactions
    FOR EACH ROW
    WHEN (OLD.sealed = FALSE AND NEW.sealed = TRUE)
    EXECUTE FUNCTION public.validate_journal_on_seal();

-- Ensure no transaction commits unsealed (DEFERRABLE so callers seal after inserting legs).
CREATE OR REPLACE FUNCTION public.assert_transaction_sealed_at_commit()
RETURNS TRIGGER
SET search_path = pg_catalog, public
AS $$
DECLARE
    v_sealed BOOLEAN;
BEGIN
    SELECT sealed INTO v_sealed
    FROM public.ledger_transactions
    WHERE id = NEW.id;

    IF v_sealed IS NOT TRUE THEN
        RAISE EXCEPTION 'Ledger transaction % must be sealed before COMMIT', NEW.id;
    END IF;

    RETURN NULL;
END;
$$ LANGUAGE plpgsql;

CREATE CONSTRAINT TRIGGER trg_assert_transaction_sealed_at_commit
    AFTER INSERT ON public.ledger_transactions
    DEFERRABLE INITIALLY DEFERRED
    FOR EACH ROW EXECUTE FUNCTION public.assert_transaction_sealed_at_commit();

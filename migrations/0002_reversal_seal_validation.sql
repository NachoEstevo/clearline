-- Migration 0002: Enforce reversal compensation symmetry at journal seal time
-- and tighten ledger_transactions seal validation.

CREATE OR REPLACE FUNCTION public.validate_journal_on_seal()
RETURNS TRIGGER
SET search_path = pg_catalog, public
AS $$
DECLARE
    v_total_legs BIGINT;
    v_orig_sealed BOOLEAN;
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

    -- If this transaction claims to reverse an existing transaction, enforce that
    -- the original is sealed and the net per-(account_id, currency) effect is exact inverse.
    IF NEW.reverses_transaction_id IS NOT NULL THEN
        SELECT sealed INTO v_orig_sealed
        FROM public.ledger_transactions
        WHERE id = NEW.reverses_transaction_id;

        IF v_orig_sealed IS NOT TRUE THEN
            RAISE EXCEPTION 'Cannot reverse unsealed or missing transaction %', NEW.reverses_transaction_id;
        END IF;

        IF EXISTS (
            WITH orig_net AS (
                SELECT account_id, currency,
                       SUM(CASE WHEN direction = 'DEBIT' THEN amount::numeric ELSE -(amount::numeric) END) AS net
                FROM public.ledger_entries
                WHERE transaction_id = NEW.reverses_transaction_id
                GROUP BY account_id, currency
            ),
            rev_net AS (
                SELECT account_id, currency,
                       SUM(CASE WHEN direction = 'DEBIT' THEN amount::numeric ELSE -(amount::numeric) END) AS net
                FROM public.ledger_entries
                WHERE transaction_id = NEW.id
                GROUP BY account_id, currency
            )
            SELECT 1
            FROM orig_net o
            FULL OUTER JOIN rev_net r
              ON o.account_id = r.account_id AND o.currency = r.currency
            WHERE COALESCE(o.net, 0) + COALESCE(r.net, 0) <> 0
        ) THEN
            RAISE EXCEPTION 'Reversal transaction % does not exactly compensate original %',
                NEW.id, NEW.reverses_transaction_id;
        END IF;
    END IF;

    RETURN NULL;
END;
$$ LANGUAGE plpgsql;

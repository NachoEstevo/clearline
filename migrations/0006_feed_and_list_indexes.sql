-- Forward-only feed and filtered operator-list indexes so activity streams,
-- card/account listings, and open reconciliation break queues avoid full sorts.

CREATE INDEX IF NOT EXISTS idx_card_authorizations_created_id_desc
    ON public.card_authorizations (created_at DESC, id DESC);

CREATE INDEX IF NOT EXISTS idx_ledger_transactions_posted_id_desc
    ON public.ledger_transactions (posted_at DESC, id DESC);

CREATE INDEX IF NOT EXISTS idx_cards_org_created_id
    ON public.cards (organization_id, created_at ASC, id ASC);

CREATE INDEX IF NOT EXISTS idx_accounts_org_sys_code
    ON public.accounts (organization_id, is_system_account ASC, code ASC);

CREATE INDEX IF NOT EXISTS idx_recon_breaks_status_created_id_desc
    ON public.reconciliation_breaks (status, created_at DESC, id DESC);

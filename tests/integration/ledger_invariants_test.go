package integration_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NachoEstevo/clearline/internal/ledger"
	"github.com/NachoEstevo/clearline/internal/postgres"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func setupTestEnv(t *testing.T) (context.Context, *postgres.Pools) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	t.Cleanup(cancel)

	cfg, err := postgres.ConfigFromEnv()
	if err != nil {
		t.Fatalf("ConfigFromEnv: %v", err)
	}
	pools, err := postgres.OpenPools(ctx, cfg)
	if err != nil {
		t.Fatalf("OpenPools: %v", err)
	}
	t.Cleanup(pools.Close)

	if _, err := postgres.Migrate(ctx, pools.Worker); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if err := ledger.EnsureSystemAccounts(ctx, pools.Worker, []ledger.Currency{ledger.USD, ledger.EUR, ledger.GBP}); err != nil {
		t.Fatalf("EnsureSystemAccounts: %v", err)
	}
	return ctx, pools
}

func createOrgOperatingAccount(
	t *testing.T,
	ctx context.Context,
	pools *postgres.Pools,
	orgID uuid.UUID,
	ccy ledger.Currency,
) ledger.Account {
	t.Helper()
	acc, err := ledger.CreateAccount(ctx, pools.Worker, ledger.CreateAccountRequest{
		Code:                     ledger.CodeCustOperating(orgID, ccy),
		OrganizationID:           &orgID,
		Category:                 ledger.CategoryLiability,
		Currency:                 ccy,
		IsSystemAccount:          false,
		EnforceNonNegativePosted: true,
	})
	if err != nil {
		t.Fatalf("CreateAccount(%s): %v", ccy, err)
	}
	return acc
}

func fundCustomerAccount(
	t *testing.T,
	ctx context.Context,
	pools *postgres.Pools,
	custAcc ledger.Account,
	amount ledger.MinorUnits,
	ref string,
) {
	t.Helper()
	fbo, err := ledger.GetAccountByCode(ctx, pools.Worker, ledger.CodeFBOCash(custAcc.Currency))
	if err != nil {
		t.Fatalf("GetAccountByCode FBO: %v", err)
	}
	_, err = ledger.Post(ctx, pools.Worker, ledger.PostingRequest{
		TransactionType: "DEPOSIT",
		ReferenceType:   "wire_deposit",
		ReferenceID:     ref,
		Legs: []ledger.Leg{
			{AccountID: fbo.ID, Currency: custAcc.Currency, Direction: ledger.Debit, Amount: amount},
			{AccountID: custAcc.ID, Currency: custAcc.Currency, Direction: ledger.Credit, Amount: amount},
		},
	})
	if err != nil {
		t.Fatalf("fundCustomerAccount: %v", err)
	}
}

func TestMultiCurrencyBalancedPostingAndRoundingPnLIsolation(t *testing.T) {
	ctx, pools := setupTestEnv(t)
	orgID := uuid.New()
	custUSD := createOrgOperatingAccount(t, ctx, pools, orgID, ledger.USD)
	fundCustomerAccount(t, ctx, pools, custUSD, 20000, "dep-fx-"+orgID.String())

	bridgeUSD, _ := ledger.GetAccountByCode(ctx, pools.Worker, ledger.CodeFXBridge(ledger.USD))
	bridgeEUR, _ := ledger.GetAccountByCode(ctx, pools.Worker, ledger.CodeFXBridge(ledger.EUR))
	spreadUSD, _ := ledger.GetAccountByCode(ctx, pools.Worker, ledger.CodeFXSpreadRevenue(ledger.USD))
	roundingUSD, _ := ledger.GetAccountByCode(ctx, pools.Worker, ledger.CodeFXRoundingPnL(ledger.USD))
	visaEUR, _ := ledger.GetAccountByCode(ctx, pools.Worker, ledger.CodeCardSettlementPayable("VISA", ledger.EUR))

	// €100.00 purchase funded from USD pocket + explicit 1-cent FX_ROUNDING_PNL posting
	// to prove Check 6 (RECON_SUSPENSE) is unaffected by non-zero FX_ROUNDING_PNL.
	tx, err := ledger.Post(ctx, pools.Worker, ledger.PostingRequest{
		TransactionType: "CARD_CLEARING_FX",
		ReferenceType:   "clearing_record",
		ReferenceID:     "CLR-FX-" + orgID.String(),
		Legs: []ledger.Leg{
			{AccountID: custUSD.ID, Currency: ledger.USD, Direction: ledger.Debit, Amount: 11056},
			{AccountID: bridgeUSD.ID, Currency: ledger.USD, Direction: ledger.Credit, Amount: 11000},
			{AccountID: spreadUSD.ID, Currency: ledger.USD, Direction: ledger.Credit, Amount: 55},
			{AccountID: roundingUSD.ID, Currency: ledger.USD, Direction: ledger.Credit, Amount: 1},
			{AccountID: bridgeEUR.ID, Currency: ledger.EUR, Direction: ledger.Debit, Amount: 10000},
			{AccountID: visaEUR.ID, Currency: ledger.EUR, Direction: ledger.Credit, Amount: 10000},
		},
	})
	if err != nil {
		t.Fatalf("multi-currency Post: %v", err)
	}
	if len(tx.Entries) != 6 {
		t.Fatalf("expected 6 entries, got %d", len(tx.Entries))
	}

	snap, err := ledger.GetAccountBalance(ctx, pools.Auth, custUSD.ID)
	if err != nil {
		t.Fatalf("GetAccountBalance: %v", err)
	}
	if snap.PostedBalance != 8944 {
		t.Fatalf("expected remaining USD balance 8944, got %d", snap.PostedBalance)
	}

	audit, err := ledger.VerifyInvariants(ctx, pools.Worker)
	if err != nil {
		t.Fatalf("VerifyInvariants: %v", err)
	}
	if !audit.Passed {
		t.Fatalf("expected all 6 invariants to pass with non-zero FX_ROUNDING_PNL, got %+v", audit)
	}
}

func TestDatabaseRejectsUnbalancedAtSealAndCurrencyMismatchAtEntryInsert(t *testing.T) {
	ctx, pools := setupTestEnv(t)
	orgID := uuid.New()
	custUSD := createOrgOperatingAccount(t, ctx, pools, orgID, ledger.USD)
	fundCustomerAccount(t, ctx, pools, custUSD, 10000, "dep-unbal-"+orgID.String())
	visaUSD, _ := ledger.GetAccountByCode(ctx, pools.Worker, ledger.CodeCardSettlementPayable("VISA", ledger.USD))

	// 1. Unbalanced journal must succeed entry insertion and fail specifically on seal UPDATE.
	var sealErr error
	err := postgres.WithWorkerTx(ctx, pools.Worker, func(tx pgx.Tx) error {
		txID, _ := uuid.NewV7()
		if _, err := tx.Exec(ctx, `
			INSERT INTO public.ledger_transactions (id, transaction_type, reference_type, reference_id, effective_at)
			VALUES ($1, 'RAW_UNBALANCED', 'test', '1', now())
		`, txID); err != nil {
			return fmt.Errorf("unexpected header failure: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO public.ledger_entries (id, transaction_id, account_id, currency, direction, amount, account_sequence, resulting_posted_balance)
			VALUES ($1, $2, $3, 'USD', 'DEBIT', 500, 1, 0),
			       ($4, $2, $5, 'USD', 'CREDIT', 400, 1, 0)
		`, uuid.New(), txID, custUSD.ID, uuid.New(), visaUSD.ID); err != nil {
			return fmt.Errorf("unexpected entry failure: %w", err)
		}
		_, sealErr = tx.Exec(ctx, `UPDATE public.ledger_transactions SET sealed = TRUE WHERE id = $1`, txID)
		return sealErr
	})
	if err == nil || sealErr == nil || !strings.Contains(sealErr.Error(), "Unbalanced") {
		t.Fatalf("expected seal UPDATE to reject unbalanced journal, got err=%v sealErr=%v", err, sealErr)
	}

	// 2. Cross-currency entry must fail specifically at entry INSERT (not at commit).
	var insertErr error
	err = postgres.WithWorkerTx(ctx, pools.Worker, func(tx pgx.Tx) error {
		txID, _ := uuid.NewV7()
		if _, err := tx.Exec(ctx, `
			INSERT INTO public.ledger_transactions (id, transaction_type, reference_type, reference_id, effective_at)
			VALUES ($1, 'RAW_CCY', 'test', '2', now())
		`, txID); err != nil {
			return fmt.Errorf("unexpected header failure: %w", err)
		}
		_, insertErr = tx.Exec(ctx, `
			INSERT INTO public.ledger_entries (id, transaction_id, account_id, currency, direction, amount, account_sequence, resulting_posted_balance)
			VALUES ($1, $2, $3, 'EUR', 'DEBIT', 500, 1, 0)
		`, uuid.New(), txID, custUSD.ID)
		return insertErr
	})
	if err == nil || insertErr == nil || !strings.Contains(insertErr.Error(), "Currency mismatch") {
		t.Fatalf("expected entry INSERT to fail with Currency mismatch, got err=%v insertErr=%v", err, insertErr)
	}
}

func TestLedgerImmutabilitySealedAppendAndOnConflictSafety(t *testing.T) {
	ctx, pools := setupTestEnv(t)
	orgID := uuid.New()
	custUSD := createOrgOperatingAccount(t, ctx, pools, orgID, ledger.USD)
	fundCustomerAccount(t, ctx, pools, custUSD, 10000, "dep-seal-"+orgID.String())
	visaUSD, _ := ledger.GetAccountByCode(ctx, pools.Worker, ledger.CodeCardSettlementPayable("VISA", ledger.USD))

	posted, err := ledger.Post(ctx, pools.Worker, ledger.PostingRequest{
		TransactionType: "CARD_CLEARING",
		ReferenceType:   "clearing",
		ReferenceID:     "CLR-SEAL-" + orgID.String(),
		Legs: []ledger.Leg{
			{AccountID: custUSD.ID, Currency: ledger.USD, Direction: ledger.Debit, Amount: 2500},
			{AccountID: visaUSD.ID, Currency: ledger.USD, Direction: ledger.Credit, Amount: 2500},
		},
	})
	if err != nil {
		t.Fatalf("Post: %v", err)
	}

	// 1. UPDATE, DELETE, and TRUNCATE must all fail.
	if _, err := pools.Worker.Exec(ctx, `UPDATE public.ledger_entries SET amount = 1 WHERE id = $1`, posted.Entries[0].ID); err == nil {
		t.Fatal("expected UPDATE on ledger_entries to fail")
	}
	if _, err := pools.Worker.Exec(ctx, `DELETE FROM public.ledger_entries WHERE id = $1`, posted.Entries[0].ID); err == nil {
		t.Fatal("expected DELETE on ledger_entries to fail")
	}
	if _, err := pools.Worker.Exec(ctx, `DELETE FROM public.ledger_transactions WHERE id = $1`, posted.ID); err == nil {
		t.Fatal("expected DELETE on ledger_transactions to fail")
	}
	if _, err := pools.Worker.Exec(ctx, `TRUNCATE public.ledger_entries`); err == nil {
		t.Fatal("expected TRUNCATE on ledger_entries to fail")
	}

	// 2. Balanced-Append Attack: attempt to append a balanced DR/CR pair to committed posted.ID.
	appendErr := postgres.WithWorkerTx(ctx, pools.Worker, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO public.ledger_entries (id, transaction_id, account_id, currency, direction, amount, account_sequence, resulting_posted_balance)
			VALUES ($1, $2, $3, 'USD', 'DEBIT', 1000, 1, 0),
			       ($4, $2, $5, 'USD', 'CREDIT', 1000, 1, 0)
		`, uuid.New(), posted.ID, custUSD.ID, uuid.New(), visaUSD.ID)
		return err
	})
	if appendErr == nil || !strings.Contains(appendErr.Error(), "sealed") {
		t.Fatalf("expected balanced post-commit append to be rejected as sealed, got %v", appendErr)
	}

	// 3. Direct posted balance update outside ledger_entries trigger must fail.
	if _, err := pools.Worker.Exec(ctx, `UPDATE public.account_balances SET posted_credit_total = posted_credit_total + 999 WHERE account_id = $1`, custUSD.ID); err == nil {
		t.Fatal("expected direct update to posted_credit_total to fail")
	}

	// 4. ON CONFLICT DO NOTHING skipped insert inside a live tx must NOT mutate balances.
	snapBefore, err := ledger.GetAccountBalance(ctx, pools.Auth, custUSD.ID)
	if err != nil {
		t.Fatalf("GetAccountBalance before: %v", err)
	}
	err = postgres.WithWorkerTx(ctx, pools.Worker, func(tx pgx.Tx) error {
		txID, _ := uuid.NewV7()
		if _, err := tx.Exec(ctx, `
			INSERT INTO public.ledger_transactions (id, transaction_type, reference_type, reference_id, effective_at)
			VALUES ($1, 'ON_CONFLICT_TEST', 'test', 'conflict', now())
		`, txID); err != nil {
			return err
		}
		e1, e2 := uuid.New(), uuid.New()
		if _, err := tx.Exec(ctx, `
			INSERT INTO public.ledger_entries (id, transaction_id, account_id, currency, direction, amount, account_sequence, resulting_posted_balance)
			VALUES ($1, $2, $3, 'USD', 'DEBIT', 500, 1, 0),
			       ($4, $2, $5, 'USD', 'CREDIT', 500, 1, 0)
		`, e1, txID, custUSD.ID, e2, visaUSD.ID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO public.ledger_entries (id, transaction_id, account_id, currency, direction, amount, account_sequence, resulting_posted_balance)
			VALUES ($1, $2, $3, 'USD', 'DEBIT', 500, 1, 0)
			ON CONFLICT (id) DO NOTHING
		`, e1, txID, custUSD.ID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE public.ledger_transactions SET sealed = TRUE WHERE id = $1`, txID)
		return err
	})
	if err != nil {
		t.Fatalf("on-conflict test tx failed: %v", err)
	}
	snapAfter, err := ledger.GetAccountBalance(ctx, pools.Auth, custUSD.ID)
	if err != nil {
		t.Fatalf("GetAccountBalance after: %v", err)
	}
	if snapBefore.PostedBalance-500 != snapAfter.PostedBalance {
		t.Fatalf("expected balance %d after 500 debit (ignoring skipped conflict), got %d", snapBefore.PostedBalance-500, snapAfter.PostedBalance)
	}
}

func TestFBOSafeguardingFloorAndOverdraftSplit(t *testing.T) {
	ctx, pools := setupTestEnv(t)
	orgID := uuid.New()
	custUSD := createOrgOperatingAccount(t, ctx, pools, orgID, ledger.USD)
	fundCustomerAccount(t, ctx, pools, custUSD, 3000, "dep-fbo-"+orgID.String())

	overdraftRec, err := ledger.CreateAccount(ctx, pools.Worker, ledger.CreateAccountRequest{
		Code:           ledger.CodeCustOverdraftReceivable(orgID, ledger.USD),
		OrganizationID: &orgID,
		Category:       ledger.CategoryAsset,
		Currency:       ledger.USD,
	})
	if err != nil {
		t.Fatalf("create overdraft receivable: %v", err)
	}

	visaUSD, _ := ledger.GetAccountByCode(ctx, pools.Worker, ledger.CodeCardSettlementPayable("VISA", ledger.USD))
	fboUSD, _ := ledger.GetAccountByCode(ctx, pools.Worker, ledger.CodeFBOCash(ledger.USD))
	issuerCashUSD, _ := ledger.GetAccountByCode(ctx, pools.Worker, ledger.CodeIssuerOperatingCash(ledger.USD))

	_, err = ledger.Post(ctx, pools.Worker, ledger.PostingRequest{
		TransactionType: "CARD_CLEARING",
		ReferenceType:   "clearing",
		ReferenceID:     "CLR-OVD-FAIL-" + orgID.String(),
		Legs: []ledger.Leg{
			{AccountID: custUSD.ID, Currency: ledger.USD, Direction: ledger.Debit, Amount: 4000},
			{AccountID: visaUSD.ID, Currency: ledger.USD, Direction: ledger.Credit, Amount: 4000},
		},
	})
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23514" || pgErr.ConstraintName != "chk_non_negative_posted_floor" {
		t.Fatalf("expected SQLSTATE 23514 chk_non_negative_posted_floor violation, got %v", err)
	}

	_, err = ledger.Post(ctx, pools.Worker, ledger.PostingRequest{
		TransactionType: "CARD_CLEARING_OVERDRAFT",
		ReferenceType:   "clearing",
		ReferenceID:     "CLR-OVD-OK-" + orgID.String(),
		Legs: []ledger.Leg{
			{AccountID: custUSD.ID, Currency: ledger.USD, Direction: ledger.Debit, Amount: 3000},
			{AccountID: overdraftRec.ID, Currency: ledger.USD, Direction: ledger.Debit, Amount: 1000},
			{AccountID: visaUSD.ID, Currency: ledger.USD, Direction: ledger.Credit, Amount: 4000},
			{AccountID: fboUSD.ID, Currency: ledger.USD, Direction: ledger.Debit, Amount: 1000},
			{AccountID: issuerCashUSD.ID, Currency: ledger.USD, Direction: ledger.Credit, Amount: 1000},
		},
	})
	if err != nil {
		t.Fatalf("overdraft split Post: %v", err)
	}

	snap, err := ledger.GetAccountBalance(ctx, pools.Auth, custUSD.ID)
	if err != nil {
		t.Fatalf("GetAccountBalance: %v", err)
	}
	if snap.PostedBalance != 0 {
		t.Fatalf("expected CUST_OPERATING floored at 0, got %d", snap.PostedBalance)
	}

	audit, err := ledger.VerifyInvariants(ctx, pools.Worker)
	if err != nil || !audit.Passed {
		t.Fatalf("VerifyInvariants failed: err=%v audit=%+v", err, audit)
	}
}

func TestAtMostOnceReversalAndProtectedZeroToZeroRoundTrip(t *testing.T) {
	ctx, pools := setupTestEnv(t)
	orgID := uuid.New()

	// Protected DEBIT-normal asset starting at 0, receiving DR 100 then CR 100 in one journal.
	// Ascending reversal would apply CR 100 first and breach the >= 0 floor; descending sequence succeeds.
	protectedAsset, err := ledger.CreateAccount(ctx, pools.Worker, ledger.CreateAccountRequest{
		Code:                     "1090:PROTECTED_CLEARING:" + orgID.String(),
		OrganizationID:           &orgID,
		Category:                 ledger.CategoryAsset,
		Currency:                 ledger.USD,
		EnforceNonNegativePosted: true,
	})
	if err != nil {
		t.Fatalf("create protected asset: %v", err)
	}
	counterparty := createOrgOperatingAccount(t, ctx, pools, orgID, ledger.USD)
	fundCustomerAccount(t, ctx, pools, counterparty, 5000, "dep-rt-"+orgID.String())

	orig, err := ledger.Post(ctx, pools.Worker, ledger.PostingRequest{
		TransactionType: "ROUND_TRIP_TEST",
		ReferenceType:   "test",
		ReferenceID:     "RT-" + orgID.String(),
		Legs: []ledger.Leg{
			{AccountID: protectedAsset.ID, Currency: ledger.USD, Direction: ledger.Debit, Amount: 100},
			{AccountID: counterparty.ID, Currency: ledger.USD, Direction: ledger.Credit, Amount: 100},
			{AccountID: counterparty.ID, Currency: ledger.USD, Direction: ledger.Debit, Amount: 100},
			{AccountID: protectedAsset.ID, Currency: ledger.USD, Direction: ledger.Credit, Amount: 100},
		},
	})
	if err != nil {
		t.Fatalf("orig round-trip Post: %v", err)
	}

	// Verify PostTransaction refuses direct ReversesTransactionID.
	_, directRevErr := ledger.Post(ctx, pools.Worker, ledger.PostingRequest{
		TransactionType:       "REVERSAL",
		ReferenceType:         "test",
		ReferenceID:           "bad",
		ReversesTransactionID: &orig.ID,
		Legs: []ledger.Leg{
			{AccountID: protectedAsset.ID, Currency: ledger.USD, Direction: ledger.Debit, Amount: 10},
			{AccountID: counterparty.ID, Currency: ledger.USD, Direction: ledger.Credit, Amount: 10},
		},
	})
	if !errors.Is(directRevErr, ledger.ErrInvalidPosting) {
		t.Fatalf("expected ErrInvalidPosting when setting ReversesTransactionID directly, got %v", directRevErr)
	}

	// Verify idempotency-key collision on a reversal does NOT masquerade as ErrAlreadyReversed.
	dupKey := "dup-key-" + orgID.String()
	fboUSD, _ := ledger.GetAccountByCode(ctx, pools.Worker, ledger.CodeFBOCash(ledger.USD))
	if _, err := ledger.Post(ctx, pools.Worker, ledger.PostingRequest{
		IdempotencyKey:  &dupKey,
		TransactionType: "DEPOSIT",
		ReferenceType:   "wire_deposit",
		ReferenceID:     "dup-ok-" + orgID.String(),
		Legs: []ledger.Leg{
			{AccountID: fboUSD.ID, Currency: ledger.USD, Direction: ledger.Debit, Amount: 50},
			{AccountID: counterparty.ID, Currency: ledger.USD, Direction: ledger.Credit, Amount: 50},
		},
	}); err != nil {
		t.Fatalf("seed idempotency key post: %v", err)
	}

	err = postgres.WithWorkerTx(ctx, pools.Worker, func(tx pgx.Tx) error {
		_, rErr := ledger.PostReversal(ctx, tx, orig.ID, &dupKey, "idemp_collision")
		return rErr
	})
	if !errors.Is(err, ledger.ErrDuplicateIdempotencyKey) {
		t.Fatalf("expected ErrDuplicateIdempotencyKey (not ErrAlreadyReversed), got %v", err)
	}

	// Now perform the real reversal (reverse DESC avoids floor violation on protectedAsset).
	err = postgres.WithWorkerTx(ctx, pools.Worker, func(tx pgx.Tx) error {
		_, rErr := ledger.PostReversal(ctx, tx, orig.ID, nil, "merchant_void")
		return rErr
	})
	if err != nil {
		t.Fatalf("first PostReversal: %v", err)
	}

	// Second reversal must return ErrAlreadyReversed.
	err = postgres.WithWorkerTx(ctx, pools.Worker, func(tx pgx.Tx) error {
		_, rErr := ledger.PostReversal(ctx, tx, orig.ID, nil, "duplicate_void")
		return rErr
	})
	if !errors.Is(err, ledger.ErrAlreadyReversed) {
		t.Fatalf("expected ErrAlreadyReversed on second reversal, got %v", err)
	}

	// Verify SQL seal trigger rejects fake compensating reversal even in raw SQL.
	fakeErr := postgres.WithWorkerTx(ctx, pools.Worker, func(tx pgx.Tx) error {
		fakeID, _ := uuid.NewV7()
		// Create a second sealable tx to try reversing with wrong legs.
		orig2ID, _ := uuid.NewV7()
		if _, err := tx.Exec(ctx, `
			INSERT INTO public.ledger_transactions (id, transaction_type, reference_type, reference_id, effective_at)
			VALUES ($1, 'ORIG2', 'test', 'o2', now())
		`, orig2ID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO public.ledger_entries (id, transaction_id, account_id, currency, direction, amount, account_sequence, resulting_posted_balance)
			VALUES ($1, $2, $3, 'USD', 'DEBIT', 100, 1, 0),
			       ($4, $2, $5, 'USD', 'CREDIT', 100, 1, 0)
		`, uuid.New(), orig2ID, fboUSD.ID, uuid.New(), counterparty.ID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE public.ledger_transactions SET sealed = TRUE WHERE id = $1`, orig2ID); err != nil {
			return err
		}

		// Now create fake reversal of orig2ID with amount 50 instead of 100.
		if _, err := tx.Exec(ctx, `
			INSERT INTO public.ledger_transactions (id, transaction_type, reference_type, reference_id, reverses_transaction_id, effective_at)
			VALUES ($1, 'FAKE_REV', 'test', 'f', $2, now())
		`, fakeID, orig2ID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO public.ledger_entries (id, transaction_id, account_id, currency, direction, amount, account_sequence, resulting_posted_balance)
			VALUES ($1, $2, $3, 'USD', 'DEBIT', 50, 1, 0),
			       ($4, $2, $5, 'USD', 'CREDIT', 50, 1, 0)
		`, uuid.New(), fakeID, counterparty.ID, uuid.New(), fboUSD.ID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE public.ledger_transactions SET sealed = TRUE WHERE id = $1`, fakeID)
		return err
	})
	if fakeErr == nil || !strings.Contains(fakeErr.Error(), "does not exactly compensate") {
		t.Fatalf("expected SQL reversal symmetry guard to reject non-compensating reversal, got %v", fakeErr)
	}
}

func TestAccountStatusDeactivationSynchronizesWithPostingLock(t *testing.T) {
	ctx, pools := setupTestEnv(t)
	orgID := uuid.New()
	custUSD := createOrgOperatingAccount(t, ctx, pools, orgID, ledger.USD)
	fundCustomerAccount(t, ctx, pools, custUSD, 5000, "dep-lock-"+orgID.String())
	visaUSD, _ := ledger.GetAccountByCode(ctx, pools.Worker, ledger.CodeCardSettlementPayable("VISA", ledger.USD))

	// Session 1 acquires LockAccounts (FOR UPDATE OF ab, a) and holds it open.
	lockedCh := make(chan struct{})
	releaseCh := make(chan struct{})
	s1Done := make(chan error, 1)
	go func() {
		s1Done <- postgres.WithWorkerTx(ctx, pools.Auth, func(tx pgx.Tx) error {
			if _, err := ledger.LockAccounts(ctx, tx, []uuid.UUID{custUSD.ID}); err != nil {
				return err
			}
			close(lockedCh)
			select {
			case <-releaseCh:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}()

	select {
	case <-lockedCh:
	case err := <-s1Done:
		t.Fatalf("session 1 exited before acquiring lock: %v", err)
	case <-ctx.Done():
		t.Fatalf("timed out waiting for session 1 lock: %v", ctx.Err())
	}

	// Session 2 issues a status-only UPDATE on public.accounts; it MUST block on Session 1's lock
	// until releaseCh is closed, proving LockAccounts locks the accounts row too.
	s2Done := make(chan error, 1)
	go func() {
		s2Done <- postgres.WithWorkerTx(ctx, pools.Worker, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE public.accounts SET status = 'FROZEN' WHERE id = $1`, custUSD.ID)
			return err
		})
	}()

	select {
	case err := <-s2Done:
		t.Fatalf("status-only UPDATE bypassed LockAccounts lock (err=%v)", err)
	case <-time.After(100 * time.Millisecond):
		// Confirmed Session 2 is blocked on Session 1's accounts row lock.
	}

	close(releaseCh)
	if err := <-s1Done; err != nil {
		t.Fatalf("session 1 failed: %v", err)
	}
	if err := <-s2Done; err != nil {
		t.Fatalf("session 2 freeze failed: %v", err)
	}

	_, postErr := ledger.Post(ctx, pools.Worker, ledger.PostingRequest{
		TransactionType: "CARD_CLEARING",
		ReferenceType:   "clearing",
		ReferenceID:     "CLR-FRZ-" + orgID.String(),
		Legs: []ledger.Leg{
			{AccountID: custUSD.ID, Currency: ledger.USD, Direction: ledger.Debit, Amount: 100},
			{AccountID: visaUSD.ID, Currency: ledger.USD, Direction: ledger.Credit, Amount: 100},
		},
	})
	if !errors.Is(postErr, ledger.ErrAccountInactive) {
		t.Fatalf("expected ErrAccountInactive after synchronized freeze, got %v", postErr)
	}
}

func TestConcurrent50GoroutinePostingsZeroDeadlocks(t *testing.T) {
	ctx, pools := setupTestEnv(t)
	orgID := uuid.New()
	accA := createOrgOperatingAccount(t, ctx, pools, orgID, ledger.USD)
	orgB := uuid.New()
	accB := createOrgOperatingAccount(t, ctx, pools, orgB, ledger.USD)

	fundCustomerAccount(t, ctx, pools, accA, 100000, "dep-conc-a-"+orgID.String())
	fundCustomerAccount(t, ctx, pools, accB, 100000, "dep-conc-b-"+orgB.String())

	const workers = 50
	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, workers)

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start

			var legs []ledger.Leg
			if idx%2 == 0 {
				legs = []ledger.Leg{
					{AccountID: accA.ID, Currency: ledger.USD, Direction: ledger.Debit, Amount: 100},
					{AccountID: accB.ID, Currency: ledger.USD, Direction: ledger.Credit, Amount: 100},
				}
			} else {
				legs = []ledger.Leg{
					{AccountID: accB.ID, Currency: ledger.USD, Direction: ledger.Debit, Amount: 100},
					{AccountID: accA.ID, Currency: ledger.USD, Direction: ledger.Credit, Amount: 100},
				}
			}

			_, pErr := ledger.Post(ctx, pools.Auth, ledger.PostingRequest{
				TransactionType: "BOOK_TRANSFER",
				ReferenceType:   "concurrency_test",
				ReferenceID:     fmt.Sprintf("%s-%d", orgID.String(), idx),
				Legs:            legs,
			})
			if pErr != nil {
				var pgErr *pgconn.PgError
				if errors.As(pErr, &pgErr) && pgErr.Code == "40P01" {
					errs <- fmt.Errorf("deadlock 40P01 detected at worker %d: %w", idx, pErr)
					return
				}
				errs <- pErr
			}
		}(i)
	}

	close(start)
	wg.Wait()
	close(errs)

	for e := range errs {
		t.Fatalf("concurrent posting error: %v", e)
	}

	snapA, _ := ledger.GetAccountBalance(ctx, pools.Auth, accA.ID)
	snapB, _ := ledger.GetAccountBalance(ctx, pools.Auth, accB.ID)
	if snapA.PostedBalance != 100000 || snapB.PostedBalance != 100000 {
		t.Fatalf("unexpected final balances: A=%d B=%d", snapA.PostedBalance, snapB.PostedBalance)
	}

	audit, err := ledger.VerifyInvariants(ctx, pools.Worker)
	if err != nil || !audit.Passed {
		t.Fatalf("VerifyInvariants after 50-goroutine storm failed: err=%v audit=%+v", err, audit)
	}
}

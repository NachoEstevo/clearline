package ledger

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/NachoEstevo/clearline/internal/postgres"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	constraintReversesTxID   = "ledger_transactions_reverses_transaction_id_key"
	constraintIdempotencyKey = "ledger_transactions_idempotency_key_key"
)

var ErrDuplicateIdempotencyKey = errors.New("duplicate ledger idempotency_key")

// LockedAccount represents an account whose balance and status rows have been
// locked inside the current transaction in canonical global order.
type LockedAccount struct {
	ID       uuid.UUID
	Currency Currency
	Status   string
}

// Post executes PostTransaction inside a dedicated worker-pool ACID transaction.
func Post(ctx context.Context, pool *pgxpool.Pool, req PostingRequest) (PostedTransaction, error) {
	var result PostedTransaction
	err := postgres.WithWorkerTx(ctx, pool, func(tx pgx.Tx) error {
		var txErr error
		result, txErr = PostTransaction(ctx, tx, req)
		return txErr
	})
	return result, err
}

// PostTransaction atomically posts and seals a balanced multi-currency journal
// inside the caller's PostgreSQL transaction.
//
// Callers that post multiple journals in one transaction MUST pre-lock the union
// of all account IDs upfront via LockAccounts to prevent AB-BA deadlocks across
// separate PostTransaction calls.
func PostTransaction(ctx context.Context, tx pgx.Tx, req PostingRequest) (PostedTransaction, error) {
	if req.ReversesTransactionID != nil {
		return PostedTransaction{}, fmt.Errorf("%w: reverses_transaction_id must be created via PostReversal", ErrInvalidPosting)
	}
	return postTransactionInternal(ctx, tx, req)
}

func postTransactionInternal(ctx context.Context, tx pgx.Tx, req PostingRequest) (PostedTransaction, error) {
	if err := ValidatePostingRequest(req); err != nil {
		return PostedTransaction{}, err
	}

	txID := req.ID
	if txID == uuid.Nil {
		var err error
		txID, err = uuid.NewV7()
		if err != nil {
			return PostedTransaction{}, fmt.Errorf("generate transaction uuid v7: %w", err)
		}
	}

	effectiveAt := req.EffectiveAt
	if effectiveAt.IsZero() {
		effectiveAt = time.Now().UTC()
	}

	metaBytes := []byte("{}")
	if len(req.Metadata) > 0 {
		var err error
		metaBytes, err = json.Marshal(req.Metadata)
		if err != nil {
			return PostedTransaction{}, fmt.Errorf("marshal posting metadata: %w", err)
		}
	}

	// 1. Collect unique account IDs and lock both account_balances and accounts
	// in canonical global order (is_system_account ASC, account_id ASC).
	uniqueIDs := uniqueAccountIDs(req.Legs)
	lockedMap, err := LockAccounts(ctx, tx, uniqueIDs)
	if err != nil {
		return PostedTransaction{}, err
	}

	// 2. Validate account existence, active status, and currency before any writes.
	for i, leg := range req.Legs {
		acc, ok := lockedMap[leg.AccountID]
		if !ok {
			return PostedTransaction{}, fmt.Errorf("%w: leg %d account %s", ErrAccountNotFound, i, leg.AccountID)
		}
		if acc.Status != "ACTIVE" {
			return PostedTransaction{}, fmt.Errorf("%w: account %s status %s", ErrAccountInactive, leg.AccountID, acc.Status)
		}
		if acc.Currency != leg.Currency {
			return PostedTransaction{}, fmt.Errorf("%w: account %s has %s, leg has %s", ErrCurrencyMismatch, leg.AccountID, acc.Currency, leg.Currency)
		}
	}

	// 3. Insert unsealed ledger_transaction header (trigger stamps created_xid, sealed=FALSE).
	_, err = tx.Exec(ctx, `
		INSERT INTO public.ledger_transactions (
			id, idempotency_key, transaction_type, reference_type,
			reference_id, reverses_transaction_id, effective_at, metadata
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
	`, txID, req.IdempotencyKey, req.TransactionType, req.ReferenceType,
		req.ReferenceID, req.ReversesTransactionID, effectiveAt, metaBytes,
	)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			switch pgErr.ConstraintName {
			case constraintReversesTxID:
				return PostedTransaction{}, fmt.Errorf("%w: %s", ErrAlreadyReversed, *req.ReversesTransactionID)
			case constraintIdempotencyKey:
				return PostedTransaction{}, fmt.Errorf("%w: %s", ErrDuplicateIdempotencyKey, *req.IdempotencyKey)
			}
		}
		return PostedTransaction{}, fmt.Errorf("insert ledger_transaction: %w", err)
	}

	// 4. Insert each leg; BEFORE/AFTER triggers enforce seal, update account_balances,
	// enforce FBO non-negative floor, and assign monotonic account_sequence + snapshot.
	postedEntries := make([]PostedEntry, 0, len(req.Legs))
	for _, leg := range req.Legs {
		entryID, err := uuid.NewV7()
		if err != nil {
			return PostedTransaction{}, fmt.Errorf("generate entry uuid v7: %w", err)
		}

		var pe PostedEntry
		err = tx.QueryRow(ctx, `
			INSERT INTO public.ledger_entries (
				id, transaction_id, account_id, currency,
				direction, amount, account_sequence, resulting_posted_balance
			)
			VALUES ($1, $2, $3, $4, $5, $6, 1, 0)
			RETURNING id, account_id, currency, direction, amount, account_sequence, resulting_posted_balance
		`, entryID, txID, leg.AccountID, string(leg.Currency), string(leg.Direction), int64(leg.Amount)).Scan(
			&pe.ID, &pe.AccountID, &pe.Currency, &pe.Direction, &pe.Amount, &pe.AccountSequence, &pe.ResultingPostedBalance,
		)
		if err != nil {
			return PostedTransaction{}, fmt.Errorf("insert ledger_entry for account %s: %w", leg.AccountID, err)
		}
		postedEntries = append(postedEntries, pe)
	}

	// 5. Seal the journal once (validates per-currency zero-sum + reversal symmetry in O(N)).
	var sealedAt time.Time
	err = tx.QueryRow(ctx, `
		UPDATE public.ledger_transactions
		SET sealed = TRUE
		WHERE id = $1
		RETURNING sealed_at
	`, txID).Scan(&sealedAt)
	if err != nil {
		return PostedTransaction{}, fmt.Errorf("seal ledger_transaction %s: %w", txID, err)
	}

	return PostedTransaction{
		ID:                    txID,
		TransactionType:       req.TransactionType,
		ReferenceType:         req.ReferenceType,
		ReferenceID:           req.ReferenceID,
		ReversesTransactionID: req.ReversesTransactionID,
		SealedAt:              sealedAt,
		Entries:               postedEntries,
	}, nil
}

// PostReversal creates a compensating journal flipping DEBIT <-> CREDIT on all entries
// of a sealed originalTxID in descending account_sequence order so multi-leg round trips
// on protected zero-floor accounts reverse cleanly without intermediate floor breaches.
func PostReversal(
	ctx context.Context,
	tx pgx.Tx,
	originalTxID uuid.UUID,
	idempotencyKey *string,
	reason string,
) (PostedTransaction, error) {
	if originalTxID == uuid.Nil {
		return PostedTransaction{}, fmt.Errorf("%w: original transaction id is required", ErrInvalidPosting)
	}

	var refType, refID string
	var sealed bool
	err := tx.QueryRow(ctx, `
		SELECT reference_type, reference_id, sealed
		FROM public.ledger_transactions
		WHERE id = $1
	`, originalTxID).Scan(&refType, &refID, &sealed)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return PostedTransaction{}, fmt.Errorf("%w: %s", ErrTxNotFound, originalTxID)
		}
		return PostedTransaction{}, fmt.Errorf("lookup original tx %s: %w", originalTxID, err)
	}
	if !sealed {
		return PostedTransaction{}, fmt.Errorf("%w: original transaction %s is not sealed", ErrInvalidPosting, originalTxID)
	}

	rows, err := tx.Query(ctx, `
		SELECT account_id, currency, direction, amount
		FROM public.ledger_entries
		WHERE transaction_id = $1
		ORDER BY account_sequence DESC, id DESC
	`, originalTxID)
	if err != nil {
		return PostedTransaction{}, fmt.Errorf("query original entries %s: %w", originalTxID, err)
	}
	defer rows.Close()

	var revLegs []Leg
	for rows.Next() {
		var accountID uuid.UUID
		var ccy Currency
		var dir Direction
		var amt MinorUnits
		if err := rows.Scan(&accountID, &ccy, &dir, &amt); err != nil {
			return PostedTransaction{}, fmt.Errorf("scan original entry: %w", err)
		}
		flipped, err := dir.Flip()
		if err != nil {
			return PostedTransaction{}, err
		}
		revLegs = append(revLegs, Leg{
			AccountID: accountID,
			Currency:  ccy,
			Direction: flipped,
			Amount:    amt,
		})
	}
	if err := rows.Err(); err != nil {
		return PostedTransaction{}, fmt.Errorf("iterate original entries: %w", err)
	}
	if len(revLegs) < 2 {
		return PostedTransaction{}, fmt.Errorf("%w: original transaction %s has %d legs", ErrInvalidPosting, originalTxID, len(revLegs))
	}

	return postTransactionInternal(ctx, tx, PostingRequest{
		IdempotencyKey:        idempotencyKey,
		TransactionType:       "REVERSAL",
		ReferenceType:         refType,
		ReferenceID:           refID,
		ReversesTransactionID: &originalTxID,
		Metadata: map[string]any{
			"reversal_reason": reason,
		},
		Legs: revLegs,
	})
}

// LockAccounts acquires row locks on both account_balances and accounts in global
// canonical order (is_system_account ASC, account_id ASC) so status mutations and
// balance postings synchronize under a single lock protocol.
func LockAccounts(ctx context.Context, tx pgx.Tx, accountIDs []uuid.UUID) (map[uuid.UUID]LockedAccount, error) {
	dedup := make(map[uuid.UUID]struct{}, len(accountIDs))
	unique := make([]uuid.UUID, 0, len(accountIDs))
	for _, id := range accountIDs {
		if _, ok := dedup[id]; !ok {
			dedup[id] = struct{}{}
			unique = append(unique, id)
		}
	}

	rows, err := tx.Query(ctx, `
		SELECT ab.account_id, ab.currency, a.status
		FROM public.account_balances ab
		JOIN public.accounts a ON a.id = ab.account_id
		WHERE ab.account_id = ANY($1)
		ORDER BY ab.is_system_account ASC, ab.account_id ASC
		FOR UPDATE OF ab, a
	`, unique)
	if err != nil {
		return nil, fmt.Errorf("lock accounts in canonical order: %w", err)
	}
	defer rows.Close()

	result := make(map[uuid.UUID]LockedAccount, len(unique))
	for rows.Next() {
		var acc LockedAccount
		if err := rows.Scan(&acc.ID, &acc.Currency, &acc.Status); err != nil {
			return nil, fmt.Errorf("scan locked account: %w", err)
		}
		result[acc.ID] = acc
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate locked accounts: %w", err)
	}
	return result, nil
}

func uniqueAccountIDs(legs []Leg) []uuid.UUID {
	seen := make(map[uuid.UUID]struct{}, len(legs))
	ids := make([]uuid.UUID, 0, len(legs))
	for _, leg := range legs {
		if _, ok := seen[leg.AccountID]; !ok {
			seen[leg.AccountID] = struct{}{}
			ids = append(ids, leg.AccountID)
		}
	}
	return ids
}

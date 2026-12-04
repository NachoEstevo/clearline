package ledger

import (
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Currency represents an ISO-4217 currency code supported by Clearline.
type Currency string

const (
	USD Currency = "USD"
	EUR Currency = "EUR"
	GBP Currency = "GBP"
	JPY Currency = "JPY"
	KWD Currency = "KWD"
)

// Direction represents an accounting entry direction.
type Direction string

const (
	Debit  Direction = "DEBIT"
	Credit Direction = "CREDIT"
)

// Flip returns the opposite accounting direction (used for reversals).
func (d Direction) Flip() (Direction, error) {
	switch d {
	case Debit:
		return Credit, nil
	case Credit:
		return Debit, nil
	default:
		return "", fmt.Errorf("invalid entry direction %q", d)
	}
}

// Category represents a Chart of Accounts category.
type Category string

const (
	CategoryAsset     Category = "ASSET"
	CategoryLiability Category = "LIABILITY"
	CategoryEquity    Category = "EQUITY"
	CategoryRevenue   Category = "REVENUE"
	CategoryExpense   Category = "EXPENSE"
	CategoryTrading   Category = "TRADING"
	CategorySuspense  Category = "SUSPENSE"
)

// NormalBalancePolicy determines how posted balance is computed from debit and credit totals.
type NormalBalancePolicy string

const (
	NormalDebit  NormalBalancePolicy = "DEBIT"
	NormalCredit NormalBalancePolicy = "CREDIT"
	NormalContra NormalBalancePolicy = "CONTRA"
)

// MinorUnits represents an exact integer monetary quantity in the currency's minor unit
// (e.g. USD cents, JPY yen, KWD fils). Floating-point money types are strictly prohibited.
type MinorUnits int64

// Leg represents a single immutable debit or credit entry within a balanced journal.
type Leg struct {
	AccountID uuid.UUID
	Currency  Currency
	Direction Direction
	Amount    MinorUnits
}

// PostingRequest describes an atomic, multi-leg, potentially multi-currency journal entry.
type PostingRequest struct {
	ID                    uuid.UUID
	IdempotencyKey        *string
	TransactionType       string
	ReferenceType         string
	ReferenceID           string
	ReversesTransactionID *uuid.UUID
	EffectiveAt           time.Time
	Metadata              map[string]any
	Legs                  []Leg
}

// PostedEntry captures a persisted entry including its DB-assigned monotonic account sequence
// and resulting posted balance snapshot.
type PostedEntry struct {
	ID                     uuid.UUID
	AccountID              uuid.UUID
	Currency               Currency
	Direction              Direction
	Amount                 MinorUnits
	AccountSequence        int64
	ResultingPostedBalance MinorUnits
}

// PostedTransaction represents a sealed, immutable ledger transaction.
type PostedTransaction struct {
	ID                    uuid.UUID
	TransactionType       string
	ReferenceType         string
	ReferenceID           string
	ReversesTransactionID *uuid.UUID
	SealedAt              time.Time
	Entries               []PostedEntry
}

var (
	ErrInvalidPosting     = errors.New("invalid ledger posting")
	ErrUnbalancedJournal  = errors.New("journal legs do not balance per currency")
	ErrAccountNotFound    = errors.New("ledger account not found")
	ErrAccountInactive    = errors.New("ledger account is not active")
	ErrCurrencyMismatch   = errors.New("entry currency does not match account currency")
	ErrAlreadyReversed    = errors.New("ledger transaction has already been reversed")
	ErrTxNotFound         = errors.New("ledger transaction not found")
)

// ValidatePostingRequest checks structural validity and per-currency zero-sum conservation
// using arbitrary-precision integers so multi-leg summation cannot overflow int64.
func ValidatePostingRequest(req PostingRequest) error {
	if strings.TrimSpace(req.TransactionType) == "" {
		return fmt.Errorf("%w: transaction_type is required", ErrInvalidPosting)
	}
	if strings.TrimSpace(req.ReferenceType) == "" || strings.TrimSpace(req.ReferenceID) == "" {
		return fmt.Errorf("%w: reference_type and reference_id are required", ErrInvalidPosting)
	}
	if req.IdempotencyKey != nil && strings.TrimSpace(*req.IdempotencyKey) == "" {
		return fmt.Errorf("%w: idempotency_key cannot be blank when provided", ErrInvalidPosting)
	}
	if len(req.Legs) < 2 {
		return fmt.Errorf("%w: at least 2 legs are required, got %d", ErrInvalidPosting, len(req.Legs))
	}

	type ccyAccum struct {
		net   *big.Int
		count int
	}
	byCurrency := make(map[Currency]*ccyAccum)

	for i, leg := range req.Legs {
		if leg.AccountID == uuid.Nil {
			return fmt.Errorf("%w: leg %d missing account_id", ErrInvalidPosting, i)
		}
		if len(strings.TrimSpace(string(leg.Currency))) != 3 {
			return fmt.Errorf("%w: leg %d invalid currency %q", ErrInvalidPosting, i, leg.Currency)
		}
		if leg.Amount <= 0 {
			return fmt.Errorf("%w: leg %d amount must be > 0, got %d", ErrInvalidPosting, i, leg.Amount)
		}

		acc, ok := byCurrency[leg.Currency]
		if !ok {
			acc = &ccyAccum{net: new(big.Int)}
			byCurrency[leg.Currency] = acc
		}
		acc.count++

		amt := big.NewInt(int64(leg.Amount))
		switch leg.Direction {
		case Debit:
			acc.net.Add(acc.net, amt)
		case Credit:
			acc.net.Sub(acc.net, amt)
		default:
			return fmt.Errorf("%w: leg %d invalid direction %q", ErrInvalidPosting, i, leg.Direction)
		}
	}

	for ccy, acc := range byCurrency {
		if acc.count < 2 {
			return fmt.Errorf("%w: currency %s requires at least 2 legs, got %d", ErrUnbalancedJournal, ccy, acc.count)
		}
		if acc.net.Sign() != 0 {
			return fmt.Errorf("%w: currency %s net debit-credit delta = %s", ErrUnbalancedJournal, ccy, acc.net.String())
		}
	}

	return nil
}

// ComputePostedBalance computes the signed posted balance from debit and credit totals
// according to the account's normal balance policy.
func ComputePostedBalance(policy NormalBalancePolicy, debitTotal, creditTotal MinorUnits) MinorUnits {
	if policy == NormalCredit {
		return creditTotal - debitTotal
	}
	return debitTotal - creditTotal
}

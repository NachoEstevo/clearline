package ledger_test

import (
	"errors"
	"math"
	"testing"

	"github.com/NachoEstevo/clearline/internal/ledger"
	"github.com/google/uuid"
)

func TestValidatePostingRequest(t *testing.T) {
	acctA := uuid.New()
	acctB := uuid.New()
	acctC := uuid.New()
	acctD := uuid.New()

	t.Run("accepts balanced multi-currency posting", func(t *testing.T) {
		req := ledger.PostingRequest{
			TransactionType: "CARD_CLEARING",
			ReferenceType:   "clearing_record",
			ReferenceID:     "CLR-1004",
			Legs: []ledger.Leg{
				{AccountID: acctA, Currency: ledger.USD, Direction: ledger.Debit, Amount: 11056},
				{AccountID: acctB, Currency: ledger.USD, Direction: ledger.Credit, Amount: 11000},
				{AccountID: acctC, Currency: ledger.USD, Direction: ledger.Credit, Amount: 56},
				{AccountID: acctD, Currency: ledger.EUR, Direction: ledger.Debit, Amount: 10000},
				{AccountID: uuid.New(), Currency: ledger.EUR, Direction: ledger.Credit, Amount: 10000},
			},
		}
		if err := ledger.ValidatePostingRequest(req); err != nil {
			t.Fatalf("expected valid multi-currency request, got %v", err)
		}
	})

	t.Run("rejects cross-currency unbalanced journal even if raw numbers sum to zero", func(t *testing.T) {
		req := ledger.PostingRequest{
			TransactionType: "BAD_FX",
			ReferenceType:   "test",
			ReferenceID:     "1",
			Legs: []ledger.Leg{
				{AccountID: acctA, Currency: ledger.USD, Direction: ledger.Debit, Amount: 10000},
				{AccountID: acctB, Currency: ledger.EUR, Direction: ledger.Credit, Amount: 10000},
			},
		}
		err := ledger.ValidatePostingRequest(req)
		if !errors.Is(err, ledger.ErrUnbalancedJournal) {
			t.Fatalf("expected ErrUnbalancedJournal, got %v", err)
		}
	})

	t.Run("rejects zero or negative amounts", func(t *testing.T) {
		req := ledger.PostingRequest{
			TransactionType: "TEST",
			ReferenceType:   "test",
			ReferenceID:     "2",
			Legs: []ledger.Leg{
				{AccountID: acctA, Currency: ledger.USD, Direction: ledger.Debit, Amount: 0},
				{AccountID: acctB, Currency: ledger.USD, Direction: ledger.Credit, Amount: 0},
			},
		}
		err := ledger.ValidatePostingRequest(req)
		if !errors.Is(err, ledger.ErrInvalidPosting) {
			t.Fatalf("expected ErrInvalidPosting, got %v", err)
		}
	})

	t.Run("handles large int64 amounts without summation overflow", func(t *testing.T) {
		halfMax := ledger.MinorUnits(math.MaxInt64/2 + 1)
		req := ledger.PostingRequest{
			TransactionType: "LARGE_SUM",
			ReferenceType:   "test",
			ReferenceID:     "3",
			Legs: []ledger.Leg{
				{AccountID: acctA, Currency: ledger.USD, Direction: ledger.Debit, Amount: halfMax},
				{AccountID: acctB, Currency: ledger.USD, Direction: ledger.Debit, Amount: halfMax},
				{AccountID: acctC, Currency: ledger.USD, Direction: ledger.Credit, Amount: halfMax},
				{AccountID: acctD, Currency: ledger.USD, Direction: ledger.Credit, Amount: halfMax},
			},
		}
		if err := ledger.ValidatePostingRequest(req); err != nil {
			t.Fatalf("expected overflow-safe validation to pass, got %v", err)
		}
	})
}

func TestCheckedBalanceMath(t *testing.T) {
	got, err := ledger.ComputePostedBalanceChecked(ledger.NormalCredit, 2000, 10000)
	if err != nil || got != 8000 {
		t.Fatalf("credit normal expected 8000, got %d (err=%v)", got, err)
	}
	got, err = ledger.ComputePostedBalanceChecked(ledger.NormalDebit, 5000, 1500)
	if err != nil || got != 3500 {
		t.Fatalf("debit normal expected 3500, got %d (err=%v)", got, err)
	}

	// Verify available balance subtraction catches int64 underflow instead of wrapping positive.
	if _, err := ledger.CheckedSubMinorUnits(math.MinInt64+1, 5); err == nil {
		t.Fatal("expected CheckedSubMinorUnits to reject int64 underflow")
	}
}

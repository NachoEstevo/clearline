package ledger

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/big"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// DBTX abstracts *pgxpool.Pool and pgx.Tx for repository helpers.
type DBTX interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Canonical Chart of Accounts code builders.
func CodeFBOCash(ccy Currency) string {
	return fmt.Sprintf("1010:FBO_CASH:%s", ccy)
}

func CodeIssuerOperatingCash(ccy Currency) string {
	return fmt.Sprintf("1020:ISSUER_OPERATING_CASH:%s", ccy)
}

func CodeCustOverdraftReceivable(orgID uuid.UUID, ccy Currency) string {
	return fmt.Sprintf("1210:CUST_OVERDRAFT_RECEIVABLE:%s:%s", orgID.String(), ccy)
}

func CodeDisputeReceivable(network string, ccy Currency) string {
	return fmt.Sprintf("1220:DISPUTE_RECEIVABLE:%s:%s", network, ccy)
}

func CodeCustOperating(orgID uuid.UUID, ccy Currency) string {
	return fmt.Sprintf("2010:CUST_OPERATING:%s:%s", orgID.String(), ccy)
}

func CodeCardSettlementPayable(network string, ccy Currency) string {
	return fmt.Sprintf("2110:CARD_SETTLEMENT_PAYABLE:%s:%s", network, ccy)
}

func CodeFXBridge(ccy Currency) string {
	return fmt.Sprintf("2900:FX_BRIDGE:%s", ccy)
}

func CodeReconSuspense(ccy Currency) string {
	return fmt.Sprintf("2990:RECON_SUSPENSE:%s", ccy)
}

func CodeFXSpreadRevenue(ccy Currency) string {
	return fmt.Sprintf("4010:FX_SPREAD_REVENUE:%s", ccy)
}

func CodeFXExecutionGain(ccy Currency) string {
	return fmt.Sprintf("4020:FX_EXECUTION_GAIN:%s", ccy)
}

func CodeInterchangeRevenue(ccy Currency) string {
	return fmt.Sprintf("4110:INTERCHANGE_REVENUE:%s", ccy)
}

func CodeFXExecutionLoss(ccy Currency) string {
	return fmt.Sprintf("5020:FX_EXECUTION_LOSS:%s", ccy)
}

func CodeFXRoundingPnL(ccy Currency) string {
	return fmt.Sprintf("5030:FX_ROUNDING_PNL:%s", ccy)
}

// NormalBalanceForCategory returns the canonical normal balance policy for a category.
func NormalBalanceForCategory(cat Category) (NormalBalancePolicy, error) {
	switch cat {
	case CategoryAsset, CategoryExpense:
		return NormalDebit, nil
	case CategoryLiability, CategoryEquity, CategoryRevenue:
		return NormalCredit, nil
	case CategoryTrading, CategorySuspense:
		return NormalContra, nil
	default:
		return "", fmt.Errorf("unknown account category %q", cat)
	}
}

// CreateAccountRequest specifies an immutable account definition to create.
type CreateAccountRequest struct {
	ID                       uuid.UUID
	Code                     string
	OrganizationID           *uuid.UUID
	Category                 Category
	Currency                 Currency
	IsSystemAccount          bool
	EnforceNonNegativePosted bool
}

// Account represents a Chart of Accounts leaf row.
type Account struct {
	ID                       uuid.UUID
	Code                     string
	OrganizationID           *uuid.UUID
	Category                 Category
	NormalBalance            NormalBalancePolicy
	Currency                 Currency
	IsSystemAccount          bool
	EnforceNonNegativePosted bool
	Status                   string
	CreatedAt                time.Time
}

// BalanceSnapshot represents an account's posted, pending, and spendable balances.
// AvailableBalance strictly equals PostedBalance - PendingDebit (never adds pending_credit_total).
type BalanceSnapshot struct {
	AccountID         uuid.UUID
	Currency          Currency
	NormalBalance     NormalBalancePolicy
	PostedDebitTotal  MinorUnits
	PostedCreditTotal MinorUnits
	PostedBalance     MinorUnits
	PendingDebit      MinorUnits
	AvailableBalance  MinorUnits
	Version           int64
}

// CreateAccount atomically inserts an account and its coupled account_balances row
// inside a single SQL CTE statement so neither row can exist without the other.
func CreateAccount(ctx context.Context, db DBTX, req CreateAccountRequest) (Account, error) {
	if req.ID == uuid.Nil {
		var err error
		req.ID, err = uuid.NewV7()
		if err != nil {
			return Account{}, fmt.Errorf("generate uuid v7: %w", err)
		}
	}
	normal, err := NormalBalanceForCategory(req.Category)
	if err != nil {
		return Account{}, err
	}

	var acc Account
	err = db.QueryRow(ctx, `
		WITH inserted_account AS (
			INSERT INTO public.accounts (
				id, code, organization_id, category, normal_balance,
				currency, is_system_account, enforce_non_negative_posted
			)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
			RETURNING id, code, organization_id, category, normal_balance,
			          currency, is_system_account, enforce_non_negative_posted, status, created_at
		),
		inserted_balance AS (
			INSERT INTO public.account_balances (
				account_id, currency, normal_balance, is_system_account, enforce_non_negative_posted
			)
			SELECT id, currency, normal_balance, is_system_account, enforce_non_negative_posted
			FROM inserted_account
		)
		SELECT id, code, organization_id, category, normal_balance,
		       currency, is_system_account, enforce_non_negative_posted, status, created_at
		FROM inserted_account
	`,
		req.ID, req.Code, req.OrganizationID, string(req.Category), string(normal),
		string(req.Currency), req.IsSystemAccount, req.EnforceNonNegativePosted,
	).Scan(
		&acc.ID, &acc.Code, &acc.OrganizationID, &acc.Category, &acc.NormalBalance,
		&acc.Currency, &acc.IsSystemAccount, &acc.EnforceNonNegativePosted, &acc.Status, &acc.CreatedAt,
	)
	if err != nil {
		return Account{}, fmt.Errorf("create account %s: %w", req.Code, err)
	}

	return acc, nil
}

// EnsureAccountIdempotently creates the account + balance row if its code does not yet exist,
// otherwise returns the existing account row.
func EnsureAccountIdempotently(ctx context.Context, db DBTX, req CreateAccountRequest) (Account, error) {
	if req.ID == uuid.Nil {
		var err error
		req.ID, err = uuid.NewV7()
		if err != nil {
			return Account{}, fmt.Errorf("generate uuid v7: %w", err)
		}
	}
	normal, err := NormalBalanceForCategory(req.Category)
	if err != nil {
		return Account{}, err
	}

	_, err = db.Exec(ctx, `
		WITH inserted AS (
			INSERT INTO public.accounts (
				id, code, organization_id, category, normal_balance,
				currency, is_system_account, enforce_non_negative_posted
			)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
			ON CONFLICT (code) DO NOTHING
			RETURNING id, currency, normal_balance, is_system_account, enforce_non_negative_posted
		)
		INSERT INTO public.account_balances (
			account_id, currency, normal_balance, is_system_account, enforce_non_negative_posted
		)
		SELECT id, currency, normal_balance, is_system_account, enforce_non_negative_posted
		FROM inserted
		ON CONFLICT (account_id) DO NOTHING
	`,
		req.ID, req.Code, req.OrganizationID, string(req.Category), string(normal),
		string(req.Currency), req.IsSystemAccount, req.EnforceNonNegativePosted,
	)
	if err != nil {
		return Account{}, fmt.Errorf("ensure account %s: %w", req.Code, err)
	}

	return GetAccountByCode(ctx, db, req.Code)
}

// EnsureSystemAccounts idempotently provisions the canonical system accounts for each currency.
func EnsureSystemAccounts(ctx context.Context, pool *pgxpool.Pool, currencies []Currency) error {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return fmt.Errorf("begin ensure system accounts tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	for _, ccy := range currencies {
		specs := []CreateAccountRequest{
			{Code: CodeFBOCash(ccy), Category: CategoryAsset, Currency: ccy, IsSystemAccount: true, EnforceNonNegativePosted: true},
			{Code: CodeIssuerOperatingCash(ccy), Category: CategoryAsset, Currency: ccy, IsSystemAccount: true, EnforceNonNegativePosted: false},
			{Code: CodeDisputeReceivable("VISA", ccy), Category: CategoryAsset, Currency: ccy, IsSystemAccount: true},
			{Code: CodeDisputeReceivable("MASTERCARD", ccy), Category: CategoryAsset, Currency: ccy, IsSystemAccount: true},
			{Code: CodeCardSettlementPayable("VISA", ccy), Category: CategoryLiability, Currency: ccy, IsSystemAccount: true},
			{Code: CodeCardSettlementPayable("MASTERCARD", ccy), Category: CategoryLiability, Currency: ccy, IsSystemAccount: true},
			{Code: CodeFXBridge(ccy), Category: CategoryTrading, Currency: ccy, IsSystemAccount: true},
			{Code: CodeReconSuspense(ccy), Category: CategorySuspense, Currency: ccy, IsSystemAccount: true},
			{Code: CodeFXSpreadRevenue(ccy), Category: CategoryRevenue, Currency: ccy, IsSystemAccount: true},
			{Code: CodeFXExecutionGain(ccy), Category: CategoryRevenue, Currency: ccy, IsSystemAccount: true},
			{Code: CodeInterchangeRevenue(ccy), Category: CategoryRevenue, Currency: ccy, IsSystemAccount: true},
			{Code: CodeFXExecutionLoss(ccy), Category: CategoryExpense, Currency: ccy, IsSystemAccount: true},
			{Code: CodeFXRoundingPnL(ccy), Category: CategorySuspense, Currency: ccy, IsSystemAccount: true},
		}
		for _, spec := range specs {
			if _, err := EnsureAccountIdempotently(ctx, tx, spec); err != nil {
				return err
			}
		}
	}

	return tx.Commit(ctx)
}

// GetAccountByCode fetches an account by its unique Chart of Accounts code.
func GetAccountByCode(ctx context.Context, db DBTX, code string) (Account, error) {
	var acc Account
	err := db.QueryRow(ctx, `
		SELECT id, code, organization_id, category, normal_balance,
		       currency, is_system_account, enforce_non_negative_posted, status, created_at
		FROM public.accounts
		WHERE code = $1
	`, code).Scan(
		&acc.ID, &acc.Code, &acc.OrganizationID, &acc.Category, &acc.NormalBalance,
		&acc.Currency, &acc.IsSystemAccount, &acc.EnforceNonNegativePosted, &acc.Status, &acc.CreatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Account{}, fmt.Errorf("%w: %s", ErrAccountNotFound, code)
		}
		return Account{}, fmt.Errorf("get account %s: %w", code, err)
	}
	return acc, nil
}

// GetAccountBalance reads an account's current posted, pending, and available balances,
// guarding against int64 underflow/overflow when subtracting pending debits.
func GetAccountBalance(ctx context.Context, db DBTX, accountID uuid.UUID) (BalanceSnapshot, error) {
	var snap BalanceSnapshot
	err := db.QueryRow(ctx, `
		SELECT account_id, currency, normal_balance,
		       posted_debit_total, posted_credit_total, pending_debit_total, version
		FROM public.account_balances
		WHERE account_id = $1
	`, accountID).Scan(
		&snap.AccountID, &snap.Currency, &snap.NormalBalance,
		&snap.PostedDebitTotal, &snap.PostedCreditTotal, &snap.PendingDebit, &snap.Version,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return BalanceSnapshot{}, fmt.Errorf("%w: %s", ErrAccountNotFound, accountID)
		}
		return BalanceSnapshot{}, fmt.Errorf("get account balance %s: %w", accountID, err)
	}

	posted, err := ComputePostedBalanceChecked(snap.NormalBalance, snap.PostedDebitTotal, snap.PostedCreditTotal)
	if err != nil {
		return BalanceSnapshot{}, fmt.Errorf("account %s posted balance: %w", accountID, err)
	}
	avail, err := CheckedSubMinorUnits(posted, snap.PendingDebit)
	if err != nil {
		return BalanceSnapshot{}, fmt.Errorf("account %s available balance: %w", accountID, err)
	}

	snap.PostedBalance = posted
	snap.AvailableBalance = avail
	return snap, nil
}

// ComputePostedBalanceChecked computes the signed posted balance and returns an error on int64 overflow.
func ComputePostedBalanceChecked(policy NormalBalancePolicy, debitTotal, creditTotal MinorUnits) (MinorUnits, error) {
	var bigPosted big.Int
	if policy == NormalCredit {
		bigPosted.Sub(big.NewInt(int64(creditTotal)), big.NewInt(int64(debitTotal)))
	} else {
		bigPosted.Sub(big.NewInt(int64(debitTotal)), big.NewInt(int64(creditTotal)))
	}
	if !bigPosted.IsInt64() {
		return 0, fmt.Errorf("posted balance %s overflows int64", bigPosted.String())
	}
	return MinorUnits(bigPosted.Int64()), nil
}

// CheckedAddMinorUnits computes a + b using big.Int and rejects int64 overflow/underflow.
func CheckedAddMinorUnits(a, b MinorUnits) (MinorUnits, error) {
	var sum big.Int
	sum.Add(big.NewInt(int64(a)), big.NewInt(int64(b)))
	if sum.Cmp(big.NewInt(math.MinInt64)) < 0 || sum.Cmp(big.NewInt(math.MaxInt64)) > 0 {
		return 0, fmt.Errorf("addition %d + %d overflows int64", a, b)
	}
	return MinorUnits(sum.Int64()), nil
}

// CheckedSubMinorUnits computes a - b using big.Int and rejects int64 overflow/underflow.
func CheckedSubMinorUnits(a, b MinorUnits) (MinorUnits, error) {
	var diff big.Int
	diff.Sub(big.NewInt(int64(a)), big.NewInt(int64(b)))
	if diff.Cmp(big.NewInt(math.MinInt64)) < 0 || diff.Cmp(big.NewInt(math.MaxInt64)) > 0 {
		return 0, fmt.Errorf("subtraction %d - %d overflows int64", a, b)
	}
	return MinorUnits(diff.Int64()), nil
}

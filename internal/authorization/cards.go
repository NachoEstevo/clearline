package authorization

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/NachoEstevo/clearline/internal/ledger"
	"github.com/NachoEstevo/clearline/internal/postgres"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// CreateCard creates a new corporate card with spend and policy controls.
func CreateCard(ctx context.Context, db ledger.DBTX, req CreateCardRequest) (Card, error) {
	if req.ID == uuid.Nil {
		var err error
		req.ID, err = uuid.NewV7()
		if err != nil {
			return Card{}, fmt.Errorf("generate card uuid v7: %w", err)
		}
	}
	if req.OrganizationID == uuid.Nil {
		return Card{}, fmt.Errorf("%w: organization_id is required", ErrInvalidAuthRequest)
	}
	if len(req.Last4) != 4 {
		return Card{}, fmt.Errorf("%w: last4 must be 4 characters", ErrInvalidAuthRequest)
	}

	fallbacks := toStringSliceCcy(req.FallbackCurrencies)
	if len(fallbacks) == 0 {
		fallbacks = []string{string(req.BaseCurrency)}
	}
	mccs := nonNilStrings(req.BlockedMCCs)
	countries := nonNilStrings(req.BlockedCountries)

	var c Card
	var rawFallbacks, rawMCCs, rawCountries []string
	err := db.QueryRow(ctx, `
		INSERT INTO public.cards (
			id, organization_id, cardholder_name, last4,
			base_currency, fallback_currencies, limit_currency,
			per_tx_limit_minor, daily_limit_minor, monthly_limit_minor,
			blocked_mccs, blocked_countries, status
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, 'ACTIVE')
		RETURNING id, organization_id, cardholder_name, last4,
		          base_currency, fallback_currencies, limit_currency,
		          per_tx_limit_minor, daily_limit_minor, monthly_limit_minor,
		          blocked_mccs, blocked_countries, status, created_at
	`,
		req.ID, req.OrganizationID, req.CardholderName, req.Last4,
		string(req.BaseCurrency), fallbacks, string(req.LimitCurrency),
		int64(req.PerTxLimitMinor), int64(req.DailyLimitMinor), int64(req.MonthlyLimitMinor),
		mccs, countries,
	).Scan(
		&c.ID, &c.OrganizationID, &c.CardholderName, &c.Last4,
		&c.BaseCurrency, &rawFallbacks, &c.LimitCurrency,
		&c.PerTxLimitMinor, &c.DailyLimitMinor, &c.MonthlyLimitMinor,
		&rawMCCs, &rawCountries, &c.Status, &c.CreatedAt,
	)
	if err != nil {
		return Card{}, fmt.Errorf("insert card: %w", err)
	}
	c.FallbackCurrencies = parseCurrencySlice(rawFallbacks)
	c.BlockedMCCs = rawMCCs
	c.BlockedCountries = trimStrings(rawCountries)
	return c, nil
}

// EnsureCardIdempotently inserts a card if its ID does not yet exist and returns it.
func EnsureCardIdempotently(ctx context.Context, db ledger.DBTX, req CreateCardRequest) (Card, error) {
	if req.ID == uuid.Nil {
		return CreateCard(ctx, db, req)
	}
	fallbacks := toStringSliceCcy(req.FallbackCurrencies)
	if len(fallbacks) == 0 {
		fallbacks = []string{string(req.BaseCurrency)}
	}
	_, err := db.Exec(ctx, `
		INSERT INTO public.cards (
			id, organization_id, cardholder_name, last4,
			base_currency, fallback_currencies, limit_currency,
			per_tx_limit_minor, daily_limit_minor, monthly_limit_minor,
			blocked_mccs, blocked_countries, status
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, 'ACTIVE')
		ON CONFLICT (id) DO NOTHING
	`,
		req.ID, req.OrganizationID, req.CardholderName, req.Last4,
		string(req.BaseCurrency), fallbacks, string(req.LimitCurrency),
		int64(req.PerTxLimitMinor), int64(req.DailyLimitMinor), int64(req.MonthlyLimitMinor),
		nonNilStrings(req.BlockedMCCs), nonNilStrings(req.BlockedCountries),
	)
	if err != nil {
		return Card{}, fmt.Errorf("ensure card %s: %w", req.ID, err)
	}
	return GetCard(ctx, db, req.ID)
}

// GetCard reads a single card by ID.
func GetCard(ctx context.Context, db ledger.DBTX, cardID uuid.UUID) (Card, error) {
	var c Card
	var rawFallbacks, rawMCCs, rawCountries []string
	err := db.QueryRow(ctx, `
		SELECT id, organization_id, cardholder_name, last4,
		       base_currency, fallback_currencies, limit_currency,
		       per_tx_limit_minor, daily_limit_minor, monthly_limit_minor,
		       blocked_mccs, blocked_countries, status, created_at
		FROM public.cards
		WHERE id = $1
	`, cardID).Scan(
		&c.ID, &c.OrganizationID, &c.CardholderName, &c.Last4,
		&c.BaseCurrency, &rawFallbacks, &c.LimitCurrency,
		&c.PerTxLimitMinor, &c.DailyLimitMinor, &c.MonthlyLimitMinor,
		&rawMCCs, &rawCountries, &c.Status, &c.CreatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Card{}, fmt.Errorf("%w: %s", ErrCardNotFound, cardID)
		}
		return Card{}, fmt.Errorf("get card %s: %w", cardID, err)
	}
	c.FallbackCurrencies = parseCurrencySlice(rawFallbacks)
	c.BlockedMCCs = rawMCCs
	c.BlockedCountries = trimStrings(rawCountries)
	return c, nil
}

// ListCardsByOrg lists all cards belonging to an organization.
func ListCardsByOrg(ctx context.Context, db ledger.DBTX, orgID uuid.UUID) ([]Card, error) {
	rows, err := db.Query(ctx, `
		SELECT id, organization_id, cardholder_name, last4,
		       base_currency, fallback_currencies, limit_currency,
		       per_tx_limit_minor, daily_limit_minor, monthly_limit_minor,
		       blocked_mccs, blocked_countries, status, created_at
		FROM public.cards
		WHERE organization_id = $1
		ORDER BY created_at ASC, id ASC
	`, orgID)
	if err != nil {
		return nil, fmt.Errorf("list cards: %w", err)
	}
	defer rows.Close()

	var out []Card
	for rows.Next() {
		var c Card
		var rawFallbacks, rawMCCs, rawCountries []string
		if err := rows.Scan(
			&c.ID, &c.OrganizationID, &c.CardholderName, &c.Last4,
			&c.BaseCurrency, &rawFallbacks, &c.LimitCurrency,
			&c.PerTxLimitMinor, &c.DailyLimitMinor, &c.MonthlyLimitMinor,
			&rawMCCs, &rawCountries, &c.Status, &c.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan card: %w", err)
		}
		c.FallbackCurrencies = parseCurrencySlice(rawFallbacks)
		c.BlockedMCCs = rawMCCs
		c.BlockedCountries = trimStrings(rawCountries)
		out = append(out, c)
	}
	return out, rows.Err()
}

// SetCardStatus locks and updates a card's status (ACTIVE, FROZEN, CANCELLED)
// using FOR NO KEY UPDATE so it serializes with Authorize without conflicting with
// FK FOR KEY SHARE checks from card_spend_windows.
func SetCardStatus(ctx context.Context, pool *pgxpool.Pool, cardID uuid.UUID, status string) error {
	if status != "ACTIVE" && status != "FROZEN" && status != "CANCELLED" {
		return fmt.Errorf("%w: status must be ACTIVE, FROZEN, or CANCELLED", ErrInvalidAuthRequest)
	}
	return postgres.WithWorkerTx(ctx, pool, func(tx pgx.Tx) error {
		var existing string
		err := tx.QueryRow(ctx, `SELECT status FROM public.cards WHERE id = $1 FOR NO KEY UPDATE`, cardID).Scan(&existing)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return fmt.Errorf("%w: %s", ErrCardNotFound, cardID)
			}
			return err
		}
		if existing == "CANCELLED" && status != "CANCELLED" {
			return fmt.Errorf("%w: cancelled card cannot transition to %s", ErrInvalidAuthRequest, status)
		}
		_, err = tx.Exec(ctx, `UPDATE public.cards SET status = $2 WHERE id = $1`, cardID, status)
		return err
	})
}

func toStringSliceCcy(ccys []ledger.Currency) []string {
	out := make([]string, 0, len(ccys))
	for _, c := range ccys {
		out = append(out, strings.TrimSpace(string(c)))
	}
	return out
}

func parseCurrencySlice(raw []string) []ledger.Currency {
	out := make([]ledger.Currency, 0, len(raw))
	for _, r := range raw {
		out = append(out, ledger.Currency(strings.TrimSpace(r)))
	}
	return out
}

func trimStrings(raw []string) []string {
	out := make([]string, 0, len(raw))
	for _, r := range raw {
		out = append(out, strings.TrimSpace(r))
	}
	return out
}

func nonNilStrings(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

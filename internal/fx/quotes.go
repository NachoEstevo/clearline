package fx

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/NachoEstevo/clearline/internal/ledger"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

var ErrQuoteUnavailable = errors.New("fx quote unavailable or expired")

// GetQuote loads an unexpired FX quote from public.fx_quotes and derives the
// exact ceiling-rounded customer rate. For same-currency conversions it returns
// an identity QuoteSnapshot with zero spread.
func GetQuote(ctx context.Context, db ledger.DBTX, srcCcy, dstCcy ledger.Currency) (QuoteSnapshot, error) {
	if _, err := MinorUnitExponent(srcCcy); err != nil {
		return QuoteSnapshot{}, err
	}
	if _, err := MinorUnitExponent(dstCcy); err != nil {
		return QuoteSnapshot{}, err
	}
	if srcCcy == dstCcy {
		return QuoteSnapshot{
			MerchantCurrency:   srcCcy,
			FundingCurrency:    dstCcy,
			MidRateScaled:      RateScale,
			CustomerRateScaled: RateScale,
			SpreadBps:          0,
		}, nil
	}

	var quoteID uuid.UUID
	var midScaled int64
	var spreadBps int
	var expiresAt time.Time

	err := db.QueryRow(ctx, `
		SELECT id, mid_rate_scaled, default_spread_bps, expires_at
		FROM public.fx_quotes
		WHERE base_currency = $1
		  AND quote_currency = $2
	`, string(srcCcy), string(dstCcy)).Scan(&quoteID, &midScaled, &spreadBps, &expiresAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return QuoteSnapshot{}, fmt.Errorf("%w: %s/%s missing", ErrQuoteUnavailable, srcCcy, dstCcy)
		}
		return QuoteSnapshot{}, fmt.Errorf("lookup fx quote %s/%s: %w", srcCcy, dstCcy, err)
	}

	if !expiresAt.After(time.Now().UTC()) {
		return QuoteSnapshot{}, fmt.Errorf("%w: %s/%s expired at %s", ErrQuoteUnavailable, srcCcy, dstCcy, expiresAt.Format(time.RFC3339))
	}

	custRate, err := ComputeCustomerRateScaled(midScaled, spreadBps)
	if err != nil {
		return QuoteSnapshot{}, err
	}

	return QuoteSnapshot{
		QuoteID:            &quoteID,
		MerchantCurrency:   srcCcy,
		FundingCurrency:    dstCcy,
		MidRateScaled:      midScaled,
		CustomerRateScaled: custRate,
		SpreadBps:          spreadBps,
	}, nil
}

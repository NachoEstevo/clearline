package fx

import (
	"errors"
	"fmt"
	"math/big"

	"github.com/NachoEstevo/clearline/internal/ledger"
	"github.com/google/uuid"
)

const (
	// RateScale is the fixed-point scale factor (10^8) for all FX rates.
	RateScale int64 = 100_000_000

	// BpsScale is the denominator for basis-point calculations (10,000 bps = 100%).
	BpsScale int64 = 10_000

	// DefaultVolatilityBufferBps reserves +2% availability on cross-currency holds.
	DefaultVolatilityBufferBps int = 200
)

var (
	ErrUnsupportedCurrency = errors.New("unsupported ISO-4217 currency")
	ErrInvalidFXInput      = errors.New("invalid FX conversion input")
	ErrFXOverflow          = errors.New("FX conversion result overflows int64")
)

// QuoteSnapshot captures the immutable T0 FX pricing terms persisted on an authorization.
type QuoteSnapshot struct {
	QuoteID            *uuid.UUID
	MerchantCurrency   ledger.Currency
	FundingCurrency    ledger.Currency
	MidRateScaled      int64
	CustomerRateScaled int64
	SpreadBps          int
}

// CaptureAllocation represents the exact incremental accounting split for a capture
// computed cumulatively from T0 pricing so partial captures never amplify rounding pennies,
// contractual spread revenue stays monotonically non-negative, and rounding dust lands
// explicitly in DeltaRounding (FX_ROUNDING_PNL).
type CaptureAllocation struct {
	CumulativeMerchant ledger.MinorUnits
	CumulativeCustomer ledger.MinorUnits
	CumulativeBridge   ledger.MinorUnits
	CumulativeSpread   ledger.MinorUnits
	CumulativeRounding ledger.MinorUnits
	DeltaCustomer      ledger.MinorUnits
	DeltaBridge        ledger.MinorUnits
	DeltaSpread        ledger.MinorUnits
	DeltaRounding      ledger.MinorUnits
}

// MinorUnitExponent returns the ISO-4217 decimal exponent for supported currencies.
func MinorUnitExponent(ccy ledger.Currency) (int, error) {
	switch ccy {
	case ledger.USD, ledger.EUR, ledger.GBP:
		return 2, nil
	case ledger.JPY:
		return 0, nil
	case ledger.KWD:
		return 3, nil
	default:
		return 0, fmt.Errorf("%w: %s", ErrUnsupportedCurrency, ccy)
	}
}

// ComputeCustomerRateScaled computes ceil(mid_rate_scaled * (10000 + spread_bps) / 10000)
// performing all additions and multiplications in big.Int to avoid int64 wrap.
func ComputeCustomerRateScaled(midRateScaled int64, spreadBps int) (int64, error) {
	if midRateScaled <= 0 || spreadBps < 0 {
		return 0, fmt.Errorf("%w: midRateScaled=%d spreadBps=%d", ErrInvalidFXInput, midRateScaled, spreadBps)
	}
	bpsFactor := new(big.Int).Add(big.NewInt(BpsScale), big.NewInt(int64(spreadBps)))
	num := new(big.Int).Mul(big.NewInt(midRateScaled), bpsFactor)
	den := big.NewInt(BpsScale)
	q, err := ceilDivBig(num, den)
	if err != nil {
		return 0, err
	}
	if !q.IsInt64() {
		return 0, fmt.Errorf("%w: customer rate %s", ErrFXOverflow, q.String())
	}
	return q.Int64(), nil
}

// ConvertCeil converts srcMinor from srcCcy to dstCcy rounding up (ceiling) using exact
// math/big arithmetic and explicit ISO-4217 minor-unit exponent scaling.
func ConvertCeil(srcMinor ledger.MinorUnits, rateScaled int64, srcCcy, dstCcy ledger.Currency) (ledger.MinorUnits, error) {
	num, den, err := scaledFraction(srcMinor, rateScaled, srcCcy, dstCcy)
	if err != nil {
		return 0, err
	}
	q, err := ceilDivBig(num, den)
	if err != nil {
		return 0, err
	}
	if !q.IsInt64() {
		return 0, fmt.Errorf("%w: ceil conversion %s", ErrFXOverflow, q.String())
	}
	return ledger.MinorUnits(q.Int64()), nil
}

// ConvertHalfEven converts srcMinor from srcCcy to dstCcy using Banker's rounding
// (round half to even) with exact math/big remainder comparison.
func ConvertHalfEven(srcMinor ledger.MinorUnits, rateScaled int64, srcCcy, dstCcy ledger.Currency) (ledger.MinorUnits, error) {
	num, den, err := scaledFraction(srcMinor, rateScaled, srcCcy, dstCcy)
	if err != nil {
		return 0, err
	}
	q, err := halfEvenDivBig(num, den)
	if err != nil {
		return 0, err
	}
	if !q.IsInt64() {
		return 0, fmt.Errorf("%w: half-even conversion %s", ErrFXOverflow, q.String())
	}
	return ledger.MinorUnits(q.Int64()), nil
}

// ComputeVolatilityBuffer computes ceil(baseMinor * bufferBps / 10000).
func ComputeVolatilityBuffer(baseMinor ledger.MinorUnits, bufferBps int) (ledger.MinorUnits, error) {
	if baseMinor < 0 || bufferBps < 0 {
		return 0, fmt.Errorf("%w: baseMinor=%d bufferBps=%d", ErrInvalidFXInput, baseMinor, bufferBps)
	}
	if baseMinor == 0 || bufferBps == 0 {
		return 0, nil
	}
	num := new(big.Int).Mul(big.NewInt(int64(baseMinor)), big.NewInt(int64(bufferBps)))
	q, err := ceilDivBig(num, big.NewInt(BpsScale))
	if err != nil {
		return 0, err
	}
	if !q.IsInt64() {
		return 0, fmt.Errorf("%w: volatility buffer %s", ErrFXOverflow, q.String())
	}
	return ledger.MinorUnits(q.Int64()), nil
}

// AllocateCumulativeCapture computes exact cumulative T0 FX allocation across partial
// captures, verifying that the caller-supplied previous cumulative state matches
// the T0 quote at prevCapturedMerchant before computing deltas.
//
// Invariants guaranteed:
//   - DeltaSpread >= 0 (contractual spread uses monotone floor division)
//   - DeltaCustomer == DeltaBridge + DeltaSpread + DeltaRounding
func AllocateCumulativeCapture(
	q QuoteSnapshot,
	prevCapturedMerchant ledger.MinorUnits,
	captureDeltaMerchant ledger.MinorUnits,
	prevCustomer ledger.MinorUnits,
	prevBridge ledger.MinorUnits,
	prevSpread ledger.MinorUnits,
	prevRounding ledger.MinorUnits,
) (CaptureAllocation, error) {
	if prevCapturedMerchant < 0 || captureDeltaMerchant <= 0 {
		return CaptureAllocation{}, fmt.Errorf("%w: prevCaptured=%d delta=%d", ErrInvalidFXInput, prevCapturedMerchant, captureDeltaMerchant)
	}

	// Validate caller's prior allocation matches the canonical T0 cumulative allocation
	// at prevCapturedMerchant (prevents corrupted/overflowing SQL states from wrapping deltas).
	expPrevCust, expPrevBridge, expPrevSpread, expPrevRounding, err := cumulativeForMerchant(q, prevCapturedMerchant)
	if err != nil {
		return CaptureAllocation{}, err
	}
	if prevCustomer != expPrevCust || prevBridge != expPrevBridge || prevSpread != expPrevSpread || prevRounding != expPrevRounding {
		return CaptureAllocation{}, fmt.Errorf(
			"%w: prior allocation (%d,%d,%d,%d) does not match canonical T0 state (%d,%d,%d,%d) at merchant=%d",
			ErrInvalidFXInput,
			prevCustomer, prevBridge, prevSpread, prevRounding,
			expPrevCust, expPrevBridge, expPrevSpread, expPrevRounding, prevCapturedMerchant,
		)
	}

	cumMerchantBig := new(big.Int).Add(big.NewInt(int64(prevCapturedMerchant)), big.NewInt(int64(captureDeltaMerchant)))
	if !cumMerchantBig.IsInt64() {
		return CaptureAllocation{}, fmt.Errorf("%w: cumulative merchant %s", ErrFXOverflow, cumMerchantBig.String())
	}
	cumMerchant := ledger.MinorUnits(cumMerchantBig.Int64())

	cumCust, cumBridge, cumSpread, cumRounding, err := cumulativeForMerchant(q, cumMerchant)
	if err != nil {
		return CaptureAllocation{}, err
	}

	dCust, err := ledger.CheckedSubMinorUnits(cumCust, prevCustomer)
	if err != nil {
		return CaptureAllocation{}, err
	}
	dBridge, err := ledger.CheckedSubMinorUnits(cumBridge, prevBridge)
	if err != nil {
		return CaptureAllocation{}, err
	}
	dSpread, err := ledger.CheckedSubMinorUnits(cumSpread, prevSpread)
	if err != nil {
		return CaptureAllocation{}, err
	}
	dRounding, err := ledger.CheckedSubMinorUnits(cumRounding, prevRounding)
	if err != nil {
		return CaptureAllocation{}, err
	}

	return CaptureAllocation{
		CumulativeMerchant: cumMerchant,
		CumulativeCustomer: cumCust,
		CumulativeBridge:   cumBridge,
		CumulativeSpread:   cumSpread,
		CumulativeRounding: cumRounding,
		DeltaCustomer:      dCust,
		DeltaBridge:        dBridge,
		DeltaSpread:        dSpread,
		DeltaRounding:      dRounding,
	}, nil
}

func cumulativeForMerchant(
	q QuoteSnapshot,
	merchantMinor ledger.MinorUnits,
) (cumCust, cumBridge, cumSpread, cumRounding ledger.MinorUnits, err error) {
	if q.MidRateScaled <= 0 || q.CustomerRateScaled <= 0 || q.SpreadBps < 0 {
		return 0, 0, 0, 0, fmt.Errorf("%w: invalid quote snapshot", ErrInvalidFXInput)
	}
	if merchantMinor == 0 {
		return 0, 0, 0, 0, nil
	}
	if q.MerchantCurrency == q.FundingCurrency {
		if q.MidRateScaled != RateScale || q.CustomerRateScaled != RateScale || q.SpreadBps != 0 {
			return 0, 0, 0, 0, fmt.Errorf("%w: same-currency quote must be identity 1:1 with 0 bps", ErrInvalidFXInput)
		}
		return merchantMinor, merchantMinor, 0, 0, nil
	}

	cumCust, err = ConvertCeil(merchantMinor, q.CustomerRateScaled, q.MerchantCurrency, q.FundingCurrency)
	if err != nil {
		return 0, 0, 0, 0, err
	}
	cumBridge, err = ConvertHalfEven(merchantMinor, q.MidRateScaled, q.MerchantCurrency, q.FundingCurrency)
	if err != nil {
		return 0, 0, 0, 0, err
	}

	// Contractual spread uses monotone floor division so DeltaSpread is guaranteed >= 0
	// as cumulative captured amount increases across partial captures.
	if q.SpreadBps > 0 {
		num, den, err := scaledFraction(merchantMinor, q.MidRateScaled, q.MerchantCurrency, q.FundingCurrency)
		if err != nil {
			return 0, 0, 0, 0, err
		}
		num.Mul(num, big.NewInt(int64(q.SpreadBps)))
		den.Mul(den, big.NewInt(BpsScale))
		qSpread := new(big.Int).Quo(num, den) // monotone floor for non-negative integers
		if !qSpread.IsInt64() {
			return 0, 0, 0, 0, fmt.Errorf("%w: spread %s", ErrFXOverflow, qSpread.String())
		}
		cumSpread = ledger.MinorUnits(qSpread.Int64())
	}

	// Exact residual ensures cumCust == cumBridge + cumSpread + cumRounding unconditionally.
	bigRes := new(big.Int).Sub(big.NewInt(int64(cumCust)), big.NewInt(int64(cumBridge)))
	bigRes.Sub(bigRes, big.NewInt(int64(cumSpread)))
	if !bigRes.IsInt64() {
		return 0, 0, 0, 0, fmt.Errorf("%w: rounding residual %s", ErrFXOverflow, bigRes.String())
	}
	cumRounding = ledger.MinorUnits(bigRes.Int64())

	return cumCust, cumBridge, cumSpread, cumRounding, nil
}

func scaledFraction(srcMinor ledger.MinorUnits, rateScaled int64, srcCcy, dstCcy ledger.Currency) (*big.Int, *big.Int, error) {
	if srcMinor < 0 || rateScaled <= 0 {
		return nil, nil, fmt.Errorf("%w: srcMinor=%d rateScaled=%d", ErrInvalidFXInput, srcMinor, rateScaled)
	}
	srcExp, err := MinorUnitExponent(srcCcy)
	if err != nil {
		return nil, nil, err
	}
	dstExp, err := MinorUnitExponent(dstCcy)
	if err != nil {
		return nil, nil, err
	}

	pow10 := func(exp int) *big.Int {
		return new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(exp)), nil)
	}

	num := new(big.Int).Mul(big.NewInt(int64(srcMinor)), big.NewInt(rateScaled))
	num.Mul(num, pow10(dstExp))

	den := new(big.Int).Mul(big.NewInt(RateScale), pow10(srcExp))
	return num, den, nil
}

func ceilDivBig(num, den *big.Int) (*big.Int, error) {
	if den.Sign() <= 0 {
		return nil, fmt.Errorf("%w: non-positive denominator", ErrInvalidFXInput)
	}
	q, r := new(big.Int), new(big.Int)
	q.QuoRem(num, den, r)
	if r.Sign() > 0 {
		q.Add(q, big.NewInt(1))
	}
	return q, nil
}

func halfEvenDivBig(num, den *big.Int) (*big.Int, error) {
	if den.Sign() <= 0 {
		return nil, fmt.Errorf("%w: non-positive denominator", ErrInvalidFXInput)
	}
	q, r := new(big.Int), new(big.Int)
	q.QuoRem(num, den, r)
	if r.Sign() == 0 {
		return q, nil
	}

	twiceR := new(big.Int).Lsh(r, 1)
	cmp := twiceR.Cmp(den)
	if cmp > 0 || (cmp == 0 && q.Bit(0) == 1) {
		q.Add(q, big.NewInt(1))
	}
	return q, nil
}

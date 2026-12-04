package fx_test

import (
	"math"
	"testing"

	"github.com/NachoEstevo/clearline/internal/fx"
	"github.com/NachoEstevo/clearline/internal/ledger"
)

func TestEURToUSD50BpsAndVolatilityBuffer(t *testing.T) {
	custRate, err := fx.ComputeCustomerRateScaled(110001000, 50)
	if err != nil {
		t.Fatalf("ComputeCustomerRateScaled: %v", err)
	}
	if custRate != 110551005 {
		t.Fatalf("expected 110551005, got %d", custRate)
	}

	custUSD, err := fx.ConvertCeil(10000, custRate, ledger.EUR, ledger.USD)
	if err != nil {
		t.Fatalf("ConvertCeil: %v", err)
	}
	if custUSD != 11056 {
		t.Fatalf("expected $110.56 (11056), got %d", custUSD)
	}

	buf, err := fx.ComputeVolatilityBuffer(custUSD, fx.DefaultVolatilityBufferBps)
	if err != nil {
		t.Fatalf("ComputeVolatilityBuffer: %v", err)
	}
	if buf != 222 {
		t.Fatalf("expected 2%% buffer = 222 ($2.22), got %d", buf)
	}
}

func TestISO4217ExponentScalingJPYAndKWD(t *testing.T) {
	jpyAmt, err := fx.ConvertHalfEven(10000, 150*fx.RateScale, ledger.USD, ledger.JPY)
	if err != nil {
		t.Fatalf("USD->JPY ConvertHalfEven: %v", err)
	}
	if jpyAmt != 15000 {
		t.Fatalf("expected 15000 JPY, got %d", jpyAmt)
	}

	usdFromJPY, err := fx.ConvertHalfEven(15000, 666667, ledger.JPY, ledger.USD)
	if err != nil {
		t.Fatalf("JPY->USD ConvertHalfEven: %v", err)
	}
	if usdFromJPY != 10000 {
		t.Fatalf("expected 10000 USD cents, got %d", usdFromJPY)
	}

	usdFromKWD, err := fx.ConvertHalfEven(10000, 326000000, ledger.KWD, ledger.USD)
	if err != nil {
		t.Fatalf("KWD->USD ConvertHalfEven: %v", err)
	}
	if usdFromKWD != 3260 {
		t.Fatalf("expected 3260 USD cents, got %d", usdFromKWD)
	}
}

func TestZeroMarkupRoundingDustToRoundingPnL(t *testing.T) {
	q := fx.QuoteSnapshot{
		MerchantCurrency:   ledger.EUR,
		FundingCurrency:    ledger.USD,
		MidRateScaled:      100010000,
		CustomerRateScaled: 100010000,
		SpreadBps:          0,
	}
	alloc, err := fx.AllocateCumulativeCapture(q, 0, 1000, 0, 0, 0, 0)
	if err != nil {
		t.Fatalf("AllocateCumulativeCapture: %v", err)
	}
	if alloc.DeltaCustomer != 1001 || alloc.DeltaBridge != 1000 || alloc.DeltaSpread != 0 || alloc.DeltaRounding != 1 {
		t.Fatalf("unexpected zero-markup rounding allocation: %+v", alloc)
	}
	if alloc.DeltaCustomer != alloc.DeltaBridge+alloc.DeltaSpread+alloc.DeltaRounding {
		t.Fatalf("allocation legs do not balance: %+v", alloc)
	}
}

func TestPartialCapture4Plus1MonotoneSpread(t *testing.T) {
	// Astra regression: EUR->USD at seeded rate (110001000) + 50bps, capturing 4 cents then 1 cent.
	// Spread revenue must never go negative; signed residual shifts cleanly via DeltaRounding.
	custRate, err := fx.ComputeCustomerRateScaled(110001000, 50)
	if err != nil {
		t.Fatalf("ComputeCustomerRateScaled: %v", err)
	}
	q := fx.QuoteSnapshot{
		MerchantCurrency:   ledger.EUR,
		FundingCurrency:    ledger.USD,
		MidRateScaled:      110001000,
		CustomerRateScaled: custRate,
		SpreadBps:          50,
	}

	a1, err := fx.AllocateCumulativeCapture(q, 0, 4, 0, 0, 0, 0)
	if err != nil {
		t.Fatalf("capture 4c: %v", err)
	}
	if a1.DeltaSpread < 0 {
		t.Fatalf("expected non-negative DeltaSpread on 4c, got %d", a1.DeltaSpread)
	}
	if a1.DeltaCustomer != a1.DeltaBridge+a1.DeltaSpread+a1.DeltaRounding {
		t.Fatalf("unbalanced 4c allocation: %+v", a1)
	}

	a2, err := fx.AllocateCumulativeCapture(
		q,
		a1.CumulativeMerchant, 1,
		a1.CumulativeCustomer, a1.CumulativeBridge, a1.CumulativeSpread, a1.CumulativeRounding,
	)
	if err != nil {
		t.Fatalf("capture +1c: %v", err)
	}
	if a2.DeltaSpread < 0 {
		t.Fatalf("expected non-negative DeltaSpread on 4c+1c, got %d", a2.DeltaSpread)
	}
	if a2.DeltaCustomer != a2.DeltaBridge+a2.DeltaSpread+a2.DeltaRounding {
		t.Fatalf("unbalanced +1c allocation: %+v", a2)
	}
}

func TestCumulativePartialCapturesMatchSingleShotCapture(t *testing.T) {
	custRate, err := fx.ComputeCustomerRateScaled(110001000, 50)
	if err != nil {
		t.Fatalf("ComputeCustomerRateScaled: %v", err)
	}
	q := fx.QuoteSnapshot{
		MerchantCurrency:   ledger.EUR,
		FundingCurrency:    ledger.USD,
		MidRateScaled:      110001000,
		CustomerRateScaled: custRate,
		SpreadBps:          50,
	}

	single, err := fx.AllocateCumulativeCapture(q, 0, 10000, 0, 0, 0, 0)
	if err != nil {
		t.Fatalf("single capture: %v", err)
	}

	parts := []ledger.MinorUnits{3333, 3333, 3334}
	var prevMerch, prevCust, prevBridge, prevSpread, prevRounding ledger.MinorUnits
	var sumCust, sumBridge, sumSpread, sumRounding ledger.MinorUnits

	for _, p := range parts {
		alloc, err := fx.AllocateCumulativeCapture(q, prevMerch, p, prevCust, prevBridge, prevSpread, prevRounding)
		if err != nil {
			t.Fatalf("partial capture %d: %v", p, err)
		}
		if alloc.DeltaSpread < 0 {
			t.Fatalf("negative DeltaSpread %d on partial %d", alloc.DeltaSpread, p)
		}
		if alloc.DeltaCustomer != alloc.DeltaBridge+alloc.DeltaSpread+alloc.DeltaRounding {
			t.Fatalf("partial delta unbalanced: %+v", alloc)
		}
		sumCust += alloc.DeltaCustomer
		sumBridge += alloc.DeltaBridge
		sumSpread += alloc.DeltaSpread
		sumRounding += alloc.DeltaRounding

		prevMerch = alloc.CumulativeMerchant
		prevCust = alloc.CumulativeCustomer
		prevBridge = alloc.CumulativeBridge
		prevSpread = alloc.CumulativeSpread
		prevRounding = alloc.CumulativeRounding
	}

	if sumCust != single.CumulativeCustomer || sumBridge != single.CumulativeBridge ||
		sumSpread != single.CumulativeSpread || sumRounding != single.CumulativeRounding {
		t.Fatalf("3-way split (%d,%d,%d,%d) != single (%d,%d,%d,%d)",
			sumCust, sumBridge, sumSpread, sumRounding,
			single.CumulativeCustomer, single.CumulativeBridge, single.CumulativeSpread, single.CumulativeRounding)
	}
}

func TestPriorAllocationTamperAndOverflowGuards(t *testing.T) {
	qSame := fx.QuoteSnapshot{
		MerchantCurrency:   ledger.USD,
		FundingCurrency:    ledger.USD,
		MidRateScaled:      fx.RateScale,
		CustomerRateScaled: fx.RateScale,
		SpreadBps:          0,
	}
	// Corrupted prevRounding=math.MinInt64 must be rejected cleanly instead of wrapping.
	if _, err := fx.AllocateCumulativeCapture(qSame, 0, 1, 0, 0, 0, math.MinInt64); err == nil {
		t.Fatal("expected rejection of corrupted prior allocation state")
	}

	// ComputeCustomerRateScaled must handle MaxInt spreadBps in big.Int without wrapping negative,
	// and return ErrFXOverflow when the scaled result exceeds int64.
	rate, err := fx.ComputeCustomerRateScaled(1, math.MaxInt)
	if err != nil || rate <= 0 {
		t.Fatalf("expected positive non-wrapping rate for mid=1 spreadBps=MaxInt, got rate=%d err=%v", rate, err)
	}
	if _, err := fx.ComputeCustomerRateScaled(20000, math.MaxInt); err == nil {
		t.Fatal("expected overflow error on mid=20000 spreadBps=MaxInt")
	}
}

func TestBankersHalfEvenTieBreakingAndOverflowGuard(t *testing.T) {
	evenDown, err := fx.ConvertHalfEven(100, 100500000, ledger.USD, ledger.USD)
	if err != nil || evenDown != 100 {
		t.Fatalf("expected 100, got %d (err=%v)", evenDown, err)
	}
	evenUp, err := fx.ConvertHalfEven(300, 100500000, ledger.USD, ledger.USD)
	if err != nil || evenUp != 302 {
		t.Fatalf("expected 302, got %d (err=%v)", evenUp, err)
	}
	if _, err := fx.ConvertCeil(math.MaxInt64, 2*fx.RateScale, ledger.USD, ledger.USD); err == nil {
		t.Fatal("expected overflow error on MaxInt64 * 2")
	}
}

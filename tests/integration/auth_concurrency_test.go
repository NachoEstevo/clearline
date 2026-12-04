package integration_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NachoEstevo/clearline/internal/authorization"
	"github.com/NachoEstevo/clearline/internal/httpapi"
	"github.com/NachoEstevo/clearline/internal/ledger"
	"github.com/NachoEstevo/clearline/internal/postgres"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
)

func mustCreateCard(
	t *testing.T,
	pools *postgres.Pools,
	orgID uuid.UUID,
	baseCcy ledger.Currency,
	fallbacks []ledger.Currency,
	perTx, daily, monthly ledger.MinorUnits,
	blockedMCCs, blockedCountries []string,
) authorization.Card {
	t.Helper()
	card, err := authorization.CreateCard(t.Context(), pools.Worker, authorization.CreateCardRequest{
		OrganizationID:     orgID,
		CardholderName:     "Test Cardholder",
		Last4:              "4242",
		BaseCurrency:       baseCcy,
		FallbackCurrencies: fallbacks,
		LimitCurrency:      baseCcy,
		PerTxLimitMinor:    perTx,
		DailyLimitMinor:    daily,
		MonthlyLimitMinor:  monthly,
		BlockedMCCs:        blockedMCCs,
		BlockedCountries:   blockedCountries,
	})
	if err != nil {
		t.Fatalf("CreateCard: %v", err)
	}
	return card
}

func TestCardAuthorizationPoliciesAndReversalWindowCreditBack(t *testing.T) {
	ctx, pools := setupTestEnv(t)
	orgID := uuid.New()
	custUSD := createOrgOperatingAccount(t, ctx, pools, orgID, ledger.USD)
	fundCustomerAccount(t, ctx, pools, custUSD, 50000, "dep-pol-"+orgID.String())

	card := mustCreateCard(t, pools, orgID, ledger.USD, []ledger.Currency{ledger.USD}, 10000, 12000, 50000, []string{"7995"}, []string{"KP"})

	rMCC, err := authorization.Authorize(ctx, pools.Auth, authorization.AuthRequest{
		Network: "VISA", NetworkAuthID: "net-mcc-" + orgID.String(),
		CardID: card.ID, MerchantID: "mrc_casino", MCC: "7995", MerchantCountry: "US",
		MerchantAmount: 1000, MerchantCurrency: ledger.USD,
	})
	if err != nil || rMCC.Decision != authorization.DecisionDeclined || rMCC.ResponseCode != "57" {
		t.Fatalf("expected MCC decline 57, got resp=%+v err=%v", rMCC, err)
	}

	rGeo, err := authorization.Authorize(ctx, pools.Auth, authorization.AuthRequest{
		Network: "VISA", NetworkAuthID: "net-geo-" + orgID.String(),
		CardID: card.ID, MerchantID: "mrc_geo", MCC: "5812", MerchantCountry: "KP",
		MerchantAmount: 1000, MerchantCurrency: ledger.USD,
	})
	if err != nil || rGeo.Decision != authorization.DecisionDeclined || rGeo.ResponseCode != "57" {
		t.Fatalf("expected country decline 57, got resp=%+v err=%v", rGeo, err)
	}

	r1, err := authorization.Authorize(ctx, pools.Auth, authorization.AuthRequest{
		Network: "VISA", NetworkAuthID: "net-ok1-" + orgID.String(),
		CardID: card.ID, MerchantID: "mrc_aws", MCC: "7372", MerchantCountry: "US",
		MerchantAmount: 8000, MerchantCurrency: ledger.USD,
	})
	if err != nil || r1.Decision != authorization.DecisionApproved {
		t.Fatalf("expected approval, got resp=%+v err=%v", r1, err)
	}

	rLim, err := authorization.Authorize(ctx, pools.Auth, authorization.AuthRequest{
		Network: "VISA", NetworkAuthID: "net-lim-" + orgID.String(),
		CardID: card.ID, MerchantID: "mrc_aws", MCC: "7372", MerchantCountry: "US",
		MerchantAmount: 5000, MerchantCurrency: ledger.USD,
	})
	if err != nil || rLim.Decision != authorization.DecisionDeclined || rLim.ResponseCode != "61" {
		t.Fatalf("expected spend limit decline 61, got resp=%+v err=%v", rLim, err)
	}

	rev, err := authorization.ReverseAuthorization(ctx, pools.Worker, r1.AuthorizationID, "merchant_cancel")
	if err != nil || rev.NoOp || rev.ReleasedMinor != 8000 || rev.NewStatus != authorization.StatusReversed {
		t.Fatalf("unexpected reversal result: %+v err=%v", rev, err)
	}

	r2, err := authorization.Authorize(ctx, pools.Auth, authorization.AuthRequest{
		Network: "VISA", NetworkAuthID: "net-ok2-" + orgID.String(),
		CardID: card.ID, MerchantID: "mrc_aws", MCC: "7372", MerchantCountry: "US",
		MerchantAmount: 5000, MerchantCurrency: ledger.USD,
	})
	if err != nil || r2.Decision != authorization.DecisionApproved {
		t.Fatalf("expected approval after reversal window credit-back, got resp=%+v err=%v", r2, err)
	}

	if err := authorization.SetCardStatus(ctx, pools.Worker, card.ID, "FROZEN"); err != nil {
		t.Fatalf("SetCardStatus: %v", err)
	}
	rFrz, err := authorization.Authorize(ctx, pools.Auth, authorization.AuthRequest{
		Network: "VISA", NetworkAuthID: "net-frz-" + orgID.String(),
		CardID: card.ID, MerchantID: "mrc_aws", MCC: "7372", MerchantCountry: "US",
		MerchantAmount: 1000, MerchantCurrency: ledger.USD,
	})
	if err != nil || rFrz.Decision != authorization.DecisionDeclined || rFrz.ResponseCode != "62" {
		t.Fatalf("expected frozen card decline 62, got resp=%+v err=%v", rFrz, err)
	}

	audit, err := ledger.VerifyInvariants(ctx, pools.Worker)
	if err != nil || !audit.Passed {
		t.Fatalf("VerifyInvariants failed: err=%v audit=%+v", err, audit)
	}
}

func TestAutoFXSinglePocketFallbackAndVolatilityBuffer(t *testing.T) {
	ctx, pools := setupTestEnv(t)
	orgID := uuid.New()
	custUSD := createOrgOperatingAccount(t, ctx, pools, orgID, ledger.USD)
	fundCustomerAccount(t, ctx, pools, custUSD, 20000, "dep-autofx-"+orgID.String())

	card := mustCreateCard(t, pools, orgID, ledger.USD, []ledger.Currency{ledger.EUR, ledger.USD}, 50000, 100000, 500000, nil, nil)

	resp, err := authorization.Authorize(ctx, pools.Auth, authorization.AuthRequest{
		Network: "MASTERCARD", NetworkAuthID: "mc-fx-" + orgID.String(),
		CardID: card.ID, MerchantID: "mrc_sncf_paris", MCC: "4112", MerchantCountry: "FR",
		MerchantAmount: 10000, MerchantCurrency: ledger.EUR,
	})
	if err != nil || resp.Decision != authorization.DecisionApproved {
		t.Fatalf("expected Auto-FX approval, got resp=%+v err=%v", resp, err)
	}
	if resp.FundingCurrency != ledger.USD || resp.HoldAmountMinor != 11278 || resp.VolatilityBufferMinor != 222 {
		t.Fatalf("unexpected Auto-FX hold breakdown: %+v", resp)
	}

	snap, err := ledger.GetAccountBalance(ctx, pools.Auth, custUSD.ID)
	if err != nil {
		t.Fatalf("GetAccountBalance: %v", err)
	}
	if snap.PendingDebit != 11278 || snap.AvailableBalance != 8722 {
		t.Fatalf("expected pending=11278 available=8722, got pending=%d avail=%d", snap.PendingDebit, snap.AvailableBalance)
	}

	audit, err := ledger.VerifyInvariants(ctx, pools.Worker)
	if err != nil || !audit.Passed {
		t.Fatalf("VerifyInvariants failed: err=%v audit=%+v", err, audit)
	}
}

func Test200xDoubleSpendConcurrencyStorm(t *testing.T) {
	ctx, pools := setupTestEnv(t)
	orgID := uuid.New()
	custUSD := createOrgOperatingAccount(t, ctx, pools, orgID, ledger.USD)
	fundCustomerAccount(t, ctx, pools, custUSD, 10000, "dep-200x-"+orgID.String())

	card := mustCreateCard(t, pools, orgID, ledger.USD, []ledger.Currency{ledger.USD}, 10000, 1000000, 1000000, nil, nil)

	const total = 200
	start := make(chan struct{})
	var wg sync.WaitGroup
	var approved, declined, deadlocks, unexpected int64

	for i := 0; i < total; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start

			res, err := authorization.Authorize(ctx, pools.Auth, authorization.AuthRequest{
				HTTPIdempotencyKey: fmt.Sprintf("storm-%s-%d", orgID.String(), idx),
				Network:            "VISA",
				NetworkAuthID:      fmt.Sprintf("vis-storm-%s-%d", orgID.String(), idx),
				CardID:             card.ID,
				MerchantID:         "mrc_double_spend",
				MCC:                "5999",
				MerchantCountry:    "US",
				MerchantAmount:     10000,
				MerchantCurrency:   ledger.USD,
			})
			if err != nil {
				var pgErr *pgconn.PgError
				if errors.As(err, &pgErr) && pgErr.Code == "40P01" {
					atomic.AddInt64(&deadlocks, 1)
				} else {
					atomic.AddInt64(&unexpected, 1)
				}
				return
			}
			if res.Decision == authorization.DecisionApproved {
				atomic.AddInt64(&approved, 1)
			} else if res.Decision == authorization.DecisionDeclined && res.ResponseCode == authorization.RespInsufficientFunds {
				atomic.AddInt64(&declined, 1)
			} else {
				atomic.AddInt64(&unexpected, 1)
			}
		}(i)
	}

	close(start)
	wg.Wait()

	if approved != 1 || declined != 199 || deadlocks != 0 || unexpected != 0 {
		t.Fatalf("200x storm mismatch: approved=%d declined=%d deadlocks=%d unexpected=%d", approved, declined, deadlocks, unexpected)
	}

	snap, err := ledger.GetAccountBalance(ctx, pools.Auth, custUSD.ID)
	if err != nil {
		t.Fatalf("GetAccountBalance: %v", err)
	}
	if snap.AvailableBalance != 0 || snap.PendingDebit != 10000 || snap.PostedBalance != 10000 {
		t.Fatalf("balance mismatch after storm: %+v", snap)
	}

	audit, err := ledger.VerifyInvariants(ctx, pools.Worker)
	if err != nil || !audit.Passed {
		t.Fatalf("VerifyInvariants after 200x storm failed: err=%v audit=%+v", err, audit)
	}
}

func Test25xIdempotencyRaceTamperAndNetworkRetry(t *testing.T) {
	ctx, pools := setupTestEnv(t)
	orgID := uuid.New()
	custUSD := createOrgOperatingAccount(t, ctx, pools, orgID, ledger.USD)
	fundCustomerAccount(t, ctx, pools, custUSD, 50000, "dep-idem-"+orgID.String())
	card := mustCreateCard(t, pools, orgID, ledger.USD, []ledger.Currency{ledger.USD}, 50000, 500000, 500000, nil, nil)

	const contenders = 25
	primaryEntered := make(chan struct{}, 1)
	releasePrimary := make(chan struct{})
	primaryDone := make(chan error, 1)
	sharedHTTPKey := "idem-race-" + orgID.String()
	netAuthID := "vis-idem-" + orgID.String()

	var primaryResp authorization.AuthResponse
	var inFlights, errs int64

	go func() {
		res, err := authorization.Authorize(ctx, pools.Auth, authorization.AuthRequest{
			HTTPIdempotencyKey: sharedHTTPKey,
			Network:            "VISA",
			NetworkAuthID:      netAuthID,
			CardID:             card.ID,
			MerchantID:         "mrc_idem",
			MCC:                "5812",
			MerchantCountry:    "US",
			MerchantAmount:     5000,
			MerchantCurrency:   ledger.USD,
			InFlightHook: func() {
				primaryEntered <- struct{}{}
				select {
				case <-releasePrimary:
				case <-ctx.Done():
				}
			},
		})
		primaryResp = res
		primaryDone <- err
	}()

	select {
	case <-primaryEntered:
	case pErr := <-primaryDone:
		t.Fatalf("primary exited before InFlightHook: %v", pErr)
	case <-ctx.Done():
		t.Fatalf("timed out waiting for primary InFlightHook: %v", ctx.Err())
	}

	var cWG sync.WaitGroup
	for i := 0; i < contenders-1; i++ {
		cWG.Add(1)
		go func() {
			defer cWG.Done()
			_, err := authorization.Authorize(ctx, pools.Auth, authorization.AuthRequest{
				HTTPIdempotencyKey: sharedHTTPKey,
				Network:            "VISA",
				NetworkAuthID:      netAuthID,
				CardID:             card.ID,
				MerchantID:         "mrc_idem",
				MCC:                "5812",
				MerchantCountry:    "US",
				MerchantAmount:     5000,
				MerchantCurrency:   ledger.USD,
			})
			if errors.Is(err, authorization.ErrIdempotencyInFlight) {
				atomic.AddInt64(&inFlights, 1)
			} else {
				atomic.AddInt64(&errs, 1)
			}
		}()
	}
	cWG.Wait()
	close(releasePrimary)

	if pErr := <-primaryDone; pErr != nil {
		t.Fatalf("primary Authorize failed: %v", pErr)
	}
	if primaryResp.Decision != authorization.DecisionApproved || primaryResp.HoldAmountMinor != 5000 || inFlights != 24 || errs != 0 {
		t.Fatalf("25x in-flight race mismatch: primary=%+v inFlights=%d errs=%d", primaryResp, inFlights, errs)
	}

	// +1 cent payload tamper -> ErrIdempotencyPayloadMismatch (422).
	_, tamperErr := authorization.Authorize(ctx, pools.Auth, authorization.AuthRequest{
		HTTPIdempotencyKey: sharedHTTPKey,
		Network:            "VISA",
		NetworkAuthID:      netAuthID,
		CardID:             card.ID,
		MerchantID:         "mrc_idem",
		MCC:                "5812",
		MerchantCountry:    "US",
		MerchantAmount:     5001,
		MerchantCurrency:   ledger.USD,
	})
	if !errors.Is(tamperErr, authorization.ErrIdempotencyPayloadMismatch) {
		t.Fatalf("expected ErrIdempotencyPayloadMismatch, got %v", tamperErr)
	}

	// Reverse primary hold (verify real release = 5000 to REVERSED), then replay BOTH paths:
	// original HTTP key AND brand-new HTTP key + same network identity must BOTH return
	// the exact immutable T0 APPROVED response while pending_debit_total stays 0.
	rev, err := authorization.ReverseAuthorization(ctx, pools.Worker, primaryResp.AuthorizationID, "test_rev")
	if err != nil || rev.NoOp || rev.ReleasedMinor != 5000 || rev.NewStatus != authorization.StatusReversed {
		t.Fatalf("expected real 5000 reversal, got rev=%+v err=%v", rev, err)
	}

	httpReplay, err := authorization.Authorize(ctx, pools.Auth, authorization.AuthRequest{
		HTTPIdempotencyKey: sharedHTTPKey,
		Network:            "VISA",
		NetworkAuthID:      netAuthID,
		CardID:             card.ID,
		MerchantID:         "mrc_idem",
		MCC:                "5812",
		MerchantCountry:    "US",
		MerchantAmount:     5000,
		MerchantCurrency:   ledger.USD,
	})
	if err != nil || !httpReplay.IdempotentReplayed || httpReplay.AuthorizationID != primaryResp.AuthorizationID ||
		httpReplay.Status != authorization.StatusAuthorized || httpReplay.HoldAmountMinor != 5000 {
		t.Fatalf("HTTP replay after reversal mismatch: %+v err=%v", httpReplay, err)
	}

	netReplay, err := authorization.Authorize(ctx, pools.Auth, authorization.AuthRequest{
		HTTPIdempotencyKey: "brand-new-http-key-" + orgID.String(),
		Network:            "VISA",
		NetworkAuthID:      netAuthID,
		CardID:             card.ID,
		MerchantID:         "mrc_idem",
		MCC:                "5812",
		MerchantCountry:    "US",
		MerchantAmount:     5000,
		MerchantCurrency:   ledger.USD,
	})
	if err != nil || !netReplay.IdempotentReplayed || netReplay.AuthorizationID != primaryResp.AuthorizationID ||
		netReplay.Status != authorization.StatusAuthorized || netReplay.HoldAmountMinor != 5000 {
		t.Fatalf("network replay after reversal mismatch: %+v err=%v", netReplay, err)
	}

	snap, err := ledger.GetAccountBalance(ctx, pools.Auth, custUSD.ID)
	if err != nil || snap.PendingDebit != 0 {
		t.Fatalf("expected pending_debit=0 after replays, got %+v err=%v", snap, err)
	}

	// Declined auth committed idempotently stays DECLINED even after account is funded.
	orgPoor := uuid.New()
	poorUSD := createOrgOperatingAccount(t, ctx, pools, orgPoor, ledger.USD)
	poorCard := mustCreateCard(t, pools, orgPoor, ledger.USD, []ledger.Currency{ledger.USD}, 50000, 500000, 500000, nil, nil)
	declKey := "decl-key-" + orgPoor.String()
	declNet := "vis-decl-" + orgPoor.String()

	d1, err := authorization.Authorize(ctx, pools.Auth, authorization.AuthRequest{
		HTTPIdempotencyKey: declKey, Network: "VISA", NetworkAuthID: declNet,
		CardID: poorCard.ID, MerchantID: "mrc_1", MCC: "5812", MerchantCountry: "US",
		MerchantAmount: 1000, MerchantCurrency: ledger.USD,
	})
	if err != nil || d1.Decision != authorization.DecisionDeclined {
		t.Fatalf("expected initial decline, got %+v err=%v", d1, err)
	}
	fundCustomerAccount(t, ctx, pools, poorUSD, 50000, "dep-after-decl-"+orgPoor.String())
	d2, err := authorization.Authorize(ctx, pools.Auth, authorization.AuthRequest{
		HTTPIdempotencyKey: declKey, Network: "VISA", NetworkAuthID: declNet,
		CardID: poorCard.ID, MerchantID: "mrc_1", MCC: "5812", MerchantCountry: "US",
		MerchantAmount: 1000, MerchantCurrency: ledger.USD,
	})
	if err != nil || d2.Decision != authorization.DecisionDeclined || !d2.IdempotentReplayed {
		t.Fatalf("expected declined replay even after top-up, got %+v err=%v", d2, err)
	}
}

func TestOpposingAutoFXAndExpiryDeadlockTorture(t *testing.T) {
	ctx, pools := setupTestEnv(t)
	orgID := uuid.New()
	custUSD := createOrgOperatingAccount(t, ctx, pools, orgID, ledger.USD)
	custEUR := createOrgOperatingAccount(t, ctx, pools, orgID, ledger.EUR)
	fundCustomerAccount(t, ctx, pools, custUSD, 500000, "dep-tort-usd-"+orgID.String())
	fundCustomerAccount(t, ctx, pools, custEUR, 500000, "dep-tort-eur-"+orgID.String())

	// Charge both cards in GBP (no GBP pocket exists!) with opposing fallback priorities:
	// cardA -> [EUR, USD] (must convert GBP->EUR and lock both EUR & USD pockets)
	// cardB -> [USD, EUR] (must convert GBP->USD and lock both USD & EUR pockets)
	// Also run an overlapping background ExpireStaleHolds sweeper continuously while authorizations execute.
	cardA := mustCreateCard(t, pools, orgID, ledger.USD, []ledger.Currency{ledger.EUR, ledger.USD}, 50000, 500000, 5000000, nil, nil)
	cardB := mustCreateCard(t, pools, orgID, ledger.EUR, []ledger.Currency{ledger.USD, ledger.EUR}, 50000, 500000, 5000000, nil, nil)

	const workers = 40
	start := make(chan struct{})
	stopSweeper := make(chan struct{})
	var wg sync.WaitGroup
	var deadlocks, unexpected, eurFXApproved, usdFXApproved, reversedCount, expiredCount int64

	// Independent sweeper goroutine racing authorizations in parallel.
	var sweeperWG sync.WaitGroup
	sweeperWG.Add(1)
	go func() {
		defer sweeperWG.Done()
		for {
			select {
			case <-stopSweeper:
				return
			default:
				res, sErr := authorization.ExpireStaleHolds(ctx, pools.Worker, 50)
				if sErr != nil {
					var pgErr *pgconn.PgError
					if errors.As(sErr, &pgErr) && pgErr.Code == "40P01" {
						atomic.AddInt64(&deadlocks, 1)
					} else {
						atomic.AddInt64(&unexpected, 1)
					}
				} else {
					atomic.AddInt64(&expiredCount, int64(len(res)))
				}
				time.Sleep(5 * time.Millisecond)
			}
		}
	}()

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start

			card := cardA
			expectedCcy := ledger.EUR
			if idx%2 == 1 {
				card = cardB
				expectedCcy = ledger.USD
			}

			res, err := authorization.Authorize(ctx, pools.Auth, authorization.AuthRequest{
				HTTPIdempotencyKey: fmt.Sprintf("tort-%s-%d", orgID.String(), idx),
				Network:            "VISA",
				NetworkAuthID:      fmt.Sprintf("vis-tort-%s-%d", orgID.String(), idx),
				CardID:             card.ID,
				MerchantID:         "mrc_torture",
				MCC:                "5812",
				MerchantCountry:    "GB",
				MerchantAmount:     2000,
				MerchantCurrency:   ledger.GBP,
			})
			if err != nil {
				var pgErr *pgconn.PgError
				if errors.As(err, &pgErr) && pgErr.Code == "40P01" {
					atomic.AddInt64(&deadlocks, 1)
				} else {
					atomic.AddInt64(&unexpected, 1)
				}
				return
			}
			if res.Decision != authorization.DecisionApproved || res.FundingCurrency != expectedCcy {
				atomic.AddInt64(&unexpected, 1)
				return
			}
			if expectedCcy == ledger.EUR {
				atomic.AddInt64(&eurFXApproved, 1)
			} else {
				atomic.AddInt64(&usdFXApproved, 1)
			}

			if idx%4 == 0 {
				rev, rErr := authorization.ReverseAuthorization(ctx, pools.Worker, res.AuthorizationID, "torture_rev")
				if rErr != nil {
					var pgErr *pgconn.PgError
					if errors.As(rErr, &pgErr) && pgErr.Code == "40P01" {
						atomic.AddInt64(&deadlocks, 1)
					} else {
						atomic.AddInt64(&unexpected, 1)
					}
				} else if !rev.NoOp && rev.NewStatus == authorization.StatusReversed {
					atomic.AddInt64(&reversedCount, 1)
				}
			} else if idx%4 == 1 {
				if fErr := authorization.FastForwardExpiry(ctx, pools.Worker, res.AuthorizationID); fErr != nil {
					atomic.AddInt64(&unexpected, 1)
				}
			}
		}(i)
	}

	close(start)
	wg.Wait()
	// Give the background sweeper a brief moment to sweep remaining fast-forwarded holds, then stop and do one deterministic drain.
	time.Sleep(50 * time.Millisecond)
	close(stopSweeper)
	sweeperWG.Wait()

	finalSweep, err := authorization.ExpireStaleHolds(ctx, pools.Worker, 50)
	if err != nil {
		t.Fatalf("final ExpireStaleHolds: %v", err)
	}
	expiredCount += int64(len(finalSweep))

	if deadlocks != 0 || unexpected != 0 || eurFXApproved != 20 || usdFXApproved != 20 || reversedCount != 10 || expiredCount < 10 {
		t.Fatalf("deadlock torture mismatch: deadlocks=%d unexpected=%d eurFX=%d usdFX=%d rev=%d exp=%d",
			deadlocks, unexpected, eurFXApproved, usdFXApproved, reversedCount, expiredCount)
	}

	audit, err := ledger.VerifyInvariants(ctx, pools.Worker)
	if err != nil || !audit.Passed {
		t.Fatalf("VerifyInvariants after deadlock torture failed: err=%v audit=%+v", err, audit)
	}
}

func TestHTTPAuthorizationsEndpointIncluding409And422(t *testing.T) {
	ctx, pools := setupTestEnv(t)
	orgID := uuid.New()
	custUSD := createOrgOperatingAccount(t, ctx, pools, orgID, ledger.USD)
	fundCustomerAccount(t, ctx, pools, custUSD, 25000, "dep-http-"+orgID.String())
	card := mustCreateCard(t, pools, orgID, ledger.USD, []ledger.Currency{ledger.USD}, 25000, 100000, 500000, nil, nil)

	srv := httptest.NewServer(httpapi.NewHandler(pools, discardLogger()))
	defer srv.Close()

	// 1. Test real HTTP 409 Conflict + Retry-After: 1 while advisory lock is held in-flight.
	inflightKey := "http-409-" + orgID.String()
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	primaryDone := make(chan error, 1)
	go func() {
		_, pErr := authorization.Authorize(ctx, pools.Auth, authorization.AuthRequest{
			HTTPIdempotencyKey: inflightKey,
			Network:            "VISA",
			NetworkAuthID:      "vis-http-409-" + orgID.String(),
			CardID:             card.ID,
			MerchantID:         "mrc_http",
			MCC:                "5812",
			MerchantCountry:    "US",
			MerchantAmount:     1500,
			MerchantCurrency:   ledger.USD,
			InFlightHook: func() {
				entered <- struct{}{}
				select {
				case <-release:
				case <-ctx.Done():
				}
			},
		})
		primaryDone <- pErr
	}()
	select {
	case <-entered:
	case pErr := <-primaryDone:
		t.Fatalf("primary exited early: %v", pErr)
	case <-ctx.Done():
		t.Fatalf("timed out: %v", ctx.Err())
	}

	body409, _ := json.Marshal(map[string]string{
		"network":               "VISA",
		"network_auth_id":       "vis-http-409-" + orgID.String(),
		"card_id":               card.ID.String(),
		"merchant_id":           "mrc_http",
		"mcc":                   "5812",
		"merchant_country":      "US",
		"merchant_amount_minor": "1500",
		"merchant_currency":     "USD",
	})
	req409, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/authorizations", bytes.NewReader(body409))
	req409.Header.Set("Content-Type", "application/json")
	req409.Header.Set("Idempotency-Key", inflightKey)
	resp409, err := http.DefaultClient.Do(req409)
	if err != nil {
		t.Fatalf("HTTP 409 check request failed: %v", err)
	}
	resp409.Body.Close()
	close(release)
	if pErr := <-primaryDone; pErr != nil {
		t.Fatalf("primary Authorize failed: %v", pErr)
	}
	if resp409.StatusCode != http.StatusConflict || resp409.Header.Get("Retry-After") != "1" {
		t.Fatalf("expected HTTP 409 with Retry-After=1, got status=%d retry=%q", resp409.StatusCode, resp409.Header.Get("Retry-After"))
	}

	// 2. Test 200 -> 200 Idempotent-Replayed -> 422 Tamper -> /v1/invariants/verify.
	payload := map[string]string{
		"network":               "VISA",
		"network_auth_id":       "vis-http-" + orgID.String(),
		"card_id":               card.ID.String(),
		"merchant_id":           "mrc_http",
		"mcc":                   "5812",
		"merchant_country":      "US",
		"merchant_amount_minor": "4500",
		"merchant_currency":     "USD",
	}
	raw, _ := json.Marshal(payload)

	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/authorizations", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", "http-k1-"+orgID.String())
	resp1, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST /v1/authorizations: %v", err)
	}
	resp1.Body.Close()
	if resp1.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp1.StatusCode)
	}

	req2, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/authorizations", bytes.NewReader(raw))
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("Idempotency-Key", "http-k1-"+orgID.String())
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatalf("replay POST: %v", err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK || resp2.Header.Get("Idempotent-Replayed") != "true" {
		t.Fatalf("expected 200 with Idempotent-Replayed=true, got status=%d hdr=%q", resp2.StatusCode, resp2.Header.Get("Idempotent-Replayed"))
	}

	payload["merchant_amount_minor"] = "4501"
	tamperRaw, _ := json.Marshal(payload)
	req3, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/authorizations", bytes.NewReader(tamperRaw))
	req3.Header.Set("Content-Type", "application/json")
	req3.Header.Set("Idempotency-Key", "http-k1-"+orgID.String())
	resp3, err := http.DefaultClient.Do(req3)
	if err != nil {
		t.Fatalf("tamper POST: %v", err)
	}
	resp3.Body.Close()
	if resp3.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 on payload mismatch, got %d", resp3.StatusCode)
	}

	invResp, err := http.Post(srv.URL+"/v1/invariants/verify", "application/json", nil)
	if err != nil {
		t.Fatalf("POST /v1/invariants/verify: %v", err)
	}
	defer invResp.Body.Close()
	var audit ledger.InvariantAuditReport
	if err := json.NewDecoder(invResp.Body).Decode(&audit); err != nil || !audit.Passed {
		t.Fatalf("expected passed invariant audit via HTTP, got %+v err=%v", audit, err)
	}
}

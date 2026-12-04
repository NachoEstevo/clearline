package chaos

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/NachoEstevo/clearline/internal/authorization"
	"github.com/NachoEstevo/clearline/internal/clearing"
	"github.com/NachoEstevo/clearline/internal/ledger"
	"github.com/NachoEstevo/clearline/internal/postgres"
	"github.com/NachoEstevo/clearline/internal/reconciliation"
	"github.com/NachoEstevo/clearline/internal/webhooks"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
)

type ScenarioReport struct {
	Scenario         string         `json:"scenario"`
	Passed           bool           `json:"passed"`
	Summary          string         `json:"summary"`
	InvariantsPassed bool           `json:"invariants_passed"`
	InvariantChecks  int            `json:"invariant_checks"`
	DurationMS       int64          `json:"duration_ms"`
	Metrics          map[string]any `json:"metrics"`
}

func RunDoubleSpendStorm(ctx context.Context, pools *postgres.Pools) (ScenarioReport, error) {
	tStart := time.Now()
	orgID := uuid.New()
	custUSD, err := ledger.CreateAccount(ctx, pools.Worker, ledger.CreateAccountRequest{
		Code: ledger.CodeCustOperating(orgID, ledger.USD), OrganizationID: &orgID,
		Category: ledger.CategoryLiability, Currency: ledger.USD, EnforceNonNegativePosted: true,
	})
	if err != nil {
		return ScenarioReport{}, err
	}
	fboUSD, err := ledger.GetAccountByCode(ctx, pools.Worker, ledger.CodeFBOCash(ledger.USD))
	if err != nil {
		return ScenarioReport{}, err
	}
	if _, err := ledger.Post(ctx, pools.Worker, ledger.PostingRequest{
		TransactionType: "DEPOSIT", ReferenceType: "chaos_seed", ReferenceID: orgID.String(),
		Legs: []ledger.Leg{
			{AccountID: fboUSD.ID, Currency: ledger.USD, Direction: ledger.Debit, Amount: 10000},
			{AccountID: custUSD.ID, Currency: ledger.USD, Direction: ledger.Credit, Amount: 10000},
		},
	}); err != nil {
		return ScenarioReport{}, err
	}
	card, err := authorization.CreateCard(ctx, pools.Worker, authorization.CreateCardRequest{
		OrganizationID: orgID, CardholderName: "Chaos Storm Card", Last4: "9999",
		BaseCurrency: ledger.USD, FallbackCurrencies: []ledger.Currency{ledger.USD},
		LimitCurrency: ledger.USD, PerTxLimitMinor: 10000, DailyLimitMinor: 1000000, MonthlyLimitMinor: 1000000,
	})
	if err != nil {
		return ScenarioReport{}, err
	}

	const total = 200
	latencies := make([]int64, total)
	start := make(chan struct{})
	var wg sync.WaitGroup
	var approved, declined, deadlocks, errorsCount int64

	for i := 0; i < total; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			t0 := time.Now()
			res, err := authorization.Authorize(ctx, pools.Auth, authorization.AuthRequest{
				HTTPIdempotencyKey: fmt.Sprintf("lab-storm-%s-%d", orgID.String(), idx),
				Network:            "VISA",
				NetworkAuthID:      fmt.Sprintf("vis-lab-storm-%s-%d", orgID.String(), idx),
				CardID:             card.ID,
				MerchantID:         "mrc_chaos",
				MCC:                "5999",
				MerchantCountry:    "US",
				MerchantAmount:     10000,
				MerchantCurrency:   ledger.USD,
			})
			latencies[idx] = time.Since(t0).Milliseconds()
			if err != nil {
				var pgErr *pgconn.PgError
				if errors.As(err, &pgErr) && pgErr.Code == "40P01" {
					atomic.AddInt64(&deadlocks, 1)
				} else {
					atomic.AddInt64(&errorsCount, 1)
				}
				return
			}
			if res.Decision == authorization.DecisionApproved {
				atomic.AddInt64(&approved, 1)
			} else if res.Decision == authorization.DecisionDeclined && res.ResponseCode == authorization.RespInsufficientFunds {
				atomic.AddInt64(&declined, 1)
			} else {
				atomic.AddInt64(&errorsCount, 1)
			}
		}(i)
	}
	close(start)
	wg.Wait()

	sort.Slice(latencies, func(i, j int) bool { return latencies[i] < latencies[j] })
	p50 := latencies[total/2]
	p95 := latencies[(total*95)/100]
	p99 := latencies[(total*99)/100]

	snap, err := ledger.GetAccountBalance(ctx, pools.Auth, custUSD.ID)
	if err != nil {
		return ScenarioReport{}, err
	}
	audit, err := ledger.VerifyInvariants(ctx, pools.Worker)
	if err != nil {
		return ScenarioReport{}, err
	}

	passed := approved == 1 && declined == 199 && deadlocks == 0 && errorsCount == 0 &&
		snap.PostedBalance == 10000 && snap.PendingDebit == 10000 && snap.AvailableBalance == 0 && audit.Passed

	rep := ScenarioReport{
		Scenario:         "double-spend-storm",
		Passed:           passed,
		Summary:          fmt.Sprintf("approved=%d declined=%d deadlocks=%d posted=%d pending=%d available=%d p99=%dms", approved, declined, deadlocks, snap.PostedBalance, snap.PendingDebit, snap.AvailableBalance, p99),
		InvariantsPassed: audit.Passed,
		InvariantChecks:  audit.TotalChecks,
		DurationMS:       time.Since(tStart).Milliseconds(),
		Metrics: map[string]any{
			"approved": approved, "declined": declined, "deadlocks": deadlocks, "errors": errorsCount,
			"posted_minor": snap.PostedBalance, "pending_minor": snap.PendingDebit, "available_minor": snap.AvailableBalance,
			"p50_ms": p50, "p95_ms": p95, "p99_ms": p99,
		},
	}
	if !passed {
		return rep, errors.New("double-spend-storm assertions failed")
	}
	return rep, nil
}

var idempotencyChaosMu sync.Mutex

func RunIdempotencyRaceTamper(ctx context.Context, pools *postgres.Pools) (ScenarioReport, error) {
	idempotencyChaosMu.Lock()
	defer idempotencyChaosMu.Unlock()

	tStart := time.Now()
	orgID := uuid.New()
	custUSD, err := ledger.CreateAccount(ctx, pools.Worker, ledger.CreateAccountRequest{
		Code: ledger.CodeCustOperating(orgID, ledger.USD), OrganizationID: &orgID,
		Category: ledger.CategoryLiability, Currency: ledger.USD, EnforceNonNegativePosted: true,
	})
	if err != nil {
		return ScenarioReport{}, err
	}
	fboUSD, err := ledger.GetAccountByCode(ctx, pools.Worker, ledger.CodeFBOCash(ledger.USD))
	if err != nil {
		return ScenarioReport{}, err
	}
	if _, err := ledger.Post(ctx, pools.Worker, ledger.PostingRequest{
		TransactionType: "DEPOSIT", ReferenceType: "chaos_seed", ReferenceID: orgID.String(),
		Legs: []ledger.Leg{
			{AccountID: fboUSD.ID, Currency: ledger.USD, Direction: ledger.Debit, Amount: 50000},
			{AccountID: custUSD.ID, Currency: ledger.USD, Direction: ledger.Credit, Amount: 50000},
		},
	}); err != nil {
		return ScenarioReport{}, err
	}
	card, err := authorization.CreateCard(ctx, pools.Worker, authorization.CreateCardRequest{
		OrganizationID: orgID, CardholderName: "Idempotency Chaos Card", Last4: "8888",
		BaseCurrency: ledger.USD, FallbackCurrencies: []ledger.Currency{ledger.USD},
		LimitCurrency: ledger.USD, PerTxLimitMinor: 50000, DailyLimitMinor: 500000, MonthlyLimitMinor: 500000,
	})
	if err != nil {
		return ScenarioReport{}, err
	}

	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	primaryDone := make(chan error, 1)
	httpKey := "lab-idem-" + orgID.String()
	netID := "vis-lab-idem-" + orgID.String()

	var conflict409, errs int64
	var primaryResp authorization.AuthResponse

	go func() {
		res, err := authorization.Authorize(ctx, pools.Auth, authorization.AuthRequest{
			HTTPIdempotencyKey: httpKey, Network: "VISA", NetworkAuthID: netID,
			CardID: card.ID, MerchantID: "mrc_idem", MCC: "5812", MerchantCountry: "US",
			MerchantAmount: 5000, MerchantCurrency: ledger.USD,
			InFlightHook: func() {
				entered <- struct{}{}
				select {
				case <-release:
				case <-ctx.Done():
				}
			},
		})
		primaryResp = res
		primaryDone <- err
	}()
	select {
	case <-entered:
	case pErr := <-primaryDone:
		return ScenarioReport{}, fmt.Errorf("primary exited early: %w", pErr)
	case <-ctx.Done():
		return ScenarioReport{}, fmt.Errorf("timed out waiting for primary InFlightHook: %w", ctx.Err())
	}

	maxConns := int(pools.Auth.Config().MaxConns)
	duplicates := 8
	if maxConns > 2 && maxConns-2 < duplicates {
		duplicates = maxConns - 2
	} else if maxConns <= 2 {
		duplicates = 1
	}

	var cWG sync.WaitGroup
	for i := 0; i < duplicates; i++ {
		cWG.Add(1)
		go func() {
			defer cWG.Done()
			_, err := authorization.Authorize(ctx, pools.Auth, authorization.AuthRequest{
				HTTPIdempotencyKey: httpKey, Network: "VISA", NetworkAuthID: netID,
				CardID: card.ID, MerchantID: "mrc_idem", MCC: "5812", MerchantCountry: "US",
				MerchantAmount: 5000, MerchantCurrency: ledger.USD,
			})
			if errors.Is(err, authorization.ErrIdempotencyInFlight) {
				atomic.AddInt64(&conflict409, 1)
			} else {
				atomic.AddInt64(&errs, 1)
			}
		}()
	}
	cWG.Wait()
	close(release)
	if pErr := <-primaryDone; pErr != nil {
		return ScenarioReport{}, fmt.Errorf("primary Authorize failed: %w", pErr)
	}

	_, tamperErr := authorization.Authorize(ctx, pools.Auth, authorization.AuthRequest{
		HTTPIdempotencyKey: httpKey, Network: "VISA", NetworkAuthID: netID,
		CardID: card.ID, MerchantID: "mrc_idem", MCC: "5812", MerchantCountry: "US",
		MerchantAmount: 5001, MerchantCurrency: ledger.USD,
	})

	rev, err := authorization.ReverseAuthorization(ctx, pools.Worker, primaryResp.AuthorizationID, "lab_rev")
	if err != nil {
		return ScenarioReport{}, err
	}
	httpReplay, err := authorization.Authorize(ctx, pools.Auth, authorization.AuthRequest{
		HTTPIdempotencyKey: httpKey, Network: "VISA", NetworkAuthID: netID,
		CardID: card.ID, MerchantID: "mrc_idem", MCC: "5812", MerchantCountry: "US",
		MerchantAmount: 5000, MerchantCurrency: ledger.USD,
	})
	if err != nil {
		return ScenarioReport{}, err
	}
	netReplay, err := authorization.Authorize(ctx, pools.Auth, authorization.AuthRequest{
		HTTPIdempotencyKey: "lab-new-http-" + orgID.String(), Network: "VISA", NetworkAuthID: netID,
		CardID: card.ID, MerchantID: "mrc_idem", MCC: "5812", MerchantCountry: "US",
		MerchantAmount: 5000, MerchantCurrency: ledger.USD,
	})
	if err != nil {
		return ScenarioReport{}, err
	}

	audit, err := ledger.VerifyInvariants(ctx, pools.Worker)
	if err != nil {
		return ScenarioReport{}, err
	}

	tamperRejected := errors.Is(tamperErr, authorization.ErrIdempotencyPayloadMismatch)
	sameAuth := httpReplay.AuthorizationID == primaryResp.AuthorizationID &&
		netReplay.AuthorizationID == primaryResp.AuthorizationID &&
		httpReplay.Status == authorization.StatusAuthorized &&
		netReplay.Status == authorization.StatusAuthorized

	passed := primaryResp.Decision == authorization.DecisionApproved && conflict409 == int64(duplicates) && errs == 0 &&
		tamperRejected && !rev.NoOp && rev.ReleasedMinor == 5000 &&
		httpReplay.IdempotentReplayed && netReplay.IdempotentReplayed && sameAuth && audit.Passed

	rep := ScenarioReport{
		Scenario:         "idempotency-race-tamper",
		Passed:           passed,
		Summary:          fmt.Sprintf("primary=APPROVED conflicts_409=%d tamper_422=%v http_replay=%v net_replay=%v same_t0_auth=%v", conflict409, tamperRejected, httpReplay.IdempotentReplayed, netReplay.IdempotentReplayed, sameAuth),
		InvariantsPassed: audit.Passed,
		InvariantChecks:  audit.TotalChecks,
		DurationMS:       time.Since(tStart).Milliseconds(),
		Metrics: map[string]any{
			"conflicts_409": conflict409, "tamper_422": tamperRejected,
			"released_minor": rev.ReleasedMinor, "http_replay": httpReplay.IdempotentReplayed,
			"net_replay": netReplay.IdempotentReplayed, "same_t0_auth": sameAuth,
		},
	}
	if !passed {
		return rep, errors.New("idempotency-race-tamper assertions failed")
	}
	return rep, nil
}

func RunDeadlockTorture(ctx context.Context, pools *postgres.Pools) (ScenarioReport, error) {
	tStart := time.Now()
	orgID := uuid.New()
	custUSD, err := ledger.CreateAccount(ctx, pools.Worker, ledger.CreateAccountRequest{
		Code: ledger.CodeCustOperating(orgID, ledger.USD), OrganizationID: &orgID,
		Category: ledger.CategoryLiability, Currency: ledger.USD, EnforceNonNegativePosted: true,
	})
	if err != nil {
		return ScenarioReport{}, err
	}
	custEUR, err := ledger.CreateAccount(ctx, pools.Worker, ledger.CreateAccountRequest{
		Code: ledger.CodeCustOperating(orgID, ledger.EUR), OrganizationID: &orgID,
		Category: ledger.CategoryLiability, Currency: ledger.EUR, EnforceNonNegativePosted: true,
	})
	if err != nil {
		return ScenarioReport{}, err
	}
	fboUSD, err := ledger.GetAccountByCode(ctx, pools.Worker, ledger.CodeFBOCash(ledger.USD))
	if err != nil {
		return ScenarioReport{}, err
	}
	fboEUR, err := ledger.GetAccountByCode(ctx, pools.Worker, ledger.CodeFBOCash(ledger.EUR))
	if err != nil {
		return ScenarioReport{}, err
	}
	if _, err := ledger.Post(ctx, pools.Worker, ledger.PostingRequest{
		TransactionType: "DEPOSIT", ReferenceType: "torture_seed", ReferenceID: "usd-" + orgID.String(),
		Legs: []ledger.Leg{
			{AccountID: fboUSD.ID, Currency: ledger.USD, Direction: ledger.Debit, Amount: 500000},
			{AccountID: custUSD.ID, Currency: ledger.USD, Direction: ledger.Credit, Amount: 500000},
		},
	}); err != nil {
		return ScenarioReport{}, err
	}
	if _, err := ledger.Post(ctx, pools.Worker, ledger.PostingRequest{
		TransactionType: "DEPOSIT", ReferenceType: "torture_seed", ReferenceID: "eur-" + orgID.String(),
		Legs: []ledger.Leg{
			{AccountID: fboEUR.ID, Currency: ledger.EUR, Direction: ledger.Debit, Amount: 500000},
			{AccountID: custEUR.ID, Currency: ledger.EUR, Direction: ledger.Credit, Amount: 500000},
		},
	}); err != nil {
		return ScenarioReport{}, err
	}

	cardA, err := authorization.CreateCard(ctx, pools.Worker, authorization.CreateCardRequest{
		OrganizationID: orgID, CardholderName: "Torture GBP->EUR", Last4: "7001",
		BaseCurrency: ledger.USD, FallbackCurrencies: []ledger.Currency{ledger.EUR, ledger.USD},
		LimitCurrency: ledger.USD, PerTxLimitMinor: 50000, DailyLimitMinor: 500000, MonthlyLimitMinor: 5000000,
	})
	if err != nil {
		return ScenarioReport{}, err
	}
	cardB, err := authorization.CreateCard(ctx, pools.Worker, authorization.CreateCardRequest{
		OrganizationID: orgID, CardholderName: "Torture GBP->USD", Last4: "7002",
		BaseCurrency: ledger.EUR, FallbackCurrencies: []ledger.Currency{ledger.USD, ledger.EUR},
		LimitCurrency: ledger.EUR, PerTxLimitMinor: 50000, DailyLimitMinor: 500000, MonthlyLimitMinor: 5000000,
	})
	if err != nil {
		return ScenarioReport{}, err
	}

	const workers = 40
	start := make(chan struct{})
	stopSweeper := make(chan struct{})
	var wg, sweeperWG sync.WaitGroup
	var deadlocks, errs, eurFX, usdFX, revCount, expCount int64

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
						atomic.AddInt64(&errs, 1)
					}
				} else {
					atomic.AddInt64(&expCount, int64(len(res)))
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
			expCcy := ledger.EUR
			if idx%2 == 1 {
				card = cardB
				expCcy = ledger.USD
			}
			res, err := authorization.Authorize(ctx, pools.Auth, authorization.AuthRequest{
				HTTPIdempotencyKey: fmt.Sprintf("lab-tort-%s-%d", orgID.String(), idx),
				Network:            "VISA",
				NetworkAuthID:      fmt.Sprintf("vis-lab-tort-%s-%d", orgID.String(), idx),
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
					atomic.AddInt64(&errs, 1)
				}
				return
			}
			if res.Decision != authorization.DecisionApproved || res.FundingCurrency != expCcy {
				atomic.AddInt64(&errs, 1)
				return
			}
			if expCcy == ledger.EUR {
				atomic.AddInt64(&eurFX, 1)
			} else {
				atomic.AddInt64(&usdFX, 1)
			}
			if idx%4 == 0 {
				rev, rErr := authorization.ReverseAuthorization(ctx, pools.Worker, res.AuthorizationID, "torture_rev")
				if rErr != nil {
					atomic.AddInt64(&errs, 1)
				} else if !rev.NoOp && rev.NewStatus == authorization.StatusReversed {
					atomic.AddInt64(&revCount, 1)
				}
			} else if idx%4 == 1 {
				if fErr := authorization.FastForwardExpiry(ctx, pools.Worker, res.AuthorizationID); fErr != nil {
					atomic.AddInt64(&errs, 1)
				}
			}
		}(i)
	}
	close(start)
	wg.Wait()
	time.Sleep(50 * time.Millisecond)
	close(stopSweeper)
	sweeperWG.Wait()

	finalSweep, err := authorization.ExpireStaleHolds(ctx, pools.Worker, 50)
	if err != nil {
		return ScenarioReport{}, err
	}
	expCount += int64(len(finalSweep))

	audit, err := ledger.VerifyInvariants(ctx, pools.Worker)
	if err != nil {
		return ScenarioReport{}, err
	}

	passed := deadlocks == 0 && errs == 0 && eurFX == 20 && usdFX == 20 && revCount == 10 && expCount >= 10 && audit.Passed
	rep := ScenarioReport{
		Scenario:         "deadlock-torture",
		Passed:           passed,
		Summary:          fmt.Sprintf("eur_fx=%d usd_fx=%d reversed=%d expired=%d deadlocks(40P01)=%d errors=%d", eurFX, usdFX, revCount, expCount, deadlocks, errs),
		InvariantsPassed: audit.Passed,
		InvariantChecks:  audit.TotalChecks,
		DurationMS:       time.Since(tStart).Milliseconds(),
		Metrics: map[string]any{
			"eur_fx": eurFX, "usd_fx": usdFX, "reversed": revCount,
			"expired": expCount, "deadlocks": deadlocks, "errors": errs,
		},
	}
	if !passed {
		return rep, errors.New("deadlock-torture assertions failed")
	}
	return rep, nil
}

func RunClearingCrashThreeWay(ctx context.Context, pools *postgres.Pools) (ScenarioReport, error) {
	tStart := time.Now()
	orgID := uuid.New()
	suffix := randHex(6)

	custUSD, err := ledger.CreateAccount(ctx, pools.Worker, ledger.CreateAccountRequest{
		Code: ledger.CodeCustOperating(orgID, ledger.USD), OrganizationID: &orgID,
		Category: ledger.CategoryLiability, Currency: ledger.USD, EnforceNonNegativePosted: true,
	})
	if err != nil {
		return ScenarioReport{}, err
	}
	fboUSD, err := ledger.GetAccountByCode(ctx, pools.Worker, ledger.CodeFBOCash(ledger.USD))
	if err != nil {
		return ScenarioReport{}, err
	}
	if _, err := ledger.Post(ctx, pools.Worker, ledger.PostingRequest{
		TransactionType: "DEPOSIT", ReferenceType: "clearing_chaos_seed", ReferenceID: orgID.String(),
		Legs: []ledger.Leg{
			{AccountID: fboUSD.ID, Currency: ledger.USD, Direction: ledger.Debit, Amount: 200000},
			{AccountID: custUSD.ID, Currency: ledger.USD, Direction: ledger.Credit, Amount: 200000},
		},
	}); err != nil {
		return ScenarioReport{}, err
	}

	card, err := authorization.CreateCard(ctx, pools.Worker, authorization.CreateCardRequest{
		OrganizationID: orgID, CardholderName: "Clearing Chaos Card", Last4: "4242",
		BaseCurrency: ledger.USD, FallbackCurrencies: []ledger.Currency{ledger.USD},
		LimitCurrency: ledger.USD, PerTxLimitMinor: 100000, DailyLimitMinor: 500000, MonthlyLimitMinor: 2000000,
	})
	if err != nil {
		return ScenarioReport{}, err
	}

	// Create 4 authorizations matching domestic, tip, partial hotel, and cross-border FX.
	authReq := func(netID, mcc, ccy string, amt ledger.MinorUnits) error {
		_, err := authorization.Authorize(ctx, pools.Auth, authorization.AuthRequest{
			HTTPIdempotencyKey: "clr-auth-" + netID,
			Network:            "VISA",
			NetworkAuthID:      netID,
			CardID:             card.ID,
			MerchantID:         "mrc_" + netID,
			MCC:                mcc,
			MerchantCountry:    "US",
			MerchantAmount:     amt,
			MerchantCurrency:   ledger.Currency(ccy),
		})
		return err
	}
	if err := authReq("vis-1-"+suffix, "7372", "USD", 8000); err != nil {
		return ScenarioReport{}, err
	}
	if err := authReq("vis-2-"+suffix, "5812", "USD", 10000); err != nil {
		return ScenarioReport{}, err
	}
	if err := authReq("vis-3-"+suffix, "7011", "USD", 30000); err != nil {
		return ScenarioReport{}, err
	}
	if err := authReq("vis-4-"+suffix, "4112", "EUR", 10000); err != nil {
		return ScenarioReport{}, err
	}

	batchID := "VISA-LAB-" + suffix
	wireRef := "VISA-WIRE-" + suffix
	valDate := time.Now().UTC().Format("2006-01-02")

	// 6-record batch:
	// 1. Exact domestic capture ($80.00, -$1.40 IC)
	// 2. Tip +18% over-capture ($118.00 vs $100.00 hold, -$2.07 IC)
	// 3. Partial hotel capture ($150.00 of $300.00, -$2.63 IC)
	// 4. FX EUR 100.00 -> $110.50 settled at mid bridge ($110.50, -$2.21 IC)
	// 5. Duplicate ARN sharing line #1 ARN -> DISPUTE_RECEIVABLE ($80.00, -$1.40 IC)
	// 6. Unmatched forced post -> RECON_SUSPENSE DEBIT ($25.00, -$0.45 IC)
	// Gross presentments = 8000 + 11800 + 15000 + 11050 + 8000 + 2500 = 56350
	// Net interchange    = -140 - 207 - 263 - 221 - 140 - 45 = -1016
	// Net wire           = 55334
	batchInput := clearing.ClearingBatchInput{
		BatchID:                     batchID,
		Network:                     "VISA",
		SettlementDate:              valDate,
		SettlementCurrency:          "USD",
		FileSHA256:                  randHex(32),
		RecordCount:                 6,
		DeclaredGrossDebitsMinor:    "56350",
		DeclaredGrossCreditsMinor:   "0",
		DeclaredNetInterchangeMinor: "-1016",
		DeclaredNetSettlementMinor:  "55334",
		Records: []clearing.ClearingRecordInput{
			{ClearingID: "C1-" + suffix, NetworkTxID: "vis-1-" + suffix, ARN: "ARN1-" + suffix, CardID: card.ID.String(), MerchantID: "mrc_aws", MCC: "7372", MerchantAmountMinor: "8000", MerchantCurrency: "USD", SettlementAmountMinor: "8000", SettlementCurrency: "USD", InterchangeFeeMinor: "-140", ClearingTimestamp: "2026-12-04T06:00:00Z", Type: "PRESENTMENT", PartialIndicator: "FINAL"},
			{ClearingID: "C2-" + suffix, NetworkTxID: "vis-2-" + suffix, ARN: "ARN2-" + suffix, CardID: card.ID.String(), MerchantID: "mrc_bistro", MCC: "5812", MerchantAmountMinor: "11800", MerchantCurrency: "USD", SettlementAmountMinor: "11800", SettlementCurrency: "USD", InterchangeFeeMinor: "-207", ClearingTimestamp: "2026-12-04T06:01:00Z", Type: "PRESENTMENT", PartialIndicator: "FINAL"},
			{ClearingID: "C3-" + suffix, NetworkTxID: "vis-3-" + suffix, ARN: "ARN3-" + suffix, CardID: card.ID.String(), MerchantID: "mrc_hotel", MCC: "7011", MerchantAmountMinor: "15000", MerchantCurrency: "USD", SettlementAmountMinor: "15000", SettlementCurrency: "USD", InterchangeFeeMinor: "-263", ClearingTimestamp: "2026-12-04T06:02:00Z", Type: "PRESENTMENT", PartialIndicator: "PARTIAL"},
			{ClearingID: "C4-" + suffix, NetworkTxID: "vis-4-" + suffix, ARN: "ARN4-" + suffix, CardID: card.ID.String(), MerchantID: "mrc_sncf", MCC: "4112", MerchantAmountMinor: "10000", MerchantCurrency: "EUR", SettlementAmountMinor: "11050", SettlementCurrency: "USD", InterchangeFeeMinor: "-221", ClearingTimestamp: "2026-12-04T06:03:00Z", Type: "PRESENTMENT", PartialIndicator: "FINAL"},
			{ClearingID: "C5-" + suffix, NetworkTxID: "vis-dup-" + suffix, ARN: "ARN1-" + suffix, CardID: card.ID.String(), MerchantID: "mrc_aws", MCC: "7372", MerchantAmountMinor: "8000", MerchantCurrency: "USD", SettlementAmountMinor: "8000", SettlementCurrency: "USD", InterchangeFeeMinor: "-140", ClearingTimestamp: "2026-12-04T06:04:00Z", Type: "PRESENTMENT", PartialIndicator: "FINAL"},
			{ClearingID: "C6-" + suffix, NetworkTxID: "vis-forced-" + suffix, ARN: "ARN6-" + suffix, CardID: card.ID.String(), MerchantID: "mrc_forced", MCC: "5999", MerchantAmountMinor: "2500", MerchantCurrency: "USD", SettlementAmountMinor: "2500", SettlementCurrency: "USD", InterchangeFeeMinor: "-45", ClearingTimestamp: "2026-12-04T06:05:00Z", Type: "PRESENTMENT", PartialIndicator: "FINAL"},
		},
	}

	midCrash, err := clearing.IngestAndProcessBatch(ctx, pools.Worker, batchInput, clearing.ProcessOptions{StopAfterLine: 3})
	if err != nil {
		return ScenarioReport{}, err
	}
	resumed, err := clearing.IngestAndProcessBatch(ctx, pools.Worker, batchInput, clearing.ProcessOptions{})
	if err != nil {
		return ScenarioReport{}, err
	}

	threeWay, err := reconciliation.ReconcileThreeWay(ctx, pools.Worker, batchID, reconciliation.SettlementAdviceInput{
		AdviceID:               "ADV-" + suffix,
		Network:                "VISA",
		BatchID:                batchID,
		ValueDate:              valDate,
		SettlementCurrency:     "USD",
		RecordCount:            6,
		GrossPresentmentsMinor: "56350",
		GrossRefundsMinor:      "0",
		NetPrincipalMinor:      "56350",
		NetInterchangeMinor:    "-1016",
		NetSettlementWireMinor: "55334",
		WireReference:          wireRef,
	}, reconciliation.BankStatementInput{
		StatementID: "STMT-" + suffix,
		Currency:    "USD",
		ValueDate:   valDate,
		Movements: []reconciliation.BankMovementInput{
			{MovementID: "MOV-" + suffix, WireReference: wireRef, Direction: "DEBIT", AmountMinor: "55334", Currency: "USD", ValueDate: valDate, Counterparty: "VISA_SETTLEMENT"},
		},
	})
	if err != nil {
		return ScenarioReport{}, err
	}

	// Resolve this batch's OPEN breaks cleanly via HITL.
	breaks, err := reconciliation.ListBreaks(ctx, pools.Worker, "OPEN")
	if err != nil {
		return ScenarioReport{}, err
	}
	resolvedCount := 0
	for _, b := range breaks {
		if b.OrganizationID != nil && *b.OrganizationID == orgID.String() && b.SuspenseItemID != nil {
			if _, rErr := reconciliation.ResolveBreak(ctx, pools.Worker, uuid.MustParse(b.ID), reconciliation.ResolveBreakRequest{
				Action: "POST_TO_CARDHOLDER", ExpectedVersion: b.Version, ActorID: "chaos-lab-ops", ReasonCode: "ATTESTED", Note: "Clear forced-post suspense",
			}); rErr != nil {
				return ScenarioReport{}, rErr
			}
			resolvedCount++
		}
	}

	audit, err := ledger.VerifyInvariants(ctx, pools.Worker)
	if err != nil {
		return ScenarioReport{}, err
	}

	passed := midCrash.Status == "PROCESSING" && midCrash.ProcessedThisRun == 3 &&
		resumed.Status == "FINALIZED" && threeWay.Matched && resolvedCount >= 1 && audit.Passed
	rep := ScenarioReport{
		Scenario:         "clearing-crash-3way",
		Passed:           passed,
		Summary:          fmt.Sprintf("mid_status=%s(%d/6) resumed_status=%s 3way_matched=%v hitl_resolved=%d", midCrash.Status, midCrash.ProcessedThisRun, resumed.Status, threeWay.Matched, resolvedCount),
		InvariantsPassed: audit.Passed,
		InvariantChecks:  audit.TotalChecks,
		DurationMS:       time.Since(tStart).Milliseconds(),
		Metrics: map[string]any{
			"batch_id": batchID, "mid_status": midCrash.Status, "mid_processed": midCrash.ProcessedThisRun,
			"resumed_status": resumed.Status, "three_way_matched": threeWay.Matched,
			"hitl_resolved": resolvedCount, "posted_net_minor": resumed.PostedNetMinor,
		},
	}
	if !passed {
		return rep, errors.New("clearing-crash-3way assertions failed")
	}
	return rep, nil
}

func RunWebhookCrashDedup(ctx context.Context, pools *postgres.Pools) (ScenarioReport, error) {
	tStart := time.Now()
	orgID := uuid.New()
	secret := "whsec_chaos_" + randHex(8)

	mr := webhooks.NewMockReceiver(pools.Worker, func(context.Context) ([]string, error) {
		return []string{secret}, nil
	})
	mux := http.NewServeMux()
	mux.Handle("POST /internal/mock-webhook-receiver", mr)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	targetURL := srv.URL + "/internal/mock-webhook-receiver"
	ep, err := webhooks.RegisterEndpoint(ctx, pools.Worker, orgID, targetURL, secret, "")
	if err != nil {
		return ScenarioReport{}, err
	}
	defer func() {
		_, _ = pools.Worker.Exec(context.Background(), `UPDATE public.webhook_endpoints SET enabled = FALSE WHERE id = $1`, ep.ID)
	}()

	// Event 1: Post-accept crash simulation -> 2 deliveries -> 1 receipt row with delivery_count = 2.
	ev1ID, _ := uuid.NewV7()
	if _, err := pools.Worker.Exec(ctx, `
		INSERT INTO public.outbox_events (id, organization_id, aggregate_type, aggregate_id, event_type, payload)
		VALUES ($1, $2, 'chaos_test', $2, 'chaos.crash.dedup', $3)
	`, ev1ID, orgID, []byte(`{"test":"post_accept_crash"}`)); err != nil {
		return ScenarioReport{}, err
	}
	if _, err := webhooks.FanOutOutboxForOrg(ctx, pools.Worker, orgID, 100); err != nil {
		return ScenarioReport{}, err
	}

	hookErr := errors.New("simulated worker crash after HTTP 200 OK before DB ACK")
	_, crashErr := webhooks.DeliverDueBatch(ctx, pools.Worker, srv.Client(), webhooks.DeliverOptions{
		Limit:         10,
		EndpointID:    &ep.ID,
		LeaseDuration: 40 * time.Millisecond,
		AfterHTTPBeforeAckHook: func(context.Context, uuid.UUID) error {
			return hookErr
		},
	})
	if !errors.Is(crashErr, hookErr) {
		return ScenarioReport{}, fmt.Errorf("expected simulated crash hook error, got %v", crashErr)
	}

	time.Sleep(55 * time.Millisecond)
	redeliverStats, err := webhooks.DeliverDueBatch(ctx, pools.Worker, srv.Client(), webhooks.DeliverOptions{
		Limit:         10,
		EndpointID:    &ep.ID,
		LeaseDuration: 5 * time.Second,
	})
	if err != nil {
		return ScenarioReport{}, err
	}

	var deliveryCount int
	if err := pools.Worker.QueryRow(ctx, `
		SELECT delivery_count FROM public.mock_webhook_receipts WHERE event_id = $1
	`, ev1ID).Scan(&deliveryCount); err != nil {
		return ScenarioReport{}, err
	}

	// Event 2: Outage (503) -> FAILED_DLQ -> ReplayDelivery preserving exact outbox_event_id -> DELIVERED.
	mr.SetOutage(true)
	ev2ID, _ := uuid.NewV7()
	if _, err := pools.Worker.Exec(ctx, `
		INSERT INTO public.outbox_events (id, organization_id, aggregate_type, aggregate_id, event_type, payload)
		VALUES ($1, $2, 'chaos_test', $2, 'chaos.dlq.replay', $3)
	`, ev2ID, orgID, []byte(`{"test":"dlq_replay"}`)); err != nil {
		return ScenarioReport{}, err
	}
	if _, err := webhooks.FanOutOutboxForOrg(ctx, pools.Worker, orgID, 100); err != nil {
		return ScenarioReport{}, err
	}
	dlqStats, err := webhooks.DeliverDueBatch(ctx, pools.Worker, srv.Client(), webhooks.DeliverOptions{
		Limit: 10, EndpointID: &ep.ID, MaxAttempts: 1,
	})
	if err != nil {
		return ScenarioReport{}, err
	}

	var dlqID uuid.UUID
	if err := pools.Worker.QueryRow(ctx, `
		SELECT id FROM public.webhook_deliveries WHERE outbox_event_id = $1 AND status = 'FAILED_DLQ'
	`, ev2ID).Scan(&dlqID); err != nil {
		return ScenarioReport{}, err
	}

	mr.SetOutage(false)
	replayedView, err := webhooks.ReplayDelivery(ctx, pools.Worker, dlqID)
	if err != nil {
		return ScenarioReport{}, err
	}
	replayStats, err := webhooks.DeliverDueBatch(ctx, pools.Worker, srv.Client(), webhooks.DeliverOptions{Limit: 10, EndpointID: &ep.ID})
	if err != nil {
		return ScenarioReport{}, err
	}

	var ev2Deliveries int
	if err := pools.Worker.QueryRow(ctx, `
		SELECT delivery_count FROM public.mock_webhook_receipts WHERE event_id = $1
	`, ev2ID).Scan(&ev2Deliveries); err != nil {
		return ScenarioReport{}, err
	}

	audit, err := ledger.VerifyInvariants(ctx, pools.Worker)
	if err != nil {
		return ScenarioReport{}, err
	}

	passed := redeliverStats.Delivered >= 1 && deliveryCount == 2 &&
		dlqStats.DeadLettered >= 1 && replayedView.OutboxEventID == ev2ID.String() &&
		replayStats.Delivered >= 1 && ev2Deliveries == 1 && audit.Passed

	rep := ScenarioReport{
		Scenario:         "webhook-crash-dedup",
		Passed:           passed,
		Summary:          fmt.Sprintf("crash_event_deliveries=%d(1 receipt) dlq=%d replay_preserved_id=%v", deliveryCount, dlqStats.DeadLettered, ev2Deliveries == 1),
		InvariantsPassed: audit.Passed,
		InvariantChecks:  audit.TotalChecks,
		DurationMS:       time.Since(tStart).Milliseconds(),
		Metrics: map[string]any{
			"crash_event_id": ev1ID.String(), "crash_receipt_delivery_count": deliveryCount,
			"dlq_count": dlqStats.DeadLettered, "dlq_replay_event_id": ev2ID.String(),
			"replay_receipt_delivery_count": ev2Deliveries,
		},
	}
	if !passed {
		return rep, errors.New("webhook-crash-dedup assertions failed")
	}
	return rep, nil
}

func randHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

var _ = strconv.Itoa

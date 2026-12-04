package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/NachoEstevo/clearline/internal/authorization"
	"github.com/NachoEstevo/clearline/internal/ledger"
	"github.com/NachoEstevo/clearline/internal/postgres"
	"github.com/NachoEstevo/clearline/internal/webhooks"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
)

type scenario struct {
	ID          string
	Name        string
	Description string
}

var plannedScenarios = []scenario{
	{ID: "double-spend-storm", Name: "200x Double-Spend Concurrency Storm", Description: "200 parallel $100 swipes against $100 pocket -> 1 approved, 199 declined, 0 deadlocks"},
	{ID: "idempotency-race-tamper", Name: "Idempotency Race, Network Retry & Tamper", Description: "25 in-flight duplicates (409), network retry under new HTTP key, +1c tamper (422)"},
	{ID: "deadlock-torture", Name: "Opposing Auto-FX + Expiry Deadlock Torture", Description: "Concurrent EUR->USD and USD->EUR swipes racing expiry sweeper -> 0 PG 40P01"},
	{ID: "clearing-crash-3way", Name: "Resumable Mid-Batch Clearing & 3-Way Recon", Description: "Seeded T+1 chaos batch with simulated crash resume + 3-way FBO proof"},
	{ID: "webhook-crash-dedup", Name: "Outbox Post-Accept Crash & Receiver Dedup", Description: "Crash after receiver ACK before local DB ACK -> 2 deliveries, 1 receiver effect"},
	{ID: "invariant-audit", Name: "6-Query REPEATABLE READ SQL Invariant Audit", Description: "Atomic snapshot verification across GL, holds, FBO floor, suspense, and batches"},
}

var acmeOrgID = uuid.MustParse("0193a000-0000-7000-8000-000000000001")

func main() {
	cmd := "list"
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}

	switch cmd {
	case "list":
		fmt.Println("Clearline Deterministic Chaos & Invariant Lab:")
		for _, s := range plannedScenarios {
			fmt.Printf("  - %-24s %s: %s\n", s.ID, s.Name, s.Description)
		}
	case "seed":
		if err := runSeed(); err != nil {
			fmt.Fprintf(os.Stderr, "seed failed: %v\n", err)
			os.Exit(1)
		}
	case "invariant-audit":
		if err := runInvariantAudit(); err != nil {
			fmt.Fprintf(os.Stderr, "invariant-audit failed: %v\n", err)
			os.Exit(1)
		}
	case "double-spend-storm":
		if err := runDoubleSpendStorm(); err != nil {
			fmt.Fprintf(os.Stderr, "double-spend-storm failed: %v\n", err)
			os.Exit(1)
		}
	case "idempotency-race-tamper":
		if err := runIdempotencyRaceTamper(); err != nil {
			fmt.Fprintf(os.Stderr, "idempotency-race-tamper failed: %v\n", err)
			os.Exit(1)
		}
	case "deadlock-torture":
		if err := runDeadlockTorture(); err != nil {
			fmt.Fprintf(os.Stderr, "deadlock-torture failed: %v\n", err)
			os.Exit(1)
		}
	default:
		fmt.Fprintf(os.Stderr, "usage: lab <list|seed|invariant-audit|double-spend-storm|idempotency-race-tamper|deadlock-torture>\n")
		os.Exit(2)
	}
}

func openMigratedPools(ctx context.Context) (*postgres.Pools, error) {
	cfg, err := postgres.ConfigFromEnv()
	if err != nil {
		return nil, err
	}
	pools, err := postgres.OpenPools(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if _, err := postgres.Migrate(ctx, pools.Worker); err != nil {
		pools.Close()
		return nil, err
	}
	if err := ledger.EnsureSystemAccounts(ctx, pools.Worker, []ledger.Currency{ledger.USD, ledger.EUR, ledger.GBP}); err != nil {
		pools.Close()
		return nil, err
	}
	return pools, nil
}

func runSeed() error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	pools, err := openMigratedPools(ctx)
	if err != nil {
		return err
	}
	defer pools.Close()

	equityUSD, err := ledger.EnsureAccountIdempotently(ctx, pools.Worker, ledger.CreateAccountRequest{
		Code:            "3010:PLATFORM_EQUITY:USD",
		Category:        ledger.CategoryEquity,
		Currency:        ledger.USD,
		IsSystemAccount: true,
	})
	if err != nil {
		return err
	}
	issuerCashUSD, err := ledger.GetAccountByCode(ctx, pools.Worker, ledger.CodeIssuerOperatingCash(ledger.USD))
	if err != nil {
		return err
	}

	if err := postIfAbsent(ctx, pools, ledger.PostingRequest{
		IdempotencyKey:  strPtr("seed:platform:issuer-capital:USD"),
		TransactionType: "CAPITAL_CONTRIBUTION",
		ReferenceType:   "seed",
		ReferenceID:     "acme-bootstrap",
		Legs: []ledger.Leg{
			{AccountID: issuerCashUSD.ID, Currency: ledger.USD, Direction: ledger.Debit, Amount: 5000000},
			{AccountID: equityUSD.ID, Currency: ledger.USD, Direction: ledger.Credit, Amount: 5000000},
		},
	}); err != nil {
		return err
	}

	deposits := []struct {
		ccy    ledger.Currency
		amount ledger.MinorUnits
		human  string
	}{
		{ledger.USD, 10000000, "$100,000.00"},
		{ledger.EUR, 5000000, "EUR 50,000.00"},
		{ledger.GBP, 2500000, "GBP 25,000.00"},
	}

	custAccounts := make(map[ledger.Currency]ledger.Account, len(deposits))
	for _, d := range deposits {
		custAcc, err := ledger.EnsureAccountIdempotently(ctx, pools.Worker, ledger.CreateAccountRequest{
			Code:                     ledger.CodeCustOperating(acmeOrgID, d.ccy),
			OrganizationID:           &acmeOrgID,
			Category:                 ledger.CategoryLiability,
			Currency:                 d.ccy,
			EnforceNonNegativePosted: true,
		})
		if err != nil {
			return err
		}
		custAccounts[d.ccy] = custAcc

		fbo, err := ledger.GetAccountByCode(ctx, pools.Worker, ledger.CodeFBOCash(d.ccy))
		if err != nil {
			return err
		}
		if err := postIfAbsent(ctx, pools, ledger.PostingRequest{
			IdempotencyKey:  strPtr(fmt.Sprintf("seed:acme:deposit:%s", d.ccy)),
			TransactionType: "DEPOSIT",
			ReferenceType:   "wire_deposit",
			ReferenceID:     fmt.Sprintf("ACME-WIRE-%s-001", d.ccy),
			Legs: []ledger.Leg{
				{AccountID: fbo.ID, Currency: d.ccy, Direction: ledger.Debit, Amount: d.amount},
				{AccountID: custAcc.ID, Currency: d.ccy, Direction: ledger.Credit, Amount: d.amount},
			},
		}); err != nil {
			return err
		}
		snap, err := ledger.GetAccountBalance(ctx, pools.Auth, custAcc.ID)
		if err != nil {
			return err
		}
		fmt.Printf("Seeded Acme Global Treasury %s (%s): posted=%d available=%d\n", d.ccy, d.human, snap.PostedBalance, snap.AvailableBalance)
	}

	bridgeUSD, err := ledger.GetAccountByCode(ctx, pools.Worker, ledger.CodeFXBridge(ledger.USD))
	if err != nil {
		return err
	}
	bridgeEUR, err := ledger.GetAccountByCode(ctx, pools.Worker, ledger.CodeFXBridge(ledger.EUR))
	if err != nil {
		return err
	}
	spreadUSD, err := ledger.GetAccountByCode(ctx, pools.Worker, ledger.CodeFXSpreadRevenue(ledger.USD))
	if err != nil {
		return err
	}
	visaEUR, err := ledger.GetAccountByCode(ctx, pools.Worker, ledger.CodeCardSettlementPayable("VISA", ledger.EUR))
	if err != nil {
		return err
	}

	if err := postIfAbsent(ctx, pools, ledger.PostingRequest{
		IdempotencyKey:  strPtr("seed:acme:sample-fx-clearing"),
		TransactionType: "CARD_CLEARING_FX",
		ReferenceType:   "clearing_record",
		ReferenceID:     "CLR-SEED-FX-001",
		Legs: []ledger.Leg{
			{AccountID: custAccounts[ledger.USD].ID, Currency: ledger.USD, Direction: ledger.Debit, Amount: 11056},
			{AccountID: bridgeUSD.ID, Currency: ledger.USD, Direction: ledger.Credit, Amount: 11000},
			{AccountID: spreadUSD.ID, Currency: ledger.USD, Direction: ledger.Credit, Amount: 56},
			{AccountID: bridgeEUR.ID, Currency: ledger.EUR, Direction: ledger.Debit, Amount: 10000},
			{AccountID: visaEUR.ID, Currency: ledger.EUR, Direction: ledger.Credit, Amount: 10000},
		},
	}); err != nil {
		return err
	}

	cardSpecs := []authorization.CreateCardRequest{
		{
			ID:                 uuid.MustParse("0193a100-0000-7000-8000-000000000001"),
			OrganizationID:     acmeOrgID,
			CardholderName:     "Acme Engineering Cloud",
			Last4:              "4001",
			BaseCurrency:       ledger.USD,
			FallbackCurrencies: []ledger.Currency{ledger.USD, ledger.EUR, ledger.GBP},
			LimitCurrency:      ledger.USD,
			PerTxLimitMinor:    2500000,
			DailyLimitMinor:    5000000,
			MonthlyLimitMinor:  20000000,
			BlockedMCCs:        []string{"7995"},
		},
		{
			ID:                 uuid.MustParse("0193a100-0000-7000-8000-000000000002"),
			OrganizationID:     acmeOrgID,
			CardholderName:     "Acme EU Travel",
			Last4:              "4002",
			BaseCurrency:       ledger.EUR,
			FallbackCurrencies: []ledger.Currency{ledger.EUR, ledger.USD, ledger.GBP},
			LimitCurrency:      ledger.EUR,
			PerTxLimitMinor:    1000000,
			DailyLimitMinor:    2500000,
			MonthlyLimitMinor:  10000000,
			BlockedMCCs:        []string{"7995", "6051"},
		},
		{
			ID:                 uuid.MustParse("0193a100-0000-7000-8000-000000000003"),
			OrganizationID:     acmeOrgID,
			CardholderName:     "Acme Operations",
			Last4:              "4003",
			BaseCurrency:       ledger.USD,
			FallbackCurrencies: []ledger.Currency{ledger.USD, ledger.GBP},
			LimitCurrency:      ledger.USD,
			PerTxLimitMinor:    500000,
			DailyLimitMinor:    1500000,
			MonthlyLimitMinor:  5000000,
		},
	}
	for _, cs := range cardSpecs {
		if _, err := authorization.EnsureCardIdempotently(ctx, pools.Worker, cs); err != nil {
			return err
		}
	}

	webhookURL := os.Getenv("MOCK_WEBHOOK_URL")
	if webhookURL == "" {
		webhookURL = "http://127.0.0.1:8080/internal/mock-webhook-receiver"
	}
	if _, err := webhooks.RegisterEndpoint(ctx, pools.Worker, acmeOrgID, webhookURL, "whsec_clearline_demo_primary", "whsec_clearline_demo_previous"); err != nil {
		return err
	}
	if _, err := webhooks.RegisterEndpoint(ctx, pools.Worker, webhooks.SystemOrgID, webhookURL, "whsec_clearline_demo_primary", "whsec_clearline_demo_previous"); err != nil {
		return err
	}

	snapUSD, err := ledger.GetAccountBalance(ctx, pools.Auth, custAccounts[ledger.USD].ID)
	if err != nil {
		return err
	}
	if snapUSD.PostedBalance != 9988944 {
		return fmt.Errorf("unexpected Acme USD balance after seed: got %d, want 9988944", snapUSD.PostedBalance)
	}
	fmt.Printf("Acme Global Treasury USD post-FX clearing verified: posted=%d available=%d (3 cards seeded)\n", snapUSD.PostedBalance, snapUSD.AvailableBalance)
	fmt.Println("Acme Global Treasury seed complete (idempotent).")
	return nil
}

func runDoubleSpendStorm() error {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	pools, err := openMigratedPools(ctx)
	if err != nil {
		return err
	}
	defer pools.Close()

	orgID := uuid.New()
	custUSD, err := ledger.CreateAccount(ctx, pools.Worker, ledger.CreateAccountRequest{
		Code: ledger.CodeCustOperating(orgID, ledger.USD), OrganizationID: &orgID,
		Category: ledger.CategoryLiability, Currency: ledger.USD, EnforceNonNegativePosted: true,
	})
	if err != nil {
		return err
	}
	fboUSD, err := ledger.GetAccountByCode(ctx, pools.Worker, ledger.CodeFBOCash(ledger.USD))
	if err != nil {
		return err
	}
	if _, err := ledger.Post(ctx, pools.Worker, ledger.PostingRequest{
		TransactionType: "DEPOSIT", ReferenceType: "chaos_seed", ReferenceID: orgID.String(),
		Legs: []ledger.Leg{
			{AccountID: fboUSD.ID, Currency: ledger.USD, Direction: ledger.Debit, Amount: 10000},
			{AccountID: custUSD.ID, Currency: ledger.USD, Direction: ledger.Credit, Amount: 10000},
		},
	}); err != nil {
		return err
	}
	card, err := authorization.CreateCard(ctx, pools.Worker, authorization.CreateCardRequest{
		OrganizationID: orgID, CardholderName: "Chaos Storm Card", Last4: "9999",
		BaseCurrency: ledger.USD, FallbackCurrencies: []ledger.Currency{ledger.USD},
		LimitCurrency: ledger.USD, PerTxLimitMinor: 10000, DailyLimitMinor: 1000000, MonthlyLimitMinor: 1000000,
	})
	if err != nil {
		return err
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
		return err
	}
	audit, err := ledger.VerifyInvariants(ctx, pools.Worker)
	if err != nil {
		return err
	}

	fmt.Printf("Scenario double-spend-storm (200x $100 vs $100):\n")
	fmt.Printf("  approved=%d  declined=%d  deadlocks=%d  errors=%d\n", approved, declined, deadlocks, errorsCount)
	fmt.Printf("  balance: posted=%d  pending=%d  available=%d\n", snap.PostedBalance, snap.PendingDebit, snap.AvailableBalance)
	fmt.Printf("  latency (serialized queue): p50=%dms  p95=%dms  p99=%dms\n", p50, p95, p99)
	fmt.Printf("  invariants: passed=%v (%d/6 checks, %dms)\n", audit.Passed, audit.TotalChecks, audit.DurationMS)

	if approved != 1 || declined != 199 || deadlocks != 0 || errorsCount != 0 ||
		snap.PostedBalance != 10000 || snap.PendingDebit != 10000 || snap.AvailableBalance != 0 || !audit.Passed {
		return errors.New("double-spend-storm assertions failed")
	}
	return nil
}

func runIdempotencyRaceTamper() error {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	pools, err := openMigratedPools(ctx)
	if err != nil {
		return err
	}
	defer pools.Close()

	orgID := uuid.New()
	custUSD, err := ledger.CreateAccount(ctx, pools.Worker, ledger.CreateAccountRequest{
		Code: ledger.CodeCustOperating(orgID, ledger.USD), OrganizationID: &orgID,
		Category: ledger.CategoryLiability, Currency: ledger.USD, EnforceNonNegativePosted: true,
	})
	if err != nil {
		return err
	}
	fboUSD, _ := ledger.GetAccountByCode(ctx, pools.Worker, ledger.CodeFBOCash(ledger.USD))
	if _, err := ledger.Post(ctx, pools.Worker, ledger.PostingRequest{
		TransactionType: "DEPOSIT", ReferenceType: "chaos_seed", ReferenceID: orgID.String(),
		Legs: []ledger.Leg{
			{AccountID: fboUSD.ID, Currency: ledger.USD, Direction: ledger.Debit, Amount: 50000},
			{AccountID: custUSD.ID, Currency: ledger.USD, Direction: ledger.Credit, Amount: 50000},
		},
	}); err != nil {
		return err
	}
	card, err := authorization.CreateCard(ctx, pools.Worker, authorization.CreateCardRequest{
		OrganizationID: orgID, CardholderName: "Idempotency Chaos Card", Last4: "8888",
		BaseCurrency: ledger.USD, FallbackCurrencies: []ledger.Currency{ledger.USD},
		LimitCurrency: ledger.USD, PerTxLimitMinor: 50000, DailyLimitMinor: 500000, MonthlyLimitMinor: 500000,
	})
	if err != nil {
		return err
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
		return fmt.Errorf("primary exited early: %w", pErr)
	case <-ctx.Done():
		return fmt.Errorf("timed out waiting for primary InFlightHook: %w", ctx.Err())
	}

	var cWG sync.WaitGroup
	for i := 0; i < 24; i++ {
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
		return fmt.Errorf("primary Authorize failed: %w", pErr)
	}

	_, tamperErr := authorization.Authorize(ctx, pools.Auth, authorization.AuthRequest{
		HTTPIdempotencyKey: httpKey, Network: "VISA", NetworkAuthID: netID,
		CardID: card.ID, MerchantID: "mrc_idem", MCC: "5812", MerchantCountry: "US",
		MerchantAmount: 5001, MerchantCurrency: ledger.USD,
	})

	rev, err := authorization.ReverseAuthorization(ctx, pools.Worker, primaryResp.AuthorizationID, "lab_rev")
	if err != nil {
		return err
	}
	httpReplay, err := authorization.Authorize(ctx, pools.Auth, authorization.AuthRequest{
		HTTPIdempotencyKey: httpKey, Network: "VISA", NetworkAuthID: netID,
		CardID: card.ID, MerchantID: "mrc_idem", MCC: "5812", MerchantCountry: "US",
		MerchantAmount: 5000, MerchantCurrency: ledger.USD,
	})
	if err != nil {
		return err
	}
	netReplay, err := authorization.Authorize(ctx, pools.Auth, authorization.AuthRequest{
		HTTPIdempotencyKey: "lab-new-http-" + orgID.String(), Network: "VISA", NetworkAuthID: netID,
		CardID: card.ID, MerchantID: "mrc_idem", MCC: "5812", MerchantCountry: "US",
		MerchantAmount: 5000, MerchantCurrency: ledger.USD,
	})
	if err != nil {
		return err
	}

	fmt.Printf("Scenario idempotency-race-tamper:\n")
	fmt.Printf("  25x in-flight (service layer): primary_approved=%v  in_flight_conflicts=%d  errors=%d\n",
		primaryResp.Decision == authorization.DecisionApproved, conflict409, errs)
	fmt.Printf("  +1c tamper rejected (422): %v\n", errors.Is(tamperErr, authorization.ErrIdempotencyPayloadMismatch))
	fmt.Printf("  after reversal (%d released): http_replay=%v net_replay=%v same_t0_auth=%v\n",
		rev.ReleasedMinor, httpReplay.IdempotentReplayed, netReplay.IdempotentReplayed,
		httpReplay.AuthorizationID == primaryResp.AuthorizationID && netReplay.AuthorizationID == primaryResp.AuthorizationID &&
			httpReplay.Status == authorization.StatusAuthorized && netReplay.Status == authorization.StatusAuthorized)

	if primaryResp.Decision != authorization.DecisionApproved || conflict409 != 24 || errs != 0 ||
		!errors.Is(tamperErr, authorization.ErrIdempotencyPayloadMismatch) ||
		rev.NoOp || rev.ReleasedMinor != 5000 ||
		!httpReplay.IdempotentReplayed || !netReplay.IdempotentReplayed ||
		httpReplay.AuthorizationID != primaryResp.AuthorizationID || netReplay.AuthorizationID != primaryResp.AuthorizationID ||
		httpReplay.Status != authorization.StatusAuthorized || netReplay.Status != authorization.StatusAuthorized {
		return errors.New("idempotency-race-tamper assertions failed")
	}
	return nil
}

func runDeadlockTorture() error {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	pools, err := openMigratedPools(ctx)
	if err != nil {
		return err
	}
	defer pools.Close()

	orgID := uuid.New()
	custUSD, err := ledger.CreateAccount(ctx, pools.Worker, ledger.CreateAccountRequest{
		Code: ledger.CodeCustOperating(orgID, ledger.USD), OrganizationID: &orgID,
		Category: ledger.CategoryLiability, Currency: ledger.USD, EnforceNonNegativePosted: true,
	})
	if err != nil {
		return err
	}
	custEUR, err := ledger.CreateAccount(ctx, pools.Worker, ledger.CreateAccountRequest{
		Code: ledger.CodeCustOperating(orgID, ledger.EUR), OrganizationID: &orgID,
		Category: ledger.CategoryLiability, Currency: ledger.EUR, EnforceNonNegativePosted: true,
	})
	if err != nil {
		return err
	}
	fboUSD, err := ledger.GetAccountByCode(ctx, pools.Worker, ledger.CodeFBOCash(ledger.USD))
	if err != nil {
		return err
	}
	fboEUR, err := ledger.GetAccountByCode(ctx, pools.Worker, ledger.CodeFBOCash(ledger.EUR))
	if err != nil {
		return err
	}
	if _, err := ledger.Post(ctx, pools.Worker, ledger.PostingRequest{
		TransactionType: "DEPOSIT", ReferenceType: "torture_seed", ReferenceID: "usd-" + orgID.String(),
		Legs: []ledger.Leg{
			{AccountID: fboUSD.ID, Currency: ledger.USD, Direction: ledger.Debit, Amount: 500000},
			{AccountID: custUSD.ID, Currency: ledger.USD, Direction: ledger.Credit, Amount: 500000},
		},
	}); err != nil {
		return err
	}
	if _, err := ledger.Post(ctx, pools.Worker, ledger.PostingRequest{
		TransactionType: "DEPOSIT", ReferenceType: "torture_seed", ReferenceID: "eur-" + orgID.String(),
		Legs: []ledger.Leg{
			{AccountID: fboEUR.ID, Currency: ledger.EUR, Direction: ledger.Debit, Amount: 500000},
			{AccountID: custEUR.ID, Currency: ledger.EUR, Direction: ledger.Credit, Amount: 500000},
		},
	}); err != nil {
		return err
	}

	// Charge both cards in GBP (no GBP pocket exists!) forcing opposing Auto-FX fallback paths.
	cardA, err := authorization.CreateCard(ctx, pools.Worker, authorization.CreateCardRequest{
		OrganizationID: orgID, CardholderName: "Torture GBP->EUR", Last4: "7001",
		BaseCurrency: ledger.USD, FallbackCurrencies: []ledger.Currency{ledger.EUR, ledger.USD},
		LimitCurrency: ledger.USD, PerTxLimitMinor: 50000, DailyLimitMinor: 500000, MonthlyLimitMinor: 5000000,
	})
	if err != nil {
		return err
	}
	cardB, err := authorization.CreateCard(ctx, pools.Worker, authorization.CreateCardRequest{
		OrganizationID: orgID, CardholderName: "Torture GBP->USD", Last4: "7002",
		BaseCurrency: ledger.EUR, FallbackCurrencies: []ledger.Currency{ledger.USD, ledger.EUR},
		LimitCurrency: ledger.EUR, PerTxLimitMinor: 50000, DailyLimitMinor: 500000, MonthlyLimitMinor: 5000000,
	})
	if err != nil {
		return err
	}

	const workers = 40
	start := make(chan struct{})
	stopSweeper := make(chan struct{})
	var wg sync.WaitGroup
	var sweeperWG sync.WaitGroup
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
		return err
	}
	expCount += int64(len(finalSweep))

	audit, err := ledger.VerifyInvariants(ctx, pools.Worker)
	if err != nil {
		return err
	}
	fmt.Printf("Scenario deadlock-torture (40 opposing GBP->EUR & GBP->USD Auto-FX + reversals + overlapping expiry sweeps):\n")
	fmt.Printf("  eur_fx=%d  usd_fx=%d  reversed=%d  expired=%d  deadlocks(40P01)=%d  errors=%d  invariants=%v (%d/6)\n",
		eurFX, usdFX, revCount, expCount, deadlocks, errs, audit.Passed, audit.TotalChecks)
	if deadlocks != 0 || errs != 0 || eurFX != 20 || usdFX != 20 || revCount != 10 || expCount < 10 || !audit.Passed {
		return errors.New("deadlock-torture assertions failed")
	}
	return nil
}

func postIfAbsent(ctx context.Context, pools *postgres.Pools, req ledger.PostingRequest) error {
	_, err := ledger.Post(ctx, pools.Worker, req)
	if errors.Is(err, ledger.ErrDuplicateIdempotencyKey) {
		return nil
	}
	return err
}

func runInvariantAudit() error {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	cfg, err := postgres.ConfigFromEnv()
	if err != nil {
		return err
	}
	pools, err := postgres.OpenPools(ctx, cfg)
	if err != nil {
		return err
	}
	defer pools.Close()

	report, err := ledger.VerifyInvariants(ctx, pools.Worker)
	if err != nil {
		return err
	}

	status := "PASS"
	if !report.Passed {
		status = "FAIL"
	}
	fmt.Printf("Clearline REPEATABLE READ Invariant Audit [%s] (%dms)\n", status, report.DurationMS)
	for _, c := range report.Checks {
		mark := "PASS"
		if !c.Passed {
			mark = "FAIL"
		}
		fmt.Printf("  [%s] %-25s violations=%d  (%s)\n", mark, c.ID, c.Violations, c.Detail)
	}
	if !report.Passed {
		return errors.New("one or more global financial invariants failed")
	}
	return nil
}

func strPtr(s string) *string {
	return &s
}

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"time"

	"github.com/NachoEstevo/clearline/internal/authorization"
	"github.com/NachoEstevo/clearline/internal/chaos"
	"github.com/NachoEstevo/clearline/internal/httpapi"
	"github.com/NachoEstevo/clearline/internal/ledger"
	"github.com/NachoEstevo/clearline/internal/postgres"
	"github.com/NachoEstevo/clearline/internal/webhooks"
	"github.com/google/uuid"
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
	{ID: "clearing-crash-3way", Name: "Resumable Mid-Batch Clearing & 3-Way Recon", Description: "6-record clearing batch crash/resume + 3-way tie-out + HITL suspense clear"},
	{ID: "webhook-crash-dedup", Name: "Outbox Post-Accept Crash & Receiver Dedup", Description: "Crash after receiver ACK before local DB ACK -> 2 deliveries, 1 receipt + DLQ replay"},
	{ID: "sustained-benchmark", Name: "1,000-Card Sustained Multi-Card Benchmark", Description: "100 orgs / 1,000 cards at ~200 RPS + concurrent clearing -> 0 deadlocks & p99 latency"},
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
		runScenarioCommand(chaos.RunDoubleSpendStorm)
	case "idempotency-race-tamper":
		runScenarioCommand(chaos.RunIdempotencyRaceTamper)
	case "deadlock-torture":
		runScenarioCommand(chaos.RunDeadlockTorture)
	case "clearing-crash-3way":
		runScenarioCommand(chaos.RunClearingCrashThreeWay)
	case "webhook-crash-dedup":
		runScenarioCommand(chaos.RunWebhookCrashDedup)
	case "sustained-benchmark":
		runBenchmarkCommand()
	default:
		fmt.Fprintf(os.Stderr, "usage: lab <list|seed|invariant-audit|double-spend-storm|idempotency-race-tamper|deadlock-torture|clearing-crash-3way|webhook-crash-dedup|sustained-benchmark>\n")
		os.Exit(2)
	}
}

func runBenchmarkCommand() {
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	pools, err := openMigratedPools(ctx)
	if err != nil {
		fmt.Fprintf(os.Stderr, "open pools failed: %v\n", err)
		os.Exit(1)
	}
	defer pools.Close()

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	rep, err := chaos.RunSustainedBenchmark(ctx, pools, httpapi.NewHandler(pools, logger))
	enc, _ := json.MarshalIndent(rep, "", "  ")
	fmt.Println(string(enc))
	if err != nil {
		fmt.Fprintf(os.Stderr, "sustained-benchmark failed: %v\n", err)
		os.Exit(1)
	}
}

func runScenarioCommand(fn func(context.Context, *postgres.Pools) (chaos.ScenarioReport, error)) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	pools, err := openMigratedPools(ctx)
	if err != nil {
		fmt.Fprintf(os.Stderr, "open pools failed: %v\n", err)
		os.Exit(1)
	}
	defer pools.Close()

	rep, err := fn(ctx, pools)
	enc, _ := json.MarshalIndent(rep, "", "  ")
	fmt.Println(string(enc))
	if err != nil {
		fmt.Fprintf(os.Stderr, "scenario %s failed: %v\n", rep.Scenario, err)
		os.Exit(1)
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

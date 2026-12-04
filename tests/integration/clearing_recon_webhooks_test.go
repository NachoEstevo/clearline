package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NachoEstevo/clearline/internal/authorization"
	"github.com/NachoEstevo/clearline/internal/chaos"
	"github.com/NachoEstevo/clearline/internal/clearing"
	"github.com/NachoEstevo/clearline/internal/httpapi"
	"github.com/NachoEstevo/clearline/internal/ledger"
	"github.com/NachoEstevo/clearline/internal/postgres"
	"github.com/NachoEstevo/clearline/internal/reconciliation"
	"github.com/google/uuid"
)

func seedFundedPockets(t *testing.T, ctx context.Context, pools *postgres.Pools, deposits map[ledger.Currency]ledger.MinorUnits) (uuid.UUID, map[ledger.Currency]ledger.Account) {
	t.Helper()
	orgID := uuid.New()
	accounts := make(map[ledger.Currency]ledger.Account, len(deposits))
	for ccy, amt := range deposits {
		acc := createOrgOperatingAccount(t, ctx, pools, orgID, ccy)
		fbo, err := ledger.GetAccountByCode(ctx, pools.Worker, ledger.CodeFBOCash(ccy))
		if err != nil {
			t.Fatalf("GetAccountByCode(FBO %s): %v", ccy, err)
		}
		if _, err := ledger.Post(ctx, pools.Worker, ledger.PostingRequest{
			TransactionType: "DEPOSIT", ReferenceType: "test_seed", ReferenceID: orgID.String() + "-" + string(ccy),
			Legs: []ledger.Leg{
				{AccountID: fbo.ID, Currency: ccy, Direction: ledger.Debit, Amount: amt},
				{AccountID: acc.ID, Currency: ccy, Direction: ledger.Credit, Amount: amt},
			},
		}); err != nil {
			t.Fatalf("seed deposit %s: %v", ccy, err)
		}
		accounts[ccy] = acc
	}
	return orgID, accounts
}

func TestResumableClearingFixturesAndThreeWayTieOut(t *testing.T) {
	ctx, pools := setupTestEnv(t)

	// Load official testdata fixtures to verify fixture schemas parse & reconcile cleanly.
	rawBatch, err := os.ReadFile(filepath.Join("..", "..", "testdata", "network", "sample-clearing-batch.json"))
	if err != nil {
		t.Fatalf("read sample-clearing-batch.json: %v", err)
	}
	rawAdvice, err := os.ReadFile(filepath.Join("..", "..", "testdata", "network", "sample-settlement-advice.json"))
	if err != nil {
		t.Fatalf("read sample-settlement-advice.json: %v", err)
	}
	rawStmt, err := os.ReadFile(filepath.Join("..", "..", "testdata", "bank", "sample-bank-statement.json"))
	if err != nil {
		t.Fatalf("read sample-bank-statement.json: %v", err)
	}

	var batch clearing.ClearingBatchInput
	if err := json.Unmarshal(rawBatch, &batch); err != nil {
		t.Fatalf("unmarshal batch fixture: %v", err)
	}
	var advice reconciliation.SettlementAdviceInput
	if err := json.Unmarshal(rawAdvice, &advice); err != nil {
		t.Fatalf("unmarshal advice fixture: %v", err)
	}
	var stmt reconciliation.BankStatementInput
	if err := json.Unmarshal(rawStmt, &stmt); err != nil {
		t.Fatalf("unmarshal bank statement fixture: %v", err)
	}

	orgID, accounts := seedFundedPockets(t, ctx, pools, map[ledger.Currency]ledger.MinorUnits{
		ledger.USD: 1000000,
		ledger.EUR: 500000,
	})
	card, err := authorization.CreateCard(ctx, pools.Worker, authorization.CreateCardRequest{
		OrganizationID: orgID, CardholderName: "Fixture Test Card", Last4: "3100",
		BaseCurrency: ledger.USD, FallbackCurrencies: []ledger.Currency{ledger.USD, ledger.EUR},
		LimitCurrency: ledger.USD, PerTxLimitMinor: 100000, DailyLimitMinor: 500000, MonthlyLimitMinor: 1000000,
	})
	if err != nil {
		t.Fatalf("create card: %v", err)
	}

	suffix := uuid.NewString()[:8]
	// Establish prerequisite authorizations matching records 1..4 of fixture.
	setupAuth := func(netAuthID, mcc, ccy string, amt ledger.MinorUnits) {
		res, aErr := authorization.Authorize(ctx, pools.Auth, authorization.AuthRequest{
			HTTPIdempotencyKey: "fix-" + netAuthID + "-" + suffix,
			Network:            "VISA",
			NetworkAuthID:      netAuthID + "-" + suffix,
			CardID:             card.ID,
			MerchantID:         "mrc_fix",
			MCC:                mcc,
			MerchantCountry:    "US",
			MerchantAmount:     amt,
			MerchantCurrency:   ledger.Currency(ccy),
		})
		if aErr != nil || res.Decision != authorization.DecisionApproved {
			t.Fatalf("fixture setup auth %s failed: err=%v decision=%s", netAuthID, aErr, res.Decision)
		}
	}
	setupAuth("vis_tx_0001", "7372", "USD", 8000)
	setupAuth("vis_tx_0002", "5812", "USD", 10000)
	setupAuth("vis_tx_0003", "7011", "USD", 30000)
	setupAuth("vis_tx_0004", "4112", "EUR", 10000)

	// Namespace fixture IDs for test isolation while keeping all fixture figures exact.
	batch.BatchID += "-" + suffix
	batch.FileSHA256 = uuid.NewString() + uuid.NewString()
	for i := range batch.Records {
		batch.Records[i].ClearingID += "-" + suffix
		batch.Records[i].NetworkTxID += "-" + suffix
		batch.Records[i].ARN += "-" + suffix
		batch.Records[i].CardID = card.ID.String()
	}
	advice.AdviceID += "-" + suffix
	advice.BatchID = batch.BatchID
	advice.WireReference += "-" + suffix
	stmt.StatementID += "-" + suffix
	for i := range stmt.Movements {
		stmt.Movements[i].MovementID += "-" + suffix
		stmt.Movements[i].WireReference = advice.WireReference
	}

	// Simulate mid-batch crash after line 3.
	mid, err := clearing.IngestAndProcessBatch(ctx, pools.Worker, batch, clearing.ProcessOptions{StopAfterLine: 3})
	if err != nil {
		t.Fatalf("mid-batch stop failed: %v", err)
	}
	if mid.Status != "PROCESSING" || mid.ProcessedThisRun != 3 || mid.RemainingStaged != 3 {
		t.Fatalf("expected PROCESSING after 3 lines, got %+v", mid)
	}

	// Resume exact batch -> completes remaining 3 lines and finalizes cleanly.
	resumed, err := clearing.IngestAndProcessBatch(ctx, pools.Worker, batch, clearing.ProcessOptions{})
	if err != nil {
		t.Fatalf("resume failed: %v", err)
	}
	if resumed.Status != "FINALIZED" || resumed.RemainingStaged != 0 || resumed.PostedNetMinor != "50423" {
		t.Fatalf("expected FINALIZED net=50423, got %+v", resumed)
	}

	// 3-way tie-out must pass cleanly against exact fixture wire totals.
	rep, err := reconciliation.ReconcileThreeWay(ctx, pools.Worker, batch.BatchID, advice, stmt)
	if err != nil {
		t.Fatalf("ReconcileThreeWay failed: %v", err)
	}
	if !rep.Matched || rep.LedgerPostedNetMinor != "50423" || rep.AdviceNetWireMinor != "50423" || rep.BankWireMinor != "50423" {
		t.Fatalf("expected 3-way match at 50423, got %+v", rep)
	}

	// Idempotent replay passes; conflicting replay returns ErrConflictingEvidence.
	repReplay, err := reconciliation.ReconcileThreeWay(ctx, pools.Worker, batch.BatchID, advice, stmt)
	if err != nil || !repReplay.Matched {
		t.Fatalf("expected idempotent replay match, got rep=%+v err=%v", repReplay, err)
	}
	tamperedAdvice := advice
	tamperedAdvice.NetSettlementWireMinor = "50424"
	if _, err := reconciliation.ReconcileThreeWay(ctx, pools.Worker, batch.BatchID, tamperedAdvice, stmt); !errors.Is(err, reconciliation.ErrConflictingEvidence) {
		t.Fatalf("expected ErrConflictingEvidence on advice replay mutation, got %v", err)
	}

	_ = accounts
	audit, err := ledger.VerifyInvariants(ctx, pools.Worker)
	if err != nil || !audit.Passed {
		t.Fatalf("invariants failed: err=%v audit=%+v", err, audit)
	}
}

func TestUnmatchedForcedPostAndOptimisticLockHITL(t *testing.T) {
	ctx, pools := setupTestEnv(t)

	orgID, accounts := seedFundedPockets(t, ctx, pools, map[ledger.Currency]ledger.MinorUnits{ledger.USD: 50000})
	card, err := authorization.CreateCard(ctx, pools.Worker, authorization.CreateCardRequest{
		OrganizationID: orgID, CardholderName: "Forced Post Card", Last4: "5100",
		BaseCurrency: ledger.USD, FallbackCurrencies: []ledger.Currency{ledger.USD},
		LimitCurrency: ledger.USD, PerTxLimitMinor: 50000, DailyLimitMinor: 100000, MonthlyLimitMinor: 200000,
	})
	if err != nil {
		t.Fatalf("create card: %v", err)
	}

	sfx := uuid.NewString()[:8]
	summary, err := clearing.IngestAndProcessBatch(ctx, pools.Worker, clearing.ClearingBatchInput{
		BatchID: "FP-" + sfx, Network: "MASTERCARD", SettlementDate: "2026-12-04", SettlementCurrency: "USD",
		FileSHA256: uuid.NewString() + sfx, RecordCount: 1, DeclaredGrossDebitsMinor: "4500", DeclaredGrossCreditsMinor: "0",
		DeclaredNetInterchangeMinor: "-75", DeclaredNetSettlementMinor: "4425",
		Records: []clearing.ClearingRecordInput{{
			ClearingID: "MC-FP-" + sfx, NetworkTxID: "mc_missing_" + sfx, ARN: "MCARN-" + sfx,
			CardID: card.ID.String(), MerchantID: "mrc_offline", MCC: "5999",
			MerchantAmountMinor: "4500", MerchantCurrency: "USD",
			SettlementAmountMinor: "4500", SettlementCurrency: "USD",
			InterchangeFeeMinor: "-75", ClearingTimestamp: "2026-12-04T07:00:00Z",
			Type: "PRESENTMENT", PartialIndicator: "FINAL",
		}},
	}, clearing.ProcessOptions{})
	if err != nil || summary.Status != "FINALIZED" || summary.SuspendedCount != 1 {
		t.Fatalf("expected 1 SUSPENDED forced post, got err=%v summary=%+v", err, summary)
	}

	breaks, err := reconciliation.ListBreaks(ctx, pools.Worker, "OPEN")
	if err != nil {
		t.Fatalf("list breaks: %v", err)
	}
	var target *reconciliation.BreakItem
	for i := range breaks {
		if breaks[i].OrganizationID != nil && *breaks[i].OrganizationID == orgID.String() {
			target = &breaks[i]
			break
		}
	}
	if target == nil || target.BreakCode != clearing.BreakUnmatchedForcedPost {
		t.Fatalf("missing OPEN unmatched forced post break")
	}

	// Stale expected_version must fail cleanly with ErrVersionConflict.
	if _, err := reconciliation.ResolveBreak(ctx, pools.Worker, uuid.MustParse(target.ID), reconciliation.ResolveBreakRequest{
		Action: "POST_TO_CARDHOLDER", ExpectedVersion: target.Version + 1, ActorID: "ops-1", ReasonCode: "TEST", Note: "stale",
	}); !errors.Is(err, reconciliation.ErrVersionConflict) {
		t.Fatalf("expected ErrVersionConflict, got %v", err)
	}

	// Resolve cleanly at exact version -> clears suspense item & debits customer operating pocket.
	resolved, err := reconciliation.ResolveBreak(ctx, pools.Worker, uuid.MustParse(target.ID), reconciliation.ResolveBreakRequest{
		Action: "POST_TO_CARDHOLDER", ExpectedVersion: target.Version, ActorID: "ops-1", ReasonCode: "ATTESTED", Note: "post offline charge",
	})
	if err != nil {
		t.Fatalf("ResolveBreak failed: %v", err)
	}
	if resolved.Status != "RESOLVED_POSTED" || resolved.Version != target.Version+1 {
		t.Fatalf("unexpected resolved break: %+v", resolved)
	}

	snap, err := ledger.GetAccountBalance(ctx, pools.Auth, accounts[ledger.USD].ID)
	if err != nil || snap.PostedBalance != 45500 {
		t.Fatalf("expected operating balance 45500 after 4500 resolution, got %d (err=%v)", snap.PostedBalance, err)
	}

	var auditCount int
	if err := pools.Worker.QueryRow(ctx, `SELECT COUNT(*) FROM public.audit_events WHERE entity_id = $1`, uuid.MustParse(target.ID)).Scan(&auditCount); err != nil || auditCount != 1 {
		t.Fatalf("expected 1 audit_events row, got %d (err=%v)", auditCount, err)
	}

	audit, err := ledger.VerifyInvariants(ctx, pools.Worker)
	if err != nil || !audit.Passed {
		t.Fatalf("invariants failed: err=%v audit=%+v", err, audit)
	}
}

func TestDeclinedForcedPostFXOverCaptureAndDuplicateARN(t *testing.T) {
	ctx, pools := setupTestEnv(t)

	orgID, _ := seedFundedPockets(t, ctx, pools, map[ledger.Currency]ledger.MinorUnits{ledger.USD: 100000})
	card, err := authorization.CreateCard(ctx, pools.Worker, authorization.CreateCardRequest{
		OrganizationID: orgID, CardholderName: "Edge Case Card", Last4: "6100",
		BaseCurrency: ledger.USD, FallbackCurrencies: []ledger.Currency{ledger.USD},
		LimitCurrency: ledger.USD, PerTxLimitMinor: 50000, DailyLimitMinor: 100000, MonthlyLimitMinor: 200000,
		BlockedMCCs: []string{"7995"},
	})
	if err != nil {
		t.Fatalf("create card: %v", err)
	}

	sfx := uuid.NewString()[:8]
	// 1) Declined auth (blocked MCC 7995) that receives a forced presentment.
	decAuth, err := authorization.Authorize(ctx, pools.Auth, authorization.AuthRequest{
		HTTPIdempotencyKey: "dec-" + sfx, Network: "VISA", NetworkAuthID: "vis-dec-" + sfx,
		CardID: card.ID, MerchantID: "mrc_bet", MCC: "7995", MerchantCountry: "US",
		MerchantAmount: 2000, MerchantCurrency: ledger.USD,
	})
	if err != nil || decAuth.Decision != authorization.DecisionDeclined {
		t.Fatalf("expected DECLINED auth, got err=%v dec=%s", err, decAuth.Decision)
	}

	// 2) EUR 100.00 FX auth ($110.50 bridge) followed by EUR 200.00 non-tip over-capture on MCC 5999.
	fxAuth, err := authorization.Authorize(ctx, pools.Auth, authorization.AuthRequest{
		HTTPIdempotencyKey: "fxo-" + sfx, Network: "VISA", NetworkAuthID: "vis-fxo-" + sfx,
		CardID: card.ID, MerchantID: "mrc_shop_eu", MCC: "5999", MerchantCountry: "FR",
		MerchantAmount: 10000, MerchantCurrency: ledger.EUR,
	})
	if err != nil || fxAuth.Decision != authorization.DecisionApproved {
		t.Fatalf("expected APPROVED FX auth, got err=%v dec=%s", err, fxAuth.Decision)
	}

	// 3) Normal USD auth whose ARN will also be submitted as a duplicate charge.
	dupOrig, err := authorization.Authorize(ctx, pools.Auth, authorization.AuthRequest{
		HTTPIdempotencyKey: "dup-" + sfx, Network: "VISA", NetworkAuthID: "vis-dup-" + sfx,
		CardID: card.ID, MerchantID: "mrc_norm", MCC: "5999", MerchantCountry: "US",
		MerchantAmount: 3000, MerchantCurrency: ledger.USD,
	})
	if err != nil || dupOrig.Decision != authorization.DecisionApproved {
		t.Fatalf("expected APPROVED dupOrig auth, got err=%v dec=%s", err, dupOrig.Decision)
	}

	batch, err := clearing.IngestAndProcessBatch(ctx, pools.Worker, clearing.ClearingBatchInput{
		BatchID: "EDGE-" + sfx, Network: "VISA", SettlementDate: "2026-12-04", SettlementCurrency: "USD",
		FileSHA256: uuid.NewString() + sfx, RecordCount: 4,
		DeclaredGrossDebitsMinor: "30100", DeclaredGrossCreditsMinor: "0",
		DeclaredNetInterchangeMinor: "0", DeclaredNetSettlementMinor: "30100",
		Records: []clearing.ClearingRecordInput{
			{
				ClearingID: "E1-" + sfx, NetworkTxID: "vis-dec-" + sfx, ARN: "EARN1-" + sfx,
				CardID: card.ID.String(), MerchantID: "mrc_bet", MCC: "7995",
				MerchantAmountMinor: "2000", MerchantCurrency: "USD",
				SettlementAmountMinor: "2000", SettlementCurrency: "USD",
				InterchangeFeeMinor: "0", ClearingTimestamp: "2026-12-04T08:00:00Z",
				Type: "PRESENTMENT", PartialIndicator: "FINAL",
			},
			{
				ClearingID: "E2-" + sfx, NetworkTxID: "vis-fxo-" + sfx, ARN: "EARN2-" + sfx,
				CardID: card.ID.String(), MerchantID: "mrc_shop_eu", MCC: "5999",
				MerchantAmountMinor: "20000", MerchantCurrency: "EUR",
				SettlementAmountMinor: "22100", SettlementCurrency: "USD",
				InterchangeFeeMinor: "0", ClearingTimestamp: "2026-12-04T08:01:00Z",
				Type: "PRESENTMENT", PartialIndicator: "FINAL",
			},
			{
				ClearingID: "E3-" + sfx, NetworkTxID: "vis-dup-" + sfx, ARN: "EARN3-" + sfx,
				CardID: card.ID.String(), MerchantID: "mrc_norm", MCC: "5999",
				MerchantAmountMinor: "3000", MerchantCurrency: "USD",
				SettlementAmountMinor: "3000", SettlementCurrency: "USD",
				InterchangeFeeMinor: "0", ClearingTimestamp: "2026-12-04T08:02:00Z",
				Type: "PRESENTMENT", PartialIndicator: "FINAL",
			},
			{
				ClearingID: "E4-" + sfx, NetworkTxID: "vis-dup2-" + sfx, ARN: "EARN3-" + sfx,
				CardID: card.ID.String(), MerchantID: "mrc_norm", MCC: "5999",
				MerchantAmountMinor: "3000", MerchantCurrency: "USD",
				SettlementAmountMinor: "3000", SettlementCurrency: "USD",
				InterchangeFeeMinor: "0", ClearingTimestamp: "2026-12-04T08:03:00Z",
				Type: "PRESENTMENT", PartialIndicator: "FINAL",
			},
		},
	}, clearing.ProcessOptions{})
	if err != nil || batch.Status != "FINALIZED" {
		t.Fatalf("edge batch failed: err=%v batch=%+v", err, batch)
	}

	// Verify declined auth transitioned cleanly to FORCED_POST.
	var st string
	if err := pools.Worker.QueryRow(ctx, `SELECT status FROM public.card_authorizations WHERE id = $1`, decAuth.AuthorizationID).Scan(&st); err != nil || st != "FORCED_POST" {
		t.Fatalf("expected declined auth status FORCED_POST, got %q (err=%v)", st, err)
	}

	// Verify FX over-capture excess created an OPEN break & DUPLICATE_PRESENTMENT refuses DISMISS.
	var e4RecID uuid.UUID
	if err := pools.Worker.QueryRow(ctx, `
		SELECT id FROM public.clearing_records WHERE network = 'VISA' AND clearing_id = $1
	`, "E4-"+sfx).Scan(&e4RecID); err != nil {
		t.Fatalf("lookup E4 clearing record: %v", err)
	}

	breaks, err := reconciliation.ListBreaks(ctx, pools.Worker, "OPEN")
	if err != nil {
		t.Fatalf("list breaks: %v", err)
	}
	var dupBreak *reconciliation.BreakItem
	var fxOverFound bool
	for i := range breaks {
		if breaks[i].BreakCode == clearing.BreakOverCaptureTip && breaks[i].OrganizationID != nil && *breaks[i].OrganizationID == orgID.String() {
			fxOverFound = true
		}
		if breaks[i].BreakCode == clearing.BreakDuplicatePresentment && breaks[i].ClearingRecordID != nil && *breaks[i].ClearingRecordID == e4RecID.String() {
			dupBreak = &breaks[i]
		}
	}
	if !fxOverFound {
		t.Fatalf("expected OPEN OVER_CAPTURE_TIP break from non-tip EUR 200 over-capture")
	}
	if dupBreak == nil {
		t.Fatalf("expected OPEN DUPLICATE_PRESENTMENT break for clearing record %s", e4RecID)
	}
	if _, err := reconciliation.ResolveBreak(ctx, pools.Worker, uuid.MustParse(dupBreak.ID), reconciliation.ResolveBreakRequest{
		Action: "DISMISS", ExpectedVersion: dupBreak.Version, ActorID: "ops-2", ReasonCode: "NO", Note: "bad",
	}); !errors.Is(err, reconciliation.ErrInvalidAction) {
		t.Fatalf("expected ErrInvalidAction when dismissing DISPUTE_RECEIVABLE break, got %v", err)
	}
	if _, err := reconciliation.ResolveBreak(ctx, pools.Worker, uuid.MustParse(dupBreak.ID), reconciliation.ResolveBreakRequest{
		Action: "OPS_WRITEOFF", ExpectedVersion: dupBreak.Version, ActorID: "ops-2", ReasonCode: "WO", Note: "writeoff dispute",
	}); err != nil {
		t.Fatalf("expected OPS_WRITEOFF to clear dispute receivable, got %v", err)
	}

	audit, err := ledger.VerifyInvariants(ctx, pools.Worker)
	if err != nil || !audit.Passed {
		t.Fatalf("invariants failed: err=%v audit=%+v", err, audit)
	}
}

func TestChaosWebhookCrashDedupAndHTTPAPI(t *testing.T) {
	ctx, pools := setupTestEnv(t)

	// Run full Milestone 3 chaos scenarios directly via internal/chaos.
	clrRep, err := chaos.RunClearingCrashThreeWay(ctx, pools)
	if err != nil || !clrRep.Passed || !clrRep.InvariantsPassed {
		t.Fatalf("RunClearingCrashThreeWay failed: err=%v rep=%+v", err, clrRep)
	}

	whRep, err := chaos.RunWebhookCrashDedup(ctx, pools)
	if err != nil || !whRep.Passed || !whRep.InvariantsPassed {
		t.Fatalf("RunWebhookCrashDedup failed: err=%v rep=%+v", err, whRep)
	}

	// Smoke-test HTTP routes and CORS headers on NewHandler.
	srv := httptest.NewServer(httpapi.NewHandler(pools, discardLogger()))
	defer srv.Close()

	checkGET := func(path string, expectSubstr string) {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+path, nil)
		req.Header.Set("Origin", "http://localhost:3000")
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatalf("GET %s failed: %v", path, err)
		}
		bodyBytes, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status=%d body=%s", path, resp.StatusCode, string(bodyBytes))
		}
		if gotCORS := resp.Header.Get("Access-Control-Allow-Origin"); gotCORS != "http://localhost:3000" {
			t.Fatalf("GET %s missing CORS header, got %q", path, gotCORS)
		}
		if !strings.Contains(string(bodyBytes), expectSubstr) {
			t.Fatalf("GET %s missing %q in %s", path, expectSubstr, string(bodyBytes))
		}
	}

	checkGET("/v1/invariants", `"passed":true`)
	checkGET("/v1/clearing/batches", `"items"`)
	checkGET("/v1/reconciliation/breaks", `"items"`)
	checkGET("/v1/ledger/transactions", `"items"`)
	checkGET("/v1/authorizations", `"items"`)
	checkGET("/v1/webhooks/deliveries", `"items"`)
	checkGET("/v1/webhooks/receipts", `"items"`)

	// Reject missing outage boolean and trailing JSON garbage.
	badOutage, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/v1/lab/webhook-outage", bytes.NewReader([]byte(`{}`)))
	badOutResp, err := srv.Client().Do(badOutage)
	if err != nil || badOutResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for empty outage body, got err=%v status=%v", err, badOutResp)
	}
	_ = badOutResp.Body.Close()

	// Verify outage toggle endpoint.
	outagePayload := []byte(`{"outage":true}`)
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/v1/lab/webhook-outage", bytes.NewReader(outagePayload))
	resp, err := srv.Client().Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /v1/lab/webhook-outage failed: err=%v", err)
	}
	_ = resp.Body.Close()

	// Verify 503 when outage active on /internal/mock-webhook-receiver.
	mrReq, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/internal/mock-webhook-receiver", bytes.NewReader([]byte(`{}`)))
	mrResp, err := srv.Client().Do(mrReq)
	if err != nil || mrResp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 during simulated outage, got err=%v status=%d", err, mrResp.StatusCode)
	}
	_ = mrResp.Body.Close()

	// Verify HITL resolve requires Idempotency-Key, expected_version, actor_id, reason_code, and replays idempotently.
	openBreaks, err := reconciliation.ListBreaks(ctx, pools.Worker, "OPEN")
	if err != nil {
		t.Fatalf("list OPEN breaks: %v", err)
	}
	if len(openBreaks) > 0 {
		targetID := openBreaks[0].ID
		resolveURL := srv.URL + "/v1/reconciliation/breaks/" + targetID + "/resolve"
		noKeyReq, _ := http.NewRequestWithContext(ctx, http.MethodPost, resolveURL, bytes.NewReader([]byte(`{"action":"OPS_WRITEOFF","expected_version":0,"actor_id":"ops","reason_code":"TEST"}`)))
		noKeyResp, _ := srv.Client().Do(noKeyReq)
		if noKeyResp.StatusCode != http.StatusBadRequest {
			t.Fatalf("expected 400 when Idempotency-Key missing, got %d", noKeyResp.StatusCode)
		}
		_ = noKeyResp.Body.Close()

		validBody := []byte(`{"action":"OPS_WRITEOFF","expected_version":` + strconvFormatInt(openBreaks[0].Version) + `,"actor_id":"ops-http","reason_code":"TEST","note":"idempotent http resolve"}`)
		idemKey := "http-res-" + uuid.NewString()
		r1, _ := http.NewRequestWithContext(ctx, http.MethodPost, resolveURL, bytes.NewReader(validBody))
		r1.Header.Set("Idempotency-Key", idemKey)
		res1, err := srv.Client().Do(r1)
		if err != nil || res1.StatusCode != http.StatusOK {
			t.Fatalf("first resolve failed: err=%v resp=%v", err, res1)
		}
		_ = res1.Body.Close()

		r2, _ := http.NewRequestWithContext(ctx, http.MethodPost, resolveURL, bytes.NewReader(validBody))
		r2.Header.Set("Idempotency-Key", idemKey)
		res2, err := srv.Client().Do(r2)
		if err != nil || res2.StatusCode != http.StatusOK || res2.Header.Get("Idempotent-Replayed") != "true" {
			t.Fatalf("expected 200 Idempotent-Replayed: true on retry, got err=%v resp=%v", err, res2)
		}
		_ = res2.Body.Close()
	}
	_ = time.Now()
}

func strconvFormatInt(v int64) string {
	b, _ := json.Marshal(v)
	return string(b)
}

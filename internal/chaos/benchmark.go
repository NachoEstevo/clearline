package chaos

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/NachoEstevo/clearline/internal/authorization"
	"github.com/NachoEstevo/clearline/internal/clearing"
	"github.com/NachoEstevo/clearline/internal/ledger"
	"github.com/NachoEstevo/clearline/internal/postgres"
	"github.com/google/uuid"
)

type BenchmarkReport struct {
	Scenario               string  `json:"scenario"`
	MeasurementBoundary    string  `json:"measurement_boundary"`
	Passed                 bool    `json:"passed"`
	ProvisionedOrgs        int     `json:"provisioned_orgs"`
	ProvisionedCards       int     `json:"provisioned_cards"`
	TargetRPS              int     `json:"target_rps"`
	DurationSeconds        float64 `json:"duration_seconds"`
	TotalRequests          int64   `json:"total_requests"`
	Approved               int64   `json:"approved"`
	AutoFXApproved         int64   `json:"auto_fx_approved"`
	Declined               int64   `json:"declined"`
	DeadlocksOr5xx         int64   `json:"deadlocks_or_5xx"`
	Errors                 int64   `json:"errors"`
	AchievedRPS            float64 `json:"achieved_rps"`
	LatencyP50MS           float64 `json:"p50_ms"`
	LatencyP95MS           float64 `json:"p95_ms"`
	LatencyP99MS           float64 `json:"p99_ms"`
	ClearingBatchesInLoad  int     `json:"clearing_batches_overlapped"`
	InvariantsPassed       bool    `json:"invariants_passed"`
	InvariantChecks        int     `json:"invariant_checks"`
	InvariantAuditDuration int64   `json:"invariant_audit_ms"`
}

// RunSustainedBenchmark provisions 1,000 active USD-backed cards across 100 organizations
// (no EUR/GBP pockets so EUR/GBP charges exercise full Auto-FX fallback + 50bps + 2% buffer),
// drives sustained ~180 RPS through the real HTTP API handler using
// open-loop coordinated-omission-free arrival scheduling alongside 2 overlapping T+1 clearing
// batches, and verifies target RPS >= 100, HTTP p99 <= 50ms, 0 errors, and 6/6 invariants.
func RunSustainedBenchmark(ctx context.Context, pools *postgres.Pools, apiHandler http.Handler) (BenchmarkReport, error) {
	const (
		numOrgs     = 100
		cardsPerOrg = 10
		targetRPS   = 180
		benchDur    = 10 * time.Second
		numWorkers  = 32
	)

	suffix := randHex(6)
	fboUSD, err := ledger.GetAccountByCode(ctx, pools.Worker, ledger.CodeFBOCash(ledger.USD))
	if err != nil {
		return BenchmarkReport{}, err
	}

	cards := make([]uuid.UUID, 0, numOrgs*cardsPerOrg)
	var cardsMu sync.Mutex

	// Provision 100 USD-funded orgs x 10 cards (1,000 cards) concurrently.
	// Deliberately omit EUR/GBP pockets so EUR/GBP swipes execute full Auto-FX fallback.
	orgJobs := make(chan int, numOrgs)
	for o := 0; o < numOrgs; o++ {
		orgJobs <- o
	}
	close(orgJobs)

	var provOnce sync.Once
	var provErr error
	var provWG sync.WaitGroup
	for w := 0; w < 8; w++ {
		provWG.Add(1)
		go func() {
			defer provWG.Done()
			for oIdx := range orgJobs {
				orgID := uuid.New()
				acc, aErr := ledger.CreateAccount(ctx, pools.Worker, ledger.CreateAccountRequest{
					Code: ledger.CodeCustOperating(orgID, ledger.USD), OrganizationID: &orgID,
					Category: ledger.CategoryLiability, Currency: ledger.USD, EnforceNonNegativePosted: true,
				})
				if aErr != nil {
					provOnce.Do(func() { provErr = aErr })
					return
				}
				if _, pErr := ledger.Post(ctx, pools.Worker, ledger.PostingRequest{
					TransactionType: "DEPOSIT", ReferenceType: "bench_seed", ReferenceID: fmt.Sprintf("b-%s-%d", suffix, oIdx),
					Legs: []ledger.Leg{
						{AccountID: fboUSD.ID, Currency: ledger.USD, Direction: ledger.Debit, Amount: 2000000},
						{AccountID: acc.ID, Currency: ledger.USD, Direction: ledger.Credit, Amount: 2000000},
					},
				}); pErr != nil {
					provOnce.Do(func() { provErr = pErr })
					return
				}

				localCards := make([]uuid.UUID, 0, cardsPerOrg)
				for cIdx := 0; cIdx < cardsPerOrg; cIdx++ {
					card, cErr := authorization.CreateCard(ctx, pools.Worker, authorization.CreateCardRequest{
						OrganizationID:     orgID,
						CardholderName:     fmt.Sprintf("Bench Card %03d-%02d", oIdx, cIdx),
						Last4:              fmt.Sprintf("%04d", (oIdx*cardsPerOrg+cIdx)%10000),
						BaseCurrency:       ledger.USD,
						FallbackCurrencies: []ledger.Currency{ledger.USD},
						LimitCurrency:      ledger.USD,
						PerTxLimitMinor:    100000,
						DailyLimitMinor:    5000000,
						MonthlyLimitMinor:  20000000,
					})
					if cErr != nil {
						provOnce.Do(func() { provErr = cErr })
						return
					}
					localCards = append(localCards, card.ID)
				}
				cardsMu.Lock()
				cards = append(cards, localCards...)
				cardsMu.Unlock()
			}
		}()
	}
	provWG.Wait()
	if provErr != nil {
		return BenchmarkReport{}, provErr
	}

	// Provision dedicated org + card for concurrent background clearing batches.
	clrOrgID := uuid.New()
	clrUSD, err := ledger.CreateAccount(ctx, pools.Worker, ledger.CreateAccountRequest{
		Code: ledger.CodeCustOperating(clrOrgID, ledger.USD), OrganizationID: &clrOrgID,
		Category: ledger.CategoryLiability, Currency: ledger.USD, EnforceNonNegativePosted: true,
	})
	if err != nil {
		return BenchmarkReport{}, err
	}
	if _, err := ledger.Post(ctx, pools.Worker, ledger.PostingRequest{
		TransactionType: "DEPOSIT", ReferenceType: "bench_clr_seed", ReferenceID: suffix,
		Legs: []ledger.Leg{
			{AccountID: fboUSD.ID, Currency: ledger.USD, Direction: ledger.Debit, Amount: 500000},
			{AccountID: clrUSD.ID, Currency: ledger.USD, Direction: ledger.Credit, Amount: 500000},
		},
	}); err != nil {
		return BenchmarkReport{}, err
	}
	clrCard, err := authorization.CreateCard(ctx, pools.Worker, authorization.CreateCardRequest{
		OrganizationID: clrOrgID, CardholderName: "Bench Clearing Card", Last4: "8080",
		BaseCurrency: ledger.USD, FallbackCurrencies: []ledger.Currency{ledger.USD},
		LimitCurrency: ledger.USD, PerTxLimitMinor: 50000, DailyLimitMinor: 500000, MonthlyLimitMinor: 2000000,
	})
	if err != nil {
		return BenchmarkReport{}, err
	}

	buildClearingBatch := func(batchTag string) (clearing.ClearingBatchInput, error) {
		var recs []clearing.ClearingRecordInput
		for j := 0; j < 10; j++ {
			netAuthID := fmt.Sprintf("vis-bclr-%s-%s-%d", suffix, batchTag, j)
			res, aErr := authorization.Authorize(ctx, pools.Auth, authorization.AuthRequest{
				HTTPIdempotencyKey: "bclr-" + netAuthID,
				Network:            "VISA",
				NetworkAuthID:      netAuthID,
				CardID:             clrCard.ID,
				MerchantID:         "mrc_bench_clr",
				MCC:                "7372",
				MerchantCountry:    "US",
				MerchantAmount:     1500,
				MerchantCurrency:   ledger.USD,
			})
			if aErr != nil || res.Decision != authorization.DecisionApproved {
				return clearing.ClearingBatchInput{}, fmt.Errorf("clearing seed auth failed: err=%v dec=%s", aErr, res.Decision)
			}
			recs = append(recs, clearing.ClearingRecordInput{
				ClearingID:            fmt.Sprintf("BCLR-%s-%s-%d", suffix, batchTag, j),
				NetworkTxID:           netAuthID,
				ARN:                   fmt.Sprintf("BARN-%s-%s-%d", suffix, batchTag, j),
				CardID:                clrCard.ID.String(),
				MerchantID:            "mrc_bench_clr",
				MCC:                   "7372",
				MerchantAmountMinor:   "1500",
				MerchantCurrency:      "USD",
				SettlementAmountMinor: "1500",
				SettlementCurrency:    "USD",
				InterchangeFeeMinor:   "-25",
				ClearingTimestamp:     "2026-12-04T06:00:00Z",
				Type:                  "PRESENTMENT",
				PartialIndicator:      "FINAL",
			})
		}
		return clearing.ClearingBatchInput{
			BatchID:                     fmt.Sprintf("BENCH-%s-%s", suffix, batchTag),
			Network:                     "VISA",
			SettlementDate:              "2026-12-04",
			SettlementCurrency:          "USD",
			FileSHA256:                  randHex(32),
			RecordCount:                 10,
			DeclaredGrossDebitsMinor:    "15000",
			DeclaredGrossCreditsMinor:   "0",
			DeclaredNetInterchangeMinor: "-250",
			DeclaredNetSettlementMinor:  "14750",
			Records:                     recs,
		}, nil
	}

	batch1, err := buildClearingBatch("b1")
	if err != nil {
		return BenchmarkReport{}, err
	}
	batch2, err := buildClearingBatch("b2")
	if err != nil {
		return BenchmarkReport{}, err
	}

	// Start real HTTP ingress server and HTTP keep-alive pool.
	srv := httptest.NewServer(apiHandler)
	defer srv.Close()

	httpClient := &http.Client{
		Timeout: 10 * time.Second,
		Transport: &http.Transport{
			MaxIdleConns:        numWorkers * 2,
			MaxIdleConnsPerHost: numWorkers * 2,
			IdleConnTimeout:     30 * time.Second,
		},
	}

	type queuedReq struct {
		seq         int64
		scheduledAt time.Time
	}

	// Unthrottled open-loop arrival buffer (capacity large enough for full 10s run -> zero dropped arrivals).
	queue := make(chan queuedReq, targetRPS*15)
	var latMu sync.Mutex
	latMicros := make([]int64, 0, targetRPS*12)
	var totalReqs, approved, autoFXApproved, declined, badStatus, errs int64

	var workersWG sync.WaitGroup
	for w := 0; w < numWorkers; w++ {
		workersWG.Add(1)
		go func() {
			defer workersWG.Done()
			for item := range queue {
				cardID := cards[int(item.seq)%len(cards)]
				ccy := "USD"
				amt := "1200"
				if item.seq%10 == 7 || item.seq%10 == 8 {
					ccy = "EUR"
					amt = "1000"
				} else if item.seq%10 == 9 {
					ccy = "GBP"
					amt = "900"
				}
				netID := fmt.Sprintf("vis-bench-%s-%d", suffix, item.seq)
				bodyBytes, _ := json.Marshal(map[string]string{
					"network":               "VISA",
					"network_auth_id":       netID,
					"card_id":               cardID.String(),
					"merchant_id":           "mrc_sustained",
					"mcc":                   "5812",
					"merchant_country":      "US",
					"merchant_amount_minor": amt,
					"merchant_currency":     ccy,
				})

				req, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/v1/authorizations", bytes.NewReader(bodyBytes))
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Idempotency-Key", netID)

				resp, rErr := httpClient.Do(req)
				elapsedUs := time.Since(item.scheduledAt).Microseconds()
				atomic.AddInt64(&totalReqs, 1)

				latMu.Lock()
				latMicros = append(latMicros, elapsedUs)
				latMu.Unlock()

				if rErr != nil {
					atomic.AddInt64(&errs, 1)
					continue
				}
				respBytes, _ := io.ReadAll(resp.Body)
				_ = resp.Body.Close()

				if resp.StatusCode != http.StatusOK {
					atomic.AddInt64(&badStatus, 1)
					continue
				}
				var parsed struct {
					Decision        string `json:"decision"`
					FundingCurrency string `json:"funding_currency"`
				}
				if jErr := json.Unmarshal(respBytes, &parsed); jErr != nil {
					atomic.AddInt64(&errs, 1)
					continue
				}
				if parsed.Decision == authorization.DecisionApproved {
					atomic.AddInt64(&approved, 1)
					if ccy != "USD" && parsed.FundingCurrency == "USD" {
						atomic.AddInt64(&autoFXApproved, 1)
					}
				} else {
					atomic.AddInt64(&declined, 1)
				}
			}
		}()
	}

	benchStart := time.Now()
	loadEndExpected := benchStart.Add(benchDur)

	// Launch both T+1 clearing batches strictly inside the load window and verify completion before load finishes.
	var clearingInWindow atomic.Int32
	var clearingOnce sync.Once
	var clearingErr error
	var bgWG sync.WaitGroup
	clearingSchedules := []struct {
		delay time.Duration
		batch clearing.ClearingBatchInput
	}{
		{2 * time.Second, batch1},
		{5 * time.Second, batch2},
	}
	for _, cs := range clearingSchedules {
		bgWG.Add(1)
		go func(delay time.Duration, b clearing.ClearingBatchInput) {
			defer bgWG.Done()
			timer := time.NewTimer(delay)
			defer timer.Stop()
			select {
			case <-timer.C:
			case <-ctx.Done():
				return
			}
			sum, cErr := clearing.IngestAndProcessBatch(ctx, pools.Worker, b, clearing.ProcessOptions{})
			if cErr != nil || sum.Status != "FINALIZED" {
				if cErr == nil {
					cErr = fmt.Errorf("clearing batch %s status=%s", b.BatchID, sum.Status)
				}
				clearingOnce.Do(func() { clearingErr = cErr })
				return
			}
			if time.Now().Before(loadEndExpected) {
				clearingInWindow.Add(1)
			}
		}(cs.delay, cs.batch)
	}

	// Open-loop arrival pacer (coordinated-omission free).
	interval := time.Second / targetRPS
	for seq := int64(1); ; seq++ {
		scheduledAt := benchStart.Add(time.Duration(seq) * interval)
		if !scheduledAt.Before(loadEndExpected) {
			break
		}
		if wait := time.Until(scheduledAt); wait > 0 {
			time.Sleep(wait)
		}
		queue <- queuedReq{seq: seq, scheduledAt: scheduledAt}
	}
	close(queue)
	workersWG.Wait()
	actualDur := time.Since(benchStart)
	bgWG.Wait()

	if clearingErr != nil {
		return BenchmarkReport{}, clearingErr
	}

	sort.Slice(latMicros, func(i, j int) bool { return latMicros[i] < latMicros[j] })
	pct := func(q float64) float64 {
		if len(latMicros) == 0 {
			return 0
		}
		idx := int(math.Ceil(q*float64(len(latMicros)))) - 1
		if idx < 0 {
			idx = 0
		}
		if idx >= len(latMicros) {
			idx = len(latMicros) - 1
		}
		return math.Round((float64(latMicros[idx])/1000.0)*100) / 100
	}

	audit, err := ledger.VerifyInvariants(ctx, pools.Worker)
	if err != nil {
		return BenchmarkReport{}, err
	}

	durSec := actualDur.Seconds()
	rps := math.Round((float64(totalReqs)/durSec)*10) / 10
	p50 := pct(0.50)
	p95 := pct(0.95)
	p99 := pct(0.99)
	batchesDone := int(clearingInWindow.Load())

	passed := len(cards) == numOrgs*cardsPerOrg &&
		badStatus == 0 && errs == 0 && declined == 0 &&
		approved == totalReqs && autoFXApproved > 0 &&
		rps >= 100.0 && p99 <= 50.0 &&
		batchesDone == 2 && audit.Passed

	rep := BenchmarkReport{
		Scenario:               "sustained-benchmark",
		MeasurementBoundary:    "HTTP POST /v1/authorizations (scheduled arrival -> JSON decode -> PostgreSQL COMMIT -> HTTP 200)",
		Passed:                 passed,
		ProvisionedOrgs:        numOrgs,
		ProvisionedCards:       len(cards),
		TargetRPS:              targetRPS,
		DurationSeconds:        math.Round(durSec*100) / 100,
		TotalRequests:          totalReqs,
		Approved:               approved,
		AutoFXApproved:         autoFXApproved,
		Declined:               declined,
		DeadlocksOr5xx:         badStatus,
		Errors:                 errs,
		AchievedRPS:            rps,
		LatencyP50MS:           p50,
		LatencyP95MS:           p95,
		LatencyP99MS:           p99,
		ClearingBatchesInLoad:  batchesDone,
		InvariantsPassed:       audit.Passed,
		InvariantChecks:        audit.TotalChecks,
		InvariantAuditDuration: audit.DurationMS,
	}
	if !passed {
		return rep, fmt.Errorf(
			"sustained-benchmark failed targets: rps=%.1f (want >=100) p99=%.2fms (want <=50) autoFX=%d badHTTP=%d errs=%d declined=%d overlappedClearing=%d invariants=%v",
			rps, p99, autoFXApproved, badStatus, errs, declined, batchesDone, audit.Passed,
		)
	}
	return rep, nil
}

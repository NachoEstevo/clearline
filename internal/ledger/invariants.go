package ledger

import (
	"context"
	"fmt"
	"time"

	"github.com/NachoEstevo/clearline/internal/postgres"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// InvariantCheck captures the result of one SQL proof inside the REPEATABLE READ snapshot.
type InvariantCheck struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Passed     bool   `json:"passed"`
	Violations int64  `json:"violations"`
	Detail     string `json:"detail"`
}

// InvariantAuditReport summarizes all 6 snapshot-isolated financial invariants.
type InvariantAuditReport struct {
	Passed      bool             `json:"passed"`
	TotalChecks int              `json:"total_checks"`
	DurationMS  int64            `json:"duration_ms"`
	VerifiedAt  time.Time        `json:"verified_at"`
	Checks      []InvariantCheck `json:"checks"`
}

// VerifyInvariants runs all 6 global SQL proofs inside a single REPEATABLE READ
// READ ONLY transaction so live writes never cause phantom cross-query drift.
func VerifyInvariants(ctx context.Context, pool *pgxpool.Pool) (InvariantAuditReport, error) {
	started := time.Now()
	report := InvariantAuditReport{
		Passed:      true,
		TotalChecks: 6,
		VerifiedAt:  started.UTC(),
		Checks:      make([]InvariantCheck, 0, 6),
	}

	err := postgres.WithReadOnlySnapshot(ctx, pool, func(tx pgx.Tx) error {
		checks := []struct {
			id   string
			name string
			fn   func(context.Context, pgx.Tx) (int64, string, error)
		}{
			{"1_global_zero_sum", "Global Per-Currency Zero-Sum Conservation", checkGlobalZeroSum},
			{"2_sealed_journals", "Per-Journal Sealing & Zero-Sum Conservation", checkSealedJournals},
			{"3_materialized_balances", "Materialized Account Balance & Sequence Fidelity", checkMaterializedBalances},
			{"4_hold_conservation", "Operational Hold & Pending Debit Conservation", checkHoldConservation},
			{"5_fbo_floor", "FBO Safeguarding Non-Negative Floor", checkFBOFloor},
			{"6_suspense_and_batches", "Suspense Exposure & Finalized Batch Tie-Out", checkSuspenseAndBatches},
		}

		for _, c := range checks {
			violations, detail, err := c.fn(ctx, tx)
			if err != nil {
				return fmt.Errorf("check %s: %w", c.id, err)
			}
			passed := violations == 0
			if !passed {
				report.Passed = false
			}
			report.Checks = append(report.Checks, InvariantCheck{
				ID:         c.id,
				Name:       c.name,
				Passed:     passed,
				Violations: violations,
				Detail:     detail,
			})
		}
		return nil
	})
	if err != nil {
		return InvariantAuditReport{}, err
	}

	report.DurationMS = time.Since(started).Milliseconds()
	return report, nil
}

func checkGlobalZeroSum(ctx context.Context, tx pgx.Tx) (int64, string, error) {
	var violations int64
	err := tx.QueryRow(ctx, `
		SELECT COUNT(*) FROM (
			SELECT currency
			FROM public.ledger_entries
			GROUP BY currency
			HAVING SUM(CASE WHEN direction = 'DEBIT' THEN amount::numeric ELSE -(amount::numeric) END) <> 0
		) bad
	`).Scan(&violations)
	if err != nil {
		return 0, "", err
	}
	if violations == 0 {
		return 0, "SUM(DEBIT) - SUM(CREDIT) = 0 across all currencies", nil
	}
	return violations, fmt.Sprintf("%d currencies have non-zero net debit/credit delta", violations), nil
}

func checkSealedJournals(ctx context.Context, tx pgx.Tx) (int64, string, error) {
	var violations int64
	err := tx.QueryRow(ctx, `
		SELECT COUNT(*) FROM (
			-- Unsealed or < 2 legs
			SELECT lt.id
			FROM public.ledger_transactions lt
			LEFT JOIN public.ledger_entries le ON le.transaction_id = lt.id
			GROUP BY lt.id, lt.sealed
			HAVING lt.sealed IS NOT TRUE OR COUNT(le.id) < 2
			UNION
			-- Unbalanced per currency or single-leg currency
			SELECT le.transaction_id
			FROM public.ledger_entries le
			GROUP BY le.transaction_id, le.currency
			HAVING SUM(CASE WHEN le.direction = 'DEBIT' THEN le.amount::numeric ELSE -(le.amount::numeric) END) <> 0
			    OR COUNT(*) < 2
		) bad
	`).Scan(&violations)
	if err != nil {
		return 0, "", err
	}
	if violations == 0 {
		return 0, "all ledger_transactions are sealed, >= 2 legs, and balanced per currency", nil
	}
	return violations, fmt.Sprintf("%d transactions failed seal or balance invariants", violations), nil
}

// checkMaterializedBalances audits starting from accounts (catching missing projection rows),
// checks aggregate DR/CR totals + version, AND verifies per-entry sequence continuity and
// resulting_posted_balance historical snapshots.
func checkMaterializedBalances(ctx context.Context, tx pgx.Tx) (int64, string, error) {
	var aggregateViolations int64
	err := tx.QueryRow(ctx, `
		WITH entry_agg AS (
			SELECT
				account_id,
				COALESCE(SUM(CASE WHEN direction = 'DEBIT' THEN amount::numeric ELSE 0 END), 0) AS dr_sum,
				COALESCE(SUM(CASE WHEN direction = 'CREDIT' THEN amount::numeric ELSE 0 END), 0) AS cr_sum,
				COUNT(*) AS entry_count
			FROM public.ledger_entries
			GROUP BY account_id
		)
		SELECT COUNT(*)
		FROM public.accounts a
		LEFT JOIN public.account_balances ab ON ab.account_id = a.id
		LEFT JOIN entry_agg ea ON ea.account_id = a.id
		WHERE ab.account_id IS NULL
		   OR ab.posted_debit_total::numeric <> COALESCE(ea.dr_sum, 0)
		   OR ab.posted_credit_total::numeric <> COALESCE(ea.cr_sum, 0)
		   OR ab.version <> COALESCE(ea.entry_count, 0)
	`).Scan(&aggregateViolations)
	if err != nil {
		return 0, "", err
	}

	var snapshotViolations int64
	err = tx.QueryRow(ctx, `
		WITH running AS (
			SELECT
				le.id,
				le.account_sequence,
				le.resulting_posted_balance::numeric AS stored_balance,
				ROW_NUMBER() OVER (PARTITION BY le.account_id ORDER BY le.account_sequence ASC) AS expected_seq,
				SUM(
					CASE
						WHEN a.normal_balance = 'CREDIT' AND le.direction = 'CREDIT' THEN le.amount::numeric
						WHEN a.normal_balance = 'CREDIT' AND le.direction = 'DEBIT' THEN -(le.amount::numeric)
						WHEN a.normal_balance <> 'CREDIT' AND le.direction = 'DEBIT' THEN le.amount::numeric
						ELSE -(le.amount::numeric)
					END
				) OVER (PARTITION BY le.account_id ORDER BY le.account_sequence ASC) AS expected_balance
			FROM public.ledger_entries le
			JOIN public.accounts a ON a.id = le.account_id
		)
		SELECT COUNT(*)
		FROM running
		WHERE account_sequence <> expected_seq
		   OR stored_balance <> expected_balance
	`).Scan(&snapshotViolations)
	if err != nil {
		return 0, "", err
	}

	total := aggregateViolations + snapshotViolations
	if total == 0 {
		return 0, "all account_balances, sequence numbers, and entry snapshots match ledger_entries", nil
	}
	return total, fmt.Sprintf("aggregate_drift=%d, sequence_or_snapshot_drift=%d", aggregateViolations, snapshotViolations), nil
}

func checkHoldConservation(ctx context.Context, tx pgx.Tx) (int64, string, error) {
	var violations int64
	err := tx.QueryRow(ctx, `
		WITH hold_agg AS (
			SELECT
				funding_account_id,
				COALESCE(SUM(remaining_hold_amount_minor::numeric), 0) AS hold_sum
			FROM public.card_authorizations
			WHERE status IN ('AUTHORIZED', 'PARTIALLY_CAPTURED')
			GROUP BY funding_account_id
		)
		SELECT COUNT(*)
		FROM public.accounts a
		LEFT JOIN public.account_balances ab ON ab.account_id = a.id
		LEFT JOIN hold_agg ha ON ha.funding_account_id = a.id
		WHERE ab.account_id IS NULL
		   OR ab.pending_debit_total::numeric <> COALESCE(ha.hold_sum, 0)
	`).Scan(&violations)
	if err != nil {
		return 0, "", err
	}
	if violations == 0 {
		return 0, "all account_balances.pending_debit_total equal active card holds", nil
	}
	return violations, fmt.Sprintf("%d accounts have missing balance row or pending_debit_total hold drift", violations), nil
}

func checkFBOFloor(ctx context.Context, tx pgx.Tx) (int64, string, error) {
	var violations int64
	err := tx.QueryRow(ctx, `
		SELECT COUNT(*)
		FROM public.account_balances
		WHERE enforce_non_negative_posted = TRUE
		  AND (
		      normal_balance NOT IN ('DEBIT', 'CREDIT') OR
		      (normal_balance = 'CREDIT' AND posted_credit_total < posted_debit_total) OR
		      (normal_balance = 'DEBIT' AND posted_debit_total < posted_credit_total)
		  )
	`).Scan(&violations)
	if err != nil {
		return 0, "", err
	}
	if violations == 0 {
		return 0, "zero protected FBO / customer deposit accounts below 0 floor", nil
	}
	return violations, fmt.Sprintf("%d protected accounts breached non-negative floor", violations), nil
}

// checkSuspenseAndBatches strictly isolates 2990:RECON_SUSPENSE:% accounts so other
// CONTRA/SUSPENSE accounts such as 5030:FX_ROUNDING_PNL never distort recon checks.
func checkSuspenseAndBatches(ctx context.Context, tx pgx.Tx) (int64, string, error) {
	var suspenseViolations int64
	err := tx.QueryRow(ctx, `
		WITH suspense_gl AS (
			SELECT
				a.currency,
				COALESCE(SUM(ab.posted_debit_total::numeric - ab.posted_credit_total::numeric), 0) AS gl_net_debit
			FROM public.accounts a
			JOIN public.account_balances ab ON ab.account_id = a.id
			WHERE a.code = '2990:RECON_SUSPENSE:' || TRIM(a.currency::text)
			GROUP BY a.currency
		),
		open_items AS (
			SELECT
				currency,
				COALESCE(SUM(CASE WHEN direction = 'DEBIT' THEN remaining_amount_minor::numeric ELSE -(remaining_amount_minor::numeric) END), 0) AS item_sum
			FROM public.suspense_items
			WHERE status IN ('OPEN', 'INVESTIGATING')
			GROUP BY currency
		),
		all_ccy AS (
			SELECT currency FROM suspense_gl
			UNION
			SELECT currency FROM open_items
		)
		SELECT COUNT(*)
		FROM all_ccy c
		LEFT JOIN suspense_gl g ON g.currency = c.currency
		LEFT JOIN open_items o ON o.currency = c.currency
		WHERE COALESCE(g.gl_net_debit, 0) <> COALESCE(o.item_sum, 0)
	`).Scan(&suspenseViolations)
	if err != nil {
		return 0, "", err
	}

	var batchViolations int64
	err = tx.QueryRow(ctx, `
		SELECT COUNT(*)
		FROM public.clearing_batches
		WHERE status = 'FINALIZED'
		  AND (posted_net_settlement_minor + excluded_net_settlement_minor) <> declared_net_settlement_minor
	`).Scan(&batchViolations)
	if err != nil {
		return 0, "", err
	}

	total := suspenseViolations + batchViolations
	if total == 0 {
		return 0, "RECON_SUSPENSE matches open suspense_items and all finalized batches tie out", nil
	}
	return total, fmt.Sprintf("suspense mismatches=%d, finalized batch mismatches=%d", suspenseViolations, batchViolations), nil
}

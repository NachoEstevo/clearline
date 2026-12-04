package reconciliation

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/NachoEstevo/clearline/internal/ledger"
	"github.com/NachoEstevo/clearline/internal/postgres"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	ErrBreakNotFound       = errors.New("reconciliation break not found")
	ErrVersionConflict     = errors.New("optimistic lock version conflict")
	ErrInvalidAction       = errors.New("invalid break resolution action")
	ErrAlreadyResolved     = errors.New("reconciliation break already resolved")
	ErrConflictingEvidence = errors.New("conflicting settlement advice or bank movement evidence")
	ErrInvalidEvidence     = errors.New("invalid settlement advice or bank movement evidence")
	ErrIdempotencyMismatch = errors.New("idempotency key reused with mismatched payload")
)

type SettlementAdviceInput struct {
	AdviceID               string `json:"advice_id"`
	Network                string `json:"network"`
	BatchID                string `json:"batch_id"`
	ValueDate              string `json:"value_date"`
	SettlementCurrency     string `json:"settlement_currency"`
	RecordCount            int    `json:"record_count"`
	GrossPresentmentsMinor string `json:"gross_presentments_minor"`
	GrossRefundsMinor      string `json:"gross_refunds_minor"`
	NetPrincipalMinor      string `json:"net_principal_minor"`
	NetInterchangeMinor    string `json:"net_interchange_minor"`
	NetSettlementWireMinor string `json:"net_settlement_wire_minor"`
	WireReference          string `json:"wire_reference"`
}

type BankMovementInput struct {
	MovementID    string `json:"movement_id"`
	WireReference string `json:"wire_reference"`
	Direction     string `json:"direction"`
	AmountMinor   string `json:"amount_minor"`
	Currency      string `json:"currency"`
	ValueDate     string `json:"value_date"`
	Counterparty  string `json:"counterparty"`
}

type BankStatementInput struct {
	StatementID string              `json:"statement_id"`
	Currency    string              `json:"currency"`
	ValueDate   string              `json:"value_date"`
	Movements   []BankMovementInput `json:"movements"`
}

type ThreeWayReport struct {
	BatchID              string   `json:"batch_id"`
	AdviceID             string   `json:"advice_id"`
	StatementID          string   `json:"statement_id"`
	Currency             string   `json:"currency"`
	ValueDate            string   `json:"value_date"`
	LedgerPostedNetMinor string   `json:"ledger_posted_net_minor"`
	AdviceNetWireMinor   string   `json:"advice_net_wire_minor"`
	BankWireMinor        string   `json:"bank_wire_minor"`
	Matched              bool     `json:"matched"`
	LedgerVsAdviceDelta  string   `json:"ledger_vs_advice_delta_minor"`
	AdviceVsBankDelta    string   `json:"advice_vs_bank_delta_minor"`
	MismatchReasons      []string `json:"mismatch_reasons,omitempty"`
}

type BreakItem struct {
	ID                     string  `json:"id"`
	BreakCode              string  `json:"break_code"`
	Severity               string  `json:"severity"`
	Status                 string  `json:"status"`
	Currency               string  `json:"currency"`
	VarianceAmountMinor    string  `json:"variance_amount_minor"`
	ClearingRecordID       *string `json:"clearing_record_id,omitempty"`
	SuspenseItemID         *string `json:"suspense_item_id,omitempty"`
	SuspenseRemainingMinor *string `json:"suspense_remaining_minor,omitempty"`
	OrganizationID         *string `json:"organization_id,omitempty"`
	Version                int64   `json:"version"`
	CreatedAt              string  `json:"created_at"`
	IdempotentReplayed     bool    `json:"idempotent_replayed,omitempty"`
}

type ResolveBreakRequest struct {
	Action          string
	ExpectedVersion int64
	ActorID         string
	ReasonCode      string
	Note            string
	IdempotencyKey  string
	RequestHash     []byte
}

// ReconcileThreeWay persists the independent network settlement advice and FBO bank statement
// movements (rejecting conflicting replays), binds directly to batchID, and verifies exact
// 3-way tie-out across Ledger <-> Persisted Advice <-> Persisted Bank Statement.
func ReconcileThreeWay(
	ctx context.Context,
	pool *pgxpool.Pool,
	batchID string,
	advice SettlementAdviceInput,
	stmt BankStatementInput,
) (ThreeWayReport, error) {
	if strings.TrimSpace(advice.BatchID) != strings.TrimSpace(batchID) {
		return ThreeWayReport{}, fmt.Errorf("%w: advice.batch_id %q does not match batchID %q", ErrConflictingEvidence, advice.BatchID, batchID)
	}
	if strings.TrimSpace(advice.AdviceID) == "" || strings.TrimSpace(stmt.StatementID) == "" {
		return ThreeWayReport{}, fmt.Errorf("%w: advice_id and statement_id are required", ErrConflictingEvidence)
	}
	if len(stmt.Movements) == 0 {
		return ThreeWayReport{}, fmt.Errorf("%w: bank statement must contain at least one movement", ErrConflictingEvidence)
	}
	if strings.TrimSpace(stmt.ValueDate) == "" {
		return ThreeWayReport{}, fmt.Errorf("%w: statement value_date is required", ErrConflictingEvidence)
	}
	stmtValDateHeader, err := time.Parse("2006-01-02", strings.TrimSpace(stmt.ValueDate))
	if err != nil {
		return ThreeWayReport{}, fmt.Errorf("%w: invalid statement value_date %q", ErrConflictingEvidence, stmt.ValueDate)
	}
	if strings.TrimSpace(stmt.Currency) == "" || !strings.EqualFold(strings.TrimSpace(stmt.Currency), strings.TrimSpace(advice.SettlementCurrency)) {
		return ThreeWayReport{}, fmt.Errorf("%w: statement currency %q does not match advice currency %q", ErrConflictingEvidence, stmt.Currency, advice.SettlementCurrency)
	}

	grossPres, err := strconv.ParseInt(advice.GrossPresentmentsMinor, 10, 64)
	if err != nil {
		return ThreeWayReport{}, fmt.Errorf("%w: invalid gross_presentments_minor: %v", ErrInvalidEvidence, err)
	}
	grossRef, err := strconv.ParseInt(advice.GrossRefundsMinor, 10, 64)
	if err != nil {
		return ThreeWayReport{}, fmt.Errorf("%w: invalid gross_refunds_minor: %v", ErrInvalidEvidence, err)
	}
	netPrin, err := strconv.ParseInt(advice.NetPrincipalMinor, 10, 64)
	if err != nil {
		return ThreeWayReport{}, fmt.Errorf("%w: invalid net_principal_minor: %v", ErrInvalidEvidence, err)
	}
	netIC, err := strconv.ParseInt(advice.NetInterchangeMinor, 10, 64)
	if err != nil {
		return ThreeWayReport{}, fmt.Errorf("%w: invalid net_interchange_minor: %v", ErrInvalidEvidence, err)
	}
	netWire, err := strconv.ParseInt(advice.NetSettlementWireMinor, 10, 64)
	if err != nil {
		return ThreeWayReport{}, fmt.Errorf("%w: invalid net_settlement_wire_minor: %v", ErrInvalidEvidence, err)
	}

	var report ThreeWayReport
	err = postgres.WithWorkerTx(ctx, pool, func(tx pgx.Tx) error {
		valDate, err := time.Parse("2006-01-02", advice.ValueDate)
		if err != nil {
			return fmt.Errorf("%w: invalid advice value_date: %v", ErrInvalidEvidence, err)
		}

		// Canonical advisory locks serialize concurrent idempotent replays of advice, statement & movements.
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "adv:"+advice.AdviceID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "stmt:"+stmt.StatementID); err != nil {
			return err
		}
		seenMov := make(map[string]struct{}, len(stmt.Movements))
		movIDs := make([]string, 0, len(stmt.Movements))
		for _, m := range stmt.Movements {
			if _, dup := seenMov[m.MovementID]; dup {
				return fmt.Errorf("%w: duplicate movement_id %s in statement %s", ErrConflictingEvidence, m.MovementID, stmt.StatementID)
			}
			seenMov[m.MovementID] = struct{}{}
			movIDs = append(movIDs, m.MovementID)
		}
		sort.Strings(movIDs)
		for _, mid := range movIDs {
			if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "mov:"+mid); err != nil {
				return err
			}
		}

		// Ensure replaying an existing statement_id matches the full persisted movement set for that statement.
		var persistedStmtMovCount int
		if err := tx.QueryRow(ctx, `
			SELECT COUNT(*) FROM public.bank_statement_movements WHERE statement_id = $1
		`, stmt.StatementID).Scan(&persistedStmtMovCount); err != nil {
			return err
		}
		if persistedStmtMovCount > 0 && persistedStmtMovCount != len(stmt.Movements) {
			return fmt.Errorf("%w: statement_id %s movement count %d conflicts with persisted count %d", ErrConflictingEvidence, stmt.StatementID, len(stmt.Movements), persistedStmtMovCount)
		}

		// Persist advice idempotently, rejecting any conflicting field replay.
		var storedNetwork, storedBatchID, storedCcy, storedWireRef string
		var storedCount int
		var storedGrossPres, storedGrossRef, storedNetPrin, storedNetIC, storedNetWire int64
		var storedValDate time.Time
		err = tx.QueryRow(ctx, `
			SELECT network, batch_id, settlement_currency, value_date, wire_reference,
			       record_count, gross_presentments_minor, gross_refunds_minor,
			       net_principal_minor, net_interchange_minor, net_settlement_wire_minor
			FROM public.network_settlement_advices
			WHERE advice_id = $1
		`, advice.AdviceID).Scan(
			&storedNetwork, &storedBatchID, &storedCcy, &storedValDate, &storedWireRef,
			&storedCount, &storedGrossPres, &storedGrossRef,
			&storedNetPrin, &storedNetIC, &storedNetWire,
		)
		if err == nil {
			if !strings.EqualFold(strings.TrimSpace(storedNetwork), strings.TrimSpace(advice.Network)) ||
				storedBatchID != advice.BatchID ||
				!strings.EqualFold(strings.TrimSpace(storedCcy), strings.TrimSpace(advice.SettlementCurrency)) ||
				!storedValDate.Equal(valDate) ||
				storedWireRef != advice.WireReference ||
				storedCount != advice.RecordCount ||
				storedGrossPres != grossPres ||
				storedGrossRef != grossRef ||
				storedNetPrin != netPrin ||
				storedNetIC != netIC ||
				storedNetWire != netWire {
				return fmt.Errorf("%w: advice_id %s already exists with conflicting figures", ErrConflictingEvidence, advice.AdviceID)
			}
		} else if errors.Is(err, pgx.ErrNoRows) {
			advUUID, _ := uuid.NewV7()
			if _, err := tx.Exec(ctx, `
				INSERT INTO public.network_settlement_advices (
					id, advice_id, network, batch_id, value_date, settlement_currency,
					record_count, gross_presentments_minor, gross_refunds_minor,
					net_principal_minor, net_interchange_minor, net_settlement_wire_minor, wire_reference
				)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
			`, advUUID, advice.AdviceID, advice.Network, advice.BatchID, valDate, advice.SettlementCurrency,
				advice.RecordCount, grossPres, grossRef, netPrin, netIC, netWire, advice.WireReference); err != nil {
				return err
			}
			storedNetwork = advice.Network
			storedCount = advice.RecordCount
			storedGrossPres = grossPres
			storedGrossRef = grossRef
			storedNetPrin = netPrin
			storedNetIC = netIC
			storedNetWire = netWire
			storedWireRef = advice.WireReference
			storedCcy = advice.SettlementCurrency
			storedValDate = valDate
		} else {
			return err
		}

		for _, m := range stmt.Movements {
			mAmt, err := strconv.ParseInt(m.AmountMinor, 10, 64)
			if err != nil {
				return fmt.Errorf("%w: invalid movement amount_minor: %v", ErrInvalidEvidence, err)
			}
			mDate, err := time.Parse("2006-01-02", m.ValueDate)
			if err != nil {
				return fmt.Errorf("%w: invalid movement value_date: %v", ErrInvalidEvidence, err)
			}

			var exStmt, exDir, exCcy, exRef, exCP string
			var exAmt int64
			var exDate time.Time
			err = tx.QueryRow(ctx, `
				SELECT statement_id, direction, currency, wire_reference, amount_minor, value_date, counterparty
				FROM public.bank_statement_movements
				WHERE movement_id = $1
			`, m.MovementID).Scan(&exStmt, &exDir, &exCcy, &exRef, &exAmt, &exDate, &exCP)
			if err == nil {
				if exStmt != stmt.StatementID || exDir != m.Direction ||
					!strings.EqualFold(strings.TrimSpace(exCcy), strings.TrimSpace(m.Currency)) ||
					exRef != m.WireReference || exAmt != mAmt || !exDate.Equal(mDate) || exCP != m.Counterparty {
					return fmt.Errorf("%w: movement_id %s conflicts with persisted bank movement", ErrConflictingEvidence, m.MovementID)
				}
			} else if errors.Is(err, pgx.ErrNoRows) {
				if persistedStmtMovCount > 0 {
					return fmt.Errorf("%w: movement_id %s added to already-persisted statement_id %s", ErrConflictingEvidence, m.MovementID, stmt.StatementID)
				}
				movID, _ := uuid.NewV7()
				if _, err := tx.Exec(ctx, `
					INSERT INTO public.bank_statement_movements (
						id, statement_id, movement_id, wire_reference, direction,
						amount_minor, currency, value_date, counterparty
					)
					VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
				`, movID, stmt.StatementID, m.MovementID, m.WireReference, m.Direction,
					mAmt, m.Currency, mDate, m.Counterparty); err != nil {
					return err
				}
			} else {
				return err
			}
		}

		var batchUUID uuid.UUID
		var batchNet, batchCcy, batchStatus string
		var batchPosted int64
		if err := tx.QueryRow(ctx, `
			SELECT id, network, settlement_currency, posted_net_settlement_minor, status
			FROM public.clearing_batches
			WHERE batch_id = $1
		`, batchID).Scan(&batchUUID, &batchNet, &batchCcy, &batchPosted, &batchStatus); err != nil {
			return err
		}

		var postedCount int
		var postedGrossPres, postedGrossRef, postedNetIC int64
		if err := tx.QueryRow(ctx, `
			SELECT
				COUNT(*) FILTER (WHERE status IN ('POSTED', 'SUSPENDED')),
				COALESCE(SUM(CASE WHEN status IN ('POSTED', 'SUSPENDED') AND record_type = 'PRESENTMENT' THEN settlement_amount_minor ELSE 0 END), 0),
				COALESCE(SUM(CASE WHEN status IN ('POSTED', 'SUSPENDED') AND record_type IN ('REFUND', 'REVERSAL') THEN -settlement_amount_minor ELSE 0 END), 0),
				COALESCE(SUM(CASE WHEN status IN ('POSTED', 'SUSPENDED') THEN interchange_fee_minor ELSE 0 END), 0)
			FROM public.clearing_records
			WHERE batch_id = $1
		`, batchUUID).Scan(&postedCount, &postedGrossPres, &postedGrossRef, &postedNetIC); err != nil {
			return err
		}

		var bankAmt, bankMovements int64
		if err := tx.QueryRow(ctx, `
			SELECT
				COALESCE(SUM(CASE WHEN direction = 'DEBIT' THEN amount_minor ELSE -amount_minor END), 0),
				COUNT(*)
			FROM public.bank_statement_movements
			WHERE statement_id = $1 AND wire_reference = $2 AND currency = $3 AND value_date = $4
		`, stmt.StatementID, storedWireRef, strings.TrimSpace(storedCcy), storedValDate).Scan(&bankAmt, &bankMovements); err != nil {
			return err
		}

		var reasons []string
		if batchStatus != "FINALIZED" {
			reasons = append(reasons, fmt.Sprintf("batch status is %s (expected FINALIZED)", batchStatus))
		}
		if !strings.EqualFold(strings.TrimSpace(batchNet), strings.TrimSpace(storedNetwork)) {
			reasons = append(reasons, fmt.Sprintf("network mismatch: batch=%s advice=%s", batchNet, storedNetwork))
		}
		if !strings.EqualFold(strings.TrimSpace(batchCcy), strings.TrimSpace(storedCcy)) {
			reasons = append(reasons, fmt.Sprintf("currency mismatch: batch=%s advice=%s", strings.TrimSpace(batchCcy), strings.TrimSpace(storedCcy)))
		}
		if postedCount != storedCount {
			reasons = append(reasons, fmt.Sprintf("posted record count %d != advice count %d", postedCount, storedCount))
		}
		if postedGrossPres != storedGrossPres || postedGrossRef != storedGrossRef || postedNetIC != storedNetIC ||
			storedNetPrin != (postedGrossPres-postedGrossRef) || (storedNetPrin+storedNetIC) != storedNetWire {
			reasons = append(reasons, "gross presentment/refund/principal/interchange totals differ between ledger and advice")
		}
		if !stmtValDateHeader.Equal(storedValDate) {
			reasons = append(reasons, fmt.Sprintf("statement value_date %q does not match advice value_date %s", stmt.ValueDate, storedValDate.Format("2006-01-02")))
		}
		deltaLA := batchPosted - storedNetWire
		if deltaLA != 0 {
			reasons = append(reasons, fmt.Sprintf("ledger vs advice net delta = %d", deltaLA))
		}
		if bankMovements == 0 {
			reasons = append(reasons, "no persisted bank statement movements match statement/wire/currency/value_date")
		}
		deltaAB := storedNetWire - bankAmt
		if deltaAB != 0 {
			reasons = append(reasons, fmt.Sprintf("advice vs bank wire delta = %d", deltaAB))
		}

		report = ThreeWayReport{
			BatchID:              batchID,
			AdviceID:             advice.AdviceID,
			StatementID:          stmt.StatementID,
			Currency:             strings.TrimSpace(storedCcy),
			ValueDate:            storedValDate.Format("2006-01-02"),
			LedgerPostedNetMinor: strconv.FormatInt(batchPosted, 10),
			AdviceNetWireMinor:   strconv.FormatInt(storedNetWire, 10),
			BankWireMinor:        strconv.FormatInt(bankAmt, 10),
			Matched:              len(reasons) == 0,
			LedgerVsAdviceDelta:  strconv.FormatInt(deltaLA, 10),
			AdviceVsBankDelta:    strconv.FormatInt(deltaAB, 10),
			MismatchReasons:      reasons,
		}
		return nil
	})
	return report, err
}

// ListBreaks lists reconciliation breaks optionally filtered by status.
func ListBreaks(ctx context.Context, db ledger.DBTX, statusFilter string) ([]BreakItem, error) {
	return ListBreaksLimited(ctx, db, statusFilter, 0)
}

// ListBreaksLimited lists reconciliation breaks optionally filtered by one or
// more comma-separated statuses before applying a row limit so open-break queues
// are never truncated by newer closed rows.
func ListBreaksLimited(ctx context.Context, db ledger.DBTX, statusFilter string, limit int) ([]BreakItem, error) {
	query := `
		SELECT rb.id, rb.break_code, rb.severity, rb.status, rb.currency,
		       rb.variance_amount_minor, rb.clearing_record_id, rb.suspense_item_id, si.remaining_amount_minor,
		       si.organization_id, rb.version, rb.created_at
		FROM public.reconciliation_breaks rb
		LEFT JOIN public.suspense_items si ON si.id = rb.suspense_item_id
	`
	var args []any
	if strings.TrimSpace(statusFilter) != "" {
		rawParts := strings.Split(statusFilter, ",")
		statuses := make([]string, 0, len(rawParts))
		for _, p := range rawParts {
			if s := strings.TrimSpace(p); s != "" {
				statuses = append(statuses, strings.ToUpper(s))
			}
		}
		if len(statuses) > 0 {
			args = append(args, statuses)
			query += ` WHERE rb.status = ANY($` + strconv.Itoa(len(args)) + `)`
		}
	}
	query += ` ORDER BY rb.created_at DESC, rb.id DESC`
	if limit > 0 {
		args = append(args, limit)
		query += ` LIMIT $` + strconv.Itoa(len(args))
	}

	rows, err := db.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	items := make([]BreakItem, 0)
	for rows.Next() {
		var id uuid.UUID
		var clrRecID, suspID, orgID *uuid.UUID
		var suspRem *int64
		var code, sev, st, ccy string
		var variance, ver int64
		var createdAt time.Time
		if err := rows.Scan(&id, &code, &sev, &st, &ccy, &variance, &clrRecID, &suspID, &suspRem, &orgID, &ver, &createdAt); err != nil {
			return nil, err
		}
		b := BreakItem{
			ID:                  id.String(),
			BreakCode:           code,
			Severity:            sev,
			Status:              st,
			Currency:            strings.TrimSpace(ccy),
			VarianceAmountMinor: strconv.FormatInt(variance, 10),
			Version:             ver,
			CreatedAt:           createdAt.UTC().Format(time.RFC3339),
		}
		if clrRecID != nil {
			s := clrRecID.String()
			b.ClearingRecordID = &s
		}
		if suspID != nil {
			s := suspID.String()
			b.SuspenseItemID = &s
		}
		if suspRem != nil {
			s := strconv.FormatInt(*suspRem, 10)
			b.SuspenseRemainingMinor = &s
		}
		if orgID != nil {
			s := orgID.String()
			b.OrganizationID = &s
		}
		items = append(items, b)
	}
	return items, rows.Err()
}

// ResolveBreak resolves an open break with optimistic locking (version) and posts an audited
// compensating journal clearing either suspense_items (DEBIT or CREDIT suspense) or
// DUPLICATE_PRESENTMENT DISPUTE_RECEIVABLE exposure.
func ResolveBreak(ctx context.Context, pool *pgxpool.Pool, breakID uuid.UUID, req ResolveBreakRequest) (BreakItem, error) {
	req.Action = strings.TrimSpace(req.Action)
	req.ActorID = strings.TrimSpace(req.ActorID)
	req.ReasonCode = strings.TrimSpace(req.ReasonCode)
	req.IdempotencyKey = strings.TrimSpace(req.IdempotencyKey)

	if req.Action == "" || req.ActorID == "" || req.ReasonCode == "" {
		return BreakItem{}, fmt.Errorf("%w: action, actor_id, and reason_code are required", ErrInvalidAction)
	}

	var out BreakItem
	err := postgres.WithWorkerTx(ctx, pool, func(tx pgx.Tx) error {
		endpoint := "POST /v1/reconciliation/breaks/" + breakID.String() + "/resolve"
		if req.IdempotencyKey != "" {
			if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "break_idem:"+endpoint+":"+req.IdempotencyKey); err != nil {
				return err
			}
			var savedHash, savedBody []byte
			err := tx.QueryRow(ctx, `
				SELECT request_hash, response_body
				FROM public.idempotency_keys
				WHERE organization_id = '00000000-0000-0000-0000-000000000000'::uuid
				  AND endpoint = $1
				  AND idempotency_key = $2
				  AND expires_at > now()
			`, endpoint, req.IdempotencyKey).Scan(&savedHash, &savedBody)
			if err == nil {
				if len(req.RequestHash) > 0 && !bytes.Equal(savedHash, req.RequestHash) {
					return ErrIdempotencyMismatch
				}
				if err := json.Unmarshal(savedBody, &out); err != nil {
					return err
				}
				out.IdempotentReplayed = true
				return nil
			} else if !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
		}
		var (
			status, code, sev, ccyStr string
			variance, curVer          int64
			suspID, clearingRecID     *uuid.UUID
		)
		err := tx.QueryRow(ctx, `
			SELECT status, break_code, severity, currency, variance_amount_minor,
			       suspense_item_id, clearing_record_id, version
			FROM public.reconciliation_breaks
			WHERE id = $1
			FOR UPDATE
		`, breakID).Scan(&status, &code, &sev, &ccyStr, &variance, &suspID, &clearingRecID, &curVer)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrBreakNotFound
			}
			return err
		}
		if status != "OPEN" && status != "INVESTIGATING" {
			return ErrAlreadyResolved
		}
		if curVer != req.ExpectedVersion {
			return ErrVersionConflict
		}

		network := "VISA"
		hasDisputeReceivableAsset := false
		if clearingRecID != nil {
			var recNet string
			var txType *string
			if err := tx.QueryRow(ctx, `
				SELECT cr.network, lt.transaction_type
				FROM public.clearing_records cr
				LEFT JOIN public.ledger_transactions lt ON lt.id = cr.ledger_transaction_id
				WHERE cr.id = $1
			`, *clearingRecID).Scan(&recNet, &txType); err == nil {
				if strings.TrimSpace(recNet) != "" {
					network = strings.TrimSpace(recNet)
				}
				if txType != nil && *txType == "DUPLICATE_PRESENTMENT_DISPUTE" {
					hasDisputeReceivableAsset = true
				}
			}
		}

		ccy := ledger.Currency(strings.TrimSpace(ccyStr))
		var journalID *uuid.UUID
		var newStatus string

		if suspID != nil {
			var suspRem, suspVer int64
			var suspDir string
			var orgID *uuid.UUID
			if err := tx.QueryRow(ctx, `
				SELECT remaining_amount_minor, direction, version, organization_id
				FROM public.suspense_items
				WHERE id = $1
				FOR UPDATE
			`, *suspID).Scan(&suspRem, &suspDir, &suspVer, &orgID); err != nil {
				return err
			}
			if suspRem > 0 {
				suspAcc, err := ledger.GetAccountByCode(ctx, tx, ledger.CodeReconSuspense(ccy))
				if err != nil {
					return err
				}
				amt := ledger.MinorUnits(suspRem)
				var legs []ledger.Leg

				if suspDir == "CREDIT" {
					// Clear credit suspense by debiting RECON_SUSPENSE and crediting target.
					legs = append(legs, ledger.Leg{AccountID: suspAcc.ID, Currency: ccy, Direction: ledger.Debit, Amount: amt})
					switch req.Action {
					case "POST_TO_CARDHOLDER":
						newStatus = "RESOLVED_POSTED"
						if orgID == nil {
							return fmt.Errorf("%w: POST_TO_CARDHOLDER requires organization_id on suspense item", ErrInvalidAction)
						}
						custAcc, err := ledger.EnsureAccountIdempotently(ctx, tx, ledger.CreateAccountRequest{
							Code: ledger.CodeCustOperating(*orgID, ccy), OrganizationID: orgID,
							Category: ledger.CategoryLiability, Currency: ccy, EnforceNonNegativePosted: true,
						})
						if err != nil {
							return err
						}
						legs = append(legs, ledger.Leg{AccountID: custAcc.ID, Currency: ccy, Direction: ledger.Credit, Amount: amt})
					case "OPS_WRITEOFF":
						newStatus = "RESOLVED_WRITEOFF"
						gainAcc, err := ledger.GetAccountByCode(ctx, tx, ledger.CodeFXExecutionGain(ccy))
						if err != nil {
							return err
						}
						legs = append(legs, ledger.Leg{AccountID: gainAcc.ID, Currency: ccy, Direction: ledger.Credit, Amount: amt})
					default:
						return fmt.Errorf("%w: %s", ErrInvalidAction, req.Action)
					}
				} else {
					// Clear debit suspense by crediting RECON_SUSPENSE and debiting target.
					switch req.Action {
					case "POST_TO_CARDHOLDER":
						newStatus = "RESOLVED_POSTED"
						if orgID == nil {
							return fmt.Errorf("%w: POST_TO_CARDHOLDER requires organization_id on suspense item", ErrInvalidAction)
						}
						custAcc, err := ledger.EnsureAccountIdempotently(ctx, tx, ledger.CreateAccountRequest{
							Code: ledger.CodeCustOperating(*orgID, ccy), OrganizationID: orgID,
							Category: ledger.CategoryLiability, Currency: ccy, EnforceNonNegativePosted: true,
						})
						if err != nil {
							return err
						}
						ovdAcc, err := ledger.EnsureAccountIdempotently(ctx, tx, ledger.CreateAccountRequest{
							Code: ledger.CodeCustOverdraftReceivable(*orgID, ccy), OrganizationID: orgID,
							Category: ledger.CategoryAsset, Currency: ccy,
						})
						if err != nil {
							return err
						}
						fboAcc, _ := ledger.GetAccountByCode(ctx, tx, ledger.CodeFBOCash(ccy))
						issuerAcc, _ := ledger.GetAccountByCode(ctx, tx, ledger.CodeIssuerOperatingCash(ccy))
						if _, err := ledger.LockAccounts(ctx, tx, []uuid.UUID{custAcc.ID, ovdAcc.ID, fboAcc.ID, issuerAcc.ID, suspAcc.ID}); err != nil {
							return err
						}
						snap, err := ledger.GetAccountBalance(ctx, tx, custAcc.ID)
						if err != nil {
							return err
						}
						// Cap operating debit at spendable balance so other active holds remain intact.
						maxOp := snap.AvailableBalance
						if snap.PostedBalance < maxOp {
							maxOp = snap.PostedBalance
						}
						if maxOp < 0 {
							maxOp = 0
						}
						fromOp := amt
						if maxOp < fromOp {
							fromOp = maxOp
						}
						shortfall := amt - fromOp
						if fromOp > 0 {
							legs = append(legs, ledger.Leg{AccountID: custAcc.ID, Currency: ccy, Direction: ledger.Debit, Amount: fromOp})
						}
						if shortfall > 0 {
							legs = append(legs,
								ledger.Leg{AccountID: ovdAcc.ID, Currency: ccy, Direction: ledger.Debit, Amount: shortfall},
								ledger.Leg{AccountID: fboAcc.ID, Currency: ccy, Direction: ledger.Debit, Amount: shortfall},
								ledger.Leg{AccountID: issuerAcc.ID, Currency: ccy, Direction: ledger.Credit, Amount: shortfall},
							)
						}
					case "FILE_CHARGEBACK":
						newStatus = "RESOLVED_CHARGEBACK"
						dispAcc, err := ledger.GetAccountByCode(ctx, tx, ledger.CodeDisputeReceivable(network, ccy))
						if err != nil {
							return err
						}
						legs = append(legs, ledger.Leg{AccountID: dispAcc.ID, Currency: ccy, Direction: ledger.Debit, Amount: amt})
					case "OPS_WRITEOFF":
						newStatus = "RESOLVED_WRITEOFF"
						lossAcc, err := ledger.GetAccountByCode(ctx, tx, ledger.CodeFXExecutionLoss(ccy))
						if err != nil {
							return err
						}
						legs = append(legs, ledger.Leg{AccountID: lossAcc.ID, Currency: ccy, Direction: ledger.Debit, Amount: amt})
					default:
						return fmt.Errorf("%w: %s", ErrInvalidAction, req.Action)
					}
					legs = append(legs, ledger.Leg{AccountID: suspAcc.ID, Currency: ccy, Direction: ledger.Credit, Amount: amt})
				}

				posted, err := ledger.PostTransaction(ctx, tx, ledger.PostingRequest{
					TransactionType: "RECON_COMPENSATING_ADJUSTMENT",
					ReferenceType:   "reconciliation_break",
					ReferenceID:     breakID.String(),
					Legs:            legs,
				})
				if err != nil {
					return err
				}
				journalID = &posted.ID

				if _, err := tx.Exec(ctx, `
					UPDATE public.suspense_items
					SET remaining_amount_minor = 0, status = $2, version = version + 1, updated_at = now()
					WHERE id = $1 AND version = $3
				`, *suspID, newStatus, suspVer); err != nil {
					return err
				}
			}
		} else {
			switch req.Action {
			case "FILE_CHARGEBACK":
				newStatus = "RESOLVED_CHARGEBACK"
			case "OPS_WRITEOFF":
				newStatus = "RESOLVED_WRITEOFF"
				// Only write off DISPUTE_RECEIVABLE when the originating journal actually booked that asset.
				if hasDisputeReceivableAsset && variance > 0 {
					dispAcc, err := ledger.GetAccountByCode(ctx, tx, ledger.CodeDisputeReceivable(network, ccy))
					if err != nil {
						return err
					}
					lossAcc, err := ledger.GetAccountByCode(ctx, tx, ledger.CodeFXExecutionLoss(ccy))
					if err != nil {
						return err
					}
					posted, err := ledger.PostTransaction(ctx, tx, ledger.PostingRequest{
						TransactionType: "DISPUTE_WRITEOFF",
						ReferenceType:   "reconciliation_break",
						ReferenceID:     breakID.String(),
						Legs: []ledger.Leg{
							{AccountID: lossAcc.ID, Currency: ccy, Direction: ledger.Debit, Amount: ledger.MinorUnits(variance)},
							{AccountID: dispAcc.ID, Currency: ccy, Direction: ledger.Credit, Amount: ledger.MinorUnits(variance)},
						},
					})
					if err != nil {
						return err
					}
					journalID = &posted.ID
				}
			case "DISMISS":
				if hasDisputeReceivableAsset {
					return fmt.Errorf("%w: cannot DISMISS break with open DISPUTE_RECEIVABLE asset; use OPS_WRITEOFF or FILE_CHARGEBACK", ErrInvalidAction)
				}
				newStatus = "DISMISSED"
			default:
				return fmt.Errorf("%w: %s", ErrInvalidAction, req.Action)
			}
		}

		var updatedAt time.Time
		var newVer int64
		if err := tx.QueryRow(ctx, `
			UPDATE public.reconciliation_breaks
			SET status = $2, resolution_journal_id = $3, version = version + 1, updated_at = now()
			WHERE id = $1 AND version = $4
			RETURNING version, updated_at
		`, breakID, newStatus, journalID, curVer).Scan(&newVer, &updatedAt); err != nil {
			return err
		}

		audID, _ := uuid.NewV7()
		beforeJSON, _ := json.Marshal(map[string]any{"status": status, "version": curVer})
		afterJSON, _ := json.Marshal(map[string]any{"status": newStatus, "version": newVer})
		if _, err := tx.Exec(ctx, `
			INSERT INTO public.audit_events (
				id, actor_id, entity_type, entity_id, action, reason_code, note,
				ledger_transaction_id, before_snapshot, after_snapshot
			)
			VALUES ($1, $2, 'reconciliation_break', $3, $4, $5, $6, $7, $8, $9)
		`, audID, req.ActorID, breakID, req.Action, req.ReasonCode, req.Note, journalID, beforeJSON, afterJSON); err != nil {
			return err
		}

		outID, _ := uuid.NewV7()
		outPayload, _ := json.Marshal(map[string]any{"break_id": breakID.String(), "status": newStatus, "action": req.Action})
		if _, err := tx.Exec(ctx, `
			INSERT INTO public.outbox_events (id, organization_id, aggregate_type, aggregate_id, event_type, payload)
			VALUES ($1, '00000000-0000-0000-0000-000000000000'::uuid, 'reconciliation_break', $2, 'reconciliation.break.resolved', $3)
		`, outID, breakID, outPayload); err != nil {
			return err
		}

		out = BreakItem{
			ID:                  breakID.String(),
			BreakCode:           code,
			Severity:            sev,
			Status:              newStatus,
			Currency:            string(ccy),
			VarianceAmountMinor: strconv.FormatInt(variance, 10),
			Version:             newVer,
			CreatedAt:           updatedAt.UTC().Format(time.RFC3339),
		}
		if req.IdempotencyKey != "" && len(req.RequestHash) > 0 {
			respJSON, mErr := json.Marshal(out)
			if mErr != nil {
				return mErr
			}
			if _, err := tx.Exec(ctx, `
				INSERT INTO public.idempotency_keys (
					organization_id, endpoint, idempotency_key, request_hash,
					response_status, response_body, expires_at
				)
				VALUES ('00000000-0000-0000-0000-000000000000'::uuid, $1, $2, $3, 200, $4, now() + interval '24 hours')
				ON CONFLICT (organization_id, endpoint, idempotency_key) DO UPDATE
				SET request_hash = EXCLUDED.request_hash,
				    response_status = EXCLUDED.response_status,
				    response_body = EXCLUDED.response_body,
				    expires_at = EXCLUDED.expires_at
			`, endpoint, req.IdempotencyKey, req.RequestHash, respJSON); err != nil {
				return err
			}
		}
		return nil
	})
	return out, err
}

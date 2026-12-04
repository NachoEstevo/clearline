package clearing

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strconv"
	"strings"
	"time"

	"github.com/NachoEstevo/clearline/internal/authorization"
	"github.com/NachoEstevo/clearline/internal/fx"
	"github.com/NachoEstevo/clearline/internal/ledger"
	"github.com/NachoEstevo/clearline/internal/postgres"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	fxDriftToleranceBps int64 = 300 // 3.00%
	maxTipOverCapture   int64 = 5000
)

var tipEligibleMCCs = map[string]bool{
	"5812": true, // Restaurants
	"5814": true, // Fast food
	"4121": true, // Taxicabs / rideshare
	"7011": true, // Lodging / hotels
}

type parsedRecord struct {
	LineNumber     int
	ClearingID     string
	Network        string
	NetworkTxID    string
	ARN            string
	AuthCode       string
	CardID         *uuid.UUID
	MerchantID     string
	MCC            string
	MerchantAmount ledger.MinorUnits
	MerchantCcy    ledger.Currency
	SettlementAmt  ledger.MinorUnits
	SettlementCcy  ledger.Currency
	InterchangeFee ledger.MinorUnits
	ClearingTS     time.Time
	RecordType     string
	PartialInd     string
	PayloadSHA256  []byte
}

// IngestAndProcessBatch stages a clearing batch idempotently by file_sha256
// and processes each STAGED record in its own short ACID transaction.
func IngestAndProcessBatch(
	ctx context.Context,
	pool *pgxpool.Pool,
	input ClearingBatchInput,
	opts ProcessOptions,
) (BatchSummary, error) {
	if err := ledger.EnsureSystemAccounts(ctx, pool, []ledger.Currency{ledger.USD, ledger.EUR, ledger.GBP}); err != nil {
		return BatchSummary{}, fmt.Errorf("ensure system accounts: %w", err)
	}

	batchUUID, status, err := stageOrResumeBatch(ctx, pool, input)
	if err != nil {
		return BatchSummary{}, err
	}
	if status == BatchStatusFinalized {
		return loadBatchSummary(ctx, pool, batchUUID, 0)
	}
	if status == BatchStatusQuarantined {
		return BatchSummary{}, ErrBatchQuarantined
	}

	rows, err := pool.Query(ctx, `
		SELECT id, line_number
		FROM public.clearing_records
		WHERE batch_id = $1 AND status = 'STAGED'
		ORDER BY line_number ASC
	`, batchUUID)
	if err != nil {
		return BatchSummary{}, fmt.Errorf("query staged clearing lines: %w", err)
	}
	type stagedLine struct {
		ID         uuid.UUID
		LineNumber int
	}
	var lines []stagedLine
	for rows.Next() {
		var l stagedLine
		if err := rows.Scan(&l.ID, &l.LineNumber); err != nil {
			rows.Close()
			return BatchSummary{}, err
		}
		lines = append(lines, l)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return BatchSummary{}, err
	}
	rows.Close()

	processed := 0
	for _, line := range lines {
		if opts.StopAfterLine > 0 && line.LineNumber > opts.StopAfterLine {
			break
		}
		if err := processSingleLine(ctx, pool, batchUUID, line.ID); err != nil {
			return BatchSummary{}, fmt.Errorf("process line %d: %w", line.LineNumber, err)
		}
		processed++
	}

	if err := tryFinalizeBatch(ctx, pool, batchUUID); err != nil {
		return BatchSummary{}, err
	}

	return loadBatchSummary(ctx, pool, batchUUID, processed)
}

func stageOrResumeBatch(ctx context.Context, pool *pgxpool.Pool, input ClearingBatchInput) (uuid.UUID, string, error) {
	if strings.TrimSpace(input.FileSHA256) == "" || strings.TrimSpace(input.BatchID) == "" {
		return uuid.Nil, "", fmt.Errorf("%w: batch_id and file_sha256 are required", ErrInvalidBatch)
	}
	input.Network = strings.ToUpper(strings.TrimSpace(input.Network))
	input.SettlementCurrency = strings.ToUpper(strings.TrimSpace(input.SettlementCurrency))

	var batchUUID uuid.UUID
	var status string
	err := postgres.WithWorkerTx(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "batch:"+input.FileSHA256); err != nil {
			return err
		}

		err := tx.QueryRow(ctx, `
			SELECT id, status
			FROM public.clearing_batches
			WHERE file_sha256 = $1
		`, input.FileSHA256).Scan(&batchUUID, &status)
		if err == nil {
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}

		declGrossDr, err := strconv.ParseInt(input.DeclaredGrossDebitsMinor, 10, 64)
		if err != nil {
			return fmt.Errorf("%w: invalid declared_gross_debits_minor", ErrInvalidBatch)
		}
		declGrossCr, err := strconv.ParseInt(input.DeclaredGrossCreditsMinor, 10, 64)
		if err != nil {
			return fmt.Errorf("%w: invalid declared_gross_credits_minor", ErrInvalidBatch)
		}
		declNetIC, err := strconv.ParseInt(input.DeclaredNetInterchangeMinor, 10, 64)
		if err != nil {
			return fmt.Errorf("%w: invalid declared_net_interchange_minor", ErrInvalidBatch)
		}
		declNetSettle, err := strconv.ParseInt(input.DeclaredNetSettlementMinor, 10, 64)
		if err != nil {
			return fmt.Errorf("%w: invalid declared_net_settlement_minor", ErrInvalidBatch)
		}

		settleDate, err := time.Parse("2006-01-02", input.SettlementDate)
		if err != nil {
			return fmt.Errorf("%w: invalid settlement_date", ErrInvalidBatch)
		}

		parsed, compDr, compCr, compIC, compNet, parseErr := parseAndSumRecords(input)
		if parseErr != nil {
			return parseErr
		}

		batchUUID, err = uuid.NewV7()
		if err != nil {
			return err
		}

		controlMismatch := len(parsed) != input.RecordCount ||
			compDr.Cmp(big.NewInt(declGrossDr)) != 0 ||
			compCr.Cmp(big.NewInt(declGrossCr)) != 0 ||
			compIC.Cmp(big.NewInt(declNetIC)) != 0 ||
			compNet.Cmp(big.NewInt(declNetSettle)) != 0

		if controlMismatch {
			if _, err := tx.Exec(ctx, `
				INSERT INTO public.clearing_batches (
					id, batch_id, network, settlement_date, settlement_currency,
					file_sha256, record_count,
					declared_gross_debits_minor, declared_gross_credits_minor,
					declared_net_interchange_minor, declared_net_settlement_minor,
					status
				)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, 'QUARANTINED')
			`, batchUUID, input.BatchID, input.Network, settleDate, input.SettlementCurrency,
				input.FileSHA256, input.RecordCount, declGrossDr, declGrossCr, declNetIC, declNetSettle); err != nil {
				return err
			}

			brkID, _ := uuid.NewV7()
			if _, err := tx.Exec(ctx, `
				INSERT INTO public.reconciliation_breaks (
					id, break_code, severity, status, currency, variance_amount_minor, details
				)
				VALUES ($1, 'BATCH_CONTROL_TOTAL_MISMATCH', 'CRITICAL', 'OPEN', $2, $3, $4)
			`, brkID, input.SettlementCurrency, declNetSettle-compNet.Int64(), mustJSON(map[string]any{
				"batch_id": input.BatchID,
				"declared": map[string]any{"count": input.RecordCount, "gross_dr": declGrossDr, "gross_cr": declGrossCr, "ic": declNetIC, "net": declNetSettle},
				"computed": map[string]any{"count": len(parsed), "gross_dr": compDr.String(), "gross_cr": compCr.String(), "ic": compIC.String(), "net": compNet.String()},
			})); err != nil {
				return err
			}
			status = BatchStatusQuarantined
			return nil
		}

		if _, err := tx.Exec(ctx, `
			INSERT INTO public.clearing_batches (
				id, batch_id, network, settlement_date, settlement_currency,
				file_sha256, record_count,
				declared_gross_debits_minor, declared_gross_credits_minor,
				declared_net_interchange_minor, declared_net_settlement_minor,
				status
			)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, 'PROCESSING')
		`, batchUUID, input.BatchID, input.Network, settleDate, input.SettlementCurrency,
			input.FileSHA256, input.RecordCount, declGrossDr, declGrossCr, declNetIC, declNetSettle); err != nil {
			return err
		}

		for _, rec := range parsed {
			recID, _ := uuid.NewV7()
			if _, err := tx.Exec(ctx, `
				INSERT INTO public.clearing_records (
					id, batch_id, line_number, clearing_id, network, network_tx_id,
					arn, auth_code, card_id, merchant_id, mcc,
					merchant_amount_minor, merchant_currency,
					settlement_amount_minor, settlement_currency,
					interchange_fee_minor, clearing_timestamp,
					record_type, partial_indicator, payload_sha256, status
				)
				VALUES (
					$1, $2, $3, $4, $5, $6,
					$7, $8, $9, $10, $11,
					$12, $13,
					$14, $15,
					$16, $17,
					$18, $19, $20, 'STAGED'
				)
			`, recID, batchUUID, rec.LineNumber, rec.ClearingID, rec.Network, rec.NetworkTxID,
				rec.ARN, nullStr(rec.AuthCode), rec.CardID, rec.MerchantID, rec.MCC,
				int64(rec.MerchantAmount), string(rec.MerchantCcy),
				int64(rec.SettlementAmt), string(rec.SettlementCcy),
				int64(rec.InterchangeFee), rec.ClearingTS,
				rec.RecordType, rec.PartialInd, rec.PayloadSHA256); err != nil {
				return fmt.Errorf("stage line %d: %w", rec.LineNumber, err)
			}
		}

		status = BatchStatusProcessing
		return nil
	})
	if err != nil {
		return uuid.Nil, "", err
	}
	if status == BatchStatusQuarantined {
		return batchUUID, status, ErrControlTotalMismatch
	}
	return batchUUID, status, nil
}

func parseAndSumRecords(input ClearingBatchInput) (
	[]parsedRecord, *big.Int, *big.Int, *big.Int, *big.Int, error,
) {
	grossDr := new(big.Int)
	grossCr := new(big.Int)
	netIC := new(big.Int)
	netSettle := new(big.Int)

	parsed := make([]parsedRecord, 0, len(input.Records))
	for i, r := range input.Records {
		mAmt, err := strconv.ParseInt(r.MerchantAmountMinor, 10, 64)
		if err != nil {
			return nil, nil, nil, nil, nil, fmt.Errorf("%w: line %d invalid merchant_amount_minor", ErrInvalidBatch, i+1)
		}
		sAmt, err := strconv.ParseInt(r.SettlementAmountMinor, 10, 64)
		if err != nil {
			return nil, nil, nil, nil, nil, fmt.Errorf("%w: line %d invalid settlement_amount_minor", ErrInvalidBatch, i+1)
		}
		icAmt, err := strconv.ParseInt(r.InterchangeFeeMinor, 10, 64)
		if err != nil {
			return nil, nil, nil, nil, nil, fmt.Errorf("%w: line %d invalid interchange_fee_minor", ErrInvalidBatch, i+1)
		}
		ts, err := time.Parse(time.RFC3339, r.ClearingTimestamp)
		if err != nil {
			return nil, nil, nil, nil, nil, fmt.Errorf("%w: line %d invalid clearing_timestamp", ErrInvalidBatch, i+1)
		}

		var cardPtr *uuid.UUID
		if strings.TrimSpace(r.CardID) != "" {
			cid, err := uuid.Parse(r.CardID)
			if err != nil {
				return nil, nil, nil, nil, nil, fmt.Errorf("%w: line %d invalid card_id", ErrInvalidBatch, i+1)
			}
			cardPtr = &cid
		}

		recType := strings.ToUpper(strings.TrimSpace(r.Type))
		partInd := strings.ToUpper(strings.TrimSpace(r.PartialIndicator))
		settleCcy := ledger.Currency(strings.ToUpper(strings.TrimSpace(r.SettlementCurrency)))
		if string(settleCcy) != input.SettlementCurrency {
			return nil, nil, nil, nil, nil, fmt.Errorf("%w: line %d settlement_currency %s != batch %s", ErrInvalidBatch, i+1, settleCcy, input.SettlementCurrency)
		}

		if recType == TypePresentment {
			if sAmt <= 0 {
				return nil, nil, nil, nil, nil, fmt.Errorf("%w: line %d presentment must be > 0", ErrInvalidBatch, i+1)
			}
			grossDr.Add(grossDr, big.NewInt(sAmt))
		} else {
			if sAmt >= 0 {
				return nil, nil, nil, nil, nil, fmt.Errorf("%w: line %d refund/reversal settlement must be < 0", ErrInvalidBatch, i+1)
			}
			grossCr.Add(grossCr, big.NewInt(-sAmt))
		}
		netIC.Add(netIC, big.NewInt(icAmt))
		netSettle.Add(netSettle, big.NewInt(sAmt+icAmt))

		hashBytes := hashRecordPayload(input.Network, r)
		parsed = append(parsed, parsedRecord{
			LineNumber:     i + 1,
			ClearingID:     strings.TrimSpace(r.ClearingID),
			Network:        input.Network,
			NetworkTxID:    strings.TrimSpace(r.NetworkTxID),
			ARN:            strings.TrimSpace(r.ARN),
			AuthCode:       strings.TrimSpace(r.AuthCode),
			CardID:         cardPtr,
			MerchantID:     strings.TrimSpace(r.MerchantID),
			MCC:            strings.TrimSpace(r.MCC),
			MerchantAmount: ledger.MinorUnits(mAmt),
			MerchantCcy:    ledger.Currency(strings.ToUpper(strings.TrimSpace(r.MerchantCurrency))),
			SettlementAmt:  ledger.MinorUnits(sAmt),
			SettlementCcy:  settleCcy,
			InterchangeFee: ledger.MinorUnits(icAmt),
			ClearingTS:     ts.UTC(),
			RecordType:     recType,
			PartialInd:     partInd,
			PayloadSHA256:  hashBytes,
		})
	}
	return parsed, grossDr, grossCr, netIC, netSettle, nil
}

func processSingleLine(ctx context.Context, pool *pgxpool.Pool, batchUUID, recordID uuid.UUID) error {
	return postgres.WithWorkerTx(ctx, pool, func(tx pgx.Tx) error {
		var (
			clearingID, network, networkTxID, arn, merchantID, mcc, recType, partInd string
			authCode                                                                 *string
			cardID                                                                   *uuid.UUID
			merchantAmt, settleAmt, icFee                                            ledger.MinorUnits
			merchantCcy, settleCcy                                                   ledger.Currency
			payloadHash                                                              []byte
			status                                                                   string
		)
		err := tx.QueryRow(ctx, `
			SELECT clearing_id, network, network_tx_id, arn, auth_code, card_id,
			       merchant_id, mcc, merchant_amount_minor, merchant_currency,
			       settlement_amount_minor, settlement_currency, interchange_fee_minor,
			       record_type, partial_indicator, payload_sha256, status
			FROM public.clearing_records
			WHERE id = $1
			FOR UPDATE
		`, recordID).Scan(
			&clearingID, &network, &networkTxID, &arn, &authCode, &cardID,
			&merchantID, &mcc, &merchantAmt, &merchantCcy,
			&settleAmt, &settleCcy, &icFee,
			&recType, &partInd, &payloadHash, &status,
		)
		if err != nil {
			return err
		}
		if status != RecordStatusStaged {
			return nil
		}

		// Serialize duplicate detection on both (network, clearing_id) AND (network, arn, record_type)
		// across concurrent workers before any table existence checks.
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "clr:"+network+":"+clearingID); err != nil {
			return err
		}
		if arn != "" {
			if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "arn:"+network+":"+arn+":"+recType); err != nil {
				return err
			}
		}

		lineNetWire := settleAmt + icFee

		// Pass 0a: Exact clearing_id duplicate or payload conflict.
		var priorHash []byte
		err = tx.QueryRow(ctx, `
			SELECT payload_sha256
			FROM public.clearing_records
			WHERE network = $1 AND clearing_id = $2 AND id <> $3
			  AND status IN ('POSTED', 'SUSPENDED')
			ORDER BY processed_at ASC
			LIMIT 1
		`, network, clearingID, recordID).Scan(&priorHash)
		if err == nil {
			if !bytes.Equal(priorHash, payloadHash) {
				if _, err := tx.Exec(ctx, `UPDATE public.clearing_records SET status = 'QUARANTINED', processed_at = now() WHERE id = $1`, recordID); err != nil {
					return err
				}
				if err := addBatchExcludedNet(ctx, tx, batchUUID, lineNetWire); err != nil {
					return err
				}
				return insertBreak(ctx, tx, &recordID, nil, nil, BreakDuplicatePresentment, "CRITICAL", "OPEN", settleCcy, settleAmt, map[string]any{
					"reason":      "same_clearing_id_different_payload",
					"clearing_id": clearingID,
				})
			}
			if _, err := tx.Exec(ctx, `UPDATE public.clearing_records SET status = 'DUPLICATE_IGNORED', processed_at = now() WHERE id = $1`, recordID); err != nil {
				return err
			}
			return addBatchExcludedNet(ctx, tx, batchUUID, lineNetWire)
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}

		// Pass 0b: Separately evidenced duplicate presentment sharing (network, arn, 'PRESENTMENT').
		if recType == TypePresentment && arn != "" {
			var dupExists bool
			if err := tx.QueryRow(ctx, `
				SELECT EXISTS (
					SELECT 1 FROM public.clearing_records
					WHERE network = $1 AND arn = $2 AND record_type = 'PRESENTMENT'
					  AND clearing_id <> $3 AND status IN ('POSTED', 'SUSPENDED')
				)
			`, network, arn, clearingID).Scan(&dupExists); err != nil {
				return err
			}
			if dupExists {
				return handleDuplicateNetworkCharge(ctx, tx, batchUUID, recordID, clearingID, network, arn, nil, settleCcy, settleAmt, icFee, lineNetWire)
			}
		}

		// Pass 4a: Refunds / Reversals.
		if recType == TypeRefund || recType == TypeReversal {
			return handleRefundLine(ctx, tx, batchUUID, recordID, clearingID, network, cardID, settleCcy, -settleAmt, icFee, lineNetWire)
		}

		// Pass 1-3: Presentment matching against card_authorizations.
		authID, found, err := findMatchingAuthorization(ctx, tx, network, networkTxID, cardID, authCode)
		if err != nil {
			return err
		}
		if !found {
			return handleUnmatchedForcedPost(ctx, tx, batchUUID, recordID, clearingID, network, cardID, settleCcy, settleAmt, icFee, lineNetWire)
		}

		return handleMatchedPresentment(
			ctx, tx, batchUUID, recordID, authID, clearingID, network, arn, mcc,
			merchantAmt, merchantCcy, settleAmt, settleCcy, icFee, partInd, lineNetWire,
		)
	})
}

func handleDuplicateNetworkCharge(
	ctx context.Context, tx pgx.Tx, batchUUID, recordID uuid.UUID,
	clearingID, network, arn string, authID *uuid.UUID,
	ccy ledger.Currency, amt, icFee, lineNetWire ledger.MinorUnits,
) error {
	disputeAcc, err := ledger.GetAccountByCode(ctx, tx, ledger.CodeDisputeReceivable(network, ccy))
	if err != nil {
		return err
	}
	payableAcc, err := ledger.GetAccountByCode(ctx, tx, ledger.CodeCardSettlementPayable(network, ccy))
	if err != nil {
		return err
	}
	icRevAcc, err := ledger.GetAccountByCode(ctx, tx, ledger.CodeInterchangeRevenue(ccy))
	if err != nil {
		return err
	}

	legs := []ledger.Leg{
		{AccountID: disputeAcc.ID, Currency: ccy, Direction: ledger.Debit, Amount: amt},
		{AccountID: payableAcc.ID, Currency: ccy, Direction: ledger.Credit, Amount: amt},
	}
	legs = appendInterchangeLegs(legs, payableAcc.ID, icRevAcc.ID, ccy, icFee)

	posted, err := ledger.PostTransaction(ctx, tx, ledger.PostingRequest{
		TransactionType: "DUPLICATE_PRESENTMENT_DISPUTE",
		ReferenceType:   "clearing_record",
		ReferenceID:     clearingID,
		Legs:            legs,
	})
	if err != nil {
		return err
	}

	if _, err := tx.Exec(ctx, `
		UPDATE public.clearing_records
		SET status = 'POSTED', matched_authorization_id = $2, ledger_transaction_id = $3, processed_at = now()
		WHERE id = $1
	`, recordID, authID, posted.ID); err != nil {
		return err
	}
	if err := addBatchPostedNet(ctx, tx, batchUUID, lineNetWire); err != nil {
		return err
	}
	return insertBreak(ctx, tx, &recordID, nil, authID, BreakDuplicatePresentment, "HIGH", "OPEN", ccy, amt, map[string]any{
		"clearing_id": clearingID,
		"arn":         arn,
		"network":     network,
		"note":        "Booked to DISPUTE_RECEIVABLE; customer not double-debited",
	})
}

func handleRefundLine(
	ctx context.Context, tx pgx.Tx, batchUUID, recordID uuid.UUID,
	clearingID, network string, cardID *uuid.UUID,
	ccy ledger.Currency, refundAmt, icFee, lineNetWire ledger.MinorUnits,
) error {
	payableAcc, err := ledger.GetAccountByCode(ctx, tx, ledger.CodeCardSettlementPayable(network, ccy))
	if err != nil {
		return err
	}
	icRevAcc, err := ledger.GetAccountByCode(ctx, tx, ledger.CodeInterchangeRevenue(ccy))
	if err != nil {
		return err
	}

	var creditAccountID uuid.UUID
	var orgIDPtr *uuid.UUID
	if cardID != nil {
		var orgID uuid.UUID
		if err := tx.QueryRow(ctx, `SELECT organization_id FROM public.cards WHERE id = $1`, *cardID).Scan(&orgID); err == nil {
			orgIDPtr = &orgID
			if custAcc, err := ledger.GetAccountByCode(ctx, tx, ledger.CodeCustOperating(orgID, ccy)); err == nil {
				creditAccountID = custAcc.ID
			}
		}
	}

	unattributed := false
	if creditAccountID == uuid.Nil {
		unattributed = true
		suspAcc, err := ledger.GetAccountByCode(ctx, tx, ledger.CodeReconSuspense(ccy))
		if err != nil {
			return err
		}
		creditAccountID = suspAcc.ID
	}

	legs := []ledger.Leg{
		{AccountID: payableAcc.ID, Currency: ccy, Direction: ledger.Debit, Amount: refundAmt},
		{AccountID: creditAccountID, Currency: ccy, Direction: ledger.Credit, Amount: refundAmt},
	}
	legs = appendInterchangeLegs(legs, payableAcc.ID, icRevAcc.ID, ccy, icFee)

	posted, err := ledger.PostTransaction(ctx, tx, ledger.PostingRequest{
		TransactionType: "CARD_REFUND",
		ReferenceType:   "clearing_record",
		ReferenceID:     clearingID,
		Legs:            legs,
	})
	if err != nil {
		return err
	}

	recStatus := RecordStatusPosted
	var suspItemID *uuid.UUID
	if unattributed {
		recStatus = RecordStatusSuspended
		sid, _ := uuid.NewV7()
		suspItemID = &sid
		if _, err := tx.Exec(ctx, `
			INSERT INTO public.suspense_items (
				id, clearing_record_id, currency, break_code, direction,
				original_amount_minor, remaining_amount_minor, status, organization_id, card_id
			)
			VALUES ($1, $2, $3, $4, 'CREDIT', $5, $5, 'OPEN', $6, $7)
		`, sid, suspenseRecordKey(network, clearingID), string(ccy), BreakUnmatchedForcedPost, int64(refundAmt), orgIDPtr, cardID); err != nil {
			return err
		}
	}

	if _, err := tx.Exec(ctx, `
		UPDATE public.clearing_records
		SET status = $2, ledger_transaction_id = $3, processed_at = now()
		WHERE id = $1
	`, recordID, recStatus, posted.ID); err != nil {
		return err
	}
	if err := addBatchPostedNet(ctx, tx, batchUUID, lineNetWire); err != nil {
		return err
	}
	if unattributed {
		return insertBreak(ctx, tx, &recordID, suspItemID, nil, BreakUnmatchedForcedPost, "HIGH", "OPEN", ccy, -refundAmt, map[string]any{
			"clearing_id": clearingID,
			"reason":      "Unattributed refund credited to RECON_SUSPENSE",
		})
	}
	return nil
}

func handleUnmatchedForcedPost(
	ctx context.Context, tx pgx.Tx, batchUUID, recordID uuid.UUID,
	clearingID, network string, cardID *uuid.UUID,
	ccy ledger.Currency, amt, icFee, lineNetWire ledger.MinorUnits,
) error {
	suspAcc, err := ledger.GetAccountByCode(ctx, tx, ledger.CodeReconSuspense(ccy))
	if err != nil {
		return err
	}
	payableAcc, err := ledger.GetAccountByCode(ctx, tx, ledger.CodeCardSettlementPayable(network, ccy))
	if err != nil {
		return err
	}
	icRevAcc, err := ledger.GetAccountByCode(ctx, tx, ledger.CodeInterchangeRevenue(ccy))
	if err != nil {
		return err
	}

	var orgID *uuid.UUID
	if cardID != nil {
		var oid uuid.UUID
		if err := tx.QueryRow(ctx, `SELECT organization_id FROM public.cards WHERE id = $1`, *cardID).Scan(&oid); err == nil {
			orgID = &oid
		}
	}

	legs := []ledger.Leg{
		{AccountID: suspAcc.ID, Currency: ccy, Direction: ledger.Debit, Amount: amt},
		{AccountID: payableAcc.ID, Currency: ccy, Direction: ledger.Credit, Amount: amt},
	}
	legs = appendInterchangeLegs(legs, payableAcc.ID, icRevAcc.ID, ccy, icFee)

	posted, err := ledger.PostTransaction(ctx, tx, ledger.PostingRequest{
		TransactionType: "CLEARING_UNMATCHED_SUSPENSE",
		ReferenceType:   "clearing_record",
		ReferenceID:     clearingID,
		Legs:            legs,
	})
	if err != nil {
		return err
	}

	suspItemID, _ := uuid.NewV7()
	if _, err := tx.Exec(ctx, `
		INSERT INTO public.suspense_items (
			id, clearing_record_id, currency, break_code, direction,
			original_amount_minor, remaining_amount_minor, status, organization_id, card_id
		)
		VALUES ($1, $2, $3, $4, 'DEBIT', $5, $5, 'OPEN', $6, $7)
	`, suspItemID, suspenseRecordKey(network, clearingID), string(ccy), BreakUnmatchedForcedPost, int64(amt), orgID, cardID); err != nil {
		return err
	}

	if _, err := tx.Exec(ctx, `
		UPDATE public.clearing_records
		SET status = 'SUSPENDED', ledger_transaction_id = $2, processed_at = now()
		WHERE id = $1
	`, recordID, posted.ID); err != nil {
		return err
	}
	if err := addBatchPostedNet(ctx, tx, batchUUID, lineNetWire); err != nil {
		return err
	}
	return insertBreak(ctx, tx, &recordID, &suspItemID, nil, BreakUnmatchedForcedPost, "HIGH", "OPEN", ccy, amt, map[string]any{
		"clearing_id": clearingID,
		"reason":      "No matching card_authorization found",
	})
}

func handleMatchedPresentment(
	ctx context.Context, tx pgx.Tx, batchUUID, recordID, authID uuid.UUID,
	clearingID, network, arn, mcc string,
	merchantAmt ledger.MinorUnits, merchantCcy ledger.Currency,
	settleAmt ledger.MinorUnits, settleCcy ledger.Currency,
	icFee ledger.MinorUnits, partInd string, lineNetWire ledger.MinorUnits,
) error {
	// Unlocked peek for global lock order (windows -> auth -> accounts).
	var orgID, cardID uuid.UUID
	var peekFundingCcy *string
	var limitCcyStr string
	var dailyStart, monthlyStart *time.Time
	if err := tx.QueryRow(ctx, `
		SELECT ca.organization_id, ca.card_id, ca.funding_currency, c.limit_currency, ca.daily_window_start, ca.monthly_window_start
		FROM public.card_authorizations ca
		JOIN public.cards c ON c.id = ca.card_id
		WHERE ca.id = $1
	`, authID).Scan(&orgID, &cardID, &peekFundingCcy, &limitCcyStr, &dailyStart, &monthlyStart); err != nil {
		return err
	}
	limitCcy := ledger.Currency(strings.TrimSpace(limitCcyStr))

	// Level 2: Lock spend windows FIRST (before any account row operations!).
	if dailyStart != nil && monthlyStart != nil {
		wRows, err := tx.Query(ctx, `
			SELECT window_type
			FROM public.card_spend_windows
			WHERE card_id = $1
			  AND ((window_type = 'DAILY' AND window_start = $2) OR (window_type = 'MONTHLY' AND window_start = $3))
			ORDER BY card_id ASC, window_type ASC, window_start ASC
			FOR UPDATE
		`, cardID, *dailyStart, *monthlyStart)
		if err != nil {
			return err
		}
		wRows.Close()
	}

	// Level 3: Lock authorization row.
	var (
		authStatus, authMerchCcyStr string
		authFundingID               *uuid.UUID
		authMerchAmt, authAmt, remHold, volBuf, capMerch, allocCust, allocBridge, allocSpread, allocRound, remLimit ledger.MinorUnits
		fxQuoteID                   *uuid.UUID
		midScaled, custScaled       int64
		spreadBps                   int
	)
	err := tx.QueryRow(ctx, `
		SELECT status, funding_account_id, merchant_currency,
		       merchant_amount_minor, authorized_amount_minor, remaining_hold_amount_minor,
		       volatility_buffer_minor, captured_merchant_amount_minor,
		       allocated_customer_minor, allocated_bridge_minor,
		       allocated_spread_minor, allocated_rounding_minor,
		       remaining_limit_amount_minor, fx_quote_id,
		       mid_rate_scaled, customer_rate_scaled, spread_bps
		FROM public.card_authorizations
		WHERE id = $1
		FOR UPDATE
	`, authID).Scan(
		&authStatus, &authFundingID, &authMerchCcyStr,
		&authMerchAmt, &authAmt, &remHold,
		&volBuf, &capMerch,
		&allocCust, &allocBridge,
		&allocSpread, &allocRound,
		&remLimit, &fxQuoteID,
		&midScaled, &custScaled, &spreadBps,
	)
	if err != nil {
		return err
	}

	// Already fully captured or force-posted -> do NOT double-debit customer; book duplicate charge to DISPUTE_RECEIVABLE.
	if authStatus == authorization.StatusCaptured || authStatus == authorization.StatusForcedPost {
		return handleDuplicateNetworkCharge(ctx, tx, batchUUID, recordID, clearingID, network, arn, &authID, settleCcy, settleAmt, icFee, lineNetWire)
	}

	targetCcy := settleCcy
	if peekFundingCcy != nil && strings.TrimSpace(*peekFundingCcy) != "" {
		targetCcy = ledger.Currency(strings.TrimSpace(*peekFundingCcy))
	}

	// Ensure customer operating & overdraft receivable exist (after windows + auth locks, before Level 4 LockAccounts).
	custAcc, err := ledger.EnsureAccountIdempotently(ctx, tx, ledger.CreateAccountRequest{
		Code:                     ledger.CodeCustOperating(orgID, targetCcy),
		OrganizationID:           &orgID,
		Category:                 ledger.CategoryLiability,
		Currency:                 targetCcy,
		EnforceNonNegativePosted: true,
	})
	if err != nil {
		return err
	}
	if authFundingID != nil {
		custAcc.ID = *authFundingID
	}
	overdraftAcc, err := ledger.EnsureAccountIdempotently(ctx, tx, ledger.CreateAccountRequest{
		Code:           ledger.CodeCustOverdraftReceivable(orgID, targetCcy),
		OrganizationID: &orgID,
		Category:       ledger.CategoryAsset,
		Currency:       targetCcy,
	})
	if err != nil {
		return err
	}

	payableSettleAcc, err := ledger.GetAccountByCode(ctx, tx, ledger.CodeCardSettlementPayable(network, settleCcy))
	if err != nil {
		return err
	}
	icRevAcc, err := ledger.GetAccountByCode(ctx, tx, ledger.CodeInterchangeRevenue(settleCcy))
	if err != nil {
		return err
	}
	fboTargetAcc, err := ledger.GetAccountByCode(ctx, tx, ledger.CodeFBOCash(targetCcy))
	if err != nil {
		return err
	}
	issuerCashAcc, err := ledger.GetAccountByCode(ctx, tx, ledger.CodeIssuerOperatingCash(targetCcy))
	if err != nil {
		return err
	}
	suspSettleAcc, err := ledger.GetAccountByCode(ctx, tx, ledger.CodeReconSuspense(settleCcy))
	if err != nil {
		return err
	}
	spreadAcc, err := ledger.GetAccountByCode(ctx, tx, ledger.CodeFXSpreadRevenue(targetCcy))
	if err != nil {
		return err
	}
	roundAcc, err := ledger.GetAccountByCode(ctx, tx, ledger.CodeFXRoundingPnL(targetCcy))
	if err != nil {
		return err
	}
	gainAcc, err := ledger.GetAccountByCode(ctx, tx, ledger.CodeFXExecutionGain(targetCcy))
	if err != nil {
		return err
	}
	lossAcc, err := ledger.GetAccountByCode(ctx, tx, ledger.CodeFXExecutionLoss(targetCcy))
	if err != nil {
		return err
	}
	bridgeTargetAcc, err := ledger.GetAccountByCode(ctx, tx, ledger.CodeFXBridge(targetCcy))
	if err != nil {
		return err
	}
	bridgeSettleAcc, err := ledger.GetAccountByCode(ctx, tx, ledger.CodeFXBridge(settleCcy))
	if err != nil {
		return err
	}

	// Level 4: Lock ALL potentially involved accounts in canonical global order.
	lockSet := []uuid.UUID{
		custAcc.ID, overdraftAcc.ID, payableSettleAcc.ID, icRevAcc.ID,
		fboTargetAcc.ID, issuerCashAcc.ID, suspSettleAcc.ID,
		spreadAcc.ID, roundAcc.ID, gainAcc.ID, lossAcc.ID,
		bridgeTargetAcc.ID, bridgeSettleAcc.ID,
	}
	if _, err := ledger.LockAccounts(ctx, tx, lockSet); err != nil {
		return err
	}

	custSnap, err := ledger.GetAccountBalance(ctx, tx, custAcc.ID)
	if err != nil {
		return err
	}

	// Branch A: Late presentment against an EXPIRED / REVERSED / DECLINED hold -> FORCED_POST.
	if authStatus == authorization.StatusExpired || authStatus == authorization.StatusReversed || authStatus == authorization.StatusDeclined {
		custDebit := settleAmt
		if targetCcy != settleCcy {
			q, qErr := fx.GetQuote(ctx, tx, settleCcy, targetCcy)
			if qErr != nil {
				return qErr
			}
			custDebit, err = fx.ConvertCeil(settleAmt, q.CustomerRateScaled, settleCcy, targetCcy)
			if err != nil {
				return err
			}
		}

		maxOp := maxDebitableFromOperating(custSnap, 0)
		var legs []ledger.Leg
		legs, shortfall := appendCustomerSplitLegs(legs, custAcc.ID, overdraftAcc.ID, fboTargetAcc.ID, issuerCashAcc.ID, targetCcy, maxOp, custDebit)
		if targetCcy == settleCcy {
			legs = append(legs, ledger.Leg{AccountID: payableSettleAcc.ID, Currency: settleCcy, Direction: ledger.Credit, Amount: settleAmt})
		} else {
			legs = append(legs,
				ledger.Leg{AccountID: bridgeTargetAcc.ID, Currency: targetCcy, Direction: ledger.Credit, Amount: custDebit},
				ledger.Leg{AccountID: bridgeSettleAcc.ID, Currency: settleCcy, Direction: ledger.Debit, Amount: settleAmt},
				ledger.Leg{AccountID: payableSettleAcc.ID, Currency: settleCcy, Direction: ledger.Credit, Amount: settleAmt},
			)
		}
		legs = appendInterchangeLegs(legs, payableSettleAcc.ID, icRevAcc.ID, settleCcy, icFee)

		posted, err := ledger.PostTransaction(ctx, tx, ledger.PostingRequest{
			TransactionType: "CARD_FORCED_POST",
			ReferenceType:   "clearing_record",
			ReferenceID:     clearingID,
			Legs:            legs,
		})
		if err != nil {
			return err
		}

		if _, err := tx.Exec(ctx, `
			UPDATE public.card_authorizations
			SET status = 'FORCED_POST',
			    funding_account_id = COALESCE(funding_account_id, $3),
			    funding_currency = COALESCE(funding_currency, $4),
			    captured_merchant_amount_minor = captured_merchant_amount_minor + $2,
			    version = version + 1, updated_at = now()
			WHERE id = $1
		`, authID, int64(merchantAmt), custAcc.ID, string(targetCcy)); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE public.clearing_records
			SET status = 'POSTED', matched_authorization_id = $2, ledger_transaction_id = $3, processed_at = now()
			WHERE id = $1
		`, recordID, authID, posted.ID); err != nil {
			return err
		}
		if err := addBatchPostedNet(ctx, tx, batchUUID, lineNetWire); err != nil {
			return err
		}

		sev, brkStatus := "MEDIUM", "RESOLVED_AUTO"
		if shortfall > 0 {
			sev, brkStatus = "HIGH", "OPEN"
		}
		return insertBreak(ctx, tx, &recordID, nil, &authID, BreakExpiredAuthCleared, sev, brkStatus, targetCcy, shortfall, map[string]any{
			"clearing_id": clearingID,
			"shortfall":   shortfall,
		})
	}

	// Branch B: Strictly AUTHORIZED or PARTIALLY_CAPTURED.
	if authStatus != authorization.StatusAuthorized && authStatus != authorization.StatusPartiallyCaptured {
		return fmt.Errorf("unexpected authorization status %s in active-hold clearing", authStatus)
	}

	authMerchCcy := ledger.Currency(strings.TrimSpace(authMerchCcyStr))
	// Validate clearing merchant currency matches the authorization's merchant currency (or settlement currency when domestic).
	if merchantCcy != authMerchCcy {
		return parkLineInFXSuspense(
			ctx, tx, batchUUID, recordID, authID, custAcc.ID, suspSettleAcc.ID, payableSettleAcc.ID, icRevAcc.ID,
			clearingID, network, merchantCcy, merchantAmt, targetCcy, limitCcy, settleCcy, settleAmt, icFee, lineNetWire, orgID, cardID, partInd,
			remHold, volBuf, capMerch, allocCust, allocBridge, allocSpread, allocRound, remLimit,
			settleAmt, map[string]any{"reason": "merchant_currency_mismatch", "auth_ccy": authMerchCcy, "clearing_ccy": merchantCcy},
		)
	}

	var legs []ledger.Leg
	var releaseHold ledger.MinorUnits
	var newStatus string
	var newAllocCust, newAllocBridge, newAllocSpread, newAllocRound ledger.MinorUnits
	newCapMerch := capMerch + merchantAmt

	if authMerchCcy != targetCcy {
		q := fx.QuoteSnapshot{
			QuoteID:            fxQuoteID,
			MerchantCurrency:   authMerchCcy,
			FundingCurrency:    targetCcy,
			MidRateScaled:      midScaled,
			CustomerRateScaled: custScaled,
			SpreadBps:          spreadBps,
		}
		totalAlloc, err := fx.AllocateCumulativeCapture(q, capMerch, merchantAmt, allocCust, allocBridge, allocSpread, allocRound)
		if err != nil {
			return err
		}

		// Verify FX execution drift against the presented merchant amount first.
		var fxDrift ledger.MinorUnits
		if settleCcy == targetCcy {
			fxDrift = settleAmt - totalAlloc.DeltaBridge
			if exceedsBpsTolerance(fxDrift, totalAlloc.DeltaBridge, fxDriftToleranceBps) {
				return parkLineInFXSuspense(
					ctx, tx, batchUUID, recordID, authID, custAcc.ID, suspSettleAcc.ID, payableSettleAcc.ID, icRevAcc.ID,
					clearingID, network, merchantCcy, merchantAmt, targetCcy, limitCcy, settleCcy, settleAmt, icFee, lineNetWire, orgID, cardID, partInd,
					remHold, volBuf, capMerch, allocCust, allocBridge, allocSpread, allocRound, remLimit,
					fxDrift, map[string]any{"clearing_id": clearingID, "drift": fxDrift, "baseline": totalAlloc.DeltaBridge},
				)
			}
		} else if settleCcy == merchantCcy {
			if exceedsBpsTolerance(settleAmt-merchantAmt, merchantAmt, fxDriftToleranceBps) {
				return parkLineInFXSuspense(
					ctx, tx, batchUUID, recordID, authID, custAcc.ID, suspSettleAcc.ID, payableSettleAcc.ID, icRevAcc.ID,
					clearingID, network, merchantCcy, merchantAmt, targetCcy, limitCcy, settleCcy, settleAmt, icFee, lineNetWire, orgID, cardID, partInd,
					remHold, volBuf, capMerch, allocCust, allocBridge, allocSpread, allocRound, remLimit,
					settleAmt-merchantAmt, map[string]any{"clearing_id": clearingID, "reason": "settlement_vs_merchant_mismatch"},
				)
			}
		} else {
			return parkLineInFXSuspense(
				ctx, tx, batchUUID, recordID, authID, custAcc.ID, suspSettleAcc.ID, payableSettleAcc.ID, icRevAcc.ID,
				clearingID, network, merchantCcy, merchantAmt, targetCcy, limitCcy, settleCcy, settleAmt, icFee, lineNetWire, orgID, cardID, partInd,
				remHold, volBuf, capMerch, allocCust, allocBridge, allocSpread, allocRound, remLimit,
				settleAmt, map[string]any{"reason": "unexpected_settlement_currency", "settle_ccy": settleCcy},
			)
		}

		// Enforce authorization amount / tip-tolerance check on FX captures identically to domestic.
		overMerch := newCapMerch - authMerchAmt
		if overMerch > 0 {
			isWithinTip := tipEligibleMCCs[mcc] && (int64(overMerch)*4 <= int64(authMerchAmt) || int64(totalAlloc.CumulativeCustomer) <= int64(authAmt)+maxTipOverCapture)
			releaseHold = remHold
			newStatus = authorization.StatusCaptured
			maxOp := maxDebitableFromOperating(custSnap, releaseHold)

			if isWithinTip {
				newAllocCust = totalAlloc.CumulativeCustomer
				newAllocBridge = totalAlloc.CumulativeBridge
				newAllocSpread = totalAlloc.CumulativeSpread
				newAllocRound = totalAlloc.CumulativeRounding
				if settleCcy == targetCcy {
					legs, _ = appendCustomerSplitLegs(legs, custAcc.ID, overdraftAcc.ID, fboTargetAcc.ID, issuerCashAcc.ID, targetCcy, maxOp, totalAlloc.DeltaCustomer)
					legs = append(legs, ledger.Leg{AccountID: payableSettleAcc.ID, Currency: settleCcy, Direction: ledger.Credit, Amount: settleAmt})
					legs = appendFXSpreadAndDriftLegs(legs, spreadAcc.ID, roundAcc.ID, lossAcc.ID, gainAcc.ID, targetCcy, totalAlloc.DeltaSpread, totalAlloc.DeltaRounding, fxDrift)
				} else {
					legs, _ = appendCustomerSplitLegs(legs, custAcc.ID, overdraftAcc.ID, fboTargetAcc.ID, issuerCashAcc.ID, targetCcy, maxOp, totalAlloc.DeltaCustomer)
					legs = append(legs, ledger.Leg{AccountID: bridgeTargetAcc.ID, Currency: targetCcy, Direction: ledger.Credit, Amount: totalAlloc.DeltaBridge})
					legs = appendFXSpreadAndDriftLegs(legs, spreadAcc.ID, roundAcc.ID, lossAcc.ID, gainAcc.ID, targetCcy, totalAlloc.DeltaSpread, totalAlloc.DeltaRounding, 0)
					legs = append(legs,
						ledger.Leg{AccountID: bridgeSettleAcc.ID, Currency: settleCcy, Direction: ledger.Debit, Amount: settleAmt},
						ledger.Leg{AccountID: payableSettleAcc.ID, Currency: settleCcy, Direction: ledger.Credit, Amount: settleAmt},
					)
				}
				if err := insertBreak(ctx, tx, &recordID, nil, &authID, BreakOverCaptureTip, "INFO", "RESOLVED_AUTO", authMerchCcy, overMerch, map[string]any{
					"clearing_id": clearingID, "tip_merchant_delta": overMerch,
				}); err != nil {
					return err
				}
			} else {
				// Non-tip FX over-capture: charge customer only up to remaining authorized merchant amount;
				// park unauthorized excess in RECON_SUSPENSE with an OPEN break.
				permittedMerch := authMerchAmt - capMerch
				if permittedMerch < 0 {
					permittedMerch = 0
				}
				permAlloc := fx.CaptureAllocation{
					CumulativeCustomer: allocCust,
					CumulativeBridge:   allocBridge,
					CumulativeSpread:   allocSpread,
					CumulativeRounding: allocRound,
				}
				if permittedMerch > 0 {
					permAlloc, err = fx.AllocateCumulativeCapture(q, capMerch, permittedMerch, allocCust, allocBridge, allocSpread, allocRound)
					if err != nil {
						return err
					}
				}
				newAllocCust = permAlloc.CumulativeCustomer
				newAllocBridge = permAlloc.CumulativeBridge
				newAllocSpread = permAlloc.CumulativeSpread
				newAllocRound = permAlloc.CumulativeRounding

				var excessSettle ledger.MinorUnits
				if settleCcy == targetCcy {
					if permAlloc.DeltaCustomer > 0 {
						legs, _ = appendCustomerSplitLegs(legs, custAcc.ID, overdraftAcc.ID, fboTargetAcc.ID, issuerCashAcc.ID, targetCcy, maxOp, permAlloc.DeltaCustomer)
						legs = appendFXSpreadAndDriftLegs(legs, spreadAcc.ID, roundAcc.ID, lossAcc.ID, gainAcc.ID, targetCcy, permAlloc.DeltaSpread, permAlloc.DeltaRounding, 0)
					}
					if settleAmt > permAlloc.DeltaBridge {
						excessSettle = settleAmt - permAlloc.DeltaBridge
						legs = append(legs, ledger.Leg{AccountID: suspSettleAcc.ID, Currency: settleCcy, Direction: ledger.Debit, Amount: excessSettle})
					} else if permAlloc.DeltaBridge > settleAmt {
						legs = append(legs, ledger.Leg{AccountID: gainAcc.ID, Currency: targetCcy, Direction: ledger.Credit, Amount: permAlloc.DeltaBridge - settleAmt})
					}
					legs = append(legs, ledger.Leg{AccountID: payableSettleAcc.ID, Currency: settleCcy, Direction: ledger.Credit, Amount: settleAmt})
				} else {
					permittedSettle := permittedMerch
					if settleAmt < permittedSettle {
						permittedSettle = settleAmt
					}
					if permAlloc.DeltaCustomer > 0 {
						legs, _ = appendCustomerSplitLegs(legs, custAcc.ID, overdraftAcc.ID, fboTargetAcc.ID, issuerCashAcc.ID, targetCcy, maxOp, permAlloc.DeltaCustomer)
						legs = append(legs, ledger.Leg{AccountID: bridgeTargetAcc.ID, Currency: targetCcy, Direction: ledger.Credit, Amount: permAlloc.DeltaBridge})
						legs = appendFXSpreadAndDriftLegs(legs, spreadAcc.ID, roundAcc.ID, lossAcc.ID, gainAcc.ID, targetCcy, permAlloc.DeltaSpread, permAlloc.DeltaRounding, 0)
						if permittedSettle > 0 {
							legs = append(legs, ledger.Leg{AccountID: bridgeSettleAcc.ID, Currency: settleCcy, Direction: ledger.Debit, Amount: permittedSettle})
						}
					}
					excessSettle = settleAmt - permittedSettle
					if excessSettle > 0 {
						legs = append(legs, ledger.Leg{AccountID: suspSettleAcc.ID, Currency: settleCcy, Direction: ledger.Debit, Amount: excessSettle})
					}
					legs = append(legs, ledger.Leg{AccountID: payableSettleAcc.ID, Currency: settleCcy, Direction: ledger.Credit, Amount: settleAmt})
				}

				if excessSettle > 0 {
					suspItemID, _ := uuid.NewV7()
					if _, err := tx.Exec(ctx, `
						INSERT INTO public.suspense_items (id, clearing_record_id, currency, break_code, direction, original_amount_minor, remaining_amount_minor, status, organization_id, card_id)
						VALUES ($1, $2, $3, $4, 'DEBIT', $5, $5, 'OPEN', $6, $7)
					`, suspItemID, suspenseRecordKey(network, clearingID), string(settleCcy), BreakOverCaptureTip, int64(excessSettle), &orgID, &cardID); err != nil {
						return err
					}
					if err := insertBreak(ctx, tx, &recordID, &suspItemID, &authID, BreakOverCaptureTip, "HIGH", "OPEN", settleCcy, excessSettle, map[string]any{
						"clearing_id": clearingID, "excess_settle": excessSettle, "excess_merchant": overMerch,
					}); err != nil {
						return err
					}
				}
			}
		} else {
			newAllocCust = totalAlloc.CumulativeCustomer
			newAllocBridge = totalAlloc.CumulativeBridge
			newAllocSpread = totalAlloc.CumulativeSpread
			newAllocRound = totalAlloc.CumulativeRounding

			if partInd == "FINAL" {
				releaseHold = remHold
				newStatus = authorization.StatusCaptured
			} else {
				baseRemaining := remHold - volBuf
				if baseRemaining < 0 {
					baseRemaining = 0
				}
				releaseHold = totalAlloc.DeltaCustomer
				if releaseHold > baseRemaining {
					releaseHold = baseRemaining
				}
				newStatus = authorization.StatusPartiallyCaptured
			}
			// Compute operating cap AFTER releaseHold so retained volatility buffer is never drained.
			maxOp := maxDebitableFromOperating(custSnap, releaseHold)
			legs, _ = appendCustomerSplitLegs(legs, custAcc.ID, overdraftAcc.ID, fboTargetAcc.ID, issuerCashAcc.ID, targetCcy, maxOp, totalAlloc.DeltaCustomer)
			if settleCcy == targetCcy {
				legs = append(legs, ledger.Leg{AccountID: payableSettleAcc.ID, Currency: settleCcy, Direction: ledger.Credit, Amount: settleAmt})
				legs = appendFXSpreadAndDriftLegs(legs, spreadAcc.ID, roundAcc.ID, lossAcc.ID, gainAcc.ID, targetCcy, totalAlloc.DeltaSpread, totalAlloc.DeltaRounding, fxDrift)
			} else {
				legs = append(legs, ledger.Leg{AccountID: bridgeTargetAcc.ID, Currency: targetCcy, Direction: ledger.Credit, Amount: totalAlloc.DeltaBridge})
				legs = appendFXSpreadAndDriftLegs(legs, spreadAcc.ID, roundAcc.ID, lossAcc.ID, gainAcc.ID, targetCcy, totalAlloc.DeltaSpread, totalAlloc.DeltaRounding, 0)
				legs = append(legs,
					ledger.Leg{AccountID: bridgeSettleAcc.ID, Currency: settleCcy, Direction: ledger.Debit, Amount: settleAmt},
					ledger.Leg{AccountID: payableSettleAcc.ID, Currency: settleCcy, Direction: ledger.Credit, Amount: settleAmt},
				)
			}
		}
	} else {
		if settleCcy != targetCcy {
			return parkLineInFXSuspense(
				ctx, tx, batchUUID, recordID, authID, custAcc.ID, suspSettleAcc.ID, payableSettleAcc.ID, icRevAcc.ID,
				clearingID, network, merchantCcy, merchantAmt, targetCcy, limitCcy, settleCcy, settleAmt, icFee, lineNetWire, orgID, cardID, partInd,
				remHold, volBuf, capMerch, allocCust, allocBridge, allocSpread, allocRound, remLimit,
				settleAmt, map[string]any{"reason": "domestic_auth_foreign_settlement", "settle_ccy": settleCcy},
			)
		}
		if settleAmt > remHold {
			excess := settleAmt - remHold
			releaseHold = remHold
			newStatus = authorization.StatusCaptured
			isWithinTipPolicy := tipEligibleMCCs[mcc] && (int64(excess) <= int64(authAmt)/4 || int64(excess) <= maxTipOverCapture)
			maxOp := maxDebitableFromOperating(custSnap, releaseHold)
			if isWithinTipPolicy {
				legs, _ = appendCustomerSplitLegs(legs, custAcc.ID, overdraftAcc.ID, fboTargetAcc.ID, issuerCashAcc.ID, targetCcy, maxOp, settleAmt)
				legs = append(legs, ledger.Leg{AccountID: payableSettleAcc.ID, Currency: settleCcy, Direction: ledger.Credit, Amount: settleAmt})
				if err := insertBreak(ctx, tx, &recordID, nil, &authID, BreakOverCaptureTip, "INFO", "RESOLVED_AUTO", settleCcy, excess, map[string]any{
					"clearing_id": clearingID, "tip_delta": excess,
				}); err != nil {
					return err
				}
			} else {
				if remHold > 0 {
					legs, _ = appendCustomerSplitLegs(legs, custAcc.ID, overdraftAcc.ID, fboTargetAcc.ID, issuerCashAcc.ID, targetCcy, maxOp, remHold)
				}
				legs = append(legs,
					ledger.Leg{AccountID: suspSettleAcc.ID, Currency: settleCcy, Direction: ledger.Debit, Amount: excess},
					ledger.Leg{AccountID: payableSettleAcc.ID, Currency: settleCcy, Direction: ledger.Credit, Amount: settleAmt},
				)
				suspItemID, _ := uuid.NewV7()
				if _, err := tx.Exec(ctx, `
					INSERT INTO public.suspense_items (id, clearing_record_id, currency, break_code, direction, original_amount_minor, remaining_amount_minor, status, organization_id, card_id)
					VALUES ($1, $2, $3, $4, 'DEBIT', $5, $5, 'OPEN', $6, $7)
				`, suspItemID, suspenseRecordKey(network, clearingID), string(settleCcy), BreakOverCaptureTip, int64(excess), &orgID, &cardID); err != nil {
					return err
				}
				if err := insertBreak(ctx, tx, &recordID, &suspItemID, &authID, BreakOverCaptureTip, "HIGH", "OPEN", settleCcy, excess, map[string]any{
					"clearing_id": clearingID, "excess": excess,
				}); err != nil {
					return err
				}
			}
		} else {
			if partInd == "FINAL" {
				releaseHold = remHold
				newStatus = authorization.StatusCaptured
			} else {
				releaseHold = settleAmt
				newStatus = authorization.StatusPartiallyCaptured
			}
			maxOp := maxDebitableFromOperating(custSnap, releaseHold)
			legs, _ = appendCustomerSplitLegs(legs, custAcc.ID, overdraftAcc.ID, fboTargetAcc.ID, issuerCashAcc.ID, targetCcy, maxOp, settleAmt)
			legs = append(legs, ledger.Leg{AccountID: payableSettleAcc.ID, Currency: settleCcy, Direction: ledger.Credit, Amount: settleAmt})
		}
		newAllocCust = allocCust + settleAmt
	}

	legs = appendInterchangeLegs(legs, payableSettleAcc.ID, icRevAcc.ID, settleCcy, icFee)
	posted, err := ledger.PostTransaction(ctx, tx, ledger.PostingRequest{
		TransactionType: "CARD_CLEARING",
		ReferenceType:   "clearing_record",
		ReferenceID:     clearingID,
		Legs:            legs,
	})
	if err != nil {
		return err
	}

	newRemLimit, err := releaseSpendLimitOnClearing(
		ctx, tx, cardID, dailyStart, monthlyStart,
		merchantCcy, limitCcy, merchantAmt, authMerchAmt, newCapMerch, remLimit, partInd,
	)
	if err != nil {
		return err
	}

	if err := releaseHoldOnClearing(
		ctx, tx, authID, custAcc.ID, releaseHold, newStatus, newRemLimit,
		newCapMerch, newAllocCust, newAllocBridge, newAllocSpread, newAllocRound,
		remHold-releaseHold,
	); err != nil {
		return err
	}

	if _, err := tx.Exec(ctx, `
		UPDATE public.clearing_records
		SET status = 'POSTED', matched_authorization_id = $2, ledger_transaction_id = $3, processed_at = now()
		WHERE id = $1
	`, recordID, authID, posted.ID); err != nil {
		return err
	}
	return addBatchPostedNet(ctx, tx, batchUUID, lineNetWire)
}

func parkLineInFXSuspense(
	ctx context.Context, tx pgx.Tx, batchUUID, recordID, authID, custAccID, suspAccID, payableAccID, icRevAccID uuid.UUID,
	clearingID, network string, merchantCcy ledger.Currency, merchantAmt ledger.MinorUnits, targetCcy, limitCcy, settleCcy ledger.Currency,
	settleAmt, icFee, lineNetWire ledger.MinorUnits,
	orgID, cardID uuid.UUID, partInd string,
	remHold, volBuf, capMerch, allocCust, allocBridge, allocSpread, allocRound, remLimit ledger.MinorUnits,
	variance ledger.MinorUnits, details map[string]any,
) error {
	legs := []ledger.Leg{
		{AccountID: suspAccID, Currency: settleCcy, Direction: ledger.Debit, Amount: settleAmt},
		{AccountID: payableAccID, Currency: settleCcy, Direction: ledger.Credit, Amount: settleAmt},
	}
	legs = appendInterchangeLegs(legs, payableAccID, icRevAccID, settleCcy, icFee)
	posted, err := ledger.PostTransaction(ctx, tx, ledger.PostingRequest{
		TransactionType: "CLEARING_FX_SUSPENSE", ReferenceType: "clearing_record", ReferenceID: clearingID, Legs: legs,
	})
	if err != nil {
		return err
	}

	var releaseHold, newRemLimit ledger.MinorUnits
	newStatus := authorization.StatusCaptured
	if partInd == "FINAL" {
		releaseHold = remHold
		newRemLimit = 0
	} else {
		// Preserve remaining backing for unpresented partial captures; release hold strictly in funding_currency.
		baseRemaining := remHold - volBuf
		if baseRemaining < 0 {
			baseRemaining = 0
		}
		if settleCcy == targetCcy {
			releaseHold = settleAmt
		} else if merchantCcy == targetCcy {
			releaseHold = merchantAmt
		} else if q, qErr := fx.GetQuote(ctx, tx, merchantCcy, targetCcy); qErr == nil {
			if fundEquiv, cErr := fx.ConvertCeil(merchantAmt, q.CustomerRateScaled, merchantCcy, targetCcy); cErr == nil {
				releaseHold = fundEquiv
			}
		}
		if releaseHold > baseRemaining {
			releaseHold = baseRemaining
		}

		var limDelta ledger.MinorUnits
		if merchantCcy == limitCcy {
			limDelta = merchantAmt
		} else if q, qErr := fx.GetQuote(ctx, tx, merchantCcy, limitCcy); qErr == nil {
			if conv, cErr := fx.ConvertCeil(merchantAmt, q.MidRateScaled, merchantCcy, limitCcy); cErr == nil {
				limDelta = conv
			}
		}
		if remLimit > limDelta {
			newRemLimit = remLimit - limDelta
		}
		newStatus = authorization.StatusPartiallyCaptured
	}

	if err := releaseHoldOnClearing(
		ctx, tx, authID, custAccID, releaseHold, newStatus, newRemLimit,
		capMerch, allocCust, allocBridge, allocSpread, allocRound, remHold-releaseHold,
	); err != nil {
		return err
	}

	suspItemID, _ := uuid.NewV7()
	if _, err := tx.Exec(ctx, `
		INSERT INTO public.suspense_items (id, clearing_record_id, currency, break_code, direction, original_amount_minor, remaining_amount_minor, status, organization_id, card_id)
		VALUES ($1, $2, $3, $4, 'DEBIT', $5, $5, 'OPEN', $6, $7)
	`, suspItemID, suspenseRecordKey(network, clearingID), string(settleCcy), BreakFXVarianceExceeded, int64(settleAmt), &orgID, &cardID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE public.clearing_records SET status='SUSPENDED', matched_authorization_id=$2, ledger_transaction_id=$3, processed_at=now() WHERE id=$1
	`, recordID, authID, posted.ID); err != nil {
		return err
	}
	if err := addBatchPostedNet(ctx, tx, batchUUID, lineNetWire); err != nil {
		return err
	}
	return insertBreak(ctx, tx, &recordID, &suspItemID, &authID, BreakFXVarianceExceeded, "HIGH", "OPEN", settleCcy, variance, details)
}

// exceedsBpsTolerance checks |drift| * 10000 > baseline * maxBps using exact big.Int cross-multiplication.
func exceedsBpsTolerance(drift, baseline ledger.MinorUnits, maxBps int64) bool {
	absDrift := new(big.Int).Abs(big.NewInt(int64(drift)))
	if baseline <= 0 {
		return absDrift.Sign() > 0
	}
	lhs := new(big.Int).Mul(absDrift, big.NewInt(10000))
	rhs := new(big.Int).Mul(big.NewInt(int64(baseline)), big.NewInt(maxBps))
	return lhs.Cmp(rhs) > 0
}

// maxDebitableFromOperating caps operating debit at spendable funds PLUS only the hold
// released by this clearing line, ensuring other active holds are never raided.
func maxDebitableFromOperating(snap ledger.BalanceSnapshot, holdReleasedHere ledger.MinorUnits) ledger.MinorUnits {
	spendablePlusThisHold := snap.AvailableBalance + holdReleasedHere
	limit := snap.PostedBalance
	if spendablePlusThisHold < limit {
		limit = spendablePlusThisHold
	}
	if limit < 0 {
		return 0
	}
	return limit
}

func releaseHoldOnClearing(
	ctx context.Context, tx pgx.Tx, authID, custAccID uuid.UUID,
	releaseHold ledger.MinorUnits, newStatus string, newRemLimit ledger.MinorUnits,
	newCapMerch, newAllocCust, newAllocBridge, newAllocSpread, newAllocRound ledger.MinorUnits,
	remainingHoldAfter ledger.MinorUnits,
) error {
	if releaseHold > 0 {
		tag, err := tx.Exec(ctx, `
			UPDATE public.account_balances
			SET pending_debit_total = pending_debit_total - $1,
			    updated_at = now()
			WHERE account_id = $2 AND pending_debit_total >= $1
		`, int64(releaseHold), custAccID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return fmt.Errorf("clearing pending_debit_total underflow on account %s", custAccID)
		}
	}

	_, err := tx.Exec(ctx, `
		UPDATE public.card_authorizations
		SET remaining_hold_amount_minor = $2,
		    remaining_limit_amount_minor = $3,
		    captured_merchant_amount_minor = $4,
		    allocated_customer_minor = $5,
		    allocated_bridge_minor = $6,
		    allocated_spread_minor = $7,
		    allocated_rounding_minor = $8,
		    status = $9,
		    version = version + 1,
		    updated_at = now()
		WHERE id = $1
	`, authID, int64(remainingHoldAfter), int64(newRemLimit),
		int64(newCapMerch), int64(newAllocCust), int64(newAllocBridge), int64(newAllocSpread), int64(newAllocRound), newStatus)
	return err
}

func appendCustomerSplitLegs(
	legs []ledger.Leg, custID, ovdID, fboID, issuerID uuid.UUID,
	ccy ledger.Currency, maxOperating, debitAmt ledger.MinorUnits,
) ([]ledger.Leg, ledger.MinorUnits) {
	if debitAmt <= 0 {
		return legs, 0
	}
	fromOp := debitAmt
	if maxOperating < fromOp {
		fromOp = maxOperating
		if fromOp < 0 {
			fromOp = 0
		}
	}
	shortfall := debitAmt - fromOp
	if fromOp > 0 {
		legs = append(legs, ledger.Leg{AccountID: custID, Currency: ccy, Direction: ledger.Debit, Amount: fromOp})
	}
	if shortfall > 0 {
		legs = append(legs,
			ledger.Leg{AccountID: ovdID, Currency: ccy, Direction: ledger.Debit, Amount: shortfall},
			ledger.Leg{AccountID: fboID, Currency: ccy, Direction: ledger.Debit, Amount: shortfall},
			ledger.Leg{AccountID: issuerID, Currency: ccy, Direction: ledger.Credit, Amount: shortfall},
		)
	}
	return legs, shortfall
}

func appendInterchangeLegs(legs []ledger.Leg, payableID, icRevID uuid.UUID, ccy ledger.Currency, icFee ledger.MinorUnits) []ledger.Leg {
	if icFee < 0 {
		amt := -icFee
		return append(legs,
			ledger.Leg{AccountID: payableID, Currency: ccy, Direction: ledger.Debit, Amount: amt},
			ledger.Leg{AccountID: icRevID, Currency: ccy, Direction: ledger.Credit, Amount: amt},
		)
	}
	if icFee > 0 {
		return append(legs,
			ledger.Leg{AccountID: icRevID, Currency: ccy, Direction: ledger.Debit, Amount: icFee},
			ledger.Leg{AccountID: payableID, Currency: ccy, Direction: ledger.Credit, Amount: icFee},
		)
	}
	return legs
}

func findMatchingAuthorization(
	ctx context.Context, tx pgx.Tx, network, networkTxID string, cardID *uuid.UUID, authCode *string,
) (uuid.UUID, bool, error) {
	var authID uuid.UUID
	err := tx.QueryRow(ctx, `
		SELECT id FROM public.card_authorizations
		WHERE network = $1 AND network_auth_id = $2
	`, network, networkTxID).Scan(&authID)
	if err == nil {
		return authID, true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, false, err
	}

	if cardID != nil && authCode != nil && strings.TrimSpace(*authCode) != "" {
		err = tx.QueryRow(ctx, `
			SELECT id FROM public.card_authorizations
			WHERE card_id = $1 AND auth_code = $2
			ORDER BY created_at DESC
			LIMIT 1
		`, *cardID, strings.TrimSpace(*authCode)).Scan(&authID)
		if err == nil {
			return authID, true, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return uuid.Nil, false, err
		}
	}
	return uuid.Nil, false, nil
}

func suspenseRecordKey(network, clearingID string) string {
	return network + ":" + clearingID
}

func appendFXSpreadAndDriftLegs(
	legs []ledger.Leg, spreadID, roundID, lossID, gainID uuid.UUID,
	ccy ledger.Currency, deltaSpread, deltaRound, drift ledger.MinorUnits,
) []ledger.Leg {
	if deltaSpread > 0 {
		legs = append(legs, ledger.Leg{AccountID: spreadID, Currency: ccy, Direction: ledger.Credit, Amount: deltaSpread})
	}
	if deltaRound > 0 {
		legs = append(legs, ledger.Leg{AccountID: roundID, Currency: ccy, Direction: ledger.Credit, Amount: deltaRound})
	} else if deltaRound < 0 {
		legs = append(legs, ledger.Leg{AccountID: roundID, Currency: ccy, Direction: ledger.Debit, Amount: -deltaRound})
	}
	if drift > 0 {
		legs = append(legs, ledger.Leg{AccountID: lossID, Currency: ccy, Direction: ledger.Debit, Amount: drift})
	} else if drift < 0 {
		legs = append(legs, ledger.Leg{AccountID: gainID, Currency: ccy, Direction: ledger.Credit, Amount: -drift})
	}
	return legs
}

func releaseSpendLimitOnClearing(
	ctx context.Context, tx pgx.Tx, cardID uuid.UUID,
	dailyStart, monthlyStart *time.Time,
	merchantCcy, limitCcy ledger.Currency,
	lineMerchAmt, authMerchAmt, newCapMerch, remLimit ledger.MinorUnits,
	partInd string,
) (ledger.MinorUnits, error) {
	if remLimit <= 0 {
		return 0, nil
	}

	lineLimitUsed := lineMerchAmt
	convOK := true
	if merchantCcy != limitCcy {
		convOK = false
		if q, err := fx.GetQuote(ctx, tx, merchantCcy, limitCcy); err == nil {
			if conv, cErr := fx.ConvertCeil(lineMerchAmt, q.MidRateScaled, merchantCcy, limitCcy); cErr == nil {
				lineLimitUsed = conv
				convOK = true
			}
		}
	}

	if partInd == "FINAL" {
		// Full 100% capture of authorized merchant amount never refunds window spend due to FX drift.
		if convOK && newCapMerch < authMerchAmt && remLimit > lineLimitUsed && dailyStart != nil && monthlyStart != nil {
			unusedLimit := remLimit - lineLimitUsed
			if _, err := tx.Exec(ctx, `
				UPDATE public.card_spend_windows
				SET spent_minor = GREATEST(0, spent_minor - $1)
				WHERE card_id = $2
				  AND ((window_type = 'DAILY' AND window_start = $3) OR (window_type = 'MONTHLY' AND window_start = $4))
			`, int64(unusedLimit), cardID, *dailyStart, *monthlyStart); err != nil {
				return 0, err
			}
		}
		return 0, nil
	}

	if !convOK {
		return remLimit, nil
	}
	if remLimit > lineLimitUsed {
		return remLimit - lineLimitUsed, nil
	}
	return 0, nil
}

func addBatchPostedNet(ctx context.Context, tx pgx.Tx, batchUUID uuid.UUID, delta ledger.MinorUnits) error {
	_, err := tx.Exec(ctx, `
		UPDATE public.clearing_batches
		SET posted_net_settlement_minor = posted_net_settlement_minor + $2
		WHERE id = $1
	`, batchUUID, int64(delta))
	return err
}

func addBatchExcludedNet(ctx context.Context, tx pgx.Tx, batchUUID uuid.UUID, delta ledger.MinorUnits) error {
	_, err := tx.Exec(ctx, `
		UPDATE public.clearing_batches
		SET excluded_net_settlement_minor = excluded_net_settlement_minor + $2
		WHERE id = $1
	`, batchUUID, int64(delta))
	return err
}

func tryFinalizeBatch(ctx context.Context, pool *pgxpool.Pool, batchUUID uuid.UUID) error {
	return postgres.WithWorkerTx(ctx, pool, func(tx pgx.Tx) error {
		var stagedCount, quarantinedCount int
		if err := tx.QueryRow(ctx, `
			SELECT
				COUNT(*) FILTER (WHERE status = 'STAGED'),
				COUNT(*) FILTER (WHERE status = 'QUARANTINED')
			FROM public.clearing_records
			WHERE batch_id = $1
		`, batchUUID).Scan(&stagedCount, &quarantinedCount); err != nil {
			return err
		}
		if stagedCount > 0 {
			return nil
		}

		var batchID, network, ccy string
		var postedNet, excludedNet, declaredNet ledger.MinorUnits
		err := tx.QueryRow(ctx, `
			SELECT batch_id, network, settlement_currency,
			       posted_net_settlement_minor, excluded_net_settlement_minor, declared_net_settlement_minor
			FROM public.clearing_batches
			WHERE id = $1 AND status NOT IN ('FINALIZED', 'QUARANTINED')
			FOR UPDATE
		`, batchUUID).Scan(&batchID, &network, &ccy, &postedNet, &excludedNet, &declaredNet)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			return err
		}

		nextStatus := "FINALIZED"
		eventType := "clearing.batch.finalized"
		if quarantinedCount > 0 || (postedNet+excludedNet) != declaredNet {
			nextStatus = "QUARANTINED"
			eventType = "clearing.batch.quarantined"
		}

		if _, err := tx.Exec(ctx, `
			UPDATE public.clearing_batches
			SET status = $2, finalized_at = CASE WHEN $2 = 'FINALIZED' THEN now() ELSE finalized_at END
			WHERE id = $1
		`, batchUUID, nextStatus); err != nil {
			return err
		}

		outID, _ := uuid.NewV7()
		_, err = tx.Exec(ctx, `
			INSERT INTO public.outbox_events (id, organization_id, aggregate_type, aggregate_id, event_type, payload)
			VALUES ($1, '00000000-0000-0000-0000-000000000000'::uuid, 'clearing_batch', $2, $3, $4)
		`, outID, batchUUID, eventType, mustJSON(map[string]any{
			"batch_id": batchID, "network": network, "currency": strings.TrimSpace(ccy),
			"posted_net_minor": int64(postedNet), "excluded_net_minor": int64(excludedNet),
			"declared_net_minor": int64(declaredNet), "status": nextStatus,
		}))
		return err
	})
}

func loadBatchSummary(ctx context.Context, pool *pgxpool.Pool, batchUUID uuid.UUID, processedThisRun int) (BatchSummary, error) {
	var s BatchSummary
	var postedNet, declaredNet int64
	err := pool.QueryRow(ctx, `
		SELECT id::text, batch_id, status, record_count,
		       posted_net_settlement_minor, declared_net_settlement_minor, finalized_at
		FROM public.clearing_batches
		WHERE id = $1
	`, batchUUID).Scan(&s.BatchUUID, &s.BatchID, &s.Status, &s.TotalRecords, &postedNet, &declaredNet, &s.FinalizedAt)
	if err != nil {
		return BatchSummary{}, err
	}
	s.ProcessedThisRun = processedThisRun
	s.PostedNetMinor = strconv.FormatInt(postedNet, 10)
	s.DeclaredNetMinor = strconv.FormatInt(declaredNet, 10)

	rows, err := pool.Query(ctx, `
		SELECT status, COUNT(*)
		FROM public.clearing_records
		WHERE batch_id = $1
		GROUP BY status
	`, batchUUID)
	if err != nil {
		return BatchSummary{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var st string
		var cnt int
		if err := rows.Scan(&st, &cnt); err != nil {
			return BatchSummary{}, err
		}
		switch st {
		case RecordStatusStaged:
			s.RemainingStaged = cnt
		case RecordStatusPosted:
			s.MatchedCount = cnt
		case RecordStatusSuspended:
			s.SuspendedCount = cnt
		case RecordStatusDuplicateIgnored:
			s.DuplicateCount = cnt
		}
	}
	if err := rows.Err(); err != nil {
		return BatchSummary{}, err
	}

	_ = pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM public.reconciliation_breaks rb
		JOIN public.clearing_records cr ON cr.id = rb.clearing_record_id
		WHERE cr.batch_id = $1
	`, batchUUID).Scan(&s.BreaksOpened)
	return s, nil
}

func insertBreak(
	ctx context.Context, tx pgx.Tx,
	recID, suspID, authID *uuid.UUID,
	code, severity, status string,
	ccy ledger.Currency, variance ledger.MinorUnits,
	details map[string]any,
) error {
	id, _ := uuid.NewV7()
	_, err := tx.Exec(ctx, `
		INSERT INTO public.reconciliation_breaks (
			id, clearing_record_id, suspense_item_id, authorization_id,
			break_code, severity, status, currency, variance_amount_minor, details
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
	`, id, recID, suspID, authID, code, severity, status, string(ccy), int64(variance), mustJSON(details))
	return err
}

func hashRecordPayload(network string, r ClearingRecordInput) []byte {
	canon, _ := json.Marshal(struct {
		Network string `json:"network"`
		ClearingRecordInput
	}{Network: network, ClearingRecordInput: r})
	sum := sha256.Sum256(canon)
	return sum[:]
}

func nullStr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func mustJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}

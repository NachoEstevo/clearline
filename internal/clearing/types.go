package clearing

import (
	"errors"
	"time"
)

const (
	BatchStatusStaged      = "STAGED"
	BatchStatusProcessing  = "PROCESSING"
	BatchStatusFinalized   = "FINALIZED"
	BatchStatusQuarantined = "QUARANTINED"

	RecordStatusStaged           = "STAGED"
	RecordStatusPosted           = "POSTED"
	RecordStatusSuspended        = "SUSPENDED"
	RecordStatusDuplicateIgnored = "DUPLICATE_IGNORED"
	RecordStatusQuarantined      = "QUARANTINED"

	TypePresentment = "PRESENTMENT"
	TypeRefund      = "REFUND"
	TypeReversal    = "REVERSAL"

	BreakOverCaptureTip      = "OVER_CAPTURE_TIP"
	BreakUnmatchedForcedPost = "UNMATCHED_FORCED_POST"
	BreakDuplicatePresentment = "DUPLICATE_PRESENTMENT"
	BreakExpiredAuthCleared  = "EXPIRED_AUTH_CLEARED"
	BreakFXVarianceExceeded  = "FX_VARIANCE_EXCEEDED"
	BreakControlTotalMismatch = "BATCH_CONTROL_TOTAL_MISMATCH"
)

var (
	ErrControlTotalMismatch = errors.New("clearing batch failed control-total verification and was quarantined")
	ErrBatchQuarantined     = errors.New("clearing batch is quarantined")
	ErrInvalidBatch         = errors.New("invalid clearing batch payload")
)

// ClearingRecordInput represents a single clearing line inside a Visa/Mastercard settlement batch.
// All monetary amounts are decimal-string integer minor units.
type ClearingRecordInput struct {
	ClearingID            string `json:"clearing_id"`
	NetworkTxID           string `json:"network_tx_id"`
	ARN                   string `json:"arn"`
	AuthCode              string `json:"auth_code"`
	CardID                string `json:"card_id"`
	MerchantID            string `json:"merchant_id"`
	MCC                   string `json:"mcc"`
	MerchantAmountMinor   string `json:"merchant_amount_minor"`
	MerchantCurrency      string `json:"merchant_currency"`
	SettlementAmountMinor string `json:"settlement_amount_minor"`
	SettlementCurrency    string `json:"settlement_currency"`
	FXRateApplied         string `json:"fx_rate_applied"`
	InterchangeFeeMinor   string `json:"interchange_fee_minor"`
	ClearingTimestamp     string `json:"clearing_timestamp"`
	Type                  string `json:"type"`
	PartialIndicator      string `json:"partial_indicator"`
}

// ClearingBatchInput represents a network clearing file drop.
type ClearingBatchInput struct {
	BatchID                    string                `json:"batch_id"`
	Network                    string                `json:"network"`
	SettlementDate             string                `json:"settlement_date"`
	SettlementCurrency         string                `json:"settlement_currency"`
	FileSHA256                 string                `json:"file_sha256"`
	RecordCount                int                   `json:"record_count"`
	DeclaredGrossDebitsMinor   string                `json:"declared_gross_debits_minor"`
	DeclaredGrossCreditsMinor  string                `json:"declared_gross_credits_minor"`
	DeclaredNetInterchangeMinor string               `json:"declared_net_interchange_minor"`
	DeclaredNetSettlementMinor string                `json:"declared_net_settlement_minor"`
	Records                    []ClearingRecordInput `json:"records"`
}

// ProcessOptions controls resumable clearing execution (StopAfterLine simulates mid-batch crash).
type ProcessOptions struct {
	StopAfterLine int
}

// BatchSummary summarizes the outcome of staging/resuming a clearing batch.
type BatchSummary struct {
	BatchUUID          string `json:"batch_uuid"`
	BatchID            string `json:"batch_id"`
	Status             string `json:"status"`
	TotalRecords       int    `json:"total_records"`
	ProcessedThisRun   int    `json:"processed_this_run"`
	RemainingStaged    int    `json:"remaining_staged"`
	MatchedCount       int    `json:"matched_count"`
	SuspendedCount     int    `json:"suspended_count"`
	DuplicateCount     int    `json:"duplicate_count"`
	BreaksOpened       int    `json:"breaks_opened"`
	PostedNetMinor     string `json:"posted_net_settlement_minor"`
	DeclaredNetMinor   string `json:"declared_net_settlement_minor"`
	FinalizedAt        *time.Time `json:"finalized_at,omitempty"`
}

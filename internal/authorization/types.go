package authorization

import (
	"errors"
	"time"

	"github.com/NachoEstevo/clearline/internal/ledger"
	"github.com/google/uuid"
)

const (
	DecisionApproved = "APPROVED"
	DecisionDeclined = "DECLINED"

	StatusAuthorized        = "AUTHORIZED"
	StatusPartiallyCaptured = "PARTIALLY_CAPTURED"
	StatusCaptured          = "CAPTURED"
	StatusReversed          = "REVERSED"
	StatusExpired           = "EXPIRED"
	StatusDeclined          = "DECLINED"
	StatusForcedPost        = "FORCED_POST"

	RespApproved           = "00"
	RespInsufficientFunds  = "51"
	RespPolicyBlocked      = "57"
	RespSpendLimitExceeded = "61"
	RespCardRestricted     = "62"
	RespFXUnavailable      = "96"

	DefaultHoldTTL = 7 * 24 * time.Hour
)

var (
	ErrInvalidAuthRequest         = errors.New("invalid authorization request")
	ErrIdempotencyInFlight        = errors.New("idempotency key currently in flight")
	ErrIdempotencyPayloadMismatch = errors.New("idempotency key reused with different payload")
	ErrCardNotFound               = errors.New("card not found")
	ErrAuthNotFound               = errors.New("authorization not found")
	ErrInvalidTransition          = errors.New("invalid authorization state transition")
)

// Card represents a corporate card and its programmable spend/policy controls.
type Card struct {
	ID                 uuid.UUID         `json:"id"`
	OrganizationID     uuid.UUID         `json:"organization_id"`
	CardholderName     string            `json:"cardholder_name"`
	Last4              string            `json:"last4"`
	BaseCurrency       ledger.Currency   `json:"base_currency"`
	FallbackCurrencies []ledger.Currency `json:"fallback_currencies"`
	LimitCurrency      ledger.Currency   `json:"limit_currency"`
	PerTxLimitMinor    ledger.MinorUnits `json:"per_tx_limit_minor"`
	DailyLimitMinor    ledger.MinorUnits `json:"daily_limit_minor"`
	MonthlyLimitMinor  ledger.MinorUnits `json:"monthly_limit_minor"`
	BlockedMCCs        []string          `json:"blocked_mccs"`
	BlockedCountries   []string          `json:"blocked_countries"`
	Status             string            `json:"status"`
	CreatedAt          time.Time         `json:"created_at"`
}

// CreateCardRequest specifies a new corporate virtual card.
type CreateCardRequest struct {
	ID                 uuid.UUID
	OrganizationID     uuid.UUID
	CardholderName     string
	Last4              string
	BaseCurrency       ledger.Currency
	FallbackCurrencies []ledger.Currency
	LimitCurrency      ledger.Currency
	PerTxLimitMinor    ledger.MinorUnits
	DailyLimitMinor    ledger.MinorUnits
	MonthlyLimitMinor  ledger.MinorUnits
	BlockedMCCs        []string
	BlockedCountries   []string
}

// AuthRequest represents an incoming card-network authorization request.
type AuthRequest struct {
	HTTPIdempotencyKey string
	Network            string
	NetworkAuthID      string
	CardID             uuid.UUID
	MerchantID         string
	MCC                string
	MerchantCountry    string
	MerchantAmount     ledger.MinorUnits
	MerchantCurrency   ledger.Currency

	// InFlightHook is an optional test-only synchronization hook invoked after
	// acquiring the HTTP idempotency advisory lock and before releasing it.
	InFlightHook func()
}

// AuthResponse represents the canonical, idempotently persisted authorization decision.
type AuthResponse struct {
	AuthorizationID       uuid.UUID         `json:"authorization_id"`
	Network               string            `json:"network"`
	NetworkAuthID         string            `json:"network_auth_id"`
	CardID                uuid.UUID         `json:"card_id"`
	Decision              string            `json:"decision"`
	Status                string            `json:"status"`
	ResponseCode          string            `json:"response_code"`
	DeclineReason         *string           `json:"decline_reason,omitempty"`
	AuthCode              *string           `json:"auth_code,omitempty"`
	FundingAccountID      *uuid.UUID        `json:"funding_account_id,omitempty"`
	FundingCurrency       ledger.Currency   `json:"funding_currency"`
	HoldAmountMinor       ledger.MinorUnits `json:"hold_amount_minor"`
	VolatilityBufferMinor ledger.MinorUnits `json:"volatility_buffer_minor"`
	CustomerRateScaled    int64             `json:"customer_rate_scaled"`
	IdempotentReplayed    bool              `json:"idempotent_replayed"`
	DurationMS            int64             `json:"duration_ms"`
}

// ReleaseResult describes the outcome of reversing or expiring an operational hold.
type ReleaseResult struct {
	AuthorizationID uuid.UUID         `json:"authorization_id"`
	PreviousStatus  string            `json:"previous_status"`
	NewStatus       string            `json:"new_status"`
	ReleasedMinor   ledger.MinorUnits `json:"released_minor"`
	NoOp            bool              `json:"no_op"`
}

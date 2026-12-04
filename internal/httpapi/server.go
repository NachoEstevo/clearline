package httpapi

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/NachoEstevo/clearline/internal/authorization"
	"github.com/NachoEstevo/clearline/internal/ledger"
	"github.com/NachoEstevo/clearline/internal/postgres"
	"github.com/google/uuid"
)

type authRequestDTO struct {
	Network          string `json:"network"`
	NetworkAuthID    string `json:"network_auth_id"`
	CardID           string `json:"card_id"`
	MerchantID       string `json:"merchant_id"`
	MCC              string `json:"mcc"`
	MerchantCountry  string `json:"merchant_country"`
	MerchantAmount   string `json:"merchant_amount_minor"`
	MerchantCurrency string `json:"merchant_currency"`
}

type authResponseDTO struct {
	AuthorizationID       string  `json:"authorization_id"`
	Network               string  `json:"network"`
	NetworkAuthID         string  `json:"network_auth_id"`
	CardID                string  `json:"card_id"`
	Decision              string  `json:"decision"`
	Status                string  `json:"status"`
	ResponseCode          string  `json:"response_code"`
	DeclineReason         *string `json:"decline_reason,omitempty"`
	AuthCode              *string `json:"auth_code,omitempty"`
	FundingAccountID      *string `json:"funding_account_id,omitempty"`
	FundingCurrency       string  `json:"funding_currency"`
	HoldAmountMinor       string  `json:"hold_amount_minor"`
	VolatilityBufferMinor string  `json:"volatility_buffer_minor"`
	CustomerRateScaled    string  `json:"customer_rate_scaled"`
	IdempotentReplayed    bool    `json:"idempotent_replayed"`
	DurationMS            int64   `json:"duration_ms"`
}

// NewHandler constructs Clearline's HTTP router backed by isolated auth and worker pools.
func NewHandler(pools *postgres.Pools, logger *slog.Logger) http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		if err := pools.Auth.Ping(ctx); err != nil {
			writeError(w, http.StatusServiceUnavailable, "DB_UNHEALTHY", err.Error())
			return
		}
		if err := pools.Worker.Ping(ctx); err != nil {
			writeError(w, http.StatusServiceUnavailable, "DB_UNHEALTHY", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "db": "connected"})
	})

	mux.HandleFunc("POST /v1/authorizations", func(w http.ResponseWriter, r *http.Request) {
		idemKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
		if idemKey == "" {
			writeError(w, http.StatusBadRequest, "MISSING_IDEMPOTENCY_KEY", "Idempotency-Key header is required")
			return
		}

		var body authRequestDTO
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
			return
		}

		cardID, err := uuid.Parse(body.CardID)
		if err != nil {
			writeError(w, http.StatusBadRequest, "INVALID_CARD_ID", "card_id must be a valid UUID")
			return
		}
		amt, err := strconv.ParseInt(body.MerchantAmount, 10, 64)
		if err != nil {
			writeError(w, http.StatusBadRequest, "INVALID_AMOUNT", "merchant_amount_minor must be a base-10 integer string")
			return
		}

		res, err := authorization.Authorize(r.Context(), pools.Auth, authorization.AuthRequest{
			HTTPIdempotencyKey: idemKey,
			Network:            body.Network,
			NetworkAuthID:      body.NetworkAuthID,
			CardID:             cardID,
			MerchantID:         body.MerchantID,
			MCC:                body.MCC,
			MerchantCountry:    body.MerchantCountry,
			MerchantAmount:     ledger.MinorUnits(amt),
			MerchantCurrency:   ledger.Currency(body.MerchantCurrency),
		})
		if err != nil {
			switch {
			case errors.Is(err, authorization.ErrIdempotencyInFlight):
				w.Header().Set("Retry-After", "1")
				writeError(w, http.StatusConflict, "IDEMPOTENCY_IN_FLIGHT", err.Error())
			case errors.Is(err, authorization.ErrIdempotencyPayloadMismatch):
				writeError(w, http.StatusUnprocessableEntity, "IDEMPOTENCY_PAYLOAD_MISMATCH", err.Error())
			case errors.Is(err, authorization.ErrCardNotFound):
				writeError(w, http.StatusNotFound, "CARD_NOT_FOUND", err.Error())
			case errors.Is(err, authorization.ErrInvalidAuthRequest):
				writeError(w, http.StatusBadRequest, "INVALID_AUTH_REQUEST", err.Error())
			default:
				logger.Error("authorize error", "error", err)
				writeError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "authorization processing failed")
			}
			return
		}

		if res.IdempotentReplayed {
			w.Header().Set("Idempotent-Replayed", "true")
		}
		var fundingIDPtr *string
		if res.FundingAccountID != nil {
			s := res.FundingAccountID.String()
			fundingIDPtr = &s
		}

		writeJSON(w, http.StatusOK, authResponseDTO{
			AuthorizationID:       res.AuthorizationID.String(),
			Network:               res.Network,
			NetworkAuthID:         res.NetworkAuthID,
			CardID:                res.CardID.String(),
			Decision:              res.Decision,
			Status:                res.Status,
			ResponseCode:          res.ResponseCode,
			DeclineReason:         res.DeclineReason,
			AuthCode:              res.AuthCode,
			FundingAccountID:      fundingIDPtr,
			FundingCurrency:       string(res.FundingCurrency),
			HoldAmountMinor:       strconv.FormatInt(int64(res.HoldAmountMinor), 10),
			VolatilityBufferMinor: strconv.FormatInt(int64(res.VolatilityBufferMinor), 10),
			CustomerRateScaled:    strconv.FormatInt(res.CustomerRateScaled, 10),
			IdempotentReplayed:    res.IdempotentReplayed,
			DurationMS:            res.DurationMS,
		})
	})

	mux.HandleFunc("POST /v1/authorizations/{id}/reverse", func(w http.ResponseWriter, r *http.Request) {
		authID, err := uuid.Parse(r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusBadRequest, "INVALID_AUTH_ID", "authorization id must be a valid UUID")
			return
		}

		res, err := authorization.ReverseAuthorization(r.Context(), pools.Worker, authID, "api_reversal")
		if err != nil {
			if errors.Is(err, authorization.ErrAuthNotFound) {
				writeError(w, http.StatusNotFound, "AUTH_NOT_FOUND", err.Error())
				return
			}
			logger.Error("reverse authorization error", "error", err)
			writeError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "reversal failed")
			return
		}

		writeJSON(w, http.StatusOK, map[string]any{
			"authorization_id": res.AuthorizationID.String(),
			"previous_status":  res.PreviousStatus,
			"new_status":       res.NewStatus,
			"released_minor":   strconv.FormatInt(int64(res.ReleasedMinor), 10),
			"no_op":            res.NoOp,
		})
	})

	mux.HandleFunc("POST /v1/invariants/verify", func(w http.ResponseWriter, r *http.Request) {
		report, err := ledger.VerifyInvariants(r.Context(), pools.Worker)
		if err != nil {
			logger.Error("verify invariants error", "error", err)
			writeError(w, http.StatusInternalServerError, "INVARIANT_AUDIT_ERROR", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, report)
	})

	mux.HandleFunc("GET /v1/accounts", func(w http.ResponseWriter, r *http.Request) {
		rows, err := pools.Auth.Query(r.Context(), `
			SELECT a.id, a.code, a.organization_id, a.category, a.normal_balance,
			       a.currency, a.is_system_account, a.status,
			       ab.posted_debit_total, ab.posted_credit_total, ab.pending_debit_total, ab.version
			FROM public.accounts a
			JOIN public.account_balances ab ON ab.account_id = a.id
			ORDER BY a.is_system_account ASC, a.code ASC
		`)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error())
			return
		}
		defer rows.Close()

		type accountDTO struct {
			ID                string  `json:"id"`
			Code              string  `json:"code"`
			OrganizationID    *string `json:"organization_id,omitempty"`
			Category          string  `json:"category"`
			NormalBalance     string  `json:"normal_balance"`
			Currency          string  `json:"currency"`
			IsSystemAccount   bool    `json:"is_system_account"`
			Status            string  `json:"status"`
			PostedMinor       string  `json:"posted_minor"`
			PendingDebitMinor string  `json:"pending_debit_minor"`
			AvailableMinor    string  `json:"available_minor"`
			Version           int64   `json:"version"`
		}

		items := make([]accountDTO, 0)
		for rows.Next() {
			var id uuid.UUID
			var orgID *uuid.UUID
			var code, cat, ccy, status string
			var policy ledger.NormalBalancePolicy
			var isSys bool
			var dr, cr, pending ledger.MinorUnits
			var ver int64
			if err := rows.Scan(&id, &code, &orgID, &cat, &policy, &ccy, &isSys, &status, &dr, &cr, &pending, &ver); err != nil {
				writeError(w, http.StatusInternalServerError, "SCAN_ERROR", err.Error())
				return
			}
			posted, err := ledger.ComputePostedBalanceChecked(policy, dr, cr)
			if err != nil {
				writeError(w, http.StatusInternalServerError, "BALANCE_OVERFLOW", err.Error())
				return
			}
			avail, err := ledger.CheckedSubMinorUnits(posted, pending)
			if err != nil {
				writeError(w, http.StatusInternalServerError, "BALANCE_OVERFLOW", err.Error())
				return
			}
			var orgStr *string
			if orgID != nil {
				s := orgID.String()
				orgStr = &s
			}
			items = append(items, accountDTO{
				ID:                id.String(),
				Code:              code,
				OrganizationID:    orgStr,
				Category:          cat,
				NormalBalance:     string(policy),
				Currency:          strings.TrimSpace(ccy),
				IsSystemAccount:   isSys,
				Status:            status,
				PostedMinor:       strconv.FormatInt(int64(posted), 10),
				PendingDebitMinor: strconv.FormatInt(int64(pending), 10),
				AvailableMinor:    strconv.FormatInt(int64(avail), 10),
				Version:           ver,
			})
		}
		if err := rows.Err(); err != nil {
			writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": items})
	})

	mux.HandleFunc("GET /v1/cards", func(w http.ResponseWriter, r *http.Request) {
		rows, err := pools.Auth.Query(r.Context(), `
			SELECT id, organization_id, cardholder_name, last4,
			       base_currency, fallback_currencies, limit_currency,
			       per_tx_limit_minor, daily_limit_minor, monthly_limit_minor,
			       blocked_mccs, blocked_countries, status, created_at
			FROM public.cards
			ORDER BY created_at ASC, id ASC
		`)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error())
			return
		}
		defer rows.Close()

		type cardDTO struct {
			ID                 string   `json:"id"`
			OrganizationID     string   `json:"organization_id"`
			CardholderName     string   `json:"cardholder_name"`
			Last4              string   `json:"last4"`
			BaseCurrency       string   `json:"base_currency"`
			FallbackCurrencies []string `json:"fallback_currencies"`
			LimitCurrency      string   `json:"limit_currency"`
			PerTxLimitMinor    string   `json:"per_tx_limit_minor"`
			DailyLimitMinor    string   `json:"daily_limit_minor"`
			MonthlyLimitMinor  string   `json:"monthly_limit_minor"`
			BlockedMCCs        []string `json:"blocked_mccs"`
			BlockedCountries   []string `json:"blocked_countries"`
			Status             string   `json:"status"`
			CreatedAt          string   `json:"created_at"`
		}

		items := make([]cardDTO, 0)
		for rows.Next() {
			var id, orgID uuid.UUID
			var holder, last4, baseCcy, limCcy, status string
			var fallbacks, mccs, countries []string
			var perTx, daily, monthly int64
			var createdAt time.Time
			if err := rows.Scan(&id, &orgID, &holder, &last4, &baseCcy, &fallbacks, &limCcy, &perTx, &daily, &monthly, &mccs, &countries, &status, &createdAt); err != nil {
				writeError(w, http.StatusInternalServerError, "SCAN_ERROR", err.Error())
				return
			}
			for i := range fallbacks {
				fallbacks[i] = strings.TrimSpace(fallbacks[i])
			}
			for i := range countries {
				countries[i] = strings.TrimSpace(countries[i])
			}
			items = append(items, cardDTO{
				ID:                 id.String(),
				OrganizationID:     orgID.String(),
				CardholderName:     holder,
				Last4:              last4,
				BaseCurrency:       strings.TrimSpace(baseCcy),
				FallbackCurrencies: fallbacks,
				LimitCurrency:      strings.TrimSpace(limCcy),
				PerTxLimitMinor:    strconv.FormatInt(perTx, 10),
				DailyLimitMinor:    strconv.FormatInt(daily, 10),
				MonthlyLimitMinor:  strconv.FormatInt(monthly, 10),
				BlockedMCCs:        mccs,
				BlockedCountries:   countries,
				Status:             status,
				CreatedAt:          createdAt.UTC().Format(time.RFC3339),
			})
		}
		if err := rows.Err(); err != nil {
			writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": items})
	})

	return mux
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]string{"code": code, "message": msg})
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

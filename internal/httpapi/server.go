package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/NachoEstevo/clearline/internal/authorization"
	"github.com/NachoEstevo/clearline/internal/chaos"
	"github.com/NachoEstevo/clearline/internal/clearing"
	"github.com/NachoEstevo/clearline/internal/ledger"
	"github.com/NachoEstevo/clearline/internal/postgres"
	"github.com/NachoEstevo/clearline/internal/reconciliation"
	"github.com/NachoEstevo/clearline/internal/webhooks"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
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

type createCardDTO struct {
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
}

type threeWayRequestDTO struct {
	BatchID       string                               `json:"batch_id"`
	Advice        reconciliation.SettlementAdviceInput `json:"advice"`
	BankStatement reconciliation.BankStatementInput    `json:"bank_statement"`
}

type resolveBreakDTO struct {
	Action          string `json:"action"`
	ExpectedVersion *int64 `json:"expected_version"`
	ActorID         string `json:"actor_id"`
	ReasonCode      string `json:"reason_code"`
	Note            string `json:"note"`
}

// NewHandler constructs Clearline's HTTP router backed by isolated auth and worker pools.
func NewHandler(pools *postgres.Pools, logger *slog.Logger) http.Handler {
	return NewHandlerWithContext(context.Background(), pools, logger)
}

// NewHandlerWithContext constructs Clearline's HTTP router with a server-lifetime
// context used to cancel shared background invariant audits on shutdown.
func NewHandlerWithContext(baseCtx context.Context, pools *postgres.Pools, logger *slog.Logger) http.Handler {
	mux := http.NewServeMux()
	mockReceiver := webhooks.NewMockReceiver(pools.Worker, nil)
	invCache := newInvariantCache(baseCtx, 15*time.Second, func(ctx context.Context) (ledger.InvariantAuditReport, error) {
		return ledger.VerifyInvariants(ctx, pools.Worker)
	})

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

	mux.HandleFunc("GET /v1/invariants", func(w http.ResponseWriter, r *http.Request) {
		report, err := invCache.Get(r.Context())
		if err != nil {
			logger.Error("get invariants error", "error", err)
			writeError(w, http.StatusInternalServerError, "INVARIANT_AUDIT_ERROR", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, report)
	})
	mux.HandleFunc("POST /v1/invariants/verify", func(w http.ResponseWriter, r *http.Request) {
		report, err := invCache.Refresh(r.Context())
		if err != nil {
			logger.Error("verify invariants error", "error", err)
			writeError(w, http.StatusInternalServerError, "INVARIANT_AUDIT_ERROR", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, report)
	})

	mux.HandleFunc("GET /v1/accounts", func(w http.ResponseWriter, r *http.Request) {
		limit := parseQueryInt(r, "limit", 0, 2000)
		orgRaw := strings.TrimSpace(r.URL.Query().Get("organization_id"))

		var (
			query string
			args  []any
		)
		if orgRaw != "" {
			orgID, err := uuid.Parse(orgRaw)
			if err != nil {
				writeError(w, http.StatusBadRequest, "INVALID_ORG_ID", "organization_id must be a valid UUID")
				return
			}
			args = append(args, orgID)
			query = `
				SELECT a.id, a.code, a.organization_id, a.category, a.normal_balance,
				       a.currency, a.is_system_account, a.status,
				       ab.posted_debit_total, ab.posted_credit_total, ab.pending_debit_total, ab.version
				FROM public.accounts a
				JOIN public.account_balances ab ON ab.account_id = a.id
				WHERE a.organization_id = $1 OR a.is_system_account = TRUE
				ORDER BY a.is_system_account ASC, a.code ASC
			`
		} else {
			query = `
				SELECT a.id, a.code, a.organization_id, a.category, a.normal_balance,
				       a.currency, a.is_system_account, a.status,
				       ab.posted_debit_total, ab.posted_credit_total, ab.pending_debit_total, ab.version
				FROM public.accounts a
				JOIN public.account_balances ab ON ab.account_id = a.id
				ORDER BY a.is_system_account ASC, a.code ASC
			`
		}
		if limit > 0 {
			args = append(args, limit)
			query += ` LIMIT $` + strconv.Itoa(len(args))
		}

		rows, err := pools.Worker.Query(r.Context(), query, args...)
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
		limit := parseQueryInt(r, "limit", 0, 2000)
		orgRaw := strings.TrimSpace(r.URL.Query().Get("organization_id"))

		var (
			query string
			args  []any
		)
		if orgRaw != "" {
			orgID, err := uuid.Parse(orgRaw)
			if err != nil {
				writeError(w, http.StatusBadRequest, "INVALID_ORG_ID", "organization_id must be a valid UUID")
				return
			}
			args = append(args, orgID)
			query = `
				SELECT id, organization_id, cardholder_name, last4,
				       base_currency, fallback_currencies, limit_currency,
				       per_tx_limit_minor, daily_limit_minor, monthly_limit_minor,
				       blocked_mccs, blocked_countries, status, created_at
				FROM public.cards
				WHERE organization_id = $1
				ORDER BY created_at ASC, id ASC
			`
		} else {
			query = `
				SELECT id, organization_id, cardholder_name, last4,
				       base_currency, fallback_currencies, limit_currency,
				       per_tx_limit_minor, daily_limit_minor, monthly_limit_minor,
				       blocked_mccs, blocked_countries, status, created_at
				FROM public.cards
				ORDER BY created_at ASC, id ASC
			`
		}
		if limit > 0 {
			args = append(args, limit)
			query += ` LIMIT $` + strconv.Itoa(len(args))
		}

		rows, err := pools.Worker.Query(r.Context(), query, args...)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error())
			return
		}
		defer rows.Close()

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
			items = append(items, cardToDTO(id, orgID, holder, last4, baseCcy, fallbacks, limCcy, perTx, daily, monthly, mccs, countries, status, createdAt))
		}
		if err := rows.Err(); err != nil {
			writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": items})
	})

	mux.HandleFunc("POST /v1/cards", func(w http.ResponseWriter, r *http.Request) {
		var body createCardDTO
		if err := decodeStrictJSON(w, r, &body); err != nil {
			writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
			return
		}
		orgID, err := uuid.Parse(body.OrganizationID)
		if err != nil {
			writeError(w, http.StatusBadRequest, "INVALID_ORG_ID", "organization_id must be a valid UUID")
			return
		}
		perTx, err := strconv.ParseInt(body.PerTxLimitMinor, 10, 64)
		if err != nil {
			writeError(w, http.StatusBadRequest, "INVALID_LIMIT", "per_tx_limit_minor must be an integer string")
			return
		}
		daily, err := strconv.ParseInt(body.DailyLimitMinor, 10, 64)
		if err != nil {
			writeError(w, http.StatusBadRequest, "INVALID_LIMIT", "daily_limit_minor must be an integer string")
			return
		}
		monthly, err := strconv.ParseInt(body.MonthlyLimitMinor, 10, 64)
		if err != nil {
			writeError(w, http.StatusBadRequest, "INVALID_LIMIT", "monthly_limit_minor must be an integer string")
			return
		}

		fallbacks := make([]ledger.Currency, len(body.FallbackCurrencies))
		for i, c := range body.FallbackCurrencies {
			fallbacks[i] = ledger.Currency(strings.ToUpper(strings.TrimSpace(c)))
		}
		card, err := authorization.CreateCard(r.Context(), pools.Worker, authorization.CreateCardRequest{
			OrganizationID:     orgID,
			CardholderName:     body.CardholderName,
			Last4:              body.Last4,
			BaseCurrency:       ledger.Currency(strings.ToUpper(strings.TrimSpace(body.BaseCurrency))),
			FallbackCurrencies: fallbacks,
			LimitCurrency:      ledger.Currency(strings.ToUpper(strings.TrimSpace(body.LimitCurrency))),
			PerTxLimitMinor:    ledger.MinorUnits(perTx),
			DailyLimitMinor:    ledger.MinorUnits(daily),
			MonthlyLimitMinor:  ledger.MinorUnits(monthly),
			BlockedMCCs:        body.BlockedMCCs,
			BlockedCountries:   body.BlockedCountries,
		})
		if err != nil {
			if errors.Is(err, authorization.ErrInvalidAuthRequest) {
				writeError(w, http.StatusBadRequest, "INVALID_CARD_REQUEST", err.Error())
				return
			}
			writeError(w, http.StatusInternalServerError, "CREATE_CARD_FAILED", err.Error())
			return
		}
		fc := make([]string, len(card.FallbackCurrencies))
		for i, c := range card.FallbackCurrencies {
			fc[i] = string(c)
		}
		writeJSON(w, http.StatusCreated, cardToDTO(
			card.ID, card.OrganizationID, card.CardholderName, card.Last4,
			string(card.BaseCurrency), fc, string(card.LimitCurrency),
			int64(card.PerTxLimitMinor), int64(card.DailyLimitMinor), int64(card.MonthlyLimitMinor),
			card.BlockedMCCs, card.BlockedCountries, card.Status, time.Now().UTC(),
		))
	})

	mux.HandleFunc("POST /v1/cards/{id}/status", func(w http.ResponseWriter, r *http.Request) {
		cardID, err := uuid.Parse(r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusBadRequest, "INVALID_CARD_ID", "card id must be a valid UUID")
			return
		}
		var body struct {
			Status string `json:"status"`
		}
		if err := decodeStrictJSON(w, r, &body); err != nil {
			writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
			return
		}
		nextStatus := strings.ToUpper(strings.TrimSpace(body.Status))
		if nextStatus != "ACTIVE" && nextStatus != "FROZEN" && nextStatus != "CANCELLED" {
			writeError(w, http.StatusBadRequest, "INVALID_STATUS", "status must be ACTIVE, FROZEN, or CANCELLED")
			return
		}
		if err := authorization.SetCardStatus(r.Context(), pools.Worker, cardID, nextStatus); err != nil {
			switch {
			case errors.Is(err, authorization.ErrCardNotFound):
				writeError(w, http.StatusNotFound, "CARD_NOT_FOUND", err.Error())
			case errors.Is(err, authorization.ErrInvalidAuthRequest):
				writeError(w, http.StatusBadRequest, "INVALID_STATUS", err.Error())
			default:
				writeError(w, http.StatusInternalServerError, "UPDATE_CARD_FAILED", err.Error())
			}
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"card_id": cardID.String(), "status": strings.ToUpper(strings.TrimSpace(body.Status))})
	})

	mux.HandleFunc("GET /v1/authorizations", func(w http.ResponseWriter, r *http.Request) {
		limit := parseQueryInt(r, "limit", 50, 200)
		rows, err := pools.Worker.Query(r.Context(), `
			SELECT id, network, network_auth_id, card_id, merchant_id, mcc, merchant_country,
			       decision, status, response_code, decline_reason, auth_code,
			       merchant_amount_minor, merchant_currency,
			       funding_currency, authorized_amount_minor, remaining_hold_amount_minor,
			       captured_merchant_amount_minor, volatility_buffer_minor,
			       customer_rate_scaled, expires_at, created_at
			FROM public.card_authorizations
			ORDER BY created_at DESC, id DESC
			LIMIT $1
		`, limit)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error())
			return
		}
		defer rows.Close()

		type authItemDTO struct {
			ID                   string  `json:"id"`
			Network              string  `json:"network"`
			NetworkAuthID        string  `json:"network_auth_id"`
			CardID               string  `json:"card_id"`
			MerchantID           string  `json:"merchant_id"`
			MCC                  string  `json:"mcc"`
			MerchantCountry      string  `json:"merchant_country"`
			Decision             string  `json:"decision"`
			Status               string  `json:"status"`
			ResponseCode         string  `json:"response_code"`
			DeclineReason        *string `json:"decline_reason,omitempty"`
			AuthCode             *string `json:"auth_code,omitempty"`
			MerchantAmountMinor  string  `json:"merchant_amount_minor"`
			MerchantCurrency     string  `json:"merchant_currency"`
			FundingCurrency      *string `json:"funding_currency,omitempty"`
			AuthorizedMinor      string  `json:"authorized_amount_minor"`
			RemainingHoldMinor   string  `json:"remaining_hold_amount_minor"`
			CapturedMerchMinor   string  `json:"captured_merchant_amount_minor"`
			VolatilityBuffer     string  `json:"volatility_buffer_minor"`
			CustomerRateScaled   string  `json:"customer_rate_scaled"`
			ExpiresAt            string  `json:"expires_at"`
			CreatedAt            string  `json:"created_at"`
		}

		items := make([]authItemDTO, 0)
		for rows.Next() {
			var id, cardID uuid.UUID
			var network, netAuthID, mrcID, mcc, mrcCtry, decision, status, respCode, mrcCcy string
			var decReason, authCode, fundCcy *string
			var mAmt, aAmt, remHold, capMerch, volBuf, custRate int64
			var expiresAt, createdAt time.Time
			if err := rows.Scan(
				&id, &network, &netAuthID, &cardID, &mrcID, &mcc, &mrcCtry,
				&decision, &status, &respCode, &decReason, &authCode,
				&mAmt, &mrcCcy, &fundCcy, &aAmt, &remHold, &capMerch, &volBuf,
				&custRate, &expiresAt, &createdAt,
			); err != nil {
				writeError(w, http.StatusInternalServerError, "SCAN_ERROR", err.Error())
				return
			}
			var fc *string
			if fundCcy != nil {
				s := strings.TrimSpace(*fundCcy)
				fc = &s
			}
			items = append(items, authItemDTO{
				ID:                  id.String(),
				Network:             network,
				NetworkAuthID:       netAuthID,
				CardID:              cardID.String(),
				MerchantID:          mrcID,
				MCC:                 mcc,
				MerchantCountry:     strings.TrimSpace(mrcCtry),
				Decision:            decision,
				Status:              status,
				ResponseCode:        respCode,
				DeclineReason:       decReason,
				AuthCode:            authCode,
				MerchantAmountMinor: strconv.FormatInt(mAmt, 10),
				MerchantCurrency:    strings.TrimSpace(mrcCcy),
				FundingCurrency:     fc,
				AuthorizedMinor:     strconv.FormatInt(aAmt, 10),
				RemainingHoldMinor:  strconv.FormatInt(remHold, 10),
				CapturedMerchMinor:  strconv.FormatInt(capMerch, 10),
				VolatilityBuffer:    strconv.FormatInt(volBuf, 10),
				CustomerRateScaled:  strconv.FormatInt(custRate, 10),
				ExpiresAt:           expiresAt.UTC().Format(time.RFC3339),
				CreatedAt:           createdAt.UTC().Format(time.RFC3339),
			})
		}
		if err := rows.Err(); err != nil {
			writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": items})
	})

	mux.HandleFunc("POST /v1/authorizations", func(w http.ResponseWriter, r *http.Request) {
		authCtx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()

		idemKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
		if idemKey == "" {
			writeError(w, http.StatusBadRequest, "MISSING_IDEMPOTENCY_KEY", "Idempotency-Key header is required")
			return
		}

		var body authRequestDTO
		if err := decodeStrictJSON(w, r, &body); err != nil {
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

		res, err := authorization.Authorize(authCtx, pools.Auth, authorization.AuthRequest{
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
			var pgErr *pgconn.PgError
			switch {
			case errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &pgErr) && (pgErr.Code == "55P03" || pgErr.Code == "57014")):
				writeError(w, http.StatusServiceUnavailable, "AUTH_TIMEOUT", "authorization deadline exceeded")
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

	mux.HandleFunc("POST /v1/authorizations/{id}/fast-forward-expiry", func(w http.ResponseWriter, r *http.Request) {
		authID, err := uuid.Parse(r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusBadRequest, "INVALID_AUTH_ID", "authorization id must be a valid UUID")
			return
		}
		if err := authorization.FastForwardExpiry(r.Context(), pools.Worker, authID); err != nil {
			if errors.Is(err, authorization.ErrAuthNotFound) {
				writeError(w, http.StatusNotFound, "AUTH_NOT_FOUND", err.Error())
				return
			}
			writeError(w, http.StatusInternalServerError, "FAST_FORWARD_FAILED", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"authorization_id": authID.String(), "fast_forwarded": true})
	})

	mux.HandleFunc("POST /v1/authorizations/expire", func(w http.ResponseWriter, r *http.Request) {
		released, err := authorization.ExpireStaleHolds(r.Context(), pools.Worker, 100)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "EXPIRE_HOLDS_FAILED", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"expired_count": len(released), "items": released})
	})

	mux.HandleFunc("GET /v1/ledger/transactions", func(w http.ResponseWriter, r *http.Request) {
		limit := parseQueryInt(r, "limit", 30, 100)
		rows, err := pools.Worker.Query(r.Context(), `
			SELECT id, idempotency_key, transaction_type, reference_type, reference_id,
			       metadata, sealed, reverses_transaction_id, posted_at
			FROM public.ledger_transactions
			ORDER BY posted_at DESC, id DESC
			LIMIT $1
		`, limit)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error())
			return
		}
		defer rows.Close()

		type legDTO struct {
			AccountID   string `json:"account_id"`
			AccountCode string `json:"account_code"`
			Currency    string `json:"currency"`
			Direction   string `json:"direction"`
			AmountMinor string `json:"amount_minor"`
		}
		type txDTO struct {
			ID                    string          `json:"id"`
			IdempotencyKey        *string         `json:"idempotency_key,omitempty"`
			TransactionType       string          `json:"transaction_type"`
			ReferenceType         string          `json:"reference_type"`
			ReferenceID           string          `json:"reference_id"`
			Metadata              json.RawMessage `json:"metadata,omitempty"`
			Sealed                bool            `json:"sealed"`
			ReversesTransactionID *string         `json:"reverses_transaction_id,omitempty"`
			PostedAt              string          `json:"posted_at"`
			Legs                  []legDTO        `json:"legs"`
		}

		items := make([]txDTO, 0)
		txIndex := make(map[string]int)
		var txIDs []uuid.UUID

		for rows.Next() {
			var id uuid.UUID
			var revID *uuid.UUID
			var idemKey *string
			var meta json.RawMessage
			var txType, refType, refID string
			var sealed bool
			var postedAt time.Time
			if err := rows.Scan(&id, &idemKey, &txType, &refType, &refID, &meta, &sealed, &revID, &postedAt); err != nil {
				writeError(w, http.StatusInternalServerError, "SCAN_ERROR", err.Error())
				return
			}
			var revStr *string
			if revID != nil {
				s := revID.String()
				revStr = &s
			}
			txIndex[id.String()] = len(items)
			txIDs = append(txIDs, id)
			items = append(items, txDTO{
				ID:                    id.String(),
				IdempotencyKey:        idemKey,
				TransactionType:       txType,
				ReferenceType:         refType,
				ReferenceID:           refID,
				Metadata:              meta,
				Sealed:                sealed,
				ReversesTransactionID: revStr,
				PostedAt:              postedAt.UTC().Format(time.RFC3339),
				Legs:                  make([]legDTO, 0),
			})
		}
		if err := rows.Err(); err != nil {
			writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error())
			return
		}

		if len(txIDs) > 0 {
			legRows, err := pools.Worker.Query(r.Context(), `
				SELECT le.transaction_id, le.account_id, a.code, le.currency, le.direction, le.amount
				FROM public.ledger_entries le
				JOIN public.accounts a ON a.id = le.account_id
				WHERE le.transaction_id = ANY($1)
				ORDER BY le.transaction_id, le.direction DESC, a.code ASC
			`, txIDs)
			if err != nil {
				writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error())
				return
			}
			defer legRows.Close()
			for legRows.Next() {
				var tid, aid uuid.UUID
				var code, ccy, dir string
				var amt int64
				if err := legRows.Scan(&tid, &aid, &code, &ccy, &dir, &amt); err != nil {
					writeError(w, http.StatusInternalServerError, "SCAN_ERROR", err.Error())
					return
				}
				if idx, ok := txIndex[tid.String()]; ok {
					items[idx].Legs = append(items[idx].Legs, legDTO{
						AccountID:   aid.String(),
						AccountCode: code,
						Currency:    strings.TrimSpace(ccy),
						Direction:   dir,
						AmountMinor: strconv.FormatInt(amt, 10),
					})
				}
			}
			if err := legRows.Err(); err != nil {
				writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error())
				return
			}
		}

		writeJSON(w, http.StatusOK, map[string]any{"items": items})
	})

	mux.HandleFunc("POST /v1/clearing/batches", func(w http.ResponseWriter, r *http.Request) {
		var body clearing.ClearingBatchInput
		if err := decodeStrictJSON(w, r, &body); err != nil {
			writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
			return
		}
		stopAfter := parseQueryInt(r, "stop_after_line", 0, 10000)
		summary, err := clearing.IngestAndProcessBatch(r.Context(), pools.Worker, body, clearing.ProcessOptions{StopAfterLine: stopAfter})
		if err != nil {
			switch {
			case errors.Is(err, clearing.ErrInvalidBatch):
				writeError(w, http.StatusBadRequest, "INVALID_CLEARING_BATCH", err.Error())
			case errors.Is(err, clearing.ErrControlTotalMismatch):
				writeError(w, http.StatusUnprocessableEntity, "CONTROL_TOTAL_MISMATCH", err.Error())
			case errors.Is(err, clearing.ErrBatchQuarantined):
				writeError(w, http.StatusConflict, "CLEARING_BATCH_CONFLICT", err.Error())
			default:
				logger.Error("clearing batch error", "error", err)
				writeError(w, http.StatusInternalServerError, "CLEARING_FAILED", err.Error())
			}
			return
		}
		writeJSON(w, http.StatusOK, summary)
	})

	mux.HandleFunc("GET /v1/clearing/batches", func(w http.ResponseWriter, r *http.Request) {
		rows, err := pools.Worker.Query(r.Context(), `
			SELECT cb.id, cb.batch_id, cb.network, cb.settlement_date, cb.settlement_currency,
			       cb.record_count, cb.declared_net_settlement_minor, cb.posted_net_settlement_minor,
			       cb.excluded_net_settlement_minor, cb.status, cb.finalized_at, cb.created_at
			FROM public.clearing_batches cb
			ORDER BY cb.created_at DESC, cb.id DESC
			LIMIT 50
		`)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error())
			return
		}
		defer rows.Close()

		type batchDTO struct {
			ID               string  `json:"id"`
			BatchID          string  `json:"batch_id"`
			Network          string  `json:"network"`
			SettlementDate   string  `json:"settlement_date"`
			Currency         string  `json:"settlement_currency"`
			RecordCount      int     `json:"record_count"`
			DeclaredNetMinor string  `json:"declared_net_settlement_minor"`
			PostedNetMinor   string  `json:"posted_net_settlement_minor"`
			ExcludedNetMinor string  `json:"excluded_net_settlement_minor"`
			Status           string  `json:"status"`
			FinalizedAt      *string `json:"finalized_at,omitempty"`
			CreatedAt        string  `json:"created_at"`
		}
		items := make([]batchDTO, 0)
		for rows.Next() {
			var id uuid.UUID
			var batchID, network, ccy, status string
			var sDate, createdAt time.Time
			var finalizedAt *time.Time
			var recCount int
			var declNet, postNet, exclNet int64
			if err := rows.Scan(&id, &batchID, &network, &sDate, &ccy, &recCount, &declNet, &postNet, &exclNet, &status, &finalizedAt, &createdAt); err != nil {
				writeError(w, http.StatusInternalServerError, "SCAN_ERROR", err.Error())
				return
			}
			var finStr *string
			if finalizedAt != nil {
				s := finalizedAt.UTC().Format(time.RFC3339)
				finStr = &s
			}
			items = append(items, batchDTO{
				ID:               id.String(),
				BatchID:          batchID,
				Network:          network,
				SettlementDate:   sDate.Format("2006-01-02"),
				Currency:         strings.TrimSpace(ccy),
				RecordCount:      recCount,
				DeclaredNetMinor: strconv.FormatInt(declNet, 10),
				PostedNetMinor:   strconv.FormatInt(postNet, 10),
				ExcludedNetMinor: strconv.FormatInt(exclNet, 10),
				Status:           status,
				FinalizedAt:      finStr,
				CreatedAt:        createdAt.UTC().Format(time.RFC3339),
			})
		}
		if err := rows.Err(); err != nil {
			writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": items})
	})

	mux.HandleFunc("POST /v1/reconciliation/three-way", func(w http.ResponseWriter, r *http.Request) {
		var body threeWayRequestDTO
		if err := decodeStrictJSON(w, r, &body); err != nil {
			writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
			return
		}
		rep, err := reconciliation.ReconcileThreeWay(r.Context(), pools.Worker, body.BatchID, body.Advice, body.BankStatement)
		if err != nil {
			switch {
			case errors.Is(err, reconciliation.ErrConflictingEvidence):
				writeError(w, http.StatusConflict, "CONFLICTING_EVIDENCE", err.Error())
			case errors.Is(err, reconciliation.ErrInvalidEvidence):
				writeError(w, http.StatusBadRequest, "INVALID_EVIDENCE", err.Error())
			default:
				logger.Error("three-way reconciliation error", "error", err)
				writeError(w, http.StatusInternalServerError, "THREE_WAY_RECON_FAILED", err.Error())
			}
			return
		}
		writeJSON(w, http.StatusOK, rep)
	})

	mux.HandleFunc("GET /v1/reconciliation/breaks", func(w http.ResponseWriter, r *http.Request) {
		statusFilter := strings.TrimSpace(r.URL.Query().Get("status"))
		limit := parseQueryInt(r, "limit", 0, 2000)
		items, err := reconciliation.ListBreaksLimited(r.Context(), pools.Worker, statusFilter, limit)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error())
			return
		}
		if items == nil {
			items = []reconciliation.BreakItem{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": items})
	})

	mux.HandleFunc("POST /v1/reconciliation/breaks/{id}/resolve", func(w http.ResponseWriter, r *http.Request) {
		idemKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
		if idemKey == "" {
			writeError(w, http.StatusBadRequest, "MISSING_IDEMPOTENCY_KEY", "Idempotency-Key header is required")
			return
		}
		breakID, err := uuid.Parse(r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusBadRequest, "INVALID_BREAK_ID", "break id must be a valid UUID")
			return
		}
		var body resolveBreakDTO
		if err := decodeStrictJSON(w, r, &body); err != nil {
			writeError(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
			return
		}
		if body.ExpectedVersion == nil || strings.TrimSpace(body.Action) == "" ||
			strings.TrimSpace(body.ActorID) == "" || strings.TrimSpace(body.ReasonCode) == "" {
			writeError(w, http.StatusBadRequest, "MISSING_REQUIRED_FIELDS", "action, expected_version, actor_id, and reason_code are required")
			return
		}

		canonical, _ := json.Marshal(body)
		sum := sha256.Sum256(canonical)

		item, err := reconciliation.ResolveBreak(r.Context(), pools.Worker, breakID, reconciliation.ResolveBreakRequest{
			Action:          body.Action,
			ExpectedVersion: *body.ExpectedVersion,
			ActorID:         body.ActorID,
			ReasonCode:      body.ReasonCode,
			Note:            body.Note,
			IdempotencyKey:  idemKey,
			RequestHash:     sum[:],
		})
		if err != nil {
			switch {
			case errors.Is(err, reconciliation.ErrBreakNotFound):
				writeError(w, http.StatusNotFound, "BREAK_NOT_FOUND", err.Error())
			case errors.Is(err, reconciliation.ErrVersionConflict), errors.Is(err, reconciliation.ErrAlreadyResolved):
				writeError(w, http.StatusConflict, "BREAK_CONFLICT", err.Error())
			case errors.Is(err, reconciliation.ErrIdempotencyMismatch):
				writeError(w, http.StatusUnprocessableEntity, "IDEMPOTENCY_PAYLOAD_MISMATCH", err.Error())
			case errors.Is(err, reconciliation.ErrInvalidAction):
				writeError(w, http.StatusBadRequest, "INVALID_ACTION", err.Error())
			default:
				logger.Error("resolve break error", "error", err)
				writeError(w, http.StatusInternalServerError, "RESOLVE_FAILED", err.Error())
			}
			return
		}
		if item.IdempotentReplayed {
			w.Header().Set("Idempotent-Replayed", "true")
		}
		writeJSON(w, http.StatusOK, item)
	})

	mux.HandleFunc("GET /v1/webhooks/deliveries", func(w http.ResponseWriter, r *http.Request) {
		limit := parseQueryInt(r, "limit", 50, 200)
		items, err := webhooks.ListDeliveries(r.Context(), pools.Worker, limit)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error())
			return
		}
		if items == nil {
			items = []webhooks.DeliveryView{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": items})
	})

	mux.HandleFunc("POST /v1/webhooks/deliveries/{id}/replay", func(w http.ResponseWriter, r *http.Request) {
		delID, err := uuid.Parse(r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusBadRequest, "INVALID_DELIVERY_ID", "delivery id must be a valid UUID")
			return
		}
		view, err := webhooks.ReplayDelivery(r.Context(), pools.Worker, delID)
		if err != nil {
			switch {
			case errors.Is(err, webhooks.ErrDeliveryNotFound):
				writeError(w, http.StatusNotFound, "DELIVERY_NOT_FOUND", err.Error())
			case errors.Is(err, webhooks.ErrDeliveryNotInDLQ):
				writeError(w, http.StatusConflict, "DELIVERY_NOT_IN_DLQ", err.Error())
			default:
				writeError(w, http.StatusInternalServerError, "REPLAY_FAILED", err.Error())
			}
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{
			"delivery_id":     view.ID,
			"id":              view.ID,
			"outbox_event_id": view.OutboxEventID,
			"endpoint_id":     view.EndpointID,
			"event_type":      view.EventType,
			"url":             view.URL,
			"status":          view.Status,
			"attempt_count":   view.AttemptCount,
			"next_attempt_at": view.NextAttemptAt,
		})
	})

	mux.HandleFunc("GET /v1/webhooks/receipts", func(w http.ResponseWriter, r *http.Request) {
		limit := parseQueryInt(r, "limit", 50, 200)
		items, err := webhooks.ListMockReceipts(r.Context(), pools.Worker, limit)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error())
			return
		}
		if items == nil {
			items = []webhooks.MockReceiptView{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": items})
	})

	mux.HandleFunc("POST /v1/webhooks/pump", func(w http.ResponseWriter, r *http.Request) {
		fanned, err := webhooks.FanOutOutbox(r.Context(), pools.Worker, 100)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "FANOUT_FAILED", err.Error())
			return
		}
		stats, err := webhooks.DeliverDueBatch(r.Context(), pools.Worker, nil, webhooks.DeliverOptions{Limit: 50})
		if err != nil {
			writeError(w, http.StatusInternalServerError, "DELIVERY_PUMP_FAILED", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"fanned_out":      fanned,
			"claimed":         stats.Claimed,
			"delivered":       stats.Delivered,
			"retried":         stats.Retried,
			"dead_lettered":   stats.DeadLettered,
			"lease_conflicts": stats.LeaseConflicts,
		})
	})

	mux.Handle("POST /internal/mock-webhook-receiver", mockReceiver)

	mux.HandleFunc("GET /v1/lab/webhook-outage", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]bool{"outage": mockReceiver.IsOutage()})
	})

	mux.HandleFunc("POST /v1/lab/webhook-outage", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Outage *bool `json:"outage"`
		}
		if err := decodeStrictJSON(w, r, &body); err != nil || body.Outage == nil {
			writeError(w, http.StatusBadRequest, "INVALID_JSON", "boolean outage field is required")
			return
		}
		mockReceiver.SetOutage(*body.Outage)
		writeJSON(w, http.StatusOK, map[string]bool{"outage": mockReceiver.IsOutage()})
	})

	mux.HandleFunc("POST /v1/lab/run/{scenario}", func(w http.ResponseWriter, r *http.Request) {
		sc := r.PathValue("scenario")
		runCtx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()

		var (
			rep chaos.ScenarioReport
			err error
		)
		switch sc {
		case "double-spend-storm":
			rep, err = chaos.RunDoubleSpendStorm(runCtx, pools)
		case "idempotency-race-tamper":
			rep, err = chaos.RunIdempotencyRaceTamper(runCtx, pools)
		case "deadlock-torture":
			rep, err = chaos.RunDeadlockTorture(runCtx, pools)
		case "clearing-crash-3way":
			rep, err = chaos.RunClearingCrashThreeWay(runCtx, pools)
		case "webhook-crash-dedup":
			rep, err = chaos.RunWebhookCrashDedup(runCtx, pools)
		default:
			writeError(w, http.StatusNotFound, "UNKNOWN_SCENARIO", "unknown chaos scenario "+sc)
			return
		}
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{
				"report": rep,
				"error":  err.Error(),
			})
			return
		}
		writeJSON(w, http.StatusOK, rep)
	})

	return withCORS(mux)
}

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

func cardToDTO(
	id, orgID uuid.UUID, holder, last4, baseCcy string, fallbacks []string, limCcy string,
	perTx, daily, monthly int64, mccs, countries []string, status string, createdAt time.Time,
) cardDTO {
	for i := range fallbacks {
		fallbacks[i] = strings.TrimSpace(fallbacks[i])
	}
	for i := range countries {
		countries[i] = strings.TrimSpace(countries[i])
	}
	return cardDTO{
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
	}
}

func withCORS(next http.Handler) http.Handler {
	allowedOrigin := strings.TrimSpace(os.Getenv("CORS_ORIGIN"))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Vary", "Origin")
		origin := r.Header.Get("Origin")
		if origin != "" {
			if origin == "http://localhost:3000" || origin == "http://127.0.0.1:3000" || (allowedOrigin != "" && origin == allowedOrigin) {
				w.Header().Set("Access-Control-Allow-Origin", origin)
				w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
				w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Idempotency-Key")
				w.Header().Set("Access-Control-Expose-Headers", "Idempotent-Replayed, Retry-After")
			}
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func decodeStrictJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return errors.New("unexpected trailing JSON data")
	}
	return nil
}

func parseQueryInt(r *http.Request, key string, defVal, maxVal int) int {
	raw := strings.TrimSpace(r.URL.Query().Get(key))
	if raw == "" {
		return defVal
	}
	v, err := strconv.Atoi(raw)
	if err != nil || v <= 0 {
		return defVal
	}
	if maxVal > 0 && v > maxVal {
		return maxVal
	}
	return v
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]string{"code": code, "message": msg})
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

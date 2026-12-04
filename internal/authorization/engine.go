package authorization

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/NachoEstevo/clearline/internal/fx"
	"github.com/NachoEstevo/clearline/internal/ledger"
	"github.com/NachoEstevo/clearline/internal/postgres"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const authEndpointScope = "POST:/v1/authorizations"

type pocketBalance struct {
	AccountID        uuid.UUID
	Currency         ledger.Currency
	Status           string
	PostedBalance    ledger.MinorUnits
	PendingDebit     ledger.MinorUnits
	AvailableBalance ledger.MinorUnits
}

// Authorize evaluates card controls, rolling spend windows, and multi-currency
// Auto-FX fallback inside a bounded READ COMMITTED transaction following Clearline's
// global lock hierarchy:
//
//	(1a) pg_try_advisory_xact_lock (HTTP idempotency, non-blocking)
//	(1b) pg_advisory_xact_lock (domain network identity serialization)
//	(2)  card_spend_windows (ORDER BY card_id, window_type, window_start ASC)
//	(3)  cards (FOR NO KEY UPDATE — compatible with FK KEY SHARE, serializes with SetCardStatus)
//	(4)  eligible account_balances + accounts (ORDER BY is_system_account ASC, account_id ASC)
func Authorize(ctx context.Context, pool *pgxpool.Pool, req AuthRequest) (AuthResponse, error) {
	started := time.Now()
	if err := validateAuthRequest(&req); err != nil {
		return AuthResponse{}, err
	}

	reqHash, err := canonicalAuthHash(req)
	if err != nil {
		return AuthResponse{}, fmt.Errorf("hash auth request: %w", err)
	}

	var resp AuthResponse
	err = postgres.WithAuthTx(ctx, pool, 1500*time.Millisecond, 2500*time.Millisecond, func(tx pgx.Tx) error {
		var orgID uuid.UUID
		if err := tx.QueryRow(ctx, `SELECT organization_id FROM public.cards WHERE id = $1`, req.CardID).Scan(&orgID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return fmt.Errorf("%w: %s", ErrCardNotFound, req.CardID)
			}
			return fmt.Errorf("lookup card org: %w", err)
		}

		// Layer 1: Non-blocking HTTP idempotency via transaction-scoped advisory lock.
		if req.HTTPIdempotencyKey != "" {
			lockScope := fmt.Sprintf("%s:%s:%s", orgID.String(), authEndpointScope, req.HTTPIdempotencyKey)
			var acquired bool
			if err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock(hashtextextended($1, 0))`, lockScope).Scan(&acquired); err != nil {
				return fmt.Errorf("acquire http idempotency lock: %w", err)
			}
			if !acquired {
				return ErrIdempotencyInFlight
			}

			var storedHash []byte
			var storedBody []byte
			err := tx.QueryRow(ctx, `
				SELECT request_hash, response_body
				FROM public.idempotency_keys
				WHERE organization_id = $1 AND endpoint = $2 AND idempotency_key = $3
			`, orgID, authEndpointScope, req.HTTPIdempotencyKey).Scan(&storedHash, &storedBody)
			if err == nil {
				if !bytes.Equal(storedHash, reqHash) {
					return ErrIdempotencyPayloadMismatch
				}
				if err := json.Unmarshal(storedBody, &resp); err != nil {
					return fmt.Errorf("unmarshal cached idempotency response: %w", err)
				}
				resp.IdempotentReplayed = true
				resp.DurationMS = time.Since(started).Milliseconds()
				return nil
			} else if !errors.Is(err, pgx.ErrNoRows) {
				return fmt.Errorf("lookup idempotency_keys: %w", err)
			}
		}

		// Deterministic concurrency-test hook invoked while HTTP advisory lock is held.
		if req.InFlightHook != nil {
			req.InFlightHook()
		}

		// Layer 2: Serialize concurrent retries sharing the same domain network identity
		// even when arriving with distinct HTTP Idempotency-Keys.
		netLockKey := fmt.Sprintf("net:%s:%s", req.Network, req.NetworkAuthID)
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, netLockKey); err != nil {
			return fmt.Errorf("acquire network identity lock: %w", err)
		}

		existing, found, err := loadCanonicalByNetworkID(ctx, tx, req.Network, req.NetworkAuthID, orgID, reqHash)
		if err != nil {
			return err
		}
		if found {
			existing.IdempotentReplayed = true
			existing.DurationMS = time.Since(started).Milliseconds()
			if req.HTTPIdempotencyKey != "" {
				if err := saveHTTPIdempotency(ctx, tx, orgID, req.HTTPIdempotencyKey, reqHash, existing); err != nil {
					return err
				}
			}
			resp = existing
			return nil
		}

		nowUTC := time.Now().UTC()
		dailyStart := time.Date(nowUTC.Year(), nowUTC.Month(), nowUTC.Day(), 0, 0, 0, 0, time.UTC)
		monthlyStart := time.Date(nowUTC.Year(), nowUTC.Month(), 1, 0, 0, 0, 0, time.UTC)

		// Pre-lock deterministic spend-window row creation.
		if _, err := tx.Exec(ctx, `
			INSERT INTO public.card_spend_windows (card_id, window_type, window_start, currency)
			SELECT c.id, v.wtype, v.wstart, c.limit_currency
			FROM public.cards c
			CROSS JOIN (VALUES ('DAILY', $2::timestamptz), ('MONTHLY', $3::timestamptz)) AS v(wtype, wstart)
			WHERE c.id = $1
			ON CONFLICT (card_id, window_type, window_start) DO NOTHING
		`, req.CardID, dailyStart, monthlyStart); err != nil {
			return fmt.Errorf("ensure spend windows: %w", err)
		}

		// Level 2: Lock spend windows in canonical ascending order.
		var dailySpent, monthlySpent ledger.MinorUnits
		wRows, err := tx.Query(ctx, `
			SELECT window_type, spent_minor
			FROM public.card_spend_windows
			WHERE card_id = $1
			  AND ((window_type = 'DAILY' AND window_start = $2) OR (window_type = 'MONTHLY' AND window_start = $3))
			ORDER BY card_id ASC, window_type ASC, window_start ASC
			FOR UPDATE
		`, req.CardID, dailyStart, monthlyStart)
		if err != nil {
			return fmt.Errorf("lock spend windows: %w", err)
		}
		for wRows.Next() {
			var wType string
			var spent ledger.MinorUnits
			if err := wRows.Scan(&wType, &spent); err != nil {
				wRows.Close()
				return fmt.Errorf("scan spend window: %w", err)
			}
			if wType == "DAILY" {
				dailySpent = spent
			} else if wType == "MONTHLY" {
				monthlySpent = spent
			}
		}
		if err := wRows.Err(); err != nil {
			wRows.Close()
			return fmt.Errorf("iterate spend windows: %w", err)
		}
		wRows.Close()

		// Level 3: Lock card row using FOR NO KEY UPDATE (deadlock-free with FK KEY SHARE).
		card, err := lockCardForUpdate(ctx, tx, req.CardID)
		if err != nil {
			return err
		}

		// Level 4: Lock only eligible customer operating + overdraft accounts in global canonical order.
		candidates := buildCandidateCurrencies(req.MerchantCurrency, card.FallbackCurrencies, card.BaseCurrency)
		pockets, overdrafts, err := lockEligibleOrgPockets(ctx, tx, card.OrganizationID, candidates)
		if err != nil {
			return err
		}

		// Evaluate policy & Auto-FX fallback.
		eval, err := evaluateAuthorization(ctx, tx, req, card, dailySpent, monthlySpent, candidates, pockets, overdrafts)
		if err != nil {
			return err
		}

		authID, err := uuid.NewV7()
		if err != nil {
			return fmt.Errorf("generate authorization uuid v7: %w", err)
		}

		if eval.Decision == DecisionApproved {
			if _, err := tx.Exec(ctx, `
				UPDATE public.account_balances
				SET pending_debit_total = pending_debit_total + $1,
				    updated_at = now()
				WHERE account_id = $2
			`, int64(eval.HoldAmountMinor), eval.FundingAccountID); err != nil {
				return fmt.Errorf("increment pending_debit_total: %w", err)
			}

			if _, err := tx.Exec(ctx, `
				UPDATE public.card_spend_windows
				SET spent_minor = spent_minor + $1
				WHERE card_id = $2
				  AND ((window_type = 'DAILY' AND window_start = $3) OR (window_type = 'MONTHLY' AND window_start = $4))
			`, int64(eval.LimitAmountMinor), card.ID, dailyStart, monthlyStart); err != nil {
				return fmt.Errorf("increment spend windows: %w", err)
			}
		}

		var fundingAccountPtr *uuid.UUID
		var fundingCcyPtr *string
		if eval.Decision == DecisionApproved {
			id := eval.FundingAccountID
			cStr := string(eval.FundingCurrency)
			fundingAccountPtr = &id
			fundingCcyPtr = &cStr
		}

		status := StatusDeclined
		if eval.Decision == DecisionApproved {
			status = StatusAuthorized
		}
		expiresAt := nowUTC.Add(DefaultHoldTTL)
		var dailyPtr, monthlyPtr *time.Time
		var remainingLimit ledger.MinorUnits
		if eval.Decision == DecisionApproved {
			dailyPtr = &dailyStart
			monthlyPtr = &monthlyStart
			remainingLimit = eval.LimitAmountMinor
		}

		resp = AuthResponse{
			AuthorizationID:       authID,
			Network:               req.Network,
			NetworkAuthID:         req.NetworkAuthID,
			CardID:                card.ID,
			Decision:              eval.Decision,
			Status:                status,
			ResponseCode:          eval.ResponseCode,
			DeclineReason:         eval.DeclineReason,
			AuthCode:              eval.AuthCode,
			FundingAccountID:      fundingAccountPtr,
			FundingCurrency:       eval.FundingCurrency,
			HoldAmountMinor:       eval.HoldAmountMinor,
			VolatilityBufferMinor: eval.VolatilityBufferMinor,
			CustomerRateScaled:    eval.Quote.CustomerRateScaled,
			IdempotentReplayed:    false,
			DurationMS:            time.Since(started).Milliseconds(),
		}
		initialRespJSON, err := json.Marshal(resp)
		if err != nil {
			return fmt.Errorf("marshal initial decision response: %w", err)
		}

		_, err = tx.Exec(ctx, `
			INSERT INTO public.card_authorizations (
				id, network, network_auth_id, card_id, organization_id,
				merchant_id, mcc, merchant_country,
				funding_account_id, merchant_currency, merchant_amount_minor,
				funding_currency, authorized_amount_minor, remaining_hold_amount_minor,
				status, decision, response_code, decline_reason, auth_code,
				fx_quote_id, mid_rate_scaled, customer_rate_scaled, spread_bps,
				volatility_buffer_minor, limit_currency, limit_amount_minor, remaining_limit_amount_minor,
				daily_window_start, monthly_window_start, expires_at,
				canonical_request_hash, initial_decision_response
			)
			VALUES (
				$1, $2, $3, $4, $5,
				$6, $7, $8,
				$9, $10, $11,
				$12, $13, $14,
				$15, $16, $17, $18, $19,
				$20, $21, $22, $23,
				$24, $25, $26, $27,
				$28, $29, $30,
				$31, $32
			)
		`,
			authID, req.Network, req.NetworkAuthID, card.ID, card.OrganizationID,
			req.MerchantID, req.MCC, req.MerchantCountry,
			fundingAccountPtr, string(req.MerchantCurrency), int64(req.MerchantAmount),
			fundingCcyPtr, int64(eval.AuthorizedAmountMinor), int64(eval.HoldAmountMinor),
			status, eval.Decision, eval.ResponseCode, eval.DeclineReason, eval.AuthCode,
			eval.Quote.QuoteID, eval.Quote.MidRateScaled, eval.Quote.CustomerRateScaled, eval.Quote.SpreadBps,
			int64(eval.VolatilityBufferMinor), string(card.LimitCurrency), int64(eval.LimitAmountMinor), int64(remainingLimit),
			dailyPtr, monthlyPtr, expiresAt,
			reqHash, initialRespJSON,
		)
		if err != nil {
			return fmt.Errorf("insert card_authorization: %w", err)
		}

		if eval.Decision == DecisionApproved {
			evtID, _ := uuid.NewV7()
			if _, err := tx.Exec(ctx, `
				INSERT INTO public.card_authorization_events (id, authorization_id, event_type, delta_hold_minor, metadata)
				VALUES ($1, $2, 'HOLD_CREATED', $3, $4)
			`, evtID, authID, int64(eval.HoldAmountMinor), mustJSON(map[string]any{
				"funding_currency":  eval.FundingCurrency,
				"volatility_buffer": eval.VolatilityBufferMinor,
			})); err != nil {
				return fmt.Errorf("insert card_authorization_event: %w", err)
			}
		}

		outboxType := "card.authorization.declined"
		if eval.Decision == DecisionApproved {
			outboxType = "card.authorization.approved"
		}
		if err := insertOutboxEvent(ctx, tx, card.OrganizationID, "card_authorization", authID, outboxType, resp); err != nil {
			return err
		}

		if req.HTTPIdempotencyKey != "" {
			if err := saveHTTPIdempotency(ctx, tx, orgID, req.HTTPIdempotencyKey, reqHash, resp); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return AuthResponse{}, err
	}

	resp.DurationMS = time.Since(started).Milliseconds()
	return resp, nil
}

// ReverseAuthorization releases an active operational hold and credits back the outstanding
// spend window reservation using the global lock hierarchy.
func ReverseAuthorization(ctx context.Context, pool *pgxpool.Pool, authID uuid.UUID, reason string) (ReleaseResult, error) {
	return releaseHold(ctx, pool, authID, StatusReversed, "HOLD_REVERSED", "card.authorization.reversed", reason)
}

// FastForwardExpiry sets an authorization's expires_at into the past so deterministic
// expiry sweeper demos and tests can run without waiting 7 days.
func FastForwardExpiry(ctx context.Context, pool *pgxpool.Pool, authID uuid.UUID) error {
	res, err := pool.Exec(ctx, `
		UPDATE public.card_authorizations
		SET expires_at = now() - interval '1 minute',
		    updated_at = now()
		WHERE id = $1
	`, authID)
	if err != nil {
		return err
	}
	if res.RowsAffected() == 0 {
		return fmt.Errorf("%w: %s", ErrAuthNotFound, authID)
	}
	return nil
}

// ExpireStaleHolds sweeps up to limit expired holds using the exact global lock order
// and re-checks status after locking to remain race-safe against concurrent clearings/reversals.
func ExpireStaleHolds(ctx context.Context, pool *pgxpool.Pool, limit int) ([]ReleaseResult, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := pool.Query(ctx, `
		SELECT id
		FROM public.card_authorizations
		WHERE status IN ('AUTHORIZED', 'PARTIALLY_CAPTURED')
		  AND expires_at <= now()
		ORDER BY expires_at ASC
		LIMIT $1
	`, limit)
	if err != nil {
		return nil, fmt.Errorf("select expired authorizations: %w", err)
	}
	var ids []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	var results []ReleaseResult
	for _, id := range ids {
		res, err := releaseHold(ctx, pool, id, StatusExpired, "HOLD_EXPIRED", "card.authorization.expired", "hold_ttl_expired")
		if err != nil {
			return results, err
		}
		if !res.NoOp {
			results = append(results, res)
		}
	}
	return results, nil
}

func releaseHold(
	ctx context.Context,
	pool *pgxpool.Pool,
	authID uuid.UUID,
	uncapturedTargetStatus string,
	eventType string,
	outboxType string,
	reason string,
) (ReleaseResult, error) {
	var res ReleaseResult
	err := postgres.WithWorkerTx(ctx, pool, func(tx pgx.Tx) error {
		var cardID uuid.UUID
		var dailyStart, monthlyStart *time.Time
		err := tx.QueryRow(ctx, `
			SELECT card_id, daily_window_start, monthly_window_start
			FROM public.card_authorizations
			WHERE id = $1
		`, authID).Scan(&cardID, &dailyStart, &monthlyStart)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return fmt.Errorf("%w: %s", ErrAuthNotFound, authID)
			}
			return fmt.Errorf("peek authorization %s: %w", authID, err)
		}

		// Level 2: Lock original spend windows first (matches Authorize lock order).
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
				return fmt.Errorf("lock spend windows for release: %w", err)
			}
			wRows.Close()
		}

		// Level 3: Lock authorization row and re-check status/remaining hold under lock.
		var orgID uuid.UUID
		var status string
		var fundingAccountID *uuid.UUID
		var remainingHold, capturedMerch, remainingLimit ledger.MinorUnits
		err = tx.QueryRow(ctx, `
			SELECT organization_id, status, funding_account_id,
			       remaining_hold_amount_minor, captured_merchant_amount_minor, remaining_limit_amount_minor
			FROM public.card_authorizations
			WHERE id = $1
			FOR UPDATE
		`, authID).Scan(&orgID, &status, &fundingAccountID, &remainingHold, &capturedMerch, &remainingLimit)
		if err != nil {
			return fmt.Errorf("lock authorization %s: %w", authID, err)
		}

		if (status != StatusAuthorized && status != StatusPartiallyCaptured) || remainingHold == 0 || fundingAccountID == nil {
			res = ReleaseResult{
				AuthorizationID: authID,
				PreviousStatus:  status,
				NewStatus:       status,
				ReleasedMinor:   0,
				NoOp:            true,
			}
			return nil
		}

		// Level 4: Lock funding account in canonical global order.
		if _, err := ledger.LockAccounts(ctx, tx, []uuid.UUID{*fundingAccountID}); err != nil {
			return err
		}

		tag, err := tx.Exec(ctx, `
			UPDATE public.account_balances
			SET pending_debit_total = pending_debit_total - $1,
			    updated_at = now()
			WHERE account_id = $2
			  AND pending_debit_total >= $1
		`, int64(remainingHold), *fundingAccountID)
		if err != nil {
			return fmt.Errorf("decrement pending_debit_total: %w", err)
		}
		if tag.RowsAffected() != 1 {
			return fmt.Errorf("pending_debit_total underflow guard tripped for account %s", *fundingAccountID)
		}

		// Credit back the exact remaining uncaptured spend-window reservation.
		if remainingLimit > 0 && dailyStart != nil && monthlyStart != nil {
			wTag, err := tx.Exec(ctx, `
				UPDATE public.card_spend_windows
				SET spent_minor = spent_minor - $1
				WHERE card_id = $2
				  AND ((window_type = 'DAILY' AND window_start = $3) OR (window_type = 'MONTHLY' AND window_start = $4))
				  AND spent_minor >= $1
			`, int64(remainingLimit), cardID, *dailyStart, *monthlyStart)
			if err != nil {
				return fmt.Errorf("credit back spend windows: %w", err)
			}
			if wTag.RowsAffected() != 2 {
				return fmt.Errorf("expected 2 spend windows credited back for auth %s, updated %d", authID, wTag.RowsAffected())
			}
		}

		newStatus := uncapturedTargetStatus
		if capturedMerch > 0 {
			newStatus = StatusCaptured
		}

		if _, err := tx.Exec(ctx, `
			UPDATE public.card_authorizations
			SET remaining_hold_amount_minor = 0,
			    remaining_limit_amount_minor = 0,
			    status = $2,
			    version = version + 1,
			    updated_at = now()
			WHERE id = $1
		`, authID, newStatus); err != nil {
			return fmt.Errorf("update authorization status: %w", err)
		}

		evtID, _ := uuid.NewV7()
		if _, err := tx.Exec(ctx, `
			INSERT INTO public.card_authorization_events (id, authorization_id, event_type, delta_hold_minor, metadata)
			VALUES ($1, $2, $3, $4, $5)
		`, evtID, authID, eventType, -int64(remainingHold), mustJSON(map[string]any{"reason": reason})); err != nil {
			return fmt.Errorf("insert release event: %w", err)
		}

		res = ReleaseResult{
			AuthorizationID: authID,
			PreviousStatus:  status,
			NewStatus:       newStatus,
			ReleasedMinor:   remainingHold,
			NoOp:            false,
		}
		return insertOutboxEvent(ctx, tx, orgID, "card_authorization", authID, outboxType, res)
	})
	return res, err
}

type authEvaluation struct {
	Decision              string
	ResponseCode          string
	DeclineReason         *string
	AuthCode              *string
	FundingAccountID      uuid.UUID
	FundingCurrency       ledger.Currency
	AuthorizedAmountMinor ledger.MinorUnits
	HoldAmountMinor       ledger.MinorUnits
	VolatilityBufferMinor ledger.MinorUnits
	LimitAmountMinor      ledger.MinorUnits
	Quote                 fx.QuoteSnapshot
}

func evaluateAuthorization(
	ctx context.Context,
	tx pgx.Tx,
	req AuthRequest,
	card Card,
	dailySpent ledger.MinorUnits,
	monthlySpent ledger.MinorUnits,
	candidates []ledger.Currency,
	pockets map[ledger.Currency]pocketBalance,
	overdrafts map[ledger.Currency]ledger.MinorUnits,
) (authEvaluation, error) {
	defaultQuote := fx.QuoteSnapshot{
		MerchantCurrency:   req.MerchantCurrency,
		FundingCurrency:    card.BaseCurrency,
		MidRateScaled:      fx.RateScale,
		CustomerRateScaled: fx.RateScale,
		SpreadBps:          0,
	}

	decline := func(code, reason string) authEvaluation {
		return authEvaluation{
			Decision:              DecisionDeclined,
			ResponseCode:          code,
			DeclineReason:         &reason,
			FundingCurrency:       card.BaseCurrency,
			AuthorizedAmountMinor: req.MerchantAmount,
			HoldAmountMinor:       0,
			Quote:                 defaultQuote,
		}
	}

	if card.Status != "ACTIVE" {
		reason := "CARD_" + card.Status
		return decline(RespCardRestricted, reason), nil
	}
	if containsString(card.BlockedMCCs, req.MCC) {
		return decline(RespPolicyBlocked, "MCC_BLOCKED"), nil
	}
	if containsString(card.BlockedCountries, req.MerchantCountry) {
		return decline(RespPolicyBlocked, "COUNTRY_BLOCKED"), nil
	}

	limitQuote, err := fx.GetQuote(ctx, tx, req.MerchantCurrency, card.LimitCurrency)
	if err != nil {
		if errors.Is(err, fx.ErrQuoteUnavailable) {
			return decline(RespFXUnavailable, "FX_RATE_UNAVAILABLE"), nil
		}
		return authEvaluation{}, err
	}
	limitAmt, err := fx.ConvertCeil(req.MerchantAmount, limitQuote.MidRateScaled, req.MerchantCurrency, card.LimitCurrency)
	if err != nil {
		if errors.Is(err, fx.ErrFXOverflow) {
			return decline(RespSpendLimitExceeded, "SPEND_LIMIT_EXCEEDED"), nil
		}
		return authEvaluation{}, err
	}

	dailyProjected, err := ledger.CheckedAddMinorUnits(dailySpent, limitAmt)
	if err != nil {
		return decline(RespSpendLimitExceeded, "SPEND_LIMIT_EXCEEDED"), nil
	}
	monthlyProjected, err := ledger.CheckedAddMinorUnits(monthlySpent, limitAmt)
	if err != nil {
		return decline(RespSpendLimitExceeded, "SPEND_LIMIT_EXCEEDED"), nil
	}
	if limitAmt > card.PerTxLimitMinor || dailyProjected > card.DailyLimitMinor || monthlyProjected > card.MonthlyLimitMinor {
		return decline(RespSpendLimitExceeded, "SPEND_LIMIT_EXCEEDED"), nil
	}

	sawFXUnavailable := false
	for _, ccy := range candidates {
		pocket, ok := pockets[ccy]
		if !ok || pocket.Status != "ACTIVE" {
			continue
		}
		q, err := fx.GetQuote(ctx, tx, req.MerchantCurrency, ccy)
		if err != nil {
			if errors.Is(err, fx.ErrQuoteUnavailable) {
				sawFXUnavailable = true
				continue
			}
			return authEvaluation{}, err
		}

		var baseAmt, bufAmt ledger.MinorUnits
		if ccy == req.MerchantCurrency {
			baseAmt = req.MerchantAmount
			bufAmt = 0
		} else {
			baseAmt, err = fx.ConvertCeil(req.MerchantAmount, q.CustomerRateScaled, req.MerchantCurrency, ccy)
			if err != nil {
				if errors.Is(err, fx.ErrFXOverflow) {
					continue
				}
				return authEvaluation{}, err
			}
			bufAmt, err = fx.ComputeVolatilityBuffer(baseAmt, fx.DefaultVolatilityBufferBps)
			if err != nil {
				if errors.Is(err, fx.ErrFXOverflow) {
					continue
				}
				return authEvaluation{}, err
			}
		}

		holdAmt, err := ledger.CheckedAddMinorUnits(baseAmt, bufAmt)
		if err != nil {
			continue
		}
		ovd := overdrafts[ccy]
		effectiveAvail, err := ledger.CheckedSubMinorUnits(pocket.AvailableBalance, ovd)
		if err != nil {
			continue
		}
		if effectiveAvail >= holdAmt {
			code := fmt.Sprintf("A%s", strings.ToUpper(uuid.NewString()[:5]))
			return authEvaluation{
				Decision:              DecisionApproved,
				ResponseCode:          RespApproved,
				AuthCode:              &code,
				FundingAccountID:      pocket.AccountID,
				FundingCurrency:       ccy,
				AuthorizedAmountMinor: baseAmt,
				HoldAmountMinor:       holdAmt,
				VolatilityBufferMinor: bufAmt,
				LimitAmountMinor:      limitAmt,
				Quote:                 q,
			}, nil
		}
	}

	if sawFXUnavailable {
		return decline(RespFXUnavailable, "FX_RATE_UNAVAILABLE"), nil
	}
	return decline(RespInsufficientFunds, "INSUFFICIENT_FUNDS"), nil
}

func lockCardForUpdate(ctx context.Context, tx pgx.Tx, cardID uuid.UUID) (Card, error) {
	var c Card
	var rawFallbacks, rawMCCs, rawCountries []string
	err := tx.QueryRow(ctx, `
		SELECT id, organization_id, cardholder_name, last4,
		       base_currency, fallback_currencies, limit_currency,
		       per_tx_limit_minor, daily_limit_minor, monthly_limit_minor,
		       blocked_mccs, blocked_countries, status, created_at
		FROM public.cards
		WHERE id = $1
		FOR NO KEY UPDATE
	`, cardID).Scan(
		&c.ID, &c.OrganizationID, &c.CardholderName, &c.Last4,
		&c.BaseCurrency, &rawFallbacks, &c.LimitCurrency,
		&c.PerTxLimitMinor, &c.DailyLimitMinor, &c.MonthlyLimitMinor,
		&rawMCCs, &rawCountries, &c.Status, &c.CreatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Card{}, fmt.Errorf("%w: %s", ErrCardNotFound, cardID)
		}
		return Card{}, fmt.Errorf("lock card %s: %w", cardID, err)
	}
	c.FallbackCurrencies = parseCurrencySlice(rawFallbacks)
	c.BlockedMCCs = rawMCCs
	c.BlockedCountries = trimStrings(rawCountries)
	return c, nil
}

func lockEligibleOrgPockets(
	ctx context.Context,
	tx pgx.Tx,
	orgID uuid.UUID,
	candidates []ledger.Currency,
) (map[ledger.Currency]pocketBalance, map[ledger.Currency]ledger.MinorUnits, error) {
	codeToInfo := make(map[string]struct {
		ccy         ledger.Currency
		isOverdraft bool
	}, len(candidates)*2)
	codes := make([]string, 0, len(candidates)*2)
	for _, ccy := range candidates {
		opCode := ledger.CodeCustOperating(orgID, ccy)
		ovdCode := ledger.CodeCustOverdraftReceivable(orgID, ccy)
		codeToInfo[opCode] = struct {
			ccy         ledger.Currency
			isOverdraft bool
		}{ccy: ccy, isOverdraft: false}
		codeToInfo[ovdCode] = struct {
			ccy         ledger.Currency
			isOverdraft bool
		}{ccy: ccy, isOverdraft: true}
		codes = append(codes, opCode, ovdCode)
	}

	rows, err := tx.Query(ctx, `
		SELECT id, code
		FROM public.accounts
		WHERE code = ANY($1)
	`, codes)
	if err != nil {
		return nil, nil, fmt.Errorf("lookup eligible org accounts: %w", err)
	}
	idToCode := make(map[uuid.UUID]string, len(codes))
	ids := make([]uuid.UUID, 0, len(codes))
	for rows.Next() {
		var id uuid.UUID
		var code string
		if err := rows.Scan(&id, &code); err != nil {
			rows.Close()
			return nil, nil, err
		}
		idToCode[id] = code
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, nil, err
	}
	rows.Close()

	pockets := make(map[ledger.Currency]pocketBalance, len(candidates))
	overdrafts := make(map[ledger.Currency]ledger.MinorUnits, len(candidates))
	if len(ids) == 0 {
		return pockets, overdrafts, nil
	}

	locked, err := ledger.LockAccounts(ctx, tx, ids)
	if err != nil {
		return nil, nil, err
	}

	bRows, err := tx.Query(ctx, `
		SELECT account_id, currency, normal_balance, posted_debit_total, posted_credit_total, pending_debit_total
		FROM public.account_balances
		WHERE account_id = ANY($1)
	`, ids)
	if err != nil {
		return nil, nil, fmt.Errorf("read locked pocket balances: %w", err)
	}
	defer bRows.Close()

	for bRows.Next() {
		var id uuid.UUID
		var ccy ledger.Currency
		var policy ledger.NormalBalancePolicy
		var dr, cr, pendingDebit ledger.MinorUnits
		if err := bRows.Scan(&id, &ccy, &policy, &dr, &cr, &pendingDebit); err != nil {
			return nil, nil, err
		}
		posted, err := ledger.ComputePostedBalanceChecked(policy, dr, cr)
		if err != nil {
			return nil, nil, err
		}
		avail, err := ledger.CheckedSubMinorUnits(posted, pendingDebit)
		if err != nil {
			return nil, nil, err
		}

		info := codeToInfo[idToCode[id]]
		if info.isOverdraft {
			overdrafts[info.ccy] = posted
		} else {
			pockets[info.ccy] = pocketBalance{
				AccountID:        id,
				Currency:         ccy,
				Status:           locked[id].Status,
				PostedBalance:    posted,
				PendingDebit:     pendingDebit,
				AvailableBalance: avail,
			}
		}
	}
	return pockets, overdrafts, bRows.Err()
}

func loadCanonicalByNetworkID(
	ctx context.Context,
	tx pgx.Tx,
	network string,
	networkAuthID string,
	callerOrgID uuid.UUID,
	incomingReqHash []byte,
) (AuthResponse, bool, error) {
	var storedOrgID uuid.UUID
	var storedHash []byte
	var storedRespJSON []byte
	err := tx.QueryRow(ctx, `
		SELECT organization_id, canonical_request_hash, initial_decision_response
		FROM public.card_authorizations
		WHERE network = $1 AND network_auth_id = $2
	`, network, networkAuthID).Scan(&storedOrgID, &storedHash, &storedRespJSON)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return AuthResponse{}, false, nil
		}
		return AuthResponse{}, false, fmt.Errorf("lookup network_auth_id: %w", err)
	}

	if storedOrgID != callerOrgID || (len(storedHash) > 0 && !bytes.Equal(storedHash, incomingReqHash)) {
		return AuthResponse{}, false, ErrIdempotencyPayloadMismatch
	}

	var resp AuthResponse
	if err := json.Unmarshal(storedRespJSON, &resp); err != nil {
		return AuthResponse{}, false, fmt.Errorf("unmarshal initial decision response: %w", err)
	}
	return resp, true, nil
}

func saveHTTPIdempotency(ctx context.Context, tx pgx.Tx, orgID uuid.UUID, key string, hash []byte, resp AuthResponse) error {
	body, err := json.Marshal(resp)
	if err != nil {
		return fmt.Errorf("marshal idempotency response: %w", err)
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO public.idempotency_keys (
			organization_id, endpoint, idempotency_key,
			request_hash, response_status, response_body, expires_at
		)
		VALUES ($1, $2, $3, $4, 200, $5, now() + interval '24 hours')
		ON CONFLICT (organization_id, endpoint, idempotency_key) DO NOTHING
	`, orgID, authEndpointScope, key, hash, body)
	if err != nil {
		return fmt.Errorf("insert idempotency_key: %w", err)
	}
	return nil
}

func insertOutboxEvent(ctx context.Context, tx pgx.Tx, orgID uuid.UUID, aggType string, aggID uuid.UUID, eventType string, payload any) error {
	id, err := uuid.NewV7()
	if err != nil {
		return err
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO public.outbox_events (id, organization_id, aggregate_type, aggregate_id, event_type, payload)
		VALUES ($1, $2, $3, $4, $5, $6)
	`, id, orgID, aggType, aggID, eventType, raw)
	return err
}

func buildCandidateCurrencies(merchantCcy ledger.Currency, fallbacks []ledger.Currency, baseCcy ledger.Currency) []ledger.Currency {
	seen := make(map[ledger.Currency]struct{}, len(fallbacks)+2)
	var out []ledger.Currency
	add := func(c ledger.Currency) {
		if c == "" {
			return
		}
		if _, ok := seen[c]; !ok {
			seen[c] = struct{}{}
			out = append(out, c)
		}
	}
	add(merchantCcy)
	for _, f := range fallbacks {
		add(f)
	}
	add(baseCcy)
	return out
}

func validateAuthRequest(req *AuthRequest) error {
	req.Network = strings.ToUpper(strings.TrimSpace(req.Network))
	if req.Network != "VISA" && req.Network != "MASTERCARD" {
		return fmt.Errorf("%w: network must be VISA or MASTERCARD", ErrInvalidAuthRequest)
	}
	req.NetworkAuthID = strings.TrimSpace(req.NetworkAuthID)
	if req.NetworkAuthID == "" {
		return fmt.Errorf("%w: network_auth_id is required", ErrInvalidAuthRequest)
	}
	if req.CardID == uuid.Nil {
		return fmt.Errorf("%w: card_id is required", ErrInvalidAuthRequest)
	}
	req.MerchantID = strings.TrimSpace(req.MerchantID)
	if req.MerchantID == "" {
		return fmt.Errorf("%w: merchant_id is required", ErrInvalidAuthRequest)
	}
	req.MCC = strings.TrimSpace(req.MCC)
	if len(req.MCC) != 4 {
		return fmt.Errorf("%w: mcc must be 4 digits", ErrInvalidAuthRequest)
	}
	req.MerchantCountry = strings.ToUpper(strings.TrimSpace(req.MerchantCountry))
	if len(req.MerchantCountry) != 2 {
		return fmt.Errorf("%w: merchant_country must be 2 letters", ErrInvalidAuthRequest)
	}
	if req.MerchantAmount <= 0 {
		return fmt.Errorf("%w: merchant_amount_minor must be > 0", ErrInvalidAuthRequest)
	}
	req.MerchantCurrency = ledger.Currency(strings.ToUpper(strings.TrimSpace(string(req.MerchantCurrency))))
	if _, err := fx.MinorUnitExponent(req.MerchantCurrency); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidAuthRequest, err)
	}
	return nil
}

func canonicalAuthHash(req AuthRequest) ([]byte, error) {
	canonical := struct {
		Network          string `json:"network"`
		NetworkAuthID    string `json:"network_auth_id"`
		CardID           string `json:"card_id"`
		MerchantID       string `json:"merchant_id"`
		MCC              string `json:"mcc"`
		MerchantCountry  string `json:"merchant_country"`
		MerchantAmount   int64  `json:"merchant_amount_minor"`
		MerchantCurrency string `json:"merchant_currency"`
	}{
		Network:          req.Network,
		NetworkAuthID:    req.NetworkAuthID,
		CardID:           req.CardID.String(),
		MerchantID:       req.MerchantID,
		MCC:              req.MCC,
		MerchantCountry:  req.MerchantCountry,
		MerchantAmount:   int64(req.MerchantAmount),
		MerchantCurrency: string(req.MerchantCurrency),
	}
	raw, err := json.Marshal(canonical)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(raw)
	return sum[:], nil
}

func containsString(list []string, target string) bool {
	for _, item := range list {
		if strings.EqualFold(strings.TrimSpace(item), target) {
			return true
		}
	}
	return false
}

func mustJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}

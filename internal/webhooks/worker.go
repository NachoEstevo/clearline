package webhooks

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/NachoEstevo/clearline/internal/ledger"
	"github.com/NachoEstevo/clearline/internal/postgres"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	StatusPending   = "PENDING"
	StatusInFlight  = "IN_FLIGHT"
	StatusDelivered = "DELIVERED"
	StatusFailedDLQ = "FAILED_DLQ"

	DefaultLeaseDuration           = 30 * time.Second
	DefaultMaxAttempts             = 5
	DefaultCircuitFailureThreshold = 5
	DefaultCircuitOpenDuration     = 60 * time.Second
)

var (
	// SystemOrgID represents platform-wide outbox events (e.g., clearing.batch.finalized).
	SystemOrgID = uuid.Nil

	ErrDeliveryNotFound  = errors.New("webhook delivery not found")
	ErrDeliveryNotInDLQ  = errors.New("webhook delivery is not in FAILED_DLQ status")
	ErrDisallowedEgress  = errors.New("webhook destination blocked by ADR-005 egress policy")
)

type SignedEnvelope struct {
	ID        string          `json:"id"`
	EventType string          `json:"event_type"`
	Payload   json.RawMessage `json:"payload"`
}

type Endpoint struct {
	ID                  uuid.UUID  `json:"id"`
	OrganizationID      uuid.UUID  `json:"organization_id"`
	URL                 string     `json:"url"`
	Enabled             bool       `json:"enabled"`
	ConsecutiveFailures int        `json:"consecutive_failures"`
	CircuitOpenUntil    *time.Time `json:"circuit_open_until,omitempty"`
}

type DeliveryView struct {
	ID            string     `json:"id"`
	OutboxEventID string     `json:"outbox_event_id"`
	EndpointID    string     `json:"endpoint_id"`
	EventType     string     `json:"event_type"`
	URL           string     `json:"url"`
	Status        string     `json:"status"`
	AttemptCount  int        `json:"attempt_count"`
	NextAttemptAt time.Time  `json:"next_attempt_at"`
	LastHTTPCode  *int       `json:"last_http_code,omitempty"`
	LastError     *string    `json:"last_error,omitempty"`
	DeliveredAt   *time.Time `json:"delivered_at,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
}

type MockReceiptView struct {
	ID                string          `json:"id"`
	EventID           string          `json:"event_id"`
	EventType         string          `json:"event_type"`
	SignatureVerified bool            `json:"signature_verified"`
	DeliveryCount     int             `json:"delivery_count"`
	Payload           json.RawMessage `json:"payload"`
	ReceivedAt        time.Time       `json:"received_at"`
}

type DeliverOptions struct {
	Limit                   int
	EndpointID              *uuid.UUID
	LeaseDuration           time.Duration
	MaxAttempts             int
	CircuitFailureThreshold int
	CircuitOpenDuration     time.Duration
	Now                     func() time.Time
	// AfterHTTPBeforeAckHook runs synchronously right after a 2xx HTTP response and BEFORE
	// Short TX 2 acknowledges the delivery. Returning an error simulates a worker crash post-accept.
	AfterHTTPBeforeAckHook func(ctx context.Context, deliveryID uuid.UUID) error
}

type DeliveryRunStats struct {
	Claimed        int
	Delivered      int
	Retried        int
	DeadLettered   int
	LeaseConflicts int
	CrashedPostAck int
}

type claimedDelivery struct {
	DeliveryID              uuid.UUID
	OutboxEventID           uuid.UUID
	EndpointID              uuid.UUID
	URL                     string
	PrimarySecret           string
	PreviousSecret          *string
	EventType               string
	Payload                 json.RawMessage
	LeaseToken              uuid.UUID
	AttemptCount            int
	MaxAttempts             int
	CircuitFailureThreshold int
	CircuitOpenDuration     time.Duration
}

// RegisterEndpoint idempotently registers or updates a webhook endpoint for an organization.
func RegisterEndpoint(
	ctx context.Context,
	pool *pgxpool.Pool,
	orgID uuid.UUID,
	targetURL, primarySecret, previousSecret string,
) (Endpoint, error) {
	targetURL = strings.TrimSpace(targetURL)
	if strings.TrimSpace(primarySecret) == "" {
		return Endpoint{}, fmt.Errorf("webhook primarySecret is required")
	}
	if err := validateEgressURL(targetURL); err != nil {
		return Endpoint{}, err
	}

	var prevPtr *string
	if strings.TrimSpace(previousSecret) != "" {
		s := strings.TrimSpace(previousSecret)
		prevPtr = &s
	}

	var ep Endpoint
	err := postgres.WithWorkerTx(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "wh_ep:"+orgID.String()+":"+targetURL); err != nil {
			return err
		}
		err := tx.QueryRow(ctx, `
			SELECT id, organization_id, url, enabled, consecutive_failures, circuit_open_until
			FROM public.webhook_endpoints
			WHERE organization_id = $1 AND url = $2
			FOR UPDATE
		`, orgID, targetURL).Scan(&ep.ID, &ep.OrganizationID, &ep.URL, &ep.Enabled, &ep.ConsecutiveFailures, &ep.CircuitOpenUntil)
		if err == nil {
			err = tx.QueryRow(ctx, `
				UPDATE public.webhook_endpoints
				SET primary_secret = $2, previous_secret = $3, enabled = TRUE
				WHERE id = $1
				RETURNING id, organization_id, url, enabled, consecutive_failures, circuit_open_until
			`, ep.ID, primarySecret, prevPtr).Scan(&ep.ID, &ep.OrganizationID, &ep.URL, &ep.Enabled, &ep.ConsecutiveFailures, &ep.CircuitOpenUntil)
			return err
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}

		id, _ := uuid.NewV7()
		return tx.QueryRow(ctx, `
			INSERT INTO public.webhook_endpoints (id, organization_id, url, primary_secret, previous_secret, enabled)
			VALUES ($1, $2, $3, $4, $5, TRUE)
			RETURNING id, organization_id, url, enabled, consecutive_failures, circuit_open_until
		`, id, orgID, targetURL, primarySecret, prevPtr).Scan(
			&ep.ID, &ep.OrganizationID, &ep.URL, &ep.Enabled, &ep.ConsecutiveFailures, &ep.CircuitOpenUntil,
		)
	})
	return ep, err
}

// FanOutOutbox claims undispatched outbox_events via SKIP LOCKED and enqueues one
// idempotent webhook_deliveries row per matching enabled endpoint.
func FanOutOutbox(ctx context.Context, pool *pgxpool.Pool, limit int) (int, error) {
	return fanOutOutbox(ctx, pool, nil, limit)
}

// FanOutOutboxForOrg claims undispatched outbox_events for a single organization_id.
func FanOutOutboxForOrg(ctx context.Context, pool *pgxpool.Pool, orgID uuid.UUID, limit int) (int, error) {
	return fanOutOutbox(ctx, pool, &orgID, limit)
}

func fanOutOutbox(ctx context.Context, pool *pgxpool.Pool, orgFilter *uuid.UUID, limit int) (int, error) {
	if limit <= 0 {
		limit = 500
	}

	var fanned int
	err := postgres.WithWorkerTx(ctx, pool, func(tx pgx.Tx) error {
		var rows pgx.Rows
		var err error
		if orgFilter != nil {
			rows, err = tx.Query(ctx, `
				SELECT id, organization_id
				FROM public.outbox_events
				WHERE dispatched_at IS NULL AND organization_id = $1
				ORDER BY created_at ASC, id ASC
				LIMIT $2
				FOR UPDATE SKIP LOCKED
			`, *orgFilter, limit)
		} else {
			rows, err = tx.Query(ctx, `
				SELECT id, organization_id
				FROM public.outbox_events
				WHERE dispatched_at IS NULL
				ORDER BY created_at ASC, id ASC
				LIMIT $1
				FOR UPDATE SKIP LOCKED
			`, limit)
		}
		if err != nil {
			return err
		}

		type ev struct {
			id    uuid.UUID
			orgID uuid.UUID
		}
		var events []ev
		for rows.Next() {
			var e ev
			if err := rows.Scan(&e.id, &e.orgID); err != nil {
				rows.Close()
				return err
			}
			events = append(events, e)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()

		for _, e := range events {
			epRows, err := tx.Query(ctx, `
				SELECT id
				FROM public.webhook_endpoints
				WHERE enabled = TRUE
				  AND organization_id = $1
			`, e.orgID)
			if err != nil {
				return err
			}
			var endpointIDs []uuid.UUID
			for epRows.Next() {
				var eid uuid.UUID
				if err := epRows.Scan(&eid); err != nil {
					epRows.Close()
					return err
				}
				endpointIDs = append(endpointIDs, eid)
			}
			if err := epRows.Err(); err != nil {
				epRows.Close()
				return err
			}
			epRows.Close()

			for _, eid := range endpointIDs {
				delID, _ := uuid.NewV7()
				tag, err := tx.Exec(ctx, `
					INSERT INTO public.webhook_deliveries (
						id, outbox_event_id, endpoint_id, status, attempt_count, next_attempt_at
					)
					VALUES ($1, $2, $3, 'PENDING', 0, now())
					ON CONFLICT (outbox_event_id, endpoint_id) DO NOTHING
				`, delID, e.id, eid)
				if err != nil {
					return err
				}
				fanned += int(tag.RowsAffected())
			}

			if _, err := tx.Exec(ctx, `
				UPDATE public.outbox_events SET dispatched_at = now() WHERE id = $1
			`, e.id); err != nil {
				return err
			}
		}
		return nil
	})
	return fanned, err
}

// DeliverDueBatch executes the Claim-Commit -> HTTP-Outside-TX -> Fenced-Update
// delivery pipeline. DB transactions never overlap outbound HTTP I/O.
func DeliverDueBatch(
	ctx context.Context,
	pool *pgxpool.Pool,
	client *http.Client,
	opts DeliverOptions,
) (DeliveryRunStats, error) {
	if opts.Limit <= 0 {
		opts.Limit = 50
	}
	if opts.LeaseDuration <= 0 {
		opts.LeaseDuration = DefaultLeaseDuration
	}
	if opts.MaxAttempts <= 0 {
		opts.MaxAttempts = DefaultMaxAttempts
	}
	if opts.CircuitFailureThreshold <= 0 {
		opts.CircuitFailureThreshold = DefaultCircuitFailureThreshold
	}
	if opts.CircuitOpenDuration <= 0 {
		opts.CircuitOpenDuration = DefaultCircuitOpenDuration
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}

	httpClient := buildSafeHTTPClient(client)
	stats := DeliveryRunStats{}

	for i := 0; i < opts.Limit; i++ {
		if ctx.Err() != nil {
			return stats, ctx.Err()
		}

		// Short TX 1: Claim ONE due delivery via SKIP LOCKED and COMMIT before any network I/O.
		var item claimedDelivery
		var found bool
		err := postgres.WithWorkerTx(ctx, pool, func(tx pgx.Tx) error {
			now := nowFn().UTC()
			leaseExpiry := now.Add(opts.LeaseDuration)

			row := tx.QueryRow(ctx, `
				SELECT wd.id, wd.outbox_event_id, wd.endpoint_id,
				       we.url, we.primary_secret, we.previous_secret,
				       oe.event_type, oe.payload, wd.attempt_count
				FROM public.webhook_deliveries wd
				JOIN public.webhook_endpoints we ON we.id = wd.endpoint_id
				JOIN public.outbox_events oe ON oe.id = wd.outbox_event_id
				WHERE we.enabled = TRUE
				  AND ($2::uuid IS NULL OR wd.endpoint_id = $2)
				  AND (we.circuit_open_until IS NULL OR we.circuit_open_until <= $1)
				  AND (
				      (wd.status = 'PENDING' AND wd.next_attempt_at <= $1)
				      OR (wd.status = 'IN_FLIGHT' AND wd.lease_expires_at <= $1)
				  )
				ORDER BY wd.next_attempt_at ASC, wd.id ASC
				LIMIT 1
				FOR UPDATE OF wd SKIP LOCKED
			`, now, opts.EndpointID)

			err := row.Scan(
				&item.DeliveryID, &item.OutboxEventID, &item.EndpointID,
				&item.URL, &item.PrimarySecret, &item.PreviousSecret,
				&item.EventType, &item.Payload, &item.AttemptCount,
			)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}

			found = true
			item.LeaseToken, _ = uuid.NewV7()
			item.AttemptCount++
			item.MaxAttempts = opts.MaxAttempts
			item.CircuitFailureThreshold = opts.CircuitFailureThreshold
			item.CircuitOpenDuration = opts.CircuitOpenDuration

			_, err = tx.Exec(ctx, `
				UPDATE public.webhook_deliveries
				SET status = 'IN_FLIGHT',
				    attempt_count = $2,
				    lease_token = $3,
				    lease_expires_at = $4
				WHERE id = $1
			`, item.DeliveryID, item.AttemptCount, item.LeaseToken, leaseExpiry)
			return err
		})
		if err != nil {
			return stats, err
		}
		if !found {
			break
		}
		stats.Claimed++

		// Execute HTTP delivery with ZERO database transactions or locks held.
		prevSecret := ""
		if item.PreviousSecret != nil {
			prevSecret = *item.PreviousSecret
		}

		var (
			httpCode *int
			errMsg   *string
			success  bool
		)
		if egressErr := validateEgressURL(item.URL); egressErr != nil {
			s := egressErr.Error()
			errMsg = &s
		} else {
			envBytes, mErr := json.Marshal(SignedEnvelope{
				ID:        item.OutboxEventID.String(),
				EventType: item.EventType,
				Payload:   item.Payload,
			})
			if mErr != nil {
				s := mErr.Error()
				errMsg = &s
			} else {
				now := nowFn().UTC()
				sig := SignPayloadDual(item.PrimarySecret, prevSecret, now, envBytes)
				req, reqErr := http.NewRequestWithContext(ctx, http.MethodPost, item.URL, bytes.NewReader(envBytes))
				if reqErr != nil {
					s := reqErr.Error()
					errMsg = &s
				} else {
					req.Header.Set("Content-Type", "application/json")
					req.Header.Set(HeaderSignature, sig)
					req.Header.Set("X-Clearline-Event-ID", item.OutboxEventID.String())
					req.Header.Set("X-Clearline-Event-Type", item.EventType)
					req.Header.Set("X-Clearline-Delivery-ID", item.DeliveryID.String())

					resp, doErr := httpClient.Do(req)
					if doErr != nil {
						s := doErr.Error()
						errMsg = &s
					} else {
						_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
						_ = resp.Body.Close()
						code := resp.StatusCode
						httpCode = &code
						if code >= 200 && code < 300 {
							success = true
						} else {
							s := fmt.Sprintf("HTTP %d", code)
							errMsg = &s
						}
					}
				}
			}
		}

		if success && opts.AfterHTTPBeforeAckHook != nil {
			if hookErr := opts.AfterHTTPBeforeAckHook(ctx, item.DeliveryID); hookErr != nil {
				// Simulated crash after receiver accepted 200 OK but BEFORE DB ack:
				// leave row IN_FLIGHT until lease_expires_at elapses so redelivery occurs cleanly.
				stats.CrashedPostAck++
				return stats, hookErr
			}
		}

		// Short TX 2: Fenced update gated strictly on lease_token + IN_FLIGHT status.
		ackErr := postgres.WithWorkerTx(ctx, pool, func(tx pgx.Tx) error {
			if success {
				tag, err := tx.Exec(ctx, `
					UPDATE public.webhook_deliveries
					SET status = 'DELIVERED',
					    delivered_at = now(),
					    last_http_code = $3,
					    last_error = NULL,
					    lease_token = NULL,
					    lease_expires_at = NULL
					WHERE id = $1 AND lease_token = $2 AND status = 'IN_FLIGHT'
				`, item.DeliveryID, item.LeaseToken, httpCode)
				if err != nil {
					return err
				}
				if tag.RowsAffected() != 1 {
					stats.LeaseConflicts++
					return nil
				}
				if _, err := tx.Exec(ctx, `
					UPDATE public.webhook_endpoints
					SET consecutive_failures = 0, circuit_open_until = NULL
					WHERE id = $1
					  AND (circuit_open_until IS NULL OR circuit_open_until <= $2)
				`, item.EndpointID, nowFn().UTC()); err != nil {
					return err
				}
				stats.Delivered++
				return nil
			}

			nextStatus := StatusPending
			nextAttempt := nowFn().UTC().Add(backoffWithJitter(item.AttemptCount))
			if item.AttemptCount >= item.MaxAttempts {
				nextStatus = StatusFailedDLQ
			}

			tag, err := tx.Exec(ctx, `
				UPDATE public.webhook_deliveries
				SET status = $3,
				    next_attempt_at = $4,
				    last_http_code = $5,
				    last_error = $6,
				    lease_token = NULL,
				    lease_expires_at = NULL
				WHERE id = $1 AND lease_token = $2 AND status = 'IN_FLIGHT'
			`, item.DeliveryID, item.LeaseToken, nextStatus, nextAttempt, httpCode, errMsg)
			if err != nil {
				return err
			}
			if tag.RowsAffected() != 1 {
				stats.LeaseConflicts++
				return nil
			}

			openUntil := nowFn().UTC().Add(item.CircuitOpenDuration)
			if _, err := tx.Exec(ctx, `
				UPDATE public.webhook_endpoints
				SET consecutive_failures = consecutive_failures + 1,
				    circuit_open_until = CASE
				        WHEN consecutive_failures + 1 >= $2 THEN $3
				        ELSE circuit_open_until
				    END
				WHERE id = $1
			`, item.EndpointID, item.CircuitFailureThreshold, openUntil); err != nil {
				return err
			}

			if nextStatus == StatusFailedDLQ {
				stats.DeadLettered++
			} else {
				stats.Retried++
			}
			return nil
		})
		if ackErr != nil {
			return stats, ackErr
		}
	}

	return stats, nil
}

// ReplayDelivery manually replays a FAILED_DLQ delivery back to PENDING while strictly
// preserving the original outbox_event_id and resetting the endpoint circuit breaker.
func ReplayDelivery(ctx context.Context, pool *pgxpool.Pool, deliveryID uuid.UUID) (DeliveryView, error) {
	var out DeliveryView
	err := postgres.WithWorkerTx(ctx, pool, func(tx pgx.Tx) error {
		var curStatus string
		var endpointID uuid.UUID
		err := tx.QueryRow(ctx, `
			SELECT status, endpoint_id
			FROM public.webhook_deliveries
			WHERE id = $1
			FOR UPDATE
		`, deliveryID).Scan(&curStatus, &endpointID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrDeliveryNotFound
			}
			return err
		}
		if curStatus != StatusFailedDLQ {
			return fmt.Errorf("%w: current status is %s", ErrDeliveryNotInDLQ, curStatus)
		}

		if _, err := tx.Exec(ctx, `
			UPDATE public.webhook_deliveries
			SET status = 'PENDING',
			    attempt_count = 0,
			    next_attempt_at = now(),
			    lease_token = NULL,
			    lease_expires_at = NULL,
			    last_error = NULL
			WHERE id = $1
		`, deliveryID); err != nil {
			return err
		}

		if _, err := tx.Exec(ctx, `
			UPDATE public.webhook_endpoints
			SET consecutive_failures = 0, circuit_open_until = NULL
			WHERE id = $1
		`, endpointID); err != nil {
			return err
		}

		return tx.QueryRow(ctx, `
			SELECT wd.id::text, wd.outbox_event_id::text, wd.endpoint_id::text,
			       oe.event_type, we.url, wd.status, wd.attempt_count,
			       wd.next_attempt_at, wd.last_http_code, wd.last_error, wd.delivered_at, wd.created_at
			FROM public.webhook_deliveries wd
			JOIN public.outbox_events oe ON oe.id = wd.outbox_event_id
			JOIN public.webhook_endpoints we ON we.id = wd.endpoint_id
			WHERE wd.id = $1
		`, deliveryID).Scan(
			&out.ID, &out.OutboxEventID, &out.EndpointID,
			&out.EventType, &out.URL, &out.Status, &out.AttemptCount,
			&out.NextAttemptAt, &out.LastHTTPCode, &out.LastError, &out.DeliveredAt, &out.CreatedAt,
		)
	})
	return out, err
}

// ListDeliveries lists recent webhook delivery attempts joined with outbox event type and endpoint URL.
func ListDeliveries(ctx context.Context, db ledger.DBTX, limit int) ([]DeliveryView, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := db.Query(ctx, `
		SELECT wd.id::text, wd.outbox_event_id::text, wd.endpoint_id::text,
		       oe.event_type, we.url, wd.status, wd.attempt_count,
		       wd.next_attempt_at, wd.last_http_code, wd.last_error, wd.delivered_at, wd.created_at
		FROM public.webhook_deliveries wd
		JOIN public.outbox_events oe ON oe.id = wd.outbox_event_id
		JOIN public.webhook_endpoints we ON we.id = wd.endpoint_id
		ORDER BY wd.created_at DESC, wd.id DESC
		LIMIT $1
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var items []DeliveryView
	for rows.Next() {
		var d DeliveryView
		if err := rows.Scan(
			&d.ID, &d.OutboxEventID, &d.EndpointID,
			&d.EventType, &d.URL, &d.Status, &d.AttemptCount,
			&d.NextAttemptAt, &d.LastHTTPCode, &d.LastError, &d.DeliveredAt, &d.CreatedAt,
		); err != nil {
			return nil, err
		}
		items = append(items, d)
	}
	return items, rows.Err()
}

// ListMockReceipts lists deduplicated receipts recorded by the mock webhook receiver.
func ListMockReceipts(ctx context.Context, db ledger.DBTX, limit int) ([]MockReceiptView, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := db.Query(ctx, `
		SELECT id::text, event_id::text, event_type, signature_verified, delivery_count, payload, received_at
		FROM public.mock_webhook_receipts
		ORDER BY received_at DESC, id DESC
		LIMIT $1
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var items []MockReceiptView
	for rows.Next() {
		var r MockReceiptView
		if err := rows.Scan(&r.ID, &r.EventID, &r.EventType, &r.SignatureVerified, &r.DeliveryCount, &r.Payload, &r.ReceivedAt); err != nil {
			return nil, err
		}
		items = append(items, r)
	}
	return items, rows.Err()
}

func validateEgressURL(rawURL string) error {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return fmt.Errorf("%w: invalid url", ErrDisallowedEgress)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("%w: scheme %q not permitted", ErrDisallowedEgress, u.Scheme)
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("%w: userinfo, query, and fragments are not permitted", ErrDisallowedEgress)
	}
	if u.Path != "/internal/mock-webhook-receiver" {
		return fmt.Errorf("%w: path %q is outside built-in mock receiver scope", ErrDisallowedEgress, u.Path)
	}
	host := strings.ToLower(u.Hostname())
	if host != "127.0.0.1" && host != "localhost" {
		return fmt.Errorf("%w: host %q is not loopback (127.0.0.1/localhost)", ErrDisallowedEgress, host)
	}
	return nil
}

func buildSafeHTTPClient(base *http.Client) *http.Client {
	dialer := &net.Dialer{Timeout: 3 * time.Second}
	loopbackTransport := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, fmt.Errorf("%w: %v", ErrDisallowedEgress, err)
			}
			ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
			if err != nil || len(ips) == 0 {
				return nil, fmt.Errorf("%w: failed to resolve loopback host %q", ErrDisallowedEgress, host)
			}
			for _, ip := range ips {
				if !ip.IP.IsLoopback() {
					return nil, fmt.Errorf("%w: resolved non-loopback IP %s", ErrDisallowedEgress, ip.IP.String())
				}
			}
			return dialer.DialContext(ctx, network, net.JoinHostPort(ips[0].IP.String(), port))
		},
	}

	if base == nil {
		return &http.Client{
			Timeout:   5 * time.Second,
			Transport: loopbackTransport,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}
	clone := *base
	if clone.Timeout <= 0 {
		clone.Timeout = 5 * time.Second
	}
	if clone.Transport == nil {
		clone.Transport = loopbackTransport
	}
	clone.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return &clone
}

func backoffWithJitter(attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	if attempt > 6 {
		attempt = 6
	}
	baseMs := int64(250) << uint(attempt-1) // 250ms, 500ms, 1s, 2s, 4s, 8s
	var buf [2]byte
	_, _ = rand.Read(buf[:])
	jitterMs := int64(binary.LittleEndian.Uint16(buf[:])) % (baseMs/4 + 1)
	return time.Duration(baseMs+jitterMs) * time.Millisecond
}

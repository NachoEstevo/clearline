package webhooks

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

const maxWebhookBodyBytes = 1 << 20 // 1 MiB

// MockReceiver simulates a customer's idempotent webhook endpoint backed by
// public.mock_webhook_receipts, complete with HMAC verification and outage injection.
type MockReceiver struct {
	pool           *pgxpool.Pool
	outage         atomic.Bool
	secretProvider func(ctx context.Context) ([]string, error)
}

func NewMockReceiver(pool *pgxpool.Pool, secretProvider func(ctx context.Context) ([]string, error)) *MockReceiver {
	if secretProvider == nil {
		secretProvider = func(ctx context.Context) ([]string, error) {
			return loadMockReceiverSecrets(ctx, pool)
		}
	}
	return &MockReceiver{
		pool:           pool,
		secretProvider: secretProvider,
	}
}

func (m *MockReceiver) SetOutage(down bool) {
	m.outage.Store(down)
}

func (m *MockReceiver) IsOutage() bool {
	return m.outage.Load()
}

func (m *MockReceiver) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if m.outage.Load() {
		writeJSONError(w, http.StatusServiceUnavailable, "simulated webhook receiver outage")
		return
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, maxWebhookBodyBytes+1))
	if err != nil || len(body) > maxWebhookBodyBytes {
		writeJSONError(w, http.StatusBadRequest, "invalid or oversized webhook payload")
		return
	}
	if !json.Valid(body) {
		writeJSONError(w, http.StatusBadRequest, "webhook body must be valid JSON")
		return
	}

	secrets, err := m.secretProvider(r.Context())
	if err != nil || len(secrets) == 0 {
		writeJSONError(w, http.StatusInternalServerError, "failed to load signing secrets")
		return
	}
	if err := VerifySignature(r.Header.Get(HeaderSignature), secrets, body, time.Now().UTC(), DefaultReplayTolerance); err != nil {
		writeJSONError(w, http.StatusUnauthorized, fmt.Sprintf("signature rejected: %v", err))
		return
	}

	// Authenticate event identity and type strictly from the HMAC-verified body envelope.
	var env SignedEnvelope
	if err := json.Unmarshal(body, &env); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid signed webhook envelope")
		return
	}
	eventID, err := uuid.Parse(strings.TrimSpace(env.ID))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "missing or invalid signed envelope id")
		return
	}
	eventType := strings.TrimSpace(env.EventType)
	if eventType == "" {
		writeJSONError(w, http.StatusBadRequest, "missing signed envelope event_type")
		return
	}
	if hdrID := strings.TrimSpace(r.Header.Get("X-Clearline-Event-ID")); hdrID != "" && hdrID != eventID.String() {
		writeJSONError(w, http.StatusBadRequest, "header event id does not match signed envelope")
		return
	}
	if hdrType := strings.TrimSpace(r.Header.Get("X-Clearline-Event-Type")); hdrType != "" && hdrType != eventType {
		writeJSONError(w, http.StatusBadRequest, "header event type does not match signed envelope")
		return
	}

	payloadJSON := string(env.Payload)
	if !json.Valid(env.Payload) {
		payloadJSON = string(body)
	}

	recID, _ := uuid.NewV7()
	var deliveryCount int
	err = m.pool.QueryRow(r.Context(), `
		INSERT INTO public.mock_webhook_receipts (
			id, event_id, event_type, signature_verified, delivery_count, payload
		)
		VALUES ($1, $2, $3, TRUE, 1, $4::jsonb)
		ON CONFLICT (event_id) DO UPDATE
		SET delivery_count = public.mock_webhook_receipts.delivery_count + 1,
		    signature_verified = public.mock_webhook_receipts.signature_verified AND EXCLUDED.signature_verified
		RETURNING delivery_count
	`, recID, eventID, eventType, payloadJSON).Scan(&deliveryCount)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to persist mock webhook receipt")
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"accepted":           true,
		"event_id":           eventID.String(),
		"event_type":         eventType,
		"signature_verified": true,
		"delivery_count":     deliveryCount,
	})
}

func loadMockReceiverSecrets(ctx context.Context, pool *pgxpool.Pool) ([]string, error) {
	expectedURL := strings.TrimSpace(os.Getenv("MOCK_WEBHOOK_URL"))
	if expectedURL == "" {
		expectedURL = "http://127.0.0.1:8080/internal/mock-webhook-receiver"
	}
	rows, err := pool.Query(ctx, `
		SELECT primary_secret, previous_secret
		FROM public.webhook_endpoints
		WHERE enabled = TRUE
		  AND url = $1
	`, expectedURL)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var secrets []string
	for rows.Next() {
		var primary string
		var previous *string
		if err := rows.Scan(&primary, &previous); err != nil {
			return nil, err
		}
		if primary != "" {
			secrets = append(secrets, primary)
		}
		if previous != nil && *previous != "" {
			secrets = append(secrets, *previous)
		}
	}
	return secrets, rows.Err()
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

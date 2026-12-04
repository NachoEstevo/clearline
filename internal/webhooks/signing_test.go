package webhooks

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestSignAndVerifyDualKeyRotation(t *testing.T) {
	now := time.Unix(1760000000, 0).UTC()
	payload := []byte(`{"event":"clearing.batch.finalized","batch":"B-001"}`)

	hdr := SignPayloadDual("whsec_new_primary", "whsec_old_previous", now, payload)
	if !strings.Contains(hdr, "t=1760000000,v1=") || strings.Count(hdr, "v1=") != 2 {
		t.Fatalf("expected t=... with 2 v1 digests, got %q", hdr)
	}

	if err := VerifySignature(hdr, []string{"whsec_new_primary"}, payload, now.Add(2*time.Minute), DefaultReplayTolerance); err != nil {
		t.Fatalf("verify with primary failed: %v", err)
	}
	if err := VerifySignature(hdr, []string{"whsec_old_previous"}, payload, now.Add(2*time.Minute), DefaultReplayTolerance); err != nil {
		t.Fatalf("verify with previous rotated key failed: %v", err)
	}
	if err := VerifySignature(hdr, []string{"whsec_unrelated"}, payload, now, DefaultReplayTolerance); !errors.Is(err, ErrSignatureMismatch) {
		t.Fatalf("expected ErrSignatureMismatch, got %v", err)
	}
}

func TestVerifyRejectsTamperAndReplayWindow(t *testing.T) {
	ts := time.Unix(1760000000, 0).UTC()
	payload := []byte(`{"amount":"50423"}`)
	hdr := SignPayload("whsec_test_123", ts, payload)

	// Tampered body must fail HMAC verification.
	if err := VerifySignature(hdr, []string{"whsec_test_123"}, []byte(`{"amount":"99999"}`), ts, DefaultReplayTolerance); !errors.Is(err, ErrSignatureMismatch) {
		t.Fatalf("expected ErrSignatureMismatch on tampered body, got %v", err)
	}

	// Expired signature (>5m old).
	if err := VerifySignature(hdr, []string{"whsec_test_123"}, payload, ts.Add(5*time.Minute+time.Second), DefaultReplayTolerance); !errors.Is(err, ErrTimestampSkew) {
		t.Fatalf("expected ErrTimestampSkew for stale signature, got %v", err)
	}

	// Future signature (>5m ahead).
	if err := VerifySignature(hdr, []string{"whsec_test_123"}, payload, ts.Add(-5*time.Minute-time.Second), DefaultReplayTolerance); !errors.Is(err, ErrTimestampSkew) {
		t.Fatalf("expected ErrTimestampSkew for future signature, got %v", err)
	}

	// Missing or malformed headers.
	if err := VerifySignature("", []string{"whsec_test_123"}, payload, ts, DefaultReplayTolerance); !errors.Is(err, ErrMissingSignature) {
		t.Fatalf("expected ErrMissingSignature, got %v", err)
	}
	if err := VerifySignature("t=abc,v1=deadbeef", []string{"whsec_test_123"}, payload, ts, DefaultReplayTolerance); !errors.Is(err, ErrMalformedSignature) {
		t.Fatalf("expected ErrMalformedSignature, got %v", err)
	}
}

func TestValidateEgressURLAllowsOnlyLoopbackMockReceiver(t *testing.T) {
	if err := validateEgressURL("http://127.0.0.1:8080/internal/mock-webhook-receiver"); err != nil {
		t.Fatalf("expected loopback mock receiver to pass, got %v", err)
	}
	if err := validateEgressURL("http://localhost:8080/internal/mock-webhook-receiver"); err != nil {
		t.Fatalf("expected localhost mock receiver to pass, got %v", err)
	}

	blocked := []string{
		"http://169.254.169.254/latest/meta-data/",
		"http://10.0.0.5:8080/internal/mock-webhook-receiver",
		"http://127.0.0.1:8080/v1/admin/hack",
		"http://127.0.0.1:8080/internal/mock-webhook-receiver?ssrf=1",
		"file:///etc/passwd",
	}
	for _, bad := range blocked {
		if err := validateEgressURL(bad); !errors.Is(err, ErrDisallowedEgress) {
			t.Fatalf("expected ErrDisallowedEgress for %q, got %v", bad, err)
		}
	}
}

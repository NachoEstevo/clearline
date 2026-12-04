package webhooks

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

const (
	// HeaderSignature carries Stripe-style timestamp + HMAC-SHA256 digests ("t=...,v1=...").
	HeaderSignature = "X-Clearline-Signature"
	// DefaultReplayTolerance rejects webhook signatures older or newer than 5 minutes.
	DefaultReplayTolerance = 5 * time.Minute
)

var (
	ErrMissingSignature   = errors.New("missing webhook signature header")
	ErrMalformedSignature = errors.New("malformed webhook signature header")
	ErrTimestampSkew      = errors.New("webhook signature timestamp outside replay window")
	ErrSignatureMismatch  = errors.New("webhook signature verification failed")
)

// SignPayload produces a Stripe-style `t=<unix>,v1=<hex>` HMAC-SHA256 signature.
func SignPayload(secret string, ts time.Time, body []byte) string {
	return SignPayloadDual(secret, "", ts, body)
}

// SignPayloadDual signs with primary and (when non-empty and distinct) previous secret
// so endpoints can verify smoothly during zero-downtime key rotation.
func SignPayloadDual(primarySecret, previousSecret string, ts time.Time, body []byte) string {
	unixSec := ts.UTC().Unix()
	parts := []string{"t=" + strconv.FormatInt(unixSec, 10)}
	if primarySecret != "" {
		parts = append(parts, "v1="+computeMAC(primarySecret, unixSec, body))
	}
	if previousSecret != "" && previousSecret != primarySecret {
		parts = append(parts, "v1="+computeMAC(previousSecret, unixSec, body))
	}
	return strings.Join(parts, ",")
}

// VerifySignature parses `t=...,v1=...[,v1=...]` and verifies at least one candidate secret
// matches at least one `v1` digest inside the +/- tolerance replay window using constant-time hmac.Equal.
func VerifySignature(header string, secrets []string, body []byte, now time.Time, tolerance time.Duration) error {
	header = strings.TrimSpace(header)
	if header == "" {
		return ErrMissingSignature
	}
	if tolerance <= 0 {
		tolerance = DefaultReplayTolerance
	}

	var (
		hasTS   bool
		tsUnix  int64
		sigs    [][]byte
	)
	for _, token := range strings.Split(header, ",") {
		token = strings.TrimSpace(token)
		if token == "" {
			continue
		}
		k, v, ok := strings.Cut(token, "=")
		if !ok {
			return fmt.Errorf("%w: invalid token", ErrMalformedSignature)
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		switch k {
		case "t":
			parsed, err := strconv.ParseInt(v, 10, 64)
			if err != nil || parsed <= 0 {
				return fmt.Errorf("%w: invalid timestamp", ErrMalformedSignature)
			}
			tsUnix = parsed
			hasTS = true
		case "v1":
			raw, err := hex.DecodeString(v)
			if err != nil || len(raw) != sha256.Size {
				return fmt.Errorf("%w: invalid v1 digest", ErrMalformedSignature)
			}
			sigs = append(sigs, raw)
		}
	}

	if !hasTS || len(sigs) == 0 {
		return ErrMalformedSignature
	}

	signedAt := time.Unix(tsUnix, 0).UTC()
	nowUTC := now.UTC()
	if nowUTC.Sub(signedAt) > tolerance || signedAt.Sub(nowUTC) > tolerance {
		return fmt.Errorf("%w: age=%s tolerance=%s", ErrTimestampSkew, nowUTC.Sub(signedAt), tolerance)
	}

	for _, sec := range secrets {
		if sec == "" {
			continue
		}
		expected := computeRawMAC(sec, tsUnix, body)
		for _, provided := range sigs {
			if hmac.Equal(expected, provided) {
				return nil
			}
		}
	}
	return ErrSignatureMismatch
}

func computeMAC(secret string, unixSec int64, body []byte) string {
	return hex.EncodeToString(computeRawMAC(secret, unixSec, body))
}

func computeRawMAC(secret string, unixSec int64, body []byte) []byte {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(strconv.FormatInt(unixSec, 10)))
	mac.Write([]byte{'.'})
	mac.Write(body)
	return mac.Sum(nil)
}

// Package webhooks defines the scheduler's versioned callback authentication contract.
package webhooks

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	ApplicationHeader = "X-Scheduler-Application-ID"
	KeyHeader         = "X-Scheduler-Key-ID"
	TimestampHeader   = "X-Scheduler-Timestamp"
	EventHeader       = "X-Scheduler-Event-ID"
	SignatureHeader   = "X-Scheduler-Signature"
	Tolerance         = 5 * time.Minute
)

var ErrSignature = errors.New("invalid callback signature")

// CanonicalUUID rejects noncanonical encodings and the nil UUID.
func CanonicalUUID(s string) bool {
	if len(s) != 36 || s == "00000000-0000-0000-0000-000000000000" {
		return false
	}
	for i, c := range s {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if c != '-' {
				return false
			}
			continue
		}
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func EncodeSecret(secret []byte) string {
	return "whsec_" + base64.RawURLEncoding.EncodeToString(secret)
}
func DecodeSecret(s string) ([]byte, error) {
	if !strings.HasPrefix(s, "whsec_") {
		return nil, ErrSignature
	}
	b, err := base64.RawURLEncoding.Strict().DecodeString(strings.TrimPrefix(s, "whsec_"))
	if err != nil || len(b) != 32 {
		return nil, ErrSignature
	}
	return b, nil
}

func mac(secret []byte, app, key, timestamp, event string, body []byte) []byte {
	h := hmac.New(sha256.New, secret)
	h.Write([]byte("v1\n" + app + "\n" + key + "\n" + timestamp + "\n" + event + "\n"))
	h.Write(body)
	return h.Sum(nil)
}

// Sign authenticates raw bytes. Call separately for every HTTP attempt.
func Sign(h http.Header, body, secret []byte, app, key, event string, now time.Time) error {
	if len(secret) != 32 || !CanonicalUUID(app) || !CanonicalUUID(key) || !CanonicalUUID(event) || now.Unix() <= 0 {
		return ErrSignature
	}
	timestamp := strconv.FormatInt(now.Unix(), 10)
	h.Set(ApplicationHeader, app)
	h.Set(KeyHeader, key)
	h.Set(TimestampHeader, timestamp)
	h.Set(EventHeader, event)
	h.Set("Idempotency-Key", event)
	h.Set(SignatureHeader, "v1="+hex.EncodeToString(mac(secret, app, key, timestamp, event, body)))
	return nil
}

// ReceiverKey can expire during rotation. Zero NotAfter means no scheduled expiry.
type ReceiverKey struct {
	Secret   string    `json:"secret"`
	NotAfter time.Time `json:"not_after,omitempty"`
}
type Event struct {
	ID            string
	ApplicationID string
	KeyID         string
}

func single(h http.Header, name string) (string, error) {
	// Count case-insensitively even for manually constructed Header maps.
	var values []string
	for k, v := range h {
		if strings.EqualFold(k, name) {
			values = append(values, v...)
		}
	}
	if len(values) != 1 || len(values[0]) == 0 || len(values[0]) > 128 {
		return "", ErrSignature
	}
	return values[0], nil
}

// Verify checks authentication before decoding the event ID. Business handlers
// must still deduplicate the returned event in their own durable transaction.
func Verify(h http.Header, body []byte, expectedApp string, keys map[string]ReceiverKey, now time.Time) (Event, error) {
	var v [6]string
	for i, name := range []string{ApplicationHeader, KeyHeader, TimestampHeader, EventHeader, SignatureHeader, "Idempotency-Key"} {
		s, err := single(h, name)
		if err != nil {
			return Event{}, err
		}
		v[i] = s
	}
	app, key, timestamp, event, signature := v[0], v[1], v[2], v[3], v[4]
	if !CanonicalUUID(expectedApp) || app != expectedApp || !CanonicalUUID(key) || !CanonicalUUID(event) || v[5] != event {
		return Event{}, ErrSignature
	}
	seconds, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil || seconds <= 0 || strconv.FormatInt(seconds, 10) != timestamp || seconds < now.Add(-Tolerance).Unix() || seconds > now.Add(Tolerance).Unix() {
		return Event{}, ErrSignature
	}
	candidate, ok := keys[key]
	if !ok || (!candidate.NotAfter.IsZero() && !now.Before(candidate.NotAfter)) {
		return Event{}, ErrSignature
	}
	secret, err := DecodeSecret(candidate.Secret)
	if err != nil {
		return Event{}, ErrSignature
	}
	if len(signature) != 67 || !strings.HasPrefix(signature, "v1=") {
		return Event{}, ErrSignature
	}
	supplied, err := hex.DecodeString(signature[3:])
	if err != nil || hex.EncodeToString(supplied) != signature[3:] || !hmac.Equal(supplied, mac(secret, app, key, timestamp, event, body)) {
		return Event{}, ErrSignature
	}
	var payload struct {
		EventID string `json:"event_id"`
	}
	if json.Unmarshal(body, &payload) != nil || payload.EventID != event {
		return Event{}, ErrSignature
	}
	return Event{ID: event, ApplicationID: app, KeyID: key}, nil
}

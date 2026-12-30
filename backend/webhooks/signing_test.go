package webhooks

import (
	"bytes"
	"encoding/base64"
	"net/http"
	"strings"
	"testing"
	"time"
)

const app = "20000000-0000-0000-0000-000000000001"
const key = "30000000-0000-0000-0000-000000000001"
const event = "40000000-0000-0000-0000-000000000001"

var instant = time.Unix(1800000000, 0)

func TestSigningVerification(t *testing.T) {
	secret := bytes.Repeat([]byte{7}, 32)
	body := []byte(`{"event_id":"` + event + `","status":"completed"}`)
	keys := map[string]ReceiverKey{key: {Secret: EncodeSecret(secret)}}
	headers := http.Header{}
	if err := Sign(headers, body, secret, app, key, event, instant); err != nil {
		t.Fatal(err)
	}
	if headers.Get(SignatureHeader) != "v1=51eb09378100c56e86e8f120ba11d871d899d8c6cbd789ecf1fcb111c38a58a0" {
		t.Fatal("signature does not match independent wire vector")
	}
	if got, err := Verify(headers, body, app, keys, instant); err != nil || got.ID != event {
		t.Fatalf("valid: %+v %v", got, err)
	}
	for _, name := range []string{ApplicationHeader, KeyHeader, TimestampHeader, EventHeader, SignatureHeader, "Idempotency-Key"} {
		t.Run(name, func(t *testing.T) {
			bad := headers.Clone()
			bad.Set(name, bad.Get(name)+"0")
			if _, err := Verify(bad, body, app, keys, instant); err == nil {
				t.Fatal("modified header accepted")
			}
			bad = headers.Clone()
			bad.Add(name, bad.Get(name))
			if _, err := Verify(bad, body, app, keys, instant); err == nil {
				t.Fatal("duplicate header accepted")
			}
			bad = headers.Clone()
			bad[strings.ToLower(name)] = []string{bad.Get(name)}
			if _, err := Verify(bad, body, app, keys, instant); err == nil {
				t.Fatal("case variant duplicate accepted")
			}
		})
	}
	for _, tc := range []struct {
		name string
		body []byte
		app  string
		keys map[string]ReceiverKey
		now  time.Time
	}{
		{"tampered body", append(append([]byte{}, body...), ' '), app, keys, instant},
		{"wrong application", body, key, keys, instant},
		{"unknown key", body, app, map[string]ReceiverKey{}, instant},
		{"wrong secret", body, app, map[string]ReceiverKey{key: {Secret: EncodeSecret(bytes.Repeat([]byte{9}, 32))}}, instant},
		{"retired", body, app, map[string]ReceiverKey{key: {Secret: EncodeSecret(secret), NotAfter: instant}}, instant},
		{"stale", body, app, keys, instant.Add(Tolerance + time.Second)},
		{"future", body, app, keys, instant.Add(-Tolerance - time.Second)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Verify(headers, tc.body, tc.app, tc.keys, tc.now); err == nil {
				t.Fatal("invalid request accepted")
			}
		})
	}
	for _, delta := range []time.Duration{-Tolerance, Tolerance} {
		if _, err := Verify(headers, body, app, keys, instant.Add(delta)); err != nil {
			t.Fatal("tolerance boundary rejected")
		}
	}
	wrong := []byte(`{"event_id":"` + key + `"}`)
	if err := Sign(headers, wrong, secret, app, key, event, instant); err != nil {
		t.Fatal(err)
	}
	if _, err := Verify(headers, wrong, app, keys, instant); err == nil {
		t.Fatal("mismatched payload event accepted")
	}
	if err := Sign(headers, body, nil, app, key, event, instant); err == nil {
		t.Fatal("unsigned delivery allowed")
	}
}
func TestDerivationIsolationAndRootRotation(t *testing.T) {
	encoded := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{3}, 32))
	raw := `{"old":"` + encoded + `","new":"` + base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{4}, 32)) + `"}`
	ring, err := ParseRoots(raw, "old")
	if err != nil {
		t.Fatal(err)
	}
	first, err := ring.Derive("old", app, key)
	if err != nil {
		t.Fatal(err)
	}
	fresh, err := ParseRoots(raw, "new")
	if err != nil {
		t.Fatal(err)
	}
	same, err := fresh.Derive("old", app, key)
	if err != nil || !bytes.Equal(first, same) {
		t.Fatal("root rollout changed existing keys")
	}
	for _, scope := range [][3]string{{"new", app, key}, {"old", key, key}, {"old", app, event}} {
		other, err := fresh.Derive(scope[0], scope[1], scope[2])
		if err != nil || bytes.Equal(first, other) {
			t.Fatal("derivation scopes not isolated")
		}
	}
	if _, err := fresh.Derive("missing", app, key); err == nil {
		t.Fatal("unknown root accepted")
	}
	for _, bad := range []string{"", "null", raw + "{}", `{"old":"short"}`, `{"old":"` + encoded + `","old":"` + encoded + `"}`, `{"old":null}`} {
		if _, err := ParseRoots(bad, "old"); err == nil {
			t.Fatal("bad root config accepted")
		}
	}
	if _, err := ParseRoots(raw, "absent"); err == nil {
		t.Fatal("missing active root accepted")
	}
}

package webhooks

import (
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"os"
	"regexp"
	"strings"
)

// RootRing deliberately keeps root bytes private. Do not serialize or log it.
type RootRing struct {
	active string
	roots  map[string][]byte
}

var rootName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
var ErrRootUnavailable = errors.New("webhook signing root unavailable")

func LoadEnvironment() (*RootRing, error) {
	return ParseRoots(os.Getenv("WEBHOOK_SIGNING_ROOT_KEYS"), os.Getenv("WEBHOOK_ACTIVE_SIGNING_ROOT_ID"))
}
func ParseRoots(raw, active string) (*RootRing, error) {
	bad := errors.New("configure WEBHOOK_SIGNING_ROOT_KEYS with unique root IDs and base64 32-byte values, and WEBHOOK_ACTIVE_SIGNING_ROOT_ID")
	if len(raw) > 16384 || !rootName.MatchString(active) {
		return nil, bad
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return nil, bad
	}
	ring := &RootRing{active: active, roots: map[string][]byte{}}
	for dec.More() {
		tok, err = dec.Token()
		if err != nil {
			return nil, bad
		}
		name, ok := tok.(string)
		if !ok || !rootName.MatchString(name) || ring.roots[name] != nil || len(ring.roots) >= 32 {
			return nil, bad
		}
		var encoded string
		if dec.Decode(&encoded) != nil {
			return nil, bad
		}
		key, err := base64.StdEncoding.Strict().DecodeString(encoded)
		if err != nil || len(key) != 32 || base64.StdEncoding.EncodeToString(key) != encoded {
			return nil, bad
		}
		ring.roots[name] = key
	}
	if _, err = dec.Token(); err != nil {
		return nil, bad
	}
	if dec.Decode(new(any)) != io.EOF || ring.roots[active] == nil {
		return nil, bad
	}
	return ring, nil
}
func (r *RootRing) ActiveID() string {
	if r == nil {
		return ""
	}
	return r.active
}
func (r *RootRing) Derive(root, app, key string) ([]byte, error) {
	if r == nil || r.roots[root] == nil {
		return nil, ErrRootUnavailable
	}
	if !CanonicalUUID(app) || !CanonicalUUID(key) {
		return nil, errors.New("invalid signing scope")
	}
	return hkdf.Key(sha256.New, r.roots[root], []byte("scheduler-webhook-signing-v1"), "application:"+app+"\nkey:"+key, 32)
}

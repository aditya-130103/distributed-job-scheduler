package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"net/http"
)

type submissionIdentity struct {
	keyHash, requestHash []byte
}

func identifySubmission(headers http.Header, job Job) (submissionIdentity, error) {
	values := headers.Values("Idempotency-Key")
	if len(values) == 0 {
		return submissionIdentity{}, nil
	}
	if len(values) != 1 || len(values[0]) == 0 || len(values[0]) > 128 {
		return submissionIdentity{}, fail(400, "invalid_idempotency_key")
	}
	key := values[0]
	for _, c := range key {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == ':' || c == '-') {
			return submissionIdentity{}, fail(400, "invalid_idempotency_key")
		}
	}
	// Preserve large integers and number spellings; marshaling sorts object keys.
	var payload any
	decoder := json.NewDecoder(bytes.NewReader(job.Payload))
	decoder.UseNumber()
	if err := decoder.Decode(&payload); err != nil {
		return submissionIdentity{}, fail(400, "invalid_payload")
	}
	canonical, err := json.Marshal(struct {
		Version        int    `json:"version"`
		Type           string `json:"type"`
		Payload        any    `json:"payload"`
		MaxRetries     int    `json:"max_retries"`
		TimeoutSeconds int    `json:"timeout_seconds"`
		CallbackURL    string `json:"callback_url"`
	}{1, job.Type, payload, job.MaxRetries, job.TimeoutSeconds, job.CallbackURL})
	if err != nil {
		return submissionIdentity{}, fail(400, "invalid_payload")
	}
	keyHash := sha256.Sum256([]byte(key))
	requestHash := sha256.Sum256(canonical)
	return submissionIdentity{keyHash[:], requestHash[:]}, nil
}

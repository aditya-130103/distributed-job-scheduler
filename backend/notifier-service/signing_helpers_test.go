package main

import (
	"bytes"
	"encoding/base64"
	"github.com/aditya-130103/distributed-job-scheduler/backend/webhooks"
	"testing"
)

func testSigningRoots(t *testing.T) *webhooks.RootRing {
	t.Helper()
	roots, err := webhooks.ParseRoots(`{"test":"`+base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{3}, 32))+`"}`, "test")
	if err != nil {
		t.Fatal(err)
	}
	return roots
}

func signedTestNotification(t *testing.T, destination string) notification {
	t.Helper()
	const app = "20000000-0000-0000-0000-000000000001"
	const key = "30000000-0000-0000-0000-000000000001"
	const event = "40000000-0000-0000-0000-000000000001"
	secret, err := testSigningRoots(t).Derive("test", app, key)
	if err != nil {
		t.Fatal(err)
	}
	return notification{ID: event, ApplicationID: app, SigningKeyID: key, signingSecret: secret, URL: destination, Payload: []byte(`{"event_id":"` + event + `"}`)}
}

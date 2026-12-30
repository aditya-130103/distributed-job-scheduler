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

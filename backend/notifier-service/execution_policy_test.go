package main

import (
	"context"
	"github.com/aditya-130103/distributed-job-scheduler/backend/executionpolicy"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func testWebhookClient(t *testing.T, origin string, timeout time.Duration) *http.Client {
	t.Helper()
	policy, err := executionpolicy.New(false, []executionpolicy.Destination{{Origin: origin, CIDRs: []string{"127.0.0.1/32", "::1/128"}}})
	if err != nil {
		t.Fatal(err)
	}
	client := webhookClient(timeout, policy)
	t.Cleanup(client.CloseIdleConnections)
	return client
}
func TestDeniedCallbackIsNeverSentOrRetried(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
	defer server.Close()
	client := webhookClient(time.Second, executionpolicy.DenyAll())
	defer client.CloseIdleConnections()
	result := sendWebhook(context.Background(), client, signedTestNotification(t, server.URL+"?token=private"))
	if result.Retry || result.Error != "destination_not_allowed" || calls.Load() != 0 {
		t.Fatalf("denied callback: %+v", result)
	}
	pool := integrationDB(t)
	id := seedNotification(t, pool, server.URL, 3)
	n := &notifier{roots: testSigningRoots(t), db: pool, client: client, config: notifierConfig{Timeout: time.Second}}
	if _, err := n.processOne(context.Background()); err != nil {
		t.Fatal(err)
	}
	deliveryStatus(t, pool, id, "exhausted", 1)
	if calls.Load() != 0 {
		t.Fatal("denied callback was sent")
	}
}

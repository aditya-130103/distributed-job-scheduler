package main

import (
	"context"
	"github.com/aditya-130103/distributed-job-scheduler/backend/executionpolicy"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"
)

func TestWebhookHTTPPolicy(t *testing.T) {
	for _, tc := range []struct {
		code  int
		retry bool
	}{{200, false}, {204, false}, {302, false}, {400, false}, {401, false}, {404, false}, {408, true}, {425, true}, {429, true}, {500, true}, {503, true}} {
		t.Run(strconv.Itoa(tc.code), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/" {
					t.Error("redirect followed")
				}
				w.Header().Set("Location", "/redirect")
				w.WriteHeader(tc.code)
			}))
			defer server.Close()
			client := testWebhookClient(t, server.URL, time.Second)
			defer client.CloseIdleConnections()
			result := sendWebhook(context.Background(), client, notification{ID: "event", URL: server.URL, Payload: []byte("{}")})
			if result.Status != tc.code || result.Retry != tc.retry || (result.Error == "") != (tc.code < 300) {
				t.Fatalf("policy: %+v", result)
			}
		})
	}
	for _, raw := range []string{"file:///tmp/secret", "http://user:password@localhost", "bad-url", "https://example.com/#fragment"} {
		if result := sendWebhook(context.Background(), webhookClient(time.Second, executionpolicy.DenyAll()), notification{URL: raw}); result.Error != "invalid_callback_url" || result.Retry {
			t.Fatalf("bad destination accepted: %+v", result)
		}
	}
}

func TestWebhookDeadlineAndRetryAfter(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer server.Close()
	defer close(release)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	client := testWebhookClient(t, server.URL, time.Second)
	defer client.CloseIdleConnections()
	result := sendWebhook(ctx, client, notification{URL: server.URL, Payload: []byte("{}")})
	if result.Error != "request_cancelled_or_timed_out" || !result.Retry {
		t.Fatalf("deadline: %+v", result)
	}
	now := time.Now().UTC().Truncate(time.Second)
	for _, tc := range []struct {
		value string
		want  time.Duration
	}{{"30", 30 * time.Second}, {"-1", 0}, {"oops", 0}, {"9223372036854775807", 24 * time.Hour}, {now.Add(time.Minute).Format(http.TimeFormat), time.Minute}} {
		if got := parseRetryAfter(tc.value, now); got != tc.want {
			t.Fatalf("Retry-After %s = %v", tc.value, got)
		}
	}
	for attempt := 1; attempt < 100; attempt++ {
		delay := retryDelay(attempt)
		if delay < 2500*time.Millisecond || delay > 5*time.Minute {
			t.Fatalf("backoff out of bounds: %v", delay)
		}
	}
}

func TestNotifierConfigRejectsInvalidSettings(t *testing.T) {
	for _, key := range []string{"NOTIFIER_CONCURRENCY", "NOTIFIER_POLL_INTERVAL_SECONDS", "WEBHOOK_TIMEOUT_SECONDS"} {
		for _, value := range []string{"0", "-1", "bad", "1000000"} {
			t.Run(key+value, func(t *testing.T) {
				t.Setenv(key, value)
				if _, err := loadNotifierConfig(); err == nil {
					t.Fatal("invalid config accepted")
				}
			})
		}
	}
}

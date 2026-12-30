package main

import (
	"bytes"
	"context"
	"errors"
	"github.com/aditya-130103/distributed-job-scheduler/backend/executionpolicy"
	"github.com/aditya-130103/distributed-job-scheduler/backend/webhooks"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type webhookResult struct {
	Status     int
	Error      string
	Retry      bool
	RetryAfter time.Duration
}

func webhookClient(timeout time.Duration, policy *executionpolicy.Policy) *http.Client {
	return policy.Client(timeout)
}

func parseRetryAfter(raw string, now time.Time) time.Duration {
	const capDelay = 24 * time.Hour
	if seconds, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64); err == nil {
		if seconds <= 0 {
			return 0
		}
		if seconds >= int64(capDelay/time.Second) {
			return capDelay
		}
		return time.Duration(seconds) * time.Second
	}
	when, err := http.ParseTime(raw)
	if err != nil || !when.After(now) {
		return 0
	}
	delay := when.Sub(now)
	if delay > capDelay {
		return capDelay
	}
	return delay
}

func sendWebhook(ctx context.Context, client *http.Client, d notification) webhookResult {
	u, err := url.Parse(d.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return webhookResult{Error: "invalid_callback_url"}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.URL, bytes.NewReader(d.Payload))
	if err != nil {
		return webhookResult{Error: "invalid_callback_url"}
	}
	req.Header.Set("Content-Type", "application/json")
	if err := webhooks.Sign(req.Header, d.Payload, d.signingSecret, d.ApplicationID, d.SigningKeyID, d.ID, time.Now()); err != nil {
		return webhookResult{Error: "signing_key_unavailable"}
	}
	resp, err := client.Do(req)
	if err != nil {
		if executionpolicy.IsViolation(err) {
			return webhookResult{Error: executionpolicy.Reason(err)}
		}
		// Do not persist net/http error strings containing destination URLs.
		reason := "transport_error"
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			reason = "request_timed_out"
		} else if errors.Is(ctx.Err(), context.Canceled) {
			reason = "request_cancelled"
		}
		return webhookResult{Error: reason, Retry: true}
	}
	defer resp.Body.Close()
	result := webhookResult{Status: resp.StatusCode}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return result
	}
	result.Error = "http_status_" + strconv.Itoa(resp.StatusCode)
	result.Retry = resp.StatusCode == 408 || resp.StatusCode == 425 || resp.StatusCode == 429 || resp.StatusCode >= 500
	if result.Retry {
		result.RetryAfter = parseRetryAfter(resp.Header.Get("Retry-After"), time.Now())
	}
	return result
}

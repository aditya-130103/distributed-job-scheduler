package main

import (
	"bytes"
	"context"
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

func webhookClient(timeout time.Duration) *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxResponseHeaderBytes = 32 << 10
	return &http.Client{Timeout: timeout, Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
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
	req.Header.Set("Idempotency-Key", d.ID)
	req.Header.Set("X-Scheduler-Event-ID", d.ID)
	resp, err := client.Do(req)
	if err != nil {
		// Do not persist net/http error strings containing destination URLs.
		reason := "transport_error"
		if ctx.Err() != nil {
			reason = "request_cancelled_or_timed_out"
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

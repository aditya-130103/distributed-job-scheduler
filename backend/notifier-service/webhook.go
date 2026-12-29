package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"time"
)

func sendWebhook(callbackURL string, payload WebhookPayload) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}

	resp, err := http.Post(callbackURL, "application/json", bytes.NewBuffer(body))
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		return fmt.Errorf("webhook returned status %d", resp.StatusCode)
	}
	return nil
}

func sendWebhookWithRetry(callbackURL string, payload WebhookPayload) error {
	var err error
	for attempt := 1; attempt <= 3; attempt++ {
		started := time.Now()
		slog.Info("callback.started", "job_id", payload.JobID, "callback_attempt", attempt)
		err = sendWebhook(callbackURL, payload)
		if err == nil {
			webhooksSentTotal.Inc()
			slog.Info("callback.delivered", "job_id", payload.JobID, "callback_attempt", attempt,
				"duration_ms", time.Since(started).Milliseconds())
			return nil
		}
		slog.Warn("callback.attempt_failed", "job_id", payload.JobID, "callback_attempt", attempt,
			"duration_ms", time.Since(started).Milliseconds(), "error", logError(err), "will_retry", attempt < 3)
		time.Sleep(time.Duration(attempt*attempt) * time.Second)
	}
	webhooksFailedTotal.Inc()
	slog.Error("callback.exhausted", "job_id", payload.JobID, "attempts", 3, "delivery_persisted", false)
	return err
}

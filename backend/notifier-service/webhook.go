package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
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
		err = sendWebhook(callbackURL, payload)
		if err == nil {
			webhooksSentTotal.Inc()
			return nil
		}
		log.Printf("webhook attempt %d failed: %v", attempt, err)
		time.Sleep(time.Duration(attempt*attempt) * time.Second)
	}
	webhooksFailedTotal.Inc()
	return err
}

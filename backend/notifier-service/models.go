package main

type WebhookPayload struct {
	JobID      string `json:"job_id"`
	Type       string `json:"type"`
	Status     string `json:"status"`
	Error      string `json:"error"`
	RetryCount string `json:"retry_count"`
	FailedAt   string `json:"failed_at"`
}

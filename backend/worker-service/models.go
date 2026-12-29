package main

import (
	"encoding/json"
	"time"
)

type Job struct {
	WorkerID       string          `json:"-"`
	LeaseUntil     time.Time       `json:"-"` // Conservative local deadline, including monotonic time.
	TaskUntil      time.Time       `json:"-"`
	ExecutionToken string          `json:"-"`
	ID             string          `json:"id"`
	Type           string          `json:"type"`
	Status         string          `json:"status"`
	Payload        json.RawMessage `json:"payload"`
	MaxRetries     int             `json:"max_retries"`
	RetryCount     int             `json:"retry_count"`
	TimeoutSeconds int             `json:"timeout_seconds"`
	CallbackURL    string          `json:"callback_url"`
	ErrorMessage   string          `json:"error_message"`
	CreatedAt      time.Time       `json:"created_at"`
	UpdatedAt      time.Time       `json:"updated_at"`
}

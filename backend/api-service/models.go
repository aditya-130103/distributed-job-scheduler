package main

import (
	"encoding/json"
	"time"
)

type Job struct {
	TeamID               string          `json:"team_id"`
	ApplicationID        string          `json:"application_id"`
	ApplicationName      string          `json:"application_name,omitempty"`
	CreatedByUserID      string          `json:"-"`
	CreatedByKeyID       string          `json:"-"`
	ID                   string          `json:"id"`
	Type                 string          `json:"type"`
	Status               string          `json:"status"`
	Payload              json.RawMessage `json:"payload"`
	MaxRetries           int             `json:"max_retries"`
	RetryCount           int             `json:"retry_count"`
	TimeoutSeconds       int             `json:"timeout_seconds"`
	CallbackURL          string          `json:"callback_url"`
	ErrorMessage         *string         `json:"error_message"`
	DeferredReason       *string         `json:"deferred_reason"`
	CircuitWaitStartedAt *time.Time      `json:"circuit_wait_started_at"`
	NextAttemptAt        *time.Time      `json:"next_attempt_at"`
	CreatedAt            time.Time       `json:"created_at"`
	UpdatedAt            time.Time       `json:"updated_at"`
}

type CreateJobRequest struct {
	ApplicationID  string          `json:"application_id,omitempty"`
	Type           string          `json:"type"`
	Payload        json.RawMessage `json:"payload"`
	MaxRetries     int             `json:"max_retries"`
	TimeoutSeconds int             `json:"timeout_seconds"`
	CallbackURL    string          `json:"callback_url"`
}

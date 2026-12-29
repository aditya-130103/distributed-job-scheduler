package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"time"
)

func executeJob(ctx context.Context, job Job) error {
	if job.TimeoutSeconds <= 0 || job.TimeoutSeconds > 3600 {
		return fmt.Errorf("timeout_seconds must be between 1 and 3600")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(job.TimeoutSeconds)*time.Second)
	defer cancel()
	switch job.Type {
	case "noop":
		return ctx.Err()
	case "http_call":
		var payload struct {
			URL string `json:"url"`
		}
		if err := json.Unmarshal(job.Payload, &payload); err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, payload.URL, nil)
		if err != nil {
			return err
		}
		if job.ID != "" {
			req.Header.Set("Idempotency-Key", job.ID)
		}
		response, err := http.DefaultClient.Do(req)
		if err != nil {
			return err
		}
		defer response.Body.Close()
		if response.StatusCode < 200 || response.StatusCode >= 300 {
			return fmt.Errorf("http_call returned status %d", response.StatusCode)
		}
		_, err = io.Copy(io.Discard, io.LimitReader(response.Body, 1<<20))
		return err
	case "shell":
		var payload struct {
			Command string `json:"command"`
		}
		if err := json.Unmarshal(job.Payload, &payload); err != nil {
			return err
		}
		// Trusted deployments only: this is not a sandbox for untrusted code.
		cmd := exec.CommandContext(ctx, "sh", "-c", payload.Command)
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		return cmd.Run()
	default:
		return fmt.Errorf("unknown job type: %s", job.Type)
	}
}

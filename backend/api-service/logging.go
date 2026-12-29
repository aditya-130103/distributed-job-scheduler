package main

import (
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"os"
)

func initLogging() {
	level := slog.LevelInfo
	if value := os.Getenv("LOG_LEVEL"); value != "" {
		if err := level.UnmarshalText([]byte(value)); err != nil {
			slog.Warn("invalid LOG_LEVEL; using INFO")
			level = slog.LevelInfo
		}
	}
	instance, _ := os.Hostname()
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: level})).
		With("service", "api-service", "instance", instance, "pid", os.Getpid()))
}

// Transport errors can contain complete URLs, including credentials or tokens.
// Retain their cause without logging request destinations or payloads.
func logError(err error) string {
	if err == nil {
		return ""
	}
	var transport *url.Error
	if errors.As(err, &transport) {
		return logError(transport.Err)
	}
	return err.Error()
}

func requestLogger(r *http.Request, scope accessScope) *slog.Logger {
	return slog.Default().With("request_id", requestID(r), "team_id", scope.TeamID, "application_id", scope.ApplicationID, "user_id", scope.UserID, "key_id", scope.KeyID)
}

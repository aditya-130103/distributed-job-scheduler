package main

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/aditya-130103/distributed-job-scheduler/backend/executionpolicy"
)

type executionFailure struct {
	reason     string
	retryable  bool
	httpStatus int
	retryAfter time.Duration
}

func (e *executionFailure) Error() string { return e.reason }

func classifyFailure(err error) executionFailure {
	if err == nil {
		return executionFailure{}
	}
	if executionpolicy.IsViolation(err) {
		return executionFailure{reason: executionpolicy.Reason(err)}
	}
	var failure *executionFailure
	if errors.As(err, &failure) {
		return *failure
	}
	// Unknown execution errors (including trusted shell exits and timeouts) keep
	// their existing retry behavior. HTTP/policy failures are explicitly typed.
	return executionFailure{reason: err.Error(), retryable: true}
}

func httpFailure(status int, retryAfter string, now time.Time) error {
	temporary := status == 408 || status == 425 || status == 429 || (status >= 500 && status <= 599 && status != 501 && status != 505)
	failure := &executionFailure{reason: "http_status_" + strconv.Itoa(status), retryable: temporary, httpStatus: status}
	if temporary {
		failure.retryAfter = retryAfterDelay(retryAfter, now)
	}
	return failure
}

func retryAfterDelay(raw string, now time.Time) time.Duration {
	const limit = 15 * time.Minute
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0
	}
	if seconds, err := strconv.ParseInt(raw, 10, 64); err == nil {
		if seconds <= 0 {
			return 0
		}
		if seconds >= int64(limit/time.Second) {
			return limit
		}
		return time.Duration(seconds) * time.Second
	}
	when, err := http.ParseTime(raw)
	if err != nil || !when.After(now) {
		return 0
	}
	return min(when.Sub(now), limit)
}

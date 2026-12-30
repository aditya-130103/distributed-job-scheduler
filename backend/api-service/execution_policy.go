package main

import (
	"github.com/aditya-130103/distributed-job-scheduler/backend/executionpolicy"
	"net/http"
	"strings"
)

var executionPolicy = executionpolicy.DenyAll()

func rejectExecution(w http.ResponseWriter, r *http.Request, scope accessScope, kind string, err error) {
	code := executionpolicy.Reason(err)
	status := http.StatusForbidden
	if strings.HasPrefix(code, "invalid_") {
		status = http.StatusBadRequest
	}
	requestLogger(r, scope).Warn("job.rejected", "job_type", kind, "reason", code)
	writeError(w, code, status)
}

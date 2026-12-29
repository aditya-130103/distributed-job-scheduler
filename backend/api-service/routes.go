package main

import (
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/prometheus/client_golang/prometheus/promhttp"
)

func newAPIMux(auth *authServer) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", homeHandler)
	mux.HandleFunc("GET /auth/login", auth.loginHandler)
	mux.HandleFunc("GET /auth/callback", auth.callbackHandler)
	mux.HandleFunc("POST /auth/logout", auth.protect(auth.logoutHandler))
	for route, handler := range map[string]http.HandlerFunc{
		"GET /me": meHandler, "GET /teams": teamsHandler, "GET /teams/{team_id}/applications": applicationsHandler,
		"POST /jobs": createJobHandler, "GET /jobs": getJobHandler, "GET /jobs/summary": jobSummaryHandler,
		"GET /jobs/{id}": getJobByIdHandler, "PUT /jobs/{id}": updateJobHandler, "POST /jobs/{id}/cancel": cancelJobHandler,
		"GET /jobs/{id}/notification": getNotificationHandler, "POST /jobs/{id}/notification/replay": replayNotificationHandler,
	} {
		mux.HandleFunc(route, auth.protect(handler))
	}
	return mux
}
func startPrivateMetrics() {
	address := os.Getenv("METRICS_ADDR")
	if address == "" {
		address = ":9090"
	}
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", promhttp.Handler())
	go func() {
		server := &http.Server{Addr: address, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
		if err := server.ListenAndServe(); err != nil {
			slog.Error("metrics.listener_failed", "error", logError(err))
		}
	}()
}

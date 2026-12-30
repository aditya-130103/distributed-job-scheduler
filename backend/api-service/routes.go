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
		"GET /platform/teams": platformTeamsHandler, "POST /platform/teams": createTeamHandler, "POST /platform/teams/{team_id}/first-owner": firstOwnerHandler,
		"GET /directory":                     directoryHandler,
		"POST /teams/{team_id}/applications": createApplicationHandler, "PATCH /teams/{team_id}/applications/{application_id}": applicationStateHandler,
		"GET /teams/{team_id}/members": membersHandler, "PUT /teams/{team_id}/members": changeMemberHandler, "DELETE /teams/{team_id}/members/{user_id}": changeMemberHandler,
		"GET /teams/{team_id}/applications/{application_id}/keys": keysHandler, "POST /teams/{team_id}/applications/{application_id}/keys": createKeyHandler,
		"DELETE /teams/{team_id}/applications/{application_id}/keys/{key_id}": revokeKeyHandler, "GET /teams/{team_id}/audit": auditHandler,
		"GET /teams/{team_id}/applications/{application_id}/webhook-keys":                    webhookKeysHandler,
		"POST /teams/{team_id}/applications/{application_id}/webhook-keys":                   stageWebhookKeyHandler,
		"POST /teams/{team_id}/applications/{application_id}/webhook-keys/{key_id}/activate": activateWebhookKeyHandler,
		"DELETE /teams/{team_id}/applications/{application_id}/webhook-keys/{key_id}":        revokeWebhookKeyHandler,
		"GET /me": meHandler, "GET /teams": teamsHandler, "GET /teams/{team_id}/applications": applicationsHandler,
		"POST /jobs": createJobHandler, "GET /jobs": getJobHandler, "GET /jobs/summary": jobSummaryHandler,
		"GET /jobs/{id}": getJobByIdHandler, "PUT /jobs/{id}": updateJobHandler, "POST /jobs/{id}/cancel": cancelJobHandler,
		"GET /jobs/{id}/attempts":     getJobAttemptsHandler,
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

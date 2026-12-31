// Package servicehealth provides the private probe contract shared by scheduler services.
package servicehealth

import (
	"context"
	"errors"
	"net"
	"net/http"
	"sync/atomic"
	"time"
)

// Checks must honor context cancellation. Only readiness calls dependencies.
type Check func(context.Context) error

type Health struct {
	started  atomic.Bool
	draining atomic.Bool
	checks   []Check
	checking chan struct{}
}

func New(checks ...Check) *Health {
	return &Health{checks: checks, checking: make(chan struct{}, 1)}
}

func (h *Health) Started() { h.started.Store(true) }
func (h *Health) Drain()   { h.draining.Store(true) }

func respond(w http.ResponseWriter, ok bool) {
	w.Header().Set("Cache-Control", "no-store")
	if !ok {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte("ok\n"))
}

func (h *Health) Handler(metrics http.Handler) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /startupz", func(w http.ResponseWriter, r *http.Request) { respond(w, h.started.Load()) })
	mux.HandleFunc("GET /livez", func(w http.ResponseWriter, r *http.Request) { respond(w, true) })
	mux.HandleFunc("GET /readyz", h.ready)
	if metrics != nil {
		mux.Handle("GET /metrics", metrics)
	}
	return mux
}

func (h *Health) ready(w http.ResponseWriter, r *http.Request) {
	if !h.started.Load() || h.draining.Load() {
		respond(w, false)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), time.Second)
	defer cancel()
	// Bound concurrent dependency work, including when a client floods probes.
	select {
	case h.checking <- struct{}{}:
		defer func() { <-h.checking }()
	case <-ctx.Done():
		respond(w, false)
		return
	}
	for _, check := range h.checks {
		if ctx.Err() != nil || check(ctx) != nil {
			respond(w, false)
			return
		}
	}
	respond(w, ctx.Err() == nil && !h.draining.Load())
}

// Admit preserves requests already admitted while refusing new work during drain.
func (h *Health) Admit(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !h.started.Load() || h.draining.Load() {
			w.Header().Set("Retry-After", "1")
			respond(w, false)
			return
		}
		next.ServeHTTP(w, r)
	})
}

type Server struct {
	http *http.Server
	// Done receives a single Serve result; nil means intentional shutdown.
	Done <-chan error
}

// Listen binds synchronously so a missing probe listener cannot go unnoticed.
func (h *Health) Listen(address string, metrics http.Handler) (*Server, error) {
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return nil, err
	}
	srv := &http.Server{Handler: h.Handler(metrics), ReadHeaderTimeout: 2 * time.Second,
		ReadTimeout: 3 * time.Second, WriteTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second}
	done := make(chan error, 1)
	go func() {
		err := srv.Serve(listener)
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
		done <- err
	}()
	return &Server{http: srv, Done: done}, nil
}

func (s *Server) Close() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if s.http.Shutdown(ctx) != nil {
		_ = s.http.Close()
	}
}

// Wait bounds lifecycle joins; durable leases recover work that cannot settle.
func Wait(done <-chan struct{}, limit time.Duration) bool {
	timer := time.NewTimer(limit)
	defer timer.Stop()
	select {
	case <-done:
		return true
	case <-timer.C:
		return false
	}
}

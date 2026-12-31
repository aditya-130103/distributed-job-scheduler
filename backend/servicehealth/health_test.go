package servicehealth

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func status(h http.Handler, path string) int {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
	return w.Code
}

func TestProbeLifecycleAndDependencyIsolation(t *testing.T) {
	var calls atomic.Int32
	var failed atomic.Bool
	health := New(func(ctx context.Context) error {
		calls.Add(1)
		if failed.Load() {
			return errors.New("private dependency details")
		}
		return nil
	})
	h := health.Handler(nil)
	if status(h, "/startupz") != 503 || status(h, "/readyz") != 503 || calls.Load() != 0 {
		t.Fatal("ready before startup")
	}
	health.Started()
	if status(h, "/startupz") != 200 || status(h, "/readyz") != 200 {
		t.Fatal("startup failed")
	}
	failed.Store(true)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/readyz", nil))
	if w.Code != 503 || w.Body.String() != "unavailable\n" {
		t.Fatal("dependency error leaked or ignored")
	}
	before := calls.Load()
	if status(h, "/livez") != 200 || status(h, "/startupz") != 200 || calls.Load() != before {
		t.Fatal("dependency outage affects liveness/startup")
	}
	failed.Store(false)
	if status(h, "/readyz") != 200 {
		t.Fatal("readiness did not recover")
	}
	health.Drain()
	before = calls.Load()
	if status(h, "/readyz") != 503 || status(h, "/livez") != 200 || calls.Load() != before {
		t.Fatal("wrong draining probes")
	}
}

func TestReadinessDeadlineAndBoundedConcurrency(t *testing.T) {
	started := make(chan struct{}, 1)
	var calls atomic.Int32
	health := New(func(ctx context.Context) error {
		calls.Add(1)
		started <- struct{}{}
		<-ctx.Done()
		return ctx.Err()
	})
	health.Started()
	h := health.Handler(nil)
	done := make(chan int, 1)
	go func() { done <- status(h, "/readyz") }()
	<-started
	// A second probe cannot fan out extra dependency calls while the first runs.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/readyz", nil).WithContext(ctx))
	if w.Code != 503 || calls.Load() != 1 {
		t.Fatal("unbounded concurrent dependency checks")
	}
	select {
	case code := <-done:
		if code != 503 {
			t.Fatal("dependency timeout passed readiness")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("probe exceeded deadline")
	}
}

func TestDrainRejectsNewRequestsAndPreservesAdmittedWork(t *testing.T) {
	health := New()
	health.Started()
	started, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	handler := health.Admit(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-release
		w.WriteHeader(http.StatusCreated)
	}))
	first := httptest.NewRecorder()
	go func() { handler.ServeHTTP(first, httptest.NewRequest("POST", "/jobs", nil)); close(done) }()
	<-started
	health.Drain()
	next := httptest.NewRecorder()
	handler.ServeHTTP(next, httptest.NewRequest("POST", "/jobs", nil))
	if next.Code != 503 || next.Header().Get("Retry-After") != "1" {
		t.Fatal("new request admitted while draining")
	}
	close(release)
	<-done
	if first.Code != 201 {
		t.Fatal("admitted request lost")
	}
}

func TestDrainDuringReadinessCheck(t *testing.T) {
	health := New()
	health.checks = []Check{func(context.Context) error { health.Drain(); return nil }}
	health.Started()
	if status(health.Handler(nil), "/readyz") != 503 {
		t.Fatal("probe reported ready after drain")
	}
}

func TestListenerConflictFailsSynchronouslyAndCloses(t *testing.T) {
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()
	health := New()
	if s, err := health.Listen(occupied.Addr().String(), nil); err == nil {
		s.Close()
		t.Fatal("listener conflict ignored")
	}
	server, err := health.Listen("127.0.0.1:0", nil)
	if err != nil {
		t.Fatal(err)
	}
	server.Close()
	select {
	case err := <-server.Done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("private listener did not stop")
	}
}

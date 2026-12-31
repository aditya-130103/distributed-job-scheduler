package main

import (
	"context"
	"testing"
)

func TestBacklogMetricsExcludeFutureRetriesAndTerminalJobs(t *testing.T) {
	pool := integrationDB(t)
	old := db
	db = pool
	defer func() { db = old }()
	_, err := pool.Exec(context.Background(), `INSERT INTO jobs(type,status,created_at,next_attempt_at) VALUES
 ('noop','pending',now()-interval '5 minutes',NULL),
 ('noop','pending',now()-interval '1 hour',now()+interval '30 minutes'),
 ('noop','completed',now()-interval '2 hours',NULL)`)
	if err != nil {
		t.Fatal(err)
	}
	s, err := readBacklog(context.Background())
	if err != nil || s.Ready != 1 || s.Waiting != 1 || s.Running != 0 || s.JobAge < 299 || s.JobAge > 310 {
		t.Fatalf("incorrect backlog: %+v %v", s, err)
	}
}

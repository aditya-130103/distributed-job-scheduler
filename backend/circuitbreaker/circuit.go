// Package circuitbreaker coordinates destination admission inside caller transactions.
package circuitbreaker

import (
	"context"
	"crypto/rand"
	"errors"
	"github.com/jackc/pgx/v5"
	"log/slog"
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const MaxWait = time.Hour

type Permit struct {
	Traffic, Origin, Token string
	Generation             int64
}
type Decision struct {
	Permit  Permit
	Allowed bool
	State   string
	Due     time.Time
}

func Origin(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Opaque != "" || u.Fragment != "" || raw != strings.TrimSpace(raw) || (u.Scheme != "http" && u.Scheme != "https") {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if host == "" || strings.Contains(host, "%") || strings.HasSuffix(host, ".") {
		return ""
	}
	if a, e := netip.ParseAddr(host); e == nil {
		host = a.Unmap().String()
	}
	port := u.Port()
	if port == "" {
		if strings.HasSuffix(u.Host, ":") {
			return ""
		}
		if u.Scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	}
	n, e := strconv.Atoi(port)
	if e != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
		return ""
	}
	return u.Scheme + "://" + net.JoinHostPort(host, port)
}

type row struct {
	state               string
	generation          int64
	failures            int
	window, open, probe *time.Time
	token               *string
	now                 time.Time
}

func locked(ctx context.Context, tx pgx.Tx, traffic, origin string) (row, error) {
	var r row
	err := tx.QueryRow(ctx, `SELECT state,generation,failures,window_started_at,open_until,probe_until,probe_token::text,clock_timestamp()
 FROM destination_circuits WHERE traffic=$1 AND origin=$2 FOR UPDATE`, traffic, origin).Scan(&r.state, &r.generation, &r.failures, &r.window, &r.open, &r.probe, &r.token, &r.now)
	return r, err
}

// Gate shares the transaction recording a claim or a durable deferral.
func Gate(ctx context.Context, tx pgx.Tx, traffic, origin string, lease time.Duration) (Decision, error) {
	d := Decision{Permit: Permit{Traffic: traffic, Origin: origin}}
	if origin == "" {
		d.Allowed = true
		return d, nil
	}
	if traffic != "job" && traffic != "callback" {
		return d, errors.New("invalid circuit traffic")
	}
	_, err := tx.Exec(ctx, `INSERT INTO destination_circuits(traffic,origin) VALUES($1,$2) ON CONFLICT DO NOTHING`, traffic, origin)
	if err != nil {
		return d, err
	}
	r, err := locked(ctx, tx, traffic, origin)
	if err != nil {
		return d, err
	}
	d.Permit.Generation = r.generation
	d.State = r.state
	if r.state == "closed" {
		d.Allowed = true
		return d, nil
	}
	if r.state == "open" && r.open.After(r.now) {
		d.Due = *r.open
		return d, nil
	}
	if r.state == "half_open" && r.probe.After(r.now) {
		d.Due = *r.probe
		return d, nil
	}
	if lease < time.Second || lease > 2*time.Hour {
		return d, errors.New("invalid circuit probe lease")
	}
	err = tx.QueryRow(ctx, `UPDATE destination_circuits SET state='half_open',generation=generation+1,
 probe_token=gen_random_uuid(),probe_until=clock_timestamp()+($3*interval '1 millisecond'),updated_at=clock_timestamp()
 WHERE traffic=$1 AND origin=$2 RETURNING generation,probe_token::text`, traffic, origin, lease.Milliseconds()).Scan(&d.Permit.Generation, &d.Permit.Token)
	d.State = "half_open"
	d.Allowed = err == nil
	return d, err
}

// Observe shares the fenced execution outcome transaction. Stale results do nothing.
func Observe(ctx context.Context, tx pgx.Tx, p Permit, result string) (string, error) {
	if p.Origin == "" {
		return "", nil
	}
	if result != "success" && result != "failure" && result != "neutral" {
		return "", errors.New("invalid circuit outcome")
	}
	r, err := locked(ctx, tx, p.Traffic, p.Origin)
	if err != nil {
		return "", err
	}
	if r.generation != p.Generation {
		return "stale", nil
	}
	if r.state == "half_open" {
		if r.token == nil || *r.token != p.Token || !r.probe.After(r.now) {
			return "stale", nil
		}
		if result == "success" {
			_, err = tx.Exec(ctx, `UPDATE destination_circuits SET state='closed',generation=generation+1,failures=0,window_started_at=NULL,
    open_until=NULL,probe_token=NULL,probe_until=NULL,updated_at=clock_timestamp() WHERE traffic=$1 AND origin=$2`, p.Traffic, p.Origin)
			return "closed", err
		}
		_, err = tx.Exec(ctx, `UPDATE destination_circuits SET state='open',generation=generation+1,open_until=clock_timestamp()+interval '30 seconds',
   probe_token=NULL,probe_until=NULL,updated_at=clock_timestamp() WHERE traffic=$1 AND origin=$2`, p.Traffic, p.Origin)
		return "opened", err
	}
	if r.state != "closed" {
		return "stale", nil
	}
	if result == "neutral" {
		return "neutral", nil
	}
	if result == "success" {
		_, err = tx.Exec(ctx, `UPDATE destination_circuits SET failures=0,window_started_at=NULL,updated_at=clock_timestamp() WHERE traffic=$1 AND origin=$2`, p.Traffic, p.Origin)
		return "success", err
	}
	count := r.failures + 1
	window := r.window
	if window == nil || r.now.Sub(*window) >= time.Minute {
		count = 1
		window = &r.now
	}
	if count >= 5 {
		_, err = tx.Exec(ctx, `UPDATE destination_circuits SET state='open',generation=generation+1,failures=$3,window_started_at=$4,
   open_until=clock_timestamp()+interval '30 seconds',updated_at=clock_timestamp() WHERE traffic=$1 AND origin=$2`, p.Traffic, p.Origin, count, window)
		return "opened", err
	}
	_, err = tx.Exec(ctx, `UPDATE destination_circuits SET failures=$3,window_started_at=$4,updated_at=clock_timestamp() WHERE traffic=$1 AND origin=$2`, p.Traffic, p.Origin, count, window)
	return "failure", err
}
func HTTPResult(status int, reason string) string {
	if status >= 200 && status < 300 || status == 0 && reason == "" {
		return "success"
	}
	if status == 408 || status >= 500 && status <= 599 && status != 501 && status != 505 {
		return "failure"
	}
	if status == 0 && (reason == "http_transport_error" || reason == "transport_error" || reason == "context deadline exceeded" || reason == "request_timed_out") {
		return "failure"
	}
	return "neutral"
}
func Log(p Permit, outcome string) {
	if p.Origin != "" {
		slog.Info("circuit.observed", "traffic", p.Traffic, "origin", p.Origin, "outcome", outcome)
	}
}
func Reason(d Decision) string { return "circuit_" + d.State }
func Delay(d Decision, first *time.Time, now time.Time) time.Time {
	var b [1]byte
	_, _ = rand.Read(b[:])
	due := d.Due.Add(time.Duration(b[0]) * 4 * time.Millisecond)
	if first != nil && first.Add(MaxWait).Before(due) {
		due = first.Add(MaxWait)
	}
	if due.Before(now) {
		return now
	}
	return due
}
func Expired(first *time.Time, now time.Time) bool {
	return first != nil && !now.Before(first.Add(MaxWait))
}

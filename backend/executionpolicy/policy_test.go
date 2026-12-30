package executionpolicy

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func mustPolicy(t *testing.T, d ...Destination) *Policy {
	t.Helper()
	p, err := New(false, d)
	if err != nil {
		t.Fatal(err)
	}
	return p
}
func TestDefaultAndExactOriginValidation(t *testing.T) {
	p := DenyAll()
	if p.ShellAllowed() || Reason(p.ValidateJob("shell", []byte(`{"command":"echo hello"}`), "")) != "shell_jobs_disabled" {
		t.Fatal("shell enabled by default")
	}
	if err := p.ValidateJob("noop", []byte("{}"), ""); err != nil {
		t.Fatal(err)
	}
	if Reason(p.ValidateURL("https://receiver.example/work")) != "destination_not_allowed" {
		t.Fatal("outbound request enabled by default")
	}
	p = mustPolicy(t, Destination{Origin: "https://receiver.example"})
	for _, raw := range []string{"https://receiver.example/work?token=secret", "https://RECEIVER.example:443/work"} {
		if err := p.ValidateURL(raw); err != nil {
			t.Errorf("valid URL %s: %v", raw, err)
		}
	}
	for _, raw := range []string{"http://receiver.example", "https://receiver.example:444", "https://receiver.example.attacker.test", "https://other.example", "https://user:password@receiver.example", "https://receiver.example/#fragment", "file:///tmp/private", "https://receiver.example.", "https://receiver.example:", "https://receiver.example:0443", "http://[fe80::1%25en0]/", " https://receiver.example"} {
		if err := p.ValidateURL(raw); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
	if !IsViolation(p.ValidateJob("http_call", []byte(`{"url":7}`), "")) {
		t.Fatal("invalid payload accepted")
	}
	if !IsViolation(p.ValidateJob("noop", []byte("{}"), "http://unapproved.example")) {
		t.Fatal("unchecked callback")
	}
}
func TestConfigurationFailsClosed(t *testing.T) {
	t.Setenv("ALLOW_SHELL_JOBS", "false")
	for _, raw := range []string{`null`, `{}`, `[{"origin":"https://ok.example","unknown":true}]`, `[{"origin":"https://ok.example/path"}]`, `[{"origin":"https://ok.example?secret=value"}]`, `[{"origin":"https://ok.example","cidrs":["10.1.2.3/8"]}]`, `[{"origin":"https://ok.example","cidrs":["bad"]}]`, `[] []`, `[{"origin":"https://ok.example"},{"origin":"https://ok.example:443"}]`} {
		t.Setenv("EXECUTION_ALLOWED_DESTINATIONS", raw)
		if _, err := LoadEnvironment(); err == nil {
			t.Errorf("accepted invalid configuration: %s", raw)
		}
	}
	t.Setenv("EXECUTION_ALLOWED_DESTINATIONS", "[]")
	t.Setenv("ALLOW_SHELL_JOBS", "sometimes")
	if _, err := LoadEnvironment(); err == nil {
		t.Fatal("invalid boolean accepted")
	}
	t.Setenv("ALLOW_SHELL_JOBS", "true")
	p, err := LoadEnvironment()
	if err != nil || !p.ShellAllowed() {
		t.Fatalf("explicit shell opt-in: %v", err)
	}
}
func TestAddressBoundaries(t *testing.T) {
	tests := []struct {
		ip      string
		cidrs   []string
		allowed bool
	}{
		{"127.0.0.1", nil, false}, {"10.20.30.40", nil, false}, {"::1", nil, false}, {"::ffff:127.0.0.1", nil, false},
		{"127.0.0.1", []string{"127.0.0.1/32"}, true}, {"::ffff:127.0.0.1", []string{"127.0.0.1/32"}, true}, {"::1", []string{"::1/128"}, true},
		{"10.20.30.40", []string{"10.20.30.40/32"}, true}, {"10.20.30.41", []string{"10.20.30.40/32"}, false},
		{"169.254.169.254", []string{"169.254.0.0/16"}, false}, {"100.100.100.200", []string{"100.100.100.200/32"}, false},
		{"fd00:ec2::254", []string{"fd00:ec2::254/128"}, false}, {"64:ff9b::7f00:1", []string{"64:ff9b::/96"}, false},
		{"0.0.0.0", []string{"0.0.0.0/0"}, false}, {"224.0.0.1", []string{"0.0.0.0/0"}, false}, {"100.64.0.2", nil, false},
	}
	for _, tc := range tests {
		t.Run(tc.ip, func(t *testing.T) {
			origin := "http://" + net.JoinHostPort(tc.ip, "8080")
			p := mustPolicy(t, Destination{Origin: origin, CIDRs: tc.cidrs})
			if got := p.ValidateURL(origin) == nil; got != tc.allowed {
				t.Fatalf("allowed=%v want=%v", got, tc.allowed)
			}
		})
	}
}
func TestDNSAnswersAndPinnedConnections(t *testing.T) {
	for _, tc := range []struct {
		name     string
		ips      []string
		cidrs    []string
		wantDial string
	}{
		{"public", []string{"203.0.113.7"}, nil, "203.0.113.7:8080"},
		{"rebound_private", []string{"10.20.30.40"}, nil, ""},
		{"mixed_answers", []string{"203.0.113.7", "127.0.0.1"}, nil, ""},
		{"approved_private", []string{"10.20.30.40"}, []string{"10.20.30.40/32"}, "10.20.30.40:8080"},
		{"private_changed", []string{"10.20.30.41"}, []string{"10.20.30.40/32"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := mustPolicy(t, Destination{Origin: "http://receiver.test:8080", CIDRs: tc.cidrs})
			lookups := 0
			dialed := ""
			p.lookup = func(ctx context.Context, network, host string) ([]netip.Addr, error) {
				lookups++
				if host != "receiver.test" {
					t.Fatal("unexpected lookup")
				}
				var ips []netip.Addr
				for _, raw := range tc.ips {
					ips = append(ips, netip.MustParseAddr(raw))
				}
				return ips, nil
			}
			p.dial = func(ctx context.Context, network, address string) (net.Conn, error) {
				dialed = address
				return nil, errors.New("deliberate connection failure")
			}
			client := p.Client(time.Second)
			defer client.CloseIdleConnections()
			_, err := client.Get("http://receiver.test:8080/path?token=private")
			if lookups != 1 || dialed != tc.wantDial {
				t.Fatalf("lookup/dial: %d %s", lookups, dialed)
			}
			if tc.wantDial == "" && Reason(err) != "destination_address_not_allowed" {
				t.Fatalf("missing policy reason: %v", SafeHTTPError(err))
			}
			if strings.Contains(SafeHTTPError(err).Error(), "private") {
				t.Fatal("query secret in safe error")
			}
		})
	}
}
func TestRealHTTPRedirectProxyAndTLSBehavior(t *testing.T) {
	var proxyCalls, redirectCalls atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { proxyCalls.Add(1) }))
	defer proxy.Close()
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { redirectCalls.Add(1) }))
	defer target.Close()
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, target.URL, 302)
			return
		}
		io.WriteString(w, "received")
	}))
	defer receiver.Close()
	t.Setenv("HTTP_PROXY", proxy.URL)
	t.Setenv("HTTPS_PROXY", proxy.URL)
	t.Setenv("ALL_PROXY", proxy.URL)
	t.Setenv("NO_PROXY", "")
	p := mustPolicy(t, Destination{Origin: receiver.URL, CIDRs: []string{"127.0.0.1/32"}})
	client := p.Client(time.Second)
	defer client.CloseIdleConnections()
	response, err := client.Get(receiver.URL)
	if err != nil {
		t.Fatal(SafeHTTPError(err))
	}
	body, _ := io.ReadAll(response.Body)
	response.Body.Close()
	if string(body) != "received" || proxyCalls.Load() != 0 {
		t.Fatal("proxy policy bypass")
	}
	response, err = client.Get(receiver.URL + "/redirect")
	if err != nil {
		t.Fatal(SafeHTTPError(err))
	}
	response.Body.Close()
	if response.StatusCode != 302 || redirectCalls.Load() != 0 {
		t.Fatal("redirect followed")
	}
	req, _ := http.NewRequest(http.MethodGet, receiver.URL, nil)
	req.Host = "other.example"
	if _, err = client.Do(req); Reason(err) != "destination_host_override" {
		t.Fatal("Host override accepted")
	}
	tlsServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer tlsServer.Close()
	tlsClient := mustPolicy(t, Destination{Origin: tlsServer.URL, CIDRs: []string{"127.0.0.1/32"}}).Client(time.Second)
	defer tlsClient.CloseIdleConnections()
	if response, err = tlsClient.Get(tlsServer.URL); err == nil {
		response.Body.Close()
		t.Fatal("untrusted TLS certificate accepted")
	}
}
func TestDNSHonorsRequestDeadline(t *testing.T) {
	p := mustPolicy(t, Destination{Origin: "https://receiver.test"})
	p.lookup = func(ctx context.Context, network, host string) ([]netip.Addr, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://receiver.test", nil)
	client := p.Client(time.Second)
	defer client.CloseIdleConnections()
	_, err := client.Do(req)
	if !errors.Is(SafeHTTPError(err), context.DeadlineExceeded) {
		t.Fatalf("lost deadline: %v", SafeHTTPError(err))
	}
}

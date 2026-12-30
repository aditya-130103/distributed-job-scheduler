// Package executionpolicy is the shared admission and outbound connection policy.
package executionpolicy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
)

type Destination struct {
	Origin string   `json:"origin"`
	CIDRs  []string `json:"cidrs,omitempty"`
}
type Violation struct{ Code string }

func (e *Violation) Error() string { return e.Code }
func Denied(code string) error     { return &Violation{Code: code} }
func IsViolation(err error) bool   { var e *Violation; return errors.As(err, &e) }
func Reason(err error) string {
	var e *Violation
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}
func SafeHTTPError(err error) error {
	var v *Violation
	if errors.As(err, &v) {
		return v
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return context.DeadlineExceeded
	}
	if errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	return errors.New("http_transport_error")
}

type rule struct {
	origin, address string
	cidrs           []netip.Prefix
}
type Policy struct {
	allowShell bool
	rules      map[string]*rule
	lookup     func(context.Context, string, string) ([]netip.Addr, error)
	dial       func(context.Context, string, string) (net.Conn, error)
}

func DenyAll() *Policy { p, _ := New(false, nil); return p }
func LoadEnvironment() (*Policy, error) {
	enabled := false
	if raw := os.Getenv("ALLOW_SHELL_JOBS"); raw != "" {
		var err error
		enabled, err = strconv.ParseBool(raw)
		if err != nil {
			return nil, errors.New("ALLOW_SHELL_JOBS must be a boolean")
		}
	}
	raw := os.Getenv("EXECUTION_ALLOWED_DESTINATIONS")
	var destinations []Destination
	if raw != "" {
		if len(raw) > 65536 {
			return nil, errors.New("execution destination configuration exceeds 64 KiB")
		}
		d := json.NewDecoder(strings.NewReader(raw))
		d.DisallowUnknownFields()
		if d.Decode(&destinations) != nil || destinations == nil {
			return nil, errors.New("EXECUTION_ALLOWED_DESTINATIONS must be an array of origins and CIDRs")
		}
		if d.Decode(&struct{}{}) != io.EOF {
			return nil, errors.New("execution destination configuration must contain one JSON array")
		}
	}
	return New(enabled, destinations)
}
func New(allowShell bool, destinations []Destination) (*Policy, error) {
	if len(destinations) > 64 {
		return nil, errors.New("at most 64 execution destinations may be configured")
	}
	dialer := &net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}
	p := &Policy{allowShell: allowShell, rules: make(map[string]*rule), lookup: net.DefaultResolver.LookupNetIP, dial: dialer.DialContext}
	for i, d := range destinations {
		u, origin, address, err := parseURL(d.Origin)
		if err != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.ForceQuery {
			return nil, fmt.Errorf("execution destination %d has an invalid origin", i+1)
		}
		if _, ok := p.rules[origin]; ok {
			return nil, fmt.Errorf("execution destination %d duplicates an origin", i+1)
		}
		r := &rule{origin: origin, address: address}
		if len(d.CIDRs) > 32 {
			return nil, fmt.Errorf("execution destination %d has too many CIDRs", i+1)
		}
		for _, raw := range d.CIDRs {
			prefix, err := netip.ParsePrefix(raw)
			if err != nil || prefix.Addr().Is4In6() || prefix != prefix.Masked() {
				return nil, fmt.Errorf("execution destination %d has an invalid or noncanonical CIDR", i+1)
			}
			r.cidrs = append(r.cidrs, prefix)
		}
		p.rules[origin] = r
	}
	return p, nil
}
func (p *Policy) ShellAllowed() bool { return p.allowShell }
func (p *Policy) Origins() []string {
	origins := make([]string, 0, len(p.rules))
	for origin := range p.rules {
		origins = append(origins, origin)
	}
	sort.Strings(origins)
	return origins
}
func parseURL(raw string) (*url.URL, string, string, error) {
	u, err := url.Parse(raw)
	if err != nil || raw != strings.TrimSpace(raw) || u == nil || u.Opaque != "" || u.User != nil || u.Fragment != "" || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, "", "", Denied("invalid_destination_url")
	}
	host := strings.ToLower(u.Hostname())
	if host == "" || strings.Contains(host, "%") || strings.HasSuffix(host, ".") {
		return nil, "", "", Denied("invalid_destination_url")
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		host = addr.Unmap().String()
	} else {
		if len(host) > 253 {
			return nil, "", "", Denied("invalid_destination_url")
		}
		for _, label := range strings.Split(host, ".") {
			if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
				return nil, "", "", Denied("invalid_destination_url")
			}
			for _, c := range label {
				if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
					return nil, "", "", Denied("invalid_destination_url")
				}
			}
		}
	}
	port := u.Port()
	if port == "" {
		if strings.HasSuffix(u.Host, ":") {
			return nil, "", "", Denied("invalid_destination_url")
		}
		if u.Scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
		return nil, "", "", Denied("invalid_destination_url")
	}
	address := net.JoinHostPort(host, port)
	return u, u.Scheme + "://" + address, address, nil
}
func (p *Policy) authorize(raw string) (*rule, error) {
	u, origin, _, err := parseURL(raw)
	if err != nil {
		return nil, err
	}
	r, ok := p.rules[origin]
	if !ok {
		return nil, Denied("destination_not_allowed")
	}
	if addr, err := netip.ParseAddr(u.Hostname()); err == nil && !r.permits(addr) {
		return nil, Denied("destination_address_not_allowed")
	}
	return r, nil
}
func (p *Policy) ValidateURL(raw string) error { _, err := p.authorize(raw); return err }
func (p *Policy) ValidateJob(kind string, payload json.RawMessage, callback string) error {
	switch kind {
	case "noop":
	case "shell":
		if !p.allowShell {
			return Denied("shell_jobs_disabled")
		}
		var body struct {
			Command string `json:"command"`
		}
		if json.Unmarshal(payload, &body) != nil || strings.TrimSpace(body.Command) == "" {
			return Denied("invalid_shell_payload")
		}
	case "http_call":
		var body struct {
			URL string `json:"url"`
		}
		if json.Unmarshal(payload, &body) != nil || body.URL == "" {
			return Denied("invalid_http_payload")
		}
		if err := p.ValidateURL(body.URL); err != nil {
			return err
		}
	default:
		return Denied("invalid_job_type")
	}
	if callback != "" {
		return p.ValidateURL(callback)
	}
	return nil
}

var hardBlocked = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("169.254.0.0/16"), netip.MustParsePrefix("224.0.0.0/4"), netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("100.100.100.200/32"), netip.MustParsePrefix("fd00:ec2::254/128"),
	netip.MustParsePrefix("64:ff9b::/96"), netip.MustParsePrefix("64:ff9b:1::/48"), netip.MustParsePrefix("2002::/16"), netip.MustParsePrefix("2001::/32"),
}

func (r *rule) permits(addr netip.Addr) bool {
	addr = addr.Unmap()
	if !addr.IsValid() || addr.Zone() != "" || addr.IsUnspecified() || addr.IsMulticast() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() {
		return false
	}
	for _, prefix := range hardBlocked {
		if prefix.Contains(addr) {
			return false
		}
	}
	if len(r.cidrs) > 0 {
		for _, prefix := range r.cidrs {
			if prefix.Contains(addr) {
				return true
			}
		}
		return false
	}
	return addr.IsGlobalUnicast() && !addr.IsPrivate() && !addr.IsLoopback() && !netip.MustParsePrefix("100.64.0.0/10").Contains(addr)
}

type ruleKey struct{}
type checkedTransport struct {
	policy    *Policy
	transport *http.Transport
}

func (t *checkedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r, err := t.policy.authorize(req.URL.String())
	if err != nil {
		return nil, err
	}
	if req.Host != "" && req.Host != req.URL.Host {
		return nil, Denied("destination_host_override")
	}
	return t.transport.RoundTrip(req.Clone(context.WithValue(req.Context(), ruleKey{}, r)))
}
func (t *checkedTransport) CloseIdleConnections() { t.transport.CloseIdleConnections() }
func (p *Policy) Client(timeout time.Duration) *http.Client {
	transport := &http.Transport{Proxy: nil, MaxIdleConns: 128, MaxIdleConnsPerHost: 16, MaxConnsPerHost: 128, IdleConnTimeout: 30 * time.Second, TLSHandshakeTimeout: 10 * time.Second, MaxResponseHeaderBytes: 32 << 10}
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		r, ok := ctx.Value(ruleKey{}).(*rule)
		if !ok {
			return nil, Denied("destination_context_missing")
		}
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, Denied("invalid_destination_address")
		}
		if ip, err := netip.ParseAddr(host); err == nil {
			host = ip.Unmap().String()
		}
		if net.JoinHostPort(strings.ToLower(host), port) != r.address {
			return nil, Denied("destination_address_changed")
		}
		var addresses []netip.Addr
		if ip, err := netip.ParseAddr(host); err == nil {
			addresses = []netip.Addr{ip}
		} else {
			lookupCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
			addresses, err = p.lookup(lookupCtx, "ip", host)
			cancel()
			if err != nil || len(addresses) == 0 {
				return nil, SafeHTTPError(err)
			}
		}
		if len(addresses) > 64 {
			return nil, Denied("destination_dns_answer_limit")
		}
		for _, ip := range addresses {
			if !r.permits(ip) {
				return nil, Denied("destination_address_not_allowed")
			}
		}
		for _, ip := range addresses {
			conn, err := p.dial(ctx, network, net.JoinHostPort(ip.Unmap().String(), port))
			if err == nil {
				return conn, nil
			}
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
		}
		return nil, errors.New("destination_connect_failed")
	}
	return &http.Client{Timeout: timeout, Transport: &checkedTransport{policy: p, transport: transport}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

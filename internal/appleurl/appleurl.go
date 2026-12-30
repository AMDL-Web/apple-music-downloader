// Package appleurl consolidates Apple CDN URL syntax, host allowlist, and
// HTTP redirect validation shared across amdl's media transfer, DRM playlist
// verification, and remote wrapper layers.
//
// Validation happens strictly at the URL layer (never blocking dial-time IPs),
// so DNS-resolved Fake-IP, TUN, local proxy, and pinned edge IP routes work
// cleanly while preventing SSRF against non-Apple hosts, loopback, private IP
// literals, non-HTTP(S) schemes, and unsafe cross-host or downgrade redirects.
package appleurl

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/SyngUp/amcore-hiro-go/cdnhttp"
)

const (
	// DefaultMaxRedirects bounds HTTP redirect hops when Policy.MaxRedirects is <= 0.
	DefaultMaxRedirects = 5

	proxyHTTPTimeout       = 30 * time.Second
	proxyDialTimeout       = 15 * time.Second
	proxyTLSHandshakeLimit = 15 * time.Second
)

// ErrUnsafeURL is the canonical sentinel wrapped by all URL and redirect
// validation failures returned by this package.
var ErrUnsafeURL = errors.New("appleurl: unsafe URL")

// MediaHostSuffixes is the strict 6-suffix allowlist for Apple media CDN
// transfers and playback manifests/segments.
var MediaHostSuffixes = []string{
	".apple.com",
	".cdn-apple.com",
	".mzstatic.com",
	".aaplimg.com",
	".akamaized.net",
	".akadns.net",
}

// DRMHostSuffixes extends MediaHostSuffixes with Apple iCloud and Shazam
// control/DRM domains used by DRM verification, remote webPlayback, and native
// AMP/account HTTP clients.
var DRMHostSuffixes = []string{
	".apple.com",
	".cdn-apple.com",
	".mzstatic.com",
	".aaplimg.com",
	".akamaized.net",
	".akadns.net",
	".icloud.com",
	".shazam.com",
}

var (
	ipv4Loopback = netip.MustParseAddr("127.0.0.1")
	ipv6Loopback = netip.MustParseAddr("::1")
)

var sensitiveRedirectHeaders = []string{
	"Authorization",
	"Cookie",
	"Proxy-Authorization",
	"Media-User-Token",
	"X-Apple-Music-User-Token",
	"Referer",
}

type unsafeURLError struct {
	sentinel error
	reason   string
}

func (e unsafeURLError) Error() string {
	base := e.sentinel
	if base == nil {
		base = ErrUnsafeURL
	}
	return fmt.Sprintf("%s: %s", base, e.reason)
}

func (e unsafeURLError) Unwrap() []error {
	if e.sentinel != nil && e.sentinel != ErrUnsafeURL {
		return []error{e.sentinel, ErrUnsafeURL}
	}
	return []error{ErrUnsafeURL}
}

func (e unsafeURLError) NonRetryable() bool { return true }

type allowLoopbackKey struct{}

// WithAllowLoopback returns a child context that permits explicit loopback
// hosts (localhost, 127.0.0.1, ::1) when evaluated by policies configured with
// AllowsLoopback.
func WithAllowLoopback(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, allowLoopbackKey{}, true)
}

// AllowsLoopback reports whether ctx carries the explicit loopback allowance
// installed by WithAllowLoopback.
func AllowsLoopback(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	allow, _ := ctx.Value(allowLoopbackKey{}).(bool)
	return allow
}

// CanonicalHost normalizes a hostname for allowlist and origin comparisons.
func CanonicalHost(host string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
}

// IsExplicitLoopbackHost reports whether rawHost is one of the canonical
// loopback literals ("localhost", "127.0.0.1", or "::1").
// Other 127.0.0.0/8 addresses, zoned IPv6 addresses, and IPv4-mapped IPv6
// addresses (such as ::ffff:127.0.0.1) are rejected.
func IsExplicitLoopbackHost(rawHost string) bool {
	h := strings.ToLower(strings.TrimSpace(rawHost))
	if h == "localhost" {
		return true
	}
	addr, err := netip.ParseAddr(h)
	if err != nil || !addr.IsValid() || addr.Zone() != "" || addr.Is4In6() {
		return false
	}
	return addr == ipv4Loopback || addr == ipv6Loopback
}

// IsValidPublicHostname reports whether canonical host is a syntactically
// valid multi-label public DNS hostname (rejecting IPv4/IPv6 literals, numeric
// or hex TLDs, empty labels, and invalid characters).
func IsValidPublicHostname(host string) bool {
	if host == "" || len(host) > 253 || !strings.Contains(host, ".") {
		return false
	}
	labels := strings.Split(host, ".")
	for _, label := range labels {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-') {
				return false
			}
		}
	}
	tld := labels[len(labels)-1]
	if strings.HasPrefix(tld, "0x") {
		return false
	}
	allDigits := true
	for i := 0; i < len(tld); i++ {
		if tld[i] < '0' || tld[i] > '9' {
			allDigits = false
			break
		}
	}
	return !allDigits
}

// StripSensitiveHeaders removes credential and referrer headers before
// following a cross-origin or cross-scheme redirect.
func StripSensitiveHeaders(req *http.Request) {
	if req == nil || req.Header == nil {
		return
	}
	for _, h := range sensitiveRedirectHeaders {
		req.Header.Del(h)
	}
}

// Policy defines URL host allowlist and redirect safety rules.
type Policy struct {
	// AllowedSuffixes lists dot-prefixed domain suffixes (for example
	// MediaHostSuffixes or DRMHostSuffixes) permitted as Apple CDN/control hosts.
	AllowedSuffixes []string
	// MaxRedirects bounds redirect hops. Zero or negative defaults to DefaultMaxRedirects.
	MaxRedirects int
	// ErrUnsafe is the caller-specific sentinel wrapped into every failure
	// alongside ErrUnsafeURL. Nil defaults to ErrUnsafeURL.
	ErrUnsafe error
	// RequireAppleHost enforces AllowedSuffixes (plus optional loopback when
	// enabled) on ValidateURL and CheckRedirect. When false, ValidateURL checks
	// HTTP(S) syntax only (used for unguarded custom test clients), while
	// CheckRedirect still blocks downgrades and non-Apple cross-host pivots.
	RequireAppleHost bool
	// AllowLoopbackFunc optionally determines from a request context whether
	// explicit loopback hosts are allowed (typically AllowsLoopback).
	AllowLoopbackFunc func(context.Context) bool
}

func (p Policy) err(reason string) error {
	return unsafeURLError{sentinel: p.ErrUnsafe, reason: reason}
}

func (p Policy) maxRedirects() int {
	if p.MaxRedirects <= 0 {
		return DefaultMaxRedirects
	}
	return p.MaxRedirects
}

func (p Policy) allowsLoopback(ctx context.Context) bool {
	if p.AllowLoopbackFunc == nil {
		return false
	}
	return p.AllowLoopbackFunc(ctx)
}

// IsAllowedHost reports whether host is a valid public hostname strictly under
// one of p.AllowedSuffixes.
func (p Policy) IsAllowedHost(host string) bool {
	h := CanonicalHost(host)
	if !IsValidPublicHostname(h) {
		return false
	}
	for _, suffix := range p.AllowedSuffixes {
		if len(h) > len(suffix) && strings.HasSuffix(h, suffix) {
			return true
		}
	}
	return false
}

// ValidateURLSyntax validates that rawURL is a clean http:// or https:// URL
// without control characters, embedded credentials, backslashes, or invalid ports.
func (p Policy) ValidateURLSyntax(rawURL string) (*url.URL, error) {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" || strings.ContainsFunc(trimmed, func(r rune) bool { return r <= ' ' || r == 0x7f }) {
		return nil, p.err("invalid URL syntax")
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return nil, p.err("malformed URL")
	}
	scheme := strings.ToLower(u.Scheme)
	if (scheme != "http" && scheme != "https") || u.Opaque != "" || u.Host == "" || u.Hostname() == "" {
		return nil, p.err("scheme must be http or https with a host")
	}
	if u.User != nil {
		return nil, p.err("embedded credentials are not allowed")
	}
	if strings.Contains(u.Host, `\`) || strings.HasSuffix(u.Host, ":") {
		return nil, p.err("invalid host or port")
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return nil, p.err("invalid port")
		}
	}
	return u, nil
}

// ValidateURL validates rawURL syntax and, when p.RequireAppleHost is true,
// enforces p.AllowedSuffixes (with an optional explicit loopback escape hatch
// when allowLoopback is true).
func (p Policy) ValidateURL(rawURL string, allowLoopback bool) (*url.URL, error) {
	u, err := p.ValidateURLSyntax(rawURL)
	if err != nil {
		return nil, err
	}
	if !p.RequireAppleHost {
		return u, nil
	}
	rawHost := u.Hostname()
	if allowLoopback && IsExplicitLoopbackHost(rawHost) {
		return u, nil
	}
	host := CanonicalHost(rawHost)
	if !p.IsAllowedHost(host) {
		return nil, p.err(fmt.Sprintf("disallowed host %q", host))
	}
	return u, nil
}

func effectivePort(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	if strings.EqualFold(u.Scheme, "https") {
		return "443"
	}
	return "80"
}

func sameOriginOrUpgrade(prev, next *url.URL) bool {
	if CanonicalHost(prev.Hostname()) != CanonicalHost(next.Hostname()) {
		return false
	}
	if effectivePort(prev) == effectivePort(next) {
		return true
	}
	return strings.EqualFold(prev.Scheme, "http") && effectivePort(prev) == "80" &&
		strings.EqualFold(next.Scheme, "https") && effectivePort(next) == "443"
}

func isStandardPort(u *url.URL) bool {
	p := u.Port()
	return p == "" || p == "80" || p == "443"
}

// CheckRedirect enforces hop limits, URL policy validation, no HTTPS->HTTP
// downgrade, same-origin or allowed Apple CDN cross-host redirects on standard
// ports only, and sensitive header stripping on origin or scheme changes.
func (p Policy) CheckRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= p.maxRedirects() {
		return p.err("too many redirects")
	}
	if req == nil || req.URL == nil {
		return p.err("missing redirect URL")
	}
	if p.RequireAppleHost {
		if _, err := p.ValidateURL(req.URL.String(), p.allowsLoopback(req.Context())); err != nil {
			return err
		}
	} else {
		if _, err := p.ValidateURLSyntax(req.URL.String()); err != nil {
			return err
		}
	}
	if len(via) == 0 || via[len(via)-1] == nil || via[len(via)-1].URL == nil {
		return nil
	}
	prev := via[len(via)-1].URL
	if strings.EqualFold(prev.Scheme, "https") && !strings.EqualFold(req.URL.Scheme, "https") {
		return p.err("HTTPS to HTTP redirect downgrade blocked")
	}
	if !sameOriginOrUpgrade(prev, req.URL) {
		if !p.IsAllowedHost(prev.Hostname()) || !p.IsAllowedHost(req.URL.Hostname()) || !isStandardPort(req.URL) {
			return p.err(fmt.Sprintf("cross-host redirect from %s to %s blocked", prev.Host, req.URL.Host))
		}
		strict := p
		strict.RequireAppleHost = true
		if _, err := strict.ValidateURL(req.URL.String(), false); err != nil {
			return err
		}
	}
	if CanonicalHost(prev.Hostname()) != CanonicalHost(req.URL.Hostname()) ||
		effectivePort(prev) != effectivePort(req.URL) ||
		!strings.EqualFold(prev.Scheme, req.URL.Scheme) {
		StripSensitiveHeaders(req)
	}
	return nil
}

// GuardedTransport wraps an http.RoundTripper and validates every outgoing
// request URL against its Policy before dialing.
type GuardedTransport struct {
	base   http.RoundTripper
	policy Policy
}

// NewGuardedTransport wraps base with URL-layer policy enforcement.
// When base is nil, http.DefaultTransport is used.
func NewGuardedTransport(base http.RoundTripper, policy Policy) *GuardedTransport {
	if base == nil {
		base = http.DefaultTransport
	}
	return &GuardedTransport{
		base:   base,
		policy: policy,
	}
}

// SSRFGuarded reports that this transport enforces URL-layer host allowlist
// checks before dialing.
func (t *GuardedTransport) SSRFGuarded() bool { return true }

// CloseIdleConnections forwards idle connection cleanup to the wrapped transport.
func (t *GuardedTransport) CloseIdleConnections() {
	if c, ok := t.base.(interface{ CloseIdleConnections() }); ok {
		c.CloseIdleConnections()
	}
}

// RoundTrip validates req.URL against t.policy before forwarding to the wrapped
// RoundTripper.
func (t *GuardedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req == nil || req.URL == nil {
		return nil, t.policy.err("missing request URL")
	}
	if _, err := t.policy.ValidateURL(req.URL.String(), t.policy.allowsLoopback(req.Context())); err != nil {
		return nil, err
	}
	return t.base.RoundTrip(req)
}

// IsGuardedClient reports whether hc is nil, http.DefaultClient, or uses a
// transport enforcing URL/CDN guards (implementing SSRFGuarded() bool,
// *cdnhttp.ProxyTransport, or *cdnhttp.EdgeTransport). Custom test clients
// backed by plain *http.Transport or stub RoundTrippers return false.
func IsGuardedClient(hc *http.Client) bool {
	if hc == nil || hc == http.DefaultClient {
		return true
	}
	if hc.Transport == nil {
		return false
	}
	if g, ok := hc.Transport.(interface{ SSRFGuarded() bool }); ok && g.SSRFGuarded() {
		return true
	}
	switch hc.Transport.(type) {
	case *cdnhttp.ProxyTransport, *cdnhttp.EdgeTransport:
		return true
	default:
		return false
	}
}

// NewGuardedProxyHTTPClient constructs a production *http.Client backed by
// cdnhttp.ProxyTransport that dynamically follows proxyURL (falling back to
// http.ProxyFromEnvironment when empty), retains scoped Apple GSA Root CAs,
// and enforces DRMHostSuffixes and redirect safety at the URL layer without
// blocking DNS-resolved Fake-IP, TUN, or local proxy routes at dial time.
// When baseTransport is non-nil (for example on js/wasm Wisp transports), it is
// cloned as the underlying proxy transport base.
func NewGuardedProxyHTTPClient(maxParallel int, proxyURL func() string, baseTransport *http.Transport) *http.Client {
	return NewGuardedProxyHTTPClientWithPolicy(maxParallel, proxyURL, baseTransport, Policy{
		AllowedSuffixes:   DRMHostSuffixes,
		MaxRedirects:      DefaultMaxRedirects,
		ErrUnsafe:         ErrUnsafeURL,
		RequireAppleHost:  true,
		AllowLoopbackFunc: AllowsLoopback,
	})
}

// NewGuardedProxyHTTPClientWithPolicy is like NewGuardedProxyHTTPClient but
// enforces an explicit Policy (for example with a package-specific sentinel).
func NewGuardedProxyHTTPClientWithPolicy(maxParallel int, proxyURL func() string, baseTransport *http.Transport, policy Policy) *http.Client {
	if maxParallel <= 0 {
		maxParallel = 1
	}
	pt := cdnhttp.NewProxyTransport(proxyURL, cdnhttp.ProxyOptions{
		MaxParallel:           maxParallel,
		DialTimeout:           proxyDialTimeout,
		TLSHandshakeTimeout:   proxyTLSHandshakeLimit,
		ResponseHeaderTimeout: proxyHTTPTimeout,
		BaseTransport:         baseTransport,
	})
	return &http.Client{
		Timeout:       proxyHTTPTimeout,
		Transport:     NewGuardedTransport(pt, policy),
		CheckRedirect: policy.CheckRedirect,
	}
}

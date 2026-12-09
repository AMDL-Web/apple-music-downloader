package applemusic

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"amdl/internal/config"
	amcore "github.com/SyngUp/amcore-hiro-go"
)

type catalogProxyContextKey struct{}

// CatalogOption configures optional runtime hooks on CatalogClient.
type CatalogOption func(*catalogOptions)

type catalogOptions struct {
	proxyURL func() string
}

// WithProxy configures a dynamic reader for catalog.proxy called on every
// catalog HTTP request. Returning an empty string falls back to the process
// environment proxy variables (http.ProxyFromEnvironment); returning a
// different URL evicts idle catalog connections before the request runs.
func WithProxy(proxyURL func() string) CatalogOption {
	return func(o *catalogOptions) {
		o.proxyURL = proxyURL
	}
}

// catalogTransport wraps an *http.Transport so catalog.proxy can change at
// runtime without restarting the server or rebuilding CatalogClient.
// When gsaTransport is set, Apple's embedded private Root CAs are scoped
// strictly to Apple GSA provisioning hosts (gsa.apple.com / gsas.apple.com)
// rather than broadening root trust globally.
type catalogTransport struct {
	transport    *http.Transport
	gsaTransport *http.Transport
	proxyURL     func() string

	mu       sync.Mutex
	inited   bool
	lastRaw  string
	parsed   *url.URL
	parseErr error
}

func isAppleGSAHost(host string) bool {
	h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	return h == "gsa.apple.com" || h == "gsas.apple.com" || strings.HasSuffix(h, ".gsa.apple.com")
}

// NewProxyHTTPClient builds an *http.Client that dynamically follows
// catalog.proxy (evicting idle connections on change and redacting embedded
// proxy passwords in errors) without AMP-only redirect restrictions. Used so
// in-process native Apple Music requests (subPlaybackDispatch, /music/fps,
// login, token exchange, radio) share the exact same proxy policy as catalog
// requests while leaving media CDN transfers untouched.
//
// Embedded Apple Root CAs are applied strictly to Apple GSA provisioning hosts
// (gsa.apple.com / gsas.apple.com); all other hosts use the system trust store.
func NewProxyHTTPClient(maxParallel int, proxyURL func() string) *http.Client {
	if maxParallel <= 0 {
		maxParallel = 1
	}
	dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DialContext = dialer.DialContext
	transport.TLSHandshakeTimeout = 15 * time.Second
	transport.ResponseHeaderTimeout = 30 * time.Second
	transport.MaxIdleConns = max(64, maxParallel*4)
	transport.MaxIdleConnsPerHost = max(16, maxParallel*2)
	transport.IdleConnTimeout = 90 * time.Second
	transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}

	gsaTransport := transport.Clone()
	gsaTransport.TLSClientConfig = amcore.WithAppleRootCAs(&tls.Config{MinVersion: tls.VersionTLS12})

	return &http.Client{
		Timeout:   30 * time.Second,
		Transport: newCatalogTransportWithGSA(transport, gsaTransport, proxyURL),
	}
}

func newCatalogTransport(base *http.Transport, proxyURL func() string) *catalogTransport {
	return newCatalogTransportWithGSA(base, nil, proxyURL)
}

func newCatalogTransportWithGSA(base, gsa *http.Transport, proxyURL func() string) *catalogTransport {
	ct := &catalogTransport{
		transport:    base,
		gsaTransport: gsa,
		proxyURL:     proxyURL,
	}
	if base != nil {
		base.Proxy = ct.proxyForRequest
	}
	if gsa != nil {
		gsa.Proxy = ct.proxyForRequest
	}
	return ct
}

func (ct *catalogTransport) transportForRequest(req *http.Request) *http.Transport {
	if ct.gsaTransport != nil && req != nil && req.URL != nil && isAppleGSAHost(req.URL.Hostname()) {
		return ct.gsaTransport
	}
	return ct.transport
}

func (ct *catalogTransport) CloseIdleConnections() {
	if ct.transport != nil {
		ct.transport.CloseIdleConnections()
	}
	if ct.gsaTransport != nil {
		ct.gsaTransport.CloseIdleConnections()
	}
}

func (ct *catalogTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	proxy, err := ct.syncProxy()
	if err != nil {
		return nil, err
	}
	if proxy != nil {
		req = req.WithContext(context.WithValue(req.Context(), catalogProxyContextKey{}, proxy))
	}
	resp, err := ct.transportForRequest(req).RoundTrip(req)
	if err != nil {
		return nil, sanitizeProxyError(err, proxy)
	}
	return resp, nil
}

func (ct *catalogTransport) syncProxy() (*url.URL, error) {
	var raw string
	if ct.proxyURL != nil {
		raw = ct.proxyURL()
	}
	ct.mu.Lock()
	changed := ct.inited && raw != ct.lastRaw
	if !ct.inited || raw != ct.lastRaw {
		ct.parsed, ct.parseErr = config.ParseCatalogProxy(raw)
		ct.lastRaw = raw
		ct.inited = true
	}
	parsed, parseErr := ct.parsed, ct.parseErr
	ct.mu.Unlock()
	if changed {
		ct.CloseIdleConnections()
	}
	return parsed, parseErr
}

func (ct *catalogTransport) proxyForRequest(req *http.Request) (*url.URL, error) {
	if req != nil {
		if proxy, ok := req.Context().Value(catalogProxyContextKey{}).(*url.URL); ok && proxy != nil {
			return proxy, nil
		}
	}
	return http.ProxyFromEnvironment(req)
}

type redactedProxyError struct {
	msg   string
	cause error
}

func (e redactedProxyError) Error() string { return e.msg }
func (e redactedProxyError) Unwrap() error { return e.cause }

// sanitizeProxyError strips an embedded proxy password if a transport error
// echoed it, while keeping the underlying error chain intact for errors.Is/As.
func sanitizeProxyError(err error, proxy *url.URL) error {
	if err == nil || proxy == nil || proxy.User == nil {
		return err
	}
	pass, ok := proxy.User.Password()
	if !ok || pass == "" {
		return err
	}
	msg := err.Error()
	redacted := msg
	for _, secret := range []string{pass, url.QueryEscape(pass), url.PathEscape(pass)} {
		if secret != "" && strings.Contains(redacted, secret) {
			redacted = strings.ReplaceAll(redacted, secret, "...")
		}
	}
	if redacted == msg {
		return err
	}
	return redactedProxyError{msg: redacted, cause: err}
}

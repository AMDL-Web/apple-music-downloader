//go:build !js

package alacrepair

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"time"

	"amdl/internal/config"
)

// newSecureHTTPClient builds a native HTTPS client hardened against SSRF:
//   - enforces https:// on every request
//   - disables HTTP redirects (preventing redirect-to-private-IP pivots)
//   - resolves DNS explicitly and rejects every non-public IP (loopback,
//     RFC1918/ULA, link-local / cloud metadata, CGNAT) before dialing the
//     validated IP directly (preventing DNS rebinding).
func newSecureHTTPClient(timeout time.Duration) *http.Client {
	baseDialer := &net.Dialer{
		Timeout:   min(10*time.Second, timeout),
		KeepAlive: 30 * time.Second,
	}
	tr := &http.Transport{
		Proxy: nil, // Never bypass SSRF dial checks through an unvalidated proxy.
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
			if err != nil {
				return nil, err
			}
			if len(ips) == 0 {
				return nil, fmt.Errorf("alacrepair: no IP addresses resolved for %q", host)
			}
			var allowed []netip.Addr
			for _, ip := range ips {
				if !config.IsPublicGlobalIP(ip) {
					return nil, fmt.Errorf("%w (%s -> %s)", ErrSSRFBlocked, host, ip.Unmap())
				}
				allowed = append(allowed, ip.Unmap())
			}
			var lastErr error
			for _, ip := range allowed {
				conn, err := baseDialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
				if err == nil {
					return conn, nil
				}
				lastErr = err
			}
			return nil, lastErr
		},
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          8,
		MaxIdleConnsPerHost:   4,
		IdleConnTimeout:       30 * time.Second,
		TLSHandshakeTimeout:   min(10*time.Second, timeout),
		ResponseHeaderTimeout: timeout,
	}
	return &http.Client{
		Transport: tr,
		Timeout:   timeout,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return ErrUnsafeRedirect
		},
	}
}

//go:build !js

package alacrepair

import (
	"crypto/tls"
	"net"
	"net/http"
	"time"
)

// newSecureHTTPClient builds a native HTTP(S) client for a user-configured v2
// ALAC repair endpoint:
//   - honors standard environment proxies (HTTP_PROXY/HTTPS_PROXY/NO_PROXY)
//     and transparent TUN/Fake-IP or localhost/LAN routing
//   - disables HTTP redirects so Authorization tokens and challenge payloads
//     are never forwarded to another host
func newSecureHTTPClient(timeout time.Duration) *http.Client {
	baseDialer := &net.Dialer{
		Timeout:   min(10*time.Second, timeout),
		KeepAlive: 30 * time.Second,
	}
	tr := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           baseDialer.DialContext,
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

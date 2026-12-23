//go:build js

package browsernet

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	// Embed the Mozilla root certificate bundle so Go's crypto/tls can verify
	// standard Apple HTTPS hosts inside js/wasm (where x509.SystemCertPool is empty).
	_ "golang.org/x/crypto/x509roots/fallback"
)

var (
	enabled atomic.Bool

	cfgMu      sync.RWMutex
	wispURL    = DefaultWispURL
	wispClient = NewWispClient(WispURL, dialBrowserWebSocket)

	sharedCtrlOnce sync.Once
	sharedCtrl     *http.Transport
)

// SetEnabled toggles Wisp-backed browser control-plane and CORS-first media
// transports. Only the standalone browser app enables this; /wasm/ remote
// console builds leave it false so normal same-origin fetch() is untouched.
func SetEnabled(on bool) {
	enabled.Store(on)
}

// Enabled reports whether browser standalone networking is active.
func Enabled() bool {
	return enabled.Load()
}

// SetWispURL configures the zero-knowledge Wisp v1 relay URL and resets any
// idle relay WebSocket if the URL changed.
func SetWispURL(raw string) {
	u := strings.TrimSpace(raw)
	if u == "" {
		u = DefaultWispURL
	}
	cfgMu.Lock()
	changed := u != wispURL
	wispURL = u
	cfgMu.Unlock()
	if changed {
		wispClient.Reset()
	}
}

// WispURL returns the currently configured Wisp v1 relay WebSocket URL.
func WispURL() string {
	cfgMu.RLock()
	defer cfgMu.RUnlock()
	return wispURL
}

// ControlTransport returns an *http.Transport whose DialContext tunnels TCP
// through the Wisp relay and performs end-to-end TLS inside Go Wasm. Returns
// nil when browser standalone networking is disabled.
func ControlTransport(maxParallel int) *http.Transport {
	if !Enabled() {
		return nil
	}
	if maxParallel <= 0 {
		maxParallel = 16
	}
	tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12}
	return &http.Transport{
		DialContext: wispClient.DialContext,
		DialTLSContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return wispClient.DialTLSContext(ctx, network, addr, tlsCfg)
		},
		TLSClientConfig:   tlsCfg,
		ForceAttemptHTTP2: true,
		HTTP2: &http.HTTP2Config{
			SendPingTimeout: 10 * time.Second,
			PingTimeout:     5 * time.Second,
		},
		MaxIdleConns:          max(32, maxParallel*2),
		MaxIdleConnsPerHost:   max(16, maxParallel),
		IdleConnTimeout:       20 * time.Second,
		TLSHandshakeTimeout:   20 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
	}
}

// ControlOrDefaultRoundTripper returns a shared Wisp control-plane transport
// when enabled, or http.DefaultTransport otherwise.
func ControlOrDefaultRoundTripper() http.RoundTripper {
	if !Enabled() {
		return http.DefaultTransport
	}
	sharedCtrlOnce.Do(func() {
		sharedCtrl = ControlTransport(16)
	})
	return sharedCtrl
}

// MediaRoundTripper returns a strict direct-only browser media transport that
// fetches unauthenticated Apple CDN assets (audio/video/artwork) directly via
// CORS fetch() (hardware TLS, zero relay bandwidth). It never falls back to the
// Wisp control-plane relay. Returns nil when disabled.
func MediaRoundTripper() http.RoundTripper {
	if !Enabled() {
		return nil
	}
	return DirectMediaTransport()
}

// PlaylistRoundTripper returns a direct-first CORS transport for Apple media
// CDN HLS playlists (audio/video/subtitles) with transparent Wisp fallback on
// direct fetch errors. Returns nil when browser standalone networking is
// disabled.
func PlaylistRoundTripper(maxParallel int) http.RoundTripper {
	if !Enabled() {
		return nil
	}
	return &directFirstRoundTripper{
		direct:   DirectMediaTransport(),
		fallback: ControlTransport(maxParallel),
	}
}

// DirectMediaTransport uses streaming Fetch for both browser products, even
// when the standalone app routes API traffic through a control transport.
func DirectMediaTransport() http.RoundTripper { return &browserMediaRT{} }

type browserMediaRT struct{}

func (rt *browserMediaRT) RoundTrip(req *http.Request) (*http.Response, error) {
	if req == nil || req.URL == nil {
		return nil, errors.New("browsernet: nil request")
	}
	if !canDirectCORSFetch(req) {
		return nil, errors.New("browsernet: direct media fetch requires unauthenticated GET or HEAD")
	}
	return directBrowserFetch(req)
}

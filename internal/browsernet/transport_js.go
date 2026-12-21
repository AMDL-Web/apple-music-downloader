//go:build js

package browsernet

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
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
		TLSClientConfig:       tlsCfg,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          max(32, maxParallel*2),
		MaxIdleConnsPerHost:   max(16, maxParallel),
		IdleConnTimeout:       25 * time.Second,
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

func canDirectCORSFetch(req *http.Request) bool {
	if req.Method != http.MethodGet && req.Method != http.MethodHead {
		return false
	}
	if req.Header.Get("Authorization") != "" || req.Header.Get("Cookie") != "" || req.Header.Get("Media-User-Token") != "" {
		return false
	}
	return true
}

// A zero-value Transport uses the streaming Fetch path on js/wasm. Pass
// only the media range, never API headers or credentials. In particular,
// do not materialize a whole track in JS before returning its first bytes.
func directBrowserFetch(req *http.Request) (*http.Response, error) {
	ctx := req.Context()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r := req.Clone(ctx)
	r.Header = make(http.Header)
	r.Header.Set("js.fetch:mode", "cors")
	r.Header.Set("js.fetch:credentials", "omit")
	if rng := req.Header.Get("Range"); rng != "" {
		r.Header.Set("Range", rng)
	}
	res, err := new(http.Transport).RoundTrip(r)
	if err != nil {
		return nil, err
	}
	// Go cancels Fetch on context cancellation until headers arrive. After
	// headers, close the reader too, including a pending Read on a stalled CDN.
	body := res.Body
	closeBody := sync.OnceValue(body.Close)
	stop := context.AfterFunc(ctx, func() { _ = closeBody() })
	res.Body = &mediaBody{Reader: body, close: func() error { stop(); return closeBody() }}
	return res, nil
}

type mediaBody struct {
	io.Reader
	close func() error
}

func (b *mediaBody) Close() error { return b.close() }

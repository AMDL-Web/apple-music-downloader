//go:build js

package browsernet

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"syscall/js"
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
	return &http.Transport{
		DialContext:           wispClient.DialContext,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          max(32, maxParallel*2),
		MaxIdleConnsPerHost:   max(16, maxParallel),
		IdleConnTimeout:       90 * time.Second,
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

// MediaRoundTripper returns a browser-optimized media transport that fetches
// unauthenticated Apple CDN assets directly via CORS fetch() (hardware TLS,
// zero relay bandwidth) and transparently falls back to the Wisp relay on
// CORS/network errors. Returns nil when disabled.
func MediaRoundTripper() http.RoundTripper {
	if !Enabled() {
		return nil
	}
	return &browserMediaRT{fallback: ControlOrDefaultRoundTripper()}
}

type browserMediaRT struct {
	fallback http.RoundTripper
}

func (rt *browserMediaRT) RoundTrip(req *http.Request) (*http.Response, error) {
	if req == nil || req.URL == nil {
		return nil, errors.New("browsernet: nil request")
	}
	if canDirectCORSFetch(req) {
		resp, err := directBrowserFetch(req)
		if err == nil {
			return resp, nil
		}
		if req.Context().Err() != nil {
			return nil, req.Context().Err()
		}
	}
	return rt.fallback.RoundTrip(req)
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

func directBrowserFetch(req *http.Request) (*http.Response, error) {
	ctx := req.Context()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ac := js.Global().Get("AbortController").New()
	stopAbort := context.AfterFunc(ctx, func() {
		defer func() { _ = recover() }()
		ac.Call("abort")
	})
	defer stopAbort()

	opts := js.Global().Get("Object").New()
	opts.Set("method", req.Method)
	opts.Set("mode", "cors")
	opts.Set("credentials", "omit")
	opts.Set("signal", ac.Get("signal"))
	if rng := req.Header.Get("Range"); rng != "" {
		hdrs := js.Global().Get("Object").New()
		hdrs.Set("Range", rng)
		opts.Set("headers", hdrs)
	}

	type fetchOut struct {
		status     int
		statusText string
		headers    http.Header
		body       []byte
		err        error
	}
	ch := make(chan fetchOut, 1)

	p := js.Global().Call("fetch", req.URL.String(), opts)
	var onResp, onRespErr, onBuf, onBufErr js.Func
	onResp = js.FuncOf(func(_ js.Value, args []js.Value) any {
		defer onResp.Release()
		defer onRespErr.Release()
		if len(args) == 0 || args[0].IsUndefined() || args[0].IsNull() {
			ch <- fetchOut{err: errors.New("empty fetch response")}
			return nil
		}
		resp := args[0]
		status := resp.Get("status").Int()
		statusText := resp.Get("statusText").String()
		hdr := make(http.Header)
		jsHdr := resp.Get("headers")
		for _, k := range []string{"Content-Type", "Content-Length", "Content-Range", "Accept-Ranges", "ETag", "Last-Modified"} {
			v := jsHdr.Call("get", k)
			if !v.IsNull() && !v.IsUndefined() && v.String() != "" {
				hdr.Set(k, v.String())
			}
		}
		if req.Method == http.MethodHead {
			ch <- fetchOut{status: status, statusText: statusText, headers: hdr}
			return nil
		}
		ab := resp.Call("arrayBuffer")
		onBuf = js.FuncOf(func(_ js.Value, bargs []js.Value) any {
			defer onBuf.Release()
			defer onBufErr.Release()
			if len(bargs) == 0 || bargs[0].IsUndefined() || bargs[0].IsNull() {
				ch <- fetchOut{err: errors.New("empty arrayBuffer")}
				return nil
			}
			u8 := js.Global().Get("Uint8Array").New(bargs[0])
			buf := make([]byte, u8.Get("byteLength").Int())
			js.CopyBytesToGo(buf, u8)
			ch <- fetchOut{status: status, statusText: statusText, headers: hdr, body: buf}
			return nil
		})
		onBufErr = js.FuncOf(func(_ js.Value, eargs []js.Value) any {
			defer onBuf.Release()
			defer onBufErr.Release()
			msg := "arrayBuffer failed"
			if len(eargs) > 0 && !eargs[0].IsUndefined() && !eargs[0].IsNull() {
				msg = eargs[0].Call("toString").String()
			}
			ch <- fetchOut{err: errors.New(msg)}
			return nil
		})
		ab.Call("then", onBuf, onBufErr)
		return nil
	})
	onRespErr = js.FuncOf(func(_ js.Value, eargs []js.Value) any {
		defer onResp.Release()
		defer onRespErr.Release()
		msg := "fetch failed"
		if len(eargs) > 0 && !eargs[0].IsUndefined() && !eargs[0].IsNull() {
			msg = eargs[0].Call("toString").String()
		}
		ch <- fetchOut{err: errors.New(msg)}
		return nil
	})
	p.Call("then", onResp, onRespErr)

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case out := <-ch:
		if out.err != nil {
			return nil, out.err
		}
		statusLine := fmt.Sprintf("%d", out.status)
		if out.statusText != "" {
			statusLine += " " + out.statusText
		} else if t := http.StatusText(out.status); t != "" {
			statusLine += " " + t
		}
		return &http.Response{
			Status:        statusLine,
			StatusCode:    out.status,
			Proto:         "HTTP/1.1",
			ProtoMajor:    1,
			ProtoMinor:    1,
			Header:        out.headers,
			Body:          io.NopCloser(bytes.NewReader(out.body)),
			ContentLength: int64(len(out.body)),
			Request:       req,
		}, nil
	}
}

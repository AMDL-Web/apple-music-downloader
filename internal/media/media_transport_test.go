package media

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func newDualProtoTLSServer(t *testing.T, handler http.Handler) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(handler)
	// Enable HTTP/2 on the server (matching Apple/CDN edges that advertise
	// both h2 and http/1.1) so the test proves the client negotiates HTTP/1.1.
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv
}

func newHTTP1TestTransport() *http.Transport {
	return &http.Transport{
		ForceAttemptHTTP2: false,
		TLSNextProto:      map[string]func(string, *tls.Conn) http.RoundTripper{},
		TLSClientConfig: &tls.Config{
			InsecureSkipVerify: true,
			NextProtos:         []string{"http/1.1"},
		},
	}
}

func TestMediaTransportNegotiatesHTTP11AndFailsOverOnMidBodyDrop(t *testing.T) {
	var badHits atomic.Int32
	badEdge := newDualProtoTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		badHits.Add(1)
		if r.URL.Path == "/warmup" {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ok"))
			return
		}
		// Advertise more bytes than written, then abruptly close the raw socket
		// to simulate a CDN edge dropping a transfer mid-body.
		w.Header().Set("Content-Length", "1024")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("partial"))
		w.(http.Flusher).Flush()
		if hj, ok := w.(http.Hijacker); ok {
			if conn, _, err := hj.Hijack(); err == nil {
				_ = conn.Close()
			}
		}
	}))

	var goodHits atomic.Int32
	goodEdge := newDualProtoTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		goodHits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("healthy-edge-payload"))
	}))

	const (
		badIP  = "127.0.0.10"
		goodIP = "127.0.0.11"
	)
	baseDial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, _, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		var target, remoteIP string
		switch host {
		case badIP, "cdn.example.test":
			target, remoteIP = badEdge.Listener.Addr().String(), badIP
		case goodIP:
			target, remoteIP = goodEdge.Listener.Addr().String(), goodIP
		default:
			return nil, errors.New("unexpected dial host: " + host)
		}
		conn, err := (&net.Dialer{}).DialContext(ctx, network, target)
		if err != nil {
			return nil, err
		}
		return &fakeRemoteAddrConn{Conn: conn, remote: &net.TCPAddr{IP: net.ParseIP(remoteIP), Port: 443}}, nil
	}
	lookup := func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP(badIP)}, {IP: net.ParseIP(goodIP)}}, nil
	}

	mt := newMediaTransportWith(newHTTP1TestTransport(), baseDial, lookup)
	client := &http.Client{Transport: mt}

	// Prime an idle keep-alive connection to badEdge first so the failover also
	// verifies idle-pool eviction when badEdge starts dropping transfers.
	warm, err := client.Get("https://cdn.example.test/warmup")
	if err != nil {
		t.Fatalf("warmup GET failed: %v", err)
	}
	_, _ = io.ReadAll(warm.Body)
	_ = warm.Body.Close()

	// Next request hits badEdge over HTTP/1.1 and drops mid-body.
	resp, err := client.Get("https://cdn.example.test/track.mp4")
	if err != nil {
		t.Fatalf("initial GET headers failed: %v", err)
	}
	if resp.ProtoMajor != 1 {
		_ = resp.Body.Close()
		t.Fatalf("negotiated HTTP/%d.%d, want HTTP/1.1", resp.ProtoMajor, resp.ProtoMinor)
	}
	_, err = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err == nil {
		t.Fatal("expected mid-body read error from dropped badEdge connection")
	}

	// Retry must evict any idle socket to badEdge, skip badIP, and succeed on goodEdge over HTTP/1.1.
	resp2, err := client.Get("https://cdn.example.test/track.mp4")
	if err != nil {
		t.Fatalf("retry GET failed: %v", err)
	}
	if resp2.ProtoMajor != 1 {
		_ = resp2.Body.Close()
		t.Fatalf("retry negotiated HTTP/%d.%d, want HTTP/1.1", resp2.ProtoMajor, resp2.ProtoMinor)
	}
	body2, err := io.ReadAll(resp2.Body)
	_ = resp2.Body.Close()
	if err != nil {
		t.Fatalf("read retry body: %v", err)
	}
	if string(body2) != "healthy-edge-payload" {
		t.Fatalf("retry body = %q, want healthy-edge-payload", body2)
	}
	if badHits.Load() != 2 || goodHits.Load() != 1 {
		t.Fatalf("hits bad=%d good=%d, want 2 and 1", badHits.Load(), goodHits.Load())
	}
}

func TestMediaTransportStallTimeoutDeprioritizesEdge(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	stalledEdge := newDualProtoTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Declare more bytes than written so handler exit on context cancel
		// cannot emit a chunked EOF trailer (0\r\n\r\n) that races the client read.
		w.Header().Set("Content-Length", "1024")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("head"))
		w.(http.Flusher).Flush()
		close(started)
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer close(release)

	const badIP = "127.0.0.20"
	baseDial := func(ctx context.Context, network, _ string) (net.Conn, error) {
		conn, err := (&net.Dialer{}).DialContext(ctx, network, stalledEdge.Listener.Addr().String())
		if err != nil {
			return nil, err
		}
		return &fakeRemoteAddrConn{Conn: conn, remote: &net.TCPAddr{IP: net.ParseIP(badIP), Port: 443}}, nil
	}
	mt := newMediaTransportWith(newHTTP1TestTransport(), baseDial, net.DefaultResolver.LookupIPAddr)
	client := &http.Client{Transport: mt}

	ctx, cancel := context.WithCancelCause(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://cdn.example.test/stall", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	<-started
	cancel(errTransferStalled)
	if _, readErr := io.ReadAll(resp.Body); readErr == nil {
		t.Fatal("expected error reading stalled body")
	}
	_ = resp.Body.Close()

	if !mt.hasBadIPForHost("cdn.example.test") {
		t.Fatal("expected stalled edge IP to be deprioritized")
	}
}

func TestMediaTransportIgnoresCallerCancel(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	srv := newDualProtoTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("chunk"))
		w.(http.Flusher).Flush()
		close(started)
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer close(release)

	mt := newMediaTransportWith(newHTTP1TestTransport(), (&net.Dialer{}).DialContext, net.DefaultResolver.LookupIPAddr)
	client := &http.Client{Transport: mt}

	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	<-started
	cancel()
	_, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()

	if mt.hasBadIPForHost(canonicalHost(req.URL.Hostname())) {
		t.Fatal("caller cancellation must not mark edge IP bad")
	}
}

func TestMediaTransportDeprioritizesDialError(t *testing.T) {
	const (
		badIP  = "127.0.0.30"
		goodIP = "127.0.0.31"
	)
	goodEdge := newDualProtoTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))

	var attempts []string
	baseDial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		attempts = append(attempts, addr)
		host, _, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		if host == "cdn.example.test" || host == badIP {
			return nil, &net.OpError{
				Op:   "dial",
				Net:  "tcp",
				Addr: &net.TCPAddr{IP: net.ParseIP(badIP), Port: 443},
				Err:  errors.New("connection refused"),
			}
		}
		conn, err := (&net.Dialer{}).DialContext(ctx, network, goodEdge.Listener.Addr().String())
		if err != nil {
			return nil, err
		}
		return &fakeRemoteAddrConn{Conn: conn, remote: &net.TCPAddr{IP: net.ParseIP(goodIP), Port: 443}}, nil
	}
	lookup := func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP(badIP)}, {IP: net.ParseIP(goodIP)}}, nil
	}

	mt := newMediaTransportWith(newHTTP1TestTransport(), baseDial, lookup)
	client := &http.Client{Transport: mt}

	if _, err := client.Get("https://cdn.example.test/fail"); err == nil {
		t.Fatal("expected initial dial error")
	}
	resp, err := client.Get("https://cdn.example.test/retry")
	if err != nil {
		t.Fatalf("retry GET failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(body) != "ok" {
		t.Fatalf("retry body = %q, want ok", body)
	}
	if len(attempts) != 2 || attempts[1] != goodIP+":443" {
		t.Fatalf("dial attempts = %v, want second attempt directly to %s:443", attempts, goodIP)
	}
}

func TestMediaTransportSingleIPFallbackAndTTLExpiry(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	var dialed []string
	mt := newMediaTransportWith(
		newHTTP1TestTransport(),
		func(_ context.Context, _ string, addr string) (net.Conn, error) {
			dialed = append(dialed, addr)
			c1, c2 := net.Pipe()
			_ = c2.Close()
			return c1, nil
		},
		func(context.Context, string) ([]net.IPAddr, error) {
			return []net.IPAddr{{IP: net.ParseIP("61.54.15.131")}}, nil
		},
	)
	mt.now = func() time.Time { return now }

	mt.markBadIP("aod.itunes.apple.com", "61.54.15.131")

	// Even when DNS only returns the degraded IP, dialContext still falls back to it.
	conn, err := mt.dialContext(context.Background(), "tcp", "aod.itunes.apple.com:443")
	if err != nil {
		t.Fatalf("single-IP fallback dial failed: %v", err)
	}
	_ = conn.Close()
	if len(dialed) != 1 || dialed[0] != "61.54.15.131:443" {
		t.Fatalf("dialed = %v, want [61.54.15.131:443]", dialed)
	}

	// After TTL expires, host returns to the unmodified fast path.
	now = now.Add(mediaBadIPTTL + time.Second)
	dialed = nil
	conn, err = mt.dialContext(context.Background(), "tcp", "aod.itunes.apple.com:443")
	if err != nil {
		t.Fatalf("post-TTL dial failed: %v", err)
	}
	_ = conn.Close()
	if len(dialed) != 1 || dialed[0] != "aod.itunes.apple.com:443" {
		t.Fatalf("post-TTL dialed = %v, want fast path [aod.itunes.apple.com:443]", dialed)
	}
}

type fakeRemoteAddrConn struct {
	net.Conn
	remote net.Addr
}

func (c *fakeRemoteAddrConn) RemoteAddr() net.Addr { return c.remote }

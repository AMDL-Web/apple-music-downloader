package media

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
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
	t.Parallel()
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

	mt := newMediaTransportWith(newHTTP1TestTransport(), baseDial, lookup, nil)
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
	t.Parallel()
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
	mt := newMediaTransportWith(newHTTP1TestTransport(), baseDial, net.DefaultResolver.LookupIPAddr, nil)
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
	t.Parallel()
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

	mt := newMediaTransportWith(newHTTP1TestTransport(), (&net.Dialer{}).DialContext, net.DefaultResolver.LookupIPAddr, nil)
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
	t.Parallel()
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

	mt := newMediaTransportWith(newHTTP1TestTransport(), baseDial, lookup, nil)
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
	t.Parallel()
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
		nil,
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

func newHostnameTLSServer(t *testing.T, dnsName string, handler http.Handler) (*httptest.Server, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: dnsName},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{dnsName},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	srv := httptest.NewUnstartedServer(handler)
	srv.TLS = &tls.Config{
		Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}},
		NextProtos:   []string{"http/1.1"},
	}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv, pool
}

func TestMediaTransportCDNIPOverridePreservesSNIAndHost(t *testing.T) {
	t.Parallel()
	var gotHost, gotSNI string
	srv, pool := newHostnameTLSServer(t, "aod.itunes.apple.com", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHost = r.Host
		if r.TLS != nil {
			gotSNI = r.TLS.ServerName
		}
		_, _ = w.Write([]byte("pinned-media"))
	}))

	const pinnedIP = "17.253.85.134"
	var dialed []string
	baseDial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		dialed = append(dialed, addr)
		if addr != pinnedIP+":443" {
			return nil, errors.New("expected pinned dial addr, got " + addr)
		}
		return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
	}
	lookup := func(context.Context, string) ([]net.IPAddr, error) {
		t.Error("DNS lookup must not run when download.media_cdn_ip pins the host")
		return nil, errors.New("unexpected lookup")
	}

	tr := &http.Transport{
		ForceAttemptHTTP2: false,
		TLSNextProto:      map[string]func(string, *tls.Conn) http.RoundTripper{},
		TLSClientConfig: &tls.Config{
			RootCAs:    pool, // Real certificate verification against aod.itunes.apple.com!
			NextProtos: []string{"http/1.1"},
		},
	}
	mt := newMediaTransportWith(tr, baseDial, lookup, func() string { return pinnedIP })
	client := &http.Client{Transport: mt}

	resp, err := client.Get("https://aod.itunes.apple.com/itunes-assets/test.m4a")
	if err != nil {
		t.Fatalf("GET via pinned CDN IP failed: %v", err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil || string(body) != "pinned-media" {
		t.Fatalf("body = %q, err = %v", body, err)
	}
	if gotHost != "aod.itunes.apple.com" || gotSNI != "aod.itunes.apple.com" {
		t.Fatalf("Host=%q SNI=%q, want both aod.itunes.apple.com", gotHost, gotSNI)
	}
	if len(dialed) != 1 || dialed[0] != pinnedIP+":443" {
		t.Fatalf("dialed = %v, want [%s:443]", dialed, pinnedIP)
	}
}

func TestMediaTransportCDNIPScopesToAppleMediaHostsAndHotReloads(t *testing.T) {
	t.Parallel()
	var cdnIP atomic.Value
	cdnIP.Store("17.253.85.134")

	edgeA := newDualProtoTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("edge-a"))
	}))
	edgeB := newDualProtoTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("edge-b"))
	}))
	dnsEdge := newDualProtoTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("dns-edge"))
	}))

	var dialed []string
	baseDial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		dialed = append(dialed, addr)
		switch addr {
		case "17.253.85.134:443":
			return (&net.Dialer{}).DialContext(ctx, network, edgeA.Listener.Addr().String())
		case "[2403:300:a0a:f000::136]:443":
			return (&net.Dialer{}).DialContext(ctx, network, edgeB.Listener.Addr().String())
		case "aod.itunes.apple.com:443", "proxy.internal:8080":
			return (&net.Dialer{}).DialContext(ctx, network, dnsEdge.Listener.Addr().String())
		default:
			return nil, errors.New("unexpected addr " + addr)
		}
	}

	mt := newMediaTransportWith(newHTTP1TestTransport(), baseDial, net.DefaultResolver.LookupIPAddr, func() string {
		return cdnIP.Load().(string)
	})
	client := &http.Client{Transport: mt}

	readBody := func(rawURL string) string {
		t.Helper()
		resp, err := client.Get(rawURL)
		if err != nil {
			t.Fatalf("GET %s: %v", rawURL, err)
		}
		b, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			t.Fatalf("read %s: %v", rawURL, err)
		}
		return string(b)
	}

	// 1. Pinned IPv4 serves Apple media CDN hosts.
	if got := readBody("https://aod.itunes.apple.com/a"); got != "edge-a" {
		t.Fatalf("initial body = %q, want edge-a", got)
	}
	// Non-Apple media hosts (including an HTTP proxy hostname) stay untouched.
	if conn, err := mt.dialContext(context.Background(), "tcp", "proxy.internal:8080"); err != nil {
		t.Fatalf("non-Apple host dial failed: %v", err)
	} else {
		_ = conn.Close()
	}
	// All documented Apple media CDN hosts match (case-insensitive, trailing dot).
	for _, host := range []string{
		"aod.itunes.apple.com", "AOD-SSL.itunes.apple.com.", "audio.itunes.apple.com",
		"audio-ssl.itunes.apple.com", "mvod.itunes.apple.com",
	} {
		if !isAppleMediaCDNHost(host) {
			t.Errorf("isAppleMediaCDNHost(%q) = false, want true", host)
		}
	}
	for _, host := range []string{"amp-api.music.apple.com", "music.apple.com", "proxy.local", "aod.itunes.apple.com.evil.test"} {
		if isAppleMediaCDNHost(host) {
			t.Errorf("isAppleMediaCDNHost(%q) = true, want false", host)
		}
	}

	// 2. Runtime hot-reload to an IPv6 edge evicts idle keep-alive sockets and switches immediately.
	cdnIP.Store("2403:300:a0a:f000::136")
	if got := readBody("https://aod.itunes.apple.com/b"); got != "edge-b" {
		t.Fatalf("after IPv6 hot-reload body = %q, want edge-b", got)
	}

	// 3. Clearing media_cdn_ip reverts to default DNS.
	cdnIP.Store("")
	if got := readBody("https://aod.itunes.apple.com/c"); got != "dns-edge" {
		t.Fatalf("after clearing CDN IP body = %q, want dns-edge", got)
	}

	// 4. An invalid IP fails closed instead of silently falling back to DNS.
	cdnIP.Store("not-an-ip")
	if _, err := client.Get("https://aod.itunes.apple.com/d"); err == nil || !strings.Contains(err.Error(), "download.media_cdn_ip") {
		t.Fatalf("invalid media_cdn_ip error = %v, want fail-closed download.media_cdn_ip error", err)
	}
	_ = dialed
}

func TestMediaTransportHedgeDialAvoidsPeerIPAndPreservesHealthyPool(t *testing.T) {
	t.Parallel()
	var edgeAHits, edgeBHits atomic.Int32
	edgeA := newDualProtoTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		edgeAHits.Add(1)
		if r.URL.Path == "/superseded" {
			w.Header().Set("Content-Length", "1024")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("head"))
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("edge-a"))
	}))
	edgeB := newDualProtoTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		edgeBHits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("edge-b"))
	}))

	const (
		ipA = "127.0.0.40"
		ipB = "127.0.0.41"
	)
	var dials atomic.Int32
	baseDial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		dials.Add(1)
		host, _, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		var target, remoteIP string
		switch host {
		case ipA, "cdn.example.test":
			target, remoteIP = edgeA.Listener.Addr().String(), ipA
		case ipB:
			target, remoteIP = edgeB.Listener.Addr().String(), ipB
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
		return []net.IPAddr{
			{IP: net.ParseIP(ipA)},
			{IP: net.ParseIP(ipB)},
			{IP: net.ParseIP("2001:db8::1")},
		}, nil
	}

	mt := newMediaTransportWith(newHTTP1TestTransport(), baseDial, lookup, nil)
	client := &http.Client{Transport: mt}

	// 1. Prime an idle keep-alive connection to edgeA.
	resp, err := client.Get("https://cdn.example.test/warm")
	if err != nil {
		t.Fatalf("warm GET: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(body) != "edge-a" || dials.Load() != 1 {
		t.Fatalf("warm = (%q, dials=%d), want (edge-a, 1)", body, dials.Load())
	}

	// 2. A hedge request avoiding ipA must open a fresh dial to ipB without
	// reusing or evicting edgeA's idle keep-alive socket.
	hedgeReq, err := http.NewRequestWithContext(withHedgeDial(context.Background(), ipA), http.MethodGet, "https://cdn.example.test/hedge", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp2, err := client.Do(hedgeReq)
	if err != nil {
		t.Fatalf("hedge GET: %v", err)
	}
	body2, _ := io.ReadAll(resp2.Body)
	_ = resp2.Body.Close()
	if string(body2) != "edge-b" || dials.Load() != 2 {
		t.Fatalf("hedge = (%q, dials=%d), want (edge-b, 2)", body2, dials.Load())
	}

	// 3. A normal request still reuses the healthy idle socket to edgeA (dials stays 2).
	resp3, err := client.Get("https://cdn.example.test/reuse")
	if err != nil {
		t.Fatalf("reuse GET: %v", err)
	}
	body3, _ := io.ReadAll(resp3.Body)
	_ = resp3.Body.Close()
	if string(body3) != "edge-a" || dials.Load() != 2 {
		t.Fatalf("reuse = (%q, dials=%d), want (edge-a, 2)", body3, dials.Load())
	}

	// 4. Conservative bad-IP linkage: cancelling a stream with errHedgeSuperseded
	// must NOT deprioritize edgeA.
	supCtx, supCancel := context.WithCancelCause(context.Background())
	supReq, err := http.NewRequestWithContext(supCtx, http.MethodGet, "https://cdn.example.test/superseded", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp4, err := client.Do(supReq)
	if err != nil {
		t.Fatalf("superseded GET: %v", err)
	}
	var head [4]byte
	if _, err := io.ReadFull(resp4.Body, head[:]); err != nil {
		t.Fatalf("read head: %v", err)
	}
	supCancel(errHedgeSuperseded)
	_, _ = io.ReadAll(resp4.Body)
	_ = resp4.Body.Close()
	if mt.hasBadIPForHost("cdn.example.test") {
		t.Fatal("errHedgeSuperseded must not mark edge IP bad under conservative policy")
	}

	// 5. Same-family preference: when only one IPv4 and one IPv6 exist, avoiding
	// that IPv4 keeps it ahead of the untested IPv6 route to avoid IPv6 blackholes.
	ordered := mt.orderIPs("cdn.example.test", "tcp", []net.IPAddr{
		{IP: net.ParseIP(ipA)},
		{IP: net.ParseIP("2001:db8::1")},
	}, ipA)
	if len(ordered) != 2 || ordered[0].IP.String() != ipA || ordered[1].IP.String() != "2001:db8::1" {
		t.Fatalf("orderIPs single-IPv4 avoid = %v, want [%s, 2001:db8::1]", ordered, ipA)
	}
	if edgeAHits.Load() != 3 || edgeBHits.Load() != 1 {
		t.Fatalf("hits edgeA=%d edgeB=%d, want 3 and 1", edgeAHits.Load(), edgeBHits.Load())
	}
}

func TestMediaTransportCDNIPPoolRotatesFailoversAndHedges(t *testing.T) {
	t.Parallel()
	const (
		ipA = "17.253.85.134"
		ipB = "17.253.85.138"
	)

	var edgeAFail atomic.Bool
	edgeA := newDualProtoTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("edge-a"))
	}))
	edgeB := newDualProtoTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("edge-b"))
	}))

	var dialMu sync.Mutex
	var dialed []string
	baseDial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		dialMu.Lock()
		dialed = append(dialed, addr)
		dialMu.Unlock()
		host, _, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		var target string
		switch host {
		case ipA:
			if edgeAFail.Load() {
				return nil, &net.OpError{Op: "dial", Net: network, Addr: &net.TCPAddr{IP: net.ParseIP(ipA), Port: 443}, Err: errors.New("edge a unreachable")}
			}
			target = edgeA.Listener.Addr().String()
		case ipB:
			target = edgeB.Listener.Addr().String()
		default:
			return nil, errors.New("unexpected dial addr: " + addr)
		}
		conn, err := (&net.Dialer{}).DialContext(ctx, network, target)
		if err != nil {
			return nil, err
		}
		return &fakeRemoteAddrConn{Conn: conn, remote: &net.TCPAddr{IP: net.ParseIP(host), Port: 443}}, nil
	}
	lookup := func(context.Context, string) ([]net.IPAddr, error) {
		t.Error("DNS lookup must not run when download.media_cdn_ip pool is configured")
		return nil, errors.New("unexpected lookup")
	}

	tr := newHTTP1TestTransport()
	tr.DisableKeepAlives = true
	mt := newMediaTransportWith(tr, baseDial, lookup, func() string { return ipA + ", " + ipB })
	client := &http.Client{Transport: mt}

	read := func(ctx context.Context, rawURL string) string {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("GET %s: %v", rawURL, err)
		}
		body, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			t.Fatalf("read %s: %v", rawURL, err)
		}
		return string(body)
	}

	// 1. Round-robin distributes fresh connections across configured edges.
	got1 := read(context.Background(), "https://aod.itunes.apple.com/1")
	got2 := read(context.Background(), "https://aod.itunes.apple.com/2")
	if got1 != "edge-a" || got2 != "edge-b" {
		t.Fatalf("round-robin bodies = [%q, %q], want [edge-a, edge-b]", got1, got2)
	}

	// 2. Hedge dial avoiding ipA routes to healthy peer ipB within the pool.
	for range 3 {
		if got := read(withHedgeDial(context.Background(), ipA), "https://aod.itunes.apple.com/hedge"); got != "edge-b" {
			t.Fatalf("hedge avoiding %s got %q, want edge-b", ipA, got)
		}
	}

	// 3. Dial failure on ipA fails over to ipB and deprioritizes ipA for subsequent dials.
	edgeAFail.Store(true)
	// Run two requests so round-robin hits ipA at least once and triggers failover + markBadIP.
	for range 2 {
		if got := read(context.Background(), "https://aod.itunes.apple.com/failover"); got != "edge-b" {
			t.Fatalf("failover body = %q, want edge-b", got)
		}
	}
	dialMu.Lock()
	dialed = nil
	dialMu.Unlock()
	for range 3 {
		if got := read(context.Background(), "https://aod.itunes.apple.com/post-failover"); got != "edge-b" {
			t.Fatalf("post-failover body = %q, want edge-b", got)
		}
	}
	dialMu.Lock()
	afterFailover := append([]string(nil), dialed...)
	dialMu.Unlock()
	if len(afterFailover) != 3 || afterFailover[0] != ipB+":443" || afterFailover[1] != ipB+":443" || afterFailover[2] != ipB+":443" {
		t.Fatalf("post-failover dialed = %v, want 3x %s:443 (deprioritized %s)", afterFailover, ipB, ipA)
	}

	// 4. Family mismatch fails closed instead of silently falling back to DNS.
	if _, err := mt.dialContext(context.Background(), "tcp6", "aod.itunes.apple.com:443"); err == nil || !strings.Contains(err.Error(), "download.media_cdn_ip") {
		t.Fatalf("tcp6 mismatch with IPv4-only pool err = %v, want fail-closed download.media_cdn_ip error", err)
	}
}

func TestDownloadTextRetriesTransientEOFOnce(t *testing.T) {
	t.Parallel()
	var attempts atomic.Int32
	client := &http.Client{
		Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			if attempts.Add(1) == 1 {
				return nil, io.EOF
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Status:     "200 OK",
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader("#EXTM3U\n")),
			}, nil
		}),
	}
	got, err := downloadText(context.Background(), client, "https://aod.itunes.apple.com/test.m3u8")
	if err != nil || got != "#EXTM3U\n" || attempts.Load() != 2 {
		t.Fatalf("downloadText EOF retry = (%q, %v, attempts=%d), want (#EXTM3U\\n, nil, 2)", got, err, attempts.Load())
	}
}

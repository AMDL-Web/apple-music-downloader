package media

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func newHTTP2TestServer(t *testing.T, handler http.Handler) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(handler)
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv
}

func TestRotatingMediaTransportFailsOverOnHTTP2StreamReset(t *testing.T) {
	// Keep one slow stream open on the bad edge while another stream triggers
	// a real HTTP/2 RST_STREAM INTERNAL_ERROR, proving rotation escapes the
	// pinned HTTP/2 connection immediately without aborting in-flight streams.
	holdSlow := make(chan struct{})
	slowStarted := make(chan struct{})
	var badHits atomic.Int32
	badEdge := newHTTP2TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		badHits.Add(1)
		if r.URL.Path == "/slow" {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("slow-"))
			w.(http.Flusher).Flush()
			close(slowStarted)
			<-holdSlow
			_, _ = w.Write([]byte("done"))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("partial"))
		w.(http.Flusher).Flush()
		// Go's HTTP/2 server turns panic(http.ErrAbortHandler) after headers
		// into a real wire-level RST_STREAM INTERNAL_ERROR frame.
		panic(http.ErrAbortHandler)
	}))

	var goodHits atomic.Int32
	goodEdge := newHTTP2TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		goodHits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("healthy-edge-payload"))
	}))

	// Map two distinct synthetic IPs to the two loopback HTTP/2 servers so
	// GotConn/badIPs can distinguish them without requiring extra loopback aliases.
	const (
		badIP  = "127.0.0.10"
		goodIP = "127.0.0.11"
	)
	var builds atomic.Int32
	baseDial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, _, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		var target string
		switch host {
		case badIP, "cdn.example.test":
			target = badEdge.Listener.Addr().String()
		case goodIP:
			target = goodEdge.Listener.Addr().String()
		default:
			return nil, errors.New("unexpected dial host: " + host)
		}
		conn, err := (&net.Dialer{}).DialContext(ctx, network, target)
		if err != nil {
			return nil, err
		}
		return &fakeRemoteAddrConn{Conn: conn, remote: &net.TCPAddr{IP: net.ParseIP(map[bool]string{true: goodIP, false: badIP}[host == goodIP]), Port: 443}}, nil
	}
	lookup := func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP(badIP)}, {IP: net.ParseIP(goodIP)}}, nil
	}

	rt := newRotatingMediaTransport(
		func(dial dialContextFunc) *http.Transport {
			builds.Add(1)
			return &http.Transport{
				DialContext:       dial,
				ForceAttemptHTTP2: true,
				TLSClientConfig:   &tls.Config{InsecureSkipVerify: true},
			}
		},
		baseDial,
		lookup,
	)
	client := &http.Client{Transport: rt}

	// Start a slow stream on gen 0 (pinned to badEdge) so gen 0 stays active.
	slowDone := make(chan string, 1)
	slowErr := make(chan error, 1)
	go func() {
		resp, err := client.Get("https://cdn.example.test/slow")
		if err != nil {
			slowErr <- err
			return
		}
		raw, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			slowErr <- err
			return
		}
		slowDone <- string(raw)
	}()
	<-slowStarted

	gen0 := rt.current
	// Trigger a real HTTP/2 RST_STREAM INTERNAL_ERROR on gen 0.
	resp, err := client.Get("https://cdn.example.test/reset")
	if err == nil {
		_, err = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
	}
	if err == nil || !isHTTP2PeerStreamError(err) {
		t.Fatalf("expected HTTP/2 peer stream error from badEdge, got: %v", err)
	}
	if builds.Load() != 2 {
		t.Fatalf("transport builds = %d, want 2 (initial + 1 rotation)", builds.Load())
	}
	if !gen0.retired.Load() {
		t.Fatal("expected gen0 to be marked retired after peer stream error")
	}

	// Retry must immediately land on goodEdge even while slow stream is still open on gen0.
	resp2, err := client.Get("https://cdn.example.test/track")
	if err != nil {
		t.Fatalf("retry GET failed: %v", err)
	}
	body2, err := io.ReadAll(resp2.Body)
	_ = resp2.Body.Close()
	if err != nil {
		t.Fatalf("read retry body: %v", err)
	}
	if string(body2) != "healthy-edge-payload" {
		t.Fatalf("retry body = %q, want healthy-edge-payload", body2)
	}
	if goodHits.Load() != 1 {
		t.Fatalf("goodEdge hits = %d, want 1", goodHits.Load())
	}

	// Release slow stream on gen0 and verify it completes cleanly and drains gen0.
	close(holdSlow)
	select {
	case err := <-slowErr:
		t.Fatalf("in-flight slow stream failed after rotation: %v", err)
	case got := <-slowDone:
		if got != "slow-done" {
			t.Fatalf("slow stream body = %q, want slow-done", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for slow stream")
	}
	if got := gen0.active.Load(); got != 0 {
		t.Fatalf("gen0 active count = %d, want 0", got)
	}
	if badHits.Load() != 2 {
		t.Fatalf("badEdge hits = %d, want 2 (slow + reset)", badHits.Load())
	}
}

func TestRotatingMediaTransportCoalescesConcurrentRotations(t *testing.T) {
	var builds atomic.Int32
	rt := newRotatingMediaTransport(
		func(dial dialContextFunc) *http.Transport {
			builds.Add(1)
			return &http.Transport{DialContext: dial}
		},
		func(ctx context.Context, network, addr string) (net.Conn, error) {
			return nil, errors.New("unused")
		},
		net.DefaultResolver.LookupIPAddr,
	)

	gen0 := rt.current
	var wg sync.WaitGroup
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rt.onPeerStreamError("aod.itunes.apple.com", "61.54.15.131", gen0)
		}()
	}
	wg.Wait()

	if got := builds.Load(); got != 2 {
		t.Fatalf("concurrent resets built %d transports, want 2 (1 initial + 1 rotation)", got)
	}
	// Another error on the new generation within cooldown must not thrash rotations.
	rt.onPeerStreamError("aod.itunes.apple.com", "61.54.15.132", rt.current)
	if got := builds.Load(); got != 2 {
		t.Fatalf("rotation within cooldown built %d transports, want 2", got)
	}
}

func TestRotatingMediaTransportSingleIPFallbackAndTTLExpiry(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	var dialed []string
	rt := newRotatingMediaTransport(
		func(dial dialContextFunc) *http.Transport { return &http.Transport{DialContext: dial} },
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
	rt.now = func() time.Time { return now }

	rt.onPeerStreamError("aod.itunes.apple.com", "61.54.15.131", rt.current)

	// Even when DNS only returns the degraded IP, dialContext still falls back to it.
	conn, err := rt.dialContext(context.Background(), "tcp", "aod.itunes.apple.com:443")
	if err != nil {
		t.Fatalf("single-IP fallback dial failed: %v", err)
	}
	_ = conn.Close()
	if len(dialed) != 1 || dialed[0] != "61.54.15.131:443" {
		t.Fatalf("dialed = %v, want [61.54.15.131:443]", dialed)
	}

	// After TTL expires, host takes the fast path (dialing hostname directly).
	now = now.Add(mediaBadIPTTL + time.Second)
	dialed = nil
	conn, err = rt.dialContext(context.Background(), "tcp", "aod.itunes.apple.com:443")
	if err != nil {
		t.Fatalf("post-TTL dial failed: %v", err)
	}
	_ = conn.Close()
	if len(dialed) != 1 || dialed[0] != "aod.itunes.apple.com:443" {
		t.Fatalf("post-TTL dialed = %v, want fast path [aod.itunes.apple.com:443]", dialed)
	}
}

func TestRotatingMediaTransportIgnoresClientCancel(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	srv := newHTTP2TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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

	var builds atomic.Int32
	rt := newRotatingMediaTransport(
		func(dial dialContextFunc) *http.Transport {
			builds.Add(1)
			return &http.Transport{
				DialContext:       dial,
				ForceAttemptHTTP2: true,
				TLSClientConfig:   &tls.Config{InsecureSkipVerify: true},
			}
		},
		(&net.Dialer{}).DialContext,
		net.DefaultResolver.LookupIPAddr,
	)
	client := &http.Client{Transport: rt}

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

	if got := builds.Load(); got != 1 {
		t.Fatalf("client cancel triggered rotation: builds = %d, want 1", got)
	}
}

func TestIsHTTP2PeerStreamError(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"ctx canceled", context.Canceled, false},
		{"ctx deadline", context.DeadlineExceeded, false},
		{"unexpected EOF", io.ErrUnexpectedEOF, false},
		{"internal error", errors.New("stream error: stream ID 353; INTERNAL_ERROR; received from peer"), true},
		{"enhance your calm", errors.New("stream error: stream ID 7; ENHANCE_YOUR_CALM; received from peer"), true},
		{"refused stream", errors.New("stream error: stream ID 9; REFUSED_STREAM; received from peer"), true},
		{"client cancel", errors.New("stream error: stream ID 5; CANCEL"), false},
		{"no error", errors.New("stream error: stream ID 5; NO_ERROR"), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isHTTP2PeerStreamError(tc.err); got != tc.want {
				t.Fatalf("isHTTP2PeerStreamError(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

type fakeRemoteAddrConn struct {
	net.Conn
	remote net.Addr
}

func (c *fakeRemoteAddrConn) RemoteAddr() net.Addr { return c.remote }

package applemusic

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"amdl/internal/config"
)

func TestFormatArtworkURL(t *testing.T) {
	t.Parallel()
	const raw = "https://is1-ssl.mzstatic.com/image/thumb/foo/{w}x{h}bb.jpg"
	for _, tt := range []struct{ format, size, want string }{
		{"jpg", "1400x1400", "https://is1-ssl.mzstatic.com/image/thumb/foo/1400x1400bb.jpg"},
		{"png", "600x600", "https://is1-ssl.mzstatic.com/image/thumb/foo/600x600bb.png"},
	} {
		if got := formatArtworkURL(raw, tt.format, tt.size); got != tt.want {
			t.Errorf("formatArtworkURL(%q, %q) = %q, want %q", tt.format, tt.size, got, tt.want)
		}
	}
}

func TestFetchCoverFallsBackToSmallerSize(t *testing.T) {
	t.Parallel()
	var asked []string
	client := newTestClient(t, config.CatalogConfig{}, func(req *http.Request) *http.Response {
		asked = append(asked, req.URL.Path)
		switch {
		case strings.Contains(req.URL.Path, "5000x5000"):
			return jsonResponse(http.StatusForbidden, "")
		case strings.Contains(req.URL.Path, "1400x1400"):
			return jsonResponse(http.StatusOK, "cover-bytes")
		}
		return jsonResponse(http.StatusNotFound, "")
	})

	data, err := client.FetchCover(context.Background(), []string{"https://is1-ssl.mzstatic.com/image/thumb/foo/{w}x{h}bb.jpg"}, "jpg", "5000x5000")
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "cover-bytes" {
		t.Fatalf("FetchCover() = %q", data)
	}
	want := []string{"/image/thumb/foo/5000x5000bb.jpg", "/image/thumb/foo/3000x3000bb.jpg", "/image/thumb/foo/1400x1400bb.jpg"}
	if !slices.Equal(asked, want) {
		t.Fatalf("sizes asked = %v, want %v", asked, want)
	}
}

func TestCoverSizeFallbacksNeverUpgradeAbovePreferred(t *testing.T) {
	t.Parallel()
	cases := []struct {
		preferred string
		want      []string
	}{
		{"5000x5000", []string{"5000x5000", "3000x3000", "1400x1400", "600x600", "300x300"}},
		{"1400x1400", []string{"1400x1400", "600x600", "300x300"}},
		{"1000x1000", []string{"1000x1000", "600x600", "300x300"}},
		{"600x600", []string{"600x600", "300x300"}},
		{"600x200", []string{"600x200"}},
		{"200x200", []string{"200x200"}},
		{"", []string{"5000x5000", "3000x3000", "1400x1400", "600x600", "300x300"}},
	}
	for _, tc := range cases {
		if got := coverSizeFallbacks(tc.preferred); !slices.Equal(got, tc.want) {
			t.Errorf("coverSizeFallbacks(%q) = %v, want %v", tc.preferred, got, tc.want)
		}
	}
}

type blockingCoverBody struct {
	ctx   context.Context
	first []byte
	sent  bool
}

func (b *blockingCoverBody) Read(p []byte) (int, error) {
	if !b.sent && len(b.first) > 0 {
		b.sent = true
		n := copy(p, b.first)
		return n, nil
	}
	<-b.ctx.Done()
	return 0, b.ctx.Err()
}

func (b *blockingCoverBody) Close() error { return nil }

// Regression test: a slow CDN edge timing out on 5000x5000 must NEVER cascade
// through 3000x3000 -> 1400x1400 -> 600x600 -> 300x300 and silently downgrade
// artwork quality; instead it stays on the requested resolution and returns a
// non-retryable ErrCoverTimeout once its bounded total budget expires.
func TestFetchCoverTimeoutDoesNotDowngradeSizeAndIsNonRetryable(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var asked []string
	client := newTestClient(t, config.CatalogConfig{}, func(req *http.Request) *http.Response {
		mu.Lock()
		asked = append(asked, req.URL.Path)
		mu.Unlock()
		return &http.Response{
			StatusCode: http.StatusOK,
			Status:     "200 OK",
			Header:     make(http.Header),
			Body:       &blockingCoverBody{ctx: req.Context(), first: []byte("partial")},
			Request:    req,
		}
	})
	client.coverPolicy = coverFetchPolicy{
		TotalBudget:    120 * time.Millisecond,
		AttemptTimeout: 55 * time.Millisecond,
		StallTimeout:   35 * time.Millisecond,
		HedgeDelay:     25 * time.Millisecond,
	}

	var events []CoverEventKind
	ctx := WithCoverProgressHook(t.Context(), func(ev CoverEvent) {
		mu.Lock()
		events = append(events, ev.Kind)
		mu.Unlock()
	})
	_, err := client.FetchCover(ctx, []string{"https://is1-ssl.mzstatic.com/image/thumb/foo/{w}x{h}bb.jpg"}, "jpg", "5000x5000")
	if !errors.Is(err, ErrCoverTimeout) {
		t.Fatalf("FetchCover() err = %v, want ErrCoverTimeout", err)
	}
	var nonRetry interface{ NonRetryable() bool }
	if !errors.As(err, &nonRetry) || !nonRetry.NonRetryable() {
		t.Fatalf("ErrCoverTimeout must be NonRetryable to prevent outer retry multiplication, err=%T", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(asked) == 0 {
		t.Fatal("expected at least one request")
	}
	for _, p := range asked {
		if !strings.Contains(p, "5000x5000") {
			t.Fatalf("FetchCover silently downgraded resolution on timeout: asked=%v", asked)
		}
	}
	if !slices.Contains(events, CoverEventHedge) {
		t.Fatalf("expected CoverEventHedge to fire on slow primary, events=%v", events)
	}
	if !slices.Contains(events, CoverEventTimeout) {
		t.Fatalf("expected CoverEventTimeout on budget exhaustion, events=%v", events)
	}
}

// Regression test: when the primary CDN edge stalls past HedgeDelay, FetchCover
// speculatively hedges onto a different resolved edge IP and returns the full
// requested resolution without downgrading.
func TestFetchCoverHedgesOntoAlternateEdgeWhenPrimarySlow(t *testing.T) {
	t.Parallel()
	slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer slowSrv.Close()
	fastSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "full-5000px-cover")
	}))
	defer fastSrv.Close()

	slowAddr := slowSrv.Listener.Addr().String()
	fastAddr := fastSrv.Listener.Addr().String()
	slowIP, _, _ := net.SplitHostPort(slowAddr)
	const fastIP = "198.51.100.2"

	var dialed []string
	var mu sync.Mutex
	var firstDial atomic.Bool
	baseDial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, _, _ := net.SplitHostPort(addr)
		mu.Lock()
		dialed = append(dialed, host)
		mu.Unlock()
		switch host {
		case slowIP:
			return (&net.Dialer{}).DialContext(ctx, network, slowAddr)
		case fastIP:
			return (&net.Dialer{}).DialContext(ctx, network, fastAddr)
		default:
			// Unhinted fast path: route the initial connection to slowSrv.
			if firstDial.CompareAndSwap(false, true) {
				return (&net.Dialer{}).DialContext(ctx, network, slowAddr)
			}
			return (&net.Dialer{}).DialContext(ctx, network, fastAddr)
		}
	}
	lookup := func(_ context.Context, _ string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP(slowIP)}, {IP: net.ParseIP(fastIP)}}, nil
	}

	baseTr := http.DefaultTransport.(*http.Transport).Clone()
	at := newArtworkTransportWith(baseTr, baseDial, lookup, func() string { return "" })
	// Pre-seed slowIP as healthy and mark primary connection's peer as slowIP by
	// routing through lookup from the start via a single synthetic check: use
	// real loopback mapping where slowSrv IP differs from fastIP.
	at.markBadIP("other.example", "192.0.2.1") // keep target host clean initially
	client := newTestCatalogClient(config.CatalogConfig{}, nil)
	client.artworkHTTP = &http.Client{Transport: at}
	client.coverPolicy = coverFetchPolicy{
		TotalBudget:    2 * time.Second,
		AttemptTimeout: 1 * time.Second,
		StallTimeout:   500 * time.Millisecond,
		HedgeDelay:     30 * time.Millisecond,
	}

	var hedged atomic.Bool
	ctx := WithCoverProgressHook(t.Context(), func(ev CoverEvent) {
		if ev.Kind == CoverEventHedge {
			hedged.Store(true)
		}
	})
	data, err := client.FetchCover(ctx, []string{"http://cdn.artwork.test/img/{w}x{h}bb.jpg"}, "jpg", "5000x5000")
	if err != nil {
		t.Fatalf("FetchCover() error = %v", err)
	}
	if string(data) != "full-5000px-cover" {
		t.Fatalf("FetchCover() = %q, want full-5000px-cover", data)
	}
	if !hedged.Load() {
		t.Fatal("expected hedge to fire after HedgeDelay")
	}
}

// Regression test: a mid-body stall marks the stalled edge IP degraded in
// artworkTransport so the subsequent retry avoids it and dials a healthy edge.
func TestFetchCoverBodyStallDeprioritizesEdgeIP(t *testing.T) {
	t.Parallel()
	stalledSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "half")
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		<-r.Context().Done()
	}))
	defer stalledSrv.Close()

	baseTr := http.DefaultTransport.(*http.Transport).Clone()
	at := newArtworkTransportWith(baseTr, (&net.Dialer{}).DialContext, net.DefaultResolver.LookupIPAddr, func() string { return "" })
	client := newTestCatalogClient(config.CatalogConfig{}, nil)
	client.artworkHTTP = &http.Client{Transport: at}
	client.coverPolicy = coverFetchPolicy{
		TotalBudget:    250 * time.Millisecond,
		AttemptTimeout: 120 * time.Millisecond,
		StallTimeout:   35 * time.Millisecond,
		HedgeDelay:     200 * time.Millisecond, // let primary hit body stall first
	}

	_, err := client.FetchCover(t.Context(), []string{stalledSrv.URL + "/{w}x{h}bb.jpg"}, "jpg", "5000x5000")
	if !errors.Is(err, ErrCoverTimeout) {
		t.Fatalf("FetchCover() err = %v, want ErrCoverTimeout", err)
	}
	host := canonicalArtworkHost(strings.TrimPrefix(strings.Split(stalledSrv.URL, ":")[1], "//"))
	if !at.hasBadIPForHost(host) {
		t.Fatalf("expected stalled edge host %q to be recorded in artworkTransport.badIPs", host)
	}
}

// Regression test: when a speculative hedge receives 404/403 before the primary
// finishes delivering 200 OK, fetchCoverSizeHedged must NOT cancel the primary
// or silently downgrade the resolution.
func TestFetchCoverHedge404DoesNotCancelPrimaryDeliveringFullSize(t *testing.T) {
	t.Parallel()
	hedge404Sent := make(chan struct{})
	var reqCount atomic.Int32
	client := newTestClient(t, config.CatalogConfig{}, func(req *http.Request) *http.Response {
		n := reqCount.Add(1)
		if !strings.Contains(req.URL.Path, "5000x5000") {
			t.Errorf("unexpected downgrade request %q", req.URL.Path)
			return jsonResponse(http.StatusOK, "downgraded")
		}
		if n == 1 {
			// Primary waits until the hedge has returned 404, then delivers 200 OK.
			select {
			case <-hedge404Sent:
				return jsonResponse(http.StatusOK, "primary-5000px")
			case <-req.Context().Done():
				return jsonResponse(http.StatusInternalServerError, "canceled")
			}
		}
		// Hedge rejects with 404 immediately.
		defer func() {
			select {
			case <-hedge404Sent:
			default:
				close(hedge404Sent)
			}
		}()
		return jsonResponse(http.StatusNotFound, "")
	})
	client.coverPolicy = coverFetchPolicy{
		TotalBudget:    2 * time.Second,
		AttemptTimeout: 1 * time.Second,
		StallTimeout:   500 * time.Millisecond,
		HedgeDelay:     20 * time.Millisecond,
	}

	data, err := client.FetchCover(t.Context(), []string{"https://is1-ssl.mzstatic.com/image/thumb/foo/{w}x{h}bb.jpg"}, "jpg", "5000x5000")
	if err != nil {
		t.Fatalf("FetchCover() error = %v", err)
	}
	if string(data) != "primary-5000px" {
		t.Fatalf("FetchCover() = %q, want primary-5000px", data)
	}
}

// Regression test: a fast HTTP 503 response on the primary edge marks that edge
// degraded in artworkTransport and retries on a different edge IP instead of
// reusing the failing keep-alive connection.
func TestFetchCoverFast503DeprioritizesAndRetriesAlternateEdge(t *testing.T) {
	t.Parallel()
	var badHits atomic.Int32
	badSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		badHits.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, "edge overloaded")
	}))
	defer badSrv.Close()
	goodSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "healthy-edge-cover")
	}))
	defer goodSrv.Close()

	badAddr := badSrv.Listener.Addr().String()
	goodAddr := goodSrv.Listener.Addr().String()
	badIP, _, _ := net.SplitHostPort(badAddr)
	const goodIP = "198.51.100.77"

	var firstDial atomic.Bool
	baseDial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, _, _ := net.SplitHostPort(addr)
		switch host {
		case badIP:
			return (&net.Dialer{}).DialContext(ctx, network, badAddr)
		case goodIP:
			return (&net.Dialer{}).DialContext(ctx, network, goodAddr)
		default:
			if firstDial.CompareAndSwap(false, true) {
				return (&net.Dialer{}).DialContext(ctx, network, badAddr)
			}
			return (&net.Dialer{}).DialContext(ctx, network, goodAddr)
		}
	}
	lookup := func(_ context.Context, _ string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP(badIP)}, {IP: net.ParseIP(goodIP)}}, nil
	}

	baseTr := http.DefaultTransport.(*http.Transport).Clone()
	at := newArtworkTransportWith(baseTr, baseDial, lookup, func() string { return "" })
	client := newTestCatalogClient(config.CatalogConfig{}, nil)
	client.artworkHTTP = &http.Client{Transport: at}
	client.coverPolicy = coverFetchPolicy{
		TotalBudget:    2 * time.Second,
		AttemptTimeout: 1 * time.Second,
		StallTimeout:   500 * time.Millisecond,
		HedgeDelay:     500 * time.Millisecond,
	}

	data, err := client.FetchCover(t.Context(), []string{"http://cdn.edge503.test/img/{w}x{h}bb.jpg"}, "jpg", "5000x5000")
	if err != nil {
		t.Fatalf("FetchCover() error = %v", err)
	}
	if string(data) != "healthy-edge-cover" {
		t.Fatalf("FetchCover() = %q, want healthy-edge-cover", data)
	}
	if got := badHits.Load(); got != 1 {
		t.Fatalf("503 edge hit %d times, want 1 (retry must move to healthy edge)", got)
	}
	if !at.hasBadIPForHost("cdn.edge503.test") {
		t.Fatal("expected 503 edge host to be recorded in artworkTransport.badIPs")
	}
}

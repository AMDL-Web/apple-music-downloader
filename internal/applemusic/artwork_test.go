package applemusic

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"amdl/internal/config"
	"amdl/internal/logging"
	"github.com/SyngUp/amcore-hiro-go/cdnhttp"
)

func TestFormatArtworkURL(t *testing.T) {
	t.Parallel()
	const (
		bbRaw = "https://is1-ssl.mzstatic.com/image/thumb/foo/{w}x{h}bb.jpg"
		acRaw = "https://is1-ssl.mzstatic.com/image/thumb/foo/{w}x{h}ac.jpg"
		ccRaw = "https://is1-ssl.mzstatic.com/image/thumb/foo/{w}x{h}cc.jpg"
	)
	for _, tt := range []struct{ raw, format, size, want string }{
		{bbRaw, "jpg", "1400x1400", "https://is1-ssl.mzstatic.com/image/thumb/foo/1400x1400bb.jpg"},
		{bbRaw, "png", "600x600", "https://is1-ssl.mzstatic.com/image/thumb/foo/600x600bb.png"},
		{bbRaw, "jpg-100", "5000x5000", "https://is1-ssl.mzstatic.com/image/thumb/foo/5000x5000bb-100.jpg"},
		{bbRaw, "jpg-100", config.CoverSizeOriginal, "https://is1-ssl.mzstatic.com/image/thumb/foo/0x0ss-100.jpg"},
		{bbRaw, "png", config.CoverSizeOriginal, "https://is1-ssl.mzstatic.com/image/thumb/foo/0x0ss.png"},
		{bbRaw, "jpg", config.CoverSizeOriginal, "https://is1-ssl.mzstatic.com/image/thumb/foo/0x0ss.jpg"},
		{acRaw, "jpg", "5000x5000", "https://is1-ssl.mzstatic.com/image/thumb/foo/2000x2000ac.jpg"},
		{acRaw, "png", "5000x5000", "https://is1-ssl.mzstatic.com/image/thumb/foo/2000x2000ac.png"},
		{acRaw, "jpg-100", config.CoverSizeOriginal, "https://is1-ssl.mzstatic.com/image/thumb/foo/2000x2000ac-100.jpg"},
		{ccRaw, "png", "1400x1400", "https://is1-ssl.mzstatic.com/image/thumb/foo/1400x1400cc.png"},
		{ccRaw, "jpg", config.CoverSizeOriginal, "https://is1-ssl.mzstatic.com/image/thumb/foo/0x0ss.jpg"},
	} {
		if got := formatArtworkURL(tt.raw, tt.format, tt.size); got != tt.want {
			t.Errorf("formatArtworkURL(%q, %q, %q) = %q, want %q", tt.raw, tt.format, tt.size, got, tt.want)
		}
	}
}

func TestFetchCoverClampsAndDeduplicatesArtistCompositeSizes(t *testing.T) {
	t.Parallel()
	var asked []string
	client := newTestClient(t, config.CatalogConfig{}, func(req *http.Request) *http.Response {
		asked = append(asked, req.URL.Path)
		if strings.HasSuffix(req.URL.Path, "/1400x1400ac.png") {
			return jsonResponse(http.StatusOK, "ac-png-bytes")
		}
		return jsonResponse(http.StatusNotFound, "")
	})

	data, err := client.FetchCover(context.Background(), []string{
		"https://is1-ssl.mzstatic.com/image/thumb/Music221/v4/aa/bb/cc/jacket.jpg/{w}x{h}ac.jpg",
	}, "png", config.CoverSizeOriginal)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "ac-png-bytes" {
		t.Fatalf("FetchCover() = %q", data)
	}
	want := []string{
		"/image/thumb/Music221/v4/aa/bb/cc/jacket.jpg/2000x2000ac.png",
		"/image/thumb/Music221/v4/aa/bb/cc/jacket.jpg/1400x1400ac.png",
	}
	if !slices.Equal(asked, want) {
		t.Fatalf("sizes asked = %v, want %v", asked, want)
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
		{"original", []string{"original", "5000x5000", "3000x3000", "1400x1400", "600x600", "300x300"}},
		{"0x0ss", []string{"original", "5000x5000", "3000x3000", "1400x1400", "600x600", "300x300"}},
		{"5000x5000", []string{"5000x5000", "3000x3000", "1400x1400", "600x600", "300x300"}},
		{"1400x1400", []string{"1400x1400", "600x600", "300x300"}},
		{"1000x1000", []string{"1000x1000", "600x600", "300x300"}},
		{"600x600", []string{"600x600", "300x300"}},
		{"600x200", []string{"600x200"}},
		{"200x200", []string{"200x200"}},
		{"1400", []string{"1400x1400", "600x600", "300x300"}},
		{"1000 × 1000", []string{"1000x1000", "600x600", "300x300"}},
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
	synctest.Test(t, testCoverBudgetTimeout)
}

func testCoverBudgetTimeout(t *testing.T) {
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
		// Force the total budget to expire while both attempts are still
		// active. The adapter must preserve the SDK's timeout classification.
		TotalBudget:    120 * time.Millisecond,
		AttemptTimeout: time.Second,
		StallTimeout:   time.Second,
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

func TestFetchCoverSharesOneBudgetAcrossArtworkSources(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var requests atomic.Int32
		client := newTestClient(t, config.CatalogConfig{}, func(req *http.Request) *http.Response {
			if requests.Add(1) == 1 {
				time.Sleep(75 * time.Millisecond)
				return jsonResponse(http.StatusNotFound, "")
			}
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header),
				Body: &blockingCoverBody{ctx: req.Context()}, Request: req}
		})
		client.coverPolicy = coverFetchPolicy{TotalBudget: 120 * time.Millisecond}
		start := time.Now()
		_, err := client.FetchCover(t.Context(), []string{
			"https://is1-ssl.mzstatic.com/image/song.jpg",
			"https://is1-ssl.mzstatic.com/image/album.jpg",
			"https://is1-ssl.mzstatic.com/image/extra.jpg",
		}, "jpg", "600x200")
		if elapsed := time.Since(start); !errors.Is(err, ErrCoverTimeout) || requests.Load() != 2 || elapsed != client.coverPolicy.TotalBudget {
			t.Fatalf("requests=%d elapsed=%s error=%v", requests.Load(), elapsed, err)
		}
	})
}

func TestFetchCoverPreservesCallerDeadline(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		client := newTestClient(t, config.CatalogConfig{}, func(req *http.Request) *http.Response {
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header),
				Body: &blockingCoverBody{ctx: req.Context()}, Request: req}
		})
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
		defer cancel()
		_, err := client.FetchCover(ctx, []string{"https://is1-ssl.mzstatic.com/image/thumb/a.jpg"}, "jpg", "")
		if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrCoverTimeout) {
			t.Fatalf("caller deadline classified as CDN failure: %v", err)
		}
	})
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

	at := cdnhttp.NewEdgeTransport(cdnhttp.EdgeTransportOptions{
		BaseTransport: &http.Transport{},
		DialContext:   baseDial,
		LookupIPAddr:  lookup,
	})
	client := newTestCatalogClient(config.CatalogConfig{}, nil)
	client.artworkEdge = at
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

// Regression test: a mid-body stall aborts with ErrCoverTimeout within budget.
func TestFetchCoverBodyStallTimesOut(t *testing.T) {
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

	client := newTestCatalogClient(config.CatalogConfig{}, nil)
	client.artworkEdge = cdnhttp.NewEdgeTransport(cdnhttp.EdgeTransportOptions{
		BaseTransport: &http.Transport{},
	})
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

	at := cdnhttp.NewEdgeTransport(cdnhttp.EdgeTransportOptions{
		BaseTransport: &http.Transport{},
		DialContext:   baseDial,
		LookupIPAddr:  lookup,
	})
	client := newTestCatalogClient(config.CatalogConfig{}, nil)
	client.artworkEdge = at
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
}

func TestCoverHedgeSettingsConstrainedVsDefault(t *testing.T) {
	t.Parallel()
	maxHedges, budget := coverHedgeSettings(false)
	if maxHedges != 2 {
		t.Fatalf("default maxHedges = %d, want 2", maxHedges)
	}
	if !budget.TryAcquire() {
		t.Fatal("default cover hedge budget should admit 1st concurrent hedge")
	}
	if !budget.TryAcquire() {
		t.Fatal("default cover hedge budget should admit 2nd concurrent hedge")
	}
	if budget.TryAcquire() {
		t.Fatal("default cover hedge budget should reject a 3rd concurrent hedge")
	}
	budget.Release()
	budget.Release()

	cMaxHedges, cBudget := coverHedgeSettings(true)
	if cMaxHedges != 1 {
		t.Fatalf("constrained maxHedges = %d, want 1", cMaxHedges)
	}
	if !cBudget.TryAcquire() {
		t.Fatal("constrained cover hedge budget should admit 1 hedge")
	}
	if cBudget.TryAcquire() {
		t.Fatal("constrained cover hedge budget should reject a 2nd concurrent hedge")
	}
	cBudget.Release()
}

func TestFetchCoverStagedHedgingAndRedactedDiagnostics(t *testing.T) {
	t.Parallel()
	fastSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "staged-cover-ok")
	}))
	defer fastSrv.Close()

	fastAddr := fastSrv.Listener.Addr().String()
	const (
		slowIP = "198.51.100.10"
		fastIP = "198.51.100.11"
	)

	baseDial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, _, _ := net.SplitHostPort(addr)
		if host == slowIP {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return (&net.Dialer{}).DialContext(ctx, network, fastAddr)
	}
	lookup := func(_ context.Context, _ string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP(slowIP)}, {IP: net.ParseIP(fastIP)}}, nil
	}

	logSys, err := logging.NewWithOptions(config.LoggingConfig{Level: "info", BufferSize: 100}, logging.Options{})
	if err != nil {
		t.Fatalf("logging.NewWithOptions: %v", err)
	}
	client := newTestCatalogClient(config.CatalogConfig{}, logSys.Logger)
	client.artworkEdge = cdnhttp.NewCoverEdgeTransport(cdnhttp.EdgeTransportOptions{
		BaseTransport: &http.Transport{},
		DialContext:   baseDial,
		LookupIPAddr:  lookup,
	}, cdnhttp.CoverIPPoolOptions{})
	client.coverPolicy = coverFetchPolicy{
		TotalBudget:       2 * time.Second,
		AttemptTimeout:    1 * time.Second,
		StallTimeout:      500 * time.Millisecond,
		ConnectHedgeDelay: 25 * time.Millisecond,
	}

	data, err := client.FetchCover(t.Context(), []string{"http://cdn.staged.test/img/{w}x{h}bb.jpg?sig=secret-token"}, "jpg", "5000x5000")
	if err != nil {
		t.Fatalf("FetchCover() error = %v", err)
	}
	if string(data) != "staged-cover-ok" {
		t.Fatalf("FetchCover() = %q, want staged-cover-ok", data)
	}

	entries := logSys.Flight.Snapshot(logging.Filter{Query: "cover fetch diagnostic"})
	if len(entries) != 1 {
		t.Fatalf("expected 1 cover fetch diagnostic entry in flight recorder, got %d", len(entries))
	}
	attrs := entries[0].Attributes
	if attrs["host"] != "cdn.staged.test" {
		t.Fatalf("diagnostic host = %v, want cdn.staged.test", attrs["host"])
	}
	if attrs["winner_ip"] != fastIP || attrs["primary_ip"] != slowIP {
		t.Fatalf("diagnostic IPs = winner:%v primary:%v, want winner:%s primary:%s", attrs["winner_ip"], attrs["primary_ip"], fastIP, slowIP)
	}
	for k, v := range attrs {
		if strings.Contains(strings.ToLower(k), "url") || strings.Contains(strings.ToLower(k), "token") {
			t.Fatalf("unexpected sensitive key %q in diagnostic log", k)
		}
		if s, ok := v.(string); ok && strings.Contains(s, "secret-token") {
			t.Fatalf("diagnostic attr %q leaked query secret: %q", k, s)
		}
	}

	// Second request hits the preferred fast IP directly with no hedge and stays quiet.
	data2, err := client.FetchCover(t.Context(), []string{"http://cdn.staged.test/img/{w}x{h}bb.jpg"}, "jpg", "5000x5000")
	if err != nil || string(data2) != "staged-cover-ok" {
		t.Fatalf("second FetchCover() = (%q, %v)", data2, err)
	}
	entriesAfter := logSys.Flight.Snapshot(logging.Filter{Query: "cover fetch diagnostic"})
	if len(entriesAfter) != 1 {
		t.Fatalf("fast unhedged cover should not emit extra diagnostic entry, got %d", len(entriesAfter))
	}
}

func TestFetchCoverSerialFallbackPastMultipleRefusedEdges(t *testing.T) {
	t.Parallel()
	goodSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "third-edge-cover-ok")
	}))
	defer goodSrv.Close()

	goodAddr := goodSrv.Listener.Addr().String()
	const (
		deadIP1 = "198.51.100.21"
		deadIP2 = "198.51.100.22"
		goodIP  = "198.51.100.23"
	)

	baseDial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, _, _ := net.SplitHostPort(addr)
		if host == goodIP {
			return (&net.Dialer{}).DialContext(ctx, network, goodAddr)
		}
		return nil, errors.New("connection refused")
	}
	lookup := func(_ context.Context, _ string) ([]net.IPAddr, error) {
		return []net.IPAddr{
			{IP: net.ParseIP(deadIP1)},
			{IP: net.ParseIP(deadIP2)},
			{IP: net.ParseIP(goodIP)},
		}, nil
	}

	client := newTestCatalogClient(config.CatalogConfig{}, nil)
	client.artworkEdge = cdnhttp.NewCoverEdgeTransport(cdnhttp.EdgeTransportOptions{
		BaseTransport: &http.Transport{},
		DialContext:   baseDial,
		LookupIPAddr:  lookup,
	}, cdnhttp.CoverIPPoolOptions{})

	data, err := client.FetchCover(t.Context(), []string{"http://cdn.refused.test/img/{w}x{h}bb.jpg"}, "jpg", "5000x5000")
	if err != nil || string(data) != "third-edge-cover-ok" {
		t.Fatalf("FetchCover() = (%q, %v), want (third-edge-cover-ok, nil)", data, err)
	}
}

func TestFetchCoverIsolatedFromCatalogRequestGate(t *testing.T) {
	t.Parallel()
	coverEntered := make(chan struct{}, 2)
	releaseCovers := make(chan struct{})
	defer close(releaseCovers)

	client := newTestClient(t, config.CatalogConfig{MaxParallelRequests: 2}, func(req *http.Request) *http.Response {
		if strings.HasPrefix(req.URL.Path, "/image/") {
			coverEntered <- struct{}{}
			return &http.Response{
				StatusCode: http.StatusOK,
				Status:     "200 OK",
				Header:     make(http.Header),
				Body: &blockingCoverBody{
					ctx: func() context.Context {
						ctx, cancel := context.WithCancel(req.Context())
						go func() {
							select {
							case <-releaseCovers:
								cancel()
							case <-req.Context().Done():
								cancel()
							}
						}()
						return ctx
					}(),
				},
			}
		}
		return jsonResponse(http.StatusOK, `{"data":[{"id":"100","attributes":{"name":"Fast Song","artistName":"Artist","albumName":"Album","durationInMillis":180000}}]}`)
	})

	// Hold two slow covers in flight — equal to the Catalog RequestGate ceiling.
	coverCtx, cancelCovers := context.WithCancel(t.Context())
	defer cancelCovers()
	var wg sync.WaitGroup
	for i := range 2 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, _ = client.FetchCover(coverCtx, []string{
				"https://is1-ssl.mzstatic.com/image/thumb/slow-" + string(rune('a'+i)) + "/{w}x{h}bb.jpg",
			}, "jpg", "5000x5000")
		}(i)
	}
	for range 2 {
		<-coverEntered
	}
	if inFlight := client.RequestGate().InFlight(); inFlight != 0 {
		t.Fatalf("slow covers consumed %d slots from Catalog RequestGate, want 0", inFlight)
	}
	songCtx, cancelSong := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancelSong()
	song, err := client.SongMetadata(songCtx, "us", "100")
	if err != nil || song.Name != "Fast Song" {
		t.Fatalf("SongMetadata() while covers stalled = (%+v, %v), want Fast Song", song, err)
	}
	cancelCovers()
	wg.Wait()

	// Conversely, a saturated Catalog RequestGate must not suppress cover hedging.
	gateA, err := client.RequestGate().Acquire(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer gateA()
	gateB, err := client.RequestGate().Acquire(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer gateB()
	if !client.RequestGate().Saturated() {
		t.Fatal("expected Catalog RequestGate to be saturated")
	}

	slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer slowSrv.Close()
	fastSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "hedged-while-catalog-full")
	}))
	defer fastSrv.Close()

	slowAddr := slowSrv.Listener.Addr().String()
	fastAddr := fastSrv.Listener.Addr().String()
	slowIP, _, _ := net.SplitHostPort(slowAddr)
	const fastIP = "198.51.100.9"
	var firstDial atomic.Bool
	hedgeClient := newTestCatalogClient(config.CatalogConfig{MaxParallelRequests: 2}, nil, withRequestGate(client.RequestGate()))
	hedgeClient.artworkEdge = cdnhttp.NewEdgeTransport(cdnhttp.EdgeTransportOptions{
		BaseTransport: &http.Transport{},
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, _, _ := net.SplitHostPort(addr)
			if host == fastIP {
				return (&net.Dialer{}).DialContext(ctx, network, fastAddr)
			}
			if host == slowIP || firstDial.CompareAndSwap(false, true) {
				return (&net.Dialer{}).DialContext(ctx, network, slowAddr)
			}
			return (&net.Dialer{}).DialContext(ctx, network, fastAddr)
		},
		LookupIPAddr: func(context.Context, string) ([]net.IPAddr, error) {
			return []net.IPAddr{{IP: net.ParseIP(slowIP)}, {IP: net.ParseIP(fastIP)}}, nil
		},
	})
	hedgeClient.coverPolicy = coverFetchPolicy{
		TotalBudget:    2 * time.Second,
		AttemptTimeout: time.Second,
		StallTimeout:   500 * time.Millisecond,
		HedgeDelay:     30 * time.Millisecond,
	}
	var hedged atomic.Bool
	ctx := WithCoverProgressHook(t.Context(), func(ev CoverEvent) {
		if ev.Kind == CoverEventHedge {
			hedged.Store(true)
		}
	})
	data, err := hedgeClient.FetchCover(ctx, []string{"http://cdn.isolated.test/img/{w}x{h}bb.jpg"}, "jpg", "5000x5000")
	if err != nil || string(data) != "hedged-while-catalog-full" {
		t.Fatalf("FetchCover() under saturated Catalog gate = (%q, %v)", data, err)
	}
	if !hedged.Load() {
		t.Fatal("expected cover hedge to fire even while Catalog RequestGate is saturated")
	}
}

func TestFetchCoverExtendsBudgetOnActiveBodyProgress(t *testing.T) {
	t.Parallel()
	const totalBytes = 640 << 10
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(totalBytes))
		w.Header().Set("Content-Type", "image/png")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		chunk := make([]byte, 64<<10)
		for sent := 0; sent < totalBytes; sent += len(chunk) {
			select {
			case <-r.Context().Done():
				return
			case <-time.After(50 * time.Millisecond):
				if _, err := w.Write(chunk); err != nil {
					return
				}
				w.(http.Flusher).Flush()
			}
		}
	}))
	defer srv.Close()

	client := newTestCatalogClient(config.CatalogConfig{}, nil)
	client.artworkEdge = nil
	client.http = srv.Client()
	client.coverPolicy = coverFetchPolicy{
		TotalBudget:    250 * time.Millisecond,
		MaxTotalBudget: 1500 * time.Millisecond,
		AttemptTimeout: 200 * time.Millisecond,
		StallTimeout:   180 * time.Millisecond,
	}
	data, err := client.FetchCover(t.Context(), []string{srv.URL + "/{w}x{h}bb.png"}, "png", "5000x5000")
	if err != nil || len(data) != totalBytes {
		t.Fatalf("FetchCover() = (%d bytes, %v), want (%d, nil)", len(data), err, totalBytes)
	}
}

func TestFetchCoverOriginalOversizedFallsBackTo5000(t *testing.T) {
	t.Parallel()
	var origHits, fallbackHits atomic.Int32
	client := newTestClient(t, config.CatalogConfig{}, func(req *http.Request) *http.Response {
		switch {
		case strings.HasSuffix(req.URL.Path, "/0x0ss.png"):
			origHits.Add(1)
			return &http.Response{
				StatusCode:    http.StatusOK,
				Status:        "200 OK",
				Header:        http.Header{"Content-Type": []string{"image/png"}},
				ContentLength: maxArtworkBytes + 1,
				Body:          io.NopCloser(strings.NewReader("")),
				Request:       req,
			}
		case strings.HasSuffix(req.URL.Path, "/5000x5000bb.png"):
			fallbackHits.Add(1)
			return &http.Response{
				StatusCode:    http.StatusOK,
				Status:        "200 OK",
				Header:        http.Header{"Content-Type": []string{"image/png"}},
				ContentLength: int64(len("png-5000")),
				Body:          io.NopCloser(strings.NewReader("png-5000")),
				Request:       req,
			}
		default:
			return jsonResponse(http.StatusNotFound, "")
		}
	})
	data, err := client.FetchCover(t.Context(), []string{"https://is1-ssl.mzstatic.com/image/thumb/artist/{w}x{h}bb.jpg"}, "png", "original")
	if err != nil || string(data) != "png-5000" {
		t.Fatalf("FetchCover(original oversized) = (%q, %v), want (png-5000, nil)", data, err)
	}
	if origHits.Load() != 1 || fallbackHits.Load() != 1 {
		t.Fatalf("hits = (orig:%d, 5000:%d), want (1, 1)", origHits.Load(), fallbackHits.Load())
	}
}

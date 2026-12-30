package media

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"amdl/internal/applemusic"
	"amdl/internal/limits"
	"github.com/SyngUp/amcore-hiro-go/cdnhttp"
)

func TestReadAllLimitedRejectsOverflow(t *testing.T) {
	t.Parallel()
	if _, err := readAllLimited(strings.NewReader("12345"), 4); err == nil {
		t.Fatal("readAllLimited accepted a response larger than its limit")
	}
}

func TestDownloadBytesRejectsOversizedContentLengthBeforeReading(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", strconv.FormatInt(maxInMemoryMediaBytes+1, 10))
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	if _, err := downloadBytes(context.Background(), server.Client(), server.URL, nil); err == nil {
		t.Fatal("downloadBytes accepted an oversized declared response")
	}
}

// AAC-LC leaves retries to its caller: an interrupted body fails the request
// instead of reconnecting with Range.
func TestDownloadBytesDoesNotReconnect(t *testing.T) {
	t.Parallel()
	payload := bytes.Repeat([]byte("aac-lc-memory"), 16*1024)
	cut := 35 * 1024
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Header.Get("Range") != "" {
			t.Errorf("downloadBytes sent Range %q", r.Header.Get("Range"))
		}
		w.Header().Set("ETag", `"strong-but-disabled"`)
		w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		_, _ = w.Write(payload[:cut])
	}))
	defer server.Close()

	if _, err := downloadBytes(context.Background(), server.Client(), server.URL, nil); err == nil {
		t.Fatal("truncated response succeeded")
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("requests = %d, want no internal reconnect", got)
	}
}

// A body error after the context is cancelled reports the cancellation, so
// the AAC-LC caller stops instead of retrying a reset connection.
func TestDownloadBytesReportsCancellationOverBodyError(t *testing.T) {
	t.Parallel()
	payload := []byte("partial bytes before cancellation")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var requests atomic.Int32
	var bodyClosed atomic.Bool
	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		requests.Add(1)
		return &http.Response{
			StatusCode:    http.StatusOK,
			Status:        "200 OK",
			ContentLength: int64(len(payload) + 10),
			Header:        http.Header{"Content-Length": {strconv.Itoa(len(payload) + 10)}},
			Body:          &cancelOnEOFBody{raw: append([]byte(nil), payload...), cancel: cancel, closed: &bodyClosed},
		}, nil
	})}

	if _, err := downloadBytes(ctx, client, "https://cdn.example.test/cancel", nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context canceled", err)
	}
	if requests.Load() != 1 || !bodyClosed.Load() {
		t.Fatalf("requests/closed = %d/%t, want 1/true", requests.Load(), bodyClosed.Load())
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// cancelOnEOFBody returns raw, cancels the request's context with the last
// bytes and then fails like a reset connection.
type cancelOnEOFBody struct {
	raw    []byte
	cancel context.CancelFunc
	closed *atomic.Bool
}

func (r *cancelOnEOFBody) Read(p []byte) (int, error) {
	if len(r.raw) == 0 {
		return 0, errors.New("connection reset")
	}
	n := copy(p, r.raw)
	r.raw = r.raw[n:]
	if len(r.raw) == 0 {
		r.cancel()
		return n, errors.New("connection reset")
	}
	return n, nil
}

func (r *cancelOnEOFBody) Close() error {
	r.closed.Store(true)
	return nil
}

func TestManifestRequestRetries429ThroughSharedGate(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if hits.Add(1) == 1 {
			w.Header().Set("Retry-After", "0")
			http.Error(w, "limited", http.StatusTooManyRequests)
			return
		}
		_, _ = w.Write([]byte("#EXTM3U\n"))
	}))
	defer server.Close()

	gate := limits.NewRequestGate(1, 1000, 1000)
	body, err := downloadText(context.Background(), server.Client(), server.URL, gate)
	if err != nil {
		t.Fatal(err)
	}
	if hits.Load() != 2 || body != "#EXTM3U\n" {
		t.Fatalf("hits/body = %d/%q, want 2/manifest", hits.Load(), body)
	}
}

// trickleBody delivers payload in pieces with a virtual-clock pause between
// them, respecting the request context so synctest bubbles advance cleanly.
type trickleBody struct {
	ctx     context.Context
	payload []byte
	piece   int
	pause   time.Duration
	offset  int
}

func (b *trickleBody) Read(p []byte) (int, error) {
	if b.offset >= len(b.payload) {
		return 0, io.EOF
	}
	if b.offset > 0 && b.pause > 0 {
		timer := time.NewTimer(b.pause)
		select {
		case <-timer.C:
		case <-b.ctx.Done():
			timer.Stop()
			return 0, b.ctx.Err()
		}
	}
	end := min(b.offset+b.piece, len(b.payload))
	n := copy(p, b.payload[b.offset:end])
	b.offset += n
	return n, nil
}

func (b *trickleBody) Close() error { return nil }

func trickleClient(payload []byte, piece int, pause time.Duration) *http.Client {
	return &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode:    http.StatusOK,
			Status:        "200 OK",
			ContentLength: int64(len(payload)),
			Header: http.Header{
				"Content-Length": {strconv.Itoa(len(payload))},
				"ETag":           {`"trickle"`},
			},
			Body:    &trickleBody{ctx: req.Context(), payload: payload, piece: piece, pause: pause},
			Request: req,
		}, nil
	})}
}

// stallBody delivers the first half of payload and then blocks until reqCtx is
// cancelled by the stall watchdog.
type stallBody struct {
	ctx   context.Context
	first []byte
	sent  bool
}

func (b *stallBody) Read(p []byte) (int, error) {
	if !b.sent {
		n := copy(p, b.first)
		b.first = b.first[n:]
		if len(b.first) == 0 {
			b.sent = true
		}
		return n, nil
	}
	<-b.ctx.Done()
	return 0, b.ctx.Err()
}

func (b *stallBody) Close() error { return nil }

func stallClient(payload []byte) *http.Client {
	return &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode:    http.StatusOK,
			Status:        "200 OK",
			ContentLength: int64(len(payload)),
			Header:        http.Header{"Content-Length": {strconv.Itoa(len(payload))}},
			Body:          &stallBody{ctx: req.Context(), first: payload[:len(payload)/2]},
			Request:       req,
		}, nil
	})}
}

// A slow transfer that keeps delivering bytes must finish however long it
// takes in total: only a gap longer than the stall timeout ends it.
func TestMediaTransferSurvivesSlowSteadyLink(t *testing.T) {
	t.Parallel()
	payload := bytes.Repeat([]byte("slow-hi-res-track"), 400) // 6800 bytes
	const stall = 150 * time.Millisecond
	// 17 pieces 40 ms apart: 640 ms of virtual time, several stall windows.
	client := trickleClient(payload, 400, 40*time.Millisecond)
	const url = "https://cdn.example.test/trickle"

	t.Run("memory", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			got, err := downloadToMemory(context.Background(), client, url, stall, nil)
			if err != nil {
				t.Fatalf("slow transfer failed: %v", err)
			}
			if !bytes.Equal(got, payload) {
				t.Fatalf("downloaded %d bytes, want %d", len(got), len(payload))
			}
			if elapsed := time.Since(start); elapsed < 3*stall {
				t.Fatalf("transfer took %v, want it to outlast several stall windows", elapsed)
			}
		})
	})
	t.Run("checkpoint", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			path, err := downloadToCheckpoint(context.Background(), client, url, t.TempDir(), "job-slow", "out.m4a", stall, nil)
			if err != nil {
				t.Fatalf("slow transfer failed: %v", err)
			}
			got, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, payload) {
				t.Fatalf("checkpoint holds %d bytes, want %d", len(got), len(payload))
			}
		})
	})
}

func TestMediaTransferFailsClearlyWhenTheBodyStalls(t *testing.T) {
	t.Parallel()
	payload := bytes.Repeat([]byte("x"), 64*1024)
	const stall = 100 * time.Millisecond
	client := stallClient(payload)
	const url = "https://cdn.example.test/stall"

	check := func(t *testing.T, err error, elapsed time.Duration) {
		t.Helper()
		if !errors.Is(err, errTransferStalled) {
			t.Fatalf("error = %v, want errTransferStalled", err)
		}
		if !strings.Contains(err.Error(), "stalled") || !strings.Contains(err.Error(), "100ms") {
			t.Fatalf("error = %q, want it to name the stall and its duration", err)
		}
		if elapsed > 3*time.Second {
			t.Fatalf("stall detected after %v, want about %v", elapsed, stall)
		}
	}
	t.Run("memory", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			_, err := downloadToMemory(context.Background(), client, url, stall, nil)
			check(t, err, time.Since(start))
		})
	})
	t.Run("checkpoint keeps the partial bytes", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			dir := t.TempDir()
			start := time.Now()
			_, err := downloadToCheckpoint(context.Background(), client, url, dir, "job-stall", "out.m4a", stall, nil)
			check(t, err, time.Since(start))
			path, _ := resumableDownloadPaths(dir, "job-stall", "out.m4a")
			info, statErr := os.Stat(path)
			if statErr != nil || info.Size() != int64(len(payload)/2) {
				t.Fatalf("checkpoint after stall: size %v, err %v; want the %d bytes received", info, statErr, len(payload)/2)
			}
		})
	})
}

// The media client must not bound the whole request: http.Client.Timeout also
// covers reading the body, which a large track on a slow link outlasts.
func TestMediaHTTPClientBoundsConnectionNotTransfer(t *testing.T) {
	t.Parallel()
	client := newHTTPClient()
	if client.Timeout != 0 {
		t.Fatalf("media client Timeout = %v, want none", client.Timeout)
	}
	mt, ok := client.Transport.(*mediaTransport)
	if !ok || mt.edge == nil {
		t.Fatalf("transport = %T, want *mediaTransport wrapping *cdnhttp.EdgeTransport", client.Transport)
	}
}

// Playlists keep a whole-request bound, applied on a copy so the shared media
// client is not changed.
func TestDownloadTextBoundsTheRequestWithoutChangingTheClient(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("#EXTM3U\n"))
	}))
	defer server.Close()
	client := server.Client()
	if _, err := downloadText(context.Background(), client, server.URL); err != nil {
		t.Fatal(err)
	}
	if client.Timeout != 0 {
		t.Fatalf("downloadText changed the caller's client Timeout to %v", client.Timeout)
	}
}

func TestDownloadTextCDN403WithRetryAfterIsNotUserTokenRejection(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "7")
		http.Error(w, "expired signed url", http.StatusForbidden)
	}))
	defer server.Close()

	_, err := downloadText(context.Background(), server.Client(), server.URL+"/master.m3u8?accessKey=secret-playlist-token")
	if err == nil {
		t.Fatal("downloadText succeeded on 403, want error")
	}
	if applemusic.IsUserTokenRejected(err) {
		t.Fatalf("CDN 403+Retry-After falsely triggered IsUserTokenRejected: %v", err)
	}
	if isNonRetryableError(err) {
		t.Fatalf("CDN 403+Retry-After falsely triggered isNonRetryableError: %v", err)
	}
	var cdnErr *cdnhttp.HTTPError
	if !errors.As(err, &cdnErr) || cdnErr.StatusCode != http.StatusForbidden {
		t.Fatalf("err = %T (%v), want *cdnhttp.HTTPError 403", err, err)
	}
	if strings.Contains(err.Error(), "secret-playlist-token") {
		t.Fatalf("error leaked signed query string: %v", err)
	}
	var hint retryDelayHint
	if !errors.As(err, &hint) || hint.RetryDelay() != 7*time.Second {
		t.Fatalf("RetryDelay = %v, want 7s", err)
	}
}

func TestMediaClientAndTransfersBlockSSRFAndUnsafeRedirects(t *testing.T) {
	t.Parallel()

	var internalHits atomic.Int32
	internalSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		internalHits.Add(1)
		_, _ = w.Write([]byte("#EXTM3U\n"))
	}))
	defer internalSrv.Close()

	t.Run("default media client blocks loopback private non-Apple and non-http URLs before dialing", func(t *testing.T) {
		t.Parallel()
		hc := newHTTPClient()
		dir := t.TempDir()
		for _, badURL := range []string{
			internalSrv.URL + "/secret.m3u8",
			"file:///etc/passwd",
			"http://169.254.169.254/latest/meta-data/",
			"http://[::1]:18080/api/v1/config",
			"http://10.0.0.1/admin",
			"http://localhost:18080/api/v1/config",
			"http://metadata.goog/computeMetadata/v1/",
			"https://evil.example/track.m4a",
			"http://[::ffff:127.0.0.1]/secret",
			"http://[2002:7f00:0001::1]/secret",
			"http://aod.itunes.apple.com:/master.m3u8",
			"http://user:pass@aod.itunes.apple.com/master.m3u8",
		} {
			if _, err := downloadText(t.Context(), hc, badURL); !errors.Is(err, ErrUnsafeMediaURL) || !isNonRetryableError(err) {
				t.Errorf("downloadText(%q) err = %v, want non-retryable ErrUnsafeMediaURL", badURL, err)
			}
			if _, err := downloadBytes(t.Context(), hc, badURL, nil); !errors.Is(err, ErrUnsafeMediaURL) || !isNonRetryableError(err) {
				t.Errorf("downloadBytes(%q) err = %v, want non-retryable ErrUnsafeMediaURL", badURL, err)
			}
			if _, err := downloadToFile(t.Context(), hc, badURL, dir, "owner-ssrf", "item-ssrf", nil); !errors.Is(err, ErrUnsafeMediaURL) || !isNonRetryableError(err) {
				t.Errorf("downloadToFile(%q) err = %v, want non-retryable ErrUnsafeMediaURL", badURL, err)
			}
		}
		if internalHits.Load() != 0 {
			t.Fatalf("internal loopback server was hit %d time(s), want 0", internalHits.Load())
		}
	})

	t.Run("302 redirects to loopback private or non-http URLs are rejected before dialing", func(t *testing.T) {
		t.Parallel()
		for _, target := range []string{
			internalSrv.URL + "/redirect-secret",
			"http://169.254.169.254/latest/meta-data/",
			"file:///etc/passwd",
		} {
			redirectSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, target, http.StatusFound)
			}))
			t.Cleanup(redirectSrv.Close)

			if _, err := downloadText(t.Context(), redirectSrv.Client(), redirectSrv.URL+"/start.m3u8"); !errors.Is(err, ErrUnsafeMediaURL) {
				t.Errorf("downloadText redirect to %q err = %v, want ErrUnsafeMediaURL", target, err)
			}
			if _, err := downloadBytes(t.Context(), redirectSrv.Client(), redirectSrv.URL+"/start.m4a", nil); !errors.Is(err, ErrUnsafeMediaURL) {
				t.Errorf("downloadBytes redirect to %q err = %v, want ErrUnsafeMediaURL", target, err)
			}
		}
		if internalHits.Load() != 0 {
			t.Fatalf("internal loopback server was hit %d time(s) via redirect, want 0", internalHits.Load())
		}
	})

	t.Run("newHTTPClient CheckRedirect allows Apple CDN redirects and blocks unsafe pivots", func(t *testing.T) {
		t.Parallel()
		hc := newHTTPClient()
		makeReq := func(raw string) *http.Request {
			req, err := http.NewRequest(http.MethodGet, raw, nil)
			if err != nil {
				t.Fatalf("NewRequest(%q): %v", raw, err)
			}
			return req
		}

		// Valid Apple CDN redirects pass and strip sensitive headers across origins.
		for _, tc := range []struct {
			prev string
			next string
		}{
			{"http://aod.itunes.apple.com/track.m4a", "https://aod.itunes.apple.com/track.m4a"},
			{"https://aod.itunes.apple.com/track.m4a", "https://aod-ssl.itunes.apple.com/track.m4a"},
			{"https://mvod.itunes.apple.com/video.m3u8", "https://edge.cdn-apple.com/video.m3u8"},
		} {
			nextReq := makeReq(tc.next)
			nextReq.Header.Set("Authorization", "Bearer secret")
			nextReq.Header.Set("Referer", tc.prev+"?accessKey=secret")
			if err := hc.CheckRedirect(nextReq, []*http.Request{makeReq(tc.prev)}); err != nil {
				t.Errorf("valid Apple CDN redirect %s -> %s rejected: %v", tc.prev, tc.next, err)
			}
			if nextReq.Header.Get("Authorization") != "" || nextReq.Header.Get("Referer") != "" {
				t.Errorf("sensitive headers leaked across %s -> %s: %+v", tc.prev, tc.next, nextReq.Header)
			}
		}

		for _, tc := range []struct {
			name string
			prev string
			next string
			hops int
		}{
			{"downgrade", "https://aod.itunes.apple.com/a", "http://aod.itunes.apple.com/a", 1},
			{"cross_host_non_apple", "https://aod.itunes.apple.com/a", "https://evil.example/b", 1},
			{"loopback", "https://aod.itunes.apple.com/a", "http://127.0.0.1:18080/api/v1/config", 1},
			{"imds", "https://aod.itunes.apple.com/a", "http://169.254.169.254/latest/meta-data/", 1},
			{"file_scheme", "https://aod.itunes.apple.com/a", "file:///etc/passwd", 1},
			{"too_many_hops", "https://aod.itunes.apple.com/a", "https://aod.itunes.apple.com/b", maxMediaRedirects},
		} {
			via := make([]*http.Request, tc.hops)
			for i := range via {
				via[i] = makeReq(tc.prev)
			}
			if err := hc.CheckRedirect(makeReq(tc.next), via); !errors.Is(err, ErrUnsafeMediaURL) {
				t.Errorf("%s: err = %v, want ErrUnsafeMediaURL", tc.name, err)
			}
		}
	})
}

func TestMediaTransportAllowsLocalPinnedCDNIPAndLoopbackWrapperContext(t *testing.T) {
	t.Parallel()

	t.Run("Apple CDN host dials cleanly through pinned loopback IP without dial-time SSRF rejection", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("#EXTM3U\n# host=" + r.Host + "\n"))
		}))
		defer srv.Close()

		_, port, err := net.SplitHostPort(srv.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		hc := newHTTPClientFor(4, func() string { return "127.0.0.1" })
		body, err := downloadText(t.Context(), hc, "http://aod.itunes.apple.com:"+port+"/master.m3u8")
		if err != nil || !strings.Contains(body, "aod.itunes.apple.com") {
			t.Fatalf("downloadText via pinned loopback IP = (%q, %v), want Apple host response", body, err)
		}
	})

	t.Run("loopback wrapper context permits explicit loopback URLs while still rejecting non-Apple and private hosts", func(t *testing.T) {
		t.Parallel()
		localSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("#EXTM3U\n# local\n"))
		}))
		defer localSrv.Close()

		hc := newHTTPClient()
		loopCtx := withAllowLoopbackMedia(t.Context())
		body, err := downloadText(loopCtx, hc, localSrv.URL+"/master.m3u8")
		if err != nil || !strings.Contains(body, "# local") {
			t.Fatalf("loopback downloadText = (%q, %v), want # local", body, err)
		}
		for _, bad := range []string{
			"https://evil.example/master.m3u8",
			"http://169.254.169.254/latest/meta-data/",
			"http://10.0.0.1/secret.m4a",
			"http://127.0.0.2/secret.m4a",
			"file:///etc/passwd",
		} {
			if _, err := downloadText(loopCtx, hc, bad); !errors.Is(err, ErrUnsafeMediaURL) {
				t.Errorf("loopback downloadText(%q) err = %v, want ErrUnsafeMediaURL", bad, err)
			}
		}
	})
}

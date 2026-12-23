//go:build !js

package listening

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SyngUp/amcore-hiro-go/activity"
	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
	"github.com/SyngUp/amcore-hiro-go/playback"

	"amdl/apps/desktop/internal/playerstate"
	"amdl/internal/client"
	"amdl/internal/playerrpc"
)

func TestRemoteSessionResolvesDirectOnly(t *testing.T) {
	t.Parallel()
	var (
		directHits atomic.Int32
		proxyHits  atomic.Int32
	)

	// Mock Apple CDN serving a minimal fMP4 init box (loudness probe hits direct CDN).
	cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		directHits.Add(1)
		w.Header().Set("Content-Type", "audio/mp4")
		w.Header().Set("CDN-Server", "KSFTF")
		w.Header().Set("X-Cache", "HIT KS-CLOUD")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write([]byte("ftypisom"))
	}))
	defer cdn.Close()

	// Mock remote amdl serve stateless control plane.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != playerrpc.Path {
			proxyHits.Add(1)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var req playerrpc.Request[playerrpc.ResolveRequest]
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Method != "resolve" ||
			req.Params.SongID != "1542953977" || req.Params.Account != "jp-acct" || req.Params.Storefront != "jp" ||
			req.Params.Level != "hires" || !req.Params.Ahead {
			t.Errorf("unexpected resolve request: %+v, err=%v", req, err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(playerrpc.Reply[playerrpc.ResolveResult]{
			Method: req.Method, Result: playerrpc.ResolveResult{
				ContentType: "audio/mp4",
				Codec:       "alac",
				BitDepth:    24,
				SampleRate:  96000,
				DurationMS:  252000,
				Quality:     "hires",
				MediaURL:    cdn.URL + "/track.m4a",
				InitRange:   &playerrpc.ByteRange{Offset: 0, Length: 8},
			},
		})
	}))
	defer srv.Close()

	c, err := client.NewWith(srv.URL, srv.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}
	var logBuf bytes.Buffer
	rb := &remoteBinding{
		ctx:        t.Context(),
		player:     c.Player(),
		directHTTP: cdn.Client(),
		log:        slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug})),
	}
	target := normalizeTarget("jp-acct", "JP")
	session := &boundSession{
		ctx: rb.ctx, allowed: map[string]bool{"1542953977": true},
		resolve: func(ctx context.Context, req playback.Request, refresh bool) (*playback.Stream, error) {
			return rb.resolve(ctx, target, req, refresh)
		},
	}
	st, err := session.Resolve(t.Context(), playback.Request{ID: "1542953977", Quality: "hires", Ahead: true})
	if err != nil {
		t.Fatal(err)
	}
	if st.URL != "" || st.Open == nil {
		t.Fatal("remote player must not publish a URL")
	}
	if st.Type != "m4a" || st.Codec != "alac" || st.SampleRate != 96000 || st.BitDepth != 24 || st.Quality != "hires" {
		t.Fatalf("unexpected playback.Stream: %+v", st)
	}
	if directHits.Load() == 0 {
		t.Fatal("expected loudness probe to hit Apple CDN directly")
	}
	if proxyHits.Load() != 0 {
		t.Fatalf("expected 0 extra server hits, got %d", proxyHits.Load())
	}
	logged := logBuf.String()
	for _, want := range []string{"player resolve", "resolve_ms=", "probe_ms=", "cdn_server=KSFTF", "cache=hit", "sample_rate=96000", "bit_depth=24"} {
		if !strings.Contains(logged, want) {
			t.Errorf("missing %q in resolve telemetry log: %s", want, logged)
		}
	}
	for _, private := range []string{"1542953977", "track.m4a", cdn.URL} {
		if strings.Contains(logged, private) {
			t.Fatalf("leaked private value %q in resolve telemetry log: %s", private, logged)
		}
	}
}

func TestRemoteMediaReusesProbeOnlyForSingleFileIndex(t *testing.T) {
	t.Parallel()
	cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") != "bytes=0-7" {
			t.Errorf("unexpected request: %s", r.Header.Get("Range"))
		}
		w.Header().Set("Content-Range", "bytes 0-7/88")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = io.WriteString(w, "ftypisom")
	}))
	defer cdn.Close()
	rb := &remoteBinding{directHTTP: cdn.Client()}
	res := playerrpc.ResolveResult{MediaURL: cdn.URL, InitRange: &playerrpc.ByteRange{Length: 8},
		Segments: []playerrpc.Segment{{Offset: 8, Length: 40, DurationSeconds: 14.933333, DurationMS: 14933}, {Offset: 48, Length: 40, DurationMS: 15000}}}
	media := rb.probeDirectMedia(t.Context(), res)
	if len(media.Segments) != 2 || media.Segments[0].Duration != 14.933333 || media.Segments[1].Duration != 15 || string(media.Init.Data) != "ftypisom" {
		t.Fatal("lost full-precision or legacy timing, or the reusable init")
	}
	res.Segments[1].URI = cdn.URL + "/other"
	media = rb.probeDirectMedia(t.Context(), res)
	if len(media.Segments) != 0 || len(media.Init.Data) == 0 {
		t.Fatal("multi-file probe must retain only Sound Check data")
	}
}

func TestRemoteActivityForwardsContainerInOrderAndDrainsOnExit(t *testing.T) {
	t.Parallel()
	var (
		mu     sync.Mutex
		posted []playerrpc.ActivityEvent
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req playerrpc.Request[playerrpc.ActivityEvent]
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || r.Method != http.MethodPost ||
			r.URL.Path != playerrpc.Path || req.Method != "recordActivity" {
			t.Errorf("unexpected history request: %s %s, err=%v", r.URL.Path, req.Method, err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		posted = append(posted, req.Params)
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(playerrpc.Reply[struct{}]{Method: req.Method})
	}))
	defer srv.Close()

	c, err := client.NewWith(srv.URL, srv.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}
	var l Library
	detach := l.AttachRemote(c)
	defer detach()
	l.SetListeningHistory(true)

	l.mu.Lock()
	rb := l.remote
	l.mu.Unlock()

	// Orphan seek before any start is ignored.
	l.recordRemoteActivity(rb, playerstate.Activity{Kind: "seek", ID: "123", From: time.Second, Position: 5 * time.Second})
	l.recordRemoteActivity(rb, playerstate.Activity{
		Kind: "start", ID: "123", Account: "jp-acct", Storefront: "jp", Duration: time.Minute,
		Origin: Origin{Kind: OriginAlbum, ID: "1858184006"},
	})
	l.recordRemoteActivity(rb, playerstate.Activity{
		Kind: "seek", ID: "123", From: time.Second, Position: 5 * time.Second, Duration: time.Minute,
		Origin: Origin{Kind: OriginAlbum, ID: "1858184006"},
	})
	playerDone := make(chan struct{})
	go func() {
		defer close(playerDone)
		l.recordRemoteActivity(rb, playerstate.Activity{
			Kind: "end", ID: "123", Position: 10 * time.Second, Duration: time.Minute, Reason: activity.EndExited,
		})
	}()
	l.FinishHistory(t.Context(), playerDone)

	mu.Lock()
	defer mu.Unlock()
	if len(posted) != 3 {
		t.Fatalf("posted %d events, want 3: %+v", len(posted), posted)
	}
	if posted[0].Kind != "start" || posted[1].Kind != "seek" || posted[2].Kind != "end" {
		t.Fatalf("unexpected remote activity order: %+v", posted)
	}
	wantC := playerrpc.ActivityContainer{Kind: "album", ID: "1858184006"}
	if posted[0].Container == nil || *posted[0].Container != wantC || posted[0].Account != "jp-acct" || posted[0].Storefront != "jp" {
		t.Fatalf("start payload = %+v, want container %+v account=jp-acct storefront=jp", posted[0], wantC)
	}
	if posted[1].Container != nil || posted[2].Container != nil {
		t.Fatalf("non-start events should omit container: %+v", posted)
	}
}

func TestRemoteOptOutCancelsInFlightAndRevokesSeparately(t *testing.T) {
	t.Parallel()
	started, canceled, revoked := make(chan struct{}), make(chan struct{}), make(chan struct{})
	abort := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var call playerrpc.Request[playerrpc.ActivityEvent]
		if err := json.NewDecoder(r.Body).Decode(&call); err != nil {
			t.Error(err)
			return
		}
		switch call.Method {
		case "recordActivity":
			if call.Params.Kind != "start" {
				t.Errorf("queued %s escaped opt-out", call.Params.Kind)
				return
			}
			close(started)
			select {
			case <-r.Context().Done():
				close(canceled)
			case <-abort:
			}
		case "revokeActivity":
			_ = json.NewEncoder(w).Encode(playerrpc.Reply[struct{}]{Method: call.Method})
			close(revoked)
		default:
			t.Errorf("unexpected method %q", call.Method)
		}
	}))
	defer srv.Close()
	defer close(abort)
	c, err := client.New(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	var lib Library
	detach := lib.AttachRemote(c)
	defer detach()
	lib.SetListeningHistory(true)
	rb := lib.remote
	lib.recordRemoteActivity(rb, playerstate.Activity{Kind: "start", ID: "123"})
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("history RPC did not start")
	}
	lib.recordRemoteActivity(rb, playerstate.Activity{Kind: "seek", ID: "123"})
	lib.SetListeningHistory(false)
	for name, done := range map[string]chan struct{}{"cancel": canceled, "revoke": revoked} {
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for %s", name)
		}
	}
}

func TestRemoteResolveForbiddenMapsToAccountFailure(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":"no active account"}`))
	}))
	defer srv.Close()

	c, err := client.New(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	rb := &remoteBinding{ctx: t.Context(), player: c.Player(), directHTTP: srv.Client()}
	_, err = rb.resolve(t.Context(), normalizeTarget("", "jp"), playback.Request{ID: "123456"}, false)
	if got := playbackFailure(err); got != "account" {
		t.Fatalf("playbackFailure(403) = %q, want account (err=%v)", got, err)
	}
}

func TestRemoteResolveMapsTransientErrorsAsRetryable(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		status    int
		body      string
		wantCode  string
		retryable bool
	}{
		{"503 network", http.StatusServiceUnavailable, `{"error":{"code":"upstream_error","message":"network"}}`, "network", true},
		{"502 gateway", http.StatusBadGateway, `{"error":{"code":"upstream_error","message":"play"}}`, "network", true},
		{"504 timeout", http.StatusGatewayTimeout, `{"error":{"code":"upstream_timeout","message":"timeout"}}`, "timeout", true},
		{"429 rateLimited", http.StatusTooManyRequests, `{"error":{"code":"upstream_rate_limited","message":"rateLimited"}}`, "rateLimited", true},
		{"503 auth failed not retried", http.StatusServiceUnavailable, `{"error":{"code":"authentication_failed","message":"account"}}`, "internal", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			c, err := client.New(srv.URL)
			if err != nil {
				t.Fatal(err)
			}
			rb := &remoteBinding{ctx: t.Context(), player: c.Player(), directHTTP: srv.Client()}
			_, err = rb.resolve(t.Context(), normalizeTarget("", "jp"), playback.Request{ID: "123456"}, false)
			diag := playback.Diagnose(err)
			if diag.Code != tc.wantCode || diag.Retryable != tc.retryable {
				t.Fatalf("Diagnose(%v) = {Code:%q Retryable:%v}, want {Code:%q Retryable:%v}",
					err, diag.Code, diag.Retryable, tc.wantCode, tc.retryable)
			}
		})
	}
}

type noopSampleDecrypter struct{ err error }

func (d noopSampleDecrypter) DecryptSample([]byte, ammp4.SampleEncryption) error { return d.err }

func TestTurnYielderAndYieldingDecrypter(t *testing.T) {
	t.Parallel()
	var yields atomic.Int32
	y := newTurnYielder(t.Context(), 5*time.Millisecond, func(context.Context) {
		yields.Add(1)
	})
	dec := yieldingDecrypter{inner: noopSampleDecrypter{}, yielder: y}

	// Within budget: no yield.
	if err := dec.DecryptSample(nil, ammp4.SampleEncryption{}); err != nil {
		t.Fatal(err)
	}
	if yields.Load() != 0 {
		t.Fatalf("yielded prematurely: %d", yields.Load())
	}

	// Once budget elapses: yields exactly once and resets timer.
	y.mu.Lock()
	y.last = time.Now().Add(-10 * time.Millisecond)
	y.mu.Unlock()
	if err := dec.DecryptSample(nil, ammp4.SampleEncryption{}); err != nil {
		t.Fatal(err)
	}
	if err := dec.DecryptSample(nil, ammp4.SampleEncryption{}); err != nil {
		t.Fatal(err)
	}
	if yields.Load() != 1 {
		t.Fatalf("yields = %d, want 1", yields.Load())
	}

	// Decryption errors skip yielding.
	y.mu.Lock()
	y.last = time.Now().Add(-10 * time.Millisecond)
	y.mu.Unlock()
	errDec := yieldingDecrypter{inner: noopSampleDecrypter{err: io.ErrUnexpectedEOF}, yielder: y}
	if err := errDec.DecryptSample(nil, ammp4.SampleEncryption{}); err != io.ErrUnexpectedEOF {
		t.Fatalf("err = %v, want io.ErrUnexpectedEOF", err)
	}
	if yields.Load() != 1 {
		t.Fatalf("yielded on error: %d", yields.Load())
	}
}

func TestResolveDurationSecondsPrecisionFallback(t *testing.T) {
	t.Parallel()
	// Exact DurationSeconds wins over rounded DurationMS (e.g. 253.10667s vs 253107ms).
	if got := resolveDurationSeconds(playerrpc.ResolveResult{
		DurationMS:      253107,
		DurationSeconds: 253.10667,
	}); got != 253.10667 {
		t.Fatalf("exact DurationSeconds = %v, want 253.10667", got)
	}
	// Legacy server without ResolveResult.DurationSeconds falls back to Segment.DurationSeconds sum.
	if got := resolveDurationSeconds(playerrpc.ResolveResult{
		DurationMS: 30001,
		Segments: []playerrpc.Segment{
			{DurationMS: 15000, DurationSeconds: 15.00267},
			{DurationMS: 15001, DurationSeconds: 15.00266},
		},
	}); got < 30.00532 || got > 30.00534 {
		t.Fatalf("segment sum fallback = %v, want ~30.00533", got)
	}
	// Fallback to DurationMS when no sub-millisecond timing is present.
	if got := resolveDurationSeconds(playerrpc.ResolveResult{DurationMS: 252000}); got != 252.0 {
		t.Fatalf("DurationMS fallback = %v, want 252.0", got)
	}
}

package media

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"amdl/internal/config"
	"github.com/SyngUp/amcore-hiro-go/cdnhttp"
)

type testMediaSelector struct {
	selected       atomic.Value
	opened, closed atomic.Int32
	onPlaylistErr  func(error)
}

func (s *testMediaSelector) CurrentMediaCDNRoute() string { return s.selected.Load().(string) }
func (s *testMediaSelector) BeginMediaCDNPlaylist() (string, func(error)) {
	return s.CurrentMediaCDNRoute(), func(err error) {
		if err != nil && s.onPlaylistErr != nil {
			s.onPlaylistErr(err)
		}
	}
}
func (s *testMediaSelector) BeginMediaCDNTransfer() (string, func(cdnhttp.DownloadResult, error)) {
	s.opened.Add(1)
	return s.CurrentMediaCDNRoute(), func(cdnhttp.DownloadResult, error) { s.closed.Add(1) }
}

func TestMediaRouteStaysWithTransferAcrossJobs(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	cfg.Download.MaxParallelDownloads = 1
	d := NewDownloaderFrom(config.NewStore(cfg), nil, nil, nil, nil)
	const mediaURL = "https://aod.itunes.apple.com/music.m4a"
	var routes testMediaSelector
	routes.selected.Store("192.0.2.1")
	d.SetMediaCDNSelector(&routes)
	job := d.withConfig(cfg)
	if c, finish := job.beginMediaTransfer("https://example.test/cover.jpg"); c != d.http || finish != nil {
		t.Fatal("non-media host picked up the audio override")
	}
	first, finishFirst := job.beginMediaTransfer(mediaURL)
	second, finishSecond := d.withConfig(cfg).beginMediaTransfer(mediaURL)
	if second != first || job.audioPlaylistClient() != first {
		t.Fatal("concurrent jobs did not share the route's keep-alive pool")
	}
	routes.selected.Store("")
	dns, finishDNS := job.beginMediaTransfer(mediaURL)
	pin := func(c *http.Client) string { return c.Transport.(*mediaTransport).cdnIP() }
	if pin(first) != "192.0.2.1" || pin(dns) != "" || job.audioPlaylistClient() != dns {
		t.Fatal("removing the pin changed an existing transfer or left a stale route")
	}
	var wg sync.WaitGroup
	for i := range 32 {
		wg.Go(func() {
			if i%2 == 0 {
				routes.selected.Store("192.0.2.2")
			} else {
				routes.selected.Store("")
			}
			c, done := job.beginMediaTransfer(mediaURL)
			if pin(c) == "192.0.2.1" || pin(first) != "192.0.2.1" || pin(dns) != "" {
				t.Error("route leaked between transfers")
			}
			done(cdnhttp.DownloadResult{}, context.Canceled)
		})
	}
	wg.Wait()
	finishFirst(cdnhttp.DownloadResult{}, nil)
	finishDNS(cdnhttp.DownloadResult{}, nil)
	finishSecond(cdnhttp.DownloadResult{}, context.Canceled)
	if routes.opened.Load() != 35 || routes.closed.Load() != routes.opened.Load() {
		t.Fatalf("leases opened %d, released %d", routes.opened.Load(), routes.closed.Load())
	}
}

func TestMediaPlaylistTransportFailureFallsBack(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	cfg.Download.MaxParallelDownloads = 1
	d := NewDownloaderFrom(config.NewStore(cfg), nil, nil, nil, nil)
	const playlistURL = "https://aod.itunes.apple.com/master.m3u8"
	var routes testMediaSelector
	routes.selected.Store("192.0.2.1")
	var failures int
	routes.onPlaylistErr = func(err error) {
		if errors.Is(err, io.ErrUnexpectedEOF) {
			failures++
			if failures >= 2 {
				routes.selected.Store("")
			}
		}
	}
	d.SetMediaCDNSelector(&routes)
	job := d.withConfig(cfg)
	// Replace the active pinned route client with a failing transport; once the
	// override drops back to "", swap in a working transport for the fallback.
	badClient := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, io.ErrUnexpectedEOF
	})}
	goodClient := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{},
			Body:       io.NopCloser(strings.NewReader("#EXTM3U\n")),
		}, nil
	})}
	job.routes.mu.Lock()
	job.routes.value = "192.0.2.1"
	job.routes.client = badClient
	job.routes.mu.Unlock()

	if _, err := job.fetchAudioPlaylistText(t.Context(), playlistURL); err == nil {
		t.Fatal("first failing attempt should return error")
	}
	if failures != 1 || routes.CurrentMediaCDNRoute() != "192.0.2.1" {
		t.Fatalf("unexpected state after first failure: failures=%d route=%q", failures, routes.CurrentMediaCDNRoute())
	}
	routes.onPlaylistErr = func(err error) {
		if errors.Is(err, io.ErrUnexpectedEOF) {
			failures++
			if failures >= 2 {
				routes.selected.Store("")
				job.routes.mu.Lock()
				job.routes.value = ""
				job.routes.client = goodClient
				job.routes.mu.Unlock()
			}
		}
	}
	got, err := job.fetchAudioPlaylistText(t.Context(), playlistURL)
	if err != nil || got != "#EXTM3U\n" {
		t.Fatalf("second attempt did not fall back to saved route: got=%q err=%v", got, err)
	}
}

func TestPlaybackFollowsLiveRouteWithoutStartingTransfer(t *testing.T) {
	t.Parallel()
	d := NewDownloaderFrom(config.NewStore(config.Default()), nil, nil, nil, nil)
	var routes testMediaSelector
	routes.selected.Store("192.0.2.1")
	d.SetMediaCDNSelector(&routes)
	edge := d.NewPlaybackTransport()
	defer edge.CloseIdleConnections()
	const host = "aod.itunes.apple.com"
	edge.MarkBadIP(host, "192.0.2.1")
	if !edge.IsBadIP(host, "192.0.2.1") {
		t.Fatal("missing initial edge state")
	}
	// A cancelled request refreshes the route without contacting the host.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+host+"/music.m4a", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, pin := range []string{"192.0.2.1", "192.0.2.2"} {
		routes.selected.Store(pin)
		if _, err := edge.RoundTrip(req.Clone(ctx)); !errors.Is(err, context.Canceled) {
			t.Fatalf("unexpected request: %v", err)
		}
		if edge.IsBadIP(host, "192.0.2.1") != (pin == "192.0.2.1") {
			t.Fatal("a route change did not retire old connection state")
		}
	}
	if routes.opened.Load() != 0 {
		t.Fatal("playback counted as a download")
	}
}

func TestPlaybackHTTPClientEnforcesDownloadRedirectPolicy(t *testing.T) {
	t.Parallel()
	d := NewDownloaderFrom(config.NewStore(config.Default()), nil, nil, nil, nil)
	var routes testMediaSelector
	routes.selected.Store("192.0.2.1")
	d.SetMediaCDNSelector(&routes)

	hc := d.NewPlaybackHTTPClient(0)
	if hc == nil || hc.CheckRedirect == nil {
		t.Fatalf("NewPlaybackHTTPClient returned %+v without CheckRedirect", hc)
	}
	makeReq := func(raw string) *http.Request {
		req, err := http.NewRequest(http.MethodGet, raw, nil)
		if err != nil {
			t.Fatalf("NewRequest(%q): %v", raw, err)
		}
		return req
	}

	nextApple := makeReq("https://aod-ssl.itunes.apple.com/track.m4a")
	nextApple.Header.Set("Authorization", "Bearer secret")
	nextApple.Header.Set("Media-User-Token", "secret-mut")
	if err := hc.CheckRedirect(nextApple, []*http.Request{makeReq("https://aod.itunes.apple.com/track.m4a")}); err != nil {
		t.Fatalf("valid Apple CDN redirect blocked: %v", err)
	}
	if nextApple.Header.Get("Authorization") != "" || nextApple.Header.Get("Media-User-Token") != "" {
		t.Fatalf("sensitive headers survived Apple CDN cross-host redirect: %+v", nextApple.Header)
	}

	for _, target := range []string{
		"http://127.0.0.1:18080/api/v1/config",
		"http://169.254.169.254/latest/meta-data/",
		"file:///etc/passwd",
		"http://aod.itunes.apple.com/downgrade.m4a",
		"https://evil.example/track.m4a",
	} {
		err := hc.CheckRedirect(makeReq(target), []*http.Request{makeReq("https://aod.itunes.apple.com/track.m4a")})
		if !errors.Is(err, ErrUnsafeMediaURL) {
			t.Errorf("redirect to %q err = %v, want ErrUnsafeMediaURL", target, err)
		}
	}
}

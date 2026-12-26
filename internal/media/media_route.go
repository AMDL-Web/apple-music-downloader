package media

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/SyngUp/amcore-hiro-go/cdnhttp"
)

// MediaCDNSelector supplies a read-only choice for playlists and tracks
// completed audio transfers across all jobs.
type MediaCDNSelector interface {
	CurrentMediaCDNRoute() string
	BeginMediaCDNPlaylist() (string, func(error))
	BeginMediaCDNTransfer() (string, func(cdnhttp.DownloadResult, error))
}

// A transport reads PinnedIPs on every dial. Pin it to one immutable value
// per transfer so a route change between two ranges cannot split the track.
// Only the latest client is cached. Retired clients drain with their users.
type mediaRoutes struct {
	selector MediaCDNSelector
	mu       sync.Mutex
	value    string
	client   *http.Client
}

// SetMediaCDNSelector connects the server's live audio route selector before
// any jobs start. All job-scoped clones share the same connection pool.
func (d *Downloader) SetMediaCDNSelector(selector MediaCDNSelector) {
	d.routes = &mediaRoutes{selector: selector}
}

// NewPlaybackTransport follows the same live route as downloads. A session
// outlives individual transfers, so read the selection on each request.
// Reading it neither starts a speed test nor counts a download.
func (d *Downloader) NewPlaybackTransport() *cdnhttp.EdgeTransport {
	if d.routes == nil || d.routes.selector == nil {
		return nil // let the SDK use its normal transport
	}
	return newGuardedMediaTransport(d.cfg.Download.MaxParallelDownloads, d.routes.selector.CurrentMediaCDNRoute).edge
}

// CheckPlaybackRedirect returns the same HTTP redirect policy enforced by
// download clients (max hops, no HTTPS->HTTP downgrades, same-origin or Apple
// CDN cross-host only, and cross-origin sensitive header stripping).
func CheckPlaybackRedirect(requireAppleHost bool) func(req *http.Request, via []*http.Request) error {
	return checkMediaRedirect(requireAppleHost)
}

// NewPlaybackHTTPClient builds a bounded playback *http.Client that enforces
// both the live guarded media transport and the download redirect policy.
func (d *Downloader) NewPlaybackHTTPClient(timeout time.Duration) *http.Client {
	if timeout <= 0 {
		timeout = playlistRequestTimeout
	}
	var cdnIP func() string
	if d.routes != nil && d.routes.selector != nil {
		cdnIP = d.routes.selector.CurrentMediaCDNRoute
	}
	return &http.Client{
		Timeout:       timeout,
		Transport:     newGuardedMediaTransport(d.cfg.Download.MaxParallelDownloads, cdnIP),
		CheckRedirect: checkMediaRedirect(true),
	}
}

// NewDefaultPlaybackHTTPClient returns a bounded playback *http.Client using
// the guarded media transport and download redirect policy.
func NewDefaultPlaybackHTTPClient(timeout time.Duration) *http.Client {
	if timeout <= 0 {
		timeout = playlistRequestTimeout
	}
	return &http.Client{
		Timeout:       timeout,
		Transport:     newGuardedMediaTransport(16, nil),
		CheckRedirect: checkMediaRedirect(true),
	}
}

type loopbackRemoteURLProvider interface {
	AllowsLoopbackRemoteURLs() bool
}

func (d *Downloader) allowsLoopbackMediaURLs() bool {
	if d == nil {
		return false
	}
	if p, ok := d.wrapper.(loopbackRemoteURLProvider); ok && p.AllowsLoopbackRemoteURLs() {
		return true
	}
	if p, ok := d.drmLive.(loopbackRemoteURLProvider); ok && p.AllowsLoopbackRemoteURLs() {
		return true
	}
	return false
}

func (d *Downloader) mediaURLContext(ctx context.Context) context.Context {
	if d.allowsLoopbackMediaURLs() {
		return withAllowLoopbackMedia(ctx)
	}
	return ctx
}

func (d *Downloader) audioPlaylistClient() *http.Client {
	if d.routes == nil || d.cfg.Simulate.Enabled {
		return d.http
	}
	return d.routes.clientFor(d.routes.selector.CurrentMediaCDNRoute(), d.cfg.Download.MaxParallelDownloads)
}

func (d *Downloader) fetchAudioPlaylistText(ctx context.Context, rawURL string) (string, error) {
	ctx = d.mediaURLContext(ctx)
	if err := validateMediaURLForClientWithLoopback(rawURL, d.http, d.allowsLoopbackMediaURLs()); err != nil {
		return "", err
	}
	if d.routes == nil || d.cfg.Simulate.Enabled {
		return downloadText(ctx, d.http, rawURL, d.requestGate)
	}
	u, err := url.Parse(rawURL)
	if err != nil || !isAppleMediaCDNHost(u.Hostname()) {
		return downloadText(ctx, d.http, rawURL, d.requestGate)
	}
	value, finish := d.routes.selector.BeginMediaCDNPlaylist()
	client := d.routes.clientFor(value, d.cfg.Download.MaxParallelDownloads)
	text, err := downloadText(ctx, client, rawURL, d.requestGate)
	if err == nil || ctx.Err() != nil {
		finish(nil)
		return text, err
	}
	if errors.Is(err, ErrUnsafeMediaURL) {
		finish(nil)
		return "", err
	}
	finish(err)
	if next := d.routes.selector.CurrentMediaCDNRoute(); next != value {
		fallback := d.routes.clientFor(next, d.cfg.Download.MaxParallelDownloads)
		return downloadText(ctx, fallback, rawURL, d.requestGate)
	}
	return "", err
}

func (d *Downloader) beginMediaTransfer(uri string) (*http.Client, func(cdnhttp.DownloadResult, error)) {
	pool := d.routes
	if pool == nil {
		return d.http, nil
	}
	u, err := url.Parse(uri)
	if err != nil || !isAppleMediaCDNHost(u.Hostname()) {
		return d.http, nil
	}
	value, finish := pool.selector.BeginMediaCDNTransfer()
	client := pool.clientFor(value, d.cfg.Download.MaxParallelDownloads)
	return client, func(res cdnhttp.DownloadResult, err error) {
		finish(res, err)
		pool.mu.Lock()
		retired := pool.client != client
		pool.mu.Unlock()
		if retired {
			client.CloseIdleConnections()
		}
	}
}

func (pool *mediaRoutes) clientFor(value string, maxParallel int) *http.Client {
	pool.mu.Lock()
	defer pool.mu.Unlock()
	if pool.client == nil || pool.value != value {
		if pool.client != nil {
			pool.client.CloseIdleConnections()
		}
		pool.value = value
		pool.client = newHTTPClientFor(maxParallel, func() string { return value })
	}
	return pool.client
}

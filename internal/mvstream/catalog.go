package mvstream

import (
	"context"
	"net/http"
	"sync"

	"github.com/SyngUp/amcore-hiro-go/ampapi"
	"github.com/SyngUp/amcore-hiro-go/hls"
)

// LiveProvider supplies foreground-bound MV manifest and license calls so
// interactive video playback stays pinned to a single PlaybackBinding instead
// of borrowing the downloader's batch account routing pool.
type LiveProvider interface {
	HasReadyAccount() bool
	WebPlaybackMusicVideo(ctx context.Context, adamID string) (ampapi.WebPlaybackVideo, error)
	AcquireDRMLicense(ctx context.Context, adamID, keySystem, keyURI string, challenge []byte) ([]byte, error)
	HTTPClient() *http.Client
}

type liveProviderContextKey struct{}

// WithLiveProvider attaches a foreground-bound LiveProvider to ctx.
func WithLiveProvider(ctx context.Context, p LiveProvider) context.Context {
	if p == nil {
		return ctx
	}
	return context.WithValue(ctx, liveProviderContextKey{}, p)
}

// LiveProviderFromContext returns the foreground-bound LiveProvider attached
// via WithLiveProvider, or nil when none is present.
func LiveProviderFromContext(ctx context.Context) LiveProvider {
	if ctx == nil {
		return nil
	}
	p, _ := ctx.Value(liveProviderContextKey{}).(LiveProvider)
	return p
}

type httpClientContextKey struct{}

// WithHTTPClient attaches a dedicated foreground HTTP client to ctx so
// interactive video manifest fetches bypass batch downloader queues/routes.
func WithHTTPClient(ctx context.Context, hc *http.Client) context.Context {
	if hc == nil {
		return ctx
	}
	return context.WithValue(ctx, httpClientContextKey{}, hc)
}

// HTTPClientFromContext returns the dedicated foreground HTTP client attached
// via WithHTTPClient, or nil when none is present.
func HTTPClientFromContext(ctx context.Context) *http.Client {
	if ctx == nil {
		return nil
	}
	hc, _ := ctx.Value(httpClientContextKey{}).(*http.Client)
	return hc
}

// MasterData holds the parsed HLS master playlist alongside its public Apple
// license server and FairPlay certificate URLs from webPlayback.
type MasterData struct {
	Playlist     *hls.MasterPlaylist
	KeyServerURL string
	KeyCertURL   string
}

// Catalog belongs to one playback selection, not the HTTP client. Only
// immutable manifests are shared. Never store a device, key or media here.
type Catalog struct {
	Master Manifest[MasterData]
	Audio  Manifest[hls.EncryptedMediaPlaylist]
}

// Invalidate clears cached master and audio playlists so the next resolution
// fetches fresh signed URLs from Apple.
func (c *Catalog) Invalidate() {
	if c == nil {
		return
	}
	c.Master.Invalidate()
	c.Audio.Invalidate()
}

type catalogContextKey struct{}

// WithCatalog attaches an in-process manifest catalog to ctx for a single
// video playback selection.
func WithCatalog(ctx context.Context, c *Catalog) context.Context {
	if c == nil {
		return ctx
	}
	return context.WithValue(ctx, catalogContextKey{}, c)
}

// CatalogFromContext returns the in-process manifest catalog attached via
// WithCatalog, or nil when none is present.
func CatalogFromContext(ctx context.Context) *Catalog {
	if ctx == nil {
		return nil
	}
	c, _ := ctx.Value(catalogContextKey{}).(*Catalog)
	return c
}

// Manifest holds one successful result. A canceled leader (for example,
// a superseded quality choice) must not cancel a newer caller.
type Manifest[T any] struct {
	mu    sync.Mutex
	busy  chan struct{}
	id    string
	value T
}

// Invalidate drops any cached manifest value so subsequent callers re-fetch.
func (m *Manifest[T]) Invalidate() {
	if m == nil {
		return
	}
	var zero T
	m.mu.Lock()
	m.id = ""
	m.value = zero
	m.mu.Unlock()
}

func (m *Manifest[T]) Load(ctx context.Context, id string, fetch func() (T, error)) (T, error) {
	var zero T
	for {
		if err := ctx.Err(); err != nil {
			return zero, err
		}
		m.mu.Lock()
		if id != "" && m.id == id {
			v := m.value
			m.mu.Unlock()
			return v, nil
		}
		if done := m.busy; done != nil {
			m.mu.Unlock()
			select {
			case <-ctx.Done():
				return zero, ctx.Err()
			case <-done:
				continue
			}
		}
		m.busy = make(chan struct{})
		m.mu.Unlock()
		v, err := fetch()
		m.mu.Lock()
		if err == nil {
			err = ctx.Err()
		}
		if err == nil {
			m.id, m.value = id, v
		}
		close(m.busy)
		m.busy = nil
		m.mu.Unlock()
		return v, err
	}
}

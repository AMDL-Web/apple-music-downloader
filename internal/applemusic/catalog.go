package applemusic

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"amdl/internal/config"
	"amdl/internal/limits"
	"amdl/internal/usertoken"
	"github.com/SyngUp/amcore-hiro-go/ampapi"
	"github.com/SyngUp/amcore-hiro-go/cdnhttp"
)

const (
	// maxCatalogSongBatchSize bounds multi-id catalog song batch requests so
	// decoded JSON spikes stay modest on 512 MiB NAS hosts while still
	// collapsing per-track HTTP round-trips.
	maxCatalogSongBatchSize = 64

	// stationNextTracksLimit is the limit sent to /v1/me/stations/next-tracks.
	stationNextTracksLimit = 10

	// artistDiscographyViewsParam names Apple Music's five native discography views.
	artistDiscographyViewsParam = "full-albums,singles,live-albums,compilation-albums,appears-on-albums"
)

// CatalogClient reads Apple Music catalog, artwork and library metadata,
// delegating AMP API protocol, token lifecycle, storefront/language caching,
// and library pagination to amcore-hiro-go/ampapi and ampapi/library while
// maintaining amdl's process-wide bounded catalog metadata cache.
type CatalogClient struct {
	cfg         config.CatalogConfig
	http        *http.Client
	api         *ampapi.Client
	artworkEdge *cdnhttp.EdgeTransport
	coverPolicy coverFetchPolicy
	logger      *slog.Logger
	gate        *limits.RequestGate
	// retryDelay is replaceable by same-package tests so 429 behavior can be
	// verified without sleeping through the production fallback delay.
	retryDelay func(http.Header) time.Duration

	// cache deduplicates and bounds process-wide catalog metadata reads
	// (songs, albums, artists, motion artwork, search, ISRC).
	cache *catalogCache
}

// NewCatalogClient builds the client. It does no I/O; run RunTokenRefresher for
// the process lifetime.
func NewCatalogClient(cfg config.CatalogConfig, logger *slog.Logger, opts ...CatalogOption) *CatalogClient {
	if logger == nil {
		logger = slog.Default()
	}
	var options catalogOptions
	for _, opt := range opts {
		if opt != nil {
			opt(&options)
		}
	}
	if options.proxyURL == nil {
		staticProxy := cfg.Proxy
		options.proxyURL = func() string { return staticProxy }
	}
	gate := options.gate
	if gate == nil {
		gate = limits.NewRequestGate(cfg.MaxParallelRequests, config.CatalogRequestsPerSecond, config.CatalogRequestBurst)
	}
	c := &CatalogClient{
		cfg:         cfg,
		http:        newCatalogHTTPClient(cfg.MaxParallelRequests, options.proxyURL),
		artworkEdge: newArtworkEdgeTransport(cfg.MaxParallelRequests, options.proxyURL),
		logger:      logger,
		gate:        gate,
		retryDelay:  defaultRetryDelay,
		cache:       newCatalogCache(),
	}
	c.api = ampapi.NewClient(ampapi.Config{
		HTTPClient: &http.Client{
			Timeout:   c.http.Timeout,
			Transport: &catalogRoundTripper{c: c},
		},
		Logger:                 logger,
		Language:               cfg.Language,
		OmitDefaultLanguage:    true,
		TokenTTL:               cfg.TokenTTL(),
		Gate:                   gate,
		RetryDelay:             func(h http.Header) time.Duration { return c.retryDelay(h) },
		DeveloperTokenProvider: options.devTokenProvider,
	})
	return c
}

// ampapi copies its http.Client to enforce API-only redirects. Keep both
// clients on the same transport, including any host-supplied replacement.
type catalogRoundTripper struct {
	c *CatalogClient
}

func (rt *catalogRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	base := rt.c.http.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	return base.RoundTrip(req)
}

func newCatalogHTTPClient(maxParallel int, proxyURL func() string) *http.Client {
	if maxParallel <= 0 {
		maxParallel = 1
	}
	// Leave the base nil for opaque transports: cdnhttp borrows the host's
	// transport and rejects proxy overrides it cannot enforce.
	var transport *http.Transport
	if base, ok := http.DefaultTransport.(*http.Transport); ok {
		transport = base.Clone()
		transport.MaxIdleConns = max(128, maxParallel*4)
		transport.MaxIdleConnsPerHost = max(32, maxParallel*2)
		transport.IdleConnTimeout = 90 * time.Second
	}
	return &http.Client{
		Timeout:       30 * time.Second,
		Transport:     newCatalogTransport(transport, proxyURL),
		CheckRedirect: ampapi.CheckAppleRedirect,
	}
}

// RequestGate exposes the process-wide Apple small-request gate owned by this
// singleton. Callers fetching Apple manifests must reuse it rather than create
// a per-job limiter.
func (c *CatalogClient) RequestGate() *limits.RequestGate {
	return c.gate
}

// Song reads a catalog song and, when it belongs to an album, enriches it from
// that album (EnrichWithAlbum). A failed album read leaves the song as the song
// resource describes it.
func (c *CatalogClient) Song(ctx context.Context, storefront, id string) (Song, error) {
	song, err := c.SongMetadata(ctx, storefront, id)
	if err != nil {
		return Song{}, err
	}
	if song.AlbumID != "" {
		if album, err := c.Album(ctx, storefront, song.AlbumID); err == nil && len(album.Tracks) > 0 {
			song = EnrichWithAlbum(song, album)
		}
	}
	return song, nil
}

// SongMetadata reads the song resource without following its album
// relationship, served through the process-wide catalog metadata cache.
func (c *CatalogClient) SongMetadata(ctx context.Context, storefront, id string) (Song, error) {
	key := catalogCacheKey{kind: "song", storefront: storefront, language: c.cfg.Language, id: id}
	val, err := c.cache.Do(ctx, key, songCacheTTL, songCacheBytes, func(fetchCtx context.Context) (any, error) {
		song, err := c.api.SongMetadata(fetchCtx, storefront, id)
		if err != nil {
			return Song{}, cleanAMPAPIError(err)
		}
		return song, nil
	})
	if err != nil {
		return Song{}, err
	}
	return cloneSong(val.(Song)), nil
}

// ChartSongs reads the storefront's top songs chart (including extendedAssetUrls)
// so callers such as the media CDN optimizer can pick a live hot track without
// hardcoding catalog IDs.
func (c *CatalogClient) ChartSongs(ctx context.Context, storefront string, limit int) ([]Song, error) {
	if limit <= 0 {
		limit = 10
	}
	var body struct {
		Results struct {
			Songs []struct {
				Data []*ampapi.Resource `json:"data"`
			} `json:"songs"`
		} `json:"results"`
	}
	err := c.api.DoJSON(ctx, ampapi.RequestOptions{
		PathOrURL: "/v1/catalog/" + url.PathEscape(storefront) + "/charts",
		Query: url.Values{
			"types":  {"songs"},
			"limit":  {strconv.Itoa(limit)},
			"extend": {"extendedAssetUrls"},
		},
	}, &body)
	if err != nil {
		return nil, cleanAMPAPIError(err)
	}
	var out []Song
	for _, chart := range body.Results.Songs {
		for _, res := range chart.Data {
			if res != nil {
				out = append(out, mapSearchSong(res))
			}
		}
	}
	return out, nil
}

// SongsBatch reads multiple catalog songs in bounded chunks (64 IDs per
// request), serving already-cached songs from the process-wide catalog cache
// and populating the cache for every returned song. Missing IDs are omitted
// from the returned map so callers can fall back per song when needed.
func (c *CatalogClient) SongsBatch(ctx context.Context, storefront string, ids []string) (map[string]Song, error) {
	unique := dedupeNonEmpty(ids)
	out := make(map[string]Song, len(unique))
	if len(unique) == 0 {
		return out, nil
	}
	missing := make([]string, 0, len(unique))
	for _, id := range unique {
		key := catalogCacheKey{kind: "song", storefront: storefront, language: c.cfg.Language, id: id}
		if cached, ok := c.cache.Get(key); ok {
			out[id] = cloneSong(cached.(Song))
			continue
		}
		missing = append(missing, id)
	}
	for start := 0; start < len(missing); start += maxCatalogSongBatchSize {
		chunk := missing[start:min(start+maxCatalogSongBatchSize, len(missing))]
		songs, err := c.api.SongsBatch(ctx, storefront, chunk)
		if err != nil {
			if IsNotFound(err) {
				// None of the IDs in this chunk exist in this storefront; leave
				// them omitted so per-track callers surface the exact 404.
				continue
			}
			return out, cleanAMPAPIError(err)
		}
		for _, s := range songs {
			if s.ID == "" {
				continue
			}
			key := catalogCacheKey{kind: "song", storefront: storefront, language: c.cfg.Language, id: s.ID}
			c.cache.Put(key, s, songCacheBytes(s), songCacheTTL)
			out[s.ID] = cloneSong(s)
		}
	}
	return out, nil
}

// Album reads a catalog album with every page of its tracks, each carrying the
// album-level fields (album artist, release, label, disc and track totals).
func (c *CatalogClient) Album(ctx context.Context, storefront, id string) (Collection, error) {
	key := catalogCacheKey{kind: "album", storefront: storefront, language: c.cfg.Language, id: id}
	val, err := c.cache.Do(ctx, key, albumCacheTTL, collectionCacheBytes, func(fetchCtx context.Context) (any, error) {
		col, err := c.api.Album(fetchCtx, storefront, id)
		if err != nil {
			return Collection{}, cleanAMPAPIError(err)
		}
		return col, nil
	})
	if err != nil {
		return Collection{}, err
	}
	return cloneCollection(val.(Collection)), nil
}

// AlbumsBatch reads multiple catalog albums in bounded chunks (12 IDs per
// request), paging any album whose track relationship continues across pages
// and populating the process-wide catalog cache.
func (c *CatalogClient) AlbumsBatch(ctx context.Context, storefront string, ids []string) (map[string]Collection, error) {
	unique := dedupeNonEmpty(ids)
	out := make(map[string]Collection, len(unique))
	if len(unique) == 0 {
		return out, nil
	}
	missing := make([]string, 0, len(unique))
	for _, id := range unique {
		key := catalogCacheKey{kind: "album", storefront: storefront, language: c.cfg.Language, id: id}
		if cached, ok := c.cache.Get(key); ok {
			out[id] = cloneCollection(cached.(Collection))
			continue
		}
		missing = append(missing, id)
	}
	if len(missing) == 0 {
		return out, nil
	}
	fetched, err := c.api.AlbumsBatch(ctx, storefront, missing)
	for id, col := range fetched {
		key := catalogCacheKey{kind: "album", storefront: storefront, language: c.cfg.Language, id: id}
		c.cache.Put(key, col, collectionCacheBytes(col), albumCacheTTL)
		out[id] = cloneCollection(col)
	}
	if err != nil {
		return out, cleanAMPAPIError(err)
	}
	return out, nil
}

func dedupeNonEmpty(ids []string) []string {
	seen := make(map[string]struct{}, len(ids))
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}

// Playlist fetches a catalog playlist and all pages of its tracks, with
// best-effort private library cover enrichment for pl.u-* playlists.
func (c *CatalogClient) Playlist(ctx context.Context, storefront, id, mediaUserToken string) (Collection, error) {
	col, err := c.api.Playlist(ctx, storefront, id, mediaUserToken)
	if err != nil {
		return Collection{}, cleanAMPAPIError(err)
	}
	return col, nil
}

// PlaylistSummary fetches a catalog playlist's display metadata (name, curator,
// artwork and palette) in a single request without paging its track list.
func (c *CatalogClient) PlaylistSummary(ctx context.Context, storefront, id, mediaUserToken string) (Collection, error) {
	col, err := c.api.PlaylistSummary(ctx, storefront, id, mediaUserToken)
	if err != nil {
		return Collection{}, cleanAMPAPIError(err)
	}
	return col, nil
}

// Station shares the short-lived catalog read between preview, live-stream
// classification and track resolution. The next-tracks POST stays uncached.
func (c *CatalogClient) Station(ctx context.Context, storefront, id string) (StationInfo, error) {
	key := catalogCacheKey{kind: "station", storefront: storefront, language: c.cfg.Language, id: id}
	val, err := c.cache.Do(ctx, key, stationCacheTTL, stationCacheBytes, func(fetchCtx context.Context) (any, error) {
		st, err := c.api.Station(fetchCtx, storefront, id)
		if err != nil {
			return StationInfo{}, cleanAMPAPIError(err)
		}
		return StationInfo{
			ID:            st.ID,
			Name:          st.Name,
			ArtworkURL:    st.ArtworkURL,
			ArtworkColors: st.ArtworkColors,
			Format:        st.Format,
			IsLive:        st.IsLive,
		}, nil
	})
	if err != nil {
		return StationInfo{}, err
	}
	return val.(StationInfo), nil
}

// StationTracks resolves a personalized/curated radio station into a finite
// collection of catalog songs via POST /v1/me/stations/next-tracks/{id}.
func (c *CatalogClient) StationTracks(ctx context.Context, storefront, id, mediaUserToken string) (Collection, error) {
	info, err := c.Station(ctx, storefront, id)
	if err != nil {
		return Collection{}, err
	}
	if info.Format != "tracks" {
		return Collection{}, fmt.Errorf("station %q is not a track-based station (format=%q): live stations require live stream capture", info.Name, info.Format)
	}
	if strings.TrimSpace(mediaUserToken) == "" {
		return Collection{}, fmt.Errorf("station downloads require a media-user-token")
	}
	tracks, err := c.api.StationNextTracks(ctx, id, mediaUserToken, stationNextTracksLimit)
	if err != nil {
		// Only next-tracks carried the credential. Record a refusal for
		// that login without replaying the personalized POST.
		if pass := usertoken.BoundPass(ctx, mediaUserToken); pass != nil && ampapi.IsUserTokenRejected(err) {
			pass.Reject()
		}
		return Collection{}, cleanAMPAPIError(err)
	}
	return Collection{
		ID:            info.ID,
		Type:          TypeStation,
		Name:          info.Name,
		Artist:        StationCuratorName,
		ArtworkURL:    info.ArtworkURL,
		ArtworkColors: info.ArtworkColors,
		Tracks:        tracks,
	}, nil
}

// ArtistAlbums reads an artist and every page of its albums, deduplicated by id.
func (c *CatalogClient) ArtistAlbums(ctx context.Context, storefront, id string) (ArtistAlbums, error) {
	out, err := c.api.ArtistAlbums(ctx, storefront, id)
	if err != nil {
		return ArtistAlbums{}, cleanAMPAPIError(err)
	}
	return out, nil
}

// ArtistDiscography reads an artist and all five native Apple Music shelves
// (full-albums, singles, live-albums, compilation-albums, appears-on-albums)
// in one initial request, then pages any shelf with a next link concurrently.
func (c *CatalogClient) ArtistDiscography(ctx context.Context, storefront, id string) (ArtistDiscography, error) {
	out, err := c.api.ArtistDiscography(ctx, storefront, id)
	if err != nil {
		return ArtistDiscography{}, cleanAMPAPIError(err)
	}
	return out, nil
}

// Artist reads a catalog artist's name, page, genres and artwork.
func (c *CatalogClient) Artist(ctx context.Context, storefront, id string) (Artist, error) {
	key := catalogCacheKey{kind: "artist", storefront: storefront, language: c.cfg.Language, id: id}
	val, err := c.cache.Do(ctx, key, artistCacheTTL, artistCacheBytes, func(fetchCtx context.Context) (any, error) {
		artist, err := c.api.Artist(fetchCtx, storefront, id)
		if err != nil {
			return Artist{}, cleanAMPAPIError(err)
		}
		return artist, nil
	})
	if err != nil {
		return Artist{}, err
	}
	return cloneArtist(val.(Artist)), nil
}

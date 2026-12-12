package applemusic

import (
	"context"
	"crypto/sha256"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"amdl/internal/config"
	"amdl/internal/limits"
	"github.com/SyngUp/amcore-hiro-go/ampapi"
	"github.com/SyngUp/amcore-hiro-go/ampapi/library"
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

	// omitLanguageSentinel is passed as ampapi.Config.Language (and as
	// ampapi.LyricsOptions.Language when no storefront default is cached) so
	// catalogRoundTripper omits l / l[lyrics] instead of sending ampapi's
	// built-in "en-US" / "en" fallback.
	omitLanguageSentinel = "__amdl_omit_l__"
)

// CatalogClient reads Apple Music catalog, artwork and library metadata,
// delegating AMP API protocol, token lifecycle, storefront/language caching,
// and library pagination to amcore-hiro-go/ampapi and ampapi/library while
// maintaining amdl's process-wide bounded catalog metadata cache.
type CatalogClient struct {
	cfg         config.CatalogConfig
	http        *http.Client
	api         *ampapi.Client
	lib         *library.Client
	artworkEdge *cdnhttp.EdgeTransport
	coverPolicy coverFetchPolicy
	logger      *slog.Logger
	gate        *limits.RequestGate
	// retryDelay is replaceable by same-package tests so 429 behavior can be
	// verified without sleeping through the production fallback delay.
	retryDelay func(http.Header) time.Duration

	// langMu mirrors whether AccountStorefront or StorefrontDefaultLanguage has
	// populated a defaultLanguageTag inside api so SongLyricsWithHint knows when
	// to omit l[lyrics] vs defer to api's cached storefront default.
	langMu          sync.RWMutex
	accountLangs    map[[sha256.Size]byte]string
	storefrontLangs map[string]string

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
		cfg:             cfg,
		http:            newCatalogHTTPClient(cfg.MaxParallelRequests, options.proxyURL),
		artworkEdge:     newArtworkEdgeTransport(cfg.MaxParallelRequests, options.proxyURL),
		logger:          logger,
		gate:            gate,
		retryDelay:      defaultRetryDelay,
		accountLangs:    make(map[[sha256.Size]byte]string),
		storefrontLangs: make(map[string]string),
		cache:           newCatalogCache(),
	}
	apiLang := strings.TrimSpace(cfg.Language)
	if apiLang == "" {
		apiLang = omitLanguageSentinel
	}
	c.api = ampapi.NewClient(ampapi.Config{
		HTTPClient: &http.Client{
			Timeout:   30 * time.Second,
			Transport: &catalogRoundTripper{c: c},
		},
		Logger:                 logger,
		Language:               apiLang,
		TokenTTL:               cfg.TokenTTL(),
		Gate:                   gate,
		RetryDelay:             func(h http.Header) time.Duration { return c.retryDelay(h) },
		DeveloperTokenProvider: options.devTokenProvider,
	})
	c.lib = library.New(c.api)
	return c
}

type catalogRoundTripper struct {
	c *CatalogClient
}

func (rt *catalogRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL != nil && strings.Contains(req.URL.RawQuery, omitLanguageSentinel) {
		clone := req.Clone(req.Context())
		u := *req.URL
		q := u.Query()
		if q.Get("l") == omitLanguageSentinel {
			q.Del("l")
		}
		if q.Get("l[lyrics]") == omitLanguageSentinel {
			q.Del("l[lyrics]")
		}
		u.RawQuery = q.Encode()
		clone.URL = &u
		req = clone
	}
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
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConns = max(128, maxParallel*4)
	transport.MaxIdleConnsPerHost = max(32, maxParallel*2)
	transport.IdleConnTimeout = 90 * time.Second
	return &http.Client{
		Timeout:       30 * time.Second,
		Transport:     newCatalogTransport(transport, proxyURL),
		CheckRedirect: appleCheckRedirect,
	}
}

// setLanguage adds the "l" query parameter when catalog.language is configured.
// Leaving "l" absent lets Apple Music answer in the requested storefront's
// default language.
func (c *CatalogClient) setLanguage(params url.Values) {
	if c.cfg.Language != "" {
		params.Set("l", c.cfg.Language)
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

// Station fetches a radio station's catalog metadata.
func (c *CatalogClient) Station(ctx context.Context, storefront, id string) (StationInfo, error) {
	st, err := c.api.Station(ctx, storefront, id)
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

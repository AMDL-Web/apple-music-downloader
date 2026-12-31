package applemusic

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"amdl/internal/config"
	"amdl/internal/limits"
	"amdl/internal/usertoken"
	"github.com/SyngUp/amcore-hiro-go/ampapi"
	"github.com/SyngUp/amcore-hiro-go/amsdk"
	"github.com/SyngUp/amcore-hiro-go/cdnhttp"
	"github.com/SyngUp/amcore-hiro-go/playback"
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
	cfg              config.CatalogConfig
	http             *http.Client
	api              *ampapi.Client
	artworkEdge      *cdnhttp.EdgeTransport
	coverHedgeBudget *cdnhttp.CoverHedgeBudget
	coverMaxHedges   int
	coverPolicy      coverFetchPolicy
	logger           *slog.Logger
	gate             *limits.RequestGate
	coverGate        *limits.RequestGate
	// retryDelay is replaceable by same-package tests so 429 behavior can be
	// verified without sleeping through the production fallback delay.
	retryDelay func(http.Header) time.Duration

	// cache deduplicates and bounds process-wide catalog metadata reads
	// (songs, albums, artists, motion artwork, search, ISRC).
	cache         *catalogCache
	playbackHints *playback.HintStore
}

// WithPlaybackHints shares only the public catalog facts already in a
// response with the embedded player. It never resolves or prepares a song.
func WithPlaybackHints(hints *playback.HintStore) CatalogOption {
	return func(o *catalogOptions) { o.playbackHints = hints }
}

func (c *CatalogClient) notePlayback(storefront string, songs ...Song) {
	if c == nil {
		return
	}
	for i := range songs {
		c.noteSongAlbumPreview(storefront, songs[i])
		if c.playbackHints == nil || songs[i].IsMusicVideo() {
			continue
		}
		s := amsdk.CatalogSong(songs[i])
		c.playbackHints.Note(storefront, s.CatalogID, s.Hints)
	}
}

func (c *CatalogClient) noteSongAlbumPreview(storefront string, song Song) {
	if c == nil || c.cache == nil || song.AlbumID == "" || song.IsMusicVideo() {
		return
	}
	artURL, colors := song.DisplayArtwork()
	title := strings.TrimSpace(song.AlbumName)
	if title == "" && strings.TrimSpace(artURL) == "" {
		return
	}
	col := Collection{
		ID:            song.AlbumID,
		Type:          TypeAlbum,
		Name:          title,
		Artist:        cmp.Or(strings.TrimSpace(song.AlbumArtist), strings.TrimSpace(song.ArtistName)),
		ArtworkURL:    strings.TrimSpace(artURL),
		ArtworkColors: colors,
		ReleaseDate:   cmp.Or(strings.TrimSpace(song.AlbumRelease), strings.TrimSpace(song.ReleaseDate)),
		GenreNames:    cloneStrings(song.GenreNames),
		TrackCount:    song.TrackCount,
	}
	c.cache.Put(c.catalogKey("album-preview", storefront, song.AlbumID), col, collectionCacheBytes(col), albumCacheTTL)
}

func (c *CatalogClient) noteCollectionPreview(kind, storefront string, col Collection) {
	if c == nil || c.cache == nil || col.ID == "" {
		return
	}
	if strings.TrimSpace(col.Name) == "" && strings.TrimSpace(col.ArtworkURL) == "" {
		return
	}
	summary := Collection{
		ID:            col.ID,
		Type:          col.Type,
		Name:          col.Name,
		Artist:        col.Artist,
		ArtistID:      col.ArtistID,
		ArtistURL:     col.ArtistURL,
		ArtworkURL:    col.ArtworkURL,
		ArtworkColors: col.ArtworkColors,
		ReleaseDate:   col.ReleaseDate,
		GenreNames:    cloneStrings(col.GenreNames),
		ContentRating: col.ContentRating,
		TrackCount:    max(col.TrackCount, len(col.Tracks)),
	}
	c.cache.Put(c.catalogKey(kind, storefront, col.ID), summary, collectionCacheBytes(summary), albumCacheTTL)
}

// CachedAlbumPreview returns a cloned full or lightweight cached album summary
// without performing any network I/O.
func (c *CatalogClient) CachedAlbumPreview(storefront, id string) (Collection, bool) {
	if c == nil || c.cache == nil || id == "" {
		return Collection{}, false
	}
	if storefront != "" {
		if col, ok := c.CachedAlbum(storefront, id); ok {
			return col, true
		}
	}
	if val, ok := c.cache.Get(c.catalogKey("album-preview", storefront, id)); ok {
		return cloneCollection(val.(Collection)), true
	}
	if storefront != "" {
		if val, ok := c.cache.Get(c.catalogKey("album-preview", "", id)); ok {
			return cloneCollection(val.(Collection)), true
		}
	}
	return Collection{}, false
}

// CachedPlaylistPreview returns a cloned cached playlist summary without
// performing any network I/O.
func (c *CatalogClient) CachedPlaylistPreview(storefront, id string) (Collection, bool) {
	if c == nil || c.cache == nil || id == "" {
		return Collection{}, false
	}
	if val, ok := c.cache.Get(c.catalogKey("playlist-preview", storefront, id)); ok {
		return cloneCollection(val.(Collection)), true
	}
	if storefront != "" {
		if val, ok := c.cache.Get(c.catalogKey("playlist-preview", "", id)); ok {
			return cloneCollection(val.(Collection)), true
		}
	}
	return Collection{}, false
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
	ownsGate := options.gate == nil
	gate := options.gate
	if ownsGate {
		gate = limits.NewRequestGate(cfg.MaxParallelRequests, config.CatalogRequestsPerSecond, config.CatalogRequestBurst)
		gate.EnableAdaptiveRate(1, float64(config.CatalogRequestsPerSecond))
	}
	maxHedges, hedgeBudget := coverHedgeSettings(limits.ConstrainedMemory())
	c := &CatalogClient{
		cfg:              cfg,
		http:             newCatalogHTTPClient(cfg.MaxParallelRequests, options.proxyURL),
		artworkEdge:      newArtworkEdgeTransport(cfg.MaxParallelRequests, options.proxyURL),
		coverHedgeBudget: hedgeBudget,
		coverMaxHedges:   maxHedges,
		logger:           logger,
		gate:             gate,
		coverGate:        newCoverRequestGate(cfg.MaxParallelRequests, limits.ConstrainedMemory()),
		retryDelay:       defaultRetryDelay,
		cache:            newCatalogCache(),
		playbackHints:    options.playbackHints,
	}
	c.api = ampapi.NewClient(ampapi.Config{
		HTTPClient: &http.Client{
			Timeout: c.http.Timeout,
			Transport: &catalogRoundTripper{
				c:         c,
				proxyURL:  options.proxyURL,
				ownsGate:  ownsGate,
				lastProxy: strings.TrimSpace(options.proxyURL()),
			},
		},
		Logger:                 logger,
		Language:               cfg.Language,
		OmitDefaultLanguage:    true,
		TokenTTL:               cfg.TokenTTL(),
		Gate:                   gate,
		RetryDelay:             func(h http.Header) time.Duration { return c.retryDelay(h) },
		DeveloperTokenProvider: options.devTokenProvider,
		IncludeMusicVideos:     true,
	})
	return c
}

// ampapi copies its http.Client to enforce API-only redirects. Keep both
// clients on the same transport, including any host-supplied replacement.
type catalogRoundTripper struct {
	c        *CatalogClient
	proxyURL func() string
	ownsGate bool

	mu        sync.Mutex
	lastProxy string
}

func (rt *catalogRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if rt.ownsGate && rt.proxyURL != nil {
		cur := strings.TrimSpace(rt.proxyURL())
		rt.mu.Lock()
		changed := cur != rt.lastProxy
		if changed {
			rt.lastProxy = cur
		}
		rt.mu.Unlock()
		if changed {
			rt.c.gate.ResetAdaptiveBaseline()
		}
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

// CoverRequestGate exposes the dedicated artwork request gate isolated from
// the Catalog/manifest/lyrics control-plane gate.
func (c *CatalogClient) CoverRequestGate() *limits.RequestGate {
	return c.coverGate
}

// CatalogPressure reports effective pacing and the pause applicable to AMP
// requests (the longer of the global and catalog-host cooldowns).
type CatalogPressure struct {
	EffectiveRPS float64 `json:"effective_rps"`
	CooldownMS   int64   `json:"cooldown_ms"`
}

func (c *CatalogClient) PressureSnapshot() CatalogPressure {
	host := strings.TrimPrefix(ampapi.DefaultAPIBase, "https://")
	return CatalogPressure{
		EffectiveRPS: c.gate.CurrentRate(),
		CooldownMS:   max(0, c.gate.CooldownRemaining(host).Milliseconds()),
	}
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

// batchLookupError marks an error produced by a multi-item DoBatch fetch so a
// single-key Do waiter (SongMetadata or Album) that joined the batch can retry
// its own ID directly instead of inheriting a sibling item's failure (such as
// another album's paginated track 404).
type batchLookupError struct{ err error }

func (e batchLookupError) Error() string { return e.err.Error() }
func (e batchLookupError) Unwrap() error { return e.err }

func wrapBatchError(err error) error {
	if err == nil {
		return nil
	}
	return batchLookupError{err: err}
}

func unwrapBatchError(err error) (error, bool) {
	var be batchLookupError
	if errors.As(err, &be) {
		return be.err, true
	}
	return err, false
}

// SongMetadata reads the song resource without following its album
// relationship, served through the process-wide catalog metadata cache.
func (c *CatalogClient) SongMetadata(ctx context.Context, storefront, id string) (Song, error) {
	key := c.catalogKey("song", storefront, id)
	load := func() (any, error) {
		return c.cache.Do(ctx, key, songCacheTTL, songCacheBytes, func(fetchCtx context.Context) (any, error) {
			song, err := c.api.SongMetadata(fetchCtx, storefront, id)
			if err != nil {
				return Song{}, cleanAMPAPIError(err)
			}
			c.notePlayback(storefront, song)
			return song, nil
		})
	}
	val, err := load()
	if _, fromBatch := unwrapBatchError(err); fromBatch && ctx.Err() == nil {
		val, err = load()
	}
	if err != nil {
		err, _ = unwrapBatchError(err)
		return Song{}, err
	}
	return cloneSong(val.(Song)), nil
}

// SongsBatch reads multiple catalog songs in bounded chunks (64 IDs per
// request), serving already-cached songs from the process-wide catalog cache
// and populating the cache for every returned song. Missing IDs are omitted
// from the returned map so callers can fall back per song when needed.
func (c *CatalogClient) SongsBatch(ctx context.Context, storefront string, ids []string) (map[string]Song, error) {
	return c.catalogTracksBatch(ctx, storefront, "song", ids, c.api.SongsBatch)
}

func (c *CatalogClient) catalogTracksBatch(ctx context.Context, storefront, kind string, ids []string, read func(context.Context, string, []string) ([]Song, error)) (map[string]Song, error) {
	keys := c.batchKeys(kind, storefront, ids)
	var chunkErr error
	values, err := c.cache.DoBatchChunks(ctx, keys, songCacheTTL, songCacheBytes, maxCatalogSongBatchSize, func(fetchCtx context.Context, missing []catalogCacheKey) (map[catalogCacheKey]any, error) {
		songs, err := read(fetchCtx, storefront, catalogIDs(missing))
		if IsNotFound(err) {
			// Leave this chunk absent so single lookups surface the precise 404.
			return nil, nil
		}
		if err != nil {
			chunkErr = cleanAMPAPIError(err)
			return nil, wrapBatchError(chunkErr)
		}
		if kind == "song" {
			c.notePlayback(storefront, songs...)
		}
		fetched := make(map[catalogCacheKey]any, len(songs))
		for _, song := range songs {
			fetched[c.catalogKey(kind, storefront, song.ID)] = song
		}
		return fetched, nil
	}, nil)
	// A joined single lookup may have returned 404 before our own chunk
	// error in input order. Omit that song without hiding the chunk error.
	// Only a canceled DoBatchChunks can return before fetch finishes.
	if raw, fromBatch := unwrapBatchError(err); fromBatch {
		err = raw
	} else if IsNotFound(err) {
		err = chunkErr
	}
	out := make(map[string]Song, len(values))
	for key, value := range values {
		out[key.id] = cloneSong(value.(Song))
	}
	return out, err
}

// CachedAlbum returns a cloned catalog album if it is already warm in the
// process-wide cache, without performing any network I/O.
func (c *CatalogClient) CachedAlbum(storefront, id string) (Collection, bool) {
	if c == nil || c.cache == nil || storefront == "" || id == "" {
		return Collection{}, false
	}
	val, ok := c.cache.Get(c.catalogKey("album", storefront, id))
	if !ok {
		return Collection{}, false
	}
	return cloneCollection(val.(Collection)), true
}

// Album reads a catalog album with every page of its tracks, each carrying the
// album-level fields (album artist, release, label, disc and track totals).
func (c *CatalogClient) Album(ctx context.Context, storefront, id string) (Collection, error) {
	key := c.catalogKey("album", storefront, id)
	load := func() (any, error) {
		return c.cache.Do(ctx, key, albumCacheTTL, collectionCacheBytes, func(fetchCtx context.Context) (any, error) {
			col, err := c.api.Album(fetchCtx, storefront, id)
			if err != nil {
				return Collection{}, cleanAMPAPIError(err)
			}
			c.notePlayback(storefront, col.Tracks...)
			return col, nil
		})
	}
	val, err := load()
	if _, fromBatch := unwrapBatchError(err); fromBatch && ctx.Err() == nil {
		val, err = load()
	}
	if err != nil {
		err, _ = unwrapBatchError(err)
		return Collection{}, err
	}
	return cloneCollection(val.(Collection)), nil
}

// AlbumsBatch reads multiple catalog albums in bounded chunks (12 IDs per
// request), paging any album whose track relationship continues across pages
// and populating the process-wide catalog cache.
func (c *CatalogClient) AlbumsBatch(ctx context.Context, storefront string, ids []string) (map[string]Collection, error) {
	values, err := c.albumsBatch(ctx, storefront, ids, nil)
	out := make(map[string]Collection, len(values))
	for key, value := range values {
		out[key.id] = cloneCollection(value.(Collection))
	}
	return out, err
}

// AlbumsBatchReady reports cached and fully paged albums as each group
// completes. Callbacks are serialized and never outlive the call. A later
// failure leaves earlier results usable.
func (c *CatalogClient) AlbumsBatchReady(ctx context.Context, storefront string, ids []string, ready func(string, Collection)) error {
	_, err := c.albumsBatch(ctx, storefront, ids, func(key catalogCacheKey, value any) {
		ready(key.id, cloneCollection(value.(Collection)))
	})
	return err
}

func (c *CatalogClient) albumsBatch(ctx context.Context, storefront string, ids []string, ready func(catalogCacheKey, any)) (map[catalogCacheKey]any, error) {
	// Register all misses together so a caller joining a later request
	// keeps only its own keys alive if the original batch is canceled.
	keys := c.batchKeys("album", storefront, ids)
	values, err := c.cache.DoBatchChunks(ctx, keys, albumCacheTTL, collectionCacheBytes, ampapi.MaxAlbumBatchSize, func(fetchCtx context.Context, missing []catalogCacheKey) (map[catalogCacheKey]any, error) {
		albums, err := c.api.AlbumsBatch(fetchCtx, storefront, catalogIDs(missing))
		fetched := make(map[catalogCacheKey]any, len(albums))
		for id, album := range albums {
			c.notePlayback(storefront, album.Tracks...)
			fetched[c.catalogKey("album", storefront, id)] = album
		}
		return fetched, wrapBatchError(cleanAMPAPIError(err))
	}, ready)
	err, _ = unwrapBatchError(err)
	return values, err
}

func (c *CatalogClient) catalogKey(kind, storefront, id string) catalogCacheKey {
	return catalogCacheKey{kind: kind, storefront: storefront, language: c.cfg.Language, id: id}
}

func (c *CatalogClient) batchKeys(kind, storefront string, ids []string) []catalogCacheKey {
	keys := make([]catalogCacheKey, 0, len(ids))
	for _, id := range ids {
		if id = strings.TrimSpace(id); id != "" {
			keys = append(keys, c.catalogKey(kind, storefront, id))
		}
	}
	return keys // DoBatch deduplicates in first-seen order.
}

func catalogIDs(keys []catalogCacheKey) []string {
	ids := make([]string, len(keys))
	for i, key := range keys {
		ids[i] = key.id
	}
	return ids
}

// Playlist fetches a catalog playlist and all pages of its tracks, with
// best-effort private library cover enrichment for pl.u-* playlists.
func (c *CatalogClient) Playlist(ctx context.Context, storefront, id, mediaUserToken string) (Collection, error) {
	col, err := c.api.Playlist(ctx, storefront, id, mediaUserToken)
	if err != nil {
		return Collection{}, cleanAMPAPIError(err)
	}
	c.noteCollectionPreview("playlist-preview", storefront, col)
	c.notePlayback(storefront, col.Tracks...)
	return col, nil
}

// PlaylistSummary fetches a catalog playlist's display metadata (name, curator,
// artwork and palette) in a single request without paging its track list.
func (c *CatalogClient) PlaylistSummary(ctx context.Context, storefront, id, mediaUserToken string) (Collection, error) {
	col, err := c.api.PlaylistSummary(ctx, storefront, id, mediaUserToken)
	if err != nil {
		return Collection{}, cleanAMPAPIError(err)
	}
	c.noteCollectionPreview("playlist-preview", storefront, col)
	return col, nil
}

// CachedStation returns a cached station summary if it is already warm in the
// process-wide cache, without performing any network I/O.
func (c *CatalogClient) CachedStation(storefront, id string) (StationInfo, bool) {
	if c == nil || c.cache == nil || storefront == "" || id == "" {
		return StationInfo{}, false
	}
	val, ok := c.cache.Get(c.catalogKey("station", storefront, id))
	if !ok {
		return StationInfo{}, false
	}
	return val.(StationInfo), true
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

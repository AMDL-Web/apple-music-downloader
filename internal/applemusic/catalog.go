package applemusic

import (
	"context"
	"crypto/sha256"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"amdl/internal/config"
	"amdl/internal/domain"
	"amdl/internal/limits"
	"github.com/SyngUp/amcore-hiro-go/cdnhttp"
)

// CatalogClient reads Apple Music catalog, artwork and library metadata, and
// asks the web player's playback hosts for AAC-LC playlists and licenses. One
// client is shared process-wide; it owns the Apple request gate and the token
// cache.
type CatalogClient struct {
	cfg         config.CatalogConfig
	http        *http.Client
	artworkEdge *cdnhttp.EdgeTransport
	coverPolicy coverFetchPolicy
	logger      *slog.Logger
	gate        *limits.RequestGate
	// retryDelay is replaceable by same-package tests so 429 behavior can be
	// verified without sleeping through the production fallback delay.
	retryDelay func(http.Header) time.Duration
	// webToken is the scraped music.apple.com web-player JWT that authorizes
	// every request.
	webToken tokenCache

	// accountMu guards the per-token AccountStorefront map and the per-storefront
	// defaultLanguageTag cache so concurrent multi-account workloads never thrash.
	accountMu            sync.RWMutex
	accountStorefronts   map[[sha256.Size]byte]accountStorefront
	accountFlight        *flightGroup[[sha256.Size]byte, accountStorefront]
	storefrontLangs      map[string]string
	storefrontLangFlight *flightGroup[string, string]

	// cache deduplicates and bounds process-wide catalog metadata reads
	// (songs, albums, artists, motion artwork).
	cache *catalogCache
}

// NewCatalogClient builds the client. It does no I/O; run RunTokenRefresher for
// the process lifetime.
func NewCatalogClient(cfg config.CatalogConfig, logger *slog.Logger, opts ...CatalogOption) *CatalogClient {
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
	c := &CatalogClient{
		cfg:                  cfg,
		http:                 newCatalogHTTPClient(cfg.MaxParallelRequests, options.proxyURL),
		artworkEdge:          newArtworkEdgeTransport(cfg.MaxParallelRequests, options.proxyURL),
		logger:               logger,
		gate:                 limits.NewRequestGate(cfg.MaxParallelRequests, config.CatalogRequestsPerSecond, config.CatalogRequestBurst),
		retryDelay:           defaultRetryDelay,
		accountStorefronts:   make(map[[sha256.Size]byte]accountStorefront),
		accountFlight:        newFlightGroup[[sha256.Size]byte, accountStorefront](),
		storefrontLangs:      make(map[string]string),
		storefrontLangFlight: newFlightGroup[string, string](),
		cache:                newCatalogCache(),
	}
	c.webToken.fetch = c.scrapeWebToken
	return c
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

const (
	// maxCatalogSongBatchSize and maxCatalogAlbumBatchSize bound multi-id
	// catalog batch requests so decoded JSON spikes stay modest on 512 MiB NAS
	// hosts while still collapsing per-track/per-album HTTP round-trips.
	maxCatalogSongBatchSize  = 64
	maxCatalogAlbumBatchSize = 12
)

// SongMetadata reads the song resource without following its album
// relationship. Collection downloads already hold album metadata from their
// resolve phase, so they use this lighter request and merge that existing
// context instead of downloading the same album once per track.
func (c *CatalogClient) SongMetadata(ctx context.Context, storefront, id string) (Song, error) {
	key := catalogCacheKey{kind: "song", storefront: storefront, language: c.cfg.Language, id: id}
	val, err := c.cache.do(ctx, key, songCacheTTL, songCacheBytes, func(fetchCtx context.Context) (any, error) {
		var resp catalogSongResponse
		params := url.Values{
			"include": []string{"albums,artists"},
			// extendedAssetUrls carries enhancedHls.
			"extend": []string{"extendedAssetUrls"},
		}
		c.setLanguage(params)
		if err := c.get(fetchCtx, fmt.Sprintf("%s/v1/catalog/%s/songs/%s", ampAPIBase, storefront, id), params, &resp); err != nil {
			return Song{}, err
		}
		if len(resp.Data) == 0 {
			return Song{}, fmt.Errorf("song %s not found", id)
		}
		s := mapSong(resp.Data[0])
		s.ExtendedAssetURLsResolved = true
		return s, nil
	})
	if err != nil {
		return Song{}, err
	}
	return cloneSong(val.(Song)), nil
}

// SongsBatch reads multiple catalog songs in bounded chunks (64 IDs per
// request), serving already-cached songs from the process-wide catalog cache
// and populating the cache for every returned song. Missing IDs are simply
// omitted from the returned map so callers can fall back per song when needed.
func (c *CatalogClient) SongsBatch(ctx context.Context, storefront string, ids []string) (map[string]Song, error) {
	unique := dedupeNonEmpty(ids)
	out := make(map[string]Song, len(unique))
	if len(unique) == 0 {
		return out, nil
	}
	missing := make([]string, 0, len(unique))
	for _, id := range unique {
		key := catalogCacheKey{kind: "song", storefront: storefront, language: c.cfg.Language, id: id}
		if cached, ok := c.cache.get(key); ok {
			out[id] = cloneSong(cached.(Song))
			continue
		}
		missing = append(missing, id)
	}
	endpoint := fmt.Sprintf("%s/v1/catalog/%s/songs", ampAPIBase, storefront)
	for start := 0; start < len(missing); start += maxCatalogSongBatchSize {
		chunk := missing[start:min(start+maxCatalogSongBatchSize, len(missing))]
		var resp catalogSongResponse
		params := url.Values{
			"ids":     []string{strings.Join(chunk, ",")},
			"include": []string{"albums,artists"},
			"extend":  []string{"extendedAssetUrls"},
		}
		c.setLanguage(params)
		if err := c.get(ctx, endpoint, params, &resp); err != nil {
			if IsNotFound(err) {
				// None of the IDs in this chunk exist in this storefront; leave
				// them omitted so per-track callers surface the exact 404.
				continue
			}
			return out, err
		}
		for _, raw := range resp.Data {
			if raw.ID == "" {
				continue
			}
			s := mapSong(raw)
			s.ExtendedAssetURLsResolved = true
			key := catalogCacheKey{kind: "song", storefront: storefront, language: c.cfg.Language, id: s.ID}
			c.cache.put(key, s, songCacheBytes(s), songCacheTTL)
			out[s.ID] = cloneSong(s)
		}
	}
	return out, nil
}

// Album reads a catalog album with every page of its tracks, each carrying the
// album-level fields (album artist, release, label, disc and track totals).
func (c *CatalogClient) Album(ctx context.Context, storefront, id string) (Collection, error) {
	key := catalogCacheKey{kind: "album", storefront: storefront, language: c.cfg.Language, id: id}
	val, err := c.cache.do(ctx, key, albumCacheTTL, collectionCacheBytes, func(fetchCtx context.Context) (any, error) {
		var resp catalogAlbumResponse
		params := url.Values{
			"include":        []string{"tracks,artists"},
			"include[songs]": []string{"artists"},
			// artistUrl is the only extended attribute Apple documents as available
			// to a third party on Albums, and it is a second source for the artist
			// page below — the included artist resource may not always carry one.
			// extend[songs]=extendedAssetUrls fetches each track's enhancedHls in
			// the same round-trip so album/artist downloads skip a follow-up
			// SongMetadata / SongsBatch request.
			"extend":        []string{"artistUrl"},
			"extend[songs]": []string{"extendedAssetUrls"},
		}
		c.setLanguage(params)
		if err := c.get(fetchCtx, fmt.Sprintf("%s/v1/catalog/%s/albums/%s", ampAPIBase, storefront, id), params, &resp); err != nil {
			return Collection{}, err
		}
		if len(resp.Data) == 0 {
			return Collection{}, fmt.Errorf("album %s not found", id)
		}
		return c.buildAlbumCollection(fetchCtx, resp.Data[0])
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
		if cached, ok := c.cache.get(key); ok {
			out[id] = cloneCollection(cached.(Collection))
			continue
		}
		missing = append(missing, id)
	}
	endpoint := fmt.Sprintf("%s/v1/catalog/%s/albums", ampAPIBase, storefront)
	for start := 0; start < len(missing); start += maxCatalogAlbumBatchSize {
		chunk := missing[start:min(start+maxCatalogAlbumBatchSize, len(missing))]
		var resp catalogAlbumResponse
		params := url.Values{
			"ids":            []string{strings.Join(chunk, ",")},
			"include":        []string{"tracks,artists"},
			"include[songs]": []string{"artists"},
			"extend":         []string{"artistUrl"},
			"extend[songs]":  []string{"extendedAssetUrls"},
		}
		c.setLanguage(params)
		if err := c.get(ctx, endpoint, params, &resp); err != nil {
			if IsNotFound(err) {
				continue
			}
			return out, err
		}
		for _, rawAlbum := range resp.Data {
			if rawAlbum.ID == "" {
				continue
			}
			col, err := c.buildAlbumCollection(ctx, rawAlbum)
			if err != nil {
				return out, err
			}
			key := catalogCacheKey{kind: "album", storefront: storefront, language: c.cfg.Language, id: col.ID}
			c.cache.put(key, col, collectionCacheBytes(col), albumCacheTTL)
			out[col.ID] = cloneCollection(col)
		}
	}
	return out, nil
}

func (c *CatalogClient) buildAlbumCollection(ctx context.Context, album catalogAlbumData) (Collection, error) {
	rawTracks, err := c.allTrackPages(ctx, album.Relationships.Tracks, true)
	if err != nil {
		return Collection{}, err
	}
	var albumArtists []string
	if !album.Attributes.IsCompilation {
		albumArtists = artistNames(album.Relationships.Artists.Data)
	}
	var albumArtistID, albumArtistArtworkURL, albumArtistURL string
	if len(album.Relationships.Artists.Data) > 0 {
		albumArtist := album.Relationships.Artists.Data[0]
		albumArtistID = albumArtist.ID
		albumArtistArtworkURL = albumArtist.Attributes.Artwork.URL
		albumArtistURL = albumArtist.Attributes.URL
	}
	albumArtistURL = firstNonEmpty(albumArtistURL, album.Attributes.ArtistURL)
	albumArtistID = firstNonEmpty(albumArtistID, ArtistIDFromURL(albumArtistURL))
	albumArtworkURL := album.Attributes.Artwork.URL
	albumArtworkColors := album.Attributes.Artwork.colors()
	tracks := make([]Song, 0, len(rawTracks))
	discCount := 0
	for _, raw := range rawTracks {
		if raw.Type != "songs" {
			continue
		}
		s := mapSong(raw)
		s.ExtendedAssetURLsResolved = true
		s.AlbumID = album.ID
		s.AlbumName = firstNonEmpty(s.AlbumName, album.Attributes.Name)
		s.AlbumArtist = album.Attributes.ArtistName
		s.AlbumArtists = albumArtists
		s.AlbumArtistID = albumArtistID
		s.AlbumArtistArtworkURL = albumArtistArtworkURL
		s.AlbumArtworkURL = albumArtworkURL
		s.AlbumArtworkColors = albumArtworkColors
		if s.ArtistURL == "" {
			s.ArtistURL = albumArtistURL
		}
		s.AlbumRelease = album.Attributes.ReleaseDate
		s.Copyright = album.Attributes.Copyright
		s.RecordLabel = album.Attributes.RecordLabel
		s.UPC = album.Attributes.UPC
		s.TrackCount = album.Attributes.TrackCount
		if s.DiscNumber > discCount {
			discCount = s.DiscNumber
		}
		tracks = append(tracks, s)
	}
	for i := range tracks {
		if discCount > 0 {
			tracks[i].DiscCount = discCount
		}
	}
	// Apple's album-level trackCount counts the whole release, so both discs of
	// a 29+19 album report 48. "Track N of M" means M tracks on this disc to
	// every tagger that reads it, so a multi-disc release gets its own disc's
	// total instead. Single-disc albums keep Apple's count: it is the one
	// authoritative total, and unlike a per-disc figure it needs nothing
	// inferred when the relationship omits a track.
	if discCount > 1 {
		perDisc := discTrackTotals(tracks)
		for i := range tracks {
			if total := perDisc[max(1, tracks[i].DiscNumber)]; total > 0 {
				tracks[i].TrackCount = total
			}
		}
	}
	return Collection{
		ID: album.ID, Type: TypeAlbum, Name: album.Attributes.Name, Artist: album.Attributes.ArtistName, Artists: albumArtists,
		ArtworkURL: album.Attributes.Artwork.URL, ArtworkColors: album.Attributes.Artwork.colors(),
		ArtistID: albumArtistID, ArtistArtworkURL: albumArtistArtworkURL, ArtistURL: albumArtistURL,
		ReleaseDate: album.Attributes.ReleaseDate, GenreNames: album.Attributes.GenreNames,
		ContentRating: album.Attributes.ContentRating, AppleDigitalMaster: album.Attributes.IsMasteredForItunes,
		AudioTraits: album.Attributes.AudioTraits, TrackCount: album.Attributes.TrackCount, Tracks: tracks,
	}, nil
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

// Playlist fetches a catalog playlist. The fetch itself never carries the
// media-user-token, so an invalid or expired token can never fail a playlist
// that resolves fine without one. mediaUserToken only powers a best-effort
// artwork enrichment afterwards: a private (user-shared, pl.u-) playlist's
// public catalog artwork may be Apple's generated track mosaic, while the
// owner's library copy — only visible with the user's subscription identity —
// carries the actual user-selected cover (see libraryArtworkURL).
func (c *CatalogClient) Playlist(ctx context.Context, storefront, id, mediaUserToken string) (Collection, error) {
	var resp catalogPlaylistResponse
	params := url.Values{
		"include[songs]": []string{"artists"},
	}
	c.setLanguage(params)
	if err := c.get(ctx, fmt.Sprintf("%s/v1/catalog/%s/playlists/%s", ampAPIBase, storefront, id), params, &resp); err != nil {
		return Collection{}, err
	}
	if len(resp.Data) == 0 {
		return Collection{}, fmt.Errorf("playlist %s not found", id)
	}
	playlist := resp.Data[0]
	rawTracks, err := c.allTrackPages(ctx, playlist.Relationships.Tracks, false)
	if err != nil {
		return Collection{}, err
	}
	tracks := make([]Song, 0, len(rawTracks))
	for _, raw := range rawTracks {
		if raw.Type != "songs" {
			continue
		}
		tracks = append(tracks, mapSong(raw))
	}
	artworkURL := playlist.Attributes.Artwork.URL
	if mediaUserToken != "" && strings.HasPrefix(id, "pl.u-") {
		artworkURL = firstNonEmpty(c.libraryArtworkURL(ctx, storefront, id, mediaUserToken), artworkURL)
	}
	// ArtworkColors always describes the public catalog artwork: the private
	// library-copy cover (when it replaces artworkURL above) carries no
	// palette of its own in the library relationship payload.
	out := mapPlaylistSummary(playlist)
	out.ArtworkURL, out.Tracks = artworkURL, tracks
	return out, nil
}

// PlaylistSummary fetches a catalog playlist's display metadata (name, curator,
// artwork and palette) in a single catalog request without paging through its
// track list. For private (pl.u-) playlists with a media-user-token, it applies
// the same best-effort library artwork enrichment as Playlist.
func (c *CatalogClient) PlaylistSummary(ctx context.Context, storefront, id, mediaUserToken string) (Collection, error) {
	var resp catalogPlaylistResponse
	params := url.Values{}
	c.setLanguage(params)
	if err := c.get(ctx, fmt.Sprintf("%s/v1/catalog/%s/playlists/%s", ampAPIBase, storefront, id), params, &resp); err != nil {
		return Collection{}, err
	}
	if len(resp.Data) == 0 {
		return Collection{}, fmt.Errorf("playlist %s not found", id)
	}
	playlist := resp.Data[0]
	artworkURL := playlist.Attributes.Artwork.URL
	if mediaUserToken != "" && strings.HasPrefix(id, "pl.u-") {
		artworkURL = firstNonEmpty(c.libraryArtworkURL(ctx, storefront, id, mediaUserToken), artworkURL)
	}
	out := mapPlaylistSummary(playlist)
	out.ArtworkURL = artworkURL
	return out, nil
}

// libraryArtworkURL fetches a private playlist's cover from the owner's
// library copy: the catalog playlist is re-requested with include=library and
// the Media-User-Token header, and the artwork hangs off the returned
// library-playlists relationship as a pre-signed direct image link (no
// {w}x{h}/{f} placeholders), which the cover fetcher passes through
// unchanged. Purely best-effort enrichment: any failure returns "" and the
// download proceeds without a playlist cover, it never fails the job.
func (c *CatalogClient) libraryArtworkURL(ctx context.Context, storefront, id, mediaUserToken string) string {
	var resp catalogPlaylistResponse
	params := url.Values{
		"include": []string{"library"},
	}
	c.setLanguage(params)
	if err := c.getWithUserToken(ctx, fmt.Sprintf("%s/v1/catalog/%s/playlists/%s", ampAPIBase, storefront, id), params, mediaUserToken, &resp); err != nil {
		c.logger.Warn("private playlist library artwork lookup failed; continuing without playlist cover", "playlist_id", id, "error", err)
		return ""
	}
	if len(resp.Data) == 0 {
		return ""
	}
	for _, lib := range resp.Data[0].Relationships.Library.Data {
		if lib.Attributes.Artwork.URL != "" {
			return lib.Attributes.Artwork.URL
		}
	}
	return ""
}

// Station fetches a radio station's catalog metadata. The web-player token
// alone authorizes this read (no media-user-token needed); the returned
// Format distinguishes a downloadable "tracks" station from a live "stream".
func (c *CatalogClient) Station(ctx context.Context, storefront, id string) (StationInfo, error) {
	var resp catalogStationResponse
	params := url.Values{}
	c.setLanguage(params)
	if err := c.get(ctx, fmt.Sprintf("%s/v1/catalog/%s/stations/%s", ampAPIBase, storefront, id), params, &resp); err != nil {
		return StationInfo{}, err
	}
	if len(resp.Data) == 0 {
		return StationInfo{}, fmt.Errorf("station %s not found", id)
	}
	station := resp.Data[0]
	return StationInfo{
		ID: station.ID, Name: station.Attributes.Name, ArtworkURL: station.Attributes.Artwork.URL,
		ArtworkColors: station.Attributes.Artwork.colors(),
		Format:        station.Attributes.PlayParams.Format, IsLive: station.Attributes.IsLive,
	}, nil
}

// StationTracks resolves a personalized/curated radio station into a finite
// collection of catalog songs via POST /v1/me/stations/next-tracks/{id}, which
// requires the user's media-user-token (an Apple subscription token) in
// addition to the web-player token. Live broadcast stations ("stream" format)
// have no static track list and return an error. The next-tracks feed is a
// rolling window, so a station "download" captures whichever upcoming songs the
// feed currently returns rather than a fixed catalog listing.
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
	var resp stationTracksResponse
	if err := c.stationNextTracks(ctx, id, mediaUserToken, &resp); err != nil {
		return Collection{}, err
	}
	tracks := make([]Song, 0, len(resp.Data))
	for _, raw := range resp.Data {
		if raw.Type != "songs" {
			continue
		}
		tracks = append(tracks, mapSong(raw))
	}
	return Collection{ID: info.ID, Type: TypeStation, Name: info.Name, Artist: StationCuratorName, ArtworkURL: info.ArtworkURL, ArtworkColors: info.ArtworkColors, Tracks: tracks}, nil
}

// stationNextTracksLimit is the limit sent to next-tracks, and so the most
// songs one station job resolves. The endpoint is absent from Apple's
// documented API (its station reference covers metadata reads only), so there
// is no published ceiling to use instead. Every station download has requested
// 10; whether Apple honors a larger value is unverified, so raising it needs a
// live check first.
const stationNextTracksLimit = 10

// stationNextTracks performs the authenticated POST to the personalized
// next-tracks endpoint, with the user's Media-User-Token next to the catalog
// token.
func (c *CatalogClient) stationNextTracks(ctx context.Context, id, mediaUserToken string, out any) error {
	params := url.Values{
		"include[songs]": []string{"artists,albums"},
		"limit":          []string{strconv.Itoa(stationNextTracksLimit)},
	}
	c.setLanguage(params)
	endpoint := fmt.Sprintf("%s/v1/me/stations/next-tracks/%s?%s", ampAPIBase, id, params.Encode())
	resp, err := c.doWithWebAuth(ctx, appleRequest{method: http.MethodPost, url: endpoint, mediaUserToken: mediaUserToken})
	if err != nil {
		return fmt.Errorf("station next-tracks: %w", err)
	}
	if err := decodeCatalogResponse(resp, out); err != nil {
		return fmt.Errorf("station next-tracks: %w", err)
	}
	return nil
}

// ArtistAlbums reads an artist and every page of its albums, deduplicated by id.
func (c *CatalogClient) ArtistAlbums(ctx context.Context, storefront, id string) (ArtistAlbums, error) {
	var resp catalogArtistResponse
	params := url.Values{
		"include": []string{"albums"},
	}
	c.setLanguage(params)
	if err := c.get(ctx, fmt.Sprintf("%s/v1/catalog/%s/artists/%s", ampAPIBase, storefront, id), params, &resp); err != nil {
		return ArtistAlbums{}, err
	}
	if len(resp.Data) == 0 {
		return ArtistAlbums{}, fmt.Errorf("artist %s not found", id)
	}
	raw := resp.Data[0]
	rawAlbums, err := c.allAlbumPages(ctx, raw.Relationships.Albums)
	if err != nil {
		return ArtistAlbums{}, err
	}
	albums := make([]Collection, 0, len(rawAlbums))
	seen := make(map[string]struct{}, len(rawAlbums))
	for _, rawAlbum := range rawAlbums {
		if rawAlbum.Type != "albums" {
			continue
		}
		if _, exists := seen[rawAlbum.ID]; exists {
			continue
		}
		seen[rawAlbum.ID] = struct{}{}
		albums = append(albums, mapAlbumSummary(rawAlbum))
	}
	return ArtistAlbums{
		Artist: Artist{ID: raw.ID, Name: raw.Attributes.Name, URL: raw.Attributes.URL, ArtworkURL: raw.Attributes.Artwork.URL, ArtworkColors: raw.Attributes.Artwork.colors()},
		Albums: albums,
	}, nil
}

// artistViewSpec pairs a domain include key with its Apple Music artist view.
type artistViewSpec struct {
	include string
	view    ArtistView
}

var artistViewSpecs = []artistViewSpec{
	{domain.ArtistIncludeAlbums, ArtistViewFullAlbums},
	{domain.ArtistIncludeSingles, ArtistViewSingles},
	{domain.ArtistIncludeLive, ArtistViewLiveAlbums},
	{domain.ArtistIncludeCompilations, ArtistViewCompilationAlbums},
	{domain.ArtistIncludeAppearsOn, ArtistViewAppearsOnAlbums},
}

const artistDiscographyViewsParam = "full-albums,singles,live-albums,compilation-albums,appears-on-albums"

// ArtistDiscography reads an artist and all five native Apple Music shelves
// (full-albums, singles, live-albums, compilation-albums, appears-on-albums)
// in one initial request, then pages any shelf with a next link concurrently
// using limit=100. Only non-empty shelves appear in Sections.
func (c *CatalogClient) ArtistDiscography(ctx context.Context, storefront, id string) (ArtistDiscography, error) {
	var resp catalogArtistResponse
	params := url.Values{
		"views": []string{artistDiscographyViewsParam},
	}
	c.setLanguage(params)
	if err := c.get(ctx, fmt.Sprintf("%s/v1/catalog/%s/artists/%s", ampAPIBase, storefront, id), params, &resp); err != nil {
		return ArtistDiscography{}, err
	}
	if len(resp.Data) == 0 {
		return ArtistDiscography{}, fmt.Errorf("artist %s not found", id)
	}
	raw := resp.Data[0]

	type shelfResult struct {
		albums []Collection
		err    error
	}
	results := make([]shelfResult, len(artistViewSpecs))
	var wg sync.WaitGroup
	for i, spec := range artistViewSpecs {
		first, ok := raw.Views[string(spec.view)]
		if !ok || (len(first.Data) == 0 && strings.TrimSpace(first.Next) == "") {
			continue
		}
		wg.Go(func() {
			rawAlbums, err := c.allViewAlbumPages(ctx, first)
			if err != nil {
				results[i].err = err
				return
			}
			albums := make([]Collection, 0, len(rawAlbums))
			seen := make(map[string]struct{}, len(rawAlbums))
			for _, rawAlbum := range rawAlbums {
				if rawAlbum.Type != "albums" {
					continue
				}
				if _, exists := seen[rawAlbum.ID]; exists {
					continue
				}
				seen[rawAlbum.ID] = struct{}{}
				col := mapAlbumSummary(rawAlbum)
				col.ReleaseKind = spec.include
				if col.ArtistID == "" && spec.include != domain.ArtistIncludeAppearsOn && !rawAlbum.Attributes.IsCompilation &&
					strings.EqualFold(strings.TrimSpace(col.Artist), strings.TrimSpace(raw.Attributes.Name)) {
					col.ArtistID = raw.ID
					col.ArtistURL = firstNonEmpty(col.ArtistURL, raw.Attributes.URL)
				}
				albums = append(albums, col)
			}
			results[i].albums = albums
		})
	}
	wg.Wait()

	sections := make([]ArtistSection, 0, len(artistViewSpecs))
	for i, spec := range artistViewSpecs {
		if results[i].err != nil {
			return ArtistDiscography{}, results[i].err
		}
		if len(results[i].albums) > 0 {
			sections = append(sections, ArtistSection{ID: spec.include, Albums: results[i].albums})
		}
	}
	return ArtistDiscography{
		Artist:   mapArtist(raw),
		Sections: sections,
	}, nil
}

// AlbumsFor returns the releases selected by include: a single native shelf, or
// for "all"/empty the deduplicated union of the four primary shelves (albums,
// singles, live, compilations — excluding appears_on) ordered newest first.
func (d ArtistDiscography) AlbumsFor(include string) []Collection {
	if include != "" && include != domain.ArtistIncludeAll {
		for _, sec := range d.Sections {
			if sec.ID == include {
				return append([]Collection(nil), sec.Albums...)
			}
		}
		return nil
	}
	var out []Collection
	seen := make(map[string]struct{})
	for _, sec := range d.Sections {
		if sec.ID == domain.ArtistIncludeAppearsOn {
			continue
		}
		for _, al := range sec.Albums {
			if _, ok := seen[al.ID]; ok {
				continue
			}
			seen[al.ID] = struct{}{}
			out = append(out, al)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].ReleaseDate > out[j].ReleaseDate
	})
	return out
}

// PrimaryCount returns the deduplicated release count across the four primary
// shelves (what ArtistIncludeAll selects).
func (d ArtistDiscography) PrimaryCount() int {
	return len(d.AlbumsFor(domain.ArtistIncludeAll))
}

func (c *CatalogClient) allViewAlbumPages(ctx context.Context, first relationshipAlbums) ([]catalogAlbumData, error) {
	albums := append([]catalogAlbumData(nil), first.Data...)
	defaults := url.Values{"limit": []string{"100"}}
	c.setLanguage(defaults)
	for next := strings.TrimSpace(first.Next); next != ""; {
		var page relationshipAlbums
		if err := c.get(ctx, c.catalogNextURLWithParams(next, defaults), nil, &page); err != nil {
			if IsNotFound(err) {
				break
			}
			return nil, err
		}
		albums = append(albums, page.Data...)
		next = strings.TrimSpace(page.Next)
	}
	return albums, nil
}

func (c *CatalogClient) allTrackPages(ctx context.Context, first relationshipSongs, extendAssetURLs bool) ([]catalogSongData, error) {
	tracks := append([]catalogSongData(nil), first.Data...)
	for next := strings.TrimSpace(first.Next); next != ""; {
		var page relationshipSongs
		pageURL := c.catalogNextTrackPageURL(next, extendAssetURLs)
		if err := c.get(ctx, pageURL, nil, &page); err != nil {
			return nil, err
		}
		tracks = append(tracks, page.Data...)
		next = strings.TrimSpace(page.Next)
	}
	return tracks, nil
}

func (c *CatalogClient) catalogNextTrackPageURL(next string, extendAssetURLs bool) string {
	raw := c.catalogNextURL(next)
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	q := u.Query()
	ensureCSVQueryToken(q, "include", "artists")
	if extendAssetURLs {
		ensureCSVQueryToken(q, "extend", "extendedAssetUrls")
	}
	u.RawQuery = q.Encode()
	return u.String()
}

func ensureCSVQueryToken(q url.Values, key, token string) {
	existing := strings.TrimSpace(q.Get(key))
	if existing == "" {
		q.Set(key, token)
		return
	}
	for _, part := range strings.Split(existing, ",") {
		if strings.TrimSpace(part) == token {
			return
		}
	}
	q.Set(key, existing+","+token)
}

func (c *CatalogClient) catalogNextURLWithParams(next string, defaults url.Values) string {
	raw := c.catalogNextURL(next)
	if len(defaults) == 0 {
		return raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	q := u.Query()
	for k, vals := range defaults {
		if !q.Has(k) {
			q[k] = vals
		}
	}
	u.RawQuery = q.Encode()
	return u.String()
}

func (c *CatalogClient) allAlbumPages(ctx context.Context, first relationshipAlbums) ([]catalogAlbumData, error) {
	albums := append([]catalogAlbumData(nil), first.Data...)
	for next := strings.TrimSpace(first.Next); next != ""; {
		var page relationshipAlbums
		if err := c.get(ctx, c.catalogNextURL(next), nil, &page); err != nil {
			return nil, err
		}
		albums = append(albums, page.Data...)
		next = strings.TrimSpace(page.Next)
	}
	return albums, nil
}

func (c *CatalogClient) catalogNextURL(next string) string {
	if strings.HasPrefix(next, "http://") || strings.HasPrefix(next, "https://") {
		return next
	}
	if strings.HasPrefix(next, "/") {
		return ampAPIBase + next
	}
	return ampAPIBase + "/" + next
}

// Artist reads a catalog artist's name, page, genres and artwork.
func (c *CatalogClient) Artist(ctx context.Context, storefront, id string) (Artist, error) {
	key := catalogCacheKey{kind: "artist", storefront: storefront, language: c.cfg.Language, id: id}
	val, err := c.cache.do(ctx, key, artistCacheTTL, artistCacheBytes, func(fetchCtx context.Context) (any, error) {
		var resp catalogArtistResponse
		params := url.Values{}
		c.setLanguage(params)
		if err := c.get(fetchCtx, fmt.Sprintf("%s/v1/catalog/%s/artists/%s", ampAPIBase, storefront, id), params, &resp); err != nil {
			return Artist{}, err
		}
		if len(resp.Data) == 0 {
			return Artist{}, fmt.Errorf("artist %s not found", id)
		}
		return mapArtist(resp.Data[0]), nil
	})
	if err != nil {
		return Artist{}, err
	}
	return cloneArtist(val.(Artist)), nil
}

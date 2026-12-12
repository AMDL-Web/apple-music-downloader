package media

import (
	"context"
	"strings"
	"sync"

	"amdl/internal/applemusic"
)

type albumMetadataResult struct {
	done  chan struct{}
	album applemusic.Collection
	err   error
}

type songBatchCatalog interface {
	SongsBatch(ctx context.Context, storefront string, ids []string) (map[string]applemusic.Song, error)
}

type albumBatchCatalog interface {
	AlbumsBatch(ctx context.Context, storefront string, ids []string) (map[string]applemusic.Collection, error)
}

// trackMetadataResolver lives for one job. It batches song and album reads when
// the underlying catalog supports batch endpoints, while keeping per-track
// fallback and coalescing album enrichment shared by playlist tracks.
// Album and artist jobs already carry that enrichment in their resolved track
// values, so those paths never read the same album again here.
type trackMetadataResolver struct {
	downloader *Downloader
	storefront string

	mu     sync.Mutex
	songs  map[string]applemusic.Song
	albums map[string]*albumMetadataResult
}

func newTrackMetadataResolver(d *Downloader, storefront string) *trackMetadataResolver {
	return &trackMetadataResolver{
		downloader: d,
		storefront: storefront,
		songs:      make(map[string]applemusic.Song),
		albums:     make(map[string]*albumMetadataResult),
	}
}

// canReuseResolvedTrack reports whether initial already carries every catalog
// field a track run needs (including the extendedAssetUrls check from Album /
// AlbumsBatch), so SongsBatch and SongMetadata can be skipped.
func canReuseResolvedTrack(initial applemusic.Song, collectionType applemusic.URLType) bool {
	if strings.TrimSpace(initial.Name) == "" {
		return false
	}
	switch collectionType {
	case applemusic.TypeSong:
		return true
	case applemusic.TypeAlbum, applemusic.TypeArtist:
		return initial.ExtendedAssetURLsResolved
	default:
		return false
	}
}

// prefetchSongs batch-fetches song metadata in chunks of 64 when the catalog
// supports SongsBatch. Tracks whose resolved collection metadata already covers
// SongMetadata (including extendedAssetUrls) are skipped. Failures are
// best-effort and leave individual tracks to fall back through SongMetadata
// with normal retry reporting.
func (r *trackMetadataResolver) prefetchSongs(ctx context.Context, tracks []applemusic.Song, collectionType applemusic.URLType) []applemusic.Song {
	if len(tracks) <= 1 || r.downloader == nil || r.downloader.catalog == nil {
		return nil
	}
	bc, ok := r.downloader.catalog.(songBatchCatalog)
	if !ok {
		return nil
	}
	r.mu.Lock()
	ids := make([]string, 0, len(tracks))
	seen := make(map[string]struct{}, len(tracks))
	for _, t := range tracks {
		if t.ID == "" || canReuseResolvedTrack(t, collectionType) {
			continue
		}
		if _, cached := r.songs[t.ID]; cached {
			continue
		}
		if _, dup := seen[t.ID]; dup {
			continue
		}
		seen[t.ID] = struct{}{}
		ids = append(ids, t.ID)
	}
	r.mu.Unlock()
	if len(ids) <= 1 {
		return nil
	}
	fetched, err := bc.SongsBatch(ctx, r.storefront, ids)
	if len(fetched) == 0 || (err != nil && ctx.Err() != nil) {
		return nil
	}
	out := make([]applemusic.Song, 0, len(fetched))
	r.mu.Lock()
	for id, s := range fetched {
		r.songs[id] = s
		out = append(out, s)
	}
	r.mu.Unlock()
	return out
}

// prefetchAlbums batch-fetches albums in chunks of 12 (for playlists/stations
// whose tracks need album enrichment) when the catalog supports AlbumsBatch.
func (r *trackMetadataResolver) prefetchAlbums(ctx context.Context, songs []applemusic.Song) {
	if len(songs) <= 1 || r.downloader == nil || r.downloader.catalog == nil {
		return
	}
	bc, ok := r.downloader.catalog.(albumBatchCatalog)
	if !ok {
		return
	}
	r.mu.Lock()
	ids := make([]string, 0, len(songs))
	seen := make(map[string]struct{}, len(songs))
	for _, s := range songs {
		if s.AlbumID == "" {
			continue
		}
		if _, cached := r.albums[s.AlbumID]; cached {
			continue
		}
		if _, dup := seen[s.AlbumID]; dup {
			continue
		}
		seen[s.AlbumID] = struct{}{}
		ids = append(ids, s.AlbumID)
	}
	r.mu.Unlock()
	if len(ids) <= 1 {
		return
	}
	fetched, err := bc.AlbumsBatch(ctx, r.storefront, ids)
	if len(fetched) == 0 || (err != nil && ctx.Err() != nil) {
		return
	}
	r.mu.Lock()
	for id, alb := range fetched {
		if _, exists := r.albums[id]; exists {
			continue
		}
		done := make(chan struct{})
		close(done)
		r.albums[id] = &albumMetadataResult{done: done, album: alb}
	}
	r.mu.Unlock()
}

func (r *trackMetadataResolver) song(ctx context.Context, initial applemusic.Song, collectionType applemusic.URLType) (applemusic.Song, error) {
	song, _, err := r.songWithAlbum(ctx, initial, collectionType)
	return song, err
}

// songWithAlbum also returns the album used for playlist/station enrichment.
// Library downloads already have their authoritative album in the placement.
func (r *trackMetadataResolver) songWithAlbum(ctx context.Context, initial applemusic.Song, collectionType applemusic.URLType) (applemusic.Song, applemusic.Collection, error) {
	// Reuse already-complete track metadata from single-song resolves and
	// album/artist resolves fetched with extend[songs]=extendedAssetUrls.
	// The name guard retains a defensive fallback for callers that provide
	// only an Adam ID or unresolved track stub.
	if canReuseResolvedTrack(initial, collectionType) {
		return initial, applemusic.Collection{}, nil
	}

	r.mu.Lock()
	song, prefetched := r.songs[initial.ID]
	r.mu.Unlock()
	if !prefetched {
		// CatalogClient owns the process-wide Apple request gate; do not layer a
		// second metadata limiter here or a track could hold one global resource
		// while waiting for another.
		var err error
		song, err = r.downloader.catalog.SongMetadata(ctx, r.storefront, initial.ID)
		if err != nil {
			return applemusic.Song{}, applemusic.Collection{}, err
		}
	}
	song = mergeResolvedSong(song, initial)
	if collectionType == applemusic.TypeAlbum || collectionType == applemusic.TypeArtist {
		// Album track relationships are authoritative for placement. In
		// particular, the same catalog song ID can belong to multiple albums;
		// the lightweight song refresh may describe only its default album and
		// must not redirect every occurrence into that album's output path.
		song = preserveCollectionTrackContext(song, initial)
	}
	if (collectionType != applemusic.TypePlaylist && collectionType != applemusic.TypeStation) || song.AlbumID == "" {
		return song, applemusic.Collection{}, nil
	}

	// Playlist and station track payloads do not carry the collection-level
	// album fields available to album and artist resolves (station tracks come
	// from the rolling next-tracks feed, whose album relationship lacks
	// per-track disc totals and the album artist id). Preserve Song's
	// historical best-effort enrichment, but share one album read across every
	// track from that album and every concurrent worker in this job.
	album, err := r.album(ctx, song.AlbumID)
	if err != nil {
		return song, applemusic.Collection{}, nil
	}
	if len(album.Tracks) > 0 {
		song = applemusic.EnrichWithAlbum(song, album)
	}
	return song, album, nil
}

func (r *trackMetadataResolver) album(ctx context.Context, albumID string) (applemusic.Collection, error) {
	r.mu.Lock()
	if pending, ok := r.albums[albumID]; ok {
		r.mu.Unlock()
		select {
		case <-ctx.Done():
			return applemusic.Collection{}, ctx.Err()
		case <-pending.done:
			return pending.album, pending.err
		}
	}
	pending := &albumMetadataResult{done: make(chan struct{})}
	r.albums[albumID] = pending
	r.mu.Unlock()

	pending.album, pending.err = r.downloader.catalog.Album(ctx, r.storefront, albumID)
	r.mu.Lock()
	if pending.err != nil && r.albums[albumID] == pending {
		// Do not retain transient failures for the whole job. Concurrent callers
		// still share this result, while a later track may try the album again.
		delete(r.albums, albumID)
	}
	close(pending.done)
	r.mu.Unlock()
	return pending.album, pending.err
}

func mergeResolvedSong(song, initial applemusic.Song) applemusic.Song {
	song.ID = firstNonEmpty(song.ID, initial.ID)
	song.Name = firstNonEmpty(song.Name, initial.Name)
	song.ArtistName = firstNonEmpty(song.ArtistName, initial.ArtistName)
	if len(song.Artists) == 0 && len(initial.Artists) > 0 {
		song.Artists = append([]string(nil), initial.Artists...)
	}
	song.AlbumName = firstNonEmpty(song.AlbumName, initial.AlbumName)
	song.ComposerName = firstNonEmpty(song.ComposerName, initial.ComposerName)
	if len(song.GenreNames) == 0 {
		song.GenreNames = append([]string(nil), initial.GenreNames...)
	}
	song.ReleaseDate = firstNonEmpty(song.ReleaseDate, initial.ReleaseDate)
	if song.TrackNumber == 0 {
		song.TrackNumber = initial.TrackNumber
	}
	if song.DiscNumber == 0 {
		song.DiscNumber = initial.DiscNumber
	}
	if song.DurationInMillis == 0 {
		song.DurationInMillis = initial.DurationInMillis
	}
	song.ISRC = firstNonEmpty(song.ISRC, initial.ISRC)
	song.ContentRating = firstNonEmpty(song.ContentRating, initial.ContentRating)
	song.ArtworkURL = firstNonEmpty(song.ArtworkURL, initial.ArtworkURL)
	song.ArtistArtworkURL = firstNonEmpty(song.ArtistArtworkURL, initial.ArtistArtworkURL)
	song.EnhancedHLS = firstNonEmpty(song.EnhancedHLS, initial.EnhancedHLS)
	song.ExtendedAssetURLsResolved = song.ExtendedAssetURLsResolved || initial.ExtendedAssetURLsResolved
	song.AlbumID = firstNonEmpty(song.AlbumID, initial.AlbumID)
	song.ArtistID = firstNonEmpty(song.ArtistID, initial.ArtistID)

	// Collection resolves have more authoritative album-wide values than the
	// individual song relationship, especially disc and track totals.
	song.AlbumArtist = firstNonEmpty(initial.AlbumArtist, song.AlbumArtist)
	if len(initial.AlbumArtists) > 0 {
		song.AlbumArtists = append([]string(nil), initial.AlbumArtists...)
	}
	song.AlbumArtistID = firstNonEmpty(initial.AlbumArtistID, song.AlbumArtistID)
	song.AlbumArtworkURL = firstNonEmpty(initial.AlbumArtworkURL, song.AlbumArtworkURL)
	song.AlbumArtistArtworkURL = firstNonEmpty(initial.AlbumArtistArtworkURL, song.AlbumArtistArtworkURL)
	song.AlbumRelease = firstNonEmpty(initial.AlbumRelease, song.AlbumRelease)
	song.Copyright = firstNonEmpty(initial.Copyright, song.Copyright)
	song.RecordLabel = firstNonEmpty(initial.RecordLabel, song.RecordLabel)
	song.UPC = firstNonEmpty(initial.UPC, song.UPC)
	if initial.TrackCount > 0 {
		song.TrackCount = initial.TrackCount
	}
	if initial.DiscCount > 0 {
		song.DiscCount = initial.DiscCount
	}
	return song
}

func preserveCollectionTrackContext(song, initial applemusic.Song) applemusic.Song {
	song.AlbumID = firstNonEmpty(initial.AlbumID, song.AlbumID)
	song.AlbumName = firstNonEmpty(initial.AlbumName, song.AlbumName)
	song.AlbumArtist = firstNonEmpty(initial.AlbumArtist, song.AlbumArtist)
	if initial.AlbumID != "" || initial.AlbumArtist != "" || len(initial.AlbumArtists) > 0 {
		// Keep the collection album's own structured album artist list,
		// including an empty list on compilations so a multi-artist default
		// album from SongMetadata cannot leak onto "Various Artists".
		song.AlbumArtists = append([]string(nil), initial.AlbumArtists...)
	}
	song.ArtworkURL = firstNonEmpty(initial.ArtworkURL, song.ArtworkURL)
	if initial.TrackNumber > 0 {
		song.TrackNumber = initial.TrackNumber
	}
	if initial.DiscNumber > 0 {
		song.DiscNumber = initial.DiscNumber
	}
	return song
}

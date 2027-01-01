package media

import (
	"context"
	"fmt"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"

	"amdl/internal/applemusic"
	"amdl/internal/logging"
)

const (
	// metadataPrefetchWaveSize matches applemusic.CatalogClient's 64-ID
	// SongsBatch chunk size so each prefetch wave maps cleanly to one song
	// batch request and Wave 0 gates job startup on a single batch round-trip.
	metadataPrefetchWaveSize = 64
)

type albumMetadataResult struct {
	done  chan struct{}
	album applemusic.Collection
	err   error
	// retryOnMiss marks a batch-prefetch placeholder that ended without an
	// album (omitted by AlbumsBatch, batch error/cancel, or panic) so
	// concurrent r.album waiters fall back to a fresh single-album read
	// instead of accepting an empty Collection with err == nil.
	retryOnMiss bool
}

type prefetchPanic struct {
	value any
	stack []byte
}

func (p *prefetchPanic) Error() string {
	if len(p.stack) == 0 {
		return fmt.Sprintf("metadata prefetch panic: %v", p.value)
	}
	return fmt.Sprintf("metadata prefetch panic: %v\n%s", p.value, p.stack)
}

type songBatchCatalog interface {
	SongsBatch(ctx context.Context, storefront string, ids []string) (map[string]applemusic.Song, error)
}

type albumBatchCatalog interface {
	AlbumsBatch(ctx context.Context, storefront string, ids []string) (map[string]applemusic.Collection, error)
}

type progressiveAlbumCatalog interface {
	AlbumsBatchReady(ctx context.Context, storefront string, ids []string, ready func(string, applemusic.Collection)) error
}

// trackMetadataResolver lives for one job. It batches song and album reads when
// the underlying catalog supports batch endpoints, while keeping per-track
// fallback and coalescing album enrichment shared by playlist tracks.
// Album and artist jobs already carry that enrichment in their resolved track
// values, so those paths never read the same album again here.
type trackMetadataResolver struct {
	downloader *Downloader
	storefront string

	mu       sync.Mutex
	songs    map[string]applemusic.Song
	albums   map[string]*albumMetadataResult
	waveWait map[string]chan struct{}
	wavePos  map[string]int
	cursor   int
	wakeCh   chan struct{}
	bgPanic  *prefetchPanic

	// Only the lightweight consumer counts span the plan. Multiple slots
	// and retries share one song; each resident song pins its album once.
	remaining  map[string]int
	albumRefs  map[string]int
	idleAlbums []string
}

func newTrackMetadataResolver(d *Downloader, storefront string) *trackMetadataResolver {
	return &trackMetadataResolver{
		downloader: d,
		storefront: storefront,
		songs:      make(map[string]applemusic.Song),
		albums:     make(map[string]*albumMetadataResult),
	}
}

// planTrack runs before workers or prefetch start. Count even early adoptions:
// a file can disappear or require a sidecar repair after the initial stat.
func (r *trackMetadataResolver) planTrack(id string) {
	if r.remaining == nil {
		r.remaining = make(map[string]int)
		r.albumRefs = make(map[string]int)
	}
	r.remaining[id]++
}

// releaseTrack is paired with one terminal item, not one metadata attempt.
func (r *trackMetadataResolver) releaseTrack(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.remaining[id] == 0 {
		return
	}
	r.remaining[id]--
	if r.remaining[id] != 0 {
		return
	}
	delete(r.remaining, id)
	delete(r.waveWait, id)
	delete(r.wavePos, id)
	albumID := r.songs[id].AlbumID
	delete(r.songs, id)
	if albumID != "" {
		r.albumRefs[albumID]--
		if r.albumRefs[albumID] == 0 {
			delete(r.albumRefs, albumID)
			r.idleAlbumLocked(albumID)
		}
	}
	if len(r.remaining) == 0 {
		clear(r.albums)
		r.idleAlbums = nil
	}
}

// A playlist stub often lacks its AlbumID until SongsBatch returns. Keep
// one wave of unreferenced albums across that gap. Never evict an in-flight
// coalescing barrier or an album pinned by an outstanding song.
func (r *trackMetadataResolver) idleAlbumLocked(id string) {
	p := r.albums[id]
	if r.remaining == nil || r.albumRefs[id] != 0 || p == nil {
		return
	}
	select {
	case <-p.done:
	default:
		return
	}
	if len(r.idleAlbums) == metadataPrefetchWaveSize {
		delete(r.albums, r.idleAlbums[0])
		r.idleAlbums = r.idleAlbums[1:]
	}
	r.idleAlbums = append(r.idleAlbums, id)
}

func (r *trackMetadataResolver) cacheSongLocked(id string, song applemusic.Song) bool {
	if r.remaining != nil {
		// An early skip can finish while its wave is still being fetched.
		if r.remaining[id] == 0 {
			return false
		}
		if albumID := song.AlbumID; albumID != "" {
			if r.albumRefs[albumID] == 0 && r.albums[albumID] != nil {
				if i := slices.Index(r.idleAlbums, albumID); i >= 0 {
					r.idleAlbums = slices.Delete(r.idleAlbums, i, i+1)
				}
			}
			r.albumRefs[albumID]++
		}
	}
	r.songs[id] = song
	return true
}

// canReuseResolvedTrack reports whether initial already carries every catalog
// field a track run needs (including the extendedAssetUrls check from Album /
// AlbumsBatch), so SongsBatch and SongMetadata can be skipped.
func canReuseResolvedTrack(initial applemusic.Song, collectionType applemusic.URLType) bool {
	if strings.TrimSpace(initial.Name) == "" {
		return false
	}
	if applemusic.IsLibrarySongID(initial.ID) {
		return true
	}
	if initial.IsMusicVideo() || collectionType == applemusic.TypeVideo {
		switch collectionType {
		case applemusic.TypeVideo:
			return true
		case applemusic.TypeAlbum, applemusic.TypeArtist:
			return strings.TrimSpace(initial.ArtworkURL) != ""
		default:
			return false
		}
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

func (r *trackMetadataResolver) collectPrefetchSongIDs(tracks []applemusic.Song, collectionType applemusic.URLType) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	ids := make([]string, 0, len(tracks))
	seen := make(map[string]struct{}, len(tracks))
	for _, t := range tracks {
		if t.ID == "" || t.IsMusicVideo() || applemusic.IsLibrarySongID(t.ID) || canReuseResolvedTrack(t, collectionType) {
			continue
		}
		if _, cached := r.songs[t.ID]; cached {
			continue
		}
		if _, planned := r.waveWait[t.ID]; planned {
			continue
		}
		if _, dup := seen[t.ID]; dup {
			continue
		}
		seen[t.ID] = struct{}{}
		ids = append(ids, t.ID)
	}
	return ids
}

func (r *trackMetadataResolver) prefetchSongIDs(ctx context.Context, bc songBatchCatalog, ids []string) []applemusic.Song {
	if len(ids) == 0 || ctx.Err() != nil {
		return nil
	}
	r.mu.Lock()
	missing := make([]string, 0, len(ids))
	for _, id := range ids {
		if _, cached := r.songs[id]; !cached && (r.remaining == nil || r.remaining[id] > 0) {
			missing = append(missing, id)
		}
	}
	r.mu.Unlock()
	if len(missing) == 0 {
		return nil
	}
	fetched, err := bc.SongsBatch(ctx, r.storefront, missing)
	if len(fetched) == 0 || (err != nil && ctx.Err() != nil) {
		return nil
	}
	out := make([]applemusic.Song, 0, len(fetched))
	r.mu.Lock()
	for _, id := range missing {
		s, ok := fetched[id]
		if !ok || !r.cacheSongLocked(id, s) {
			continue
		}
		out = append(out, s)
	}
	if r.remaining == nil && len(out) < len(fetched) {
		for id, s := range fetched {
			if _, exists := r.songs[id]; exists {
				continue
			}
			r.songs[id] = s
			out = append(out, s)
		}
	}
	r.mu.Unlock()
	r.downloader.noteTargetCatalogTracks(r.storefront, out)
	return out
}

// prefetchWave installs album placeholders before releasing any workers.
// Only a catalog with incremental delivery can finish the wave in the
// background while each worker joins its own album.
func (r *trackMetadataResolver) prefetchWave(ctx context.Context, bc songBatchCatalog, ids []string, includeAlbums bool) func(context.Context) {
	fetched := r.prefetchSongIDs(ctx, bc, ids)
	if !includeAlbums {
		return nil
	}
	return r.prepareAlbums(ctx, fetched, true)
}

func (r *trackMetadataResolver) advanceCursorLocked(pos int) {
	if pos <= r.cursor {
		return
	}
	r.cursor = pos
	if r.wakeCh != nil {
		select {
		case r.wakeCh <- struct{}{}:
		default:
		}
	}
}

// startPrefetchPipeline uses one bounded prefetcher. Workers wait for their
// song wave and then their own album, avoiding speculative single reads.
// Callers must defer the returned stop function.
func (r *trackMetadataResolver) startPrefetchPipeline(ctx context.Context, tracks []applemusic.Song, collectionType applemusic.URLType, includeAlbums bool, lookaheadLimit int) func() {
	noop := func() {}
	if len(tracks) <= 1 || r.downloader == nil || r.downloader.catalog == nil {
		return noop
	}
	bc, ok := r.downloader.catalog.(songBatchCatalog)
	if !ok {
		return noop
	}
	ids := r.collectPrefetchSongIDs(tracks, collectionType)
	if len(ids) <= 1 {
		return noop
	}

	waveCount := (len(ids) + metadataPrefetchWaveSize - 1) / metadataPrefetchWaveSize
	waves := make([][]string, waveCount)
	for w := range waveCount {
		start := w * metadataPrefetchWaveSize
		end := min(start+metadataPrefetchWaveSize, len(ids))
		waves[w] = ids[start:end]
	}

	// If some tracks are already complete, let those workers start during
	// the first song request. Otherwise avoid spawning a goroutine for a
	// single synchronous wave.
	firstBackground := 0
	var firstAlbums func(context.Context)
	if !slices.ContainsFunc(tracks, func(t applemusic.Song) bool {
		return canReuseResolvedTrack(t, collectionType)
	}) {
		firstAlbums = r.prefetchWave(ctx, bc, waves[0], includeAlbums)
		firstBackground = 1
		if firstAlbums == nil && (waveCount == 1 || ctx.Err() != nil) {
			return noop
		}
	}

	// Bound how far ahead of the worker cursor the background prefetcher runs:
	// at most max(2*64, 2*lookaheadLimit) tracks ahead. A wave covering
	// [waveStart, waveStart+64) fits within [cursor, cursor+window) when
	// waveStart <= cursor + (window - 64). Because window >= 2*64, Wave 1
	// (waveStart == 64) begins immediately at cursor == 0 while Wave 2+ wait
	// until workers advance into earlier waves.
	window := max(2*metadataPrefetchWaveSize, 2*lookaheadLimit)
	windowAhead := window - metadataPrefetchWaveSize

	doneChs := make([]chan struct{}, waveCount)
	for w := firstBackground; w < waveCount; w++ {
		doneChs[w] = make(chan struct{})
	}
	wakeCh := make(chan struct{}, 1)

	r.mu.Lock()
	if r.waveWait == nil {
		r.waveWait = make(map[string]chan struct{}, len(ids)-firstBackground*len(waves[0]))
	}
	if r.wavePos == nil {
		r.wavePos = make(map[string]int, len(ids))
	}
	r.cursor = 0
	r.wakeCh = wakeCh
	for pos, id := range ids {
		r.wavePos[id] = pos
		if w := pos / metadataPrefetchWaveSize; w >= firstBackground {
			r.waveWait[id] = doneChs[w]
		}
	}
	r.mu.Unlock()

	bgCtx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		closedFrom := firstBackground
		defer func() {
			if p := recover(); p != nil {
				r.recordPrefetchPanic(p)
			}
			for w := closedFrom; w < len(doneChs); w++ {
				close(doneChs[w])
			}
		}()
		if firstAlbums != nil {
			firstAlbums(bgCtx)
		}
		for w := firstBackground; w < waveCount; w++ {
			waveStart := w * metadataPrefetchWaveSize
			for {
				r.mu.Lock()
				ready := waveStart <= r.cursor+windowAhead
				r.mu.Unlock()
				if ready {
					break
				}
				select {
				case <-bgCtx.Done():
					return
				case <-wakeCh:
				}
			}
			if bgCtx.Err() != nil {
				return
			}
			finishAlbums := r.prefetchWave(bgCtx, bc, waves[w], includeAlbums)
			close(doneChs[w])
			closedFrom = w + 1
			if finishAlbums != nil {
				finishAlbums(bgCtx)
			}
		}
	}()

	var stopOnce sync.Once
	return func() {
		stopOnce.Do(func() {
			cancel()
			wg.Wait()
			r.mu.Lock()
			bgPanic := r.bgPanic
			r.mu.Unlock()
			if bgPanic != nil {
				panic(bgPanic)
			}
		})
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
	ids := r.collectPrefetchSongIDs(tracks, collectionType)
	if len(ids) <= 1 {
		return nil
	}
	return r.prefetchSongIDs(ctx, bc, ids)
}

// prefetchAlbums batch-fetches albums in chunks of 12 (for playlists/stations
// whose tracks need album enrichment) when the catalog supports AlbumsBatch.
func (r *trackMetadataResolver) prefetchAlbums(ctx context.Context, songs []applemusic.Song) {
	r.prefetchAlbumsBatch(ctx, songs, false)
}

func (r *trackMetadataResolver) prefetchAlbumsBatch(ctx context.Context, songs []applemusic.Song, allowSingle bool) {
	if finish := r.prepareAlbums(ctx, songs, allowSingle); finish != nil {
		finish(ctx)
	}
}

func (r *trackMetadataResolver) prepareAlbums(ctx context.Context, songs []applemusic.Song, allowSingle bool) func(context.Context) {
	minCount := 2
	if allowSingle {
		minCount = 1
	}
	if len(songs) < minCount || ctx.Err() != nil || r.downloader == nil || r.downloader.catalog == nil {
		return nil
	}
	bc, ok := r.downloader.catalog.(albumBatchCatalog)
	if !ok {
		return nil
	}
	r.mu.Lock()
	ids := make([]string, 0, len(songs))
	seen := make(map[string]struct{}, len(songs))
	for _, s := range songs {
		if s.AlbumID == "" || (r.remaining != nil && r.albumRefs[s.AlbumID] == 0) {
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
	if len(ids) < minCount {
		r.mu.Unlock()
		return nil
	}
	pending := make(map[string]*albumMetadataResult, len(ids))
	for _, id := range ids {
		p := &albumMetadataResult{done: make(chan struct{})}
		r.albums[id] = p
		pending[id] = p
	}
	r.mu.Unlock()

	// One album cannot benefit from incremental delivery.
	progressive, ok := bc.(progressiveAlbumCatalog)
	if ok && len(ids) > 1 {
		return func(ctx context.Context) {
			defer r.finishAlbumBatch(pending)
			// Best effort: omitted or failed albums fall back to the normal
			// coalesced Album read, including after a partial batch error.
			span := logging.BeginPerfSpan(ctx, r.downloader.logger, "prefetch_albums", "albums", len(ids))
			ctx, trace := span.TraceCatalog(ctx)
			start := time.Now()
			firstReady := -1.0
			err := progressive.AlbumsBatchReady(ctx, r.storefront, ids, func(id string, album applemusic.Collection) {
				if firstReady < 0 {
					firstReady = logging.RoundMS(time.Since(start))
				}
				r.publishAlbum(pending, id, album)
			})
			trace()
			span.End("first_ready_ms", firstReady, "missing", len(pending), "failed", err != nil)
		}
	}

	defer r.finishAlbumBatch(pending)
	fetched, err := bc.AlbumsBatch(ctx, r.storefront, ids)
	if err == nil || ctx.Err() == nil {
		for id, album := range fetched {
			r.publishAlbum(pending, id, album)
		}
	}
	return nil
}

// The prefetcher alone owns pending. Each successful publication removes
// one entry so error, cancellation and panic cleanup only wake misses.
func (r *trackMetadataResolver) publishAlbum(pending map[string]*albumMetadataResult, id string, album applemusic.Collection) {
	p := pending[id]
	if p == nil {
		return
	}
	delete(pending, id)
	r.mu.Lock()
	p.album = album
	close(p.done)
	r.idleAlbumLocked(id)
	r.mu.Unlock()
}

func (r *trackMetadataResolver) recordPrefetchPanic(value any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.bgPanic == nil {
		r.bgPanic = &prefetchPanic{value: value, stack: debug.Stack()}
	}
}

// Record failures before waking waiters. They can already be inside album,
// past the song wave barrier, when the background prefetcher panics.
func (r *trackMetadataResolver) finishAlbumBatch(pending map[string]*albumMetadataResult) {
	if p := recover(); p != nil {
		r.recordPrefetchPanic(p)
		defer panic(p)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for id, p := range pending {
		if r.albums[id] == p {
			delete(r.albums, id)
		}
		p.retryOnMiss = true
		close(p.done)
	}
}

func (r *trackMetadataResolver) song(ctx context.Context, initial applemusic.Song, collectionType applemusic.URLType) (applemusic.Song, error) {
	// Reuse already-complete track metadata from single-song resolves and
	// album/artist resolves fetched with extend[songs]=extendedAssetUrls.
	// The name guard retains a defensive fallback for callers that provide
	// only an Adam ID or unresolved track stub.
	if canReuseResolvedTrack(initial, collectionType) {
		return initial, nil
	}
	if initial.IsMusicVideo() || collectionType == applemusic.TypeVideo {
		if mc, ok := r.downloader.catalog.(musicVideoCatalog); ok && initial.ID != "" {
			mv, err := mc.MusicVideo(ctx, r.storefront, initial.ID)
			if err != nil {
				return applemusic.Song{}, err
			}
			mv.Kind = applemusic.TypeVideo
			return mergeResolvedSong(mv, initial), nil
		}
		initial.Kind = applemusic.TypeVideo
		return initial, nil
	}

	r.mu.Lock()
	if r.bgPanic != nil {
		p := r.bgPanic
		r.mu.Unlock()
		panic(p)
	}
	if pos, ok := r.wavePos[initial.ID]; ok {
		r.advanceCursorLocked(pos)
	}
	waitCh := r.waveWait[initial.ID]
	var (
		song       applemusic.Song
		prefetched bool
	)
	if waitCh == nil {
		song, prefetched = r.songs[initial.ID]
	}
	r.mu.Unlock()
	if waitCh != nil {
		select {
		case <-ctx.Done():
			r.mu.Lock()
			bgPanic := r.bgPanic
			r.mu.Unlock()
			if bgPanic != nil {
				panic(bgPanic)
			}
			return applemusic.Song{}, ctx.Err()
		case <-waitCh:
		}
		r.mu.Lock()
		bgPanic := r.bgPanic
		song, prefetched = r.songs[initial.ID]
		r.mu.Unlock()
		if bgPanic != nil {
			panic(bgPanic)
		}
		if err := ctx.Err(); err != nil {
			return applemusic.Song{}, err
		}
	}
	if !prefetched {
		// CatalogClient owns the process-wide Apple request gate; do not layer a
		// second metadata limiter here or a track could hold one global resource
		// while waiting for another.
		var err error
		if applemusic.IsLibrarySongID(initial.ID) {
			song, err = r.downloader.readLibrarySong(ctx, r.storefront, initial.ID)
		} else {
			song, err = r.downloader.catalog.SongMetadata(ctx, r.storefront, initial.ID)
			if err == nil {
				r.downloader.noteTargetCatalogTracks(r.storefront, []applemusic.Song{song})
			}
		}
		if err != nil {
			return applemusic.Song{}, err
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
		return song, nil
	}

	// Playlist and station track payloads do not carry the collection-level
	// album fields available to album and artist resolves (station tracks come
	// from the rolling next-tracks feed, whose album relationship lacks
	// per-track disc totals and the album artist id). Preserve Song's
	// historical best-effort enrichment, but share one album read across
	// every concurrent worker and all tracks in the active window.
	album, err := r.album(ctx, song.AlbumID)
	if err == nil && len(album.Tracks) > 0 {
		song = applemusic.EnrichWithAlbum(song, album)
	}
	return song, nil
}

func (r *trackMetadataResolver) album(ctx context.Context, albumID string) (applemusic.Collection, error) {
	for {
		r.mu.Lock()
		if p := r.bgPanic; p != nil {
			r.mu.Unlock()
			panic(p)
		}
		if pending, ok := r.albums[albumID]; ok {
			r.mu.Unlock()
			select {
			case <-ctx.Done():
				return applemusic.Collection{}, ctx.Err()
			case <-pending.done:
				if pending.retryOnMiss {
					if err := ctx.Err(); err != nil {
						return applemusic.Collection{}, err
					}
					continue
				}
				return pending.album, pending.err
			}
		}
		pending := &albumMetadataResult{done: make(chan struct{})}
		r.albums[albumID] = pending
		r.mu.Unlock()

		settled := false
		defer func() {
			if settled {
				return
			}
			r.mu.Lock()
			if r.albums[albumID] == pending {
				delete(r.albums, albumID)
			}
			pending.retryOnMiss = true
			close(pending.done)
			r.mu.Unlock()
		}()

		if applemusic.IsLibraryAlbumID(albumID) {
			pending.album, pending.err = r.downloader.readLibraryAlbum(ctx, r.storefront, albumID)
		} else {
			pending.album, pending.err = r.downloader.catalog.Album(ctx, r.storefront, albumID)
		}
		r.mu.Lock()
		if pending.err != nil && r.albums[albumID] == pending {
			// Do not retain transient failures for the whole job. Concurrent callers
			// still share this result, while a later track may try the album again.
			delete(r.albums, albumID)
		}
		settled = true
		close(pending.done)
		r.idleAlbumLocked(albumID)
		r.mu.Unlock()
		return pending.album, pending.err
	}
}

func (r *trackMetadataResolver) albumTrackCount(albumID string) int {
	if r == nil || albumID == "" {
		return 0
	}
	r.mu.Lock()
	pending, ok := r.albums[albumID]
	r.mu.Unlock()
	if !ok {
		return 0
	}
	select {
	case <-pending.done:
		if pending.err != nil {
			return 0
		}
		return pending.album.TrackCount
	default:
		return 0
	}
}

func mergeResolvedSong(song, initial applemusic.Song) applemusic.Song {
	song.ID = firstNonEmpty(song.ID, initial.ID)
	if song.Kind == "" {
		song.Kind = initial.Kind
	}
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
	song.AppleDigitalMaster = song.AppleDigitalMaster || initial.AppleDigitalMaster
	if len(song.AudioTraits) == 0 && len(initial.AudioTraits) > 0 {
		song.AudioTraits = append([]string(nil), initial.AudioTraits...)
	}
	if song.AlbumID == "" || song.AlbumID == initial.AlbumID {
		song.IsCompilation = song.IsCompilation || initial.IsCompilation
	}
	song.ArtworkURL = firstNonEmpty(song.ArtworkURL, initial.ArtworkURL)
	if strings.TrimSpace(song.ArtistArtworkURL) == "" {
		song.ArtistArtworkURL = initial.ArtistArtworkURL
		song.ArtistArtworkWidth = initial.ArtistArtworkWidth
		song.ArtistArtworkHeight = initial.ArtistArtworkHeight
	} else if (song.ArtistArtworkWidth == 0 || song.ArtistArtworkHeight == 0) &&
		song.ArtistArtworkURL == initial.ArtistArtworkURL {
		song.ArtistArtworkWidth = initial.ArtistArtworkWidth
		song.ArtistArtworkHeight = initial.ArtistArtworkHeight
	}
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
	if strings.TrimSpace(initial.AlbumArtistArtworkURL) != "" {
		sameURL := initial.AlbumArtistArtworkURL == song.AlbumArtistArtworkURL
		song.AlbumArtistArtworkURL = initial.AlbumArtistArtworkURL
		if initial.AlbumArtistArtworkWidth > 0 && initial.AlbumArtistArtworkHeight > 0 {
			song.AlbumArtistArtworkWidth = initial.AlbumArtistArtworkWidth
			song.AlbumArtistArtworkHeight = initial.AlbumArtistArtworkHeight
		} else if !sameURL {
			song.AlbumArtistArtworkWidth = 0
			song.AlbumArtistArtworkHeight = 0
		}
	}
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
	if initial.AlbumID != "" {
		song.IsCompilation = initial.IsCompilation
	}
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

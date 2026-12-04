package applemusic

import (
	"container/list"
	"context"
	"sync"
	"time"

	"amdl/internal/sysproc"
)

const (
	defaultCatalogCacheBytes     int64 = 16 << 20
	constrainedCatalogCacheBytes int64 = 8 << 20
	constrainedCgroupThreshold   int64 = 768 << 20

	searchCacheTTL        = 60 * time.Second
	songCacheTTL          = 2 * time.Minute
	albumCacheTTL         = 2 * time.Minute
	artistCacheTTL        = 5 * time.Minute
	motionArtworkCacheTTL = 30 * time.Minute
)

func catalogCacheLimitBytes() int64 {
	if limit, ok := sysproc.CgroupMemoryLimit(); ok && limit <= constrainedCgroupThreshold {
		return constrainedCatalogCacheBytes
	}
	return defaultCatalogCacheBytes
}

type catalogCacheKey struct {
	kind       string
	storefront string
	language   string
	id         string
}

type catalogCacheEntry struct {
	key       catalogCacheKey
	done      chan struct{}
	cancel    context.CancelFunc
	waiters   int
	complete  bool
	value     any
	err       error
	costBytes int64
	expiresAt time.Time
	element   *list.Element
}

// catalogCache is a process-wide byte-bounded LRU + TTL cache with
// waiter-isolated singleflight coalescing for immutable/short-lived catalog
// reads (songs, albums, artists, motion artwork). Errors are never cached.
type catalogCache struct {
	mu         sync.Mutex
	entries    map[catalogCacheKey]*catalogCacheEntry
	lru        list.List
	totalBytes int64
	maxBytes   int64
	now        func() time.Time
}

func newCatalogCache() *catalogCache {
	return newCatalogCacheWithLimit(catalogCacheLimitBytes())
}

func newCatalogCacheWithLimit(maxBytes int64) *catalogCache {
	if maxBytes <= 0 {
		maxBytes = defaultCatalogCacheBytes
	}
	return &catalogCache{
		entries:  make(map[catalogCacheKey]*catalogCacheEntry),
		maxBytes: maxBytes,
		now:      time.Now,
	}
}

func (c *catalogCache) get(key catalogCacheKey) (any, bool) {
	if c == nil {
		return nil, false
	}
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[key]
	if !ok || !entry.complete {
		return nil, false
	}
	if !now.Before(entry.expiresAt) {
		c.removeLocked(entry)
		return nil, false
	}
	if entry.element != nil {
		c.lru.MoveToBack(entry.element)
	}
	return entry.value, true
}

func (c *catalogCache) put(key catalogCacheKey, value any, costBytes int64, ttl time.Duration) {
	if c == nil || ttl <= 0 {
		return
	}
	if costBytes <= 0 {
		costBytes = 256
	}
	if costBytes > c.maxBytes {
		return
	}
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if existing, ok := c.entries[key]; ok {
		if !existing.complete {
			// Leave an in-flight singleflight alone; its waiters will finish or
			// populate on completion.
			return
		}
		c.removeLocked(existing)
	}
	entry := &catalogCacheEntry{
		key:       key,
		complete:  true,
		value:     value,
		costBytes: costBytes,
		expiresAt: now.Add(ttl),
	}
	entry.element = c.lru.PushBack(entry)
	c.entries[key] = entry
	c.totalBytes += costBytes
	c.evictLocked(now)
}

func (c *catalogCache) do(ctx context.Context, key catalogCacheKey, ttl time.Duration, costFn func(any) int64, fetch func(context.Context) (any, error)) (any, error) {
	if c == nil {
		return fetch(ctx)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	now := c.now()
	c.mu.Lock()
	if entry, ok := c.entries[key]; ok {
		if entry.complete {
			if now.Before(entry.expiresAt) {
				if entry.element != nil {
					c.lru.MoveToBack(entry.element)
				}
				val := entry.value
				c.mu.Unlock()
				return val, nil
			}
			c.removeLocked(entry)
		} else {
			entry.waiters++
			c.mu.Unlock()
			return c.wait(ctx, entry)
		}
	}

	fetchCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	entry := &catalogCacheEntry{
		key:     key,
		done:    make(chan struct{}),
		cancel:  cancel,
		waiters: 1,
	}
	c.entries[key] = entry
	c.mu.Unlock()

	go func() {
		defer cancel()
		val, err := fetch(fetchCtx)
		doneNow := c.now()

		c.mu.Lock()
		entry.value = val
		entry.err = err
		if err == nil && ttl > 0 {
			cost := int64(256)
			if costFn != nil {
				if n := costFn(val); n > 0 {
					cost = n
				}
			}
			if cost <= c.maxBytes && c.entries[key] == entry {
				entry.complete = true
				entry.costBytes = cost
				entry.expiresAt = doneNow.Add(ttl)
				entry.element = c.lru.PushBack(entry)
				c.totalBytes += cost
				c.evictLocked(doneNow)
			} else if c.entries[key] == entry {
				delete(c.entries, key)
			}
		} else if c.entries[key] == entry {
			delete(c.entries, key)
		}
		close(entry.done)
		c.mu.Unlock()
	}()

	return c.wait(ctx, entry)
}

func (c *catalogCache) wait(ctx context.Context, entry *catalogCacheEntry) (any, error) {
	select {
	case <-entry.done:
		return entry.value, entry.err
	case <-ctx.Done():
		c.mu.Lock()
		entry.waiters--
		if entry.waiters == 0 && !entry.complete {
			if c.entries[entry.key] == entry {
				delete(c.entries, entry.key)
			}
			if entry.cancel != nil {
				entry.cancel()
			}
		}
		c.mu.Unlock()
		return nil, ctx.Err()
	}
}

func (c *catalogCache) removeLocked(entry *catalogCacheEntry) {
	if c.entries[entry.key] == entry {
		delete(c.entries, entry.key)
	}
	if entry.element != nil {
		c.lru.Remove(entry.element)
		entry.element = nil
		c.totalBytes -= entry.costBytes
		if c.totalBytes < 0 {
			c.totalBytes = 0
		}
	}
}

func (c *catalogCache) evictLocked(now time.Time) {
	for el := c.lru.Front(); el != nil; {
		next := el.Next()
		entry := el.Value.(*catalogCacheEntry)
		if !now.Before(entry.expiresAt) || c.totalBytes > c.maxBytes {
			c.removeLocked(entry)
			el = next
			continue
		}
		break
	}
	for c.totalBytes > c.maxBytes {
		front := c.lru.Front()
		if front == nil {
			c.totalBytes = 0
			return
		}
		c.removeLocked(front.Value.(*catalogCacheEntry))
	}
}

// flightGroup coalesces concurrent calls for the same key while isolating
// upstream cancellation until every waiter has canceled.
type flightGroup[K comparable, V any] struct {
	mu      sync.Mutex
	entries map[K]*flightCall[V]
}

type flightCall[V any] struct {
	done    chan struct{}
	cancel  context.CancelFunc
	waiters int
	val     V
	err     error
}

func newFlightGroup[K comparable, V any]() *flightGroup[K, V] {
	return &flightGroup[K, V]{entries: make(map[K]*flightCall[V])}
}

func (g *flightGroup[K, V]) do(ctx context.Context, key K, fn func(context.Context) (V, error)) (V, error) {
	var zero V
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	g.mu.Lock()
	if g.entries == nil {
		g.entries = make(map[K]*flightCall[V])
	}
	if call, ok := g.entries[key]; ok {
		call.waiters++
		g.mu.Unlock()
		return g.wait(ctx, key, call)
	}
	callCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	call := &flightCall[V]{done: make(chan struct{}), cancel: cancel, waiters: 1}
	g.entries[key] = call
	g.mu.Unlock()

	go func() {
		defer cancel()
		val, err := fn(callCtx)
		g.mu.Lock()
		call.val = val
		call.err = err
		if g.entries[key] == call {
			delete(g.entries, key)
		}
		close(call.done)
		g.mu.Unlock()
	}()

	return g.wait(ctx, key, call)
}

func (g *flightGroup[K, V]) wait(ctx context.Context, key K, call *flightCall[V]) (V, error) {
	var zero V
	select {
	case <-call.done:
		return call.val, call.err
	case <-ctx.Done():
		g.mu.Lock()
		call.waiters--
		if call.waiters == 0 {
			if g.entries[key] == call {
				delete(g.entries, key)
			}
			call.cancel()
		}
		g.mu.Unlock()
		return zero, ctx.Err()
	}
}

func songCacheBytes(v any) int64 {
	s, ok := v.(Song)
	if !ok {
		return 512
	}
	n := 512 + len(s.ID) + len(s.Name) + len(s.ArtistName) + len(s.AlbumName) + len(s.ComposerName) +
		len(s.ReleaseDate) + len(s.ISRC) + len(s.ContentRating) + len(s.ArtworkURL) + len(s.AlbumArtworkURL) +
		len(s.ArtistArtworkURL) + len(s.EnhancedHLS) + len(s.AlbumID) + len(s.AlbumArtist) +
		len(s.AlbumArtistID) + len(s.AlbumArtistArtworkURL) + len(s.AlbumRelease) + len(s.Copyright) +
		len(s.RecordLabel) + len(s.UPC) + len(s.ArtistID) + len(s.ArtistURL) + len(s.URL)
	for _, a := range s.Artists {
		n += 16 + len(a)
	}
	for _, a := range s.AlbumArtists {
		n += 16 + len(a)
	}
	for _, g := range s.GenreNames {
		n += 16 + len(g)
	}
	for _, t := range s.AudioTraits {
		n += 16 + len(t)
	}
	return int64(n)
}

func collectionCacheBytes(v any) int64 {
	col, ok := v.(Collection)
	if !ok {
		return 1024
	}
	n := int64(512 + len(col.ID) + len(col.Name) + len(col.Artist) + len(col.ArtworkURL) +
		len(col.ArtistID) + len(col.ArtistArtworkURL) + len(col.ArtistURL) + len(col.ReleaseDate) +
		len(col.ContentRating) + len(col.URL) + len(col.ReleaseKind))
	for _, a := range col.Artists {
		n += int64(16 + len(a))
	}
	for _, g := range col.GenreNames {
		n += int64(16 + len(g))
	}
	for _, t := range col.AudioTraits {
		n += int64(16 + len(t))
	}
	for _, tr := range col.Tracks {
		n += songCacheBytes(tr)
	}
	return n
}

func artistCacheBytes(v any) int64 {
	a, ok := v.(Artist)
	if !ok {
		return 256
	}
	n := 256 + len(a.ID) + len(a.Name) + len(a.URL) + len(a.ArtworkURL)
	for _, g := range a.GenreNames {
		n += 16 + len(g)
	}
	return int64(n)
}

func motionCacheBytes(v any) int64 {
	m, ok := v.(MotionArtwork)
	if !ok {
		return 256
	}
	return int64(256 + len(m.Square) + len(m.Tall))
}

func searchResultsCacheBytes(v any) int64 {
	r, ok := v.(SearchResults)
	if !ok {
		return 1024
	}
	n := int64(256)
	for _, s := range r.Songs {
		n += songCacheBytes(s)
	}
	for _, a := range r.Albums {
		n += collectionCacheBytes(a)
	}
	for _, p := range r.Playlists {
		n += collectionCacheBytes(p)
	}
	for _, a := range r.Artists {
		n += artistCacheBytes(a)
	}
	n += int64(len(r.NextOffset) * 32)
	for _, m := range r.InLibrary {
		n += int64(32 + len(m)*32)
	}
	return n
}

func songSliceCacheBytes(v any) int64 {
	songs, ok := v.([]Song)
	if !ok {
		return 256
	}
	n := int64(128)
	for _, s := range songs {
		n += songCacheBytes(s)
	}
	return n
}

func cloneStrings(in []string) []string {
	if len(in) == 0 {
		return in
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}

func cloneSong(s Song) Song {
	s.Artists = cloneStrings(s.Artists)
	s.GenreNames = cloneStrings(s.GenreNames)
	s.AlbumArtists = cloneStrings(s.AlbumArtists)
	s.AudioTraits = cloneStrings(s.AudioTraits)
	return s
}

func cloneCollection(c Collection) Collection {
	c.Artists = cloneStrings(c.Artists)
	c.GenreNames = cloneStrings(c.GenreNames)
	c.AudioTraits = cloneStrings(c.AudioTraits)
	if len(c.Tracks) > 0 {
		tracks := make([]Song, len(c.Tracks))
		for i, tr := range c.Tracks {
			tracks[i] = cloneSong(tr)
		}
		c.Tracks = tracks
	}
	return c
}

func cloneArtist(a Artist) Artist {
	a.GenreNames = cloneStrings(a.GenreNames)
	return a
}

func cloneSearchResults(r SearchResults) SearchResults {
	if len(r.Songs) > 0 {
		songs := make([]Song, len(r.Songs))
		for i, s := range r.Songs {
			songs[i] = cloneSong(s)
		}
		r.Songs = songs
	}
	if len(r.Albums) > 0 {
		albums := make([]Collection, len(r.Albums))
		for i, a := range r.Albums {
			albums[i] = cloneCollection(a)
		}
		r.Albums = albums
	}
	if len(r.Playlists) > 0 {
		playlists := make([]Collection, len(r.Playlists))
		for i, p := range r.Playlists {
			playlists[i] = cloneCollection(p)
		}
		r.Playlists = playlists
	}
	if len(r.Artists) > 0 {
		artists := make([]Artist, len(r.Artists))
		for i, a := range r.Artists {
			artists[i] = cloneArtist(a)
		}
		r.Artists = artists
	}
	if r.NextOffset != nil {
		next := make(map[SearchType]int, len(r.NextOffset))
		for k, v := range r.NextOffset {
			next[k] = v
		}
		r.NextOffset = next
	}
	if r.InLibrary != nil {
		inLib := make(map[SearchType]map[string]bool, len(r.InLibrary))
		for group, ids := range r.InLibrary {
			if ids == nil {
				continue
			}
			cp := make(map[string]bool, len(ids))
			for id, in := range ids {
				cp[id] = in
			}
			inLib[group] = cp
		}
		r.InLibrary = inLib
	}
	return r
}

func cloneSongSlice(in []Song) []Song {
	if len(in) == 0 {
		return nil
	}
	out := make([]Song, len(in))
	for i, s := range in {
		out[i] = cloneSong(s)
	}
	return out
}

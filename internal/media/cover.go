package media

import (
	"bytes"
	"container/list"
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"amdl/internal/applemusic"
	"amdl/internal/limits"
	"amdl/internal/logging"
)

type coverCacheKey struct {
	url    string
	format string
	size   string
}

type coverCacheResult struct {
	key       coverCacheKey
	done      chan struct{}
	cancel    context.CancelFunc
	waiters   int
	data      []byte
	err       error
	complete  bool
	cacheable bool
	element   *list.Element
	lastEvent *applemusic.CoverEvent
	listeners map[uint64]func(applemusic.CoverEvent)
	nextSubID uint64
}

type coverFetcher interface {
	FetchCover(context.Context, []string, string, string) ([]byte, error)
}

const (
	defaultCoverCacheBytes     int64 = 64 << 20
	constrainedCoverCacheBytes int64 = 16 << 20
)

func coverCacheLimitBytes() int64 {
	if limits.ConstrainedMemory() {
		return constrainedCoverCacheBytes
	}
	return defaultCoverCacheBytes
}

// coverCache deduplicates and bounds artwork fetches across jobs. Successful
// artwork bytes remain immutable and are shared by embedded and standalone
// cover consumers; failures are removed so retries can try again. In-flight
// fetches stay alive as long as at least one waiter remains, so cancelling one
// job never aborts another job waiting on the same cover.
type coverCache struct {
	fetcher coverFetcher
	budget  time.Duration

	mu         sync.Mutex
	results    map[coverCacheKey]*coverCacheResult
	lru        list.List
	totalBytes int64
	maxBytes   int64
}

func newCoverCache(fetcher coverFetcher) *coverCache {
	return newCoverCacheWithLimit(fetcher, coverCacheLimitBytes())
}

func newCoverCacheWithLimit(fetcher coverFetcher, maxBytes int64) *coverCache {
	return &coverCache{fetcher: fetcher, results: make(map[coverCacheKey]*coverCacheResult), maxBytes: maxBytes}
}

type coverCacheSkipKey struct{}

// withCoverCacheSkip marks a one-shot cover fetch (such as a standalone cover
// whose format/size differs from the embedded rendition) to coalesce with
// concurrent in-flight requests for the same key without retaining the result
// in the LRU cache, so large standalone images cannot evict smaller embedded
// covers reused across every track of an album.
func withCoverCacheSkip(ctx context.Context) context.Context {
	return context.WithValue(ctx, coverCacheSkipKey{}, true)
}

func coverCacheSkipped(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	skip, _ := ctx.Value(coverCacheSkipKey{}).(bool)
	return skip
}

func (d *Downloader) fetchCover(ctx context.Context, artworkURLs []string, format, size string) ([]byte, error) {
	if d.covers == nil {
		return d.catalog.FetchCover(ctx, artworkURLs, format, size)
	}
	return d.covers.fetch(ctx, artworkURLs, format, size)
}

func (c *coverCache) fetch(ctx context.Context, artworkURLs []string, format, size string) ([]byte, error) {
	cacheable := !coverCacheSkipped(ctx)
	budget := c.budget
	if budget <= 0 {
		// Let FetchCover enforce its 25s base budget on idle/stalled edges and
		// extend up to DefaultCoverMaxTotalBudget while body bytes keep flowing.
		budget = applemusic.DefaultCoverMaxTotalBudget
	}
	budgetCtx, cancelBudget := context.WithTimeout(ctx, budget)
	defer cancelBudget()

	var lastErr, timeoutErr error
	tried := false
	for _, artworkURL := range artworkURLs {
		if artworkURL == "" {
			continue
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if budgetCtx.Err() != nil {
			break
		}
		tried = true
		data, err := c.fetchOne(budgetCtx, coverCacheKey{url: artworkURL, format: format, size: size}, cacheable)
		if err == nil {
			return data, nil
		}
		lastErr = err
		if (errors.Is(err, applemusic.ErrCoverTimeout) || errors.Is(err, context.DeadlineExceeded)) && timeoutErr == nil {
			timeoutErr = err
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
	if !tried {
		return nil, fmt.Errorf("no artwork url available")
	}
	if timeoutErr != nil {
		if errors.Is(timeoutErr, applemusic.ErrCoverTimeout) && isNonRetryableError(timeoutErr) {
			return nil, timeoutErr
		}
		return nil, applemusic.WrapCoverTimeout(size, timeoutErr)
	}
	if budgetCtx.Err() != nil {
		return nil, applemusic.WrapCoverTimeout(size, lastErr)
	}
	return nil, lastErr
}

func (c *coverCache) fetchOne(ctx context.Context, key coverCacheKey, cacheable bool) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c.mu.Lock()
	if pending, ok := c.results[key]; ok {
		if pending.complete {
			if pending.element != nil {
				c.lru.MoveToBack(pending.element)
			}
			data, err := pending.data, pending.err
			c.mu.Unlock()
			if err == nil {
				markCoverCacheHit(ctx)
			}
			return data, err
		}
		if cacheable {
			pending.cacheable = true
		}
		pending.waiters++
		subID, initial := c.subscribeLocked(ctx, pending)
		c.mu.Unlock()
		if initial != nil {
			notifyCoverContext(ctx, *initial)
		}
		return c.wait(ctx, pending, subID)
	}
	fetchCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	pending := &coverCacheResult{key: key, done: make(chan struct{}), cancel: cancel, waiters: 1, cacheable: cacheable}
	subID, _ := c.subscribeLocked(ctx, pending)
	c.results[key] = pending
	c.mu.Unlock()

	go c.runFetch(fetchCtx, pending)
	return c.wait(ctx, pending, subID)
}

type coverCacheObserverKey struct{}

type coverCacheHitKey struct{}

// withCoverCacheHitTracker attaches a boolean flag that coverCache sets to true
// when fetchOne returns directly from a completed LRU entry.
func withCoverCacheHitTracker(ctx context.Context, hit *atomic.Bool) context.Context {
	if hit == nil {
		return ctx
	}
	return context.WithValue(ctx, coverCacheHitKey{}, hit)
}

func markCoverCacheHit(ctx context.Context) {
	if ctx == nil {
		return
	}
	if hit, ok := ctx.Value(coverCacheHitKey{}).(*atomic.Bool); ok && hit != nil {
		hit.Store(true)
	}
}

// withCoverCacheObserver attaches a per-waiter CoverEvent callback that
// receives live slow-edge hedge/retry/timeout notifications even when the
// underlying FetchCover is coalesced across multiple tracks in coverCache.
func withCoverCacheObserver(ctx context.Context, fn func(applemusic.CoverEvent)) context.Context {
	if fn == nil {
		return ctx
	}
	return context.WithValue(ctx, coverCacheObserverKey{}, fn)
}

func coverCacheObserverFrom(ctx context.Context) func(applemusic.CoverEvent) {
	if ctx == nil {
		return nil
	}
	fn, _ := ctx.Value(coverCacheObserverKey{}).(func(applemusic.CoverEvent))
	return fn
}

func notifyCoverContext(ctx context.Context, ev applemusic.CoverEvent) {
	if fn := coverCacheObserverFrom(ctx); fn != nil {
		fn(ev)
	}
}

func (c *coverCache) subscribeLocked(ctx context.Context, pending *coverCacheResult) (uint64, *applemusic.CoverEvent) {
	fn := coverCacheObserverFrom(ctx)
	if fn == nil {
		return 0, nil
	}
	pending.nextSubID++
	id := pending.nextSubID
	if pending.listeners == nil {
		pending.listeners = make(map[uint64]func(applemusic.CoverEvent))
	}
	pending.listeners[id] = fn
	var initial *applemusic.CoverEvent
	if pending.lastEvent != nil {
		cp := *pending.lastEvent
		initial = &cp
	}
	return id, initial
}

func (c *coverCache) broadcastEvent(pending *coverCacheResult, ev applemusic.CoverEvent) {
	c.mu.Lock()
	cp := ev
	pending.lastEvent = &cp
	var fns []func(applemusic.CoverEvent)
	for _, fn := range pending.listeners {
		fns = append(fns, fn)
	}
	c.mu.Unlock()
	for _, fn := range fns {
		fn(ev)
	}
}

func (c *coverCache) runFetch(fetchCtx context.Context, pending *coverCacheResult) {
	defer pending.cancel()
	hookedCtx := applemusic.WithCoverProgressHook(fetchCtx, func(ev applemusic.CoverEvent) {
		c.broadcastEvent(pending, ev)
	})
	data, err := c.fetcher.FetchCover(hookedCtx, []string{pending.key.url}, pending.key.format, pending.key.size)
	if err == nil && len(data) > 0 && cap(data)-len(data) > len(data)>>3 {
		// Trim excess backing capacity (e.g. from bytes.Buffer doubling) before
		// retaining or sharing the immutable artwork bytes.
		data = bytes.Clone(data)
	}
	c.mu.Lock()
	pending.data = data
	pending.err = err
	pending.complete = true
	pending.listeners = nil
	fitsCache := err == nil && pending.cacheable && int64(len(data)) <= c.maxBytes
	if !fitsCache {
		if c.results[pending.key] == pending {
			delete(c.results, pending.key)
		}
	} else if c.results[pending.key] == pending {
		pending.element = c.lru.PushBack(pending)
		c.totalBytes += int64(len(data))
		c.evict()
	}
	close(pending.done)
	c.mu.Unlock()
}

func (c *coverCache) wait(ctx context.Context, pending *coverCacheResult, subID uint64) ([]byte, error) {
	unsubscribe := func() {
		if subID == 0 {
			return
		}
		c.mu.Lock()
		delete(pending.listeners, subID)
		c.mu.Unlock()
	}
	select {
	case <-pending.done:
		unsubscribe()
		return pending.data, pending.err
	case <-ctx.Done():
		c.mu.Lock()
		if subID != 0 {
			delete(pending.listeners, subID)
		}
		pending.waiters--
		if pending.waiters == 0 && !pending.complete {
			if c.results[pending.key] == pending {
				delete(c.results, pending.key)
			}
			pending.cancel()
		}
		c.mu.Unlock()
		return nil, ctx.Err()
	}
}

func (c *coverCache) evict() {
	for c.totalBytes > c.maxBytes {
		oldest := c.lru.Front()
		if oldest == nil {
			return
		}
		result := oldest.Value.(*coverCacheResult)
		c.lru.Remove(oldest)
		result.element = nil
		c.totalBytes -= int64(len(result.data))
		if c.results[result.key] == result {
			delete(c.results, result.key)
		}
	}
}

// trackCoverURLs returns artwork URL candidates for a track.
// Playlist and station downloads try the song cover first, then the album
// cover, because their tracks come from different albums.
func trackCoverURLs(song applemusic.Song, collectionType applemusic.URLType) []string {
	if collectionType == applemusic.TypePlaylist || collectionType == applemusic.TypeStation {
		urls := make([]string, 0, 2)
		if song.ArtworkURL != "" {
			urls = append(urls, song.ArtworkURL)
		}
		if song.AlbumArtworkURL != "" && song.AlbumArtworkURL != song.ArtworkURL {
			urls = append(urls, song.AlbumArtworkURL)
		}
		return urls
	}
	if song.ArtworkURL != "" {
		return []string{song.ArtworkURL}
	}
	if song.AlbumArtworkURL != "" {
		return []string{song.AlbumArtworkURL}
	}
	return nil
}

const (
	// maxJobCoverPrefetch caps distinct covers pre-warmed at job T=0ms for
	// playlists/stations/artists so a large multi-album playlist never evicts
	// active covers from the 12-24 MiB coverCache LRU.
	maxJobCoverPrefetch = 4

	// headReserveCoverWaitBudget bounds how long a track waits for an already
	// in-flight cover fetch before opening its staged M4A file. Normal T=0ms
	// prefetches are already warm (0ms wait); a slow CDN edge must never stall
	// audio decryption or block the main download.
	headReserveCoverWaitBudget = 300 * time.Millisecond
)

// peekOrWaitSize returns the cached byte size for the first matching URL in
// artworkURLs. When a fetch for a candidate URL is already in flight in c, it
// waits up to maxWait (bounded by ctx) without joining as a cancellable waiter
// so timing out never aborts the background cover download. Returns 0 when no
// cover is ready in time.
func (c *coverCache) peekOrWaitSize(ctx context.Context, artworkURLs []string, format, size string, maxWait time.Duration) int {
	if c == nil || len(artworkURLs) == 0 {
		return 0
	}
	var (
		inflight *coverCacheResult
		deadline time.Time
	)
	if maxWait > 0 {
		deadline = time.Now().Add(maxWait)
	}
	for _, artworkURL := range artworkURLs {
		if artworkURL == "" {
			continue
		}
		key := coverCacheKey{url: artworkURL, format: format, size: size}
		c.mu.Lock()
		pending, ok := c.results[key]
		if ok && pending.complete {
			if pending.element != nil {
				c.lru.MoveToBack(pending.element)
			}
			n := len(pending.data)
			err := pending.err
			c.mu.Unlock()
			if err == nil && n > 0 {
				return n
			}
			continue
		}
		if ok && !pending.complete && inflight == nil {
			inflight = pending
		}
		c.mu.Unlock()
	}
	if inflight == nil || maxWait <= 0 {
		return 0
	}
	rem := time.Until(deadline)
	if rem <= 0 {
		return 0
	}
	timer := time.NewTimer(rem)
	defer timer.Stop()
	select {
	case <-inflight.done:
		// data and err are published before close(inflight.done).
		if inflight.err == nil && len(inflight.data) > 0 {
			return len(inflight.data)
		}
		return 0
	case <-timer.C:
		return 0
	case <-ctx.Done():
		return 0
	}
}

// prefetchEmbeddedCovers warms Downloader.covers asynchronously at job T=0ms
// (right after collection resolution, before song metadata prefetch, /m3u8
// stream selection, and FairPlay key acquisition) whenever embed_cover is
// enabled. That 600-1500ms window lets track 1 hit coverCache before opening
// its progressive M4A output so head free reservation is sized accurately for
// zero-copy faststart tagging. The returned stop function cancels any still-
// running prefetch goroutines and waits for them to exit.
func (d *Downloader) prefetchEmbeddedCovers(ctx context.Context, collectionType applemusic.URLType, resolved resolvedCollection) func() {
	return d.prefetchEmbeddedCoversForTracks(ctx, collectionType, resolved.Tracks, resolved.ArtworkURL)
}

func (d *Downloader) prefetchEmbeddedCoversForTracks(ctx context.Context, collectionType applemusic.URLType, tracks []applemusic.Song, fallbackArtworkURL string) func() {
	if !d.cfg.Download.EmbedCover || d.cfg.Simulate.Enabled || d.covers == nil || len(tracks) == 0 {
		return func() {}
	}
	capURLs := maxJobCoverPrefetch
	if collectionType == applemusic.TypeAlbum {
		capURLs = 1
	}
	seen := make(map[string]struct{}, capURLs)
	candidates := make([][]string, 0, capURLs)
	for _, track := range tracks {
		urls := trackCoverURLs(track, collectionType)
		if len(urls) == 0 && fallbackArtworkURL != "" {
			urls = []string{fallbackArtworkURL}
		}
		if len(urls) == 0 {
			continue
		}
		primary := urls[0]
		if _, dup := seen[primary]; dup {
			continue
		}
		seen[primary] = struct{}{}
		candidates = append(candidates, urls)
		if len(candidates) >= capURLs {
			break
		}
	}
	if len(candidates) == 0 {
		return func() {}
	}

	prefetchCtx, cancel := context.WithCancel(ctx)
	format, size := d.cfg.Download.EffectiveEmbedCoverFormat(), d.cfg.Download.EffectiveEmbedCoverSize()
	budget := d.covers.budget
	if budget <= 0 {
		budget = applemusic.DefaultCoverMaxTotalBudget
	}
	log := logging.FromContext(ctx, d.logger)
	var wg sync.WaitGroup
	for _, urls := range candidates {
		// Pre-register the primary cover key synchronously so an immediate
		// peekOrWaitSize call never misses an in-flight T=0ms prefetch due to
		// goroutine scheduling latency. Once registered, launch runFetch
		// unconditionally so any track joining pending before prefetchCtx
		// cancels never hangs waiting on an unstarted fetch; refcount cleanup
		// in wait() still cancels the fetch when no waiters remain.
		primaryKey := coverCacheKey{url: urls[0], format: format, size: size}
		var (
			pending  *coverCacheResult
			fetchCtx context.Context
		)
		if prefetchCtx.Err() == nil {
			d.covers.mu.Lock()
			if _, exists := d.covers.results[primaryKey]; !exists {
				var cancelFetch context.CancelFunc
				fetchCtx, cancelFetch = context.WithCancel(context.WithoutCancel(prefetchCtx))
				pending = &coverCacheResult{key: primaryKey, done: make(chan struct{}), cancel: cancelFetch, waiters: 1, cacheable: true}
				d.covers.results[primaryKey] = pending
			}
			d.covers.mu.Unlock()
			if pending != nil {
				go d.covers.runFetch(fetchCtx, pending)
			}
		}

		wg.Add(1)
		go func(urls []string, pending *coverCacheResult) {
			defer wg.Done()
			span := logging.BeginPerfSpan(prefetchCtx, log, "prefetch_cover")
			var (
				data []byte
				err  error
			)
			if pending != nil {
				budgetCtx, cancelBudget := context.WithTimeout(prefetchCtx, budget)
				defer cancelBudget()
				data, err = d.covers.wait(budgetCtx, pending, 0)
				if err != nil && len(urls) > 1 && prefetchCtx.Err() == nil {
					data, err = d.fetchCover(prefetchCtx, urls[1:], format, size)
				}
			} else {
				data, err = d.fetchCover(prefetchCtx, urls, format, size)
			}
			if err != nil {
				span.End("err", err.Error())
				return
			}
			span.End("bytes", len(data))
		}(urls, pending)
	}
	return func() {
		cancel()
		wg.Wait()
	}
}

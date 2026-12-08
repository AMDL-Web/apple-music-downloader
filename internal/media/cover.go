package media

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"amdl/internal/applemusic"
	"amdl/internal/sysproc"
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
	element   *list.Element
	lastEvent *applemusic.CoverEvent
	listeners map[uint64]func(applemusic.CoverEvent)
	nextSubID uint64
}

type coverFetcher interface {
	FetchCover(context.Context, []string, string, string) ([]byte, error)
}

const (
	defaultCoverCacheBytes     int64 = 24 << 20
	constrainedCoverCacheBytes int64 = 12 << 20
	constrainedCgroupThreshold int64 = 768 << 20
)

func coverCacheLimitBytes() int64 {
	if limit, ok := sysproc.CgroupMemoryLimit(); ok && limit <= constrainedCgroupThreshold {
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

func (d *Downloader) fetchCover(ctx context.Context, artworkURLs []string, format, size string) ([]byte, error) {
	if d.covers == nil {
		return d.catalog.FetchCover(ctx, artworkURLs, format, size)
	}
	return d.covers.fetch(ctx, artworkURLs, format, size)
}

func (c *coverCache) fetch(ctx context.Context, artworkURLs []string, format, size string) ([]byte, error) {
	budget := c.budget
	if budget <= 0 {
		budget = applemusic.DefaultCoverTotalBudget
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
		data, err := c.fetchOne(budgetCtx, coverCacheKey{url: artworkURL, format: format, size: size})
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

func (c *coverCache) fetchOne(ctx context.Context, key coverCacheKey) ([]byte, error) {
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
			return data, err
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
	pending := &coverCacheResult{key: key, done: make(chan struct{}), cancel: cancel, waiters: 1}
	subID, _ := c.subscribeLocked(ctx, pending)
	c.results[key] = pending
	c.mu.Unlock()

	go c.runFetch(fetchCtx, pending)
	return c.wait(ctx, pending, subID)
}

type coverCacheObserverKey struct{}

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
	c.mu.Lock()
	pending.data = data
	pending.err = err
	pending.complete = true
	pending.listeners = nil
	if err != nil {
		if c.results[pending.key] == pending {
			delete(c.results, pending.key)
		}
	} else {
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

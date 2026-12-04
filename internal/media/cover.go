package media

import (
	"container/list"
	"context"
	"fmt"
	"sync"

	"amdl/internal/applemusic"
	"amdl/internal/sysproc"
)

type coverCacheKey struct {
	url    string
	format string
	size   string
}

type coverCacheResult struct {
	key      coverCacheKey
	done     chan struct{}
	cancel   context.CancelFunc
	waiters  int
	data     []byte
	err      error
	complete bool
	element  *list.Element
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
	var lastErr error
	tried := false
	for _, artworkURL := range artworkURLs {
		if artworkURL == "" {
			continue
		}
		tried = true
		data, err := c.fetchOne(ctx, coverCacheKey{url: artworkURL, format: format, size: size})
		if err == nil {
			return data, nil
		}
		lastErr = err
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
	if !tried {
		return nil, fmt.Errorf("no artwork url available")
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
		c.mu.Unlock()
		return c.wait(ctx, pending)
	}
	fetchCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	pending := &coverCacheResult{key: key, done: make(chan struct{}), cancel: cancel, waiters: 1}
	c.results[key] = pending
	c.mu.Unlock()

	go c.runFetch(fetchCtx, pending)
	return c.wait(ctx, pending)
}

func (c *coverCache) runFetch(fetchCtx context.Context, pending *coverCacheResult) {
	defer pending.cancel()
	data, err := c.fetcher.FetchCover(fetchCtx, []string{pending.key.url}, pending.key.format, pending.key.size)
	c.mu.Lock()
	pending.data = data
	pending.err = err
	pending.complete = true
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

func (c *coverCache) wait(ctx context.Context, pending *coverCacheResult) ([]byte, error) {
	select {
	case <-pending.done:
		return pending.data, pending.err
	case <-ctx.Done():
		c.mu.Lock()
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

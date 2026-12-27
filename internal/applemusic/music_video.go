package applemusic

import (
	"context"
	"slices"
)

// CachedMusicVideo returns a cloned music video if it is already warm in the
// process-wide cache, without performing any network I/O.
func (c *CatalogClient) CachedMusicVideo(storefront, id string) (Song, bool) {
	if c == nil || c.cache == nil || storefront == "" || id == "" {
		return Song{}, false
	}
	val, ok := c.cache.Get(c.catalogKey("music-video", storefront, id))
	if !ok {
		return Song{}, false
	}
	return cloneSong(val.(Song)), true
}

// MusicVideo reads catalog metadata for a single Apple Music music video via
// GET /v1/catalog/{storefront}/music-videos/{id}, served through the
// process-wide catalog metadata cache.
func (c *CatalogClient) MusicVideo(ctx context.Context, storefront, id string) (Song, error) {
	key := c.catalogKey("music-video", storefront, id)
	load := func() (any, error) {
		return c.cache.Do(ctx, key, songCacheTTL, songCacheBytes, func(fetchCtx context.Context) (any, error) {
			mv, err := c.api.MusicVideo(fetchCtx, storefront, id)
			if err != nil {
				return Song{}, cleanAMPAPIError(err)
			}
			return mv, nil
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

// MusicVideosBatch reads multiple catalog music videos in bounded chunks
// (64 IDs per request), serving already-cached entries from the process-wide
// catalog cache and populating the cache for every returned music video.
func (c *CatalogClient) MusicVideosBatch(ctx context.Context, storefront string, ids []string) (map[string]Song, error) {
	keys := c.batchKeys("music-video", storefront, ids)
	var chunkErr error
	values, err := c.cache.DoBatch(ctx, keys, songCacheTTL, songCacheBytes, func(fetchCtx context.Context, missing []catalogCacheKey) (map[catalogCacheKey]any, error) {
		fetched := make(map[catalogCacheKey]any, len(missing))
		for chunk := range slices.Chunk(catalogIDs(missing), maxCatalogSongBatchSize) {
			videos, err := c.api.MusicVideosBatch(fetchCtx, storefront, chunk)
			if IsNotFound(err) {
				continue
			}
			if err != nil {
				chunkErr = cleanAMPAPIError(err)
				return fetched, wrapBatchError(chunkErr)
			}
			for _, mv := range videos {
				fetched[c.catalogKey("music-video", storefront, mv.ID)] = mv
			}
		}
		return fetched, nil
	})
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

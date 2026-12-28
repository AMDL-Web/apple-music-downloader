package jobs

import (
	"slices"
	"strings"
	"sync"
	"time"

	"amdl/internal/domain"
)

const (
	jobPreviewCacheCap = 512
	jobPreviewCacheTTL = 15 * time.Minute
)

type jobPreviewCacheKey struct {
	kind       string
	storefront string
	id         string
}

type jobPreviewCacheEntry struct {
	meta JobMetadata
	at   time.Time
}

// jobPreviewCache retains authoritative Apple Music display metadata from
// recent browse/search/lookup/recognize reads in memory so newly queued jobs
// start with their artwork, palette, and title already persisted on creation.
type jobPreviewCache struct {
	mu    sync.Mutex
	items map[jobPreviewCacheKey]jobPreviewCacheEntry
	order []jobPreviewCacheKey
}

func normalizePreviewTarget(target JobMetadataTarget) (jobPreviewCacheKey, bool) {
	kind := strings.ToLower(strings.TrimSpace(target.Kind))
	id := strings.TrimSpace(target.ID)
	if kind == "" || id == "" {
		return jobPreviewCacheKey{}, false
	}
	switch kind {
	case string(domain.ResourceAlbum), string(domain.ResourcePlaylist), string(domain.ResourceMusicVideo), "station":
	default:
		return jobPreviewCacheKey{}, false
	}
	return jobPreviewCacheKey{
		kind:       kind,
		storefront: strings.ToLower(strings.TrimSpace(target.Storefront)),
		id:         id,
	}, true
}

func previewMetadataUseful(meta JobMetadata) bool {
	return strings.TrimSpace(meta.Title) != "" || strings.TrimSpace(meta.ArtworkURL) != ""
}

func (c *jobPreviewCache) put(target JobMetadataTarget, meta JobMetadata, now time.Time) {
	key, ok := normalizePreviewTarget(target)
	if !ok || !previewMetadataUseful(meta) {
		return
	}
	meta.Storefront = strings.ToLower(strings.TrimSpace(meta.Storefront))
	if meta.Storefront == "" {
		meta.Storefront = key.storefront
	}
	meta.Title = strings.TrimSpace(meta.Title)
	meta.ArtworkURL = strings.TrimSpace(meta.ArtworkURL)
	meta.ArtistName = strings.TrimSpace(meta.ArtistName)
	meta.ArtistID = strings.TrimSpace(meta.ArtistID)
	meta.ArtistURL = strings.TrimSpace(meta.ArtistURL)
	meta.AlbumName = strings.TrimSpace(meta.AlbumName)
	meta.CuratorName = strings.TrimSpace(meta.CuratorName)
	meta.ReleaseDate = strings.TrimSpace(meta.ReleaseDate)
	meta.Genre = strings.TrimSpace(meta.Genre)
	meta.ContentRating = strings.TrimSpace(meta.ContentRating)

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.items == nil {
		c.items = make(map[jobPreviewCacheKey]jobPreviewCacheEntry)
	}
	putOne := func(k jobPreviewCacheKey) {
		val := meta
		if prev, exists := c.items[k]; exists {
			mergeJobMetadata(&val, prev.meta)
			c.order = slices.DeleteFunc(c.order, func(x jobPreviewCacheKey) bool { return x == k })
		}
		c.items[k] = jobPreviewCacheEntry{meta: val, at: now}
		c.order = append(c.order, k)
	}
	putOne(key)
	if key.storefront != "" {
		putOne(jobPreviewCacheKey{kind: key.kind, id: key.id})
	}
	for len(c.order) > jobPreviewCacheCap {
		oldest := c.order[0]
		c.order = c.order[1:]
		delete(c.items, oldest)
	}
}

func (c *jobPreviewCache) get(target JobMetadataTarget, now time.Time) (JobMetadata, bool) {
	key, ok := normalizePreviewTarget(target)
	if !ok {
		return JobMetadata{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.items) == 0 {
		return JobMetadata{}, false
	}
	lookup := func(k jobPreviewCacheKey) (JobMetadata, bool) {
		entry, exists := c.items[k]
		if !exists {
			return JobMetadata{}, false
		}
		if !entry.at.IsZero() && now.Sub(entry.at) > jobPreviewCacheTTL {
			delete(c.items, k)
			c.order = slices.DeleteFunc(c.order, func(x jobPreviewCacheKey) bool { return x == k })
			return JobMetadata{}, false
		}
		return entry.meta, true
	}
	if meta, hit := lookup(key); hit {
		return meta, true
	}
	if key.storefront != "" {
		return lookup(jobPreviewCacheKey{kind: key.kind, id: key.id})
	}
	return JobMetadata{}, false
}

// RememberPreview caches authoritative Apple Music display metadata from a
// browse, search, lookup, or recognition read so any job later created for
// target starts with its cover and title already populated at creation time.
func (m *Manager) RememberPreview(target JobMetadataTarget, meta JobMetadata) {
	if m == nil {
		return
	}
	m.previewCache.put(target, meta, time.Now().UTC())
}

// mergeJobMetadata fills empty fields of dst from src without clobbering
// already-populated values. Artwork colors are copied only when they belong
// to the same artwork URL (or when dst had no artwork URL yet).
func mergeJobMetadata(dst *JobMetadata, src JobMetadata) {
	if dst.Storefront == "" && src.Storefront != "" {
		dst.Storefront = src.Storefront
	}
	if dst.Title == "" && src.Title != "" {
		dst.Title = src.Title
	}
	sameArtwork := dst.ArtworkURL == "" || src.ArtworkURL == "" || dst.ArtworkURL == src.ArtworkURL
	if dst.ArtworkURL == "" && src.ArtworkURL != "" {
		dst.ArtworkURL = src.ArtworkURL
	}
	if dst.ArtistName == "" && src.ArtistName != "" {
		dst.ArtistName = src.ArtistName
	}
	if dst.ArtistID == "" && src.ArtistID != "" {
		dst.ArtistID = src.ArtistID
	}
	if dst.ArtistURL == "" && src.ArtistURL != "" {
		dst.ArtistURL = src.ArtistURL
	}
	if dst.AlbumName == "" && src.AlbumName != "" {
		dst.AlbumName = src.AlbumName
	}
	if dst.CuratorName == "" && src.CuratorName != "" {
		dst.CuratorName = src.CuratorName
	}
	if dst.ReleaseDate == "" && src.ReleaseDate != "" {
		dst.ReleaseDate = src.ReleaseDate
	}
	if dst.Genre == "" && src.Genre != "" {
		dst.Genre = src.Genre
	}
	if dst.DurationMS == 0 && src.DurationMS > 0 {
		dst.DurationMS = src.DurationMS
	}
	if dst.ContentRating == "" && src.ContentRating != "" {
		dst.ContentRating = src.ContentRating
	}
	if dst.ReleaseTrackCount == 0 && src.ReleaseTrackCount > 0 {
		dst.ReleaseTrackCount = src.ReleaseTrackCount
	}
	if sameArtwork && dst.ArtworkColors.Bg == "" && src.ArtworkColors.Bg != "" {
		dst.ArtworkColors = src.ArtworkColors
	}
}

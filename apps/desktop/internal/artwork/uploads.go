package artwork

import (
	"bytes"
	"context"
	"crypto/sha256"
	"slices"
	"sync"
	"weak"

	"github.com/egoist/mygo/ui"
)

// Music library uploads can have a different signed URL for every song
// on an album. Match only identical response bodies, after a successful
// fetch. Keep a small window of compressed originals, not a second cache
// of decoded covers. Decode workers can join an in-flight match.
type uploads struct {
	mu       sync.Mutex
	recent   []*upload
	byDigest map[rawDigest][]*upload
}

type upload struct {
	original []byte
	digest   rawDigest
	limit    int
	ready    chan struct{}
	// Written by the decoder before closing ready.
	bitmap weak.Pointer[ui.Bitmap]
	thumb  weak.Pointer[ui.Bitmap]
	full   bool
}

func (u *uploads) reset() {
	u.mu.Lock()
	u.recent = nil
	clear(u.byDigest)
	u.mu.Unlock()
}

// dropBitmap removes decoded uploads that lost their last cover reference.
// A browser upgrade can still use the old bitmap as its thumbnail. Remove
// those uploads only when we are actually releasing the thumbnail's pixels.
// Unfinished records are skipped (their ready channel is still open) and
// published record fields stay immutable for any goroutine that already joined
// before removal; Cache.releasedSet intercepts late publishes on the UI thread.
func (u *uploads) dropBitmap(bm *ui.Bitmap, releasePixels bool) {
	if bm == nil {
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	u.recent = slices.DeleteFunc(u.recent, func(r *upload) bool {
		select {
		case <-r.ready:
		default:
			return false
		}
		if r.bitmap.Value() != bm && !(releasePixels && r.thumb.Value() == bm) {
			return false
		}
		u.removeIndexLocked(r)
		return true
	})
}

func (u *uploads) removeIndexLocked(target *upload) {
	bucket := u.byDigest[target.digest]
	if idx := slices.Index(bucket, target); idx >= 0 {
		bucket = slices.Delete(bucket, idx, idx+1)
		if len(bucket) == 0 {
			delete(u.byDigest, target.digest)
		} else {
			u.byDigest[target.digest] = bucket
		}
	}
}

func (u *uploads) find(data []byte, limit int) (*upload, bool) {
	digest := rawDigest{sum: sha256.Sum256(data), len: len(data)}
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, r := range u.byDigest[digest] {
		if r.limit >= limit && bytes.Equal(r.original, data) {
			select {
			case <-r.ready:
				if r.bitmap.Value() == nil {
					continue
				}
			default:
			}
			return r, true
		}
	}
	// Only the most recent batch of uploads. Reserve room for a possible
	// JPEG copy (always smaller than the original), including on native.
	n, budget := 0, rawKeepBytes/2-cap(data)
	for _, r := range u.recent {
		budget -= cap(r.original)
		if budget < 0 || n == slots-1 {
			break
		}
		n++
	}
	r := &upload{original: data, digest: digest, limit: limit, ready: make(chan struct{})}
	for _, evicted := range u.recent[n:] {
		u.removeIndexLocked(evicted)
	}
	clear(u.recent[n:])
	u.recent = append(u.recent[:n], nil)
	copy(u.recent[1:], u.recent[:n])
	u.recent[0] = r
	if u.byDigest == nil {
		u.byDigest = map[rawDigest][]*upload{}
	}
	u.byDigest[digest] = append(u.byDigest[digest], r)
	return r, false
}

func (c coverLoad) decodeCover(ctx context.Context, url string, data []byte, px int) (picture, error) {
	limit := maxSide
	if px == posterSide {
		limit = posterSide
	} else if px > 0 {
		limit = min(maxSide, px)
	}
	if keyOf(url) == url || cap(data) > rawKeepBytes/2 {
		return c.decodePicture(data, limit)
	}
	r, join := c.uploads.find(data, limit)
	if join {
		select {
		case <-ctx.Done():
			return picture{}, ctx.Err()
		case <-r.ready:
			if bm := r.bitmap.Value(); bm != nil {
				return picture{img: bm, thumb: r.thumb.Value(), full: r.full}, nil
			}
			return c.decodePicture(data, limit)
		}
	}
	defer close(r.ready)
	pic, err := c.decodePicture(data, limit)
	if bm, ok := pic.img.(*ui.Bitmap); ok && err == nil {
		r.bitmap = weak.Make(bm)
		r.thumb = weak.Make(pic.thumb)
		r.full = pic.full
	}
	return pic, err
}

// Count a shared bitmap only once. Never drop its backing pixels on
// behalf of a scrolled-away row when another row might still show it.
func (c *Cache) retainCover(img ui.ImageSource) {
	bm, ok := img.(*ui.Bitmap)
	if !ok {
		return
	}
	if c.refs == nil {
		c.refs = map[*ui.Bitmap]int{}
	}
	c.refs[bm]++
	if c.refs[bm] == 1 {
		c.bytes += decodedBytes(img)
	}
}

func (c *Cache) forgetCover(e *entry) {
	if bm, ok := e.img.(*ui.Bitmap); ok {
		if c.refs[bm] > 1 {
			c.refs[bm]--
			return
		}
		delete(c.refs, bm)
		c.uploads.dropBitmap(bm, false)
	}
	c.bytes -= e.bytes
}

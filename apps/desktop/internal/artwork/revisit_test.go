package artwork

import (
	"bytes"
	"fmt"
	"image"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

// A web session has no artwork directory to remember the successful
// fallback. Don't retry the refused size on every visit, or let that
// smaller image suppress requests for sizes the CDN can still serve.
func TestRevisitRemembersOnlyTheRefusedSize(t *testing.T) {
	t.Parallel()
	var paths []string
	data := photo(t, 64)
	c := NewWith(nil, memLink{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		if r.URL.Path == "/512x512.jpg" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Write(data)
	})})
	const tpl = cdnURL + "/{w}x{h}.jpg"
	for _, size := range []int{512, 512, 384, 512} {
		if _, _, err := (coverLoad{Cache: c}).loadSized(t.Context(), tpl, size); err != nil {
			t.Fatal(err)
		}
	}
	if want := []string{"/512x512.jpg", "/256x256.jpg", "/384x384.jpg"}; !slices.Equal(paths, want) {
		t.Errorf("requested %v, want %v", paths, want)
	}
}

// A background palette fetch can be first to see a broken HTTP 200 body.
// Once the decoder recovers from it, neither the next visit nor the
// wallpaper sampler should see that response again.
func TestRevisitReplacesInvalidCachedBody(t *testing.T) {
	t.Parallel()
	var requests atomic.Int32
	data := photo(t, 40)
	c := NewWith(nil, memLink{http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		if requests.Add(1) == 1 {
			rw.Write([]byte("incomplete"))
			return
		}
		rw.Write(data)
	})})
	const tpl = cdnURL + "/broken/{w}x{h}.jpg"
	if _, err := c.FetchBytes(t.Context(), tpl, 256); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, _, err := (coverLoad{Cache: c}).loadSized(t.Context(), tpl, 256); err != nil {
			t.Fatal(err)
		}
	}
	if got, _ := c.PeekBytes(tpl); !bytes.Equal(got, data) || requests.Load() != 2 {
		t.Fatalf("recovered image lost after %d requests", requests.Load())
	}
}

// At the capacity boundary the original and the first-frame thumbnail of
// a page we just returned to should outlive a colder page.
func TestRevisitKeepsRecentlyUsedPictures(t *testing.T) {
	t.Parallel()
	c := NewWith(nil, nil)
	warm, cold := cdnURL+"/warm", cdnURL+"/cold"
	thumb := ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 16, 16)))
	for _, k := range []string{warm, cold} {
		c.putRaw(k, 0, []byte("cached"))
		c.previews.put(k, thumb)
	}
	if c.cachedOriginal(warm, 512) == nil || c.previews.get(warm) == nil {
		t.Fatal("failed to seed cover cache")
	}
	for i := range max(rawMaxEntries, previewCount) - 1 {
		k := fmt.Sprintf("%s/%d", cdnURL, i)
		if i < rawMaxEntries-1 {
			c.putRaw(k, 0, []byte("next"))
		}
		if i < previewCount-1 {
			c.previews.put(k, thumb)
		}
	}
	if c.cachedOriginal(warm, 512) == nil || c.cachedOriginal(cold, 512) != nil {
		t.Error("did not evict the least recently used original")
	}
	if c.previews.get(warm) == nil || c.previews.get(cold) != nil {
		t.Error("did not evict the least recently used thumbnail")
	}
	c.ReleaseDecoded()
	if c.previews.get(warm) != nil || c.cachedOriginal(warm, 512) != nil {
		t.Error("retained first-frame pixels or original after releasing the cache")
	}
}

// Coming back after other pages filled the decoded cache used to ask the
// CDN for every cover again. Even a different signature names the same
// original, whereas a small catalog thumbnail can't fill a larger tile.
func TestRevisitUsesAvailableBytesAtTheRightSize(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	var requests atomic.Int32
	data := photo(t, 64)
	w := newWindow(t, memLink{http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		rw.Write(data)
	})})
	first := cdnURL + "/upload?X-Amz-Signature=old"
	album := cdnURL + "/album/{w}x{h}.jpg"
	for _, url := range []string{first, album} {
		getOnce(t, w.c, w.posted, url, 64)
	}
	w.clock = w.clock.Add(shownLately + time.Second)
	w.c.keep = 1
	getOnce(t, w.c, w.posted, cdnURL+"/other", 64)
	if w.c.Peek(first, 64) != nil || w.c.Peek(album, 64) != nil {
		t.Fatal("test did not exceed the decoded cache")
	}
	getOnce(t, w.c, w.posted, cdnURL+"/upload?X-Amz-Signature=new", 512)
	row, release := w.c.Hold(album, 64)
	defer release()
	for w.c.running != 0 {
		(<-w.posted)()
	}
	if row.Peek() == nil {
		t.Error("cover missing after the cache lookup")
	}
	if n := requests.Load(); n != 3 {
		t.Errorf("return re-requested %d cached pictures", n-3)
	}
	before := requests.Load()
	getOnce(t, w.c, w.posted, album, 512)
	if requests.Load() != before+1 {
		t.Error("small catalog response stood in for a larger one")
	}
}

func TestLargeUploadsShareEncodedStorageAcrossEviction(t *testing.T) {
	t.Parallel()
	// Distinct URLs with identical bodies must not consume the cache once
	// per song, and removing one alias must not uncharge the others.
	c := NewWith(nil, nil)
	pic := make([]byte, rawMaxBytes/2)
	a, b := cdnURL+"/1?X-Amz-Signature=1", cdnURL+"/2?X-Amz-Signature=1"
	c.putRaw(a, 0, pic)
	c.putRaw(b, 0, append([]byte(nil), pic...))
	if c.rawBytes != cap(pic) {
		t.Errorf("same original charged %d bytes, want %d", c.rawBytes, cap(pic))
	}
	other := make([]byte, len(pic))
	other[0] = 1
	c.putRaw(cdnURL+"/different?X-Amz-Signature=3", 0, other)
	c.dropRaw(keyOf(a))
	if c.rawBytes != cap(pic)+cap(other) {
		t.Fatal("released a shared picture too early or merged different contents")
	}
	if got, ok := c.PeekBytes(b); !ok || got[0] != 0 {
		t.Fatal("shared by size instead of by content")
	}
}

// An outgoing page or flight can still have the original when the LRU
// must make room. Reuse that exact bitmap, never across a size change.
func TestRevisitCanReuseALiveEvictedBitmap(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	data := photo(t, 256)
	w := newWindow(t, memLink{http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) { rw.Write(data) })})
	c := w.c
	const tpl = cdnURL + "/held/{w}x{h}.jpg"
	first, drop := c.Hold(tpl, 256)
	for c.running != 0 {
		(<-w.posted)()
	}
	full := first.Peek()
	if full == nil {
		t.Fatal("no initial cover")
	}
	// The native decoder does not make the browser's eviction preview.
	if c.previews.get(tpl) == nil {
		c.previews.put(tpl, ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 128, 128))))
	}
	drop()
	c.keep = 1
	c.sweep(w.clock)
	if c.Peek(tpl, 256) != nil || c.bytes != 0 {
		t.Fatal("evicted tile still in the decoded cache")
	}
	c.Pause()
	larger, release := c.Hold(tpl, 512)
	if c.Peek(tpl, 512) != nil || larger.Peek() == full {
		t.Fatal("an old size was used as a larger bitmap")
	}
	release()
	back, done := c.Hold(tpl, 256)
	if back.Peek() != full || c.bytes != decodedBytes(full) {
		t.Fatal("discarded a still-live bitmap on the first frame back")
	}
	drainPosted(w.posted)
	if c.Peek(tpl, 256) != full {
		t.Fatal("a held cover was evicted")
	}
	done()
	drainPosted(w.posted)
	if c.bytes != 0 {
		t.Fatal("a restored cover stayed over budget after unmount")
	}
	c.ReleaseDecoded()
	empty, cleanup := c.Hold(tpl, 256)
	defer cleanup()
	if empty.Peek() != nil || c.bytes != 0 {
		t.Fatal("reused a bitmap after the window released its caches")
	}
}

func TestRevisitCannotOutliveTheThumbnailLRU(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	var p previews
	thumb := ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 128, 128)))
	live := ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 256, 256)))
	for i := range 2 * previewCount {
		key := fmt.Sprint(i)
		p.put(key, thumb)
		p.remember(key, &entry{img: live, loaded: 256})
	}
	if old, _ := p.ready("0", 256); old != nil {
		t.Fatal("bitmap outlived its eviction record")
	}
	key := fmt.Sprint(2*previewCount - 1)
	if got, _ := p.ready(key, 256); got != live {
		t.Fatal("recent live cover was lost")
	}
	p.remember(key, &entry{img: live, loaded: 256, pixelsReleased: true})
	if got, _ := p.ready(key, 256); got != nil {
		t.Fatal("reused a cover requiring synchronous pixel restoration")
	}
}

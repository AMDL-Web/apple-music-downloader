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
		if _, _, err := c.loadSized(t.Context(), tpl, size); err != nil {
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
		if _, _, err := c.loadSized(t.Context(), tpl, 256); err != nil {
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

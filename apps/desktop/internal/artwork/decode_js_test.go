//go:build js

package artwork

import (
	"net/http"
	"strconv"
	"sync/atomic"
	"syscall/js"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

// Standalone Go/WASM test runners have no browser. In a page, verify that
// even large covers use the browser decoder and keep their size bound.
func TestBrowserCoverDecode(t *testing.T) {
	g := js.Global()
	create := g.Get("createImageBitmap")
	if create.Type() != js.TypeFunction || g.Get("document").IsUndefined() {
		t.Skip("needs a browser")
	}
	// Exercise the fallback for browsers without workers.
	worker := g.Get("Worker")
	g.Set("Worker", js.Undefined())
	defer g.Set("Worker", worker)
	calls := 0
	spy := js.FuncOf(func(_ js.Value, args []js.Value) any {
		calls++
		values := make([]any, len(args))
		for i := range args {
			values[i] = args[i]
		}
		return create.Invoke(values...)
	})
	g.Set("createImageBitmap", spy)
	defer func() { g.Set("createImageBitmap", create); spy.Release() }()
	pic, err := (coverLoad{}).decodePicture(photo(t, maxSide+1), maxSide)
	img := pic.img
	if err != nil {
		t.Fatal(err)
	}
	if w, h := ui.ImageSize(img); w != maxSide || h != maxSide {
		t.Fatalf("decoded %v × %v", w, h)
	}
	if calls == 0 {
		t.Error("decoded a large JPEG synchronously on the Go/WASM event loop")
	}
}

// Force the original out of the decoded cache as a page of large playlists
// does, and make sure the first render already has the right cover.
func TestBrowserCoverOnReturnAndEnlargement(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	if js.Global().Get("document").IsUndefined() {
		t.Skip("needs a browser")
	}
	data := photo(t, 600)
	var requests atomic.Int32
	w := newWindow(t, memLink{http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		rw.Write(data)
	})})
	url := cdnURL + "/cover?X-Amz-Signature=1"
	getOnce(t, w.c, w.posted, url, 80)
	if x, _ := ui.ImageSize(w.c.Peek(url, 80)); x < 80 || x > 128 {
		t.Errorf("row holds a %gpx upload", x)
	}
	tile, release := w.c.Hold(url, 480)
	if tile.Peek() == nil {
		t.Fatal("dropped the row while upgrading to the tile")
	}
	for w.c.running != 0 {
		(<-w.posted)()
	}
	if x, _ := ui.ImageSize(tile.Peek()); x < 480 || x > 512 {
		t.Errorf("tile holds a %gpx cover", x)
	}
	release()
	w.c.keep = 1
	w.clock = w.clock.Add(shownLately + time.Second)
	getOnce(t, w.c, w.posted, cdnURL+"/next", 80)
	if w.c.Peek(url, 480) != nil {
		t.Fatal("test didn't evict the decoded tile")
	}
	back, done := w.c.Hold(cdnURL+"/cover?X-Amz-Signature=2", 480)
	defer done()
	if back.Peek() == nil {
		t.Error("return would paint a placeholder and fade the cover in again")
	} else if x, _ := ui.ImageSize(back.Peek()); x > 128 {
		t.Errorf("retained the original as a preview: %gpx", x)
	}
	for w.c.running != 0 {
		(<-w.posted)()
	}
	if x, _ := ui.ImageSize(back.Peek()); x < 480 || requests.Load() != 2 {
		t.Fatalf("revisit ended at %gpx after %d downloads", x, requests.Load())
	}
}

// A list and a detail can mount in the same UI turn, before even the
// first decode has posted its result. A late row must not cap the detail.
func TestBrowserCoverGrowsDuringDecode(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	if js.Global().Get("document").IsUndefined() {
		t.Skip("needs a browser")
	}
	var requests atomic.Int32
	data := photo(t, 520)
	w := newWindow(t, memLink{http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		rw.Write(data)
	})})
	url := cdnURL + "/original?X-Amz-Signature=1"
	row, done := w.c.Hold(url, 72)
	defer done()
	tile, release := w.c.Hold(url, 512)
	defer release()
	(<-w.posted)()
	if row != tile || tile.Peek() == nil || w.c.running != 1 {
		t.Fatal("did not keep the row visible while upgrading the shared cover")
	}
	for w.c.running != 0 {
		(<-w.posted)()
	}
	if x, _ := ui.ImageSize(tile.Peek()); x < 512 || requests.Load() != 1 {
		t.Fatalf("upgrade stopped at %gpx after %d requests", x, requests.Load())
	}
	// A second signed URL for the same image can reuse the large bitmap.
	// The old row bitmap still serves as its browser thumbnail.
	other, releaseOther := w.c.Hold(cdnURL+"/other?X-Amz-Signature=2", 512)
	defer releaseOther()
	for w.c.running != 0 {
		(<-w.posted)()
	}
	if other.Peek() != tile.Peek() {
		t.Error("decoded a second copy of the upgraded cover")
	}
}

func TestBrowserCoverKeepsSharpTileUntilDetailArrives(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	if js.Global().Get("document").IsUndefined() {
		t.Skip("needs a browser")
	}
	data := photo(t, 520)
	w := newWindow(t, memLink{http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		rw.Write(data)
	})})
	tpl := cdnURL + "/catalog/{w}x{h}.jpg"
	getOnce(t, w.c, w.posted, tpl, 384)
	from := w.c.Peek(tpl, 384)
	detail, release := w.c.Hold(tpl, 512)
	defer release()
	if detail.Peek() != from {
		t.Error("replaced a decoded 384px tile with a smaller thumbnail")
	}
	for w.c.running != 0 {
		(<-w.posted)()
	}
	if x, _ := ui.ImageSize(detail.Peek()); x < 512 {
		t.Fatalf("detail stayed at %gpx", x)
	}
}

func TestBrowserRowReusesTheDecodedTile(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	if js.Global().Get("document").IsUndefined() {
		t.Skip("needs a browser")
	}
	pic := photo(t, 384)
	var hits atomic.Int32
	w := newWindow(t, memLink{http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		rw.Write(pic)
	})})
	tpl := cdnURL + "/a/{w}x{h}.jpg"
	getOnce(t, w.c, w.posted, tpl, 384)
	row, release := w.c.Hold(tpl, 80)
	defer release()
	if row.Peek() == nil {
		t.Fatal("no first-frame row cover")
	}
	if w.c.running != 0 {
		t.Error("requested another decoder for an available thumbnail")
		for w.c.running != 0 {
			(<-w.posted)()
		}
	}
	if hits.Load() != 1 {
		t.Errorf("downloaded %d times", hits.Load())
	}
}

// Scroll back while the first tile is still decoded, then let the other
// pages displace everything except the most recently viewed covers.
func TestBrowserCoverRevisitWhileStillDecoded(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	if js.Global().Get("document").IsUndefined() {
		t.Skip("needs a browser")
	}
	pic := photo(t, 256)
	var calls atomic.Int32
	w := newWindow(t, memLink{http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) { calls.Add(1); rw.Write(pic) })})
	c := w.c
	const first = cdnURL + "/first/{w}x{h}.jpg"
	const second = cdnURL + "/second/{w}x{h}.jpg"
	for _, key := range []string{first, second} {
		_, release := c.Hold(key, 256)
		for c.running != 0 {
			(<-w.posted)()
		}
		release()
	}
	tile, release := c.Hold(first, 256)
	if tile.Peek() == nil || c.running > 0 {
		t.Fatal("revisiting a decoded tile should require no work")
	}
	release()
	thumb := c.previews.images[first].thumb
	for i := range max(rawMaxEntries, previewCount) - 1 {
		key := cdnURL + "/" + strconv.Itoa(i)
		if i < rawMaxEntries-1 {
			c.putRaw(key, 0, []byte("next"))
		}
		if i < previewCount-1 {
			c.previews.put(key, thumb)
		}
	}
	c.keep = 1
	w.clock = w.clock.Add(time.Second)
	c.sweep(w.clock)
	if c.Peek(first, 256) != nil {
		t.Error("a quick scroll retained offscreen full-size images past the limit")
	}
	if c.cachedOriginal(first, 256) == nil || c.previews.get(first) == nil {
		t.Error("the decoded hit did not refresh the thumbnail and original")
	}
	back, done := c.Hold(first, 256)
	defer done()
	if back.Peek() == nil {
		t.Error("blank tile on first frame back")
	}
	for c.running != 0 {
		(<-w.posted)()
	}
	if calls.Load() != 2 {
		t.Errorf("downloaded %d times for two covers", calls.Load())
	}
}

// Reading an already cached original can use the matching thumbnail.
// A replacement response must make a thumbnail of its own.
func TestBrowserCoverReadsEachThumbnailOnce(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	if js.Global().Get("document").IsUndefined() {
		t.Skip("needs a browser")
	}
	data := photo(t, 256)
	c := NewWith(nil, memLink{http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		rw.Write(data)
	})})
	const tpl = cdnURL + "/art/{w}x{h}.jpg"
	load := coverLoad{Cache: c}
	read := func() picture {
		t.Helper()
		pic, _, err := load.loadSized(t.Context(), tpl, 256)
		if err != nil || pic.thumb == nil {
			t.Fatalf("no thumbnail after decoding the cover: %v", err)
		}
		return pic
	}
	first := read()
	c.previews.put(tpl, first.thumb)
	load.thumb = c.previews.reusable(tpl)
	if cached := read(); cached.thumb != first.thumb {
		t.Fatal("decoded a second thumbnail from the same original")
	}
	c.ReleaseDecoded()
	if replacement := read(); replacement.thumb == first.thumb {
		t.Fatal("reused a stale preview for a fresh response")
	}
}

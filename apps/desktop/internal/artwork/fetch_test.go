package artwork

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"amdl/apps/desktop/internal/testkit"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func pngBytes(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// getOnce asks for a cover and runs what is posted back until its fetch
// has landed or failed; a sweep may be posted on the way.
func getOnce(t *testing.T, c *Cache, posted chan func(), tpl string, px int) {
	t.Helper()
	c.Get(tpl, px)
	key := coverKey{keyOf(tpl), 0}
	if strings.Contains(tpl, "{w}") {
		key.px = bucket(px)
	}
	for {
		select {
		case fn := <-posted:
			fn()
		case <-time.After(10 * time.Second):
			t.Fatal("the cover never loaded nor failed")
		}
		if e := c.entries[key]; e == nil || !e.loading {
			return
		}
	}
}

// Apple's CDN refuses Go's default User-Agent for a size it has not
// rendered, so a cover request says it is a browser from the web player.
func TestACoverRequestLooksLikeTheWebPlayers(t *testing.T) {
	t.Parallel()
	img := pngBytes(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.UserAgent(), "Safari") || r.Referer() != "https://music.apple.com/" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		w.Write(img)
	}))
	t.Cleanup(srv.Close)
	posted := make(chan func(), 4)
	c := NewWith(func(fn func()) { posted <- fn }, http.DefaultTransport)
	tpl := srv.URL + "/a/{w}x{h}bb.jpg"
	getOnce(t, c, posted, tpl, 100)
	if c.Get(tpl, 100) == nil {
		t.Fatal("a cover the CDN serves to browsers does not show")
	}
}

// A cover whose size is refused, as a generated playlist cover's 512, shows
// at a smaller size the CDN serves.
func TestARefusedSizeFallsBackToASmallerOne(t *testing.T) {
	t.Parallel()
	img := pngBytes(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/512x512") {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		w.Write(img)
	}))
	t.Cleanup(srv.Close)
	posted := make(chan func(), 4)
	c := NewWith(func(fn func()) { posted <- fn }, http.DefaultTransport)
	tpl := srv.URL + "/gen/{w}x{h}AM.jpg"
	getOnce(t, c, posted, tpl, 400)
	if c.Get(tpl, 400) == nil {
		t.Fatal("a cover refused at 512 pixels does not show at a smaller size")
	}
}

// A cover fetched once is read from the disk cache by a later launch,
// without the network.
func TestACoverFetchedOnceComesFromDiskAfterARestart(t *testing.T) {
	t.Parallel()
	img := pngBytes(t)
	var mu sync.Mutex
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits++
		mu.Unlock()
		w.Write(img)
	}))
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	tpl := srv.URL + "/a/{w}x{h}bb.jpg"
	for launch := range 2 {
		posted := make(chan func(), 4)
		c := NewWith(func(fn func()) { posted <- fn }, http.DefaultTransport).WithDisk(dir)
		getOnce(t, c, posted, tpl, 100)
		if c.Get(tpl, 100) == nil {
			t.Fatalf("launch %d: the cover does not show", launch)
		}
	}
	if hits != 1 {
		t.Errorf("two launches fetched the cover %d times, want 1", hits)
	}
}

// Trimming keeps the most recently used covers within the limit.
func TestTrimDropsTheLeastRecentlyUsedFirst(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	d := &diskCache{dir: dir}
	now := time.Now()
	for i, name := range []string{"old", "mid", "new"} {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, make([]byte, 100), 0o600); err != nil {
			t.Fatal(err)
		}
		at := now.Add(time.Duration(i-3) * time.Hour)
		if err := os.Chtimes(p, at, at); err != nil {
			t.Fatal(err)
		}
	}
	d.trim(200)
	for name, want := range map[string]bool{"old": false, "mid": true, "new": true} {
		_, err := os.Stat(filepath.Join(dir, name))
		if got := err == nil; got != want {
			t.Errorf("%s kept = %v, want %v", name, got, want)
		}
	}
}

// A cover not shown for a while, as the library's while another screen
// shows, is still decoded when its screen opens again: it shows in the
// first frame, not after a fetch.
func TestACoverShownAgainLaterIsStillDecoded(t *testing.T) {
	t.Parallel()
	img := pngBytes(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(img) }))
	t.Cleanup(srv.Close)
	posted := make(chan func(), 4)
	c := NewWith(func(fn func()) { posted <- fn }, http.DefaultTransport)
	clock := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)
	c.now = func() time.Time { return clock }
	lib, other := srv.URL+"/lib/{w}x{h}bb.jpg", srv.URL+"/other/{w}x{h}bb.jpg"
	getOnce(t, c, posted, lib, 100)
	getOnce(t, c, posted, other, 100)
	// Ten minutes on another screen, whose cover is asked for all along.
	for range 20 {
		clock = clock.Add(30 * time.Second)
		c.Get(other, 100)
	}
	if c.Get(lib, 100) == nil {
		t.Error("a cover not shown for ten minutes has to load again")
	}
}

// Past the bound, the covers shown longest ago are released first, and one
// shown just now stays.
func TestCoversPastTheBoundGoLeastLatelyShownFirst(t *testing.T) {
	t.Parallel()
	img := pngBytes(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(img) }))
	t.Cleanup(srv.Close)
	posted := make(chan func(), 4)
	c := NewWith(func(fn func()) { posted <- fn }, http.DefaultTransport)
	clock := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)
	c.now = func() time.Time { return clock }
	// pngBytes is 2×2: 16 bytes a cover and a third more for its smaller
	// copies, 21; room for two.
	c.keep = 42
	names := []string{"a", "b", "c"}
	for _, n := range names {
		getOnce(t, c, posted, srv.URL+"/"+n+"/{w}x{h}bb.jpg", 100)
		clock = clock.Add(time.Minute)
	}
	shown := map[string]bool{}
	for _, n := range names {
		e := c.entries[coverKey{srv.URL + "/" + n + "/{w}x{h}bb.jpg", 128}]
		shown[n] = e != nil && e.img != nil
	}
	if shown["a"] || !shown["b"] || !shown["c"] {
		t.Errorf("kept %v, want b and c", shown)
	}
}

// A size the CDN refused is not asked of it again once a smaller one came:
// the next launch reads that one from the disk.
func TestARefusedSizeIsReadFromDiskNextTime(t *testing.T) {
	t.Parallel()
	img := pngBytes(t)
	var mu sync.Mutex
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked = append(asked, r.URL.Path)
		mu.Unlock()
		if strings.Contains(r.URL.Path, "/512x512") {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		w.Write(img)
	}))
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	tpl := srv.URL + "/gen/{w}x{h}AM.jpg"
	for launch := range 2 {
		posted := make(chan func(), 4)
		c := NewWith(func(fn func()) { posted <- fn }, http.DefaultTransport).WithDisk(dir)
		getOnce(t, c, posted, tpl, 400)
		if c.Get(tpl, 400) == nil {
			t.Fatalf("launch %d: the cover does not show", launch)
		}
	}
	if len(asked) != 2 {
		t.Errorf("two launches asked the CDN %q, want the refused size and the smaller one once", asked)
	}
}

// A private playlist's cover is a presigned link whose signature changes
// with every read: the library's tile and the playlist's page name it with
// two signatures, and it is fetched and decoded once, the next launch
// reading it from the disk.
func TestAPresignedCoverIsOnePictureWhateverItsSignature(t *testing.T) {
	t.Parallel()
	img := pngBytes(t)
	var mu sync.Mutex
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits++
		mu.Unlock()
		w.Write(img)
	}))
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	signed := func(sig string) string {
		return srv.URL + "/sq-mq-us-037/99/76/image?X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Expires=3600&X-Amz-Signature=" + sig
	}
	posted := make(chan func(), 4)
	c := NewWith(func(fn func()) { posted <- fn }, http.DefaultTransport).WithDisk(dir)
	getOnce(t, c, posted, signed("aaaa"), 200)
	if c.Get(signed("bbbb"), 512) == nil {
		t.Error("the page's link to the tile's cover, signed again, loads it again")
	}
	next := NewWith(func(fn func()) { posted <- fn }, http.DefaultTransport).WithDisk(dir)
	getOnce(t, next, posted, signed("cccc"), 512)
	if next.Get(signed("cccc"), 512) == nil {
		t.Fatal("the cover does not show after a restart")
	}
	if hits != 1 {
		t.Errorf("the cover was fetched %d times, want once", hits)
	}
}

// A window at rest draws no frames: a cover it shows was last asked for
// minutes ago when a fetch lands past the bound, and it stays, as does
// every cover of that last frame; one shown before that goes.
func TestCoversOfTheLastFrameStayWhileTheWindowRests(t *testing.T) {
	t.Parallel()
	img := pngBytes(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(img) }))
	t.Cleanup(srv.Close)
	posted := make(chan func(), 8)
	c := NewWith(func(fn func()) { posted <- fn }, http.DefaultTransport)
	clock := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)
	c.now = func() time.Time { return clock }
	// Room for one cover: the two of the last frame stay over the bound.
	c.keep = 21
	// No sweep of its own falls due in the test: only the late cover's
	// landing sweeps.
	c.swept = clock.Add(time.Hour)
	tpl := func(n string) string { return srv.URL + "/" + n + "/{w}x{h}bb.jpg" }
	getOnce(t, c, posted, tpl("old"), 100)
	clock = clock.Add(time.Minute)
	// The last frame: two covers shown, one still loading.
	getOnce(t, c, posted, tpl("shown"), 100)
	c.Get(tpl("late"), 100)
	// Ten minutes at rest, then the late cover lands, past the bound.
	clock = clock.Add(10 * time.Minute)
	select {
	case fn := <-posted:
		fn()
	case <-time.After(10 * time.Second):
		t.Fatal("the late cover never landed")
	}
	has := func(n string) bool {
		e := c.entries[coverKey{tpl(n), 128}]
		return e != nil && e.img != nil
	}
	if !has("shown") || !has("late") {
		t.Errorf("covers of the last frame were released at rest: shown %v, late %v", has("shown"), has("late"))
	}
	if has("old") {
		t.Error("the cover no frame drew lately stays past the bound")
	}
}

// A picture uploaded larger than any view shows, as a private playlist's
// cover, is decoded at maxSide.
func TestAnOversizedCoverIsDecodedSmaller(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	if err := (&png.Encoder{CompressionLevel: png.NoCompression}).Encode(&buf, image.NewRGBA(image.Rect(0, 0, 1203, 802))); err != nil {
		t.Fatal(err)
	}
	pic, err := (coverLoad{}).decodePicture(buf.Bytes(), maxSide)
	img, resized := pic.img, pic.resized
	if err != nil {
		t.Fatal(err)
	}
	if len(resized) > 0 {
		cached, _, err := image.Decode(bytes.NewReader(resized))
		if err != nil {
			t.Fatal(err)
		}
		if _, _, _, a := cached.At(10, 10).RGBA(); a != 0 {
			t.Error("resized cover lost its transparency in the disk cache")
		}
	}
	b, ok := img.(*ui.Bitmap)
	if !ok {
		t.Fatalf("decoded as %T", img)
	}
	if w, h := b.Size(); w != maxSide || h != maxSide*2/3 {
		t.Errorf("decoded at %d×%d, want %d×%d", w, h, maxSide, maxSide*2/3)
	}
}

// The stored photo has red on the left. The EXIF rotation puts red on top.
// The large-cover path must not resize the raw pixels to the rotated dimensions.
func TestOversizedPhotoStaysUpright(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	im := image.NewRGBA(image.Rect(0, 0, 1204, 602))
	draw.Draw(im, im.Bounds(), image.NewUniform(color.RGBA{0, 0, 255, 255}), image.Point{}, draw.Src)
	draw.Draw(im, image.Rect(0, 0, 602, 602), image.NewUniform(color.RGBA{255, 0, 0, 255}), image.Point{}, draw.Src)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, im, nil); err != nil {
		t.Fatal(err)
	}
	// A single big-endian TIFF Orientation entry, 6 (90 degrees clockwise).
	data := append([]byte("\xff\xd8\xff\xe1\x00\x22Exif\x00\x00MM\x00\x2a\x00\x00\x00\x08\x00\x01\x01\x12\x00\x03\x00\x00\x00\x01\x00\x06\x00\x00\x00\x00\x00\x00"), buf.Bytes()[2:]...)
	pic, err := (coverLoad{}).decodePicture(data, maxSide)
	img := pic.img
	if err != nil {
		t.Fatal(err)
	}
	if w, h := ui.ImageSize(img); w != maxSide/2 || h != maxSide {
		t.Fatalf("oriented cover: %gx%g", w, h)
	}
	tt := ui.NewTester(func() {
		ui.Image(func() ui.ImageSource { return img }).Fit(ui.Contain).Style(style.Width(60), style.Height(120))
	}, 60, 120)
	defer tt.Close()
	tt.Frame()
	got := testkit.RenderImage(t, tt)
	if got.RGBAAt(48, 24).R < 200 || got.RGBAAt(12, 96).B < 200 {
		t.Fatal("lost the EXIF rotation when downsizing the cover")
	}
}

func TestReleaseDecodedClearsMemoryAndDiskTouchIsThrottled(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	img := pngBytes(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(img) }))
	t.Cleanup(srv.Close)

	posted := make(chan func(), 8)
	c := NewWith(func(fn func()) { posted <- fn }, http.DefaultTransport).WithDisk(dir)
	u := srv.URL + "/cover/{w}x{h}bb.jpg"
	getOnce(t, c, posted, u, 128)
	if c.bytes == 0 || c.Get(u, 128) == nil {
		t.Fatalf("expected cover decoded in cache, bytes=%d", c.bytes)
	}
	// Disk cache hit within touchEvery leaves mtime untouched.
	p := c.disk.path(keyOf(URL(u, 128)))
	old := time.Now().Add(-10 * time.Minute).Truncate(time.Second)
	if err := os.Chtimes(p, old, old); err != nil {
		t.Fatal(err)
	}
	if _, ok := c.disk.get(keyOf(URL(u, 128))); !ok {
		t.Fatal("expected disk cache hit")
	}
	st, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if !st.ModTime().Equal(old) {
		t.Errorf("disk mtime changed within throttle window: got %v, want %v", st.ModTime(), old)
	}

	c.ReleaseDecoded()
	if c.bytes != 0 || len(c.entries) != 0 {
		t.Fatalf("ReleaseDecoded left bytes=%d entries=%d", c.bytes, len(c.entries))
	}
}

// A cover whose first load failed, as a request the network dropped, is
// tried again while its view keeps showing it, and shows once it loads.
func TestACoverThatFailedOnceShowsWhenItLoads(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 2, 2)))
	var mu sync.Mutex
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits++
		first := hits == 1
		mu.Unlock()
		if first {
			http.Error(w, "busy", http.StatusServiceUnavailable)
			return
		}
		w.Write(buf.Bytes())
	}))
	t.Cleanup(srv.Close)
	posted := make(chan func(), 16)
	c := NewWith(func(fn func()) { posted <- fn }, http.DefaultTransport)
	clock := time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)
	c.now = func() time.Time { return clock }
	settle := func() {
		t.Helper()
		select {
		case fn := <-posted:
			fn()
		case <-time.After(10 * time.Second):
			t.Fatal("the cover never loaded nor failed")
		}
	}
	tpl := srv.URL + "/cover/{w}x{h}bb.jpg"
	if c.Get(tpl, 100) != nil {
		t.Fatal("a cover shows before it loads")
	}
	settle()
	// The view asks every frame; for the first seconds the failure stands.
	for range 10 {
		if c.Get(tpl, 100) != nil {
			t.Fatal("the failed cover shows")
		}
		clock = clock.Add(100 * time.Millisecond)
	}
	clock = clock.Add(retryFirst)
	c.Get(tpl, 100)
	settle()
	if c.Get(tpl, 100) == nil {
		t.Errorf("after %v the cover that failed once still does not show", retryFirst)
	}
}

// Covers that have scrolled offscreen past shownLately release their CPU RGBA
// pixels on sweep while staying cached (GPU texture + compressed bytes), whereas
// covers shown in the last frame keep their CPU pixels intact.
func TestOffscreenCoversReleaseCPUPixelsOnSweep(t *testing.T) {
	t.Parallel()
	img := pngBytes(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(img)
	}))
	t.Cleanup(srv.Close)
	posted := make(chan func(), 16)
	c := NewWith(func(fn func()) { posted <- fn }, http.DefaultTransport)
	clock := time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)
	c.now = func() time.Time { return clock }

	oldTpl := srv.URL + "/old/{w}x{h}bb.jpg"
	curTpl := srv.URL + "/cur/{w}x{h}bb.jpg"
	getOnce(t, c, posted, oldTpl, 100)

	clock = clock.Add(shownLately + time.Second)
	getOnce(t, c, posted, curTpl, 100)
	c.Get(curTpl, 100) // marks curTpl as shown in the current frame
	c.sweep(clock)

	oldKey := coverKey{keyOf(oldTpl), bucket(100)}
	curKey := coverKey{keyOf(curTpl), bucket(100)}
	if !c.entries[oldKey].pixelsReleased {
		t.Errorf("offscreen cover did not release CPU pixels on sweep")
	}
	if c.entries[curKey].pixelsReleased {
		t.Errorf("currently visible cover released CPU pixels prematurely")
	}
}

// A cover already loaded into RAM via Get/Hold can be reused immediately by
// PeekBytes and FetchBytes with zero additional HTTP requests, even without a
// disk cache (as on js/wasm), and is cleared on ReleaseDecoded.
func TestPeekBytesAndFetchBytesReuseMemoryCache(t *testing.T) {
	t.Parallel()
	img := pngBytes(t)
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Write(img)
	}))
	t.Cleanup(srv.Close)

	posted := make(chan func(), 16)
	c := NewWith(func(fn func()) { posted <- fn }, http.DefaultTransport)
	tpl := srv.URL + "/mem/{w}x{h}bb.jpg"

	if got, ok := c.PeekBytes(tpl); ok || len(got) != 0 {
		t.Fatalf("expected empty PeekBytes before fetch, got ok=%v len=%d", ok, len(got))
	}

	getOnce(t, c, posted, tpl, 160)
	if got := hits.Load(); got != 1 {
		t.Fatalf("expected 1 HTTP fetch for tile load, got %d", got)
	}

	raw, ok := c.PeekBytes(tpl)
	if !ok || !bytes.Equal(raw, img) {
		t.Fatalf("PeekBytes did not return cached cover bytes: ok=%v len=%d", ok, len(raw))
	}

	fetched, err := c.FetchBytes(context.Background(), tpl, 256)
	if err != nil || !bytes.Equal(fetched, img) {
		t.Fatalf("FetchBytes failed to reuse RAM bytes: err=%v len=%d", err, len(fetched))
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("FetchBytes triggered redundant HTTP fetch (hits=%d, want 1)", got)
	}

	// Concurrent PeekBytes + FetchBytes stays race-free.
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if b, ok := c.PeekBytes(tpl); !ok || len(b) == 0 {
				t.Errorf("concurrent PeekBytes missed cached cover")
			}
			if b, err := c.FetchBytes(context.Background(), tpl, 256); err != nil || len(b) == 0 {
				t.Errorf("concurrent FetchBytes failed: %v", err)
			}
		}()
	}
	wg.Wait()

	c.ReleaseDecoded()
	if _, ok := c.PeekBytes(tpl); ok {
		t.Fatal("expected ReleaseDecoded to clear raw cover bytes cache")
	}
}

// Opening a thumbnail asks for a larger cover in a new view. Until
// it arrives, reuse the best decoded version of this artwork only.
func TestDetailKeepsDecodedThumbnailUntilFullSize(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	data := pngBytes(t)
	w := newWindow(t, memLink{http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		rw.Write(data)
	})})
	const tpl = "https://example.invalid/a/{w}x{h}bb.jpg"
	getOnce(t, w.c, w.posted, tpl, 128)
	thumb := w.c.Peek(tpl, 128)
	if thumb == nil || w.c.Peek(tpl, 512) != nil || w.c.Preview(tpl) != thumb {
		t.Fatal("dropped the thumbnail while opening its detail page")
	}
	if w.c.Preview("https://example.invalid/b/{w}x{h}bb.jpg") != nil {
		t.Fatal("a different album reused this thumbnail")
	}
	if hits.Load() != 1 || w.c.running != 0 {
		t.Fatal("a preview initiated a fetch")
	}
	getOnce(t, w.c, w.posted, tpl, 512)
	if got := w.c.Preview(tpl); got != w.c.Peek(tpl, 512) || got == thumb {
		t.Fatal("larger artwork did not take over")
	}
	w.c.ReleaseDecoded()
	if w.c.Preview(tpl) != nil {
		t.Fatal("preview pinned discarded pixels")
	}
}

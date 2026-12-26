package artwork

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
	"weak"

	"amdl/apps/desktop/internal/testkit"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func exifRotatedJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	im := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(im, im.Bounds(), image.NewUniform(color.RGBA{0, 0, 255, 255}), image.Point{}, draw.Src)
	draw.Draw(im, image.Rect(0, 0, w/2, h), image.NewUniform(color.RGBA{255, 0, 0, 255}), image.Point{}, draw.Src)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, im, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatal(err)
	}
	// Big-endian TIFF EXIF Orientation=6 (90° CW): left red half rotates to top.
	header := []byte("\xff\xd8\xff\xe1\x00\x22Exif\x00\x00MM\x00\x2a\x00\x00\x00\x08\x00\x01\x01\x12\x00\x03\x00\x00\x00\x01\x00\x06\x00\x00\x00\x00\x00\x00")
	return append(header, buf.Bytes()[2:]...)
}

func TestFixedURLThumbnailSizingAndCleanUpgrade(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	pic := photo(t, 1400)
	var hits atomic.Int32
	cdn := memLink{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Length", strconv.Itoa(len(pic)))
		_, _ = w.Write(pic)
	})}

	posted := make(chan func(), 64)
	c := NewWith(func(fn func()) { posted <- fn }, cdn).WithDisk(t.TempDir())
	u := cdnURL + "/playlist/fixed-cover.jpg"

	if k1, b1 := ViewKey(u, 80); k1 == "" || b1 != 128 {
		t.Fatalf("ViewKey(fixed, 80) = (%q, %d), want bucket 128", k1, b1)
	}
	if _, b2 := ViewKey(u, 512); b2 != 512 {
		t.Fatalf("ViewKey(fixed, 512) bucket = %d, want 512", b2)
	}

	// First view holds at 80px -> must decode to bucket 128, not 1200.
	thumbSig, relThumb := c.Hold(u, 80)
	defer relThumb()
	for thumbSig.Peek() == nil {
		(<-posted)()
	}
	if w, h := ui.ImageSize(thumbSig.Peek()); w != 128 || h != 128 {
		t.Fatalf("fixed-URL thumbnail decoded at %gx%g, want 128x128", w, h)
	}

	// Larger detail view holds the same fixed URL -> upgrades cleanly from disk/raw
	// with zero extra HTTP fetches while keeping the 128px bitmap visible in flight.
	detailSig, relDetail := c.Hold(u, 512)
	defer relDetail()
	if detailSig != thumbSig || detailSig.Peek() == nil {
		t.Fatal("detail upgrade did not preserve existing thumbnail Signal")
	}
	for c.running != 0 {
		(<-posted)()
	}
	if w, h := ui.ImageSize(detailSig.Peek()); w != 512 || h != 512 {
		t.Fatalf("upgraded fixed-URL detail decoded at %gx%g, want 512x512", w, h)
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("HTTP hits = %d, want 1 (upgrade should reuse disk/raw cache)", got)
	}
}

func smoothJPEG(t *testing.T, side int) []byte {
	t.Helper()
	im := image.NewRGBA(image.Rect(0, 0, side, side))
	draw.Draw(im, im.Bounds(), image.NewUniform(color.RGBA{30, 80, 160, 255}), image.Point{}, draw.Src)
	draw.Draw(im, image.Rect(0, 0, side/2, side/2), image.NewUniform(color.RGBA{220, 90, 40, 255}), image.Point{}, draw.Src)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, im, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestFixedURLReloadAfterIdleReleaseUsesCurrentWant(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	oversized := photo(t, 1400)
	compact := smoothJPEG(t, 1400)
	if len(compact) > rawMaxBytes {
		t.Fatalf("compact test JPEG too large for RAM raw cache: %d > %d", len(compact), rawMaxBytes)
	}

	t.Run("presigned idle release and signature rotation reloads at 128px", func(t *testing.T) {
		dir := t.TempDir()
		synctest.Test(t, func(t *testing.T) {
			var hits atomic.Int32
			cdn := memLink{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				w.Header().Set("Content-Length", strconv.Itoa(len(oversized)))
				_, _ = w.Write(oversized)
			})}
			win := newWindow(t, cdn)
			win.c.now = time.Now
			win.c.disk = &diskCache{dir: dir}

			u1 := cdnURL + "/sq-mq/upload/image?X-Amz-Signature=sig1"
			u2 := cdnURL + "/sq-mq/upload/image?X-Amz-Signature=sig2"
			u3 := cdnURL + "/sq-mq/upload/image?X-Amz-Signature=sig3"

			// 1. Initial 80px Hold decodes to bucket 128px.
			thumbSig, relThumb := win.c.Hold(u1, 80)
			for thumbSig.Peek() == nil || win.c.running != 0 {
				synctest.Wait()
				drainPosted(win.posted)
			}
			if w, h := ui.ImageSize(thumbSig.Peek()); w != 128 || h != 128 {
				t.Fatalf("initial fixed-URL Hold(80) decoded at %gx%g, want 128x128", w, h)
			}

			// 2. Detail 800px Hold upgrades cleanly to bucket 1200px without extra HTTP.
			detailSig, relDetail := win.c.Hold(u1, 800)
			if detailSig != thumbSig || detailSig.Peek() == nil {
				t.Fatal("detail upgrade did not keep existing thumbnail Signal")
			}
			for win.c.running != 0 {
				synctest.Wait()
				drainPosted(win.posted)
			}
			if w, h := ui.ImageSize(detailSig.Peek()); w != 1200 || h != 1200 {
				t.Fatalf("upgraded fixed-URL Hold(800) decoded at %gx%g, want 1200x1200", w, h)
			}

			// 3. Another 80px Hold while 800px detail is still held must not downgrade.
			thumbSig2, relThumb2 := win.c.Hold(u1, 80)
			if win.c.running != 0 {
				t.Fatal("small Hold while large detail is held started an unexpected decode")
			}
			if w, h := ui.ImageSize(thumbSig2.Peek()); w != 1200 || h != 1200 {
				t.Fatalf("active large cover downgraded to %gx%g, want 1200x1200", w, h)
			}

			// 4. Release all holders and let the 6s idle sweep reclaim CPU pixels.
			relThumb()
			relThumb2()
			relDetail()
			time.Sleep(6 * time.Second)
			synctest.Wait()
			drainPosted(win.posted)

			k, b := Key(u1, 80)
			e := win.c.entries[coverKey{k, b}]
			if e == nil || !e.pixelsReleased {
				t.Fatalf("expected idle sweep to release pixels: %+v", e)
			}

			// 5. After signature rotation, Hold(80) alone must reload asynchronously
			// at 128x128 (not historical 1200x1200) reusing cached bytes offline.
			revisitSig, relRevisit := win.c.Hold(u2, 80)
			if revisitSig.Peek() != nil {
				t.Fatal("Hold after pixelsReleased exposed pixel-less bitmap synchronously")
			}
			for revisitSig.Peek() == nil || win.c.running != 0 {
				synctest.Wait()
				drainPosted(win.posted)
			}
			if w, h := ui.ImageSize(revisitSig.Peek()); w != 128 || h != 128 {
				t.Fatalf("revisit Hold(80) after 800px release decoded at %gx%g, want 128x128", w, h)
			}
			if got := hits.Load(); got != 1 {
				t.Fatalf("HTTP hits after revisit = %d, want 1", got)
			}

			// 6. Upgrade to 512px, release, idle-reclaim again, and revisit at 80px.
			midSig, relMid := win.c.Hold(u2, 512)
			for win.c.running != 0 {
				synctest.Wait()
				drainPosted(win.posted)
			}
			if w, h := ui.ImageSize(midSig.Peek()); w != 512 || h != 512 {
				t.Fatalf("re-upgraded Hold(512) decoded at %gx%g, want 512x512", w, h)
			}
			relRevisit()
			relMid()
			time.Sleep(6 * time.Second)
			synctest.Wait()
			drainPosted(win.posted)

			revisit2, relRevisit2 := win.c.Hold(u3, 80)
			defer relRevisit2()
			for revisit2.Peek() == nil || win.c.running != 0 {
				synctest.Wait()
				drainPosted(win.posted)
			}
			if w, h := ui.ImageSize(revisit2.Peek()); w != 128 || h != 128 {
				t.Fatalf("revisit Hold(80) after 512px release decoded at %gx%g, want 128x128", w, h)
			}
			if got := hits.Load(); got != 1 {
				t.Fatalf("HTTP hits after second revisit = %d, want 1", got)
			}
		})
	})

	t.Run("diskless RAM raw reuse after idle release reloads at 128px", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var hits atomic.Int32
			cdn := memLink{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				w.Header().Set("Content-Length", strconv.Itoa(len(compact)))
				_, _ = w.Write(compact)
			})}
			win := newWindow(t, cdn)
			win.c.now = time.Now

			u1 := cdnURL + "/sq-mq/ram-only/image?X-Amz-Signature=sig1"
			u2 := cdnURL + "/sq-mq/ram-only/image?X-Amz-Signature=sig2"

			sig1, rel1 := win.c.Hold(u1, 512)
			for sig1.Peek() == nil || win.c.running != 0 {
				synctest.Wait()
				drainPosted(win.posted)
			}
			if w, h := ui.ImageSize(sig1.Peek()); w != 512 || h != 512 {
				t.Fatalf("initial Hold(512) decoded at %gx%g, want 512x512", w, h)
			}
			rel1()

			time.Sleep(6 * time.Second)
			synctest.Wait()
			drainPosted(win.posted)

			sig2, rel2 := win.c.Hold(u2, 80)
			defer rel2()
			for sig2.Peek() == nil || win.c.running != 0 {
				synctest.Wait()
				drainPosted(win.posted)
			}
			if w, h := ui.ImageSize(sig2.Peek()); w != 128 || h != 128 {
				t.Fatalf("diskless revisit Hold(80) decoded at %gx%g, want 128x128", w, h)
			}
			if got := hits.Load(); got != 1 {
				t.Fatalf("HTTP hits = %d, want 1 (should reuse RAM raw bytes)", got)
			}
		})
	})

	t.Run("concurrent upgrade keeps live bitmap and ReleaseDecoded resumes at remaining holder want", func(t *testing.T) {
		var hits atomic.Int32
		blockFirst := make(chan struct{})
		cdn := memLink{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if hits.Add(1) == 1 {
				<-blockFirst
			}
			w.Header().Set("Content-Length", strconv.Itoa(len(oversized)))
			_, _ = w.Write(oversized)
		})}
		posted := make(chan func(), 64)
		c := NewWith(func(fn func()) { posted <- fn }, cdn).WithDisk(t.TempDir())
		u := cdnURL + "/sq-mq/concurrent/image?X-Amz-Signature=sig1"

		thumbSig, relThumb := c.Hold(u, 80)
		defer relThumb()
		detailSig, relDetail := c.Hold(u, 512)
		if detailSig != thumbSig {
			t.Fatal("concurrent Hold on fixed URL created separate Signals")
		}
		close(blockFirst)
		for c.running != 0 {
			(<-posted)()
		}
		if w, h := ui.ImageSize(detailSig.Peek()); w != 512 || h != 512 {
			t.Fatalf("concurrent upgrade ended at %gx%g, want 512x512", w, h)
		}

		// Releasing detail while 80px remains held must not downgrade the live bitmap.
		relDetail()
		if w, h := ui.ImageSize(thumbSig.Peek()); w != 512 || h != 512 {
			t.Fatalf("releasing detail downgraded live bitmap to %gx%g, want 512x512", w, h)
		}

		// After hide-to-tray ReleaseDecoded + Resume, only the 80px holder remains,
		// so Resume must reload at 128px instead of the released 512px detail size.
		c.Pause()
		c.ReleaseDecoded()
		c.Resume()
		for thumbSig.Peek() == nil || c.running != 0 {
			(<-posted)()
		}
		if w, h := ui.ImageSize(thumbSig.Peek()); w != 128 || h != 128 {
			t.Fatalf("Resume with only 80px holder decoded at %gx%g, want 128x128", w, h)
		}
		if got := hits.Load(); got != 1 {
			t.Fatalf("HTTP hits = %d, want 1", got)
		}
	})

	t.Run("budget eviction does not resurrect oversized upload bitmap for 80px thumbnail", func(t *testing.T) {
		var hits atomic.Int32
		cdn := memLink{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.Header().Set("Content-Length", strconv.Itoa(len(compact)))
			_, _ = w.Write(compact)
		})}
		win := newWindow(t, cdn)
		c := win.c

		u1 := cdnURL + "/sq-mq/evict/image?X-Amz-Signature=sig1"
		u2 := cdnURL + "/sq-mq/evict/image?X-Amz-Signature=sig2"

		sig1, rel1 := c.Hold(u1, 512)
		for sig1.Peek() == nil || c.running != 0 {
			(<-win.posted)()
		}
		evictedBM := sig1.Peek()
		rel1()

		c.keep = 1
		c.sweep(win.clock)
		drainPosted(win.posted)
		if c.Peek(u1, 512) != nil {
			t.Fatal("expected budget sweep to evict unheld 512px cover")
		}

		c.keep = keepBytes
		sig2, rel2 := c.Hold(u2, 80)
		defer rel2()
		for sig2.Peek() == nil || c.running != 0 {
			(<-win.posted)()
		}
		runtime.KeepAlive(evictedBM)
		if w, h := ui.ImageSize(sig2.Peek()); w != 128 || h != 128 {
			t.Fatalf("Hold(80) after budget eviction decoded at %gx%g, want 128x128", w, h)
		}
		if got := hits.Load(); got != 1 {
			t.Fatalf("HTTP hits = %d, want 1", got)
		}
	})
}

func TestDecodeBitmapScaledReleasePixelsFreesAndRestoresUpright(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	exifData := exifRotatedJPEG(t, 1400, 700)
	var hits atomic.Int32
	cdn := memLink{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "exif-fixed") {
			hits.Add(1)
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(exifData)))
		_, _ = w.Write(exifData)
	})}

	clock := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	posted := make(chan func(), 64)
	c := NewWith(func(fn func()) { posted <- fn }, cdn).WithDisk(t.TempDir()).WithClock(func() time.Time { return clock })

	u := cdnURL + "/exif-fixed.jpg"
	sig, rel := c.Hold(u, 256)
	for sig.Peek() == nil {
		(<-posted)()
	}
	bm := sig.Peek().(*ui.Bitmap)
	if w, h := ui.ImageSize(bm); w != 128 || h != 256 {
		t.Fatalf("initial EXIF cover size = %gx%g, want 128x256", w, h)
	}
	rel()

	// Advance past shownLately and sweep: ReleasePixelsWith must mark entry
	// released and allow clean upright restoration if bm is still rendered.
	clock = clock.Add(shownLately + time.Second)
	c.sweep(clock)
	drainPosted(posted)

	k, b := Key(u, 256)
	e := c.entries[coverKey{k, b}]
	if e == nil || !e.pixelsReleased {
		t.Fatalf("expected EXIF DecodeBitmapScaled entry to release pixels: %+v", e)
	}
	if c.Peek(u, 256) != nil {
		t.Fatal("Peek must not return a pixel-released bitmap")
	}

	// Rendering the released bitmap exercises ReleasePixelsWith's restore closure upright.
	tt := ui.NewTester(func() {
		ui.Image(func() ui.ImageSource { return bm }).Fit(ui.Contain).Style(style.Width(60), style.Height(120))
	}, 60, 120)
	defer tt.Close()
	tt.Frame()
	got := testkit.RenderImage(t, tt)
	if got.RGBAAt(30, 20).R < 200 || got.RGBAAt(30, 100).B < 200 {
		t.Fatalf("restored EXIF cover lost orientation: top=%v bottom=%v", got.RGBAAt(30, 20), got.RGBAAt(30, 100))
	}

	// Revisiting a pixelsReleased entry via Hold must reload asynchronously from
	// disk (zero extra HTTP hits) rather than handing a pixel-less bitmap to GPU.
	revisitSig, relRevisit := c.Hold(u, 256)
	defer relRevisit()
	if revisitSig.Peek() != nil {
		t.Fatal("Hold on pixelsReleased entry should reload asynchronously instead of returning pixel-less bitmap")
	}
	for revisitSig.Peek() == nil {
		(<-posted)()
	}
	if gotHits := hits.Load(); gotHits != 1 {
		t.Fatalf("revisit fetched from network (%d hits), expected disk cache hit", gotHits)
	}

	// Without disk cache and with a payload > rawMaxBytes (no backing store),
	// sweep must evict the entry so RGBA memory is actually freed instead of no-op.
	noDisk := NewWith(func(fn func()) { posted <- fn }, memLink{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var big bytes.Buffer
		_ = (&png.Encoder{CompressionLevel: png.NoCompression}).Encode(&big, image.NewRGBA(image.Rect(0, 0, 512, 512)))
		_, _ = w.Write(big.Bytes())
	})}).WithClock(func() time.Time { return clock })
	uBig := cdnURL + "/big-nodisk.png"
	bigSig, bigRel := noDisk.Hold(uBig, 256)
	for bigSig.Peek() == nil {
		(<-posted)()
	}
	bigRel()
	clock = clock.Add(shownLately + time.Second)
	noDisk.sweep(clock)
	drainPosted(posted)
	if len(noDisk.entries) != 0 || noDisk.bytes != 0 {
		t.Fatalf("entry without backing store was not evicted on sweep: entries=%d bytes=%d", len(noDisk.entries), noDisk.bytes)
	}
}

func TestDecodeAndFitGoSingleDecodeOversizedJPEG(t *testing.T) {
	t.Parallel()

	big := photo(t, 1400)
	img, full, err := decodeAndFitGo(big, 256)
	if err != nil {
		t.Fatal(err)
	}
	if full {
		t.Fatal("oversized JPEG reported full=true")
	}
	if w, h := ui.ImageSize(img); w != 256 || h != 256 {
		t.Fatalf("decoded oversized JPEG at %gx%g, want 256x256", w, h)
	}

	small := photo(t, 80)
	imgSmall, fullSmall, err := decodeAndFitGo(small, 256)
	if err != nil {
		t.Fatal(err)
	}
	if !fullSmall {
		t.Fatal("small JPEG within limit reported full=false")
	}
	if w, h := ui.ImageSize(imgSmall); w != 80 || h != 80 {
		t.Fatalf("decoded small JPEG at %gx%g, want 80x80", w, h)
	}
}

func TestNativePressureEvictionIdleSweepAndGhostCap(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	pic := photo(t, 128)

	t.Run("pressure bypasses shownLately on native", func(t *testing.T) {
		cdn := memLink{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write(pic)
		})}
		clock := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
		posted := make(chan func(), 256)
		c := NewWith(func(fn func()) { posted <- fn }, cdn).WithClock(func() time.Time { return clock })

		// Load one cover to learn exact decodedBytes, then cap at 2 covers.
		s0, r0 := c.Hold(cdnURL+"/p/0/{w}x{h}bb.jpg", 128)
		for s0.Peek() == nil {
			(<-posted)()
		}
		oneBytes := decodedBytes(s0.Peek())
		r0()
		c.WithBudget(2 * oneBytes)

		for i := 1; i <= 6; i++ {
			clock = clock.Add(50 * time.Millisecond) // strictly within shownLately (5s)
			s, r := c.Hold(fmt.Sprintf("%s/p/%d/{w}x{h}bb.jpg", cdnURL, i), 128)
			for s.Peek() == nil {
				(<-posted)()
			}
			r()
			drainPosted(posted)
		}
		if c.bytes > c.keep {
			t.Fatalf("pressure eviction bypassed by shownLately: c.bytes=%d > c.keep=%d", c.bytes, c.keep)
		}
	})

	t.Run("one-shot idle sweep reclaims released holds after shownLately", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			cdn := memLink{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write(pic)
			})}
			win := newWindow(t, cdn)
			win.c.now = time.Now

			tpl := cdnURL + "/idle/{w}x{h}bb.jpg"
			sig, rel := win.c.Hold(tpl, 128)
			for sig.Peek() == nil {
				synctest.Wait()
				drainPosted(win.posted)
			}
			rel()
			// Wait just past shownLately + idleSweepGrace (much less than 60s sweepEvery)
			// with zero further Get/Hold interactions.
			time.Sleep(shownLately + idleSweepGrace + 50*time.Millisecond)
			synctest.Wait()
			drainPosted(win.posted)

			k, b := Key(tpl, 128)
			e := win.c.entries[coverKey{k, b}]
			if e == nil || !e.pixelsReleased {
				t.Fatalf("idle sweep did not release pixels after shownLately: %+v", e)
			}
		})
	})

	t.Run("ghost cap bounds released entries and drops canceled empties immediately", func(t *testing.T) {
		block := make(chan struct{})
		defer close(block)
		cdn := memLink{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Path, "cancel") {
				select {
				case <-r.Context().Done():
				case <-block:
				}
				return
			}
			_, _ = w.Write(pic)
		})}
		clock := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
		posted := make(chan func(), 256)
		c := NewWith(func(fn func()) { posted <- fn }, cdn).WithClock(func() time.Time { return clock })
		c.maxReleased = 4

		for i := range 10 {
			tpl := fmt.Sprintf("%s/ok-%02d/{w}x{h}bb.jpg", cdnURL, i)
			sig, rel := c.Hold(tpl, 128)
			for sig.Peek() == nil {
				(<-posted)()
			}
			rel()
			clock = clock.Add(10 * time.Millisecond)
		}
		// Queue 10 canceled entries (6 running, 4 queued) and release immediately.
		var cancelRels []func()
		for i := range 10 {
			_, rel := c.Hold(fmt.Sprintf("%s/cancel-%02d/{w}x{h}bb.jpg", cdnURL, i), 128)
			cancelRels = append(cancelRels, rel)
		}
		for _, rel := range cancelRels {
			rel()
		}
		// Hold all 6 fast covers at once so pump cancels all 6 running stalled fetches.
		var kickSigs []*ui.Signal[ui.ImageSource]
		var kickRels []func()
		for i := range slots {
			sig, rel := c.Hold(fmt.Sprintf("%s/kick-%02d/{w}x{h}bb.jpg", cdnURL, i), 128)
			kickSigs = append(kickSigs, sig)
			kickRels = append(kickRels, rel)
		}
		for {
			loaded := 0
			for _, sig := range kickSigs {
				if sig.Peek() != nil {
					loaded++
				}
			}
			if loaded == slots && c.running == 0 {
				break
			}
			(<-posted)()
		}
		for _, rel := range kickRels {
			rel()
		}

		clock = clock.Add(shownLately + time.Second)
		c.sweep(clock)
		for drainPosted(posted) > 0 {
		}

		emptyGhosts := 0
		releasedGhosts := 0
		for _, e := range c.entries {
			if e.img == nil && e.failures == 0 {
				emptyGhosts++
			}
			if e.pixelsReleased {
				releasedGhosts++
			}
		}
		if emptyGhosts != 0 {
			t.Fatalf("empty canceled ghost entries = %d, want 0", emptyGhosts)
		}
		if releasedGhosts > c.maxReleased {
			t.Fatalf("released ghost entries = %d, want <= %d", releasedGhosts, c.maxReleased)
		}
	})
}

func TestDownloadPreallocTrimsExactCapacity(t *testing.T) {
	t.Parallel()
	body := bytes.Repeat([]byte("a"), 45000) // non-power-of-two size
	wantCap := cap(make([]byte, len(body)))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/chunked" {
			w.(http.Flusher).Flush()
		} else {
			w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		}
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)

	c := NewWith(nil, http.DefaultTransport)
	for _, path := range []string{"/sized", "/chunked"} {
		data, status, err := c.download(context.Background(), srv.URL+path)
		if err != nil || status != http.StatusOK {
			t.Fatalf("download(%s) = (%d, %v)", path, status, err)
		}
		if len(data) != len(body) || cap(data) > wantCap {
			t.Fatalf("download(%s): len=%d cap=%d, want len=%d cap<=%d", path, len(data), cap(data), len(body), wantCap)
		}
	}
}

func TestSignedUploadDedupDoesNotReuseReleasedBitmap(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	raw := exifRotatedJPEG(t, 128, 128)
	win := newWindow(t, memLink{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(raw)
	})})
	c := win.c
	defer c.Pause()

	a := cdnURL + "/upload-a?X-Amz-Signature=sigA"
	b := cdnURL + "/upload-b?X-Amz-Signature=sigB"
	sigA, relA := c.Hold(a, 128)
	for c.running != 0 {
		(<-win.posted)()
	}
	bmA := sigA.Peek()
	relA()

	win.clock = win.clock.Add(shownLately + time.Second)
	c.sweep(win.clock)
	if c.Peek(a, 128) != nil {
		t.Fatal("expected upload A pixels released")
	}
	// Evict A's raw bytes so bmA's restore closure would fail if reused.
	for i := range rawMaxEntries {
		c.putRaw(fmt.Sprintf("%s/evict-%d", cdnURL, i), 64, []byte{1})
	}
	if _, ok := c.PeekBytes(a); ok {
		t.Fatal("expected upload A raw bytes evicted")
	}

	sigB, relB := c.Hold(b, 128)
	defer relB()
	for c.running != 0 {
		(<-win.posted)()
	}
	if sigB.Peek() == bmA {
		t.Fatal("upload B reused pixel-released bitmap from upload A")
	}
	tt := ui.NewTester(func() {
		ui.Image(sigB).Fit(ui.Contain).Style(style.Width(128), style.Height(128))
	}, 128, 128)
	defer tt.Close()
	tt.Frame()
	img := testkit.RenderImage(t, tt)
	if img.RGBAAt(64, 20).R < 200 || img.RGBAAt(64, 100).B < 200 {
		t.Fatalf("upload B rendered blank/wrong pixels: top=%v bottom=%v", img.RGBAAt(64, 20), img.RGBAAt(64, 100))
	}
}

func TestPreviewAliasedThumbnailKeepsPixelsAcrossSweep(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	raw := exifRotatedJPEG(t, 128, 128)
	win := newWindow(t, memLink{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(raw)
	})})
	c := win.c
	defer c.Pause()

	tpl := cdnURL + "/wasm-alias/{w}x{h}.jpg"
	sig, rel := c.Hold(tpl, 128)
	for c.running != 0 {
		(<-win.posted)()
	}
	bm := sig.Peek().(*ui.Bitmap)
	c.previews.put(tpl, bm) // mirrors decode_js.go aliasing pic.thumb = full for <=128px
	rel()

	win.clock = win.clock.Add(shownLately + time.Second)
	c.sweep(win.clock)
	for i := range rawMaxEntries {
		c.putRaw(fmt.Sprintf("%s/evict-%d", cdnURL, i), 64, []byte{1})
	}
	if _, ok := c.PeekBytes(tpl); ok {
		t.Fatal("expected raw bytes evicted")
	}

	smallSig, relSmall := c.Hold(tpl, 64)
	defer relSmall()
	for c.running != 0 {
		(<-win.posted)()
	}
	tt := ui.NewTester(func() {
		ui.Image(smallSig).Fit(ui.Contain).Style(style.Width(128), style.Height(128))
	}, 128, 128)
	defer tt.Close()
	tt.Frame()
	img := testkit.RenderImage(t, tt)
	if img.RGBAAt(64, 20).R < 200 || img.RGBAAt(64, 100).B < 200 {
		t.Fatalf("preview-aliased thumbnail rendered blank: top=%v bottom=%v", img.RGBAAt(64, 20), img.RGBAAt(64, 100))
	}
}

func TestGetOnReleasedEntryTriggersAsyncReload(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	raw := exifRotatedJPEG(t, 128, 128)
	win := newWindow(t, memLink{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(raw)
	})})
	c := win.c
	defer c.Pause()

	u := cdnURL + "/fixed-get.jpg"
	_, rel := c.Hold(u, 128)
	for c.running != 0 {
		(<-win.posted)()
	}
	rel()

	win.clock = win.clock.Add(shownLately + time.Second)
	c.sweep(win.clock)
	for i := range rawMaxEntries {
		c.putRaw(fmt.Sprintf("%s/evict-%d", cdnURL, i), 64, []byte{1})
	}
	if _, ok := c.PeekBytes(u); ok {
		t.Fatal("expected raw bytes evicted")
	}

	// Get on a pixel-released entry must drop the pixel-less bitmap and start
	// an async reload rather than leaving a broken bitmap for Hold/Peek.
	if got := c.Get(u, 128); got != nil {
		t.Fatal("Get returned pixel-released bitmap instead of scheduling reload")
	}
	if c.running == 0 {
		t.Fatal("Get did not start async reload for pixel-released entry")
	}
	sig, rel2 := c.Hold(u, 128)
	defer rel2()
	for c.running != 0 {
		(<-win.posted)()
	}
	tt := ui.NewTester(func() {
		ui.Image(sig).Fit(ui.Contain).Style(style.Width(128), style.Height(128))
	}, 128, 128)
	defer tt.Close()
	tt.Frame()
	img := testkit.RenderImage(t, tt)
	if img.RGBAAt(64, 20).R < 200 || img.RGBAAt(64, 100).B < 200 {
		t.Fatalf("Get->Hold reload rendered blank: top=%v bottom=%v", img.RGBAAt(64, 20), img.RGBAAt(64, 100))
	}
}

func TestSweepDuringSignedUploadDecodeAndJoinIsRaceFree(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	small := photo(t, 128)
	big := photo(t, 1200)

	t.Run("sweep while second signed upload is decoding", func(t *testing.T) {
		w := newWindow(t, memLink{http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/a" {
				_, _ = rw.Write(small)
				return
			}
			_, _ = rw.Write(big)
		})})
		c := w.c
		defer c.Pause()

		_, relA := c.Hold(cdnURL+"/a?X-Amz-Signature=foo", 128)
		for c.running != 0 {
			(<-w.posted)()
		}
		relA()

		w.clock = w.clock.Add(shownLately + time.Second)
		_, relB := c.Hold(cdnURL+"/b?X-Amz-Signature=bar", 1200)
		defer relB()

		deadline := time.Now().Add(5 * time.Second)
		for {
			c.uploads.mu.Lock()
			n := len(c.uploads.recent)
			c.uploads.mu.Unlock()
			if n == 2 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for second upload record, got n=%d", n)
			}
			runtime.Gosched()
		}
		c.sweep(w.clock)
		for c.running != 0 {
			(<-w.posted)()
		}
	})

	t.Run("sweep after signed upload joins intercepts released bitmap", func(t *testing.T) {
		w := newWindow(t, memLink{http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			_, _ = rw.Write(small)
		})})
		c := w.c.WithDisk(t.TempDir())
		defer c.Pause()

		sigA, relA := c.Hold(cdnURL+"/a?X-Amz-Signature=foo", 128)
		for c.running != 0 {
			(<-w.posted)()
		}
		old := sigA.Peek()
		relA()

		w.clock = w.clock.Add(shownLately + time.Second)
		sigB, relB := c.Hold(cdnURL+"/b?X-Amz-Signature=bar", 128)
		defer relB()

		deadline := time.Now().Add(5 * time.Second)
		for len(w.posted) == 0 {
			if time.Now().After(deadline) {
				t.Fatal("timed out waiting for joined upload completion")
			}
			runtime.Gosched()
		}
		// Release A's pixels before B's posted completion runs on the UI thread.
		c.sweep(w.clock)
		for c.running != 0 {
			(<-w.posted)()
		}
		if sigB.Peek() == nil || sigB.Peek() == old {
			t.Fatalf("in-flight upload join published released bitmap: got=%p old=%p", sigB.Peek(), old)
		}
	})
}

func TestWeakPreviewDoesNotReuseReleasedBitmap(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	raw := exifRotatedJPEG(t, 256, 256)
	w := newWindow(t, memLink{http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		_, _ = rw.Write(raw)
	})})
	c := w.c
	defer c.Pause()

	a := cdnURL + "/weak-a?X-Amz-Signature=a"
	b := cdnURL + "/weak-b?X-Amz-Signature=b"
	sigA, relA := c.Hold(a, 256)
	for c.running != 0 {
		(<-w.posted)()
	}
	bm := sigA.Peek().(*ui.Bitmap)
	sigB, relB := c.Hold(b, 256)
	for c.running != 0 {
		(<-w.posted)()
	}
	if sigB.Peek() != bm {
		t.Fatal("expected identical signed uploads to share bitmap")
	}

	// Simulate Wasm preview storing weak full reference to bm when A is evicted,
	// while B later releases bm's pixels and raw bytes are evicted.
	thumb := ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 128, 128)))
	c.previews.put(keyOf(a), thumb)
	relA()
	c.previews.images[keyOf(a)] = preview{thumb: thumb, full: weak.Make(bm), loaded: 256}
	delete(c.entries, coverKey{keyOf(a), 0})
	c.refs[bm] = 1

	relB()
	w.clock = w.clock.Add(shownLately + time.Second)
	c.sweep(w.clock)
	if !c.isBitmapReleased(bm) {
		t.Fatal("expected shared bitmap pixels released after B swept")
	}
	for i := range rawMaxEntries {
		c.putRaw(fmt.Sprintf("%s/evict-%d", cdnURL, i), 64, []byte{1})
	}
	if _, ok := c.PeekBytes(b); ok {
		t.Fatal("expected raw bytes evicted")
	}

	revisit, relRevisit := c.Hold(a, 256)
	defer relRevisit()
	if revisit.Peek() == bm || c.running == 0 {
		t.Fatalf("weak preview reused released bitmap: same=%v running=%d", revisit.Peek() == bm, c.running)
	}
	for c.running != 0 {
		(<-w.posted)()
	}
	tt := ui.NewTester(func() {
		ui.Image(revisit).Fit(ui.Contain).Style(style.Width(128), style.Height(128))
	}, 128, 128)
	defer tt.Close()
	tt.Frame()
	img := testkit.RenderImage(t, tt)
	if img.RGBAAt(64, 20).R < 200 || img.RGBAAt(64, 100).B < 200 {
		t.Fatalf("reloaded cover after weak preview skip rendered blank: top=%v bottom=%v", img.RGBAAt(64, 20), img.RGBAAt(64, 100))
	}
}

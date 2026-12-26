package ui

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/mode"
	"amdl/internal/themes"
)

func syntheticWallpaperPNGHeader(width, height uint32) []byte {
	var buf bytes.Buffer
	buf.WriteString("\x89PNG\r\n\x1a\n")
	writeChunk := func(typ string, data []byte) {
		var lenBuf [4]byte
		binary.BigEndian.PutUint32(lenBuf[:], uint32(len(data)))
		buf.Write(lenBuf[:])
		buf.WriteString(typ)
		buf.Write(data)
		crc := crc32.NewIEEE()
		_, _ = crc.Write([]byte(typ))
		_, _ = crc.Write(data)
		var crcBuf [4]byte
		binary.BigEndian.PutUint32(crcBuf[:], crc.Sum32())
		buf.Write(crcBuf[:])
	}
	var ihdr [13]byte
	binary.BigEndian.PutUint32(ihdr[0:4], width)
	binary.BigEndian.PutUint32(ihdr[4:8], height)
	ihdr[8] = 8
	ihdr[9] = 2
	writeChunk("IHDR", ihdr[:])
	writeChunk("IEND", nil)
	return buf.Bytes()
}

func TestDecodeWallpaperRejectsExcessiveDimensionsBeforeDecode(t *testing.T) {
	t.Parallel()

	var wideBuf bytes.Buffer
	if err := png.Encode(&wideBuf, image.NewRGBA(image.Rect(0, 0, 8500, 16))); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		raw  []byte
	}{
		{name: "real 8500x16 PNG", raw: wideBuf.Bytes()},
		{name: "synthetic 20000x20000 bomb", raw: syntheticWallpaperPNGHeader(20000, 20000)},
		{name: "synthetic 7000x7000 exceeds total pixels", raw: syntheticWallpaperPNGHeader(7000, 7000)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if ent, err := decodeWallpaperEntryGo(tc.raw, true); !errors.Is(err, themes.ErrTooLarge) {
				t.Fatalf("decodeWallpaperEntryGo(%s) = (%+v, %v), want themes.ErrTooLarge", tc.name, ent, err)
			}
			if bmp, err := decodeWallpaperFullGo(tc.raw); !errors.Is(err, themes.ErrTooLarge) {
				t.Fatalf("decodeWallpaperFullGo(%s) = (%+v, %v), want themes.ErrTooLarge", tc.name, bmp, err)
			}
		})
	}
}

func smallValidWallpaperPNG(t *testing.T) []byte {
	t.Helper()
	im := image.NewRGBA(image.Rect(0, 0, 320, 200))
	for y := range 200 {
		for x := range 320 {
			im.SetRGBA(x, y, color.RGBA{R: byte(x), G: byte(y), B: 180, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, im); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestWallpaperCacheFullBitmapCapAndRawRelease(t *testing.T) {
	t.Parallel()

	raw := smallValidWallpaperPNG(t)
	var fetches atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fetches.Add(1)
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(raw)
	}))
	t.Cleanup(srv.Close)

	wc := newWallpaperCache()
	const count = wallpaperFullKeep + 3
	urls := make([]string, count)
	for i := range count {
		urls[i] = fmt.Sprintf("%s/sharp-%d.png", srv.URL, i)
		done := make(chan struct{}, 1)
		wc.getEntry(urls[i], nil, urls[i], true, func() { done <- struct{}{} })
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out loading wallpaper %d", i)
		}
	}

	wc.mu.Lock()
	fullCount := 0
	for i, u := range urls {
		ent := wc.entries[u]
		if ent == nil || len(ent.small) == 0 {
			wc.mu.Unlock()
			t.Fatalf("wallpaper %d missing lightweight small thumbnail", i)
		}
		if len(ent.raw) != 0 {
			wc.mu.Unlock()
			t.Fatalf("wallpaper %d retained %d raw bytes in RAM", i, len(ent.raw))
		}
		if ent.bmp != nil {
			fullCount++
		}
	}
	wc.mu.Unlock()
	if fullCount != wallpaperFullKeep {
		t.Fatalf("retained full bitmaps = %d, want %d", fullCount, wallpaperFullKeep)
	}

	// Returning to an evicted sharp wallpaper re-decodes its full bitmap on demand
	// while keeping total full bitmaps capped at wallpaperFullKeep.
	reloaded := make(chan struct{}, 1)
	ent0, errText := wc.getEntry(urls[0], nil, urls[0], true, func() { reloaded <- struct{}{} })
	if errText != "" || !wc.hasImage(ent0) {
		t.Fatalf("evicted sharp wallpaper lost thumbnail entry: ent=%v err=%q", ent0, errText)
	}
	select {
	case <-reloaded:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out reloading full-res bitmap for evicted wallpaper")
	}
	if wc.entryBitmap(ent0) == nil {
		t.Fatal("expected reloaded full-res bitmap for urls[0]")
	}
	wc.mu.Lock()
	fullAfter := 0
	for _, u := range urls {
		if wc.entries[u].bmp != nil {
			fullAfter++
		}
	}
	wc.mu.Unlock()
	if fullAfter != wallpaperFullKeep {
		t.Fatalf("full bitmaps after reload = %d, want %d", fullAfter, wallpaperFullKeep)
	}

	// Blurred mode (needFull=false) must never retain raw bytes in RAM and still
	// support lazy ensureFull re-fetch when the user later lowers blur to 0.
	blurURL := srv.URL + "/blurred.png"
	blurDone := make(chan struct{}, 1)
	wc.getEntry(blurURL, nil, blurURL, false, func() { blurDone <- struct{}{} })
	select {
	case <-blurDone:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out loading blurred wallpaper")
	}
	blurEnt, _ := wc.getCached(blurURL)
	if blurEnt == nil || wc.entryBitmap(blurEnt) != nil {
		t.Fatalf("blurred wallpaper unexpectedly decoded full bmp: %+v", blurEnt)
	}
	wc.mu.Lock()
	blurRawLen := len(blurEnt.raw)
	wc.mu.Unlock()
	if blurRawLen != 0 {
		t.Fatalf("blurred wallpaper retained %d raw bytes in RAM, want 0", blurRawLen)
	}

	fullDone := make(chan struct{}, 1)
	wc.ensureFull(blurEnt, func() { fullDone <- struct{}{} })
	select {
	case <-fullDone:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out decoding full-res bitmap on blur->0 transition")
	}
	if wc.entryBitmap(blurEnt) == nil {
		t.Fatal("ensureFull did not populate full-res bitmap")
	}
}

func TestWallpaperCachePreservesErrGenRetryWithCap(t *testing.T) {
	t.Parallel()

	raw := smallValidWallpaperPNG(t)
	wc := newWallpaperCache()
	key := "https://example.invalid/retry-cap.png"
	release := make(chan struct{})
	firstDone := make(chan struct{}, 1)

	wc.getEntry(key, func(context.Context, string) ([]byte, error) {
		<-release
		return nil, context.DeadlineExceeded
	}, key, true, func() { firstDone <- struct{}{} })

	// Abandon in-flight failure via clearError -> errGen advances so stale error is ignored.
	wc.clearError(key)
	close(release)
	<-firstDone

	retryDone := make(chan struct{}, 1)
	_, errText := wc.getEntry(key, func(context.Context, string) ([]byte, error) {
		return raw, nil
	}, key, true, func() { retryDone <- struct{}{} })
	if errText != "" {
		t.Fatalf("abandoned error blocked retry: %q", errText)
	}
	select {
	case <-retryDone:
	case <-time.After(5 * time.Second):
		t.Fatal("retry fetch timed out")
	}
	if ent, errText := wc.getCached(key); !wc.hasImage(ent) || wc.entryBitmap(ent) == nil || errText != "" {
		t.Fatalf("retry did not populate full wallpaper cleanly: hasImage=%v bmp=%v err=%q", wc.hasImage(ent), wc.entryBitmap(ent) != nil, errText)
	}
}

func TestWallpaperEnsureFullFailureDoesNotLoopAndKeepsThumbnail(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	var hits atomic.Int32
	var allowSuccess atomic.Bool
	hitCh := make(chan struct{}, 8)
	goodPNG := smallValidWallpaperPNG(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		select {
		case hitCh <- struct{}{}:
		default:
		}
		if !allowSuccess.Load() {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(goodPNG)
	}))
	t.Cleanup(srv.Close)

	a, _ := newTestApp(mode.DefaultSettings())
	a.ensureSignals()
	a.wallpapers = newWallpaperCache()
	u := srv.URL + "/deleted.png"

	seeded := make(chan struct{})
	a.wallpapers.getEntryFromBytes(u, goodPNG, false, func() { close(seeded) })
	<-seeded

	ed := a.ensureThemeEditor()
	ed.open = true
	ed.draft = BuiltinThemeByID("default").Clone()
	zero := float32(0)
	ed.draft.Background = &themes.Background{Mode: "image", ImageURL: u, Blur: &zero}

	tt := ui.NewTester(a.wallpaperLayer, 320, 240)
	defer tt.Close()
	tt.Frame()
	select {
	case <-hitCh:
	case <-time.After(3 * time.Second):
		t.Fatal("initial ensureFull HTTP GET never fired")
	}
	deadline := time.After(3 * time.Second)
	for a.wallpaperErrMsg == "" {
		tt.Frame()
		tt.Advance(16 * time.Millisecond)
		select {
		case <-hitCh:
			t.Fatalf("ensureFull failure looped into extra HTTP GET (%d)", hits.Load())
		case <-deadline:
			t.Fatal("timed out waiting for wallpaper error message")
		default:
		}
	}
	// Run extra frames and a short quiet window to confirm no second GET loops.
	for range 10 {
		tt.Frame()
		tt.Advance(16 * time.Millisecond)
	}
	select {
	case <-hitCh:
		t.Fatalf("ensureFull failure triggered extra HTTP GET (%d)", hits.Load())
	case <-time.After(40 * time.Millisecond):
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("ensureFull failure triggered %d HTTP GETs without user interaction, want 1", got)
	}
	if ent, _ := a.wallpapers.getCached(u); !a.wallpapers.hasSmall(ent) {
		t.Fatal("cached thumbnail was lost after ensureFull 404")
	}

	// Explicit retry via clearError advances errGen and succeeds cleanly.
	allowSuccess.Store(true)
	a.wallpapers.clearError(u)
	bumpSignal(a.sig.revWallpaper)
	tt.Frame()
	select {
	case <-hitCh:
	case <-time.After(3 * time.Second):
		t.Fatal("explicit retry HTTP GET never fired")
	}
	retryDeadline := time.After(3 * time.Second)
	for {
		tt.Frame()
		tt.Advance(16 * time.Millisecond)
		if ent, _ := a.wallpapers.getCached(u); a.wallpapers.entryBitmap(ent) != nil && a.wallpaperErrMsg == "" {
			break
		}
		select {
		case <-retryDeadline:
			t.Fatalf("explicit retry did not converge: bmp=%v err=%q", a.wallpapers.entryBitmap(func() *wallpaperEntry { e, _ := a.wallpapers.getCached(u); return e }()) != nil, a.wallpaperErrMsg)
		default:
		}
	}
}

func TestWallpaperEnsureFullRebuildsSmallAndBlurWhenRemoteChanges(t *testing.T) {
	t.Parallel()

	landscape := smallValidWallpaperPNG(t) // 320x200
	portraitImg := image.NewRGBA(image.Rect(0, 0, 200, 320))
	for y := range 320 {
		for x := range 200 {
			portraitImg.SetRGBA(x, y, color.RGBA{R: 220, G: 60, B: 40, A: 255})
		}
	}
	var portraitBuf bytes.Buffer
	if err := png.Encode(&portraitBuf, portraitImg); err != nil {
		t.Fatal(err)
	}

	var body atomic.Value
	body.Store(landscape)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(body.Load().([]byte))
	}))
	t.Cleanup(srv.Close)

	wc := newWallpaperCache()
	u := srv.URL + "/dynamic.png"
	done := make(chan struct{}, 2)
	wc.getEntry(u, nil, u, false, func() { done <- struct{}{} })
	<-done

	ent, _ := wc.getCached(u)
	oldPair := wc.blurPair(ent, 12)
	if oldPair == nil {
		t.Fatal("expected initial blur pair")
	}
	oldW, oldH := oldPair.hi.Size()
	if oldW <= oldH {
		t.Fatalf("expected landscape initial blur pair, got %dx%d", oldW, oldH)
	}

	// Remote URL changes to portrait image before blur->0 ensureFull runs.
	body.Store(portraitBuf.Bytes())
	wc.ensureFull(ent, func() { done <- struct{}{} })
	<-done

	bmp := wc.entryBitmap(ent)
	if bmp == nil {
		t.Fatal("expected full bitmap after ensureFull")
	}
	bw, bh := bmp.Size()
	wc.mu.Lock()
	sw, sh := ent.sw, ent.sh
	staleCached := len(ent.blurred)
	wc.mu.Unlock()
	if (sw > sh) != (bw > bh) {
		t.Fatalf("stale small thumbnail aspect %dx%d does not match rebuilt sharp %dx%d", sw, sh, bw, bh)
	}
	if staleCached != 0 {
		t.Fatalf("stale blurred cache entries = %d, want 0 after remote image change", staleCached)
	}
	newPair := wc.blurPair(ent, 12)
	if newPair == nil || newPair == oldPair {
		t.Fatal("expected rebuilt blur pair after remote image change")
	}
	nw, nh := newPair.hi.Size()
	if (nw > nh) != (bw > bh) {
		t.Fatalf("rebuilt blur pair aspect %dx%d does not match sharp %dx%d", nw, nh, bw, bh)
	}
}

func TestWallpaperBlurToggleMidFlightChangeAndError(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	for _, tc := range []struct {
		name    string
		success bool
	}{
		{name: "remote image changes while blur moved back >0", success: true},
		{name: "cached fullErr surfaces when blur returns to 0", success: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			portraitImg := image.NewRGBA(image.Rect(0, 0, 200, 320))
			var portraitBuf bytes.Buffer
			if err := png.Encode(&portraitBuf, portraitImg); err != nil {
				t.Fatal(err)
			}
			started := make(chan struct{}, 4)
			release := make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				started <- struct{}{}
				<-release
				if tc.success {
					w.Header().Set("Content-Type", "image/png")
					_, _ = w.Write(portraitBuf.Bytes())
				} else {
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()
			defer func() {
				select {
				case <-release:
				default:
					close(release)
				}
			}()

			a, _ := newTestApp(mode.DefaultSettings())
			a.ensureSignals()
			a.wallpapers = newWallpaperCache()
			wc := a.wallpapers
			u := srv.URL + "/toggle.png"

			seeded := make(chan struct{})
			wc.getEntryFromBytes(u, smallValidWallpaperPNG(t), false, func() { close(seeded) })
			<-seeded
			ent, _ := wc.getCached(u)
			wc.blurPair(ent, 12)
			wc.blurPair(ent, 0)

			ed := a.ensureThemeEditor()
			ed.open = true
			ed.draft = BuiltinThemeByID("default").Clone()
			blur := float32(12)
			ed.draft.Background = &themes.Background{Mode: "image", ImageURL: u, Blur: &blur}

			tt := ui.NewTester(a.wallpaperLayer, 320, 240)
			defer tt.Close()
			step := func() {
				tt.Frame()
				tt.Advance(16 * time.Millisecond)
			}
			slide := func(b float32) {
				blur = b
				bumpSignal(a.sig.revThemeDraft)
				for range 4 {
					step()
				}
			}

			for range 4 {
				step()
			}
			// Lower blur to 0 to trigger ensureFull, then slide back to 12 mid-flight.
			slide(0)
			select {
			case <-started:
			case <-time.After(3 * time.Second):
				t.Fatal("missing ensureFull GET")
			}
			slide(12)
			close(release)

			if tc.success {
				deadline := time.After(3 * time.Second)
				for {
					step()
					wc.mu.Lock()
					rebuilt := ent.bmp != nil && ent.sw < ent.sh && ent.blurred[wallpaperBlurKey(12)] != nil
					wc.mu.Unlock()
					if rebuilt {
						break
					}
					select {
					case <-deadline:
						wc.mu.Lock()
						t.Fatalf("mid-flight dynamic change did not rebuild active blur=12: bmp=%v small=%dx%d blur12=%v",
							ent.bmp != nil, ent.sw, ent.sh, ent.blurred[wallpaperBlurKey(12)] != nil)
						wc.mu.Unlock()
					default:
					}
				}
			} else {
				deadline := time.After(3 * time.Second)
				for wc.entryFullErr(ent) == "" {
					step()
					select {
					case <-deadline:
						t.Fatal("timed out waiting for cached fullErr")
					default:
					}
				}
				// Returning to blur=0 must surface the cached fullErr immediately.
				if a.wallpaperErrFor(u) != "" {
					t.Fatalf("unexpected error while blur=12: %q", a.wallpaperErrFor(u))
				}
				slide(0)
				if a.wallpaperErrFor(u) == "" {
					t.Fatalf("cached fullErr=%q not surfaced when blur returned to 0", wc.entryFullErr(ent))
				}
				// Moving blur back to >0 must clear the full-only UI error while
				// keeping the cached fullErr so returning to 0 re-surfaces it with 0 GETs.
				slide(12)
				if a.wallpaperErrFor(u) != "" {
					t.Fatalf("stale fullErr remained visible after returning to blur=12: %q", a.wallpaperErrFor(u))
				}
				if wc.entryFullErr(ent) == "" {
					t.Fatal("cached fullErr should stay recorded across blur>0")
				}
				slide(0)
				if a.wallpaperErrFor(u) == "" {
					t.Fatal("cached fullErr not re-surfaced when blur returned to 0 again")
				}
				if len(started) != 0 {
					t.Fatalf("expected 0 duplicate HTTP GETs across blur toggles, got %d", len(started))
				}
			}
		})
	}
}

//go:build !js && !race

package ui

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"math"
	"net/http"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/artwork"
	"amdl/apps/desktop/internal/listening"
	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/testkit"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
)

// TestReplayScreensShowNoSpatialOrChromaticBanding verifies that Replay
// dashboard, every Highlight Reel chapter, and the share poster sheet (both
// classic and album-glass material) render without 8-bit spatial or chromatic
// Mach banding under the new wide-ramp + opponent-chroma detector.
func TestReplayScreensShowNoSpatialOrChromaticBanding(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	// Serve a high-frequency textured cover (not an undithered smooth gradient)
	// so embedded album tiles never trigger synthetic gradient false positives.
	cover := image.NewRGBA(image.Rect(0, 0, 128, 128))
	for y := range 128 {
		for x := range 128 {
			h := uint32(x*73856093) ^ uint32(y*19349663)
			h ^= h >> 13
			h *= 1274126177
			v := uint8(60 + (h>>24)%140)
			cover.SetRGBA(x, y, color.RGBA{
				R: uint8(min(255, int(v)+30)),
				G: v,
				B: uint8(max(0, int(v)-20)),
				A: 255,
			})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, cover); err != nil {
		t.Fatalf("encode cover PNG: %v", err)
	}
	pngBytes := buf.Bytes()

	a, _ := demoApp(t)
	a.Store.SetClock(func() time.Time { return gpuDiffFixedNow })
	a.Store.Server.Read = gpuDiffFixedNow
	a.Store.Conn.Phase = client.Live
	a.Theme, a.PageMotion = "dark", false
	tr := &gpuDiffArtTracker{post: make(chan func(), 1024)}
	a.Art = artwork.NewWith(func(fn func()) {
		tr.touch()
		tr.post <- func() {
			tr.touch()
			fn()
			tr.touch()
		}
	}, roundTripFunc(func(*http.Request) (*http.Response, error) {
		tr.activeReads.Add(1)
		tr.touch()
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"image/png"}},
			Body:       &gpuDiffCountingBody{r: bytes.NewReader(pngBytes), tr: tr},
		}, nil
	}))
	previous := replayPreviewDeckFactory
	t.Cleanup(func() { replayPreviewDeckFactory = previous })
	replayPreviewDeckFactory = func(opts listening.PreviewDeckOptions) *listening.PreviewDeck {
		opts.Transport = replayNoopHTTPTransport()
		return listening.NewPreviewDeck(opts)
	}

	p, abridged := makeFull2026ReplayFixture()
	const artURL = "https://example.test/replay-textured/{w}x{h}bb.png"
	rewriteEntries := func(items []client.ReplayEntry) {
		for i := range items {
			items[i].Item.ArtworkURL = artURL
			items[i].Item.SquareVideoURL = ""
		}
	}
	rewriteRefs := func(items []client.ReplayMediaRef) {
		for i := range items {
			items[i].ArtworkURL = artURL
			items[i].SquareVideoURL = ""
		}
	}
	if p.TopArtists != nil {
		rewriteEntries(p.TopArtists.Items)
	}
	if p.TopSongs != nil {
		rewriteEntries(p.TopSongs.Items)
	}
	if p.TopAlbums != nil {
		rewriteEntries(p.TopAlbums.Items)
	}
	if p.TopPlaylists != nil {
		rewriteEntries(p.TopPlaylists.Items)
	}
	for i := range abridged.Months {
		rewriteRefs(abridged.Months[i].TopArtists)
		rewriteRefs(abridged.Months[i].TopSongs)
		rewriteRefs(abridged.Months[i].TopAlbums)
	}

	a.Store.Server.Accounts = []client.Account{{
		ID: p.AccountID, Region: p.Storefront, Default: true, Enabled: true, AppleLibrary: true, State: client.AccountActive,
	}}
	a.Store.SetReplayAccount(p.AccountID)
	rs := &a.Store.Replay
	rs.Index = store.ReplayIndexState{Loaded: true, Data: &client.ReplayIndex{
		AccountID: p.AccountID, DefaultPeriodID: p.ID, LatestYear: p.Year, Years: []int{p.Year},
	}}
	rs.Periods[p.ID] = store.ReplayPeriodState{PeriodID: p.ID, Loaded: true, Data: p}
	rs.Abridged[p.Year] = store.ReplayAbridgedState{Year: p.Year, Loaded: true, Data: abridged}
	a.openReplayScreen()

	tt := ui.NewTester(a.View, 1280, 800)
	t.Cleanup(tt.Close)
	gpuDiffConfigureTester(tt, "dark", 1, true)

	check := func(label string) {
		t.Helper()
		gpuDiffSettleWithArt(tr, tt, 4)
		img := testkit.RenderImage(t, tt)
		testkit.AssertNoSpatialBanding(t, img, label)
	}

	check("replay-dashboard-dark-1280")

	a.Theme = "light"
	tt.SetDark(false)
	check("replay-dashboard-light-1280")

	a.Theme = "dark"
	tt.SetDark(true)
	if err := tt.Click(locales.ReplayWatchReel()); err != nil {
		t.Fatalf("open highlight reel: %v", err)
	}
	t.Cleanup(func() { a.closeReplayHighlights(false) })
	slides := buildReplayHighlightSlides(p, abridged)
	if len(slides) == 0 || !a.replay.highlightsOpen {
		t.Fatal("highlight reel did not open")
	}
	for i, sl := range slides {
		if i != 0 {
			tt.Key(0, ui.KeyDown)
		}
		check("replay-reel-" + string(sl.Kind))
	}

	// Share sheet over finale: both opaque classic and live backdrop glass.
	a.replay.shareOpen, a.replay.shareURL = true, artURL
	a.bumpReplayUI()
	t.Cleanup(a.closeReplayShare)
	check("replay-share-classic-1280")

	a.Store.Themes.Active.ThemeID = "album-glass"
	a.Store.Themes.Rev++
	a.SyncStore()
	check("replay-share-glass-1280")
}

// TestReplayDirectDisplayP38BitPreservesDarkRampWhereSRGB8Bands locks in the
// production zero-FBO 8-bit Display P3 single-pass dithering contract for dark
// Replay gradients: sRGB-dithered 8-bit output passes sRGB but fails when
// requantized to Display P3, whereas direct float32 -> Display P3 conversion
// with a single target-gamut chroma-aware IGN dither (testkit.RenderDirectDisplayP38Bit)
// passes cleanly on both colored Replay ramps and neutral gray dark ramps.
func TestReplayDirectDisplayP38BitPreservesDarkRampWhereSRGB8Bands(t *testing.T) {
	t.Parallel()
	const w, h = 512, 320

	clampU8 := func(v float64) uint8 {
		if v <= 0 {
			return 0
		}
		if v >= 255 {
			return 255
		}
		return uint8(math.Round(v))
	}
	ign := func(x, y int) float64 {
		dot := float64(x)*0.06711056 + float64(y)*0.00583715
		f1 := dot - math.Floor(dot)
		f2 := 52.982919 * f1
		return ((f2 - math.Floor(f2)) - 0.5) * (254.0 / 255.0) / 255.0
	}

	evalDarkReplay := func(x, y int) [3]float64 {
		tx := float64(x) / float64(w-1)
		ty := float64(y) / float64(h-1)
		return [3]float64{
			(78 + (18-78)*tx + (24-78)*0.3*ty) / 255.0,
			(16 + (26-16)*tx + (14-16)*0.3*ty) / 255.0,
			(44 + (58-44)*tx + (30-44)*0.3*ty) / 255.0,
		}
	}

	rawRGBA8 := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			c := evalDarkReplay(x, y)
			d := ign(x, y)
			rawRGBA8.SetRGBA(x, y, color.RGBA{
				R: clampU8((c[0] + d) * 255),
				G: clampU8((c[1] + d) * 255),
				B: clampU8((c[2] + d) * 255),
				A: 255,
			})
		}
	}

	testkit.AssertNoSpatialBanding(t, rawRGBA8, "ign-dithered-srgb-8bit")
	if got := testkit.DetectSpatialBanding(testkit.SimulateWideGamut8BitRequantization(rawRGBA8, false)); len(got) == 0 {
		t.Fatal("expected RGBA8->Display-P3 requantization to trigger chromatic Mach banding")
	}

	directP3 := testkit.RenderDirectDisplayP38Bit(w, h, evalDarkReplay)
	testkit.AssertNoSpatialBanding(t, directP3, "direct-display-p3-8bit-replay-ramp")

	// Neutral gray dark ramp must remain strictly monochrome (R == G == B) and banding-free.
	neutralP3 := testkit.RenderDirectDisplayP38Bit(w, h, func(x, y int) [3]float64 {
		tx := float64(x) / float64(w-1)
		ty := float64(y) / float64(h-1)
		v := (14 + 34*tx + 10*ty) / 255.0
		return [3]float64{v, v, v}
	})
	testkit.AssertNoSpatialBanding(t, neutralP3, "direct-display-p3-8bit-neutral-ramp")
	for y := range h {
		for x := range w {
			p := neutralP3.RGBAAt(x, y)
			if p.R != p.G || p.G != p.B {
				t.Fatalf("neutral Display P3 pixel (%d,%d) lost monochrome lock: %v", x, y, p)
			}
		}
	}
}

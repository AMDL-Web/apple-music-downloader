package ui

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/artwork"
	"amdl/apps/desktop/internal/store"
	"amdl/internal/themes"
	"github.com/egoist/mygo/ui/shader"
)

func TestAllBuiltinThemesContrastAndRegistry(t *testing.T) {
	t.Parallel()
	list := BuiltinThemes()
	if len(list) != len(themes.BuiltinIDs) {
		t.Fatalf("BuiltinThemes count = %d, themes.BuiltinIDs = %d", len(list), len(themes.BuiltinIDs))
	}
	seen := map[string]bool{}
	for _, th := range list {
		seen[th.ID] = true
		if !themes.IsBuiltin(th.ID) {
			t.Errorf("preset %q missing from themes.BuiltinIDs", th.ID)
		}
		cp := th.Clone()
		if err := themes.NormalizeAndValidate(&cp); err != nil {
			t.Errorf("preset %q failed validation: %v", th.ID, err)
		}
		for _, dark := range []bool{true, false} {
			tok := CompileTokens(&th, dark, s.Color{})
			side := "light"
			if dark {
				side = "dark"
			}
			if r := Contrast(tok.Fg, tok.Ground); r < 4.5 {
				t.Errorf("preset %q (%s) Fg/Ground contrast = %.2f < 4.5", th.ID, side, r)
			}
			if r := Contrast(tok.AccentInk, tok.Accent); r < 4.5 {
				t.Errorf("preset %q (%s) AccentInk/Accent contrast = %.2f < 4.5", th.ID, side, r)
			}
			if r := Contrast(tok.PillInk, tok.Pill); r < 4.5 {
				t.Errorf("preset %q (%s) PillInk/Pill contrast = %.2f < 4.5", th.ID, side, r)
			}
		}
	}
	for _, id := range themes.BuiltinIDs {
		if !seen[id] {
			t.Errorf("themes.BuiltinIDs contains %q without matching preset in BuiltinThemes()", id)
		}
	}
}

func TestCustomThemeLiveSwitchAndWallpaperRender(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	a, run := demoApp(t)
	run(func() bool { return a.Store.Loaded })
	a.Theme = "dark"

	tt := ui.NewTester(a.View, 1280, 800)
	t.Cleanup(tt.Close)
	a.GoSettings("appearance")
	tt.Frame()

	sampleGround := func() color.RGBA {
		img := tt.Image()
		return img.RGBAAt(1270, 20)
	}

	defPx := sampleGround()
	if defPx.R > 35 || defPx.G > 35 || defPx.B > 45 {
		t.Fatalf("default dark ground pixel = %v, want near #111219", defPx)
	}

	// Switch to OLED pure black and verify instant repaint.
	a.Store.SetActiveTheme(themes.Selection{ThemeID: "oled"})
	a.SyncStore()
	tt.Frame()
	oledPx := sampleGround()
	if oledPx.R > 3 || oledPx.G > 3 || oledPx.B > 3 {
		t.Fatalf("oled dark ground pixel = %v, want pure black", oledPx)
	}

	// Switch to Warm Vinyl (warm espresso #161311) and verify repaint.
	a.Store.SetActiveTheme(themes.Selection{ThemeID: "warm-vinyl"})
	a.SyncStore()
	tt.Frame()
	vinylPx := sampleGround()
	if vinylPx.R <= oledPx.R+12 {
		t.Fatalf("warm-vinyl dark ground pixel = %v, expected warmer espresso than oled %v", vinylPx, oledPx)
	}

	// Open Theme Studio, upload a solid bright green PNG wallpaper, and verify
	// live wallpaper rendering + dimming + clean cancel revert.
	a.openThemeEditor(BuiltinThemeByID("default"), false, a.uiCtx())
	tt.Frame()

	var buf bytes.Buffer
	wallImg := image.NewRGBA(image.Rect(0, 0, 32, 32))
	for y := range 32 {
		for x := range 32 {
			wallImg.SetRGBA(x, y, color.RGBA{R: 20, G: 220, B: 60, A: 255})
		}
	}
	if err := png.Encode(&buf, wallImg); err != nil {
		t.Fatal(err)
	}
	uploaded := false
	var assetID string
	a.Store.UploadThemeAsset("image/png", buf.Bytes(), func(meta themes.AssetMeta, err error) {
		if err != nil {
			t.Errorf("UploadThemeAsset failed: %v", err)
		}
		assetID = meta.AssetID
		uploaded = true
	})
	run(func() bool { return uploaded })
	if assetID == "" {
		t.Fatal("UploadThemeAsset returned empty assetID")
	}

	blur := float32(0)
	dim := float32(0.20)
	ed := a.ensureThemeEditor()
	ed.draft.Background = &themes.Background{
		Mode:    "image",
		AssetID: assetID,
		Blur:    &blur,
		Dim:     &dim,
	}
	if a.wallpapers == nil {
		a.wallpapers = newWallpaperCache()
	}
	if _, err := a.wallpapers.putBytes(a.Store.ThemeAssetURL(assetID), buf.Bytes()); err != nil {
		t.Fatalf("putBytes: %v", err)
	}
	bumpSignal(a.sig.revThemeDraft)
	bumpSignal(a.sig.revWallpaper)
	tt.Advance(20 * time.Millisecond)
	tt.Frame()

	wallPx := sampleGround()
	if wallPx.G < 100 {
		t.Fatalf("wallpaper ground pixel = %v, expected green wallpaper visible through dim veil", wallPx)
	}

	// Cancelling the studio restores the saved Nord theme ground.
	a.closeThemeEditor()
	tt.Advance(20 * time.Millisecond)
	tt.Frame()
	revertedPx := sampleGround()
	if revertedPx.G > 80 {
		t.Fatalf("after cancel, ground pixel = %v, expected wallpaper removed", revertedPx)
	}
}

func TestCustomWallpaperPreservedAcrossAlbumGrowHeroFlightAndAlbumGlass(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	a, run := demoApp(t)
	run(func() bool { return a.Store.Loaded })
	a.Theme = "dark"
	a.PageMotion = true
	a.FlatBackdrop = false

	// Build a bright cyan-blue wallpaper so wallpaper visibility vs solid ground is unmistakable.
	var buf bytes.Buffer
	wallImg := image.NewRGBA(image.Rect(0, 0, 64, 64))
	for y := range 64 {
		for x := range 64 {
			wallImg.SetRGBA(x, y, color.RGBA{R: 30, G: 185, B: 255, A: 255})
		}
	}
	if err := png.Encode(&buf, wallImg); err != nil {
		t.Fatal(err)
	}
	var assetID string
	uploaded := false
	a.Store.UploadThemeAsset("image/png", buf.Bytes(), func(meta themes.AssetMeta, err error) {
		if err != nil {
			t.Errorf("UploadThemeAsset: %v", err)
		}
		assetID = meta.AssetID
		uploaded = true
	})
	run(func() bool { return uploaded })
	if assetID == "" {
		t.Fatal("UploadThemeAsset returned empty assetID")
	}
	a.wallpapers = newWallpaperCache()
	if _, err := a.wallpapers.putBytes(a.Store.ThemeAssetURL(assetID), buf.Bytes()); err != nil {
		t.Fatalf("putBytes: %v", err)
	}

	blur0 := float32(0)
	dim15 := float32(0.15)
	card65 := float32(0.65)
	custom := themes.Theme{
		Version: 1, ID: "custom-wall-test", Name: "Custom Wall Test",
		Backdrop: "adaptive", SidebarMaterial: "solid",
		Dark:  &themes.Colors{Ground: "#12101a", Surface: "#1b1826", Fg: "#f5f2fc", Muted: "#b3acc9", Accent: "#f472b6"},
		Light: &themes.Colors{Ground: "#faf7fc", Surface: "#ffffff", Fg: "#1d1626", Muted: "#675c78", Accent: "#c93068"},
		Background: &themes.Background{
			Mode: "image", AssetID: assetID, Blur: &blur0, Dim: &dim15, CardOpacity: &card65,
		},
	}
	saved := false
	a.Store.SaveCustomTheme(custom, true, func(_ themes.Theme, err error) {
		if err != nil {
			t.Errorf("SaveCustomTheme: %v", err)
		}
		saved = true
	})
	run(func() bool { return saved })

	tt := ui.NewTester(a.View, 1280, 800)
	t.Cleanup(tt.Close)

	// 1. Queue with adaptive backdrop over custom wallpaper must stay clearly blue (not buried).
	a.Go(ScreenQueue)
	run(func() bool { return len(a.Store.Jobs) > 1 })
	for range 20 {
		tt.Advance(16 * time.Millisecond)
	}
	queueImg := tt.Image()
	qTop := queueImg.RGBAAt(900, 150)
	qBot := queueImg.RGBAAt(900, 500)
	if qTop.B < 140 || qBot.B < 180 {
		t.Fatalf("Queue wallpaper buried under adaptive backdrop: top=%v bot=%v", qTop, qBot)
	}

	// 2. Opening Album from a Queue row (growSurface) must preserve wallpaper once settled.
	hero := a.heroJob()
	if hero == nil {
		t.Fatal("expected heroJob on demo Queue")
	}
	var rowJob *store.Job
	for _, j := range a.Store.Jobs {
		if j != nil && j.ID != hero.ID {
			rowJob = j
			break
		}
	}
	if rowJob == nil {
		t.Fatal("expected a non-hero job in demo Queue")
	}
	a.openingFrom("row:" + rowJob.ID)
	a.OpenJob(rowJob.ID)
	for range 45 {
		tt.Advance(16 * time.Millisecond)
	}
	growImg := tt.Image()
	growTop := growImg.RGBAAt(900, 150)
	growBot := growImg.RGBAAt(900, 500)
	if growTop.B < 130 {
		t.Fatalf("Album(row/growSurface) top lost wallpaper: %v (want B >= 130)", growTop)
	}
	if growBot.B < 100 {
		t.Fatalf("Album(row/growSurface) lower panel lost wallpaper: %v (want B >= 100)", growBot)
	}

	// Return to Queue and verify wallpaper stays intact.
	a.Back()
	for range 45 {
		tt.Advance(16 * time.Millisecond)
	}
	if backPx := tt.Image().RGBAAt(900, 500); backPx.B < 180 {
		t.Fatalf("Queue after Album(row) Back lost wallpaper: %v", backPx)
	}

	// 3. Opening Album from Queue Hero must NEVER flash pitch-black opaque ground on lower panel
	// during flight or on frame 0 of Back.
	a.openingFrom(heroFrom(hero))
	a.OpenJob(hero.ID)
	var minHeroBotB uint8 = 255
	for i := range 45 {
		tt.Advance(16 * time.Millisecond)
		if px := tt.Image().RGBAAt(900, 500); px.B < minHeroBotB {
			minHeroBotB = px.B
		}
		_ = i
	}
	heroSettledBot := tt.Image().RGBAAt(900, 500)
	if minHeroBotB+15 < heroSettledBot.B {
		t.Fatalf("Album(hero) lower panel flashed darker mid-flight (min B=%d) than settled (B=%d)", minHeroBotB, heroSettledBot.B)
	}
	if heroSettledBot.B < 100 {
		t.Fatalf("Album(hero) settled lower panel lost wallpaper: %v", heroSettledBot)
	}
	a.Back()
	tt.Advance(16 * time.Millisecond)
	backStartBot := tt.Image().RGBAAt(900, 500)
	if backStartBot.B+15 < heroSettledBot.B {
		t.Fatalf("Album(hero) Back frame 0 flashed darker (%v) than settled (%v)", backStartBot, heroSettledBot)
	}
	for range 45 {
		tt.Advance(16 * time.Millisecond)
	}

	// 4. Album Glass ("album" mode) must reactively render cover artwork on Queue
	// once decoded asynchronously through a.Art.Hold and smoothly crossfade when
	// switching to another album cover (no hard cut), including mid-fade reversal.
	encodeSolid := func(c color.RGBA) []byte {
		var b bytes.Buffer
		im := image.NewRGBA(image.Rect(0, 0, 64, 64))
		for y := range 64 {
			for x := range 64 {
				im.SetRGBA(x, y, c)
			}
		}
		if err := png.Encode(&b, im); err != nil {
			t.Fatal(err)
		}
		return b.Bytes()
	}
	redPNG := encodeSolid(color.RGBA{R: 250, G: 40, B: 30, A: 255})
	bluePNG := encodeSolid(color.RGBA{R: 30, G: 90, B: 250, A: 255})
	artPosted := make(chan func(), 32)
	a.Art = artwork.NewWith(func(fn func()) {
		artPosted <- fn
	}, roundTripFunc(func(req *http.Request) (*http.Response, error) {
		body := redPNG
		if bytes.Contains([]byte(req.URL.Path), []byte("cover-blue")) {
			body = bluePNG
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"image/png"}},
			Body:       io.NopCloser(bytes.NewReader(body)),
		}, nil
	}))
	drainArt := func(wait func() bool) bool {
		// Wait up to 40 simulated frames (or 20s wall-clock under -race) for
		// async artwork fetch + crossfade ticks.
		deadline := time.Now().Add(20 * time.Second)
		for step := 0; step < 60 && time.Now().Before(deadline); step++ {
			drained := false
			for {
				select {
				case fn := <-artPosted:
					fn()
					drained = true
				default:
					goto doneDrain
				}
			}
		doneDrain:
			if drained {
				tt.Frame()
			}
			if wait() {
				return true
			}
			tt.Advance(32 * time.Millisecond)
			time.Sleep(5 * time.Millisecond)
		}
		return false
	}

	hero.ArtworkURL = "https://example.test/cover-red/{w}x{h}bb.png"
	rowJob.ArtworkURL = "https://example.test/cover-blue/{w}x{h}bb.png"
	a.Store.SetActiveTheme(themes.Selection{ThemeID: "album-glass"})
	a.SyncStore()
	tt.Frame()
	if !drainArt(func() bool {
		px := tt.Image().RGBAAt(900, 500)
		return px.R > px.B+30
	}) {
		t.Fatalf("Album Glass on Queue did not render red cover backdrop after async decode: pixel=%v", tt.Image().RGBAAt(900, 500))
	}
	// Let the initial cover crossfade settle completely.
	for range 12 {
		tt.Advance(48 * time.Millisecond)
	}
	redSettled := tt.Image().RGBAAt(900, 500)

	// Switch to rowJob (blue cover): verify smooth crossfade (intermediate blended
	// frames exist rather than hard-cutting straight to blue), then full settle.
	a.openingFrom("row:" + rowJob.ID)
	a.OpenJob(rowJob.ID)
	sawBlueDecode := drainArt(func() bool {
		// Wait until blue cover decode has arrived and started shifting blue upward.
		px := tt.Image().RGBAAt(900, 500)
		return px.B > redSettled.B+3
	})
	if !sawBlueDecode {
		t.Fatalf("Album Glass did not start crossfading to blue cover: redSettled=%v cur=%v", redSettled, tt.Image().RGBAAt(900, 500))
	}
	sawMidBlend := false
	for range 18 {
		tt.Advance(32 * time.Millisecond)
		px := tt.Image().RGBAAt(900, 500)
		if px.R > 35 && px.B > 35 {
			diff := int(px.R) - int(px.B)
			if diff < 0 {
				diff = -diff
			}
			if diff < 45 {
				sawMidBlend = true
			}
		}
	}
	if !sawMidBlend {
		t.Fatalf("Album Glass cover switch hard-cut without intermediate crossfade frames (redSettled=%v, end=%v)", redSettled, tt.Image().RGBAAt(900, 500))
	}
	blueSettled := tt.Image().RGBAAt(900, 500)
	if blueSettled.B <= blueSettled.R+25 {
		t.Fatalf("Album Glass did not settle on blue cover: %v", blueSettled)
	}

	// Navigating Back (already cached red cover) must also crossfade smoothly rather than snap.
	a.Back()
	tt.Advance(16 * time.Millisecond)
	backEarly := tt.Image().RGBAAt(900, 500)
	if backEarly.R > backEarly.B+20 {
		t.Fatalf("Album Glass Back snapped immediately to red on frame 1 (%v) instead of crossfading from blue (%v)", backEarly, blueSettled)
	}
	for range 16 {
		tt.Advance(36 * time.Millisecond)
	}
	backSettled := tt.Image().RGBAAt(900, 500)
	if backSettled.R <= backSettled.B+25 {
		t.Fatalf("Album Glass Back did not settle back to red cover: %v", backSettled)
	}
}

// TestBlurredWallpaperPreservesFractionalLevels ensures our 16-bit packed float
// Gaussian blur + wallpaperBlur16Shader preserves fractional RGB steps across a
// slow dark ramp compressed by a 0.56 dim veil (the exact scenario where 8-bit
// intermediate blur passes collapse into wide concentric Mach bands).
func TestBlurredWallpaperPreservesFractionalLevels(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	// Build a smooth horizontal dark ramp spanning 18 levels (30..48) across
	// 128px; after dim=0.56 over #0e1017 the entire 400px box spans only ~8
	// integer 8-bit levels.
	const gw, gh = 128, 64
	src := make([]float32, gw*gh*3)
	for y := range gh {
		for x := range gw {
			tVal := float32(x) / float32(gw-1)
			v := (30.0 + 18.0*tVal) / 255.0
			o := (y*gw + x) * 3
			src[o], src[o+1], src[o+2] = v*0.7, v*0.95, v
		}
	}
	pair := buildBlur16(src, gw, gh, 26)
	veil := s.Hex("#0e1017").Alpha(0.56)
	vals := wallpaperBlur16Shader.NewValues().
		Color(wallpaperBlur16Veil, veil).
		Float(wallpaperBlur16Fade, 1).
		Float(wallpaperBlur16HasPrev, 0)

	tt := ui.NewTester(func() {
		ui.Box().Style(s.Width(s.Fill), s.Height(s.Fill)).Draw(func(p *ui.Painter, r ui.Rect) {
			m := coverTexMap(r, pair.hi)
			vals.Vec4(wallpaperBlur16PrevMap, m[0], m[1], m[2], m[3]).
				Vec4(wallpaperBlur16CurrMap, m[0], m[1], m[2], m[3])
			wallpaperBlur16Shader.Draw(p, r, shader.Options{
				Values: vals,
				Images: [4]*ui.Bitmap{pair.hi, pair.lo, pair.hi, pair.lo},
			})
		})
	}, 400, 128)
	t.Cleanup(tt.Close)
	tt.SetScale(1)
	tt.Frame()
	img := tt.Image()

	// Measure column means in the interior ramp (x = 90..310 where edge clamp
	// influence is negligible): fractional dithering must produce smoothly
	// advancing column means (no 40px-wide quantized integer plateaus).
	colMeanB := func(x int) float64 {
		var sum float64
		for y := 8; y < 120; y++ {
			sum += float64(img.RGBAAt(x, y).B)
		}
		return sum / 112.0
	}
	prev := colMeanB(90)
	distinctFractional := 0
	for x := 100; x <= 310; x += 10 {
		cur := colMeanB(x)
		if cur+0.08 < prev {
			t.Fatalf("column %d blue mean regressed: %.3f < prev %.3f", x, cur, prev)
		}
		frac := cur - float64(int(cur))
		if frac > 0.15 && frac < 0.85 {
			distinctFractional++
		}
		prev = cur
	}
	if distinctFractional < 8 {
		t.Fatalf("expected smoothly dithered fractional column means across slow dark ramp, got only %d/22 fractional columns", distinctFractional)
	}
}

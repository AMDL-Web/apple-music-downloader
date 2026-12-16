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
	"amdl/internal/themes"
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

	// Switch to Nord Frost (noticeably bluer slate #242933) and verify repaint.
	a.Store.SetActiveTheme(themes.Selection{ThemeID: "nord"})
	a.SyncStore()
	tt.Frame()
	nordPx := sampleGround()
	if nordPx.B <= oledPx.B+30 {
		t.Fatalf("nord dark ground pixel = %v, expected brighter slate blue than oled %v", nordPx, oledPx)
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
	rowJob := a.Store.Jobs[1]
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
	hero := a.heroJob()
	if hero == nil {
		t.Fatal("expected heroJob on demo Queue")
	}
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
	// once decoded asynchronously through a.Art.Hold (the exact path that previously
	// left Album Glass permanently blank).
	var artBuf bytes.Buffer
	artImg := image.NewRGBA(image.Rect(0, 0, 64, 64))
	for y := range 64 {
		for x := range 64 {
			artImg.SetRGBA(x, y, color.RGBA{R: 250, G: 70, B: 30, A: 255})
		}
	}
	if err := png.Encode(&artBuf, artImg); err != nil {
		t.Fatal(err)
	}
	artPNG := artBuf.Bytes()
	artPosted := make(chan func(), 16)
	a.Art = artwork.NewWith(func(fn func()) {
		artPosted <- fn
	}, roundTripFunc(func(_ *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"image/png"}},
			Body:       io.NopCloser(bytes.NewReader(artPNG)),
		}, nil
	}))
	hero.ArtworkURL = "https://example.test/cover/{w}x{h}bb.png"
	a.Store.SetActiveTheme(themes.Selection{ThemeID: "album-glass"})
	a.SyncStore()
	tt.Frame()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case fn := <-artPosted:
			fn()
			tt.Frame()
		default:
			time.Sleep(5 * time.Millisecond)
		}
		if agPx := tt.Image().RGBAAt(900, 500); agPx.R > agPx.B+20 {
			return
		}
	}
	t.Fatalf("Album Glass on Queue did not render cover backdrop after async decode: pixel=%v", tt.Image().RGBAAt(900, 500))
}

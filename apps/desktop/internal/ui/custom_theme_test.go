package ui

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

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

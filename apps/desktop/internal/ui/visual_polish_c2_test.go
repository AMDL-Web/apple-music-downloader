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

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/themes"
)

func TestCommit2LightDisabledPrimaryButtonContrast(t *testing.T) {
	t.Parallel()
	for _, th := range BuiltinThemes() {
		for _, dark := range []bool{false, true} {
			tok := CompileTokens(&th, dark, s.Color{})
			theme := themeFromTokens(&tok, 0)
			bg := theme.Resolve(adaptiveInk.PrimaryDisabledBg)
			fg := theme.Resolve(adaptiveInk.PrimaryDisabledInk)
			if ratio := Contrast(fg, bg); ratio < 4.5 {
				t.Errorf("theme %q (dark=%v): disabled primary contrast %.2f < 4.5 (fg=%v bg=%v)", th.ID, dark, ratio, fg, bg)
			}
			// Light mode disabled primary must be neutral grey, not translucent blue.
			if !dark && int(bg.B)-int(bg.R) > 35 {
				t.Errorf("theme %q light disabled primary looks blue-tinted: %v", th.ID, bg)
			}
		}
	}
}

func TestCommit2LightAlbumGlassAndWallpaperCanvasContrast(t *testing.T) {
	t.Parallel()

	// Light Album Glass over a pitch-black cover must lift its veil dim so
	// foreground text keeps >= 4.5:1 readability.
	ag := BuiltinThemeByID("album-glass")
	tokLight := CompileTokens(ag, false, s.Color{})
	blackEnt := &wallpaperEntry{
		hasStats:    true,
		avgColor:    s.RGB(8, 8, 10),
		darkColor:   s.RGB(4, 4, 6),
		brightColor: s.RGB(18, 18, 22),
	}
	baseDim := ThemeBackgroundDim(ag, false)
	effDim := adaptiveAlbumVeilDim(baseDim, blackEnt, &tokLight)
	effCanvas := blackEnt.darkColor.Mix(tokLight.Ground.Alpha(1), effDim)
	if ratio := Contrast(tokLight.Fg, effCanvas); ratio < 4.5 {
		t.Fatalf("light album-glass over dark cover contrast = %.2f < 4.5 (dim=%.2f)", ratio, effDim)
	}

	// Theme Studio contrast calculation must reflect actual wallpaper luminance
	// and veil dim rather than ignoring the wallpaper and reporting 16.4:1.
	a, _ := newTestApp(remoteSettings())
	a.wallpapers = newWallpaperCache()
	whiteImg := image.NewRGBA(image.Rect(0, 0, 16, 16))
	for y := range 16 {
		for x := range 16 {
			whiteImg.SetRGBA(x, y, color.RGBA{255, 255, 255, 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, whiteImg); err != nil {
		t.Fatal(err)
	}
	const wallURL = "https://example.invalid/white-wall.png"
	if _, err := a.wallpapers.putBytes(wallURL, buf.Bytes()); err != nil {
		t.Fatal(err)
	}

	lowDim := float32(0.15)
	highDim := float32(0.85)
	cardOp := float32(0.70)
	darkTh := BuiltinThemeByID("default").Clone()
	darkTh.DarkBackground = &themes.Background{
		Mode: "image", ImageURL: wallURL, Dim: &lowDim, CardOpacity: &cardOp,
	}
	darkTh.LightBackground = &themes.Background{Mode: "none"}

	lowRatio := a.wallpaperCanvasContrast(&darkTh, true, s.Color{})
	if lowRatio >= 4.5 {
		t.Fatalf("dark theme over pure white wallpaper at 15%% dim reported %.2f:1, want honest low contrast < 4.5", lowRatio)
	}
	// Per-side independence: light side has no wallpaper so keeps high ground contrast.
	lightRatio := a.wallpaperCanvasContrast(&darkTh, false, s.Color{})
	if lightRatio < 7.0 {
		t.Fatalf("light side with Mode=none unexpectedly affected by dark wallpaper: %.2f", lightRatio)
	}

	darkTh.DarkBackground.Dim = &highDim
	highRatio := a.wallpaperCanvasContrast(&darkTh, true, s.Color{})
	if highRatio <= lowRatio+4.0 {
		t.Fatalf("increasing dim 15%%->85%% did not raise contrast: low=%.2f high=%.2f", lowRatio, highRatio)
	}
}

func TestCommit2LightBackdropAndStatusOrbs(t *testing.T) {
	t.Parallel()
	// Light-mode ambient backdrop must mix toward a luminous pastel base, never
	// dark navy #05081f.
	pal := ParsePalette("#2b1c40", "#ffffff", "#cccccc", "#aaaaaa", "#888888")
	bd := paletteBackdrop(&LightTokens, pal, false)
	if luma := srgbLuminance(bd.Deep); luma < 0.45 {
		t.Fatalf("light backdrop Deep is too dark/muddy (luma=%.3f, col=%v)", luma, bd.Deep)
	}
	blended := LightTokens.Ground.Mix(bd.Deep, bd.Strength)
	if luma := srgbLuminance(blended); luma < 0.75 {
		t.Fatalf("light backdrop blended canvas is too dark (luma=%.3f, col=%v)", luma, blended)
	}

	// Light-mode warning planet orb must stay warm amber (R > G > B), never
	// muddy navy-mixed brown.
	lightTheme := themeFromTokens(&LightTokens, 0)
	warnMid := lightTheme.Resolve(adaptiveInk.PlanetWarnMid)
	warnDeep := lightTheme.Resolve(adaptiveInk.PlanetWarnDeep)
	if !(warnMid.R > warnMid.G && warnMid.G > warnMid.B) {
		t.Fatalf("light warn orb mid stop not warm amber: %v", warnMid)
	}
	if !(warnDeep.R > warnDeep.G && warnDeep.G > warnDeep.B) {
		t.Fatalf("light warn orb deep stop not warm amber: %v", warnDeep)
	}
}

func TestCommit2DarkToastSurfaceCenteringAndSyncSuppression(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	// Dark-mode toast surface is elevated charcoal (not bright near-white) with
	// WCAG >= 4.5:1 ink contrast.
	darkTheme := themeFromTokens(&DarkTokens, 0)
	bg := darkTheme.Resolve(adaptiveInk.ToastBg)
	fg := darkTheme.Resolve(adaptiveInk.ToastFg)
	if luma := srgbLuminance(bg); luma > 0.25 {
		t.Fatalf("dark toast background too bright (luma=%.3f, bg=%v)", luma, bg)
	}
	if ratio := Contrast(fg, bg); ratio < 4.5 {
		t.Fatalf("dark toast contrast %.2f < 4.5 (fg=%v bg=%v)", ratio, fg, bg)
	}

	// Toast centers inside [sidebarWidth, windowWidth] when sidebar is open.
	a, _ := newTestApp(remoteSettings())
	a.Theme = "dark"
	a.Store.ShowNotice("Centered toast check", false)
	a.SyncStore()

	tt := ui.NewTester(a.View, 1280, 800)
	t.Cleanup(tt.Close)
	tt.SetDark(true)
	tt.Frame()

	pill, ok := tt.Find("Centered toast check")
	if !ok {
		t.Fatal("toast text not rendered")
	}
	wantCenter := float32(sidebarWidth) + (1280-float32(sidebarWidth))/2
	gotCenter := pill.X + pill.W/2
	if abs32(gotCenter-wantCenter) > 24 {
		t.Fatalf("toast not centered in main pane: center=%.1f want≈%.1f (pill=%v)", gotCenter, wantCenter, pill)
	}

	// Duplicate library-sync toast is suppressed on ScreenLibrary while syncing,
	// and uses NoticePending (not completed checkmark) elsewhere.
	a.Store.Notice = store.Notice{
		Text:        locales.StoreSyncingLibrary(),
		Format:      locales.StoreSyncingLibrary,
		Kind:        store.NoticePending,
		SyncLibrary: true,
		At:          time.Now(),
	}
	a.Store.Library.AppleSync = &client.AppleLibraryStatus{
		Accounts: []client.AppleLibraryAccountStatus{{AccountID: "jp", Default: true, State: "running", Current: &client.AppleLibraryProgress{}}},
	}
	a.Go(ScreenLibrary)
	a.SyncStore()
	tt.Frame()
	if tt.HasText(locales.StoreSyncingLibrary()) {
		t.Fatal("duplicate syncing toast should be suppressed on ScreenLibrary while sync is running")
	}
}

func TestCommit2SpatialTagCollisionAvoidance(t *testing.T) {
	t.Parallel()
	// Simulate closely clustered objects 8 and 9 at similar screen coordinates
	// (the exact regression seen in w03-desk-player-spatial-12).
	const (
		coreR = float32(8)
		level = float32(0.7)
		tw    = float32(10)
		th    = float32(12)
	)
	orbs := []ui.Rect{
		{X: 300 - coreR, Y: 200 - coreR, W: 2 * coreR, H: 2 * coreR},
		{X: 306 - coreR, Y: 204 - coreR, W: 2 * coreR, H: 2 * coreR},
		{X: 303 - coreR, Y: 210 - coreR, W: 2 * coreR, H: 2 * coreR},
	}
	var placed []ui.Rect
	coords := [][2]float32{{300, 200}, {306, 204}, {303, 210}}
	for i, pt := range coords {
		r, ok := placeSpatialTagRect(pt[0], pt[1], coreR, level, tw, th, placed, orbs)
		if !ok {
			t.Fatalf("object %d failed to find any non-overlapping tag quadrant", i)
		}
		for j, prev := range placed {
			if rectsOverlapPad(r, prev, 2.9) {
				t.Fatalf("object %d tag %v overlaps object %d tag %v", i, r, j, prev)
			}
		}
		placed = append(placed, r)
	}
}

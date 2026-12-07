package ui

import (
	"testing"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/mode"
)

func TestHeroColorsAndBackdropKeepContrastAcrossBrightAndDarkCovers(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	bright := ParsePalette("ffffff", "121214", "161211", "414243", "454140")
	midGrey := ParsePalette("a4a0a0", "b4b4b4", "a8a8a8", "909090", "808080")
	yellow := ParsePalette("f5d042", "181508", "2b2610", "453e1e", "5e552c")
	dark := ParsePalette("2b2350", "f4eefc", "d9cff0", "c4b6e8", "b0a2d6")
	black := ParsePalette("000000", "ffffff", "dcdcdc", "b5b5b5", "909090")

	for _, tc := range []struct {
		name string
		pal  Palette
		k    *Tokens
	}{
		{"white cover in dark mode", bright, &DarkTokens},
		{"mid-grey cover with borderline text in dark mode", midGrey, &DarkTokens},
		{"yellow cover in dark mode", yellow, &DarkTokens},
		{"dark cover in dark mode", dark, &DarkTokens},
		{"black cover in dark mode", black, &DarkTokens},
		{"white cover in light mode", bright, &LightTokens},
		{"dark cover in light mode", dark, &LightTokens},
		{"black cover in light mode", black, &LightTokens},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hc := heroColorsFor(tc.pal, tc.k)
			b := paletteBackdrop(tc.k, tc.pal, false)
			da := min(b.Strength*1.45, 1)
			lightBg := b.Ground.Mix(b.Light, b.Strength)
			deepBg := b.Ground.Mix(b.Deep, da)
			bothBg := lightBg.Mix(b.Deep, da)
			for _, bg := range []s.Color{b.Ground, lightBg, deepBg, bothBg} {
				if c := Contrast(hc.title, bg); c < 4.5 {
					t.Errorf("title contrast %.2f < 4.5 on %v", c, bg)
				}
				if c := Contrast(hc.meta, bg); c < 4.5 {
					t.Errorf("meta contrast %.2f < 4.5 on %v", c, bg)
				}
				if c := Contrast(bg.Mix(hc.meta, 0.8), bg); c < 4.5 {
					t.Errorf("stat label (0.8 alpha) contrast %.2f < 4.5 on %v", c, bg)
				}
				if c := Contrast(hc.label, bg); c < 4.5 {
					t.Errorf("label contrast %.2f < 4.5 on %v", c, bg)
				}
				if c := Contrast(bg.Mix(hc.ink, 0.92), bg.Mix(hc.title, 0.92)); c < 4.5 {
					t.Errorf("hovered artButton ink contrast %.2f < 4.5 on %v", c, bg)
				}
			}
			if c := Contrast(hc.ink, hc.title); c < 4.5 {
				t.Errorf("button ink contrast %.2f < 4.5 on title %v", c, hc.title)
			}
			if tc.k.Dark {
				for _, bg := range []s.Color{b.Ground, lightBg, deepBg, bothBg} {
					if c := Contrast(tc.k.Muted, bg); c < 4.5 {
						t.Errorf("muted control contrast %.2f < 4.5 on dark backdrop %v", c, bg)
					}
				}
			}
		})
	}

	// Dark covers in dark mode keep their catalog text colors untouched.
	hc := heroColorsFor(dark, &DarkTokens)
	if hc.title != dark.Text1 || hc.meta != dark.Text2 || hc.label != dark.Text3 {
		t.Errorf("dark cover catalog colors changed: got (%v, %v, %v), want (%v, %v, %v)",
			hc.title, hc.meta, hc.label, dark.Text1, dark.Text2, dark.Text3)
	}
}

func TestRenderedBrightAndDarkBackdropsStayReadable(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	bright := ParsePalette("ffffff", "121214", "161211", "414243", "454140")
	black := ParsePalette("000000", "ffffff", "dcdcdc", "b5b5b5", "909090")

	for _, tc := range []struct {
		name string
		pal  Palette
		k    *Tokens
	}{
		{"white cover in dark mode", bright, &DarkTokens},
		{"black cover in light mode", black, &LightTokens},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := paletteBackdrop(tc.k, tc.pal, false)
			hc := heroColorsFor(tc.pal, tc.k)
			tt := stillTester(func() {
				ui.Box().Style(s.Width(s.Fill), s.Height(s.Fill), s.Background(tc.k.Ground)).Children(func() { b.Show() })
			}, 1050, 420)
			tt.SetScale(1)
			tt.Frame()
			img := tt.Image()

			// Sample across the back button (top-left), LightDisc, gap, and DeepDisc.
			for _, pt := range [][2]int{{40, 26}, {190, 50}, {380, 140}, {550, 140}, {750, 140}, {930, 100}} {
				px := img.RGBAAt(pt[0], pt[1])
				bg := s.RGB(px.R, px.G, px.B)
				if c := Contrast(hc.title, bg); c < 5.5 {
					t.Errorf("pixel (%d,%d) %v: title %v contrast %.2f < 5.5", pt[0], pt[1], bg, hc.title, c)
				}
				if c := Contrast(bg.Mix(hc.meta, 0.8), bg); c < 4.5 {
					t.Errorf("pixel (%d,%d) %v: stat label contrast %.2f < 4.5", pt[0], pt[1], bg, c)
				}
				if tc.k.Dark {
					if c := Contrast(tc.k.Muted, bg); c < 4.5 {
						t.Errorf("pixel (%d,%d) %v: muted %v contrast %.2f < 4.5", pt[0], pt[1], bg, tc.k.Muted, c)
					}
				}
			}
		})
	}
}

func TestPanelNowGradientContrastAcrossBrightAndDarkCovers(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	bright := ParsePalette("ffffff", "121214", "161211", "414243", "454140")
	black := ParsePalette("000000", "ffffff", "dcdcdc", "b5b5b5", "909090")
	for _, tc := range []struct {
		name string
		pal  Palette
		k    *Tokens
	}{
		{"white cover in dark mode", bright, &DarkTokens},
		{"black cover in light mode", black, &LightTokens},
	} {
		t.Run(tc.name, func(t *testing.T) {
			light, deep := backdropColors(tc.k.Raise, tc.pal.Bg, 0.55, s.Hex("#05104b"), 0.6, 0.55, tc.k.Dark, false)
			topBg, botBg := tc.k.Raise.Mix(light, 0.55), tc.k.Raise.Mix(deep, 0.55)
			t1 := ReadableOn(tc.pal.Text1, tc.k, tc.k.Raise, topBg, botBg)
			t2 := ReadableOn(tc.pal.Text2, tc.k, tc.k.Raise, topBg, botBg)
			for _, bg := range []s.Color{tc.k.Raise, topBg, botBg} {
				if c := Contrast(t1, bg); c < 4.5 {
					t.Errorf("panel title contrast %.2f < 4.5 on %v", c, bg)
				}
				if c := Contrast(t2, bg); c < 4.5 {
					t.Errorf("panel meta contrast %.2f < 4.5 on %v", c, bg)
				}
			}
		})
	}
}

func TestTranslucentTextAndTransparentBackdrop(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	// Translucent light text that fails 4.5:1 once composited over the dark ground
	// must fall back to the theme's opaque foreground color.
	faint := DarkTokens.Fg.Alpha(0.35)
	if got := ReadableOn(faint, &DarkTokens, DarkTokens.Ground); got != DarkTokens.Fg {
		t.Errorf("translucent fg %v returned %v, want opaque fallback %v", faint, got, DarkTokens.Fg)
	}

	// Transparent background stays transparent instead of interpolating a glow.
	light, deep := backdropColors(DarkTokens.Ground, s.Transparent, 0.55, s.Hex("#05081f"), 0.65, 0.8, true, true)
	if light.A != 0 || deep.A != 0 {
		t.Errorf("transparent backdrop turned visible: light=%v deep=%v", light, deep)
	}
}

func TestSystemThemeFollowsDarkModeChanges(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(mode.DefaultSettings())
	a.Theme = ""
	// DefaultSettings().Theme is "system", which must follow OS / Tester dark
	// mode changes even after fadeScrollbars runs.
	if a.Settings.Theme != "system" {
		t.Fatalf("unexpected default Settings.Theme = %q, want system", a.Settings.Theme)
	}
	tt := stillTester(a.View, 1024, 640)
	tt.SetScale(1)

	pixelLum := func() float64 {
		img := tt.Image()
		// Sample content ground near the bottom-right corner.
		px := img.RGBAAt(980, 600)
		return luminance(s.RGB(px.R, px.G, px.B))
	}

	tt.SetDark(true)
	if lum := pixelLum(); lum > 0.1 {
		t.Fatalf("system theme after SetDark(true) rendered light ground (lum=%.3f)", lum)
	}
	tt.SetDark(false)
	if lum := pixelLum(); lum < 0.7 {
		t.Fatalf("system theme after SetDark(false) rendered dark ground (lum=%.3f)", lum)
	}

	// Explicit override pins dark regardless of system light mode, and
	// clearing it returns to following system appearance.
	a.Theme = "dark"
	a.Sync()
	tt.Frame()
	if lum := pixelLum(); lum > 0.1 {
		t.Fatalf("explicit dark override rendered light ground (lum=%.3f)", lum)
	}
	a.Theme = ""
	a.Sync()
	tt.SetDark(false)
	if lum := pixelLum(); lum < 0.7 {
		t.Fatalf("returned to system theme after SetDark(false) rendered dark ground (lum=%.3f)", lum)
	}
}

package shell

import (
	"bytes"
	"image/color"
	"image/png"
	"testing"
)

func TestTemplateTrayIcon(t *testing.T) {
	t.Parallel()

	data := TemplateTrayIcon(36)
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("decode template PNG: %v", err)
	}
	b := img.Bounds()
	if b.Dx() != 36 || b.Dy() != 36 {
		t.Fatalf("size = %dx%d, want 36x36", b.Dx(), b.Dy())
	}

	var inked int
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			c := color.NRGBAModel.Convert(img.At(x, y)).(color.NRGBA)
			if c.A == 0 {
				continue
			}
			inked++
			if c.R != 0 || c.G != 0 || c.B != 0 {
				t.Fatalf("template pixel (%d,%d) = %+v, want monochrome black", x, y, c)
			}
		}
	}
	if inked == 0 {
		t.Fatal("template icon has no inked pixels")
	}

	// Corners must stay transparent (no opaque box around the marks).
	for _, pt := range [][2]int{{0, 0}, {35, 0}, {0, 35}, {35, 35}} {
		c := color.NRGBAModel.Convert(img.At(pt[0], pt[1])).(color.NRGBA)
		if c.A != 0 {
			t.Errorf("corner (%d,%d) alpha = %d, want 0", pt[0], pt[1], c.A)
		}
	}

	// Scan across the middle band of the five exclamation stems and confirm
	// 5 distinct strokes separated by clear gaps.
	rowY := 19
	var runs [][2]int
	inBar := false
	start := 0
	for x := 0; x < 36; x++ {
		a := color.NRGBAModel.Convert(img.At(x, rowY)).(color.NRGBA).A
		if a >= 96 && !inBar {
			inBar = true
			start = x
		} else if a < 96 && inBar {
			inBar = false
			runs = append(runs, [2]int{start, x - 1})
		}
	}
	if inBar {
		runs = append(runs, [2]int{start, 35})
	}
	if len(runs) != 5 {
		t.Fatalf("detected %d strokes at y=%d (%v), want 5 distinct exclamation stems", len(runs), rowY, runs)
	}
}

func TestColorTrayIconThemes(t *testing.T) {
	t.Parallel()

	lightData := ColorTrayIcon(64)
	darkData := ColorTrayIconForTheme(64, true)
	if bytes.Equal(lightData, darkData) {
		t.Fatal("light and dark color tray icons must differ")
	}

	for _, tc := range []struct {
		name     string
		data     []byte
		wantDark bool
	}{
		{"light", lightData, false},
		{"dark", darkData, true},
	} {
		img, err := png.Decode(bytes.NewReader(tc.data))
		if err != nil {
			t.Fatalf("%s: decode PNG: %v", tc.name, err)
		}
		b := img.Bounds()
		if b.Dx() != 64 || b.Dy() != 64 {
			t.Fatalf("%s: size = %dx%d, want 64x64", tc.name, b.Dx(), b.Dy())
		}

		// Outer corners stay transparent outside the squircle.
		for _, pt := range [][2]int{{0, 0}, {63, 0}, {0, 63}, {63, 63}} {
			if a := color.NRGBAModel.Convert(img.At(pt[0], pt[1])).(color.NRGBA).A; a != 0 {
				t.Errorf("%s: corner (%d,%d) alpha = %d, want 0", tc.name, pt[0], pt[1], a)
			}
		}

		// Check top background pixel inside the squircle reflects light vs dark ground.
		bg := color.NRGBAModel.Convert(img.At(32, 6)).(color.NRGBA)
		if bg.A < 250 {
			t.Fatalf("%s: background pixel (32,6) alpha = %d, want opaque", tc.name, bg.A)
		}
		if tc.wantDark && (bg.R > 60 || bg.G > 60 || bg.B > 70) {
			t.Errorf("%s: background pixel (32,6) = %+v, want dark anodized ground", tc.name, bg)
		}
		if !tc.wantDark && (bg.R < 235 || bg.G < 235 || bg.B < 235) {
			t.Errorf("%s: background pixel (32,6) = %+v, want white ceramic ground", tc.name, bg)
		}
	}
}

func TestPlatformIcons(t *testing.T) {
	t.Parallel()

	macIcon, macTemplate := trayIconForOS("darwin", false)
	if !macTemplate {
		t.Error("darwin tray icon must be a template image")
	}
	if cfg, err := png.DecodeConfig(bytes.NewReader(macIcon)); err != nil || cfg.Width != 36 || cfg.Height != 36 {
		t.Errorf("darwin tray icon = %dx%d (err=%v), want 36x36", cfg.Width, cfg.Height, err)
	}

	for _, goos := range []string{"windows", "linux"} {
		for _, dark := range []bool{false, true} {
			icon, tmpl := trayIconForOS(goos, dark)
			if tmpl {
				t.Errorf("%s (dark=%v) tray icon must be non-template color image", goos, dark)
			}
			if cfg, err := png.DecodeConfig(bytes.NewReader(icon)); err != nil || cfg.Width != 64 || cfg.Height != 64 {
				t.Errorf("%s (dark=%v) tray icon = %dx%d (err=%v), want 64x64", goos, dark, cfg.Width, cfg.Height, err)
			}
		}
	}

	for _, dark := range []bool{false, true} {
		winNotify := notificationIconForOS("windows", dark)
		if cfg, err := png.DecodeConfig(bytes.NewReader(winNotify)); err != nil || cfg.Width != 128 || cfg.Height != 128 {
			t.Errorf("windows (dark=%v) notification icon = %dx%d (err=%v), want 128x128", dark, cfg.Width, cfg.Height, err)
		}
		for _, goos := range []string{"darwin", "linux"} {
			if img := notificationIconForOS(goos, dark); img != nil {
				t.Errorf("%s notification icon should be nil (uses app bundle icon), got %d bytes", goos, len(img))
			}
		}
	}
}

func TestShellSetDarkUpdatesColorTrayOnly(t *testing.T) {
	t.Parallel()

	for _, goos := range []string{"windows", "linux"} {
		s := newShell(Options{}, goos)
		var calls int
		var lastPNG []byte
		var lastTmpl bool
		s.setTrayIcon = func(png []byte, tmpl bool) {
			calls++
			lastPNG = png
			lastTmpl = tmpl
		}
		s.SetDark(false) // unchanged from initial false
		if calls != 0 {
			t.Fatalf("%s: unchanged SetDark(false) fired %d tray updates, want 0", goos, calls)
		}
		s.SetDark(true)
		if calls != 1 || lastTmpl || !bytes.Equal(lastPNG, ColorTrayIconForTheme(64, true)) {
			t.Fatalf("%s: SetDark(true) calls=%d tmpl=%v matchedDark=%v", goos, calls, lastTmpl, bytes.Equal(lastPNG, ColorTrayIconForTheme(64, true)))
		}
		s.SetDark(false)
		if calls != 2 || lastTmpl || !bytes.Equal(lastPNG, ColorTrayIconForTheme(64, false)) {
			t.Fatalf("%s: SetDark(false) calls=%d tmpl=%v matchedLight=%v", goos, calls, lastTmpl, bytes.Equal(lastPNG, ColorTrayIconForTheme(64, false)))
		}
	}

	mac := newShell(Options{}, "darwin")
	macCalls := 0
	mac.setTrayIcon = func([]byte, bool) { macCalls++ }
	mac.SetDark(true)
	if macCalls != 0 {
		t.Fatalf("darwin: template tray icon must not be replaced on SetDark, got %d calls", macCalls)
	}
}

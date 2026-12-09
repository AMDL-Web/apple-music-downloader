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

	// Corners must stay transparent (no opaque box around the bars).
	for _, pt := range [][2]int{{0, 0}, {35, 0}, {0, 35}, {35, 35}} {
		c := color.NRGBAModel.Convert(img.At(pt[0], pt[1])).(color.NRGBA)
		if c.A != 0 {
			t.Errorf("corner (%d,%d) alpha = %d, want 0", pt[0], pt[1], c.A)
		}
	}

	// Scan the shared bottom row of the bars and confirm 4 distinct bars separated by gaps.
	rowY := 27
	var runs [][2]int
	inBar := false
	start := 0
	for x := 0; x < 36; x++ {
		a := color.NRGBAModel.Convert(img.At(x, rowY)).(color.NRGBA).A
		if a >= 128 && !inBar {
			inBar = true
			start = x
		} else if a < 128 && inBar {
			inBar = false
			runs = append(runs, [2]int{start, x - 1})
		}
	}
	if inBar {
		runs = append(runs, [2]int{start, 35})
	}
	if len(runs) != 4 {
		t.Fatalf("detected %d bars at y=%d (%v), want 4 distinct bars", len(runs), rowY, runs)
	}

	// Measure each bar's inked height at its horizontal center: Bar2 > Bar4 > Bar1 > Bar3.
	heights := make([]int, 4)
	for i, run := range runs {
		cx := (run[0] + run[1]) / 2
		for y := 0; y < 36; y++ {
			if color.NRGBAModel.Convert(img.At(cx, y)).(color.NRGBA).A >= 128 {
				heights[i]++
			}
		}
	}
	if !(heights[1] > heights[3] && heights[3] > heights[0] && heights[0] > heights[2]) {
		t.Fatalf("bar heights = %v, want bar2 > bar4 > bar1 > bar3", heights)
	}
}

func TestColorTrayIcon(t *testing.T) {
	t.Parallel()

	data := ColorTrayIcon(64)
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("decode color PNG: %v", err)
	}
	b := img.Bounds()
	if b.Dx() != 64 || b.Dy() != 64 {
		t.Fatalf("size = %dx%d, want 64x64", b.Dx(), b.Dy())
	}

	// Outer corners stay transparent outside the rounded square.
	for _, pt := range [][2]int{{0, 0}, {63, 0}, {0, 63}, {63, 63}} {
		if a := color.NRGBAModel.Convert(img.At(pt[0], pt[1])).(color.NRGBA).A; a != 0 {
			t.Errorf("corner (%d,%d) alpha = %d, want 0", pt[0], pt[1], a)
		}
	}

	// Verify dark background pixel inside top area of rounded square.
	bg := color.NRGBAModel.Convert(img.At(32, 8)).(color.NRGBA)
	if bg != markBG {
		t.Errorf("background pixel (32,8) = %+v, want %+v", bg, markBG)
	}

	// Verify each bar's center pixel carries the official AMDL accent color.
	const (
		grid = 32.0
		fit  = 0.94
	)
	scale := 64.0 * fit / grid
	pad := (64.0 - grid*scale) / 2
	for i, bar := range markBars {
		cx := int(pad + (bar.x+bar.w/2)*scale)
		cy := int(pad + (bar.y+bar.h/2)*scale)
		got := color.NRGBAModel.Convert(img.At(cx, cy)).(color.NRGBA)
		if got != bar.col {
			t.Errorf("bar %d at (%d,%d) = %+v, want %+v", i+1, cx, cy, got, bar.col)
		}
	}
}

func TestPlatformIcons(t *testing.T) {
	t.Parallel()

	macIcon, macTemplate := trayIconForOS("darwin")
	if !macTemplate {
		t.Error("darwin tray icon must be a template image")
	}
	if cfg, err := png.DecodeConfig(bytes.NewReader(macIcon)); err != nil || cfg.Width != 36 || cfg.Height != 36 {
		t.Errorf("darwin tray icon = %dx%d (err=%v), want 36x36", cfg.Width, cfg.Height, err)
	}

	for _, goos := range []string{"windows", "linux"} {
		icon, tmpl := trayIconForOS(goos)
		if tmpl {
			t.Errorf("%s tray icon must be non-template color image", goos)
		}
		if cfg, err := png.DecodeConfig(bytes.NewReader(icon)); err != nil || cfg.Width != 64 || cfg.Height != 64 {
			t.Errorf("%s tray icon = %dx%d (err=%v), want 64x64", goos, cfg.Width, cfg.Height, err)
		}
	}

	winNotify := notificationIconForOS("windows")
	if cfg, err := png.DecodeConfig(bytes.NewReader(winNotify)); err != nil || cfg.Width != 128 || cfg.Height != 128 {
		t.Errorf("windows notification icon = %dx%d (err=%v), want 128x128", cfg.Width, cfg.Height, err)
	}
	for _, goos := range []string{"darwin", "linux"} {
		if img := notificationIconForOS(goos); img != nil {
			t.Errorf("%s notification icon should be nil (uses app bundle icon), got %d bytes", goos, len(img))
		}
	}
}

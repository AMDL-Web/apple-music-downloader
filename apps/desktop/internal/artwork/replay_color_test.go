package artwork

import (
	"image"
	"image/color"
	"testing"
)

func solidNRGBA(w, h int, c color.NRGBA) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.SetNRGBA(x, y, c)
		}
	}
	return img
}

func TestExtractReplayColorBrightYellowClampedAndLegible(t *testing.T) {
	t.Parallel()
	img := solidNRGBA(100, 100, color.NRGBA{R: 255, G: 245, B: 20, A: 255})
	r, g, b, ok := ExtractReplayColor(img)
	if !ok {
		t.Fatal("ExtractReplayColor(bright yellow) ok = false, want true")
	}
	h, s, v := rgbToHSV(r, g, b)
	if v > 80.01 {
		t.Fatalf("yellow HSV V = %.2f, want <= 80", v)
	}
	if s < 20 {
		t.Fatalf("yellow HSV S = %.2f, want chromatic (>= 20)", s)
	}
	if h < 45 || h > 75 {
		t.Fatalf("yellow HSV H = %.2f, want warm yellow hue in [45, 75]", h)
	}
	if ratio := contrastWithWhite(r, g, b); ratio < replayMinWhiteContrast {
		t.Fatalf("yellow contrast against white = %.2f, want >= %.1f (rgb=%d,%d,%d)", ratio, replayMinWhiteContrast, r, g, b)
	}
}

func TestExtractReplayColorNeutralGrayStaysAchromatic(t *testing.T) {
	t.Parallel()
	img := solidNRGBA(100, 100, color.NRGBA{R: 165, G: 168, B: 170, A: 255})
	r, g, b, ok := ExtractReplayColor(img)
	if !ok {
		t.Fatal("ExtractReplayColor(gray) ok = false, want true")
	}
	if r != g || g != b {
		t.Fatalf("neutral cover drifted chromatic: rgb=(%d,%d,%d)", r, g, b)
	}
	_, _, v := rgbToHSV(r, g, b)
	if v < 10 || v > 80 {
		t.Fatalf("neutral V = %.2f, want in [10, 80]", v)
	}
	if ratio := contrastWithWhite(r, g, b); ratio < replayMinWhiteContrast {
		t.Fatalf("neutral contrast against white = %.2f, want >= %.1f", ratio, replayMinWhiteContrast)
	}
}

func TestExtractReplayColorVibrantRedAndBlue(t *testing.T) {
	t.Parallel()

	t.Run("red", func(t *testing.T) {
		t.Parallel()
		img := solidNRGBA(100, 100, color.NRGBA{R: 235, G: 32, B: 45, A: 255})
		r, g, b, ok := ExtractReplayColor(img)
		if !ok {
			t.Fatal("ExtractReplayColor(red) ok = false, want true")
		}
		if r <= g || r <= b {
			t.Fatalf("red cover lost dominant red channel: rgb=(%d,%d,%d)", r, g, b)
		}
		if ratio := contrastWithWhite(r, g, b); ratio < replayMinWhiteContrast {
			t.Fatalf("red contrast against white = %.2f, want >= %.1f", ratio, replayMinWhiteContrast)
		}
		hex, hok := ExtractReplayColorHex(img)
		if !hok || len(hex) != 6 || hex[0] == '#' {
			t.Fatalf("ExtractReplayColorHex(red) = (%q, %v), want 6-char hex without #", hex, hok)
		}
	})

	t.Run("blue", func(t *testing.T) {
		t.Parallel()
		img := solidNRGBA(100, 100, color.NRGBA{R: 30, G: 75, B: 230, A: 255})
		r, g, b, ok := ExtractReplayColor(img)
		if !ok {
			t.Fatal("ExtractReplayColor(blue) ok = false, want true")
		}
		if b <= r || b <= g {
			t.Fatalf("blue cover lost dominant blue channel: rgb=(%d,%d,%d)", r, g, b)
		}
		if ratio := contrastWithWhite(r, g, b); ratio < replayMinWhiteContrast {
			t.Fatalf("blue contrast against white = %.2f, want >= %.1f", ratio, replayMinWhiteContrast)
		}
	})
}

func TestExtractReplayColorSamplesOuterTenPercentOnly(t *testing.T) {
	t.Parallel()
	// Center 80% is bright neon green; outer 10% border frame is deep cobalt.
	img := solidNRGBA(100, 100, color.NRGBA{R: 25, G: 55, B: 195, A: 255})
	for y := 10; y < 90; y++ {
		for x := 10; x < 90; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: 20, G: 250, B: 40, A: 255})
		}
	}
	r, g, b, ok := ExtractReplayColor(img)
	if !ok {
		t.Fatal("ExtractReplayColor(framed) ok = false, want true")
	}
	if b <= g || b <= r {
		t.Fatalf("expected outer-border blue, got rgb=(%d,%d,%d) (center leaked in)", r, g, b)
	}
}

func TestExtractReplayColorPromotesSaturatedClusterOverMutedDominant(t *testing.T) {
	t.Parallel()
	// Border is 75% neutral gray (S <= 16%) and 25% saturated crimson (S > 16%).
	img := solidNRGBA(100, 100, color.NRGBA{R: 110, G: 110, B: 112, A: 255})
	for y := range 10 {
		for x := range 100 {
			img.SetNRGBA(x, y, color.NRGBA{R: 215, G: 30, B: 60, A: 255})
		}
	}
	r, g, b, ok := ExtractReplayColor(img)
	if !ok {
		t.Fatal("ExtractReplayColor(muted+accent) ok = false, want true")
	}
	if r <= g+40 || r <= b+20 {
		t.Fatalf("expected saturated crimson cluster to be promoted over gray, got rgb=(%d,%d,%d)", r, g, b)
	}
}

func TestExtractReplayColorTransparentNearWhiteTinyAndNil(t *testing.T) {
	t.Parallel()

	if _, _, _, ok := ExtractReplayColor(nil); ok {
		t.Fatal("nil image returned ok=true")
	}
	if _, ok := ExtractReplayColorHex(nil); ok {
		t.Fatal("ExtractReplayColorHex(nil) returned ok=true")
	}
	if _, _, _, ok := ExtractReplayColor(image.NewNRGBA(image.Rect(0, 0, 0, 0))); ok {
		t.Fatal("empty image returned ok=true")
	}
	if _, _, _, ok := ExtractReplayColor(solidNRGBA(40, 40, color.NRGBA{R: 220, G: 40, B: 40, A: 120})); ok {
		t.Fatal("transparent border (alpha < 125) returned ok=true")
	}
	if _, _, _, ok := ExtractReplayColor(solidNRGBA(40, 40, color.NRGBA{R: 252, G: 254, B: 255, A: 255})); ok {
		t.Fatal("near-white border (RGB > 250) returned ok=true")
	}

	// 1x1 chromatic image must not panic and must produce a valid clamped color.
	r, g, b, ok := ExtractReplayColor(solidNRGBA(1, 1, color.NRGBA{R: 180, G: 40, B: 200, A: 255}))
	if !ok {
		t.Fatal("1x1 chromatic image returned ok=false")
	}
	if ratio := contrastWithWhite(r, g, b); ratio < replayMinWhiteContrast {
		t.Fatalf("1x1 image contrast = %.2f, want >= %.1f", ratio, replayMinWhiteContrast)
	}
}

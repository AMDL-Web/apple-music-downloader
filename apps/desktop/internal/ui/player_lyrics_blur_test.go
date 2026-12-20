package ui

import (
	"image"
	"testing"
	"time"

	"github.com/SyngUp/amcore-hiro-go/lyrics"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/listening"
)

func TestLyricPrebakedBlurBakesOnceAndProgressesSmoothly(t *testing.T) {
	ui.TakeTurn(t)
	prevForce := lyricForcePrebakedForTest
	lyricForcePrebakedForTest = true
	t.Cleanup(func() { lyricForcePrebakedForTest = prevForce })

	line := listening.Line{
		At:          0,
		Text:        "Invincible smile lights up the stage",
		Translation: "Storming the media with an invincible smile",
		Sung:        true,
		Words: []lyrics.Word{
			{Start: 0, End: 500 * time.Millisecond, Text: "Invincible "},
			{Start: 500 * time.Millisecond, End: 1100 * time.Millisecond, Text: "smile "},
			{Start: 1100 * time.Millisecond, End: 1800 * time.Millisecond, Text: "lights up the stage"},
		},
	}
	var face lyricFace
	rb := &lyricRowBlur{}
	sigmaSig := ui.NewSignal(float32(0))
	opSig := ui.NewSignal(float32(1))
	transSig := ui.NewSignal(float32(0))

	const w, h = 540, 150
	tt := ui.NewTester(func() {
		if face.layout == nil {
			face = shapeLyric(line, 34, 480)
		}
		box := ui.Box().Style(s.Width(w), s.Height(h)).Draw(func(p *ui.Painter, r ui.Rect) {
			p.Fill(r, s.Hex("#000000"), 0)
			m := lyricMix{translation: transSig.Peek()}
			// Simulate live animated row container height during 300ms translation expand.
			textRect := ui.Rect{X: 30, Y: 24, W: 480, H: face.height(m)}
			rb.paintDepth(p, textRect, face, m, sigmaSig.Peek(), opSig.Peek())
		})
		ui.Effect(func() {
			_ = sigmaSig.Get()
			_ = opSig.Get()
			_ = transSig.Get()
			box.Repaint()
		})
	}, w, h)
	defer tt.Close()
	tt.SetScale(1)

	litPixels := func(img *image.RGBA, minLuma uint8) int {
		n := 0
		for i := 0; i < len(img.Pix); i += 4 {
			if img.Pix[i] >= minLuma {
				n++
			}
		}
		return n
	}

	// 1. Sharp text at sigma=0 triggers zero bakes.
	tt.Frame()
	sharpImg := tt.Image()
	if rb.main.bakes != 0 {
		t.Fatalf("expected 0 bakes at sigma=0, got %d", rb.main.bakes)
	}
	if got := litPixels(sharpImg, 20); got < 100 {
		t.Fatalf("expected visible sharp glyph pixels, got %d", got)
	}

	// 2. Animating across all 3 blur tiers (d=1..5) bakes the main pyramid
	// exactly once and spreads ink smoothly without blank frames.
	var prevSpread int
	for _, tc := range []struct {
		sigma float32
		op    float32
	}{
		{0.3, 0.85},
		{0.9, 0.75},
		{1.8, 0.65},
		{3.2, 0.55},
	} {
		sigmaSig.Set(tc.sigma)
		opSig.Set(tc.op)
		tt.Frame()
		img := tt.Image()
		if rb.main.bakes != 1 {
			t.Fatalf("at sigma=%.1f expected exactly 1 main bake, got %d", tc.sigma, rb.main.bakes)
		}
		spread := litPixels(img, 8)
		if spread < 100 {
			t.Fatalf("at sigma=%.1f got near-blank frame (%d lit pixels)", tc.sigma, spread)
		}
		if tc.sigma > 0.3 && spread < prevSpread-50 {
			t.Fatalf("at sigma=%.1f blur spread regressed: %d < %d", tc.sigma, spread, prevSpread)
		}
		prevSpread = spread
	}

	// 3. Animating translation expansion 0 -> 1 with live animated container
	// height must NEVER rebake the main pyramid, bakes the extra pyramid once
	// when weight crosses 0.5, and fades the secondary line in smoothly.
	regionLumaSum := func(img *image.RGBA, y0, y1 int) int64 {
		var sum int64
		for y := y0; y < y1 && y < img.Bounds().Dy(); y++ {
			for x := 0; x < img.Bounds().Dx(); x++ {
				sum += int64(img.RGBAAt(x, y).R)
			}
		}
		return sum
	}
	extraTop := int(24 + face.layout.Height + face.font*.08)
	for _, weight := range []float32{0.15, 0.35, 0.50} {
		transSig.Set(weight)
		tt.Frame()
		if rb.main.bakes != 1 || rb.extra.bakes != 0 {
			t.Fatalf("at weight=%.2f expected main=1 extra=0 bakes, got main=%d extra=%d", weight, rb.main.bakes, rb.extra.bakes)
		}
	}
	transSig.Set(0.65)
	tt.Frame()
	if rb.main.bakes != 1 || rb.extra.bakes != 1 {
		t.Fatalf("at weight=0.65 expected main=1 extra=1 bakes, got main=%d extra=%d", rb.main.bakes, rb.extra.bakes)
	}
	midExtraLuma := regionLumaSum(tt.Image(), extraTop, h)
	transSig.Set(1.0)
	tt.Frame()
	if rb.main.bakes != 1 || rb.extra.bakes != 1 {
		t.Fatalf("at weight=1.0 expected main=1 extra=1 bakes, got main=%d extra=%d", rb.main.bakes, rb.extra.bakes)
	}
	fullExtraLuma := regionLumaSum(tt.Image(), extraTop, h)
	if fullExtraLuma <= midExtraLuma {
		t.Fatalf("expected smooth translation fade-in (luma at 1.0 > luma at 0.65), got %d <= %d", fullExtraLuma, midExtraLuma)
	}

	// 3b. Changing HiDPI scale (1x -> 2x) rebakes near tier at native 2x Retina
	// resolution and caches it across steady frames.
	tt.SetScale(2)
	tt.Frame()
	if rb.main.bakes != 2 {
		t.Fatalf("expected rebake on display scale change 1x->2x, got main bakes=%d", rb.main.bakes)
	}
	if w1, _ := rb.main.blur1.Size(); w1 < rb.main.key.wDIP*2 {
		t.Fatalf("expected 2x near-tier canvas width >= %d, got %d", rb.main.key.wDIP*2, w1)
	}
	tt.Frame()
	if rb.main.bakes != 2 {
		t.Fatalf("unexpected extra bake on steady 2x frame: main bakes=%d", rb.main.bakes)
	}

	// 4. Active syllable halo also bakes exactly once across advancing timestamps.
	haloTT := ui.NewTester(func() {
		ui.Box().Style(s.Width(w), s.Height(h)).Draw(func(p *ui.Painter, r ui.Rect) {
			p.Fill(r, s.Hex("#000000"), 0)
			textRect := ui.Rect{X: 30, Y: 24, W: 480, H: face.layout.Height}
			rb.ensureHalo(p, face, textRect.W)
			face.paint(p, textRect, 750*time.Millisecond, 1, 1, true, rb)
		})
	}, w, h)
	defer haloTT.Close()
	haloTT.SetScale(1)
	haloTT.Frame()
	haloImg := haloTT.Image()
	if rb.haloBakes != 1 {
		t.Fatalf("expected 1 halo bake, got %d", rb.haloBakes)
	}
	if got := litPixels(haloImg, 12); got < 80 {
		t.Fatalf("expected visible Gaussian syllable halo pixels, got %d", got)
	}
	haloTT.Frame()
	if rb.haloBakes != 1 {
		t.Fatalf("halo rebaked on second frame: haloBakes=%d", rb.haloBakes)
	}

	// 5. On pure CPU software fallback (!paint.Accelerated()), paintDepth
	// degrades cleanly to crisp text with zero shader bakes.
	lyricForcePrebakedForTest = false
	cpuRB := &lyricRowBlur{}
	cpuTT := ui.NewTester(func() {
		ui.Box().Style(s.Width(w), s.Height(h)).Draw(func(p *ui.Painter, r ui.Rect) {
			p.Fill(r, s.Hex("#000000"), 0)
			textRect := ui.Rect{X: 30, Y: 24, W: 480, H: face.layout.Height}
			cpuRB.paintDepth(p, textRect, face, lyricMix{}, 2.5, 0.7)
		})
	}, w, h)
	defer cpuTT.Close()
	cpuTT.SetScale(1)
	cpuTT.Frame()
	if cpuRB.main.bakes != 0 || cpuRB.extra.bakes != 0 {
		t.Fatalf("expected 0 shader bakes on unaccelerated CPU painter, got main=%d extra=%d", cpuRB.main.bakes, cpuRB.extra.bakes)
	}
	if got := litPixels(cpuTT.Image(), 20); got < 100 {
		t.Fatalf("expected crisp fallback text on unaccelerated CPU painter, got %d", got)
	}
}

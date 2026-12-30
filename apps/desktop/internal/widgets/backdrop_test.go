package widgets

import (
	"amdl/apps/desktop/internal/testkit"
	"math"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// A screen without a palette has a transparent light; the mix towards it
// fades the other screen's light without darkening it, as a fade on screen
// does, and ends exactly on either side.
func TestTheMixedLightKeepsItsHue(t *testing.T) {
	t.Parallel()
	pink := s.RGBA(240, 80, 160, 0.6)
	half := premix(s.Transparent, pink, 0.5)
	if half.R != pink.R || half.G != pink.G || half.B != pink.B {
		t.Errorf("half way from no light to %v is %v, another hue", pink, half)
	}
	if d := int(half.A) - int(pink.A)/2; d < -1 || d > 1 {
		t.Errorf("half way from no light to alpha %d is alpha %d", pink.A, half.A)
	}
	blue := s.RGBA(40, 60, 200, 0.6)
	if got := premix(blue, pink, 0); got != blue {
		t.Errorf("the mix starts at %v, not %v", got, blue)
	}
	if got := premix(blue, pink, 1); got != pink {
		t.Errorf("the mix ends at %v, not %v", got, pink)
	}
}

// A channel near an exact integer can legitimately stay there for a long
// run. Check the mean against the unrounded light across the discs' overlap,
// and reject extra grain that pushes pixels outside the two nearest levels.
func TestTheLightShowsNoSteps(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	bg := s.Hex("#3a4a8c")
	b := Backdrop{Ground: s.Hex("#111219"), Light: bg, Deep: bg.Mix(s.Hex("#05081f"), 0.65), Strength: 0.55, Height: 140}
	tt := ui.NewTester(func() {
		ui.Box().Style(s.Width(s.Fill), s.Height(s.Fill), s.Background(b.Ground)).Children(func() { b.Show() })
	}, 360, 140)
	t.Cleanup(tt.Close)
	tt.SetScale(1)
	tt.Frame()
	img := testkit.RenderImage(t, tt)
	light, deep := b.discs()
	rgb := func(c s.Color) [3]float64 {
		return [3]float64{float64(c.R), float64(c.G), float64(c.B)}
	}
	base, first, second := rgb(b.Ground), rgb(light), rgb(deep)
	coverage := func(dx, dy, radius float64) float64 {
		d := math.Hypot(dx, dy) - radius + glowSigmaDIPs*glowSigmaDIPs/(2*radius)
		return 0.5 * math.Erfc(d/(glowSigmaDIPs*math.Sqrt2))
	}
	for x := 10; x < 350; x++ {
		var sum [3]float64
		for y := 8; y < 136; y++ {
			px, py := float64(x)+0.5, float64(y)+0.5
			a := float64(light.A) / 255 * coverage(px-lightX, py-lightY, lightR)
			d := float64(deep.A) / 255 * coverage(px-(360-deepRight), py-deepY, deepR)
			for ch := range sum {
				want := (base[ch]*(1-a)+first[ch]*a)*(1-d) + second[ch]*d
				diff := float64(img.Pix[img.PixOffset(x, y)+ch]) - want
				if math.Abs(diff) > 1.05 {
					t.Fatalf("channel %d at (%d,%d) off by %.3f levels, want %.3f", ch, x, y, diff, want)
				}
				sum[ch] += diff
			}
		}
		for ch, total := range sum {
			if math.Abs(total/128) > 0.1 {
				t.Fatalf("column %d channel %d mean off by %.3f levels", x, ch, total/128)
			}
		}
	}
	testkit.AssertNoSpatialBanding(t, img, "backdrop-solid-ground")
}

// Over a wallpaper (Ground.A == 0), ShowBackdrop mixes Light and Deep directly
// onto the live wallpaper pixel in float32 before a single dithered 8-bit
// quantization, preventing circular alpha contour rings during Home <-> Queue.
func TestGlowOverWallpaperShowsNoAlphaSteps(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	wall := s.Hex("#1e3340")
	bg := s.Hex("#3a6a8c")
	b := Backdrop{Ground: s.Transparent, Light: bg, Deep: bg.Mix(s.Hex("#05081f"), 0.65), Strength: 0.20, Height: 140}
	tt := ui.NewTester(func() {
		ui.Box().Style(s.Width(s.Fill), s.Height(s.Fill), s.Background(wall)).Children(func() { b.Show() })
	}, 360, 140)
	t.Cleanup(tt.Close)
	tt.SetScale(1)
	tt.Frame()
	img := testkit.RenderImage(t, tt)
	light, deep := b.discs()
	rgb := func(c s.Color) [3]float64 {
		return [3]float64{float64(c.R), float64(c.G), float64(c.B)}
	}
	base, first, second := rgb(wall), rgb(light), rgb(deep)
	coverage := func(dx, dy, radius float64) float64 {
		d := math.Hypot(dx, dy) - radius + glowSigmaDIPs*glowSigmaDIPs/(2*radius)
		return 0.5 * math.Erfc(d/(glowSigmaDIPs*math.Sqrt2))
	}
	for x := 10; x < 350; x++ {
		var sum [3]float64
		for y := 8; y < 136; y++ {
			px, py := float64(x)+0.5, float64(y)+0.5
			a := float64(light.A) / 255 * coverage(px-lightX, py-lightY, lightR)
			d := float64(deep.A) / 255 * coverage(px-(360-deepRight), py-deepY, deepR)
			for ch := range sum {
				want := (base[ch]*(1-a)+first[ch]*a)*(1-d) + second[ch]*d
				diff := float64(img.Pix[img.PixOffset(x, y)+ch]) - want
				if math.Abs(diff) > 1.05 {
					t.Fatalf("channel %d at (%d,%d) off by %.3f levels, want %.3f", ch, x, y, diff, want)
				}
				sum[ch] += diff
			}
		}
		for ch, total := range sum {
			if math.Abs(total/128) > 0.1 {
				t.Fatalf("column %d channel %d mean off by %.3f levels", x, ch, total/128)
			}
		}
	}
	testkit.AssertNoSpatialBanding(t, img, "backdrop-over-wallpaper")
}

func TestPrismBackdropShowsNoSpatialOrChromaticBanding(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	for _, tc := range []struct {
		name   string
		dark   bool
		ground s.Color
	}{
		{name: "dark", dark: true, ground: s.Hex("#111219")},
		{name: "light", dark: false, ground: s.Hex("#f5f6fa")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tt := ui.NewTester(func() {
				ui.Box().Style(s.Width(s.Fill), s.Height(s.Fill), s.Background(tc.ground)).Children(func() {
					ShowPrismBackdrop(tc.ground, false)
				})
			}, 640, 400)
			t.Cleanup(tt.Close)
			tt.SetDark(tc.dark)
			tt.SetScale(1)
			tt.Frame()
			img := testkit.RenderImage(t, tt)
			testkit.AssertNoSpatialBanding(t, img, "prism-backdrop-"+tc.name)
		})
	}
}

// A screen in flight can render into a transparent layer. Its feather must
// still let the album light behind that layer show through.
func TestGroundFeatherPreservesLayerAlpha(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	tt := ui.NewTester(func() {
		ui.Current().Root().Style(s.Background(s.Transparent))
		ui.Box().Style(s.Width(s.Fill), s.Height(s.Fill)).Draw(GroundFeather(s.Hex("#f6f7fa")))
	}, 64, 101)
	t.Cleanup(tt.Close)
	tt.SetScale(1)
	tt.Frame()
	img := testkit.RenderImage(t, tt)
	for y, alpha := range map[int]int{0: 0, 50: 128, 100: 255} {
		for x := range 64 {
			p := img.RGBAAt(x, y)
			if math.Abs(float64(p.A)-float64(alpha)) > 1 || max(p.R, p.G, p.B) > p.A {
				t.Fatalf("pixel (%d,%d) = %v, want premultiplied color and alpha near %d", x, y, p, alpha)
			}
		}
	}
}

// When a palette arrives mid-flight (e.g. SearchReady during an album page's
// opening grow animation), the backdrop eases smoothly from transparent instead
// of snapping to full mix strength in a single frame, continues easing across
// the flight-to-rest boundary without jumping, and resets cleanly when a Back
// flight lands back on the From screen.
func TestBackdropEasesMidFlightPaletteArrivalAndContinuesAtRest(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	ground := s.Hex("#f5f5f7")
	pal := s.Hex("#c85a98")
	plain := Backdrop{Ground: ground, Strength: 0.28, Height: 60}
	lit := Backdrop{Ground: ground, Light: pal, Deep: pal.Mix(s.Hex("#05081f"), 0.65), Strength: 0.28, Height: 60}

	start := plain
	start.From, start.Mix = &plain, 0.96
	cur := ui.NewSignalFunc(start, nil)
	setCur := func(b Backdrop) { cur.Set(b) }

	tt := ui.NewTester(func() {
		ui.Box().Style(s.Width(s.Fill), s.Height(s.Fill), s.Background(ground)).Children(func() { ShowBackdrop(cur.Get) })
	}, 80, 60)
	tt.SetScale(1)
	tt.Frame()
	tt.Advance(32 * time.Millisecond)

	sample := func() uint8 {
		img := testkit.RenderImage(t, tt)
		// Inside the light disc where the tint is strong (x=40, y=30).
		return img.RGBAAt(40, 30).G
	}
	plainG := sample()

	// Palette arrives mid-flight at Mix = 0.97: frame 1 must stay close to plain
	// rather than snapping to ~97% of lit.
	next := lit
	next.From, next.Mix = &plain, 0.97
	setCur(next)
	tt.Frame()
	frame1G := sample()

	// Advance 64ms still in-flight, then land at rest (From = nil) while the
	// ease is still in progress: color must progress smoothly without jumping.
	next.Flat = true
	setCur(next)
	tt.Advance(48 * time.Millisecond)
	next.Flat = false
	setCur(next)
	tt.Advance(16 * time.Millisecond)
	inFlightMidG := sample()

	next = lit // From == nil: landed at rest
	setCur(next)
	tt.Frame()
	tt.Advance(16 * time.Millisecond)
	justLandedG := sample()

	next.Flat = true
	setCur(next)
	for range 12 {
		tt.Advance(100 * time.Millisecond)
	}
	next.Flat = false
	setCur(next)
	tt.Frame()
	settledG := sample()

	deltaTotal := int(plainG) - int(settledG)
	if deltaTotal < 15 {
		t.Fatalf("expected noticeable backdrop tint delta on light ground: plainG=%d settledG=%d", plainG, settledG)
	}
	deltaFrame1 := int(plainG) - int(frame1G)
	if deltaFrame1 > deltaTotal/3 {
		t.Errorf("backdrop snapped on mid-flight palette arrival: plainG=%d frame1G=%d settledG=%d", plainG, frame1G, settledG)
	}
	if int(inFlightMidG) <= int(settledG)+4 || int(inFlightMidG) >= int(plainG)-2 {
		t.Errorf("expected mid-flight backdrop ease between plain and settled: plainG=%d midG=%d settledG=%d", plainG, inFlightMidG, settledG)
	}
	if jump := int(inFlightMidG) - int(justLandedG); jump > deltaTotal/3 {
		t.Errorf("backdrop jumped across flight-to-rest boundary: inFlightMidG=%d justLandedG=%d settledG=%d", inFlightMidG, justLandedG, settledG)
	}

	// Returning back to From (Mix -> 0, then From == nil on plain) must land
	// cleanly on plain without flashing lit.
	next = lit
	next.From, next.Mix = &plain, 0.02
	setCur(next)
	tt.Frame()
	setCur(plain)
	tt.Frame()
	afterBackG := sample()
	if diff := int(plainG) - int(afterBackG); diff < -2 || diff > 2 {
		t.Errorf("backdrop flashed leaving palette after Back landed: plainG=%d afterBackG=%d", plainG, afterBackG)
	}
}

// A screen with no palette, including the first frames before the GPU
// is ready, should not draw an empty, full-size cache. As soon as the
// light has color the same layer must paint again, including after a
// return to the unlit screen.
func TestBackdropSkipsEmptyLayer(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	plain := Backdrop{Ground: s.Hex("#111219"), Strength: 0.55, Height: 48}
	lit := plain
	lit.Light, lit.Deep = s.Hex("#e15eae"), s.Hex("#813154")
	cur := ui.NewSignalFunc(plain, nil)
	var c *ui.Context
	tt := ui.NewTester(func() {
		c = ui.Current()
		ui.Box().Style(s.Width(s.Fill), s.Height(s.Fill), s.Background(plain.Ground)).Children(func() { ShowBackdrop(cur.Get) })
	}, 64, 48)
	t.Cleanup(tt.Close)
	sample := func() uint8 { return testkit.RenderImage(t, tt).RGBAAt(32, 24).R }
	show := func(b Backdrop) {
		c.DisableAnimations()
		cur.Set(b)
		tt.Frame()
	}
	ground := sample()
	if n := tt.Stats().Layers; n != 0 {
		t.Fatalf("empty backdrop rendered %d layers", n)
	}
	show(lit)
	glow := sample()
	if glow <= ground {
		t.Fatal("palette did not light the backdrop")
	}
	before := tt.Stats().Layers
	show(plain)
	if sample() != ground || tt.Stats().Layers != before {
		t.Fatal("unlit backdrop retained or redrew its cached light")
	}
	show(lit)
	if sample() != glow {
		t.Fatal("returning light missed its first frame")
	}
}

// ShowBackdrop's returned Memo stays true while an outgoing screen's light is
// easing out and clears once both discs reach alpha 0 so shadows above it
// switch back to the 0-FBO solid path only after the backdrop is solid Ground.
func TestShowBackdropLitMemoTracksEaseOut(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	lit := Backdrop{
		Ground:   s.Hex("#f6f7fa"),
		Light:    s.Hex("#223366"),
		Deep:     s.Hex("#111b3a"),
		Strength: 0.28,
		Height:   120,
	}
	plain := Backdrop{
		Ground:   lit.Ground,
		Strength: 0.28,
		Height:   120,
	}
	cur := ui.NewSignalFunc(lit, nil)
	var litMemo *ui.Memo[bool]
	tt := ui.NewTester(func() {
		ui.Box().Style(s.Width(s.Fill), s.Height(s.Fill), s.Background(lit.Ground)).Children(func() {
			litMemo = ShowBackdrop(cur.Get)
		})
	}, 120, 120)
	t.Cleanup(tt.Close)
	tt.Frame()
	if !litMemo.Get() {
		t.Fatal("lit Memo was false on an initially lit backdrop")
	}
	cur.Set(plain)
	tt.Advance(50 * time.Millisecond)
	tt.Frame()
	if !litMemo.Get() {
		t.Fatal("lit Memo cleared prematurely while backdrop light was still easing out")
	}
	tt.Advance(2 * time.Second)
	tt.Frame()
	if litMemo.Get() {
		t.Fatal("lit Memo remained true after backdrop ease-out finished")
	}
}

func TestShowPrismBackdropPacedAt30FPSAndPausesWhenHiddenOrReduced(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	tt := ui.NewTester(func() {
		ui.Box().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
			ShowPrismBackdrop(s.Hex("#111219"), false)
		})
	}, 120, 80)
	defer tt.Close()

	tt.Frame()
	if tt.FrameRequested() || tt.Animating() {
		t.Fatalf("ShowPrismBackdrop must pace via AnimationFrameRate(30), not uncapped OnFrame: frameReq=%v anim=%v", tt.FrameRequested(), tt.Animating())
	}
	if _, ok := tt.NextTimer(); !ok {
		t.Fatal("ShowPrismBackdrop did not schedule a 30 fps pacing timer")
	}
	before := tt.Stats().Frames
	tt.Advance(time.Second)
	if frames := tt.Stats().Frames - before; frames < 24 || frames > 36 {
		t.Fatalf("ShowPrismBackdrop drew %d frames in 1s, want 24..36 (30 fps)", frames)
	}

	tt.SetWindowHidden(true)
	tt.Advance(60 * time.Millisecond)
	tt.Frame()
	if tt.FrameRequested() {
		t.Fatal("hidden ShowPrismBackdrop requested frame")
	}
	if td, ok := tt.NextTimer(); ok {
		t.Fatalf("hidden ShowPrismBackdrop kept pacing timer (%v)", td)
	}

	tt.SetWindowHidden(false)
	tt.Frame()
	if _, ok := tt.NextTimer(); !ok {
		t.Fatal("resumed ShowPrismBackdrop did not reschedule pacing timer")
	}

	tt.SetReduceMotion(true)
	tt.Advance(60 * time.Millisecond)
	tt.Frame()
	if tt.FrameRequested() {
		t.Fatal("ReduceMotion ShowPrismBackdrop requested frame")
	}
	if td, ok := tt.NextTimer(); ok {
		t.Fatalf("ReduceMotion ShowPrismBackdrop kept pacing timer (%v)", td)
	}
}

func TestShowPrismBackdropWithReactivePaletteAndShadow(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	ground := s.RGB(10, 11, 16)
	warm := [5]s.Color{
		s.RGB(242, 141, 9).Alpha(0.46),
		s.RGB(190, 72, 24).Alpha(0.42),
		s.RGB(254, 185, 3).Alpha(0.36),
		s.RGB(255, 59, 59).Alpha(0.40),
		s.RGB(255, 155, 36).Alpha(0.38),
	}
	cool := [5]s.Color{
		s.RGB(10, 153, 248).Alpha(0.48),
		s.RGB(7, 94, 184).Alpha(0.44),
		s.RGB(48, 175, 239).Alpha(0.38),
		s.RGB(38, 120, 224).Alpha(0.42),
		s.RGB(83, 96, 234).Alpha(0.40),
	}
	shadowSrc := &BackdropShadowSource{
		Fn: func(host ui.Rect) BackdropShadow {
			return BackdropShadow{
				Rect:    ui.Rect{X: 40, Y: 18, W: 80, H: 44},
				Radius:  12,
				OffsetY: 10,
				Blur:    24,
				Color:   s.RGBA(0, 0, 0, 0.72),
			}
		},
	}

	cfg := ui.NewSignal(PrismBackdrop{
		Ground:       ground,
		Colors:       warm,
		InitialPhase: 3.1,
		Shadow:       shadowSrc,
		Flat:         false,
	})

	tt := ui.NewTester(func() {
		ui.Box().Style(s.Width(s.Fill), s.Height(s.Fill), s.Background(ground)).Children(func() {
			ShowPrismBackdropWith(cfg.Get)
		})
	}, 160, 100)
	t.Cleanup(tt.Close)
	tt.SetScale(1)

	// 1. Paced at 30fps via AnimationFrameRate (not uncapped OnFrame).
	tt.Frame()
	if tt.FrameRequested() || tt.Animating() {
		t.Fatalf("ShowPrismBackdropWith must pace via AnimationFrameRate(30): frameReq=%v anim=%v", tt.FrameRequested(), tt.Animating())
	}
	if _, ok := tt.NextTimer(); !ok {
		t.Fatal("ShowPrismBackdropWith did not schedule a 30 fps pacing timer")
	}
	before := tt.Stats().Frames
	tt.Advance(time.Second)
	if frames := tt.Stats().Frames - before; frames < 24 || frames > 36 {
		t.Fatalf("ShowPrismBackdropWith drew %d frames in 1s, want 24..36 (30 fps)", frames)
	}

	// 2. Hidden pauses 30fps timer and unhiding resumes it.
	tt.SetWindowHidden(true)
	tt.Advance(60 * time.Millisecond)
	tt.Frame()
	if tt.FrameRequested() {
		t.Fatal("hidden ShowPrismBackdropWith requested frame")
	}
	if td, ok := tt.NextTimer(); ok {
		t.Fatalf("hidden ShowPrismBackdropWith kept pacing timer (%v)", td)
	}
	tt.SetWindowHidden(false)
	tt.Frame()
	if _, ok := tt.NextTimer(); !ok {
		t.Fatal("resumed ShowPrismBackdropWith did not reschedule pacing timer")
	}

	// 3. ReduceMotion pauses 30fps timer, yet reactive palette updates still trigger repaint.
	tt.SetReduceMotion(true)
	tt.Advance(60 * time.Millisecond)
	tt.Frame()
	if tt.FrameRequested() {
		t.Fatal("ReduceMotion ShowPrismBackdropWith requested frame")
	}
	if td, ok := tt.NextTimer(); ok {
		t.Fatalf("ReduceMotion ShowPrismBackdropWith kept pacing timer (%v)", td)
	}

	next := cfg.Peek()
	next.Colors = cool
	cfg.Set(next)
	if !tt.FrameRequested() {
		t.Fatal("reactive palette update under ReduceMotion did not request repaint")
	}
	framesBefore := tt.Stats().Frames
	tt.Frame()
	if tt.Stats().Frames <= framesBefore {
		t.Fatal("reactive palette update did not render a new frame")
	}
	if td, ok := tt.NextTimer(); ok {
		t.Fatalf("reactive repaint under ReduceMotion unexpectedly started pacing timer (%v)", td)
	}

	// 4. Pixel verification (hardware GPU): warm vs cool reactive repaint & single-pass shadow.
	t.Run("pixels", func(t *testing.T) {
		cfg.Set(PrismBackdrop{Ground: ground, Colors: warm, InitialPhase: 3.1, Shadow: nil, Flat: false})
		tt.Frame()
		warmNoShadow := testkit.RenderImage(t, tt)

		cfg.Set(PrismBackdrop{Ground: ground, Colors: warm, InitialPhase: 3.1, Shadow: shadowSrc, Flat: false})
		tt.Frame()
		warmWithShadow := testkit.RenderImage(t, tt)

		// Center of the shadow cast below the card rect (x=80, y=50) must be visibly darker with shadow.
		pNo := warmNoShadow.RGBAAt(80, 50)
		pSh := warmWithShadow.RGBAAt(80, 50)
		lumNo := int(pNo.R) + int(pNo.G) + int(pNo.B)
		lumSh := int(pSh.R) + int(pSh.G) + int(pSh.B)
		if lumSh >= lumNo-12 {
			t.Fatalf("expected single-pass shadow to darken pixel (80,50): noShadow=%v withShadow=%v", pNo, pSh)
		}

		// Switching reactively to cool palette under ReduceMotion repaints immediately to blue-dominant pixels.
		cfg.Set(PrismBackdrop{Ground: ground, Colors: cool, InitialPhase: 3.1, Shadow: nil, Flat: false})
		tt.Frame()
		coolImg := testkit.RenderImage(t, tt)
		pw := warmNoShadow.RGBAAt(30, 30)
		pc := coolImg.RGBAAt(30, 30)
		if pw.R <= pw.B {
			t.Fatalf("warm backdrop at (30,30) = %v, want R > B", pw)
		}
		if pc.B <= pc.R || int(pc.B) <= int(pw.B)+20 {
			t.Fatalf("cool reactive repaint at (30,30) = %v (warm=%v), want strong blue shift", pc, pw)
		}
	})

	// 5. Flat mode draws without scheduling 30fps animation frames even with ReduceMotion off.
	tt.SetReduceMotion(false)
	cfg.Set(PrismBackdrop{Ground: ground, Colors: cool, InitialPhase: 3.1, Shadow: shadowSrc, Flat: true})
	tt.Advance(60 * time.Millisecond)
	tt.Frame()
	if tt.FrameRequested() {
		t.Fatal("Flat ShowPrismBackdropWith requested frame")
	}
	if td, ok := tt.NextTimer(); ok {
		t.Fatalf("Flat ShowPrismBackdropWith scheduled pacing timer (%v)", td)
	}
}

func pearsonCorr(xs, ys []float64) float64 {
	if len(xs) == 0 || len(xs) != len(ys) {
		return 0
	}
	var mx, my float64
	for i := range xs {
		mx += xs[i]
		my += ys[i]
	}
	inv := 1.0 / float64(len(xs))
	mx *= inv
	my *= inv
	var num, dx2, dy2 float64
	for i := range xs {
		dx := xs[i] - mx
		dy := ys[i] - my
		num += dx * dy
		dx2 += dx * dx
		dy2 += dy * dy
	}
	if dx2 == 0 || dy2 == 0 {
		return 0
	}
	return num / math.Sqrt(dx2*dy2)
}

// TestBackdropChromaDecorrelatedAndNeutralMonochrome verifies finishBackdrop's
// three invariants on live rendered backdrops:
//  1. Colored Backdrop and ShowPrismBackdrop decorrelate R/G/B IGN dither
//     phases (low cross-channel residual correlation, not locked scalar grain).
//  2. Neutral gray Backdrop preserves exact monochrome R == G == B everywhere.
//  3. Exact 8-bit integer solid colors remain 100% noise-free even when chroma
//     is maximal and all three IGN channels are active.
func TestBackdropChromaDecorrelatedAndNeutralMonochrome(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	// 1. Colored Backdrop: compare rounding residuals (got - exactFloat) across
	// R/G/B. Scalar vec3(n) yields Pearson r > 0.85; 3-channel decorrelated IGN
	// yields |r| < 0.20.
	t.Run("colored-backdrop-decorrelated", func(t *testing.T) {
		bg := s.Hex("#5a3288")
		b := Backdrop{
			Ground:   s.Hex("#111219"),
			Light:    bg,
			Deep:     s.Hex("#28488c"),
			Strength: 0.55,
			Height:   160,
		}
		tt := ui.NewTester(func() {
			ui.Box().Style(s.Width(s.Fill), s.Height(s.Fill), s.Background(b.Ground)).Children(func() { b.Show() })
		}, 360, 160)
		t.Cleanup(tt.Close)
		tt.SetScale(1)
		tt.Frame()
		img := testkit.RenderImage(t, tt)
		testkit.AssertNoSpatialBanding(t, img, "colored-backdrop-decorrelated")

		light, deep := b.discs()
		rgb := func(c s.Color) [3]float64 {
			return [3]float64{float64(c.R), float64(c.G), float64(c.B)}
		}
		base, first, second := rgb(b.Ground), rgb(light), rgb(deep)
		coverage := func(dx, dy, radius float64) float64 {
			d := math.Hypot(dx, dy) - radius + glowSigmaDIPs*glowSigmaDIPs/(2*radius)
			return 0.5 * math.Erfc(d/(glowSigmaDIPs*math.Sqrt2))
		}
		var res [3][]float64
		for y := 12; y < 148; y++ {
			for x := 12; x < 348; x++ {
				px, py := float64(x)+0.5, float64(y)+0.5
				a := float64(light.A) / 255 * coverage(px-lightX, py-lightY, lightR)
				d := float64(deep.A) / 255 * coverage(px-(360-deepRight), py-deepY, deepR)
				var want [3]float64
				for ch := range 3 {
					want[ch] = (base[ch]*(1-a)+first[ch]*a)*(1-d) + second[ch]*d
				}
				hi := max(want[0], max(want[1], want[2]))
				lo := min(want[0], min(want[1], want[2]))
				if hi-lo < 5.0 {
					continue
				}
				off := img.PixOffset(x, y)
				for ch := range 3 {
					res[ch] = append(res[ch], float64(img.Pix[off+ch])-want[ch])
				}
			}
		}
		if len(res[0]) < 10000 {
			t.Fatalf("expected large colored interior sample, got %d pixels", len(res[0]))
		}
		sameSign := 0
		for i := range res[0] {
			sr, sg, sb := res[0][i] > 0, res[1][i] > 0, res[2][i] > 0
			if sr == sg && sg == sb {
				sameSign++
			}
		}
		if frac := float64(sameSign) / float64(len(res[0])); frac > 0.45 {
			t.Fatalf("colored Backdrop dither residuals moved in lockstep on %.1f%% of pixels (want <= 45%%)", frac*100)
		}
		for _, pair := range [][2]int{{0, 1}, {1, 2}, {0, 2}} {
			r := pearsonCorr(res[pair[0]], res[pair[1]])
			if r > 0.45 {
				t.Fatalf("colored Backdrop channels (%d,%d) dither residuals stayed phase-locked: r=%.3f (want <= 0.45)", pair[0], pair[1], r)
			}
		}
	})

	// 2. ShowPrismBackdrop: local 5x5-detrended residuals on dark ambient wash
	// must be decorrelated across R/G/B and free of banding.
	t.Run("prism-backdrop-decorrelated", func(t *testing.T) {
		ground := s.Hex("#111219")
		tt := ui.NewTester(func() {
			ui.Box().Style(s.Width(s.Fill), s.Height(s.Fill), s.Background(ground)).Children(func() {
				ShowPrismBackdrop(ground, false)
			})
		}, 480, 320)
		t.Cleanup(tt.Close)
		tt.SetDark(true)
		tt.SetScale(1)
		tt.Frame()
		img := testkit.RenderImage(t, tt)
		testkit.AssertNoSpatialBanding(t, img, "prism-backdrop-decorrelated")

		var res [3][]float64
		for y := 16; y < 304; y += 2 {
			for x := 16; x < 464; x += 2 {
				var mean [3]float64
				for dy := -2; dy <= 2; dy++ {
					for dx := -2; dx <= 2; dx++ {
						off := img.PixOffset(x+dx, y+dy)
						mean[0] += float64(img.Pix[off])
						mean[1] += float64(img.Pix[off+1])
						mean[2] += float64(img.Pix[off+2])
					}
				}
				for ch := range 3 {
					mean[ch] /= 25.0
				}
				hi := max(mean[0], max(mean[1], mean[2]))
				lo := min(mean[0], min(mean[1], mean[2]))
				if hi-lo < 5.0 {
					continue
				}
				off := img.PixOffset(x, y)
				for ch := range 3 {
					res[ch] = append(res[ch], float64(img.Pix[off+ch])-mean[ch])
				}
			}
		}
		if len(res[0]) < 5000 {
			t.Fatalf("expected large colored prism interior sample, got %d pixels", len(res[0]))
		}
		sameSign := 0
		for i := range res[0] {
			sr, sg, sb := res[0][i] > 0, res[1][i] > 0, res[2][i] > 0
			if sr == sg && sg == sb {
				sameSign++
			}
		}
		if frac := float64(sameSign) / float64(len(res[0])); frac > 0.50 {
			t.Fatalf("ShowPrismBackdrop high-freq dither moved in lockstep on %.1f%% of pixels (want <= 50%%)", frac*100)
		}
		for _, pair := range [][2]int{{0, 1}, {1, 2}, {0, 2}} {
			r := pearsonCorr(res[pair[0]], res[pair[1]])
			if r > 0.45 {
				t.Fatalf("ShowPrismBackdrop channels (%d,%d) high-freq dither stayed phase-locked: r=%.3f (want <= 0.45)", pair[0], pair[1], r)
			}
		}
	})

	// 3. Neutral gray Backdrop: every pixel keeps exact monochrome R == G == B
	// across the entire blurred ramp without rainbow grain.
	t.Run("neutral-gray-preserves-monochrome", func(t *testing.T) {
		b := Backdrop{
			Ground:   s.RGB(18, 18, 18),
			Light:    s.RGB(110, 110, 110),
			Deep:     s.RGB(24, 24, 24),
			Strength: 0.55,
			Height:   240,
		}
		tt := ui.NewTester(func() {
			ui.Box().Style(s.Width(s.Fill), s.Height(s.Fill), s.Background(b.Ground)).Children(func() { b.Show() })
		}, 640, 240)
		t.Cleanup(tt.Close)
		tt.SetScale(1)
		tt.Frame()
		img := testkit.RenderImage(t, tt)

		var minV, maxV uint8 = 255, 0
		for y := range 240 {
			for x := range 640 {
				p := img.RGBAAt(x, y)
				if p.R != p.G || p.G != p.B {
					t.Fatalf("neutral gray Backdrop pixel (%d,%d) = %v broke R == G == B", x, y, p)
				}
				if p.R < minV {
					minV = p.R
				}
				if p.R > maxV {
					maxV = p.R
				}
			}
		}
		if maxV-minV < 15 {
			t.Fatalf("neutral gray Backdrop ramp too narrow: [%d..%d]", minV, maxV)
		}
		testkit.AssertNoSpatialBanding(t, img, "backdrop-neutral-gray")
	})

	// 4. Exact 8-bit colored solid passed through finishBackdrop stays strictly
	// noise-free on hardware GPU thanks to the exact-integer taper mask.
	t.Run("exact-colored-solid-noise-free", func(t *testing.T) {
		solid := s.RGB(20, 22, 34)
		b := Backdrop{
			Ground:   solid,
			Light:    solid,
			Deep:     solid,
			Strength: 0.55,
			Height:   80,
		}
		tt := ui.NewTester(func() {
			ui.Box().Style(s.Width(s.Fill), s.Height(s.Fill), s.Background(solid)).Children(func() { b.Show() })
		}, 120, 80)
		t.Cleanup(tt.Close)
		tt.SetScale(1)
		tt.Frame()

		gpuImg := testkit.RenderImage(t, tt)
		for y := range 80 {
			for x := range 120 {
				p := gpuImg.RGBAAt(x, y)
				if p.R != solid.R || p.G != solid.G || p.B != solid.B {
					t.Fatalf("exact colored solid GPU pixel (%d,%d) = %v, want %v", x, y, p, solid)
				}
			}
		}
	})
}

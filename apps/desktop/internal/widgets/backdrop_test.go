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

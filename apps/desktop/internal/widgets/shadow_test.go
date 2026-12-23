package widgets

import (
	"amdl/apps/desktop/internal/testkit"
	"math"
	"testing"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// TestBackdropShadowShowsNoSteps verifies that a hero cover drop shadow folded
// into Backdrop composites in float32 before a single IGN dither — staying
// smoothly monotonic across dark radial glows without 8-bit hardware-blend
// staircases, and still rendering when ambient Light/Deep are disabled.
func TestBackdropShadowShowsNoSteps(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	ground := s.Hex("#111219")
	bg := s.Hex("#3a4a8c")
	shadowSrc := &BackdropShadowSource{
		Fn: func(bounds ui.Rect) BackdropShadow {
			return BackdropShadow{
				Rect:   ui.Rect{X: 90 - bounds.X, Y: 40 - bounds.Y, W: 140, H: 140},
				Blur:   56,
				Radius: 12,
				Color:  s.RGBA(0, 0, 0, 0.45),
			}
		},
	}

	for _, tc := range []struct {
		name      string
		light     s.Color
		deep      s.Color
		wantLit   bool
		probeY    int
		probeXMin int
		probeXMax int
	}{
		{
			name:      "over-radial-glow",
			light:     bg,
			deep:      bg.Mix(s.Hex("#05081f"), 0.65),
			wantLit:   true,
			probeY:    110,
			probeXMin: 235,
			probeXMax: 300,
		},
		{
			name:      "unlit-solid-ground",
			light:     s.Transparent,
			deep:      s.Transparent,
			wantLit:   false,
			probeY:    110,
			probeXMin: 235,
			probeXMax: 300,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := Backdrop{
				Ground:   ground,
				Light:    tc.light,
				Deep:     tc.deep,
				Strength: 0.55,
				Height:   240,
				Shadow:   shadowSrc,
			}
			tt := ui.NewTester(func() {
				ui.Box().Style(s.Width(s.Fill), s.Height(s.Fill), s.Background(ground)).Children(func() {
					b.Show()
				})
			}, 360, 240)
			t.Cleanup(tt.Close)
			tt.SetScale(1)
			tt.Frame()
			img := testkit.RenderImage(t, tt)

			// Moving rightward away from the shadow caster (x=230), the
			// 5x5-averaged blue channel must rise smoothly from shadowed dark
			// toward the unshadowed backdrop without wide flat staircases.
			boxMeanB := func(cx, cy int) float64 {
				var sum float64
				for dy := -2; dy <= 2; dy++ {
					for dx := -2; dx <= 2; dx++ {
						sum += float64(img.RGBAAt(cx+dx, cy+dy).B)
					}
				}
				return sum / 25.0
			}
			near := boxMeanB(tc.probeXMin, tc.probeY)
			far := boxMeanB(tc.probeXMax, tc.probeY)
			if far-near < 4.0 {
				t.Fatalf("shadow halo too weak: near(x=%d)=%.2f far(x=%d)=%.2f", tc.probeXMin, near, tc.probeXMax, far)
			}
			// Check that adjacent 1px shifts in the ramp never jump by > 0.75
			// levels (an 8-bit staircase jumps ~1.0 level across 2px then sits flat).
			prev := near
			for x := tc.probeXMin + 1; x <= tc.probeXMax; x++ {
				cur := boxMeanB(x, tc.probeY)
				if cur-prev > 0.75 {
					t.Fatalf("abrupt staircase jump at x=%d: %.3f -> %.3f (delta %.3f)", x, prev, cur, cur-prev)
				}
				prev = cur
			}
		})
	}
}

// TestSoftShadowSolidAndBackdropCutout verifies that ShowSoftShadow renders
// smooth dithered drop shadows in both 0-FBO solid mode and backdrop mode,
// punches out the caster interior so translucent glass cards are never darkened
// from behind, and keeps untouched solid Ground pixels exact.
func TestSoftShadowSolidAndBackdropCutout(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	ground := s.RGB(20, 22, 34)
	for _, tc := range []struct {
		name   string
		ground s.Color
	}{
		{name: "solid-0-fbo", ground: ground},
		{name: "backdrop", ground: s.Transparent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tt := ui.NewTester(func() {
				ui.Box().Style(s.Width(s.Fill), s.Height(s.Fill), s.Background(ground)).Children(func() {
					ui.Box().Style(
						s.Position(s.Absolute), s.Left(100), s.Top(60), s.Width(120), s.Height(60),
					).Children(func() {
						ShowSoftShadow(func() SoftShadow {
							return SoftShadow{
								OffsetY: 14,
								Blur:    40,
								Radius:  12,
								Color:   s.RGBA(0, 0, 0, 0.5),
								Ground:  tc.ground,
							}
						})
						// Leave the caster transparent so we can inspect its cutout.
						ui.Box().Style(s.Width(s.Fill), s.Height(s.Fill), s.Radius(12))
					})
				})
			}, 320, 240)
			t.Cleanup(tt.Close)
			tt.SetScale(1)
			tt.Frame()
			img := testkit.RenderImage(t, tt)

			// 1. Inside the caster rect (x=130..190, y=75..105), cutout must
			// leave the underlying ground untouched.
			for y := 75; y < 105; y += 5 {
				for x := 130; x < 190; x += 5 {
					got := img.RGBAAt(x, y)
					if got.R != ground.R || got.G != ground.G || got.B != ground.B {
						t.Fatalf("caster interior (%d,%d) = %v, want untouched ground %v", x, y, got, ground)
					}
				}
			}

			// 2. Directly below the caster (y=130..185), the shadow must be
			// visibly darker near the card and fade smoothly back to ground.
			rowMeanB := func(y int) float64 {
				var sum float64
				for x := 120; x < 200; x++ {
					sum += float64(img.RGBAAt(x, y).B)
				}
				return sum / 80.0
			}
			under := rowMeanB(126)
			mid := rowMeanB(155)
			far := rowMeanB(220)
			if !(under < mid && mid < far) {
				t.Fatalf("shadow falloff not monotonic: y126=%.2f y155=%.2f y220=%.2f", under, mid, far)
			}
			if far < float64(ground.B)-0.5 {
				t.Fatalf("far ground darkened: y220=%.2f want ~%d", far, ground.B)
			}
			if float64(ground.B)-under < 6.0 {
				t.Fatalf("shadow under card too weak: y126=%.2f ground=%d", under, ground.B)
			}

			// 3. Far corner (outside halo) must remain exact integer ground.
			corner := img.RGBAAt(8, 8)
			if math.Abs(float64(corner.B)-float64(ground.B)) > 0 {
				t.Fatalf("untouched corner (8,8) = %v, want exact ground %v", corner, ground)
			}
		})
	}
}

// TestBackdropDualShadowPair verifies that BackdropShadowSource.PairFn
// composites two simultaneous shadows back-to-front in a single pass for
// solid, wallpaper (transparent ground), and FlatBackdrop paths without
// either shadow suppressing or overwriting the other.
func TestBackdropDualShadowPair(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	ground := s.RGB(210, 214, 224)
	pairSrc := &BackdropShadowSource{
		PairFn: func(bounds ui.Rect) [2]BackdropShadow {
			return [2]BackdropShadow{
				{
					Rect:    ui.Rect{X: 30 - bounds.X, Y: 40 - bounds.Y, W: 80, H: 80},
					OffsetY: 10,
					Blur:    28,
					Radius:  10,
					Color:   s.RGBA(0, 0, 0, 0.45),
				},
				{
					Rect:    ui.Rect{X: 210 - bounds.X, Y: 40 - bounds.Y, W: 80, H: 80},
					OffsetY: 10,
					Blur:    28,
					Radius:  10,
					Color:   s.RGBA(0, 0, 0, 0.45),
				},
			}
		},
	}

	for _, tc := range []struct {
		name   string
		ground s.Color
		flat   bool
	}{
		{name: "solid-glow", ground: ground, flat: false},
		{name: "wallpaper-backdrop", ground: s.Transparent, flat: false},
		{name: "flat-solid", ground: ground, flat: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := Backdrop{
				Ground: tc.ground,
				Height: 200,
				Shadow: pairSrc,
				Flat:   tc.flat,
			}
			tt := ui.NewTester(func() {
				ui.Box().Style(s.Width(s.Fill), s.Height(s.Fill), s.Background(ground)).Children(func() {
					b.Show()
				})
			}, 340, 200)
			t.Cleanup(tt.Close)
			tt.SetScale(1)
			tt.Frame()
			img := testkit.RenderImage(t, tt)

			meanB := func(x0, y0, x1, y1 int) float64 {
				var sum float64
				var n int
				for y := y0; y < y1; y++ {
					for x := x0; x < x1; x++ {
						sum += float64(img.RGBAAt(x, y).B)
						n++
					}
				}
				return sum / float64(n)
			}
			leftShadow := meanB(45, 122, 95, 134)
			rightShadow := meanB(225, 122, 275, 134)
			farClear := meanB(155, 165, 185, 185)
			if farClear-leftShadow < 10 {
				t.Fatalf("slot-0 shadow missing: left=%.2f clear=%.2f", leftShadow, farClear)
			}
			if farClear-rightShadow < 10 {
				t.Fatalf("slot-1 shadow missing: right=%.2f clear=%.2f", rightShadow, farClear)
			}
		})
	}
}

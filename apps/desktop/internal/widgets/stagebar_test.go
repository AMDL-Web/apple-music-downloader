package widgets

import (
	"amdl/apps/desktop/internal/testkit"
	"bytes"
	"image/color"
	"math"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/shader"

	"amdl/internal/progress"
)

func TestStageSegmentWidthsFitAndKeepEqualTrailingSegments(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		w, h, gap float32
	}{
		{"hero", 600, 10, 3},
		{"detail wide", 300, 6, 2},
		{"detail narrow", 100, 6, 2},
		{"very narrow", 40, 6, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ws := stageSegmentWidths(tc.w, tc.gap, max(tc.h, 4))
			sum := tc.gap * float32(progress.StageCount-1)
			for _, sw := range ws {
				if sw <= 0 {
					t.Fatalf("non-positive width in %v", ws)
				}
				sum += sw
			}
			if math.Abs(float64(sum-tc.w)) > 0.01 {
				t.Errorf("total width = %.3f, want %.3f (segments %v)", sum, tc.w, ws)
			}
			for s := progress.StageRemux; s < progress.StageCount; s++ {
				if math.Abs(float64(ws[s]-ws[progress.StageDecrypt])) > 0.001 {
					t.Errorf("stage %d width %.3f != decrypt width %.3f", s, ws[s], ws[progress.StageDecrypt])
				}
			}
			avail := tc.w - tc.gap*float32(progress.StageCount-1)
			wantMin := min(max(tc.h, 4), avail/float32(progress.StageCount))
			for i, sw := range ws {
				if sw+0.001 < wantMin {
					t.Errorf("stage %d width %.3f < floor %.3f", i, sw, wantMin)
				}
			}
		})
	}
}

func TestStageBarPartialFillDoesNotInflateNarrowSegments(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	const (
		width  = 600
		height = 10
		gap    = 3
		padX   = 10
	)
	bar := StageBar{
		Stages: progress.Stages{1, 0.25, 0.09, 0.09, 0.09, 0.09, 0.09},
		Color:  toUI(red),
		Track:  toUI(grey),
		Height: height,
		Gap:    gap,
	}
	tt := ui.NewTester(func() {
		ui.Row().Style(style.Padding(0, padX)).Children(func() {
			ui.Box().Style(style.Width(width)).Children(func() { bar.Show("bar") })
		})
	}, width+padX*2, height)
	tt.SetScale(1)
	tt.Advance(2 * time.Second)
	img := testkit.RenderImage(t, tt)
	at := func(x float32) color.RGBA { return img.RGBAAt(int(x), height/2) }

	ws := stageSegmentWidths(width, gap, max(height, 4))
	x := float32(padX)
	for i, sw := range ws {
		if i == int(progress.StageResolve) {
			if got := at(x + sw*0.5); !same(got, red) {
				t.Errorf("resolve mid = %v, want filled %v", got, red)
			}
		}
		if i >= int(progress.StageDecrypt) {
			// A 9% fill must leave the right half of each trailing segment on
			// the empty track color rather than clamping to 100%.
			if got := at(x + sw*0.75); !same(got, grey) {
				t.Errorf("stage %d right half = %v, want track %v", i, got, grey)
			}
		}
		x += sw + gap
	}
}

func TestShowStageBarEasesDiscreteProgressJumps(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	dl := ui.NewSignal(0.1)
	tt := ui.NewTester(func() {
		ui.Row().Style(style.Padding(0, 10)).Children(func() {
			ui.Box().Style(style.Width(300)).Children(func() {
				ShowStageBar("bar", func() StageBar {
					return StageBar{
						Stages: progress.Stages{1, dl.Get()},
						Color:  toUI(red),
						Track:  toUI(grey),
						Height: 10,
						Gap:    2,
					}
				})
			})
		})
	}, 320, 10)
	tt.SetScale(1)
	tt.Advance(time.Second)

	countRed := func() int {
		img := testkit.RenderImage(t, tt)
		n := 0
		for x := 10; x < 310; x++ {
			if same(img.RGBAAt(x, 5), red) {
				n++
			}
		}
		return n
	}

	startW := countRed()
	dl.Set(0.9)
	tt.Advance(32 * time.Millisecond)
	earlyW := countRed()
	tt.Advance(100 * time.Millisecond)
	midW := countRed()
	tt.Advance(1500 * time.Millisecond)
	endW := countRed()

	if !(startW < earlyW && earlyW < midW && midW < endW) {
		t.Fatalf("expected smooth progressive stage fill widths start < early < mid < end, got start=%d early=%d mid=%d end=%d", startW, earlyW, midW, endW)
	}
}

func TestShowStageBarSkipsRepaintWhenStateUnchanged(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	rev := ui.NewSignal(uint64(1))
	dl := ui.NewSignal(0.5)
	tt := ui.NewTester(func() {
		ui.Row().Style(style.Padding(0, 10)).Children(func() {
			ui.Box().Style(style.Width(300)).Children(func() {
				ShowStageBar("bar", func() StageBar {
					_ = rev.Get()
					return StageBar{
						Stages: progress.Stages{1, dl.Get()},
						Color:  toUI(red),
						Track:  toUI(grey),
						Height: 10,
						Gap:    2,
					}
				})
			})
		})
	}, 320, 10)
	tt.SetScale(1)
	tt.Advance(time.Second)
	tt.Frame()

	before := tt.Stats()
	for i := uint64(2); i <= 10; i++ {
		rev.Set(i)
	}
	if tt.FrameRequested() {
		t.Fatal("unrelated rev bumps requested a repaint for an unchanged StageBar")
	}
	tt.Frame()
	if got := tt.Stats().Painted; got != before.Painted {
		t.Fatalf("unchanged StageBar repainted on unrelated rev bumps: painted %d -> %d", before.Painted, got)
	}

	// Genuine progress update still triggers animation and repaint.
	dl.Set(0.9)
	if !tt.FrameRequested() {
		t.Fatal("expected repaint request after genuine stage change")
	}
}

// Active stripes pace at 30 fps via Painter.AnimationFrameRate rather than
// uncapped display-rate AnimationFrame, and settle cleanly when stilled,
// hidden, or under Reduce Motion.
func TestProgressStripesFollowRefresh(t *testing.T) {
	t.Parallel()
	for _, which := range []string{"album", "stage"} {
		t.Run(which, func(t *testing.T) {
			t.Parallel()
			ui.TakeTurn(t)
			still := ui.NewSignal(false)
			tt := ui.NewTester(func() {
				ink := style.RGB(210, 55, 120)
				if which == "album" {
					ShowAlbumBar("resolving", func() AlbumBar {
						return AlbumBar{Resolving: true, Working: ink, Still: still.Get()}
					})
				} else {
					ShowStageBar("running", func() StageBar {
						return StageBar{Running: true, Indeterminate: true, Color: ink, Still: still.Get()}
					})
				}
			}, 256, 24)
			defer tt.Close()
			check := func(want bool) {
				t.Helper()
				tt.Frame()
				if !want {
					// Drain any one-shot pacing timer already scheduled before going still.
					tt.Advance(50 * time.Millisecond)
					tt.Frame()
					if tt.FrameRequested() {
						t.Errorf("still bar requested immediate frame")
					}
					if d, ok := tt.NextTimer(); ok {
						t.Errorf("still bar kept pacing timer (%v)", d)
					}
					return
				}
				if tt.FrameRequested() {
					t.Errorf("stripes must use paced AnimationFrameRate(30), not uncapped AnimationFrame")
				}
				if _, ok := tt.NextTimer(); !ok {
					t.Errorf("paced stripes did not schedule next frame timer")
				}
			}
			check(true)
			beforeFrames := tt.Stats().Frames
			tt.Advance(500 * time.Millisecond)
			if frames := tt.Stats().Frames - beforeFrames; frames < 10 || frames > 20 {
				t.Errorf("30 fps stripes drew %d frames in 500ms, want 10..20", frames)
			}
			still.Set(true)
			check(false)
			still.Set(false)
			check(true)
			tt.SetWindowHidden(true)
			check(false)
			paused := append([]byte(nil), testkit.RenderImage(t, tt).Pix...)
			tt.Advance(2500 * time.Millisecond)
			// Another part of the window may still need to settle while hidden.
			before := tt.Stats().Painted
			tt.Frame()
			if tt.Stats().Painted != before {
				t.Error("hidden bar kept painting")
			}
			tt.SetWindowHidden(false)
			if !bytes.Equal(paused, testkit.RenderImage(t, tt).Pix) {
				t.Error("stripes jumped across the time spent hidden")
			}
			check(true)
			tt.SetReduceMotion(true)
			check(false)
		})
	}
}

func TestStageStripeShaderMatchesDiagonalGeometry(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	base := style.RGB(40, 80, 180)
	render := func(useShader bool, shift float32) *ui.Tester {
		var vals *shader.Values
		tt := ui.NewTester(func() {
			ui.Box().Style(style.Width(120), style.Height(12)).Draw(func(p *ui.Painter, r ui.Rect) {
				if useShader {
					paintStripedFillShader(p, &vals, r, base, shift)
				} else {
					paintStripedFill(p, &vals, r, base, shift)
				}
			})
		}, 120, 12)
		tt.SetScale(1)
		tt.Frame()
		return tt
	}

	for _, tc := range []struct {
		name      string
		useShader bool
	}{
		{"gpu-shader", true},
		{"cpu-fallback", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tt0 := render(tc.useShader, 0)
			defer tt0.Close()
			img0 := testkit.RenderImage(t, tt0)

			// Check 45° slant invariance: (x, y) and (x-4, y+4) share the same u = x+y.
			litA := img0.RGBAAt(24, 0) // x=24.5, y=0.5 -> x+y = 25.0 = 2*11.3 + 2.4 (inside [0,4])
			litB := img0.RGBAAt(20, 4) // x=20.5, y=4.5 -> x+y = 25.0 (same 45° diagonal)
			dark := img0.RGBAAt(29, 0) // x=29.5, y=0.5 -> x+y = 30.0 = 2*11.3 + 7.4 (mid-gap)
			if litA.R <= base.R+40 || litA.G <= base.G+35 {
				t.Fatalf("expected lit stripe pixel brighter than base %v, got %v", base, litA)
			}
			if litA != litB {
				t.Fatalf("45° slant mismatch: (24,0)=%v != (20,4)=%v", litA, litB)
			}
			if dark.R != base.R || dark.G != base.G || dark.B != base.B {
				t.Fatalf("mid-gap pixel = %v, want exact base %v", dark, base)
			}

			// Advancing shift by +5.0 must translate the stripe rightward by +5.0 px.
			tt5 := render(tc.useShader, 5.0)
			defer tt5.Close()
			img5 := testkit.RenderImage(t, tt5)
			litShifted := img5.RGBAAt(29, 0)  // x+y-5 = 25.0 (now inside stripe)
			darkShifted := img5.RGBAAt(24, 0) // x+y-5 = 20.0 (now inside gap)
			if litShifted != litA {
				t.Fatalf("shifted stripe pixel (29,0)=%v != unshifted (24,0)=%v", litShifted, litA)
			}
			if darkShifted.R != base.R || darkShifted.G != base.G || darkShifted.B != base.B {
				t.Fatalf("shifted gap pixel (24,0)=%v, want base %v", darkShifted, base)
			}
		})
	}
}

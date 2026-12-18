package widgets

import (
	"bytes"
	"image/color"
	"math"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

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
	img := tt.Image()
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
		img := tt.Image()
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

// A timer-paced stripe skips refreshes even when it is the only moving
// element. Test each bar alone so another animation can't keep it alive.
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
				tt.Frame()
				if got := tt.FrameRequested(); got != want {
					t.Errorf("asked for another frame = %v, want %v", got, want)
				}
			}
			check(true)
			still.Set(true)
			check(false)
			still.Set(false)
			check(true)
			tt.SetWindowHidden(true)
			check(false)
			paused := append([]byte(nil), tt.Image().Pix...)
			tt.Advance(2500 * time.Millisecond)
			// Another part of the window may still need to settle while hidden.
			before := tt.Stats().Painted
			tt.Frame()
			if tt.Stats().Painted != before {
				t.Error("hidden bar kept painting")
			}
			tt.SetWindowHidden(false)
			if !bytes.Equal(paused, tt.Image().Pix) {
				t.Error("stripes jumped across the time spent hidden")
			}
			check(true)
			tt.SetReduceMotion(true)
			check(false)
		})
	}
}

package ui

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

func TestSelectionEdgesStayInsideUnequalStops(t *testing.T) {
	t.Parallel()
	short := ui.Rect{X: 3, W: 43, H: 24}
	long := ui.Rect{X: 50, W: 127, H: 24}
	for _, pair := range [][2]ui.Rect{{short, long}, {long, short}, {selectionBox(short, long, .4), short}} {
		from, to := pair[0], pair[1]
		prev := from
		leftMoves, rightMoves := 0, 0
		for i := 1; i <= 60; i++ {
			r := selectionBox(from, to, selectionEase(float32(i)/60))
			between := func(v, a, b float32) bool { return min(a, b)-.001 <= v && v <= max(a, b)+.001 }
			if !between(r.X, prev.X, to.X) || !between(r.X+r.W, prev.X+prev.W, to.X+to.W) {
				t.Fatalf("edge crossed or reversed on frame %d: %v -> %v -> %v", i, prev, r, to)
			}
			if abs32(r.X-prev.X) > .001 && abs32(r.X-to.X) > .001 {
				leftMoves++
			}
			if abs32(r.X+r.W-prev.X-prev.W) > .001 && abs32(r.X+r.W-to.X-to.W) > .001 {
				rightMoves++
			}
			prev = r
		}
		if prev != to || leftMoves < 2 || rightMoves < 2 {
			t.Fatalf("selection %v -> %v ended at %v with %d/%d intermediate edge positions", from, to, prev, leftMoves, rightMoves)
		}
	}
}

func TestSegmentWipeTracksInkAndReverses(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())
	sel := ui.NewSignal(0)
	var track ui.Element
	tt := ui.NewTester(func() {
		a.ensureSignals()
		c := ui.Current()
		a.syncTheme(c)
		ui.OnCleanup(func() { a.forgetTheme(c) })
		ui.Row().Children(func() {
			track, _ = segmented("tabs", sel, []string{"One", "Two", "Six"}, nil)
		})
	}, 260, 42)
	defer tt.Close()
	tt.SetDark(true)
	tt.Frame()
	start := testImage(t, tt)
	mid, ok := tt.Find("Two")
	if !ok {
		t.Fatal("missing middle label")
	}
	sel.Set(2)
	tt.Advance(92 * time.Millisecond)
	// The white capsule crossing an unselected word must contain dark
	// lettering, not the muted gray or an interpolation on a timer.
	img := testImage(t, tt)
	dark, light := 0, 0
	for y := int(mid.Y); y < int(mid.Y+mid.H); y++ {
		for x := int(mid.X); x < int(mid.X+mid.W); x++ {
			r := img.RGBAAt(x, y).R
			if r < 64 {
				dark++
			} else if r > 220 {
				light++
			}
		}
	}
	if dark < 10 || light < int(mid.W*mid.H)/2 {
		t.Fatalf("crossing missed the middle label: %d dark and %d light pixels", dark, light)
	}
	sel.Set(0)
	tt.Frame()
	box := track.LayoutBounds()
	if regionDiffPixels(t, start, testImage(t, tt), box) == 0 {
		t.Fatal("reversal snapped back instead of travelling")
	}
	tt.Advance(time.Second)
	if n := regionDiffPixels(t, start, testImage(t, tt), box); n != 0 {
		t.Fatalf("return left %d changed pixels", n)
	}
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	sel.Set(2)
	tt.Frame()
	first := testImage(t, tt)
	tt.Advance(time.Second)
	if regionDiffPixels(t, first, testImage(t, tt), box) != 0 || regionDiffPixels(t, start, first, box) == 0 {
		t.Fatal("reduced motion should select the final segment immediately")
	}
}

func TestSwitchStretchKeepsTargetOnReversal(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	on := ui.NewSignal(false)
	var sw ui.Element
	tt := ui.NewTester(func() { sw = toggle("sync", on, "Sync") }, 60, 40)
	defer tt.Close()
	tt.SetDark(true)
	tt.Frame()
	box := sw.LayoutBounds()
	thumbWidth := func() int {
		img := testImage(t, tt)
		w := 0
		for x := int(box.X); x < int(box.X+box.W); x++ {
			if col := img.RGBAAt(x, int(box.Y+box.H/2)); col.R > 240 && col.G > 240 && col.B > 240 {
				w++
			}
		}
		return w
	}
	rest := thumbWidth()
	tt.ClickAt(ui.Point{X: box.X + 3, Y: box.Y + box.H/2})
	tt.Advance(85 * time.Millisecond)
	if !on.Peek() || thumbWidth() <= rest || sw.LayoutBounds() != box {
		t.Fatal("switch should stretch the thumb without moving its target")
	}
	tt.ClickAt(ui.Point{X: box.X + box.W - 3, Y: box.Y + box.H/2})
	tt.Advance(time.Second)
	if on.Peek() || thumbWidth() != rest || sw.LayoutBounds() != box {
		t.Fatal("opposite end of the track should reverse the switch and restore its resting shape")
	}
}

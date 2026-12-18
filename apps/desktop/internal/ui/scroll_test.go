package ui

import (
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/shader"
)

// A view opened before the GPU is ready can switch from the CPU mask
// to the normal compositing shader at any scroll position. Check the
// whole falloff, including a partially revealed edge, on both scales.
func TestScrollFadeDuringGPUPreparation(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	const height = 120
	for _, edges := range [][2]float32{{0, scrollFade}, {scrollFade, 0}, {7.25, scrollFade}, {scrollFade, scrollFade}} {
		top, bottom := edges[0], edges[1]
		tt := stillTester(func() {
			ui.Current().Root().Style(s.Background(s.RGB(0, 0, 0)))
			ui.Row().Children(func() {
				stripe := func() ui.Element {
					return ui.Box().Style(s.Width(12), s.Height(height), s.Background(s.RGB(255, 255, 255)))
				}
				stripe().Mask(scrollEdgeMask(height, top, bottom))
				v := edgeFade.NewValues()
				v.Float(edgeFadeTop, top).Float(edgeFadeBottom, bottom)
				stripe().Effect(edgeFade.Effect(shader.Options{Values: v}))
			})
		}, 24, height)
		t.Cleanup(tt.Close)
		for _, scale := range []float32{1, 2} {
			tt.SetScale(scale)
			tt.Frame()
			img := tt.Image()
			for y := 0; y < img.Bounds().Dy(); y++ {
				a, b := int(img.RGBAAt(int(6*scale), y).R), int(img.RGBAAt(int(18*scale), y).R)
				if d := a - b; d < -4 || d > 4 || (y == int(56*scale) && a != 255) {
					t.Fatalf("edges %v at %gx, row %d: mask %d, shader %d", edges, scale, y, a, b)
				}
			}
		}
	}
}

// The hold can sleep. Once the thumb is fading, every display frame
// must be requested, including on displays faster than a 16 ms timer.
func TestScrollbarFadeFollowsFrames(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())
	a.ScrollbarsAlways = false
	var c *ui.Context
	tt := ui.NewTester(func() {
		c = ui.Current()
		a.scrollbars()
	}, 240, 100)
	defer tt.Close()
	for range 2 {
		a.noteScrolled(c)
		tt.Frame()
		tt.Advance(scrollHold / 2)
		if tt.FrameRequested() || a.sig.scrollAlpha.Peek() == 0 {
			t.Fatal("a scroll should cancel any fade and hold a visible thumb without polling")
		}
		tt.Advance(scrollHold/2 + time.Millisecond)
		if !tt.FrameRequested() || a.sig.scrolling.Peek() {
			t.Fatal("the hold ended without handing the fade to the display clock")
		}
		before := a.sig.scrollAlpha.Peek()
		tt.Frame()
		if v := a.sig.scrollAlpha.Peek(); v <= 0 || v >= before {
			t.Fatalf("thumb did not fade on the next display frame, %g to %g", before, v)
		}
	}
	tt.Advance(scrollFadeOut)
	if tt.FrameRequested() || a.sig.scrollAlpha.Peek() != 0 {
		t.Fatal("thumb did not settle at the end of the fade")
	}
}

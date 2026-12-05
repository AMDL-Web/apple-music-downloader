package widgets

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

// A screen without a palette has a transparent light; the mix towards it
// fades the other screen's light without darkening it, as a fade on screen
// does, and ends exactly on either side.
func TestTheMixedLightKeepsItsHue(t *testing.T) {
	t.Parallel()
	pink := ui.RGBA(240, 80, 160, 0.6)
	half := premix(ui.Transparent, pink, 0.5)
	if half.R != pink.R || half.G != pink.G || half.B != pink.B {
		t.Errorf("half way from no light to %v is %v, another hue", pink, half)
	}
	if d := int(half.A) - int(pink.A)/2; d < -1 || d > 1 {
		t.Errorf("half way from no light to alpha %d is alpha %d", pink.A, half.A)
	}
	blue := ui.RGBA(40, 60, 200, 0.6)
	if got := premix(blue, pink, 0); got != blue {
		t.Errorf("the mix starts at %v, not %v", got, blue)
	}
	if got := premix(blue, pink, 1); got != pink {
		t.Errorf("the mix ends at %v, not %v", got, pink)
	}
}

// The light's slow gradients show no steps: across the deep disc's edge
// and down the light under it, on a dark ground, no level holds for more
// than a few pixels, as levels quantized without a dither hold for tens.
func TestTheLightShowsNoSteps(t *testing.T) {
	t.Parallel()
	bg := ui.Hex("#3a4a8c")
	b := Backdrop{Ground: ui.Hex("#111219"), Light: bg, Deep: bg.Mix(ui.Hex("#05081f"), 0.65), Strength: 0.55, Height: 140}
	tt := ui.NewTester(func(c *ui.Context) {
		ui.Box(c).Fill().Background(b.Ground).Children(func() { b.Show(c) })
	}, 360, 140)
	tt.SetScale(1)
	tt.Frame()
	img := tt.Image()
	for _, line := range []struct {
		name           string
		x0, y0, dx, dy int
		n              int
	}{{"across the deep disc's edge", 10, 40, 1, 0, 240}, {"down the light", 340, 10, 0, 1, 120}} {
		for ch := range 3 {
			longest, run, prev := 0, 0, -1
			for i := range line.n {
				v := int(img.Pix[img.PixOffset(line.x0+i*line.dx, line.y0+i*line.dy)+ch])
				if v == prev {
					run++
				} else {
					run = 1
				}
				longest, prev = max(longest, run), v
			}
			if longest > 4 {
				t.Errorf("channel %d holds a level for %d pixels %s", ch, longest, line.name)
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
	ground := ui.Hex("#f5f5f7")
	pal := ui.Hex("#c85a98")
	plain := Backdrop{Ground: ground, Strength: 0.28, Height: 60}
	lit := Backdrop{Ground: ground, Light: pal, Deep: pal.Mix(ui.Hex("#05081f"), 0.65), Strength: 0.28, Height: 60}

	cur := plain
	cur.From, cur.Mix = &plain, 0.96

	tt := ui.NewTester(func(c *ui.Context) {
		ui.Box(c).Fill().Background(ground).Children(func() { cur.Show(c) })
	}, 80, 60)
	tt.SetScale(1)
	tt.Frame()
	tt.Advance(32 * time.Millisecond)

	sample := func() uint8 {
		img := tt.Image()
		// Inside the light disc where the tint is strong (x=40, y=30).
		return img.RGBAAt(40, 30).G
	}
	plainG := sample()

	// Palette arrives mid-flight at Mix = 0.97: frame 1 must stay close to plain
	// rather than snapping to ~97% of lit.
	cur = lit
	cur.From, cur.Mix = &plain, 0.97
	tt.Frame()
	frame1G := sample()

	// Advance 64ms still in-flight, then land at rest (From = nil) while the
	// ease is still in progress: color must progress smoothly without jumping.
	cur.Flat = true
	tt.Advance(48 * time.Millisecond)
	cur.Flat = false
	tt.Advance(16 * time.Millisecond)
	inFlightMidG := sample()

	cur = lit // From == nil: landed at rest
	tt.Frame()
	tt.Advance(16 * time.Millisecond)
	justLandedG := sample()

	cur.Flat = true
	for range 12 {
		tt.Advance(100 * time.Millisecond)
	}
	cur.Flat = false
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
	cur = lit
	cur.From, cur.Mix = &plain, 0.02
	tt.Frame()
	cur = plain
	tt.Frame()
	afterBackG := sample()
	if diff := int(plainG) - int(afterBackG); diff < -2 || diff > 2 {
		t.Errorf("backdrop flashed leaving palette after Back landed: plainG=%d afterBackG=%d", plainG, afterBackG)
	}
}

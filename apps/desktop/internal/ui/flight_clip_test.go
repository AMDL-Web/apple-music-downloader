package ui

import (
	"testing"

	mygostyle "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// Regression test for tiles scrolled more than halfway past a scroll viewport's
// top or bottom edge: flightClip and growBox must clip to the scroll viewport
// rather than returning (0, 0) and letting the flying cover pop over the
// search bar on open/close, while covers outside the viewport (like the queue
// hero above a list) remain unclipped.
func TestFlightClipClipsTilesScrolledPastHalfway(t *testing.T) {
	t.Parallel()

	view := ui.Rect{X: 220, Y: 140, W: 1060, H: 660}
	main := ui.Rect{X: 220, Y: 0, W: 1060, H: 800}

	f := &flight{
		grow:   true,
		moving: true,
		main:   main,
		views:  []ui.Rect{view},
	}

	// Cover scrolled ~65% above the scroll viewport top (center Y=110 < view.Y=140).
	topClipped := ui.Rect{X: 260, Y: 20, W: 180, H: 180}
	top, bottom := f.flightClip(topClipped)
	if top != 120 || bottom != 0 {
		t.Fatalf("top-clipped >50%%: flightClip = (%.1f, %.1f), want (120, 0)", top, bottom)
	}
	if !f.onScreen(topClipped) {
		t.Fatalf("top-clipped >50%% should still be onScreen")
	}

	// At q=0 growBox must start at view.Y (below the search bar), not at Y=20.
	f.q = 0
	f.src[partCover] = flightSrc{ok: true, box: topClipped, size: 12}
	r, _ := f.growBox(main)
	if r.Y != view.Y || r.H != 60 {
		t.Fatalf("growBox at q=0 for top-clipped cover = (Y=%.1f, H=%.1f), want (Y=%.1f, H=60)", r.Y, r.H, view.Y)
	}

	// Also verify pick seeding (before src[partCover] is populated) respects flightClip.
	fPick := &flight{
		grow:   true,
		moving: true,
		main:   main,
		views:  []ui.Rect{view},
		pick:   topClipped,
	}
	rPick, _ := fPick.growBox(main)
	if rPick.Y != view.Y || rPick.H != 60 {
		t.Fatalf("growBox pick seed = (Y=%.1f, H=%.1f), want (Y=%.1f, H=60)", rPick.Y, rPick.H, view.Y)
	}

	// Cover scrolled >50% below the scroll viewport bottom (center Y=820 > view.Y+view.H=800).
	botClipped := ui.Rect{X: 260, Y: 730, W: 180, H: 180}
	top, bottom = f.flightClip(botClipped)
	if top != 0 || bottom != 110 {
		t.Fatalf("bottom-clipped >50%%: flightClip = (%.1f, %.1f), want (0, 110)", top, bottom)
	}

	// Queue hero completely above the scroll viewport must stay unclipped.
	aboveView := ui.Rect{X: 260, Y: 20, W: 120, H: 100}
	top, bottom = f.flightClip(aboveView)
	if top != 0 || bottom != 0 {
		t.Fatalf("non-intersecting cover above viewport: flightClip = (%.1f, %.1f), want (0, 0)", top, bottom)
	}
}

// Regression test for markLook.copy() when a completed album tile's badge
// fades out during cover flight: when doneCheck completely covers the circle
// (check >= 0.999), the underlying download arrow must not be mounted so it
// cannot bleed through the fading green check.
func TestMarkLookCopyDoneCheckSkipsUnderlyingGlyph(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	render := func(m markLook) []byte {
		tt := ui.NewTester(func() {
			ui.Box().Style(mygostyle.Width(64), mygostyle.Height(64), mygostyle.Background(mygostyle.RGB(0, 0, 0))).Children(func() {
				m.copy()
			})
		}, 64, 64)
		tt.SetScale(1)
		tt.Frame()
		return append([]byte(nil), tt.Image().Pix...)
	}

	green := mygostyle.RGB(48, 209, 88)
	withUnderlying := render(markLook{
		glass: true,
		ic:    icDown,
		fg:    mygostyle.RGB(255, 255, 255),
		op:    0.5,
		check: 1,
		ok:    green,
	})
	pureCheck := render(markLook{
		op:    0.5,
		check: 1,
		ok:    green,
	})
	for i := range withUnderlying {
		if withUnderlying[i] != pureCheck[i] {
			t.Fatalf("done-check badge at 50%% opacity differed from pure check at byte %d (%d vs %d): underlying glyph/glass bled through",
				i, withUnderlying[i], pureCheck[i])
		}
	}
}

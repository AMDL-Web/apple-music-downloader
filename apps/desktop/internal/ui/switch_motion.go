package ui

import (
	"time"

	"github.com/egoist/mygo/ui"
)

// A segmented switch changes what a screen shows in one shared way across
// Desktop: independent content views (Library kinds/accounts, Queue filters,
// Home search single-group and region switches, Artist shelves) swap out
// immediately (0 ms, no overlapping double-exposure) while the incoming view
// performs a 140 ms directional micro-slide (switchSlide) from ±14 DIPs along
// the clicked segment's direction and opacity 0.30 -> 1.0.
//
// Search's Overview <-> single-group switches keep shared-element glide
// (switchOut, switchIn, switchGlide) so hits present in both views move into
// place rather than sliding as a block. hero.go also shares switchOut/switchIn
// for resting metadata swaps.
const (
	switchSlideDuration = 140 * time.Millisecond
	switchSlideOffset   = float32(14)
	switchSlideMinAlpha = float32(0.30)
)

var (
	switchOut   = ui.Animation{Duration: 90 * time.Millisecond, Ease: ui.EaseOut}
	switchIn    = ui.Animation{Duration: 200 * time.Millisecond, Ease: ui.EaseOut, Delay: 55 * time.Millisecond}
	switchGlide = segmentSlide
	// switchSettle is how long after an Overview <-> group switch what comes
	// in is still given switchIn: past it, parts go out with switchOut at the
	// next switch.
	switchSettle = segmentSlide.Spring.Duration + 100*time.Millisecond
)

// switchSlide tracks an active single-layer directional micro-slide on a
// segmented switch's incoming view.
type switchSlide struct {
	at  time.Time
	dir int // +1 entering from right (moved right), -1 entering from left
}

// switchDir returns +1 when moving to a higher segment index, -1 for a lower
// index, and 0 when unchanged.
func switchDir(prev, next int) int {
	switch {
	case next > prev:
		return 1
	case next < prev:
		return -1
	default:
		return 0
	}
}

func (s *switchSlide) start(c *ui.Context, pageMotion bool, dir int) {
	if !pageMotion || c.Preferences().ReduceMotion || dir == 0 {
		s.reset()
		return
	}
	s.at = c.Now()
	s.dir = dir
}

func (s *switchSlide) reset() {
	s.at = time.Time{}
	s.dir = 0
}

// eval reports whether the directional micro-slide is still active, returning
// the incoming container's opacity and horizontal translation in DIPs. While
// active it requests the next display frame via c.AnimationFrame() so
// high-refresh displays animate smoothly; ReduceMotion and disabled PageMotion
// swap immediately.
func (s *switchSlide) eval(c *ui.Context, pageMotion bool) (active bool, alpha, offsetX float32) {
	if !pageMotion || c.Preferences().ReduceMotion || s.at.IsZero() || s.dir == 0 {
		s.reset()
		return false, 1, 0
	}
	since := c.Now().Sub(s.at)
	if since < 0 || since >= switchSlideDuration {
		s.reset()
		return false, 1, 0
	}
	p := float32(since) / float32(switchSlideDuration)
	inv := 1 - p
	e := 1 - inv*inv*inv*inv // ease-out quart
	alpha = switchSlideMinAlpha + (1-switchSlideMinAlpha)*e
	offsetX = float32(s.dir) * switchSlideOffset * (1 - e)
	c.AnimationFrame()
	return true, alpha, offsetX
}

// switching reports whether a switch made at at is still under way, and
// asks for the frame that ends it, which records what goes out next.
func switching(c *ui.Context, at time.Time) bool {
	since := c.Now().Sub(at)
	if since < 0 || since >= switchSettle {
		return false
	}
	c.After(switchSettle - since)
	return true
}

// fresh reports whether el is new in this frame: no frame before laid it
// out.
func fresh(el ui.Element) bool { return el.LayoutBounds().W <= 0 }

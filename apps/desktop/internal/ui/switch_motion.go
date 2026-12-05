package ui

import (
	"time"

	"github.com/egoist/mygo/ui"
)

// A segmented switch changes what a screen shows in one shared way across
// Desktop: independent content views (Library kinds/accounts, Queue filters,
// Home search single-group and region switches, Artist shelves) dissolve via
// a 160 ms live-underlay crossfade (switchCrossfade / crossfadeAlphas) whose
// overlapping cubic ease-out and quadratic fade-out curves keep combined
// coverage near 100%, avoiding blank-ground flashes and preserving scrolled
// virtual lists.
//
// Search's Overview <-> single-group switches keep shared-element glide
// (switchOut, switchIn, switchGlide) so hits present in both views move into
// place rather than dissolving. hero.go also shares switchOut/switchIn for
// resting metadata swaps.
const switchCrossfade = 160 * time.Millisecond

var (
	switchOut   = ui.Animation{Duration: 90 * time.Millisecond, Ease: ui.EaseOut}
	switchIn    = ui.Animation{Duration: 200 * time.Millisecond, Ease: ui.EaseOut, Delay: 55 * time.Millisecond}
	switchGlide = segmentSlide
	// switchSettle is how long after an Overview <-> group switch what comes
	// in is still given switchIn: past it, parts go out with switchOut at the
	// next switch.
	switchSettle = segmentSlide.Spring.Duration + 100*time.Millisecond
)

// crossfadeAlphas reports whether a live-underlay crossfade started at at is
// still active, returning the incoming (top) and outgoing (underlay) alphas.
// While active it requests the next display frame via c.AnimationFrame() so
// high-refresh displays animate smoothly; ReduceMotion and disabled PageMotion
// swap immediately.
func (a *App) crossfadeAlphas(c *ui.Context, at time.Time) (active bool, inAlpha, outAlpha float32) {
	if !a.PageMotion || c.Preferences().ReduceMotion || at.IsZero() {
		return false, 1, 0
	}
	since := c.Now().Sub(at)
	if since < 0 || since >= switchCrossfade {
		return false, 1, 0
	}
	p := float32(since) / float32(switchCrossfade)
	inAlpha = 1 - (1-p)*(1-p)*(1-p)
	outAlpha = 1 - p*p
	c.AnimationFrame()
	return true, inAlpha, outAlpha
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

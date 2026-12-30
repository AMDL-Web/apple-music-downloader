package ui

import (
	"math"
	"time"

	"github.com/egoist/mygo/ui"
)

// A touchpad reports a stream of deltas, possibly followed by a long
// inertial tail. A mouse reports independent wheel notches. Only the
// latter should turn another page just because enough time has passed.
type replayGesture struct {
	last     time.Time
	dx, dy   float32
	consumed bool
	phased   bool
}

func (g *replayGesture) step(ev ui.ScrollEvent, now time.Time) int {
	const (
		threshold = 18 // DIPs of intent, accumulated even on high resolution pads
		quiet     = 160 * time.Millisecond
	)
	switch ev.Phase {
	case ui.ScrollCanceled, ui.ScrollEnded:
		*g = replayGesture{}
		return 0
	case ui.ScrollBegan:
		*g = replayGesture{phased: true}
	case ui.ScrollMoved:
		g.phased = true
	default:
		if g.phased || now.Sub(g.last) >= quiet {
			*g = replayGesture{}
		}
	}
	g.last = now
	if g.consumed {
		return 0
	}
	dx, dy := ev.Distance()
	g.dx += dx
	g.dy += dy
	x, y := math.Abs(float64(g.dx)), math.Abs(float64(g.dy))
	if max(x, y) < threshold {
		return 0
	}
	// Lock a horizontal gesture too. Its vertical tail is not a new swipe.
	g.consumed = true
	if x >= y {
		return 0
	}
	if g.dy < 0 {
		return -1
	}
	return 1
}

func (a *App) handleReplayHighlightsScroll(ev ui.ScrollEvent, now time.Time) bool {
	if !a.replay.highlightsOpen {
		return false
	}
	if ev.Momentum || a.replay.shareOpen {
		return true
	}
	if ev.Precise || ev.Phase != ui.ScrollNoPhase {
		g := &a.replay.gesture
		delta := g.step(ev, now)
		// Give the fingers feedback while establishing the axis. Tiny noise,
		// horizontal movements and momentum never drive the preview.
		if pull := a.replay.pull; pull != nil && !a.replayReduceMotion() {
			y := math.Abs(float64(g.dy))
			if delta != 0 && pull.Peek() != 0 {
				// Carry the finger displacement into the outgoing chapter. Returning
				// it with EaseOut here would momentarily reverse the drag at commit.
				pull.Jump(-float32(delta) * 9)
				pull.Animate(0, a.tune.slowed(ui.Animation{Duration: replaySlideAnimDur / 2, Ease: ui.EaseIn}))
			} else if !g.consumed && y > math.Abs(float64(g.dx)) && y >= 3 {
				pull.Jump(-.52 * g.dy)
				if !g.phased {
					pull.Set(0)
				}
			} else if pull.Peek() != 0 && pull.Target() != 0 {
				pull.Set(0)
			}
		}
		if delta != 0 {
			a.stepReplayHighlightSlide(delta)
		}
		return true
	}
	dx, dy := ev.Distance()
	if dy == 0 || math.Abs(float64(dx)) >= math.Abs(float64(dy)) {
		return true
	}
	if !a.replay.prevSlideAt.IsZero() && now.Sub(a.replay.prevSlideAt) < replayWheelCooldown {
		return true
	}
	dir := 1
	if dy < 0 {
		dir = -1
	}
	if a.stepReplayHighlightSlide(dir) {
		a.replay.prevSlideAt = now
	}
	return true
}

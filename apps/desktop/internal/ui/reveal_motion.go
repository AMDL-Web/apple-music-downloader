package ui

import (
	"math"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// In-flow banners, progress strips, and inline notices expand and collapse
// smoothly along their parent's main axis via MyGo's native Collapse track so
// sibling content beneath glides into place instead of snapping.
const (
	revealInDuration  = 240 * time.Millisecond
	revealOutDuration = 220 * time.Millisecond
)

var (
	// Standard ease (0.25, 0.1, 0.25, 1) avoids the aggressive first-frame jump of
	// steep ease-out curves while settling softly without overshoot.
	revealEase = ui.CubicBezier(0.25, 0.1, 0.25, 1)
	revealGone = style.Of(style.Opacity(0), style.Collapse(true))

	revealTransition = ui.Transition{
		Animation:    ui.Animation{Duration: revealInDuration, Ease: revealEase},
		Opacity:      true,
		ExitDuration: revealOutDuration,
		ExitEase:     revealEase,
	}
	revealMotionAttr = style.Of(
		style.Enter(revealGone),
		style.Exit(revealGone),
		ui.Animate(&revealTransition),
	)

	fadeEnter = style.Enter(style.Opacity(0))
	fadeExit  = style.Exit(style.Opacity(0))
	fadeBoth  = style.Of(fadeEnter, fadeExit)

	playerTitleTransition = ui.Transition{
		Animation:    ui.Animation{Duration: 180 * time.Millisecond, Ease: revealEase},
		Opacity:      true,
		ExitDuration: 120 * time.Millisecond,
		ExitEase:     ui.EaseOut,
	}
)

// revealMotion returns style attributes that smoothly expand and collapse an
// in-flow banner along its parent's main axis while fading opacity in sync so
// borders and backgrounds retire with the layout space. Under ReduceMotion or
// PageMotion=false (unit tests), changes apply immediately with zero ghosts.
func (a *App) revealMotion() style.Attr {
	if !a.PageMotion {
		return style.Attr{}
	}
	c := ui.Current()
	return style.Dynamic(func() style.Attr {
		_ = a.sig.revTune.Get()
		if c.Preferences().ReduceMotion {
			return style.Attr{}
		}
		if a.tune.slow() == 1 {
			return revealMotionAttr
		}
		tr := a.tune.slowedTransition(revealTransition)
		return style.Of(
			style.Enter(revealGone),
			style.Exit(revealGone),
			ui.Animate(&tr),
		)
	})
}

// fadePresence returns style attributes that softly fade an auxiliary label
// or status hint in and out without shifting surrounding layout.
func (a *App) fadePresence() style.Attr {
	return a.fadeMotion(fadeBoth)
}

// playerTitleFade fades the window-level title-bar mini player cleanly in
// place as the sidebar opens or closes: exiting briskly before the sidebar
// finishes sliding in and entering smoothly once it closes.
func (a *App) playerTitleFade() style.Attr {
	if !a.PageMotion {
		return style.Attr{}
	}
	c := ui.Current()
	base := style.Of(fadeBoth, ui.Animate(&playerTitleTransition))
	return style.Dynamic(func() style.Attr {
		_ = a.sig.revTune.Get()
		if c.Preferences().ReduceMotion {
			return style.Attr{}
		}
		return a.scaledAttr(base, playerTitleTransition, fadeBoth)
	})
}

func (a *App) fadeMotion(phases style.Attr) style.Attr {
	if !a.PageMotion {
		return style.Attr{}
	}
	c := ui.Current()
	base := style.Of(phases, ui.Animate(&revealTransition))
	return style.Dynamic(func() style.Attr {
		_ = a.sig.revTune.Get()
		if c.Preferences().ReduceMotion {
			return style.Attr{}
		}
		return a.scaledAttr(base, revealTransition, phases)
	})
}

// snapAnimatedHeight aligns a height animation's residual offset from target to
// whole physical pixels so sibling elements beneath the container advance in
// pixel lockstep instead of crossing independent sub-pixel rounding thresholds
// (e.g. a field title and its help line twitching 1px on separate tail frames
// at 2x HiDPI).
func snapAnimatedHeight(c *ui.Context, current, target float32) float32 {
	if current <= 0 {
		return 0
	}
	px := float32(1)
	if c != nil {
		if s := c.Scale().Get() * c.Zoom(); s > 0 {
			px = s
		}
	}
	snappedDelta := float32(math.Round(float64((current-target)*px))) / px
	return max(0, target+snappedDelta)
}

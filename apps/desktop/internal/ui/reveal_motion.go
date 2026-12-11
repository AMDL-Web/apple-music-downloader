package ui

import (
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

	fadePresenceGone = style.Opacity(0)
	fadePresenceAttr = style.Of(
		style.Enter(fadePresenceGone),
		style.Exit(fadePresenceGone),
		ui.Animate(&revealTransition),
	)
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
			return fadePresenceAttr
		}
		tr := a.tune.slowedTransition(revealTransition)
		return style.Of(
			style.Enter(fadePresenceGone),
			style.Exit(fadePresenceGone),
			ui.Animate(&tr),
		)
	})
}

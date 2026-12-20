package ui

import (
	"runtime"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// A segmented switch changes what a screen shows in one shared way across
// Desktop:
//   - Capsule stage switches (Home search subtabs & storefront regions,
//     Library kind & account tabs, Queue subtab <-> subtab switches) share
//     the blur-out / crisp-fade-in stage transition (bindSwitchStage +
//     stageSwitchMotion): the departing view fades out with progressive blur
//     (140 ms) and shifts -dir*14 DIPs while the incoming view waits 55 ms
//     and enters crisp (no blur) from +dir*14 DIPs over 180 ms so crisp
//     outgoing and incoming layers never overlap.
//   - Overview/All <-> single-group switches (Search Overview <-> group tabs,
//     Queue All <-> filter tabs) keep scoped shared-element glide
//     (searchSwitchOut, searchSwitchIn, switchGlide) following the same rule.
//   - Lightweight single-layer switches (Artist shelves) use switchSlide
//     (140 ms directional micro-slide).
//   - hero.go shares switchOut/switchIn for resting metadata swaps.
const (
	switchSlideDuration      = 140 * time.Millisecond
	switchSlideCaptureWindow = 340 * time.Millisecond
	stageSwitchCaptureWindow = 360 * time.Millisecond
	switchSlideOffset        = float32(14)
	switchSlideMinAlpha      = float32(0.30)
)

// searchSwitchBlur is disabled on js/wasm where dynamic per-frame blur radii
// trigger WebGL2 offscreen FBO reallocations and synchronous GPU stalls.
var searchSwitchBlur = func() float32 {
	if runtime.GOOS == "js" {
		return 0
	}
	return 6
}()

var (
	switchOut       = ui.Animation{Duration: 90 * time.Millisecond, Ease: ui.EaseOut}
	switchIn        = ui.Animation{Duration: 200 * time.Millisecond, Ease: ui.EaseOut, Delay: 55 * time.Millisecond}
	searchSwitchOut = ui.Animation{Duration: 140 * time.Millisecond, Ease: ui.EaseOut}
	searchSwitchIn  = ui.Animation{Duration: 200 * time.Millisecond, Ease: ui.EaseOut, Delay: 55 * time.Millisecond}
	searchSlideIn   = ui.Animation{Duration: 180 * time.Millisecond, Ease: ui.EaseOut, Delay: 55 * time.Millisecond}
	switchGlide     = ui.Animation{Spring: ui.SpringOptions{Duration: 300 * time.Millisecond, Bounce: 0.05}}

	// searchExitBlur is the dissolved state for departing layers, headings,
	// and cards (fade out + progressive blur). Entering layers stay crisp
	// (Opacity(0) only, no blur) and start after a 55 ms delay once the
	// exiting layer is already blurred out.
	searchExitBlur = style.Of(style.Opacity(0), style.Blur(searchSwitchBlur))

	stageSwitchExitTransition = ui.Transition{
		Animation:    searchSwitchOut,
		Opacity:      true,
		Pose:         true,
		ExitDuration: searchSwitchOut.Duration,
		ExitEase:     searchSwitchOut.Ease,
		ExitDelay:    -1,
	}
	stageSwitchEnterTransition = ui.Transition{
		Animation:    searchSlideIn,
		Opacity:      true,
		Pose:         true,
		ExitDuration: searchSwitchOut.Duration,
		ExitEase:     searchSwitchOut.Ease,
		ExitDelay:    -1,
	}

	// Non-self-blurring stage variants (for unbounded scrollable stages such
	// as Home search where inner viewport-bounded blocks blur via
	// stageBlurOutMotion to stay well under MyGo's 8192 px maxEffectLayer).
	stageExitOnlyAttr = style.Of(
		style.Exit(style.Opacity(0)),
		ui.Animate(&stageSwitchExitTransition),
	)
	stageEnterFadeAttr = style.Of(
		style.Enter(style.Opacity(0)),
		style.Exit(style.Opacity(0)),
		ui.Animate(&stageSwitchEnterTransition),
	)
	stageEnterLeftAttr = style.Of(
		style.Enter(style.Of(style.Opacity(0), style.X(-switchSlideOffset))),
		style.Exit(style.Opacity(0)),
		ui.Animate(&stageSwitchEnterTransition),
	)
	stageEnterRightAttr = style.Of(
		style.Enter(style.Of(style.Opacity(0), style.X(switchSlideOffset))),
		style.Exit(style.Opacity(0)),
		ui.Animate(&stageSwitchEnterTransition),
	)

	// Self-blurring stage variants (for viewport-bounded stages such as
	// Library's apple-stage whose child fills the viewport as one GPU layer).
	stageBlurExitOnlyAttr = style.Of(
		style.Exit(searchExitBlur),
		ui.Animate(&stageSwitchExitTransition),
	)
	stageBlurEnterFadeAttr = style.Of(
		style.Enter(style.Opacity(0)),
		style.Exit(searchExitBlur),
		ui.Animate(&stageSwitchEnterTransition),
	)
	stageBlurEnterLeftAttr = style.Of(
		style.Enter(style.Of(style.Opacity(0), style.X(-switchSlideOffset))),
		style.Exit(searchExitBlur),
		ui.Animate(&stageSwitchEnterTransition),
	)
	stageBlurEnterRightAttr = style.Of(
		style.Enter(style.Of(style.Opacity(0), style.X(switchSlideOffset))),
		style.Exit(searchExitBlur),
		ui.Animate(&stageSwitchEnterTransition),
	)

	// hitBlurOutAttr blurs a viewport-bounded block (well under
	// maxEffectLayer) as its parent unbounded stage slides and fades out.
	hitBlurOutTransition = ui.Transition{
		Animation: searchSwitchOut,
		Opacity:   true,
	}
	hitBlurOutAttr = style.Of(
		style.Blur(searchSwitchBlur),
		ui.Animate(&hitBlurOutTransition),
	)
)

type stageEnterMode int

const (
	stageEnterNone stageEnterMode = iota
	stageEnterFade
	stageEnterRight
	stageEnterLeft
)

func stageEnterForDir(dir int, fadeWhenZero bool) stageEnterMode {
	switch {
	case dir > 0:
		return stageEnterRight
	case dir < 0:
		return stageEnterLeft
	case fadeWhenZero:
		return stageEnterFade
	default:
		return stageEnterNone
	}
}

func (a *App) scaledAttr(base style.Attr, tr ui.Transition, prefix ...style.Attr) style.Attr {
	if a.tune.slow() == 1 {
		return base
	}
	scaled := a.tune.slowedTransition(tr)
	attrs := make([]style.Attr, 0, len(prefix)+1)
	attrs = append(attrs, prefix...)
	attrs = append(attrs, ui.Animate(&scaled))
	return style.Of(attrs...)
}

// bindSwitchStage wires the shared directional blur-out ChildExit onto stage
// when PageMotion is enabled. Pass blurSelf=true for viewport-bounded stages
// (e.g. Library) so the exiting view blurs as one GPU layer; pass
// blurSelf=false for unbounded scrollable stages (e.g. Search) whose inner
// viewport-visible blocks blur via stageBlurOutMotion.
func (a *App) bindSwitchStage(stage ui.Element, dirFn func() int, blurSelf bool) {
	if !a.PageMotion {
		return
	}
	stage.ChildExit(style.Dynamic(func() style.Attr {
		dir := 0
		if dirFn != nil {
			dir = dirFn()
		}
		switch {
		case blurSelf && dir != 0:
			return style.Of(style.Opacity(0), style.Blur(searchSwitchBlur), style.X(-float32(dir)*switchSlideOffset))
		case blurSelf:
			return searchExitBlur
		case dir != 0:
			return style.Of(style.Opacity(0), style.X(-float32(dir)*switchSlideOffset))
		default:
			return style.Opacity(0)
		}
	}))
}

// stageSwitchMotion returns the reactive Enter/Exit transition attribute for a
// child mounted inside a bindSwitchStage container, respecting the motion
// debugger's global speed scaler.
func (a *App) stageSwitchMotion(enter stageEnterMode, blurSelf bool) style.Attr {
	return style.Dynamic(func() style.Attr {
		_ = a.sig.revTune.Get()
		exitAttr := style.Exit(style.Opacity(0))
		if blurSelf {
			exitAttr = style.Exit(searchExitBlur)
		}
		switch enter {
		case stageEnterRight:
			base := stageEnterRightAttr
			if blurSelf {
				base = stageBlurEnterRightAttr
			}
			return a.scaledAttr(base, stageSwitchEnterTransition,
				style.Enter(style.Of(style.Opacity(0), style.X(switchSlideOffset))),
				exitAttr,
			)
		case stageEnterLeft:
			base := stageEnterLeftAttr
			if blurSelf {
				base = stageBlurEnterLeftAttr
			}
			return a.scaledAttr(base, stageSwitchEnterTransition,
				style.Enter(style.Of(style.Opacity(0), style.X(-switchSlideOffset))),
				exitAttr,
			)
		case stageEnterFade:
			base := stageEnterFadeAttr
			if blurSelf {
				base = stageBlurEnterFadeAttr
			}
			return a.scaledAttr(base, stageSwitchEnterTransition,
				style.Enter(style.Opacity(0)),
				exitAttr,
			)
		default:
			base := stageExitOnlyAttr
			if blurSelf {
				base = stageBlurExitOnlyAttr
			}
			return a.scaledAttr(base, stageSwitchExitTransition, exitAttr)
		}
	})
}

func (a *App) hitBlurOutStyle() style.Attr {
	return a.scaledAttr(hitBlurOutAttr, hitBlurOutTransition, style.Blur(searchSwitchBlur))
}

func (a *App) stageBlurOutMotion(stageExiting *ui.Signal[bool]) style.Attr {
	if !a.PageMotion || stageExiting == nil || searchSwitchBlur <= 0 {
		return style.Attr{}
	}
	return style.Dynamic(func() style.Attr {
		_ = a.sig.revTune.Get()
		if stageExiting.Get() {
			return a.hitBlurOutStyle()
		}
		return style.Attr{}
	})
}

// switchSlide tracks an active single-layer directional micro-slide on a
// segmented switch's incoming view.
type switchSlide struct {
	at   time.Time
	dur  time.Duration
	dir  int // +1 entering from right (moved right), -1 entering from left
	ctx  *ui.Context
	rev  *ui.Signal[uint64]
	loop *ui.FrameLoop
}

func (s *switchSlide) duration() time.Duration {
	if s.dur > 0 {
		return s.dur
	}
	return switchSlideDuration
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

func (s *switchSlide) ensureSignal() {
	if s.rev == nil {
		s.rev = ui.NewSignal(uint64(0))
	}
}

// bind attaches a single retained FrameLoop to the mounted view's owner so
// start() can be invoked safely from async Watch/Sync callbacks without
// calling ui.Current() or leaking frame loops across tab switches.
func (s *switchSlide) bind(c *ui.Context) {
	s.ensureSignal()
	s.ctx = c
	loop := ui.OnFrame(func(f ui.Frame) bool {
		if s.at.IsZero() || s.dir == 0 {
			return false
		}
		since := f.Now.Sub(s.at)
		s.rev.Set(s.rev.Peek() + 1)
		if since < 0 || since >= s.duration() {
			s.at = time.Time{}
			s.dir = 0
			return false
		}
		return true
	})
	if s.at.IsZero() || s.dir == 0 {
		loop.Stop()
	}
	prev := s.loop
	s.loop = loop
	ui.OnCleanup(func() {
		loop.Stop()
		if s.loop == loop {
			s.loop = prev
		}
		if s.ctx == c {
			s.ctx = nil
		}
	})
}

func (s *switchSlide) start(pageMotion bool, dir int, dur time.Duration) {
	s.ensureSignal()
	c := s.ctx
	if !pageMotion || c == nil || c.Preferences().ReduceMotion || dir == 0 {
		s.reset()
		return
	}
	if dur <= 0 {
		dur = switchSlideDuration
	}
	s.at = c.Now()
	s.dur = dur
	s.dir = dir
	s.rev.Set(s.rev.Peek() + 1)
	if s.loop != nil {
		s.loop.Start()
	}
}

func (a *App) startSwitchSlide(s *switchSlide, dir int, label string) {
	if a.PageMotion && dir != 0 {
		a.beginMotionCapture(label, switchSlideCaptureWindow)
	}
	s.start(a.PageMotion, dir, a.tune.scaleDuration(switchSlideDuration))
}

func (s *switchSlide) reset() {
	s.at = time.Time{}
	s.dir = 0
	if s.loop != nil {
		s.loop.Stop()
	}
	if s.rev != nil {
		s.rev.Set(s.rev.Peek() + 1)
	}
}

// eval reports whether the directional micro-slide is still active, returning
// the incoming container's opacity and horizontal translation in DIPs.
func (s *switchSlide) eval(pageMotion bool) (active bool, alpha, offsetX float32) {
	s.ensureSignal()
	_ = s.rev.Get()
	if !pageMotion || s.at.IsZero() || s.dir == 0 {
		return false, 1, 0
	}
	c := s.ctx
	if c == nil {
		c = ui.Current()
	}
	if c == nil || c.Preferences().ReduceMotion {
		return false, 1, 0
	}
	since := c.Now().Sub(s.at)
	dur := s.duration()
	if since < 0 || since >= dur {
		return false, 1, 0
	}
	p := float32(since) / float32(dur)
	inv := 1 - p
	e := 1 - inv*inv*inv*inv // ease-out quart
	alpha = switchSlideMinAlpha + (1-switchSlideMinAlpha)*e
	offsetX = float32(s.dir) * switchSlideOffset * (1 - e)
	return true, alpha, offsetX
}

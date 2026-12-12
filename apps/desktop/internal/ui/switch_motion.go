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
// Search's Overview <-> single-group switches keep scoped shared-element glide
// (searchSwitchOut, searchSwitchIn, switchGlide) following one rule: exiting
// content fades out with progressive blur (140 ms), entering content fades in
// crisp (no blur) after a 55 ms delay so crisp outgoing and incoming layers
// never overlap. Subtab <-> subtab and region swaps on Home search apply the
// same blur-out / crisp-fade-in rule with ±14 DIP directional slide via
// ChildExit. hero.go shares switchOut/switchIn for resting metadata swaps.
const (
	switchSlideDuration      = 140 * time.Millisecond
	switchSlideCaptureWindow = 340 * time.Millisecond
	switchSlideOffset        = float32(14)
	switchSlideMinAlpha      = float32(0.30)
	searchSwitchBlur         = float32(6)
)

var (
	switchOut       = ui.Animation{Duration: 90 * time.Millisecond, Ease: ui.EaseOut}
	switchIn        = ui.Animation{Duration: 200 * time.Millisecond, Ease: ui.EaseOut, Delay: 55 * time.Millisecond}
	searchSwitchOut = ui.Animation{Duration: 140 * time.Millisecond, Ease: ui.EaseOut}
	searchSwitchIn  = ui.Animation{Duration: 200 * time.Millisecond, Ease: ui.EaseOut, Delay: 55 * time.Millisecond}
	searchSlideIn   = ui.Animation{Duration: 180 * time.Millisecond, Ease: ui.EaseOut, Delay: 55 * time.Millisecond}
	switchGlide     = segmentSlide
)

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

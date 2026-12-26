// Package widgets draws the desktop app's own controls: the weighted stage
// bar, the album bar, covers that color in as they download, the
// album-palette backdrop and the motion-cover player.
package widgets

import (
	"math"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/shader"

	"amdl/internal/progress"
)

// StageBar is one track's or one job's pipeline drawn as seven segments
// whose widths are progress.Weights.
type StageBar struct {
	Stages progress.Stages
	// Color fills done and running segments: the album's own color.
	Color style.Color
	// Track is an empty segment.
	Track style.Color
	// Failed paints the first unfinished segment in Bad, where a failed or
	// cancelled track stopped.
	Failed bool
	Bad    style.Color
	// Finished paints a completed bar in Done, quieter than Color.
	Finished bool
	Done     style.Color
	// Running draws moving stripes over the segment being worked on;
	// Indeterminate fills it with them when it has no fraction yet.
	Running, Indeterminate bool
	// Still holds the stripes in place, as does reduced motion.
	Still       bool
	Height, Gap float32
}

// stageAnimation glides segment fills linearly across the default 500ms
// progress-event cadence instead of sprinting and braking on each tick.
var stageAnimation = ui.Animation{Duration: 500 * time.Millisecond, Ease: ui.Linear}

// Show builds the bar. key separates the fill animations of bars built from
// the same call site, such as the rows of a list.
func (b StageBar) Show(key any) ui.Element {
	return ShowStageBar(key, func() StageBar { return b })
}

// ShowStageBar builds a reactive StageBar whose state follows read.
func ShowStageBar(key any, read func() StageBar) ui.Element {
	c := ui.Current()
	b0 := ui.Untrack(read)
	d := newStageDraw()
	d.b = b0
	d.h = b0.Height
	if d.h == 0 {
		d.h = 6
	}
	d.gap = b0.Gap
	if d.gap == 0 {
		d.gap = 2
	}
	d.current = b0.Stages.Current()
	for i := range d.anims {
		d.anims[i] = ui.NewAnimated(float32(b0.Stages[i]), stageAnimation)
		d.fill[i] = float32(b0.Stages[i])
	}
	bar := ui.NewMemo(read)
	heightSig := ui.NewSignal(d.h)
	el := ui.Box().Key(key).Style(
		style.Width(style.Fill),
		style.Height(func() style.Length {
			return style.Px(heightSig.Get())
		}),
	)
	type stageWatch struct {
		stages [progress.StageCount]float32
		h      float32
	}
	ui.Watch(func() stageWatch {
		b := bar.Get()
		h := b.Height
		if h == 0 {
			h = 6
		}
		var out stageWatch
		out.h = h
		for i, v := range b.Stages {
			out.stages[i] = float32(v)
		}
		return out
	}, func(v, _ stageWatch) {
		if v.h != heightSig.Peek() {
			heightSig.Set(v.h)
		}
		for i, target := range v.stages {
			d.anims[i].Set(target)
		}
	})
	synced := false
	ui.Effect(func() {
		b := bar.Get()
		h, gap := b.Height, b.Gap
		if h == 0 {
			h = 6
		}
		if gap == 0 {
			gap = 2
		}
		var fill [progress.StageCount]float32
		for i := range d.anims {
			fill[i] = d.anims[i].Get()
		}
		reduce := b.Still || c.Preferences().ReduceMotion || b.Running && c.WindowHidden().Get()
		if synced && b == d.b && h == d.h && gap == d.gap && fill == d.fill && reduce == d.reduce {
			return
		}
		synced = true
		if d.reduce && !reduce {
			d.phase.resume()
		}
		d.b, d.h, d.gap, d.fill = b, h, gap, fill
		d.current = b.Stages.Current()
		d.reduce = reduce
		el.Repaint()
	})
	el.Draw(d.fn)
	return el
}

// stageDraw is a StageBar's drawing state, retained with its element so that
// painting allocates no closure.
type stageDraw struct {
	b          StageBar
	h, gap     float32
	anims      [progress.StageCount]*ui.Animated
	fill       [progress.StageCount]float32
	current    progress.Stage
	reduce     bool
	phase      stripePhase
	p          *ui.Painter
	seg        ui.Rect
	fillW      float32
	fillCol    style.Color
	stripe     bool
	stripeVals *shader.Values
	fn         func(*ui.Painter, ui.Rect)
	fillFn     func()
}

func newStageDraw() *stageDraw {
	d := &stageDraw{}
	d.fn, d.fillFn = d.draw, d.fillSeg
	return d
}

// stageSegmentWidths splits totalW minus inter-segment gaps across the seven
// stages using progress.Weights, lifting any short segment to minW and
// redistributing the remaining budget proportionally among unpinned stages so
// the segments always sum to totalW without overflowing.
func stageSegmentWidths(totalW, gap, minW float32) [progress.StageCount]float32 {
	var out [progress.StageCount]float32
	avail := totalW - gap*float32(progress.StageCount-1)
	if avail <= 0 {
		return out
	}
	floor := min(minW, avail/float32(progress.StageCount))
	var pinned [progress.StageCount]bool
	for {
		rem := avail
		remW := 0.0
		for i, w := range progress.Weights {
			if pinned[i] {
				rem -= floor
			} else {
				remW += w
			}
		}
		changed := false
		for i, w := range progress.Weights {
			if pinned[i] {
				out[i] = floor
				continue
			}
			sw := float32(0)
			if remW > 0 {
				sw = rem * float32(w/remW)
			}
			if sw < floor {
				pinned[i] = true
				out[i] = floor
				changed = true
			} else {
				out[i] = sw
			}
		}
		if !changed {
			return out
		}
	}
}

func (d *stageDraw) draw(p *ui.Painter, r ui.Rect) {
	b, h, gap, current := &d.b, d.h, d.gap, d.current
	widths := stageSegmentWidths(r.W, gap, max(h, 4))
	x := r.X
	radius := min(h/2, 2.5)
	d.p = p
	for i, sw := range widths {
		seg := ui.Rect{X: x, Y: r.Y, W: sw, H: h}
		x += sw + gap
		p.Fill(seg, b.Track, radius)
		color := b.Color
		if b.Finished && current == progress.StageCount {
			color = b.Done
		}
		if b.Failed && progress.Stage(i) == current {
			p.Fill(seg, b.Bad, radius)
			continue
		}
		f := d.fill[i]
		if b.Indeterminate && b.Running && progress.Stage(i) == current {
			f = 1
			color = color.Alpha(0.45)
		}
		if f <= 0.001 {
			continue
		}
		d.seg = seg
		d.fillW = seg.W * min(f, 1)
		d.fillCol = color
		d.stripe = b.Running && progress.Stage(i) == current && current < progress.StageCount
		p.Clip(seg, radius, d.fillFn)
	}
	d.p = nil
}

// fillSeg paints the proportional fill of d.seg inside its rounded clip so
// partial fills never inflate narrow segments to 100%.
func (d *stageDraw) fillSeg() {
	done := ui.Rect{X: d.seg.X, Y: d.seg.Y, W: d.fillW, H: d.seg.H}
	if !d.stripe {
		d.p.Fill(done, d.fillCol, 0)
		return
	}
	paintStripedFill(d.p, &d.stripeVals, done, d.fillCol, d.phase.shift(d.p.Now(), d.reduce))
	if !d.reduce {
		d.p.AnimationFrameRate(stripeFrameRate)
	}
}

func paintStripedFill(p *ui.Painter, vals **shader.Values, r ui.Rect, base style.Color, shift float32) {
	if p.Accelerated() {
		paintStripedFillShader(p, vals, r, base, shift)
		return
	}
	// Software/CPU renderers run fragment shaders in MyGo's Go interpreter
	// (~15x slower than direct raster paths); use native CPU path bands there.
	p.Fill(r, base, 0)
	p.Clip(r, 0, func() {
		var path ui.Path
		for x := r.X - r.H - stripePeriod + shift; x < r.X+r.W+r.H; x += stripePeriod {
			path.Reset().MoveTo(x, r.Y+r.H).LineTo(x+4, r.Y+r.H).LineTo(x+4+r.H, r.Y).LineTo(x+r.H, r.Y).Close()
			p.FillPath(&path, stripeInk)
		}
	})
}

func paintStripedFillShader(p *ui.Painter, vals **shader.Values, r ui.Rect, base style.Color, shift float32) {
	if *vals == nil {
		*vals = stageStripeShader.NewValues()
	}
	(*vals).
		Color(ssFillColor, base).
		Color(ssStripeColor, stripeInk).
		Float(ssShift, shift)
	stageStripeShader.Draw(p, r, shader.Options{Values: *vals})
}

// stripePeriod is the distance between two stripes, stripeFrameRate caps
// their motion at 30 fps (0.38 DIP/frame at 1 period/s), and stripeInk is
// their color.
const (
	stripePeriod            = 11.3
	stripeFrameRate float32 = 30
)

var stripeInk = style.RGBA(255, 255, 255, 0.28)

// stageStripeShader paints a running stage segment's base fill and moving 45°
// diagonal stripes in one analytic fragment pass, replacing per-band CPU path
// rasterization while preserving exact 4 DIP stripe width and 11.3 DIP period.
var stageStripeShader = MustPrepareShader(`package main

var FillColor vec4
var StripeColor vec4
var Shift float

const (
	ssPeriod = 11.3
	ssHalfW  = 2.0
	ssInvRt2 = 0.70710678
)

func Fragment(dst vec4, pos vec2) vec4 {
	px := 1.0 / max(pixelScale(), 1.0)
	du := abs(fract((pos.x+pos.y-Shift-ssHalfW)/ssPeriod+0.5)-0.5) * ssPeriod
	distDIP := (du - ssHalfW) * ssInvRt2
	cov := clamp(0.5-distDIP/px, 0.0, 1.0)
	stripeA := clamp(StripeColor.a*cov, 0.0, 1.0)
	basePremul := vec4(FillColor.rgb*FillColor.a, FillColor.a)
	stripePremul := vec4(StripeColor.rgb*stripeA, stripeA)
	return stripePremul + basePremul*(1.0-stripeA)
}
`)

var (
	ssFillColor   = stageStripeShader.Uniform("FillColor")
	ssStripeColor = stageStripeShader.Uniform("StripeColor")
	ssShift       = stageStripeShader.Uniform("Shift")
)

// stripePhase is how far a bar's stripes have moved: a period a second
// while they move, held where they are while still, and on from there
// after, so a flight or a scroll that stills them leaves no jump.
type stripePhase struct {
	at   float32
	last time.Time
}

// No paint need have run since the bar went still. Exclude that whole
// interval from the first live frame.
func (s *stripePhase) resume() { s.last = time.Time{} }

func (s *stripePhase) shift(now time.Time, still bool) float32 {
	if !still && !s.last.IsZero() && now.After(s.last) {
		s.at = float32(math.Mod(float64(s.at)+stripePeriod*now.Sub(s.last).Seconds(), stripePeriod))
	}
	s.last = now
	return s.at
}

package widgets

import (
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/shader"

	"amdl/internal/domain"
	"amdl/internal/progress"
)

// AlbumBar is a job's album bar (progress.Album): the finished tracks fill
// solid, left to right in the order they finished and colored by outcome;
// the overall progress fills translucent behind them; and the bar is cut
// into one cell per track while each cell stays wide enough.
type AlbumBar struct {
	Album progress.Album
	// The outcome colors fill a finished track's share; Working fills a
	// single track that is still working.
	Completed, Skipped, Failed, Cancelled, Working style.Color
	// Live is the translucent overall fill, Track the empty bar.
	Live, Track style.Color
	// Resolving draws moving stripes while the job has no tracks yet.
	Resolving bool
	// Still holds resolving stripes in place while scrolling or transitioning.
	Still  bool
	Height float32
}

// albumCellMin is the narrowest a cell may be: below it the bar is drawn
// whole, with the outcome colors as runs, rather than as slivers.
const albumCellMin, albumCellGap = 6, 2

// Show builds the bar.
func (b AlbumBar) Show(key any) ui.Element {
	return ShowAlbumBar(key, func() AlbumBar { return b })
}

// ShowAlbumBar builds a reactive AlbumBar whose state follows read.
func ShowAlbumBar(key any, read func() AlbumBar) ui.Element {
	c := ui.Current()
	b0 := ui.Untrack(read)
	d := newAlbumDraw()
	d.b = b0
	d.h = b0.Height
	if d.h == 0 {
		d.h = 6
	}
	d.liveAnim = ui.NewAnimated(float32(b0.Album.Live), stageAnimation)
	d.doneAnim = ui.NewAnimated(float32(b0.Album.Done), ui.Smooth)
	d.live = float32(b0.Album.Live)
	d.done = float32(b0.Album.Done)
	heightSig := ui.NewSignal(d.h)
	el := ui.Box().Key(key).Style(
		style.Width(style.Fill),
		style.Height(func() style.Length {
			return style.Px(heightSig.Get())
		}),
	)
	ui.WatchFunc(func() albumBarFrame {
		b := read()
		h := b.Height
		if h == 0 {
			h = 6
		}
		return albumBarFrame{
			b:      b,
			h:      h,
			reduce: b.Still || c.Preferences().ReduceMotion || b.Resolving && c.WindowHidden().Get(),
		}
	}, func(next, _ albumBarFrame) {
		if next.h != d.h {
			heightSig.Set(next.h)
		}
		if d.reduce && !next.reduce {
			d.phase.resume()
		}
		d.b, d.h, d.reduce = next.b, next.h, next.reduce
		d.liveAnim.Set(float32(next.b.Album.Live))
		// The solid fill eases out to its new end, so a newly lit cell sweeps in.
		d.doneAnim.Set(float32(next.b.Album.Done))
		d.live = d.liveAnim.Peek()
		d.done = d.doneAnim.Peek()
		el.Repaint()
	}, albumBarFrameEqual)
	ui.Watch(func() [2]float32 {
		return [2]float32{d.liveAnim.Get(), d.doneAnim.Get()}
	}, func(v, _ [2]float32) {
		if d.live == v[0] && d.done == v[1] {
			return
		}
		d.live, d.done = v[0], v[1]
		el.Repaint()
	})
	el.Draw(d.fn)
	return el
}

type albumBarFrame struct {
	b      AlbumBar
	h      float32
	reduce bool
}

func albumBarEqual(a, b AlbumBar) bool {
	if a.Completed != b.Completed || a.Skipped != b.Skipped || a.Failed != b.Failed ||
		a.Cancelled != b.Cancelled || a.Working != b.Working || a.Live != b.Live ||
		a.Track != b.Track || a.Resolving != b.Resolving || a.Still != b.Still || a.Height != b.Height {
		return false
	}
	if a.Album.Percent != b.Album.Percent || a.Album.Ticks != b.Album.Ticks ||
		a.Album.Live != b.Album.Live || a.Album.Done != b.Album.Done || len(a.Album.Runs) != len(b.Album.Runs) {
		return false
	}
	for i := range a.Album.Runs {
		if a.Album.Runs[i] != b.Album.Runs[i] {
			return false
		}
	}
	return true
}

func albumBarFrameEqual(a, b albumBarFrame) bool {
	return a.h == b.h && a.reduce == b.reduce && albumBarEqual(a.b, b.b)
}

// albumDraw is an AlbumBar's drawing state, retained with its element.
type albumDraw struct {
	b             AlbumBar
	h, live, done float32
	liveAnim      *ui.Animated
	doneAnim      *ui.Animated
	reduce        bool
	phase         stripePhase
	p             *ui.Painter
	r, cell       ui.Rect
	span          float32
	stripeVals    *shader.Values
	fn            func(*ui.Painter, ui.Rect)
	fillFn        func()
}

func newAlbumDraw() *albumDraw {
	d := &albumDraw{}
	d.fn, d.fillFn = d.draw, d.fillCell
	return d
}

func (d *albumDraw) draw(p *ui.Painter, r ui.Rect) {
	radius := min(d.h/2, 2.5)
	n := d.b.Album.Ticks
	if n > 0 && (r.W+albumCellGap)/float32(n)-albumCellGap < albumCellMin {
		n = 0
	}
	// Shares are laid along span; with cells it runs one gap past the
	// end, so each run ends in the gap after its last cell.
	d.p, d.r, d.span = p, r, r.W
	if n > 0 {
		d.span += albumCellGap
	}
	if n == 0 {
		d.cell = r
		p.Clip(r, radius, d.fillFn)
	} else {
		cell := d.span / float32(n)
		liveEnd := r.X + d.span*min(d.live, 1)
		doneEnd := r.X + d.span*min(d.done, 1)
		th := p.Theme()
		for i := range n {
			c0 := r.X + float32(i)*cell
			c1 := c0 + cell - albumCellGap
			d.cell = ui.Rect{X: c0, Y: r.Y, W: cell - albumCellGap, H: d.h}
			if !d.b.Resolving {
				if col, ok := d.solidCellColor(th, r.X, c0, c1, liveEnd, doneEnd); ok {
					p.Fill(d.cell, col, radius)
					continue
				}
			}
			p.Clip(d.cell, radius, d.fillFn)
		}
	}
	d.p = nil
	if d.b.Resolving && !d.reduce {
		p.AnimationFrameRate(stripeFrameRate)
	}
}

// solidCellColor reports a single uniform color covering [c0, c1] so cells
// that are completely empty or completely covered by one opaque outcome run
// draw as plain rounded fills without per-cell rounded clips (which otherwise
// split GPU instancing into one batch per track cell).
func (d *albumDraw) solidCellColor(th *ui.Theme, originX, c0, c1, liveEnd, doneEnd float32) (style.Color, bool) {
	if c0 >= doneEnd && (d.live <= 0 || c0 >= liveEnd) {
		return d.b.Track, true
	}
	if c1 > doneEnd {
		return style.Color{}, false
	}
	x := originX
	for _, run := range d.b.Album.Runs {
		w := min(d.span*float32(run.Share), doneEnd-x)
		if w <= 0 {
			break
		}
		x1 := x + w
		if x <= c0 && c1 <= x1 {
			col := d.b.outcome(run.Status)
			if th.Resolve(col).A == 255 {
				return col, true
			}
			return style.Color{}, false
		}
		if x1 > c0 {
			return style.Color{}, false
		}
		x = x1
	}
	return style.Color{}, false
}

// fillCell fills d.cell, under its clip.
func (d *albumDraw) fillCell() {
	p, b, r, clip, h := d.p, &d.b, d.r, d.cell, d.h
	p.Fill(clip, b.Track, 0)
	if b.Resolving {
		paintStripedFill(p, &d.stripeVals, clip, b.Working.Alpha(0.45), d.phase.shift(p.Now(), d.reduce))
		return
	}
	if w := d.span * min(d.live, 1); w > 0 {
		p.Fill(ui.Rect{X: r.X, Y: r.Y, W: w, H: h}, b.Live, 0)
	}
	end := r.X + d.span*min(d.done, 1)
	x := r.X
	for _, run := range b.Album.Runs {
		w := min(d.span*float32(run.Share), end-x)
		if w <= 0 {
			break
		}
		p.Fill(ui.Rect{X: x, Y: r.Y, W: w, H: h}, b.outcome(run.Status), 0)
		x += w
	}
}

func (b AlbumBar) outcome(s domain.ItemStatus) style.Color {
	switch s {
	case domain.ItemCompleted:
		return b.Completed
	case domain.ItemSkipped, domain.ItemUnavailable:
		return b.Skipped
	case domain.ItemFailed:
		return b.Failed
	case domain.ItemCancelled:
		return b.Cancelled
	}
	return b.Working
}

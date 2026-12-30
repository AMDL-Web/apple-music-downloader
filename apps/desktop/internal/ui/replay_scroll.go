package ui

import (
	"math"
	"slices"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/ui/uikit"
	"amdl/apps/desktop/locales"
	"amdl/internal/domain"
)

// The buttons operate the very same scroll container as the touchpad.
// Leave wheel events to MyGo: a notch scrolls the page, Shift turns it
// sideways, and a finger gesture keeps its axis through momentum.
type replayPager struct {
	state  *ui.ScrollState
	strip  ui.Element
	stride float32
}

func (p *replayPager) position() float32 {
	if x, _, ok := p.state.Target(); ok {
		return x
	}
	return p.state.X()
}

func (p *replayPager) page(a *App, forward bool) {
	w := p.strip.Bounds().W
	if w <= 0 {
		return
	}
	// Land on whole cards. For variable-width date labels, keep part
	// of the last group visible as an orientation cue.
	x, limit := p.position(), p.state.MaxX()
	direction := float32(-1)
	if forward {
		direction = 1
	}
	to := x + direction*max(44, w-76)
	if p.stride > 0 {
		span := max(1, float32(math.Floor(float64(w/p.stride)))) * p.stride
		to = (float32(math.Ceil(float64((x-.5)/span))) - 1) * span
		if forward {
			to = (float32(math.Floor(float64((x+.5)/span))) + 1) * span
		}
	} else if !forward && x <= w {
		to = 0
	} else if forward && limit-x <= w {
		to = limit
	}
	to = min(limit, max(0, to))
	if a.replayReduceMotion() {
		p.state.ScrollTo(to, 0)
		return
	}
	// A full row needs more travel time than a short last step.
	ms := 190 + min(160, math.Abs(float64(to-x))*.175)
	p.state.ScrollTo(to, 0, a.tune.slowed(ui.Animation{Duration: time.Duration(ms) * time.Millisecond, Ease: uikit.RevealEase}))
}

func (p *replayPager) controls(a *App, title string) {
	ui.Row().Style(style.Gap(4), style.Align(style.Center), style.NoShrink(true)).Children(func() {
		for _, forward := range []bool{false, true} {
			icon, hint := icBack, locales.ReplayScrollLeft()
			if forward {
				icon, hint = icForward, locales.ReplayScrollRight()
			}
			button := ui.ButtonBase().Label(title + " · " + hint).Tooltip(hint).Group().
				Disabled(func() bool {
					if forward {
						return p.position() >= p.state.MaxX()-.5
					}
					return p.position() <= .5
				}).OnClick(func() { p.page(a, forward) })
			button.Style(uikit.StPointerCursor, style.Width(28), style.Height(28), style.Radius(radiusFull),
				style.Align(style.Center), style.Justify(style.Center), style.Background(adaptiveInk.Wash),
				style.Hover(style.Background(adaptiveInk.Track)), style.Pressed(style.Opacity(.6)),
				style.Disabled(style.Opacity(.36))).Children(func() {
				ui.Icon(icon).Style(style.FontSize(13), uikit.StGhostChildInk)
			})
		}
	})
}

// Keep the horizontal position when returning from a detail. Scope these
// states to the current dashboard so an outgoing layer cannot move a new one.
func (a *App) replayShelfScroll(period, key string) *ui.ScrollState {
	if period != a.activeReplayPeriodID() {
		return ui.NewScrollState()
	}
	id := replayStoryKey{a.activeReplayAccount(), period}
	if a.replay.shelfPage != id || a.replay.shelfScrolls == nil {
		a.replay.shelfPage = id
		a.replay.shelfScrolls = make(map[string]*ui.ScrollState)
	}
	sc := a.replay.shelfScrolls[key]
	if sc == nil {
		sc = ui.NewScrollState()
		a.replay.shelfScrolls[key] = sc
	}
	return sc
}

func (a *App) replayShelf(period, key, title string, view *domain.ReplayView, seeAll func(), stride float32, children func()) {
	p := replayPager{state: a.replayShelfScroll(period, key), stride: stride}
	a.replaySectionHeading(title, view.Highlights, seeAll, &p)
	p.strip = uikit.ScrollXStrip(key, children).Style(style.Width(style.Fill)).TrackScroll(p.state).FractionalScroll()
	a.noteReplayLayoutEl(key, p.strip)
	a.replay.viewports = append(a.replay.viewports, &p)
	ui.OnCleanup(func() {
		if i := slices.Index(a.replay.viewports, &p); i >= 0 {
			a.replay.viewports = slices.Delete(a.replay.viewports, i, i+1)
		}
	})
}

// Measure the whole row and the uncut track. Comparing the narrowed
// viewport against the track would keep arrows visible after a resize.
func (a *App) replayDateStrip(key, title string, selected *ui.Signal[int], build func() (ui.Element, []ui.Element)) {
	row := ui.Row().Style(style.Width(style.Fill), style.Align(style.Center))
	row.Children(func() {
		var track ui.Element
		var items []ui.Element
		p := replayPager{state: ui.NewScrollState()}
		p.strip = uikit.ScrollXStrip(key, func() { track, items = build() }).Style(style.Width(style.Fill)).TrackScroll(p.state).FractionalScroll()
		a.noteReplayLayoutEl(key, p.strip)
		available, needed := row.Size(), track.Size()
		ui.Show(func() bool { return needed.Get().Width > available.Get().Width+.5 }, func() {
			ui.Box().Style(style.Padding(0, 0, 0, 6), style.NoShrink(true)).Children(func() { p.controls(a, title) })
		})
		type selection struct {
			index int
			width float32
		}
		viewport := p.strip.Size()
		ui.Watch(func() selection { return selection{selected.Get(), viewport.Get().Width} }, func(next, prev selection) {
			if next.width <= 0 || next.index < 0 || next.index >= len(items) {
				return
			}
			opts := ui.ScrollIntoViewOptions{NearestContainer: true}
			if next.index != prev.index && prev.width > 0 && !a.replayReduceMotion() {
				anim := a.tune.slowed(uikit.SegmentSlide)
				opts.Animation = &anim
			}
			items[next.index].ScrollIntoView(opts)
		})
	})
}

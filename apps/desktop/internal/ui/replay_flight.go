package ui

import (
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	uitheme "amdl/apps/desktop/internal/ui/theme"
	"amdl/apps/desktop/internal/ui/uikit"
	"amdl/internal/domain"
)

// The complete square (including its fallback and initials) leaves the row.
// Hiding just the foreground image would expose a second cover underneath.
type replayCover struct {
	el                        ui.Element
	period, primary, fallback string
	px                        int
	radius                    float32
}

// A resource can occur on several shelves and at multiple milestones. Keep
// the source local to its period and position, including during a crossfade.
func (c replayCover) source(slot, id string) string {
	return "replay:" + c.period + ":" + slot + ":" + id
}

func (c replayCover) artwork(a *App) string {
	if c.fallback != "" && a.peekArt(c.primary, c.px) == nil && a.peekArt(c.fallback, c.px) != nil {
		return c.fallback
	}
	return c.primary
}

// Releasing the flight guard can put an entire tile back under a stationary
// pointer. Ramp just its hover ink; the artwork uses the flight's own clock.
func (a *App) replayHoverMotion(button ui.Element) {
	if a.PageMotion {
		button.Style(ui.Animate(&ui.Transition{Animation: a.tune.slowed(ui.Animation{Duration: 120 * time.Millisecond, Ease: ui.EaseOut}), Colors: true, Opacity: true}))
	}
}

// A playlist title and its cover launch the same flight. Keep the original
// focus target separate from the moving graphic.
func (a *App) replayRecordLink(c replayCover, slot, id string, open func()) func(ui.Element) {
	from := c.source(slot, id)
	a.inScreen(ScreenReplay, func() {
		a.flySourceCover(c.el, from, c.radius, 1, 0, 0, uikit.LightCoverBorder(), func() string { return c.artwork(a) })
	})
	return func(button ui.Element) {
		if id == "" || a.SetupBlocksNavigation() {
			return
		}
		a.rememberDetailReturn(button, button.FocusVisible())
		if c.primary != "" {
			a.openingFrom(from)
		}
		open()
	}
}

func (a *App) replayMediaButton(button ui.Element, c replayCover, slot, kind string, ref domain.ReplayMediaRef, storefront string) {
	if ref.ID == "" {
		return
	}
	a.replayHoverMotion(button)
	slot = kind + ":" + slot
	switch kind {
	case "song":
		button.OnClick(func() { a.playReplaySong(ref, storefront) })
	case "artist":
		ref.Type = "artist"
		from := c.source(slot, ref.ID)
		source := a.artistFlySource(c.el, from, c.px)
		source.button = button
		button.OnClick(func() {
			sf := a.replayStorefront(storefront)
			h := a.replayMediaHit(ref, sf)
			h.ArtworkURL = c.artwork(a)
			a.openArtistDirectFrom(h, sf, source)
		})
	default:
		if kind == "playlist" {
			ref.Type = kind
		}
		open := a.replayRecordLink(c, slot, ref.ID, func() { a.openReplayAlbum(ref, storefront) })
		button.OnClick(func() { open(button) })
	}
}

// replayArtistLayers keeps exactly one copy of each layer. The overlay is
// relative to the entire main pane, clear of both the shelf and the search
// scroll clips. The ordinary artist view remains the real route and target.
func (a *App) replayArtistLayers(page func() float32) {
	f := &a.artistFly
	artistMounted := func() bool {
		_ = a.sig.screen.Get()
		_ = a.sig.fly.Get()
		_ = a.sig.revArtist.Get()
		return f.fromReplay()
	}
	list := ui.Column().Style(style.Grow(1), style.MinHeight(0), style.Width(style.Fill))
	list.Hidden(func() bool { return artistMounted() && !f.moving })
	a.styleArtistResults(list)
	a.replay.viewport = list
	ui.OnCleanup(func() {
		if a.replay.viewport == list {
			a.replay.viewport = ui.Element{}
		}
	})
	list.Children(a.replayView)
	ui.Show(artistMounted, func() {
		surface := ui.Column().Style(replayFill())
		a.replay.artistSurface = surface
		ui.OnCleanup(func() {
			if a.replay.artistSurface == surface {
				a.replay.artistSurface = ui.Element{}
			}
		})
		surface.Children(func() {
			home := ui.Column().Style(replayFill())
			a.styleArtistView(home)
			home.Children(func() { a.inScreen(ScreenHome, func() { a.home(page) }) })
			a.artistFlyOverlay(surface)
		})
	})
}

// Each shelf scrolls inside the vertical Replay page. On lift and on return,
// follow both viewports, even for a card whose center has left the strip.
func (a *App) replayCoverMask(src ui.Rect) coverMask {
	var m coverMask
	edges := func(before, after, offset, limit, depth float32) (coverEdge, coverEdge) {
		var lo, hi float32
		if a.sig.edgeFades != nil && a.sig.edgeFades.Peek() {
			lo, hi = uikit.ScrollEdgeBands(offset, limit, 0, 0, depth)
		}
		edge := func(cut, fade float32) coverEdge {
			if cut+fade <= 0 {
				return coverEdge{}
			}
			return coverEdge{inset: cut, fade: fade}
		}
		return edge(before, lo), edge(after, hi)
	}
	if view := a.replay.viewport; view.Valid() {
		r := view.Bounds()
		if r.H > 0 {
			st := a.scrollState("replay")
			m.top, m.bottom = edges(r.Y-src.Y, src.Y+src.H-r.Y-r.H, st.Y(), st.MaxY(), min(uitheme.ScrollFadeRow, r.H/4))
		}
	}
	for _, p := range a.replay.viewports {
		if !p.strip.Valid() {
			continue
		}
		r := p.strip.Bounds()
		if r.W <= 0 || r.H <= 0 || src.Y >= r.Y+r.H || src.Y+src.H <= r.Y {
			continue
		}
		m.left, m.right = edges(r.X-src.X, src.X+src.W-r.X-r.W, p.state.X(), p.state.MaxX(), min(uitheme.ScrollFadeStrip, r.W/4))
		break
	}
	return m
}

package ui

import (
	"runtime"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// flyEdge marks el, the top of the list of the screen under the page,
// which the page's lower panel flies from and back to.
func (a *App) flyEdge(el ui.Element) {
	f := &a.fly
	f.edges = append(f.edges, el)
	if f.moving && !f.still && el.Valid() {
		if r := el.Bounds(); r.H > 0 {
			f.edge, f.edgeOK = r.Y, true
		}
	}
	ui.OnCleanup(func() {
		for i, x := range f.edges {
			if x == el {
				f.edges = append(f.edges[:i], f.edges[i+1:]...)
				break
			}
		}
	})
}

// flyPanel shows the album page's opaque lower panel as this frame of a
// flight has it: its top, a sharp edge, flies from the top of the list
// under the page (flyEdge), or, with none, rises with the page; its ground
// turns opaque early, over that list, before its rows show (flyRows), and
// turns from the screens' to its own, so that it does not show as a layer
// of its own while it fades.
func (a *App) flyPanel(el ui.Element) {
	a.ensureSignals()
	c := ui.Current()
	f := &a.fly
	el.Style(
		style.Background(func() style.Color {
			_ = a.sig.fly.Get()
			_ = a.sig.revThemes.Get()
			_ = a.sig.revThemeDraft.Get()
			if !f.moving || f.growing() {
				return detailGround()
			}
			dark := a.isDark(c)
			if ThemeHasWallpaper(a.activeThemeDef()) {
				// Ease the translucent detail glass smoothly across the screen
				// handoff so shared-stage wallpaper flights never flash opaque
				// ground or pop a separate frosted box.
				return resolveColorFor(c, detailGround(), dark).Alpha(smoothstep(0.15, 0.85, f.cross()))
			}
			shown := f.groundShown()
			return mixResolvedFor(c, adaptiveInk.Ground, detailGround(), f.light(), dark).Alpha(shown)
		}),
		style.BorderColor(func() style.Color {
			_ = a.sig.fly.Get()
			if !f.moving || f.growing() {
				return adaptiveInk.Line
			}
			shown := f.groundShown()
			return adaptiveInk.Line.Alpha(shown * unit((f.q-panelLined)/(1-panelLined)))
		}),
		ui.LivePose(func() style.Transform {
			_ = a.sig.fly.Get()
			if !f.moving || f.growing() || f.still {
				return style.Transform{}
			}
			t := f.travel()
			y := flightRise * (1 - t)
			if dst := el.LayoutBounds(); f.edgeOK && dst.H > 0 {
				y = lerp(f.edge, dst.Y, t) - dst.Y
			}
			return style.Transform{Y: y}
		}),
	)
}

// groundShown is how much of the lower panel's ground shows (cross): all of
// it once the panel is half in, as the screen under it starts to thin out.
func (f *flight) groundShown() float32 { return unit(2 * f.cross()) }

// flightBlurRadius returns the blur radius for a fading flight element at
// opacity op, collapsing sub-0.05 DIP tails to 0 so landing frames avoid an
// unnecessary offscreen blur pass before settlement. On js/wasm, dynamic
// per-frame blur radii trigger WebGL2 offscreen FBO reallocations and
// synchronous checkFramebufferStatus stalls across the browser GPU IPC
// boundary, so flights fade via LiveOpacity without per-frame blur.
func flightBlurRadius(op float32) float64 {
	if runtime.GOOS == "js" || op <= 0 || op >= 1 {
		return 0
	}
	r := flightBlur * (1 - op)
	if r < 0.05 {
		return 0
	}
	return float64(r)
}

// flyRows shows el, the rows in the album page's lower panel, as this frame
// of a flight has it: fading in over the panel's ground once that is whole
// (groundShown), so no row is drawn over the screen under the page.
func (a *App) flyRows(el ui.Element) {
	a.ensureSignals()
	f := &a.fly
	el.Style(ui.LiveOpacity(func() float32 {
		_ = a.sig.fly.Get()
		if f.growing() {
			return a.lateShown()
		}
		if f.moving {
			return unit(2*f.cross() - 1)
		}
		return 1
	})).Blur(func() float64 {
		_ = a.sig.fly.Get()
		if f.moving && !f.growing() && !f.still && !f.grow {
			return flightBlurRadius(unit(2*f.cross() - 1))
		}
		return 0
	})
}

// bandRise is how far the hero's figures and bar rise as they come in and
// sink as they go: further than flightRise, as they come in all at once.
const bandRise = 30

// flyBand shows el, the head's figures and bar, as this frame of a flight
// has it: fading in with the page's parts (flyFade) as it rises bandRise
// into place, and the same way back, sinking as far as it has faded, so
// it moves for as long as it shows.
func (a *App) flyBand(el ui.Element) {
	a.ensureSignals()
	f := &a.fly
	el.Style(
		ui.LiveOpacity(func() float32 {
			_ = a.sig.fly.Get()
			if f.growing() {
				return a.lateShown()
			}
			if f.moving {
				from := f.partsFrom()
				return unit((f.q - from) / (1 - from))
			}
			return 1
		}),
		ui.LivePose(func() style.Transform {
			_ = a.sig.fly.Get()
			if f.moving && !f.growing() && !f.still {
				from := f.partsFrom()
				op := unit((f.q - from) / (1 - from))
				return style.Transform{Y: bandRise * (1 - op)}
			}
			return style.Transform{}
		}),
	).Blur(func() float64 {
		_ = a.sig.fly.Get()
		if f.moving && !f.growing() && !f.still && !f.grow {
			from := f.partsFrom()
			return flightBlurRadius(unit((f.q - from) / (1 - from)))
		}
		return 0
	})
}

// flyFade fades el in with the album page, in place, once the screen under
// it is gone.
func (a *App) flyFade(el ui.Element) {
	a.ensureSignals()
	f := &a.fly
	el.Style(ui.LiveOpacity(func() float32 {
		_ = a.sig.fly.Get()
		if f.growing() {
			return a.lateShown()
		}
		if f.moving {
			from := f.partsFrom()
			return unit((f.q - from) / (1 - from))
		}
		return 1
	})).Blur(func() float64 {
		_ = a.sig.fly.Get()
		if f.moving && !f.growing() && !f.still && !f.grow {
			from := f.partsFrom()
			return flightBlurRadius(unit((f.q - from) / (1 - from)))
		}
		return 0
	})
}

// flyFadeClear fades el in with the album page as flyFade does, but not
// before the screen under the page is gone (cross): el is a control that
// screen shows too, as the page's Pause is the queue hero's, which would
// otherwise show twice as the two cross. Going out the page's parts are
// gone before the screen under shows again (outParts).
func (a *App) flyFadeClear(el ui.Element) {
	a.ensureSignals()
	f := &a.fly
	el.Style(ui.LiveOpacity(func() float32 {
		_ = a.sig.fly.Get()
		if f.growing() {
			return a.lateShown()
		}
		if f.moving {
			from := f.partsFrom()
			if !f.out {
				from = max(from, inCross)
			}
			return unit((f.q - from) / (1 - from))
		}
		return 1
	})).Blur(func() float64 {
		_ = a.sig.fly.Get()
		if f.moving && !f.growing() && !f.still && !f.grow {
			from := f.partsFrom()
			if !f.out {
				from = max(from, inCross)
			}
			return flightBlurRadius(unit((f.q - from) / (1 - from)))
		}
		return 0
	})
}

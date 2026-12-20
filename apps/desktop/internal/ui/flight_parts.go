package ui

import (
	"runtime"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// flyEdge marks el, the top of the list of the screen under the page,
// which the page's lower panel flies from and back to.
func (a *App) flyEdge(el ui.Element) {
	f := &a.fly
	se := screenEl{el: el, screen: f.mountScreen, hasScreen: f.hasMountScreen}
	f.edges = append(f.edges, se)
	if f.onScreenLayer(se.hasScreen, se.screen, a.activeUnderScreen()) && f.moving && !f.still && el.Valid() {
		if r := el.Bounds(); r.H > 0 {
			f.edge, f.edgeOK = r.Y, true
		}
	}
	ui.OnCleanup(func() {
		for i, x := range f.edges {
			if x.el == el {
				f.edges = append(f.edges[:i], f.edges[i+1:]...)
				break
			}
		}
	})
}

// flyPanel shows the album page's opaque lower panel as this frame of a
// flight has it: its top, a sharp edge, flies from the top of the list
// under the page (flyEdge), or, with none, rises with the page; its ground
// changes color with the page, and covers that list as the rows appear.
func (a *App) flyPanel(el ui.Element) {
	a.ensureSignals()
	c := ui.Current()
	f := &a.fly
	a.glassSurface(el)
	el.Style(
		style.Dynamic(func() style.Attr {
			_ = a.sig.fly.Get()
			_ = a.sig.revThemes.Get()
			_ = a.sig.revThemeDraft.Get()
			if !f.moving || f.growing() {
				return style.Background(detailGround())
			}
			dark := a.isDark(c)
			if ThemeHasWallpaper(a.activeThemeDef()) {
				panelOp := f.wallpaperPanelShown()
				if panelOp <= 0.001 {
					return style.Background(style.Transparent)
				}
				dg := resolveColorFor(c, detailGround(), dark)
				if panelOp >= 0.999 || f.still {
					return style.Background(dg.Alpha(panelOp))
				}
				// Soften the translucent glass top edge with a collapsing mist
				// gradient during flight so no razor-sharp horizontal cut slices
				// across the wallpaper or flying cover (works identically on
				// native and Wasm with zero offscreen blur vignette).
				topOp := panelOp * panelOp * panelOp
				featherEnd := (1 - panelOp) * 0.28
				return style.Of(
					style.Background(style.Transparent),
					ui.GradientFill(ui.LinearGradient{
						From:  dg.Alpha(topOp),
						To:    dg.Alpha(panelOp),
						Angle: 180,
						Start: 0,
						End:   featherEnd,
					}),
				)
			}
			shown := f.groundShown(false)
			return style.Background(mixResolvedFor(c, adaptiveInk.Ground, detailGround(), f.light(), dark).Alpha(shown))
		}),
		style.BorderColor(func() style.Color {
			_ = a.sig.fly.Get()
			_ = a.sig.revThemes.Get()
			_ = a.sig.revThemeDraft.Get()
			if !f.moving || f.growing() {
				return adaptiveInk.Line
			}
			if ThemeHasWallpaper(a.activeThemeDef()) {
				return adaptiveInk.Line.Alpha(smoothstep(0.60, 0.98, f.wallpaperPanelShown()))
			}
			shown := f.groundShown(false)
			return adaptiveInk.Line.Alpha(shown * unit((f.q-panelLined)/(1-panelLined)))
		}),
		ui.LivePose(func() style.Transform {
			_ = a.sig.fly.Get()
			_ = a.sig.revThemes.Get()
			_ = a.sig.revThemeDraft.Get()
			if !f.moving || f.growing() || f.still {
				return style.Transform{}
			}
			t := f.travel()
			y := flightRise * (1 - t)
			wallpaper := ThemeHasWallpaper(a.activeThemeDef())
			if dst := el.LayoutBounds(); dst.H > 0 && f.tracksEdge(dst.Y, wallpaper) {
				y = lerp(f.edge, dst.Y, t) - dst.Y
			}
			return style.Transform{Y: y}
		}),
	)
}

// The queue's filters can sit above the moving edge for part of the
// flight. Keep them hidden until the edge passes, then reveal them once.
// Otherwise a sliver of the selected tab flashes above the track list.
func (a *App) flyQueueToolbar(el ui.Element) {
	f := &a.fly
	el.Style(ui.LiveOpacity(func() float32 {
		_ = a.sig.fly.Get()
		_ = a.sig.revThemes.Get()
		_ = a.sig.revThemeDraft.Get()
		if f.moving && f.blendQueue(ThemeHasWallpaper(a.activeThemeDef())) {
			return 1 - f.queueToolbarHidden()
		}
		return 1
	}))
}

// queueToolbarHidden returns how much the Queue toolbar has yielded to the
// album lower panel (0 when the toolbar is fully visible, 1 when hidden).
func (f *flight) queueToolbarHidden() float32 {
	if f.out {
		return smoothstep(0.24, 0.50, f.q)
	}
	return smoothstep(0.10, 0.30, f.q)
}

// queueToolbarShadowHandoff reports whether a Queue hero flight has no
// recentWall row buffering queue-toolbar below the hero cover, so ScreenAlbum's
// flying cover drop shadow would otherwise paint over the toolbar (darkening
// the bright active tab pill until ScreenAlbum unmounts on the final frame).
// When active, over is the share of the cover shadow owned by ScreenAlbum's
// flying cover (0 while queue-toolbar is visible, 1 once it has faded away),
// while 1-over is painted by the resting hero cover's shadow proxy behind
// queue-toolbar.
func (f *flight) queueToolbarShadowHandoff(wallpaper bool) (active bool, over float32) {
	if !f.moving || f.still || f.grow || f.under != ScreenQueue || !strings.HasPrefix(f.from, "hero:") || len(f.wall) > 0 {
		return false, 1
	}
	if wallpaper {
		return true, smoothstep(0, 0.5, f.cross())
	}
	return true, f.queueToolbarHidden()
}

// tracksEdge reports whether the lower panel should slide from f.edge instead
// of settling gently with flightRise. Wallpaper themes render Queue's list
// transparent over the full-window backdrop (no opaque seam to connect to), so
// lifting the translucent lower panel up to a higher Queue toolbar would both
// collide with the album hero progress bar and expose a horizontal cutoff band
// at the bottom of the window.
func (f *flight) tracksEdge(dstY float32, wallpaper bool) bool {
	if wallpaper || f.under != ScreenQueue || !f.edgeOK {
		return false
	}
	return strings.HasPrefix(f.from, "hero:") || f.edge >= dstY-48
}

func (f *flight) blendQueue(wallpaper bool) bool {
	return !wallpaper && f.under == ScreenQueue && !f.still && !f.grow
}

func easeOutCubic(e0, e1, x float32) float32 {
	t := unit((x - e0) / (e1 - e0))
	u := 1 - t
	return 1 - u*u*u
}

func easeInQuart(e0, e1, x float32) float32 {
	t := unit((x - e0) / (e1 - e0))
	t2 := t * t
	return t2 * t2
}

// Let the ground cover most of the queue before the tracks and log enter, and
// dissolve smoothly across f.q instead of squeezing both lists into a 1-2 frame
// slice of f.cross(). Perceptual eases on close keep detail dissolving
// smoothly over ~6 frames and queue returning over ~5 frames while keeping
// max(min(queue, detail)) <= 0.18 (no legible read-through on web) and visible
// ink on every frame (no blank panel dip).
func (f *flight) groundShown(wallpaper bool) float32 {
	if f.blendQueue(wallpaper) {
		if f.out {
			return easeInQuart(0.19, 0.41, f.q)
		}
		return smoothstep(0.05, 0.38, f.q)
	}
	return unit(2 * f.cross())
}

// wallpaperPanelShown eases the album lower glass panel cohesively with the
// album hero over a shared wallpaper stage:
//   - Opening: blooms across q in [0.24, 0.92] (~175 ms, strictly after the
//     outgoing screen clears at cross=0.5 / q=0.225) instead of slamming in
//     while the cover is still crossing the seam.
//   - Closing: dissolves immediately from q=0.98 alongside the hero and
//     finishes by q=0.42 (before the returning screen fades in at q=0.41)
//     instead of hanging frozen after the hero disappears.
func (f *flight) wallpaperPanelShown() float32 {
	if f.out {
		return smoothstep(0.42, 0.98, f.q)
	}
	return smoothstep(0.24, 0.92, f.q)
}

func (f *flight) rowsShown(wallpaper bool) float32 {
	if wallpaper {
		if f.out {
			return smoothstep(0.56, 0.98, f.q)
		}
		return smoothstep(0.32, 0.95, f.q)
	}
	if f.blendQueue(wallpaper) {
		if f.out {
			return easeOutCubic(0.375, 0.72, f.q)
		}
		return smoothstep(0.14, 0.82, f.q)
	}
	return smoothstep(.5, 1, f.cross())
}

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

// flyRows keeps the blur and opacity of the track list in step.
func (a *App) flyRows(el ui.Element) {
	a.ensureSignals()
	f := &a.fly
	el.Style(ui.LiveOpacity(func() float32 {
		_ = a.sig.fly.Get()
		_ = a.sig.revThemes.Get()
		_ = a.sig.revThemeDraft.Get()
		if f.growing() {
			return a.lateShown()
		}
		if f.moving {
			return f.rowsShown(ThemeHasWallpaper(a.activeThemeDef()))
		}
		return 1
	}))
	if runtime.GOOS != "js" {
		el.Blur(func() float64 {
			_ = a.sig.fly.Get()
			_ = a.sig.revThemes.Get()
			_ = a.sig.revThemeDraft.Get()
			if f.moving && !f.growing() && !f.still && !f.grow {
				return flightBlurRadius(f.rowsShown(ThemeHasWallpaper(a.activeThemeDef())))
			}
			return 0
		})
	}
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
	)
	if runtime.GOOS != "js" {
		el.Blur(func() float64 {
			_ = a.sig.fly.Get()
			if f.moving && !f.growing() && !f.still && !f.grow {
				from := f.partsFrom()
				return flightBlurRadius(unit((f.q - from) / (1 - from)))
			}
			return 0
		})
	}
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
	}))
	if runtime.GOOS != "js" {
		el.Blur(func() float64 {
			_ = a.sig.fly.Get()
			if f.moving && !f.growing() && !f.still && !f.grow {
				from := f.partsFrom()
				return flightBlurRadius(unit((f.q - from) / (1 - from)))
			}
			return 0
		})
	}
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
	}))
	if runtime.GOOS != "js" {
		el.Blur(func() float64 {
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
}

package ui

import (
	"runtime"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/shader"

	"amdl/apps/desktop/internal/widgets"
)

// Scroll bars, in DIPs. MyGo draws the thumbs over the content, in the
// theme's color, at all times; the app hides them at rest where the desktop
// does (ScrollbarsAlways), and keeps lists clear of them.
const (
	// scrollThumb is a thumb's width.
	scrollThumb = 6
	// scrollGutter is the room a list keeps at its trailing edge, so that a
	// thumb never covers its text.
	scrollGutter = 12
	// scrollFade is the most a list's edge fades out over while more is
	// beyond it, instead of showing a line cut in half. The band grows
	// from nothing as the list scrolls (fadeEdges), so it never appears at
	// once.
	scrollFade = 28
	// scrollFadeRamp is how many DIPs of band the edge gains for each DIP
	// scrolled, until scrollFade.
	scrollFadeRamp = 2
	// scrollHold is how long thumbs stay after the content stops moving,
	// and scrollFadeOut how long they take to go, as macOS's overlay
	// scrollers.
	scrollHold    = 700 * time.Millisecond
	scrollFadeOut = 250 * time.Millisecond
)

// scrollState is the place of the scroll container under key, created once and
// retained across screen switches.
func (a *App) scrollState(key string) *ui.ScrollState {
	if a.scrolls == nil {
		a.scrolls, a.scrollSeen = map[string]*ui.ScrollState{}, map[string]float32{}
	}
	st := a.scrolls[key]
	if st == nil {
		st = ui.NewScrollState()
		a.scrolls[key] = st
	}
	return st
}

// noteScrolled records scroll movement at c.Now(), only notifying reactive
// scrollbar/stillness subscribers on the transition from rest to scrolling.
func (a *App) noteScrolled(c *ui.Context) {
	a.ensureSignals()
	a.scrolledAt = c.Now()
	if !a.sig.scrolling.Peek() {
		a.sig.scrolling.Set(true)
		a.sig.scrollAlpha.Set(a.scrollbarAlpha(c))
		a.bumpScrolled()
	}
}

// bindScrollbar attaches overlay scrollbar thumb styling to el so hold/fade
// opacity updates repaint only el (never invoking window-wide SetTheme).
func (a *App) bindScrollbar(el ui.Element) {
	a.ensureSignals()
	ui.Effect(func() {
		alpha := a.sig.scrollAlpha.Get()
		el.ScrollbarStyle(ui.ScrollbarStyle{
			Thumb:      adaptiveInk.Fg.Alpha(alpha),
			ThumbWidth: scrollThumb,
		})
	})
}

// watchScroll tracks movement on a ScrollState bound inside a retained view,
// updating scrolledAt and scheduling scrollbar fade when it moves.
func (a *App) watchScroll(key string, st *ui.ScrollState) {
	c := ui.Current()
	if a.scrollSeen == nil {
		a.scrollSeen = map[string]float32{}
	}
	if _, ok := a.scrollSeen[key]; !ok {
		a.scrollSeen[key] = ui.Untrack(st.Y)
	}
	ui.Watch(st.Y, func(y, _ float32) {
		if seen, ok := a.scrollSeen[key]; ok && seen != y {
			a.noteScrolled(c)
		}
		a.scrollSeen[key] = y
	})
}

// edgeFadeSource fades what an element draws to nothing towards its top over
// Top DIPs, and towards its bottom over Bottom, 0 for an edge that stays:
// what goes under the edge thins out over whatever is behind, a backdrop
// lit by an album or a plain ground.
const edgeFadeSource = `package main

var Top float
var Bottom float

func faded(pos vec2, color vec4) vec4 {
	k := 1.0
	if Top > 0 {
		k *= smoothstep(0, Top, pos.y)
	}
	if Bottom > 0 {
		k *= smoothstep(0, Bottom, rectSize().y-pos.y)
	}
	return color * k
}
`

var edgeFade = widgets.MustPrepareShader(edgeFadeSource + `
func ColorEffect(pos vec2, color vec4) vec4 {
	return faded(pos, color)
}
`)

// A fixed-point blend loses the wallpaper's dither behind translucent
// surfaces. Mix the premultiplied layer with the live wallpaper in float,
// after any edge fades, and quantize only the final colour.
// Transpose the noise so it is not correlated with the wallpaper's own.
var wallpaperGlass = widgets.MustCompileBackdrop(edgeFadeSource + `
func ColorEffect(pos vec2, color vec4) vec4 {
	fg := faded(pos, color)
	if fg.a <= 0 || fg.a >= 1 {
		return fg
	}
	bg := backdropAt(pos)
	if bg.a < 1 {
		return fg
	}
	return finishBackdrop(fg + bg * (1 - fg.a), pos.yx * pixelScale())
}
`)

// Use the same composite for broad glass surfaces without scroll fades.
// Leave the ordinary paint path intact for opaque themes and GPU startup.
func (a *App) glassSurface(el ui.Element) {
	c := ui.Current()
	ui.Watch(func() bool {
		return a.wallpaperCards() && !c.PreparingGPU()
	}, func(enabled, prev bool) {
		if enabled {
			el.Effect(wallpaperGlass.Effect(shader.Options{}))
		} else if prev {
			el.Effect(nil)
		}
	})
}

// wallpaperScrimSurface composites a translucent full-window scrim (such as a
// modal backdrop or drag-drop veil) against any active wallpaper theme in
// float before dithering, even when card opacity is 1.
func (a *App) wallpaperScrimSurface(el ui.Element) {
	c := ui.Current()
	ui.Watch(func() bool {
		_ = a.sig.revThemes.Get()
		_ = a.sig.revThemeDraft.Get()
		return a.hasWallpaper(c) && !c.PreparingGPU()
	}, func(enabled, prev bool) {
		if enabled {
			el.Effect(wallpaperGlass.Effect(shader.Options{}))
		} else if prev {
			el.Effect(nil)
		}
	})
}

// dialogBase wraps ui.DialogBase so every modal scrim, panel shadow, and
// dialog surface shares one canonical shell (opaque adaptiveInk.Dialog over
// wallpaper themes so sharp page content never bleeds through, float32-dithered
// scrim & shadow, and clamped viewport/safe-area margins on narrow screens).
func (a *App) dialogBase(open *ui.Signal[bool], fn func(back, panel ui.Element)) {
	ui.DialogBase(open, func(back, panel ui.Element) {
		back.Style(
			s.Background(s.RGBA(0, 0, 0, 0.45)),
			s.Dynamic(func() s.Attr {
				pad := float32(24)
				bottomExtra := float32(0)
				if a.isPhone() {
					pad = 12
					if a.mobileTabBarShown() {
						bottomExtra = mobileTabBarBottom + mobileTabBarHeight
					}
				}
				sa := a.effectiveSafeArea()
				return s.Padding(pad+sa.Top, pad+sa.Right, pad+sa.Bottom+bottomExtra, pad+sa.Left)
			}),
		)
		panel.Style(
			s.MaxWidth(s.Percent(100)),
			s.MaxHeight(s.Percent(92)),
			s.Padding(padCard),
			s.Gap(12),
			s.Radius(radiusCard),
			s.Background(adaptiveInk.Dialog),
			s.BorderWidth(1),
			s.BorderColor(adaptiveInk.Line2),
		)
		a.wallpaperScrimSurface(back)
		widgets.BindSoftShadowFor(back, panel, func() widgets.SoftShadow {
			return widgets.SoftShadow{
				OffsetY: 18,
				Blur:    48,
				Radius:  radiusCard,
				Color:   s.RGBA(0, 0, 0, 0.4),
				Ground:  s.Transparent,
			}
		})
		fn(back, panel)
	})
}

// dialogWidth sizes a modal panel to desktop DIPs on desktop/tablet viewports
// and full available width inside dialogBase's margins on phone viewports.
func (a *App) dialogWidth(desktop float32) s.Attr {
	return s.Dynamic(func() s.Attr {
		if a.isPhone() {
			return s.Width(s.Fill)
		}
		return s.Width(desktop)
	})
}

// dialogFocusRingBleed matches MyGo's default outward focus ring extent
// (FocusRingOffset=1 + FocusRingWidth=2 = 3 DIP). dialogScroll expands the
// scroll clip rect by this margin and pads content back by the same amount so
// edge-aligned controls keep their exact layout bounds without clipped rings.
const dialogFocusRingBleed = 3

// dialogScroll creates a vertical ScrollView for dialog, sheet, and popover
// bodies with 3 DIP outward clip bleed so focus rings on edge controls are
// never clipped. Inside a stretched Column, omit style.Width(style.Fill) so
// Margin(-dialogFocusRingBleed) expands symmetrically past both edges.
func dialogScroll(key any, extra ...s.Attr) ui.Element {
	attrs := make([]s.Attr, 0, len(extra)+2)
	attrs = append(attrs, s.Margin(-dialogFocusRingBleed), s.Padding(dialogFocusRingBleed))
	attrs = append(attrs, extra...)
	return withOptionalKey(ui.ScrollView(), key).Style(attrs...)
}

func (a *App) wallpaperCards() bool {
	c := ui.Current()
	_ = a.sig.revThemes.Get()
	_ = a.sig.revThemeDraft.Get()
	dark := a.isDark(c)
	th := a.activeThemeDef()
	return ThemeHasWallpaperFor(th, dark) && ThemeBackgroundCardOpacityFor(th, dark) < 1
}

var (
	edgeFadeTop    = edgeFade.Uniform("Top")
	edgeFadeBottom = edgeFade.Uniform("Bottom")
)

// scrollArea is a vertical scroll container: its children keep gutter
// clear at their trailing edge (scrollGutter for a list that runs to it, 0
// for content with room of its own), and an edge with more beyond it fades
// out (edgeFade, with EdgeFades). Size the area it returns, as by Grow.
func (a *App) scrollArea(key string, gutter float32, children func()) ui.Element {
	return a.scrollPane(key, gutter, func(scrollViewport) { children() })
}

type scrollViewport struct {
	ui.Element
	// ScrollState reports the position after presentation. A view that
	// anchors during layout can also set the edges for this first paint.
	edges func(y, maxY float32)
}

// scrollPane also gives children the scroll view itself, for anchoring
// content as it changes size before the frame is presented.
func (a *App) scrollPane(key string, gutter float32, children func(scrollViewport)) ui.Element {
	st := a.scrollState(key)
	area := ui.Box().Key(key + "-area").Style(s.MinHeight(0))
	area.Children(func() {
		sc := ui.ScrollView().Key(key).Style(s.Position(s.Absolute), s.Top(0), s.Left(0), s.Right(0), s.Bottom(0)).TrackScroll(st)
		a.bindScrollbar(sc)
		a.watchScroll(key, st)
		a.applyPendingScrollEffect(key, st)
		// The album and activity lists already sit inside one glass panel.
		cards := key != "album" && key != "activity"
		// Settings and Recognize have no radial backdrop on non-wallpaper themes, so solid
		// edge scrims avoid a full-viewport edgeFade FBO on every scroll frame.
		solid := key == "settings" || key == "recognize"
		effectEdges := a.scrollEffect(sc, st, cards, solid)
		edges := effectEdges
		if cards {
			switch key {
			case "settings":
				a.inScreen(ScreenSettings, func() { a.noteView(sc) })
			case "home", "home-body", "search", "artist":
				a.inScreen(ScreenHome, func() { a.noteView(sc) })
			default:
				a.noteView(sc)
			}
		}
		var solidEdges func(float32, float32)
		if solid {
			edges = func(y, maxY float32) {
				effectEdges(y, maxY)
				if solidEdges != nil {
					solidEdges(y, maxY)
				}
			}
		}
		sc.Children(func() {
			ui.Column().Style(s.Width(s.Fill), s.Padding(0, gutter, 0, 0)).Children(func() { children(scrollViewport{sc, edges}) })
		})
		if solid {
			solidEdges = a.solidScrollEdgeFade(key, st, func() s.Color { return adaptiveInk.Ground }, nil)
		}
	})
	return area
}

// fadeEdges fades the edges of sc, a scroll container scrolled by st, that
// have more beyond them (edgeFade, with EdgeFades).
func (a *App) fadeEdges(sc ui.Element, st *ui.ScrollState) {
	a.scrollEffect(sc, st, false, false)
}

// scrollEdgeBands returns top and bottom edge-fade heights, excluding static
// list padding so short lists and scrolled-to-end items stay crisp.
func scrollEdgeBands(y, maxY, padTop, padBottom float32) (top, bottom float32) {
	if rem := y - padTop; rem > 1 {
		top = min(scrollFade, scrollFadeRamp*rem)
	}
	if rem := maxY - y - padBottom; rem > 1 {
		bottom = min(scrollFade, scrollFadeRamp*rem)
	}
	return top, bottom
}

// scrollGlassEdgeFade combines wallpaperGlass (with edge fades on wallpaper
// themes) and zero-FBO solid edge scrims (on solid themes) for side rail lists.
func (a *App) scrollGlassEdgeFade(key string, sc ui.Element, st *ui.ScrollState, padTop, padBottom float32) {
	a.scrollEffectInset(sc, st, true, true, padTop, padBottom)
	a.solidScrollEdgeFadeInset(key, st, func() s.Color { return adaptiveInk.Ground }, nil, padTop, padBottom)
}

// fadeEdgesSolid uses lightweight top/bottom gradient scrims over an opaque
// solid theme ground so scroll lists never fall back to a full-viewport WebGL2
// edgeFade FBO during album flights. opacity modulates the scrims via
// LiveOpacity without remounting them or toggling effects at flight boundaries.
func (a *App) fadeEdgesSolid(key string, sc ui.Element, st *ui.ScrollState, ground func() s.Color, opacity func() float32) {
	a.scrollEffect(sc, st, false, true)
	a.solidScrollEdgeFade(key, st, ground, opacity)
}

// detailEdgeFadeOpacity fades solid-theme scroll edge scrims smoothly in step
// with the album lower panel's ground transition so scrims stay offscreen-FBO
// free during flights while never drawing an opaque band over the under-screen.
func (a *App) detailEdgeFadeOpacity() float32 {
	a.ensureSignals()
	_ = a.sig.fly.Get()
	f := &a.fly
	if !f.moving || f.growing() {
		return 1
	}
	return f.groundShown(false) * smoothstep(0.5, 1, f.light())
}

// solidScrollEdgeFade paints the edge scrims from a single persistent
// pass-through leaf without remounting nodes, re-running layout, or
// reallocating gradient stops during scrolling. opacity modulates the leaf via
// LiveOpacity (zero offscreen FBO because the overlay has no children). The
// returned callback lets a layout-anchored view (such as a Settings deep link)
// prime the edge ramps before first paint.
func (a *App) solidScrollEdgeFade(key string, st *ui.ScrollState, ground func() s.Color, opacity func() float32) func(float32, float32) {
	return a.solidScrollEdgeFadeInset(key, st, ground, opacity, 0, 0)
}

func (a *App) solidScrollEdgeFadeInset(key string, st *ui.ScrollState, ground func() s.Color, opacity func() float32, padTop, padBottom float32) func(float32, float32) {
	c := ui.Current()
	var (
		show         bool
		top          float32
		bottom       float32
		bg           s.Color
		lastResolved s.Color
		lastThemeRev uint64
		lastDraftRev uint64
		lastDark     bool
		hasGrad      bool
		topGrad      ui.LinearGradient
		botGrad      ui.LinearGradient
	)
	overlay := ui.Box().PassThrough(true).Style(
		s.Position(s.Absolute), s.Top(0), s.Left(0), s.Right(0), s.Bottom(0),
	)
	if opacity != nil {
		overlay.Style(ui.LiveOpacity(opacity))
	}
	overlay.Draw(func(p *ui.Painter, r ui.Rect) {
		if !show || (top <= 0 && bottom <= 0) {
			return
		}
		if top > 0 {
			p.FillGradient(ui.Rect{X: r.X, Y: r.Y, W: r.W, H: top}, topGrad, 0)
		}
		if bottom > 0 {
			p.FillGradient(ui.Rect{X: r.X, Y: r.Y + r.H - bottom, W: r.W, H: bottom}, botGrad, 0)
		}
	})
	update := func(y, maxY float32, canShow bool, nextBG s.Color, themeRev, draftRev uint64, dark bool) {
		var nextTop, nextBottom float32
		if canShow && a.sig.edgeFades.Peek() {
			nextTop, nextBottom = scrollEdgeBands(y, maxY, padTop, padBottom)
		}
		bgChanged := canShow && (!hasGrad || nextBG != bg)
		if bgChanged {
			bg = nextBG
			topGrad = scrollFadeGradient(bg, true)
			botGrad = scrollFadeGradient(bg, false)
			hasGrad = true
		}
		resolved := nextBG
		if canShow {
			if th := c.Theme(); th != nil {
				resolved = th.Resolve(nextBG)
			}
		}
		themeChanged := canShow && (themeRev != lastThemeRev || draftRev != lastDraftRev || dark != lastDark || resolved != lastResolved)
		if canShow == show && nextTop == top && nextBottom == bottom && !bgChanged && !themeChanged {
			return
		}
		show, top, bottom = canShow, nextTop, nextBottom
		if canShow {
			lastThemeRev, lastDraftRev, lastDark, lastResolved = themeRev, draftRev, dark, resolved
		}
		overlay.Repaint()
	}
	ui.Effect(func() {
		themeRev := a.sig.revThemes.Get()
		draftRev := a.sig.revThemeDraft.Get()
		dark := a.isDark(c)
		canShow := !ThemeHasWallpaperFor(a.activeThemeDef(), dark) && a.sig.edgeFades.Get()
		var nextBG s.Color
		if canShow {
			nextBG = ground()
		}
		if canShow {
			update(st.Y(), st.MaxY(), true, nextBG, themeRev, draftRev, dark)
		} else {
			update(0, 0, false, nextBG, themeRev, draftRev, dark)
		}
	})
	return func(y, maxY float32) {
		dark := ui.Untrack(func() bool { return a.isDark(c) })
		canShow := !ThemeHasWallpaperFor(a.activeThemeDef(), dark) && a.sig.edgeFades.Peek()
		var nextBG s.Color
		if canShow {
			nextBG = ui.Untrack(ground)
		}
		update(y, maxY, canShow, nextBG, a.sig.revThemes.Peek(), a.sig.revThemeDraft.Peek(), dark)
	}
}

func scrollFadeGradient(bg s.Color, top bool) ui.LinearGradient {
	stops := make([]ui.GradientStop, 0, 9)
	for i := 0; i <= 8; i++ {
		t := float32(i) / 8
		k := t * t * (3 - 2*t)
		if top {
			k = 1 - k
		}
		stops = append(stops, ui.GradientStop{At: t, Color: bg.Alpha(k)})
	}
	return ui.LinearGradient{Angle: 180, Stops: stops}
}

func (a *App) scrollEffect(sc ui.Element, st *ui.ScrollState, cards, solid bool) func(float32, float32) {
	return a.scrollEffectInset(sc, st, cards, solid, 0, 0)
}

func (a *App) scrollEffectInset(sc ui.Element, st *ui.ScrollState, cards, solid bool, padTop, padBottom float32) func(float32, float32) {
	c := ui.Current()
	var lastHeight float32
	var glass func() bool
	if cards {
		glass = ui.NewMemo(a.wallpaperCards).Get
	}
	// On js/wasm, avoid nesting a full-viewport edgeFade FBO inside a fading
	// screen's LiveOpacity group layer during album/artist flights (including
	// wallpaper themes where solid-capable lists fall back to edgeFade).
	var wasmFlying func() bool
	if runtime.GOOS == "js" {
		wasmFlying = ui.NewMemo(func() bool {
			_ = a.sig.fly.Get()
			return a.fly.moving || a.artistFly.moving
		}).Get
	}
	var active *shader.Shader
	var values *shader.Values
	var topUniform, bottomUniform shader.Uniform
	var lastTop, lastBottom float32
	paint := func(y, maxY float32) {
		dark := ui.Untrack(func() bool { return a.isDark(c) })
		solidNow := solid && !ThemeHasWallpaperFor(a.activeThemeDef(), dark)
		skipEdgeFade := solidNow || (wasmFlying != nil && wasmFlying())
		var fx *shader.Shader
		var top, bottom float32
		if a.sig.edgeFades.Peek() {
			top, bottom = scrollEdgeBands(y, maxY, padTop, padBottom)
		}
		if glass != nil && glass() && !c.PreparingGPU() {
			fx = wallpaperGlass
		} else if !c.PreparingGPU() && (top > 0 || bottom > 0) && !skipEdgeFade {
			fx = edgeFade
		}
		// Ordinary fades keep child paint reuse. Only translucent wallpaper
		// cards need the full floating-point backdrop composite.
		var h float32
		if fx == nil && (top > 0 || bottom > 0) {
			h = sc.Size().Get().Height
			if h <= 0 {
				h = sc.LayoutBounds().H
			}
		}
		if fx == active && top == lastTop && bottom == lastBottom && h == lastHeight {
			return
		}
		lastTop, lastBottom, lastHeight = top, bottom, h
		if fx == nil {
			if active != nil {
				active, values = nil, nil
				sc.Effect(nil)
			}
			return
		}
		switched := fx != active
		if switched {
			active = fx
			values = fx.NewValues()
			topUniform, bottomUniform = fx.Uniform("Top"), fx.Uniform("Bottom")
		}
		values.Float(topUniform, top).Float(bottomUniform, bottom)
		if switched {
			sc.Effect(fx.Effect(shader.Options{Values: values}))
		} else {
			sc.Repaint()
		}
	}
	ui.Effect(func() {
		if solid {
			_ = a.sig.revThemes.Get()
			_ = a.sig.revThemeDraft.Get()
		}
		if wasmFlying != nil {
			_ = wasmFlying()
		}
		if a.sig.edgeFades.Get() {
			paint(st.Y(), st.MaxY())
		} else {
			paint(0, 0)
		}
	})
	return paint
}

// scrollEdgeMask samples the same smoothstep as faded in edgeFadeSource.
// Only the first and last few DIPs fall outside the fully opaque span.
func scrollEdgeMask(height, top, bottom float32) ui.Mask {
	var stops []ui.GradientStop
	add := func(at, t float32) {
		stops = append(stops, ui.GradientStop{At: at, Color: s.RGBA(255, 255, 255, t*t*(3-2*t))})
	}
	span := max(height, top+bottom)
	const steps = 8
	for i := 0; top > 0 && i <= steps; i++ {
		t := float32(i) / steps
		add(t*top/span, t)
	}
	for i := steps; bottom > 0 && i >= 0; i-- {
		t := float32(i) / steps
		add(1-t*bottom/span, t)
	}
	return ui.Mask{Image: ui.LinearGradient{Angle: 180, Stops: stops}}
}

// noteView notes sc, a scroll container of a screen the album page flies
// from or to, for flightClip: the page's own containers are not noted.
func (a *App) noteView(sc ui.Element) {
	f := &a.fly
	f.viewEls = append(f.viewEls, screenEl{el: sc, screen: f.mountScreen, hasScreen: f.hasMountScreen})
	ui.OnCleanup(func() {
		for i, se := range f.viewEls {
			if se.el == sc {
				f.viewEls = append(f.viewEls[:i], f.viewEls[i+1:]...)
				break
			}
		}
	})
}

// scrollbarAlpha computes the current scrollbar thumb alpha for the overlay
// fade state so theme switches preserve resting overlay scrollbar visibility.
func (a *App) scrollbarAlpha(c *ui.Context) float32 {
	if a.ScrollbarsAlways {
		return 0.34
	}
	if a.scrolledAt.IsZero() {
		return 0
	}
	since := c.Now().Sub(a.scrolledAt)
	switch {
	case since < scrollHold:
		return 0.34
	case since < scrollHold+scrollFadeOut:
		return 0.34 * (1 - float32(since-scrollHold)/float32(scrollFadeOut))
	default:
		return 0
	}
}

// scrollbars installs a watch that updates sig.scrollAlpha as scroll
// containers move and fade out after scrollHold, repainting only scroll
// containers via Element.ScrollbarStyle instead of calling SetTheme.
func (a *App) scrollbars() {
	a.ensureSignals()
	c := ui.Current()
	var cancel func()
	ui.OnCleanup(func() {
		if cancel != nil {
			cancel()
			cancel = nil
		}
	})
	var onTimer func()
	onTimer = func() {
		cancel = nil
		if a.scrolledAt.IsZero() {
			a.sig.scrolling.Set(false)
			a.bumpScrolled()
			return
		}
		since := c.Now().Sub(a.scrolledAt)
		if since < scrollHold {
			cancel = c.After(scrollHold-since, onTimer)
			return
		}
		a.sig.scrolling.Set(false)
		a.bumpScrolled()
	}
	// Sleep through the hold, then let the display pace the fade. A
	// 16 ms timer skips every other refresh on high-rate displays.
	fade := ui.OnFrame(func(ui.Frame) bool {
		alpha := a.scrollbarAlpha(c)
		a.sig.scrollAlpha.Set(alpha)
		return alpha > 0 && !a.ScrollbarsAlways && !a.sig.scrolling.Peek()
	})
	fade.Stop()
	ui.Watch(a.sig.scrolled.Get, func(_, _ uint64) {
		fade.Stop()
		if cancel != nil {
			cancel()
			cancel = nil
		}
		if !a.scrolledAt.IsZero() {
			since := c.Now().Sub(a.scrolledAt)
			switch {
			case since < scrollHold:
				cancel = c.After(scrollHold-since, onTimer)
			case !a.ScrollbarsAlways && since < scrollHold+scrollFadeOut:
				fade.Start()
			case a.sig.scrolling.Peek():
				cancel = c.After(0, onTimer)
			}
		}
		a.sig.scrollAlpha.Set(a.scrollbarAlpha(c))
	})
}

// scrolling reports whether a list moved within scrollHold, or whether the
// album page moves in or out.
func (a *App) scrolling() bool {
	if a.sig.ready {
		if a.sig.scrolling.Get() {
			return true
		}
		_ = a.sig.fly.Get()
		return a.fly.moving
	}
	c := a.uiCtx()
	if a.fly.moving {
		return true
	}
	since := c.Now().Sub(a.scrolledAt)
	return !a.scrolledAt.IsZero() && since < scrollHold
}

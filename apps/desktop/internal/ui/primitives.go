package ui

import (
	"sync"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

var (
	popupCloseMu    sync.Mutex
	popupCloseDepth = map[*ui.Context]int{}
)

func markPopupClosing(c *ui.Context) {
	if c == nil {
		return
	}
	popupCloseMu.Lock()
	popupCloseDepth[c]++
	popupCloseMu.Unlock()
}

func unmarkPopupClosing(c *ui.Context) {
	if c == nil {
		return
	}
	popupCloseMu.Lock()
	if n := popupCloseDepth[c]; n <= 1 {
		delete(popupCloseDepth, c)
	} else {
		popupCloseDepth[c] = n - 1
	}
	popupCloseMu.Unlock()
}

func isPopupClosing(c *ui.Context) bool {
	if c == nil {
		return false
	}
	popupCloseMu.Lock()
	n := popupCloseDepth[c]
	popupCloseMu.Unlock()
	return n > 0
}

// Canonical Desktop UI Primitives Catalog
// =======================================
// Reuse existing primitives before writing raw ui.Row / ui.Column / ui.Box
// styling with Background + Radius + Padding or numeric Radius(...) literals
// (enforced statically by tools/repocheck/desktop_test.go):
//
//   Cards & Settings Surfaces:
//     card()                              parts.go              radiusCard (24), adaptiveInk.Raise, padCard (16)
//     settingsCard()                      settings_controls.go  radiusTile (16), adaptiveInk.Raise
//     settingsGroupCard(key)              settings_controls.go  settingsCard + Padding(4, padCard)
//     settingsGroup(key, rows)            settings_controls.go  settingsGroupCard + hairline settingsRows
//     settingsNoticeCard(key, ...)        primitives.go         settingsCard-matched section notice card
//     settingsNoticeRow(key, body, ...)   primitives.go         settingsCard-matched single-row section notice
//
//   Inline Banners, Inset Wells & Input/Editor Boxes (inside cards, forms, dialogs, wizards):
//     inlineBanner(key, tone, ...)        primitives.go         horizontal radiusControl (8) tinted/surface banner
//     inlineBannerColumn(key, tone, ...)  primitives.go         vertical radiusControl (8) callout/advice panel
//     insetRow(key, ...)                  primitives.go         horizontal radiusControl (8) inset option/summary row
//     insetWell(key, ...)                 primitives.go         vertical radiusControl (8) recessed well
//     editorBox(key, ...)                 primitives.go         bordered radiusControl (8) Raise2 multiline editor box
//     inputRowBox(key, ...)               primitives.go         bordered radiusControl (8) Raise2 single-line input box
//     bindInputFocusFrame(frame, in, ...) primitives.go         outward focus ring, frame-bounded hit slop, and full-frame scroll reveal for framed inputs
//     fieldBox / fieldBoxUnit / fieldBoxSecret  settings.go     standard text/unit/secret input fields
//
//   Icon Tiles, Controls, Pills & Overlays:
//     iconWell(size, bg, ...)             primitives.go         rounded-square icon tile using theme radius tokens
//     iconWellFn(size, bgFn, ...)         primitives.go         reactive-color variant of iconWell
//     button / buttonOff / buttonRoom / buttonRooms  parts.go
//     pill / tag / regionTag              parts.go
//     a.dialogBase(openSig, build)        scroll.go             canonical modal shell (opaque adaptiveInk.Dialog + float scrim/shadow; never ui.Dialog directly)
//     a.dialogWidth(desktop)              scroll.go             responsive modal width (Fill on phone, fixed DIP on desktop)
//     popoverPanelFrame(radius)           primitives.go         canonical opaque floating dropdown/menu surface (adaptiveInk.Popover + Line2 + shadow)
//     dialogScroll(key, extra...)         scroll.go             dialog/sheet/popover ScrollView with 3 DIP outward focus-ring bleed (never bare ui.ScrollView)
//     a.glassSurface(el)                  theme.go              wallpaper translucent surface treatment
//     a.revealMotion / a.settingsReveal   settings_controls.go  in-flow smooth reveal/collapse motion
//
//   Corner Radius Tokens (theme.go — never hardcode numeric radii in business views):
//     radiusCard (24) > radiusTile/radiusWell/radiusCover (16) > radiusMenu (12)
//     > radiusControl (8) > radiusInner (4) ; radiusFull (999) for pills/circles.

// bannerTone selects the semantic surface tint for inlineBanner and inlineBannerColumn.
type bannerTone int

const (
	bannerNeutral bannerTone = iota
	bannerAccent
	bannerWarn
	bannerOK
	bannerBad
	bannerSurface
)

func bannerToneSurface(tone bannerTone) (bg, border style.Color) {
	switch tone {
	case bannerAccent:
		return adaptiveInk.AccentSoft, style.Color{}
	case bannerWarn:
		return adaptiveInk.WarnSoft, style.Color{}
	case bannerOK:
		return adaptiveInk.OKSoft, style.Color{}
	case bannerBad:
		return adaptiveInk.BadSoft, style.Color{}
	case bannerSurface:
		return adaptiveInk.Raise, adaptiveInk.Line
	default:
		return adaptiveInk.Wash, style.Color{}
	}
}

func withOptionalKey(el ui.Element, key any) ui.Element {
	if key != nil && key != "" {
		return el.Key(key)
	}
	return el
}

// settingsNoticeCard creates a top-level Settings section notice card sharing
// settingsGroupCard()'s exact radius (radiusTile), surface (adaptiveInk.Raise),
// and horizontal content inset (padCard) so it aligns seamlessly with adjacent
// settingsGroupCard blocks.
func settingsNoticeCard(key any, extra ...style.Attr) ui.Element {
	el := withOptionalKey(settingsCard(), key).Style(style.Padding(4, padCard), style.Gap(0))
	if len(extra) > 0 {
		el.Style(extra...)
	}
	return el
}

// settingsNoticeRow renders a single-row top-level Settings section notice
// inside settingsNoticeCard so radius, surface, padding, and row height always
// match neighboring settingsGroupCard sections.
func settingsNoticeRow(key any, body func(), extra ...style.Attr) ui.Element {
	return settingsNoticeCard(key, extra...).Children(func() {
		ui.Row().Style(
			style.Width(style.Fill), style.Padding(8, 0), style.MinHeight(settingsRowHeight),
			style.Gap(12), style.Align(style.Center), style.AlignContent(style.Center), style.Wrap(true),
		).Children(body)
	})
}

// inlineBanner creates a horizontal tinted or surface notice bar (radiusControl)
// meant to sit inside cards, settings groups, modals, or wizard steps.
func inlineBanner(key any, tone bannerTone, extra ...style.Attr) ui.Element {
	bg, border := bannerToneSurface(tone)
	attrs := make([]style.Attr, 0, 8+len(extra))
	attrs = append(attrs,
		style.Width(style.Fill),
		style.Radius(radiusControl),
		style.Background(bg),
		style.Padding(8, 12),
		style.Gap(10),
		style.Align(style.Center),
	)
	if border.IsSet() {
		attrs = append(attrs, style.BorderWidth(1), style.BorderColor(border))
	}
	attrs = append(attrs, extra...)
	return withOptionalKey(ui.Row(), key).Style(attrs...)
}

// inlineBannerColumn creates a vertical tinted or surface callout panel
// (radiusControl) for multi-line explanations or action panels inside a view.
func inlineBannerColumn(key any, tone bannerTone, extra ...style.Attr) ui.Element {
	bg, border := bannerToneSurface(tone)
	attrs := make([]style.Attr, 0, 7+len(extra))
	attrs = append(attrs,
		style.Width(style.Fill),
		style.Radius(radiusControl),
		style.Background(bg),
		style.Padding(10, 12),
		style.Gap(6),
	)
	if border.IsSet() {
		attrs = append(attrs, style.BorderWidth(1), style.BorderColor(border))
	}
	attrs = append(attrs, extra...)
	return withOptionalKey(ui.Column(), key).Style(attrs...)
}

// insetRow creates a subtle recessed horizontal row (radiusControl) inside a
// card or dialog, such as an auxiliary option toggle or summary strip.
func insetRow(key any, extra ...style.Attr) ui.Element {
	attrs := make([]style.Attr, 0, 5+len(extra))
	attrs = append(attrs,
		style.Radius(radiusControl),
		style.Background(adaptiveInk.Wash),
		style.Padding(8, 10),
		style.Gap(10),
		style.Align(style.Center),
	)
	attrs = append(attrs, extra...)
	return withOptionalKey(ui.Row(), key).Style(attrs...)
}

// insetWell creates a subtle recessed vertical container (radiusControl) inside
// a card or dialog.
func insetWell(key any, extra ...style.Attr) ui.Element {
	attrs := make([]style.Attr, 0, 4+len(extra))
	attrs = append(attrs,
		style.Radius(radiusControl),
		style.Background(adaptiveInk.Wash),
		style.Padding(8, 10),
		style.Gap(6),
	)
	attrs = append(attrs, extra...)
	return withOptionalKey(ui.Column(), key).Style(attrs...)
}

// wallpaperTopEdgeFeather paints a borderless, pill-free top-edge linear
// gradient across the main canvas strip whenever an extreme low-contrast
// wallpaper would drop native top-right window controls (—, □, ×) below 4.5:1
// contrast. It renders nothing on solid themes or already-legible wallpapers
// (including Light Album Glass).
func (a *App) wallpaperTopEdgeFeather(sideWidth func() float32) {
	c := ui.Current()
	bar := c.TitleBar()
	specMemo := ui.NewMemo(func() wallpaperTopFeatherSpec {
		if a.isPhone() || a.playerExpanded() || bar.Get().Right <= 0 {
			return wallpaperTopFeatherSpec{}
		}
		return a.wallpaperTopEdgeFeatherSpec(c)
	})
	ui.Show(func() bool { return specMemo.Get().active }, func() {
		el := ui.Box().Key("wallpaper-top-feather").PassThrough(true).Style(
			style.Position(style.Absolute),
			style.Top(0),
			style.Left(func() style.Length {
				if sideWidth == nil || a.sig.screen.Get() == ScreenSetup {
					return style.Px(0)
				}
				return style.Px(sideWidth())
			}),
			style.Right(0),
			style.Height(func() style.Length {
				return style.Px(max(float32(64), bar.Get().Height+16))
			}),
		)
		el.Draw(func(p *ui.Painter, r ui.Rect) {
			sp := specMemo.Peek()
			if !sp.active || sp.peakAlpha <= 0 || r.W <= 0 || r.H <= 0 {
				return
			}
			peak := sp.peakAlpha
			p.FillGradient(r, ui.LinearGradient{
				Angle: 180,
				Stops: []ui.GradientStop{
					{At: 0.00, Color: sp.tint.Alpha(peak)},
					{At: 0.24, Color: sp.tint.Alpha(peak * 0.94)},
					{At: 0.42, Color: sp.tint.Alpha(peak * 0.85)},
					{At: 0.60, Color: sp.tint.Alpha(peak * 0.54)},
					{At: 0.78, Color: sp.tint.Alpha(peak * 0.20)},
					{At: 0.90, Color: sp.tint.Alpha(peak * 0.05)},
					{At: 1.00, Color: sp.tint.Alpha(0)},
				},
			}, 0)
		})
		ui.Effect(func() {
			_ = specMemo.Get()
			el.Repaint()
		})
	})
}

// editorBox creates a bordered multiline editor container (radiusControl,
// adaptiveInk.Raise2, adaptiveInk.Line2).
func editorBox(key any, extra ...style.Attr) ui.Element {
	attrs := make([]style.Attr, 0, 5+len(extra))
	attrs = append(attrs,
		style.Radius(radiusControl),
		style.Background(adaptiveInk.Raise2),
		style.BorderWidth(1),
		style.BorderColor(adaptiveInk.Line2),
		style.Padding(8, 10),
	)
	attrs = append(attrs, extra...)
	return withOptionalKey(ui.Column(), key).Style(attrs...)
}

// inputRowBox creates a bordered single-line input wrapper row (radiusControl,
// adaptiveInk.Raise2, adaptiveInk.Line2).
func inputRowBox(key any, extra ...style.Attr) ui.Element {
	attrs := make([]style.Attr, 0, 5+len(extra))
	attrs = append(attrs,
		style.Radius(radiusControl),
		style.Background(adaptiveInk.Raise2),
		style.BorderWidth(1),
		style.BorderColor(adaptiveInk.Line2),
		style.Align(style.Center),
	)
	attrs = append(attrs, extra...)
	return withOptionalKey(ui.Row(), key).Style(attrs...)
}

// inputFrameBorderHitSlop covers the 1px outer border of full-height
// single-line boxes without bleeding into sibling controls; editorFrameHitSlop
// covers editorBox's 8–10 DIP padding plus 1px border.
const (
	inputFrameBorderHitSlop = 1
	editorFrameHitSlop      = 11
)

func focusRingReach(c *ui.Context) float32 {
	if c == nil {
		return dialogFocusRingBleed
	}
	th := ui.Untrack(c.Theme)
	if th == nil {
		return dialogFocusRingBleed
	}
	w := th.FocusRingWidth
	if w <= 0 {
		w = 2
	}
	return max(th.FocusRingOffset+w, 0)
}

// revealFocusFrame scrolls ancestor scroll containers around frame so its
// full border box plus outward focus ring remain unclipped.
func revealFocusFrame(c *ui.Context, frame ui.Element) {
	if !frame.Valid() {
		return
	}
	lay := frame.LayoutBounds()
	if lay.W <= 0 || lay.H <= 0 {
		frame.ScrollIntoView(ui.ScrollIntoViewOptions{})
		return
	}
	shown := frame.Bounds()
	if shown.W <= 0 || shown.H <= 0 {
		shown = lay
	}
	reach := focusRingReach(c)
	if k := shown.H / lay.H; k > 0 {
		reach *= k
	}
	frame.Reveal(ui.Rect{
		X: shown.X - lay.X - reach,
		Y: shown.Y - lay.Y - reach,
		W: shown.W + 2*reach,
		H: shown.H + 2*reach,
	})
}

func focusInputFrame(c *ui.Context, frame ui.Element, in *ui.TextInputElement) {
	if in == nil {
		return
	}
	in.Focus()
	if in.Focused() {
		revealFocusFrame(c, frame)
	}
}

// bindInputFocusFrame pairs a bordered frame with its inner text input
// (FocusRing(false)): paints frame's outward focus ring when show() is true,
// clamps optional HitSlop to frame.LayoutBounds(), and reveals frame+ring on
// keyboard focus moves or primary pointer release (keeping drags/pans steady).
func bindInputFocusFrame(frame, input ui.Element, radius, hitSlop float32, show func() bool) {
	c := ui.Current()
	if hitSlop > 0 {
		input.Style(style.HitSlop(hitSlop))
		input.HitTest(func(x, y float32, r ui.Rect) bool {
			pt := ui.Point{X: x, Y: y}
			return r.Contains(pt) || (frame.Valid() && frame.LayoutBounds().Contains(pt))
		})
	}

	var on, pointerDown, revealOnUp bool
	frame.ObserveInput(func(ev ui.InputEvent) {
		switch ev.Kind {
		case ui.InputPointerDown:
			if ev.Button == 0 {
				pointerDown = true
			}
		case ui.InputPointerUp:
			if ev.Button == 0 || ev.Canceled {
				pointerDown = false
			}
		}
	})
	frame.OnPressInside(func() { pointerDown = false })
	input.OnPointer(func(ev ui.PointerEvent) {
		switch ev.Kind {
		case ui.PointerPress:
			if ev.Button == 0 {
				revealOnUp = true
			}
		case ui.PointerRelease:
			if ev.Button == 0 && revealOnUp {
				revealOnUp = false
				if ui.Untrack(show) {
					revealFocusFrame(c, frame)
				}
			}
		case ui.PointerCancel:
			revealOnUp = false
		}
	})
	ui.Effect(func() {
		next := show()
		becameOn := next && !on
		if next != on {
			on = next
			frame.Repaint()
		}
		if !becameOn {
			return
		}
		if pointerDown {
			revealOnUp = true
			return
		}
		if isPopupClosing(c) {
			return
		}
		revealFocusFrame(c, frame)
	})
	frame.DrawOver(func(p *ui.Painter, r ui.Rect) {
		if on {
			p.FocusRing(r, radius)
		}
	})
}

// afterNextFrame runs fn once after the next laid-out frame. Unlike raw
// ui.AfterFrame (which repeats on every subsequent frame until cleanup), it
// never re-fires or steals focus after its single execution.
func afterNextFrame(fn func()) {
	done := false
	ui.AfterFrame(func() {
		if done {
			return
		}
		done = true
		fn()
	})
}

// popoverPanelFrame applies the canonical opaque floating surface, hairline
// border, and elevation shadow shared by dropdown and menu popups over any
// theme, blocking sharp underlying page content in translucent wallpaper themes.
func popoverPanelFrame(radius float32) style.Attr {
	return style.Of(
		style.Radius(radius),
		style.Background(adaptiveInk.Popover),
		style.BorderWidth(1),
		style.BorderColor(adaptiveInk.Line2),
		style.Shadow(style.BoxShadow{X: 0, Y: 8, Blur: 24, Spread: 0, Color: style.RGBA(0, 0, 0, 0.3)}),
	)
}

// iconWellRadius maps a square icon tile size to the nearest theme radius token
// so icon wells never scatter ad-hoc numeric radii across views.
func iconWellRadius(size float32) float32 {
	switch {
	case size >= 52:
		return radiusCover
	case size >= 40:
		return radiusMenu
	case size >= 28:
		return radiusControl
	default:
		return radiusInner
	}
}

// iconWell creates a centered rounded-square icon tile using theme radius tokens.
func iconWell(size float32, bg style.Color, extra ...style.Attr) ui.Element {
	attrs := make([]style.Attr, 0, 7+len(extra))
	attrs = append(attrs,
		style.Width(size),
		style.Height(size),
		style.Radius(iconWellRadius(size)),
		style.NoShrink(true),
		style.Background(bg),
		style.Align(style.Center),
		style.Justify(style.Center),
	)
	attrs = append(attrs, extra...)
	return ui.Box().Style(attrs...)
}

// iconWellFn is iconWell with a reactive background color callback.
func iconWellFn(size float32, bg func() style.Color, extra ...style.Attr) ui.Element {
	attrs := make([]style.Attr, 0, 7+len(extra))
	attrs = append(attrs,
		style.Width(size),
		style.Height(size),
		style.Radius(iconWellRadius(size)),
		style.NoShrink(true),
		style.Background(bg),
		style.Align(style.Center),
		style.Justify(style.Center),
	)
	attrs = append(attrs, extra...)
	return ui.Box().Style(attrs...)
}

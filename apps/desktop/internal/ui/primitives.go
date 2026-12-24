package ui

import (
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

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

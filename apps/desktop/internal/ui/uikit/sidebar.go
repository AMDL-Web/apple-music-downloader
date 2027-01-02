package uikit

import (
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	uitheme "amdl/apps/desktop/internal/ui/theme"
)

// ToggleRight is where the sidebar button ends, from the window's left:
// beside the traffic lights, or in from the edge where there are none.
func ToggleRight(bar ui.TitleBar) float32 {
	return ToggleLeft(bar) + ToggleSize
}

func ToggleLeft(bar ui.TitleBar) float32 {
	if bar.Left > 0 {
		return bar.Left + 4
	}
	return 12
}

// ToggleSize is the sidebar button's side.
const ToggleSize = 28

// ConnTone is how the connection stands.
type ConnTone int

// ServerStatus is what the sidebar's connection card shows: where
// downloads run, whether that place answers, and whether an account must
// log in again; the rest of the accounts' state is left to Settings.
type ServerStatus struct {
	Icon       *ui.SVG
	Host, Word string
	Tone       ConnTone
	Fg, Soft   style.Color
}

func HostOf(u string) string {
	u = strings.TrimSpace(u)
	if i := strings.Index(u, "://"); i >= 0 {
		u = u[i+3:]
	}
	return strings.TrimSuffix(u, "/")
}

// NowHeight is the height of the card of the job downloading now, and
// NowGap the room between it and the connection card under it: its slot
// opens and closes over both, upward into the empty room under the
// sections, so neither the sections nor the connection card move.
const NowHeight, NowGap = 56, 8

// Keep the primary rows short enough for the mini player and footer in
// a 560 DIP window. Both sidebars use the same icon and label insets.
const (
	NavRailPadX     = 10
	NavItemPadX     = 10
	NavItemGap      = 9
	NavListGap      = 2
	NavIconSize     = 15
	NavRowHeight    = 28
	SubNavRowHeight = 30
)

type NavRowPalette struct {
	SelectedBg, HoverBg, PressedBg style.Color
	ActiveIcon, ActiveText, Idle   style.Color
}

func DefaultNavRowPalette() NavRowPalette {
	ink := &uitheme.AdaptiveInk
	return NavRowPalette{
		SelectedBg: ink.Track, HoverBg: ink.Wash, PressedBg: ink.TrackPressed,
		ActiveIcon: ink.Accent, ActiveText: ink.Fg, Idle: ink.Muted,
	}
}

// NavRow gives both sidebar levels the same selection and hover states.
// Settings can supply higher-contrast colors when drawn over a wallpaper.
func NavRow(key, title string, icon *ui.SVG, height float32, selected func() bool, palette func() NavRowPalette, trailing func()) ui.Element {
	item := ui.ButtonBase().Key(key).Label(title).Style(
		style.Height(height), style.Padding(0, NavItemPadX), style.Gap(NavItemGap),
		style.Radius(uitheme.RadiusControl), style.Align(style.Center), style.Justify(style.Start),
		StPointerCursor,
		style.Dynamic(func() style.Attr {
			p := palette()
			pressed := style.Pressed(style.Background(p.PressedBg))
			if selected() {
				return style.Of(style.Background(p.SelectedBg), pressed)
			}
			return style.Of(style.Hover(style.Background(p.HoverBg)), pressed)
		}),
	)
	item.Children(func() {
		ui.Icon(icon).Style(style.FontSize(NavIconSize), style.NoShrink(true), style.TextColor(func() style.Color {
			p := palette()
			return Pick(selected(), p.ActiveIcon, p.Idle)
		}))
		ui.Text(title).Style(
			style.FontSize(13), style.FontWeight(func() style.Weight { return Pick[style.Weight](selected(), 600, 500) }),
			style.TextColor(func() style.Color {
				p := palette()
				return Pick(selected(), p.ActiveText, p.Idle)
			}),
			style.Grow(1), style.Shrink(1), style.MinWidth(0), style.SingleLine(true), style.Ellipsis("…"),
		)
		trailing()
	})
	return item
}

// PaintSideFill paints a sidebar row or card's resting, hover, and pressed
// fills in a Draw callback so pointer movement across sidebar items takes
// MyGo's paint-only fast path without rebuilding the whole view.
func PaintSideFill(b ui.Element, rest, hover style.Color) {
	paintHoverBg(b, rest, hover, uitheme.AdaptiveInk.TrackPressed, uitheme.RadiusControl)
}

// PaintSideGhost paints a lightweight borderless sidebar entry that stays
// transparent at rest and reveals a soft neutral fill on hover and press.
func PaintSideGhost(b ui.Element, radius float32) {
	paintHoverBg(b, style.Color{}, uitheme.AdaptiveInk.Wash, uitheme.AdaptiveInk.TrackPressed, radius)
}

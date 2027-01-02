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

// Shared desktop navigation rail metrics. Primary sidebar items stay at 28 DIP
// so the worst-case 560 DIP compact stack (nav + mini-player + footer cards)
// never shrinks or overflows; Settings sub-navigation uses 30 DIP rows on the
// same 10 DIP rail/item inset, 15 DIP bare icon, and 9 DIP icon-to-label gap
// so both rails share one vertical axis and full-capsule silhouette.
const (
	NavRailPadX     float32 = 10
	NavItemPadX     float32 = 10
	NavItemGap      float32 = 9
	NavListGap      float32 = 2
	NavIconSize     float32 = 15
	NavLabelSize    float32 = 13
	NavRowHeight    float32 = 28
	SubNavRowHeight float32 = 30
)

// NavRowPalette defines the unified visual semantics shared by the primary
// sidebar and the Settings sub-navigation rail: a full-capsule light neutral
// selection fill, theme-accent active icon, semibold primary active label,
// and calm muted idle items.
type NavRowPalette struct {
	SelectedBg style.Color
	HoverBg    style.Color
	PressedBg  style.Color
	ActiveIcon style.Color
	ActiveText style.Color
	IdleIcon   style.Color
	IdleText   style.Color
}

// DefaultNavRowPalette returns the standard two-level navigation palette.
func DefaultNavRowPalette() NavRowPalette {
	return NavRowPalette{
		SelectedBg: uitheme.AdaptiveInk.Track,
		HoverBg:    uitheme.AdaptiveInk.Wash,
		PressedBg:  uitheme.AdaptiveInk.TrackPressed,
		ActiveIcon: uitheme.AdaptiveInk.Accent,
		ActiveText: uitheme.AdaptiveInk.Fg,
		IdleIcon:   uitheme.AdaptiveInk.Muted,
		IdleText:   uitheme.AdaptiveInk.Muted,
	}
}

// WallpaperNavRowPalette adapts the shared navigation semantics over a bare
// wallpaper canvas. When inverted is false, it preserves the exact same light
// neutral capsule and accent icon as the primary sidebar while keeping the
// caller's wallpaper-protected idle ink; when inverted is true, it switches to
// the explicit light/dark contrast palette computed for that wallpaper.
func WallpaperNavRowPalette(inverted bool, fg, accent, activeBg, hoverBg, idle style.Color) NavRowPalette {
	if !inverted {
		p := DefaultNavRowPalette()
		if idle.IsSet() {
			p.IdleIcon = idle
			p.IdleText = idle
		}
		return p
	}
	return NavRowPalette{
		SelectedBg: activeBg,
		HoverBg:    hoverBg,
		PressedBg:  activeBg.Mix(fg, 0.08),
		ActiveIcon: accent,
		ActiveText: fg,
		IdleIcon:   idle,
		IdleText:   idle,
	}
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

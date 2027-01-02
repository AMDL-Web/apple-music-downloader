package ruleshooks

import (
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	uitheme "amdl/apps/desktop/internal/ui/theme"
	"amdl/apps/desktop/internal/ui/uikit"
	"amdl/apps/desktop/locales"
)

const (
	presetGroupGap   float32 = 16
	presetLabelGap   float32 = 8
	presetItemsGap   float32 = 8
	presetOptionH    float32 = 36
	presetOptionHMob float32 = 40
)

// presetGroup keeps the same label-to-options vertical rhythm across both the
// Hooks and Processing Rules preset pickers.
func presetGroup(label string, build func()) {
	ui.Column().Style(style.Gap(presetLabelGap)).Children(func() {
		uikit.Label(label)
		build()
	})
}

// presetOption renders a lightweight, borderless capsule option shared by the
// Hooks and Processing Rules preset pickers. Left-aligned icon and text keep a
// steady horizontal gravity in both multi-column grids and wrapped option rows.
func presetOption(key, title string, ic *ui.SVG, tint style.Color, onClick func()) ui.Element {
	b := ui.ButtonBase().Key(key).Label(title).Style(
		style.Height(func() style.Length {
			if uikit.PhoneLayout() {
				return style.Px(presetOptionHMob)
			}
			return style.Px(presetOptionH)
		}),
		style.Padding(0, 14),
		style.Gap(8),
		style.MinWidth(0),
		style.MaxWidth(style.Percent(100)),
		style.Radius(uitheme.RadiusFull),
		style.Align(style.Center),
		style.Justify(style.Start),
		style.Background(uitheme.AdaptiveInk.Wash),
		style.Hover(style.Background(uitheme.AdaptiveInk.Track)),
		style.Pressed(style.Background(uitheme.AdaptiveInk.TrackPressed)),
		uikit.StPointerCursor,
	)
	b.OnClick(onClick)
	b.Children(func() {
		ui.Icon(ic).Style(style.FontSize(14), style.TextColor(tint), style.NoShrink(true))
		ui.Text(title).TooltipTruncated().Style(
			style.FontSize(13),
			style.FontWeight(500),
			style.TextColor(uitheme.AdaptiveInk.Fg),
			style.SingleLine(true),
			style.Ellipsis("…"),
			style.Shrink(1),
			style.MinWidth(0),
		)
	})
	return b
}

// sheetBackButton renders the shared circular back button used in the Hooks
// and Processing Rules modal headers.
func sheetBackButton(key string, disabled func() bool, onClick func()) ui.Element {
	b := ui.ButtonBase().Key(key).Label(locales.ActionBack()).Disabled(disabled).Group().Style(
		style.Width(28), style.Height(28), style.Radius(uitheme.RadiusFull),
		style.Align(style.Center), style.Justify(style.Center),
		uikit.StPointerCursor,
		style.Hover(style.Background(uitheme.AdaptiveInk.Track)),
		style.Pressed(style.Background(uitheme.AdaptiveInk.TrackPressed)),
		style.Disabled(style.Opacity(0.45)),
	)
	b.OnClick(onClick)
	b.Children(func() {
		ui.Icon(uitheme.IcBack).Style(style.FontSize(14), uikit.StGhostChildInk)
	})
	return b
}

// circleIconButton renders a circular, borderless icon-only action button (e.g.
// row reorder and editor step remove/move controls) with no square hover box.
func circleIconButton(key, title string, ic *ui.SVG, iconSize float32, sizeFn func() float32, disabled bool, fn func()) ui.Element {
	b := ui.ButtonBase().Key(key).Label(title).Tooltip(title).Disabled(disabled).Group().Style(
		style.Width(sizeFn), style.Height(sizeFn),
		style.Radius(uitheme.RadiusFull),
		style.Align(style.Center), style.Justify(style.Center),
		uikit.StPointerCursor,
		style.Opacity(uikit.Pick[float32](disabled, 0.3, 1)),
		style.When(func() bool { return !disabled },
			style.Hover(style.Background(uitheme.AdaptiveInk.Track)),
			style.Pressed(style.Background(uitheme.AdaptiveInk.TrackPressed)),
		),
	)
	b.OnClick(func() {
		if !disabled {
			fn()
		}
	})
	b.Children(func() {
		if disabled {
			ui.Icon(ic).Style(style.FontSize(iconSize), style.TextColor(uitheme.AdaptiveInk.Muted))
		} else {
			ui.Icon(ic).Style(style.FontSize(iconSize), uikit.StGhostChildInk)
		}
	})
	return b
}

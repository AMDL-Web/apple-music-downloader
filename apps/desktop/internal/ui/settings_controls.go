package ui

import (
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// A settings section can mix ordinary rows, a table or a custom editor.
// Give them the same surface. Keep dividers inside the content inset.
func settingsCard() ui.Element {
	return card().Style(style.Radius(radiusTile))
}

func settingsGroupCard(key string) ui.Element {
	return settingsCard().Key(key).Style(style.Padding(4, padCard), style.Gap(0))
}

func settingsGroup(key string, rows func()) {
	settingsGroupCard(key).Children(func() {
		settingsRows(rows)
	})
}

const settingsChildInset = 22

// Put the rule and guide inside the animated subtree. MyGo skips partially
// collapsed children when drawing dividers on their parent.
func (a *App) settingsChildren(visible func() bool, rows func()) {
	settingsChildRows(visible, a.settingsReveal(), rows)
}

func settingsChildRows(visible func() bool, reveal style.Attr, rows func()) {
	ui.Show(visible, func() {
		ui.Column().Style(style.PaddingLeft(settingsChildInset), reveal).Children(func() {
			settingsChildGuide()
			settingsRows(rows)
		})
	})
}

func settingsChildGuide() {
	ui.Box().Style(style.Position(style.Absolute), style.Left(4), style.Top(13), style.Bottom(24), style.Width(10),
		style.BorderWidth(0, 0, 1, 1), style.BorderColor(adaptiveInk.Line2), style.Radius(0, 0, 0, 4))
	ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(adaptiveInk.Line))
}

// Reflow long inputs without remounting them or losing keyboard focus.
func (a *App) settingsInputColumns() style.Attr {
	return style.Columns(func() style.TrackList {
		if a.settingsWidth() < 720 {
			return style.Tracks(style.Fr(1))
		}
		return style.Tracks(style.Fr(1), style.Fixed(360))
	})
}

func childLabel() style.Attr {
	return style.Of(style.FontSize(13), style.FontWeight(500), style.TextColor(adaptiveInk.Muted))
}

func settingsRows(rows func()) {
	ui.Column().Style(style.Gap(1)).Dividers(style.Rule{Width: 1, Color: adaptiveInk.Line}).Children(rows)
}

func settingsHeading(title string) ui.Element {
	return ui.Text(title).Role(ui.RoleHeading).Level(2).Style(
		style.FontSize(13), style.FontWeight(600), style.TextColor(adaptiveInk.Fg),
		style.SingleLine(true), style.Ellipsis("…"))
}

const (
	settingsRowHeight   = 48
	settingsHelpHeight  = 58
	settingsChoiceWidth = 192
)

// The toolkit already dims disabled controls. Dim just their labels here
// so tracks, thumbs and selected values stay legible.
func settingsLabelOpacity(disabled func() bool) style.Attr {
	return ui.LiveOpacity(func() float32 {
		if disabled() {
			return 0.6
		}
		return 1
	})
}

func phoneLayout() bool {
	if c := ui.Current(); c != nil {
		return layoutModeFor(c.Size().Get().Width) == LayoutPhone
	}
	return false
}

func settingsHelp(help func() string) ui.Element {
	return ui.Text(help).TooltipTruncated().Style(
		style.FontSize(12), style.TextColor(adaptiveInk.Muted),
		style.Dynamic(func() style.Attr {
			if phoneLayout() {
				return style.Of(style.SingleLine(false), style.LineHeight(1.4))
			}
			return style.Of(style.SingleLine(true), style.Ellipsis("…"))
		}),
	)
}

// Reserve the help line even when its contents depend on device, browser
// permission or playback state. The trailing control stays in the same slot.
// On phone width, non-toggle rows stack title/help above a full-width control.
func settingsRow(title string, help func() string, control func()) ui.Element {
	height := float32(settingsRowHeight)
	if help != nil {
		height = settingsHelpHeight
	}
	row := ui.Row().Style(style.Dynamic(func() style.Attr {
		if phoneLayout() {
			return style.Of(
				style.Direction(style.Vertical),
				style.Align(style.Stretch),
				style.Gap(8),
				style.Padding(10, 0),
				style.MinHeight(height),
			)
		}
		return style.Of(
			style.Direction(style.Horizontal),
			style.Align(style.Center),
			style.Gap(12),
			style.Height(height),
		)
	}))
	row.Children(func() {
		ui.Column().Style(style.Gap(2), style.MinWidth(0), style.Dynamic(func() style.Attr {
			if phoneLayout() {
				return style.Of(style.Grow(0), style.Shrink(0), style.Width(style.Fill))
			}
			return style.Of(style.Grow(1), style.Shrink(1))
		})).Children(func() {
			ui.Text(title).TooltipTruncated().Style(
				style.FontSize(13), style.FontWeight(600),
				style.Dynamic(func() style.Attr {
					if phoneLayout() {
						return style.Of(style.SingleLine(false), style.LineHeight(1.3))
					}
					return style.Of(style.SingleLine(true), style.Ellipsis("…"))
				}),
			)
			if help != nil {
				settingsHelp(help)
			}
		})
		control()
	})
	return row
}

// settingsRowInline keeps compact controls (such as boolean toggles) on the
// same horizontal line on phone width while allowing help text to wrap.
func settingsRowInline(title string, help func() string, control func()) ui.Element {
	height := float32(settingsRowHeight)
	if help != nil {
		height = settingsHelpHeight
	}
	row := ui.Row().Style(style.Gap(12), style.Align(style.Center), style.Dynamic(func() style.Attr {
		if phoneLayout() {
			return style.Of(style.MinHeight(height), style.Padding(8, 0))
		}
		return style.Of(style.Height(height))
	}))
	row.Children(func() {
		ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Shrink(1), style.Gap(2)).Children(func() {
			ui.Text(title).TooltipTruncated().Style(
				style.FontSize(13), style.FontWeight(600),
				style.Dynamic(func() style.Attr {
					if phoneLayout() {
						return style.Of(style.SingleLine(false), style.LineHeight(1.3))
					}
					return style.Of(style.SingleLine(true), style.Ellipsis("…"))
				}),
			)
			if help != nil {
				settingsHelp(help)
			}
		})
		control()
	})
	return row
}

// settingsSwitch is a switch with its title and, where it has one, a fact the
// title does not say.
func settingsSwitch(key string, on *ui.Signal[bool], title, help string) ui.Element {
	return settingsSwitchDisabled(key, on, title, help, nil)
}

func settingsSwitchDisabled(key string, on *ui.Signal[bool], title, help string, disabled func() bool) ui.Element {
	var helpFn func() string
	if help != "" {
		helpFn = func() string { return help }
	}
	return settingsSwitchDynamic(key, on, title, helpFn, disabled)
}

func settingsSwitchDynamic(key string, on *ui.Signal[bool], title string, help func() string, disabled func() bool) ui.Element {
	var sw ui.Element
	row := settingsRowInline(title, help, func() {
		sw = toggle(key, on, title)
	})
	if disabled != nil {
		sw.Disabled(disabled).DimDisabled(false).Style(style.Cursor(func() style.CursorShape {
			if disabled() {
				return style.CursorDefault
			}
			return style.CursorPointer
		}))
		row.Style(settingsLabelOpacity(disabled))
	}
	return sw
}

// A bounded slide avoids a spring's fractional last step once the
// surrounding form has finished expanding or collapsing.
func settingsSegments(key string, selected *ui.Signal[int], labels []string) ui.Element {
	track, _ := segmentedWithMotion(key, selected, labels, nil, nil, nil, controlSlide)
	return track
}

type settingsChoice struct{ value, label string }

type settingsRichChoice struct {
	value, label string
	disabled     bool
	badge        string
}

// Keep the visible control at a fixed width while the popup tracks stable
// values, including device IDs whose display names may be identical.
func settingsSelect(key, title string, width float32, curSig *ui.Signal[string], choices []settingsChoice) ui.Element {
	return settingsSelectOptions(key, title, width, curSig, ui.SelectBase(curSig), func() []settingsChoice { return choices })
}

func settingsSelectOptions(key, title string, width float32, curSig *ui.Signal[string], sel *ui.SelectParts[string], choices func() []settingsChoice) ui.Element {
	widthAttr := style.Dynamic(func() style.Attr {
		switch {
		case width == -2:
			return style.Of(style.Grow(1), style.Basis(0), style.MinWidth(0), style.MaxWidth(style.Percent(100)))
		case width < 0 || phoneLayout():
			return style.Of(style.Width(style.Fill), style.MinWidth(0), style.MaxWidth(style.Percent(100)))
		default:
			return style.Of(style.Width(width))
		}
	})
	trigger := sel.Trigger.Key(key).Label(title).Style(
		widthAttr,
		style.Height(func() style.Length {
			if phoneLayout() {
				return style.Px(40)
			}
			return style.Px(32)
		}),
		style.Padding(0, 10, 0, 10), style.Gap(8),
		style.Radius(radiusControl), style.Background(adaptiveInk.Raise2), style.BorderWidth(1),
		style.BorderColor(func() style.Color {
			if sel.Open() {
				return adaptiveInk.Accent
			}
			return adaptiveInk.Line2
		}),
		style.Align(style.Center), style.Justify(style.SpaceBetween),
		style.Cursor(style.CursorPointer),
	)
	trigger.Children(func() {
		ui.Text(func() string {
			cur := curSig.Get()
			for _, ch := range choices() {
				if cur == ch.value {
					return ch.label
				}
			}
			return cur
		}).TooltipTruncated().Style(style.FontSize(12.5), style.SingleLine(true), style.Shrink(1), style.MinWidth(0), style.Ellipsis("…"))
		ui.Icon(icChevron).Style(style.FontSize(12), style.TextColor(adaptiveInk.Muted), style.NoShrink(true))
	})
	sel.Popup(func(panel ui.Element) {
		settingsSelectPanel(panel, trigger.LayoutBounds().W)
		ui.For(choices, func(ch settingsChoice) settingsChoice { return ch }, func(ch settingsChoice) {
			settingsSelectItem(sel.Item(ch.value), ch.label, func() bool { return curSig.Get() == ch.value })
		})
	}, ui.Placement{Align: style.Center, Offset: 4})
	return trigger
}

func settingsSelectRichOptions(key, title string, width float32, curSig *ui.Signal[string], sel *ui.SelectParts[string], choices func() []settingsRichChoice) ui.Element {
	widthAttr := style.Width(width)
	if width < 0 {
		widthAttr = style.Width(style.Fill)
	}
	trigger := sel.Trigger.Key(key).Label(title).Style(
		widthAttr, style.Height(32), style.Padding(0, 10, 0, 10), style.Gap(8),
		style.Radius(radiusControl), style.Background(adaptiveInk.Raise2), style.BorderWidth(1),
		style.BorderColor(func() style.Color {
			if sel.Open() {
				return adaptiveInk.Accent
			}
			return adaptiveInk.Line2
		}),
		style.Align(style.Center), style.Justify(style.SpaceBetween),
		style.Cursor(style.CursorPointer),
	)
	trigger.Children(func() {
		ui.Text(func() string {
			cur := curSig.Get()
			for _, ch := range choices() {
				if cur == ch.value {
					return ch.label
				}
			}
			return cur
		}).TooltipTruncated().Style(style.FontSize(12.5), style.SingleLine(true), style.Shrink(1), style.MinWidth(0), style.Ellipsis("…"))
		ui.Icon(icChevron).Style(style.FontSize(12), style.TextColor(adaptiveInk.Muted), style.NoShrink(true))
	})
	sel.Popup(func(panel ui.Element) {
		settingsSelectPanel(panel, trigger.LayoutBounds().W)
		ui.For(choices, func(ch settingsRichChoice) settingsRichChoice { return ch }, func(ch settingsRichChoice) {
			settingsSelectItemRich(sel.Item(ch.value), ch, func() bool { return curSig.Get() == ch.value })
		})
	}, ui.Placement{Align: style.Center, Offset: 4})
	return trigger
}

// Let the list extend past both edges of the field. The highlighted option
// lines up with the field itself and covers the controls in the rows below.
const settingsMenuInset = 6

func settingsSelectItem(item ui.Element, label string, checked func() bool) {
	styleSelectItem(item, label, checked)
	item.Style(style.Height(func() style.Length {
		if phoneLayout() {
			return style.Px(42)
		}
		return style.Px(30)
	}))
}

func settingsSelectItemRich(item ui.Element, ch settingsRichChoice, checked func() bool) {
	if !ch.disabled && ch.badge == "" {
		settingsSelectItem(item, ch.label, checked)
		return
	}
	item.Disabled(ch.disabled).DimDisabled(false).Style(
		style.Height(30), style.Padding(0, 10, 0, 10), style.Gap(8),
		style.Radius(radiusControl), style.Align(style.Center), style.Justify(style.SpaceBetween),
		style.Cursor(func() style.CursorShape {
			if ch.disabled {
				return style.CursorDefault
			}
			return style.CursorPointer
		}),
		style.Background(func() style.Color {
			if ch.disabled {
				return style.Color{}
			}
			if item.Focused() {
				return adaptiveInk.Accent
			}
			if checked() {
				return adaptiveInk.Raise
			}
			return style.Color{}
		}),
	)
	item.Children(func() {
		ui.Text(ch.label).Style(
			style.FontSize(12.5),
			style.TextColor(func() style.Color {
				if ch.disabled {
					return adaptiveInk.Faint
				}
				if item.Focused() {
					return adaptiveInk.AccentInk
				}
				return adaptiveInk.Fg
			}),
			style.SingleLine(true),
		)
		if ch.badge != "" {
			ui.Text(ch.badge).Style(
				style.FontSize(11),
				style.TextColor(adaptiveInk.Faint),
				style.SingleLine(true),
				style.NoShrink(true),
			)
		}
	})
}

func settingsSelectPanel(panel ui.Element, width float32) {
	// Wallpaper themes use translucent fields. A menu floats above other
	// text and switches, so keep the same tint but block what is beneath.
	ctx := ui.Current()
	surface := func() style.Color {
		color := ctx.Theme().Resolve(adaptiveInk.Raise2)
		color.A = 255
		return color
	}
	panel.Style(
		style.MinWidth(width+2*settingsMenuInset), style.Padding(settingsMenuInset-1), style.Gap(1),
		style.Dynamic(func() style.Attr {
			if c := ui.Current(); c != nil {
				if w := c.Size().Get().Width; w > 0 && w < phoneBreakpoint {
					maxW := max(float32(120), w-24)
					return style.Of(style.MinWidth(min(width+2*settingsMenuInset, maxW)), style.MaxWidth(maxW))
				}
			}
			return style.Of()
		}),
		style.Radius(radiusControl+settingsMenuInset), style.Background(surface),
		style.BorderWidth(1), style.BorderColor(adaptiveInk.Line2),
		style.Shadow(style.BoxShadow{X: 0, Y: 8, Blur: 24, Spread: 0, Color: style.RGBA(0, 0, 0, 0.3)}),
	)
}

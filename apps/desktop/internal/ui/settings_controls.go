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

// MyGo skips partially collapsed children when drawing a parent's dividers.
// Keep the last rule inside the detail so both enter and leave together.
func (a *App) settingsDetailGroup(key string, rows func(), visible func() bool, detail func()) {
	settingsGroupCard(key).Children(func() {
		settingsRows(rows)
		ui.Show(visible, func() {
			ui.Column().Style(a.settingsReveal()).Children(func() {
				ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(adaptiveInk.Line))
				detail()
			})
		})
	})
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

func settingsHelp(help func() string) ui.Element {
	return ui.Text(help).TooltipTruncated().Style(style.FontSize(12), style.TextColor(adaptiveInk.Muted), style.SingleLine(true), style.Ellipsis("…"))
}

// Reserve the help line even when its contents depend on device, browser
// permission or playback state. The trailing control stays in the same slot.
func settingsRow(title string, help func() string, control func()) ui.Element {
	height := float32(settingsRowHeight)
	if help != nil {
		height = settingsHelpHeight
	}
	row := ui.Row().Style(style.Height(height), style.Gap(12), style.Align(style.Center))
	row.Children(func() {
		ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Shrink(1), style.Gap(2)).Children(func() {
			ui.Text(title).TooltipTruncated().Style(style.FontSize(13), style.FontWeight(600), style.SingleLine(true), style.Ellipsis("…"))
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
	row := settingsRow(title, help, func() {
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

// Keep the visible control at a fixed width while the popup tracks stable
// values, including device IDs whose display names may be identical.
func settingsSelect(key, title string, width float32, curSig *ui.Signal[string], choices []settingsChoice) ui.Element {
	return settingsSelectOptions(key, title, width, curSig, ui.SelectBase(curSig), func() []settingsChoice { return choices })
}

func settingsSelectOptions(key, title string, width float32, curSig *ui.Signal[string], sel *ui.SelectParts[string], choices func() []settingsChoice) ui.Element {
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
		ui.For(choices, func(ch settingsChoice) settingsChoice { return ch }, func(ch settingsChoice) {
			settingsSelectItem(sel.Item(ch.value), ch.label, func() bool { return curSig.Get() == ch.value })
		})
	}, ui.Placement{Align: style.Center, Offset: 4})
	return trigger
}

// Let the list extend past both edges of the field. The highlighted option
// lines up with the field itself and covers the controls in the rows below.
const settingsMenuInset = 6

func settingsSelectItem(item ui.Element, label string, checked func() bool) {
	styleSelectItem(item, label, checked)
	item.Style(style.Height(30))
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
		style.Radius(radiusControl+settingsMenuInset), style.Background(surface),
		style.BorderWidth(1), style.BorderColor(adaptiveInk.Line2),
		style.Shadow(style.BoxShadow{X: 0, Y: 8, Blur: 24, Spread: 0, Color: style.RGBA(0, 0, 0, 0.3)}),
	)
}

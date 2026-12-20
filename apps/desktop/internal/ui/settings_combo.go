package ui

import (
	"math"
	"slices"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/locales"
	"amdl/internal/config"
)

func isNamedCoverSize(s string) bool {
	t := strings.TrimSpace(s)
	return strings.EqualFold(t, config.CoverSizeOriginal) || strings.EqualFold(t, "0x0ss")
}

// An empty value is a real preset for some fields (e.g. follow the default).
// Keep preset identity independent of the translated label and of user text.
func (f *configField) preset(value string) int {
	return slices.IndexFunc(f.options, func(o option) bool { return valueText(o.value) == value })
}

func (f *configField) parseEdit(s string) (string, bool) {
	if s == "" && f.preset("") >= 0 {
		return "", true
	}
	if f.normalize != nil {
		return f.normalize(s)
	}
	if f.key == "catalog.default_storefront" {
		s = strings.ToLower(s)
	}
	return s, f.pattern == nil || f.pattern.MatchString(s)
}

// editableSelect shares one outline between an editor and a preset menu.
// Unlike autocomplete, the menu only opens on the chevron or an arrow key:
// typing a custom value and pressing Return must never accept a suggestion.
func (a *App) editableSelect(f *configField, off func() bool) {
	e, cf := &a.set.edit, &a.Store.Config
	key, title := f.key, f.Label()
	saved := func() string { return valueText(a.configVal(key)) }
	choice := func() int { return f.preset(saved()) }
	selected := ui.NewSignal(ui.Untrack(choice))
	ui.Watch(choice, func(i, _ int) { selected.Set(i) })
	open := ui.NewSignal(false)
	var in *ui.TextInputElement
	var sel *ui.SelectParts[int]
	// Display the localized preset at rest, but edit its actual code or
	// template. A draft always wins over unrelated server refreshes.
	shown := func() string {
		_ = a.sig.revSettingsForm.Get()
		_ = a.sig.revConfig.Get()
		if draft, ok := e.text[key]; ok {
			return draft
		}
		if refused, ok := cf.Refused[key]; ok {
			return valueText(refused)
		}
		v := saved()
		if in == nil || !in.Focused() {
			if i := f.preset(v); i >= 0 && f.options[i].labelFn != nil {
				return f.options[i].Label()
			}
		}
		if f.formatCustom != nil && v != "" {
			return f.formatCustom(v)
		}
		if in == nil || !in.Focused() {
			if i := f.preset(v); i >= 0 {
				return f.options[i].Label()
			}
		}
		return v
	}
	text := ui.NewSignal(ui.Untrack(shown))
	box := ui.Row().Style(
		style.Dynamic(func() style.Attr {
			if phoneLayout() {
				return style.Of(style.Width(style.Fill), style.MaxWidth(style.Percent(100)), style.MinWidth(0), style.Shrink(1))
			}
			return style.Of(style.Width(settingsChoiceWidth), style.NoShrink(true))
		}),
		style.Height(32),
		style.Align(style.Center), style.Radius(radiusControl),
		style.Background(adaptiveInk.Raise2), style.BorderWidth(1),
		style.BorderColor(func() style.Color {
			if open.Get() {
				return adaptiveInk.Accent
			}
			return adaptiveInk.Line2
		}),
	)
	box.Children(func() {
		in = ui.TextInputBase(text).Placeholder(f.placeholder)
		in.Key(key).Label(title).Role(ui.RoleComboBox).Expanded(open.Get).HasPopup(ui.PopupListBox).
			Disabled(off).FocusRing(false).Style(style.MinWidth(0), style.Grow(1), style.Height(30),
			style.Padding(0, fieldPadX), style.FontSize(12.5), style.Overflow(style.Clip))
		if unit := f.Unit(); unit != "" {
			ui.Show(func() bool {
				if in.Focused() {
					return !isNamedCoverSize(text.Get())
				}
				v := saved()
				return v != "" && !isNamedCoverSize(v)
			}, func() {
				ui.Text(unit).KeepFocus().Disabled(off).OnClick(func() { in.Focus() }).Style(
					style.Padding(0, fieldUnitGap, 0, 0), style.Cursor(style.CursorText),
					style.FontSize(12), style.TextColor(adaptiveInk.Muted), style.NoShrink(true),
				)
			})
		}
		sel = ui.SelectBaseOpen(selected, open)
		sel.Trigger.Key(key+"-presets").Label(title).KeepFocus().Disabled(off).FocusRing(false).Style(
			style.Width(32), style.Height(30), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center),
			style.Cursor(style.CursorPointer), style.Radius(0, radiusControl, radiusControl, 0),
			style.Hover(style.Background(adaptiveInk.Wash)),
		).Children(func() {
			ui.Box().Style(style.Position(style.Absolute), style.Left(0), style.Top(7), style.Bottom(7), style.Width(1), style.Background(adaptiveInk.Line))
			ui.Icon(icChevron).Style(style.FontSize(12), style.TextColor(adaptiveInk.Muted))
		})
	})
	focusRingWhen(box, radiusControl, func() bool { return in.Focused() || sel.Trigger.FocusVisible() })

	ui.Watch(shown, func(v, _ string) { text.Set(v) })

	clearDraft := func() {
		delete(e.text, key)
		delete(e.errs, key)
		cf.ForgetRefusal(key)
	}
	apply := func(v string) {
		clearDraft()
		if !off() && v != valueText(cf.Value(key)) {
			a.Store.SetConfig(key, v)
		}
		a.Sync()
	}
	commit := func() bool {
		raw, dirty := e.text[key]
		if !dirty {
			return true
		}
		v, valid := f.parseEdit(raw)
		if !valid {
			end := "."
			if locales.IsCJK(locales.Current()) {
				end = "。"
			}
			e.errs[key] = f.Hint() + end
			a.Sync()
			return false
		}
		apply(v)
		return true
	}
	in.OnChange(func() {
		clearDraft()
		e.text[key] = text.Peek()
		a.Sync()
	})
	leave := func() { sel.Trigger.Focus(ui.FocusOptions{PreventScroll: true, NoRing: true}) }
	in.OnSubmit(func() {
		if commit() {
			leave()
		} else {
			in.SetTextSelection(0, math.MaxInt)
		}
	})
	in.OnTextKey(func(k ui.TextKey) bool {
		if k.Mods != 0 {
			return false
		}
		switch k.Key {
		case ui.KeyEscape:
			clearDraft()
			a.Sync()
			leave()
		case ui.KeyUp, ui.KeyDown:
			open.Set(true)
		default:
			return false
		}
		return true
	})
	// The pointer places the caret after focus changes. Select once the input
	// has consumed that press and loaded the editable form of the preset.
	ctx := ui.Current()
	in.OnFocus(func(focused bool) {
		if focused {
			ctx.Post(func() {
				if in.Focused() {
					in.SetTextSelection(0, math.MaxInt)
				}
			})
		} else if !open.Peek() {
			commit()
		}
	})
	sel.Popup(func(panel ui.Element) {
		panelW := float32(settingsChoiceWidth)
		if ctx != nil && layoutModeFor(ctx.Size().Peek().Width) == LayoutPhone {
			if bw := box.LayoutBounds().W; bw > 0 {
				panelW = bw
			}
		}
		settingsSelectPanel(panel, panelW)
		// The menu anchors to the arrow inside the one-pixel field border.
		panel.Style(style.Translate(settingsMenuInset+1, 0))
		for i, o := range f.options {
			item := sel.Item(i).OnClick(func() {
				apply(valueText(o.value))
				leave()
			})
			settingsSelectItem(item, o.Label(), func() bool { return selected.Get() == i })
		}
		// OnClick also fires when the existing value is already custom.
		item := sel.Item(-1).OnClick(func() {
			selected.Set(choice())
			ctx.Post(func() {
				in.Focus(ui.FocusOptions{PreventScroll: true})
				in.SetTextSelection(0, math.MaxInt)
			})
		})
		settingsSelectItem(item, locales.FieldCustom(), func() bool { return selected.Get() < 0 })
	}, ui.Placement{Align: style.End, Offset: 5, EdgeMargin: settingsMenuInset + 1 + 4})
}

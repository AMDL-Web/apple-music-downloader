package ui

import (
	"slices"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/locales"
)

func (a *App) controlOff(f *configField) func() bool {
	return func() bool {
		_ = a.sig.revConfig.Get()
		if f.section == "music_video" {
			_ = a.sig.revDRM.Get()
		}
		if f.key == "wrapper.max_requests_per_second" {
			_ = a.sig.revServer.Get()
		}
		return a.fieldOff(f) || a.Store.Config.LockedBy(f.key) != ""
	}
}

func (a *App) groupHeading(title string, fields []*configField) {
	c := ui.Current()
	ui.Row().Style(style.Gap(12), style.Align(style.Center)).Children(func() {
		settingsHeading(title).Style(style.Grow(1))
		ui.Show(func() bool {
			_ = a.sig.revConfig.Get()
			for _, field := range fields {
				if elapsed, saving := a.Store.Config.SavingFor(field.key, c.Now()); saving && a.waited(true, c.Now().Add(-elapsed)) {
					return true
				}
			}
			return false
		}, func() {
			ui.Text(locales.FieldSaving()).Style(style.FontSize(11.5), style.TextColor(adaptiveInk.Faint), style.NoShrink(true))
		})
	})
}

// The first dependent field determines visibility for the whole branch.
// Keep its controls mounted while any applicable output remains selected.
func (a *App) dependentFields(group string, fields []*configField, firstChild string) {
	split := slices.IndexFunc(fields, func(f *configField) bool { return f.key == firstChild })
	settingsGroupCard("fields-" + group).Children(func() {
		settingsRows(func() {
			for _, f := range fields[:split] {
				a.fieldRow(f)
			}
		})
		a.settingsChildren(func() bool { return !a.fieldOff(fields[split]) }, func() {
			for _, f := range fields[split:] {
				a.childFieldRow(f)
			}
		})
	})
}

func fieldsByKey(fields []*configField) map[string]*configField {
	byKey := make(map[string]*configField, len(fields))
	for _, f := range fields {
		byKey[f.key] = f
	}
	return byKey
}

func (a *App) lyricsSettings(fields []*configField) {
	byKey := fieldsByKey(fields)
	files := byKey["download.lyrics_files"]
	timing := byKey["download.lyrics_file_timing"]
	a.groupHeading(fieldGroupLabel("Lyrics"), []*configField{files})
	settingsGroupCard("fields-Lyrics").Children(func() {
		settingsRows(func() {
			a.fieldRow(byKey["download.lyrics_timing"])
			a.fieldRow(byKey["download.lyrics_extras"])
			a.fieldRow(byKey["download.embed_lyrics"])
			// Show LRC last so its overrides follow it without changing the saved format order.
			settingsRowInline(locales.FieldLyricsTTML(), nil, func() { a.lyricsSwitch(files, "ttml", locales.FieldLyricsTTML()) })
			settingsRowInline(locales.FieldLyricsLRC(), nil, func() { a.lyricsSwitch(files, "lrc", locales.FieldLyricsLRC()) })
		})
		a.settingsChildren(func() bool { return !a.fieldOff(timing) }, func() {
			a.childFieldRow(timing)
			a.childFieldRow(byKey["download.lyrics_file_extras"])
		})
	})
	a.groupFieldStatus([]*configField{files})
}

// Surface a shared file lock or save failure once, even when it affects both switches.
func (a *App) groupFieldStatus(fields []*configField) {
	for _, f := range fields {
		ui.DynamicOn(func() string {
			_ = a.sig.revConfig.Get()
			return a.Store.Config.LockedBy(f.key)
		}, func(src string) {
			if src != "" {
				ui.Row().Style(style.Gap(8), style.Align(style.Center), a.revealMotion()).Children(func() {
					ui.Text(f.Label()).Style(style.FontSize(11.5), style.TextColor(adaptiveInk.Muted))
					lockChip(src)
				})
			}
		})
		errMsg := func() string {
			_ = a.sig.revConfig.Get()
			_ = a.sig.revSettingsForm.Get()
			if msg := a.set.edit.errs[f.key]; msg != "" {
				return msg
			}
			return a.Store.Config.Failed[f.key]
		}
		ui.Show(func() bool { return errMsg() != "" }, func() {
			ui.Text(func() string { return f.Label() + " · " + errMsg() }).Style(style.FontSize(12), style.TextColor(adaptiveInk.Bad), a.revealMotion())
		})
	}
}

func (a *App) codecSettings(fields []*configField) {
	order, fallback := fields[0], fields[1]
	ui.Column().Style(style.Padding(12, 0), style.Gap(10)).Children(func() {
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			ui.Text(order.Label()).Style(style.FontSize(13), style.FontWeight(600), style.Grow(1))
			ui.Text(func() string {
				if a.configVal(fallback.key) == false {
					return locales.FieldFirstOnly()
				}
				return locales.FieldFallback()
			}).Style(style.FontSize(12), style.TextColor(adaptiveInk.Muted))
			a.fieldControl(fallback, a.controlOff(fallback))
		})
		a.orderField(order, a.controlOff(order))
		a.groupFieldStatus(fields)
	})
}

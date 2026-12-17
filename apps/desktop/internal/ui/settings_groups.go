package ui

import (
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/locales"
)

func (a *App) controlOff(f *configField) func() bool {
	return func() bool {
		_ = a.sig.revConfig.Get()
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

// The destinations share default artwork. Hiding an override must never
// reset its saved value, or hide the defaults when embedding is disabled.
func (a *App) coverSettings(group string, fields []*configField) {
	byKey := fieldsByKey(fields)
	settingsGroup("fields-"+group, func() {
		if group == "Motion" {
			a.fieldRow(byKey["download.motion_cover_files"])
			quality := byKey["download.motion_cover_quality"]
			ui.Show(func() bool { return !a.fieldOff(quality) }, func() {
				a.fieldRow(quality).Style(a.settingsReveal())
			})
			return
		}
		a.fieldRow(byKey["download.cover_size"]).Style(style.Padding(8, 0))
		a.fieldRow(byKey["download.cover_format"]).Style(style.Padding(8, 0))
		a.fieldRow(byKey["download.embed_cover"])
		size, format := byKey["download.embed_cover_size"], byKey["download.embed_cover_format"]
		ui.Show(func() bool { return !a.fieldOff(size) }, func() {
			ui.Column().Key("embedded-cover").Style(style.Padding(0, 0, 0, 22), a.settingsReveal()).Children(func() {
				ui.Box().Style(style.Position(style.Absolute), style.Left(4), style.Top(12), style.Bottom(18), style.Width(10),
					style.BorderWidth(0, 0, 1, 1), style.BorderColor(adaptiveInk.Line2), style.Radius(0, 0, 0, 4))
				settingsRows(func() {
					a.fieldRow(size).Style(style.Padding(8, 0))
					a.fieldRow(format).Style(style.Padding(8, 0))
				})
			})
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
	left, right := locales.FieldLyricsTiming(), locales.FieldLyricsExtras()
	const gap = 12
	ui.DynamicOn(func() bool { return a.settingsWidth() < 640 }, func(compact bool) {
		heading := func(s string) ui.Element {
			return ui.Text(s).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(adaptiveInk.Muted))
		}
		row := func(f *configField, format, title string, first, second *configField) {
			name := func() {
				ui.Text(title).Style(style.FontSize(13), style.FontWeight(600), style.Grow(1), style.Shrink(1), style.MinWidth(0))
			}
			enable := func() {
				switch {
				case f == nil:
					// Defaults apply to both outputs and have no switch.
					if !compact {
						ui.Box().Style(style.Width(switchWidth))
					}
				case format != "":
					a.lyricsSwitch(f, format, title)
				default:
					a.fieldControl(f, a.controlOff(f))
				}
			}
			controls := func() {
				if first == nil {
					hint := ui.Text(locales.FieldLyricsOriginal()).Style(style.FontSize(12), style.TextColor(adaptiveInk.Muted), style.LineHeight(1.45))
					if !compact {
						hint.Style(style.Width(2*settingsChoiceWidth + gap))
					}
					return
				}
				column := func(field *configField, name string) {
					disabled := a.controlOff(field)
					col := ui.Column().Key(field.key).Style(style.Gap(4))
					if compact {
						col.Style(style.Grow(1), style.Basis(0), style.MinWidth(0))
					}
					col.Children(func() {
						if compact {
							heading(name)
							a.selectField(field, disabled, -1)
						} else {
							a.selectField(field, disabled, settingsChoiceWidth)
						}
					})
				}
				column(first, left)
				column(second, right)
			}
			ui.Column().Key(title).Style(style.Padding(8, 0), style.Gap(8)).Children(func() {
				if compact {
					ui.Row().Style(style.Gap(gap), style.Align(style.Center)).Children(func() {
						name()
						enable()
					})
					ui.Row().Style(style.Gap(gap)).Children(controls)
					return
				}
				ui.Row().Style(style.Gap(gap), style.Align(style.Center), style.MinHeight(32)).Children(func() {
					name()
					controls()
					enable()
				})
			})
		}
		settingsGroup("fields-Lyrics", func() {
			if !compact {
				ui.Row().Style(style.Padding(8, 0), style.Gap(gap), style.Align(style.Center)).Children(func() {
					heading(locales.FieldLyricsOutput()).Style(style.Grow(1))
					heading(left).Style(style.Width(settingsChoiceWidth))
					heading(right).Style(style.Width(settingsChoiceWidth))
					heading(locales.FieldOutputEnabled()).Style(style.Width(switchWidth), style.TextAlign(style.End))
				})
			}
			embed, files := byKey["download.embed_lyrics"], byKey["download.lyrics_files"]
			row(embed, "", embed.Label(), byKey["download.lyrics_timing"], byKey["download.lyrics_extras"])
			row(files, "lrc", locales.FieldLyricsLRC(), byKey["download.lyrics_file_timing"], byKey["download.lyrics_file_extras"])
			row(files, "ttml", locales.FieldLyricsTTML(), nil, nil)
		})
	})
	a.groupFieldStatus(fields)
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

// Keep peer values in equal columns, reverting to normal rows on small windows.
func (a *App) settingsColumns(group string, fields []*configField) {
	settingsGroup("fields-"+group, func() {
		ui.DynamicOn(func() bool { return a.settingsWidth() < 640 }, func(compact bool) {
			if compact {
				if group == "Library" {
					ui.Column().Style(style.Padding(8, 0)).Children(func() { groupHelp(locales.FieldGroupSyncHint()) })
				}
				for _, f := range fields {
					a.fieldRow(f)
				}
			} else {
				ui.Column().Style(style.Padding(10, 0), style.Gap(8)).Children(func() {
					if group == "Library" {
						groupHelp(locales.FieldGroupSyncHint())
					}
					for _, f := range fields {
						if help := f.Help(); help != "" {
							groupHelp(help)
						}
					}
					row := ui.Row().Style(style.Gap(32), style.MinHeight(28), style.Align(style.Center))
					if group != "Lossless" {
						row.Dividers(style.Rule{Width: 1, Color: adaptiveInk.Line})
					}
					row.Children(func() {
						for _, f := range fields {
							off := a.controlOff(f)
							cell := ui.Column().Key(f.key).Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.Gap(8))
							if f.kind != fieldSelect {
								cell.Style(style.Direction(style.Horizontal), style.Align(style.Center))
							}
							cell.Children(func() {
								lbl := ui.Text(f.Label()).Style(style.FontSize(13), style.FontWeight(600), settingsLabelOpacity(off))
								if f.kind == fieldSelect {
									a.selectField(f, off, -1)
								} else {
									lbl.Style(style.Grow(1), style.Shrink(1), style.MinWidth(0))
									a.fieldControl(f, off)
								}
							})
						}
					})
					for _, f := range fields {
						if f.key == "download.lossless_format" {
							a.losslessFormatNotes(f)
						}
					}
					a.groupFieldStatus(fields)
				})
			}
		})
	})
}

func groupHelp(help string) {
	ui.Text(help).Style(style.FontSize(12), style.TextColor(adaptiveInk.Muted), style.LineHeight(1.45))
}

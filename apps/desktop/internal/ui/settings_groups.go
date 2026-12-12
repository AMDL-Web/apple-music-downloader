package ui

import (
	"amdl/apps/desktop/locales"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func (a *App) controlOff(f *configField) func() bool {
	return func() bool {
		_ = a.sig.revConfig.Get()
		return a.fieldOff(f) || a.Store.Config.LockedBy(f.key) != ""
	}
}

func (a *App) groupHeading(title string, fields []*configField) {
	c := ui.Current()
	ui.Row().Style(style.Gap(12), style.Padding(6, 0, 0, 0), style.Align(style.Center)).Children(func() {
		label(title).Style(style.Grow(1))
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

// Covers and lyrics share one layout. The first row defines the defaults,
// which remain editable even if only the other destination uses them.
func (a *App) outputSettings(group string, fields []*configField) {
	byKey := make(map[string]*configField, len(fields))
	for _, f := range fields {
		byKey[f.key] = f
	}
	left, right := locales.FieldLyricsTiming(), locales.FieldLyricsExtras()
	if group == "Artwork" {
		left, right = locales.FieldCoverSize(), locales.FieldCoverFormat()
	}
	const gap = 14
	ui.DynamicOn(func() bool {
		return a.pageWidth()-settingsNavWidth-2*settingsPad < 540
	}, func(compact bool) {
		width := pick[float32](compact, 136, 172)
		heading := func(s string) ui.Element {
			return ui.Text(s).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(adaptiveInk.Muted))
		}
		row := func(f *configField, format, title string, first, second *configField) {
			source := func() {
				ui.Row().Style(style.Gap(10), style.Align(style.Center), style.Grow(1)).Children(func() {
					if f != nil {
						if format != "" {
							a.lyricsSwitch(f, format, title)
						} else {
							a.fieldControl(f, a.controlOff(f))
						}
					}
					ui.Text(title).Style(style.FontSize(13), style.FontWeight(600))
				})
			}
			controls := func() {
				if first == nil {
					ui.Text(locales.FieldLyricsOriginal()).Style(style.FontSize(11.5), style.TextColor(adaptiveInk.Muted), style.LineHeight(1.45), style.Width(2*width+gap))
					return
				}
				column := func(field *configField, name string) {
					disabled := a.controlOff(field)
					ui.Column().Key(field.key).Style(style.Gap(4), ui.LiveOpacity(func() float32 {
						if disabled() {
							return 0.45
						}
						return 1
					})).Children(func() {
						if compact {
							heading(name)
						}
						a.selectField(field, disabled, width)
					})
				}
				column(first, left)
				column(second, right)
			}
			ui.Column().Key(title).Style(style.Padding(11, 0), style.Gap(8)).Children(func() {
				if compact {
					source()
				}
				ui.Row().Style(style.Gap(gap), style.Align(style.Center), style.MinHeight(32)).Children(func() {
					if !compact {
						source()
					}
					controls()
				})
			})
		}
		ui.Column().Key("fields-"+group).Style(style.Padding(4, padCard), style.Radius(radiusCard), style.Background(adaptiveInk.Raise)).Dividers(style.Rule{Width: 1, Color: adaptiveInk.Line}).Children(func() {
			if !compact {
				ui.Row().Style(style.Padding(9, 0), style.Gap(gap), style.Align(style.Center)).Children(func() {
					heading(locales.FieldLyricsOutput()).Style(style.Grow(1))
					heading(left).Style(style.Width(width))
					heading(right).Style(style.Width(width))
				})
			}
			if group == "Artwork" {
				row(nil, "", locales.FieldCoverDefault(), byKey["download.cover_size"], byKey["download.cover_format"])
				embed := byKey["download.embed_cover"]
				row(embed, "", embed.Label(), byKey["download.embed_cover_size"], byKey["download.embed_cover_format"])
				a.flacPNGWarningBanner("download.embed_cover_format")
				return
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
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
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
	ui.Column().Key("fields-"+group).Style(style.Padding(4, padCard), style.Radius(radiusCard), style.Background(adaptiveInk.Raise)).Children(func() {
		ui.DynamicOn(func() bool { return a.pageWidth()-settingsNavWidth-2*settingsPad < 620 }, func(compact bool) {
			if compact {
				for _, f := range fields {
					a.fieldRow(f)
				}
			} else {
				ui.Row().Style(style.Gap(20), style.Padding(12, 0), style.Align(style.Center)).Children(func() {
					for _, f := range fields {
						off := a.controlOff(f)
						cell := ui.Column().Key(f.key).Style(style.Grow(1), style.Basis(0), style.Gap(8), ui.LiveOpacity(func() float32 {
							if off() {
								return .45
							}
							return 1
						}))
						if f.kind != fieldSelect {
							cell.Style(style.Direction(style.Horizontal), style.Align(style.Center))
						} else {
							cell.Style(style.Align(style.Stretch))
						}
						cell.Children(func() {
							if f.kind == fieldSwitch {
								a.fieldControl(f, off)
							}
							lbl := ui.Text(f.Label()).Style(style.FontSize(12.5), style.FontWeight(600))
							if f.kind != fieldSelect {
								lbl.Style(style.Grow(1))
							}
							if f.kind == fieldSelect {
								a.selectField(f, off, -1)
							} else if f.kind != fieldSwitch {
								a.fieldControl(f, off)
							}
						})
					}
				})
				for _, f := range fields {
					if help := f.Help(); help != "" {
						groupHelp(help)
					}
					if f.key == "download.lossless_format" {
						a.flacPNGWarningBanner(f.key)
						a.flacMigrationPromptBanner(f)
					}
				}
				a.groupFieldStatus(fields)
			}
			if group == "Library" {
				groupHelp(locales.FieldGroupSyncHint())
			}
		})
	})
}

func groupHelp(help string) {
	ui.Text(help).Style(style.FontSize(11.5), style.TextColor(adaptiveInk.Faint), style.Padding(0, 0, 8, 0))
}

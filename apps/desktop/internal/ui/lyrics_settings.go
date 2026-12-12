package ui

import (
	"slices"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/locales"
)

// Each row is one destination. LRC and TTML share the lyrics_files key, but
// only LRC has editable timing and extra lines.
func (a *App) lyricsSettings(fields []*configField) {
	byKey := make(map[string]*configField, len(fields))
	for _, f := range fields {
		byKey[f.key] = f
	}
	embed, files := byKey["download.embed_lyrics"], byKey["download.lyrics_files"]
	c := ui.Current()
	ui.Row().Style(style.Gap(12), style.Padding(6, 0, 0, 0), style.Align(style.Center)).Children(func() {
		label(locales.FieldGroupLyrics()).Style(style.Grow(1))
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
	const gap = 14
	ui.DynamicOn(func() bool {
		return a.pageWidth()-settingsNavWidth-2*settingsPad < 540
	}, func(compact bool) {
		width := pick[float32](compact, 136, 172)
		heading := func(s string) ui.Element {
			return ui.Text(s).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(adaptiveInk.Muted))
		}
		row := func(f *configField, format, title string, timing, extras *configField) {
			source := func() {
				ui.Row().Style(style.Gap(10), style.Align(style.Center), style.Grow(1)).Children(func() {
					a.lyricsSwitch(f, format, title)
					ui.Text(title).Style(style.FontSize(13), style.FontWeight(600))
				})
			}
			controls := func() {
				if timing == nil {
					ui.Text(locales.FieldLyricsOriginal()).Style(style.FontSize(11.5), style.TextColor(adaptiveInk.Muted), style.LineHeight(1.45), style.Width(2*width+gap))
					return
				}
				column := func(field *configField, name string) {
					disabled := func() bool {
						_ = a.sig.revConfig.Get()
						return a.fieldOff(field) || a.Store.Config.LockedBy(field.key) != ""
					}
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
				column(timing, locales.FieldLyricsTiming())
				column(extras, locales.FieldLyricsExtras())
			}
			ui.Column().Key(f.key+format).Style(style.Padding(11, 0), style.Gap(8)).Children(func() {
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
		ui.Column().Key("fields-Lyrics").Style(style.Padding(4, padCard), style.Radius(radiusCard), style.Background(adaptiveInk.Raise)).Dividers(style.Rule{Width: 1, Color: adaptiveInk.Line}).Children(func() {
			if !compact {
				ui.Row().Style(style.Padding(9, 0), style.Gap(gap), style.Align(style.Center)).Children(func() {
					heading(locales.FieldLyricsOutput()).Style(style.Grow(1))
					heading(locales.FieldLyricsTiming()).Style(style.Width(width))
					heading(locales.FieldLyricsExtras()).Style(style.Width(width))
				})
			}
			row(embed, "", embed.Label(), byKey["download.lyrics_timing"], byKey["download.lyrics_extras"])
			row(files, "lrc", locales.FieldLyricsLRC(), byKey["download.lyrics_file_timing"], byKey["download.lyrics_file_extras"])
			row(files, "ttml", locales.FieldLyricsTTML(), nil, nil)
		})
	})
	a.lyricsFieldStatus(fields)
}

func (a *App) lyricsSwitch(f *configField, format, title string) {
	read := func() bool {
		v := a.configVal(f.key)
		if format != "" {
			return slices.Contains(strs(v), format)
		}
		return v == true
	}
	on := ui.NewSignal(ui.Untrack(read))
	ui.Watch(read, func(v, _ bool) { on.Set(v) })
	off := func() bool {
		_ = a.sig.revConfig.Get()
		return a.Store.Config.LockedBy(f.key) != "" || a.Store.Config.Saving[f.key]
	}
	toggle(f.key+format, on, title).Disabled(off).OnChange(func() {
		var next any = on.Peek()
		if format != "" {
			next = f.withOption(strs(a.Store.Config.Value(f.key)), format, on.Peek())
		}
		a.Store.SetConfig(f.key, next)
		a.Sync()
	})
}

// Surface a shared file lock or save failure once, even when it affects both switches.
func (a *App) lyricsFieldStatus(fields []*configField) {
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
			return a.Store.Config.Failed[f.key]
		}
		ui.Show(func() bool { return errMsg() != "" }, func() {
			ui.Text(func() string { return f.Label() + " · " + errMsg() }).Style(style.FontSize(12), style.TextColor(adaptiveInk.Bad), a.revealMotion())
		})
	}
}

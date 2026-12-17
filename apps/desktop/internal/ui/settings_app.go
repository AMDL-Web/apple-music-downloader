package ui

import (
	"fmt"
	"math"
	"runtime"
	"time"

	"github.com/egoist/mygo/i18n"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/cliinstall"
	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/shell"
	"amdl/apps/desktop/internal/updater"
	"amdl/apps/desktop/locales"
	"amdl/internal/buildinfo"
	"amdl/internal/fontpack"
)

// The app's own settings: where downloads run, and how the app looks and
// tells. A switch applies at once; a remote server address applies with its
// button, since applying it connects again; the other mode opens the setup
// screen.

func (a *App) connectionSettings() {
	if a.BrowserConsole {
		ui.Column().Style(style.Gap(10)).Children(func() {
			ui.Row().Style(style.Gap(12), style.Padding(12, 16), style.Radius(radiusControl), style.BorderWidth(1), style.BorderColor(adaptiveInk.Line), style.Align(style.Center)).Children(func() {
				ui.Text(locales.SettingsModeRemote()).Style(style.FontSize(13), style.FontWeight(600), style.Grow(1))
				metaText(hostOf(a.Settings.RemoteURL), 12).Style(style.TextColor(adaptiveInk.Muted), style.SingleLine(true), style.Ellipsis("…"))
			})
			if a.SwitchToClassicConsole != nil {
				ui.Row().Style(style.Gap(12), style.Padding(12, 16), style.Radius(radiusControl), style.BorderWidth(1), style.BorderColor(adaptiveInk.Line), style.Align(style.Center)).Children(func() {
					ui.Column().Style(style.Grow(1), style.Shrink(1), style.Gap(3)).Children(func() {
						ui.Text(locales.SettingsWebConsoleTitle()).Style(style.FontSize(13), style.FontWeight(600))
						ui.Text(locales.SettingsWebConsoleBetaHelp()).Style(style.FontSize(11.5), style.TextColor(adaptiveInk.Faint), style.LineHeight(1.45))
					})
					button(buttonPlain, locales.ActionSwitchClassicConsole(), nil).Style(style.NoShrink(true)).OnClick(func() {
						a.SwitchToClassicConsole()
					})
				})
			}
		})
		return
	}
	c := ui.Current()
	f := &a.set
	d := &f.draft
	if d.Mode != a.Settings.Mode {
		d.Mode, f.checks = a.Settings.Mode, nil
	}
	f.ensureSignals()
	f.remoteURLSig = ui.NewSignal(d.RemoteURL)

	ui.WatchFunc(func() struct{} {
		_ = a.sig.revSettingsForm.Get()
		_ = a.sig.appRuntime.Get()
		return struct{}{}
	}, func(_, _ struct{}) {
		if d.Mode != a.Settings.Mode {
			d.Mode, f.checks = a.Settings.Mode, nil
		}
		f.remoteURLSig.Set(d.RemoteURL)
	}, nil)

	modeSel := ui.NewSelector(ui.NewMemo(func() mode.Kind {
		_ = a.sig.revSettingsForm.Get()
		_ = a.sig.appRuntime.Get()
		return d.Mode
	}))

	ui.Column().Style(style.Gap(10)).Children(func() {
		ui.Row().Style(style.Gap(14)).Children(func() {
			modeCard := func(m mode.Kind, ic *ui.SVG, title string) {
				off := a.Demo && m == mode.Standalone
				isOn := func() bool {
					return modeSel.Is(m)
				}
				attrs := []style.Attr{
					style.Grow(1), style.Basis(0), style.Padding(padCard), style.Gap(8),
					style.Radius(radiusCard), style.BorderWidth(1), style.Background(adaptiveInk.Raise),
					style.Direction(style.Vertical), style.Align(style.Start), style.Justify(style.Start),
					style.BorderColor(adaptiveInk.Line2),
					style.When(isOn, style.BorderColor(adaptiveInk.Accent)),
				}
				if off {
					attrs = append(attrs, style.Opacity(0.5))
				} else {
					attrs = append(attrs, style.Cursor(style.CursorPointer))
				}
				cardEl := ui.ButtonBase().Key(string(m)).Disabled(off).Label(title).Style(attrs...)
				cardEl.OnClick(func() {
					if d.Mode != m {
						a.OpenSetup(m)
					}
				})
				cardEl.Children(func() {
					ui.Icon(ic).Style(style.AlignSelf(style.Start), style.FontSize(22), style.TextColor(func() style.Color {
						if isOn() {
							return adaptiveInk.Accent
						}
						return adaptiveInk.Muted
					}))
					ui.Text(title).Style(style.FontSize(14), style.FontWeight(650))
					if off {
						ui.Text(locales.SetupDemoNoLocal()).Style(style.FontSize(12), style.TextColor(adaptiveInk.Muted))
					}
				})
			}
			modeCard(mode.Remote, icServer, locales.SettingsModeRemote())
			modeCard(mode.Standalone, icLaptop, locales.SidebarThisComputer())
		})
	})

	ui.Show(func() bool {
		_ = a.sig.revSettingsForm.Get()
		_ = a.sig.appRuntime.Get()
		return d.Mode != ""
	}, func() {
		actionRow(locales.SettingsSetupChecks(), locales.ActionCheckSetupEllipsis(), func() { a.OpenSetup(a.Settings.Mode) })

		ui.Show(func() bool {
			_ = a.sig.revSettingsForm.Get()
			_ = a.sig.appRuntime.Get()
			here := d.Mode == mode.Standalone && a.Settings.Mode == mode.Standalone
			return a.Act.Shared() != "" && here
		}, func() {
			ui.Row().Style(style.Padding(10, 14), style.Gap(10), style.Radius(radiusControl), style.Background(adaptiveInk.AccentSoft), style.Align(style.Start), a.revealMotion()).Children(func() {
				ui.Icon(icLaptop).Style(style.AlignSelf(style.Start), style.FontSize(16), style.TextColor(adaptiveInk.Accent))
				ui.Column().Style(style.Grow(1), style.Shrink(1), style.Gap(3)).Children(func() {
					ui.Text(locales.SettingsUsingSharedTitle()).Style(style.FontSize(12.5), style.FontWeight(650))
					ui.Text(func() string {
						_ = a.sig.revSettingsForm.Get()
						_ = a.sig.appRuntime.Get()
						return locales.SettingsUsingSharedSub(a.Act.Shared())
					}).Style(style.FontSize(12), style.TextColor(adaptiveInk.Muted), style.LineHeight(1.5))
				})
			})
		})
		// A test that answers quickly shows no Testing…, no grey button and no
		// dimmed results: they would only flash.
		slowFn := func() bool {
			_ = a.sig.revSettingsForm.Get()
			_ = a.sig.appRuntime.Get()
			return a.waited(f.testing, f.testFrom)
		}

		ui.Show(func() bool {
			_ = a.sig.revSettingsForm.Get()
			_ = a.sig.appRuntime.Get()
			return d.Mode == mode.Remote
		}, func() {
			card().Style(style.Gap(14)).Children(func() {
				ui.Column().Style(style.Gap(6)).Children(func() {
					ui.Text(locales.SettingsServerAddress()).Style(style.FontSize(12), style.FontWeight(600))
					ui.Row().Style(style.Gap(8)).Children(func() {
						in := field("addr-remote", f.remoteURLSig, "http://192.168.3.5:18570", true)
						in.OnChange(func() {
							d.RemoteURL = f.remoteURLSig.Peek()
							f.checks = nil
							a.Sync()
						})
						ui.DynamicOn(slowFn, func(slow bool) {
							text := locales.ActionTestConnection()
							if slow {
								text = locales.ActionTesting()
							}
							buttonRooms(buttonPlain, text, nil, false, locales.ActionTestConnection(), locales.ActionTesting()).Disabled(func() bool {
								return slowFn() || f.remoteURLSig.Get() == ""
							}).OnClick(func() {
								addr := f.remoteURLSig.Peek()
								if !f.testing && addr != "" {
									a.runTest(addr, c.Now())
								}
							})
						})
					})
				})
				ui.Show(func() bool {
					_ = a.sig.revSettingsForm.Get()
					_ = a.sig.appRuntime.Get()
					return len(f.checks) > 0
				}, func() {
					ui.Column().Style(a.revealMotion(), ui.LiveOpacity(func() float32 {
						if slowFn() {
							return 0.5
						}
						return 1
					})).Children(func() {
						ui.Dynamic(func() {
							_ = a.sig.revSettingsForm.Get()
							_ = a.sig.appRuntime.Get()
							if len(f.checks) > 0 {
								a.checkList(f.checks)
							}
						})
					})
				})
			})
			changedFn := func() bool {
				_ = a.sig.revSettingsForm.Get()
				_ = a.sig.appRuntime.Get()
				return f.remoteURLSig.Get() != a.Settings.RemoteURL
			}
			ui.Row().Style(style.Gap(10), style.Align(style.Center)).Children(func() {
				button(buttonPrimary, locales.ActionApply(), nil).Disabled(func() bool {
					return !changedFn()
				}).OnClick(func() {
					d.RemoteURL = f.remoteURLSig.Peek()
					next := a.Settings
					next.RemoteURL = d.RemoteURL
					a.Act.ApplySettings(next)
					a.Sync()
				})
				ui.Show(changedFn, func() {
					ui.Text(locales.SettingsApplyNote()).Style(style.FontSize(11.5), style.TextColor(adaptiveInk.Faint))
				})
			})
		})

	})
}

func (a *App) runTest(addr string, now time.Time) {
	f := &a.set
	f.testing, f.tested, f.testFrom = true, addr, now
	a.Sync()
	a.Act.TestServer(addr, func(checks []mode.Check) {
		if f.tested == addr {
			f.testing, f.checks = false, checks
			a.Sync()
		}
	})
}

func (a *App) checkList(checks []mode.Check) {
	allOK := true
	for _, ch := range checks {
		allOK = allOK && ch.OK
	}
	bg := adaptiveInk.OKSoft
	if !allOK {
		bg = adaptiveInk.BadSoft
	}
	ui.Column().Style(style.Padding(4, 14), style.Radius(radiusControl), style.Background(bg)).Dividers(style.Rule{Width: 1, Color: adaptiveInk.Line}).Children(func() {
		for i, ch := range checks {
			ui.Row().Key(i).Style(style.Gap(10), style.Padding(7, 0, 7, 0), style.Align(style.Center)).Children(func() {
				ic, col := icCheck, adaptiveInk.OK
				if !ch.OK {
					ic, col = icCross, adaptiveInk.Bad
				}
				ui.Icon(ic).Style(style.FontSize(14), style.TextColor(col))
				ui.Text(ch.Text).Style(style.FontSize(12.5), style.Grow(1), style.Shrink(1))
				note := ch.Note
				if ch.Taken > 0 {
					if note != "" {
						note += " · "
					}
					note += fmt.Sprintf("%d ms", ch.Taken.Round(time.Millisecond).Milliseconds())
				}
				metaText(note, 11).Style(style.TextColor(adaptiveInk.Faint))
			})
		}
	})
}

func (a *App) appearanceSettings() {
	f := &a.set
	f.ensureSignals()
	ui.Watch(func() int {
		_ = a.sig.revSettingsForm.Get()
		_ = a.sig.appRuntime.Get()
		for i, n := range themeNames {
			if n == a.Settings.Theme {
				return i
			}
		}
		return 0
	}, func(idx, _ int) {
		f.theme = idx
		f.themeSig.Set(idx)
	})
	ui.Row().Style(style.Gap(12), style.Padding(12, 16), style.Radius(radiusControl), style.BorderWidth(1), style.BorderColor(adaptiveInk.Line), style.Align(style.Center)).Children(func() {
		ui.Text(locales.SettingsThemeLabel()).Style(style.FontSize(13), style.FontWeight(600), style.Grow(1))
		track, _ := segmented("theme", f.themeSig, []string{locales.SettingsThemeSystem(), locales.SettingsThemeLight(), locales.SettingsThemeDark()}, nil)
		track.OnChange(func() {
			idx := f.themeSig.Peek()
			f.theme = idx
			next := a.Settings
			next.Theme = themeNames[idx]
			f.draft.Theme = next.Theme
			a.Act.ApplySettings(next)
			a.Sync()
		})
	})
	a.themeSettingsBlock()
	a.languageSettingRow()
	a.fontSettingRow()
	a.notifySettingRow()
	if !a.BrowserConsole && runtime.GOOS != "js" {
		a.cliSettingRow()
	}
	ui.Show(func() bool {
		_ = a.sig.revSettingsForm.Get()
		_ = a.sig.appRuntime.Get()
		return a.Settings.Mode == mode.Standalone
	}, func() {
		awakeSig := ui.NewSignal(a.Settings.KeepAwake)
		ui.Watch(func() bool {
			_ = a.sig.revSettingsForm.Get()
			_ = a.sig.appRuntime.Get()
			return a.Settings.KeepAwake
		}, func(v, _ bool) {
			awakeSig.Set(v)
		})
		settingRow("awake", awakeSig, locales.SettingsKeepAwakeTitle(), locales.SettingsKeepAwakeHelp()).OnChange(func() {
			next := a.Settings
			next.KeepAwake = awakeSig.Peek()
			a.Act.ApplySettings(next)
			a.Sync()
		})
	})
}

func formatFontMB(bytes int64) string {
	if bytes <= 0 {
		return "0 MB"
	}
	mb := float64(bytes) / (1 << 20)
	if mb >= 10 {
		return fmt.Sprintf("%.0f MB", mb)
	}
	return fmt.Sprintf("%.1f MB", mb)
}

func fontPackHelpCopy(st fontpack.Status) string {
	total := st.TotalBytes
	if total <= 0 {
		total = fontpack.TotalSize(st.Format)
	}
	switch st.State {
	case fontpack.StateDownloading:
		if total > 0 && st.DownloadedBytes > 0 && st.DownloadedBytes < total {
			return locales.SettingsFontDownloadingHelp(formatFontMB(st.DownloadedBytes), formatFontMB(total))
		}
		if total > 0 && st.DownloadedBytes >= total {
			return locales.SettingsFontLoadingHelp()
		}
		return locales.SettingsFontDownloading()
	case fontpack.StateReady:
		if st.SystemInstalled {
			return locales.SettingsFontSystemDetectedHelp()
		}
		size := st.InstalledBytes
		if size <= 0 {
			size = total
		}
		return locales.SettingsFontInstalledHelp(formatFontMB(size))
	default:
		return locales.SettingsFontDownloadHelp(formatFontMB(total))
	}
}

func (a *App) fontSettingRow() {
	type fontRowKey struct {
		state           fontpack.State
		format          fontpack.Format
		systemInstalled bool
		totalBytes      int64
		installedBytes  int64
		fontPref        string
	}
	readStatus := func() fontpack.Status {
		_ = a.sig.revSettingsForm.Get()
		_ = a.sig.appRuntime.Get()
		if a.Act == nil {
			return fontpack.Status{State: fontpack.StateUnavailable}
		}
		return a.Act.FontPackStatus()
	}
	readKey := func() fontRowKey {
		st := readStatus()
		return fontRowKey{
			state:           st.State,
			format:          st.Format,
			systemInstalled: st.SystemInstalled,
			totalBytes:      st.TotalBytes,
			installedBytes:  st.InstalledBytes,
			fontPref:        a.Settings.Font,
		}
	}

	ui.Show(func() bool {
		return readStatus().State != fontpack.StateUnavailable
	}, func() {
		fontSig := ui.NewSignal(0)
		ui.Watch(func() int {
			_ = a.sig.revSettingsForm.Get()
			_ = a.sig.appRuntime.Get()
			if a.Settings.Font == "plex" {
				return 1
			}
			return 0
		}, func(idx, _ int) {
			fontSig.Set(idx)
		})

		ui.Column().Key("ui-font-row").Style(style.Radius(radiusControl), style.BorderWidth(1), style.BorderColor(adaptiveInk.Line)).Children(func() {
			ui.Row().Style(style.Gap(12), style.Padding(12, 16), style.Align(style.Center)).Children(func() {
				ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(3)).Children(func() {
					ui.Text(locales.SettingsFontLabel()).Style(style.FontSize(13), style.FontWeight(600))
					ui.Text(func() string {
						return fontPackHelpCopy(readStatus())
					}).Style(style.FontSize(11.5), style.TextColor(adaptiveInk.Faint), style.LineHeight(1.45), style.SingleLine(true), style.Ellipsis("…"))
				})
				ui.Row().Style(style.Gap(8), style.MinHeight(32), style.Align(style.Center), style.NoShrink(true)).Children(func() {
					ui.DynamicOn(readKey, func(k fontRowKey) {
						if k.state == fontpack.StateReady {
							track, _ := segmented("ui-font", fontSig, []string{locales.SettingsFontSystem(), locales.SettingsFontPlex()}, nil)
							track.OnChange(func() {
								idx := fontSig.Peek()
								next := a.Settings
								if idx == 1 {
									next.Font = "plex"
								} else {
									next.Font = ""
								}
								a.Act.ApplySettings(next)
								a.Sync()
							})
							if !k.systemInstalled {
								button(buttonPlain, locales.ActionRemove(), nil).OnClick(func() {
									if a.Act != nil {
										a.Act.UninstallFontPack()
									}
								})
							}
							return
						}
						downloading := k.state == fontpack.StateDownloading
						btnLabel := locales.ActionDownload()
						switch k.state {
						case fontpack.StateDownloading:
							btnLabel = locales.SettingsFontDownloading()
						case fontpack.StateError:
							btnLabel = locales.ActionRetry()
						}
						buttonRooms(
							buttonPlain, btnLabel, nil, downloading,
							locales.ActionDownload(),
							locales.SettingsFontDownloading(),
							locales.ActionRetry(),
						).Disabled(downloading).OnClick(func() {
							if a.Act != nil && !downloading {
								a.Act.InstallFontPack()
							}
						})
					})
				})
			})
			ui.Show(func() bool {
				st := readStatus()
				return st.State == fontpack.StateError && st.Error != ""
			}, func() {
				ui.Row().Style(style.Padding(0, 16, 12, 16), a.revealMotion()).Children(func() {
					ui.Text(func() string {
						return readStatus().Error
					}).Style(style.FontSize(11.5), style.TextColor(adaptiveInk.Bad), style.LineHeight(1.4), style.SingleLine(true), style.Ellipsis("…"))
				})
			})
		})
	})
}

func (a *App) notifySettingRow() {
	f := &a.set
	if a.NotifyPermission != nil {
		readPerm := func() shell.NotifyPermission {
			_ = a.sig.revSettingsForm.Get()
			_ = a.sig.appRuntime.Get()
			return a.NotifyPermission()
		}
		initOn := a.Settings.Notify && a.NotifyPermission() == shell.NotifyPermGranted
		notifySig := ui.NewSignal(initOn)
		ui.Watch(func() bool {
			perm := readPerm()
			return a.Settings.Notify && perm == shell.NotifyPermGranted
		}, func(v, _ bool) {
			notifySig.Set(v)
		})
		disabledFn := func() bool { return !readPerm().Available() }
		helpFn := func() string { return webNotifyHelp(readPerm()) }
		settingRowDynamic("notify", notifySig, locales.SettingsNotifyTitle(), helpFn, disabledFn).OnChange(func() {
			on := notifySig.Peek()
			if !on {
				next := a.Settings
				next.Notify = false
				f.draft.Notify = false
				a.Act.ApplySettings(next)
				a.Sync()
				return
			}
			perm := a.NotifyPermission()
			if perm == shell.NotifyPermGranted {
				next := a.Settings
				next.Notify = true
				f.draft.Notify = true
				a.Act.ApplySettings(next)
				a.Sync()
				return
			}
			if perm != shell.NotifyPermPrompt || a.RequestNotifyPermission == nil {
				notifySig.Set(false)
				a.Sync()
				return
			}
			// Keep toggle off until the browser grants permission, while
			// requesting permission synchronously inside this click gesture.
			notifySig.Set(false)
			a.RequestNotifyPermission(func(res shell.NotifyPermission) {
				granted := res == shell.NotifyPermGranted
				notifySig.Set(granted)
				if granted {
					next := a.Settings
					next.Notify = true
					f.draft.Notify = true
					a.Act.ApplySettings(next)
				}
				a.Sync()
			})
		})
		return
	}
	notifySig := ui.NewSignal(a.Settings.Notify)
	ui.Watch(func() bool {
		_ = a.sig.revSettingsForm.Get()
		_ = a.sig.appRuntime.Get()
		return a.Settings.Notify
	}, func(v, _ bool) {
		notifySig.Set(v)
	})
	notifyHelp := ""
	if runtime.GOOS == "darwin" {
		notifyHelp = locales.SettingsNotifyMacHelp()
	}
	settingRow("notify", notifySig, locales.SettingsNotifyTitle(), notifyHelp).OnChange(func() {
		on := notifySig.Peek()
		next := a.Settings
		next.Notify = on
		f.draft.Notify = on
		a.Act.ApplySettings(next)
		a.Sync()
	})
}

func webNotifyHelp(perm shell.NotifyPermission) string {
	switch perm {
	case shell.NotifyPermGranted:
		return locales.SettingsNotifyWebGrantedHelp()
	case shell.NotifyPermPrompt:
		return locales.SettingsNotifyWebPromptHelp()
	case shell.NotifyPermDenied:
		return locales.SettingsNotifyWebDeniedHelp()
	case shell.NotifyPermInsecure:
		return locales.SettingsNotifyWebInsecureHelp()
	default:
		return locales.SettingsNotifyWebUnsupportedHelp()
	}
}

type languageChoice struct {
	tag   string
	label string
}

func languageChoices() []languageChoice {
	return []languageChoice{
		{tag: "", label: locales.SettingsLanguageSystem()},
		{tag: "en", label: "English"},
		{tag: "zh-Hans", label: "简体中文"},
		{tag: "zh-Hant", label: "繁體中文"},
		{tag: "ja", label: "日本語"},
	}
}

func (a *App) languageSettingRow() {
	choices := languageChoices()
	resolveLabel := func() string {
		chosen := ""
		if a.Act != nil {
			chosen = a.Act.ChosenLocale()
		}
		cur := choices[0].label
		if chosen != "" {
			if i18n.IsPseudo(chosen) {
				cur = chosen
			} else {
				tag := chosen
				matched := false
				for _, ch := range choices {
					if ch.tag == tag {
						cur = ch.label
						matched = true
						break
					}
				}
				if !matched {
					if resolved := i18n.Match([]string{tag}, locales.Supported); resolved != "" {
						for _, ch := range choices {
							if ch.tag == resolved {
								cur = ch.label
								break
							}
						}
					}
				}
			}
		}
		return cur
	}
	initCur := resolveLabel()
	curSig := ui.NewSignal(initCur)
	ui.Watch(func() string {
		_ = a.sig.revSettingsForm.Get()
		_ = a.sig.appRuntime.Get()
		return resolveLabel()
	}, func(v, _ string) {
		curSig.Set(v)
	})
	width := float32(0)
	for _, ch := range choices {
		w := ui.ShapeText(ch.label, style.FontSize(12.5), 0).Width
		width = max(width, w)
	}
	if w := ui.ShapeText(initCur, style.FontSize(12.5), 0).Width; w > width {
		width = w
	}
	width = float32(math.Ceil(float64(width + 2*fieldPadX + 8 + 12 + 2)))
	ui.Row().Style(style.Gap(12), style.Padding(12, 16), style.Radius(radiusControl), style.BorderWidth(1), style.BorderColor(adaptiveInk.Line), style.Align(style.Center)).Children(func() {
		ui.Text(locales.SettingsLanguageLabel()).Style(style.FontSize(13), style.FontWeight(600), style.Grow(1))
		items := make([]settingsChoice, len(choices))
		for i, ch := range choices {
			items[i] = settingsChoice{ch.label, ch.label}
		}
		trigger := settingsSelect("app-language", locales.SettingsLanguageLabel(), width, curSig, items)
		trigger.OnChange(func() {
			if a.Act == nil {
				return
			}
			chosen := curSig.Peek()
			for _, ch := range choices {
				if ch.label == chosen {
					a.Act.SetLocale(ch.tag)
					a.Sync()
					break
				}
			}
		})
	})
}

type settingsChoice struct{ value, label string }

// Keep the visible control at a fixed width while the popup tracks stable
// values, including device IDs whose display names may be identical.
func settingsSelect(key, title string, width float32, curSig *ui.Signal[string], choices []settingsChoice) ui.Element {
	return settingsSelectOptions(key, title, width, curSig, ui.SelectBase(curSig), func() []settingsChoice { return choices })
}

func settingsSelectOptions(key, title string, width float32, curSig *ui.Signal[string], sel *ui.SelectParts[string], choices func() []settingsChoice) ui.Element {
	trigger := sel.Trigger.Key(key).Label(title).Style(
		style.Width(width), style.Height(32), style.Padding(0, 10, 0, 10), style.Gap(8),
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
		}).Style(style.FontSize(12.5), style.SingleLine(true), style.Shrink(1), style.MinWidth(0), style.Ellipsis("…"))
		ui.Icon(icChevron).Style(style.FontSize(12), style.TextColor(adaptiveInk.Muted))
	})
	sel.Popup(func(panel ui.Element) {
		panel.Style(
			style.MinWidth(width), style.Padding(padControl), style.Gap(1),
			style.Radius(radiusMenu), style.Background(adaptiveInk.Raise2),
			style.BorderWidth(1), style.BorderColor(adaptiveInk.Line2),
			style.Shadow(style.BoxShadow{X: 0, Y: 8, Blur: 24, Spread: 0, Color: style.RGBA(0, 0, 0, 0.3)}),
		)
		ui.For(choices, func(ch settingsChoice) settingsChoice { return ch }, func(ch settingsChoice) {
			styleSelectItem(sel.Item(ch.value), ch.label, func() bool { return curSig.Get() == ch.value })
		})
	})
	return trigger
}

func (a *App) cliSettingRow() {
	c := ui.Current()
	f := &a.set
	type cliRowKey struct {
		state      cliinstall.State
		reason     string
		target     string
		active     string
		pathDir    string
		busy       bool
		busyAction string
		copied     bool
		errMsg     string
	}
	readKey := func() cliRowKey {
		_ = a.sig.revSettingsForm.Get()
		_ = a.sig.appRuntime.Get()
		var st cliinstall.Status
		if a.Act != nil {
			st = a.Act.CLIStatus()
		}
		copied := !f.cliCopiedAt.IsZero() && c.Now().Sub(f.cliCopiedAt) < 1500*time.Millisecond
		return cliRowKey{
			state:      st.State,
			reason:     st.Reason,
			target:     st.TargetPath,
			active:     st.ActivePath,
			pathDir:    st.PathDir,
			busy:       f.cliBusy,
			busyAction: f.cliBusyAction,
			copied:     copied,
			errMsg:     f.cliErr,
		}
	}

	ui.Column().Key("cli-install-row").Style(style.Radius(radiusControl), style.BorderWidth(1), style.BorderColor(adaptiveInk.Line)).Children(func() {
		ui.DynamicOn(readKey, func(k cliRowKey) {
			helpText, warnTone := cliStatusCopy(k.state, k.reason, k.target, k.active, k.pathDir)
			ui.Row().Style(style.Gap(12), style.Padding(12, 16), style.Align(style.Center)).Children(func() {
				ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(3)).Children(func() {
					ui.Text(locales.SettingsCLITitle()).Style(style.FontSize(13), style.FontWeight(600))
					helpColor := adaptiveInk.Faint
					if warnTone {
						helpColor = adaptiveInk.Warn
					}
					ui.Text(helpText).Style(style.FontSize(11.5), style.TextColor(helpColor), style.LineHeight(1.45), style.SingleLine(true), style.Ellipsis("…"))
				})
				ui.Row().Style(style.Gap(8), style.Align(style.Center), style.NoShrink(true)).Children(func() {
					if k.state == cliinstall.StateNeedsPath && k.pathDir != "" {
						copyLabel := locales.SettingsCLICopyPath()
						if k.copied {
							copyLabel = locales.ActionCopied()
						}
						buttonRooms(buttonPlain, copyLabel, nil, false, locales.SettingsCLICopyPath(), locales.ActionCopied()).OnClick(func() {
							if a.Act != nil {
								a.Act.CopyText(fmt.Sprintf(`export PATH="%s:$PATH"`, k.pathDir))
							}
							now := c.Now()
							f.cliCopiedAt = now
							a.Sync()
							c.After(1500*time.Millisecond, func() {
								if f.cliCopiedAt.Equal(now) {
									f.cliCopiedAt = time.Time{}
									a.Sync()
								}
							})
						})
					}

					btnKind := buttonPlain
					btnLabel := locales.SettingsCLIInstall()
					disabled := k.busy || k.state == cliinstall.StateUnavailable
					switch {
					case k.busy && k.busyAction == "uninstall":
						btnLabel = locales.SettingsCLIUninstalling()
					case k.busy:
						btnLabel = locales.SettingsCLIInstalling()
					case k.state == cliinstall.StateInstalled || k.state == cliinstall.StateNeedsPath || k.state == cliinstall.StateShadowed:
						btnLabel = locales.SettingsCLIUninstall()
					case k.state == cliinstall.StateConflict:
						btnLabel = locales.SettingsCLIReplace()
					}

					buttonRooms(
						btnKind, btnLabel, nil, k.busy,
						locales.SettingsCLIInstall(),
						locales.SettingsCLIInstalling(),
						locales.SettingsCLIUninstall(),
						locales.SettingsCLIUninstalling(),
						locales.SettingsCLIReplace(),
					).Disabled(disabled).OnClick(func() {
						if a.Act == nil || f.cliBusy || k.state == cliinstall.StateUnavailable {
							return
						}
						f.cliBusy = true
						f.cliErr = ""
						if k.state == cliinstall.StateInstalled || k.state == cliinstall.StateNeedsPath || k.state == cliinstall.StateShadowed {
							f.cliBusyAction = "uninstall"
							a.Sync()
							a.Act.UninstallCLI(func(_ cliinstall.Status, errMsg string) {
								f.cliBusy = false
								f.cliBusyAction = ""
								f.cliErr = errMsg
								a.Sync()
							})
							return
						}
						f.cliBusyAction = "install"
						force := k.state == cliinstall.StateConflict
						a.Sync()
						a.Act.InstallCLI(force, func(_ cliinstall.Status, errMsg string) {
							f.cliBusy = false
							f.cliBusyAction = ""
							f.cliErr = errMsg
							a.Sync()
						})
					})
				})
			})
		})
		ui.Show(func() bool {
			_ = a.sig.revSettingsForm.Get()
			return f.cliErr != ""
		}, func() {
			ui.Row().Style(style.Padding(0, 16, 12, 16), a.revealMotion()).Children(func() {
				ui.Text(func() string {
					_ = a.sig.revSettingsForm.Get()
					return f.cliErr
				}).Style(style.FontSize(11.5), style.TextColor(adaptiveInk.Bad), style.LineHeight(1.4), style.SingleLine(true), style.Ellipsis("…"))
			})
		})
	})
}

func cliStatusCopy(state cliinstall.State, reason, target, active, pathDir string) (text string, warn bool) {
	switch state {
	case cliinstall.StateInstalled:
		return locales.SettingsCLIInstalled(target), false
	case cliinstall.StateNeedsPath:
		return locales.SettingsCLINeedsPath(pathDir), true
	case cliinstall.StateShadowed:
		return locales.SettingsCLIShadowed(active), true
	case cliinstall.StateConflict:
		return locales.SettingsCLIConflict(target), true
	case cliinstall.StateUnavailable:
		switch reason {
		case cliinstall.ReasonTranslocated:
			return locales.SettingsCLITranslocated(), true
		case cliinstall.ReasonMissingStub:
			return locales.SettingsCLIMissingStub(), false
		default:
			return locales.SettingsCLINotInstalled(), false
		}
	default:
		return locales.SettingsCLINotInstalled(), false
	}
}

func (a *App) aboutSettings() {
	info := buildinfo.Get()
	ver := updater.DisplayVersion(info.Version)
	if a.Updater != nil && a.Updater.Current != "" {
		ver = a.Updater.Current
	}
	if commit := shortCommit(info.Commit); commit != "" {
		ver += " (" + commit + ")"
	}
	ui.Column().Style(style.Gap(6)).Children(func() {
		display("AMDL", 28)
		mono(ver, 12).Style(style.TextColor(adaptiveInk.Muted))
		ui.Text(locales.AboutDesc()).Style(style.TextColor(adaptiveInk.Muted))
		ui.Text(locales.AboutLicenses()).Style(style.FontSize(12), style.TextColor(adaptiveInk.Faint))
		ui.Text(locales.AboutFontLicense()).Style(style.FontSize(12), style.TextColor(adaptiveInk.Faint))
		ui.Show(func() bool {
			_ = a.sig.revSettingsForm.Get()
			_ = a.sig.appRuntime.Get()
			return a.Act != nil && a.Act.FontPackStatus().State == fontpack.StateReady
		}, func() {
			ui.Text(locales.AboutPlexFontLicense()).Style(style.FontSize(12), style.TextColor(adaptiveInk.Faint))
		})
		if a.Dirs.Data != "" {
			metaText(locales.AboutDataDir(a.Dirs.Data), 11.5).Style(style.TextColor(adaptiveInk.Faint))
		}
		ui.Text(func() string {
			_ = a.sig.revSettingsForm.Get()
			_ = a.sig.appRuntime.Get()
			return locales.AboutWebConsole(a.consoleURL())
		}).Style(func() style.Attr {
			if isCJK() {
				return style.Of(style.FontSize(11.5), style.FontWeight(500), style.FontFeatures("tnum"), style.SingleLine(true), style.TextColor(adaptiveInk.Faint))
			}
			return style.Of(style.Font(MonoFont), style.FontSize(11.5), style.FontWeight(500), style.FontFeatures("tnum"), style.SingleLine(true), style.TextColor(adaptiveInk.Faint))
		}())
	})
}

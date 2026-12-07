package ui

import (
	"fmt"
	"math"
	"runtime"
	"strings"
	"time"

	"github.com/egoist/mygo/i18n"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/setup"
	"amdl/apps/desktop/internal/updater"
	"amdl/apps/desktop/locales"
	"amdl/internal/buildinfo"
)

// The app's own settings: where downloads run, and how the app looks and
// tells. A switch applies at once; an address applies with its button,
// since applying it connects again; the other mode opens the setup screen,
// which checks what it needs before it applies.

type connSectionKey struct {
	mode      mode.Kind
	elsewhere bool
}

func (a *App) connectionSettings(k *Tokens) {
	c := ui.Current()
	f := &a.set
	d := &f.draft
	if d.Mode != a.Settings.Mode {
		d.Mode, f.checks = a.Settings.Mode, nil
	}
	if now := a.wrapperNow(); f.wrapperBase != now {
		if d.WrapperAddress == f.wrapperBase || d.WrapperAddress == a.Settings.WrapperAddress {
			d.WrapperAddress = now
		}
		f.wrapperBase = now
	}
	f.ensureSignals()
	f.remoteURLSig = ui.NewSignal(d.RemoteURL)
	f.wrapperAddrSig = ui.NewSignal(d.WrapperAddress)
	f.uninstallOpen = ui.NewSignal(f.uninstall)
	f.purgeSig = ui.NewSignal(f.purge)
	f.switchNativeOpen = ui.NewSignal(f.switchNative)

	ui.WatchFunc(func() struct{} {
		_ = a.sig.rev.Get()
		return struct{}{}
	}, func(_, _ struct{}) {
		if d.Mode != a.Settings.Mode {
			d.Mode, f.checks = a.Settings.Mode, nil
		}
		if now := a.wrapperNow(); f.wrapperBase != now {
			if d.WrapperAddress == f.wrapperBase || d.WrapperAddress == a.Settings.WrapperAddress {
				d.WrapperAddress = now
			}
			f.wrapperBase = now
		}
		f.remoteURLSig.Set(d.RemoteURL)
		f.wrapperAddrSig.Set(d.WrapperAddress)
		f.uninstallOpen.Set(f.uninstall)
		f.purgeSig.Set(f.purge)
		f.switchNativeOpen.Set(f.switchNative)
	}, nil)

	isElsewhere := func() bool {
		here := d.Mode == mode.Standalone && a.Settings.Mode == mode.Standalone
		elsewhere := a.Settings.WrapperElsewhere
		if w := a.Store.Server.Wrapper; here && w != nil {
			elsewhere = w.Managed == nil && a.Act.Shared() == ""
		}
		return elsewhere
	}

	ui.Column().Style(style.Gap(10)).Children(func() {
		ui.Row().Style(style.Gap(14)).Children(func() {
			modeCard := func(m mode.Kind, ic *ui.SVG, title string) {
				off := a.Demo && m == mode.Standalone
				isOn := func() bool {
					_ = a.sig.rev.Get()
					return d.Mode == m
				}
				attrs := []style.Attr{
					style.Grow(1), style.Basis(0), style.Padding(padCard), style.Gap(8),
					style.Radius(radiusCard), style.BorderWidth(1), style.Background(k.Raise),
					style.Direction(style.Vertical), style.Align(style.Start), style.Justify(style.Start),
					style.BorderColor(func() style.Color {
						if isOn() {
							return k.Accent
						}
						return k.Line2
					}),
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
							return k.Accent
						}
						return k.Muted
					}))
					ui.Text(title).Style(style.FontSize(14), style.FontWeight(650))
					if off {
						ui.Text(locales.SetupDemoNoLocal()).Style(style.FontSize(12), style.TextColor(k.Muted))
					}
				})
			}
			modeCard(mode.Remote, icServer, locales.SettingsModeRemote())
			modeCard(mode.Standalone, icLaptop, locales.SidebarThisComputer())
		})
	})

	ui.Show(func() bool {
		_ = a.sig.rev.Get()
		return d.Mode != ""
	}, func() {
		actionRow(k, locales.SettingsSetupChecks(), locales.ActionCheckSetupEllipsis(), func() { a.OpenSetup(a.Settings.Mode) })

		ui.Show(func() bool {
			_ = a.sig.rev.Get()
			here := d.Mode == mode.Standalone && a.Settings.Mode == mode.Standalone
			return a.Act.Shared() != "" && here
		}, func() {
			ui.Row().Style(style.Padding(10, 14), style.Gap(10), style.Radius(radiusControl), style.Background(k.AccentSoft), style.Align(style.Start)).Children(func() {
				ui.Icon(icLaptop).Style(style.AlignSelf(style.Start), style.FontSize(16), style.TextColor(k.Accent))
				ui.Column().Style(style.Grow(1), style.Shrink(1), style.Gap(3)).Children(func() {
					ui.Text(locales.SettingsUsingSharedTitle()).Style(style.FontSize(12.5), style.FontWeight(650))
					ui.Text(func() string {
						_ = a.sig.rev.Get()
						return locales.SettingsUsingSharedSub(a.Act.Shared())
					}).Style(style.FontSize(12), style.TextColor(k.Muted), style.LineHeight(1.5))
				})
			})
		})

		// A test that answers quickly shows no Testing…, no grey button and no
		// dimmed results: they would only flash.
		slowFn := func() bool {
			_ = a.sig.rev.Get()
			return a.waited(f.testing, f.testFrom)
		}
		address := func(addrSig *ui.Signal[string], writeAddr func(string), name, help string) {
			ui.Column().Style(style.Gap(6)).Children(func() {
				ui.Text(name).Style(style.FontSize(12), style.FontWeight(600))
				ui.Row().Style(style.Gap(8)).Children(func() {
					in := field(k, "addr-"+string(d.Mode), addrSig, "http://192.168.3.5:18570", true)
					in.OnChange(func() {
						writeAddr(addrSig.Peek())
						f.checks = nil
						a.Sync()
					})
					// The button says it is testing in its own room, so the field
					// beside it keeps its width.
					ui.DynamicOn(slowFn, func(slow bool) {
						text := locales.ActionTestConnection()
						if slow {
							text = locales.ActionTesting()
						}
						buttonRoom(k, buttonPlain, text, locales.ActionTestConnection(), nil, false).Disabled(func() bool {
							return slowFn() || addrSig.Get() == ""
						}).OnClick(func() {
							addr := addrSig.Peek()
							if !f.testing && addr != "" {
								a.runTest(addr, c.Now())
							}
						})
					})
				})
				if help != "" {
					ui.Text(help).Style(style.FontSize(11.5), style.TextColor(k.Faint))
				}
			})
			// The last results stay, dimmed, until the new ones replace them,
			// so the card keeps its height.
			ui.Show(func() bool {
				_ = a.sig.rev.Get()
				return len(f.checks) > 0
			}, func() {
				ui.Column().Style(ui.LiveOpacity(func() float32 {
					if slowFn() {
						return 0.5
					}
					return 1
				})).Children(func() {
					ui.DynamicOn(func() string {
						_ = a.sig.rev.Get()
						var sb strings.Builder
						for _, ch := range f.checks {
							fmt.Fprintf(&sb, "%t:%s:%s:%d;", ch.OK, ch.Text, ch.Note, ch.Taken)
						}
						return sb.String()
					}, func(sig string) {
						if sig != "" {
							a.checkList(k, f.checks)
						}
					})
				})
			})
		}

		ui.DynamicOn(func() connSectionKey {
			_ = a.sig.rev.Get()
			if d.Mode != mode.Standalone {
				return connSectionKey{mode: d.Mode}
			}
			return connSectionKey{mode: d.Mode, elsewhere: isElsewhere()}
		}, func(key connSectionKey) {
			if key.mode != mode.Standalone {
				card(k).Style(style.Gap(14)).Children(func() {
					address(f.remoteURLSig, func(v string) { d.RemoteURL = v }, locales.SettingsServerAddress(), "")
				})
				return
			}
			// Where the wrapper runs, as the setup screen asks it: this
			// computer's guest shows how it runs and has no address to type;
			// another machine's wrapper has its address and its test. Choosing
			// the other place opens the setup screen, which checks what it
			// needs before it applies.
			placeInit := 0
			if key.elsewhere {
				placeInit = 1
			}
			placeSig := ui.NewSignal(placeInit)
			card(k).Style(style.Padding(0), style.Gap(0)).Dividers(style.Rule{Width: 1, Color: k.Line}).Children(func() {
				setupSection(k, locales.SettingsWrapper(), func() {
					track, _ := segmented(k, "settings-wrapper-place", placeSig, []string{locales.SidebarThisComputer(), locales.SettingsWrapperAnotherMachine()}, nil)
					track.OnChange(func() {
						p := placeSig.Peek()
						if (p == 1) != key.elsewhere {
							a.OpenSetup(mode.Standalone)
							a.su.elsewhere = p == 1
							if a.su.placeSig != nil {
								a.su.placeSig.Set(p)
							}
							a.Sync()
						}
					})
				})
				if !key.elsewhere {
					// Stop, Start, an update's reboot and an uninstall move the
					// guest within seconds, as the setup screen follows it.
					hidden := c.WindowHidden()
					pollTick := ui.NewSignal(uint64(0))
					var cancelPoll func()
					ui.OnCleanup(func() {
						if cancelPoll != nil {
							cancelPoll()
						}
					})
					ui.Effect(func() {
						_ = pollTick.Get()
						if cancelPoll != nil {
							cancelPoll()
							cancelPoll = nil
						}
						if !hidden.Get() {
							a.Store.WatchServerWithin(serverEvery)
							cancelPoll = c.After(serverEvery, func() {
								pollTick.Set(pollTick.Peek() + 1)
							})
						}
					})
					ui.WatchFunc(func() struct{} {
						_ = a.sig.rev.Get()
						return struct{}{}
					}, func(_, _ struct{}) {
						here := d.Mode == mode.Standalone && a.Settings.Mode == mode.Standalone
						if a.Setup != nil && a.restartsForReplacedGuest(here) {
							a.Setup.Guest.Replaced = false
							a.Act.Reconnect()
						}
					}, nil)
					a.wrapperRow(k, func() bool {
						return d.Mode == mode.Standalone && a.Settings.Mode == mode.Standalone
					})
					a.guestManageRow(k)
					return
				}
				ui.Column().Style(style.Padding(padCard), style.Gap(14)).Children(func() {
					address(f.wrapperAddrSig, func(v string) { d.WrapperAddress = v }, locales.SettingsWrapperAddress(), locales.SettingsWrapperAddressHelp())
				})
			})
		})

		ui.Show(func() bool {
			_ = a.sig.rev.Get()
			return d.Mode != mode.Standalone || isElsewhere()
		}, func() {
			changedFn := func() bool {
				_ = a.sig.rev.Get()
				return f.remoteURLSig.Get() != a.Settings.RemoteURL || f.wrapperAddrSig.Get() != a.wrapperNow()
			}
			ui.Row().Style(style.Gap(10), style.Align(style.Center)).Children(func() {
				button(k, buttonPrimary, locales.ActionApply(), nil).Disabled(func() bool {
					return !changedFn()
				}).OnClick(func() {
					d.RemoteURL = f.remoteURLSig.Peek()
					d.WrapperAddress = f.wrapperAddrSig.Peek()
					next := a.Settings
					next.RemoteURL, next.WrapperAddress = d.RemoteURL, d.WrapperAddress
					a.Act.ApplySettings(next)
					a.Sync()
				})
				ui.Show(changedFn, func() {
					ui.Text(locales.SettingsApplyNote()).Style(style.FontSize(11.5), style.TextColor(k.Faint))
				})
			})
		})

		ui.Show(func() bool {
			_ = a.sig.rev.Get()
			return d.Mode == a.Settings.Mode && a.wrapperKeyField() != nil
		}, func() {
			a.wrapperKeyCard(k)
		})

		ui.Show(func() bool {
			_ = a.sig.rev.Get()
			return d.Mode == mode.Standalone
		}, func() {
			awakeSig := ui.NewSignal(a.Settings.KeepAwake)
			ui.Watch(func() bool {
				_ = a.sig.rev.Get()
				return a.Settings.KeepAwake
			}, func(v, _ bool) {
				awakeSig.Set(v)
			})
			settingRow(k, "awake", awakeSig, locales.SettingsKeepAwakeTitle(), locales.SettingsKeepAwakeHelp()).OnChange(func() {
				next := a.Settings
				next.KeepAwake = awakeSig.Peek()
				a.Act.ApplySettings(next)
				a.Sync()
			})
		})
	})
}

// wrapperNow is the wrapper address standalone mode uses: the backend's saved
// wrapper.address once it is read, which Settings and the console change,
// else the app's own setting, which only seeds a first start and carries an
// Apply. While this computer runs its own wrapper, config.yaml holds that
// wrapper's address, and the setting is what applies after it is removed.
func (a *App) wrapperNow() string {
	managed := a.Store.Server.Wrapper != nil && a.Store.Server.Wrapper.Managed != nil
	if a.Settings.Mode == mode.Standalone && !managed {
		if v, ok := a.Store.Config.Value("wrapper.address").(string); ok && v != "" {
			return v
		}
	}
	return a.Settings.WrapperAddress
}

func (a *App) runTest(addr string, now time.Time) {
	f := &a.set
	f.testing, f.tested, f.testFrom = true, addr, now
	a.Sync()
	done := func(checks []mode.Check) {
		if f.tested == addr {
			f.testing, f.checks = false, checks
			a.Sync()
		}
	}
	if f.draft.Mode == mode.Standalone {
		a.Act.TestWrapper(addr, done)
	} else {
		a.Act.TestServer(addr, done)
	}
}

func (a *App) checkList(k *Tokens, checks []mode.Check) {
	allOK := true
	for _, ch := range checks {
		allOK = allOK && ch.OK
	}
	bg := k.OKSoft
	if !allOK {
		bg = k.BadSoft
	}
	ui.Column().Style(style.Padding(4, 14), style.Radius(radiusControl), style.Background(bg)).Dividers(style.Rule{Width: 1, Color: k.Line}).Children(func() {
		for i, ch := range checks {
			ui.Row().Key(i).Style(style.Gap(10), style.Padding(7, 0, 7, 0), style.Align(style.Center)).Children(func() {
				ic, col := icCheck, k.OK
				if !ch.OK {
					ic, col = icCross, k.Bad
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
				metaText(note, 11).Style(style.TextColor(k.Faint))
			})
		}
	})
}

func (a *App) appearanceSettings(k *Tokens) {
	f := &a.set
	f.ensureSignals()
	ui.Watch(func() int {
		_ = a.sig.rev.Get()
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
	ui.Row().Style(style.Gap(12), style.Padding(12, 16), style.Radius(radiusControl), style.BorderWidth(1), style.BorderColor(k.Line), style.Align(style.Center)).Children(func() {
		ui.Text(locales.SettingsThemeLabel()).Style(style.FontSize(13), style.FontWeight(600), style.Grow(1))
		track, _ := segmented(k, "theme", f.themeSig, []string{locales.SettingsThemeSystem(), locales.SettingsThemeLight(), locales.SettingsThemeDark()}, nil)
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
	a.languageSettingRow(k)
	notifySig := ui.NewSignal(a.Settings.Notify)
	ui.Watch(func() bool {
		_ = a.sig.rev.Get()
		return a.Settings.Notify
	}, func(v, _ bool) {
		notifySig.Set(v)
	})
	notifyHelp := ""
	if runtime.GOOS == "darwin" {
		notifyHelp = locales.SettingsNotifyMacHelp()
	}
	settingRow(k, "notify", notifySig, locales.SettingsNotifyTitle(), notifyHelp).OnChange(func() {
		on := notifySig.Peek()
		next := a.Settings
		next.Notify = on
		f.draft.Notify = on
		a.Act.ApplySettings(next)
		a.Sync()
	})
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

func (a *App) languageSettingRow(k *Tokens) {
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
		_ = a.sig.rev.Get()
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
	ui.Row().Style(style.Gap(12), style.Padding(12, 16), style.Radius(radiusControl), style.BorderWidth(1), style.BorderColor(k.Line), style.Align(style.Center)).Children(func() {
		ui.Text(locales.SettingsLanguageLabel()).Style(style.FontSize(13), style.FontWeight(600), style.Grow(1))
		sel := ui.SelectBase(curSig)
		trigger := sel.Trigger.Key("app-language").Label(locales.SettingsLanguageLabel()).Style(
			style.Width(width), style.Height(32), style.Padding(0, 10, 0, 10), style.Gap(8),
			style.Radius(radiusControl), style.Background(k.Raise2), style.BorderWidth(1),
			style.BorderColor(func() style.Color {
				if sel.Open() {
					return k.Accent
				}
				return k.Line2
			}),
			style.Align(style.Center), style.Justify(style.SpaceBetween),
			style.Cursor(style.CursorPointer),
		)
		trigger.Children(func() {
			ui.Text(curSig).Style(style.FontSize(12.5), style.SingleLine(true))
			ui.Icon(icChevron).Style(style.FontSize(12), style.TextColor(k.Muted))
		})
		sel.Popup(func(panel ui.Element) {
			panel.Style(
				style.MinWidth(width), style.Padding(padControl), style.Gap(1),
				style.Radius(radiusMenu), style.Background(k.Raise2),
				style.BorderWidth(1), style.BorderColor(k.Line2),
				style.Shadow(style.BoxShadow{X: 0, Y: 8, Blur: 24, Spread: 0, Color: style.RGBA(0, 0, 0, 0.3)}),
			)
			for _, choice := range choices {
				ch := choice
				item := sel.Item(ch.label).Style(
					style.Height(28), style.Padding(0, 10, 0, 10),
					style.Radius(radiusControl), style.Align(style.Center),
					style.Cursor(style.CursorPointer),
					style.Checked(style.Background(k.Raise)),
					style.Focused(style.Background(k.Accent)),
				)
				item.Children(func() {
					ui.Text(ch.label).Style(
						style.FontSize(12.5),
						style.TextColor(func() style.Color {
							if item.Focused() {
								return k.AccentInk
							}
							return k.Fg
						}),
						style.SingleLine(true),
					)
				})
			}
		})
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

func (a *App) aboutSettings(k *Tokens) {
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
		mono(ver, 12).Style(style.TextColor(k.Muted))
		ui.Text(locales.AboutDesc()).Style(style.TextColor(k.Muted))
		ui.Text(locales.AboutLicenses()).Style(style.FontSize(12), style.TextColor(k.Faint))
		ui.Text(locales.AboutFontLicense()).Style(style.FontSize(12), style.TextColor(k.Faint))
		metaText(locales.AboutDataDir(a.Dirs.Data), 11.5).Style(style.TextColor(k.Faint))
		ui.Text(func() string {
			_ = a.sig.rev.Get()
			return locales.AboutWebConsole(a.consoleURL())
		}).Style(func() style.Attr {
			if isCJK() {
				return style.Of(style.FontSize(11.5), style.FontWeight(500), style.FontFeatures("tnum"), style.SingleLine(true), style.TextColor(k.Faint))
			}
			return style.Of(style.Font(MonoFont), style.FontSize(11.5), style.FontWeight(500), style.FontFeatures("tnum"), style.SingleLine(true), style.TextColor(k.Faint))
		}())
	})
}

// guestManageRow is this computer's installed wrapper runtime or guest: its
// build, an update when a newer one is pinned, switching to native when
// available, stop, and uninstall. One not installed, or being downloaded,
// shows as the setup screen shows it.
func (a *App) guestManageRow(k *Tokens) {
	c := ui.Current()
	s := a.Setup
	if s == nil {
		return
	}
	ui.Effect(func() {
		_ = a.sig.rev.Get()
		if s.Guest.State == setup.Unchecked {
			s.Check()
			if s.Guest.State != setup.Unchecked {
				c.After(0, a.Sync)
			}
		}
		if s.Guest.State == setup.Ready && !s.Guest.Removing {
			s.CheckGuestUpdate()
		}
	})
	type guestManageKey struct {
		mode      string
		title     string
		status    string
		state     setup.State
		mono      bool
		nativeBtn bool
		updateBtn bool
		running   bool
	}
	ui.DynamicOn(func() guestManageKey {
		_ = a.sig.rev.Get()
		g := s.Guest
		title := locales.GuestTitle()
		if g.Installed.NativeLite() || s.Native {
			title = locales.GuestRuntimeTitle()
		}
		switch {
		case g.Removing:
			return guestManageKey{mode: "removing", title: title}
		case g.State != setup.Ready:
			return guestManageKey{mode: "guest"}
		}
		status, state := guestStatus(g)
		w := a.Store.Server.Wrapper
		running := w != nil && w.Managed != nil && w.Managed.Mode != "stopped"
		return guestManageKey{
			mode:      "ready",
			title:     title,
			status:    status,
			state:     state,
			mono:      !g.NeedsUpdate() && !g.UpdateAvailable(),
			nativeBtn: g.NativeAvailable(s.NativeHost()),
			updateBtn: g.UpdateAvailable(),
			running:   running,
		}
	}, func(gk guestManageKey) {
		switch gk.mode {
		case "removing":
			setupRow(k, "guest", setup.Working, gk.title, locales.GuestRemoving(), false, nil, func() { ui.ProgressBar(-1).Style(style.Height(6)) })
			return
		case "guest":
			a.guestRow(k)
			return
		}
		setupRow(k, "guest", gk.state, gk.title, gk.status, gk.mono, func() {
			if gk.nativeBtn {
				button(k, buttonPlain, locales.ActionSwitchToNativeEllipsis(), nil).OnClick(func() {
					a.set.switchNative = true
					a.set.switchNativeOpen.Set(true)
					a.Sync()
				})
			}
			if gk.updateBtn {
				button(k, buttonPlain, locales.ActionUpdate(), nil).OnClick(func() {
					s.UpdateGuest()
					a.Sync()
				})
			}
			if gk.running {
				button(k, buttonPlain, locales.ActionStop(), nil).OnClick(func() {
					_ = s.StopGuest() // a failure shows as the wrapper still serving
					a.Store.WatchServerWithin(0)
					a.Sync()
				})
			}
			button(k, buttonGhost, locales.ActionUninstallEllipsis(), nil).OnClick(func() {
				a.set.uninstall, a.set.purge = true, false
				a.set.purgeSig.Set(false)
				a.set.uninstallOpen.Set(true)
				a.Sync()
			})
		}, nil)
	})
	a.switchNativeDialog(k)
	a.uninstallDialog(k)
}

// switchNativeDialog confirms switching this computer's wrapper from QEMU or
// legacy native to the native-lite runtime, migrating signed-in accounts.
func (a *App) switchNativeDialog(k *Tokens) {
	f := &a.set
	f.ensureSignals()
	ui.Watch(f.switchNativeOpen.Get, func(open, prev bool) {
		if prev && !open && f.switchNative {
			f.switchNative = false
			a.Sync()
		}
	})
	ui.DialogBase(f.switchNativeOpen, func(back, panel ui.Element) {
		back.Style(style.Background(style.RGBA(0, 0, 0, 0.45)))
		panel.Key("switch-native").Style(
			style.Width(440), style.Padding(padCard), style.Gap(12),
			style.Radius(radiusCard), style.Background(k.Raise),
			style.BorderWidth(1), style.BorderColor(k.Line2),
			style.Shadow(style.BoxShadow{X: 0, Y: 18, Blur: 48, Spread: 0, Color: style.RGBA(0, 0, 0, 0.4)}),
		)
		ui.Text(locales.GuestSwitchNativeTitle()).Style(style.FontSize(15), style.FontWeight(650))
		ui.Text(locales.GuestSwitchNativeBody()).
			Style(style.FontSize(12.5), style.TextColor(k.Muted), style.LineHeight(1.45))
		ui.Row().Style(style.Gap(8), style.Justify(style.End), style.Padding(6, 0, 0, 0)).Children(func() {
			button(k, buttonPlain, locales.ActionCancel(), nil).OnClick(func() {
				f.switchNative = false
				f.switchNativeOpen.Set(false)
				a.Sync()
			})
			button(k, buttonPrimary, locales.ActionSwitch(), nil).OnClick(func() {
				a.Setup.SwitchToNative()
				f.switchNative = false
				f.switchNativeOpen.Set(false)
				a.Sync()
			})
		})
	})
}

// uninstallDialog confirms removing this computer's wrapper, and asks
// whether the signed-in account goes with it.
func (a *App) uninstallDialog(k *Tokens) {
	f := &a.set
	f.ensureSignals()
	ui.Watch(f.uninstallOpen.Get, func(open, prev bool) {
		if prev && !open && f.uninstall {
			f.uninstall = false
			a.Sync()
		}
	})
	ui.DialogBase(f.uninstallOpen, func(back, panel ui.Element) {
		back.Style(style.Background(style.RGBA(0, 0, 0, 0.45)))
		panel.Key("uninstall").Style(
			style.Width(440), style.Padding(padCard), style.Gap(12),
			style.Radius(radiusCard), style.Background(k.Raise),
			style.BorderWidth(1), style.BorderColor(k.Line2),
			style.Shadow(style.BoxShadow{X: 0, Y: 18, Blur: 48, Spread: 0, Color: style.RGBA(0, 0, 0, 0.4)}),
		)
		ui.Text(locales.GuestUninstallTitle()).Style(style.FontSize(15), style.FontWeight(650))
		ui.Text(locales.GuestUninstallBody()).Style(style.FontSize(12.5), style.TextColor(k.Muted))
		ui.Row().Style(style.Gap(10), style.Align(style.Center)).Children(func() {
			toggle(k, "purge", f.purgeSig, locales.GuestAlsoLogOut()).OnChange(func() {
				f.purge = f.purgeSig.Peek()
				a.Sync()
			})
			// The label flips the switch too, as a checkbox's does.
			lbl := ui.Box().Key("purge-label").Style(style.Cursor(style.CursorPointer))
			lbl.Children(func() { ui.Text(locales.GuestAlsoLogOut()).Style(style.FontSize(12.5)) })
			lbl.OnClick(func() {
				f.purge = !f.purge
				f.purgeSig.Set(f.purge)
				a.Sync()
			})
		})
		ui.Row().Style(style.Gap(8), style.Justify(style.End), style.Padding(6, 0, 0, 0)).Children(func() {
			button(k, buttonPlain, locales.ActionCancel(), nil).OnClick(func() {
				f.uninstall = false
				f.uninstallOpen.Set(false)
				a.Sync()
			})
			button(k, buttonPrimary, locales.ActionUninstall(), nil).Style(style.Background(k.Bad)).OnClick(func() {
				a.Setup.UninstallGuest(f.purge)
				f.uninstall = false
				f.uninstallOpen.Set(false)
				a.Sync()
			})
		})
	})
}

// guestStatus is what an installed guest's row says after its id, and its
// state: one this build cannot run needs an update, one built from another
// commit than the pin's has that commit available.
func guestStatus(g setup.Guest) (string, setup.State) {
	switch {
	case g.NeedsUpdate():
		return locales.GuestNeedsUpdate(g.Installed.ID), setup.Missing
	case g.UpdateAvailable():
		commit := g.Latest.Commit
		if g.Installed.NativeLite() {
			commit = g.LatestNative.Commit
		}
		return locales.GuestCommitAvailable(g.Installed.ID, commit[:min(12, len(commit))]), setup.Ready
	}
	return g.Installed.ID, setup.Ready
}

package ui

import (
	"fmt"
	"math"
	"runtime"
	"time"

	"github.com/egoist/mygo/i18n"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/setup"
	"amdl/apps/desktop/internal/updater"
	"amdl/apps/desktop/locales"
	"amdl/internal/buildinfo"
	"amdl/internal/nodes"
)

// The app's own settings: where downloads run, and how the app looks and
// tells. A switch applies at once; an address applies with its button,
// since applying it connects again; the other mode opens the setup screen,
// which checks what it needs before it applies.

func (a *App) connectionSettings(c *ui.Context, k *Tokens) {
	f := &a.set
	d := &f.draft
	if d.Mode != a.Settings.Mode {
		d.Mode, f.checks = a.Settings.Mode, nil
	}
	// The draft follows the address in use until the user types another.
	if now := a.wrapperNow(); f.wrapperBase != now {
		if d.WrapperAddress == f.wrapperBase || d.WrapperAddress == a.Settings.WrapperAddress {
			d.WrapperAddress = now
		}
		f.wrapperBase = now
	}
	ui.Column(c).Gap(10).Children(func() {
		ui.Row(c).Gap(14).Children(func() {
			modeCard := func(m mode.Kind, ic *ui.SVG, title string) {
				on, off := d.Mode == m, a.Demo && m == mode.Standalone
				card := ui.ButtonBase(c.Key(string(m))).Disabled(off).Grow(1).Basis(0).Padding(padCard).Gap(8).Radius(radiusCard).Border(1, k.Line2).Background(k.Raise).
					AlignItems(ui.Start).Justify(ui.Start).Label(title)
				card.Column()
				if off {
					card.Opacity(0.5)
				}
				if on {
					card.Border(1, k.Accent)
				}
				if card.Clicked() && !on {
					a.OpenSetup(m)
				}
				col := k.Muted
				if on {
					col = k.Accent
				}
				if !off {
					card.Cursor(ui.CursorPointer)
				}
				card.Children(func() {
					ui.Icon(c, ic).FontSize(22).TextColor(col)
					ui.Text(c, title).FontSize(14).FontWeight(650)
					if off {
						ui.Text(c, locales.SetupDemoNoLocal()).FontSize(12).TextColor(k.Muted)
					}
				})
			}
			modeCard(mode.Remote, icServer, locales.SettingsModeRemote())
			modeCard(mode.Standalone, icLaptop, locales.SidebarThisComputer())
		})
	})
	if d.Mode == "" {
		return
	}
	actionRow(c, k, locales.SettingsSetupChecks(), locales.ActionCheckSetupEllipsis(), func() { a.OpenSetup(a.Settings.Mode) })
	here := d.Mode == mode.Standalone && a.Settings.Mode == mode.Standalone
	if shared := a.Act.Shared(); shared != "" && here {
		ui.Row(c).Padding(10, 14).Gap(10).Radius(radiusControl).Background(k.AccentSoft).AlignItems(ui.Start).Children(func() {
			ui.Icon(c, icLaptop).FontSize(16).TextColor(k.Accent)
			ui.Column(c).Grow(1).Shrink(1).Gap(3).Children(func() {
				ui.Text(c, locales.SettingsUsingSharedTitle()).FontSize(12.5).FontWeight(650)
				ui.Text(c, locales.SettingsUsingSharedSub(shared)).
					FontSize(12).TextColor(k.Muted).LineHeight(1.5)
			})
		})
	}
	// A test that answers quickly shows no Testing…, no grey button and no
	// dimmed results: they would only flash.
	slow := waited(c, f.testing, f.testFrom)
	address := func(addr *string, name, help string) {
		ui.Column(c).Gap(6).Children(func() {
			ui.Text(c, name).FontSize(12).FontWeight(600)
			ui.Row(c).Gap(8).Children(func() {
				in := field(c, k, "addr-"+string(d.Mode), addr, "http://192.168.3.5:18570", true)
				if in.Changed() {
					f.checks = nil
				}
				// The button says it is testing in its own room, so the field
				// beside it keeps its width.
				text := locales.ActionTestConnection()
				if slow {
					text = locales.ActionTesting()
				}
				if buttonRoom(c, k, buttonPlain, text, locales.ActionTestConnection(), nil, slow || *addr == "").Clicked() && !f.testing {
					a.runTest(*addr, c.Now())
				}
			})
			if help != "" {
				ui.Text(c, help).FontSize(11.5).TextColor(k.Faint)
			}
		})
		// The last results stay, dimmed, until the new ones replace them,
		// so the card keeps its height.
		if len(f.checks) > 0 {
			list := ui.Column(c)
			if slow {
				list.Opacity(0.5)
			}
			list.Children(func() { a.checkList(c, k, f.checks) })
		}
	}
	elsewhere := false
	if d.Mode != mode.Standalone {
		card(c, k).Gap(14).Children(func() { address(&d.RemoteURL, locales.SettingsServerAddress(), "") })
	} else {
		// Where the wrapper runs, as the setup screen asks it: this
		// computer's guest shows how it runs and has no address to type;
		// another machine's wrapper has its address and its test. Choosing
		// the other place opens the setup screen, which checks what it
		// needs before it applies.
		elsewhere = a.Settings.WrapperElsewhere
		if w := a.Store.Server.Wrapper; here && w != nil {
			elsewhere = w.Managed == nil && a.Act.Shared() == ""
		}
		card(c, k).Padding(0).Gap(0).Dividers(1, k.Line).Children(func() {
			setupSection(c, k, locales.SettingsWrapper(), func() {
				place := 0
				if elsewhere {
					place = 1
				}
				segmented(c, k, "settings-wrapper-place", &place, []string{locales.SidebarThisComputer(), locales.SettingsWrapperAnotherMachine()}, nil)
				if (place == 1) != elsewhere {
					a.OpenSetup(mode.Standalone)
					a.su.elsewhere = place == 1
				}
			})
			if !elsewhere {
				// Stop, Start, an update's reboot and an uninstall move the
				// guest within seconds, as the setup screen follows it.
				a.Store.WatchServerWithin(serverEvery)
				c.After(serverEvery)
				a.wrapperRow(c, k, here)
				a.guestManageRow(c, k)
				return
			}
			ui.Column(c).Padding(padCard).Gap(14).Children(func() {
				address(&d.WrapperAddress, locales.SettingsWrapperAddress(), locales.SettingsWrapperAddressHelp())
			})
		})
	}
	if d.Mode != mode.Standalone || elsewhere {
		ui.Row(c).Gap(10).AlignItems(ui.Center).Children(func() {
			changed := d.RemoteURL != a.Settings.RemoteURL || d.WrapperAddress != a.wrapperNow()
			if buttonOff(c, k, buttonPrimary, locales.ActionApply(), nil, !changed).Clicked() {
				next := a.Settings
				next.RemoteURL, next.WrapperAddress = d.RemoteURL, d.WrapperAddress
				a.Act.ApplySettings(next)
			}
			if changed {
				ui.Text(c, locales.SettingsApplyNote()).FontSize(11.5).TextColor(k.Faint)
			}
		})
	}
	if d.Mode == a.Settings.Mode {
		a.wrapperKeyCard(c, k)
	}
	if d.Mode == mode.Standalone {
		on := a.Settings.KeepAwake
		if settingRow(c, k, "awake", &on, locales.SettingsKeepAwakeTitle(),
			locales.SettingsKeepAwakeHelp()).Changed() {
			next := a.Settings
			next.KeepAwake = on
			a.Act.ApplySettings(next)
		}
	}
	if d.Mode == mode.Remote && !a.Demo {
		keep := a.Settings.KeepLocalRunning
		if settingRow(c, k, "keep-local", &keep, locales.SettingsKeepLocalTitle(),
			locales.SettingsKeepLocalHelp()).Changed() {
			next := a.Settings
			next.KeepLocalRunning = keep
			a.Act.ApplySettings(next)
		}
	}
	if !a.Demo {
		a.connectedNodesCard(c, k)
	}
}

// connectedNodesCard lets the user manage multiple saved AMDL servers /
// decrypt-only wrapper nodes, switch the active view in one click, and pick
// which connected node receives downloads.
func (a *App) connectedNodesCard(c *ui.Context, k *Tokens) {
	f := &a.set
	saved := a.Settings.AllNodes()
	card(c, k).Gap(12).Children(func() {
		ui.Column(c).Gap(3).Children(func() {
			ui.Text(c, locales.SettingsNodesTitle()).FontSize(13).FontWeight(650)
			ui.Text(c, locales.SettingsNodesHelp()).FontSize(12).TextColor(k.Muted).LineHeight(1.45)
		})
		for _, n := range saved {
			node := n
			active := a.Settings.Mode == mode.Remote && a.Settings.RemoteURL == node.URL
			kindLabel := locales.SettingsNodeFull()
			if node.Kind == "wrapper" {
				kindLabel = locales.SettingsNodeWrapperOnly()
			}
			ui.Row(c.Key("node:"+node.URL)).Padding(8, 12).Gap(10).Radius(radiusControl).Background(k.Wash).AlignItems(ui.Center).Children(func() {
				ui.Icon(c, icServer).FontSize(14).TextColor(k.Muted)
				ui.Column(c).Grow(1).Shrink(1).MinWidth(0).Gap(2).Children(func() {
					ui.Text(c, hostOf(node.URL)).FontSize(12.5).FontWeight(600).SingleLine().Ellipsis("…")
					metaText(c, kindLabel, 11).TextColor(k.Faint).SingleLine()
				})
				if node.Kind != "wrapper" && !active {
					if button(c, k, buttonPlain, locales.SettingsNodeSwitch(), nil).Clicked() {
						next := a.Settings
						next.Mode = mode.Remote
						next.RemoteURL = node.URL
						next.UpsertNode(node)
						a.Act.ApplySettings(next)
					}
				}
				if !active {
					if button(c, k, buttonGhost, locales.SettingsNodeRemove(), nil).Clicked() {
						next := a.Settings
						next.RemoveNode(node.URL)
						a.Act.ApplySettings(next)
					}
				}
			})
		}
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			in := field(c, k, "node-add-addr", &f.nodeAddr, "http://192.168.3.5:18080", true)
			if in.Changed() {
				f.nodeProbe = nil
			}
			add := buttonOff(c, k, buttonPlain, locales.SettingsNodeAdd(), icPlus, f.nodeProbing || f.nodeAddr == "")
			if (add.Clicked() || in.Submitted()) && !f.nodeProbing && f.nodeAddr != "" && a.Act != nil {
				addr := f.nodeAddr
				f.nodeProbing = true
				a.Act.ProbeNode(addr, func(st nodes.Status) {
					f.nodeProbing = false
					f.nodeProbe = &st
					if !st.Online {
						return
					}
					kind := "amdl"
					hasAMDL := false
					for _, cap := range st.Capabilities {
						if cap == nodes.CapabilityAMDL {
							hasAMDL = true
							break
						}
					}
					if !hasAMDL {
						kind = "wrapper"
					}
					next := a.Settings
					next.UpsertNode(mode.SavedNode{Name: hostOf(st.URL), URL: st.URL, Kind: kind})
					a.Act.ApplySettings(next)
					f.nodeAddr = ""
				})
			}
		})
		if f.nodeProbe != nil && !f.nodeProbe.Online && f.nodeProbe.Error != "" {
			ui.Text(c, f.nodeProbe.Error).FontSize(11.5).TextColor(k.Bad)
		}
		// Download target selector when at least one remote AMDL node is saved.
		var targets []struct{ id, label string }
		targets = append(targets,
			struct{ id, label string }{"", locales.SettingsDownloadTargetActive()},
			struct{ id, label string }{"local", locales.SidebarThisComputer()},
		)
		for _, n := range saved {
			if n.Kind == "wrapper" {
				continue
			}
			targets = append(targets, struct{ id, label string }{n.URL, hostOf(n.URL)})
		}
		if len(targets) > 2 {
			curIdx := 0
			labels := make([]string, len(targets))
			for i, t := range targets {
				labels[i] = t.label
				if t.id == a.Settings.DownloadTarget {
					curIdx = i
				}
			}
			prevIdx := curIdx
			ui.Row(c).Gap(10).AlignItems(ui.Center).Children(func() {
				ui.Text(c, locales.SettingsDownloadTarget()).FontSize(12.5).FontWeight(600).Grow(1)
				segmented(c, k, "download-target", &curIdx, labels, nil)
			})
			if curIdx != prevIdx {
				next := a.Settings
				next.DownloadTarget = targets[curIdx].id
				a.Act.ApplySettings(next)
			}
		}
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
	done := func(checks []mode.Check) {
		if f.tested == addr {
			f.testing, f.checks = false, checks
		}
	}
	if f.draft.Mode == mode.Standalone {
		a.Act.TestWrapper(addr, done)
	} else {
		a.Act.TestServer(addr, done)
	}
}

func (a *App) checkList(c *ui.Context, k *Tokens, checks []mode.Check) {
	allOK := true
	for _, ch := range checks {
		allOK = allOK && ch.OK
	}
	bg := k.OKSoft
	if !allOK {
		bg = k.BadSoft
	}
	ui.Column(c).Padding(4, 14).Radius(radiusControl).Background(bg).Dividers(1, k.Line).Children(func() {
		for i, ch := range checks {
			ui.Row(c.Key(i)).Gap(10).PaddingY(7).AlignItems(ui.Center).Children(func() {
				ic, col := icCheck, k.OK
				if !ch.OK {
					ic, col = icCross, k.Bad
				}
				ui.Icon(c, ic).FontSize(14).TextColor(col)
				ui.Text(c, ch.Text).FontSize(12.5).Grow(1).Shrink(1)
				note := ch.Note
				if ch.Taken > 0 {
					if note != "" {
						note += " · "
					}
					note += fmt.Sprintf("%d ms", ch.Taken.Round(time.Millisecond).Milliseconds())
				}
				metaText(c, note, 11).TextColor(k.Faint)
			})
		}
	})
}

func (a *App) appearanceSettings(c *ui.Context, k *Tokens) {
	ui.Row(c).Gap(12).Padding(12, 16).Radius(radiusControl).Border(1, k.Line).AlignItems(ui.Center).Children(func() {
		ui.Text(c, locales.SettingsThemeLabel()).FontSize(13).FontWeight(600).Grow(1)
		theme := a.set.theme
		segmented(c, k, "theme", &a.set.theme, []string{locales.SettingsThemeSystem(), locales.SettingsThemeLight(), locales.SettingsThemeDark()}, nil)
		if a.set.theme != theme {
			next := a.Settings
			next.Theme = themeNames[a.set.theme]
			a.set.draft.Theme = next.Theme
			a.Act.ApplySettings(next)
		}
	})
	a.languageSettingRow(c, k)
	on := a.Settings.Notify
	notifyHelp := ""
	if runtime.GOOS == "darwin" {
		notifyHelp = locales.SettingsNotifyMacHelp()
	}
	if settingRow(c, k, "notify", &on, locales.SettingsNotifyTitle(), notifyHelp).Changed() {
		next := a.Settings
		next.Notify = on
		a.set.draft.Notify = on
		a.Act.ApplySettings(next)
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

func (a *App) languageSettingRow(c *ui.Context, k *Tokens) {
	choices := languageChoices()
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
	width := float32(0)
	for _, ch := range choices {
		w, _ := c.MeasureText(0, ui.Span{Text: ch.label, Size: 12.5})
		width = max(width, w)
	}
	if w, _ := c.MeasureText(0, ui.Span{Text: cur, Size: 12.5}); w > width {
		width = w
	}
	width = float32(math.Ceil(float64(width + 2*fieldPadX + 8 + 12 + 2)))
	ui.Row(c).Gap(12).Padding(12, 16).Radius(radiusControl).Border(1, k.Line).AlignItems(ui.Center).Children(func() {
		ui.Text(c, locales.SettingsLanguageLabel()).FontSize(13).FontWeight(600).Grow(1)
		sel := ui.SelectBase(c.Key("app-language"), &cur)
		trigger := sel.Trigger.Width(width).Height(32).PaddingX(10).Gap(8).Radius(radiusControl).Background(k.Raise2).Border(1, k.Line2).
			AlignItems(ui.Center).Justify(ui.SpaceBetween).Label(locales.SettingsLanguageLabel())
		if sel.Open() {
			trigger.Border(1, k.Accent)
		}
		trigger.Cursor(ui.CursorPointer).Children(func() {
			ui.Text(c, cur).FontSize(12.5).SingleLine()
			ui.Icon(c, icChevron).FontSize(12).TextColor(k.Muted)
		})
		sel.Popup(func(panel ui.Element) {
			panel.MinWidth(width).Padding(padControl).Gap(1).Radius(radiusMenu).Background(k.Raise2).Border(1, k.Line2).Shadow(0, 8, 24, 0, ui.RGBA(0, 0, 0, 0.3))
			for _, ch := range choices {
				item := sel.Item(ch.label).Height(28).PaddingX(10).Radius(radiusControl).AlignItems(ui.Center)
				col := k.Fg
				switch {
				case item.Highlighted():
					item.Background(k.Accent)
					col = k.AccentInk
				case ch.label == cur:
					item.Background(k.Raise)
				}
				item.Cursor(ui.CursorPointer).Children(func() { ui.Text(c, ch.label).FontSize(12.5).TextColor(col).SingleLine() })
			}
		})
		if trigger.Changed() && a.Act != nil {
			for _, ch := range choices {
				if ch.label == cur {
					a.Act.SetLocale(ch.tag)
					break
				}
			}
		}
	})
}

func (a *App) aboutSettings(c *ui.Context, k *Tokens) {
	info := buildinfo.Get()
	ver := updater.DisplayVersion(info.Version)
	if a.Updater != nil && a.Updater.Current != "" {
		ver = a.Updater.Current
	}
	if commit := shortCommit(info.Commit); commit != "" {
		ver += " (" + commit + ")"
	}
	ui.Column(c).Gap(6).Children(func() {
		display(c, "AMDL", 28)
		mono(c, ver, 12).TextColor(k.Muted)
		ui.Text(c, locales.AboutDesc()).TextColor(k.Muted)
		ui.Text(c, locales.AboutLicenses()).FontSize(12).TextColor(k.Faint)
		ui.Text(c, locales.AboutFontLicense()).FontSize(12).TextColor(k.Faint)
		metaText(c, locales.AboutDataDir(a.Dirs.Data), 11.5).TextColor(k.Faint)
		metaText(c, locales.AboutWebConsole(a.consoleURL()), 11.5).TextColor(k.Faint)
	})
}

// guestManageRow is this computer's installed wrapper runtime or guest: its
// build, an update when a newer one is pinned, switching to native when
// available, stop, and uninstall. One not installed, or being downloaded,
// shows as the setup screen shows it.
func (a *App) guestManageRow(c *ui.Context, k *Tokens) {
	s := a.Setup
	if s == nil {
		return
	}
	if s.Guest.State == setup.Unchecked {
		s.Check()
	}
	g := s.Guest
	title := locales.GuestTitle()
	if g.Installed.NativeLite() || s.Native {
		title = locales.GuestRuntimeTitle()
	}
	switch {
	case g.Removing:
		setupRow(c, k, "guest", setup.Working, title, locales.GuestRemoving(), false, nil, func() { ui.Progress(c, -1).Height(6) })
		return
	case g.State != setup.Ready:
		a.guestRow(c, k)
		return
	}
	s.CheckGuestUpdate()
	status, state := guestStatus(g)
	w := a.Store.Server.Wrapper
	running := w != nil && w.Managed != nil && w.Managed.Mode != "stopped"
	setupRow(c, k, "guest", state, title, status, !g.NeedsUpdate() && !g.UpdateAvailable(), func() {
		if g.NativeAvailable(s.NativeHost()) && button(c, k, buttonPlain, locales.ActionSwitchToNativeEllipsis(), nil).Clicked() {
			a.set.switchNative = true
		}
		if g.UpdateAvailable() && button(c, k, buttonPlain, locales.ActionUpdate(), nil).Clicked() {
			s.UpdateGuest()
		}
		if running && button(c, k, buttonPlain, locales.ActionStop(), nil).Clicked() {
			_ = s.StopGuest() // a failure shows as the wrapper still serving
			a.Store.WatchServerWithin(0)
		}
		if button(c, k, buttonGhost, locales.ActionUninstallEllipsis(), nil).Clicked() {
			a.set.uninstall, a.set.purge = true, false
		}
	}, nil)
	a.switchNativeDialog(c, k)
	a.uninstallDialog(c, k)
}

// switchNativeDialog confirms switching this computer's wrapper from QEMU or
// legacy native to the native-lite runtime, migrating signed-in accounts.
func (a *App) switchNativeDialog(c *ui.Context, k *Tokens) {
	f := &a.set
	if !f.switchNative {
		return
	}
	ui.DialogBase(c.Key("switch-native"), &f.switchNative, func(back, panel ui.Element) {
		back.Background(ui.RGBA(0, 0, 0, 0.45))
		panel.Width(440).Padding(padCard).Gap(12).Radius(radiusCard).Background(k.Raise).Border(1, k.Line2).Shadow(0, 18, 48, 0, ui.RGBA(0, 0, 0, 0.4))
		ui.Text(c, locales.GuestSwitchNativeTitle()).FontSize(15).FontWeight(650)
		ui.Text(c, locales.GuestSwitchNativeBody()).
			FontSize(12.5).TextColor(k.Muted).LineHeight(1.45)
		ui.Row(c).Gap(8).Justify(ui.End).Padding(6, 0, 0, 0).Children(func() {
			if button(c, k, buttonPlain, locales.ActionCancel(), nil).Clicked() {
				f.switchNative = false
			}
			if button(c, k, buttonPrimary, locales.ActionSwitch(), nil).Clicked() {
				a.Setup.SwitchToNative()
				f.switchNative = false
			}
		})
	})
}

// uninstallDialog confirms removing this computer's wrapper, and asks
// whether the signed-in account goes with it.
func (a *App) uninstallDialog(c *ui.Context, k *Tokens) {
	f := &a.set
	if !f.uninstall {
		return
	}
	ui.DialogBase(c.Key("uninstall"), &f.uninstall, func(back, panel ui.Element) {
		back.Background(ui.RGBA(0, 0, 0, 0.45))
		panel.Width(440).Padding(padCard).Gap(12).Radius(radiusCard).Background(k.Raise).Border(1, k.Line2).Shadow(0, 18, 48, 0, ui.RGBA(0, 0, 0, 0.4))
		ui.Text(c, locales.GuestUninstallTitle()).FontSize(15).FontWeight(650)
		ui.Text(c, locales.GuestUninstallBody()).FontSize(12.5).TextColor(k.Muted)
		ui.Row(c).Gap(10).AlignItems(ui.Center).Children(func() {
			toggle(c, k, "purge", &f.purge, locales.GuestAlsoLogOut())
			// The label flips the switch too, as a checkbox's does.
			label := ui.Box(c.Key("purge-label")).Cursor(ui.CursorPointer)
			label.Children(func() { ui.Text(c, locales.GuestAlsoLogOut()).FontSize(12.5) })
			if label.Clicked() {
				f.purge = !f.purge
			}
		})
		ui.Row(c).Gap(8).Justify(ui.End).Padding(6, 0, 0, 0).Children(func() {
			if button(c, k, buttonPlain, locales.ActionCancel(), nil).Clicked() {
				f.uninstall = false
			}
			ok := button(c, k, buttonPrimary, locales.ActionUninstall(), nil)
			ok.Background(k.Bad)
			if ok.Clicked() {
				a.Setup.UninstallGuest(f.purge)
				f.uninstall = false
			}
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

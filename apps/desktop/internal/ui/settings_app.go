package ui

import (
	"fmt"
	"math"
	"runtime"
	"time"

	"github.com/egoist/mygo/i18n"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/updater"
	"amdl/apps/desktop/locales"
	"amdl/internal/buildinfo"
)

// The app's own settings: where downloads run, and how the app looks and
// tells. A switch applies at once; a remote server address applies with its
// button, since applying it connects again; the other mode opens the setup
// screen.

func (a *App) connectionSettings(c *ui.Context, k *Tokens) {
	f := &a.set
	d := &f.draft
	if d.Mode != a.Settings.Mode {
		d.Mode, f.checks = a.Settings.Mode, nil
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
	if d.Mode == mode.Remote {
		slow := waited(c, f.testing, f.testFrom)
		card(c, k).Gap(14).Children(func() {
			ui.Column(c).Gap(6).Children(func() {
				ui.Text(c, locales.SettingsServerAddress()).FontSize(12).FontWeight(600)
				ui.Row(c).Gap(8).Children(func() {
					in := field(c, k, "addr-remote", &d.RemoteURL, "http://192.168.3.5:18570", true)
					if in.Changed() {
						f.checks = nil
					}
					text := locales.ActionTestConnection()
					if slow {
						text = locales.ActionTesting()
					}
					if buttonRoom(c, k, buttonPlain, text, locales.ActionTestConnection(), nil, slow || d.RemoteURL == "").Clicked() && !f.testing {
						a.runTest(d.RemoteURL, c.Now())
					}
				})
			})
			if len(f.checks) > 0 {
				list := ui.Column(c)
				if slow {
					list.Opacity(0.5)
				}
				list.Children(func() { a.checkList(c, k, f.checks) })
			}
		})
		ui.Row(c).Gap(10).AlignItems(ui.Center).Children(func() {
			changed := d.RemoteURL != a.Settings.RemoteURL
			if buttonOff(c, k, buttonPrimary, locales.ActionApply(), nil, !changed).Clicked() {
				next := a.Settings
				next.RemoteURL = d.RemoteURL
				a.Act.ApplySettings(next)
			}
			if changed {
				ui.Text(c, locales.SettingsApplyNote()).FontSize(11.5).TextColor(k.Faint)
			}
		})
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
}

func (a *App) runTest(addr string, now time.Time) {
	f := &a.set
	f.testing, f.tested, f.testFrom = true, addr, now
	a.Act.TestServer(addr, func(checks []mode.Check) {
		if f.tested == addr {
			f.testing, f.checks = false, checks
		}
	})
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

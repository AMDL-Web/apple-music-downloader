package ui

import (
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/locales"
)

// OpenUpgrade opens ScreenSetup on the one-time v2.3 -> v2.4 legacy wrapper
// cleanup view. Clicking its primary button clears dead local wrapper config,
// legacy account rows and retired wrapper files, starts the clean native
// backend, and glides directly into the prefilled Apple ID sign-in card.
func (a *App) OpenUpgrade(legacy *mode.LegacyWrapper) {
	if legacy == nil || !legacy.HasAnything() {
		a.OpenSetup(mode.Standalone)
		return
	}
	f := &a.su
	*f = setupForm{
		first:      true,
		back:       ScreenHome,
		mode:       mode.Standalone,
		serverAddr: a.Settings.RemoteURL,
		upgrade:    legacy,
	}
	if a.Setup != nil {
		a.Setup.ForgetServer()
	}
	f.ensureSignals()
	a.Store.CloseDetail()
	a.Screen = ScreenSetup
	a.Sync()
}

func (a *App) setupUpgrade() {
	f := &a.su
	legacy := f.upgrade
	if legacy == nil {
		return
	}

	a.setupHero(false, locales.SetupUpgradeTitle(), locales.SetupUpgradeSubtitle())

	card().Key("upgrade-legacy").Style(
		style.Padding(0), style.Gap(0), style.Radius(20),
		style.BorderWidth(1), style.BorderColor(adaptiveInk.Line),
	).Dividers(style.Rule{Width: 1, Color: adaptiveInk.Line}).Children(func() {
		if legacy.WrapperAddress != "" {
			setupInfoRow("upgrade-wrapper-addr", icServer, adaptiveInk.WarnSoft, adaptiveInk.Warn,
				locales.SetupUpgradeWrapperAddrTitle(), legacy.WrapperAddress, true, nil)
		}
		if len(legacy.Accounts) > 0 {
			setupInfoRow("upgrade-legacy-accounts", icPerson, adaptiveInk.WarnSoft, adaptiveInk.Warn,
				locales.SetupUpgradeAccountsTitle(), legacyAccountsSummary(legacy.Accounts), false, nil)
		}
		if legacy.HasWrapperDir {
			setupInfoRow("upgrade-wrapper-dir", icDisk, adaptiveInk.Wash, adaptiveInk.Muted,
				locales.SetupUpgradeWrapperDirTitle(), locales.SetupUpgradeWrapperDirSub(), false, nil)
		}
	})

	ui.Show(func() bool {
		_ = a.sig.revSetup.Get()
		return f.upgradeErr != ""
	}, func() {
		ui.Text(func() string {
			_ = a.sig.revSetup.Get()
			return f.upgradeErr
		}).Style(style.FontSize(12), style.TextColor(adaptiveInk.Bad), style.LineHeight(1.45), style.TextAlign(style.Center))
	})

	busyFn := func() bool {
		_ = a.sig.revSetup.Get()
		return f.upgradeBusy
	}
	ui.DynamicOn(busyFn, func(busy bool) {
		label := locales.SetupUpgradeClearAction()
		if busy {
			label = locales.SetupUpgradeClearing()
		}
		button(buttonPrimary, label, nil).Disabled(busyFn).Style(
			style.Width(style.Fill), style.Height(42), style.Radius(12),
		).OnClick(func() {
			if f.upgradeBusy {
				return
			}
			f.upgradeBusy = true
			f.upgradeErr = ""
			prefill := strings.TrimSpace(legacy.PrefillEmail)
			a.Sync()
			a.Act.ClearLegacyWrapper(func(errMsg string) {
				f.upgradeBusy = false
				if errMsg != "" {
					f.upgradeErr = errMsg
					a.Sync()
					return
				}
				f.upgrade = nil
				f.upgradeErr = ""
				f.first = true
				f.mode = mode.Standalone
				if prefill != "" {
					f.login.user = prefill
					f.login.pass = ""
					f.login.code = ""
					f.login.syncSignals()
				}
				a.Sync()
			})
		})
	})
}

func legacyAccountsSummary(accounts []mode.LegacyAccount) string {
	var names []string
	for _, acc := range accounts {
		name := strings.TrimSpace(acc.Name)
		if name != "" && !strings.EqualFold(name, "implicit") && !strings.EqualFold(name, "default") {
			names = append(names, name)
		}
	}
	switch {
	case len(names) == 1 && len(accounts) == 1:
		return names[0]
	case len(names) > 0 && len(accounts) > 1:
		return locales.SetupUpgradeAccountsMany(names[0], len(accounts))
	default:
		return locales.SetupUpgradeAccountsCount(len(accounts))
	}
}

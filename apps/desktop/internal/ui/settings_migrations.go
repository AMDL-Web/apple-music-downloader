package ui

import (
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/locales"
	"amdl/internal/client"
)

// migrationsSettings renders the dedicated Settings -> Migrations section
// hosting all backend-registered upgrade & migration tools as hairline-separated
// rows inside one calm card.
func (a *App) migrationsSettings() {
	ui.Effect(func() {
		_ = a.sig.revConn.Get()
		_ = a.sig.revServer.Get()
		if a.Store.Client() != nil && a.Store.Upgrades.NeedsLoad() {
			a.Store.LoadUpgrades(nil)
		}
	})

	ui.Column().Style(style.Gap(12)).Children(func() {
		ui.Text(locales.SettingsMigrationsSub()).Style(style.FontSize(12.5), style.TextColor(adaptiveInk.Muted), style.LineHeight(1.45))

		settingsGroup("settings-migrations-card", func() {
			a.migrationSettingsRow(client.UpgradeToolFaststartM4A)
			a.migrationSettingsRow(client.UpgradeToolALACToFLAC)
		})
	})
}

func (a *App) migrationSettingsRow(toolID string) {
	title := locales.UpgradeFaststartTitle()
	idleIcon := icBolt
	if toolID == client.UpgradeToolALACToFLAC {
		title = locales.UpgradeFLACTitle()
		idleIcon = icNote
	}

	renderIcon := func() {
		ui.DynamicOn(func() string {
			_ = a.sig.revServer.Get()
			if t := a.upgradeTool(toolID); t != nil {
				if t.State == client.UpgradeStateIdle && t.Probe != nil && t.Probe.Actionable == 0 {
					return client.UpgradeStateDone
				}
				return t.State
			}
			return client.UpgradeStateIdle
		}, func(st string) {
			var bg, fg style.Color
			var ic *ui.SVG
			switch st {
			case client.UpgradeStateDone:
				bg, fg, ic = adaptiveInk.OKSoft, adaptiveInk.OK, icCheck
			case client.UpgradeStateFailed:
				bg, fg, ic = adaptiveInk.BadSoft, adaptiveInk.Bad, icWarn
			case client.UpgradeStateScanning, client.UpgradeStateRunning:
				bg = adaptiveInk.AccentSoft
			default:
				bg, fg, ic = adaptiveInk.AccentSoft, adaptiveInk.Accent, idleIcon
			}
			ui.Box().Style(
				style.Width(36), style.Height(36), style.Radius(10), style.NoShrink(true),
				style.Background(bg), style.Align(style.Center), style.Justify(style.Center),
			).Children(func() {
				if ic == nil {
					ui.Spinner().Style(style.FontSize(16), style.TextColor(adaptiveInk.Accent))
				} else {
					ui.Icon(ic).Style(style.FontSize(16), style.TextColor(fg))
				}
			})
		})
	}
	renderText := func(wrap bool) {
		ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(3)).Children(func() {
			ui.Text(func() string {
				_ = a.sig.revServer.Get()
				if a.upgradeTool(toolID).PaddingOnly() {
					return locales.UpgradeTagTitle() + " · " + locales.UpgradeTagOptional()
				}
				return title
			}).Style(style.FontSize(13.5), style.FontWeight(600), style.SingleLine(!wrap), style.Ellipsis("…"))
			ui.Text(func() string {
				_ = a.sig.revServer.Get()
				if t := a.upgradeTool(toolID); toolID == client.UpgradeToolFaststartM4A && t != nil && t.Probe == nil && t.State == client.UpgradeStateIdle && a.supportsTagPadding() && a.alreadyOfferedFaststart() {
					return locales.UpgradeFaststartCompareNewCaption()
				}
				return a.toolSubText(toolID)
			}).Style(style.FontSize(12), style.TextColor(adaptiveInk.Muted), style.SingleLine(!wrap), style.Ellipsis("…"), style.When(wrap, style.LineHeight(1.4)))
		})
	}
	renderStat := func() {
		ui.Show(func() bool {
			_ = a.sig.revServer.Get()
			return a.toolStatText(toolID) != ""
		}, func() {
			ui.Text(func() string {
				_ = a.sig.revServer.Get()
				return a.toolStatText(toolID)
			}).Style(
				metaStyle(12), style.FontWeight(600),
				style.SingleLine(true), style.NoShrink(true),
				style.TextColor(func() style.Color {
					_ = a.sig.revServer.Get()
					return a.toolStatColor(toolID)
				}),
			)
		})
	}
	renderAction := func() {
		ui.DynamicOn(func() bool {
			_ = a.sig.revServer.Get()
			t := a.upgradeTool(toolID)
			return t != nil && (t.State == client.UpgradeStateRunning || t.State == client.UpgradeStateScanning)
		}, func(active bool) {
			lbl, room := locales.SettingsMigrationsOpenGuide(), locales.SettingsMigrationsViewProgress()
			if active {
				lbl, room = room, lbl
			}
			buttonRoom(buttonPlain, lbl, room, nil, false).Style(style.NoShrink(true)).OnClick(func() {
				a.OpenUpgradeToolGuide(toolID, false)
			})
		})
	}

	ui.DynamicOn(a.isPhone, func(phone bool) {
		if phone {
			ui.Column().Key("settings-migration-"+toolID).Style(
				style.Width(style.Fill), style.Padding(12, 0), style.Gap(10),
			).Children(func() {
				ui.Row().Style(style.Width(style.Fill), style.Gap(12), style.Align(style.Start)).Children(func() {
					renderIcon()
					renderText(true)
				})
				ui.Row().Style(style.Width(style.Fill), style.Gap(10), style.Align(style.Center), style.Justify(style.SpaceBetween)).Children(func() {
					renderStat()
					ui.Spacer()
					renderAction()
				})
			})
			return
		}
		ui.Row().Key("settings-migration-"+toolID).Style(
			style.MinHeight(60), style.Padding(10, 0), style.Gap(14), style.Align(style.Center),
		).Children(func() {
			renderIcon()
			renderText(false)
			renderStat()
			renderAction()
		})
	})
}

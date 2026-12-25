package ui

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/region"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
)

type wrapperImportState struct {
	busy    bool
	done    bool
	label   string
	warning string
	errText string
}

// migrationsSettings renders the dedicated Settings -> Migrations section
// hosting all backend-registered upgrade & migration tools (plus local
// Wrapper / Native Lite account import on the embedded desktop backend) as
// hairline-separated rows inside one calm card.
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
			ui.Show(func() bool {
				_ = a.sig.revConfig.Get()
				return a.alacRemoteRepairActive()
			}, func() {
				a.migrationALACRepairRow()
			})
			ui.Show(func() bool {
				_ = a.sig.revServer.Get()
				_ = a.sig.appRuntime.Get()
				return a.canManageLocalCredentials()
			}, func() {
				a.migrationWrapperRow()
			})
		})

		ui.DynamicOn(func() wrapperImportNotice {
			_ = a.sig.revServer.Get()
			_ = a.sig.appRuntime.Get()
			if !a.canManageLocalCredentials() {
				return wrapperImportNotice{}
			}
			st := a.set.wrapperImport
			if st.errText != "" {
				return wrapperImportNotice{text: st.errText, danger: true}
			}
			if st.warning != "" {
				return wrapperImportNotice{text: st.warning}
			}
			return wrapperImportNotice{}
		}, func(n wrapperImportNotice) {
			if n.text == "" {
				return
			}
			icColor := adaptiveInk.Warn
			if n.danger {
				icColor = adaptiveInk.Bad
			}
			ui.Row().Key("settings-migration-wrapper-notice").Style(
				style.Width(style.Fill), style.Padding(2, 4), style.Gap(8),
				style.Align(style.Center),
				a.revealMotion(),
			).Children(func() {
				ui.Icon(icWarn).Style(style.FontSize(14), style.TextColor(icColor), style.NoShrink(true))
				ui.Text(n.text).Style(
					style.FontSize(12), style.TextColor(adaptiveInk.Muted),
					style.LineHeight(1.45), style.Grow(1), style.Shrink(1), style.MinWidth(0),
				)
			})
		})
	})
}

type wrapperImportNotice struct {
	text   string
	danger bool
}

func (a *App) startWrapperDirImport() {
	if !a.canManageLocalCredentials() || a.set.wrapperImport.busy {
		return
	}
	a.set.wrapperImport.busy = true
	a.set.wrapperImport.errText = ""
	a.set.wrapperImport.warning = ""
	a.Sync()

	var handle func(res AccountImportResult)
	handle = func(res AccountImportResult) {
		a.set.wrapperImport.busy = false
		switch {
		case res.Cancelled:
			a.Sync()
			return
		case res.Err != "":
			a.set.wrapperImport.done = false
			a.set.wrapperImport.label = ""
			a.set.wrapperImport.warning = ""
			a.set.wrapperImport.errText = res.Err
			a.Sync()
		case res.Exists && res.RetryOverwrite != nil:
			retry := res.RetryOverwrite
			a.Sync()
			a.openConfirm(&pendingChange{
				open:   true,
				danger: true,
				verb:   locales.ActionOverwrite(),
				title:  locales.AccountImportOverwriteTitle(),
				body:   locales.AccountImportOverwriteBody(),
				apply: func() {
					a.set.wrapperImport.busy = true
					a.set.wrapperImport.errText = ""
					a.Sync()
					retry(handle)
				},
			})
		default:
			lbl := region.Label(res.AccountName, res.Region, res.AccountID)
			a.set.wrapperImport.done = true
			a.set.wrapperImport.label = lbl
			a.set.wrapperImport.errText = ""
			a.set.wrapperImport.warning = ""
			for _, w := range res.Warnings {
				if strings.Contains(strings.ToLower(w), "expired") {
					a.set.wrapperImport.warning = locales.MigrationWrapperExpiredHint()
					break
				}
			}
			a.Store.AccountNotice(locales.AccountImportSuccess(lbl), false)
			a.Sync()
		}
	}
	a.Act.ImportWrapperDir(handle)
}

func (a *App) migrationWrapperRow() {
	renderIcon := func() {
		ui.DynamicOn(func() string {
			_ = a.sig.revServer.Get()
			st := a.set.wrapperImport
			switch {
			case st.busy:
				return "busy"
			case st.errText != "":
				return "err"
			case st.done:
				return "done"
			default:
				return "idle"
			}
		}, func(state string) {
			var bg, fg style.Color
			var ic *ui.SVG
			switch state {
			case "done":
				bg, fg, ic = adaptiveInk.OKSoft, adaptiveInk.OK, icCheck
			case "err":
				bg, fg, ic = adaptiveInk.BadSoft, adaptiveInk.Bad, icWarn
			case "busy":
				bg = adaptiveInk.AccentSoft
			default:
				bg, fg, ic = adaptiveInk.AccentSoft, adaptiveInk.Accent, icPerson
			}
			iconWell(36, bg).Children(func() {
				if ic == nil {
					ui.Spinner().Style(style.FontSize(16), style.TextColor(adaptiveInk.Accent))
				} else {
					ui.Icon(ic).Style(style.FontSize(16), style.TextColor(fg))
				}
			})
		})
	}
	renderText := func(stacked bool) {
		ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(3)).Children(func() {
			ui.Text(locales.MigrationWrapperTitle()).Style(
				style.FontSize(13.5), style.FontWeight(600),
				style.SingleLine(!stacked), style.Ellipsis("…"),
			)
			subStyle := settingsHelpTextStyle()
			if stacked {
				subStyle = style.Of(style.SingleLine(false), style.LineHeight(1.4))
			}
			ui.Text(locales.MigrationWrapperSub()).TooltipTruncated().Style(
				style.FontSize(12), style.TextColor(adaptiveInk.Muted), subStyle,
			)
		})
	}
	renderStat := func() {
		ui.Show(func() bool {
			_ = a.sig.revServer.Get()
			return a.set.wrapperImport.done && a.set.wrapperImport.label != ""
		}, func() {
			ui.Text(func() string {
				_ = a.sig.revServer.Get()
				return locales.MigrationWrapperImported(a.set.wrapperImport.label)
			}).Style(
				metaStyle(12), style.FontWeight(600),
				style.SingleLine(true), style.NoShrink(true),
				style.TextColor(adaptiveInk.OK),
			)
		})
	}
	renderAction := func() {
		ui.DynamicOn(func() bool {
			_ = a.sig.revServer.Get()
			return a.set.wrapperImport.busy
		}, func(busy bool) {
			lbl, room := locales.MigrationWrapperAction(), locales.MigrationWrapperImporting()
			if busy {
				lbl, room = room, lbl
			}
			buttonRoom(buttonPlain, lbl, room, nil, busy).Key("settings-migration-wrapper-btn").Style(style.NoShrink(true)).OnClick(func() {
				a.startWrapperDirImport()
			})
		})
	}

	ui.DynamicOn(settingsRowStacked, func(stacked bool) {
		if stacked {
			ui.Column().Key("settings-migration-wrapper-import").Style(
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
		ui.Row().Key("settings-migration-wrapper-import").Style(
			style.MinHeight(60), style.Padding(10, 0), style.Gap(14), style.Align(style.Center),
		).Children(func() {
			renderIcon()
			renderText(false)
			renderStat()
			renderAction()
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
			iconWell(36, bg).Children(func() {
				if ic == nil {
					ui.Spinner().Style(style.FontSize(16), style.TextColor(adaptiveInk.Accent))
				} else {
					ui.Icon(ic).Style(style.FontSize(16), style.TextColor(fg))
				}
			})
		})
	}
	renderText := func(stacked bool) {
		ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(3)).Children(func() {
			ui.Text(func() string {
				_ = a.sig.revServer.Get()
				if a.upgradeTool(toolID).PaddingOnly() {
					return locales.UpgradeTagTitle() + " · " + locales.UpgradeTagOptional()
				}
				return title
			}).Style(style.FontSize(13.5), style.FontWeight(600), style.SingleLine(!stacked), style.Ellipsis("…"))
			subStyle := settingsHelpTextStyle()
			if stacked {
				subStyle = style.Of(style.SingleLine(false), style.LineHeight(1.4))
			}
			ui.Text(func() string {
				_ = a.sig.revServer.Get()
				if t := a.upgradeTool(toolID); toolID == client.UpgradeToolFaststartM4A && t != nil && t.Probe == nil && t.State == client.UpgradeStateIdle && a.supportsTagPadding() && a.alreadyOfferedFaststart() {
					return locales.UpgradeFaststartCompareNewCaption()
				}
				return a.toolSubText(toolID)
			}).TooltipTruncated().Style(style.FontSize(12), style.TextColor(adaptiveInk.Muted), subStyle)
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

	ui.DynamicOn(settingsRowStacked, func(stacked bool) {
		if stacked {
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

func (a *App) migrationALACRepairRow() {
	if a.set.alacRepairScope == "" {
		a.set.alacRepairScope = client.UpgradeScopeDB
	}
	scopeSig := ui.NewSignal(a.set.alacRepairScope)
	dirSig := ui.NewSignal(a.set.alacRepairDir)

	optsNow := func() client.UpgradeOptions {
		sc := scopeSig.Peek()
		if sc == "" {
			sc = client.UpgradeScopeDB
		}
		o := client.UpgradeOptions{
			Scope:           sc,
			PreserveModTime: client.UpgradeBoolPtr(true),
		}
		if sc == client.UpgradeScopeDir {
			o.Dir = strings.TrimSpace(dirSig.Peek())
		}
		return o
	}

	ui.Column().Key("settings-migration-"+client.UpgradeToolALACRepair).Style(
		style.Width(style.Fill), style.Padding(12, 0), style.Gap(10),
		a.settingsReveal(),
	).Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Gap(14), style.Align(style.Center)).Children(func() {
			ui.DynamicOn(func() string {
				_ = a.sig.revServer.Get()
				if t := a.upgradeTool(client.UpgradeToolALACRepair); t != nil {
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
					bg, fg, ic = adaptiveInk.AccentSoft, adaptiveInk.Accent, icBolt
				}
				iconWell(36, bg).Children(func() {
					if ic == nil {
						ui.Spinner().Style(style.FontSize(16), style.TextColor(adaptiveInk.Accent))
					} else {
						ui.Icon(ic).Style(style.FontSize(16), style.TextColor(fg))
					}
				})
			})

			ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(3)).Children(func() {
				ui.Text(locales.SettingsALACRepairTitle()).Style(style.FontSize(13.5), style.FontWeight(600), style.SingleLine(true), style.Ellipsis("…"))
				ui.Text(func() string {
					_ = a.sig.revServer.Get()
					if t := a.upgradeTool(client.UpgradeToolALACRepair); t != nil {
						switch t.State {
						case client.UpgradeStateScanning:
							if t.Progress != nil && t.Progress.Total > 0 {
								return fmt.Sprintf("%d / %d", t.Progress.Processed, t.Progress.Total)
							}
							return locales.SettingsALACRepairRunning()
						case client.UpgradeStateRunning:
							if t.Progress != nil && t.Progress.Total > 0 {
								return fmt.Sprintf("%d / %d · %d", t.Progress.Processed, t.Progress.Total, t.Progress.Migrated)
							}
							return locales.SettingsALACRepairRunning()
						case client.UpgradeStateFailed:
							if t.LastError != "" {
								return t.LastError
							}
						default:
							if t.LastRun != nil && t.LastRun.Migrated > 0 {
								return locales.AlacRepairSuccess(strconv.Itoa(t.LastRun.Migrated))
							}
							if t.Probe != nil {
								return locales.SettingsALACRepairFound(strconv.Itoa(t.Probe.Actionable))
							}
						}
					}
					return locales.SettingsALACRepairSub()
				}).Style(style.FontSize(12), style.TextColor(adaptiveInk.Muted), style.SingleLine(true), style.Ellipsis("…"))
			})

			ui.DynamicOn(func() string {
				_ = a.sig.revServer.Get()
				if t := a.upgradeTool(client.UpgradeToolALACRepair); t != nil {
					return t.State
				}
				return client.UpgradeStateIdle
			}, func(st string) {
				busy := st == client.UpgradeStateScanning || st == client.UpgradeStateRunning
				ui.Row().Style(style.Gap(8), style.Align(style.Center), style.NoShrink(true)).Children(func() {
					if busy {
						button(buttonPlain, locales.ActionCancel(), nil).OnClick(func() {
							a.Store.CancelUpgrade(client.UpgradeToolALACRepair)
							a.Sync()
						})
						return
					}
					button(buttonPlain, locales.SettingsALACRepairScan(), nil).OnClick(func() {
						a.Store.ScanUpgrade(client.UpgradeToolALACRepair, optsNow())
						a.Sync()
					})
					button(buttonPrimary, locales.SettingsALACRepairRun(), nil).OnClick(func() {
						a.Store.RunUpgrade(client.UpgradeToolALACRepair, optsNow())
						a.Sync()
					})
				})
			})
		})

		// Mode selector (DB damaged records vs Selected folder) + optional folder input.
		ui.Column().Style(style.PaddingLeft(50), style.Gap(8)).Children(func() {
			choices := []settingsChoice{
				{value: client.UpgradeScopeDB, label: locales.SettingsALACRepairScopeDB()},
				{value: client.UpgradeScopeDir, label: locales.SettingsALACRepairScopeDir()},
			}
			sel := settingsSelect("alac-repair-scope", locales.SettingsALACRepairTitle(), 220, scopeSig, choices)
			sel.OnChange(func() {
				a.set.alacRepairScope = scopeSig.Peek()
				a.Sync()
			})

			ui.Show(func() bool {
				return scopeSig.Get() == client.UpgradeScopeDir
			}, func() {
				ui.Row().Style(style.Width(style.Fill), style.Gap(8), style.Align(style.Center), a.settingsReveal()).Children(func() {
					ui.TextInput(dirSig).Key("alac-repair-dir").
						Placeholder(locales.SettingsALACRepairDirPlaceholder()).
						Style(
							style.Grow(1), style.Height(32), style.Padding(0, 10),
							style.Radius(radiusControl), style.Background(adaptiveInk.Track),
							style.BorderWidth(1), style.BorderColor(adaptiveInk.Line),
							style.FontSize(12.5), style.TextColor(adaptiveInk.Fg),
						).OnChange(func() {
						a.set.alacRepairDir = dirSig.Peek()
					})
					ui.Show(func() bool {
						return a.sig.appRuntime.Get().Settings.Mode == mode.Standalone
					}, func() {
						button(buttonPlain, locales.ActionChooseEllipsis(), nil).Style(style.Height(32), style.NoShrink(true)).OnClick(func() {
							start := strings.TrimSpace(dirSig.Peek())
							if start == "" {
								start = valueText(a.configVal("download.downloads_dir"))
							}
							a.Act.ChooseFolder(start, func(dir string) {
								if dir != "" {
									dirSig.Set(dir)
									a.set.alacRepairDir = dir
									a.Sync()
								}
							})
						})
					})
				})
			})
		})
	})
}

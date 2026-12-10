package ui

import (
	"fmt"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/locales"
	"amdl/internal/buildinfo"
	"amdl/internal/client"
)

// upgradeDisplayVersion extracts "major.minor" (e.g. "2.5") from clean release
// or prerelease tags (v2.5.0, v2.5.0-rc.1) and returns "" for untagged dev or
// git-describe snapshots so upgrade titles never print a stale minor version.
func upgradeDisplayVersion(raw string) string {
	v := strings.TrimPrefix(strings.TrimSpace(raw), "v")
	if v == "" || v == "dev" || strings.Contains(v, "-dirty") || hasGitDescribeSuffix(v) {
		return ""
	}
	core := v
	if i := strings.IndexAny(core, "-+"); i >= 0 {
		core = core[:i]
	}
	parts := strings.Split(core, ".")
	if len(parts) < 2 {
		return ""
	}
	for _, p := range parts[:2] {
		if p == "" {
			return ""
		}
		for _, ch := range p {
			if ch < '0' || ch > '9' {
				return ""
			}
		}
	}
	return parts[0] + "." + parts[1]
}

// hasGitDescribeSuffix reports whether v contains a git-describe commit count
// and hash suffix such as "-25-gbee19190".
func hasGitDescribeSuffix(v string) bool {
	idx := strings.Index(v, "-g")
	if idx <= 1 {
		return false
	}
	prev := strings.LastIndexByte(v[:idx], '-')
	if prev < 0 || prev+1 >= idx {
		return false
	}
	for _, ch := range v[prev+1 : idx] {
		if ch < '0' || ch > '9' {
			return false
		}
	}
	return true
}

func currentUpgradeTitle() string {
	return locales.SetupUpgradeTitle(upgradeDisplayVersion(buildinfo.Get().Version))
}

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

// OpenUpgradeGuide opens ScreenSetup on the generalized major-upgrade migration
// tools screen (such as Faststart M4A lossless container migration). When first
// is true it runs as the standalone launch guide; when false it behaves as a
// re-enterable maintenance view that returns to back (typically Settings).
func (a *App) OpenUpgradeGuide(first bool) {
	back := a.Screen
	if back == ScreenSetup || back == ScreenAlbum {
		back = ScreenHome
	}
	scope := client.UpgradeScopeDB
	preserveMtime := true
	if tool := a.Store.Upgrades.Tool(client.UpgradeToolFaststartM4A); tool != nil {
		if tool.Options.Scope == client.UpgradeScopeDir {
			scope = client.UpgradeScopeDir
		}
		if tool.Options.PreserveModTime != nil {
			preserveMtime = *tool.Options.PreserveModTime
		}
	}
	f := &a.su
	*f = setupForm{
		first:        first,
		back:         back,
		mode:         a.Settings.Mode,
		serverAddr:   a.Settings.RemoteURL,
		upgradeTools: true,
		upgradeScope: scope,
		upgradeMtime: preserveMtime,
	}
	f.ensureSignals()
	f.syncSignals()
	a.Store.CloseDetail()
	a.Screen = ScreenSetup
	a.Sync()
	if !a.Store.Upgrades.Loaded && !a.Store.Upgrades.Loading {
		a.Store.LoadUpgrades(nil)
	}
}

func (a *App) setupUpgrade() {
	f := &a.su
	legacy := f.upgrade
	if legacy == nil {
		return
	}

	a.setupHero(false, currentUpgradeTitle(), locales.SetupUpgradeSubtitle())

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

func (a *App) primaryUpgradeTool() *client.UpgradeTool {
	if t := a.Store.Upgrades.Tool(client.UpgradeToolFaststartM4A); t != nil {
		return t
	}
	if len(a.Store.Upgrades.Tools) > 0 {
		return &a.Store.Upgrades.Tools[0]
	}
	return nil
}

func (a *App) upgradeFootState() (state string, actionable int) {
	t := a.primaryUpgradeTool()
	if t == nil {
		if a.Store.Upgrades.Loading {
			return client.UpgradeStateScanning, 0
		}
		return client.UpgradeStateIdle, 0
	}
	if t.Probe != nil {
		actionable = t.Probe.Actionable
	}
	return t.State, actionable
}

type setupFootItem struct {
	key     string
	label   string
	onClick func()
}

// upgradeFootItems groups all secondary upgrade actions cleanly in the quiet
// centered footnote below the primary CTA (U-06: primary card stays pure).
func (a *App) upgradeFootItems(toolState string, actionable int, optsOpen bool) []setupFootItem {
	f := &a.su
	t := a.primaryUpgradeTool()
	switch toolState {
	case client.UpgradeStateScanning:
		return []setupFootItem{{
			key:   "upgrade-skip-scan",
			label: locales.UpgradeSkipScanFootnote(),
			onClick: func() {
				if t != nil {
					a.Store.DismissUpgrade(t.ID, true)
					a.dismissUpgradeClient(t.ID)
				}
				a.leaveUpgradeGuide()
			},
		}}
	case client.UpgradeStateRunning:
		return []setupFootItem{{
			key:   "upgrade-cancel-run",
			label: locales.UpgradeCancelFootnote(),
			onClick: func() {
				if t != nil {
					a.Store.CancelUpgrade(t.ID)
				}
			},
		}}
	case client.UpgradeStateDone:
		return nil
	default:
		var items []setupFootItem
		optsLabel := locales.UpgradeOptionsOpen()
		if optsOpen {
			optsLabel = locales.UpgradeOptionsClose()
		}
		items = append(items, setupFootItem{
			key:   "upgrade-toggle-options",
			label: optsLabel,
			onClick: func() {
				f.upgradeOptsOpen = !f.upgradeOptsOpen
				a.Sync()
			},
		})
		if actionable > 0 || toolState == client.UpgradeStateFailed || toolState == client.UpgradeStateCancelled {
			items = append(items, setupFootItem{
				key:   "upgrade-skip-later",
				label: locales.UpgradeSkipFootnote(),
				onClick: func() {
					if t != nil {
						a.Store.DismissUpgrade(t.ID, true)
						a.dismissUpgradeClient(t.ID)
					}
					a.leaveUpgradeGuide()
				},
			})
		}
		return items
	}
}

func (a *App) dismissUpgradeClient(id string) {
	if a.Demo || id == "" {
		return
	}
	if a.Settings.UpgradeDismissed(id) {
		return
	}
	s := a.Settings
	s.DismissUpgrade(id)
	a.Act.ApplySettings(s)
}

func (a *App) leaveUpgradeGuide() {
	a.su.upgradeTools = false
	a.su.upgradeOptsOpen = false
	if a.su.first || a.su.back == ScreenSetup {
		if a.Demo {
			a.Go(ScreenQueue)
		} else {
			a.Go(ScreenHome)
		}
		return
	}
	a.Go(a.su.back)
}

func (a *App) setupUpgradeTools() {
	f := &a.su
	f.ensureSignals()

	a.setupHeroFn(false, func() (string, string) {
		_ = a.sig.revSetup.Get()
		_ = a.sig.revServer.Get()
		t := a.primaryUpgradeTool()
		if t == nil {
			return currentUpgradeTitle(), locales.UpgradeGuideScanningSubtitle()
		}
		switch t.State {
		case client.UpgradeStateScanning:
			return currentUpgradeTitle(), locales.UpgradeGuideScanningSubtitle()
		case client.UpgradeStateRunning:
			return locales.UpgradeGuideRunningTitle(), locales.UpgradeGuideRunningSubtitle()
		case client.UpgradeStateDone:
			return locales.UpgradeGuideDoneTitle(), locales.UpgradeGuideDoneSubtitle()
		default:
			return currentUpgradeTitle(), locales.UpgradeGuideSubtitle()
		}
	})

	card().Key("upgrade-tools-card").Style(
		style.Padding(0), style.Gap(0), style.Radius(20),
		style.BorderWidth(1), style.BorderColor(adaptiveInk.Line),
	).Children(func() {
		a.setupFaststartToolRow()
	})

	ui.Show(func() bool {
		_ = a.sig.revServer.Get()
		t := a.primaryUpgradeTool()
		return a.Store.Upgrades.Err != "" || (t != nil && t.LastError != "")
	}, func() {
		ui.Text(func() string {
			_ = a.sig.revServer.Get()
			if a.Store.Upgrades.Err != "" {
				return a.Store.Upgrades.Err
			}
			if t := a.primaryUpgradeTool(); t != nil {
				return t.LastError
			}
			return ""
		}).Style(style.FontSize(12), style.TextColor(adaptiveInk.Bad), style.LineHeight(1.45), style.TextAlign(style.Center))
	})

	type ctaKey struct {
		state      string
		actionable int
		busy       bool
	}
	ui.DynamicOn(func() ctaKey {
		_ = a.sig.revSetup.Get()
		_ = a.sig.revServer.Get()
		t := a.primaryUpgradeTool()
		if t == nil {
			return ctaKey{state: client.UpgradeStateScanning, busy: true}
		}
		act := 0
		if t.Probe != nil {
			act = t.Probe.Actionable
		}
		return ctaKey{state: t.State, actionable: act, busy: a.Store.Upgrades.Busy}
	}, func(ck ctaKey) {
		t := a.primaryUpgradeTool()
		var label string
		disabled := ck.busy
		var onClick func()

		switch ck.state {
		case client.UpgradeStateScanning:
			label = locales.UpgradeScanningBtn()
			disabled = true
		case client.UpgradeStateRunning:
			label = locales.UpgradeMoveBackgroundAction()
			disabled = false
			onClick = func() {
				a.leaveUpgradeGuide()
			}
		case client.UpgradeStateDone:
			label = locales.UpgradeEnterAMDLAction()
			disabled = false
			onClick = func() {
				if t != nil {
					a.Store.DismissUpgrade(t.ID, true)
					a.dismissUpgradeClient(t.ID)
				}
				a.leaveUpgradeGuide()
			}
		case client.UpgradeStateFailed, client.UpgradeStateCancelled:
			label = locales.UpgradeRetryAction(ck.actionable)
			onClick = func() {
				if t != nil {
					f.upgradeOptsOpen = false
					a.Sync()
					a.Store.RunUpgrade(t.ID, a.currentUpgradeOptions())
				}
			}
		default:
			if ck.actionable > 0 {
				label = locales.UpgradeStartAction(ck.actionable)
				onClick = func() {
					if t != nil {
						f.upgradeOptsOpen = false
						a.Sync()
						a.Store.RunUpgrade(t.ID, a.currentUpgradeOptions())
					}
				}
			} else if t != nil && t.Probe != nil {
				label = locales.UpgradeEnterAMDLAction()
				onClick = func() {
					a.Store.DismissUpgrade(t.ID, true)
					a.dismissUpgradeClient(t.ID)
					a.leaveUpgradeGuide()
				}
			} else {
				label = locales.UpgradeRescanAction()
				onClick = func() {
					if t != nil {
						a.Store.ScanUpgrade(t.ID, a.currentUpgradeOptions())
					}
				}
			}
		}

		btn := button(buttonPrimary, label, nil).Disabled(disabled).Style(
			style.Width(style.Fill), style.Height(42), style.Radius(12),
		)
		if onClick != nil {
			btn.OnClick(onClick)
		}
	})
}

func (a *App) currentUpgradeOptions() client.UpgradeOptions {
	scope := a.su.upgradeScope
	if scope != client.UpgradeScopeDir {
		scope = client.UpgradeScopeDB
	}
	preserve := a.su.upgradeMtime
	return client.UpgradeOptions{
		Scope:           scope,
		PreserveModTime: client.UpgradeBoolPtr(preserve),
	}
}

func (a *App) setupFaststartToolRow() {
	f := &a.su
	pctAnim := ui.AnimateTo(func() float32 {
		_ = a.sig.revServer.Get()
		return a.faststartProgressPct()
	}, ui.Snappy)

	ui.Column().Key("upgrade-tool-faststart").Children(func() {
		// Primary tool row: clean icon well + 2-line title/sub + single right-aligned
		// tabular metric (matching setupInfoRow; no competing button on this row).
		ui.Row().Style(style.MinHeight(68), style.Padding(14, 16), style.Gap(14), style.Align(style.Center)).Children(func() {
			ui.DynamicOn(func() string {
				_ = a.sig.revServer.Get()
				if t := a.primaryUpgradeTool(); t != nil {
					if t.State == client.UpgradeStateIdle && t.Probe != nil && t.Probe.Actionable == 0 {
						return client.UpgradeStateDone
					}
					return t.State
				}
				return client.UpgradeStateScanning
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

			ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(3)).Children(func() {
				ui.Text(locales.UpgradeFaststartTitle()).Style(style.FontSize(13.5), style.FontWeight(600), style.SingleLine(true), style.Ellipsis("…"))
				ui.Text(func() string {
					_ = a.sig.revServer.Get()
					return a.faststartSubText()
				}).Style(style.FontSize(12), style.TextColor(adaptiveInk.Muted), style.SingleLine(true), style.Ellipsis("…"))
			})

			ui.Text(func() string {
				_ = a.sig.revServer.Get()
				return a.faststartStatText()
			}).Style(
				style.Font(MonoFont), style.FontSize(12), style.FontWeight(600),
				style.FontFeatures("tnum"), style.SingleLine(true), style.NoShrink(true),
				style.TextColor(func() style.Color {
					_ = a.sig.revServer.Get()
					return a.faststartStatColor()
				}),
			)
		})

		// Smooth full-width progress bar while scanning or migrating.
		ui.Show(func() bool {
			_ = a.sig.revServer.Get()
			t := a.primaryUpgradeTool()
			return t != nil && (t.State == client.UpgradeStateScanning || t.State == client.UpgradeStateRunning)
		}, func() {
			ui.Column().Key("upgrade-progress-strip").Style(
				style.Padding(0, 16, 14, 16), style.Gap(7),
				a.revealMotion(),
			).Children(func() {
				ui.Box().Style(
					style.Width(style.Fill), style.Height(4), style.Radius(radiusFull),
					style.Background(adaptiveInk.Track), style.Overflow(style.Clip),
				).Children(func() {
					ui.Box().Style(
						style.Height(style.Fill), style.Radius(radiusFull),
						style.Background(adaptiveInk.Accent),
						style.Width(func() style.Length {
							return style.Percent(pctAnim.Get())
						}),
					)
				})
				ui.Row().Style(style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(10)).Children(func() {
					ui.Text(func() string {
						_ = a.sig.revServer.Get()
						return a.faststartProgressLeft()
					}).Style(style.Font(MonoFont), style.FontSize(11), style.FontFeatures("tnum"), style.TextColor(adaptiveInk.Faint), style.SingleLine(true), style.Ellipsis("…"), style.Shrink(1))
					ui.Text(func() string {
						_ = a.sig.revServer.Get()
						return a.faststartProgressRight()
					}).Style(style.Font(MonoFont), style.FontSize(11), style.FontFeatures("tnum"), style.TextColor(adaptiveInk.Faint), style.SingleLine(true), style.NoShrink(true))
				})
			})
		})

		// In-place options drawer (U-01/U-03/U-07/U-08, matching sync_guide.go:
		// full-width hairline-delimited sections, native AMDL segmented control +
		// dynamic 1-line description, and right-aligned native switch).
		ui.Show(func() bool {
			_ = a.sig.revSetup.Get()
			_ = a.sig.revServer.Get()
			t := a.primaryUpgradeTool()
			if t != nil && (t.State == client.UpgradeStateScanning || t.State == client.UpgradeStateRunning || t.State == client.UpgradeStateDone) {
				return false
			}
			return f.upgradeOptsOpen
		}, func() {
			ui.Column().Key("upgrade-options-drawer").Style(
				style.BorderWidth(1, 0, 0, 0), style.BorderColor(adaptiveInk.Line),
				a.revealMotion(),
			).Dividers(style.Rule{Width: 1, Color: adaptiveInk.Line}).Children(func() {
				// Scope choice: Title -> native segmented -> 1-line dynamic description.
				ui.Column().Style(style.Padding(14, 16), style.Gap(8)).Children(func() {
					label(locales.UpgradeScopeLabel())
					ui.Row().Children(func() {
						segmented("upgrade-scope-seg", f.upgradeScopeSig, []string{
							locales.UpgradeScopeDB(),
							locales.UpgradeScopeDir(),
						}, nil)
					})
					ui.Watch(func() int {
						return f.upgradeScopeSig.Get()
					}, func(idx, prev int) {
						if idx == prev {
							return
						}
						nextScope := client.UpgradeScopeDB
						if idx == 1 {
							nextScope = client.UpgradeScopeDir
						}
						if f.upgradeScope == nextScope {
							return
						}
						f.upgradeScope = nextScope
						a.Sync()
						if t := a.primaryUpgradeTool(); t != nil {
							a.Store.ScanUpgrade(t.ID, a.currentUpgradeOptions())
						}
					})
					ui.Text(func() string {
						if f.upgradeScopeSig.Get() == 1 {
							return locales.UpgradeScopeDirDesc()
						}
						return locales.UpgradeScopeDBDesc()
					}).Style(style.FontSize(11.5), style.TextColor(adaptiveInk.Muted), style.LineHeight(1.4))
				})

				// Preserve mtime row: Title + concise sub on left, native toggle on right.
				ui.Row().Style(style.Padding(12, 16), style.Gap(12), style.Align(style.Center)).Children(func() {
					ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(2)).Children(func() {
						ui.Text(locales.UpgradePreserveMtimeLabel()).Style(style.FontSize(13), style.FontWeight(550))
						ui.Text(locales.UpgradePreserveMtimeDesc()).Style(style.FontSize(11.5), style.TextColor(adaptiveInk.Muted), style.LineHeight(1.4))
					})
					toggle("upgrade-preserve-mtime", f.upgradeMtimeSig, locales.UpgradePreserveMtimeLabel()).Style(style.NoShrink(true)).OnChange(func() {
						f.upgradeMtime = f.upgradeMtimeSig.Peek()
						a.Sync()
					})
				})
			})
		})
	})
}

func (a *App) faststartStatText() string {
	t := a.primaryUpgradeTool()
	if t == nil {
		return locales.UpgradeScanningStat()
	}
	switch t.State {
	case client.UpgradeStateScanning:
		return locales.UpgradeScanningStat()
	case client.UpgradeStateRunning:
		if t.Progress != nil && t.Progress.Total > 0 {
			return fmt.Sprintf("%d / %d", t.Progress.Processed, t.Progress.Total)
		}
		return locales.UpgradeScanningStat()
	case client.UpgradeStateDone:
		if t.LastRun != nil {
			return locales.UpgradeFaststartMigratedStat(t.LastRun.Migrated)
		}
		return locales.UpgradeFaststartMigratedStat(0)
	case client.UpgradeStateFailed:
		return locales.UpgradeFaststartInterruptedStat()
	default:
		if t.Probe != nil {
			if t.Probe.Actionable == 0 {
				return locales.UpgradeFaststartAllCompliantStat()
			}
			return locales.UpgradeFaststartStat(t.Probe.Actionable, t.Probe.Scanned)
		}
		return ""
	}
}

func (a *App) faststartStatColor() style.Color {
	t := a.primaryUpgradeTool()
	if t == nil {
		return adaptiveInk.Faint
	}
	switch t.State {
	case client.UpgradeStateScanning:
		return adaptiveInk.Faint
	case client.UpgradeStateDone:
		return adaptiveInk.OK
	case client.UpgradeStateFailed:
		return adaptiveInk.Bad
	default:
		if t.Probe != nil && t.Probe.Actionable == 0 {
			return adaptiveInk.OK
		}
		return adaptiveInk.Accent
	}
}

func (a *App) faststartSubText() string {
	t := a.primaryUpgradeTool()
	if t == nil {
		return locales.UpgradeScanningMeta(0, 0)
	}
	switch t.State {
	case client.UpgradeStateScanning:
		if t.Progress != nil {
			return locales.UpgradeScanningMeta(t.Progress.Processed, t.Progress.Total)
		}
		return locales.UpgradeScanningMeta(0, 0)
	case client.UpgradeStateRunning:
		if t.Progress != nil && t.Progress.CurrentItem != "" {
			return t.Progress.CurrentItem
		}
		return locales.UpgradeGuideRunningSubtitle()
	case client.UpgradeStateDone:
		if t.LastRun != nil {
			return locales.UpgradeDoneSub(t.LastRun.Skipped, t.LastRun.Failed, formatUpgradeDuration(t.LastRun.DurationMS), a.su.upgradeMtime)
		}
		return locales.UpgradeGuideDoneSubtitle()
	default:
		if t.Probe != nil {
			if t.Probe.Actionable == 0 {
				return locales.UpgradeFaststartAllCompliantSub(t.Probe.Scanned)
			}
			return locales.UpgradeFaststartSub(formatUpgradeBytes(t.Probe.EstimatedBytes))
		}
		return locales.UpgradeGuideSubtitle()
	}
}

func (a *App) faststartProgressPct() float32 {
	t := a.primaryUpgradeTool()
	if t == nil || t.Progress == nil || t.Progress.Total <= 0 {
		return 18
	}
	pct := float32(t.Progress.Processed) * 100 / float32(t.Progress.Total)
	if pct < 4 {
		return 4
	}
	if pct > 100 {
		return 100
	}
	return pct
}

func (a *App) faststartProgressLeft() string {
	t := a.primaryUpgradeTool()
	if t == nil || t.Progress == nil {
		return ""
	}
	if t.State == client.UpgradeStateScanning {
		return locales.UpgradeScanningMeta(t.Progress.Processed, t.Progress.Total)
	}
	if t.Progress.RateBytesPerSec > 0 {
		return fmt.Sprintf("%s/s", formatUpgradeBytes(t.Progress.RateBytesPerSec))
	}
	return ""
}

func (a *App) faststartProgressRight() string {
	t := a.primaryUpgradeTool()
	if t == nil || t.Progress == nil || t.Progress.Total <= 0 {
		return ""
	}
	pct := min(100, t.Progress.Processed*100/t.Progress.Total)
	return fmt.Sprintf("%d%%", pct)
}

func formatUpgradeBytes(b int64) string {
	const (
		kib = 1024
		mib = 1024 * kib
		gib = 1024 * mib
	)
	switch {
	case b >= gib:
		return fmt.Sprintf("%.1f GiB", float64(b)/float64(gib))
	case b >= mib:
		return fmt.Sprintf("%.0f MiB", float64(b)/float64(mib))
	case b >= kib:
		return fmt.Sprintf("%.0f KiB", float64(b)/float64(kib))
	default:
		return fmt.Sprintf("%d B", b)
	}
}

func formatUpgradeDuration(ms int64) string {
	if ms < 1000 {
		return fmt.Sprintf("%dms", max(1, ms))
	}
	sec := ms / 1000
	if sec < 60 {
		return fmt.Sprintf("%ds", sec)
	}
	return fmt.Sprintf("%dm%02ds", sec/60, sec%60)
}

// demoUpgradeScenarioBar renders a single quiet popover menu trigger in the
// top-left titlebar exclusively during interactive WASM / -demo sessions,
// avoiding pill clutter while keeping every scenario one click away.
func (a *App) demoUpgradeScenarioBar() {
	scenarioLabel := func(id string) string {
		zh := locales.Current() == "zh-Hans" || locales.Current() == "zh-Hant"
		switch id {
		case "scanning":
			return pick(zh, "扫描中", "Scanning")
		case "legacy":
			return pick(zh, "旧版 Wrapper（2.3 升级）", "Legacy Wrapper (from 2.3)")
		case "running":
			return pick(zh, "迁移中", "Migrating")
		case "done":
			return pick(zh, "已完成", "Complete")
		case "error":
			return pick(zh, "空间不足", "Disk Full Error")
		case "compliant":
			return pick(zh, "全部合规", "All Compliant")
		case "home":
			return pick(zh, "主界面", "Main App")
		default:
			return pick(zh, "待迁移", "Ready to Upgrade")
		}
	}

	b := ui.ButtonBase().Key("demo-scenario-menu").Style(
		stBtnGhost, style.Height(28), style.Padding(0, 10), style.Gap(5),
	).Group()
	b.PopoverMenuButton(func(m *ui.Menu) {
		zh := locales.Current() == "zh-Hans" || locales.Current() == "zh-Hant"
		scenarios := []string{"ready", "scanning", "legacy", "running", "done", "error", "compliant", "home"}
		for _, id := range scenarios {
			sc := id
			title := scenarioLabel(sc)
			if a.DemoActiveScenario == sc || (a.DemoActiveScenario == "" && sc == "ready") {
				title = "✓ " + title
			}
			m.Item(title).OnClick(func() { a.DemoScenario(sc) })
		}
		m.Separator()
		themeLabel := pick(zh, "切换浅色主题", "Switch to Light")
		if a.Theme == "light" {
			themeLabel = pick(zh, "切换深色主题", "Switch to Dark")
		}
		m.Item(themeLabel).OnClick(func() { a.DemoScenario("toggle-theme") })
		langLabel := "切换中文"
		if zh {
			langLabel = "Switch to English"
		}
		m.Item(langLabel).OnClick(func() { a.DemoScenario("toggle-lang") })
	})
	b.Children(func() {
		ui.Text(func() string {
			_ = a.sig.revSetup.Get()
			return "Demo · " + scenarioLabel(a.DemoActiveScenario)
		}).Style(style.FontSize(12), style.FontWeight(500), stGhostChildInk, style.SingleLine(true))
		ui.Icon(icChevron).Style(style.FontSize(11), stGhostChildInk)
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

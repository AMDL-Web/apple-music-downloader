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

// OpenUpgradePipeline opens ScreenSetup on one unified multi-version upgrade
// pipeline (for example [LegacyWrapper, FaststartM4A] when upgrading across
// v2.3 -> v2.5+). Stages advance linearly without resetting step progress.
func (a *App) OpenUpgradePipeline(legacy *mode.LegacyWrapper, includeFaststart bool, first bool) {
	var stages []upgradePipelineStage
	if legacy != nil && legacy.HasAnything() {
		stages = append(stages, upgradeStageLegacy)
	}
	if includeFaststart {
		stages = append(stages, upgradeStageFaststart)
	}
	if len(stages) == 0 {
		a.OpenSetup(mode.Standalone)
		return
	}
	back := a.Screen
	if back == ScreenSetup || back == ScreenAlbum {
		back = ScreenHome
	}
	scope := client.UpgradeScopeDB
	preserveMtime := true
	step := 0
	if stages[0] == upgradeStageFaststart {
		if tool := a.Store.Upgrades.Tool(client.UpgradeToolFaststartM4A); tool != nil {
			if tool.Options.Scope == client.UpgradeScopeDir {
				scope = client.UpgradeScopeDir
			}
			if tool.Options.PreserveModTime != nil {
				preserveMtime = *tool.Options.PreserveModTime
			}
			if tool.State == client.UpgradeStateFailed || tool.State == client.UpgradeStateCancelled {
				step = 2
			}
		}
	}
	modeKind := a.Settings.Mode
	if legacy != nil && legacy.HasAnything() {
		modeKind = mode.Standalone
	}
	f := &a.su
	*f = setupForm{
		first:           first,
		back:            back,
		mode:            modeKind,
		serverAddr:      a.Settings.RemoteURL,
		upgrade:         legacy,
		upgradeStages:   stages,
		upgradeStageIdx: 0,
		upgradeTools:    includeFaststart,
		upgradeStep:     step,
		upgradeScope:    scope,
		upgradeMtime:    preserveMtime,
	}
	if legacy != nil && legacy.HasAnything() && a.Setup != nil {
		a.Setup.ForgetServer()
	}
	f.ensureSignals()
	f.syncSignals()
	a.Store.CloseDetail()
	a.Screen = ScreenSetup
	a.Sync()
	if includeFaststart && !a.Store.Upgrades.Loaded && !a.Store.Upgrades.Loading {
		a.Store.LoadUpgrades(nil)
	}
}

// OpenUpgrade opens ScreenSetup on the legacy wrapper cleanup stage.
func (a *App) OpenUpgrade(legacy *mode.LegacyWrapper) {
	a.OpenUpgradePipeline(legacy, false, true)
}

// OpenUpgradeGuide opens ScreenSetup on the Faststart migration stage.
func (a *App) OpenUpgradeGuide(first bool) {
	a.OpenUpgradePipeline(nil, true, first)
}

// setupUpgradePipeline renders the unified multi-version upgrade pipeline:
// spacious unboxed stage content + balanced macOS footer with centered dots.
func (a *App) setupUpgradePipeline() {
	f := &a.su
	f.ensureSignals()

	ui.DynamicOn(func() upgradePipelineStage {
		_ = a.sig.revSetup.Get()
		return a.currentUpgradeStage()
	}, func(stage upgradePipelineStage) {
		switch stage {
		case upgradeStageLegacy:
			a.setupLegacyPipelineStage()
		case upgradeStageFaststart:
			a.setupFaststartPipelineStage()
		}
	})
}

func (a *App) setupLegacyPipelineStage() {
	f := &a.su
	legacy := f.upgrade
	if legacy == nil {
		return
	}

	ui.DynamicOn(func() int {
		_ = a.sig.revSetup.Get()
		return f.upgradeStep
	}, func(step int) {
		ui.Column().Key(fmt.Sprintf("legacy-stage-%d", step)).Style(style.Width(style.Fill), style.Gap(24)).Children(func() {
			kicker := a.upgradeStageKicker()
			if step == 0 {
				upgradePipelineHeader(f.upgradeStageIdx == 0, kicker, currentUpgradeTitle(), locales.SetupUpgradeStepOverviewSub())
				upgradeAiryArchCompare()
				upgradeAiryFactList(legacyOverviewFacts())
				return
			}
			upgradePipelineHeader(false, kicker, locales.SetupUpgradeStepConfirmTitle(), locales.SetupUpgradeStepConfirmSub())
			var detected []upgradeAiryFact
			if legacy.WrapperAddress != "" {
				detected = append(detected, upgradeAiryFact{
					Icon: icServer, Title: locales.SetupUpgradeWrapperAddrTitle(),
					Body: legacy.WrapperAddress, Tone: "warn",
				})
			}
			if len(legacy.Accounts) > 0 {
				detected = append(detected, upgradeAiryFact{
					Icon: icPerson, Title: locales.SetupUpgradeAccountsTitle(),
					Body: legacyAccountsSummary(legacy.Accounts), Tone: "warn",
				})
			}
			if legacy.HasWrapperDir {
				detected = append(detected, upgradeAiryFact{
					Icon: icDisk, Title: locales.SetupUpgradeWrapperDirTitle(),
					Body: locales.SetupUpgradeWrapperDirSub(), Tone: "muted",
				})
			}
			upgradeAiryFactList(detected)
		})
	})

	ui.Show(func() bool {
		_ = a.sig.revSetup.Get()
		return f.upgradeErr != ""
	}, func() {
		ui.Text(func() string {
			_ = a.sig.revSetup.Get()
			return f.upgradeErr
		}).Style(style.FontSize(12.5), style.TextColor(adaptiveInk.Bad), style.LineHeight(1.45))
	})

	type legacyNavKey struct {
		step    int
		busy    bool
		hasMore bool
	}
	ui.DynamicOn(func() legacyNavKey {
		_ = a.sig.revSetup.Get()
		return legacyNavKey{
			step:    f.upgradeStep,
			busy:    f.upgradeBusy,
			hasMore: f.upgradeStageIdx+1 < len(f.upgradeStages),
		}
	}, func(nk legacyNavKey) {
		skipLbl := locales.SetupUpgradeKeepLink()
		if nk.hasMore {
			skipLbl = locales.UpgradeStepSkipStage()
		}
		onSkip := func() {
			if f.upgradeBusy {
				return
			}
			a.Act.SkipLegacyWrapper()
			if f.upgradeStageIdx+1 < len(f.upgradeStages) {
				a.advanceUpgradeStage()
				return
			}
			f.upgrade = nil
			f.upgradeErr = ""
			f.upgradeStages = nil
			a.Go(ScreenHome)
		}
		if nk.step == 0 {
			a.upgradePipelineFooter(
				false, false, nil,
				skipLbl, nk.busy, onSkip,
				locales.UpgradeStepNext(), false, func() {
					f.upgradeStep = 1
					a.Sync()
				},
			)
			return
		}
		label := locales.SetupUpgradeClearAction()
		if nk.busy {
			label = locales.SetupUpgradeClearing()
		}
		a.upgradePipelineFooter(
			true, nk.busy, func() {
				if f.upgradeBusy {
					return
				}
				f.upgradeStep = 0
				a.Sync()
			},
			skipLbl, nk.busy, onSkip,
			label, nk.busy, func() {
				a.triggerLegacyWrapperCleanup()
			},
		)
	})
}

func (a *App) triggerLegacyWrapperCleanup() {
	f := &a.su
	legacy := f.upgrade
	if legacy == nil || f.upgradeBusy {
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
		// In a multi-stage demo pipeline, advance directly to the next stage
		// inside the same pipeline so progress never resets.
		if a.Demo && f.upgradeStageIdx+1 < len(f.upgradeStages) {
			a.advanceUpgradeStage()
			return
		}
		f.upgradeStages = nil
		f.upgradeTools = false
		f.upgradeStep = 0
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

type setupFootItem struct {
	key     string
	label   string
	onClick func()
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
	a.su.upgrade = nil
	a.su.upgradeStages = nil
	a.su.upgradeStageIdx = 0
	a.su.upgradeTools = false
	a.su.upgradeStep = 0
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

func (a *App) setupFaststartPipelineStage() {
	f := &a.su
	f.ensureSignals()

	type bodyKey struct {
		step   int
		locked bool
		state  string
	}
	ui.DynamicOn(func() bodyKey {
		_ = a.sig.revSetup.Get()
		_ = a.sig.revServer.Get()
		st := client.UpgradeStateIdle
		if t := a.primaryUpgradeTool(); t != nil {
			st = t.State
		}
		return bodyKey{step: f.upgradeStep, locked: a.upgradeWizardLocked(), state: st}
	}, func(bk bodyKey) {
		kicker := a.upgradeStageKicker()
		if bk.state == client.UpgradeStateRunning {
			ui.Column().Key("faststart-running").Style(style.Width(style.Fill), style.Gap(24)).Children(func() {
				upgradePipelineHeader(false, kicker, locales.UpgradeGuideRunningTitle(), locales.UpgradeGuideRunningSubtitle())
				a.setupFaststartLiveProgressBlock()
			})
			return
		}
		if bk.state == client.UpgradeStateDone {
			ui.Column().Key("faststart-done").Style(style.Width(style.Fill), style.Gap(24)).Children(func() {
				upgradePipelineHeader(false, kicker, locales.UpgradeGuideDoneTitle(), locales.UpgradeGuideDoneSubtitle())
				a.setupFaststartStatusStrip()
			})
			return
		}

		switch bk.step {
		case 0:
			ui.Column().Key("faststart-step-0").Style(style.Width(style.Fill), style.Gap(22)).Children(func() {
				title := currentUpgradeTitle()
				sub := locales.UpgradeGuideSubtitle()
				if bk.state == client.UpgradeStateScanning {
					sub = locales.UpgradeGuideScanningSubtitle()
				}
				if f.upgradeStageIdx > 0 {
					title = locales.UpgradeFaststartTitle()
				}
				upgradePipelineHeader(f.upgradeStageIdx == 0, kicker, title, sub)
				a.setupFaststartStatusStrip()
				upgradeAiryCompare(faststartCompareRows())
			})
		case 1:
			ui.Column().Key("faststart-step-1").Style(style.Width(style.Fill), style.Gap(22)).Children(func() {
				upgradePipelineHeader(false, kicker, locales.UpgradeStepEffectsTitle(), locales.UpgradeStepEffectsSub())
				upgradeAiryFactList(faststartEffectFacts())
			})
		default:
			ui.Column().Key("faststart-step-2").Style(style.Width(style.Fill), style.Gap(22)).Children(func() {
				upgradePipelineHeader(false, kicker, locales.UpgradeStepConfirmTitle(), locales.UpgradeStepConfirmSub())
				a.setupFaststartStatusStrip()
				a.setupFaststartOptionsPanel()
			})
		}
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
		}).Style(style.FontSize(12.5), style.TextColor(adaptiveInk.Bad), style.LineHeight(1.45))
	})

	type ctaKey struct {
		step       int
		stageIdx   int
		state      string
		actionable int
		busy       bool
		canBack    bool
	}
	ui.DynamicOn(func() ctaKey {
		_ = a.sig.revSetup.Get()
		_ = a.sig.revServer.Get()
		t := a.primaryUpgradeTool()
		st := client.UpgradeStateScanning
		act := 0
		if t != nil {
			st = t.State
			if t.Probe != nil {
				act = t.Probe.Actionable
			}
		}
		canBack := f.upgradeStep > 0 || (f.upgradeStageIdx > 0 && f.upgrade != nil)
		return ctaKey{
			step:       f.upgradeStep,
			stageIdx:   f.upgradeStageIdx,
			state:      st,
			actionable: act,
			busy:       a.Store.Upgrades.Busy,
			canBack:    canBack,
		}
	}, func(ck ctaKey) {
		t := a.primaryUpgradeTool()

		if ck.state == client.UpgradeStateRunning {
			a.upgradePipelineFooter(
				false, false, nil,
				locales.UpgradeCancelFootnote(), false, func() {
					if t != nil {
						a.Store.CancelUpgrade(t.ID)
					}
				},
				locales.UpgradeMoveBackgroundAction(), false, func() {
					a.leaveUpgradeGuide()
				},
			)
			return
		}
		if ck.state == client.UpgradeStateDone {
			a.upgradePipelineFooter(
				false, false, nil,
				"", false, nil,
				locales.UpgradeEnterAMDLAction(), false, func() {
					if t != nil {
						a.Store.DismissUpgrade(t.ID, true)
						a.dismissUpgradeClient(t.ID)
					}
					a.advanceUpgradeStage()
				},
			)
			return
		}

		skipLbl := locales.UpgradeStepSkipStage()
		if ck.state == client.UpgradeStateScanning {
			skipLbl = locales.UpgradeSkipScanFootnote()
		} else if ck.actionable == 0 && ck.state == client.UpgradeStateIdle && t != nil && t.Probe != nil {
			skipLbl = ""
		}
		onSkip := func() {
			if t != nil {
				a.Store.DismissUpgrade(t.ID, true)
				a.dismissUpgradeClient(t.ID)
			}
			a.advanceUpgradeStage()
		}

		if ck.step == 0 {
			a.upgradePipelineFooter(
				ck.canBack, false, func() { a.stepUpgradePipelineBack() },
				skipLbl, false, onSkip,
				locales.UpgradeStepNext(), false, func() {
					f.upgradeStep = 1
					a.Sync()
				},
			)
			return
		}
		if ck.step == 1 {
			a.upgradePipelineFooter(
				true, false, func() { a.stepUpgradePipelineBack() },
				skipLbl, false, onSkip,
				locales.UpgradeStepNext(), false, func() {
					f.upgradeStep = 2
					a.Sync()
				},
			)
			return
		}

		// Step 2: Confirm & Execute.
		var label string
		disabled := ck.busy
		var onClick func()
		switch ck.state {
		case client.UpgradeStateScanning:
			label = locales.UpgradeScanningBtn()
			disabled = true
		case client.UpgradeStateFailed, client.UpgradeStateCancelled:
			label = locales.UpgradeRetryAction(ck.actionable)
			onClick = func() {
				if t != nil {
					a.Store.RunUpgrade(t.ID, a.currentUpgradeOptions())
				}
			}
		default:
			if ck.actionable > 0 {
				label = locales.UpgradeStartAction(ck.actionable)
				onClick = func() {
					if t != nil {
						a.Store.RunUpgrade(t.ID, a.currentUpgradeOptions())
					}
				}
			} else if t != nil && t.Probe != nil {
				label = locales.UpgradeEnterAMDLAction()
				onClick = func() {
					a.Store.DismissUpgrade(t.ID, true)
					a.dismissUpgradeClient(t.ID)
					a.advanceUpgradeStage()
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

		a.upgradePipelineFooter(
			true, false, func() { a.stepUpgradePipelineBack() },
			skipLbl, false, onSkip,
			label, disabled, onClick,
		)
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

// setupFaststartStatusStrip renders a clean unboxed live status strip directly
// on the backdrop (no opaque gray box cage).
func (a *App) setupFaststartStatusStrip() {
	pctAnim := ui.AnimateTo(func() float32 {
		_ = a.sig.revServer.Get()
		return a.faststartProgressPct()
	}, ui.Snappy)

	ui.Column().Key("faststart-status-strip").Style(
		style.Width(style.Fill),
		style.BorderWidth(1, 0, 1, 0), style.BorderColor(adaptiveInk.Line),
		style.Padding(12, 0), style.Gap(10),
	).Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Gap(12), style.Align(style.Center)).Children(func() {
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
					style.Width(30), style.Height(30), style.Radius(8), style.NoShrink(true),
					style.Background(bg), style.Align(style.Center), style.Justify(style.Center),
				).Children(func() {
					if ic == nil {
						ui.Spinner().Style(style.FontSize(14), style.TextColor(adaptiveInk.Accent))
					} else {
						ui.Icon(ic).Style(style.FontSize(14), style.TextColor(fg))
					}
				})
			})

			ui.Text(func() string {
				_ = a.sig.revServer.Get()
				return a.faststartSubText()
			}).Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.FontSize(13), style.TextColor(adaptiveInk.Fg), style.SingleLine(true), style.Ellipsis("…"))

			ui.Text(func() string {
				_ = a.sig.revServer.Get()
				return a.faststartStatText()
			}).Style(
				style.Font(MonoFont), style.FontSize(12.5), style.FontWeight(600),
				style.FontFeatures("tnum"), style.SingleLine(true), style.NoShrink(true),
				style.TextColor(func() style.Color {
					_ = a.sig.revServer.Get()
					return a.faststartStatColor()
				}),
			)
		})

		ui.Show(func() bool {
			_ = a.sig.revServer.Get()
			t := a.primaryUpgradeTool()
			return t != nil && t.State == client.UpgradeStateScanning
		}, func() {
			ui.Column().Style(style.Width(style.Fill), style.Gap(6)).Children(func() {
				ui.Box().Style(
					style.Width(style.Fill), style.Height(4), style.Radius(radiusFull),
					style.Background(adaptiveInk.Track), style.Overflow(style.Clip),
				).Children(func() {
					ui.Box().Style(
						style.Height(style.Fill), style.Radius(radiusFull),
						style.Background(adaptiveInk.Accent),
						style.Width(func() style.Length { return style.Percent(pctAnim.Get()) }),
					)
				})
				ui.Row().Style(style.Width(style.Fill), style.Justify(style.SpaceBetween), style.Gap(10)).Children(func() {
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
	})
}

// setupFaststartLiveProgressBlock renders the spacious running migration meter.
func (a *App) setupFaststartLiveProgressBlock() {
	pctAnim := ui.AnimateTo(func() float32 {
		_ = a.sig.revServer.Get()
		return a.faststartProgressPct()
	}, ui.Snappy)

	ui.Column().Key("faststart-live-progress").Style(
		style.Width(style.Fill), style.Radius(14),
		style.Background(adaptiveInk.Raise), style.Padding(20, 22), style.Gap(14),
	).Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Justify(style.SpaceBetween), style.Align(style.Center), style.Gap(12)).Children(func() {
			ui.Row().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Align(style.Center), style.Gap(10)).Children(func() {
				ui.Spinner().Style(style.FontSize(15), style.TextColor(adaptiveInk.Accent))
				ui.Text(func() string {
					_ = a.sig.revServer.Get()
					return a.faststartSubText()
				}).Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.FontSize(13.5), style.FontWeight(550), style.SingleLine(true), style.Ellipsis("…"))
			})
			ui.Text(func() string {
				_ = a.sig.revServer.Get()
				return a.faststartStatText()
			}).Style(
				style.Font(MonoFont), style.FontSize(13), style.FontWeight(600),
				style.FontFeatures("tnum"), style.TextColor(adaptiveInk.Accent), style.NoShrink(true),
			)
		})

		ui.Box().Style(
			style.Width(style.Fill), style.Height(6), style.Radius(radiusFull),
			style.Background(adaptiveInk.Track), style.Overflow(style.Clip),
		).Children(func() {
			ui.Box().Style(
				style.Height(style.Fill), style.Radius(radiusFull),
				style.Background(adaptiveInk.Accent),
				style.Width(func() style.Length { return style.Percent(pctAnim.Get()) }),
			)
		})

		ui.Row().Style(style.Width(style.Fill), style.Justify(style.SpaceBetween), style.Gap(12)).Children(func() {
			ui.Text(func() string {
				_ = a.sig.revServer.Get()
				return a.faststartProgressLeft()
			}).Style(style.Font(MonoFont), style.FontSize(12), style.FontFeatures("tnum"), style.TextColor(adaptiveInk.Muted), style.SingleLine(true), style.Ellipsis("…"), style.Shrink(1))
			ui.Text(func() string {
				_ = a.sig.revServer.Get()
				return a.faststartProgressRight()
			}).Style(style.Font(MonoFont), style.FontSize(12), style.FontFeatures("tnum"), style.TextColor(adaptiveInk.Muted), style.SingleLine(true), style.NoShrink(true))
		})
	})
}

// setupFaststartOptionsPanel renders the spacious Step 3 configuration controls
// directly on the backdrop without an enclosing gray box.
func (a *App) setupFaststartOptionsPanel() {
	f := &a.su
	ui.Column().Key("faststart-options-panel").Style(
		style.Width(style.Fill),
		style.Padding(4, 0), style.Gap(20),
	).Children(func() {
		ui.Column().Style(style.Width(style.Fill), style.Gap(8)).Children(func() {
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
			}).Style(style.FontSize(12.5), style.TextColor(adaptiveInk.Muted), style.LineHeight(1.45))
		})

		ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(adaptiveInk.Line))

		ui.Row().Style(style.Width(style.Fill), style.Gap(16), style.Align(style.Center)).Children(func() {
			ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(3)).Children(func() {
				ui.Text(locales.UpgradePreserveMtimeLabel()).Style(style.FontSize(13.5), style.FontWeight(600))
				ui.Text(locales.UpgradePreserveMtimeDesc()).Style(style.FontSize(12.5), style.TextColor(adaptiveInk.Muted), style.LineHeight(1.45))
			})
			toggle("upgrade-preserve-mtime", f.upgradeMtimeSig, locales.UpgradePreserveMtimeLabel()).Style(style.NoShrink(true)).OnChange(func() {
				f.upgradeMtime = f.upgradeMtimeSig.Peek()
				a.Sync()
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

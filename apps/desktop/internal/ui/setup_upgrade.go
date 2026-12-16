package ui

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/locales"
	"amdl/internal/buildinfo"
	"amdl/internal/client"
	"amdl/internal/config"
)

// upgradeDisplayVersion extracts "major.minor" (e.g. "2.5") from clean release
// or prerelease tags (v2.5.0, v2.5.0-rc.1) and returns "" for untagged dev or
// git-describe snapshots so upgrade titles never print a stale minor version.
func upgradeDisplayVersion(raw string) string {
	return mode.ReleaseMinor(raw)
}

func (a *App) currentReleaseVersion() string {
	if v := strings.TrimSpace(a.AppVersion); v != "" {
		return v
	}
	if a.Updater != nil && strings.TrimSpace(a.Updater.Current) != "" {
		return a.Updater.Current
	}
	return buildinfo.Get().Version
}

func (a *App) currentUpgradeTitle() string {
	return locales.SetupUpgradeTitle(upgradeDisplayVersion(a.currentReleaseVersion()))
}

// This is a one-time release note, not a second backend migration tool.
const tagPaddingNotice = "m4a-tag-padding-notice"

func (a *App) supportsTagPadding() bool {
	if a.Settings.Mode != mode.Remote {
		return true
	}
	t := a.Store.Upgrades.Tool(client.UpgradeToolFaststartM4A)
	return t != nil && (t.SupportsTagPadding || t.Probe != nil && t.Probe.PaddingChecked)
}

func (a *App) alreadyOfferedFaststart() bool {
	t := a.Store.Upgrades.Tool(client.UpgradeToolFaststartM4A)
	// The 2.5 wizard did not set the dismissal when a run was sent to the
	// background. Its welcome marker is available even before the server is
	// (LastSeenVersion was introduced in 2.5, so any non-empty value means the
	// user is already on 2.5+ and should not be hijacked by the legacy wizard).
	return a.Settings.UpgradeDismissed(client.UpgradeToolFaststartM4A) ||
		a.Settings.LastSeenVersion != "" ||
		t != nil && (t.Dismissed || t.PaddingOnly() || t.LastRun != nil && t.LastRun.Migrated > 0)
}

func (a *App) showTagPaddingNotice() bool {
	return a.supportsTagPadding() && a.alreadyOfferedFaststart() &&
		!a.Settings.UpgradeDismissed(tagPaddingNotice) &&
		!slices.Contains(a.su.upgradeStages, upgradeStageFaststart)
}

// markReleaseWelcomeSeen persists LastSeenVersion (and clears any pending
// relaunch welcome flag) once the user completes or skips the welcome stage.
func (a *App) markReleaseWelcomeSeen() {
	if a.Demo || a.Act == nil {
		return
	}
	ver := a.currentReleaseVersion()
	next := a.Settings
	next.MarkReleaseWelcomeSeen(ver)
	if a.showTagPaddingNotice() || a.supportsTagPadding() && slices.Contains(a.su.upgradeStages, upgradeStageFaststart) {
		next.DismissUpgrade(tagPaddingNotice)
	}
	if next == a.Settings {
		return
	}
	a.Settings = next
	a.Act.ApplySettings(next)
}

// markWASMWelcomeSeen records the current AMDL version in this browser's
// localStorage once the user enters AMDL from the WASM welcome screen.
func (a *App) markWASMWelcomeSeen() {
	if a.Demo || a.MarkWASMWelcomeSeen == nil {
		return
	}
	a.MarkWASMWelcomeSeen(a.currentReleaseVersion())
}

// OpenWASMConsoleWelcome opens ScreenSetup on the one-time Beta WebAssembly
// console welcome screen for the current browser and AMDL version.
func (a *App) OpenWASMConsoleWelcome(first bool) {
	a.openUpgradeStages(nil, []upgradePipelineStage{upgradeStageWASMWelcome}, first)
}

// OpenUpgradeToolGuide opens ScreenSetup on a specific backend migration tool
// (e.g. client.UpgradeToolFaststartM4A or client.UpgradeToolALACToFLAC).
func (a *App) OpenUpgradeToolGuide(toolID string, first bool) {
	stage := upgradePipelineStage(toolID)
	if stage != upgradeStageFaststart && stage != upgradeStageALACToFLAC {
		stage = upgradeStageFaststart
	}
	a.openUpgradeStages(nil, []upgradePipelineStage{stage}, first)
}

// OpenReleaseUpgrade opens ScreenSetup on a unified post-update pipeline in
// priority order: blocking legacy wrapper cleanup first, then recommended
// Faststart M4A migration, finishing with the concise release highlights page
// (which links to opt-in tools like ALAC-to-FLAC without auto-expanding them).
func (a *App) OpenReleaseUpgrade(includeWelcome bool, legacy *mode.LegacyWrapper, includeFaststart bool, first bool) {
	var stages []upgradePipelineStage
	if legacy != nil && legacy.HasAnything() {
		stages = append(stages, upgradeStageLegacy)
	}
	if includeFaststart && !(includeWelcome && a.alreadyOfferedFaststart()) {
		stages = append(stages, upgradeStageFaststart)
	}
	if includeWelcome {
		stages = append(stages, upgradeStageWelcome, upgradeStageRules, upgradeStageChanges)
	}
	a.openUpgradeStages(legacy, stages, first)
	if includeWelcome {
		a.su.upgradeWelcomeFlow = true
		a.Sync()
	}
}

// OpenReleaseWelcome opens ScreenSetup on the post-update release pipeline,
// putting recommended Faststart migration ahead of the highlights summary.
func (a *App) OpenReleaseWelcome(includeFaststart bool, first bool) {
	a.OpenReleaseUpgrade(true, nil, includeFaststart, first)
}

// OpenUpgradePipeline opens ScreenSetup on one unified multi-version upgrade
// pipeline (for example [LegacyWrapper, FaststartM4A] when upgrading across
// v2.3 -> v2.5+). Stages advance linearly without resetting step progress.
func (a *App) OpenUpgradePipeline(legacy *mode.LegacyWrapper, includeFaststart bool, first bool) {
	a.OpenReleaseUpgrade(false, legacy, includeFaststart, first)
}

func (a *App) openUpgradeStages(legacy *mode.LegacyWrapper, stages []upgradePipelineStage, first bool) {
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
	coverMode := client.UpgradeCoverModeAllJPEG
	step := 0
	hasTools := false
	for _, st := range stages {
		if st == upgradeStageFaststart || st == upgradeStageALACToFLAC {
			hasTools = true
		}
	}
	if stages[0] == upgradeStageFaststart || stages[0] == upgradeStageALACToFLAC {
		if tool := a.Store.Upgrades.Tool(string(stages[0])); tool != nil {
			if tool.Options.Scope == client.UpgradeScopeDir {
				scope = client.UpgradeScopeDir
			}
			if tool.Options.PreserveModTime != nil {
				preserveMtime = *tool.Options.PreserveModTime
			}
			if tool.Options.CoverMode != "" {
				coverMode = tool.Options.CoverMode
			}
			if tool.State == client.UpgradeStateFailed || tool.State == client.UpgradeStateCancelled {
				step = stages[0].stepCount() - 1
			}
		}
	}
	modeKind := a.Settings.Mode
	if legacy != nil && legacy.HasAnything() {
		modeKind = mode.Standalone
	}
	f := &a.su
	*f = setupForm{
		first:             first,
		back:              back,
		mode:              modeKind,
		serverAddr:        a.Settings.RemoteURL,
		upgrade:           legacy,
		upgradeStages:     stages,
		upgradeStageIdx:   0,
		upgradeTools:      hasTools,
		upgradeStep:       step,
		upgradeScope:      scope,
		upgradeMtime:      preserveMtime,
		upgradeCoverMode:  coverMode,
		welcomeRulePreset: 0,
		welcomeRuleInput:  welcomeRuleDefaults[0].input,
		welcomeRuleSep:    "; ",
		welcomeALACBroken: !slices.Contains(strs(a.Store.Config.Value("download.disabled_tags")), "ALACBROKEN"),
	}
	if legacy != nil && legacy.HasAnything() && a.Setup != nil {
		a.Setup.ForgetServer()
	}
	f.ensureSignals()
	f.syncSignals()
	a.Store.CloseDetail()
	a.Screen = ScreenSetup
	a.Sync()
	if hasTools && !a.Store.Upgrades.Loaded && !a.Store.Upgrades.Loading {
		a.Store.LoadUpgrades(nil)
	}
	// If the user opened an opt-in tool (like alac-to-flac-v1) that has never
	// been scanned yet and is idle, kick off a fast read-only scan immediately.
	if stages[0] == upgradeStageALACToFLAC || (stages[0] == upgradeStageFaststart && !first) {
		if tool := a.Store.Upgrades.Tool(string(stages[0])); tool != nil && tool.State == client.UpgradeStateIdle && tool.Probe == nil && !a.Store.Upgrades.HasActive() {
			a.Store.ScanUpgrade(tool.ID, a.currentUpgradeOptionsFor(tool.ID))
		}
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

func isWelcomePipelineStage(stage upgradePipelineStage) bool {
	return stage == upgradeStageWelcome || stage == upgradeStageRules || stage == upgradeStageChanges
}

// setupUpgradePipeline renders the unified multi-version upgrade pipeline:
// spacious unboxed stage content + balanced macOS footer with centered dots.
func (a *App) setupUpgradePipeline() {
	f := &a.su
	f.ensureSignals()

	ui.DynamicOn(func() upgradePipelineStage {
		_ = a.sig.revSetup.Get()
		st := a.currentUpgradeStage()
		if isWelcomePipelineStage(st) {
			return upgradeStageWelcome
		}
		return st
	}, func(stage upgradePipelineStage) {
		switch stage {
		case upgradeStageWelcome:
			a.setupWelcomePipelineStage()
		case upgradeStageWASMWelcome:
			a.setupWASMWelcomePipelineStage()
		case upgradeStageLegacy:
			a.setupLegacyPipelineStage()
		case upgradeStageFaststart:
			a.setupToolPipelineStage(client.UpgradeToolFaststartM4A)
		case upgradeStageALACToFLAC:
			a.setupToolPipelineStage(client.UpgradeToolALACToFLAC)
		}
	})
}

const (
	disabledTagsConfigKey = "download.disabled_tags"
	alacBrokenTagName     = "ALACBROKEN"
)

func withDisabledTag(items []string, tag string, disabled bool) []string {
	known := config.EmbeddedTagNames()
	next := make([]string, 0, len(items)+1)
	seen := false
	for _, k := range known {
		if k == tag {
			seen = true
			if disabled {
				next = append(next, k)
			}
			continue
		}
		if slices.Contains(items, k) {
			next = append(next, k)
		}
	}
	for _, item := range items {
		if item != tag && !slices.Contains(known, item) && !slices.Contains(next, item) {
			next = append(next, item)
		}
	}
	if !seen && disabled {
		next = append(next, tag)
	}
	return next
}

func (a *App) welcomeALACBrokenEnabled() bool {
	f := &a.su
	if f.welcomeALACBrokenDirty {
		return f.welcomeALACBroken
	}
	return !slices.Contains(strs(a.Store.Config.Value(disabledTagsConfigKey)), alacBrokenTagName)
}

func (a *App) setWelcomeALACBroken(want bool) {
	f := &a.su
	f.ensureSignals()
	if a.Store.Config.LockedBy(disabledTagsConfigKey) != "" {
		f.welcomeALACBroken = a.welcomeALACBrokenEnabled()
		f.welcomeALACBrokenSig.Set(f.welcomeALACBroken)
		return
	}
	f.welcomeALACBroken = want
	f.welcomeALACBrokenSig.Set(want)
	if a.Store.Client() != nil && a.Store.Config.Values != nil {
		items := strs(a.Store.Config.Value(disabledTagsConfigKey))
		next := withDisabledTag(items, alacBrokenTagName, !want)
		f.welcomeALACBrokenDirty = false
		a.Store.SetConfig(disabledTagsConfigKey, next)
		a.Sync()
		return
	}
	f.welcomeALACBrokenDirty = true
	if a.Store.Client() != nil {
		a.Store.WatchConfig()
	}
	a.Sync()
}

func (a *App) flushWelcomeALACBroken() {
	f := &a.su
	if !f.welcomeALACBrokenDirty || a.Store.Client() == nil || a.Store.Config.Values == nil {
		return
	}
	if a.Store.Config.LockedBy(disabledTagsConfigKey) != "" {
		f.welcomeALACBrokenDirty = false
		f.welcomeALACBroken = a.welcomeALACBrokenEnabled()
		f.welcomeALACBrokenSig.Set(f.welcomeALACBroken)
		return
	}
	items := strs(a.Store.Config.Value(disabledTagsConfigKey))
	next := withDisabledTag(items, alacBrokenTagName, !f.welcomeALACBroken)
	f.welcomeALACBrokenDirty = false
	a.Store.SetConfig(disabledTagsConfigKey, next)
}

// welcomeStageBodyHeight locks the body slot height across all 3 release
// welcome steps so the footer (divider, step dots, Back / Continue / Open AMDL)
// never shifts vertically between steps while staying scroll-free at 560px min
// window height.
const welcomeStageBodyHeight float32 = 376

type welcomeRuleSample struct {
	tagKey      string
	tagBefore   string
	tagAfter    string
	tagChanged  bool
	pathBefore  string
	pathAfter   string
	pathChanged bool
}

var welcomeRuleDefaults = []struct {
	tagKey string
	input  string
}{
	{tagKey: "ALBUM", input: "Glass Weather - EP"},
	{tagKey: "ARTIST", input: "Mira Solenne, Nightjar Coast"},
	{tagKey: "DATE", input: "2026-04-14T00:00:00Z"},
	{tagKey: "TITLE", input: "Glass Weather (feat. Nightjar)"},
}

var (
	welcomeSuffixRE = regexp.MustCompile(`(?i)\s+-\s+(?:EP|Single)\s*$`)
	welcomeFeatRE   = regexp.MustCompile(`(?i)\s*(?:\([^)]*(?:feat\.|ft\.|featuring)[^)]*\)|\[[^\]]*(?:feat\.|ft\.|featuring)[^\]]*\])`)
	welcomeYearRE   = regexp.MustCompile(`^(\d{4})[-/T]`)
)

func evalWelcomeRuleSample(preset int, input, sep string) welcomeRuleSample {
	if preset < 0 || preset >= len(welcomeRuleDefaults) {
		preset = 0
	}
	raw := strings.TrimSpace(input)
	switch preset {
	case 0: // Strip EP/Single from album tag and folder path.
		clean := strings.TrimSpace(welcomeSuffixRE.ReplaceAllString(raw, ""))
		changed := raw != "" && clean != "" && clean != raw
		return welcomeRuleSample{
			tagKey:      "ALBUM",
			tagBefore:   raw,
			tagAfter:    clean,
			tagChanged:  changed,
			pathBefore:  "Mira Solenne/" + raw + "/01. Track.m4a",
			pathAfter:   "Mira Solenne/" + clean + "/01. Track.m4a",
			pathChanged: changed,
		}
	case 1: // Join multi-artist credits with the chosen separator.
		parts := splitWelcomeArtists(raw)
		joined := raw
		changed := false
		if len(parts) >= 2 && sep != "" {
			joined = strings.Join(parts, sep)
			changed = joined != raw
		}
		return welcomeRuleSample{
			tagKey:      "ARTIST",
			tagBefore:   raw,
			tagAfter:    joined,
			tagChanged:  changed,
			pathBefore:  raw + "/Single/01. Tide.m4a",
			pathAfter:   joined + "/Single/01. Tide.m4a",
			pathChanged: changed,
		}
	case 2: // Keep only the 4-digit year in DATE tag; leave path untouched.
		year := ""
		changed := false
		if m := welcomeYearRE.FindStringSubmatch(raw); len(m) == 2 && m[1] != raw {
			year = m[1]
			changed = true
		}
		return welcomeRuleSample{
			tagKey:      "DATE",
			tagBefore:   raw,
			tagAfter:    year,
			tagChanged:  changed,
			pathBefore:  "Mira Solenne/Glass Weather/01. Track.m4a",
			pathChanged: false,
		}
	default: // Strip featured credit from filename only; preserve TITLE tag.
		clean := strings.TrimSpace(welcomeFeatRE.ReplaceAllString(raw, ""))
		changed := raw != "" && clean != "" && clean != raw
		return welcomeRuleSample{
			tagKey:      "TITLE",
			tagBefore:   raw,
			tagChanged:  false,
			pathBefore:  "Mira Solenne/Glass Weather/01. " + raw + ".m4a",
			pathAfter:   "Mira Solenne/Glass Weather/01. " + clean + ".m4a",
			pathChanged: changed,
		}
	}
}

func splitWelcomeArtists(raw string) []string {
	var out []string
	cur := strings.NewReplacer("、", ",", "&", ",", "／", ",").Replace(raw)
	for part := range strings.SplitSeq(cur, ",") {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}

const (
	welcomeGuideRawBase = "https://raw.githubusercontent.com/AMDL-Web/apple-music-downloader/"
	welcomeGuideDocPath = "/docs/processing-rules-ai.md"
)

var (
	welcomeReleaseTagRE  = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$`)
	welcomeDescribeOffRE = regexp.MustCompile(`-[0-9]+-g[0-9a-f]+$`)
)

// welcomeRuleGuideURL mirrors internal/outputrule.guideURLForVersion so the
// welcome walkthrough surfaces the exact release-pinned AI guide link.
func welcomeRuleGuideURL(version string) string {
	v := strings.TrimSpace(version)
	if welcomeReleaseTagRE.MatchString(v) &&
		!strings.HasSuffix(v, "-dirty") &&
		!strings.HasSuffix(v, "-ci") &&
		!welcomeDescribeOffRE.MatchString(v) {
		return welcomeGuideRawBase + "refs/tags/" + v + welcomeGuideDocPath
	}
	return welcomeGuideRawBase + "refs/heads/main" + welcomeGuideDocPath
}

func (a *App) welcomeRuleAgentPrompt() string {
	return locales.UpgradeWelcomeAIPromptBody() + "\n\n" + welcomeRuleGuideURL(a.currentReleaseVersion())
}

func (a *App) finishWelcomeToSettings(section string) {
	a.flushWelcomeALACBroken()
	a.markReleaseWelcomeSeen()
	a.su.upgrade = nil
	a.su.upgradeStages = nil
	a.su.upgradeStageIdx = 0
	a.su.upgradeWelcomeFlow = false
	a.su.upgradeTools = false
	a.su.upgradeStep = 0
	a.GoSettings(section)
}

func (a *App) showWelcomePlayerOption() bool {
	return a.Player != nil && !a.Player.HideInstall
}

func (a *App) setupWelcomePlayerRow() {
	p := a.Player
	ui.Row().Key("welcome-player-row").Style(style.Width(style.Fill), style.Gap(16), style.Align(style.Start)).Children(func() {
		ui.Box().Style(
			style.Width(34), style.Height(34), style.Radius(10), style.NoShrink(true),
			style.Background(func() style.Color {
				if p.Installed.Get() {
					return adaptiveInk.OKSoft
				}
				return adaptiveInk.AccentSoft
			}),
			style.Align(style.Center), style.Justify(style.Center),
			style.Margin(1, 0, 0, 0),
		).Children(func() {
			ui.Icon(icNote).Style(style.FontSize(16), style.TextColor(func() style.Color {
				if p.Installed.Get() {
					return adaptiveInk.OK
				}
				return adaptiveInk.Accent
			}))
		})
		ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(1)).Children(func() {
			ui.Row().Style(style.Width(style.Fill), style.Gap(12), style.Align(style.Center)).Children(func() {
				ui.Text(locales.UpgradeWelcomePlayerTitle()).Style(
					style.FontSize(14), style.FontWeight(600), style.TextColor(adaptiveInk.Fg),
					style.Grow(1), style.Shrink(1), style.MinWidth(0),
				)
				type playerBtnState struct {
					busy, installed, outdated, available bool
				}
				ui.DynamicOn(func() playerBtnState {
					return playerBtnState{p.Busy.Get(), p.Installed.Get(), p.Outdated.Get(), p.Available.Get()}
				}, func(st playerBtnState) {
					lbl := locales.PlayerInstall()
					ic := icDown
					disabled := st.busy || (!st.outdated && !st.available)
					switch {
					case st.busy:
						lbl = locales.PlayerBusy()
						ic = icSync
					case st.installed:
						lbl = locales.UpgradeWelcomePlayerInstalled()
						ic = icCheck
						disabled = true
					case st.outdated:
						lbl = locales.PlayerUpdate()
					}
					buttonRooms(buttonPlain, lbl, ic, disabled,
						locales.PlayerInstall(), locales.PlayerBusy(), locales.PlayerUpdate(), locales.UpgradeWelcomePlayerInstalled(),
					).Key("welcome-player-install-btn").Style(
						style.Height(24), style.Padding(0, 10), style.NoShrink(true),
					).OnClick(func() {
						if p.Manage != nil {
							p.Manage(false)
						}
					})
				})
			})
			ui.Text(func() string {
				switch {
				case p.InstallError.Get():
					return locales.UpgradeWelcomePlayerErrBody()
				case p.Busy.Get():
					return locales.UpgradeWelcomePlayerInstallingBody()
				case p.Installed.Get():
					return locales.UpgradeWelcomePlayerInstalledBody()
				default:
					return locales.UpgradeWelcomePlayerBody()
				}
			}).Style(
				style.FontSize(13), style.LineHeight(1.55),
				style.TextColor(func() style.Color {
					if p.InstallError.Get() {
						return adaptiveInk.Bad
					}
					return adaptiveInk.Muted
				}),
			)
		})
	})
}

func (a *App) welcomeOpenRulesButton(key string, compact bool) {
	h := float32(30)
	padX := float32(12)
	if compact {
		h = 24
		padX = 10
	}
	button(buttonPlain, locales.UpgradeWelcomeOpenRules(), icSettings).Key(key).Style(
		style.Height(h), style.Padding(0, padX), style.NoShrink(true),
	).OnClick(func() {
		a.finishWelcomeToSettings("rules")
	})
}

func welcomeRuleHighlightFacts() []upgradeAiryFact {
	return []upgradeAiryFact{
		{
			Icon:  icSettings,
			Title: locales.UpgradeWelcomeRuleFactVisualTitle(),
			Body:  locales.UpgradeWelcomeRuleFactVisualBody(),
			Tone:  "accent",
		},
		{
			Icon:  icLibrary,
			Title: locales.UpgradeWelcomeRuleFactLibraryTitle(),
			Body:  locales.UpgradeWelcomeRuleFactLibraryBody(),
			Tone:  "ok",
		},
	}
}

func welcomeAIHighlightFacts() []upgradeAiryFact {
	return []upgradeAiryFact{
		{
			Icon:  icTerminal,
			Title: locales.UpgradeWelcomeAIFactTitle(),
			Body:  locales.UpgradeWelcomeAIFactBody(),
			Tone:  "ok",
		},
	}
}

func (a *App) setupWelcomeAIPlayground() {
	c := ui.Current()
	f := &a.su
	guideURL := welcomeRuleGuideURL(a.currentReleaseVersion())

	// Borderless typographic 3-step sequence (not clickable pills, no premature checkmarks).
	stepItem := func(num, label string, accent bool) {
		bg, fg := adaptiveInk.Wash, adaptiveInk.Muted
		if accent {
			bg, fg = adaptiveInk.AccentSoft, adaptiveInk.Accent
		}
		ui.Row().Style(style.Align(style.Center), style.Gap(7), style.NoShrink(true)).Children(func() {
			ui.Box().Style(
				style.Width(18), style.Height(18), style.Radius(radiusFull),
				style.Background(bg), style.Align(style.Center), style.Justify(style.Center),
				style.NoShrink(true),
			).Children(func() {
				ui.Text(num).Style(style.FontSize(10.5), style.FontWeight(700), style.TextColor(fg), style.SingleLine(true))
			})
			ui.Text(label).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(adaptiveInk.Muted), style.SingleLine(true))
		})
	}
	ui.Row().Key("welcome-ai-flow").Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(10)).Children(func() {
		stepItem("1", locales.UpgradeWelcomeAIStep1(), true)
		ui.Icon(icArrowHead).Style(style.FontSize(10), style.TextColor(adaptiveInk.Faint), style.NoShrink(true))
		stepItem("2", locales.UpgradeWelcomeAIStep2(), false)
		ui.Icon(icArrowHead).Style(style.FontSize(10), style.TextColor(adaptiveInk.Faint), style.NoShrink(true))
		stepItem("3", locales.UpgradeWelcomeAIStep3(), false)
	})

	// Interactive real AI prompt preview + one-click copy button.
	ui.Column().Key("welcome-ai-prompt-card").Style(
		style.Width(style.Fill),
		style.Background(adaptiveInk.Raise),
		style.BorderWidth(1), style.BorderColor(adaptiveInk.Line),
		style.Radius(10),
		style.Padding(12, 14),
		style.Gap(8),
	).Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(10)).Children(func() {
			ui.Row().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Align(style.Center), style.Gap(6)).Children(func() {
				ui.Icon(icTerminal).Style(style.FontSize(13), style.TextColor(adaptiveInk.Accent), style.NoShrink(true))
				ui.Text(locales.UpgradeWelcomeAIPromptBadge()).Style(
					style.FontSize(12), style.FontWeight(600), style.TextColor(adaptiveInk.Muted),
					style.SingleLine(true), style.Ellipsis("…"),
				)
			})
			ui.DynamicOn(func() bool {
				_ = a.sig.revSetup.Get()
				return !f.welcomeAICopiedAt.IsZero()
			}, func(copied bool) {
				lbl := locales.UpgradeWelcomeAICopy()
				ic := icCopy
				if copied {
					lbl = locales.ActionCopied()
					ic = icCheck
				}
				buttonRooms(buttonPlain, lbl, ic, false, locales.UpgradeWelcomeAICopy(), locales.ActionCopied()).
					Key("welcome-ai-copy-btn").
					Style(style.Height(28), style.Padding(0, 12), style.NoShrink(true)).
					OnClick(func() {
						if a.Act != nil {
							a.Act.CopyText(a.welcomeRuleAgentPrompt())
						}
						now := c.Now()
						f.welcomeAICopiedAt = now
						a.Sync()
						c.After(1800*time.Millisecond, func() {
							if f.welcomeAICopiedAt.Equal(now) {
								f.welcomeAICopiedAt = time.Time{}
								a.Sync()
							}
						})
					})
			})
		})

		ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(adaptiveInk.Line))

		ui.Text(locales.UpgradeWelcomeAIPromptBody()).Style(
			style.FontSize(11.5), style.TextColor(adaptiveInk.Fg), style.LineHeight(1.5),
		)

		ui.Text(guideURL).Style(
			style.Font(MonoFont), style.FontSize(11), style.TextColor(adaptiveInk.Accent),
			style.SingleLine(true), style.Ellipsis("…"),
		)
	})
}

func (a *App) setupWelcomeRulesPlayground() {
	f := &a.su
	f.ensureSignals()

	ui.Row().Style(style.Width(style.Fill), style.Align(style.Center)).Children(func() {
		segmented("welcome-rule-preset-seg", f.welcomeRulePresetSig, []string{
			locales.UpgradeWelcomeRulePresetSuffix(),
			locales.UpgradeWelcomeRulePresetArtist(),
			locales.UpgradeWelcomeRulePresetYear(),
			locales.UpgradeWelcomeRulePresetFeat(),
		}, nil)
	})
	ui.Watch(func() int {
		return f.welcomeRulePresetSig.Get()
	}, func(idx, prev int) {
		if idx == prev {
			return
		}
		if idx < 0 || idx >= len(welcomeRuleDefaults) {
			idx = 0
		}
		f.welcomeRulePreset = idx
		f.welcomeRuleInput = welcomeRuleDefaults[idx].input
		f.welcomeRuleInputSig.Set(f.welcomeRuleInput)
	})

	// Interactive sample input row (fixed 32px height across all 4 presets).
	ui.Row().Style(style.Width(style.Fill), style.Height(32), style.Gap(8), style.Align(style.Center)).Children(func() {
		_, in := fieldBox("welcome-rule-sample-input", f.welcomeRuleInputSig, locales.UpgradeWelcomeRuleInputPlaceholder(), true)
		in.Label(locales.UpgradeWelcomeRuleInputPlaceholder()).OnChange(func() {
			f.welcomeRuleInput = f.welcomeRuleInputSig.Peek()
		})
		ui.Show(func() bool {
			return f.welcomeRulePresetSig.Get() == 1
		}, func() {
			sepBox, sepIn := fieldBox("welcome-rule-sep-input", f.welcomeRuleSepSig, locales.UpgradeWelcomeRuleSepPlaceholder(), true)
			sepBox.Style(style.Grow(0), style.Width(96), style.NoShrink(true))
			sepIn.Label(locales.UpgradeWelcomeRuleSepPlaceholder()).OnChange(func() {
				f.welcomeRuleSep = f.welcomeRuleSepSig.Peek()
			})
		})
	})

	sample := func() welcomeRuleSample {
		return evalWelcomeRuleSample(f.welcomeRulePresetSig.Get(), f.welcomeRuleInputSig.Get(), f.welcomeRuleSepSig.Get())
	}

	previewRow := func(label string, keyFn, beforeFn, afterFn func() string, changedFn func() bool) {
		ui.Row().Style(style.Width(style.Fill), style.Height(32), style.Gap(12), style.Align(style.Center)).Children(func() {
			ui.Column().Style(style.Width(76), style.NoShrink(true), style.Gap(1)).Children(func() {
				ui.Text(label).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(adaptiveInk.Fg), style.SingleLine(true))
				ui.Text(keyFn).Style(style.Font(MonoFont), style.FontSize(10.5), style.TextColor(adaptiveInk.Faint), style.SingleLine(true))
			})
			ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(1)).Children(func() {
				ui.Text(beforeFn).Style(style.Font(MonoFont), style.FontSize(11.5), style.TextColor(adaptiveInk.Faint), style.SingleLine(true), style.Ellipsis("…"))
				ui.Row().Style(style.Width(style.Fill), style.Gap(6), style.Align(style.Center)).Children(func() {
					ui.Icon(icArrowHead).Style(style.FontSize(10), style.NoShrink(true), style.TextColor(func() style.Color {
						if changedFn() {
							return adaptiveInk.OK
						}
						return adaptiveInk.Faint
					}))
					ui.Text(func() string {
						if changedFn() {
							return afterFn()
						}
						return locales.UpgradeWelcomeRuleUnchanged()
					}).Style(style.Font(MonoFont), style.FontSize(12), style.FontWeight(500), style.SingleLine(true), style.Ellipsis("…"), style.Grow(1), style.Shrink(1), style.MinWidth(0), style.TextColor(func() style.Color {
						if changedFn() {
							return adaptiveInk.OK
						}
						return adaptiveInk.Muted
					}))
				})
			})
		})
	}

	ui.Column().Key("welcome-rules-preview").Style(
		style.Width(style.Fill),
		style.BorderWidth(1, 0, 1, 0), style.BorderColor(adaptiveInk.Line),
		style.Padding(5, 0), style.Gap(4),
	).Children(func() {
		previewRow(
			locales.UpgradeWelcomeRuleRowTag(),
			func() string { return sample().tagKey },
			func() string { return sample().tagBefore },
			func() string { return sample().tagAfter },
			func() bool { return sample().tagChanged },
		)
		ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(adaptiveInk.Line))
		previewRow(
			locales.UpgradeWelcomeRuleRowPath(),
			func() string { return "PATH" },
			func() string { return sample().pathBefore },
			func() string { return sample().pathAfter },
			func() bool { return sample().pathChanged },
		)
	})
}

func (a *App) setupWelcomePipelineStage() {
	f := &a.su
	f.ensureSignals()
	a.Store.WatchConfig()

	ui.WatchFunc(func() struct{} {
		_ = a.sig.revConfig.Get()
		_ = a.sig.revSetup.Get()
		return struct{}{}
	}, func(_, _ struct{}) {
		a.flushWelcomeALACBroken()
		on := a.welcomeALACBrokenEnabled()
		f.welcomeALACBroken = on
		f.welcomeALACBrokenSig.Set(on)
	}, nil)

	type welcomeKey struct {
		stage  upgradePipelineStage
		idx    int
		step   int
		notice bool
		player bool
	}
	ui.Box().Style(style.Width(style.Fill), style.Height(welcomeStageBodyHeight), style.Justify(style.Center)).Children(func() {
		ui.DynamicOn(func() welcomeKey {
			_ = a.sig.revSetup.Get()
			_ = a.sig.revServer.Get()
			return welcomeKey{a.currentUpgradeStage(), f.upgradeStageIdx, f.upgradeStep, a.showTagPaddingNotice(), a.showWelcomePlayerOption()}
		}, func(key welcomeKey) {
			kicker := a.upgradeStageKicker()
			switch key.stage {
			case upgradeStageWelcome:
				ui.Column().Key("welcome-highlights-stage").Style(style.Width(style.Fill), style.Gap(16)).Children(func() {
					title := a.currentUpgradeTitle()
					if key.idx > 0 {
						title = locales.UpgradeWelcomeMoreTitle(upgradeDisplayVersion(a.currentReleaseVersion()))
					}
					upgradePipelineHeader(key.idx == 0, kicker, title, "")
					upgradeAiryFactListCompact(welcomeHighlightFacts(), 14, 0)
				})
				return
			case upgradeStageRules:
				if key.step == 0 {
					ui.Column().Key("welcome-rules-stage").Style(style.Width(style.Fill), style.Gap(8)).Children(func() {
						ui.Column().Style(style.Width(style.Fill), style.Gap(5)).Children(func() {
							if kicker != "" {
								ui.Text(kicker).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(adaptiveInk.Accent))
							}
							display(locales.UpgradeWelcomeRulesTitle(), 25)
							ui.Text(locales.UpgradeWelcomeRulesSubtitle()).Style(style.FontSize(13.5), style.TextColor(adaptiveInk.Muted), style.LineHeight(1.5))
						})
						a.setupWelcomeRulesPlayground()
						upgradeAiryFactListCompact(welcomeRuleHighlightFacts(), 8, 0)
					})
					return
				}
				ui.Column().Key("welcome-ai-stage").Style(style.Width(style.Fill), style.Gap(14)).Children(func() {
					upgradePipelineHeaderWithAction(false, kicker, locales.UpgradeWelcomeAITitle(), "", func() {
						a.welcomeOpenRulesButton("welcome-ai-open-btn", false)
					})
					a.setupWelcomeAIPlayground()
					upgradeAiryFactListCompact(welcomeAIHighlightFacts(), 10, 0)
				})
				return
			}

			rowGap := float32(16)
			if key.notice && key.player {
				rowGap = 11
			}
			ui.Column().Key("welcome-changes-stage").Style(style.Width(style.Fill), style.Gap(rowGap)).Children(func() {
				upgradePipelineHeader(false, kicker, locales.UpgradeWelcomeChangesTitle(), "")

				ui.Row().Style(style.Width(style.Fill), style.Gap(16), style.Align(style.Start)).Children(func() {
					ui.Box().Style(
						style.Width(34), style.Height(34), style.Radius(10), style.NoShrink(true),
						style.Background(adaptiveInk.AccentSoft),
						style.Align(style.Center), style.Justify(style.Center),
						style.Margin(1, 0, 0, 0),
					).Children(func() {
						ui.Icon(icSettings).Style(style.FontSize(16), style.TextColor(adaptiveInk.Accent))
					})
					ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(1)).Children(func() {
						ui.Row().Style(style.Width(style.Fill), style.Gap(12), style.Align(style.Center)).Children(func() {
							ui.Text(locales.UpgradeWelcomeArtistSepTitle()).Style(
								style.FontSize(14), style.FontWeight(600), style.TextColor(adaptiveInk.Fg),
								style.Grow(1), style.Shrink(1), style.MinWidth(0),
							)
							a.welcomeOpenRulesButton("welcome-artist-open-rules-btn", true)
						})
						ui.Text(locales.UpgradeWelcomeArtistSepBody()).Style(style.FontSize(13), style.TextColor(adaptiveInk.Muted), style.LineHeight(1.55))
					})
				})

				ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(adaptiveInk.Line))

				lockedBy := func() string {
					_ = a.sig.revConfig.Get()
					return a.Store.Config.LockedBy(disabledTagsConfigKey)
				}
				isLocked := func() bool { return lockedBy() != "" }

				ui.Column().Style(style.Width(style.Fill), style.Gap(6)).Children(func() {
					ui.Row().Style(style.Width(style.Fill), style.Gap(16), style.Align(style.Start)).Children(func() {
						ui.Box().Style(
							style.Width(34), style.Height(34), style.Radius(10), style.NoShrink(true),
							style.Background(func() style.Color {
								if f.welcomeALACBrokenSig.Get() {
									return adaptiveInk.OKSoft
								}
								return adaptiveInk.Wash
							}),
							style.Align(style.Center), style.Justify(style.Center),
							style.Margin(1, 0, 0, 0),
						).Children(func() {
							ui.Icon(icInfo).Style(style.FontSize(16), style.TextColor(func() style.Color {
								if f.welcomeALACBrokenSig.Get() {
									return adaptiveInk.OK
								}
								return adaptiveInk.Muted
							}))
						})
						ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(2)).Children(func() {
							ui.Row().Style(style.Width(style.Fill), style.Gap(12), style.Align(style.Center)).Children(func() {
								ui.Row().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(8), style.Align(style.Center)).Children(func() {
									ui.Text(locales.UpgradeWelcomeALACBrokenTitle()).Style(style.FontSize(14), style.FontWeight(600), style.TextColor(adaptiveInk.Fg))
									ui.DynamicOn(lockedBy, func(src string) {
										if src != "" {
											lockChip(src)
										}
									})
								})
								toggle("welcome-alac-broken", f.welcomeALACBrokenSig, locales.UpgradeWelcomeALACBrokenTitle()).
									Disabled(isLocked).
									Style(style.NoShrink(true)).
									OnChange(func() {
										a.setWelcomeALACBroken(f.welcomeALACBrokenSig.Peek())
									})
							})
							ui.Text(locales.UpgradeWelcomeALACBrokenBody()).Style(style.FontSize(13), style.TextColor(adaptiveInk.Muted), style.LineHeight(1.55))
						})
					})

					ui.Show(func() bool {
						_ = a.sig.revConfig.Get()
						return a.Store.Config.Failed[disabledTagsConfigKey] != ""
					}, func() {
						ui.Text(func() string {
							_ = a.sig.revConfig.Get()
							return a.Store.Config.Failed[disabledTagsConfigKey]
						}).Style(style.FontSize(12), style.TextColor(adaptiveInk.Bad), style.LineHeight(1.45), style.PaddingStart(50), a.revealMotion())
					})
				})

				if key.player {
					ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(adaptiveInk.Line))
					a.setupWelcomePlayerRow()
				}

				if key.notice {
					ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(adaptiveInk.Line))
					sep := " · "
					if locales.Current() == "ja" {
						sep = "・"
					}
					upgradeAiryFactListCompact([]upgradeAiryFact{
						{
							Icon:  icBolt,
							Title: locales.UpgradeTagTitle() + sep + locales.UpgradeTagOptional(),
							Body:  locales.UpgradeTagNotice(),
							Tone:  "accent",
						},
					}, 12, 0)
				}
			})
		})
	})

	type footerKey struct {
		stage   upgradePipelineStage
		step    int
		hasMore bool
		canBack bool
	}
	ui.DynamicOn(func() footerKey {
		_ = a.sig.revSetup.Get()
		canBack := f.upgradeStep > 0 || (f.upgradeStageIdx > 0 && (f.upgradeStages[f.upgradeStageIdx-1] != upgradeStageLegacy || f.upgrade != nil))
		return footerKey{a.currentUpgradeStage(), f.upgradeStep, f.upgradeStageIdx+1 < len(f.upgradeStages), canBack}
	}, func(fk footerKey) {
		switch fk.stage {
		case upgradeStageWelcome:
			a.upgradePipelineFooter(
				fk.canBack, false, func() { a.stepUpgradePipelineBack() },
				"", false, nil,
				locales.UpgradeStepNext(), false, func() {
					a.Store.WatchConfig()
					a.advanceUpgradeStage()
				},
				locales.UpgradeStepNext(), locales.UpgradeEnterAMDLAction(),
			)
		case upgradeStageRules:
			skipLbl := ""
			var onSkip func()
			if fk.step == 0 && fk.hasMore {
				skipLbl = locales.UpgradeStepSkipStage()
				onSkip = func() {
					a.Store.WatchConfig()
					a.advanceUpgradeStage()
				}
			}
			a.upgradePipelineFooter(
				fk.canBack, false, func() { a.stepUpgradePipelineBack() },
				skipLbl, false, onSkip,
				locales.UpgradeStepNext(), false, func() {
					if fk.step+1 < upgradeStageRules.stepCount() {
						f.upgradeStep = fk.step + 1
						a.Sync()
						return
					}
					a.Store.WatchConfig()
					a.advanceUpgradeStage()
				},
				locales.UpgradeStepNext(), locales.UpgradeEnterAMDLAction(),
			)
		default:
			a.upgradePipelineFooter(
				fk.canBack, false, func() { a.stepUpgradePipelineBack() },
				"", false, nil,
				locales.UpgradeEnterAMDLAction(), false, func() {
					a.flushWelcomeALACBroken()
					a.markReleaseWelcomeSeen()
					a.advanceUpgradeStage()
				},
				locales.UpgradeStepNext(), locales.UpgradeEnterAMDLAction(),
			)
		}
	})
}

func (a *App) setupWASMWelcomePipelineStage() {
	ui.Column().Key("wasm-welcome-stage").Style(style.Width(style.Fill), style.Gap(18)).Children(func() {
		upgradePipelineHeader(true, locales.WasmWelcomeEyebrow(), locales.WasmWelcomeTitle(), "")
		upgradeAiryFactListCompact(wasmWelcomeHighlightFacts(), 16, 2)
	})

	skipLabel := ""
	var onSkip func()
	if a.SwitchToClassicConsole != nil {
		skipLabel = locales.ActionSwitchClassicConsole()
		onSkip = func() {
			a.SwitchToClassicConsole()
		}
	}
	a.upgradePipelineFooter(
		false, false, nil,
		skipLabel, false, onSkip,
		locales.UpgradeEnterAMDLAction(), false, func() {
			a.markWASMWelcomeSeen()
			a.advanceUpgradeStage()
		},
		locales.UpgradeEnterAMDLAction(),
	)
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
				title := a.currentUpgradeTitle()
				if f.upgradeStageIdx > 0 {
					title = locales.UpgradeStageLegacyLabel()
				}
				upgradePipelineHeader(f.upgradeStageIdx == 0, kicker, title, locales.SetupUpgradeStepOverviewSub())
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
			canBack := f.upgradeStageIdx > 0
			a.upgradePipelineFooter(
				canBack, nk.busy, func() { a.stepUpgradePipelineBack() },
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

func (a *App) upgradeTool(id string) *client.UpgradeTool {
	if id != "" {
		if t := a.Store.Upgrades.Tool(id); t != nil {
			return t
		}
	}
	if id == client.UpgradeToolFaststartM4A && len(a.Store.Upgrades.Tools) > 0 {
		return &a.Store.Upgrades.Tools[0]
	}
	return nil
}

func (a *App) primaryUpgradeTool() *client.UpgradeTool {
	return a.upgradeTool(client.UpgradeToolFaststartM4A)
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
	a.Settings = s
	a.Act.ApplySettings(s)
}

func (a *App) leaveUpgradeGuide() {
	a.su.upgrade = nil
	a.su.upgradeStages = nil
	a.su.upgradeStageIdx = 0
	a.su.upgradeWelcomeFlow = false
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

func (a *App) setupToolPipelineStage(toolID string) {
	f := &a.su
	f.ensureSignals()
	isFLAC := toolID == client.UpgradeToolALACToFLAC

	type bodyKey struct {
		toolID       string
		step         int
		locked       bool
		phase        string // "running", "done", or "wizard"
		scanning     bool   // only affects step 0 subtitle
		paddingOnly  bool
		legacyServer bool
	}
	ui.DynamicOn(func() bodyKey {
		_ = a.sig.revSetup.Get()
		_ = a.sig.revServer.Get()
		st := client.UpgradeStateIdle
		if t := a.upgradeTool(toolID); t != nil {
			st = t.State
		}
		phase := "wizard"
		if st == client.UpgradeStateRunning {
			phase = client.UpgradeStateRunning
		} else if st == client.UpgradeStateDone {
			phase = client.UpgradeStateDone
		}
		return bodyKey{
			toolID:       toolID,
			step:         f.upgradeStep,
			locked:       a.upgradeWizardLocked(),
			phase:        phase,
			paddingOnly:  a.upgradeTool(toolID).PaddingOnly(),
			legacyServer: !isFLAC && !a.supportsTagPadding(),
			scanning:     f.upgradeStep == 0 && st == client.UpgradeStateScanning,
		}
	}, func(bk bodyKey) {
		kicker := a.upgradeStageKicker()
		if bk.phase == client.UpgradeStateRunning {
			title, sub := locales.UpgradeGuideRunningTitle(), locales.UpgradeGuideRunningSubtitle()
			if isFLAC {
				title, sub = locales.UpgradeFLACRunningTitle(), locales.UpgradeFLACRunningSubtitle()
			}
			ui.Column().Key(toolID+"-running").Style(style.Width(style.Fill), style.Gap(24)).Children(func() {
				upgradePipelineHeader(false, kicker, title, sub)
				a.setupToolLiveProgressBlock(toolID)
			})
			return
		}
		if bk.phase == client.UpgradeStateDone {
			title, sub := locales.UpgradeGuideDoneTitle(), locales.UpgradeGuideDoneSubtitle()
			if isFLAC {
				title, sub = locales.UpgradeFLACDoneTitle(), locales.UpgradeFLACDoneSubtitle()
			}
			ui.Column().Key(toolID+"-done").Style(style.Width(style.Fill), style.Gap(24)).Children(func() {
				upgradePipelineHeader(false, kicker, title, sub)
				a.setupToolStatusStrip(toolID)
			})
			return
		}

		switch bk.step {
		case 0:
			ui.Column().Key(toolID+"-step-0").Style(style.Width(style.Fill), style.Gap(22)).Children(func() {
				title := a.currentUpgradeTitle()
				sub := locales.UpgradeGuideSubtitle()
				if bk.legacyServer {
					sub = locales.UpgradeFaststartTitle()
				}
				if isFLAC {
					if f.upgradeStageIdx > 0 || !f.upgradeWelcomeFlow {
						title = locales.UpgradeFLACTitle()
					}
					sub = locales.UpgradeFLACSubtitle()
				}
				if bk.scanning {
					sub = locales.UpgradeGuideScanningSubtitle()
				}
				if !isFLAC && f.upgradeStageIdx > 0 {
					title = locales.UpgradeFaststartTitle()
				}
				if bk.paddingOnly && !bk.scanning {
					kicker, title, sub = locales.UpgradeTagOptional(), locales.UpgradeTagTitle(), locales.UpgradeTagSubtitle()
				}
				upgradePipelineHeader(f.upgradeStageIdx == 0, kicker, title, sub)
				a.setupToolStatusStrip(toolID)
				if isFLAC {
					upgradeAiryCompare(alacToFLACCompareRows())
				} else {
					upgradeAiryCompare(faststartCompareRows(bk.paddingOnly, bk.legacyServer))
				}
			})
		case 1:
			ui.Column().Key(toolID+"-step-1").Style(style.Width(style.Fill), style.Gap(22)).Children(func() {
				sub := locales.UpgradeStepEffectsSub()
				if isFLAC {
					sub = ""
				}
				upgradePipelineHeader(false, kicker, locales.UpgradeStepEffectsTitle(), sub)
				if isFLAC {
					upgradeAiryFactList(alacToFLACEffectFacts())
				} else {
					facts := faststartEffectFacts()
					if bk.paddingOnly {
						facts[1].Title, facts[1].Body = locales.UpgradeTagNewTag(), locales.UpgradeTagHashBody()
					}
					upgradeAiryFactList(facts)
				}
			})
		case 2:
			ui.Column().Key(toolID+"-step-2").Style(style.Width(style.Fill), style.Gap(22)).Children(func() {
				title := locales.UpgradeStepConfirmTitle()
				sub := locales.UpgradeStepConfirmSub()
				if isFLAC {
					title = locales.UpgradeFLACOptionsTitle()
					sub = locales.UpgradeFLACOptionsSub()
				}
				upgradePipelineHeader(false, kicker, title, sub)
				a.setupToolStatusStrip(toolID)
				a.setupToolOptionsPanel(toolID)
			})
		default:
			a.setupFLACReviewStep(kicker)
		}
	})

	ui.Show(func() bool {
		_ = a.sig.revServer.Get()
		t := a.upgradeTool(toolID)
		return a.Store.Upgrades.Err != "" || (t != nil && t.LastError != "")
	}, func() {
		ui.Text(func() string {
			_ = a.sig.revServer.Get()
			if a.Store.Upgrades.Err != "" {
				return a.Store.Upgrades.Err
			}
			if t := a.upgradeTool(toolID); t != nil {
				return t.LastError
			}
			return ""
		}).Style(style.FontSize(12.5), style.TextColor(adaptiveInk.Bad), style.LineHeight(1.45), a.revealMotion())
	})

	type ctaKey struct {
		toolID       string
		step         int
		stageIdx     int
		hasMore      bool
		state        string
		actionable   int
		dbPathSync   int
		hasProbe     bool
		scopeMatches bool
		paddingOnly  bool
		busy         bool
		canBack      bool
	}
	ui.DynamicOn(func() ctaKey {
		_ = a.sig.revSetup.Get()
		_ = a.sig.revServer.Get()
		t := a.upgradeTool(toolID)
		st := client.UpgradeStateScanning
		act := 0
		dbSync := 0
		hasProbe := false
		scopeMatches := false
		wantScope := f.upgradeScope
		if wantScope != client.UpgradeScopeDir {
			wantScope = client.UpgradeScopeDB
		}
		if t != nil {
			st = t.State
			if t.Probe != nil {
				hasProbe = true
				act = t.Probe.Actionable
				dbSync = t.Probe.DBPathSync
				probeScope := t.Probe.Scope
				if probeScope == "" {
					probeScope = client.UpgradeScopeDB
				}
				scopeMatches = probeScope == wantScope
			}
		}
		canBack := f.upgradeStep > 0 || (f.upgradeStageIdx > 0 && (f.upgradeStages[f.upgradeStageIdx-1] != upgradeStageLegacy || f.upgrade != nil))
		return ctaKey{
			toolID:       toolID,
			step:         f.upgradeStep,
			stageIdx:     f.upgradeStageIdx,
			hasMore:      f.upgradeStageIdx+1 < len(f.upgradeStages),
			state:        st,
			actionable:   act,
			dbPathSync:   dbSync,
			hasProbe:     hasProbe,
			scopeMatches: scopeMatches,
			paddingOnly:  t.PaddingOnly(),
			busy:         a.Store.Upgrades.Busy,
			canBack:      canBack,
		}
	}, func(ck ctaKey) {
		t := a.upgradeTool(toolID)

		if ck.state == client.UpgradeStateRunning {
			bgLbl := locales.UpgradeMoveBackgroundAction()
			onBg := func() {
				if f.upgradeWelcomeFlow {
					a.markReleaseWelcomeSeen()
				}
				a.leaveUpgradeGuide()
			}
			if ck.hasMore {
				bgLbl = locales.UpgradeMoveBackgroundContinue()
				onBg = func() {
					a.advanceUpgradeStage()
				}
			}
			a.upgradePipelineFooter(
				false, false, nil,
				locales.UpgradeCancelFootnote(), false, func() {
					if t != nil {
						a.Store.CancelUpgrade(t.ID)
					}
				},
				bgLbl, false, func() {
					if !isFLAC && t != nil {
						a.dismissUpgradeClient(t.ID)
					}
					onBg()
				},
			)
			return
		}
		if ck.state == client.UpgradeStateDone {
			doneLbl := locales.UpgradeEnterAMDLAction()
			if ck.hasMore {
				doneLbl = locales.UpgradeStepNext()
			}
			a.upgradePipelineFooter(
				false, false, nil,
				"", false, nil,
				doneLbl, false, func() {
					if t != nil {
						a.Store.DismissUpgrade(t.ID, true)
						a.dismissUpgradeClient(t.ID)
					}
					a.advanceUpgradeStage()
				},
				locales.UpgradeStepNext(), locales.UpgradeEnterAMDLAction(),
			)
			return
		}

		skipLbl := locales.UpgradeStepSkipStage()
		if ck.paddingOnly {
			skipLbl = locales.UpgradeTagLater()
		}
		if ck.state == client.UpgradeStateScanning && f.first {
			skipLbl = locales.UpgradeSkipScanFootnote()
		} else if ck.actionable == 0 && ck.dbPathSync == 0 && ck.state == client.UpgradeStateIdle && ck.hasProbe {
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
			nextLbl := locales.UpgradeStepNext()
			onNext := func() {
				f.upgradeStep = 1
				a.Sync()
			}
			if ck.actionable == 0 && ck.dbPathSync == 0 && ck.state == client.UpgradeStateIdle && ck.hasProbe {
				if ck.hasMore {
					onNext = func() {
						if t != nil {
							a.Store.DismissUpgrade(t.ID, true)
							a.dismissUpgradeClient(t.ID)
						}
						a.advanceUpgradeStage()
					}
				} else {
					nextLbl = locales.UpgradeEnterAMDLAction()
					onNext = func() {
						if t != nil {
							a.Store.DismissUpgrade(t.ID, true)
							a.dismissUpgradeClient(t.ID)
						}
						a.advanceUpgradeStage()
					}
				}
			}
			a.upgradePipelineFooter(
				ck.canBack, false, func() { a.stepUpgradePipelineBack() },
				skipLbl, false, onSkip,
				nextLbl, false, onNext,
				locales.UpgradeStepNext(), locales.UpgradeEnterAMDLAction(),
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

		// ALAC -> FLAC Step 2: Options & Scope (advances to Step 3 Review & Convert).
		if isFLAC && ck.step == 2 {
			var label string
			disabled := ck.busy
			var onClick func()
			switch {
			case ck.state == client.UpgradeStateScanning:
				label = locales.UpgradeScanningBtn()
				disabled = true
			case !ck.hasProbe || !ck.scopeMatches:
				label = locales.UpgradeRescanAction()
				onClick = func() {
					if t != nil {
						a.Store.ScanUpgrade(t.ID, a.currentUpgradeOptionsFor(toolID))
					}
				}
			default:
				label = locales.UpgradeStepNext()
				onClick = func() {
					f.upgradeStep = 3
					f.upgradePreviewTab = ""
					a.Sync()
				}
			}
			a.upgradePipelineFooter(
				true, false, func() { a.stepUpgradePipelineBack() },
				skipLbl, false, onSkip,
				label, disabled, onClick,
				locales.UpgradeScanningBtn(), locales.UpgradeRescanAction(), locales.UpgradeStepNext(),
			)
			return
		}

		// Final step: Confirm & Execute (Faststart step 2 / ALAC->FLAC step 3).
		// Never run against a probe captured for a different scope.
		var label string
		disabled := ck.busy
		var onClick func()
		switch {
		case ck.state == client.UpgradeStateScanning:
			label = locales.UpgradeScanningBtn()
			disabled = true
		case !ck.scopeMatches && (ck.state == client.UpgradeStateIdle || ck.state == client.UpgradeStateFailed || ck.state == client.UpgradeStateCancelled):
			label = locales.UpgradeRescanAction()
			onClick = func() {
				if t != nil {
					a.Store.ScanUpgrade(t.ID, a.currentUpgradeOptionsFor(toolID))
				}
			}
		case ck.state == client.UpgradeStateFailed || ck.state == client.UpgradeStateCancelled:
			if isFLAC {
				if ck.actionable > 0 {
					label = locales.UpgradeFLACRetryAction(ck.actionable)
				} else if ck.dbPathSync > 0 {
					label = locales.UpgradeFLACSyncOnlyAction(ck.dbPathSync)
				} else {
					label = locales.UpgradeRescanAction()
				}
			} else {
				label = locales.UpgradeRetryAction(ck.actionable)
			}
			onClick = func() {
				if t != nil {
					if ck.actionable == 0 && ck.dbPathSync == 0 {
						a.Store.ScanUpgrade(t.ID, a.currentUpgradeOptionsFor(toolID))
						return
					}
					a.Store.RunUpgrade(t.ID, a.currentUpgradeOptionsFor(toolID))
				}
			}
		default:
			if ck.actionable > 0 {
				if isFLAC {
					label = locales.UpgradeFLACStartAction(ck.actionable)
				} else {
					label = locales.UpgradeStartAction(ck.actionable)
				}
				onClick = func() {
					if t != nil {
						a.Store.RunUpgrade(t.ID, a.currentUpgradeOptionsFor(toolID))
					}
				}
			} else if isFLAC && ck.dbPathSync > 0 {
				label = locales.UpgradeFLACSyncOnlyAction(ck.dbPathSync)
				onClick = func() {
					if t != nil {
						a.Store.RunUpgrade(t.ID, a.currentUpgradeOptionsFor(toolID))
					}
				}
			} else if ck.hasProbe {
				label = locales.UpgradeEnterAMDLAction()
				if ck.hasMore {
					label = locales.UpgradeStepNext()
				}
				onClick = func() {
					if t != nil {
						a.Store.DismissUpgrade(t.ID, true)
						a.dismissUpgradeClient(t.ID)
					}
					a.advanceUpgradeStage()
				}
			} else {
				label = locales.UpgradeRescanAction()
				onClick = func() {
					if t != nil {
						a.Store.ScanUpgrade(t.ID, a.currentUpgradeOptionsFor(toolID))
					}
				}
			}
		}

		startRoom := locales.UpgradeStartAction(max(ck.actionable, 999))
		rooms := []string{locales.UpgradeScanningBtn(), locales.UpgradeRescanAction(), locales.UpgradeEnterAMDLAction()}
		if isFLAC {
			startRoom = locales.UpgradeFLACStartAction(max(ck.actionable, 999))
			rooms = append(rooms, locales.UpgradeFLACSyncOnlyAction(max(ck.dbPathSync, 999)))
		}
		rooms = append(rooms, startRoom)
		a.upgradePipelineFooter(
			true, false, func() { a.stepUpgradePipelineBack() },
			skipLbl, false, onSkip,
			label, disabled, onClick,
			rooms...,
		)
	})
}

func (a *App) currentUpgradeOptionsFor(toolID string) client.UpgradeOptions {
	scope := a.su.upgradeScope
	if scope != client.UpgradeScopeDir {
		scope = client.UpgradeScopeDB
	}
	opts := client.UpgradeOptions{
		Scope:           scope,
		PreserveModTime: client.UpgradeBoolPtr(a.su.upgradeMtime),
	}
	if toolID == client.UpgradeToolALACToFLAC {
		cm := a.su.upgradeCoverMode
		if cm == "" {
			cm = client.UpgradeCoverModeAllJPEG
		}
		opts.CoverMode = cm
	}
	return opts
}

// setupToolStatusStrip renders a clean unboxed live status strip directly
// on the backdrop (no opaque gray box cage).
func (a *App) setupToolStatusStrip(toolID string) {
	isFLAC := toolID == client.UpgradeToolALACToFLAC
	pctAnim := ui.AnimateTo(func() float32 {
		_ = a.sig.revServer.Get()
		return a.toolProgressPct(toolID)
	}, ui.Snappy)

	ui.Column().Key(toolID+"-status-strip").Style(
		style.Width(style.Fill),
		style.BorderWidth(1, 0, 1, 0), style.BorderColor(adaptiveInk.Line),
		style.Padding(12, 0), style.Gap(10),
	).Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Height(30), style.Gap(12), style.Align(style.Center)).Children(func() {
			ui.DynamicOn(func() string {
				_ = a.sig.revServer.Get()
				if t := a.upgradeTool(toolID); t != nil {
					if t.State == client.UpgradeStateIdle && t.Probe != nil && t.Probe.Actionable == 0 && t.Probe.DBPathSync == 0 {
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
					if isFLAC {
						bg, fg, ic = adaptiveInk.AccentSoft, adaptiveInk.Accent, icNote
					} else {
						bg, fg, ic = adaptiveInk.AccentSoft, adaptiveInk.Accent, icBolt
					}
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
				if t := a.upgradeTool(toolID); t != nil && t.State == client.UpgradeStateScanning {
					return locales.UpgradeScanningMeta(0, 0)
				}
				return a.toolSubText(toolID)
			}).Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.FontSize(13), style.TextColor(adaptiveInk.Fg), style.SingleLine(true), style.Ellipsis("…"))

			ui.Text(func() string {
				_ = a.sig.revServer.Get()
				return a.toolStatText(toolID)
			}).Style(
				metaStyle(12.5), style.FontWeight(600),
				style.SingleLine(true), style.NoShrink(true),
				style.TextColor(func() style.Color {
					_ = a.sig.revServer.Get()
					return a.toolStatColor(toolID)
				}),
			)
		})

		// Fixed-height secondary slot keeps the entire status strip height
		// strictly constant (0px delta) across Scanning, Ready (with or without
		// oversized cover notice), Failed, and Done states (U-02).
		ui.Box().Style(style.Width(style.Fill), style.Height(32), style.Justify(style.Center)).Children(func() {
			ui.DynamicOn(func() string {
				_ = a.sig.revServer.Get()
				t := a.upgradeTool(toolID)
				if t != nil && t.State == client.UpgradeStateScanning {
					return "scanning"
				}
				if isFLAC && t != nil && t.Probe != nil && t.Probe.OversizedCovers > 0 && t.State != client.UpgradeStateDone {
					return "oversized"
				}
				return "meter"
			}, func(slot string) {
				switch slot {
				case "scanning":
					ui.Column().Style(style.Width(style.Fill), style.Gap(5)).Children(func() {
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
								return a.toolProgressLeft(toolID)
							}).Style(metaStyle(11), style.TextColor(adaptiveInk.Faint), style.SingleLine(true), style.Ellipsis("…"), style.Shrink(1))
							ui.Text(func() string {
								_ = a.sig.revServer.Get()
								return a.toolProgressRight(toolID)
							}).Style(metaStyle(11), style.TextColor(adaptiveInk.Faint), style.SingleLine(true), style.NoShrink(true))
						})
					})
				case "oversized":
					ui.Row().Style(
						style.Width(style.Fill), style.Height(32), style.Radius(8), style.Background(adaptiveInk.WarnSoft),
						style.Padding(0, 10), style.Gap(7), style.Align(style.Center),
					).Children(func() {
						ui.Icon(icWarn).Style(style.FontSize(13), style.TextColor(adaptiveInk.Warn), style.NoShrink(true))
						ui.Text(func() string {
							_ = a.sig.revServer.Get()
							if t := a.upgradeTool(toolID); t != nil && t.Probe != nil {
								return locales.UpgradeFLACOversizedNotice(t.Probe.OversizedCovers)
							}
							return ""
						}).Style(style.FontSize(12), style.TextColor(adaptiveInk.Warn), style.SingleLine(true), style.Ellipsis("…"))
					})
				default:
					ui.Box().Style(
						style.Width(style.Fill), style.Height(4), style.Radius(radiusFull),
						style.Background(adaptiveInk.Track), style.Overflow(style.Clip),
					).Children(func() {
						ui.Box().Style(
							style.Height(style.Fill), style.Radius(radiusFull),
							style.Background(func() style.Color {
								_ = a.sig.revServer.Get()
								t := a.upgradeTool(toolID)
								if t != nil && (t.State == client.UpgradeStateDone || (t.Probe != nil && t.Probe.Actionable == 0)) {
									return adaptiveInk.OK
								}
								return adaptiveInk.Accent.Alpha(0.55)
							}),
							style.Width(func() style.Length {
								_ = a.sig.revServer.Get()
								t := a.upgradeTool(toolID)
								if t == nil {
									return style.Percent(0)
								}
								if t.State == client.UpgradeStateDone {
									return style.Percent(100)
								}
								if t.Probe == nil || t.Probe.Scanned <= 0 {
									return style.Percent(0)
								}
								if t.Probe.Actionable == 0 {
									return style.Percent(100)
								}
								done := max(0, t.Probe.Scanned-t.Probe.Actionable)
								return style.Percent(float32(done) * 100 / float32(t.Probe.Scanned))
							}),
						)
					})
				}
			})
		})
	})
}

// setupToolLiveProgressBlock renders the spacious running migration meter.
func (a *App) setupToolLiveProgressBlock(toolID string) {
	pctAnim := ui.AnimateTo(func() float32 {
		_ = a.sig.revServer.Get()
		return a.toolProgressPct(toolID)
	}, ui.Snappy)

	ui.Column().Key(toolID+"-live-progress").Style(
		style.Width(style.Fill), style.Radius(14),
		style.Background(adaptiveInk.Raise), style.Padding(20, 22), style.Gap(14),
	).Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Justify(style.SpaceBetween), style.Align(style.Center), style.Gap(12)).Children(func() {
			ui.Row().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Align(style.Center), style.Gap(10)).Children(func() {
				ui.Spinner().Style(style.FontSize(15), style.TextColor(adaptiveInk.Accent))
				ui.Text(func() string {
					_ = a.sig.revServer.Get()
					return a.toolSubText(toolID)
				}).Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.FontSize(13.5), style.FontWeight(550), style.SingleLine(true), style.Ellipsis("…"))
			})
			ui.Text(func() string {
				_ = a.sig.revServer.Get()
				return a.toolStatText(toolID)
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
				return a.toolProgressLeft(toolID)
			}).Style(metaStyle(12), style.TextColor(adaptiveInk.Muted), style.SingleLine(true), style.Ellipsis("…"), style.Shrink(1))
			ui.Text(func() string {
				_ = a.sig.revServer.Get()
				return a.toolProgressRight(toolID)
			}).Style(metaStyle(12), style.TextColor(adaptiveInk.Muted), style.SingleLine(true), style.NoShrink(true))
		})
	})
}

// setupToolOptionsPanel renders the spacious Step 3 configuration controls
// directly on the backdrop without an enclosing gray box.
func (a *App) setupToolOptionsPanel(toolID string) {
	f := &a.su
	isFLAC := toolID == client.UpgradeToolALACToFLAC
	ui.Column().Key(toolID+"-options-panel").Style(
		style.Width(style.Fill),
		style.Padding(4, 0), style.Gap(18),
	).Children(func() {
		ui.Column().Style(style.Width(style.Fill), style.Gap(8)).Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Gap(3)).Children(func() {
				ui.Text(locales.UpgradeScopeLabel()).Style(style.FontSize(13.5), style.FontWeight(600))
				ui.Text(func() string {
					if f.upgradeScopeSig.Get() == 1 {
						return locales.UpgradeScopeDirDesc()
					}
					return locales.UpgradeScopeDBDesc()
				}).Style(style.FontSize(12.5), style.TextColor(adaptiveInk.Muted), style.LineHeight(1.45))
			})
			ui.Row().Children(func() {
				segmented("upgrade-scope-seg-"+toolID, f.upgradeScopeSig, []string{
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
				if t := a.upgradeTool(toolID); t != nil {
					a.Store.ScanUpgrade(t.ID, a.currentUpgradeOptionsFor(toolID))
				}
			})
		})

		ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(adaptiveInk.Line))

		ui.Row().Style(style.Width(style.Fill), style.Gap(16), style.Align(style.Center)).Children(func() {
			ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(3)).Children(func() {
				ui.Text(locales.UpgradePreserveMtimeLabel()).Style(style.FontSize(13.5), style.FontWeight(600))
				ui.Text(locales.UpgradePreserveMtimeDesc()).Style(style.FontSize(12.5), style.TextColor(adaptiveInk.Muted), style.LineHeight(1.45))
			})
			toggle("upgrade-preserve-mtime-"+toolID, f.upgradeMtimeSig, locales.UpgradePreserveMtimeLabel()).Style(style.NoShrink(true)).OnChange(func() {
				f.upgradeMtime = f.upgradeMtimeSig.Peek()
				a.Sync()
			})
		})

		if isFLAC {
			ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(adaptiveInk.Line))

			ui.Column().Style(style.Width(style.Fill), style.Gap(8)).Children(func() {
				ui.Column().Style(style.Width(style.Fill), style.Gap(3)).Children(func() {
					ui.Text(locales.UpgradeFLACCoverModeLabel()).Style(style.FontSize(13.5), style.FontWeight(600))
					ui.Text(func() string {
						switch f.upgradeCoverModeSig.Get() {
						case 1:
							return locales.UpgradeFLACCoverModeOversizedDesc()
						case 2:
							return locales.UpgradeFLACCoverModeNoneDesc()
						default:
							return locales.UpgradeFLACCoverModeAllJPEGDesc()
						}
					}).Style(style.FontSize(12.5), style.TextColor(adaptiveInk.Muted), style.LineHeight(1.45))
				})
				ui.Row().Children(func() {
					segmented("upgrade-cover-mode-seg", f.upgradeCoverModeSig, []string{
						locales.UpgradeFLACCoverModeAllJPEG(),
						locales.UpgradeFLACCoverModeOversized(),
						locales.UpgradeFLACCoverModeNone(),
					}, nil)
				})
				ui.Watch(func() int {
					return f.upgradeCoverModeSig.Get()
				}, func(idx, prev int) {
					if idx == prev {
						return
					}
					nextMode := coverModeFromIndex(idx)
					if f.upgradeCoverMode == nextMode {
						return
					}
					f.upgradeCoverMode = nextMode
					a.Sync()
				})
			})
		}
	})
}

func (a *App) toolStatText(toolID string) string {
	isFLAC := toolID == client.UpgradeToolALACToFLAC
	t := a.upgradeTool(toolID)
	if t == nil {
		if isFLAC {
			return ""
		}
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
		n := 0
		synced := 0
		if t.LastRun != nil {
			n = t.LastRun.Migrated
			synced = t.LastRun.Synced
		}
		if isFLAC {
			if n > 0 && synced > 0 {
				return locales.UpgradeFLACMigratedAndSyncedStat(n, synced)
			}
			if n == 0 && synced > 0 {
				return locales.UpgradeFLACSyncedStat(synced)
			}
			return locales.UpgradeFLACMigratedStat(n)
		}
		return locales.UpgradeFaststartMigratedStat(n)
	case client.UpgradeStateFailed:
		return locales.UpgradeFaststartInterruptedStat()
	default:
		if t.Probe != nil {
			totalPending := t.Probe.Actionable
			if isFLAC {
				totalPending += t.Probe.DBPathSync
			}
			if totalPending == 0 {
				return locales.UpgradeFaststartAllCompliantStat()
			}
			return locales.UpgradeFaststartStat(totalPending, t.Probe.Scanned)
		}
		return ""
	}
}

func (a *App) toolStatColor(toolID string) style.Color {
	isFLAC := toolID == client.UpgradeToolALACToFLAC
	t := a.upgradeTool(toolID)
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
		if t.Probe != nil && t.Probe.Actionable == 0 && (!isFLAC || t.Probe.DBPathSync == 0) {
			return adaptiveInk.OK
		}
		return adaptiveInk.Accent
	}
}

func (a *App) toolSubText(toolID string) string {
	isFLAC := toolID == client.UpgradeToolALACToFLAC
	t := a.upgradeTool(toolID)
	if t == nil {
		if isFLAC {
			return locales.UpgradeFLACNotScannedSub()
		}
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
		if isFLAC {
			return locales.UpgradeFLACRunningSubtitle()
		}
		return locales.UpgradeGuideRunningSubtitle()
	case client.UpgradeStateDone:
		if t.LastRun != nil {
			return locales.UpgradeDoneSub(t.LastRun.Skipped, t.LastRun.Failed, formatUpgradeDuration(t.LastRun.DurationMS), a.su.upgradeMtime)
		}
		if isFLAC {
			return locales.UpgradeFLACDoneSubtitle()
		}
		return locales.UpgradeGuideDoneSubtitle()
	default:
		if t.Probe != nil {
			if t.Probe.Actionable == 0 {
				if isFLAC {
					if t.Probe.DBPathSync > 0 {
						return locales.UpgradeFLACSyncOnlySub(t.Probe.DBPathSync)
					}
					return locales.UpgradeFLACAllCompliantSub(t.Probe.Scanned)
				}
				return locales.UpgradeFaststartAllCompliantSub(t.Probe.Scanned)
			}
			if isFLAC {
				return locales.UpgradeFLACSub(formatUpgradeBytes(t.Probe.EstimatedBytes))
			}
			if t.PaddingOnly() {
				return locales.UpgradeTagSub(formatUpgradeBytes(t.Probe.EstimatedBytes))
			}
			if !a.supportsTagPadding() {
				return locales.UpgradeLegacyFaststartSub()
			}
			return locales.UpgradeFaststartSub(formatUpgradeBytes(t.Probe.EstimatedBytes))
		}
		if isFLAC {
			return locales.UpgradeFLACNotScannedSub()
		}
		if !a.supportsTagPadding() {
			return locales.UpgradeLegacyFaststartSub()
		}
		return locales.UpgradeGuideSubtitle()
	}
}

func (a *App) toolProgressPct(toolID string) float32 {
	t := a.upgradeTool(toolID)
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

func (a *App) toolProgressLeft(toolID string) string {
	t := a.upgradeTool(toolID)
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

func (a *App) toolProgressRight(toolID string) string {
	t := a.upgradeTool(toolID)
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
		case "welcome":
			return pick(zh, "2.6 升级引导（完整流程）", "2.6 Upgrade Guide (Full)")
		case "welcome-legacy":
			return pick(zh, "2.6 完整升级（含旧版）", "2.6 Full Upgrade (from 2.3)")
		case "welcome-only":
			return pick(zh, "2.6 新特性与变更页", "2.6 What's New & Changes")
		case "scanning":
			return pick(zh, "Faststart · 扫描中", "Faststart · Scanning")
		case "legacy":
			return pick(zh, "旧版 Wrapper（2.3 升级）", "Legacy Wrapper (from 2.3)")
		case "running":
			return pick(zh, "Faststart · 迁移中", "Faststart · Migrating")
		case "done":
			return pick(zh, "Faststart · 已完成", "Faststart · Complete")
		case "error":
			return pick(zh, "Faststart · 空间不足", "Faststart · Disk Full")
		case "compliant":
			return pick(zh, "Faststart · 全部合规", "Faststart · All Compliant")
		case "flac-ready":
			return pick(zh, "FLAC 迁移 · 待转换", "FLAC Migration · Ready")
		case "flac-running":
			return pick(zh, "FLAC 迁移 · 转换中", "FLAC Migration · Converting")
		case "flac-done":
			return pick(zh, "FLAC 迁移 · 已完成", "FLAC Migration · Complete")
		case "home":
			return pick(zh, "主界面", "Main App")
		default:
			return pick(zh, "Faststart · 待迁移", "Faststart · Ready")
		}
	}

	b := ui.ButtonBase().Key("demo-scenario-menu").Style(
		stBtnGhost, style.Height(28), style.Padding(0, 10), style.Gap(5),
	).Group()
	b.PopoverMenuButton(func(m *ui.Menu) {
		zh := locales.Current() == "zh-Hans" || locales.Current() == "zh-Hant"
		scenarios := []string{"welcome", "welcome-only", "welcome-legacy", "ready", "scanning", "legacy", "running", "done", "error", "compliant", "flac-ready", "flac-running", "flac-done", "home"}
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

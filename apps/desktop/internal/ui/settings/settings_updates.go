package settings

import (
	"runtime"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/ui/setupupgrade"
	uitheme "amdl/apps/desktop/internal/ui/theme"
	"amdl/apps/desktop/internal/ui/uikit"
	"amdl/apps/desktop/internal/updater"
	"amdl/apps/desktop/locales"
	"amdl/internal/buildinfo"
	"amdl/internal/format"
)

// updatesSettings is Settings → Updates: the app's version, manual check and
// install controls, and the user's automatic update preferences.
func (a View) updatesSettings() {
	c := ui.Current()
	type updateCardKey struct {
		hasUpdater  bool
		version     string
		channel     updater.Channel
		waiting     bool
		state       updater.Phase
		slow        bool
		justNow     bool
		checkedAt   int64
		availVer    string
		availDL     string
		availCommit string
		availRelURL string
		availEmpty  bool
		hasInstall  bool
		canInstall  bool
		canCheck    bool
		demo        bool
		isDev       bool
		skipped     string
		level       updater.ReleaseLevel
		manualOnly  bool
		autoBlocked bool
		installed   string
		errMsg      string
	}
	uikit.SettingsCard().Key("update-row").Style(style.Padding(0), style.Gap(0)).Children(func() {
		ui.DynamicOn(func() updateCardKey {
			_ = a.RevUpdater().Get()
			_ = a.RuntimeSettings()
			cur := a.Updater()
			version := buildinfo.Get().Version
			if cur != nil && cur.Current != "" {
				version = cur.Current
			}
			if cur == nil {
				return updateCardKey{version: version}
			}
			uk := updateCardKey{
				hasUpdater: true,
				version:    version,
				channel:    cur.Channel(),
				waiting:    cur.WaitingForChannel(),
				state:      cur.State,
				canInstall: cur.CanInstall,
				canCheck:   cur.CanCheck(),
				demo:       cur.Demo,
				isDev:      cur.IsDev(),
				installed:  cur.Installed,
				errMsg:     cur.Err,
			}
			if cur.Available != nil {
				uk.availVer = cur.Available.Version
				uk.availDL = cur.Available.DownloadURL
				uk.availCommit = cur.Available.CommitURL
				uk.availRelURL = cur.Available.ReleaseURL
				uk.availEmpty = cur.Available.ParsedNotes().Empty()
				uk.hasInstall = cur.Available.Prepare != nil
				uk.level = cur.Available.EffectiveLevel()
				uk.manualOnly = cur.Available.RequiresManualInstall()
				uk.autoBlocked = cur.AutoInstallBlocked || (a.Settings().AutoDownloadUpdates && cur.CanInstall && uk.manualOnly)
			}
			uk.skipped = a.Settings().SkippedVersion
			if cur.State == updater.PhaseChecking {
				uk.slow = a.Waited(true, cur.CheckedSince)
			}
			if cur.State == updater.PhaseUpToDate && !cur.CheckedAt.IsZero() {
				uk.checkedAt = cur.CheckedAt.Unix()
				uk.justNow = c.Now().Sub(cur.CheckedAt) < time.Minute
			}
			return uk
		}, func(_ updateCardKey) {
			a.updateStatusCard(a.Updater())
		})
		ui.Show(func() bool {
			_ = a.RevUpdater().Get()
			return a.Updater() != nil && a.Updater().State == updater.PhaseDownloading
		}, func() {
			lastProgress := ui.Untrack(func() float64 {
				cur := a.Updater()
				if cur != nil && cur.Total > 0 {
					return min(max(float64(cur.Downloaded)/float64(cur.Total), 0), 1)
				}
				return -1
			})
			ui.Column().Key("update-progress").Style(
				style.Dynamic(func() style.Attr {
					if uikit.SettingsRowStacked() {
						return style.Padding(0, 16, 16, 16)
					}
					return style.Padding(0, 16, 16, 48)
				}),
				style.Gap(10),
				a.RevealMotion(),
			).Children(func() {
				ui.ProgressBar(func() float64 {
					_ = a.RevUpdater().Get()
					cur := a.Updater()
					if cur == nil {
						return lastProgress
					}
					if cur.State == updater.PhaseDownloading {
						if cur.Total > 0 {
							lastProgress = min(max(float64(cur.Downloaded)/float64(cur.Total), 0), 1)
						} else {
							lastProgress = -1
						}
						return lastProgress
					}
					if cur.State == updater.PhaseReadyToRestart && lastProgress >= 0 {
						lastProgress = 1
					}
					return lastProgress
				}).Style(style.Height(6))
			})
		})
	})

	uikit.SettingsGroup("update-preferences", a.updatePreferences)
}

func (a View) updatePreferences() {
	u := a.Updater()
	supportsMain := updater.SupportsMainTarget(runtime.GOOS, runtime.GOARCH)
	if u != nil {
		supportsMain = u.SupportsMain()
	}
	channels := []updater.Channel{updater.ChannelStable, updater.ChannelRC}
	channelLabels := []string{locales.UpdatesChannelStable(), locales.UpdatesChannelRC()}
	if supportsMain {
		channels = append(channels, updater.ChannelMain)
		channelLabels = append(channelLabels, locales.UpdatesChannelMain())
	}
	channelIndex := func(raw string) int {
		ch := updater.Channel(strings.ToLower(strings.TrimSpace(raw)))
		for i, c := range channels {
			if c == ch {
				return i
			}
		}
		return 0
	}
	currentChannel := func() updater.Channel {
		_ = a.RuntimeSettings()
		return channels[channelIndex(a.Settings().UpdateChannel)]
	}

	autoCheckSig := ui.NewSignal(a.Settings().AutoCheckUpdates)
	ui.Watch(func() bool {
		_ = a.RuntimeSettings()
		return a.Settings().AutoCheckUpdates
	}, func(v, _ bool) {
		autoCheckSig.Set(v)
	})
	autoCheckHelp := func() string {
		switch currentChannel() {
		case updater.ChannelMain:
			return locales.UpdatesAutoCheckHelpMain()
		case updater.ChannelRC:
			return locales.UpdatesAutoCheckHelpRC()
		default:
			return locales.UpdatesAutoCheckHelp()
		}
	}
	ui.Column().Children(func() {
		uikit.SettingsSwitchDynamic("auto-check-updates", autoCheckSig,
			locales.UpdatesAutoCheckTitle(),
			autoCheckHelp, nil).OnChange(func() {
			on := autoCheckSig.Peek()
			// When Updates cannot reach the top, keep the switch under the
			// pointer as the list grows instead of chasing the new end.
			if f := a.Form(); on && f.PinSet && f.Pin == "updates" {
				f.pinOff = f.laidY - f.Tops[f.Pin]
			}
			next := a.Settings()
			next.AutoCheckUpdates = on
			a.Form().Draft.AutoCheckUpdates = on
			a.Actions().ApplySettings(next)
			a.Sync()
		})

		autoDownloadSig := ui.NewSignal(a.Settings().AutoDownloadUpdates)
		ui.Watch(func() bool {
			_ = a.RuntimeSettings()
			return a.Settings().AutoDownloadUpdates
		}, func(v, _ bool) {
			autoDownloadSig.Set(v)
		})
		downloadOff := func() bool {
			_ = a.RuntimeSettings()
			_ = a.RevUpdater().Get()
			return !a.Settings().AutoCheckUpdates || (u != nil && !u.CanInstall)
		}
		downloadHelp := locales.UpdatesAutoDownloadHelp()
		if u != nil && !u.CanInstall && !u.Demo {
			downloadHelp = locales.UpdatesAutoDownloadUnavailableHelp()
		}
		// At the end of the scroll view the row and scroll offset change
		// together. Snap the single help row and its divider to pixels so
		// the channel row below it stays on its original baseline.
		c := ui.Current()
		const height = uikit.SettingsHelpHeight + 1
		tr := uikit.InlineTransition(func(t float32) float32 {
			return uikit.SnapAnimatedHeight(c, height*uikit.SettingsRevealTransition.Animation.Ease(t), 0) / height
		})
		uikit.SettingsChildRows(autoCheckSig.Get, a.PresenceMotion(uikit.RevealPhases, &tr), func() {
			uikit.SettingsSwitchDisabled("auto-download-updates", autoDownloadSig,
				locales.UpdatesAutoDownloadTitle(), downloadHelp, downloadOff).OnChange(func() {
				on := autoDownloadSig.Peek()
				next := a.Settings()
				next.AutoDownloadUpdates = on
				a.Form().Draft.AutoDownloadUpdates = on
				a.Actions().ApplySettings(next)
				a.Sync()
			})
		})
	})

	chSig := ui.NewSignal(channelIndex(a.Settings().UpdateChannel))
	ui.Watch(func() int {
		_ = a.RuntimeSettings()
		return channelIndex(a.Settings().UpdateChannel)
	}, func(v, _ int) {
		chSig.Set(v)
	})
	channelLocked := func() bool {
		_ = a.RevUpdater().Get()
		return u != nil && !u.CanSwitchChannel()
	}
	choiceDisabled := func(i int) bool {
		return channelLocked() || u.ChannelOlder(channels[i])
	}
	channelHelp := func() string {
		if channelLocked() {
			return locales.UpdatesChannelChecking()
		}
		if u != nil && u.ChannelError != "" {
			return u.ChannelError
		}
		var older []string
		for i, ch := range channels {
			if u.ChannelOlder(ch) {
				older = append(older, channelLabels[i])
			}
		}
		if len(older) == 1 && len(channels) > 2 && u.State == updater.PhaseReadyToRestart {
			return locales.UpdatesChannelOlderPending(older[0])
		}
		if len(older) > 0 {
			return locales.UpdatesChannelOlder(strings.Join(older, " / "))
		}
		if u != nil && u.State == updater.PhaseReadyToRestart {
			return locales.UpdatesChannelRestartHelp()
		}
		switch currentChannel() {
		case updater.ChannelMain:
			return locales.UpdatesChannelMainHelp()
		case updater.ChannelRC:
			return locales.UpdatesChannelRCHelp()
		default:
			return locales.UpdatesChannelStableHelp()
		}
	}
	row := uikit.SettingsRow(locales.UpdatesChannelTitle(), channelHelp, func() {
		track := uikit.SettingsSegmentsDisabled("update-channel", chSig, channelLabels, choiceDisabled)
		track.Label(locales.UpdatesChannelTitle()).OnChange(func() {
			idx := chSig.Peek()
			previous := channelIndex(a.Settings().UpdateChannel)
			if idx == previous {
				return
			}
			if idx < 0 || idx >= len(channels) || choiceDisabled(idx) {
				chSig.Set(previous)
				return
			}
			ch := channels[idx]
			// Keep the current selection until both confirmation and the
			// target revision check have succeeded.
			chSig.Set(previous)
			apply := func() {
				if choiceDisabled(idx) || channelIndex(a.Settings().UpdateChannel) != previous {
					return
				}
				save := func() {
					next := a.Settings()
					if channelIndex(next.UpdateChannel) != previous {
						return
					}
					next.UpdateChannel = string(ch)
					a.Actions().ApplySettings(next)
					a.Form().Draft.UpdateChannel = a.Settings().UpdateChannel
					a.Sync()
				}
				if u == nil {
					save()
					return
				}
				u.SwitchChannel(ch, save)
				a.Sync()
			}
			if ch == updater.ChannelStable {
				apply()
				return
			}
			warning := locales.UpdatesChannelRCWarning()
			if ch == updater.ChannelMain {
				warning = locales.UpdatesChannelMainWarning()
			}
			a.OpenConfirm(&uikit.PendingChange{
				Title: locales.UpdatesChannelConfirm(channelLabels[idx]),
				Body:  warning,
				Verb:  locales.UpdatesSwitchChannel(),
				Apply: apply,
			})
		})
	})
	row.Style(uikit.SettingsLabelOpacity(channelLocked))
	if u != nil && !u.Demo && !u.IsDev() {
		c := ui.Current()
		visible := row.InView(ui.InViewOptions{})
		ui.Watch(func() updater.Channel {
			if !visible.Get() || a.ScreenSignal().Get() != uikit.ScreenSettings {
				return ""
			}
			return currentChannel()
		}, func(ch, _ updater.Channel) {
			if ch == "" {
				return
			}
			var cancel func()
			var refresh func()
			refresh = func() {
				u.RefreshChannels()
				cancel = c.After(updater.ChannelRefreshInterval, refresh)
			}
			refresh()
			ui.OnCleanup(func() { cancel() })
		})
	}
}

func (a View) setSkippedVersion(v string) {
	next := a.Settings()
	next.SkippedVersion = v
	a.Form().Draft.SkippedVersion = v
	a.Actions().ApplySettings(next)
	a.Sync()
}

func (a View) cancelDownload(u *updater.Updater) {
	if v := u.Cancel(); v != "" {
		a.setSkippedVersion(v)
		return
	}
	a.Sync()
}

func updateActionButton(label string) ui.Element {
	return uikit.ButtonRooms(uikit.ButtonGhost, label, nil, false, locales.UpdatesSkipVersion(), locales.UpdatesUndoSkip(), locales.UpdatesCancel())
}

// Keep Clear available after a restart, before the first update check.
func (a View) clearSkippedButton() {
	if v := a.Settings().SkippedVersion; v != "" {
		updateActionButton(locales.UpdatesUndoSkip()).
			Tooltip(locales.UpdatesSkippedMsg(updater.DisplayLabel(v))).
			OnClick(func() { a.setSkippedVersion("") })
	}
}

func (a View) updateStatusCard(u *updater.Updater) {
	c := ui.Current()
	rawVer := buildinfo.Get().Version
	if u != nil && u.Current != "" {
		rawVer = u.Current
	}
	title := "AMDL " + updater.DisplayVersion(rawVer)
	var titleLink func()
	if sha, ok := updater.ParseMainVersion(rawVer); ok {
		title = "AMDL"
		commitURL := updater.CommitURL(updater.DefaultRepo, sha)
		if u != nil && u.CurrentCommitURL() != "" {
			commitURL = u.CurrentCommitURL()
		}
		shortSHA := updater.ShortMainCommit(sha)
		label := updater.DisplayLabel(rawVer)
		titleLink = func() {
			ui.ButtonBase().Key("update-current-commit").Label(label).Tooltip(locales.UpdatesOpenCommitTooltip(shortSHA)).Style(
				style.Padding(0, 6), style.Height(20), style.Radius(uitheme.RadiusFull),
				style.Align(style.Center), style.Justify(style.Center),
				style.NoShrink(true), uikit.StPointerCursor,
				style.Hover(style.Background(uitheme.AdaptiveInk.Track)),
				style.Pressed(style.Background(uitheme.AdaptiveInk.TrackPressed)),
			).OnClick(func() {
				a.Actions().OpenURL(commitURL)
			}).Children(func() {
				ui.Text(label).Style(
					style.FontSize(13.5), style.FontWeight(600),
					style.TextColor(uitheme.AdaptiveInk.Accent), style.SingleLine(true),
				)
			})
		}
	}

	if u == nil {
		updateRowTitle(updateGlyphIdle, title, titleLink, nil, locales.UpdatesReady(), func() {
			uikit.Button(uikit.ButtonPlain, locales.ActionReleases(), nil).OnClick(func() {
				a.Actions().OpenURL(updater.ReleaseURL(updater.DefaultRepo, ""))
			})
		})
		return
	}

	switch u.State {
	case updater.PhaseChecking:
		if u.Available != nil {
			updateRowTitle(updateGlyphSpin, title, titleLink, nil, locales.UpdatesChecking(), func() {
				uikit.Button(uikit.ButtonPlain, locales.ActionCancel(), nil).OnClick(func() {
					u.Cancel()
					a.Sync()
				})
			})
			return
		}
		slow := a.Waited(true, u.CheckedSince)
		status := locales.UpdatesChecking()
		label := locales.UpdatesCheckingShort()
		glyph := updateGlyphSpin
		if !slow {
			status = locales.UpdatesReady()
			label = locales.UpdatesCheckNow()
			glyph = updateGlyphIdle
		}
		updateRowTitle(glyph, title, titleLink, nil, status, func() {
			uikit.ButtonRooms(uikit.ButtonPlain, label, nil, true, locales.UpdatesCheckNow(), locales.UpdatesCheckingShort())
		})

	case updater.PhaseUpToDate:
		status := locales.UpdatesUpToDate()
		glyph := updateGlyphOK
		if u.WaitingForChannel() {
			status = locales.UpdatesWaitingForChannel(u.Channel().Label())
			glyph = updateGlyphIdle
		} else if !u.CheckedAt.IsZero() {
			if c.Now().Sub(u.CheckedAt) < time.Minute {
				status = locales.UpdatesUpToDateJustNow()
			} else {
				status = locales.UpdatesUpToDateAt(format.Clock(u.CheckedAt))
			}
		}
		updateRowTitle(glyph, title, titleLink, nil, status, func() {
			uikit.ButtonRooms(uikit.ButtonPlain, locales.UpdatesCheckNow(), nil, false, locales.UpdatesCheckNow(), locales.UpdatesCheckingShort()).OnClick(func() {
				u.CheckNow()
				a.Sync()
			})
			a.clearSkippedButton()
		})

	case updater.PhaseAvailable:
		rel := u.Available
		ver := ""
		verLabel := ""
		level := updater.LevelStandard
		manualOnly := false
		hasDownload := false
		isMainRel := false
		notesEmpty := true
		commitURL := ""
		if rel != nil {
			ver = rel.Version
			verLabel = updater.DisplayLabel(ver)
			level = rel.EffectiveLevel()
			manualOnly = rel.RequiresManualInstall()
			hasDownload = rel.DownloadURL != ""
			isMainRel = updater.IsMainVersion(rel.Version)
			notesEmpty = rel.ParsedNotes().Empty()
			commitURL = rel.CommitURL
		}
		skipped := ver != "" && strings.TrimPrefix(strings.TrimSpace(a.Settings().SkippedVersion), "v") == ver
		autoBlocked := u.AutoInstallBlocked || (a.Settings().AutoDownloadUpdates && u.CanInstall && manualOnly)
		var status string
		switch {
		case skipped && !u.CanInstall && hasDownload:
			status = locales.UpdatesAvailableSkippedDownload(verLabel)
		case skipped && !u.CanInstall:
			status = locales.UpdatesAvailableSkippedManual(verLabel)
		case skipped:
			status = locales.UpdatesAvailableSkipped(verLabel)
		case level == updater.LevelBreaking && autoBlocked:
			status = locales.UpdatesAvailableBreakingAutoPaused(verLabel)
		case level == updater.LevelBreaking:
			status = locales.UpdatesAvailableBreaking(verLabel)
		case !u.CanInstall && hasDownload:
			status = locales.UpdatesAvailableDownload(verLabel)
		case !u.CanInstall:
			status = locales.UpdatesAvailableManual(verLabel)
		case level == updater.LevelImportant:
			status = locales.UpdatesAvailableImportant(verLabel)
		default:
			status = locales.UpdatesAvailable(verLabel)
		}
		glyph := updateGlyphNew
		var badge func()
		switch level {
		case updater.LevelBreaking:
			glyph = updateGlyphWarn
			badge = func() { setupupgrade.ReleaseLevelPill(updater.LevelBreaking).Style(style.NoShrink(true)) }
		case updater.LevelImportant:
			badge = func() { setupupgrade.ReleaseLevelPill(updater.LevelImportant).Style(style.NoShrink(true)) }
		}
		updateRowTitle(glyph, title, titleLink, badge, status, func() {
			if u.CanInstall && rel != nil && rel.Prepare != nil {
				if manualOnly {
					btn := uikit.Button(uikit.ButtonPrimary, locales.UpdatesReviewAndInstall(), uitheme.IcWarn)
					if level == updater.LevelBreaking {
						btn.Style(style.Background(uitheme.AdaptiveInk.Bad))
					}
					btn.OnClick(a.OpenUpdateNotes)
				} else {
					uikit.Button(uikit.ButtonPrimary, locales.UpdatesInstall(), nil).OnClick(func() {
						u.Install()
						a.Sync()
					})
					if isMainRel && notesEmpty && commitURL != "" {
						uikit.Button(uikit.ButtonPlain, locales.UpdatesViewCommit(), nil).OnClick(func() {
							a.Actions().OpenURL(commitURL)
						})
					} else {
						uikit.Button(uikit.ButtonPlain, locales.ActionReleaseNotes(), nil).OnClick(a.OpenUpdateNotes)
					}
				}
			} else if hasDownload {
				uikit.Button(uikit.ButtonPrimary, locales.UpdatesDownloadPackage(), nil).OnClick(func() {
					a.Actions().OpenURL(rel.DownloadURL)
				})
				if isMainRel && notesEmpty && commitURL != "" {
					uikit.Button(uikit.ButtonPlain, locales.UpdatesViewCommit(), nil).OnClick(func() {
						a.Actions().OpenURL(commitURL)
					})
				} else {
					uikit.Button(uikit.ButtonPlain, locales.ActionReleaseNotes(), nil).OnClick(a.OpenUpdateNotes)
				}
			} else {
				uikit.Button(uikit.ButtonPrimary, locales.ActionReleaseNotes(), nil).OnClick(a.OpenUpdateNotes)
			}
			if skipped {
				a.clearSkippedButton()
			} else if ver != "" {
				updateActionButton(locales.UpdatesSkipVersion()).
					OnClick(func() { a.setSkippedVersion(ver) })
			}
		})

	case updater.PhaseDownloading:
		verLabel := ""
		if u.Available != nil {
			verLabel = updater.DisplayLabel(u.Available.Version)
		}
		updateRowFnTitle(updateGlyphSpin, title, titleLink, nil, func() string {
			_ = a.RevUpdater().Get()
			return setupupgrade.DownloadStatus(verLabel, u)
		}, func() {
			uikit.Button(uikit.ButtonGhost, locales.ActionCancel(), nil).OnClick(func() {
				a.cancelDownload(u)
			})
		})

	case updater.PhaseReadyToRestart:
		status := locales.UpdatesInstalledRestart(updater.DisplayLabel(u.Installed))
		updateRowTitle(updateGlyphOK, title, titleLink, nil, status, func() {
			uikit.Button(uikit.ButtonPrimary, locales.UpdatesRestartNow(), nil).OnClick(func() {
				u.Restart()
				a.Sync()
			})
			if u.Available != nil {
				if updater.IsMainVersion(u.Available.Version) && u.Available.ParsedNotes().Empty() && u.Available.CommitURL != "" {
					uikit.Button(uikit.ButtonPlain, locales.UpdatesViewCommit(), nil).OnClick(func() {
						a.Actions().OpenURL(u.Available.CommitURL)
					})
				} else {
					uikit.Button(uikit.ButtonPlain, locales.ActionReleaseNotes(), nil).OnClick(a.OpenUpdateNotes)
				}
			}
			updateActionButton(locales.UpdatesCancel()).OnClick(func() { a.cancelDownload(u) })
		})

	case updater.PhaseFailed:
		status := u.Err
		if status == "" {
			status = locales.UpdatesCheckFailed()
		}
		updateRowTitle(updateGlyphBad, title, titleLink, nil, status, func() {
			if u.CanCheck() {
				uikit.Button(uikit.ButtonPlain, locales.ActionTryAgain(), nil).OnClick(func() {
					u.Retry()
					a.Sync()
				})
			}
			if u.Available != nil && u.Available.ReleaseURL == "" && u.Available.CommitURL != "" {
				uikit.Button(uikit.ButtonGhost, locales.UpdatesViewCommit(), nil).OnClick(func() {
					a.Actions().OpenURL(u.Available.CommitURL)
				})
			} else if u.Channel() != updater.ChannelMain {
				uikit.Button(uikit.ButtonGhost, locales.ActionReleases(), nil).OnClick(func() {
					a.Actions().OpenURL(u.ReleaseURL())
				})
			}
			a.clearSkippedButton()
		})

	default: // PhaseIdle
		var status string
		switch {
		case u.Demo:
			status = locales.UpdatesDemoUnavailable()
		case u.IsDev():
			status = locales.UpdatesDevUnavailable()
		case u.WaitingForChannel():
			status = locales.UpdatesWaitingForChannel(u.Channel().Label())
		case !u.CanInstall:
			status = locales.UpdatesReadOnlyFolder()
		default:
			status = locales.UpdatesReady()
		}
		updateRowTitle(updateGlyphIdle, title, titleLink, nil, status, func() {
			if u.CanCheck() {
				uikit.ButtonRooms(uikit.ButtonPlain, locales.UpdatesCheckNow(), nil, false, locales.UpdatesCheckNow(), locales.UpdatesCheckingShort()).OnClick(func() {
					u.CheckNow()
					a.Sync()
				})
			} else {
				uikit.Button(uikit.ButtonPlain, locales.ActionReleases(), nil).OnClick(func() {
					a.Actions().OpenURL(u.ReleaseURL())
				})
			}
			a.clearSkippedButton()
		})
	}
}

type updateGlyphKind int

const (
	updateGlyphIdle updateGlyphKind = iota
	updateGlyphSpin
	updateGlyphOK
	updateGlyphNew
	updateGlyphWarn
	updateGlyphBad
)

func updateRowTitle(kind updateGlyphKind, title string, titleLink, badge func(), status string, action func()) {
	var statusFn func() string
	if status != "" {
		statusFn = func() string { return status }
	}
	updateRowFnTitle(kind, title, titleLink, badge, statusFn, action)
}

func updateRowFnTitle(kind updateGlyphKind, title string, titleLink, badge func(), statusFn func() string, action func()) {
	renderGlyph := func() {
		box := ui.Box().Style(style.Width(20), style.Height(20), style.Radius(uitheme.RadiusFull), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true))
		switch kind {
		case updateGlyphOK:
			box.Style(style.Background(uitheme.AdaptiveInk.OK)).Children(func() {
				ui.Icon(uitheme.IcCheck).Style(style.FontSize(12), style.TextColor(uitheme.AdaptiveInk.Raise))
			})
		case updateGlyphNew:
			box.Style(style.Background(uitheme.AdaptiveInk.Accent)).Children(func() {
				ui.Icon(uitheme.IcDown).Style(style.FontSize(12), style.TextColor(uitheme.AdaptiveInk.AccentInk))
			})
		case updateGlyphWarn:
			box.Style(style.Background(uitheme.AdaptiveInk.Bad)).Children(func() {
				ui.Icon(uitheme.IcWarn).Style(style.FontSize(12), style.TextColor(uitheme.AdaptiveInk.Raise))
			})
		case updateGlyphBad:
			box.Style(style.Background(uitheme.AdaptiveInk.Bad)).Children(func() {
				ui.Icon(uitheme.IcCross).Style(style.FontSize(11), style.TextColor(uitheme.AdaptiveInk.Raise))
			})
		case updateGlyphSpin:
			box.Children(func() {
				ui.Spinner().Style(style.FontSize(18), style.TextColor(uitheme.AdaptiveInk.Accent))
			})
		default:
			box.Style(style.BorderWidth(2), style.BorderColor(uitheme.AdaptiveInk.Line2))
		}
	}
	renderText := func(stacked bool) {
		ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(2)).Children(func() {
			if badge != nil || titleLink != nil {
				ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Wrap(true)).Children(func() {
					ui.Text(title).Style(style.FontSize(13.5), style.FontWeight(600), style.SingleLine(!stacked))
					if titleLink != nil {
						titleLink()
					}
					if badge != nil {
						badge()
					}
				})
			} else {
				ui.Text(title).Style(style.FontSize(13.5), style.FontWeight(600), style.SingleLine(!stacked))
			}
			if statusFn != nil {
				attrs := []style.Attr{style.FontSize(12), style.TextColor(uitheme.AdaptiveInk.Faint), style.LineHeight(1.4)}
				if kind != updateGlyphBad {
					if stacked {
						attrs = append(attrs, style.SingleLine(false))
					} else {
						attrs = append(attrs, uikit.SettingsHelpTextStyle())
					}
				}
				ui.Text(statusFn).TooltipTruncated().Style(attrs...)
			}
		})
	}
	ui.DynamicOn(uikit.SettingsRowStacked, func(stacked bool) {
		if stacked {
			ui.Column().Style(style.Width(style.Fill), style.Padding(12, 16), style.Gap(10)).Children(func() {
				ui.Row().Style(style.Width(style.Fill), style.Gap(12), style.Align(style.Center)).Children(func() {
					renderGlyph()
					renderText(true)
				})
				if action != nil {
					ui.Row().Style(style.Width(style.Fill), style.Gap(8), style.Wrap(true), style.Align(style.Center), style.Justify(style.End)).Children(action)
				}
			})
			return
		}
		ui.Row().Style(style.Padding(12, 16), style.Gap(12), style.Align(style.Center)).Children(func() {
			renderGlyph()
			renderText(false)
			if action != nil {
				action()
			}
		})
	})
}

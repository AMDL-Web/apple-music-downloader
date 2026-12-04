package ui

import (
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/updater"
	"amdl/apps/desktop/locales"
	"amdl/internal/buildinfo"
	"amdl/internal/format"
)

// updatesSettings is Settings → Updates: the app's version, manual check and
// install controls, and the user's automatic update preferences.
func (a *App) updatesSettings(c *ui.Context, k *Tokens) {
	u := a.Updater
	a.updateStatusCard(c, k, u)

	if skipped := strings.TrimPrefix(strings.TrimSpace(a.Settings.SkippedVersion), "v"); skipped != "" {
		ui.Row(c.Key("update-skipped")).Padding(10, 16).Gap(12).Radius(radiusControl).Border(1, k.Line).AlignItems(ui.Center).Children(func() {
			ui.Text(c, locales.UpdatesSkippedMsg(skipped)).FontSize(12.5).TextColor(k.Muted).Grow(1).Shrink(1)
			if button(c, k, buttonGhost, locales.ActionClear(), nil).Clicked() {
				next := a.Settings
				next.SkippedVersion = ""
				a.set.draft.SkippedVersion = ""
				a.Act.ApplySettings(next)
			}
		})
	}

	autoCheck := a.Settings.AutoCheckUpdates
	if settingRow(c, k, "auto-check-updates", &autoCheck,
		locales.UpdatesAutoCheckTitle(),
		locales.UpdatesAutoCheckHelp()).Changed() {
		next := a.Settings
		next.AutoCheckUpdates = autoCheck
		a.set.draft.AutoCheckUpdates = autoCheck
		a.Act.ApplySettings(next)
	}

	autoDownload := a.Settings.AutoDownloadUpdates
	downloadOff := !a.Settings.AutoCheckUpdates || (u != nil && !u.CanInstall)
	downloadHelp := locales.UpdatesAutoDownloadHelp()
	if u != nil && !u.CanInstall && !u.Demo {
		downloadHelp = locales.UpdatesAutoDownloadUnavailableHelp()
	}
	if settingRowDisabled(c, k, "auto-download-updates", &autoDownload,
		locales.UpdatesAutoDownloadTitle(), downloadHelp, downloadOff).Changed() {
		next := a.Settings
		next.AutoDownloadUpdates = autoDownload
		a.set.draft.AutoDownloadUpdates = autoDownload
		a.Act.ApplySettings(next)
	}

	pre := a.Settings.IncludePrereleases
	if settingRow(c, k, "include-prereleases", &pre,
		locales.UpdatesPrereleasesTitle(),
		locales.UpdatesPrereleasesHelp()).Changed() {
		next := a.Settings
		next.IncludePrereleases = pre
		a.set.draft.IncludePrereleases = pre
		a.Act.ApplySettings(next)
	}
}

func (a *App) updateStatusCard(c *ui.Context, k *Tokens, u *updater.Updater) {
	version := buildinfo.Get().Version
	if u != nil && u.Current != "" {
		version = u.Current
	}
	title := "AMDL " + updater.DisplayVersion(version)

	if u == nil {
		updateRow(c, k, updateGlyphIdle, title, locales.UpdatesReady(), func() {
			if button(c, k, buttonPlain, locales.ActionReleases(), nil).Clicked() {
				a.Act.OpenURL(updater.ReleaseURL(updater.DefaultRepo, ""))
			}
		}, nil)
		return
	}

	switch u.State {
	case updater.PhaseChecking:
		slow := waited(c, true, u.CheckedSince)
		status := locales.UpdatesChecking()
		label := locales.UpdatesCheckingShort()
		glyph := updateGlyphSpin
		if !slow {
			status = locales.UpdatesReady()
			label = locales.UpdatesCheckNow()
			glyph = updateGlyphIdle
		}
		updateRow(c, k, glyph, title, status, func() {
			buttonRoom(c, k, buttonPlain, label, locales.UpdatesCheckNow(), nil, true)
		}, nil)

	case updater.PhaseUpToDate:
		status := locales.UpdatesUpToDate()
		if !u.CheckedAt.IsZero() {
			if c.Now().Sub(u.CheckedAt) < time.Minute {
				status = locales.UpdatesUpToDateJustNow()
			} else {
				status = locales.UpdatesUpToDateAt(format.Clock(u.CheckedAt))
			}
		}
		updateRow(c, k, updateGlyphOK, title, status, func() {
			if buttonRoom(c, k, buttonPlain, locales.UpdatesCheckNow(), locales.UpdatesCheckNow(), nil, false).Clicked() {
				u.CheckNow()
			}
		}, nil)

	case updater.PhaseAvailable:
		rel := u.Available
		ver := ""
		if rel != nil {
			ver = rel.Version
		}
		skipped := ver != "" && strings.TrimPrefix(strings.TrimSpace(a.Settings.SkippedVersion), "v") == ver
		var status string
		switch {
		case skipped && !u.CanInstall:
			status = locales.UpdatesAvailableSkippedManual(ver)
		case skipped:
			status = locales.UpdatesAvailableSkipped(ver)
		case !u.CanInstall:
			status = locales.UpdatesAvailableManual(ver)
		default:
			status = locales.UpdatesAvailable(ver)
		}
		updateRow(c, k, updateGlyphNew, title, status, func() {
			if u.CanInstall && rel != nil && rel.Install != nil {
				if button(c, k, buttonPrimary, locales.UpdatesInstall(), nil).Clicked() {
					u.Install()
				}
				if button(c, k, buttonPlain, locales.ActionReleaseNotes(), nil).Clicked() {
					a.Act.OpenURL(u.ReleaseURL())
				}
			} else {
				if button(c, k, buttonPrimary, locales.ActionOpenRelease(), nil).Clicked() {
					a.Act.OpenURL(u.ReleaseURL())
				}
			}
			if ver != "" && !skipped && button(c, k, buttonGhost, locales.ActionSkip(), nil).Clicked() {
				next := a.Settings
				next.SkippedVersion = ver
				a.set.draft.SkippedVersion = ver
				a.Act.ApplySettings(next)
			}
		}, nil)

	case updater.PhaseDownloading:
		ver := ""
		if u.Available != nil {
			ver = u.Available.Version
		}
		status := locales.UpdatesDownloading(ver)
		frac := -1.0
		if u.Total > 0 {
			frac = min(max(float64(u.Downloaded)/float64(u.Total), 0), 1)
			status = locales.UpdatesDownloadingProgress(ver, format.Bytes(u.Downloaded), format.Bytes(u.Total))
		}
		updateRow(c, k, updateGlyphSpin, title, status, func() {
			if button(c, k, buttonGhost, locales.ActionCancel(), nil).Clicked() {
				u.Cancel()
			}
		}, func() {
			ui.Progress(c, frac).Height(6)
		})

	case updater.PhaseReadyToRestart:
		status := locales.UpdatesInstalledRestart(u.Installed)
		updateRow(c, k, updateGlyphOK, title, status, func() {
			if button(c, k, buttonPrimary, locales.UpdatesRestartNow(), nil).Clicked() {
				u.Restart()
			}
		}, nil)

	case updater.PhaseFailed:
		status := u.Err
		if status == "" {
			status = locales.UpdatesCheckFailed()
		}
		updateRow(c, k, updateGlyphBad, title, status, func() {
			switch {
			case u.Available != nil && u.CanInstall && u.Available.Install != nil:
				if button(c, k, buttonPlain, locales.ActionTryAgain(), nil).Clicked() {
					u.Install()
				}
			case u.CanCheck():
				if button(c, k, buttonPlain, locales.ActionTryAgain(), nil).Clicked() {
					u.CheckNow()
				}
			}
			if button(c, k, buttonGhost, locales.ActionReleases(), nil).Clicked() {
				a.Act.OpenURL(u.ReleaseURL())
			}
		}, nil)

	default: // PhaseIdle
		var status string
		switch {
		case u.Demo:
			status = locales.UpdatesDemoUnavailable()
		case u.IsDev():
			status = locales.UpdatesDevUnavailable()
		case !u.CanInstall:
			status = locales.UpdatesReadOnlyFolder()
		default:
			status = locales.UpdatesReady()
		}
		updateRow(c, k, updateGlyphIdle, title, status, func() {
			if u.CanCheck() {
				if buttonRoom(c, k, buttonPlain, locales.UpdatesCheckNow(), locales.UpdatesCheckNow(), nil, false).Clicked() {
					u.CheckNow()
				}
			} else if button(c, k, buttonPlain, locales.ActionReleases(), nil).Clicked() {
				a.Act.OpenURL(u.ReleaseURL())
			}
		}, nil)
	}
}

type updateGlyphKind int

const (
	updateGlyphIdle updateGlyphKind = iota
	updateGlyphSpin
	updateGlyphOK
	updateGlyphNew
	updateGlyphBad
)

func updateRow(c *ui.Context, k *Tokens, kind updateGlyphKind, title, status string, action, body func()) {
	ui.Column(c.Key("update-row")).Radius(radiusControl).Border(1, k.Line).Background(k.Raise).Children(func() {
		ui.Row(c).Padding(12, 16).Gap(12).AlignItems(ui.Center).Children(func() {
			box := ui.Box(c).Size(20, 20).Radius(radiusFull).Center().Shrink(0)
			switch kind {
			case updateGlyphOK:
				box.Background(k.OK).Children(func() { ui.Icon(c, icCheck).FontSize(12).TextColor(k.Raise) })
			case updateGlyphNew:
				box.Background(k.Accent).Children(func() { ui.Icon(c, icDown).FontSize(12).TextColor(k.AccentInk) })
			case updateGlyphBad:
				box.Background(k.Bad).Children(func() { ui.Icon(c, icCross).FontSize(11).TextColor(k.Raise) })
			case updateGlyphSpin:
				box.Children(func() { ui.Spinner(c).FontSize(18).TextColor(k.Accent) })
			default:
				box.Border(2, k.Line2)
			}
			ui.Column(c).Grow(1).Shrink(1).MinWidth(0).Gap(2).Children(func() {
				ui.Text(c, title).FontSize(13.5).FontWeight(600).SingleLine()
				if status != "" {
					s := ui.Text(c, status).FontSize(12).TextColor(k.Faint).LineHeight(1.4)
					if kind != updateGlyphBad {
						s.SingleLine().Ellipsis("…")
					}
				}
			})
			if action != nil {
				action()
			}
		})
		if body != nil {
			ui.Column(c).Padding(0, 16, 16, 48).Gap(10).Children(body)
		}
	})
}

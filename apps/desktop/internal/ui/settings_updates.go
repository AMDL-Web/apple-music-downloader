package ui

import (
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/updater"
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
			ui.Text(c, "Skipped v"+skipped+" for background checks").FontSize(12.5).TextColor(k.Muted).Grow(1).Shrink(1)
			if button(c, k, buttonGhost, "Clear", nil).Clicked() {
				next := a.Settings
				next.SkippedVersion = ""
				a.set.draft.SkippedVersion = ""
				a.Act.ApplySettings(next)
			}
		})
	}

	autoCheck := a.Settings.AutoCheckUpdates
	if settingRow(c, k, "auto-check-updates", &autoCheck,
		"Check for updates automatically",
		"Checks shortly after launch and once a day in the background.").Changed() {
		next := a.Settings
		next.AutoCheckUpdates = autoCheck
		a.set.draft.AutoCheckUpdates = autoCheck
		a.Act.ApplySettings(next)
	}

	autoDownload := a.Settings.AutoDownloadUpdates
	downloadOff := !a.Settings.AutoCheckUpdates || (u != nil && !u.CanInstall)
	downloadHelp := "Downloads and installs updates found in the background; they apply on the next launch."
	if u != nil && !u.CanInstall && !u.Demo {
		downloadHelp = "Available for writable installs (Windows installer, Linux tarball, macOS app)."
	}
	if settingRowDisabled(c, k, "auto-download-updates", &autoDownload,
		"Download updates automatically", downloadHelp, downloadOff).Changed() {
		next := a.Settings
		next.AutoDownloadUpdates = autoDownload
		a.set.draft.AutoDownloadUpdates = autoDownload
		a.Act.ApplySettings(next)
	}

	pre := a.Settings.IncludePrereleases
	if settingRow(c, k, "include-prereleases", &pre,
		"Include prereleases",
		"Offer release candidates and beta builds before final releases.").Changed() {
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
		updateRow(c, k, updateGlyphIdle, title, "Ready to check for updates.", func() {
			if button(c, k, buttonPlain, "Releases", nil).Clicked() {
				a.Act.OpenURL(updater.ReleaseURL(updater.DefaultRepo, ""))
			}
		}, nil)
		return
	}

	switch u.State {
	case updater.PhaseChecking:
		slow := waited(c, true, u.CheckedSince)
		status := "Checking for updates…"
		label := "Checking…"
		glyph := updateGlyphSpin
		if !slow {
			status = "Ready to check for updates."
			label = "Check for updates"
			glyph = updateGlyphIdle
		}
		updateRow(c, k, glyph, title, status, func() {
			buttonRoom(c, k, buttonPlain, label, "Check for updates", nil, true)
		}, nil)

	case updater.PhaseUpToDate:
		status := "Up to date"
		if !u.CheckedAt.IsZero() {
			if c.Now().Sub(u.CheckedAt) < time.Minute {
				status += " · checked just now"
			} else {
				status += " · checked at " + format.Clock(u.CheckedAt)
			}
		}
		updateRow(c, k, updateGlyphOK, title, status, func() {
			if buttonRoom(c, k, buttonPlain, "Check for updates", "Check for updates", nil, false).Clicked() {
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
		status := "v" + ver + " is available"
		if skipped {
			status += " · skipped"
		}
		if !u.CanInstall {
			status += " · update with your package manager or download the release"
		}
		updateRow(c, k, updateGlyphNew, title, status, func() {
			if u.CanInstall && rel != nil && rel.Install != nil {
				if button(c, k, buttonPrimary, "Install & restart", nil).Clicked() {
					u.Install()
				}
				if button(c, k, buttonPlain, "Release notes", nil).Clicked() {
					a.Act.OpenURL(u.ReleaseURL())
				}
			} else {
				if button(c, k, buttonPrimary, "Open release", nil).Clicked() {
					a.Act.OpenURL(u.ReleaseURL())
				}
			}
			if ver != "" && !skipped && button(c, k, buttonGhost, "Skip", nil).Clicked() {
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
		status := "Downloading v" + ver + "…"
		frac := -1.0
		if u.Total > 0 {
			frac = min(max(float64(u.Downloaded)/float64(u.Total), 0), 1)
			status = "Downloading v" + ver + " · " + format.Bytes(u.Downloaded) + " of " + format.Bytes(u.Total)
		}
		updateRow(c, k, updateGlyphSpin, title, status, func() {
			if button(c, k, buttonGhost, "Cancel", nil).Clicked() {
				u.Cancel()
			}
		}, func() {
			ui.Progress(c, frac).Height(6)
		})

	case updater.PhaseReadyToRestart:
		status := "v" + u.Installed + " is installed · restart AMDL to finish updating"
		updateRow(c, k, updateGlyphOK, title, status, func() {
			if button(c, k, buttonPrimary, "Restart now", nil).Clicked() {
				u.Restart()
			}
		}, nil)

	case updater.PhaseFailed:
		status := u.Err
		if status == "" {
			status = "Could not check for updates."
		}
		updateRow(c, k, updateGlyphBad, title, status, func() {
			switch {
			case u.Available != nil && u.CanInstall && u.Available.Install != nil:
				if button(c, k, buttonPlain, "Try again", nil).Clicked() {
					u.Install()
				}
			case u.CanCheck():
				if button(c, k, buttonPlain, "Try again", nil).Clicked() {
					u.CheckNow()
				}
			}
			if button(c, k, buttonGhost, "Releases", nil).Clicked() {
				a.Act.OpenURL(u.ReleaseURL())
			}
		}, nil)

	default: // PhaseIdle
		var status string
		switch {
		case u.Demo:
			status = "Automatic updates are unavailable in the demo."
		case u.IsDev():
			status = "Development build · automatic updates are unavailable."
		case !u.CanInstall:
			status = "Installed outside a writable folder · checks notify you of new releases."
		default:
			status = "Ready to check for updates."
		}
		updateRow(c, k, updateGlyphIdle, title, status, func() {
			if u.CanCheck() {
				if buttonRoom(c, k, buttonPlain, "Check for updates", "Check for updates", nil, false).Clicked() {
					u.CheckNow()
				}
			} else if button(c, k, buttonPlain, "Releases", nil).Clicked() {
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

package ui

import (
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/setup"
	"amdl/apps/desktop/locales"
	"amdl/internal/format"
	"amdl/internal/wrapperhost"
)

// toolRow is ffmpeg or QEMU: found, or missing with its install command,
// which runs only after Run, or under way with its output.
func (a *App) toolRow(c *ui.Context, k *Tokens, name string, t setup.Tool, choose func()) {
	s := a.Setup
	f := &a.su
	run := s.Run
	if run != nil && run.Tool != name {
		run = nil
	}
	switch {
	case run != nil && run.State == setup.Working:
		elapsed := c.Now().Sub(run.Started)
		c.After(time.Second - elapsed%time.Second)
		setupRow(c, k, name, setup.Working, name, locales.SetupInstallingElapsed(clock(elapsed)), false, func() {
			if button(c, k, buttonGhost, locales.ActionCancel(), nil).Clicked() {
				s.CancelRun()
			}
		}, func() {
			a.commandBox(c, k, run.Command, nil)
			outputTail(c, k, run.Lines)
		})
	case run != nil && run.State == setup.Failed && t.State != setup.Ready:
		status := locales.SetupFailedReason(run.Err)
		if run.Canceled {
			status = locales.SetupCanceled()
		}
		setupRow(c, k, name, setup.Failed, name, status, false, func() {
			if choose != nil && button(c, k, buttonGhost, locales.ActionChooseEllipsis(), nil).Clicked() {
				choose()
			}
			if button(c, k, buttonPlain, locales.ActionTryAgain(), nil).Clicked() {
				s.Install(name, a.Settings.FFmpeg)
			}
		}, func() {
			a.commandBox(c, k, run.Command, nil)
			if len(run.Lines) > 0 {
				outputTail(c, k, run.Lines)
			}
		})
	case t.State == setup.Ready:
		setupRow(c, k, name, setup.Ready, name, t.Path, true, nil, nil)
	case t.State == setup.Missing:
		status := locales.SetupNotInstalled()
		if t.Err != "" {
			status = t.Err
		}
		asked := f.consent == name
		var body func()
		// A command the app may run shows once asked for; one only the user
		// can run shows at once.
		if asked || len(t.Install.Args) == 0 {
			body = func() { a.installHow(c, k, name, t.Install) }
		}
		setupRow(c, k, name, setup.Missing, name, status, false, func() {
			if choose != nil && button(c, k, buttonGhost, locales.ActionChooseEllipsis(), nil).Clicked() {
				choose()
			}
			if !asked && len(t.Install.Args) > 0 && button(c, k, buttonPlain, locales.ActionInstallEllipsis(), nil).Clicked() {
				f.consent = name
			}
		}, body)
	default:
		setupRow(c, k, name, setup.Checking, name, "", false, nil, nil)
	}
}

// installHow is a missing tool's install command, with Run when the app may
// run it, else with the page to get it from.
func (a *App) installHow(c *ui.Context, k *Tokens, name string, in setup.Install) {
	var run func()
	if len(in.Args) > 0 {
		run = func() {
			a.su.consent = ""
			a.Setup.Install(name, a.Settings.FFmpeg)
		}
	}
	if len(in.Args) == 0 && in.URL != "" {
		// A sentence, not a command: nothing to copy into a terminal.
		text := in.Command
		if r, sz := utf8.DecodeRuneInString(text); r != utf8.RuneError {
			text = string(unicode.ToUpper(r)) + text[sz:]
		}
		ui.Text(c, text).FontSize(12.5).TextColor(k.Muted).LineHeight(1.5)
	} else {
		a.commandBox(c, k, in.Command, run)
	}
	if in.URL != "" {
		ui.Row(c).Children(func() {
			if button(c, k, buttonPlain, locales.SetupOpenSite(siteOf(in.URL)), nil).Clicked() {
				a.Act.OpenURL(in.URL)
			}
		})
	}
}

// guestRow is the wrapper runtime or guest: installed, or its download with
// progress, which a cancel keeps for the next try.
func (a *App) guestRow(c *ui.Context, k *Tokens) {
	s := a.Setup
	g := s.Guest
	title := locales.GuestTitle()
	if g.Installed.NativeLite() || s.Native {
		title = locales.GuestRuntimeTitle()
	}
	switch g.State {
	case setup.Ready:
		if g.NeedsUpdate() {
			setupRow(c, k, "guest", setup.Missing, title, locales.GuestNeedsUpdate(g.Installed.ID), false, func() {
				if button(c, k, buttonPlain, locales.ActionUpdate(), nil).Clicked() {
					s.UpdateGuest()
				}
			}, nil)
			return
		}
		var act func()
		if g.NativeAvailable(s.NativeHost()) {
			act = func() {
				if button(c, k, buttonPlain, locales.ActionSwitchToNativeEllipsis(), nil).Clicked() {
					s.SwitchToNative()
				}
			}
		}
		setupRow(c, k, "guest", setup.Ready, title, g.Installed.ID, true, act, nil)
	case setup.Working:
		status, frac := locales.SetupDownloading(), -1.0
		if g.Migrating {
			status = locales.SetupMigratingAccounts()
		} else {
			switch g.Progress.Phase {
			case wrapperhost.Downloading:
				if g.Size > 0 && g.Progress.Done > 0 {
					frac = float64(g.Progress.Done) / float64(g.Size)
				}
			case wrapperhost.Verifying:
				status = locales.SetupCheckingSha256()
			case wrapperhost.Unpacking:
				status = locales.SetupUnpacking()
			}
		}
		setupRow(c, k, "guest", setup.Working, title, status, false, func() {
			if !g.Migrating && g.Progress.Phase == wrapperhost.Downloading && button(c, k, buttonGhost, locales.ActionCancel(), nil).Clicked() {
				s.CancelGuest()
			}
		}, func() {
			ui.Progress(c, frac).Height(6)
			if !g.Migrating && g.Progress.Phase == wrapperhost.Downloading {
				ui.Row(c).AlignItems(ui.Center).Children(func() {
					mono(c, sizeOf(g.Progress.Done, g.Size), 12).TextColor(k.Muted).Grow(1)
					if g.Rate > 0 {
						mono(c, format.Rate(g.Rate), 12).TextColor(k.Muted)
					}
				})
			}
		})
	case setup.Failed:
		setupRow(c, k, "guest", setup.Failed, title, g.Err, false, func() {
			if button(c, k, buttonGhost, locales.ActionImportEllipsis(), nil).Clicked() {
				a.Act.ChooseFile(title, func(p string) { s.ImportGuest(p) })
			}
			if button(c, k, buttonPlain, locales.ActionTryAgain(), nil).Clicked() {
				s.InstallGuest()
			}
		}, nil)
	case setup.Missing:
		setupRow(c, k, "guest", setup.Missing, title, format.Bytes(g.Size), true, func() {
			if button(c, k, buttonPlain, locales.ActionDownload(), nil).Clicked() {
				s.InstallGuest()
			}
		}, nil)
	default:
		setupRow(c, k, "guest", setup.Checking, title, "", false, nil, nil)
	}
}

// sizeOf is how much of a download is in, both in the larger unit.
func sizeOf(done, total int64) string {
	v, unit := format.Scale(float64(total))
	d := float64(done) / float64(total) * v
	return fmt.Sprintf("%.1f / %.1f %s", d, v, unit)
}

// clock is a duration as minutes and seconds.
func clock(d time.Duration) string {
	s := int(d.Seconds())
	return fmt.Sprintf("%d:%02d", s/60, s%60)
}

// siteOf is a URL's host, for a button that opens it.
func siteOf(u string) string {
	h, _, _ := strings.Cut(hostOf(u), "/")
	return h
}

// chooseFFmpeg sets the ffmpeg the app runs to a file the user picks.
func (a *App) chooseFFmpeg() {
	a.Act.ChooseFile("ffmpeg", func(p string) {
		next := a.Settings
		next.FFmpeg = p
		a.Act.ApplySettings(next)
		a.Setup.Recheck()
	})
}

// startLocal applies standalone mode, with the wrapper the screen chose,
// which starts this computer's backend.
func (a *App) startLocal() {
	f := &a.su
	next := a.Settings
	next.Mode = mode.Standalone
	next.WrapperElsewhere = f.elsewhere
	if f.elsewhere {
		next.WrapperAddress = f.wrapperAddr
	}
	f.bootSince, f.bootMode = time.Time{}, ""
	a.Act.ApplySettings(next)
}

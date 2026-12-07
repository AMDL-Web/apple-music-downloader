package ui

import (
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/setup"
	"amdl/apps/desktop/locales"
	"amdl/internal/format"
	"amdl/internal/wrapperhost"
)

// toolRow is a host requirement (QEMU): found, or missing with its install
// command, which runs only after Run, or under way with its output.
func (a *App) toolRow(k *Tokens, name string, t setup.Tool, choose func()) {
	c := ui.Current()
	s := a.Setup
	f := &a.su
	run := s.Run
	if run != nil && run.Tool != name {
		run = nil
	}
	switch {
	case run != nil && run.State == setup.Working:
		_ = waitedTick.Get()
		elapsed := c.Now().Sub(run.Started)
		cancel := c.After(time.Second-elapsed%time.Second, func() {
			waitedTick.Set(waitedTick.Peek() + 1)
		})
		ui.OnCleanup(cancel)
		setupRow(k, name, setup.Working, name, locales.SetupInstallingElapsed(clock(elapsed)), false, func() {
			button(k, buttonGhost, locales.ActionCancel(), nil).OnClick(func() {
				s.CancelRun()
				a.Sync()
			})
		}, func() {
			a.commandBox(k, run.Command, nil)
			outputTail(k, run.Lines)
		})
	case run != nil && run.State == setup.Failed && t.State != setup.Ready:
		status := locales.SetupFailedReason(run.Err)
		if run.Canceled {
			status = locales.SetupCanceled()
		}
		setupRow(k, name, setup.Failed, name, status, false, func() {
			if choose != nil {
				button(k, buttonGhost, locales.ActionChooseEllipsis(), nil).OnClick(choose)
			}
			button(k, buttonPlain, locales.ActionTryAgain(), nil).OnClick(func() {
				s.Install(name)
				a.Sync()
			})
		}, func() {
			a.commandBox(k, run.Command, nil)
			if len(run.Lines) > 0 {
				outputTail(k, run.Lines)
			}
		})
	case t.State == setup.Ready:
		setupRow(k, name, setup.Ready, name, t.Path, true, nil, nil)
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
			body = func() { a.installHow(k, name, t.Install) }
		}
		setupRow(k, name, setup.Missing, name, status, false, func() {
			if choose != nil {
				button(k, buttonGhost, locales.ActionChooseEllipsis(), nil).OnClick(choose)
			}
			if !asked && len(t.Install.Args) > 0 {
				button(k, buttonPlain, locales.ActionInstallEllipsis(), nil).OnClick(func() {
					f.consent = name
					a.Sync()
				})
			}
		}, body)
	default:
		setupRow(k, name, setup.Checking, name, "", false, nil, nil)
	}
}

// installHow is a missing tool's install command, with Run when the app may
// run it, else with the page to get it from.
func (a *App) installHow(k *Tokens, name string, in setup.Install) {
	var run func()
	if len(in.Args) > 0 {
		run = func() {
			a.su.consent = ""
			a.Setup.Install(name)
			a.Sync()
		}
	}
	if len(in.Args) == 0 && in.URL != "" {
		// A sentence, not a command: nothing to copy into a terminal.
		text := in.Command
		if r, sz := utf8.DecodeRuneInString(text); r != utf8.RuneError {
			text = string(unicode.ToUpper(r)) + text[sz:]
		}
		ui.Text(text).Style(style.FontSize(12.5), style.TextColor(k.Muted), style.LineHeight(1.5))
	} else {
		a.commandBox(k, in.Command, run)
	}
	if in.URL != "" {
		ui.Row().Children(func() {
			button(k, buttonPlain, locales.SetupOpenSite(siteOf(in.URL)), nil).OnClick(func() {
				a.Act.OpenURL(in.URL)
			})
		})
	}
}

// guestRow is the wrapper runtime or guest: installed, or its download with
// progress, which a cancel keeps for the next try.
func (a *App) guestRow(k *Tokens) {
	s := a.Setup
	g := s.Guest
	title := locales.GuestTitle()
	if g.Installed.NativeLite() || s.Native {
		title = locales.GuestRuntimeTitle()
	}
	switch g.State {
	case setup.Ready:
		if g.NeedsUpdate() {
			setupRow(k, "guest", setup.Missing, title, locales.GuestNeedsUpdate(g.Installed.ID), false, func() {
				button(k, buttonPlain, locales.ActionUpdate(), nil).OnClick(func() {
					s.UpdateGuest()
					a.Sync()
				})
			}, nil)
			return
		}
		var act func()
		if g.NativeAvailable(s.NativeHost()) {
			act = func() {
				button(k, buttonPlain, locales.ActionSwitchToNativeEllipsis(), nil).OnClick(func() {
					s.SwitchToNative()
					a.Sync()
				})
			}
		}
		setupRow(k, "guest", setup.Ready, title, g.Installed.ID, true, act, nil)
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
		setupRow(k, "guest", setup.Working, title, status, false, func() {
			if !g.Migrating && g.Progress.Phase == wrapperhost.Downloading {
				button(k, buttonGhost, locales.ActionCancel(), nil).OnClick(func() {
					s.CancelGuest()
					a.Sync()
				})
			}
		}, func() {
			ui.ProgressBar(frac).Style(style.Height(6))
			if !g.Migrating && g.Progress.Phase == wrapperhost.Downloading {
				ui.Row().Style(style.Align(style.Center)).Children(func() {
					mono(sizeOf(g.Progress.Done, g.Size), 12).Style(style.TextColor(k.Muted), style.Grow(1))
					if g.Rate > 0 {
						mono(format.Rate(g.Rate), 12).Style(style.TextColor(k.Muted))
					}
				})
			}
		})
	case setup.Failed:
		setupRow(k, "guest", setup.Failed, title, g.Err, false, func() {
			button(k, buttonGhost, locales.ActionImportEllipsis(), nil).OnClick(func() {
				a.Act.ChooseFile(title, func(p string) {
					s.ImportGuest(p)
					a.Sync()
				})
			})
			button(k, buttonPlain, locales.ActionTryAgain(), nil).OnClick(func() {
				s.InstallGuest()
				a.Sync()
			})
		}, nil)
	case setup.Missing:
		setupRow(k, "guest", setup.Missing, title, format.Bytes(g.Size), true, func() {
			button(k, buttonPlain, locales.ActionDownload(), nil).OnClick(func() {
				s.InstallGuest()
				a.Sync()
			})
		}, nil)
	default:
		setupRow(k, "guest", setup.Checking, title, "", false, nil, nil)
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
	a.Sync()
}

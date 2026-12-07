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
func (a *App) toolRow(k *Tokens, name string, getTool func() setup.Tool, choose func()) {
	c := ui.Current()
	s := a.Setup
	f := &a.su
	type toolRowKey struct {
		mode     string
		path     string
		errText  string
		cmd      string
		url      string
		hasArgs  bool
		asked    bool
		canceled bool
		hasLines bool
	}
	ui.DynamicOn(func() toolRowKey {
		_ = a.sig.rev.Get()
		t := getTool()
		run := s.Run
		if run != nil && run.Tool != name {
			run = nil
		}
		switch {
		case run != nil && run.State == setup.Working:
			return toolRowKey{mode: "working", cmd: run.Command}
		case run != nil && run.State == setup.Failed && t.State != setup.Ready:
			return toolRowKey{mode: "failed", errText: run.Err, cmd: run.Command, canceled: run.Canceled, hasLines: len(run.Lines) > 0}
		case t.State == setup.Ready:
			return toolRowKey{mode: "ready", path: t.Path}
		case t.State == setup.Missing:
			return toolRowKey{
				mode:    "missing",
				errText: t.Err,
				cmd:     t.Install.Command,
				url:     t.Install.URL,
				hasArgs: len(t.Install.Args) > 0,
				asked:   f.consent == name,
			}
		default:
			return toolRowKey{mode: "checking"}
		}
	}, func(tk toolRowKey) {
		switch tk.mode {
		case "working":
			tick := ui.NewSignal(uint64(0))
			var cancelTick func()
			ui.OnCleanup(func() {
				if cancelTick != nil {
					cancelTick()
				}
			})
			ui.Effect(func() {
				_ = tick.Get()
				if cancelTick != nil {
					cancelTick()
					cancelTick = nil
				}
				if s.Run == nil || s.Run.Tool != name || s.Run.State != setup.Working {
					return
				}
				elapsed := max(0, c.Now().Sub(s.Run.Started))
				cancelTick = c.After(time.Second-elapsed%time.Second, func() {
					tick.Set(tick.Peek() + 1)
				})
			})
			setupRowFn(k, name, setup.Working, name, func() string {
				_ = a.sig.rev.Get()
				_ = tick.Get()
				if s.Run == nil {
					return ""
				}
				elapsed := max(0, c.Now().Sub(s.Run.Started))
				return locales.SetupInstallingElapsed(clock(elapsed))
			}, false, func() {
				button(k, buttonGhost, locales.ActionCancel(), nil).OnClick(func() {
					s.CancelRun()
					a.Sync()
				})
			}, func() {
				a.commandBox(k, tk.cmd, nil)
				ui.DynamicOn(func() string {
					_ = a.sig.rev.Get()
					if s.Run == nil {
						return ""
					}
					return outputTailKey(s.Run.Lines)
				}, func(_ string) {
					if s.Run != nil {
						outputTail(k, s.Run.Lines)
					}
				})
			})
		case "failed":
			status := locales.SetupFailedReason(tk.errText)
			if tk.canceled {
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
				a.commandBox(k, tk.cmd, nil)
				if tk.hasLines && s.Run != nil {
					outputTail(k, s.Run.Lines)
				}
			})
		case "ready":
			setupRow(k, name, setup.Ready, name, tk.path, true, nil, nil)
		case "missing":
			status := locales.SetupNotInstalled()
			if tk.errText != "" {
				status = tk.errText
			}
			t := getTool()
			var body func()
			// A command the app may run shows once asked for; one only the user
			// can run shows at once.
			if tk.asked || !tk.hasArgs {
				body = func() { a.installHow(k, name, t.Install) }
			}
			setupRow(k, name, setup.Missing, name, status, false, func() {
				if choose != nil {
					button(k, buttonGhost, locales.ActionChooseEllipsis(), nil).OnClick(choose)
				}
				if !tk.asked && tk.hasArgs {
					button(k, buttonPlain, locales.ActionInstallEllipsis(), nil).OnClick(func() {
						f.consent = name
						a.Sync()
					})
				}
			}, body)
		default:
			setupRow(k, name, setup.Checking, name, "", false, nil, nil)
		}
	})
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
	type guestRowKey struct {
		state     setup.State
		title     string
		id        string
		needsUpd  bool
		nativeBtn bool
		migrating bool
		phase     wrapperhost.Phase
		errText   string
		size      int64
	}
	ui.DynamicOn(func() guestRowKey {
		_ = a.sig.rev.Get()
		g := s.Guest
		title := locales.GuestTitle()
		if g.Installed.NativeLite() || s.Native {
			title = locales.GuestRuntimeTitle()
		}
		return guestRowKey{
			state:     g.State,
			title:     title,
			id:        g.Installed.ID,
			needsUpd:  g.NeedsUpdate(),
			nativeBtn: g.NativeAvailable(s.NativeHost()),
			migrating: g.Migrating,
			phase:     g.Progress.Phase,
			errText:   g.Err,
			size:      g.Size,
		}
	}, func(gk guestRowKey) {
		switch gk.state {
		case setup.Ready:
			if gk.needsUpd {
				setupRow(k, "guest", setup.Missing, gk.title, locales.GuestNeedsUpdate(gk.id), false, func() {
					button(k, buttonPlain, locales.ActionUpdate(), nil).OnClick(func() {
						s.UpdateGuest()
						a.Sync()
					})
				}, nil)
				return
			}
			var act func()
			if gk.nativeBtn {
				act = func() {
					button(k, buttonPlain, locales.ActionSwitchToNativeEllipsis(), nil).OnClick(func() {
						s.SwitchToNative()
						a.Sync()
					})
				}
			}
			setupRow(k, "guest", setup.Ready, gk.title, gk.id, true, act, nil)
		case setup.Working:
			status := locales.SetupDownloading()
			if gk.migrating {
				status = locales.SetupMigratingAccounts()
			} else {
				switch gk.phase {
				case wrapperhost.Verifying:
					status = locales.SetupCheckingSha256()
				case wrapperhost.Unpacking:
					status = locales.SetupUnpacking()
				}
			}
			setupRow(k, "guest", setup.Working, gk.title, status, false, func() {
				if !gk.migrating && gk.phase == wrapperhost.Downloading {
					button(k, buttonGhost, locales.ActionCancel(), nil).OnClick(func() {
						s.CancelGuest()
						a.Sync()
					})
				}
			}, func() {
				ui.ProgressBar(func() float64 {
					_ = a.sig.rev.Get()
					g := s.Guest
					if !g.Migrating && g.Progress.Phase == wrapperhost.Downloading && g.Size > 0 && g.Progress.Done > 0 {
						return float64(g.Progress.Done) / float64(g.Size)
					}
					return -1
				}).Style(style.Height(6))
				if !gk.migrating && gk.phase == wrapperhost.Downloading {
					ui.Row().Style(style.Align(style.Center)).Children(func() {
						monoFn(func() string {
							_ = a.sig.rev.Get()
							g := s.Guest
							return sizeOf(g.Progress.Done, g.Size)
						}, 12).Style(style.TextColor(k.Muted), style.Grow(1))
						ui.Show(func() bool {
							_ = a.sig.rev.Get()
							return s.Guest.Rate > 0
						}, func() {
							monoFn(func() string {
								_ = a.sig.rev.Get()
								return format.Rate(s.Guest.Rate)
							}, 12).Style(style.TextColor(k.Muted))
						})
					})
				}
			})
		case setup.Failed:
			setupRow(k, "guest", setup.Failed, gk.title, gk.errText, false, func() {
				button(k, buttonGhost, locales.ActionImportEllipsis(), nil).OnClick(func() {
					a.Act.ChooseFile(gk.title, func(p string) {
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
			setupRow(k, "guest", setup.Missing, gk.title, format.Bytes(gk.size), true, func() {
				button(k, buttonPlain, locales.ActionDownload(), nil).OnClick(func() {
					s.InstallGuest()
					a.Sync()
				})
			}, nil)
		default:
			setupRow(k, "guest", setup.Checking, gk.title, "", false, nil, nil)
		}
	})
}

// sizeOf is how much of a download is in, both in the larger unit.
func sizeOf(done, total int64) string {
	if total <= 0 {
		return format.Bytes(done)
	}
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

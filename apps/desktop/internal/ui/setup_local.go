package ui

import (
	"path/filepath"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/setup"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
)

// serverEvery is how often the setup screen reads the backend while it
// waits on it: the guest's boot moves faster than store.ServerEvery.
const serverEvery = 2 * time.Second

// setupLocal is this computer's checklist: the wrapper, here or on another
// machine, and what downloads need.
func (a *App) setupLocal(k *Tokens) {
	c := ui.Current()
	f := &a.su
	s := a.Setup
	if s == nil {
		return
	}
	f.ensureSignals()

	pollTick := ui.NewSignal(uint64(0))
	var cancelPoll func()
	ui.OnCleanup(func() {
		if cancelPoll != nil {
			cancelPoll()
		}
	})
	ui.Effect(func() {
		_ = a.sig.rev.Get()
		_ = pollTick.Get()
		if cancelPoll != nil {
			cancelPoll()
			cancelPoll = nil
		}
		if a.localApplied() {
			a.Store.WatchServerWithin(serverEvery)
			cancelPoll = c.After(serverEvery, func() {
				pollTick.Set(pollTick.Peek() + 1)
			})
		}
	})

	ui.WatchFunc(func() struct{} {
		_ = a.sig.rev.Get()
		return struct{}{}
	}, func(_, _ struct{}) {
		f.login.settle(a.Store.Login)
		f.login.syncSignals()
		if !f.elsewhere && a.restartsForReplacedGuest(a.localApplied()) {
			a.Setup.Guest.Replaced = false
			a.Act.Reconnect()
		}
	}, nil)

	card(k).Style(style.Padding(0), style.Gap(0)).Dividers(style.Rule{Width: 1, Color: k.Line}).Children(func() {
		setupSection(k, locales.SettingsWrapper(), func() {
			track, _ := segmented(k, "wrapper-place", f.placeSig, []string{locales.SidebarThisComputer(), locales.SettingsWrapperAnotherMachine()}, nil)
			track.OnChange(func() {
				place := f.placeSig.Peek()
				if place == 1 && !f.elsewhere {
					f.wrapperAuto = true
				}
				f.elsewhere = place == 1
				a.Sync()
			})
		})
		ui.Show(func() bool {
			_ = a.sig.rev.Get()
			return f.elsewhere
		}, func() {
			a.wrapperAddressRow(k)
		}, func() {
			ui.Dynamic(func() {
				_ = a.sig.rev.Get()
				if !s.Native {
					a.toolRow(k, "QEMU", s.QEMU, nil)
				}
				a.guestRow(k)
				a.wrapperRow(k, a.localApplied())
			})
		})
		a.accountRow(k)
		setupSection(k, locales.SetupDownloads(), nil)
		ui.Dynamic(func() {
			_ = a.sig.rev.Get()
			a.folderRow(k, a.localApplied())
		})
	})

	ui.Dynamic(func() {
		_ = a.sig.rev.Get()
		applied := a.localApplied()
		ready, total := a.setupLocalCounts(applied)
		setupFoot(k, ready, total, func() {
			switch {
			case !applied:
				var ok bool
				if f.elsewhere {
					ok = a.wrapperReached()
				} else {
					ok = s.QEMU.State == setup.Ready && s.Guest.State == setup.Ready
				}
				if !ok {
					button(k, buttonPlain, locales.SetupFinishLater(), nil).Style(style.Height(36), style.Padding(0, 18, 0, 18)).OnClick(func() {
						a.Go(ScreenHome)
					})
				}
				buttonOff(k, buttonPrimary, locales.ActionStart(), nil, !ok).Style(style.Height(36), style.Padding(0, 18, 0, 18)).OnClick(func() {
					a.startLocal()
				})
			case ready == total:
				button(k, buttonPrimary, locales.ActionOpenAMDL(), nil).Style(style.Height(36), style.Padding(0, 18, 0, 18)).OnClick(func() {
					a.Go(ScreenHome)
				})
			default:
				button(k, buttonPlain, locales.SetupFinishLater(), nil).Style(style.Height(36), style.Padding(0, 18, 0, 18)).OnClick(func() {
					a.Go(ScreenHome)
				})
			}
		})
	})
}

func (a *App) setupLocalCounts(applied bool) (ready, total int) {
	f := &a.su
	s := a.Setup
	count := func(st setup.State) {
		total++
		if st == setup.Ready {
			ready++
		}
	}
	if f.elsewhere {
		count(a.wrapperAddressState(applied))
	} else {
		if !s.Native {
			count(s.QEMU.State)
		}
		count(s.Guest.State)
		count(a.wrapperRowState(applied))
	}
	count(a.accountRowState(applied))
	return ready, total
}

// localApplied reports whether the settings already run downloads here with
// the wrapper the screen shows.
func (a *App) localApplied() bool {
	f := &a.su
	if a.Settings.Mode != mode.Standalone {
		return false
	}
	if !f.elsewhere {
		return !a.Settings.WrapperElsewhere
	}
	return a.Settings.WrapperAddress != "" && a.Settings.WrapperAddress == f.wrapperAddr
}

// restartsForReplacedGuest tells whether the backend is to start again
// for a guest that replaced one it could not run: once the settings are
// applied, while it does not start already, and while it runs no wrapper
// or one it does not manage. The page keeps its place meanwhile.
func (a *App) restartsForReplacedGuest(applied bool) bool {
	w := a.Store.Server.Wrapper
	return a.Setup.Guest.Replaced && applied && !a.Act.Starting() && (w == nil && a.Store.Server.WrapperErr != "" || w != nil && w.Managed == nil)
}

func (a *App) wrapperRowState(applied bool) setup.State {
	w := a.Store.Server.Wrapper
	g := a.Setup.Guest
	switch {
	case !applied:
		return setup.Unchecked
	case g.NeedsUpdate():
		return setup.Missing
	case a.Act.Starting():
		return setup.Working
	case a.Act.StartErr() != "":
		return setup.Failed
	case w == nil && a.Store.Server.WrapperErr != "":
		return setup.Missing
	case w == nil:
		return setup.Checking
	case w.Managed == nil && a.Act.Shared() != "":
		return setup.Failed
	case w.Managed == nil:
		return setup.Missing
	}
	m := w.Managed
	switch {
	case m.Mode == "serving" && w.Ready:
		return setup.Ready
	case m.Mode == "stopped":
		return setup.Missing
	case m.Mode == "failed":
		return setup.Failed
	}
	return setup.Working
}

// wrapperRow is the guest running under this computer's backend.
func (a *App) wrapperRow(k *Tokens, applied bool) setup.State {
	c := ui.Current()
	f := &a.su
	title := locales.SettingsWrapper()
	restart := func() {
		button(k, buttonPlain, locales.ActionRestart(), nil).OnClick(func() {
			a.Act.Reconnect()
			a.Sync()
		})
	}
	w := a.Store.Server.Wrapper
	g := a.Setup.Guest
	switch {
	case !applied:
		setupRow(k, "wrapper", setup.Unchecked, title, locales.SetupNotRunning(), false, nil, nil)
		return setup.Unchecked
	case g.NeedsUpdate():
		// Restarting runs nothing: the backend cannot run this guest or runtime.
		reason := locales.SetupGuestUpdateReason()
		if g.Installed.NativeLite() {
			reason = locales.SetupNativeUpdateReason()
		}
		setupRow(k, "wrapper", setup.Missing, title, locales.SetupNotRunningReason(reason), false, func() {
			button(k, buttonPlain, locales.ActionUpdate(), nil).OnClick(func() {
				a.Setup.UpdateGuest()
				a.Sync()
			})
		}, nil)
		return setup.Missing
	case a.Act.Starting():
		setupRow(k, "wrapper", setup.Working, title, locales.SetupStartingAMDL(), false, nil, nil)
		return setup.Working
	case a.Act.StartErr() != "":
		// The backend itself did not start, often for a reason that is not the
		// wrapper's (its database, its config), so the row names AMDL.
		setupRow(k, "wrapper", setup.Failed, "AMDL", a.Act.StartErr(), false, restart, nil)
		return setup.Failed
	case w == nil && a.Store.Server.WrapperErr != "":
		// No wrapper answers: a backend started before its guest was
		// installed runs none until it starts again.
		var act func()
		if g.State == setup.Ready && a.Setup.QEMU.State != setup.Missing {
			act = restart
		}
		setupRow(k, "wrapper", setup.Missing, title, locales.SetupNotRunning(), false, act, nil)
		return setup.Missing
	case w == nil:
		setupRow(k, "wrapper", setup.Checking, title, "", false, nil, nil)
		return setup.Checking
	case w.Managed == nil && a.Act.Shared() != "":
		setupRow(k, "wrapper", setup.Failed, title, locales.SetupNotRunByShared(a.Act.Shared()), false, nil, nil)
		return setup.Failed
	case w.Managed == nil:
		setupRow(k, "wrapper", setup.Missing, title, locales.SetupNotRunning(), false, restart, nil)
		return setup.Missing
	}
	m := w.Managed
	if m.Mode != f.bootMode {
		f.bootMode, f.bootSince = m.Mode, c.Now()
	}
	accel := strings.ToUpper(m.Accel)
	if m.AccelFallback {
		accel = locales.SetupAccelFallback(accel)
	}
	switch {
	case m.Mode == "serving" && w.Ready:
		setupRow(k, "wrapper", setup.Ready, title, locales.SetupServingAccel(accel), false, nil, nil)
		return setup.Ready
	case m.Mode == "stopped":
		setupRow(k, "wrapper", setup.Missing, title, locales.SetupStopped(), false, func() {
			// With no guest installed the wrapper stays stopped until the
			// guest row's download installs one.
			if a.Setup.Guest.State == setup.Ready {
				button(k, buttonPlain, locales.ActionStart(), nil).OnClick(func() {
					_ = a.Setup.StartGuest() // a failure shows as the row staying stopped
					a.Store.WatchServerWithin(0)
					a.Sync()
				})
			}
		}, nil)
		return setup.Missing
	case m.Mode == "failed":
		setupRow(k, "wrapper", setup.Failed, title, m.LastError, false, func() {
			button(k, buttonGhost, locales.SetupLog(), nil).OnClick(func() {
				a.Act.Reveal(a.Setup.GuestLog())
			})
		}, nil)
		return setup.Failed
	}
	if d := downloading(w); d != nil {
		frac := float64(d.DoneBytes) / float64(d.TotalBytes)
		setupRow(k, "wrapper", setup.Working, title, locales.SetupDownloadingWrapperLite(), false, nil, func() {
			ui.ProgressBar(frac).Style(style.Height(6))
			mono(sizeOf(d.DoneBytes, d.TotalBytes), 12).Style(style.TextColor(k.Muted))
		})
		return setup.Working
	}
	status := locales.SetupStartingAccel(accel)
	if m.Mode == "login" {
		status = locales.SetupSigningInAccel(accel)
	}
	_ = waitedTick.Get()
	elapsed := c.Now().Sub(f.bootSince)
	cancel := c.After(time.Second-elapsed%time.Second, func() {
		waitedTick.Set(waitedTick.Peek() + 1)
	})
	ui.OnCleanup(cancel)
	setupRow(k, "wrapper", setup.Working, title, status, false, func() {
		mono(clock(elapsed), 12).Style(style.TextColor(k.Muted))
	}, func() { ui.ProgressBar(-1).Style(style.Height(6)) })
	return setup.Working
}

func (a *App) wrapperAddressState(applied bool) setup.State {
	f := &a.su
	slow := a.waited(f.wrapperTesting, f.wrapperFrom)
	switch {
	case applied && a.Act.StartErr() != "":
		return setup.Failed
	case slow:
		return setup.Working
	case len(f.wrapperChecks) > 0 && f.wrapperChecks[0].OK:
		return setup.Ready
	case len(f.wrapperChecks) > 0:
		return setup.Failed
	default:
		return setup.Missing
	}
}

// wrapperAddressRow is a wrapper on another machine: its address and the
// last test of it. Its text input stays retained across test updates.
func (a *App) wrapperAddressRow(k *Tokens) {
	c := ui.Current()
	f := &a.su
	f.ensureSignals()

	ui.Watch(func() string {
		_ = a.sig.rev.Get()
		return f.wrapperAddr
	}, func(addr, _ string) {
		if f.wrapperAddrSig.Peek() != addr {
			f.wrapperAddrSig.Set(addr)
		}
	})

	runTest := func() {
		addr := f.wrapperAddrSig.Peek()
		f.wrapperAddr = addr
		if f.wrapperTesting || addr == "" {
			return
		}
		f.wrapperTesting, f.wrapperTested, f.wrapperFrom = true, addr, c.Now()
		a.Sync()
		a.Act.TestWrapper(addr, func(checks []mode.Check) {
			if f.wrapperTested == addr {
				f.wrapperTesting, f.wrapperChecks = false, checks
				a.Sync()
			}
		})
	}

	ui.Watch(func() bool {
		_ = a.sig.rev.Get()
		return f.wrapperAuto
	}, func(auto, _ bool) {
		if !auto {
			return
		}
		f.wrapperAuto = false
		if f.wrapperTested != f.wrapperAddr && !f.wrapperTesting && f.wrapperAddr != "" {
			runTest()
		}
	})

	ui.Column().Key("wrapper-address").Children(func() {
		ui.Dynamic(func() {
			_ = a.sig.rev.Get()
			applied := a.localApplied()
			slow := a.waited(f.wrapperTesting, f.wrapperFrom)
			st, status := setup.Missing, locales.SetupNotTested()
			var restart func()
			switch {
			case applied && a.Act.StartErr() != "":
				st, status = setup.Failed, a.Act.StartErr()
				restart = func() {
					button(k, buttonPlain, locales.ActionRestart(), nil).OnClick(func() {
						a.Act.Reconnect()
						a.Sync()
					})
				}
			case slow:
				st, status = setup.Working, locales.SetupTesting()
			case len(f.wrapperChecks) > 0 && f.wrapperChecks[0].OK:
				st, status = setup.Ready, locales.SetupReached()
				if n := f.wrapperChecks[len(f.wrapperChecks)-1].Note; n != "" {
					status += " · " + n
				}
			case len(f.wrapperChecks) > 0:
				st, status = setup.Failed, f.wrapperChecks[0].Text
			}
			attrs := []style.Attr{style.MinHeight(60), style.Padding(12, 16, 12, 16), style.Gap(12), style.Align(style.Center)}
			if st == setup.Unchecked {
				attrs = append(attrs, style.Opacity(0.45))
			}
			ui.Row().Style(attrs...).Children(func() {
				setupGlyph(k, st)
				ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(2)).Children(func() {
					ui.Text(locales.SettingsWrapper()).Style(style.FontSize(13.5), style.FontWeight(600), style.SingleLine(true))
					tAttrs := []style.Attr{style.FontSize(12), style.TextColor(k.Faint), style.LineHeight(1.4)}
					if st != setup.Failed {
						tAttrs = append(tAttrs, style.SingleLine(true), style.Ellipsis("…"), style.Height(statusLine))
					}
					ui.Text(status).Style(tAttrs...)
				})
				if restart != nil {
					restart()
				}
			})
		})
		ui.Column().Style(style.Padding(0, 16, 16, 48), style.Gap(10)).Children(func() {
			ui.Row().Style(style.Gap(8)).Children(func() {
				in := field(k, "setup-wrapper", f.wrapperAddrSig, "http://192.168.3.5:30020", true)
				in.OnChange(func() {
					f.wrapperAddr = f.wrapperAddrSig.Peek()
					f.wrapperChecks = nil
					a.Sync()
				}).OnSubmit(runTest)
				button(k, buttonPlain, locales.ActionTestConnection(), nil).Disabled(func() bool {
					_ = a.sig.rev.Get()
					return a.waited(f.wrapperTesting, f.wrapperFrom) || f.wrapperAddrSig.Get() == ""
				}).OnClick(runTest)
			})
		})
	})
}

// wrapperReached reports whether the last test reached the typed wrapper. A
// test running again leaves it as it was, as the row does, so Start does not
// grey for one that answers within a frame.
func (a *App) wrapperReached() bool {
	f := &a.su
	return len(f.wrapperChecks) > 0 && f.wrapperChecks[0].OK && f.wrapperTested == f.wrapperAddr
}

func (a *App) accountRowState(applied bool) setup.State {
	w := a.Store.Server.Wrapper
	l := &a.Store.Login
	if !applied || w == nil || !w.Ready {
		if f := &a.su; !applied && f.elsewhere && len(f.wrapperChecks) > 1 {
			if f.wrapperChecks[1].OK {
				return setup.Ready
			}
			return setup.Missing
		}
		return setup.Unchecked
	}
	if w.LoggedIn {
		return setup.Ready
	}
	if !w.LoginSupported {
		return setup.Missing
	}
	if l.LoginID != "" || a.waited(l.Busy, l.Since) {
		return setup.Working
	}
	return setup.Missing
}

type setupAccountKind int

const (
	setupAccountStatic setupAccountKind = iota
	setupAccountCreds
	setupAccountCode
)

// accountRow is the Apple ID the wrapper has signed in, and the sign-in
// itself, two-step code included, where the wrapper takes it over the API.
func (a *App) accountRow(k *Tokens) {
	title := locales.AccountAppleID()
	l := &a.Store.Login
	ui.DynamicOn(func() setupAccountKind {
		_ = a.sig.rev.Get()
		applied := a.localApplied()
		w := a.Store.Server.Wrapper
		if !applied || w == nil || !w.Ready || w.LoggedIn || !w.LoginSupported {
			return setupAccountStatic
		}
		if l.LoginID != "" {
			return setupAccountCode
		}
		return setupAccountCreds
	}, func(kind setupAccountKind) {
		if kind == setupAccountStatic {
			ui.Dynamic(func() {
				_ = a.sig.rev.Get()
				applied := a.localApplied()
				w := a.Store.Server.Wrapper
				if !applied || w == nil || !w.Ready {
					if f := &a.su; !applied && f.elsewhere && len(f.wrapperChecks) > 1 {
						ch := f.wrapperChecks[1]
						st := setup.Missing
						if ch.OK {
							st = setup.Ready
						}
						setupRow(k, "account", st, title, ch.Text, false, nil, nil)
						return
					}
					setupRow(k, "account", setup.Unchecked, title, locales.SetupNotSignedIn(), false, nil, nil)
					return
				}
				if w.LoggedIn {
					setupRow(k, "account", setup.Ready, title, setup.AccountText(a.Store.Server.Accounts, w.Regions), false, nil, nil)
					return
				}
				setupRow(k, "account", setup.Missing, title, locales.SetupSignInOnWrapperMachine(), false, nil, nil)
			})
			return
		}
		// Retained sign-in form: header updates dynamically while inputs stay mounted.
		ui.Column().Key("account").Children(func() {
			ui.Dynamic(func() {
				_ = a.sig.rev.Get()
				st, status := setup.Missing, locales.SetupNotSignedIn()
				switch {
				case l.LoginID != "":
					st, status = setup.Working, locales.SetupCodeSent()
				case a.waited(l.Busy, l.Since):
					st, status = setup.Working, locales.SetupSigningIn()
				}
				ui.Row().Style(style.MinHeight(60), style.Padding(12, 16, 12, 16), style.Gap(12), style.Align(style.Center)).Children(func() {
					setupGlyph(k, st)
					ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(2)).Children(func() {
						ui.Text(title).Style(style.FontSize(13.5), style.FontWeight(600), style.SingleLine(true))
						ui.Text(status).Style(style.FontSize(12), style.TextColor(k.Faint), style.LineHeight(1.4), style.SingleLine(true), style.Ellipsis("…"), style.Height(statusLine))
					})
				})
			})
			ui.Column().Style(style.Padding(0, 16, 16, 48), style.Gap(10)).Children(func() {
				if kind == setupAccountCode {
					a.setupCode(k)
				} else {
					a.setupCredentials(k)
				}
				ui.Show(func() bool {
					_ = a.sig.rev.Get()
					return l.Err != ""
				}, func() {
					ui.Text(func() string {
						_ = a.sig.rev.Get()
						return loginError(l.Code, l.Err)
					}).Style(style.FontSize(12), style.TextColor(k.Bad), style.LineHeight(1.45))
				})
			})
		})
	})
}

func (a *App) setupCredentials(k *Tokens) {
	f := &a.su.login
	l := &a.Store.Login
	f.ensureSignals()
	waitFn := func() bool {
		_ = a.sig.rev.Get()
		return a.waited(l.Busy, l.Since)
	}
	submit := func() {
		u, p := f.userSig.Peek(), f.passSig.Peek()
		f.user, f.pass = u, p
		if u == "" || p == "" || l.Busy {
			return
		}
		a.Store.StartLogin(u, p)
		f.sent = true
		a.Sync()
	}
	ui.Row().Style(style.Gap(8)).Children(func() {
		user := field(k, "setup-apple-id", f.userSig, locales.AccountAppleID(), false)
		user.OnChange(func() {
			f.user = f.userSig.Peek()
			a.Sync()
		}).OnSubmit(submit)
		user.Disabled(waitFn)
		box, pass := fieldBox(k, "setup-password", f.passSig, locales.AccountPassword(), false)
		pass.Password(true).OnChange(func() {
			f.pass = f.passSig.Peek()
			a.Sync()
		}).OnSubmit(submit)
		pass.Disabled(waitFn)
		box.Style(style.Grow(1))
		// As on the Account page: Cancel shows once the login is slow, before
		// the button, which stays put, and stops the login on its way.
		ui.Show(waitFn, func() {
			button(k, buttonGhost, locales.ActionCancel(), nil).Style(style.Height(32)).OnClick(func() {
				a.Store.CancelLogin()
				a.Sync()
			})
		})
		ui.DynamicOn(waitFn, func(wait bool) {
			text := locales.ActionLogIn()
			if wait {
				text = locales.ActionLoggingIn()
			}
			buttonRoom(k, buttonPrimary, text, locales.ActionLoggingIn(), nil, false).Disabled(func() bool {
				return f.userSig.Get() == "" || f.passSig.Get() == "" || waitFn()
			}).Style(style.Height(32)).OnClick(submit)
		})
	})
}

func (a *App) setupCode(k *Tokens) {
	f := &a.su.login
	l := &a.Store.Login
	f.ensureSignals()
	waitFn := func() bool {
		_ = a.sig.rev.Get()
		return a.waited(l.Busy, l.Since)
	}
	submit := func() {
		code := f.codeSig.Peek()
		f.code = code
		if !sixDigits(code) || l.Busy {
			return
		}
		a.Store.SubmitCode(code)
		f.sent = true
		a.Sync()
	}
	ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
		box, in := fieldBox(k, "setup-code", f.codeSig, locales.AccountSixDigitCode(), true)
		box.Style(style.Grow(0), style.Width(160))
		in.OnChange(func() {
			f.code = f.codeSig.Peek()
			a.Sync()
		}).OnSubmit(submit)
		in.Disabled(waitFn)
		ui.DynamicOn(waitFn, func(wait bool) {
			text := locales.ActionVerify()
			if wait {
				text = locales.ActionVerifying()
			}
			buttonRoom(k, buttonPrimary, text, locales.ActionVerifying(), nil, false).Disabled(func() bool {
				return !sixDigits(f.codeSig.Get()) || waitFn()
			}).Style(style.Height(32)).OnClick(submit)
			again := locales.ActionStartOver()
			if wait {
				again = locales.ActionCancel()
			}
			buttonRoom(k, buttonGhost, again, locales.ActionStartOver(), nil, false).Style(style.Height(32)).OnClick(func() {
				a.Store.CancelLogin()
				f.code = ""
				f.codeSig.Set("")
				a.Sync()
			})
		})
	})
}

// folderRow is where downloads go and the room left there, as the running
// backend reports it.
func (a *App) folderRow(k *Tokens, applied bool) {
	title := locales.SetupFolder()
	var st client.Storage
	if sys := a.Store.Server.System; applied && sys != nil {
		for _, s := range sys.Storage {
			if s.Name == "downloads_dir" {
				st = s
			}
		}
	}
	if st.Path == "" {
		setupRow(k, "folder", setup.Unchecked, title, filepath.Join(a.Dirs.Music, "AMDL"), true, nil, nil)
		return
	}
	line := setup.FolderLine(st)
	setupRow(k, "folder", line.State, title, line.Text, false, func() {
		button(k, buttonGhost, locales.ActionChangeEllipsis(), nil).OnClick(func() {
			a.Act.ChooseFolder(st.Path, func(dir string) {
				a.Store.SetConfig("download.downloads_dir", dir)
				a.Sync()
			})
		})
	}, nil)
}

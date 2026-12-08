package ui

import (
	"path/filepath"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/setup"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
)

// serverEvery is how often the setup screen refreshes while waiting on local startup.
const serverEvery = 2 * time.Second

// setupLocal is this computer's native checklist: Apple ID sign-in and
// downloads folder. Zero wrapper, QEMU, or guest runtime setup is needed.
func (a *App) setupLocal(k *Tokens) {
	c := ui.Current()
	f := &a.su
	f.ensureSignals()

	hidden := c.WindowHidden()
	appliedMemo := ui.NewMemo(func() bool {
		_ = a.sig.rev.Get()
		return a.localApplied()
	})
	pollTick := ui.NewSignal(uint64(0))
	var cancelPoll func()
	ui.OnCleanup(func() {
		if cancelPoll != nil {
			cancelPoll()
		}
	})
	ui.Watch(func() bool {
		_ = a.sig.rev.Get()
		return appliedMemo.Peek() && a.Store.Server.Stale()
	}, func(stale, prev bool) {
		if stale && !prev && !hidden.Peek() {
			a.Store.WatchServerWithin(serverEvery)
			pollTick.Set(pollTick.Peek() + 1)
		}
	})
	ui.Effect(func() {
		applied := appliedMemo.Get()
		_ = pollTick.Get()
		if cancelPoll != nil {
			cancelPoll()
			cancelPoll = nil
		}
		if applied && !hidden.Get() {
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
	}, nil)

	card(k).Style(style.Padding(0), style.Gap(0)).Dividers(style.Rule{Width: 1, Color: k.Line}).Children(func() {
		setupSection(k, locales.SettingsNavAccount(), nil)
		a.accountRow(k)
		setupSection(k, locales.SetupDownloads(), nil)
		a.folderRow(k, a.localApplied)
	})

	type setupFootKey struct {
		applied bool
		ready   int
		total   int
	}
	ui.DynamicOn(func() setupFootKey {
		_ = a.sig.rev.Get()
		applied := a.localApplied()
		ready, total := a.setupLocalCounts(applied)
		return setupFootKey{applied: applied, ready: ready, total: total}
	}, func(fk setupFootKey) {
		setupFoot(k, fk.ready, fk.total, func() {
			switch {
			case !fk.applied:
				button(k, buttonPrimary, locales.ActionStart(), nil).Style(style.Height(36), style.Padding(0, 18, 0, 18)).OnClick(func() {
					a.startLocal()
				})
			case fk.ready == fk.total:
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
	total = 1
	if a.accountRowState(applied) == setup.Ready {
		ready = 1
	}
	return ready, total
}

func (a *App) localApplied() bool {
	return a.Settings.Mode == mode.Standalone
}

func (a *App) startLocal() {
	next := a.Settings
	next.Mode = mode.Standalone
	a.Act.ApplySettings(next)
	a.Sync()
}

func (a *App) accountRowState(applied bool) setup.State {
	w := a.Store.Server.Wrapper
	l := &a.Store.Login
	switch {
	case !applied:
		return setup.Unchecked
	case a.Act.Starting():
		return setup.Working
	case a.Act.StartErr() != "":
		return setup.Failed
	case w == nil || !w.Ready:
		return setup.Checking
	case w.LoggedIn:
		return setup.Ready
	case l.LoginID != "":
		return setup.Working
	case a.waited(l.Busy, l.Since):
		return setup.Working
	}
	return setup.Missing
}

type setupAccountKind int

const (
	setupAccountUnchecked setupAccountKind = iota
	setupAccountStarting
	setupAccountStartErr
	setupAccountChecking
	setupAccountReady
	setupAccountCode
	setupAccountCredentials
)

func (a *App) setupAccountMode() setupAccountKind {
	applied := a.Settings.Mode == mode.Standalone
	w := a.Store.Server.Wrapper
	l := &a.Store.Login
	switch {
	case !applied:
		return setupAccountUnchecked
	case a.Act.Starting():
		return setupAccountStarting
	case a.Act.StartErr() != "":
		return setupAccountStartErr
	case w == nil || !w.Ready:
		return setupAccountChecking
	case w.LoggedIn:
		return setupAccountReady
	case l.LoginID != "":
		return setupAccountCode
	default:
		return setupAccountCredentials
	}
}

// accountRow is the native Apple ID sign-in row, two-step code included.
func (a *App) accountRow(k *Tokens) {
	title := locales.AccountAppleID()
	ui.DynamicOn(func() setupAccountKind {
		_ = a.sig.rev.Get()
		return a.setupAccountMode()
	}, func(kind setupAccountKind) {
		switch kind {
		case setupAccountUnchecked:
			setupRow(k, "account", setup.Unchecked, title, locales.SetupNotSignedIn(), false, nil, nil)
		case setupAccountStarting:
			setupRow(k, "account", setup.Working, title, locales.SetupStartingAMDL(), false, nil, nil)
		case setupAccountStartErr:
			ui.Dynamic(func() {
				_ = a.sig.rev.Get()
				setupRow(k, "account", setup.Failed, "AMDL", a.Act.StartErr(), false, func() {
					button(k, buttonPlain, locales.ActionRestart(), nil).OnClick(func() {
						a.Act.Reconnect()
						a.Sync()
					})
				}, nil)
			})
		case setupAccountChecking:
			setupRow(k, "account", setup.Checking, title, "", false, nil, nil)
		case setupAccountReady:
			ui.Dynamic(func() {
				_ = a.sig.rev.Get()
				var regions []string
				if w := a.Store.Server.Wrapper; w != nil {
					regions = w.Regions
				}
				setupRow(k, "account", setup.Ready, title, setup.AccountText(a.Store.Server.Accounts, regions), false, nil, nil)
			})
		case setupAccountCode, setupAccountCredentials:
			statusKindFn := func() setup.State {
				_ = a.sig.rev.Get()
				return a.accountRowState(a.localApplied())
			}
			statusTextFn := func() string {
				_ = a.sig.rev.Get()
				l := &a.Store.Login
				switch {
				case l.LoginID != "":
					return locales.SetupCodeSent()
				case a.waited(l.Busy, l.Since):
					return locales.SetupSigningIn()
				default:
					return locales.SetupNotSignedIn()
				}
			}
			ui.Column().Key("account").Style(style.Padding(12, padCard), style.Gap(10)).Children(func() {
				ui.Row().Style(style.Gap(12), style.Align(style.Center)).Children(func() {
					ui.Dynamic(func() {
						setupGlyph(k, statusKindFn())
					})
					ui.Column().Style(style.Grow(1), style.Shrink(1), style.Gap(2)).Children(func() {
						ui.Text(title).Style(style.FontSize(13.5), style.FontWeight(600))
						ui.Row().Style(style.Height(statusLine), style.Align(style.Center)).Children(func() {
							ui.Text(statusTextFn).Style(style.FontSize(12), style.TextColor(k.Muted), style.SingleLine(true), style.Ellipsis("…"))
						})
					})
				})
				ui.Column().Style(style.PaddingStart(30), style.Gap(8)).Children(func() {
					if kind == setupAccountCode {
						a.setupCode(k)
					} else {
						a.setupCredentials(k)
					}
					ui.Show(func() bool {
						_ = a.sig.rev.Get()
						return a.Store.Login.Err != ""
					}, func() {
						ui.Text(func() string {
							_ = a.sig.rev.Get()
							return a.Store.Login.Err
						}).Style(style.FontSize(12), style.TextColor(k.Bad))
					})
				})
			})
		}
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
func (a *App) folderRow(k *Tokens, appliedFn func() bool) {
	title := locales.SetupFolder()
	type folderRowKey struct {
		path  string
		state setup.State
		text  string
	}
	ui.DynamicOn(func() folderRowKey {
		_ = a.sig.rev.Get()
		var st client.Storage
		if sys := a.Store.Server.System; appliedFn() && sys != nil {
			for _, s := range sys.Storage {
				if s.Name == "downloads_dir" {
					st = s
				}
			}
		}
		if st.Path == "" {
			return folderRowKey{state: setup.Unchecked, text: filepath.Join(a.Dirs.Music, "AMDL")}
		}
		line := setup.FolderLine(st)
		return folderRowKey{path: st.Path, state: line.State, text: line.Text}
	}, func(fk folderRowKey) {
		if fk.path == "" {
			setupRow(k, "folder", setup.Unchecked, title, fk.text, true, nil, nil)
			return
		}
		setupRow(k, "folder", fk.state, title, fk.text, false, func() {
			button(k, buttonGhost, locales.ActionChangeEllipsis(), nil).OnClick(func() {
				a.Act.ChooseFolder(fk.path, func(dir string) {
					a.Store.SetConfig("download.downloads_dir", dir)
					a.Sync()
				})
			})
		}, nil)
	})
}

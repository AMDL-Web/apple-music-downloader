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

// setupLocal is the primary native welcome & setup experience on this computer:
// centered hero, direct Apple ID sign-in or connected summary, downloads folder,
// and a prominent primary action button.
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

	ui.DynamicOn(func() setupAccountKind {
		_ = a.sig.rev.Get()
		return a.setupAccountMode()
	}, func(kind setupAccountKind) {
		title, sub := locales.SetupWelcomeTitle(), locales.SetupWelcomeSubtitle()
		switch kind {
		case setupAccountReady:
			title, sub = locales.SetupReadyTitle(), locales.SetupReadySubtitle()
		case setupAccountCredentials, setupAccountCode, setupAccountStarting, setupAccountChecking, setupAccountStartErr:
			title, sub = locales.SetupSignInTitle(), locales.SetupSignInSubtitle()
		}
		a.setupHero(k, false, title, sub)

		switch kind {
		case setupAccountCredentials, setupAccountCode:
			a.setupSignInCard(k, kind)
			a.setupFolderCard(k, a.localApplied)
			ui.Row().Style(style.Width(style.Fill), style.Justify(style.Center), style.Margin(-4, 0, -8, 0)).Children(func() {
				button(k, buttonGhost, locales.SetupFinishLater(), nil).Style(style.Height(30)).OnClick(func() {
					a.Go(ScreenHome)
				})
			})
		default:
			card(k).Style(
				style.Padding(0), style.Gap(0), style.Radius(20),
				style.BorderWidth(1), style.BorderColor(k.Line),
			).Dividers(style.Rule{Width: 1, Color: k.Line}).Children(func() {
				a.accountSummaryRow(k, kind)
				a.folderRow(k, a.localApplied)
			})
			a.setupLocalCTA(k, kind)
		}
	})
}

func (a *App) setupLocalCTA(k *Tokens, kind setupAccountKind) {
	switch kind {
	case setupAccountUnchecked:
		button(k, buttonPrimary, locales.ActionStart(), nil).Style(
			style.Width(style.Fill), style.Height(42), style.Radius(12),
		).OnClick(func() {
			a.startLocal()
		})
	case setupAccountReady:
		button(k, buttonPrimary, locales.ActionOpenAMDL(), nil).Style(
			style.Width(style.Fill), style.Height(42), style.Radius(12),
		).OnClick(func() {
			a.Go(ScreenHome)
		})
	default:
		button(k, buttonPlain, locales.SetupFinishLater(), nil).Style(
			style.Width(style.Fill), style.Height(40), style.Radius(12),
		).OnClick(func() {
			a.Go(ScreenHome)
		})
	}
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

func (a *App) accountSummaryRow(k *Tokens, kind setupAccountKind) {
	title := locales.AccountAppleID()
	switch kind {
	case setupAccountUnchecked:
		setupInfoRow(k, "account", icPerson, k.AccentSoft, k.Accent, title, locales.SetupStartAccountHint(), false, nil)
	case setupAccountStarting:
		setupInfoRow(k, "account", icPerson, k.Wash, k.Muted, title, locales.SetupStartingAMDL(), false, func() {
			ui.Spinner().Style(style.FontSize(16), style.TextColor(k.Accent))
		})
	case setupAccountChecking:
		setupInfoRow(k, "account", icPerson, k.Wash, k.Muted, title, locales.SetupStartingAMDL(), false, func() {
			ui.Spinner().Style(style.FontSize(16), style.TextColor(k.Accent))
		})
	case setupAccountStartErr:
		ui.Dynamic(func() {
			_ = a.sig.rev.Get()
			setupInfoRow(k, "account", icWarn, k.BadSoft, k.Bad, "AMDL", a.Act.StartErr(), false, func() {
				button(k, buttonPlain, locales.ActionRestart(), nil).Style(style.Height(30)).OnClick(func() {
					a.Act.Reconnect()
					a.Sync()
				})
			})
		})
	case setupAccountReady:
		ui.Dynamic(func() {
			_ = a.sig.rev.Get()
			var regions []string
			if w := a.Store.Server.Wrapper; w != nil {
				regions = w.Regions
			}
			setupInfoRow(k, "account", icPerson, k.OKSoft, k.OK, title, setup.AccountText(a.Store.Server.Accounts, regions), false, func() {
				pill(k, pillOK, icCheck, locales.StatusSignedIn())
			})
		})
	}
}

func (a *App) setupSignInCard(k *Tokens, kind setupAccountKind) {
	card(k).Key("account").Style(
		style.Padding(20), style.Gap(12), style.Radius(20),
		style.BorderWidth(1), style.BorderColor(k.Line),
	).Children(func() {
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
				return loginError(a.Store.Login.Code, a.Store.Login.Err)
			}).Style(style.FontSize(12), style.TextColor(k.Bad), style.LineHeight(1.45))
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
	ui.Column().Style(style.Gap(10)).Children(func() {
		userBox, user := fieldBox(k, "setup-apple-id", f.userSig, locales.AccountAppleID(), false)
		userBox.Style(style.Height(38), style.Width(style.Fill))
		user.OnChange(func() {
			f.user = f.userSig.Peek()
			a.Sync()
		}).OnSubmit(submit)
		user.Disabled(waitFn)

		box, pass := fieldBox(k, "setup-password", f.passSig, locales.AccountPassword(), false)
		box.Style(style.Height(38), style.Width(style.Fill))
		pass.Password(true).OnChange(func() {
			f.pass = f.passSig.Peek()
			a.Sync()
		}).OnSubmit(submit)
		pass.Disabled(waitFn)

		ui.Row().Style(style.Gap(8), style.Padding(4, 0, 0, 0)).Children(func() {
			ui.DynamicOn(waitFn, func(wait bool) {
				text := locales.ActionLogIn()
				if wait {
					text = locales.ActionLoggingIn()
				}
				button(k, buttonPrimary, text, nil).Disabled(func() bool {
					return f.userSig.Get() == "" || f.passSig.Get() == "" || waitFn()
				}).Style(style.Grow(1), style.Height(40), style.Radius(10)).OnClick(submit)
			})
			ui.Show(waitFn, func() {
				button(k, buttonPlain, locales.ActionCancel(), nil).Style(style.Height(40), style.Radius(10)).OnClick(func() {
					a.Store.CancelLogin()
					a.Sync()
				})
			})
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
	ui.Column().Style(style.Gap(10)).Children(func() {
		ui.Text(locales.AccountCodePrompt()).Style(style.FontSize(13), style.FontWeight(600))
		box, in := fieldBox(k, "setup-code", f.codeSig, locales.AccountSixDigitCode(), true)
		box.Style(style.Height(40), style.Width(style.Fill))
		in.OnChange(func() {
			f.code = f.codeSig.Peek()
			a.Sync()
		}).OnSubmit(submit)
		in.Disabled(waitFn)

		ui.Row().Style(style.Gap(8), style.Padding(4, 0, 0, 0)).Children(func() {
			ui.DynamicOn(waitFn, func(wait bool) {
				text := locales.ActionVerify()
				if wait {
					text = locales.ActionVerifying()
				}
				button(k, buttonPrimary, text, nil).Disabled(func() bool {
					return !sixDigits(f.codeSig.Get()) || waitFn()
				}).Style(style.Grow(1), style.Height(40), style.Radius(10)).OnClick(submit)
				again := locales.ActionStartOver()
				if wait {
					again = locales.ActionCancel()
				}
				button(k, buttonPlain, again, nil).Style(style.Height(40), style.Radius(10)).OnClick(func() {
					a.Store.CancelLogin()
					f.code = ""
					f.codeSig.Set("")
					a.Sync()
				})
			})
		})
	})
}

func (a *App) setupFolderCard(k *Tokens, appliedFn func() bool) {
	card(k).Style(
		style.Padding(0), style.Gap(0), style.Radius(16),
		style.BorderWidth(1), style.BorderColor(k.Line),
	).Children(func() {
		a.folderRow(k, appliedFn)
	})
}

// folderRow is where downloads go and the room left there, as the running
// backend reports it.
func (a *App) folderRow(k *Tokens, appliedFn func() bool) {
	title := locales.SetupDownloads()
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
			setupInfoRow(k, "folder", icDisk, k.Wash, k.Muted, title, fk.text, true, nil)
			return
		}
		wellBg, icColor := k.Wash, k.Muted
		if fk.state == setup.Failed {
			wellBg, icColor = k.BadSoft, k.Bad
		}
		setupInfoRow(k, "folder", icDisk, wellBg, icColor, title, fk.text, false, func() {
			button(k, buttonGhost, locales.ActionChangeEllipsis(), nil).Style(style.Height(30)).OnClick(func() {
				a.Act.ChooseFolder(fk.path, func(dir string) {
					a.Store.SetConfig("download.downloads_dir", dir)
					a.Sync()
				})
			})
		})
	})
}

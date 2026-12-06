package ui

import (
	"path/filepath"
	"time"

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
func (a *App) setupLocal(c *ui.Context, k *Tokens) {
	applied := a.Settings.Mode == mode.Standalone
	if applied {
		a.Store.WatchServerWithin(serverEvery)
		c.After(serverEvery)
	}
	var ready, total int
	count := func(st setup.State) {
		total++
		if st == setup.Ready {
			ready++
		}
	}
	card(c, k).Padding(0).Gap(0).Dividers(1, k.Line).Children(func() {
		setupSection(c, k, locales.SettingsNavAccount(), nil)
		count(a.accountRow(c, k, applied))
		setupSection(c, k, locales.SetupDownloads(), nil)
		a.folderRow(c, k, applied)
	})
	setupFoot(c, k, ready, total, func() {
		switch {
		case !applied:
			if button(c, k, buttonPrimary, locales.ActionStart(), nil).Height(36).PaddingX(18).Clicked() {
				a.startLocal()
			}
		case ready == total:
			if button(c, k, buttonPrimary, locales.ActionOpenAMDL(), nil).Height(36).PaddingX(18).Clicked() {
				a.Go(ScreenHome)
			}
		default:
			if button(c, k, buttonPlain, locales.SetupFinishLater(), nil).Height(36).PaddingX(18).Clicked() {
				a.Go(ScreenHome)
			}
		}
	})
}

func (a *App) startLocal() {
	next := a.Settings
	next.Mode = mode.Standalone
	a.Act.ApplySettings(next)
}

// accountRow is the native Apple ID sign-in row, two-step code included.
func (a *App) accountRow(c *ui.Context, k *Tokens, applied bool) setup.State {
	title := locales.AccountAppleID()
	w := a.Store.Server.Wrapper
	l := &a.Store.Login
	switch {
	case !applied:
		setupRow(c, k, "account", setup.Unchecked, title, locales.SetupNotSignedIn(), false, nil, nil)
		return setup.Unchecked
	case a.Act.Starting():
		setupRow(c, k, "account", setup.Working, title, locales.SetupStartingAMDL(), false, nil, nil)
		return setup.Working
	case a.Act.StartErr() != "":
		setupRow(c, k, "account", setup.Failed, "AMDL", a.Act.StartErr(), false, func() {
			if button(c, k, buttonPlain, locales.ActionRestart(), nil).Clicked() {
				a.Act.Reconnect()
			}
		}, nil)
		return setup.Failed
	case w == nil || !w.Ready:
		setupRow(c, k, "account", setup.Checking, title, "", false, nil, nil)
		return setup.Checking
	case w.LoggedIn:
		setupRow(c, k, "account", setup.Ready, title, setup.AccountText(a.Store.Server.Accounts, w.Regions), false, nil, nil)
		return setup.Ready
	}
	st, status := setup.Missing, locales.SetupNotSignedIn()
	switch {
	case l.LoginID != "":
		st, status = setup.Working, locales.SetupCodeSent()
	case waited(c, l.Busy, l.Since):
		st, status = setup.Working, locales.SetupSigningIn()
	}
	setupRow(c, k, "account", st, title, status, false, nil, func() {
		if l.LoginID != "" {
			a.setupCode(c, k)
		} else {
			a.setupCredentials(c, k)
		}
		if l.Err != "" {
			ui.Text(c, loginError(l.Code, l.Err)).FontSize(12).TextColor(k.Bad).LineHeight(1.45)
		}
	})
	return st
}

func (a *App) setupCredentials(c *ui.Context, k *Tokens) {
	f := &a.su.login
	l := &a.Store.Login
	wait := waited(c, l.Busy, l.Since)
	ui.Row(c).Gap(8).Children(func() {
		user := field(c, k, "setup-apple-id", &f.user, locales.AccountAppleID(), false).Disabled(wait)
		box, pass := fieldBox(c, k, "setup-password", &f.pass, locales.AccountPassword(), false)
		pass.Password().Disabled(wait)
		box.Grow(1)
		filled := f.user != "" && f.pass != ""
		if wait && button(c, k, buttonGhost, locales.ActionCancel(), nil).Height(32).Clicked() {
			a.Store.CancelLogin()
		}
		text := locales.ActionLogIn()
		if wait {
			text = locales.ActionLoggingIn()
		}
		if (buttonRoom(c, k, buttonPrimary, text, locales.ActionLoggingIn(), nil, !filled || wait).Height(32).Clicked() || pass.Submitted() || user.Submitted()) && filled && !l.Busy {
			a.Store.StartLogin(f.user, f.pass)
			f.sent = true
		}
	})
}

func (a *App) setupCode(c *ui.Context, k *Tokens) {
	f := &a.su.login
	l := &a.Store.Login
	wait := waited(c, l.Busy, l.Since)
	ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
		box, in := fieldBox(c, k, "setup-code", &f.code, locales.AccountSixDigitCode(), true)
		box.Grow(0).Width(160)
		in.Disabled(wait)
		text := locales.ActionVerify()
		if wait {
			text = locales.ActionVerifying()
		}
		ready := sixDigits(f.code)
		if (buttonRoom(c, k, buttonPrimary, text, locales.ActionVerifying(), nil, !ready || wait).Height(32).Clicked() || in.Submitted()) && ready && !l.Busy {
			a.Store.SubmitCode(f.code)
			f.sent = true
		}
		again := locales.ActionStartOver()
		if wait {
			again = locales.ActionCancel()
		}
		if buttonRoom(c, k, buttonGhost, again, locales.ActionStartOver(), nil, false).Height(32).Clicked() {
			a.Store.CancelLogin()
			f.code = ""
		}
	})
}

// folderRow is where downloads go and the room left there, as the running
// backend reports it.
func (a *App) folderRow(c *ui.Context, k *Tokens, applied bool) {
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
		setupRow(c, k, "folder", setup.Unchecked, title, filepath.Join(a.Dirs.Music, "AMDL"), true, nil, nil)
		return
	}
	line := setup.FolderLine(st)
	setupRow(c, k, "folder", line.State, title, line.Text, false, func() {
		if button(c, k, buttonGhost, locales.ActionChangeEllipsis(), nil).Clicked() {
			a.Act.ChooseFolder(st.Path, func(dir string) { a.Store.SetConfig("download.downloads_dir", dir) })
		}
	}, nil)
}

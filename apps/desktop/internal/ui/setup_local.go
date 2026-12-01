package ui

import (
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/setup"
	"amdl/internal/client"
	"amdl/internal/domain"
)

// serverEvery is how often the setup screen reads the backend while it
// waits on it: the guest's boot moves faster than store.ServerEvery.
const serverEvery = 2 * time.Second

// setupLocal is this computer's checklist: the wrapper, here or on another
// machine, and what downloads need.
func (a *App) setupLocal(c *ui.Context, k *Tokens) {
	f := &a.su
	s := a.Setup
	if s == nil {
		return
	}
	applied := a.localApplied()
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
		setupSection(c, k, "Wrapper", func() {
			place := 0
			if f.elsewhere {
				place = 1
			}
			segmented(c, k, "wrapper-place", &place, []string{"This computer", "Another machine"}, nil)
			if place == 1 && !f.elsewhere {
				f.wrapperAuto = true
			}
			f.elsewhere = place == 1
		})
		if f.elsewhere {
			count(a.wrapperAddressRow(c, k, applied))
		} else {
			if !s.Native {
				count(s.QEMU.State)
				a.toolRow(c, k, "QEMU", s.QEMU, nil)
			}
			count(s.Guest.State)
			a.guestRow(c, k)
			count(a.wrapperRow(c, k, applied))
		}
		count(a.accountRow(c, k, applied))
		setupSection(c, k, "Downloads", nil)
		count(a.ffmpegRow(c, k, applied))
		a.folderRow(c, k, applied)
	})
	setupFoot(c, k, ready, total, func() {
		switch {
		case !applied:
			ok := s.FFmpeg.State == setup.Ready
			if f.elsewhere {
				ok = ok && a.wrapperReached()
			} else {
				ok = ok && s.QEMU.State == setup.Ready && s.Guest.State == setup.Ready
			}
			if !ok && button(c, k, buttonPlain, "Finish later", nil).Height(36).PaddingX(18).Clicked() {
				a.Go(ScreenHome)
			}
			if buttonOff(c, k, buttonPrimary, "Start", nil, !ok).Height(36).PaddingX(18).Clicked() {
				a.startLocal()
			}
		case ready == total:
			if button(c, k, buttonPrimary, "Open AMDL", nil).Height(36).PaddingX(18).Clicked() {
				a.Go(ScreenHome)
			}
		default:
			if button(c, k, buttonPlain, "Finish later", nil).Height(36).PaddingX(18).Clicked() {
				a.Go(ScreenHome)
			}
		}
	})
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

// guestUpdateReason is why the wrapper does not run while its guest needs
// an update.
const guestUpdateReason = "the guest needs an update; its account disk is kept, sign in again after"

// restartsForReplacedGuest tells whether the backend is to start again
// for a guest that replaced one it could not run: once the settings are
// applied, while it does not start already, and while it runs no wrapper
// or one it does not manage. The page keeps its place meanwhile.
func (a *App) restartsForReplacedGuest(applied bool) bool {
	w := a.Store.Server.Wrapper
	return a.Setup.Guest.Replaced && applied && !a.Act.Starting() && (w == nil && a.Store.Server.WrapperErr != "" || w != nil && w.Managed == nil)
}

// wrapperRow is the guest running under this computer's backend.
func (a *App) wrapperRow(c *ui.Context, k *Tokens, applied bool) setup.State {
	f := &a.su
	const title = "Wrapper"
	restart := func() {
		if button(c, k, buttonPlain, "Restart", nil).Clicked() {
			a.Act.Reconnect()
		}
	}
	w := a.Store.Server.Wrapper
	g := a.Setup.Guest
	if a.restartsForReplacedGuest(applied) {
		a.Setup.Guest.Replaced = false
		a.Act.Reconnect()
	}
	switch {
	case !applied:
		setupRow(c, k, "wrapper", setup.Unchecked, title, "Not running", false, nil, nil)
		return setup.Unchecked
	case g.NeedsUpdate():
		// Restarting runs nothing: the backend cannot run this guest.
		setupRow(c, k, "wrapper", setup.Missing, title, "Not running · "+guestUpdateReason, false, func() {
			if button(c, k, buttonPlain, "Update", nil).Clicked() {
				a.Setup.UpdateGuest()
			}
		}, nil)
		return setup.Missing
	case a.Act.Starting():
		setupRow(c, k, "wrapper", setup.Working, title, "Starting AMDL", false, nil, nil)
		return setup.Working
	case a.Act.StartErr() != "":
		// The backend itself did not start, often for a reason that is not the
		// wrapper's (its database, its config), so the row names AMDL.
		setupRow(c, k, "wrapper", setup.Failed, "AMDL", a.Act.StartErr(), false, restart, nil)
		return setup.Failed
	case w == nil && a.Store.Server.WrapperErr != "":
		// No wrapper answers: a backend started before its guest was
		// installed runs none until it starts again.
		var act func()
		if g.State == setup.Ready && a.Setup.QEMU.State != setup.Missing {
			act = restart
		}
		setupRow(c, k, "wrapper", setup.Missing, title, "Not running", false, act, nil)
		return setup.Missing
	case w == nil:
		setupRow(c, k, "wrapper", setup.Checking, title, "", false, nil, nil)
		return setup.Checking
	case w.Managed == nil && a.Act.Shared() != "":
		setupRow(c, k, "wrapper", setup.Failed, title, "Not run by "+a.Act.Shared()+" · restart it", false, nil, nil)
		return setup.Failed
	case w.Managed == nil:
		setupRow(c, k, "wrapper", setup.Missing, title, "Not running", false, restart, nil)
		return setup.Missing
	}
	m := w.Managed
	if m.Mode != f.bootMode {
		f.bootMode, f.bootSince = m.Mode, c.Now()
	}
	accel := strings.ToUpper(m.Accel)
	if m.AccelFallback {
		accel += " fallback"
	}
	switch {
	case m.Mode == "serving" && w.Ready:
		setupRow(c, k, "wrapper", setup.Ready, title, "Serving · "+accel, false, nil, nil)
		return setup.Ready
	case m.Mode == "stopped":
		setupRow(c, k, "wrapper", setup.Missing, title, "Stopped", false, func() {
			// With no guest installed the wrapper stays stopped until the
			// guest row's download installs one.
			if a.Setup.Guest.State == setup.Ready && button(c, k, buttonPlain, "Start", nil).Clicked() {
				_ = a.Setup.StartGuest() // a failure shows as the row staying stopped
				a.Store.WatchServerWithin(0)
			}
		}, nil)
		return setup.Missing
	case m.Mode == "failed":
		setupRow(c, k, "wrapper", setup.Failed, title, m.LastError, false, func() {
			if button(c, k, buttonGhost, "Log", nil).Clicked() {
				a.Act.Reveal(a.Setup.GuestLog())
			}
		}, nil)
		return setup.Failed
	}
	if d := downloading(w); d != nil {
		frac := float64(d.DoneBytes) / float64(d.TotalBytes)
		setupRow(c, k, "wrapper", setup.Working, title, "Downloading wrapper-lite", false, nil, func() {
			ui.Progress(c, frac).Height(6)
			mono(c, sizeOf(d.DoneBytes, d.TotalBytes), 12).TextColor(k.Muted)
		})
		return setup.Working
	}
	status := "Starting · " + accel
	if m.Mode == "login" {
		status = "Signing in · " + accel
	}
	elapsed := c.Now().Sub(f.bootSince)
	c.After(time.Second - elapsed%time.Second)
	setupRow(c, k, "wrapper", setup.Working, title, status, false, func() {
		mono(c, clock(elapsed), 12).TextColor(k.Muted)
	}, func() { ui.Progress(c, -1).Height(6) })
	return setup.Working
}

// wrapperAddressRow is a wrapper on another machine: its address and the
// last test of it.
func (a *App) wrapperAddressRow(c *ui.Context, k *Tokens, applied bool) setup.State {
	f := &a.su
	slow := waited(c, f.wrapperTesting, f.wrapperFrom)
	st, status := setup.Missing, "Not tested"
	var restart func()
	switch {
	case applied && a.Act.StartErr() != "":
		st, status = setup.Failed, a.Act.StartErr()
		restart = func() {
			if button(c, k, buttonPlain, "Restart", nil).Clicked() {
				a.Act.Reconnect()
			}
		}
	case slow:
		st, status = setup.Working, "Testing"
	case len(f.wrapperChecks) > 0 && f.wrapperChecks[0].OK:
		st, status = setup.Ready, "Reached"
		if n := f.wrapperChecks[len(f.wrapperChecks)-1].Note; n != "" {
			status += " · " + n
		}
	case len(f.wrapperChecks) > 0:
		st, status = setup.Failed, f.wrapperChecks[0].Text
	}
	setupRow(c, k, "wrapper-address", st, "Wrapper", status, false, restart, func() {
		ui.Row(c).Gap(8).Children(func() {
			in := field(c, k, "setup-wrapper", &f.wrapperAddr, "http://192.168.3.5:30020", true)
			in.Grow(1)
			if in.Changed() {
				f.wrapperChecks = nil
			}
			test := buttonOff(c, k, buttonPlain, "Test connection", nil, slow || f.wrapperAddr == "")
			auto := f.wrapperAuto && f.wrapperTested != f.wrapperAddr
			f.wrapperAuto = false
			if (auto || test.Clicked() || in.Submitted()) && !f.wrapperTesting && f.wrapperAddr != "" {
				addr := f.wrapperAddr
				f.wrapperTesting, f.wrapperTested, f.wrapperFrom = true, addr, c.Now()
				a.Act.TestWrapper(addr, func(checks []mode.Check) {
					if f.wrapperTested == addr {
						f.wrapperTesting, f.wrapperChecks = false, checks
					}
				})
			}
		})
	})
	return st
}

// wrapperReached reports whether the last test reached the typed wrapper. A
// test running again leaves it as it was, as the row does, so Start does not
// grey for one that answers within a frame.
func (a *App) wrapperReached() bool {
	f := &a.su
	return len(f.wrapperChecks) > 0 && f.wrapperChecks[0].OK && f.wrapperTested == f.wrapperAddr
}

// accountRow is the Apple ID the wrapper has signed in, and the sign-in
// itself, two-step code included, where the wrapper takes it over the API.
func (a *App) accountRow(c *ui.Context, k *Tokens, applied bool) setup.State {
	const title = "Apple ID"
	w := a.Store.Server.Wrapper
	l := &a.Store.Login
	if !applied || w == nil || !w.Ready {
		if f := &a.su; !applied && f.elsewhere && len(f.wrapperChecks) > 1 {
			ch := f.wrapperChecks[1]
			st := setup.Missing
			if ch.OK {
				st = setup.Ready
			}
			setupRow(c, k, "account", st, title, ch.Text, false, nil, nil)
			return st
		}
		setupRow(c, k, "account", setup.Unchecked, title, "Not signed in", false, nil, nil)
		return setup.Unchecked
	}
	if w.LoggedIn {
		setupRow(c, k, "account", setup.Ready, title, setup.AccountText(a.Store.Server.Accounts, w.Regions), true, nil, nil)
		return setup.Ready
	}
	if !w.LoginSupported {
		setupRow(c, k, "account", setup.Missing, title, "Sign in on the wrapper's machine", false, nil, nil)
		return setup.Missing
	}
	st, status := setup.Missing, "Not signed in"
	switch {
	case l.LoginID != "":
		st, status = setup.Working, "Code sent to your devices"
	case waited(c, l.Busy, l.Since):
		st, status = setup.Working, "Signing in"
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
		user := field(c, k, "setup-apple-id", &f.user, "Apple ID", false).Disabled(wait)
		box, pass := fieldBox(c, k, "setup-password", &f.pass, "Password", false)
		pass.Password().Disabled(wait)
		box.Grow(1)
		filled := f.user != "" && f.pass != ""
		// As on the Account page: Cancel shows once the login is slow, before
		// the button, which stays put, and stops the login on its way.
		if wait && button(c, k, buttonGhost, "Cancel", nil).Height(32).Clicked() {
			a.Store.CancelLogin()
		}
		text := "Log in"
		if wait {
			text = "Logging in…"
		}
		if (buttonRoom(c, k, buttonPrimary, text, "Logging in…", nil, !filled || wait).Height(32).Clicked() || pass.Submitted() || user.Submitted()) && filled && !l.Busy {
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
		box, in := fieldBox(c, k, "setup-code", &f.code, "6-digit code", true)
		box.Grow(0).Width(160)
		in.Disabled(wait)
		text := "Verify"
		if wait {
			text = "Verifying…"
		}
		ready := sixDigits(f.code)
		if (buttonRoom(c, k, buttonPrimary, text, "Verifying…", nil, !ready || wait).Height(32).Clicked() || in.Submitted()) && ready && !l.Busy {
			a.Store.SubmitCode(f.code)
			f.sent = true
		}
		again := "Start over"
		if wait {
			again = "Cancel"
		}
		if buttonRoom(c, k, buttonGhost, again, "Start over", nil, false).Height(32).Clicked() {
			a.Store.CancelLogin()
			f.code = ""
		}
	})
}

// ffmpegRow is ffmpeg here, and whether the running backend uses it: one
// downloaded or changed after our own backend started needs a restart, while a
// shared backend shows the path that process currently uses even when desktop
// local discovery does not find it.
func (a *App) ffmpegRow(c *ui.Context, k *Tokens, applied bool) setup.State {
	t := a.Setup.FFmpeg
	if applied && a.Setup.FFmpegDL.State != setup.Working {
		if sys := a.Store.Server.System; sys != nil {
			cap, hasCap := toolCapability(sys.Tools, "ffmpeg")
			if shared := a.Act.Shared(); shared != "" {
				if hasCap && !cap.Available {
					setupRow(c, k, "ffmpeg", setup.Missing, "ffmpeg", "Missing on "+shared, false, nil, nil)
					return setup.Missing
				}
				if hasCap && cap.Path != "" {
					setupRow(c, k, "ffmpeg", setup.Ready, "ffmpeg", cap.Path+" · "+shared, true, nil, nil)
					return setup.Ready
				}
			} else if a.backendNeedsFFmpegRestart() {
				setupRow(c, k, "ffmpeg", setup.Missing, "ffmpeg", t.Path+" · restart to use it", true, func() {
					if button(c, k, buttonPlain, "Restart", nil).Clicked() {
						a.Act.Reconnect()
					}
				}, nil)
				return setup.Missing
			}
		}
	}
	a.ffmpegToolRow(c, k)
	return t.State
}

// backendNeedsFFmpegRestart reports whether the app's own running standalone
// backend has no ffmpeg or is still running a different ffmpeg path than the
// one desktop Setup currently resolved.
func (a *App) backendNeedsFFmpegRestart() bool {
	if a.Setup == nil || a.Act.Shared() != "" || a.Setup.FFmpegDL.State == setup.Working {
		return false
	}
	t := a.Setup.FFmpeg
	if t.State != setup.Ready {
		return false
	}
	sys := a.Store.Server.System
	if sys == nil {
		return false
	}
	cap, hasCap := toolCapability(sys.Tools, "ffmpeg")
	return !hasCap || !cap.Available || (cap.Path != "" && !sameToolPath(cap.Path, t.Path))
}

func toolCapability(tools []domain.Capability, name string) (domain.Capability, bool) {
	for _, t := range tools {
		if t.Name == name {
			return t, true
		}
	}
	return domain.Capability{}, false
}

func sameToolPath(a, b string) bool {
	ca, cb := filepath.Clean(a), filepath.Clean(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(ca, cb)
	}
	return ca == cb
}

// folderRow is where downloads go and the room left there, as the running
// backend reports it.
func (a *App) folderRow(c *ui.Context, k *Tokens, applied bool) {
	const title = "Folder"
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
	setupRow(c, k, "folder", line.State, title, line.Text, true, func() {
		if button(c, k, buttonGhost, "Change…", nil).Clicked() {
			a.Act.ChooseFolder(st.Path, func(dir string) { a.Store.SetConfig("download.downloads_dir", dir) })
		}
	}, nil)
}

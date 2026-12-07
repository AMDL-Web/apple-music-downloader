package ui

import (
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/setup"
	"amdl/apps/desktop/locales"
)

// setupRemote is a remote amdl's checklist. It only reports: what the
// server lacks is fixed on the server. A test that answers quickly changes
// nothing until its answer lands; a slow one dims the last results, which
// stay, and the Server row says it is testing.
func (a *App) setupRemote(k *Tokens) {
	c := ui.Current()
	f := &a.su
	s := a.Setup
	if s == nil {
		return
	}
	f.ensureSignals()

	runTest := func() {
		addr := f.serverAddrSig.Peek()
		f.serverAddr = addr
		testing := s.Testing != "" && s.Testing == addr
		if testing || addr == "" {
			return
		}
		f.serverFrom = c.Now()
		s.TestServer(addr)
		a.Sync()
	}

	card(k).Style(style.Padding(0), style.Gap(0)).Dividers(style.Rule{Width: 1, Color: k.Line}).Children(func() {
		ui.Row().Style(style.Padding(12, 16), style.Gap(8), style.Align(style.Center)).Children(func() {
			in := field(k, "setup-server", f.serverAddrSig, "http://192.168.3.5:18570", true)
			in.OnChange(func() {
				f.serverAddr = f.serverAddrSig.Peek()
				a.Sync()
			}).OnSubmit(runTest)
			button(k, buttonPlain, locales.ActionTestConnection(), nil).Disabled(func() bool {
				_ = a.sig.rev.Get()
				addr := f.serverAddrSig.Get()
				testing := s.Testing != "" && s.Testing == addr
				return a.waited(testing, f.serverFrom) || addr == ""
			}).OnClick(runTest)
		})
		ui.Dynamic(func() {
			_ = a.sig.rev.Get()
			sv := s.Server
			tested := sv.Address != "" && sv.Address == f.serverAddr
			testing := s.Testing != "" && s.Testing == f.serverAddr
			slow := a.waited(testing, f.serverFrom)
			switch {
			case tested:
				attrs := []style.Attr{}
				if slow {
					attrs = append(attrs, style.Opacity(0.5))
				}
				list := ui.Column().Dividers(style.Rule{Width: 1, Color: k.Line})
				if len(attrs) > 0 {
					list.Style(attrs...)
				}
				list.Children(func() {
					if slow {
						setupRow(k, "server", setup.Working, locales.SetupServer(), locales.SetupTesting(), false, nil, nil)
					} else {
						remoteRow(k, "server", locales.SetupServer(), sv.Reach, true)
					}
					if sv.State != setup.Ready {
						return
					}
					remoteRow(k, "account", locales.AccountAppleID(), sv.Account, true)
					remoteRow(k, "folder", locales.SetupFolder(), sv.Folder, true)
				})
			case slow:
				setupRow(k, "server", setup.Working, locales.SetupServer(), locales.SetupTesting(), false, nil, nil)
			}
		})
	})

	ui.Dynamic(func() {
		_ = a.sig.rev.Get()
		sv := s.Server
		tested := sv.Address != "" && sv.Address == f.serverAddr
		if !tested {
			return
		}
		testing := s.Testing != "" && s.Testing == f.serverAddr
		slow := a.waited(testing, f.serverFrom)
		ready, total := 0, 0
		for _, l := range []setup.Line{sv.Reach, sv.Account} {
			total++
			if l.State == setup.Ready {
				ready++
			}
		}
		setupFoot(k, ready, total, func() {
			if a.Settings.Mode == mode.Remote && a.Settings.RemoteURL == f.serverAddr {
				button(k, buttonPrimary, locales.ActionDone(), nil).Style(style.Height(36), style.Padding(0, 18, 0, 18)).OnClick(func() {
					a.closeSetup()
				})
				return
			}
			usable := sv.Reach.State == setup.Ready && !slow
			buttonOff(k, buttonPrimary, locales.SetupUseThisServer(), nil, !usable).Style(style.Height(36), style.Padding(0, 18, 0, 18)).OnClick(func() {
				next := a.Settings
				next.Mode, next.RemoteURL = mode.Remote, f.serverAddr
				a.Act.ApplySettings(next)
				a.Go(ScreenHome)
			})
		})
	})
}

// remoteRow is one finding about the server; a required one that is not met
// is marked as the server's to fix.
func remoteRow(k *Tokens, key, title string, l setup.Line, required bool) {
	st := l.State
	if !required && st == setup.Missing {
		// An optional part reads as absent, not as a fault.
		st = setup.Unchecked
	}
	var action func()
	if required && st != setup.Ready && st != setup.Unchecked {
		action = func() { pill(k, pillWarn, nil, locales.SetupOnTheServer()) }
	}
	setupRow(k, key, st, title, l.Text, false, action, nil)
}

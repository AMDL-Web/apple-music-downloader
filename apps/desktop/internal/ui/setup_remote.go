package ui

import (
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/setup"
	"amdl/apps/desktop/locales"
)

// setupRemote is a remote amdl's checklist. It only reports: what the
// server lacks is fixed on the server. A test that answers quickly changes
// nothing until its answer lands; a slow one dims the last results, which
// stay, and the Server row says it is testing.
func (a *App) setupRemote(c *ui.Context, k *Tokens) {
	f := &a.su
	s := a.Setup
	if s == nil {
		return
	}
	sv := s.Server
	tested := sv.Address != "" && sv.Address == f.serverAddr
	testing := s.Testing != "" && s.Testing == f.serverAddr
	slow := waited(c, testing, f.serverFrom)
	card(c, k).Padding(0).Gap(0).Dividers(1, k.Line).Children(func() {
		ui.Row(c).Padding(12, 16).Gap(8).AlignItems(ui.Center).Children(func() {
			in := field(c, k, "setup-server", &f.serverAddr, "http://192.168.3.5:18570", true)
			test := buttonOff(c, k, buttonPlain, locales.ActionTestConnection(), nil, slow || f.serverAddr == "")
			if (test.Clicked() || in.Submitted()) && !testing && f.serverAddr != "" {
				f.serverFrom = c.Now()
				s.TestServer(f.serverAddr)
			}
		})
		switch {
		case tested:
			list := ui.Column(c).Dividers(1, k.Line)
			if slow {
				list.Opacity(0.5)
			}
			list.Children(func() {
				if slow {
					setupRow(c, k, "server", setup.Working, locales.SetupServer(), locales.SetupTesting(), false, nil, nil)
				} else {
					remoteRow(c, k, "server", locales.SetupServer(), sv.Reach, true)
				}
				if sv.State != setup.Ready {
					return
				}
				remoteRow(c, k, "account", locales.AccountAppleID(), sv.Account, true)
				remoteRow(c, k, "ffmpeg", "ffmpeg", sv.FFmpeg, true)
				remoteRow(c, k, "folder", locales.SetupFolder(), sv.Folder, true)
			})
		case slow:
			setupRow(c, k, "server", setup.Working, locales.SetupServer(), locales.SetupTesting(), false, nil, nil)
		}
	})
	if !tested {
		return
	}
	ready, total := 0, 0
	for _, l := range []setup.Line{sv.Reach, sv.Account, sv.FFmpeg} {
		total++
		if l.State == setup.Ready {
			ready++
		}
	}
	setupFoot(c, k, ready, total, func() {
		if a.Settings.Mode == mode.Remote && a.Settings.RemoteURL == f.serverAddr {
			if button(c, k, buttonPrimary, locales.ActionDone(), nil).Height(36).PaddingX(18).Clicked() {
				a.closeSetup()
			}
			return
		}
		usable := sv.Reach.State == setup.Ready && !slow
		if buttonOff(c, k, buttonPrimary, locales.SetupUseThisServer(), nil, !usable).Height(36).PaddingX(18).Clicked() {
			next := a.Settings
			next.Mode, next.RemoteURL = mode.Remote, f.serverAddr
			a.Act.ApplySettings(next)
			a.Go(ScreenHome)
		}
	})
}

// remoteRow is one finding about the server; a required one that is not met
// is marked as the server's to fix.
func remoteRow(c *ui.Context, k *Tokens, key, title string, l setup.Line, required bool) {
	st := l.State
	if !required && st == setup.Missing {
		// An optional part reads as absent, not as a fault.
		st = setup.Unchecked
	}
	// Paths and versions in the monospace face; a folder is a path whatever
	// its state.
	mono := key == "ffmpeg" && st == setup.Ready
	var action func()
	if required && st != setup.Ready && st != setup.Unchecked {
		action = func() { pill(c, k, pillWarn, nil, locales.SetupOnTheServer()) }
	}
	setupRow(c, k, key, st, title, l.Text, mono, action, nil)
}

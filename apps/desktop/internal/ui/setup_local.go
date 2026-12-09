package ui

import (
	"path/filepath"
	"strconv"
	"strings"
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
	clientMemo := ui.NewMemo(func() *client.Client {
		_ = a.sig.rev.Get()
		return a.Store.Client()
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
		return appliedMemo.Peek() && clientMemo.Peek() != nil && a.Store.Server.Stale()
	}, func(stale, prev bool) {
		if stale && !prev && !hidden.Peek() {
			a.Store.WatchServerWithin(serverEvery)
			pollTick.Set(pollTick.Peek() + 1)
		}
	})
	ui.Effect(func() {
		applied := appliedMemo.Get()
		cl := clientMemo.Get()
		_ = pollTick.Get()
		if cancelPoll != nil {
			cancelPoll()
			cancelPoll = nil
		}
		if applied && cl != nil && !hidden.Get() {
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

	type setupLocalKey struct {
		kind          setupAccountKind
		remoteWrapper bool
	}
	ui.DynamicOn(func() setupLocalKey {
		_ = a.sig.rev.Get()
		k := a.setupAccountMode()
		return setupLocalKey{
			kind:          k,
			remoteWrapper: k == setupAccountCredentials && f.remoteWrapperMode,
		}
	}, func(sk setupLocalKey) {
		kind := sk.kind
		title, sub := locales.SetupWelcomeTitle(), locales.SetupWelcomeSubtitle()
		switch {
		case kind == setupAccountReady:
			title, sub = locales.SetupReadyTitle(), locales.SetupReadySubtitle()
			if w := a.Store.Server.Wrapper; len(a.Store.Server.Accounts) == 0 && w != nil && w.Remote != nil && w.Remote.Active && w.Remote.Ready {
				sub = locales.SetupReadyRemoteWrapperSubtitle()
			}
		case sk.remoteWrapper:
			title, sub = locales.SetupRemoteWrapperTitle(), locales.SetupRemoteWrapperSubtitle()
		case kind == setupAccountCredentials || kind == setupAccountCode || kind == setupAccountStarting || kind == setupAccountChecking || kind == setupAccountStartErr:
			title, sub = locales.SetupSignInTitle(), locales.SetupSignInSubtitle()
		}
		a.setupHero(k, false, title, sub)

		switch kind {
		case setupAccountCredentials, setupAccountCode:
			a.setupSignInCard(k, kind, sk.remoteWrapper)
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

func (a *App) localBackendReady() bool {
	w := a.Store.Server.Wrapper
	return !a.Act.Starting() && a.Act.StartErr() == "" && w != nil && w.Ready
}

func (a *App) setupAccountMode() setupAccountKind {
	applied := a.Settings.Mode == mode.Standalone
	w := a.Store.Server.Wrapper
	l := &a.Store.Login
	switch {
	case !applied:
		return setupAccountUnchecked
	case a.Act.StartErr() != "":
		return setupAccountStartErr
	case w != nil && w.Ready && w.LoggedIn:
		return setupAccountReady
	case l.LoginID != "":
		return setupAccountCode
	case a.Act.Starting():
		if a.su.first {
			return setupAccountCredentials
		}
		return setupAccountStarting
	case w == nil || !w.Ready:
		if a.su.first {
			return setupAccountCredentials
		}
		return setupAccountChecking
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
			w := a.Store.Server.Wrapper
			var regions []string
			if w != nil {
				regions = w.Regions
			}
			if len(a.Store.Server.Accounts) == 0 && w != nil && w.Remote != nil && w.Remote.Active && w.Remote.Ready {
				sub := w.Remote.Address
				if len(w.Remote.Regions) > 0 {
					sub += " · " + locales.RemoteWrapperRegionsCount(len(w.Remote.Regions))
				}
				setupInfoRow(k, "account", icServer, k.OKSoft, k.OK, locales.FieldGroupRemoteWrapper(), sub, true, func() {
					pill(k, pillOK, icCheck, locales.RemoteWrapperConnected())
				})
				return
			}
			sub := setup.AccountText(a.Store.Server.Accounts, regions)
			if w != nil && w.Remote != nil && w.Remote.Active && w.Remote.Ready && len(w.Remote.Regions) > 0 {
				sub += " · " + locales.RemoteWrapperExtraRegions(len(w.Remote.Regions))
			}
			setupInfoRow(k, "account", icPerson, k.OKSoft, k.OK, title, sub, false, func() {
				pill(k, pillOK, icCheck, locales.StatusSignedIn())
			})
		})
	}
}

func (a *App) setupSignInCard(k *Tokens, kind setupAccountKind, remoteWrapper bool) {
	card(k).Key("account").Style(
		style.Padding(20), style.Gap(12), style.Radius(20),
		style.BorderWidth(1), style.BorderColor(k.Line),
	).Children(func() {
		switch {
		case kind == setupAccountCode:
			a.setupCode(k)
		case remoteWrapper:
			a.setupRemoteWrapper(k)
		default:
			a.setupCredentials(k)
		}
		if !remoteWrapper {
			ui.Show(func() bool {
				_ = a.sig.rev.Get()
				return a.Store.Login.Err != ""
			}, func() {
				ui.Text(func() string {
					_ = a.sig.rev.Get()
					return loginError(a.Store.Login.Code, a.Store.Login.Err)
				}).Style(style.FontSize(12), style.TextColor(k.Bad), style.LineHeight(1.45))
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
	readyFn := func() bool {
		_ = a.sig.rev.Get()
		return a.localBackendReady()
	}
	submit := func() {
		u, p := f.userSig.Peek(), f.passSig.Peek()
		f.user, f.pass = u, p
		if u == "" || p == "" || l.Busy || !a.localBackendReady() {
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
					return f.userSig.Get() == "" || f.passSig.Get() == "" || waitFn() || !readyFn()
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

const setupRemoteWrapperProbeKey = "setup.wrapper.address"

func (a *App) setupRemoteWrapper(k *Tokens) {
	f := &a.su
	cf := &a.Store.Config
	f.ensureSignals()
	busyFn := func() bool {
		_ = a.sig.rev.Get()
		return f.rwSaving
	}
	readyFn := func() bool {
		_ = a.sig.rev.Get()
		return a.localBackendReady()
	}
	runTest := func() {
		addr := strings.TrimSpace(f.rwAddrSig.Peek())
		tok := strings.TrimSpace(f.rwTokenSig.Peek())
		f.rwAddr, f.rwToken = addr, tok
		if addr == "" || !a.localBackendReady() {
			return
		}
		f.rwErr = ""
		a.Store.TestNetworkWithToken(setupRemoteWrapperProbeKey, "remote_wrapper", addr, tok)
		a.Sync()
	}
	submit := func() {
		addr := strings.TrimSpace(f.rwAddrSig.Peek())
		tok := strings.TrimSpace(f.rwTokenSig.Peek())
		f.rwAddr, f.rwToken = addr, tok
		if addr == "" || f.rwSaving || !a.localBackendReady() {
			return
		}
		f.rwSaving = true
		f.rwErr = ""
		a.Store.SetRemoteWrapper(addr, tok, func(errMsg string) {
			f.rwSaving = false
			f.rwErr = errMsg
			a.Sync()
		})
		a.Sync()
	}
	ui.Column().Style(style.Gap(10)).Children(func() {
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			urlBox, urlIn := fieldBox(k, "setup-rw-addr", f.rwAddrSig, "https://wrapper.example.com", true)
			urlBox.Style(style.Height(38), style.Grow(1))
			urlIn.OnChange(func() {
				f.rwAddr = f.rwAddrSig.Peek()
				f.rwErr = ""
				cf.ClearProbe(setupRemoteWrapperProbeKey)
				a.Sync()
			}).OnSubmit(submit)
			urlIn.Disabled(busyFn)

			ui.DynamicOn(func() bool {
				_ = a.sig.rev.Get()
				return cf.Probes[setupRemoteWrapperProbeKey].Testing
			}, func(testing bool) {
				verb := locales.ActionTest()
				room := locales.ActionTesting()
				if testing {
					verb, room = room, verb
				}
				buttonRoom(k, buttonPlain, verb, room, nil, testing).Disabled(func() bool {
					return strings.TrimSpace(f.rwAddrSig.Get()) == "" || busyFn() || testing || !readyFn()
				}).Style(style.Height(38), style.Radius(10)).OnClick(runTest)
			})
		})

		type rwProbeKey struct {
			hasProbe  bool
			succeeded bool
			latency   int64
			detail    string
			err       string
		}
		ui.DynamicOn(func() rwProbeKey {
			_ = a.sig.rev.Get()
			p, ok := cf.Probes[setupRemoteWrapperProbeKey]
			if !ok || !p.Done || p.Value != strings.TrimSpace(f.rwAddr) {
				return rwProbeKey{}
			}
			return rwProbeKey{
				hasProbe:  true,
				succeeded: p.Succeeded,
				latency:   p.LatencyMS,
				detail:    p.Detail,
				err:       p.Err,
			}
		}, func(pk rwProbeKey) {
			if !pk.hasProbe {
				return
			}
			if pk.succeeded {
				msg := strconv.FormatInt(pk.latency, 10) + " ms"
				if pk.detail != "" {
					msg += " · " + pk.detail
				}
				ui.Row().Style(style.Gap(5), style.Align(style.Center)).Children(func() {
					ui.Icon(icCheck).Style(style.FontSize(11.5), style.TextColor(k.OK), style.NoShrink(true))
					ui.Text(msg).Style(style.FontSize(11.5), style.TextColor(k.OK), style.SingleLine(true), style.Ellipsis("…"), style.Grow(1), style.MinWidth(0))
				})
				return
			}
			ui.Row().Style(style.Gap(5), style.Align(style.Center)).Children(func() {
				ui.Icon(icCross).Style(style.FontSize(11.5), style.TextColor(k.Bad), style.NoShrink(true))
				ui.Text(pk.err).Style(style.FontSize(11.5), style.TextColor(k.Bad), style.LineHeight(1.4), style.Grow(1), style.MinWidth(0))
			})
		})

		tokShown := ui.NewSignal(false)
		tokBox, tokIn := fieldBoxSecret(k, "setup-rw-token", f.rwTokenSig, tokShown, locales.SetupRemoteWrapperTokenPlaceholder(), true)
		tokBox.Style(style.Height(38), style.Width(style.Fill))
		tokIn.OnChange(func() {
			f.rwToken = f.rwTokenSig.Peek()
			f.rwErr = ""
			cf.ClearProbe(setupRemoteWrapperProbeKey)
			a.Sync()
		}).OnSubmit(submit)
		tokIn.Disabled(busyFn)

		ui.DynamicOn(busyFn, func(saving bool) {
			text := locales.ActionConnect()
			if saving {
				text = locales.ActionConnecting()
			}
			button(k, buttonPrimary, text, nil).Disabled(func() bool {
				return strings.TrimSpace(f.rwAddrSig.Get()) == "" || saving || !readyFn()
			}).Style(style.Width(style.Fill), style.Height(40), style.Radius(10)).OnClick(submit)
		})

		ui.Show(func() bool {
			_ = a.sig.rev.Get()
			return f.rwErr != ""
		}, func() {
			ui.Text(func() string {
				_ = a.sig.rev.Get()
				return f.rwErr
			}).Style(style.FontSize(12), style.TextColor(k.Bad), style.LineHeight(1.45))
		})

		ui.Row().Style(style.Width(style.Fill), style.Justify(style.Center), style.Padding(2, 0, 0, 0)).Children(func() {
			backText := locales.SetupBackToAppleIDLink()
			ui.ButtonBase().Key("setup-back-apple-id").Label(backText).Style(
				style.Padding(4, 8), style.Radius(radiusControl), style.Cursor(style.CursorPointer),
				style.Hover(style.Background(k.Raise2)),
			).OnClick(func() {
				f.remoteWrapperMode = false
				f.rwErr = ""
				a.Sync()
			}).Children(func() {
				ui.Text(backText).Style(style.FontSize(12), style.TextColor(k.Muted))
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

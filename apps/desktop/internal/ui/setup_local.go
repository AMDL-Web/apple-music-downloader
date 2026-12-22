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
func (a *App) setupLocal() {
	c := ui.Current()
	f := &a.su
	f.ensureSignals()

	hidden := c.WindowHidden()
	appliedMemo := ui.NewMemo(func() bool {
		_ = a.sig.revSetup.Get()
		_ = a.sig.revServer.Get()
		_ = a.sig.revLogin.Get()
		_ = a.sig.revConfig.Get()
		_ = a.sig.appRuntime.Get()
		return a.localApplied()
	})
	clientMemo := ui.NewMemo(func() *client.Client {
		_ = a.sig.revSetup.Get()
		_ = a.sig.revServer.Get()
		_ = a.sig.revLogin.Get()
		_ = a.sig.revConfig.Get()
		_ = a.sig.appRuntime.Get()
		return a.Store.Client()
	})
	pollTick := ui.NewSignal(uint64(0))
	var cancelPoll func()
	mounted := true
	flushScheduled := false
	ui.OnCleanup(func() {
		mounted = false
		if cancelPoll != nil {
			cancelPoll()
		}
	})
	type setupWatchKey struct {
		active bool
		srvSeq uint64
		accSeq uint64
	}
	ui.Watch(func() setupWatchKey {
		_ = a.sig.revSetup.Get()
		_ = a.sig.revServer.Get()
		_ = a.sig.revLogin.Get()
		_ = a.sig.revConfig.Get()
		_ = a.sig.revConn.Get()
		_ = a.sig.appRuntime.Get()
		return setupWatchKey{
			active: appliedMemo.Peek() && clientMemo.Peek() != nil,
			srvSeq: a.Store.Server.InvSeq(),
			accSeq: a.Store.AccountsInvSeq(),
		}
	}, func(next, prev setupWatchKey) {
		if next.active && (next.srvSeq != prev.srvSeq || next.accSeq != prev.accSeq) && !hidden.Peek() {
			a.Store.WatchSetup(serverEvery)
			pollTick.Set(pollTick.Peek() + 1)
		}
	})
	setupReadyMemo := ui.NewMemo(func() bool {
		_ = a.sig.revServer.Get()
		_ = a.sig.revConn.Get()
		sv := &a.Store.Server
		return sv.Wrapper != nil && sv.Wrapper.Ready && sv.System != nil && a.Store.Conn.Phase == client.Live
	})
	ui.Effect(func() {
		applied := appliedMemo.Get()
		cl := clientMemo.Get()
		ready := setupReadyMemo.Get()
		_ = pollTick.Get()
		if cancelPoll != nil {
			cancelPoll()
			cancelPoll = nil
		}
		if applied && cl != nil && !hidden.Get() {
			a.Store.WatchSetup(serverEvery)
			if !ready {
				cancelPoll = c.After(serverEvery, func() {
					pollTick.Set(pollTick.Peek() + 1)
				})
			}
		}
	})

	ui.WatchFunc(func() struct{} {
		_ = a.sig.revSetup.Get()
		_ = a.sig.revServer.Get()
		_ = a.sig.revLogin.Get()
		_ = a.sig.revConfig.Get()
		_ = a.sig.appRuntime.Get()
		return struct{}{}
	}, func(_, _ struct{}) {
		f.login.settle(a.Store.Login)
		f.login.syncSignals()
		if f.pendingSubmit != setupPendingNone && !flushScheduled {
			flushScheduled = true
			c.Post(func() {
				flushScheduled = false
				if !mounted {
					return
				}
				a.flushPendingSetupSubmit()
			})
		}
	}, nil)

	a.setupHeroFn(false, func() (string, string) {
		_ = a.sig.revSetup.Get()
		_ = a.sig.revServer.Get()
		_ = a.sig.revLogin.Get()
		_ = a.sig.revConfig.Get()
		_ = a.sig.appRuntime.Get()
		kind := a.setupAccountMode()
		title, sub := locales.SetupWelcomeTitle(), locales.SetupWelcomeSubtitle()
		switch {
		case kind == setupAccountReady:
			title, sub = locales.SetupReadyTitle(), locales.SetupReadySubtitle()
			if w := a.Store.Server.Wrapper; len(a.Store.Server.Accounts) == 0 && w != nil && w.Remote != nil && w.Remote.Active && w.Remote.Ready {
				sub = locales.SetupReadyRemoteWrapperSubtitle()
			}
		case kind == setupAccountStartErr:
			title, sub = locales.SetupStartErrTitle(), locales.SetupStartErrSubtitle()
		case kind == setupAccountCredentials && f.remoteWrapperMode:
			title, sub = locales.SetupRemoteWrapperTitle(), locales.SetupRemoteWrapperSubtitle()
		case (kind == setupAccountStarting || kind == setupAccountChecking) && a.BrowserDemo != nil && a.BrowserDemo.HasWrapperURL:
			// Keep neutral welcome copy while probing a pre-filled remote wrapper.
		case kind == setupAccountCredentials || kind == setupAccountCode || kind == setupAccountStarting || kind == setupAccountChecking:
			title, sub = locales.SetupSignInTitle(), locales.SetupSignInSubtitle()
		}
		return title, sub
	})

	ui.DynamicOn(func() setupAccountKind {
		_ = a.sig.revSetup.Get()
		_ = a.sig.revServer.Get()
		_ = a.sig.revLogin.Get()
		_ = a.sig.revConfig.Get()
		_ = a.sig.appRuntime.Get()
		kind := a.setupAccountMode()
		if kind == setupAccountCode {
			return setupAccountCredentials
		}
		return kind
	}, func(layoutKind setupAccountKind) {
		if layoutKind == setupAccountCredentials {
			a.setupSignInCard()
			a.setupFolderCard(a.localApplied)
			return
		}
		card().Style(
			style.Padding(0), style.Gap(0), style.Radius(radiusTile),
			style.BorderWidth(1), style.BorderColor(adaptiveInk.Line),
		).Dividers(style.Rule{Width: 1, Color: adaptiveInk.Line}).Children(func() {
			a.accountSummaryRow(layoutKind)
			a.folderRow(a.localApplied)
		})
		a.setupLocalCTA(layoutKind)
	})
}

func (a *App) setupLocalCTA(kind setupAccountKind) {
	switch kind {
	case setupAccountUnchecked:
		button(buttonPrimary, locales.ActionStart(), nil).Style(
			style.Width(style.Fill), style.Height(42), style.Radius(radiusMenu),
		).OnClick(func() {
			a.startLocal()
		})
	case setupAccountReady:
		button(buttonPrimary, locales.ActionOpenAMDL(), nil).Style(
			style.Width(style.Fill), style.Height(42), style.Radius(radiusMenu),
		).OnClick(func() {
			a.finishFirstSetup()
		})
	default:
		button(buttonPlain, locales.SetupFinishLater(), nil).Style(
			style.Width(style.Fill), style.Height(42), style.Radius(radiusMenu),
		).OnClick(func() {
			a.finishFirstSetup()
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

func (a *App) startSetupLogin(u, p string) {
	a.su.clearPendingSubmit()
	a.Store.StartLogin(u, p)
	a.su.login.sent = true
	a.Sync()
}

func (a *App) startRemoteWrapperConnect(addr, tok string) {
	f := &a.su
	f.clearPendingSubmit()
	f.rwSaving = true
	f.rwErr = ""
	a.Store.SetRemoteWrapper(addr, tok, func(errMsg string) {
		f.rwSaving = false
		f.rwErr = errMsg
		a.Sync()
	})
	a.Sync()
}

func (a *App) flushPendingSetupSubmit() {
	f := &a.su
	pending := f.pendingSubmit
	if pending == setupPendingNone {
		return
	}
	if a.Act.StartErr() != "" || a.setupAccountMode() != setupAccountCredentials {
		f.clearPendingSubmit()
		a.Sync()
		return
	}
	if !a.localBackendReady() {
		return
	}
	switch pending {
	case setupPendingLogin:
		u, p := f.login.user, f.login.pass
		if f.remoteWrapperMode || u == "" || p == "" || a.Store.Login.Busy {
			f.clearPendingSubmit()
			a.Sync()
			return
		}
		a.startSetupLogin(u, p)
	case setupPendingRemoteWrapper:
		addr, tok := strings.TrimSpace(f.rwAddr), strings.TrimSpace(f.rwToken)
		if !f.remoteWrapperMode || addr == "" || f.rwSaving {
			f.clearPendingSubmit()
			a.Sync()
			return
		}
		a.startRemoteWrapperConnect(addr, tok)
	}
}

func (a *App) setupAccountMode() setupAccountKind {
	applied := a.Settings.Mode == mode.Standalone
	w := a.Store.Server.Wrapper
	l := &a.Store.Login
	hasPresetWrapper := a.BrowserDemo != nil && a.BrowserDemo.HasWrapperURL
	switch {
	case !applied:
		return setupAccountUnchecked
	case a.Act.StartErr() != "":
		return setupAccountStartErr
	case l.LoginID != "":
		return setupAccountCode
	case a.su.forceSignIn && len(a.Store.Server.Accounts) == 0:
		return setupAccountCredentials
	case w != nil && w.Ready && w.LoggedIn:
		return setupAccountReady
	case a.Act.Starting():
		if a.su.first && !hasPresetWrapper {
			return setupAccountCredentials
		}
		return setupAccountStarting
	case w == nil || !w.Ready:
		if a.su.first && !hasPresetWrapper {
			return setupAccountCredentials
		}
		return setupAccountChecking
	default:
		return setupAccountCredentials
	}
}

func (a *App) accountSummaryRow(kind setupAccountKind) {
	title := locales.AccountAppleID()
	switch kind {
	case setupAccountUnchecked:
		setupInfoRow("account", icPerson, adaptiveInk.AccentSoft, adaptiveInk.Accent, title, locales.SetupStartAccountHint(), false, nil)
	case setupAccountStarting:
		rowIc, rowTitle := icPerson, title
		if a.BrowserDemo != nil && a.BrowserDemo.HasWrapperURL {
			rowIc, rowTitle = icServer, locales.FieldGroupRemoteWrapper()
		}
		setupInfoRow("account", rowIc, adaptiveInk.Wash, adaptiveInk.Muted, rowTitle, locales.SetupStartingAMDL(), false, func() {
			ui.Spinner().Style(style.FontSize(16), style.TextColor(adaptiveInk.Accent))
		})
	case setupAccountChecking:
		rowIc, rowTitle := icPerson, title
		if a.BrowserDemo != nil && a.BrowserDemo.HasWrapperURL {
			rowIc, rowTitle = icServer, locales.FieldGroupRemoteWrapper()
		}
		setupInfoRow("account", rowIc, adaptiveInk.Wash, adaptiveInk.Muted, rowTitle, locales.SetupStartingAMDL(), false, func() {
			ui.Spinner().Style(style.FontSize(16), style.TextColor(adaptiveInk.Accent))
		})
	case setupAccountStartErr:
		c := ui.Current()
		ui.Dynamic(func() {
			_ = a.sig.revSetup.Get()
			_ = a.sig.revServer.Get()
			_ = a.sig.revLogin.Get()
			_ = a.sig.revConfig.Get()
			_ = a.sig.appRuntime.Get()
			errText := a.Act.StartErr()
			restarting := a.Act.Starting()
			restartLabel := locales.ActionRestart()
			if restarting {
				restartLabel = locales.ActionRestarting()
			}
			copyLabel := locales.ActionCopy()
			if !a.su.startErrCopiedAt.IsZero() {
				copyLabel = locales.ActionCopied()
			}
			ui.Row().Key("account").Style(
				style.MinHeight(64), style.Padding(14, 16, 14, 16),
				style.Gap(14), style.Align(style.Start),
			).Children(func() {
				iconWell(36, adaptiveInk.BadSoft).Children(func() {
					ui.Icon(icWarn).Style(style.FontSize(16), style.TextColor(adaptiveInk.Bad))
				})
				ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(10)).Children(func() {
					ui.Column().Style(style.Width(style.Fill), style.Gap(3)).Children(func() {
						ui.Text("AMDL").Style(style.FontSize(13.5), style.FontWeight(600), style.SingleLine(true), style.Ellipsis("…"))
						if errText != "" {
							ui.Text(errText).Style(
								style.Width(style.Fill),
								style.FontSize(12),
								style.TextColor(adaptiveInk.Muted),
								style.LineHeight(1.45),
							)
						}
					})
					ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Wrap(true)).Children(func() {
						buttonRooms(buttonPlain, restartLabel, nil, restarting, locales.ActionRestart(), locales.ActionRestarting()).
							Style(style.Height(30)).
							OnClick(func() {
								a.Act.Reconnect()
								a.Sync()
							})
						buttonRooms(buttonPlain, copyLabel, nil, errText == "", locales.ActionCopy(), locales.ActionCopied()).
							Style(style.Height(30)).
							OnClick(func() {
								msg := a.Act.StartErr()
								if msg == "" {
									return
								}
								ui.Current().WriteClipboardThen(msg, func(err error) {
									if err != nil {
										return
									}
									now := c.Now()
									a.su.startErrCopiedAt = now
									a.Sync()
									c.After(1500*time.Millisecond, func() {
										if a.su.startErrCopiedAt.Equal(now) {
											a.su.startErrCopiedAt = time.Time{}
											a.Sync()
										}
									})
								})
							})
					})
				})
			})
		})
	case setupAccountReady:
		ui.Dynamic(func() {
			_ = a.sig.revSetup.Get()
			_ = a.sig.revServer.Get()
			_ = a.sig.revLogin.Get()
			_ = a.sig.revConfig.Get()
			_ = a.sig.appRuntime.Get()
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
				setupInfoRow("account", icServer, adaptiveInk.OKSoft, adaptiveInk.OK, locales.FieldGroupRemoteWrapper(), sub, true, func() {
					pill(pillOK, icCheck, locales.RemoteWrapperConnected())
				})
				return
			}
			sub := setup.AccountText(a.Store.Server.Accounts, regions)
			if w != nil && w.Remote != nil && w.Remote.Active && w.Remote.Ready && len(w.Remote.Regions) > 0 {
				sub += " · " + locales.RemoteWrapperExtraRegions(len(w.Remote.Regions))
			}
			setupInfoRow("account", icPerson, adaptiveInk.OKSoft, adaptiveInk.OK, title, sub, false, func() {
				pill(pillOK, icCheck, locales.StatusSignedIn())
			})
		})
	}
}

type signInCardFace int

const (
	signInFaceCredentials signInCardFace = iota
	signInFaceRemoteWrapper
	signInFaceCode
)

func (a *App) setupSignInCard() {
	c := ui.Current()
	f := &a.su
	faceFn := func() signInCardFace {
		_ = a.sig.revSetup.Get()
		_ = a.sig.revServer.Get()
		_ = a.sig.revLogin.Get()
		_ = a.sig.revConfig.Get()
		_ = a.sig.appRuntime.Get()
		if a.setupAccountMode() == setupAccountCode {
			return signInFaceCode
		}
		if f.remoteWrapperMode {
			return signInFaceRemoteWrapper
		}
		return signInFaceCredentials
	}
	contentFade := ui.NewAnimated(1, ui.Animation{
		Duration: 180 * time.Millisecond,
		Ease:     ui.EaseOut,
	})
	ui.Watch(faceFn, func(_, _ signInCardFace) {
		if !a.NoMotion && !c.Preferences().ReduceMotion {
			contentFade.Jump(0.25)
			contentFade.Set(1)
		}
	})

	startingFn := func() bool {
		_ = a.sig.revSetup.Get()
		_ = a.sig.revServer.Get()
		_ = a.sig.revLogin.Get()
		_ = a.sig.revConfig.Get()
		_ = a.sig.appRuntime.Get()
		return !a.localBackendReady()
	}

	card().Key("account").Style(
		style.Padding(0), style.Gap(0), style.Radius(radiusTile),
		style.BorderWidth(1), style.BorderColor(adaptiveInk.Line),
	).Children(func() {
		a.setupAnimatedHeight("setup-signin-clip", func() {
			ui.Column().Style(
				style.Width(style.Fill),
				style.Dynamic(func() style.Attr {
					if a.isPhone() {
						return style.Padding(16)
					}
					return style.Padding(20)
				}),
				style.Gap(12),
				ui.LiveOpacity(func() float32 { return contentFade.Get() }),
			).Children(func() {
				ui.Show(startingFn, func() {
					insetRow("setup-startup-status",
						style.Width(style.Fill),
						style.Gap(8),
						style.BorderWidth(1),
						style.BorderColor(adaptiveInk.Line),
						a.revealMotion(),
					).Children(func() {
						ui.Spinner().Style(style.FontSize(13), style.TextColor(adaptiveInk.Accent), style.NoShrink(true))
						ui.Text(locales.SetupStartingAMDL()).Style(
							style.FontSize(12),
							style.FontWeight(500),
							style.TextColor(adaptiveInk.Muted),
							style.SingleLine(true),
							style.Ellipsis("…"),
						)
					})
				})
				ui.DynamicOn(faceFn, func(face signInCardFace) {
					switch face {
					case signInFaceCode:
						a.setupCode()
					case signInFaceRemoteWrapper:
						a.setupRemoteWrapper()
					default:
						a.setupCredentials()
					}
					if face != signInFaceRemoteWrapper {
						a.loginErrorBlock(12, false, func() (string, string) {
							_ = a.sig.revSetup.Get()
							_ = a.sig.revServer.Get()
							_ = a.sig.revLogin.Get()
							_ = a.sig.revConfig.Get()
							_ = a.sig.appRuntime.Get()
							return a.Store.Login.Code, a.Store.Login.Err
						})
					}
				})
			})
		})
	})
}

func (a *App) setupCredentials() {
	f := &a.su.login
	l := &a.Store.Login
	f.ensureSignals()
	waitFn := func() bool {
		_ = a.sig.revSetup.Get()
		_ = a.sig.revServer.Get()
		_ = a.sig.revLogin.Get()
		_ = a.sig.revConfig.Get()
		_ = a.sig.appRuntime.Get()
		return a.waited(l.Busy, l.Since)
	}
	queuedFn := func() bool {
		_ = a.sig.revSetup.Get()
		_ = a.sig.revServer.Get()
		_ = a.sig.revLogin.Get()
		_ = a.sig.revConfig.Get()
		_ = a.sig.appRuntime.Get()
		return a.su.pendingSubmit == setupPendingLogin
	}
	submit := func() {
		u, p := f.userSig.Peek(), f.passSig.Peek()
		f.user, f.pass = u, p
		if u == "" || p == "" || l.Busy {
			return
		}
		if !a.localBackendReady() {
			a.su.pendingSubmit = setupPendingLogin
			a.Sync()
			return
		}
		a.startSetupLogin(u, p)
	}
	ui.Column().Style(style.Gap(10)).Children(func() {
		userBox, user := fieldBox("setup-apple-id", f.userSig, locales.AccountAppleID(), false)
		userBox.Style(style.Height(38), style.Width(style.Fill))
		user.OnChange(func() {
			f.user = f.userSig.Peek()
			a.su.clearPendingSubmit()
			a.Sync()
		}).OnSubmit(submit)
		user.Disabled(waitFn)

		box, pass := fieldBox("setup-password", f.passSig, locales.AccountPassword(), false)
		box.Style(style.Height(38), style.Width(style.Fill))
		pass.Password(true).OnChange(func() {
			f.pass = f.passSig.Peek()
			a.su.clearPendingSubmit()
			a.Sync()
		}).OnSubmit(submit)
		pass.Disabled(waitFn)

		ui.Row().Style(style.Gap(8), style.Wrap(true), style.Padding(4, 0, 0, 0)).Children(func() {
			ui.DynamicOn(func() int {
				if waitFn() {
					return 2
				}
				if queuedFn() {
					return 1
				}
				return 0
			}, func(state int) {
				text := locales.ActionLogIn()
				switch state {
				case 1:
					text = locales.SetupStartingEllipsis()
				case 2:
					text = locales.ActionLoggingIn()
				}
				buttonRooms(buttonPrimary, text, nil, false,
					locales.ActionLogIn(), locales.SetupStartingEllipsis(), locales.ActionLoggingIn(),
				).Disabled(func() bool {
					return f.userSig.Get() == "" || f.passSig.Get() == "" || waitFn() || queuedFn()
				}).Style(style.Grow(1), style.Height(40), style.Radius(radiusControl)).OnClick(submit)
			})
			ui.Show(func() bool { return waitFn() || queuedFn() }, func() {
				button(buttonPlain, locales.ActionCancel(), nil).Style(style.Height(40), style.Radius(radiusControl)).OnClick(func() {
					if a.su.pendingSubmit == setupPendingLogin {
						a.su.clearPendingSubmit()
						a.Sync()
						return
					}
					a.Store.CancelLogin()
					a.Sync()
				})
			})
		})
	})
}

const setupRemoteWrapperProbeKey = "setup.wrapper.address"

func (a *App) setupRemoteWrapper() {
	f := &a.su
	cf := &a.Store.Config
	f.ensureSignals()
	busyFn := func() bool {
		_ = a.sig.revSetup.Get()
		_ = a.sig.revServer.Get()
		_ = a.sig.revLogin.Get()
		_ = a.sig.revConfig.Get()
		_ = a.sig.appRuntime.Get()
		return f.rwSaving
	}
	readyFn := func() bool {
		_ = a.sig.revSetup.Get()
		_ = a.sig.revServer.Get()
		_ = a.sig.revLogin.Get()
		_ = a.sig.revConfig.Get()
		_ = a.sig.appRuntime.Get()
		return a.localBackendReady()
	}
	queuedFn := func() bool {
		_ = a.sig.revSetup.Get()
		_ = a.sig.revServer.Get()
		_ = a.sig.revLogin.Get()
		_ = a.sig.revConfig.Get()
		_ = a.sig.appRuntime.Get()
		return f.pendingSubmit == setupPendingRemoteWrapper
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
		if addr == "" || f.rwSaving {
			return
		}
		if !a.localBackendReady() {
			f.pendingSubmit = setupPendingRemoteWrapper
			f.rwErr = ""
			a.Sync()
			return
		}
		a.startRemoteWrapperConnect(addr, tok)
	}
	type rwTestVisual struct {
		state   int // 0=idle, 1=testing, 2=ok, 3=fail
		latency int64
		detail  string
		err     string
	}
	testVisualFn := func() rwTestVisual {
		_ = a.sig.revSetup.Get()
		_ = a.sig.revServer.Get()
		_ = a.sig.revLogin.Get()
		_ = a.sig.revConfig.Get()
		_ = a.sig.appRuntime.Get()
		p, ok := cf.Probes[setupRemoteWrapperProbeKey]
		if ok && p.Testing {
			return rwTestVisual{state: 1}
		}
		if ok && p.Done && p.Value == strings.TrimSpace(f.rwAddr) {
			if p.Succeeded {
				return rwTestVisual{state: 2, latency: p.LatencyMS, detail: p.Detail}
			}
			return rwTestVisual{state: 3, err: p.Err}
		}
		return rwTestVisual{state: 0}
	}
	testColorAnim := ui.Animate(&ui.Transition{
		Colors:    true,
		Animation: ui.Animation{Duration: 320 * time.Millisecond, Ease: ui.EaseOut},
	})

	ui.Column().Style(style.Gap(10)).Children(func() {
		renderURLAndTest := func(stacked bool) {
			urlBox, urlIn := fieldBox("setup-rw-addr", f.rwAddrSig, "https://wrapper.example.com", true)
			if stacked {
				urlBox.Style(style.Height(38), style.Width(style.Fill))
			} else {
				urlBox.Style(style.Height(38), style.Grow(1))
			}
			urlIn.OnChange(func() {
				f.rwAddr = f.rwAddrSig.Peek()
				f.rwErr = ""
				f.clearPendingSubmit()
				cf.ClearProbe(setupRemoteWrapperProbeKey)
				a.Sync()
			}).OnSubmit(submit)
			urlIn.Disabled(busyFn)

			testAttrs := []style.Attr{
				style.Height(38), style.MinWidth(88),
				style.Padding(0, 12, 0, 12), style.Gap(5),
				style.Radius(radiusControl), style.Align(style.Center), style.Justify(style.Center),
				style.Cursor(style.CursorPointer),
				style.BorderWidth(1),
				style.Background(func() style.Color {
					switch testVisualFn().state {
					case 1:
						return adaptiveInk.Raise2
					case 2:
						return adaptiveInk.OKSoft
					case 3:
						return adaptiveInk.BadSoft
					default:
						return adaptiveInk.Raise
					}
				}),
				style.BorderColor(func() style.Color {
					switch testVisualFn().state {
					case 2:
						return adaptiveInk.OK.Alpha(0.32)
					case 3:
						return adaptiveInk.Bad.Alpha(0.32)
					default:
						return adaptiveInk.Line2
					}
				}),
				style.TextColor(func() style.Color {
					switch testVisualFn().state {
					case 1:
						return adaptiveInk.Muted
					case 2:
						return adaptiveInk.OK
					case 3:
						return adaptiveInk.Bad
					default:
						return adaptiveInk.Fg
					}
				}),
				style.Hover(style.Opacity(0.9)),
				style.Disabled(style.Opacity(0.45)),
				testColorAnim,
			}
			if stacked {
				testAttrs = append(testAttrs, style.Width(style.Fill))
			} else {
				testAttrs = append(testAttrs, style.NoShrink(true))
			}
			testBtn := ui.ButtonBase().Key("setup-rw-test").Label(locales.ActionTest()).Style(testAttrs...).Disabled(func() bool {
				return strings.TrimSpace(f.rwAddrSig.Get()) == "" || busyFn() || testVisualFn().state == 1 || !readyFn()
			}).Tooltip(func() string {
				if !readyFn() {
					return locales.SetupWaitingForBackend()
				}
				v := testVisualFn()
				switch v.state {
				case 2:
					msg := strconv.FormatInt(v.latency, 10) + " ms"
					if v.detail != "" {
						msg += " · " + v.detail
					}
					return msg
				case 3:
					return v.err
				default:
					return ""
				}
			}).OnClick(runTest)
			testBtn.Children(func() {
				ui.DynamicOn(testVisualFn, func(v rwTestVisual) {
					switch v.state {
					case 1:
						ui.Text(locales.ActionTesting()).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(adaptiveInk.Muted), style.SingleLine(true))
					case 2:
						ui.Icon(icCheck).Style(style.FontSize(12), style.TextColor(adaptiveInk.OK), style.NoShrink(true))
						ui.Text(strconv.FormatInt(v.latency, 10)+" ms").Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(adaptiveInk.OK), style.SingleLine(true))
					case 3:
						ui.Icon(icCross).Style(style.FontSize(12), style.TextColor(adaptiveInk.Bad), style.NoShrink(true))
						ui.Text(locales.ActionTestFailed()).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(adaptiveInk.Bad), style.SingleLine(true))
					default:
						ui.Text(locales.ActionTest()).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(adaptiveInk.Fg), style.SingleLine(true))
					}
				})
			})
		}

		ui.DynamicOn(a.isPhone, func(phone bool) {
			if phone {
				ui.Column().Style(style.Width(style.Fill), style.Gap(8)).Children(func() {
					renderURLAndTest(true)
				})
				return
			}
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				renderURLAndTest(false)
			})
		})

		tokShown := ui.NewSignal(false)
		tokBox, tokIn := fieldBoxSecret("setup-rw-token", f.rwTokenSig, tokShown, locales.SetupRemoteWrapperTokenPlaceholder(), true)
		tokBox.Style(style.Height(38), style.Width(style.Fill))
		tokIn.OnChange(func() {
			f.rwToken = f.rwTokenSig.Peek()
			f.rwErr = ""
			f.clearPendingSubmit()
			cf.ClearProbe(setupRemoteWrapperProbeKey)
			a.Sync()
		}).OnSubmit(submit)
		tokIn.Disabled(busyFn)

		ui.Row().Style(style.Gap(8), style.Wrap(true), style.Width(style.Fill), style.Padding(4, 0, 0, 0)).Children(func() {
			ui.DynamicOn(func() int {
				if busyFn() {
					return 2
				}
				if queuedFn() {
					return 1
				}
				return 0
			}, func(state int) {
				text := locales.ActionConnect()
				switch state {
				case 1:
					text = locales.SetupStartingEllipsis()
				case 2:
					text = locales.ActionConnecting()
				}
				buttonRooms(buttonPrimary, text, nil, false,
					locales.ActionConnect(), locales.SetupStartingEllipsis(), locales.ActionConnecting(),
				).Disabled(func() bool {
					return strings.TrimSpace(f.rwAddrSig.Get()) == "" || busyFn() || queuedFn()
				}).Style(style.Grow(1), style.Height(40), style.Radius(radiusControl)).OnClick(submit)
			})
			ui.Show(queuedFn, func() {
				button(buttonPlain, locales.ActionCancel(), nil).Style(style.Height(40), style.Radius(radiusControl)).OnClick(func() {
					f.clearPendingSubmit()
					a.Sync()
				})
			})
		})

		ui.DynamicOn(func() string {
			_ = a.sig.revSetup.Get()
			_ = a.sig.revServer.Get()
			_ = a.sig.revLogin.Get()
			_ = a.sig.revConfig.Get()
			_ = a.sig.appRuntime.Get()
			if f.rwErr != "" {
				return f.rwErr
			}
			if v := testVisualFn(); v.state == 3 {
				return v.err
			}
			return ""
		}, func(errText string) {
			if errText == "" {
				return
			}
			ui.Row().Style(style.Gap(5), style.Align(style.Center), style.Width(style.Fill)).Children(func() {
				ui.Icon(icCross).Style(style.FontSize(12), style.TextColor(adaptiveInk.Bad), style.NoShrink(true))
				ui.Text(errText).Style(style.FontSize(12), style.TextColor(adaptiveInk.Bad), style.LineHeight(1.4), style.Grow(1), style.MinWidth(0))
			})
		})
	})
}

func (a *App) setupCode() {
	f := &a.su.login
	l := &a.Store.Login
	f.ensureSignals()
	waitFn := func() bool {
		_ = a.sig.revSetup.Get()
		_ = a.sig.revServer.Get()
		_ = a.sig.revLogin.Get()
		_ = a.sig.revConfig.Get()
		_ = a.sig.appRuntime.Get()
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
		box, in := fieldBox("setup-code", f.codeSig, locales.AccountSixDigitCode(), true)
		box.Style(style.Height(40), style.Width(style.Fill))
		in.OnChange(func() {
			f.code = f.codeSig.Peek()
			a.Sync()
		}).OnSubmit(submit)
		in.Disabled(waitFn)

		ui.Row().Style(style.Gap(8), style.Wrap(true), style.Padding(4, 0, 0, 0)).Children(func() {
			ui.DynamicOn(waitFn, func(wait bool) {
				text := locales.ActionVerify()
				if wait {
					text = locales.ActionVerifying()
				}
				button(buttonPrimary, text, nil).Disabled(func() bool {
					return !sixDigits(f.codeSig.Get()) || waitFn()
				}).Style(style.Grow(1), style.MinWidth(120), style.Height(40), style.Radius(radiusControl)).OnClick(submit)
				again := locales.ActionStartOver()
				if wait {
					again = locales.ActionCancel()
				}
				buttonRooms(buttonPlain, again, nil, false, locales.ActionStartOver(), locales.ActionCancel()).Style(style.Height(40), style.Radius(radiusControl)).OnClick(func() {
					a.Store.CancelLogin()
					f.code = ""
					f.codeSig.Set("")
					a.Sync()
				})
			})
		})
	})
}

func (a *App) setupFolderCard(appliedFn func() bool) {
	card().Style(
		style.Padding(0), style.Gap(0), style.Radius(radiusTile),
		style.BorderWidth(1), style.BorderColor(adaptiveInk.Line),
	).Children(func() {
		a.folderRow(appliedFn)
	})
}

// folderRow is where downloads go and the room left there, as the running
// backend reports it. In browser standalone mode it binds directly to the
// browser's File System Access folder picker (or ZIP export fallback).
func (a *App) folderRow(appliedFn func() bool) {
	if a.BrowserFiles != nil {
		a.browserSetupFolderRow(a.BrowserFiles)
		return
	}
	title := locales.SetupDownloads()
	type folderRowKey struct {
		path  string
		state setup.State
		text  string
	}
	ui.DynamicOn(func() folderRowKey {
		_ = a.sig.revSetup.Get()
		_ = a.sig.revServer.Get()
		_ = a.sig.revLogin.Get()
		_ = a.sig.revConfig.Get()
		_ = a.sig.appRuntime.Get()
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
			setupInfoRow("folder", icDisk, adaptiveInk.Wash, adaptiveInk.Muted, title, fk.text, true, nil)
			return
		}
		wellBg, icColor := adaptiveInk.Wash, adaptiveInk.Muted
		if fk.state == setup.Failed {
			wellBg, icColor = adaptiveInk.BadSoft, adaptiveInk.Bad
		}
		setupInfoRow("folder", icDisk, wellBg, icColor, title, fk.text, false, func() {
			button(buttonGhost, locales.ActionChangeEllipsis(), nil).Style(style.Height(30)).OnClick(func() {
				a.Act.ChooseFolder(fk.path, func(dir string) {
					a.Store.SetConfig("download.downloads_dir", dir)
					a.Sync()
				})
			})
		})
	})
}

func (a *App) browserSetupFolderRow(files *BrowserFiles) {
	title := locales.SetupDownloads()
	if files.Watch == nil {
		setupInfoRow("folder", icDisk, adaptiveInk.Wash, adaptiveInk.Muted, title, locales.BrowserFilesUnavailable(), false, nil)
		return
	}
	c := ui.Current()
	status := files.watchStatus()
	if files.operation == nil {
		files.operation = ui.NewSignal(browserFileOperation{})
	}
	op := files.operation
	busy := func() bool { return op.Get().busy }
	run := func(action func(func(error))) func() {
		return func() {
			if action == nil || op.Peek().busy {
				return
			}
			op.Set(browserFileOperation{busy: true})
			action(func(err error) {
				c.Post(func() {
					var result browserFileOperation
					if err != nil {
						result.failure = err.Error()
					}
					op.Set(result)
				})
			})
		}
	}
	type browserFolderKey struct {
		supported bool
		state     string
		text      string
		failed    bool
	}
	ui.DynamicOn(func() browserFolderKey {
		s := status.Get()
		o := op.Get()
		failed := o.failure != "" || s.MirrorError != "" || s.ZipError != ""
		text := s.help()
		if o.failure != "" {
			text = locales.BrowserFilesFailed()
		}
		return browserFolderKey{
			supported: s.Supported,
			state:     s.State,
			text:      text,
			failed:    failed,
		}
	}, func(fk browserFolderKey) {
		wellBg, icColor := adaptiveInk.Wash, adaptiveInk.Muted
		if fk.failed {
			wellBg, icColor = adaptiveInk.BadSoft, adaptiveInk.Bad
		} else if fk.state == "granted" {
			wellBg, icColor = adaptiveInk.OKSoft, adaptiveInk.OK
		}
		var right func()
		if fk.supported {
			right = func() {
				ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
					if fk.state == "prompt" {
						button(buttonPlain, locales.BrowserFilesResume(), nil).
							Style(style.Height(30), style.Padding(0, 10)).
							Disabled(busy).
							OnClick(run(files.Resume))
					}
					label := locales.BrowserFilesChoose()
					if fk.state == "granted" || fk.state == "prompt" {
						label = locales.FieldConfirmFolderVerb()
					}
					buttonRooms(buttonGhost, label, nil, false, locales.BrowserFilesChoose(), locales.FieldConfirmFolderVerb()).
						Style(style.Height(30), style.Padding(0, 10)).
						Disabled(busy).
						OnClick(run(files.Pick))
				})
			}
		}
		setupInfoRow("folder", icDisk, wellBg, icColor, title, fk.text, false, right)
	})
}

package ui

import (
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/region"
	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/format"
)

// accountSwitchWidth is the room of each switch column of the account
// list, its heading's included.
const accountSwitchWidth = 104

// accountLabel names an account: its Apple ID and region, either alone, or
// its id when the backend knows neither yet.
func accountLabel(a client.Account) string { return region.Label(a.Name, a.Region, a.ID) }

// openAccountDevicesForJob jumps to Settings → Account and opens the Manage
// Devices modal for the account implicated by a failed download (when one can
// be identified), so the user can unbind unused devices or re-authenticate and
// auto-reopen the device list in one guided flow.
func (a *App) openAccountDevicesForJob(j *store.Job, acctHint string) {
	a.GoSettings("account")
	if acc, ok := a.pickAccountForDeviceIssue(j, acctHint); ok {
		a.Store.OpenDeviceSlots(acc.ID, accountLabel(acc), acc.Name)
	}
	a.Sync()
}

func (a *App) pickAccountForDeviceIssue(j *store.Job, acctHint string) (client.Account, bool) {
	accts := a.Store.Server.Accounts
	if len(accts) == 0 {
		return client.Account{}, false
	}
	if acctHint != "" {
		for token := range strings.SplitSeq(acctHint, ",") {
			want := strings.TrimSpace(token)
			if want == "" {
				continue
			}
			for _, acc := range accts {
				if acc.State != client.AccountActive {
					continue
				}
				if strings.EqualFold(acc.Name, want) || strings.EqualFold(acc.ID, want) {
					return acc, true
				}
			}
		}
	}
	sf := ""
	if j != nil {
		sf = strings.TrimSpace(j.Storefront)
	}
	if sf != "" {
		for _, pred := range []func(client.Account) bool{
			func(acc client.Account) bool { return acc.DeviceLimitReached },
			func(acc client.Account) bool { return acc.NeedsLogin },
			func(client.Account) bool { return true },
		} {
			for _, acc := range accts {
				if acc.State == client.AccountActive && strings.EqualFold(acc.Region, sf) && pred(acc) {
					return acc, true
				}
			}
		}
	}
	for _, pred := range []func(client.Account) bool{
		func(acc client.Account) bool { return acc.DeviceLimitReached },
		func(acc client.Account) bool { return acc.NeedsLogin },
	} {
		for _, acc := range accts {
			if acc.State == client.AccountActive && pred(acc) {
				return acc, true
			}
		}
	}
	return client.Account{}, false
}

// accountList is the wrapper's accounts, the default first: each with its
// state, its library sync and Apple library switches, and in its menu Make
// default and Remove. canToggleAdd offers Add account / Cancel sign-in, which
// smoothly expands or collapses the inline login drawer inside this same card.
func (a *App) accountList(k *Tokens, canToggleAdd func() bool) {
	f := &a.set.login
	l := &a.Store.Login
	sv := &a.Store.Server

	inlineOpen := func() bool {
		_ = a.sig.rev.Get()
		w := sv.Wrapper
		if w == nil {
			return false
		}
		st := accountState(w, sv.WrapperErr)
		adding := f.adding && w.LoginSupported && !st.signIn
		return adding || l.LoginID != "" || l.Err != ""
	}
	isAdding := func() bool {
		_ = a.sig.rev.Get()
		w := sv.Wrapper
		if w == nil {
			return false
		}
		st := accountState(w, sv.WrapperErr)
		return (f.adding && w.LoginSupported && !st.signIn) || l.LoginID != ""
	}

	initOpen := ui.Untrack(inlineOpen)
	initProg := float32(0)
	if initOpen {
		initProg = 1
	}
	drawerProg := ui.NewAnimated(initProg, ui.Animation{
		Spring: ui.SpringOptions{Duration: 280 * time.Millisecond},
	})
	ui.Watch(inlineOpen, func(open, _ bool) {
		if open {
			drawerProg.Set(1)
		} else {
			drawerProg.Set(0)
		}
	})

	ui.Column().Key("account-list").Style(style.Padding(4, 0), style.Radius(radiusCard), style.Background(k.Raise)).Children(func() {
		ui.Column().Style(style.Width(style.Fill), style.Padding(0, padCard)).Children(func() {
			ui.Column().Key("account-rows").Style(style.Width(style.Fill)).Dividers(style.Rule{Width: 1, Color: k.Line}).Children(func() {
				ui.Row().Key("account-head").Style(style.Height(44), style.Gap(12), style.Align(style.Center)).Children(func() {
					ui.Show(canToggleAdd, func() {
						addLbl := locales.AccountAdd()
						cancelLbl := locales.AccountCancelSignIn()
						ui.DynamicOn(isAdding, func(adding bool) {
							if adding {
								buttonRoom(k, buttonPlain, cancelLbl, addLbl, icCross, false).OnClick(func() {
									a.cancelAccountAdd()
								})
								return
							}
							buttonRoom(k, buttonPlain, addLbl, cancelLbl, icPlus, false).OnClick(func() {
								f.ensureSignals()
								f.adding, f.user, f.pass, f.code = true, "", "", ""
								f.userSig.Set("")
								f.passSig.Set("")
								f.codeSig.Set("")
								l.Err, l.Code = "", ""
								a.Sync()
							})
						})
					})
					ui.Spacer()
					for _, h := range []struct{ title, tip string }{
						{locales.AccountLibrarySync(), locales.AccountLibrarySyncTip()},
						{locales.AccountAppleLibrary(), locales.AccountAppleLibraryTip()},
					} {
						ui.Text(h.title).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(k.Faint), style.Width(accountSwitchWidth), style.TextAlign(style.Center), style.SingleLine(true)).Tooltip(h.tip)
					}
					ui.Box().Style(style.Width(28), style.Height(28))
				})
				// Pass only stable account IDs so toggling LibrarySync/AppleLibrary
				// updates switches in place with ui.Snappy instead of remounting rows.
				ui.For(func() []string {
					_ = a.sig.rev.Get()
					list := a.Store.Server.Accounts
					ids := make([]string, len(list))
					for i := range list {
						ids[i] = list[i].ID
					}
					return ids
				}, func(id string) string {
					return id
				}, func(id string) {
					a.accountListRow(k, id, func() bool {
						return canToggleAdd() && !isAdding()
					})
				})
			})
			ui.DynamicOn(func() string {
				_ = a.sig.rev.Get()
				var hasNeedsLogin bool
				for _, acc := range a.Store.Server.Accounts {
					if acc.State != client.AccountActive {
						continue
					}
					if acc.DeviceLimitReached {
						return "device_limit"
					}
					if acc.NeedsLogin {
						hasNeedsLogin = true
					}
				}
				if hasNeedsLogin {
					return "needs_login"
				}
				return ""
			}, func(kind string) {
				if kind == "" {
					return
				}
				msg := locales.AccountNoticeNeedsLogin()
				if kind == "device_limit" {
					msg = locales.AccountNoticeDeviceLimit()
				}
				ui.Row().Key("account-issue-hint").Style(
					style.Width(style.Fill), style.Padding(10, 0), style.Gap(8),
					style.Align(style.Center),
					style.BorderColor(k.Line), style.BorderWidth(1, 0, 0, 0),
				).Children(func() {
					ui.Icon(icWarn).Style(style.FontSize(14), style.TextColor(k.Warn), style.NoShrink(true))
					ui.Text(msg).Style(style.FontSize(12), style.TextColor(k.Muted), style.LineHeight(1.45), style.Grow(1), style.Shrink(1), style.MinWidth(0))
				})
			})
		})
		ui.Show(func() bool {
			return inlineOpen() || drawerProg.Get() > 0.005
		}, func() {
			var innerSize ui.Reader[ui.Size]
			var measuredH float32
			clip := ui.Column().Key("account-inline-login").Style(
				style.Overflow(style.Clip),
				style.Width(style.Fill),
				style.Height(func() style.Length {
					open := inlineOpen()
					if open && innerSize != nil {
						if cur := innerSize.Get().Height; cur > 0 {
							measuredH = cur
						}
					}
					p := drawerProg.Get()
					if p < 0 {
						p = 0
					}
					if p > 1 {
						p = 1
					}
					if p >= 0.999 && open {
						return style.Auto
					}
					h := measuredH
					if h <= 0 && innerSize != nil {
						h = innerSize.Get().Height
					}
					if h <= 0 {
						h = 57
					}
					return style.Px(h * p)
				}),
			)
			clip.Children(func() {
				inner := ui.Column().Style(
					style.Width(style.Fill),
					style.NoShrink(true),
					style.Padding(0, padCard),
				)
				innerSize = inner.Size()
				inner.Children(func() {
					// Own the top hairline inside the clipped drawer so it fades
					// smoothly with drawerProg rather than lingering at full
					// opacity near the card's bottom edge and popping on unmount.
					ui.Box().Key("account-inline-divider").Style(
						style.Width(style.Fill),
						style.Height(1),
						style.Background(k.Line),
						ui.LiveOpacity(func() float32 {
							return smoothstep(0.12, 0.55, drawerProg.Get())
						}),
					)
					ui.Column().Style(
						style.Width(style.Fill),
						style.Padding(12, 0, 12, 0),
						style.Gap(10),
						ui.LiveOpacity(func() float32 {
							return smoothstep(0.15, 0.80, drawerProg.Get())
						}),
					).Children(func() {
						a.accountInlineLoginBody(k)
					})
				})
			})
		})
	})
}

func (a *App) accountListRow(k *Tokens, id string, canAdd func() bool) {
	s := a.Store
	lookup := func() (acc client.Account, isDefault bool) {
		_ = a.sig.rev.Get()
		list := s.Server.Accounts
		for i := range list {
			if list[i].ID == id {
				return list[i], i == 0 && len(list) > 1
			}
		}
		return client.Account{ID: id}, false
	}
	initAcc := ui.Untrack(func() client.Account { acc, _ := lookup(); return acc })
	canCheckSub := func(acc client.Account) bool {
		return acc.State == client.AccountActive && !acc.NeedsLogin
	}
	if canCheckSub(initAcc) {
		ui.Current().Post(func() {
			s.EnsureAccountSubscription(id, false)
		})
	}
	ui.Watch(func() bool {
		acc, _ := lookup()
		return canCheckSub(acc)
	}, func(ready, wasReady bool) {
		if ready && !wasReady {
			s.EnsureAccountSubscription(id, false)
		}
	})
	syncSig := ui.NewSignal(initAcc.LibrarySync)
	appleSig := ui.NewSignal(initAcc.AppleLibrary)
	ui.Watch(func() [2]bool {
		acc, _ := lookup()
		return [2]bool{acc.LibrarySync, acc.AppleLibrary}
	}, func(v, _ [2]bool) {
		syncSig.Set(v[0])
		appleSig.Set(v[1])
	})

	ui.Row().Key("account-"+id).Style(style.Height(52), style.Gap(12), style.Align(style.Center)).Children(func() {
		statusFn := func() (dot style.Color, state string, fg style.Color) {
			acc, _ := lookup()
			dot, state, fg = k.OK, locales.AccountStatusActive(), k.Fg
			switch {
			case acc.State != client.AccountActive:
				dot, state, fg = k.Faint, locales.AccountStatusMissing(), k.Muted
			case acc.DeviceLimitReached:
				dot, state = k.Warn, locales.AccountStatusDeviceLimit()
			case acc.NeedsLogin:
				dot, state = k.Warn, locales.AccountStatusNeedsLogin()
			}
			return dot, state, fg
		}
		stateText := func() string {
			_, st, _ := statusFn()
			return st
		}
		ui.Box().Label(stateText).Tooltip(stateText).Style(
			style.Width(8), style.Height(8), style.Radius(radiusFull), style.NoShrink(true),
			style.Background(func() style.Color {
				dot, _, _ := statusFn()
				return dot
			}),
		)
		ui.Row().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(8), style.Align(style.Center)).Children(func() {
			ui.Text(func() string {
				acc, _ := lookup()
				return accountLabel(acc)
			}).Style(
				style.FontSize(13), style.FontWeight(600),
				style.TextColor(func() style.Color {
					_, _, fg := statusFn()
					return fg
				}),
				style.SingleLine(true), style.Ellipsis("…"), style.Shrink(1), style.MinWidth(0),
				style.Dynamic(func() style.Attr {
					acc, _ := lookup()
					if acc.Name == "" && acc.Region == "" {
						return style.Of(style.Font(MonoFont), style.FontSize(12))
					}
					return style.Of()
				}),
			)
			ui.Show(func() bool {
				_, isDef := lookup()
				return isDef
			}, func() {
				chip(k, locales.AccountDefault(), style.Color{}).Style(style.NoShrink(true))
			})
			ui.DynamicOn(func() string {
				_ = a.sig.rev.Get()
				st := s.AccountSubs[id]
				if st.Sub == nil {
					return ""
				}
				if st.Sub.Active != nil {
					if *st.Sub.Active {
						return "active"
					}
					if strings.EqualFold(st.Sub.State, "expired") {
						return "expired"
					}
					return "inactive"
				}
				return ""
			}, func(subKind string) {
				if subKind == "" {
					return
				}
				var label string
				var color style.Color
				switch subKind {
				case "active":
					label, color = locales.AccountSubActive(), k.OK
				case "expired":
					label, color = locales.AccountSubExpired(), k.Bad
				default:
					label, color = locales.AccountSubInactive(), k.Warn
				}
				c := chip(k, label, color).Style(style.NoShrink(true))
				if st := s.AccountSubs[id]; st.Sub != nil && st.Sub.ExpiresAt != nil {
					c.Tooltip(locales.AccountSubExpiresTip(st.Sub.ExpiresAt.Local().Format("2006-01-02")))
				}
			})
			ui.Show(func() bool {
				acc, _ := lookup()
				return acc.State == client.AccountActive && (acc.DeviceLimitReached || acc.NeedsLogin)
			}, func() {
				button(k, buttonPlain, locales.AccountManageDevices(), nil).Label(func() string {
					acc, _ := lookup()
					return locales.AccountManageDevicesFor(accountLabel(acc))
				}).OnClick(func() {
					acc := ui.Untrack(func() client.Account { acc, _ := lookup(); return acc })
					s.OpenDeviceSlots(id, accountLabel(acc), acc.Name)
					a.Sync()
				})
			})
			ui.Show(func() bool {
				acc, _ := lookup()
				return acc.NeedsLogin && canAdd()
			}, func() {
				button(k, buttonPlain, locales.AccountLogInAgain(), nil).Label(func() string {
					acc, _ := lookup()
					return locales.AccountLogInAgainLabel(accountLabel(acc))
				}).OnClick(func() {
					acc := ui.Untrack(func() client.Account { acc, _ := lookup(); return acc })
					a.set.login.adding, a.set.login.user = true, acc.Name
					if a.set.login.userSig != nil {
						a.set.login.userSig.Set(acc.Name)
					}
					a.Sync()
				})
			})
		})
		ui.Row().Style(style.Width(accountSwitchWidth), style.Justify(style.Center)).Children(func() {
			toggle(k, "sync-"+id, syncSig, locales.AccountLibrarySyncFor(accountLabel(initAcc))).
				Label(func() string {
					acc, _ := lookup()
					return locales.AccountLibrarySyncFor(accountLabel(acc))
				}).
				OnChange(func() {
					next := syncSig.Peek()
					if next && a.shouldGuideAccountLibrarySync(id) {
						syncSig.Set(false)
						a.openSyncGuide(syncGuideFromAccount, id)
						return
					}
					s.SetAccountLibrarySync(id, next)
					a.Sync()
				})
		})
		ui.Row().Style(style.Width(accountSwitchWidth), style.Justify(style.Center)).Children(func() {
			toggle(k, "apple-"+id, appleSig, locales.AccountAppleLibraryFor(accountLabel(initAcc))).
				Label(func() string {
					acc, _ := lookup()
					return locales.AccountAppleLibraryFor(accountLabel(acc))
				}).
				OnChange(func() {
					s.SetAccountAppleLibrary(id, appleSig.Peek())
					a.Sync()
				})
		})
		moreHot := ui.NewSignal(false)
		more := ui.ButtonBase().Key("more-"+id).Label(func() string {
			acc, _ := lookup()
			return locales.AccountMoreActionsFor(accountLabel(acc))
		}).Style(
			style.Width(28), style.Height(28), style.Radius(radiusControl),
			style.Align(style.Center), style.Justify(style.Center),
			style.Cursor(style.CursorPointer),
			style.Hover(style.Background(k.Track)),
		)
		more.OnHover(func(in bool) { moreHot.Set(in) })
		more.PopoverMenuButton(func(m *ui.Menu) {
			acc := ui.Untrack(func() client.Account { acc, _ := lookup(); return acc })
			name := accountLabel(acc)
			first := acc.Default || acc.Position == 0
			if !first {
				m.Item(locales.AccountMakeDefault()).OnClick(func() {
					s.SetDefaultAccount(id)
					a.Sync()
				})
				m.Separator()
			}
			if acc.State == client.AccountActive {
				m.Item(locales.AccountManageDevicesEllipsis()).OnClick(func() {
					s.OpenDeviceSlots(id, name, acc.Name)
					a.Sync()
				})
				m.Separator()
			}
			m.Item(locales.AccountRemoveEllipsis()).OnClick(func() {
				a.openConfirm(&pendingChange{open: true, danger: true, verb: locales.ActionRemove(),
					title: locales.AccountRemoveTitle(name),
					body:  locales.AccountRemoveBody(),
					apply: func() { s.DeleteAccount(id, name) },
				})
			})
		})
		more.Children(func() {
			ui.Icon(icMore).Style(style.FontSize(16), style.TextColor(func() style.Color {
				if moreHot.Get() {
					return k.Fg
				}
				return k.Faint
			}))
		})
	})
}

// syncShown are the library sync's entries a view shows: those of the
// accounts whose switch is on, or the one account there is.
func syncShown(l *client.LibrarySync) []client.LibrarySyncAccount {
	if l == nil {
		return nil
	}
	if len(l.Accounts) == 1 {
		return l.Accounts
	}
	var on []client.LibrarySyncAccount
	for _, e := range l.Accounts {
		if e.Enabled {
			on = append(on, e)
		}
	}
	return on
}

// syncText is an account's last pass of the library sync in a few words.
func syncText(e client.LibrarySyncAccount) string {
	switch {
	case e.LastError != "":
		return e.LastError
	case e.LastPollAt == nil:
		return locales.AccountNotPolledYet()
	case e.LastSubmitted == 0:
		return locales.AccountLastPassNothing(format.Clock(*e.LastPollAt))
	}
	return locales.AccountLastPassQueued(format.Clock(*e.LastPollAt), locales.CountAlbums(e.LastSubmitted))
}

// syncLabel names a library sync entry's account.
func syncLabel(e client.LibrarySyncAccount) string {
	return region.Label(e.Name, e.Region, e.AccountID)
}

// syncAccounts is the library sync section's line per account, with Start
// over for one that has seen albums; one account has only Start over.
func (a *App) syncAccounts(k *Tokens) {
	ui.DynamicOn(func() string {
		_ = a.sig.rev.Get()
		shown := syncShown(a.Store.Server.Sync)
		var sb strings.Builder
		for _, e := range shown {
			sb.WriteString(e.AccountID)
			sb.WriteByte(':')
			sb.WriteString(syncLabel(e))
			sb.WriteByte(':')
			sb.WriteString(syncText(e))
			sb.WriteByte(':')
			if e.AnchorSize > 0 {
				sb.WriteByte('1')
			} else {
				sb.WriteByte('0')
			}
			sb.WriteByte(':')
			sb.WriteString(e.LastError)
			sb.WriteByte(';')
		}
		return sb.String()
	}, func(sig string) {
		if sig == "" {
			return
		}
		shown := syncShown(a.Store.Server.Sync)
		startOver := func(e client.LibrarySyncAccount) {
			id := e.AccountID
			body := locales.AccountSyncResetBody()
			if len(shown) > 1 {
				body = locales.AccountSyncResetAccountBody(syncLabel(e))
			}
			a.openConfirm(&pendingChange{open: true,
				title: locales.AccountSyncResetTitle(), verb: locales.ActionStartOver(), danger: true,
				body:  body,
				apply: func() { a.Store.ResetLibrarySync(id) },
			})
		}
		if len(shown) == 1 {
			if e := shown[0]; e.AnchorSize > 0 {
				actionRow(k, locales.AccountSyncResetDesc(), locales.AccountSyncResetBtn(), func() { startOver(e) })
			}
			return
		}
		if len(shown) == 0 {
			return
		}
		ui.Column().Key("sync-accounts").Style(style.Padding(4, padCard), style.Radius(radiusCard), style.Background(k.Raise)).Dividers(style.Rule{Width: 1, Color: k.Line}).Children(func() {
			for _, entry := range shown {
				e := entry
				ui.Row().Key("sync-"+e.AccountID).Style(style.Height(48), style.Gap(12), style.Align(style.Center)).Children(func() {
					ui.Text(syncLabel(e)).Style(style.FontSize(13), style.FontWeight(600), style.SingleLine(true), style.Ellipsis("…"), style.Shrink(1), style.MinWidth(0))
					col := k.Muted
					if e.LastError != "" {
						col = k.Bad
					}
					ui.Text(syncText(e)).Style(style.FontSize(12), style.TextColor(col), style.Grow(1), style.Basis(0), style.MinWidth(0), style.TextAlign(style.End), style.SingleLine(true), style.Ellipsis("…"))
					// Every row keeps the button's room, so the lines end in a
					// column.
					anchored := e.AnchorSize > 0
					b := buttonOff(k, buttonGhost, locales.ActionStartOverEllipsis(), nil, !anchored).Label(locales.AccountStartOverFor(syncLabel(e)))
					if !anchored {
						b.Style(style.Invisible(true))
					} else {
						b.OnClick(func() { startOver(e) })
					}
				})
			}
		})
	})
}

// syncFoot is the library sync tile's last line: one account's last pass,
// or, of several, the first error, else the latest pass and what they
// queued in it.
func syncFoot(shown []client.LibrarySyncAccount) string {
	switch len(shown) {
	case 0:
		return locales.AccountSyncOffAll()
	case 1:
		return syncText(shown[0])
	}
	var last *time.Time
	queued := 0
	for _, e := range shown {
		if e.LastError != "" {
			return syncLabel(e) + ": " + e.LastError
		}
		if e.LastPollAt != nil && (last == nil || e.LastPollAt.After(*last)) {
			last = e.LastPollAt
		}
		queued += e.LastSubmitted
	}
	n := locales.CountAccounts(len(shown))
	switch {
	case last == nil:
		return locales.AccountSyncCountNotPolled(n)
	case queued == 0:
		return locales.AccountSyncCountNothing(n, format.Clock(*last))
	}
	return locales.AccountSyncCountQueued(n, format.Clock(*last), locales.CountAlbums(queued))
}

package ui

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/locales"
)

type wrapperConnectState struct {
	req          WrapperConnectRequest
	open         bool
	busy         bool
	ticketBurned bool
	errMsg       string
	seq          uint64
}

// OpenWrapperConnect opens the confirmation dialog for a validated
// amdl://wrapper/connect request without performing any network I/O.
func (a *App) OpenWrapperConnect(req WrapperConnectRequest) {
	a.ensureSignals()
	var nextSeq uint64 = 1
	if a.wrapperConnect != nil {
		nextSeq = a.wrapperConnect.seq + 1
	}
	a.wrapperConnect = &wrapperConnectState{
		req:  req,
		open: true,
		seq:  nextSeq,
	}
	a.Sync()
}

// CloseWrapperConnect dismisses the remote wrapper connect confirmation dialog
// and invalidates any in-flight redemption callback.
func (a *App) CloseWrapperConnect() {
	if a.wrapperConnect == nil || !a.wrapperConnect.open {
		return
	}
	a.wrapperConnect.open = false
	a.wrapperConnect.busy = false
	a.wrapperConnect.seq++
	a.Sync()
}

func (a *App) currentRemoteWrapperHost() string {
	var raw string
	if a.Store != nil {
		if w := a.Store.Server.Wrapper; w != nil && w.Remote != nil && w.Remote.Configured && strings.TrimSpace(w.Remote.Address) != "" {
			raw = w.Remote.Address
		} else if v := strings.TrimSpace(valueText(a.Store.Config.Value("wrapper.address"))); v != "" {
			raw = v
		}
	}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if u, err := url.Parse(raw); err == nil && u.Host != "" {
		return u.Host
	}
	return raw
}

func (a *App) wrapperConnectBackendReady() bool {
	if a.Store == nil || a.Store.Client() == nil {
		return false
	}
	if a.Act != nil && (a.Act.Starting() || a.Act.StartErr() != "") {
		return false
	}
	return true
}

func wrapperRedeemErrorText(res WrapperRedeemResult) string {
	switch res.HTTPStatus {
	case http.StatusGone:
		return locales.WrapperConnectErrExpired()
	case http.StatusForbidden:
		return locales.WrapperConnectErrForbidden()
	case http.StatusTooManyRequests:
		return locales.WrapperConnectErrRateLimited()
	case http.StatusBadRequest:
		return locales.WrapperConnectErrBadRequest()
	default:
		if msg := strings.TrimSpace(res.Err); msg != "" {
			return msg
		}
		return locales.WrapperConnectInvalidLink()
	}
}

func (a *App) confirmWrapperConnect() {
	st := a.wrapperConnect
	if st == nil || !st.open || st.busy || st.ticketBurned {
		return
	}
	if !a.wrapperConnectBackendReady() {
		return
	}
	req := st.req
	st.busy = true
	st.errMsg = ""
	st.seq++
	seq := st.seq
	a.Sync()

	saveToken := func(token string) {
		// Always persist the user-confirmed req.Server (same-origin pinned).
		a.Store.SetRemoteWrapper(req.Server, token, func(errMsg string) {
			if a.wrapperConnect == nil || a.wrapperConnect.seq != seq || !a.wrapperConnect.open {
				return
			}
			a.wrapperConnect.busy = false
			if errMsg != "" {
				a.wrapperConnect.errMsg = errMsg
				a.Sync()
				return
			}
			a.wrapperConnect.open = false
			// Clear stale manual drafts and let Setup transition straight to ready.
			if a.set.edit.text != nil {
				delete(a.set.edit.text, "wrapper.address")
				delete(a.set.edit.text, "wrapper.token")
			}
			a.su.forceSignIn = false
			a.su.remoteWrapperMode = false
			a.su.rwErr = ""
			a.Store.AccountNotice(locales.WrapperConnectSuccess(req.Host), false)
			a.Sync()
		})
	}

	if req.Ticket != "" {
		if a.Act == nil {
			st.busy = false
			st.errMsg = locales.StoreNotConnected()
			a.Sync()
			return
		}
		a.Act.RedeemWrapperTicket(req.Server, req.Ticket, func(res WrapperRedeemResult) {
			if a.wrapperConnect == nil || a.wrapperConnect.seq != seq || !a.wrapperConnect.open {
				return
			}
			if res.Err != "" || strings.TrimSpace(res.Token) == "" {
				a.wrapperConnect.busy = false
				a.wrapperConnect.errMsg = wrapperRedeemErrorText(res)
				if res.HTTPStatus == http.StatusGone || res.HTTPStatus == http.StatusForbidden || res.HTTPStatus == http.StatusBadRequest {
					a.wrapperConnect.ticketBurned = true
				}
				a.Sync()
				return
			}
			saveToken(res.Token)
		})
		return
	}

	saveToken(req.Token)
}

func (a *App) wrapperConnectDialog() {
	a.ensureSignals()
	ui.Watch(a.sig.wrapperConnectOpen.Get, func(open, prev bool) {
		if prev && !open && a.wrapperConnect != nil && a.wrapperConnect.open {
			a.wrapperConnect.open = false
			a.wrapperConnect.busy = false
			a.wrapperConnect.seq++
			a.Sync()
		}
	})
	a.dialogBase(a.sig.wrapperConnectOpen, func(_, panel ui.Element) {
		panel.Key("wrapper-connect-dialog").Style(
			style.Dynamic(func() style.Attr {
				if a.isPhone() {
					return style.Width(style.Fill)
				}
				return style.Width(460)
			}),
			style.Padding(padCard),
			style.Gap(12),
			style.Radius(radiusCard),
			style.Background(adaptiveInk.Raise),
			style.BorderWidth(1),
			style.BorderColor(adaptiveInk.Line2),
		)
		a.glassSurface(panel)

		type dialogSnap struct {
			open         bool
			host         string
			server       string
			name         string
			existingHost string
			busy         bool
			backendReady bool
			ticketBurned bool
			errMsg       string
		}
		readSnap := func() dialogSnap {
			_ = a.sig.revWrapperConnect.Get()
			_ = a.sig.revServer.Get()
			_ = a.sig.revConfig.Get()
			_ = a.sig.revConn.Get()
			_ = a.sig.appRuntime.Get()
			st := a.wrapperConnect
			if st == nil || !st.open {
				return dialogSnap{}
			}
			return dialogSnap{
				open:         st.open,
				host:         st.req.Host,
				server:       st.req.Server,
				name:         st.req.Name,
				existingHost: a.currentRemoteWrapperHost(),
				busy:         st.busy,
				backendReady: a.wrapperConnectBackendReady(),
				ticketBurned: st.ticketBurned,
				errMsg:       st.errMsg,
			}
		}

		ui.DynamicOn(readSnap, func(sn dialogSnap) {
			if !sn.open {
				return
			}
			ui.Column().Style(style.Gap(4), style.Width(style.Fill)).Children(func() {
				ui.Text(locales.WrapperConnectTitle()).Role(ui.RoleHeading).Level(2).Style(
					style.FontSize(15.5), style.FontWeight(650),
				)
				ui.Text(locales.WrapperConnectBody()).Style(
					style.FontSize(12.5), style.TextColor(adaptiveInk.Muted), style.LineHeight(1.45),
				)
			})

			// Authoritative server host block (host is primary; optional name is secondary hint only).
			insetWell("wrapper-connect-target",
				style.Width(style.Fill),
				style.Padding(12, 14),
				style.Gap(10),
				style.Direction(style.Horizontal),
				style.Align(style.Center),
				style.BorderWidth(1),
				style.BorderColor(adaptiveInk.Line),
			).Children(func() {
				ui.Box().Style(
					style.Width(34), style.Height(34), style.Radius(radiusInner), style.NoShrink(true),
					style.Background(adaptiveInk.AccentSoft),
					style.Align(style.Center), style.Justify(style.Center),
				).Children(func() {
					ui.Icon(icServer).Style(style.FontSize(16), style.TextColor(adaptiveInk.Accent))
				})
				ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(2)).Children(func() {
					ui.Row().Style(style.Gap(8), style.Align(style.Center), style.MinWidth(0)).Children(func() {
						ui.Text(sn.host).Key("wrapper-connect-host").Style(
							style.FontSize(14.5), style.FontWeight(650),
							style.SingleLine(true), style.Ellipsis("…"), style.Shrink(1), style.MinWidth(0),
						)
						if sn.name != "" && !strings.EqualFold(sn.name, sn.host) {
							ui.Text(sn.name).Style(
								style.FontSize(12), style.TextColor(adaptiveInk.Muted),
								style.SingleLine(true), style.Ellipsis("…"), style.Shrink(1), style.MinWidth(0),
							)
						}
					})
					mono(sn.server, 11.5).Style(
						style.TextColor(adaptiveInk.Muted),
						style.SingleLine(true), style.Ellipsis("…"),
					).Tooltip(sn.server)
				})
			})

			if sn.existingHost != "" {
				warnText := locales.WrapperConnectReplaceWarning(sn.existingHost)
				if strings.EqualFold(sn.existingHost, sn.host) {
					warnText = locales.WrapperConnectUpdateWarning(sn.existingHost)
				}
				inlineBanner("wrapper-connect-replace", bannerWarn,
					style.Padding(8, 11),
					style.BorderWidth(1),
					style.BorderColor(adaptiveInk.Warn.Alpha(0.28)),
				).Children(func() {
					ui.Icon(icWarn).Style(style.FontSize(14), style.TextColor(adaptiveInk.Warn), style.NoShrink(true))
					ui.Text(warnText).TooltipTruncated().Style(
						style.FontSize(12), style.TextColor(adaptiveInk.Fg), style.LineHeight(1.45),
						style.SingleLine(true), style.Ellipsis("…"),
						style.Grow(1), style.Shrink(1), style.MinWidth(0),
					)
				})
			}

			if !sn.backendReady && !sn.busy {
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					ui.Spinner().Style(style.FontSize(13), style.TextColor(adaptiveInk.Accent))
					ui.Text(locales.SetupStartingAMDL()).Style(
						style.FontSize(12), style.TextColor(adaptiveInk.Muted),
					)
				})
			}

			if sn.errMsg != "" {
				ui.Text(sn.errMsg).Key("wrapper-connect-error").Style(
					style.FontSize(12.5), style.TextColor(adaptiveInk.Bad), style.LineHeight(1.45),
				)
			}

			ui.Row().Style(style.Gap(8), style.Wrap(true), style.Justify(style.End), style.Padding(4, 0, 0, 0)).Children(func() {
				button(buttonPlain, locales.ActionCancel(), nil).Key("wrapper-connect-cancel").OnClick(func() {
					a.CloseWrapperConnect()
				})
				verb := locales.WrapperConnectAction()
				if sn.busy {
					verb = locales.WrapperConnectConnecting()
				}
				buttonRooms(buttonPrimary, verb, nil, sn.busy || !sn.backendReady || sn.ticketBurned,
					locales.WrapperConnectAction(), locales.WrapperConnectConnecting(),
				).Key("wrapper-connect-confirm").OnClick(func() {
					a.confirmWrapperConnect()
				})
			})
		})
	})
}

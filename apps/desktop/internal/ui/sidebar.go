package ui

import (
	"fmt"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/shellcache"
	"amdl/apps/desktop/internal/store"
	settingsui "amdl/apps/desktop/internal/ui/settings"
	"amdl/apps/desktop/internal/ui/uikit"
	"amdl/apps/desktop/internal/updater"
	"amdl/apps/desktop/internal/widgets"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/format"
)

// sidebar is the window's left column (Pulse, MyGo 云音乐): the traffic
// lights and the sidebar button over its top, the sections with bare
// icons and live readings, and at its foot the job downloading now over
// the connection, which opens Settings. It is w wide as it slides open or closed; its content keeps its
// width meanwhile, clipped, so nothing in it reflows.
//
// Where the window shows its material (vib), the sidebar paints no ground
// of its own, as MyGo 云音乐's: the system's sidebar material, which
// follows the appearance and blurs the desktop behind the window, is the
// ground, and what sits on it fills with neutral washes (Wash, Track)
// that darken or lighten it rather than cover it. Secondary text is Muted,
// not Faint, to read over the material's darkest and lightest.
func (a *App) sidebar(vib ui.Reader[bool], side *ui.Animated) {
	ui.Show(func() bool { return a.isDesktop() && side.Get() >= 0.5 }, func() {
		ui.Column().Key("sidebar").Style(
			style.Width(func() style.Length { return style.Px(side.Get()) }),
			style.Overflow(style.Clip),
		).Children(func() {
			a.sidebarContent(vib, false)
		})
	})
}

func (a *App) sidebarContent(vib ui.Reader[bool], isDrawer bool) {
	c := ui.Current()
	bar := c.TitleBar()
	shell := ui.Box().Style(
		style.Width(sidebarWidth), style.Grow(1),
	)
	shell.Children(func() {
		// Keep the wallpaper shader off the animated controls. For ordinary
		// themes paint the background and border together on the column so
		// their shared edge is blended only once.
		if !isDrawer {
			bg := ui.Box().PassThrough(true).Style(
				style.Position(style.Absolute),
				style.Top(0), style.Left(0), style.Right(0), style.Bottom(0),
			)
			a.glassTintSurface(bg, func() style.Color {
				return a.effectiveSidebarBg(c, a.activeThemeDef(), a.isDark(c))
			})
		}
		col := ui.Column().Style(
			style.Position(style.Absolute),
			style.Top(0), style.Left(0), style.Right(0), style.Bottom(0),
			style.Dynamic(func() style.Attr {
				if a.sidebarCompact() {
					return style.Padding(0, uikit.NavRailPadX, 8, uikit.NavRailPadX)
				}
				return style.Padding(0, uikit.NavRailPadX, 12, uikit.NavRailPadX)
			}),
			style.BorderColor(adaptiveInk.Line), style.BorderWidth(0, 1, 0, 0),
			style.Dynamic(func() style.Attr {
				_ = a.sig.revThemes.Get()
				_ = a.sig.revThemeDraft.Get()
				th := a.activeThemeDef()
				if isDrawer {
					return style.Background(adaptiveInk.SidebarDrawer)
				}
				if a.wallpaperCards() && !c.PreparingGPU() {
					return style.Attr{}
				}
				dark := a.isDark(c)
				if ThemeHasWallpaperFor(th, dark) {
					return style.Background(a.effectiveSidebarBg(c, th, dark))
				}
				solid := false
				if th != nil {
					switch th.SidebarMaterial {
					case "solid":
						solid = true
					case "vibrancy":
						// Keep system vibrancy unless wallpaper is shown.
					default:
						if th.ID != "default" {
							solid = true
						}
					}
				}
				if !vib.Get() || a.sig.opaque.Get() || solid {
					return style.Background(adaptiveInk.SidebarBg)
				}
				return style.Attr{}
			}),
		)
		col.Children(func() {
			// The band of the traffic lights and the sidebar button
			// (sidebarToggle), which drags the window.
			ui.Box().Style(
				style.Height(func() style.Length { return style.Px(controlsBand(bar.Get())) }),
				style.Dynamic(func() style.Attr {
					if a.sidebarCompact() {
						return style.Margin(0, -uikit.NavRailPadX, 0, -uikit.NavRailPadX)
					}
					return style.Margin(0, -uikit.NavRailPadX, 4, -uikit.NavRailPadX)
				}),
			).DragWindow()
			navSel := ui.NewSelector(ui.NewMemo(func() Screen {
				_ = a.sig.screen.Get()
				return a.navScreen()
			}))
			ui.Column().Style(style.Gap(uikit.NavListGap)).Children(func() {
				a.navItem(navSel, ScreenHome, icHome, "home", locales.NavHome(), nil)
				a.navItem(navSel, ScreenQueue, icQueue, "queue", locales.NavQueue(), func() string {
					_ = a.sig.revJobStatus.Get()
					return countText(a.Store.Count(store.TabActive))
				})
				ui.Show(func() bool {
					_ = a.sig.revServer.Get()
					return a.Store.AppleLibraryOn()
				}, func() {
					ui.Column().Style(a.revealMotion()).Children(func() {
						a.navItem(navSel, ScreenLibrary, icShelf, "library", locales.NavLibrary(), nil)
					})
				})
				a.navItem(navSel, ScreenRecognize, icRecognize, "recognize", locales.NavRecognize(), nil)
				a.navItem(navSel, ScreenSettings, icSettings, "settings", locales.NavSettings(), nil)
			})
			// Let this gap contract at minimum height when a download,
			// maintenance and an update share the sidebar with the player.
			gap := ui.Spacer().Style(style.Dynamic(func() style.Attr {
				if a.sidebarCompact() {
					return style.MinHeight(2)
				}
				return style.MinHeight(4)
			}))
			// A fading player leaves layout immediately. Keep it relative to
			// the full sidebar, not the footer that shrinks beneath it.
			a.playerSlot(gap)
			ui.Column().Children(func() {
				a.cloudNowSlot()
				a.nowSlot()
				a.hookProgressSlot()
				a.upgradeProgressSlot()
				a.updateSlot()
				if a.BrowserDemo != nil {
					a.browserDemoCard()
				} else {
					a.classicConsoleSlot()
					a.serverCard()
				}
			})
		})
	})
}

// sidebarMods with S open and close the sidebar where no View menu holds
// the key: Ctrl+Shift+S. On macOS the menu's Control-Command-S does.
var sidebarMods = ui.Ctrl | ui.Shift

// controlsBand is the height of the band the window controls sit in, and
// the sidebar button beside them: the title bar's band, or the content
// title bar's height where the controls hide (full screen) or draw none.
func controlsBand(bar ui.TitleBar) float32 {
	if bar.Height > 0 {
		return bar.Height
	}
	return 52
}

// sidebarToggle is the sidebar button. It floats over the window's top-left
// corner beside the traffic lights, so it stays put while the sidebar
// opens and closes under it, as the system apps' does.
func (a *App) sidebarToggle() {
	c := ui.Current()
	bar := c.TitleBar()
	ui.Show(func() bool { return !a.isPhone() }, func() {
		isOpen := func() bool {
			return a.sidebarPushOpen() || a.sidebarDrawerOpen()
		}
		labelFn := func() string {
			if isOpen() {
				return locales.SidebarHide()
			}
			return locales.SidebarShow()
		}
		tooltipFn := func() string {
			if a.sig.suppressHoverTip != nil && a.sig.suppressHoverTip.Get() {
				return ""
			}
			_ = a.sig.revConn.Get()
			_ = a.sig.revServer.Get()
			_ = a.sig.appRuntime.Get()
			if !isOpen() {
				if st := a.serverState(); st.Tone == toneWait || st.Tone == toneBad {
					return st.Host + ": " + st.Word
				}
			}
			return labelFn()
		}
		b := ui.ButtonBase().Key("sidebar-toggle").Label(labelFn).Tooltip(tooltipFn).
			TooltipPlacement(ui.Placement{Side: ui.SideRight, Align: style.Center, Offset: 8}).
			OnHover(func(in bool) {
				if in && a.sig.suppressHoverTip != nil && a.sig.suppressHoverTip.Peek() {
					a.sig.suppressHoverTip.Set(false)
				}
			}).
			Style(
				style.Width(toggleSize), style.Height(toggleSize),
				style.Radius(radiusFull), style.Align(style.Center), style.Justify(style.Center),
				style.Position(style.Absolute),
				style.Left(func() style.Length { return style.Px(uikit.ToggleLeft(bar.Get())) }),
				style.Top(func() style.Length { return style.Px((controlsBand(bar.Get()) - toggleSize) / 2) }),
				style.Hover(style.Background(adaptiveInk.Track)),
				style.Pressed(style.Background(adaptiveInk.TrackPressed)),
				style.Cursor(style.CursorPointer),
			)
		b.OnClick(func() {
			a.sidebarToggleAction()
		})
		b.Children(func() {
			ui.Icon(icSidebar).Style(style.FontSize(18), style.TextColor(adaptiveInk.Muted))
			ui.Show(func() bool {
				_ = a.sig.revConn.Get()
				_ = a.sig.revServer.Get()
				_ = a.sig.appRuntime.Get()
				st := a.serverState()
				return !isOpen() && (st.Tone == toneWait || st.Tone == toneBad)
			}, func() {
				ui.Box().Style(
					style.Width(7), style.Height(7), style.Radius(radiusFull),
					style.Background(func() style.Color {
						_ = a.sig.revConn.Get()
						_ = a.sig.revServer.Get()
						_ = a.sig.appRuntime.Get()
						return a.serverState().Fg
					}),
					style.BorderWidth(1.5), style.BorderColor(adaptiveInk.Ground),
					style.Position(style.Absolute), style.Top(3), style.Right(2),
				)
			})
		})
	})
}

// followWidth keeps the window's width, and lets the sidebar close by
// itself as the window narrows past sidebarFits: an opening the user asked
// for in a narrow window lasts until the window is wide again.
func (a *App) followWidth(w float32) {
	a.winW = w
	if w >= sidebarFits {
		a.openNarrow = false
	}
	if uikit.LayoutModeFor(w) != LayoutTablet {
		a.closeSidebarDrawer()
	}
}

// SidebarShown reports whether the sidebar is open: as the user last left
// it, unless the window is too narrow for it and the user has not opened it
// there.
func (a *App) SidebarShown() bool {
	if a.Settings.HideSidebar {
		return false
	}
	return a.winW >= sidebarFits || a.openNarrow
}

// ToggleSidebar opens or closes the sidebar, and keeps the choice for the
// next launch.
func (a *App) ToggleSidebar() {
	if a.Screen == ScreenSetup {
		return
	}
	if a.SidebarShown() {
		a.Settings.HideSidebar, a.openNarrow = true, false
	} else {
		a.Settings.HideSidebar = false
		a.openNarrow = a.winW < sidebarFits
	}
	a.Act.ApplySettings(a.Settings)
	a.Sync()
}

func countText(n int) string {
	if n == 0 {
		return ""
	}
	return fmt.Sprint(n)
}

// navItem is a section of the sidebar, sharing full-capsule selected
// semantics (light neutral fill, accent icon, semibold primary label, calm
// muted idle state) and icon/text geometry with Settings' sub-navigation.
func (a *App) navItem(navSel *ui.Selector[Screen], s Screen, ic *ui.SVG, key, name string, reading func() string) {
	isOn := func() bool {
		return navSel.Is(s)
	}
	pal := uikit.DefaultNavRowPalette()
	item := ui.ButtonBase().Key(key).Label(name).Style(
		style.Height(uikit.NavRowHeight), style.Padding(0, uikit.NavItemPadX, 0, uikit.NavItemPadX), style.Gap(uikit.NavItemGap),
		style.Radius(radiusFull), style.Align(style.Center), style.Justify(style.Start),
		style.Cursor(style.CursorPointer),
		style.Pressed(style.Background(pal.PressedBg)),
		style.When(isOn, style.Background(pal.SelectedBg)),
		style.When(func() bool { return !isOn() }, style.Hover(style.Background(pal.HoverBg))),
	)
	a.registerSidebarNavFocus(s, item)
	item.OnClick(func() {
		a.Go(s)
	})
	if s == ScreenSettings {
		item.OnHover(func(in bool) {
			if in {
				a.warmSettings()
			}
		})
	}
	item.Children(func() {
		ui.Icon(ic).Style(style.FontSize(uikit.NavIconSize), style.NoShrink(true), style.TextColor(func() style.Color {
			if isOn() {
				return pal.ActiveIcon
			}
			return pal.IdleIcon
		}))
		ui.Text(name).Style(
			style.FontSize(uikit.NavLabelSize),
			style.FontWeight(func() style.Weight {
				if isOn() {
					return 600
				}
				return 500
			}),
			style.TextColor(func() style.Color {
				if isOn() {
					return pal.ActiveText
				}
				return pal.IdleText
			}),
			style.Grow(1), style.Shrink(1), style.MinWidth(0), style.SingleLine(true), style.Ellipsis("…"),
		)
		if reading != nil {
			ui.Show(func() bool { return reading() != "" }, func() {
				ui.Text(reading).Style(style.Font(MonoFont), style.FontSize(11), style.FontWeight(500), style.FontFeatures("tnum"), style.NoShrink(true), style.SingleLine(true), style.TextColor(adaptiveInk.Muted))
			})
		}
	})
}

const (
	toneOK connTone = iota
	toneWait
	toneBad
	toneNeutral
)

// BeginConnGrace starts a short presentation-only grace window during which
// transient Starting / Connecting states render neutrally (or keep the last
// confirmed account warning) instead of flashing yellow warnings on launch or
// same-target reconnect. Real errors and Offline states always surface at once.
func (a *App) BeginConnGrace(d time.Duration) {
	if d <= 0 {
		a.connGraceUntil = time.Time{}
		a.connGraceDur = 0
		return
	}
	a.connGraceSeq++
	if a.sig.ctx != nil {
		a.connGraceUntil = a.sig.ctx.Now().Add(d)
		a.connGraceDur = 0
	} else {
		a.connGraceUntil = time.Time{}
		a.connGraceDur = d
	}
	if a.sig.ready && a.sig.appRuntime != nil {
		a.sig.appRuntime.Set(a.snapshotAppRuntime())
	}
}

func (a *App) inConnGrace() bool {
	if a.connGraceDur > 0 {
		return true
	}
	if a.connGraceUntil.IsZero() {
		return false
	}
	now := time.Now()
	if a.sig.ctx != nil {
		now = a.sig.ctx.Now()
	}
	return now.Before(a.connGraceUntil)
}

func (a *App) activeAccountAlert() (word string, hasAlert bool) {
	sv := &a.Store.Server
	h, hasHydrated := a.Store.HydratedAccountHealth()

	// Evaluate local account alerts and wrapper signed-out alerts independently
	// by each domain's own confirmation status so confirming Accounts first
	// never transiently hides an unconfirmed WrapperSignedOut warning.
	var (
		issueWord   string
		allDisabled bool
		signedOut   bool
	)
	if a.Store.AccountsConfirmed() {
		switch settingsui.ActiveAccountIssue(sv.Accounts) {
		case accountIssueLocked:
			issueWord = locales.SidebarAccountLocked()
		case accountIssueDeviceLimit:
			issueWord = locales.SidebarAccountDeviceLimit()
		case accountIssueNeedsLogin:
			issueWord = locales.SidebarAccountNeedsLogin()
		}
		allDisabled = settingsui.AllLocalAccountsDisabled(sv.Accounts, sv.Wrapper)
	} else if hasHydrated {
		switch h.Issue {
		case "locked":
			issueWord = locales.SidebarAccountLocked()
		case "device_limit":
			issueWord = locales.SidebarAccountDeviceLimit()
		case "needs_login":
			issueWord = locales.SidebarAccountNeedsLogin()
		}
		allDisabled = h.AllLocalDisabled
	}
	if a.Store.WrapperConfirmed() {
		signedOut = sv.Wrapper != nil && sv.Wrapper.Ready && !sv.Wrapper.LoggedIn
	} else if hasHydrated {
		signedOut = h.WrapperSignedOut
	}

	switch {
	case issueWord != "":
		return issueWord, true
	case allDisabled:
		return locales.SidebarAccountDisabled(), true
	case signedOut:
		return locales.StatusSignedOut(), true
	}
	return "", false
}

func (a *App) activeUpdaterHint() *shellcache.UpdaterHint {
	h := a.UpdaterHint
	if h == nil || a.BrowserConsole || a.BrowserDemo != nil || a.Demo {
		return nil
	}
	if u := a.Updater; u != nil {
		if u.HasPrompt() || u.State == updater.PhaseUpToDate || u.State == updater.PhaseReadyToRestart {
			return nil
		}
		if !h.ValidFor(u.Current, string(u.Prefs.Channel), u.Prefs.SkippedVersion) {
			return nil
		}
		return h
	}
	if !h.ValidFor(a.AppVersion, a.Settings.UpdateChannel, a.Settings.SkippedVersion) {
		return nil
	}
	return h
}

func (a *App) serverState() serverStatus {
	st := serverStatus{Icon: icServer, Word: locales.SidebarLive(), Tone: toneOK}
	switch a.Settings.Mode {
	case mode.Remote:
		st.Host = uikit.HostOf(a.Settings.RemoteURL)
	case mode.Standalone:
		st.Icon, st.Host = icLaptop, locales.SidebarThisComputer()
		if a.Act.Shared() != "" {
			st.Word = locales.SidebarShared()
		}
	default:
		st.Host, st.Word, st.Tone = locales.SidebarNotConnected(), locales.SidebarSetUp(), toneBad
	}
	sv := &a.Store.Server
	alertWord, hasAlert := a.activeAccountAlert()
	switch {
	case st.Tone == toneBad:
	case a.Act.StartErr() != "":
		st.Word, st.Tone = locales.SidebarDidNotStart(), toneBad
	case a.Store.Conn.Phase == client.Offline:
		st.Word, st.Tone = locales.SidebarOffline(), toneBad
	case a.Act.Starting():
		if a.inConnGrace() {
			if hasAlert {
				st.Word, st.Tone = alertWord, toneWait
			} else {
				st.Word, st.Tone = locales.SidebarStarting(), toneNeutral
			}
		} else {
			st.Word, st.Tone = locales.SidebarStarting(), toneWait
		}
	case a.Store.Conn.Phase == client.Connecting:
		if a.inConnGrace() {
			if hasAlert {
				st.Word, st.Tone = alertWord, toneWait
			} else {
				st.Word, st.Tone = locales.SidebarConnecting(), toneNeutral
			}
		} else {
			st.Word, st.Tone = locales.SidebarConnecting(), toneWait
		}
	case sv.Health == nil && sv.HealthErr != "":
		st.Word, st.Tone = locales.StatusUnreachable(), toneBad
	case hasAlert:
		st.Word, st.Tone = alertWord, toneWait
	case sv.Health != nil && sv.Health.Status != "ok":
		st.Word, st.Tone = locales.SidebarCheck(), toneWait
	}
	st.Fg, st.Soft = adaptiveInk.OK, adaptiveInk.OKSoft
	switch st.Tone {
	case toneWait:
		st.Fg, st.Soft = adaptiveInk.Warn, adaptiveInk.WarnSoft
	case toneBad:
		st.Fg, st.Soft = adaptiveInk.Bad, adaptiveInk.BadSoft
	case toneNeutral:
		st.Fg, st.Soft = adaptiveInk.Muted, adaptiveInk.Wash
	}
	return st
}

// updateSlot shows a compact card above the connection card when an
// unskipped desktop update is available or installed and waiting for a
// restart. Desktop release notes open over the current screen.
func (a *App) updateSlot() {
	type updateKey struct {
		title    string
		sub      string
		breaking bool
		demo     bool
		cached   bool
	}
	readKey := func() (updateKey, bool) {
		_ = a.sig.revUpdater.Get()
		if u := a.Updater; u != nil && u.HasPrompt() {
			title, sub := locales.SidebarUpdateAvailable(), ""
			breaking := u.IsBreakingUpdate()
			if u.State == updater.PhaseReadyToRestart {
				title = locales.SidebarUpdateReady()
				sub = locales.SidebarRestartForVersion(updater.DisplayLabel(u.Installed))
			} else if u.Available != nil {
				if breaking {
					title = locales.SidebarBreakingUpdate()
				}
				sub = updater.DisplayLabel(u.Available.Version)
			}
			return updateKey{title: title, sub: sub, breaking: breaking}, true
		}
		if h := a.activeUpdaterHint(); h != nil {
			title := locales.SidebarUpdateAvailable()
			if h.Breaking {
				title = locales.SidebarBreakingUpdate()
			}
			return updateKey{title: title, sub: updater.DisplayLabel(h.Version), breaking: h.Breaking, cached: true}, true
		}
		if d := a.BrowserDemo; d != nil && d.AvailableUpdate != nil {
			if upd := d.AvailableUpdate(); upd != nil && upd.Version != "" {
				return updateKey{title: locales.SidebarUpdateAvailable(), sub: upd.Version, demo: true}, true
			}
		}
		return updateKey{}, false
	}
	ui.Show(func() bool {
		_, ok := readKey()
		return ok
	}, func() {
		lastKey := ui.Untrack(func() updateKey {
			uk, _ := readKey()
			return uk
		})
		ui.Box().Key("update-slot-wrap").Style(
			style.Dynamic(func() style.Attr {
				if a.sidebarCompact() {
					return style.Padding(0, 0, 4, 0)
				}
				return style.Padding(0, 0, 8, 0)
			}),
			a.revealMotion(),
		).Children(func() {
			ui.DynamicOn(func() updateKey {
				if uk, ok := readKey(); ok {
					lastKey = uk
				}
				return lastKey
			}, func(uk updateKey) {
				if uk.title == "" {
					return
				}
				softBg, iconFg, subFg, ic := adaptiveInk.AccentSoft, adaptiveInk.Accent, adaptiveInk.Accent, icDown
				if uk.breaking {
					softBg, iconFg, subFg, ic = adaptiveInk.BadSoft, adaptiveInk.Bad, adaptiveInk.Bad, icWarn
				}
				card := ui.ButtonBase().Key("update-prompt").Style(a.sidebarFooterPadding(), style.Gap(uikit.NavItemGap), style.Align(style.Center), style.Justify(style.Start), style.Cursor(style.CursorPointer)).Label(uk.title)
				uikit.PaintSideFill(card, softBg, adaptiveInk.Track)
				card.OnClick(func() {
					switch {
					case uk.demo:
						a.GoSettings("connection")
					case uk.cached:
						a.GoSettings("updates")
						if a.Updater != nil && a.Updater.CanCheck() {
							a.Updater.CheckNow()
						}
					default:
						a.OpenUpdateNotes()
					}
				})
				if uk.demo || uk.cached {
					card.OnHover(func(in bool) {
						if in {
							a.warmSettings()
						}
					})
				}
				card.Children(func() {
					ui.Icon(ic).Style(style.FontSize(uikit.NavIconSize), style.NoShrink(true), style.TextColor(iconFg))
					ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(2)).Children(func() {
						ui.Text(uk.title).Style(style.FontSize(12.5), style.FontWeight(600), style.SingleLine(true), style.Ellipsis("…"))
						if uk.sub != "" {
							uikit.MetaText(uk.sub, 10.5).Style(style.TextColor(subFg), style.SingleLine(true), style.Ellipsis("…"))
						}
					})
				})
			})
		})
	})
}

func (a *App) sidebarFooterDivider() {
	ui.Box().Style(
		style.Height(1),
		style.Background(adaptiveInk.Line),
		style.Dynamic(func() style.Attr {
			if a.sidebarCompact() {
				return style.Margin(0, uikit.NavItemPadX, 3, uikit.NavItemPadX)
			}
			return style.Margin(0, uikit.NavItemPadX, 6, uikit.NavItemPadX)
		}),
	)
}

func (a *App) browserDemoCard() {
	a.sidebarFooterDivider()
	title := a.BrowserDemo.Title()
	card := ui.ButtonBase().Key("browser-demo").Label(title).Style(
		a.sidebarFooterPadding(), style.Gap(uikit.NavItemGap),
		style.Align(style.Center), style.Justify(style.Start), style.Cursor(style.CursorPointer),
	)
	a.registerSidebarFooterFocus(card)
	uikit.PaintSideGhost(card, radiusControl)
	card.OnClick(func() { a.GoSettings("connection") })
	card.OnHover(func(in bool) {
		if in {
			a.warmSettings()
		}
	})
	label := a.BrowserDemo.Label
	if label != "" {
		card.Tooltip(label)
	}
	card.Children(func() {
		ui.Icon(icSliders).Style(style.FontSize(uikit.NavIconSize), style.NoShrink(true), style.TextColor(adaptiveInk.Accent))
		ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(2)).Children(func() {
			ui.Text(title).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(adaptiveInk.Fg), style.SingleLine(true), style.Ellipsis("…"))
			if label != "" {
				ui.Text(label).Style(style.FontSize(10.5), style.FontFeatures("tnum"),
					style.TextColor(adaptiveInk.Muted), style.SingleLine(true), style.Ellipsis("…"))
			}
		})
	})
}

// classicConsoleSlot offers a one-click return to the classic web console when
// running as the production /wasm/ console in a browser.
func (a *App) classicConsoleSlot() {
	if !a.BrowserConsole || a.SwitchToClassicConsole == nil {
		return
	}
	btn := ui.ButtonBase().Key("classic-console").
		Label(locales.SidebarClassicConsole()).
		Style(
			style.Height(uikit.NavRowHeight), style.Padding(0, uikit.NavItemPadX, 0, uikit.NavItemPadX),
			style.Margin(0, 0, 4, 0), style.Gap(uikit.NavItemGap),
			style.Align(style.Center), style.Justify(style.Start),
			style.Cursor(style.CursorPointer),
		)
	uikit.PaintSideGhost(btn, radiusFull)
	btn.OnClick(func() {
		a.SwitchToClassicConsole()
	})
	btn.Children(func() {
		ui.Icon(icBack).Style(style.FontSize(uikit.NavIconSize), style.NoShrink(true), style.TextColor(adaptiveInk.Muted))
		ui.Text(locales.SidebarClassicConsole()).Style(style.FontSize(12), style.FontWeight(500), style.TextColor(adaptiveInk.Muted), style.Grow(1), style.Shrink(1), style.MinWidth(0), style.SingleLine(true), style.Ellipsis("…"))
	})
}

// serverCard is the sidebar's lightweight footer status entry: bare icon
// aligned with the navigation column, host title, and an inline status dot
// with live status text beneath a quiet hairline divider (no nested box-in-box).
func (a *App) serverCard() {
	stateMemo := ui.NewMemo(func() serverStatus {
		_ = a.sig.revConn.Get()
		_ = a.sig.revServer.Get()
		_ = a.sig.appRuntime.Get()
		return a.serverState()
	})
	stateFn := stateMemo.Get
	a.sidebarFooterDivider()
	card := ui.ButtonBase().Key("server").Style(
		a.sidebarFooterPadding(), style.Gap(uikit.NavItemGap),
		style.Align(style.Center), style.Justify(style.Start), style.Cursor(style.CursorPointer),
	).
		Label(locales.SidebarConnectionSettings()).
		Value(func() string {
			st := stateFn()
			if st.Host == "" {
				return st.Word
			}
			return st.Host + " · " + st.Word
		})
	a.registerSidebarFooterFocus(card)
	uikit.PaintSideGhost(card, radiusControl)
	card.OnClick(func() {
		if _, hasAlert := a.activeAccountAlert(); hasAlert {
			a.GoSettings("account")
			return
		}
		a.GoSettings("connection")
	})
	card.OnHover(func(in bool) {
		if in {
			a.warmSettings()
		}
	})
	card.Children(func() {
		ui.Icon(func() *ui.SVG { return stateFn().Icon }).Style(
			style.FontSize(uikit.NavIconSize), style.NoShrink(true),
			style.TextColor(func() style.Color {
				st := stateFn()
				if st.Tone == toneWait || st.Tone == toneBad {
					return st.Fg
				}
				return adaptiveInk.Muted
			}),
		)
		ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(2)).Children(func() {
			ui.Text(func() string { return stateFn().Host }).TooltipTruncated().Style(
				style.FontSize(12.5), style.FontWeight(600), style.TextColor(adaptiveInk.Fg),
				style.SingleLine(true), style.Ellipsis("…"),
			)
			ui.Row().Style(style.Align(style.Center), style.Gap(5), style.MinWidth(0)).Children(func() {
				ui.Box().Style(
					style.Width(6), style.Height(6), style.Radius(radiusFull), style.NoShrink(true),
					style.Background(func() style.Color { return stateFn().Fg }),
				)
				metaTextFn(func() string { return stateFn().Word }, 10.5).TooltipTruncated().Style(
					style.TextColor(func() style.Color {
						st := stateFn()
						if st.Tone == toneWait || st.Tone == toneBad {
							return st.Fg
						}
						return adaptiveInk.Muted
					}),
					style.SingleLine(true), style.Ellipsis("…"), style.Shrink(1), style.MinWidth(0),
				)
			})
		})
	})
}

func (a *App) sidebarFooterPadding() style.Attr {
	return style.Dynamic(func() style.Attr {
		if a.sidebarCompact() {
			return style.Padding(4, uikit.NavItemPadX)
		}
		return style.Padding(7, uikit.NavItemPadX)
	})
}

// sidebarCompact reports when the window is near its 560 DIP minimum height
// so the footer cards (connection, update, maintenance) trim vertical padding
// and keep the worst-case 6-nav + mini-player + 4-card stack inside 560 DIP
// across taller DirectWrite and CJK fonts without altering taller windows.
func (a *App) sidebarCompact() bool {
	h := a.winHeight()
	return h > 0 && h < 600
}

func (a *App) sidebarCardPadding() style.Attr {
	return style.Dynamic(func() style.Attr {
		if a.sidebarCompact() {
			return style.Padding(4, 10)
		}
		return style.Padding(9, 10)
	})
}

// Keep the last reading mounted through the closing slide. Within a batch
// a change of lead album only updates bindings, not the card or its height.
func (a *App) nowSlot() {
	current := ui.NewMemo(func() store.Batch {
		_ = a.sig.revJobStatus.Get()
		_ = a.sig.revNowHandoff.Get()
		b := a.Store.Batch()
		if b.Total() < 2 && b.Running == 0 {
			if j := a.effectiveNowJob(); j != nil {
				b.Running = 1
				b.Covers[0] = j
				return b
			}
			return store.Batch{}
		}
		return b
	})
	live := func() bool { return current.Get().Covers[0] != nil }
	reading := ui.NewSignal(ui.Untrack(current.Get))
	a.nowShown = reading.Peek().Covers[0]
	shown := ui.AnimateTo(func() float32 {
		if live() {
			return 1
		}
		return 0
	}, ui.Animation{Duration: sidebarSlide, Ease: ui.EaseOut})

	ui.Watch(current.Get, func(b, _ store.Batch) {
		if j := b.Covers[0]; j != nil {
			a.nowShown = j
			reading.Set(b)
		}
	})
	ui.Watch(func() bool {
		return !live() && (shown.Get() < 0.01 || a.nowShown == nil)
	}, func(clear, _ bool) {
		if clear {
			a.nowShown = nil
			reading.Set(store.Batch{})
		}
	})

	slot := ui.Column().Key("now-slot").Style(
		style.Overflow(style.Clip),
		style.Height(func() style.Length {
			if reading.Get().Covers[0] == nil {
				return style.Px(0)
			}
			return style.Px((nowHeight + nowGap) * shown.Get())
		}),
		ui.LiveOpacity(shown),
	)
	slot.Children(func() {
		type cardKey struct {
			batch bool
			job   *store.Job
		}
		ui.DynamicOn(func() cardKey {
			b := reading.Get()
			if b.Total() > 1 {
				return cardKey{batch: true}
			}
			return cardKey{job: b.Covers[0]}
		}, func(k cardKey) {
			if k.batch {
				a.batchCard(reading.Get, live)
			} else if k.job != nil {
				a.nowCard(k.job)
			}
		})
	})
}

func nowButton() ui.Element {
	card := ui.ButtonBase().Key("now").Style(style.Height(nowHeight), style.Padding(8), style.Gap(10), style.Radius(radiusControl), style.Align(style.Center), style.Justify(style.Start), style.Cursor(style.CursorPointer)).Label(locales.SidebarDownloadingNow())
	uikit.PaintSideFill(card, adaptiveInk.Wash, adaptiveInk.Track)
	return card
}

func (a *App) nowCard(j *store.Job) {
	c := ui.Current()
	card := nowButton()
	a.flySourceCard(card, "now:"+j.ID, radiusControl)
	card.OnClick(func() {
		a.openingFrom("now:" + j.ID)
		a.OpenJob(j.ID)
	})
	card.Children(func() {
		cover := widgets.ShowCover(func() widgets.Cover {
			_ = a.sig.revJobStatus.Get()
			cur := a.Store.Job(j.ID)
			if cur == nil {
				cur = j
			}
			p := jobPalette(cur, false)
			return widgets.Cover{
				ArtTemplate:     cur.ArtworkURL,
				ArtPx:           80,
				HoldArt:         a.holdArt,
				ArtKey:          artKey,
				UpdateArtSource: a.updateArtSource,
				EntityKey:       "job:" + j.ID,
				Placeholder:     p.Bg,
				Size:            40,
				Radius:          radiusInner,
				Color:           1,
			}
		})
		a.flySourceCoverShown(cover, "now:"+j.ID, radiusInner, func() string {
			if cur := a.Store.Job(j.ID); cur != nil {
				return cur.ArtworkURL
			}
			return j.ArtworkURL
		})
		ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(2)).Children(func() {
			ui.Text(func() string {
				_ = a.sig.revJobStatus.Get()
				if cur := a.Store.Job(j.ID); cur != nil {
					return cur.Name()
				}
				return j.Name()
			}).Style(style.FontSize(12), style.FontWeight(600), style.Ellipsis("…"), style.SingleLine(true))
			subLine := ui.NewMemo(func() string {
				_ = a.jobRev(j.ID)
				_ = a.sig.revJobStatus.Get()
				_ = a.sig.etaTick.Get()
				cur := a.Store.Job(j.ID)
				if cur == nil {
					cur = j
				}
				line := locales.SidebarTracksProgress(cur.Done(), cur.TotalItems)
				if sp := cur.ShownSpeed(c.Now()); sp > 0 {
					line += " · " + format.Rate(sp)
				}
				return line
			})
			ui.Text(subLine.Get).Style(style.FontSize(10.5), style.FontWeight(500), style.FontFeatures("tnum"), style.SingleLine(true), style.TextColor(adaptiveInk.Muted), style.Margin(0, 0, 4, 0))
			widgets.ShowAlbumBar("now-bar", func() widgets.AlbumBar {
				_ = a.jobRev(j.ID)
				_ = a.sig.revJobStatus.Get()
				cur := a.Store.Job(j.ID)
				if cur == nil {
					cur = j
				}
				pal := jobPalette(cur, false)
				al, resolving := a.jobAlbum(cur)
				return widgets.AlbumBar{Album: al, Completed: adaptiveInk.OK, Skipped: adaptiveInk.Skip, Failed: adaptiveInk.Bad, Cancelled: adaptiveInk.Muted, Working: AccentFor(pal, a.rawTokens(c)),
					Live: adaptiveInk.Fg.Alpha(0.32), Track: adaptiveInk.Track, Resolving: resolving, Still: a.scrolling(), Height: 3}
			})
		})
	})
}

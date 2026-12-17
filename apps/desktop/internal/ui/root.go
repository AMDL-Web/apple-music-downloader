package ui

import (
	"runtime"
	"slices"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/widgets"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
)

// shortcutLabel names the field's shortcut as the platform writes it.
var shortcutLabel = map[bool]string{true: "⌘L", false: "Ctrl L"}[runtime.GOOS == "darwin"]

// The main window's columns, in DIPs.
const (
	// sidebarWidth is the sidebar's width.
	sidebarWidth = 232
	// compactContent is the page width below which the pages use their
	// compact layout (the 820×560 board with the sidebar open).
	compactContent = 768
	// sidebarFits is the narrowest window the sidebar stays open in by
	// itself; a narrower one closes it until the user opens it there.
	sidebarFits = sidebarWidth + compactContent
	// sidebarSlide is how long the sidebar takes to open or close.
	sidebarSlide = 200 * time.Millisecond
)

// WatchChrome runs fn whenever theme, sidebar visibility, or UI locale changes
// so the host window can sync native appearance and menus.
func (a *App) WatchChrome(fn func()) {
	a.ensureSignals()
	c := ui.Current()
	ui.Effect(func() {
		_ = a.sig.theme.Get()
		_ = a.sig.sidebar.Get()
		_ = c.Locale()
		fn()
	})
}

// View builds the main window.
func (a *App) View() {
	a.ensureSignals()
	if a.Screen == ScreenAlbum && a.Store != nil {
		a.followAlbumJob()
	}
	c := ui.Current()
	a.attachCtx(c)
	bindContextTune(c, &a.tune)
	widgets.BindMotionScaler(c, a.tune.slowed)
	a.syncTextsLocale()
	winSize := c.Size()
	vib := c.Vibrancy()
	hidden := c.WindowHidden()

	a.shortcuts()
	if a.PageMotion && a.Screen != ScreenSetup {
		a.primePageText(c)
	}

	ui.Effect(func() {
		_ = c.Locale()
		a.syncTextsLocale()
	})

	ui.Effect(func() {
		_ = a.sig.revLogin.Get()
		a.set.login.settle(a.Store.Login)
		a.su.login.settle(a.Store.Login)
	})

	// Follow window width for sidebar auto-collapse and compact layout.
	ui.Watch(func() float32 { return winSize.Get().Width }, func(w, _ float32) {
		a.followWidth(w)
		a.sig.sidebar.Set(a.SidebarShown())
	})
	a.followWidth(winSize.Peek().Width)

	// Pause high-frequency Store domain fanout while the main window is hidden.
	ui.Watch(hidden.Get, func(h, _ bool) {
		a.SetWindowHidden(h)
	})

	// Redirect away from Library if the last Apple Library account is disabled.
	ui.Watch(func() bool {
		_ = a.sig.revServer.Get()
		return a.sig.screen.Get() == ScreenLibrary && a.Store.Server.Accounts != nil && !a.Store.AppleLibraryOn()
	}, func(leave, _ bool) {
		if leave {
			a.Go(ScreenHome)
		}
	})

	// Release a deferred first entry into Settings the moment its initial
	// Server/Config snapshot arrives (or if the backend becomes unreachable).
	ui.OnCleanup(a.cancelSettingsWarm)
	ui.Watch(func() bool {
		_ = a.sig.revSettingsForm.Get()
		_ = a.sig.revServer.Get()
		_ = a.sig.revConfig.Get()
		_ = a.sig.revConn.Get()
		_ = a.sig.appRuntime.Get()
		return a.set.warming && !a.settingsNeedsWarm()
	}, func(ready, _ bool) {
		if ready {
			a.finishSettingsWarm()
		}
	})

	// Keep sidebar accounts synced via SSE push invalidation when visible and
	// past setup; only fall back to periodic polling while the SSE feed is not
	// live.
	var cancelPoll func()
	ui.OnCleanup(func() {
		if cancelPoll != nil {
			cancelPoll()
		}
	})
	type accountsWatchKey struct {
		visible bool
		live    bool
		invSeq  uint64
	}
	accountsWatch := ui.NewMemo(func() accountsWatchKey {
		_ = a.sig.revConn.Get()
		_ = a.sig.revServer.Get()
		return accountsWatchKey{
			visible: a.sig.screen.Get() != ScreenSetup && !hidden.Get(),
			live:    a.Store.Conn.Phase == client.Live,
			invSeq:  a.Store.AccountsInvSeq(),
		}
	})
	ui.Effect(func() {
		k := accountsWatch.Get()
		if cancelPoll != nil {
			cancelPoll()
			cancelPoll = nil
		}
		if !k.visible {
			return
		}
		a.Store.WatchAccounts()
		if !k.live {
			var poll func()
			poll = func() {
				a.Store.WatchAccounts()
				cancelPoll = c.After(store.ServerEvery, poll)
			}
			cancelPoll = c.After(store.ServerEvery, poll)
		}
	})

	// Refresh running jobs' speed and ETA every 2s so stalled downloads age
	// and clear even when no new progress events arrive.
	const etaRefreshEvery = 2 * time.Second
	var cancelETA func()
	ui.OnCleanup(func() {
		if cancelETA != nil {
			cancelETA()
		}
	})
	nowRunning := ui.NewMemo(func() bool {
		_ = a.sig.revJobStatus.Get()
		return a.Store != nil && a.Store.Now() != nil
	})
	ui.Effect(func() {
		running := nowRunning.Get()
		isHidden := hidden.Get()
		if cancelETA != nil {
			cancelETA()
			cancelETA = nil
		}
		if running && !isHidden {
			var tick func()
			tick = func() {
				a.bumpETA()
				cancelETA = c.After(etaRefreshEvery, tick)
			}
			cancelETA = c.After(etaRefreshEvery, tick)
		}
	})

	ui.OnCleanup(func() { a.forgetTheme(c) })
	a.syncTheme(c)
	ui.Watch(func() struct {
		mode     string
		themes   uint64
		draft    uint64
		osAccent s.Color
		font     string
	} {
		_ = c.Locale()
		_ = a.sig.revSettingsForm.Get()
		_ = a.sig.appRuntime.Get()
		return struct {
			mode     string
			themes   uint64
			draft    uint64
			osAccent s.Color
			font     string
		}{
			mode:     a.sig.theme.Get(),
			themes:   a.sig.revThemes.Get(),
			draft:    a.sig.revThemeDraft.Get(),
			osAccent: c.Preferences().Accent,
			font:     a.effectiveUIFont(),
		}
	}, func(_, _ struct {
		mode     string
		themes   uint64
		draft    uint64
		osAccent s.Color
		font     string
	}) {
		a.syncTheme(c)
	})
	a.registerDarkMemo(c)
	a.bindNowHandoff(c)

	shown := func() bool {
		return a.sidebarOpen() && a.sig.screen.Get() != ScreenSetup
	}
	type sideState struct {
		open     bool
		measured bool
	}
	readSide := func() sideState {
		return sideState{open: shown(), measured: winSize.Get().Width > 0}
	}
	initSideState := ui.Untrack(readSide)
	initSide := float32(0)
	if initSideState.open {
		initSide = sidebarWidth
	}
	side := ui.NewAnimated(initSide, ui.Animation{Duration: sidebarSlide, Ease: ui.EaseOut})
	ui.Watch(readSide, func(next, prev sideState) {
		target := float32(0)
		if next.open {
			target = sidebarWidth
		}
		if !prev.measured && next.measured {
			// Initial viewport measurement (e.g. WASM before first ResizeObserver /
			// drawFrame) settles the sidebar at once instead of sliding in from 0.
			side.Jump(target)
			return
		}
		side.Animate(target, a.tune.slowed(ui.Animation{Duration: sidebarSlide, Ease: ui.EaseOut}))
	})

	ui.Effect(func() {
		_ = a.isCompact()
	})
	sideWidth := func() float32 {
		sw := side.Get()
		if sw < 0.5 {
			return 0
		}
		return sw
	}
	pageWidth := func() float32 {
		return max(0, winSize.Get().Width-sideWidth())
	}
	titleClear := &titleClearance{
		leftW:  ui.NewSignal(float32(0)),
		rightW: ui.NewSignal(float32(0)),
	}

	root := ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill))
	a.linkTarget(root)
	a.bindOrderRoot(root)
	a.bindQueueRoot(root)
	a.flightQ(root)

	root.Children(func() {
		a.wallpaperLayer()
		page := ui.Row().Style(s.Width(s.Fill), s.Grow(1), s.Basis(0), s.MinHeight(0), s.Align(s.Stretch))
		page.Children(func() {
			a.sidebar(vib, side)
			main := ui.Box().Style(
				s.Grow(1), s.Shrink(1), s.MinWidth(0),
				s.Background(func() s.Color {
					_ = a.sig.revThemes.Get()
					_ = a.sig.revThemeDraft.Get()
					if ThemeHasWallpaper(a.activeThemeDef()) {
						return s.Transparent
					}
					return adaptiveInk.Ground
				}),
				s.Overflow(func() s.OverflowMode {
					_ = a.sig.fly.Get()
					if !a.fly.overSidebar() {
						return s.Clip
					}
					return s.Visible
				}),
			)
			mainSize := main.Size()
			ui.Watch(mainSize.Get, func(sz, _ ui.Size) {
				a.fly.main = main.LayoutBounds()
				a.sig.mainSize.Set(sz)
			})
			ui.Effect(func() {
				_ = mainSize.Get()
				_ = a.sig.fly.Get()
				a.fly.main = main.LayoutBounds()
			})
			main.Children(func() {
				// Absolute children paint above the flow, in the order they
				// are built, so the content is a layer of its own over the
				// backdrop.
				a.backdrop()
				content := ui.Column().Key("content").Style(s.Position(s.Absolute), s.Top(0), s.Left(0), s.Right(0), s.Bottom(0))
				a.growUnder(content)
				content.Children(func() {
					ui.Show(func() bool { return a.sig.screen.Get() == ScreenSetup }, func() {
						a.setupScreen()
					}, func() {
						a.titleBar(sideWidth, func() bool {
							_ = a.sig.fly.Get()
							return !a.fly.grow
						}, titleClear)
						ui.Box().Style(s.Grow(1), s.MinHeight(0)).Children(func() { a.screens(pageWidth) })
					})
				})
				ui.Show(func() bool {
					_ = a.sig.fly.Get()
					sc := a.sig.screen.Get()
					return a.fly.grow && sc != ScreenSetup && (sc == ScreenAlbum || a.fly.moving)
				}, func() {
					a.growDim()
					a.growSurface(sideWidth, pageWidth, titleClear)
					ui.Show(func() bool {
						_ = a.sig.fly.Get()
						return a.fly.moving
					}, func() {
						a.flightGuard()
					})
				})
				// Home's field is where links land there; elsewhere a card
				// over the page shows it.
				ui.Show(func() bool {
					return a.sig.linkOver.Get() && a.sig.screen.Get() != ScreenHome && a.sig.screen.Get() != ScreenSetup
				}, func() {
					a.dropZone()
				})
			})
		})
		ui.Show(func() bool { return a.sig.screen.Get() != ScreenSetup }, func() {
			a.sidebarToggle()
			a.playerTitleSlot(shown, titleClear)
		})
		a.codecDragGhost()
		a.queueDragGhost()
		a.playerOverlay(page)
	})
	a.deleteDialog()
	a.removeDialog()
	a.clearDialog()
	a.artistConfirmDialog()
	a.downloadSheet()
	a.hookDialog()
	a.ruleDialog()
	a.toast()
	a.tunePanel()
	a.scrollbars()
	// Last: keep root transparent when vibrancy paints behind the sidebar.
	c.Root().Style(s.Background(func() s.Color {
		if vib.Get() {
			return s.Transparent
		}
		return adaptiveInk.Ground
	}))
}

// shortcuts are the window's keys: Cmd+1 home, Cmd+2 the queue, Cmd+3 the
// library, Cmd+, settings, Cmd+L home's field from any screen, and the
// sidebar's, which the View menu holds on macOS (sidebarKey).
func (a *App) shortcuts() {
	a.ensureSignals()
	k := &a.keys
	if k.home == nil {
		k.toggle, k.field = a.ToggleSidebar, a.FocusField
		k.home = func() { a.Go(ScreenHome) }
		k.queue = func() { a.Go(ScreenQueue) }
		k.library = func() {
			if a.Store.AppleLibraryOn() {
				a.Go(ScreenLibrary)
			}
		}
		k.settings = func() { a.Go(ScreenSettings) }
		k.tune = func() {
			a.SetTuneOpen(!a.tune.open)
		}
	}
	if runtime.GOOS != "darwin" {
		ui.Shortcut(sidebarMods, ui.KeyS, k.toggle)
	}
	ui.Shortcut(ui.Cmd, ui.KeyL, k.field)
	ui.Shortcut(ui.Cmd, ui.Key1, k.home)
	ui.Shortcut(ui.Cmd, ui.Key2, k.queue)
	ui.Shortcut(ui.Cmd, ui.Key3, k.library)
	ui.Shortcut(ui.Cmd, ui.KeyComma, k.settings)
	ui.Shortcut(ui.Ctrl|ui.Alt, ui.KeyM, k.tune)
	ui.Show(func() bool { return a.sig.screen.Get() == ScreenAlbum && !a.playerExpanded() }, func() {
		ui.Shortcut(0, ui.KeyEscape, func() {
			if a.tune.rec.viewing {
				a.exitMotionPlayback()
				return
			}
			a.Back()
		})
	})
	ui.Show(func() bool { return a.sig.screen.Get() == ScreenHome && !a.playerExpanded() }, func() {
		a.homeKeys()
	})
}

// captionGap is the room kept between the title bar's buttons and the window
// buttons at its right. Windows' caption buttons are 46 wide and take
// the hover over their whole box, so a button 8 from them is a slip away
// from Close; the other systems' controls are small and round.
var captionGap = captionGapFor(runtime.GOOS)

func captionGapFor(goos string) float32 {
	if goos == "windows" {
		return 16
	}
	return 8
}

// titleClearance tracks the active album title bar's leading (Back) and
// trailing (actions) widths so the centered title-bar mini player can stay
// fixed at window center whenever space permits and yield cleanly only when
// narrow windows would otherwise collide with the buttons.
type titleClearance struct {
	leftOwner, rightOwner ui.Element
	leftW, rightW         *ui.Signal[float32]
}

// titleBar is the content's top strip, which drags the window, clear of
// the window controls; with the sidebar closed it keeps the traffic lights
// and the sidebar button (sidebarToggle) on the content's own ground, and
// smoothly follows the animated sidebar width as it opens or closes.
func (a *App) titleBar(sideWidth func() float32, page func() bool, tc *titleClearance) {
	c := ui.Current()
	bar := c.TitleBar()
	ui.Row().Style(
		s.Height(func() s.Length { return s.Px(max(52, bar.Get().Height)) }),
		s.PaddingStart(func() float32 {
			return max(18, toggleRight(bar.Get())+10-sideWidth())
		}),
		s.PaddingEnd(func() float32 {
			if r := bar.Get().Right; r > 0 {
				return r + captionGap
			}
			return 18
		}),
		s.Gap(10), s.Align(s.Center),
	).DragWindow().Children(func() {
		// Back and the page's buttons come and go with the page, Back
		// naming where it went.
		album := func() bool {
			_ = a.sig.fly.Get()
			return page() && (a.sig.screen.Get() == ScreenAlbum || a.fly.moving)
		}
		ui.Show(album, func() {
			backWrap := ui.Row().Style(s.Align(s.Center))
			if tc != nil {
				tc.leftOwner = backWrap
				backSize := backWrap.Size()
				ui.Watch(backSize.Get, func(sz, _ ui.Size) {
					if tc.leftOwner == backWrap {
						tc.leftW.Set(sz.Width)
					}
				})
				ui.OnCleanup(func() {
					if tc.leftOwner == backWrap {
						tc.leftOwner = ui.Element{}
						tc.leftW.Set(0)
					}
				})
			}
			backWrap.Children(func() {
				type backKey struct {
					in   bool
					text string
				}
				ui.DynamicOn(func() backKey {
					_ = a.sig.revSearch.Get()
					_ = a.sig.revArtist.Get()
					in := a.sig.screen.Get() == ScreenAlbum
					if in {
						a.fly.back = a.backLabel()
					}
					return backKey{in: in, text: a.fly.back}
				}, func(bk backKey) {
					b := button(buttonGhost, bk.text, icBack)
					a.flyFade(b)
					b.OnClick(func() {
						if a.Screen == ScreenAlbum {
							a.Back()
						}
					})
				})
			})
		})
		ui.Spacer()
		ui.Show(album, func() {
			acts := ui.Row().Style(s.Gap(8), s.Align(s.Center))
			if tc != nil {
				tc.rightOwner = acts
				actsSize := acts.Size()
				ui.Watch(actsSize.Get, func(sz, _ ui.Size) {
					if tc.rightOwner == acts {
						tc.rightW.Set(sz.Width)
					}
				})
				ui.OnCleanup(func() {
					if tc.rightOwner == acts {
						tc.rightOwner = ui.Element{}
						tc.rightW.Set(0)
					}
				})
			}
			a.flyFadeClear(acts)
			acts.Children(func() {
				a.titleActionsBar(func() bool { return a.sig.screen.Get() == ScreenAlbum })
			})
		})
	})
}

// toast shows the store's latest notice for a few seconds.
func (a *App) toast() {
	c := ui.Current()
	tick := ui.NewSignal(uint64(0))
	var cancel func()
	ui.OnCleanup(func() {
		if cancel != nil {
			cancel()
		}
	})
	ui.Effect(func() {
		_ = a.sig.revNotice.Get()
		_ = a.sig.dropping.Get()
		_ = a.sig.dropSinceNano.Get()
		_ = tick.Get()
		if cancel != nil {
			cancel()
			cancel = nil
		}
		var nextWait time.Duration
		if a.dropping != "" && !a.dropSince.IsZero() {
			if age := c.Now().Sub(a.dropSince); age < statusDelay {
				nextWait = statusDelay - age
			}
		}
		n := a.Store.Notice
		if n.Text != "" {
			if age := c.Now().Sub(n.At); age < 4*time.Second {
				rem := 4*time.Second - age
				if nextWait == 0 || rem < nextWait {
					nextWait = rem
				}
			}
		}
		if nextWait > 0 {
			cancel = c.After(nextWait, func() { tick.Set(tick.Peek() + 1) })
		}
	})
	ui.Show(func() bool {
		_ = a.sig.revNotice.Get()
		_ = a.sig.dropping.Get()
		_ = a.sig.dropSinceNano.Get()
		_ = tick.Get()
		if a.waited(a.dropping != "", a.dropSince) {
			return true
		}
		n := a.Store.Notice
		return n.Text != "" && c.Now().Sub(n.At) < 4*time.Second
	}, func() {
		ui.Overlay(func() {
			type toastKey struct {
				text     string
				err      bool
				dropping bool
				dock     bool
			}
			ui.DynamicOn(func() toastKey {
				_ = a.sig.revNotice.Get()
				_ = a.sig.dropping.Get()
				_ = a.sig.dropSinceNano.Get()
				_ = a.sig.screen.Get()
				_ = a.sig.revOmni.Get()
				_ = a.sig.artistActive.Get()
				_ = tick.Get()
				dropping := a.waited(a.dropping != "", a.dropSince)
				n := a.Store.Notice
				text := n.Text
				if dropping {
					text = locales.ToastLookingUpLink()
				}
				return toastKey{text: text, err: n.Error && !dropping, dropping: dropping, dock: a.dockShown()}
			}, func(tk toastKey) {
				ic, col := icCheck, adaptiveInk.ToastOK
				if tk.err {
					ic, col = icCross, adaptiveInk.ToastBad
				}
				if tk.dropping {
					ic, col = icLink, adaptiveInk.ToastAccent
				}
				bottom := float32(24)
				if tk.dock {
					bottom = dockBottom + dockHeight + 12
				}
				ui.Row().Style(
					s.Attach(s.AnchorBottom, s.AnchorBottom), s.Bottom(bottom),
					s.Padding(9, 14, 9, 14), s.Gap(8), s.Radius(radiusFull), s.Align(s.Center),
					s.Background(adaptiveInk.Pill),
					s.Shadow(s.BoxShadow{X: 0, Y: 12, Blur: 32, Spread: 0, Color: s.RGBA(0, 0, 0, 0.35)}),
				).Children(func() {
					ui.Icon(ic).Style(s.FontSize(13), s.TextColor(col))
					ui.Text(tk.text).Style(s.FontSize(12.5), s.FontWeight(600), s.TextColor(adaptiveInk.PillInk))
				})
			})
		})
	})
}

// jobPalette is the palette of the asset a job shows: its motion cover's
// while that plays, else the still cover's. Pairing a motion asset with the
// still's palette puts dark text on a dark video (domain.Job).
func jobPalette(j *store.Job, motion bool) Palette {
	if motion && j.MotionArtworkURL != "" && j.MotionArtworkBgColor != "" {
		return ParsePalette(j.MotionArtworkBgColor, j.MotionArtworkTextColor1, j.MotionArtworkTextColor2, j.MotionArtworkTextColor3, j.MotionArtworkTextColor4)
	}
	return ParsePalette(j.ArtworkBgColor, j.ArtworkTextColor1, j.ArtworkTextColor2, j.ArtworkTextColor3, j.ArtworkTextColor4)
}

// primePageText resolves the common localized heading and navigation faces
// after first paint, one per frame on desktop and in short batches on
// Canvas. A cold font match can cost more than a whole layout. Stop if a page
// switch starts: the destination needs that frame's budget for itself.
func (a *App) primePageText(c *ui.Context) {
	face := func(size float32, weight s.Weight) s.Attr { return s.Of(s.FontSize(size), s.FontWeight(weight)) }
	type sample struct {
		text  string
		attrs s.Attr
	}
	samples := []sample{
		{locales.NavLibrary(), displayStyle(22)},
		{locales.SettingsNavAccount(), face(13, 500)},
		{locales.SettingsNavStatus(), face(13, 600)},
		{locales.QueueNewestFirst(), face(12, 400)},
		{locales.NavLibrary(), face(11.5, 500)},
		{locales.NavSettings(), face(16, 650)},
		{locales.SettingsNavThisApp(), face(11.5, 600)},
		{locales.SettingsNavStatus(), displayStyle(20)},
		{locales.StatusAllGood(), displayStyle(30)},
		{locales.StatusOff(), displayStyle(26)},
		{locales.ActionDetails(), face(12.5, 650)},
		{locales.NavQueue(), displayStyle(heroTitle)},
		{locales.NavQueue(), face(10, 600)},
		{locales.QueueNewestFirst(), face(13.5, 600)},
	}
	// Linux font fallback and the first glyph of each numeric face can
	// otherwise land together on the frame opening the status board.
	const digits = "0123456789"
	if runtime.GOOS == "linux" {
		samples = append(samples,
			sample{locales.SettingsTracksUnit(0), face(30*0.44, 600)},
			sample{digits, displayStyle(30)},
			sample{digits, s.Of(face(12, 400), s.FontFeatures("tnum"))},
			sample{locales.QueueNewestFirst(), face(11, 600)},
			sample{digits, displayStyle(heroTitle)},
			sample{digits, face(15, 400)},
		)
	}
	// Canvas rasterizes a separate mask for each shade. Prepare the
	// navigation and the first fields in the same ink they will use.
	var muted []sample
	if runtime.GOOS == "js" {
		samples = append(samples, sample{digits, displayStyle(30)}, sample{digits, displayStyle(26)})
		muted = append(muted, sample{digits, s.Of(face(12, 400), s.FontFeatures("tnum"))})
		for _, group := range settingsNav {
			if group.title != nil {
				muted = append(muted, sample{group.title(), face(11.5, 600)})
			}
			for _, p := range group.pages {
				if p.id == "" || !a.showSettingsPage(p) {
					continue
				}
				muted = append(muted, sample{p.label(), face(13, 500)})
				if slices.Contains(statusBoardOrder, p.id) {
					samples = append(samples, sample{p.label(), face(13, 600)})
				}
				switch p.id {
				case "account", "library_sync", "quality":
					samples = append(samples, sample{p.label(), displayStyle(20)})
					for _, field := range fieldsOf(p.id) {
						samples = append(samples, sample{field.Label(), face(13, 600)})
						if msg := field.Help(); msg != "" {
							muted = append(muted, sample{msg, face(12, 400)})
						}
					}
				}
			}
		}
	}
	foreground := len(samples)
	samples = append(samples, muted...)
	start, i := a.Screen, -1
	ui.OnFrame(func(ui.Frame) bool {
		if a.Screen != start || c.WindowHidden().Peek() {
			return false
		}
		if i < 0 {
			i++
			return true
		}
		t := time.Now()
		for i < len(samples) {
			q := samples[i]
			l := c.ShapeText(q.text, q.attrs, 0)
			if runtime.GOOS == "js" || runtime.GOOS == "linux" && q.text == digits {
				ink := adaptiveInk.Fg
				if i >= foreground {
					ink = adaptiveInk.Muted
				}
				c.PrepareText(l, ink)
			}
			i++
			if runtime.GOOS != "js" || time.Since(t) >= 2*time.Millisecond {
				break
			}
		}
		return i < len(samples)
	})
}

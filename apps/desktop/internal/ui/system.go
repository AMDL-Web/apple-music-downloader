package ui

import (
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/widgets"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/format"
)

var statusBoardOrder = []string{"server", "account", "quality", "files", "jobs", "library_sync", "hooks", "logging"}

func statusBoardSpan(id string, cols int, narrow bool) int {
	switch {
	case cols == 4:
		switch id {
		case "server", "account", "hooks", "logging":
			return 2
		}
	case cols == 2 && narrow && (id == "server" || id == "account"):
		// Side by side, the server's word would be cut short.
		return 2
	}
	return 1
}

// Both skeletons and live tiles keep the same rhythm. A missing chart
// or an extra account must not displace the sections below the board.
const statusCardHeight, statusCardGap = 150, 14

func statusColumns(width float32) int {
	switch {
	case width >= 940:
		return 4
	case width < 500:
		return 1
	}
	return 2
}

// statusBoard is Settings' first page: one tile per domain of the backend,
// each opening its section, as the web console's board. Each card owns its own
// domain-scoped Memo so updating one metric never rebuilds sibling cards.
func (a *App) statusBoard(widthFn func() float32) {
	c := ui.Current()
	sv := &a.Store.Server
	order := statusBoardOrder
	if a.BrowserFiles != nil {
		order = []string{"account", "quality", "files", "jobs", "library_sync", "logging"}
	}
	type boardLayoutKey struct {
		ready        bool
		cols         int
		narrow       bool
		reduceMotion bool
	}
	ui.DynamicOn(func() boardLayoutKey {
		_ = a.sig.revServer.Get()
		_ = a.sig.revConn.Get()
		width := widthFn()
		ready := !sv.Read.IsZero()
		return boardLayoutKey{
			ready:        ready,
			cols:         statusColumns(width),
			narrow:       width < 780,
			reduceMotion: !ready && c.Preferences().ReduceMotion,
		}
	}, func(lk boardLayoutKey) {
		ui.Box().Style(style.Columns(style.Repeat(lk.cols, style.Fr(1))), style.Gap(statusCardGap)).Children(func() {
			if !lk.ready {
				// Match the real bento grid's column spans and row heights so
				// slow WAN backends do not jump sibling sections on load.
				var pulse *ui.Animated
				if !lk.reduceMotion {
					pulse = ui.Loop(1400*time.Millisecond, ui.Bounce(ui.EaseInOut))
				}
				for _, id := range order {
					attrs := []style.Attr{
						style.Height(statusCardHeight),
						style.Radius(radiusTile),
						style.Background(adaptiveInk.Track),
					}
					if pulse != nil {
						attrs = append(attrs, ui.LiveOpacity(func() float32 { return 0.55 + 0.45*pulse.Get() }))
					} else {
						attrs = append(attrs, style.Opacity(0.75))
					}
					if span := statusBoardSpan(id, lk.cols, lk.narrow); span > 1 {
						attrs = append(attrs, style.ColumnSpan(span))
					}
					ui.Box().Key("skel-" + id).Style(attrs...)
				}
				return
			}
			for _, domainID := range order {
				id := domainID
				span := statusBoardSpan(id, lk.cols, lk.narrow)
				el := a.domainCard(id, span)
				el.Style(style.Cursor(style.CursorPointer), style.Hover(style.Background(adaptiveInk.Raise2))).OnClick(func() {
					if a.isPhone() {
						target := id
						if target == "" {
							target = "status"
						}
						a.setMobileSettingsSection(target)
					}
					a.showSection(id)
				})
			}
		})
	})
}

// domainCard shows one summary and opens its section.
func (a *App) domainCard(id string, span int) ui.Element {
	sv := &a.Store.Server
	switch id {
	case "server":
		return a.healthCard(sv, span)
	case "account":
		return a.accountCard(sv, span)
	case "quality":
		return a.downloadedCard(sv, span)
	case "files":
		if a.BrowserFiles != nil {
			return statusCard("files", span, icDisk, locales.SettingsNavFiles(), func() {}, func() {
				if s := a.set.browserFiles; s != nil {
					ui.Text(func() string { return locales.BrowserFilesCount(s.Get().Count) }).
						Style(style.FontSize(24), style.FontWeight(600), style.SingleLine(true))
					ui.Spacer()
					cardFootFn(func() string { return s.Get().help() })
				} else {
					cardFoot(locales.BrowserFilesUnavailable())
				}
			})
		}
		return a.filesCard(sv, span)
	case "jobs":
		return a.workersCard(sv, span)
	case "library_sync":
		return a.syncCard(sv, span)
	case "hooks":
		return a.hooksCard(sv, span)
	case "logging":
		return a.logsCard(sv, span)
	}
	return ui.Element{}
}

// statusCard keeps the same heading, inset and surface as a settings group.
// Let the text shrink before crowding the adjacent column.
func statusCard(key string, span int, ic *ui.SVG, title string, chips, body func()) ui.Element {
	el := settingsCard().Key(key).Label(title).Style(style.MinWidth(0),
		style.Height(statusCardHeight), style.Padding(14, padCard), style.Gap(6))
	if span > 1 {
		el.Style(style.ColumnSpan(span))
	}
	el.Children(func() {
		ui.Row().Style(style.Height(22), style.Gap(8), style.Align(style.Center)).Children(func() {
			ui.Icon(ic).Style(style.FontSize(14), style.TextColor(adaptiveInk.Muted))
			settingsHeading(title).Style(style.NoShrink(true))
			ui.Spacer()
			chips()
		})
		body()
	})
	return el
}

// Keep summaries on one line; expose full paths and diagnostics on hover.
func cardFoot(s string) {
	cardFootFn(func() string { return s })
}

func cardFootFn(text func() string) ui.Element {
	return ui.Text(text).TooltipTruncated().Style(
		style.FontSize(12), style.FontFeatures("tnum"), style.SingleLine(true),
		style.TextColor(adaptiveInk.Muted), style.Ellipsis("…"), style.MinWidth(0),
	)
}

func (a *App) healthCard(sv *store.Server, span int) ui.Element {
	type healthState struct {
		word string
		glow style.Color
		ver  string
		rev  string
		foot string
	}
	healthMemo := ui.NewMemo(func() healthState {
		_ = a.sig.revServer.Get()
		_ = a.sig.revConn.Get()
		hs := healthState{
			word: locales.StatusAllGood(),
			glow: adaptiveInk.Accent,
			foot: locales.StatusAllAnswer(),
		}
		var problems []string
		switch {
		case sv.Health == nil:
			hs.word, hs.glow = locales.StatusUnreachable(), adaptiveInk.Bad
			problems = append(problems, sv.HealthErr)
		default:
			if sv.Health.DatabaseError != "" {
				problems = append(problems, locales.StatusDatabaseErr(sv.Health.DatabaseError))
			}
			if p := accountState(sv.Wrapper, sv.WrapperErr).problem; p != "" {
				problems = append(problems, p)
			} else if p := accountIssueLabel(activeAccountIssue(sv.Accounts)); p != "" {
				problems = append(problems, p)
			}
			if sv.Health.Status != "ok" || len(problems) > 0 {
				hs.word, hs.glow = locales.StatusNeedsLook(), adaptiveInk.Warn
			}
		}
		if sv.System != nil {
			hs.ver, hs.rev = sv.System.Version, shortCommit(sv.System.Commit)
			hs.foot = locales.StatusAllAnswerUptime(uptime(sv.System.UptimeSeconds))
		}
		if len(problems) > 0 {
			hs.foot = strings.Join(problems, " · ")
		}
		return hs
	})
	return statusCard("health", span, icServer, locales.SettingsNavServer(), func() {
		ui.DynamicOn(func() [2]string {
			hs := healthMemo.Get()
			return [2]string{hs.ver, hs.rev}
		}, func(chips [2]string) {
			for _, ch := range chips {
				if ch != "" {
					chip(ch, style.Color{}).Style(style.Shrink(1), style.MinWidth(0))
				}
			}
		})
	}, func() {
		ui.Row().Style(style.Gap(12), style.Grow(1), style.Align(style.Center)).Children(func() {
			displayFn(func() string { return healthMemo.Get().word }, 30).TooltipTruncated().Style(
				style.Grow(1), style.Shrink(1), style.MinWidth(0), style.SingleLine(true), style.Ellipsis("…"))
			a.planetFn(func() style.Color { return healthMemo.Get().glow })
		})
		cardFootFn(func() string { return healthMemo.Get().foot })
	})
}

// planetFn is the health card's glowing sphere, lit from the top left in
// glowFn()'s color. It breathes slowly unless the system asks for less motion,
// responding live to ReduceMotion preference changes.
func (a *App) planetFn(glowFn func() style.Color) {
	c := ui.Current()
	deep := style.Hex("#05104b")
	inset := style.BoxShadow{Spread: 1, Color: style.RGBA(255, 255, 255, 0.08), Inset: true}
	ui.DynamicOn(func() bool {
		return c.Preferences().ReduceMotion || a.sig.screen.Get() != ScreenSettings || a.playerExpanded() || a.scrollState("settings").Y() >= 320
	}, func(reduced bool) {
		var breathAnim *ui.Animated
		if !reduced {
			breathAnim = ui.Loop(5*time.Second, ui.Bounce(ui.EaseInOut))
		}
		ui.DynamicOn(glowFn, func(glow style.Color) {
			mid := adaptiveInk.PlanetAccentMid
			switch glow {
			case adaptiveInk.Warn:
				mid = adaptiveInk.PlanetWarnMid
			case adaptiveInk.Bad:
				mid = adaptiveInk.PlanetBadMid
			}
			attrs := []style.Attr{
				style.Width(58), style.Height(58), style.NoShrink(true), style.Radius(radiusFull), style.Overflow(style.Clip),
				ui.GradientFill(ui.LinearGradient{Angle: 135, Stops: []ui.GradientStop{
					{Color: style.Hex("#f7ebf6"), At: 0},
					{Color: glow, At: 0.3},
					{Color: mid, At: 0.75},
					{Color: deep, At: 1},
				}}),
				style.Shadow(inset),
				style.BorderWidth(1), style.BorderColor(adaptiveInk.CoverBorder),
			}
			// Wrap the orb so its breathing ambient halo composites in float32
			// with IGN dithering over the live card surface (preserving hover
			// fill, borders, and wallpaper glass).
			ui.Box().Style(style.Width(58), style.Height(58), style.NoShrink(true)).Children(func() {
				haloFor := func(b float32) widgets.SoftShadow {
					return widgets.SoftShadow{
						Blur:   22 + 12*b,
						Radius: 29,
						Color:  glow.Alpha(0.25 + 0.15*b),
						Ground: style.Transparent,
						Pad:    64,
					}
				}
				if breathAnim != nil {
					widgets.ShowSoftShadow(func() widgets.SoftShadow {
						return haloFor(breathAnim.Get())
					})
				} else {
					widgets.ShowSoftShadowStatic(haloFor(0.5))
				}
				// The light's reflection, high on the left.
				ui.Box().Style(attrs...).Children(func() {
					ui.Box().Style(
						style.Width(22), style.Height(19), style.Radius(radiusFull),
						style.Position(style.Absolute), style.Left(10), style.Top(7),
					).Draw(func(paint *ui.Painter, r ui.Rect) {
						// A radial gradient keeps the reflection on the main pass. Blur
						// would allocate a transient FBO on every breathing tick.
						paint.FillRadialGradient(r, ui.RadialGradient{
							Center: ui.Point{X: .5, Y: .5}, Radius: r.W / 2,
							Stops: []ui.GradientStop{
								{Color: style.RGBA(255, 255, 255, .55), At: 0},
								{Color: style.RGBA(255, 255, 255, 0), At: 1},
							},
						}, r.H/2)
					})
				})
			})
		})
	})
}

func (a *App) workersCard(sv *store.Server, span int) ui.Element {
	type workersSnap struct {
		hasSys   bool
		active   int
		workers  int
		depth    int
		capacity int
		poolDL   int
		nSamples int
		samples  [12]int
	}
	wm := ui.NewMemo(func() workersSnap {
		_ = a.sig.revServer.Get()
		if sv.System == nil {
			return workersSnap{}
		}
		j := sv.System.Jobs
		ws := workersSnap{
			hasSys:   true,
			active:   j.Active,
			workers:  j.Workers,
			depth:    j.QueueDepth,
			capacity: j.QueueCapacity,
			poolDL:   sv.System.Pools.Downloads,
		}
		act := sv.Active
		if len(act) > len(ws.samples) {
			act = act[len(act)-len(ws.samples):]
		}
		ws.nSamples = len(act)
		copy(ws.samples[:], act)
		return ws
	})
	depthChipMemo := ui.NewMemo(func() string {
		ws := wm.Get()
		if !ws.hasSys {
			return ""
		}
		return locales.StatusQueueDepth(ws.depth, ws.capacity)
	})
	hasSysMemo := ui.NewMemo(func() bool { return wm.Get().hasSys })
	activeMemo := ui.NewMemo(func() int { return wm.Get().active })
	ofBusyMemo := ui.NewMemo(func() string { return locales.StatusOfBusy(wm.Get().workers) })
	busyBeforeMemo := ui.NewMemo(func() bool {
		ws := wm.Get()
		if ws.nSamples <= 1 {
			return false
		}
		for i := 0; i < ws.nSamples-1; i++ {
			if ws.samples[i] > 0 {
				return true
			}
		}
		return false
	})
	return statusCard("workers", span, icQueue, locales.SettingsNavJobs(), func() {
		ui.DynamicOn(depthChipMemo.Get, func(ch string) {
			if ch != "" {
				chip(ch, style.Color{}).Style(style.Shrink(1), style.MinWidth(0))
			}
		})
	}, func() {
		ui.Show(hasSysMemo.Get, func() {
			ui.Row().Style(style.Align(style.Baseline), style.Gap(3)).Children(func() {
				ui.Textf("%d", activeMemo).Style(displayStyle(30), style.SingleLine(true))
				ui.Text(ofBusyMemo.Get).Style(style.FontSize(30*0.44), style.FontWeight(600), style.TextColor(adaptiveInk.Muted), style.SingleLine(true))
			})
			ui.Show(busyBeforeMemo.Get, func() {
				barsLive(12, adaptiveInk.Accent, func(slot int) (float64, bool) {
					ws := wm.Get()
					j := slot - (12 - ws.nSamples)
					if j < 0 || j >= ws.nSamples {
						return 0, false
					}
					return float64(ws.samples[j]) / float64(max(ws.workers, 1)), true
				})
			}, func() {
				// Keep the footer on the same baseline when samples arrive.
				ui.Box().Style(style.Height(barsHeight))
			})
			cardFootFn(func() string { return locales.StatusDownloadPool(wm.Get().poolDL) })
		}, func() {
			bigValue("—", "", 30)
			cardFoot(locales.SettingsLogsNoSay())
		})
	})
}

func (a *App) downloadedCard(sv *store.Server, span int) ui.Element {
	firstCodecMemo := ui.NewMemo(func() string {
		if first := strs(a.configVal("download.quality_priority")); len(first) > 0 {
			return locales.StatusCodecFirst(codecName(first[0]))
		}
		return ""
	})
	type dlStatsSnap struct {
		hasStats bool
		tracks   int
		failed   int
		written  int64
		top      int
		nDays    int
		days     [store.StatsDays]int
	}
	dm := ui.NewMemo(func() dlStatsSnap {
		_ = a.sig.revServer.Get()
		if sv.Stats == nil {
			return dlStatsSnap{}
		}
		ds := dlStatsSnap{hasStats: true, top: 1}
		daily := sv.Stats.Daily
		for _, d := range daily {
			ds.tracks += d.TracksCompleted
			ds.failed += d.JobsFailed
			ds.written += d.BytesWritten
			ds.top = max(ds.top, d.TracksCompleted)
		}
		if len(daily) > len(ds.days) {
			daily = daily[len(daily)-len(ds.days):]
		}
		ds.nDays = len(daily)
		for i, d := range daily {
			ds.days[i] = d.TracksCompleted
		}
		return ds
	})
	hasStatsMemo := ui.NewMemo(func() bool { return dm.Get().hasStats })
	tracksMemo := ui.NewMemo(func() int { return dm.Get().tracks })
	nDaysMemo := ui.NewMemo(func() int { return dm.Get().nDays })
	return statusCard("downloaded", span, icNote, locales.SettingsNavQuality(), func() {
		ui.DynamicOn(firstCodecMemo.Get, func(ch string) {
			if ch != "" {
				chip(ch, style.Color{}).Style(style.Shrink(1), style.MinWidth(0))
			}
		})
	}, func() {
		ui.Show(hasStatsMemo.Get, func() {
			ui.Row().Style(style.Align(style.Baseline), style.Gap(3)).Children(func() {
				ui.Textf("%d", tracksMemo).Style(displayStyle(30), style.SingleLine(true))
				ui.Text(func() string { return locales.SettingsTracksUnit(tracksMemo.Get()) }).Style(style.FontSize(30*0.44), style.FontWeight(600), style.TextColor(adaptiveInk.Muted), style.SingleLine(true))
			})
			ui.DynamicOn(nDaysMemo.Get, func(slots int) {
				barsLive(slots, adaptiveInk.TileLibrary, func(slot int) (float64, bool) {
					ds := dm.Get()
					if slot >= ds.nDays {
						return 0, false
					}
					return float64(ds.days[slot]) / float64(max(ds.top, 1)), true
				})
			})
			cardFootFn(func() string {
				ds := dm.Get()
				written := locales.StatusWritten(format.Bytes(ds.written))
				if ds.failed > 0 {
					written = locales.StatusWrittenFailed(format.Bytes(ds.written), locales.CountJobs(ds.failed))
				}
				return locales.StatusDays(store.StatsDays) + " · " + written
			})
		}, func() {
			bigValue("—", "", 30)
			cardFoot(locales.StatusNoStats())
		})
	})
}

// barsHeight is the height of a card's column chart.
const barsHeight = 26

// barsLive is a retained column chart of slots bars whose normalized values
// (0..1) update reactively without recreating bar elements. Per-slot Memos
// ensure unchanged bars skip style bindings on updates.
func barsLive(slots int, col style.Color, valueAt func(slot int) (val float64, present bool)) {
	type barState struct {
		h      float32
		active bool
	}
	ui.Row().Style(style.Height(barsHeight), style.Gap(3), style.Align(style.End)).Children(func() {
		for i := range slots {
			slot := i
			bm := ui.NewMemo(func() barState {
				v, ok := valueAt(slot)
				if !ok || v == 0 {
					return barState{h: 2, active: false}
				}
				return barState{h: max(2, float32(v)*barsHeight), active: true}
			})
			ui.Box().Key(slot).Style(
				style.Grow(1),
				style.Radius(radiusInner),
				style.Dynamic(func() style.Attr {
					bar := bm.Get()
					fill := adaptiveInk.Track
					if bar.active {
						fill = col.Alpha(0.85)
					}
					return style.Of(style.Height(bar.h), style.Background(fill))
				}),
			)
		}
	})
}

// filesCard is the free space of the downloads folder's disk, and of the
// temporary folder's when it says another.
func (a *App) filesCard(sv *store.Server, span int) ui.Element {
	type filesSnap struct {
		hasDL    bool
		dlFree   int64
		dlTotal  int64
		dlPath   string
		dlErr    string
		showTemp bool
		tempFree int64
	}
	fm := ui.NewMemo(func() filesSnap {
		_ = a.sig.revServer.Get()
		var fs filesSnap
		if st := sv.DownloadsStorage(); st != nil {
			fs.hasDL = true
			fs.dlFree, fs.dlTotal, fs.dlPath, fs.dlErr = st.FreeBytes, st.TotalBytes, st.Path, st.Error
		}
		sameVol, known := sv.SameVolume()
		if t := sv.TempStorage(); t != nil && t.Error == "" && (!known || !sameVol) {
			fs.showTemp = true
			fs.tempFree = t.FreeBytes
		}
		return fs
	})
	totalChipMemo := ui.NewMemo(func() string {
		fs := fm.Get()
		if fs.hasDL && fs.dlTotal > 0 {
			return format.Bytes(fs.dlTotal)
		}
		return ""
	})
	return statusCard("files", span, icDisk, locales.SettingsNavFiles(), func() {
		ui.DynamicOn(totalChipMemo.Get, func(ch string) {
			if ch != "" {
				chip(ch, style.Color{}).Style(style.Shrink(1), style.MinWidth(0))
			}
		})
	}, func() {
		ui.DynamicOn(fm.Get, func(fs filesSnap) {
			if !fs.hasDL || fs.dlErr != "" || fs.dlTotal == 0 {
				bigValue("—", "", 30)
				ui.Box().Style(style.Height(8))
				why := locales.SettingsLogsNoSay()
				if fs.dlErr != "" {
					why = fs.dlErr
				}
				cardFoot(why)
				return
			}
			v, unit := format.Scale(float64(fs.dlFree))
			bigValue(format.Number(v, 2), locales.PanelFreeUnit(unit), 30)
			used := 1 - float64(fs.dlFree)/float64(fs.dlTotal)
			ui.Box().Style(style.Height(barsHeight), style.Justify(style.Center)).Children(func() {
				meter(used, 8)
			})
			foot := locales.StatusUsed(fs.dlPath, int(used*100+0.5))
			if fs.showTemp {
				foot = locales.StatusTempFree(foot, format.Bytes(fs.tempFree))
			}
			cardFootFn(func() string { return foot }).TruncateMiddle()
		})
	})
}

// meter is a bar of free space, filled to used (0..1) in the disk tiles'
// gold.
func meter(used float64, h float32) {
	used = min(max(used, 0), 1)
	ui.Row().Style(style.Height(h), style.Radius(radiusFull), style.Background(adaptiveInk.Track), style.Overflow(style.Clip)).Children(func() {
		// Rows do not stretch their children's height: each part sets it.
		if used > 0 {
			ui.Box().Style(style.Grow(float32(used)), style.Height(h), style.Radius(radiusFull),
				ui.GradientFill(ui.LinearGradient{From: style.Hex("#8a6a3e"), To: style.Hex("#e2c08a"), Angle: 90}))
		}
		if used < 1 {
			ui.Box().Style(style.Grow(float32(1-used)), style.Height(h))
		}
	})
}

// account is the Apple Music account's state in words: what the Account
// card shows and what Health lists as a problem.
type account struct {
	word, state string
	kind        pillKind
	icon        *ui.SVG
	// note is the next step, or what went wrong.
	note string
	// problem is Health's line; empty when downloads can decrypt.
	problem string
	// signIn means an account can log in through the API now.
	signIn bool
}

// accountState summarizes the Apple Music engine and account readiness for
// the Status page. Health's line stays localized and matches client.WrapperStatus.Problem.
func accountState(w *client.WrapperStatus, err string) account {
	if w == nil {
		return account{word: locales.StatusUnreachable(), state: locales.StatusNoAnswer(), kind: pillBad, icon: icCross, note: err, problem: locales.StatusWrapperNoAnswer()}
	}
	st := wrapperWords(w)
	switch {
	case !w.Ready:
		st.problem = locales.StatusEngineNotReady()
	case !w.LoggedIn:
		if w.Remote != nil && w.Remote.Configured && w.Remote.Error != "" {
			st.problem = locales.StatusRemoteWrapperUnreachable(w.Remote.Error)
		} else {
			st.problem = locales.StatusNoAppleIDSignedIn()
		}
	}
	return st
}

func wrapperWords(w *client.WrapperStatus) account {
	switch {
	case !w.Ready:
		return account{word: locales.StatusStarting(), state: locales.StatusNotReady(), kind: pillWait, note: locales.StatusWrapperNotReady()}
	case !w.LoggedIn:
		note := locales.StatusLogInWrapperMachine()
		if w.LoginSupported {
			note = locales.StatusLogInToDecrypt()
		}
		return account{word: locales.StatusSignedOut(), state: locales.StatusNoAccount(), kind: pillWarn, icon: icWarn, note: note, signIn: w.LoginSupported}
	}
	note := locales.StatusSignedIn()
	if len(w.Regions) > 0 {
		note = locales.StatusStorefronts(strings.ToUpper(strings.Join(w.Regions, ", ")))
	}
	return account{word: locales.StatusSignedIn(), state: locales.SetupReady(), kind: pillOK, icon: icCheck, note: note}
}

func (a *App) accountCard(sv *store.Server, span int) ui.Element {
	type accountSnap struct {
		engineChip string
		word       string
		note       string
		hasWrapper bool
		accSummary string
	}
	am := ui.NewMemo(func() accountSnap {
		_ = a.sig.revServer.Get()
		w := sv.Wrapper
		st := accountState(w, sv.WrapperErr)
		as := accountSnap{
			word:       st.word,
			note:       st.note,
			hasWrapper: w != nil,
		}
		if w != nil && w.Ready {
			switch {
			case w.Remote != nil && w.Remote.Active && w.Remote.Ready && len(sv.Accounts) == 0:
				as.engineChip = locales.StatusEngineRemote()
			case w.Remote != nil && w.Remote.Active && w.Remote.Ready:
				as.engineChip = locales.StatusEngineHybrid()
			default:
				as.engineChip = locales.StatusEngineNative()
			}
		}
		if w != nil && len(sv.Accounts) > 0 {
			var sb strings.Builder
			for _, acc := range sv.Accounts {
				fmt.Fprintf(&sb, "%s:%s:%s:%s:%t:%t:%t:%t;",
					acc.ID, acc.Name, acc.Region, acc.State,
					acc.Enabled, acc.Locked, acc.DeviceLimitReached, acc.NeedsLogin)
			}
			as.accSummary = sb.String()
		}
		return as
	})
	engineChipMemo := ui.NewMemo(func() string { return am.Get().engineChip })
	return statusCard("account", span, icPerson, locales.SettingsNavAccount(), func() {
		ui.DynamicOn(engineChipMemo.Get, func(ch string) {
			if ch != "" {
				chip(ch, style.Color{}).Style(style.Shrink(1), style.MinWidth(0))
			}
		})
	}, func() {
		ui.DynamicOn(am.Get, func(as accountSnap) {
			ui.Column().Style(style.Grow(1), style.Justify(style.Center), style.Gap(6)).Children(func() {
				display(as.word, 30).TooltipTruncated().Style(style.SingleLine(true), style.Ellipsis("…"))
				if as.hasWrapper && len(sv.Accounts) > 0 {
					// The fixed-height card fits one desktop row or at most two
					// phone rows. Keep each label shrinkable within its column.
					row := ui.Row().Style(style.Gap(12))
					if n := len(sv.Accounts); n > 2 {
						row.Style(style.When(a.isPhone, style.Columns(style.Repeat((n+1)/2, style.Fr(1))), style.GapY(2)))
					} else {
						row.Style(style.When(a.isPhone, style.Wrap(true), style.GapY(2)))
					}
					row.Children(func() {
						for _, acc := range sv.Accounts {
							col, stateText, _ := accountStatusVisual(acc.State, acc.Enabled, acc.Locked, acc.DeviceLimitReached, acc.NeedsLogin)
							ui.Row().Key(acc.ID).Style(style.MinWidth(0), style.Shrink(1), style.Gap(6), style.Align(style.Center)).Children(func() {
								ui.Box().Tooltip(stateText).Style(style.Width(6), style.Height(6), style.Radius(radiusFull), style.Background(col), style.NoShrink(true))
								metaText(accountLabel(acc), 12).TooltipTruncated().Style(style.MinWidth(0), style.Shrink(1), style.SingleLine(true), style.Ellipsis("…"))
							})
						}
					})
				}
			})
			if as.note != "" && as.note != as.word {
				cardFoot(as.note)
			} else {
				ui.Box().Style(style.Height(16))
			}
		})
	})
}

func (a *App) syncCard(sv *store.Server, span int) ui.Element {
	type syncSnap struct {
		hasSync  bool
		enabled  bool
		interval int
		foot     string
	}
	sm := ui.NewMemo(func() syncSnap {
		_ = a.sig.revServer.Get()
		l := sv.Sync
		if l == nil {
			return syncSnap{}
		}
		var foot string
		if l.Enabled {
			foot = syncFoot(syncShown(l))
		}
		return syncSnap{
			hasSync:  true,
			enabled:  l.Enabled,
			interval: l.IntervalMinutes,
			foot:     foot,
		}
	})
	intervalChipMemo := ui.NewMemo(func() string {
		ss := sm.Get()
		if ss.enabled && ss.interval > 0 {
			return locales.StatusIntervalMin(ss.interval)
		}
		return ""
	})
	return statusCard("sync", span, icSync, locales.SettingsNavLibrarySync(), func() {
		ui.DynamicOn(intervalChipMemo.Get, func(ch string) {
			if ch != "" {
				chip(ch, style.Color{}).Style(style.Shrink(1), style.MinWidth(0))
			}
		})
	}, func() {
		ui.DynamicOn(sm.Get, func(ss syncSnap) {
			if !ss.hasSync {
				display("—", 24)
				cardFoot(locales.StatusNoLibrarySync())
				return
			}
			if ss.enabled {
				display(locales.StatusOn(), 26)
				cardFoot(ss.foot)
			} else {
				display(locales.StatusOff(), 26)
			}
		})
	})
}

func (a *App) hooksCard(sv *store.Server, span int) ui.Element {
	type hooksSnap struct {
		enabled bool
		count   int
		ran     int
		foot    string
	}
	hm := ui.NewMemo(func() hooksSnap {
		_ = a.sig.revHooks.Get()
		_ = a.sig.revServer.Get()
		h := sv.Hooks
		if h == nil {
			return hooksSnap{}
		}
		hs := hooksSnap{
			enabled: h.Enabled,
			count:   len(h.Entries),
		}
		if len(h.Entries) == 0 {
			return hs
		}
		if !h.Enabled {
			return hs
		}
		var parts []string
		if sv.Stats != nil {
			for _, o := range sv.Stats.Hooks {
				hs.ran += o.Succeeded + o.Failed
				if o.Failed > 0 {
					parts = append(parts, fmt.Sprintf("%s ✗ %d", o.Name, o.Failed))
				} else {
					parts = append(parts, o.Name+" ✓")
				}
			}
		}
		if len(parts) == 0 {
			names := make([]string, 0, len(h.Entries))
			for _, e := range h.Entries {
				names = append(names, e.Name)
			}
			parts = []string{strings.Join(names, " · ")}
		}
		hs.foot = strings.Join(parts, " · ")
		return hs
	})
	countMemo := ui.NewMemo(func() int { return hm.Get().count })
	return statusCard("hooks", span, icLink, locales.SettingsNavHooks(), func() {
		ui.Show(func() bool { return countMemo.Get() > 0 }, func() {
			chipF(style.Color{}, "%d", countMemo).Style(style.Shrink(1), style.MinWidth(0))
		})
	}, func() {
		displayFn(func() string {
			hs := hm.Get()
			if hs.count == 0 {
				return locales.StatusNoHooks()
			}
			if !hs.enabled {
				return locales.StatusOff()
			}
			if hs.ran > 0 {
				return locales.StatusRanCount(hs.ran)
			}
			return locales.StatusIdle()
		}, 26).TooltipTruncated().Style(style.SingleLine(true), style.Ellipsis("…"))
		cardFootFn(func() string { return hm.Get().foot })
	})
}

// versionText is a version and its short commit, joined by a dot when both
// are known: a development build has no commit.
func versionText(version, commit string) string {
	var parts []string
	for _, p := range []string{version, shortCommit(commit)} {
		if p != "" {
			parts = append(parts, p)
		}
	}
	return strings.Join(parts, " · ")
}

func shortCommit(s string) string {
	if len(s) > 7 {
		return s[:7]
	}
	return s
}

// uptime writes how long the backend has run: "19 min", "5 h", "3 days".
func uptime(secs int64) string {
	return locales.FormatUptime(secs)
}

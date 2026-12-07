package ui

import (
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/format"
)

// statusBoard is Settings' first page: one tile per domain of the backend,
// each opening its section, as the web console's board.
func (a *App) statusBoard(k *Tokens, widthFn func() float32) {
	sv := &a.Store.Server
	type boardLayoutKey struct {
		ready  bool
		cols   int
		narrow bool
	}
	type boardSnapKey struct {
		readAt      int64
		healthErr   string
		wrapperErr  string
		wPresent    bool
		wReady      bool
		wLoggedIn   bool
		wLoginSup   bool
		wMode       string
		wAccel      string
		wAccelFb    bool
		wLastErr    string
		wRegions    string
		dlDone      int64
		dlTotal     int64
		activeLen   int
		activeLast  int
		accSummary  string
		hooksN      int
		hooksOn     bool
		syncPresent bool
		syncOn      bool
		syncInt     int
		syncFoot    string
		firstCodec  string
		dlFree      int64
		dlBytes     int64
		dlPath      string
		dlErr       string
		tmpFree     int64
		jobsActive  int
		jobsWorkers int
		jobsDepth   int
		jobsCap     int
		statsTracks int
		statsFailed int
		statsBytes  int64
		hooksRan    int
		errPresent  bool
		errOff      bool
		errFull     bool
		errN        int
		errLast     string
	}
	snapKeyFn := func() boardSnapKey {
		_ = a.sig.rev.Get()
		sk := boardSnapKey{
			readAt:     sv.Read.UnixNano(),
			healthErr:  sv.HealthErr,
			wrapperErr: sv.WrapperErr,
			activeLen:  len(sv.Active),
		}
		if len(sv.Active) > 0 {
			sk.activeLast = sv.Active[len(sv.Active)-1]
		}
		if w := sv.Wrapper; w != nil {
			sk.wPresent = true
			sk.wReady = w.Ready
			sk.wLoggedIn = w.LoggedIn
			sk.wLoginSup = w.LoginSupported
			sk.wRegions = strings.Join(w.Regions, ",")
			if m := w.Managed; m != nil {
				sk.wMode = m.Mode
				sk.wAccel = m.Accel
				sk.wAccelFb = m.AccelFallback
				sk.wLastErr = m.LastError
			}
			if d := downloading(w); d != nil {
				sk.dlDone, sk.dlTotal = d.DoneBytes, d.TotalBytes
			}
		}
		if len(sv.Accounts) > 0 {
			var sb strings.Builder
			for _, acc := range sv.Accounts {
				fmt.Fprintf(&sb, "%s:%s:%s:%s;", acc.ID, acc.Name, acc.Region, acc.State)
			}
			sk.accSummary = sb.String()
		}
		if sv.System != nil {
			sk.jobsActive = sv.System.Jobs.Active
			sk.jobsWorkers = sv.System.Jobs.Workers
			sk.jobsDepth = sv.System.Jobs.QueueDepth
			sk.jobsCap = sv.System.Jobs.QueueCapacity
		}
		if st := sv.DownloadsStorage(); st != nil {
			sk.dlFree, sk.dlBytes, sk.dlPath, sk.dlErr = st.FreeBytes, st.TotalBytes, st.Path, st.Error
		}
		if st := sv.TempStorage(); st != nil {
			sk.tmpFree = st.FreeBytes
		}
		if sv.Stats != nil {
			for _, d := range sv.Stats.Daily {
				sk.statsTracks += d.TracksCompleted
				sk.statsFailed += d.JobsFailed
				sk.statsBytes += d.BytesWritten
			}
			for _, h := range sv.Stats.Hooks {
				sk.hooksRan += h.Succeeded + h.Failed
			}
		}
		if sv.Errors != nil {
			sk.errPresent = true
			sk.errOff = sv.Errors.Off
			sk.errFull = sv.Errors.Full
			sk.errN = len(sv.Errors.Times)
			sk.errLast = sv.Errors.Last
		}
		if sv.Hooks != nil {
			sk.hooksN, sk.hooksOn = len(sv.Hooks.Entries), sv.Hooks.Enabled
		}
		if sv.Sync != nil {
			sk.syncPresent = true
			sk.syncOn = sv.Sync.Enabled
			sk.syncInt = sv.Sync.IntervalMinutes
			sk.syncFoot = syncFoot(syncShown(sv.Sync))
		}
		if first := strs(a.Store.Config.Value("download.quality_priority")); len(first) > 0 {
			sk.firstCodec = first[0]
		}
		return sk
	}
	ui.DynamicOn(func() boardLayoutKey {
		_ = a.sig.rev.Get()
		width := widthFn()
		cols := 2
		if width >= 960 {
			cols = 4
		}
		return boardLayoutKey{
			ready:  !sv.Read.IsZero(),
			cols:   cols,
			narrow: width < 780,
		}
	}, func(lk boardLayoutKey) {
		ui.Box().Style(style.Columns(style.Repeat(lk.cols, style.Fr(1))), style.Gap(14)).Children(func() {
			if !lk.ready {
				// Grid cells size themselves: skeleton's full width would
				// overflow them.
				pulse := ui.Loop(1400*time.Millisecond, ui.Bounce(ui.EaseInOut))
				for i := range 8 {
					ui.Box().Key(i).Style(
						style.Height(148), style.Radius(radiusCard), style.Background(k.Track),
						ui.LiveOpacity(func() float32 { return 0.55 + 0.45*pulse.Get() }),
					)
				}
				return
			}
			wide := map[string]int{"server": 2, "account": 2, "hooks": 2, "logging": 2}
			for _, domainID := range []string{"server", "account", "quality", "files", "jobs", "library_sync", "hooks", "logging"} {
				id := domainID
				span := 1
				switch {
				case lk.cols == 4:
					span = max(1, wide[id])
				case lk.narrow && (id == "server" || id == "account"):
					// Side by side, the server's word would be cut short.
					span = 2
				}
				if id == "server" {
					el := a.healthCard(k, sv, span)
					el.Style(style.Cursor(style.CursorPointer), style.Hover(style.Background(k.Raise2))).OnClick(func() {
						a.showSection(id)
					})
					continue
				}
				cell := ui.Box().Key("cell-" + id)
				if span > 1 {
					cell.Style(style.ColumnSpan(span))
				}
				cell.Children(func() {
					ui.DynamicOn(snapKeyFn, func(_ boardSnapKey) {
						el := a.domainCard(k, id, 1)
						el.Style(style.Width(style.Fill), style.Height(style.Fill), style.Cursor(style.CursorPointer), style.Hover(style.Background(k.Raise2))).OnClick(func() {
							a.showSection(id)
						})
					})
				})
			}
		})
	})
}

// domainCard is a domain's state: a tile of the board, and the head of its
// section.
func (a *App) domainCard(k *Tokens, id string, span int) ui.Element {
	sv := &a.Store.Server
	switch id {
	case "server":
		return a.healthCard(k, sv, span)
	case "account":
		return a.accountCard(k, sv, span)
	case "quality":
		return a.downloadedCard(k, sv, span)
	case "files":
		return a.filesCard(k, sv, span)
	case "jobs":
		return a.workersCard(k, sv, span)
	case "library_sync":
		return syncCard(k, sv, span)
	case "hooks":
		return hooksCard(k, sv, span)
	case "logging":
		return logsCard(k, sv, span)
	}
	return ui.Element{}
}

// moleCard is a card of the system screen: a colored icon square, the
// title, chips at the right, then body.
func moleCard(k *Tokens, key string, span int, tile style.Color, ic *ui.SVG, title string, titleColor style.Color, chips []string, body func()) ui.Element {
	el := card(k).Key(key).Label(title)
	if span > 1 {
		el.Style(style.ColumnSpan(span))
	}
	if titleColor.A == 0 {
		titleColor = k.Muted
	}
	el.Children(func() {
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			ui.Box().Style(style.Width(18), style.Height(18), style.Radius(radiusInner), style.Background(tile), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
				ui.Icon(ic).Style(style.FontSize(11), style.TextColor(style.RGB(255, 255, 255)))
			})
			// The title keeps its words; the chips give way when the
			// tile is narrow.
			ui.Text(title).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(titleColor), style.SingleLine(true), style.NoShrink(true))
			ui.Spacer()
			for _, ch := range chips {
				if ch != "" {
					chip(k, ch, style.Color{}).Style(style.Shrink(1), style.MinWidth(0))
				}
			}
		})
		body()
	})
	return el
}

// cardFoot is a card's last lines of detail, two at most.
func cardFoot(k *Tokens, s string) {
	attrs := []style.Attr{
		style.FontSize(11.5), style.FontWeight(500), style.FontFeatures("tnum"),
		style.LineHeight(1.45), style.TextColor(k.Muted), style.MaxLines(2), style.Ellipsis("…"),
	}
	if !isCJK() {
		attrs = append(attrs, style.Font(MonoFont))
	}
	ui.Text(s).Style(attrs...)
}

func (a *App) healthCard(k *Tokens, sv *store.Server, span int) ui.Element {
	type healthState struct {
		word string
		col  style.Color
		glow style.Color
		ver  string
		rev  string
		foot string
	}
	readHealth := func() healthState {
		_ = a.sig.rev.Get()
		hs := healthState{
			word: locales.StatusAllGood(),
			col:  k.OK,
			glow: k.Accent,
			foot: locales.StatusAllAnswer(),
		}
		var problems []string
		switch {
		case sv.Health == nil:
			hs.word, hs.col, hs.glow = locales.StatusUnreachable(), k.Bad, k.Bad
			problems = append(problems, sv.HealthErr)
		default:
			if sv.Health.DatabaseError != "" {
				problems = append(problems, locales.StatusDatabaseErr(sv.Health.DatabaseError))
			}
			if p := accountState(sv.Wrapper, sv.WrapperErr).problem; p != "" {
				problems = append(problems, p)
			}
			if sv.Health.Status != "ok" || len(problems) > 0 {
				hs.word, hs.col, hs.glow = locales.StatusNeedsLook(), k.Warn, k.Warn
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
	}
	el := card(k).Key("health").Label(locales.SettingsNavServer())
	if span > 1 {
		el.Style(style.ColumnSpan(span))
	}
	el.Children(func() {
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			ui.Box().Style(style.Width(18), style.Height(18), style.Radius(radiusInner), style.Background(k.TileSystem), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
				ui.Icon(icCheck).Style(style.FontSize(11), style.TextColor(style.RGB(255, 255, 255)))
			})
			ui.Text(locales.SettingsNavServer()).Style(
				style.FontSize(12), style.FontWeight(600),
				style.TextColor(func() style.Color { return readHealth().col }),
				style.SingleLine(true), style.NoShrink(true),
			)
			ui.Spacer()
			ui.DynamicOn(func() [2]string {
				hs := readHealth()
				return [2]string{hs.ver, hs.rev}
			}, func(chips [2]string) {
				for _, ch := range chips {
					if ch != "" {
						chip(k, ch, style.Color{}).Style(style.Shrink(1), style.MinWidth(0))
					}
				}
			})
		})
		ui.Row().Style(style.Gap(18), style.Align(style.Center)).Children(func() {
			displayFn(func() string { return readHealth().word }, 44).Style(style.SingleLine(true))
			ui.Spacer()
			planetFn(k, func() style.Color { return readHealth().glow })
		})
		footAttrs := []style.Attr{
			style.FontSize(11.5), style.FontWeight(500), style.FontFeatures("tnum"),
			style.LineHeight(1.45), style.TextColor(k.Muted), style.MaxLines(2), style.Ellipsis("…"),
		}
		if !isCJK() {
			footAttrs = append(footAttrs, style.Font(MonoFont))
		}
		ui.Text(func() string { return readHealth().foot }).Style(footAttrs...)
	})
	return el
}

// planetFn is the health card's glowing sphere, lit from the top left in
// glowFn()'s color. It breathes slowly unless the system asks for less motion,
// responding live to ReduceMotion preference changes.
func planetFn(k *Tokens, glowFn func() style.Color) {
	c := ui.Current()
	deep := style.Hex("#05104b")
	inset := style.BoxShadow{Spread: 1, Color: style.RGBA(255, 255, 255, 0.08), Inset: true}
	ui.DynamicOn(func() bool {
		return c.Preferences().ReduceMotion
	}, func(reduced bool) {
		var breathAnim *ui.Animated
		if !reduced {
			breathAnim = ui.Loop(5*time.Second, ui.Bounce(ui.EaseInOut))
		}
		ui.DynamicOn(glowFn, func(glow style.Color) {
			attrs := []style.Attr{
				style.Width(92), style.Height(92), style.Radius(radiusFull), style.Overflow(style.Clip),
				ui.GradientFill(ui.LinearGradient{Angle: 135, Stops: []ui.GradientStop{
					{Color: style.Hex("#f7ebf6"), At: 0},
					{Color: glow, At: 0.3},
					{Color: glow.Mix(deep, 0.7), At: 0.75},
					{Color: deep, At: 1},
				}}),
				style.Shadow(func() []style.BoxShadow {
					b := float32(0.5)
					if breathAnim != nil {
						b = breathAnim.Get()
					}
					return []style.BoxShadow{
						{Blur: 32 + 16*b, Color: glow.Alpha(0.25 + 0.15*b)},
						inset,
					}
				}),
			}
			if !k.Dark {
				attrs = append(attrs, style.BorderWidth(1), style.BorderColor(k.Line))
			}
			// The light's reflection, high on the left.
			ui.Box().Style(attrs...).Children(func() {
				ui.Box().Style(
					style.Width(34), style.Height(30), style.Radius(radiusFull),
					style.Background(style.RGBA(255, 255, 255, 0.55)),
					style.Position(style.Absolute), style.Left(16), style.Top(12),
				).Blur(9)
			})
		})
	})
}

func (a *App) workersCard(k *Tokens, sv *store.Server, span int) ui.Element {
	var chips []string
	if sv.System != nil {
		chips = []string{locales.StatusQueueDepth(sv.System.Jobs.QueueDepth, sv.System.Jobs.QueueCapacity)}
	}
	return moleCard(k, "workers", span, k.TileQueue, icQueue, locales.SettingsNavJobs(), style.Color{}, chips, func() {
		if sv.System == nil {
			bigValue(k, "—", "", 34)
			cardFoot(k, locales.SettingsLogsNoSay())
			return
		}
		j := sv.System.Jobs
		bigValue(k, fmt.Sprint(j.Active), locales.StatusOfBusy(j.Workers), 34)
		vals := make([]float64, len(sv.Active))
		for i, v := range sv.Active {
			vals[i] = float64(v) / float64(max(j.Workers, 1))
		}
		if busyBefore(vals) {
			bars(k, vals, 12, k.Accent)
		} else {
			// The chart's room stays, so the card keeps its height.
			ui.Box().Style(style.Height(barsHeight))
		}
		p := sv.System.Pools
		cardFoot(k, locales.StatusPools(p.Downloads, p.Decrypts, p.WrapperRequests))
	})
}

func (a *App) downloadedCard(k *Tokens, sv *store.Server, span int) ui.Element {
	chips := []string{locales.StatusDays(store.StatsDays)}
	if first := strs(a.Store.Config.Value("download.quality_priority")); len(first) > 0 {
		chips = append([]string{locales.StatusCodecFirst(codecName(first[0]))}, chips...)
	}
	return moleCard(k, "downloaded", span, k.TileLibrary, icNote, locales.SettingsNavQuality(), style.Color{}, chips, func() {
		if sv.Stats == nil {
			bigValue(k, "—", "", 34)
			cardFoot(k, locales.StatusNoStats())
			return
		}
		tracks, failed, written := 0, 0, int64(0)
		top := 1
		for _, d := range sv.Stats.Daily {
			tracks += d.TracksCompleted
			failed += d.JobsFailed
			written += d.BytesWritten
			top = max(top, d.TracksCompleted)
		}
		bigValue(k, fmt.Sprint(tracks), locales.PanelTracksUnit(), 34)
		vals := make([]float64, len(sv.Stats.Daily))
		for i, d := range sv.Stats.Daily {
			vals[i] = float64(d.TracksCompleted) / float64(top)
		}
		bars(k, vals, len(vals), k.TileLibrary)
		foot := locales.StatusWritten(format.Bytes(written))
		if failed > 0 {
			foot = locales.StatusWrittenFailed(format.Bytes(written), locales.CountJobs(failed))
		}
		cardFoot(k, foot)
	})
}

// barsHeight is the height of a card's column chart.
const barsHeight = 26

// busyBefore reports whether any sample but the latest is above zero: with
// none, the chart would be a row of empty slots.
func busyBefore(vals []float64) bool {
	for _, v := range vals[:max(len(vals)-1, 0)] {
		if v > 0 {
			return true
		}
	}
	return false
}

// bars is a card's small column chart of vals (0..1), oldest first, in
// slots columns; slots without a value yet stay empty on the left.
func bars(k *Tokens, vals []float64, slots int, col style.Color) {
	ui.Row().Style(style.Height(barsHeight), style.Gap(3), style.Align(style.End)).Children(func() {
		for i := range slots {
			v, empty := 0.0, true
			if j := i - (slots - len(vals)); j >= 0 {
				v, empty = vals[j], false
			}
			bg := col.Alpha(0.85)
			if empty || v == 0 {
				bg = k.Track
			}
			ui.Box().Key(i).Style(style.Grow(1), style.Radius(radiusInner), style.Height(max(2, float32(v)*barsHeight)), style.Background(bg))
		}
	})
}

// filesCard is the free space of the downloads folder's disk, and of the
// temporary folder's when it says another.
func (a *App) filesCard(k *Tokens, sv *store.Server, span int) ui.Element {
	st := sv.DownloadsStorage()
	var total string
	if st != nil && st.TotalBytes > 0 {
		total = format.Bytes(st.TotalBytes)
	}
	return moleCard(k, "files", span, k.TileDisk, icDisk, locales.SettingsNavFiles(), style.Color{}, []string{total}, func() {
		if st == nil || st.Error != "" || st.TotalBytes == 0 {
			bigValue(k, "—", "", 34)
			why := locales.SettingsLogsNoSay()
			if st != nil && st.Error != "" {
				why = st.Error
			}
			cardFoot(k, why)
			return
		}
		v, unit := format.Scale(float64(st.FreeBytes))
		bigValue(k, format.Number(v, 2), locales.PanelFreeUnit(unit), 34)
		used := 1 - float64(st.FreeBytes)/float64(st.TotalBytes)
		meter(k, used, 8)
		foot := locales.StatusUsed(st.Path, int(used*100+0.5))
		sameVol, known := sv.SameVolume()
		if t := sv.TempStorage(); t != nil && t.Error == "" && (!known || !sameVol) {
			foot = locales.StatusTempFree(foot, format.Bytes(t.FreeBytes))
		}
		cardFoot(k, foot)
	})
}

// meter is a bar of free space, filled to used (0..1) in the disk tiles'
// gold.
func meter(k *Tokens, used float64, h float32) {
	used = min(max(used, 0), 1)
	ui.Row().Style(style.Height(h), style.Radius(radiusFull), style.Background(k.Track), style.Overflow(style.Clip)).Children(func() {
		// Rows do not stretch their children's height: each part sets it.
		if used > 0 {
			ui.Box().Style(style.Grow(float32(used)), style.Height(h), style.Radius(radiusFull), ui.GradientFill(ui.LinearGradient{Angle: 90, Stops: []ui.GradientStop{
				{Color: style.Hex("#8a6a3e"), At: 0}, {Color: style.Hex("#e2c08a"), At: 1},
			}}))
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

// accountState reads the wrapper's status. A wrapper amdl runs on the
// backend's machine says first whether its guest runs at all: while it boots,
// logs in, is stopped or failed, the guest cannot answer and the status reads
// not ready and signed out. Health's line is client.WrapperStatus.Problem's,
// as the other clients say it.
func accountState(w *client.WrapperStatus, err string) account {
	if w == nil {
		return account{word: locales.StatusUnreachable(), state: locales.StatusNoAnswer(), kind: pillBad, icon: icCross, note: err, problem: locales.StatusWrapperNoAnswer()}
	}
	st := wrapperWords(w)
	st.problem, _ = w.Problem()
	return st
}

func wrapperWords(w *client.WrapperStatus) account {
	if m := w.Managed; m != nil {
		switch m.Mode {
		case "starting":
			if d := m.Download; d != nil && d.TotalBytes > 0 {
				return account{word: locales.SetupDownloading(), state: locales.SetupDownloading(), kind: pillWait, note: "wrapper-lite · " + sizeOf(d.DoneBytes, d.TotalBytes)}
			}
			return account{word: locales.StatusStarting(), state: locales.StatusBooting(), kind: pillWait}
		case "login":
			return account{word: locales.StatusLoggingIn(), state: locales.StatusLoggingIn(), kind: pillWait}
		case "stopped":
			return account{word: locales.SetupStopped(), state: locales.SetupNotRunning(), kind: pillWarn, icon: icWarn, note: locales.StatusStartWrapperHint()}
		case "failed":
			note := locales.StatusSeeWrapperLogs()
			if m.LastError != "" {
				note = m.LastError + " · amdl wrapper logs"
			}
			return account{word: locales.QueueStatusFailed(), state: locales.SetupNotRunning(), kind: pillBad, icon: icCross, note: note}
		}
	}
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

// wrapperKind names the wrapper: one amdl runs here, or wrapper-manager or
// wrapper-lite on another machine; only the first two log in over the API.
func wrapperKind(w *client.WrapperStatus) string {
	switch {
	case w == nil:
		return ""
	case w.Managed != nil:
		if w.Managed.AccelFallback || w.Managed.Accel == "tcg" {
			return locales.StatusLocalWrapperEmulated()
		}
		return locales.StatusLocalWrapper()
	case w.LoginSupported:
		return "wrapper-manager"
	}
	return "wrapper-lite"
}

func (a *App) accountCard(k *Tokens, sv *store.Server, span int) ui.Element {
	w := sv.Wrapper
	st := accountState(w, sv.WrapperErr)
	return moleCard(k, "account", span, k.TileSettings, icPerson, locales.SettingsNavAccount(), style.Color{}, []string{wrapperKind(w)}, func() {
		ui.Row().Style(style.Gap(12), style.Align(style.Center)).Children(func() {
			display(st.word, 24).Style(style.SingleLine(true))
			pill(k, st.kind, st.icon, st.state)
		})
		if w != nil && len(sv.Accounts) > 0 {
			ui.Row().Style(style.Gap(8), style.Wrap(true)).Children(func() {
				for _, acc := range sv.Accounts {
					col := k.Faint
					if acc.State == client.AccountActive {
						col = k.OK
					}
					ui.Row().Key(acc.ID).Style(style.Height(28), style.Padding(0, 10, 0, 10), style.Gap(7), style.Radius(radiusControl), style.Background(k.Raise2), style.BorderWidth(1), style.BorderColor(k.Line2), style.Align(style.Center)).Children(func() {
						ui.Box().Style(style.Width(6), style.Height(6), style.Radius(radiusFull), style.Background(col))
						metaText(accountLabel(acc), 12).Style(style.SingleLine(true), style.Ellipsis("…"))
					})
				}
			})
		}
		if d := downloading(w); d != nil {
			meter(k, float64(d.DoneBytes)/float64(d.TotalBytes), 6)
		}
		if st.note != "" {
			cardFoot(k, st.note)
		}
	})
}

// downloading is the local wrapper's payload download while it is starting,
// else nil.
func downloading(w *client.WrapperStatus) *client.WrapperDownload {
	if w == nil || w.Managed == nil || w.Managed.Mode != "starting" {
		return nil
	}
	if d := w.Managed.Download; d != nil && d.TotalBytes > 0 {
		return d
	}
	return nil
}

func syncCard(k *Tokens, sv *store.Server, span int) ui.Element {
	l := sv.Sync
	var chips []string
	if l != nil && l.IntervalMinutes > 0 {
		chips = []string{locales.StatusIntervalMin(l.IntervalMinutes)}
	}
	return moleCard(k, "sync", span, k.TileSystem, icSync, locales.SettingsNavLibrarySync(), style.Color{}, chips, func() {
		if l == nil {
			display("—", 24)
			cardFoot(k, locales.StatusNoLibrarySync())
			return
		}
		ui.Row().Style(style.Gap(10), style.Align(style.Center)).Children(func() {
			if l.Enabled {
				display(locales.StatusOn(), 24)
			} else {
				display(locales.StatusOff(), 24)
			}
		})
		if l.Enabled {
			cardFoot(k, syncFoot(syncShown(l)))
		}
	})
}

func hooksCard(k *Tokens, sv *store.Server, span int) ui.Element {
	h := sv.Hooks
	var chips []string
	if h != nil {
		chips = []string{fmt.Sprint(len(h.Entries))}
	}
	return moleCard(k, "hooks", span, k.TileQueue, icLink, locales.SettingsNavHooks(), style.Color{}, chips, func() {
		if h == nil || len(h.Entries) == 0 || !h.Enabled {
			display(locales.StatusNone(), 24)
			foot := locales.StatusNoHooks()
			if h != nil && len(h.Entries) > 0 {
				foot = locales.StatusHooksOff()
			}
			cardFoot(k, foot)
			return
		}
		ran := 0
		var parts []string
		if sv.Stats != nil {
			for _, o := range sv.Stats.Hooks {
				ran += o.Succeeded + o.Failed
				if o.Failed > 0 {
					parts = append(parts, fmt.Sprintf("%s ✗ %d", o.Name, o.Failed))
				} else {
					parts = append(parts, o.Name+" ✓")
				}
			}
		}
		if ran > 0 {
			display(locales.StatusRanCount(ran), 24)
		} else {
			display(locales.StatusIdle(), 24)
		}
		if len(parts) == 0 {
			names := make([]string, 0, len(h.Entries))
			for _, e := range h.Entries {
				names = append(names, e.Name)
			}
			parts = []string{strings.Join(names, " · ")}
		}
		cardFoot(k, strings.Join(parts, " · "))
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

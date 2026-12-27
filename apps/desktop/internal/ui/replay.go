package ui

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/region"
	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/ui/uikit"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/domain"
)

func (a *App) activeReplayAccount() string {
	if acct := strings.TrimSpace(a.replay.account); acct != "" {
		return acct
	}
	if a.Store != nil {
		if acct := strings.TrimSpace(a.Store.Replay.Account); acct != "" {
			return acct
		}
		if accts := a.Store.ReplayAccounts(); len(accts) > 0 {
			return accts[0].ID
		}
	}
	return ""
}

func (a *App) activeReplayPeriodID() string {
	if id := strings.TrimSpace(a.replay.periodID); id != "" {
		return id
	}
	if a.Store == nil {
		return ""
	}
	idx := a.Store.Replay.Index.Data
	if idx == nil {
		return ""
	}
	if id := strings.TrimSpace(idx.DefaultPeriodID); id != "" {
		return id
	}
	if len(idx.Items) > 0 {
		return strings.TrimSpace(idx.Items[0].ID)
	}
	if len(idx.Years) > 0 {
		return fmt.Sprintf("year-%d", idx.Years[0])
	}
	if idx.HasAllTime {
		return "all-time"
	}
	return ""
}

func (a *App) activeReplayBackdropPeriod() (string, int) {
	id := a.activeReplayPeriodID()
	if id == "" {
		return "all-time", 0
	}
	year := parseReplayPeriodYear(id)
	if a.Store != nil {
		if p := a.Store.Replay.Periods[id].Data; p != nil && p.Year > 0 {
			year = p.Year
		}
	}
	return id, year
}

func (a *App) ensureReplayLoaded() {
	if a.Store == nil || !a.Store.ReplayAvailable() || a.Store.Client() == nil {
		return
	}
	acct := a.activeReplayAccount()
	st := a.Store.ReplayState()
	if !st.Index.Loaded && !st.Index.Loading && st.Index.Err == "" {
		a.Store.LoadReplayIndex(acct, false)
	}
	periodID := a.activeReplayPeriodID()
	if periodID == "" {
		return
	}
	if a.replay.periodID == "" {
		a.replay.periodID = periodID
	}
	pSt := st.Period(periodID)
	if !pSt.Loaded && !pSt.Loading && pSt.Err == "" {
		a.Store.LoadReplayPeriod(acct, periodID, false)
	}
	if year := parseReplayPeriodYear(periodID); year > 0 {
		mSt := st.MonthIndex(year)
		if !mSt.Loaded && !mSt.Loading && mSt.Err == "" {
			a.Store.LoadReplayMonths(acct, year, false)
		}
	}
	if a.replay.section == "milestones" {
		if year := parseReplayPeriodYear(periodID); year > 0 {
			msSt := st.MilestonesYear(year)
			if !msSt.Loaded && !msSt.Loading && msSt.Err == "" {
				a.Store.LoadReplayMilestones(acct, year, false)
			}
		}
	} else if viewName, ok := strings.CutPrefix(a.replay.section, "view:"); ok && viewName != "" {
		vSt := st.View(periodID, viewName)
		if !vSt.Loaded && !vSt.Loading && vSt.Err == "" {
			a.Store.LoadReplayView(acct, periodID, viewName, client.ReplayViewQuery{Limit: replayViewInitialLimit(viewName)})
		}
	}
}

func (a *App) selectReplayPeriod(periodID string, resetSection bool) {
	periodID = strings.TrimSpace(periodID)
	if periodID == "" {
		return
	}
	changed := a.replay.periodID != periodID
	a.replay.periodID = periodID
	if resetSection {
		if a.replay.highlightsOpen {
			a.closeReplayHighlights(false)
		}
		a.replay.section = ""
	}
	if changed {
		if st := a.scrolls["replay"]; st != nil {
			st.ScrollTo(0, 0)
			a.scrollSeen["replay"] = 0
		}
	}
	if a.Store != nil && a.Store.ReplayAvailable() {
		acct := a.activeReplayAccount()
		snap := a.Store.ReplayState()
		if !snap.Index.Loaded && !snap.Index.Loading {
			a.Store.LoadReplayIndex(acct, false)
		}
		pSt := snap.Period(periodID)
		if !pSt.Loaded && !pSt.Loading {
			a.Store.LoadReplayPeriod(acct, periodID, false)
		}
		if year := parseReplayPeriodYear(periodID); year > 0 {
			mSt := snap.MonthIndex(year)
			if !mSt.Loaded && !mSt.Loading {
				a.Store.LoadReplayMonths(acct, year, false)
			}
		}
	}
	a.bumpReplayUI()
}

func (a *App) switchReplayAccount(accountID string) {
	accountID = strings.TrimSpace(accountID)
	if a.replay.account == accountID && a.Store != nil && a.Store.Replay.Account == accountID {
		return
	}
	a.closeReplayShare()
	if a.replay.highlightsOpen {
		a.closeReplayHighlights(false)
	}
	a.replay.account = accountID
	a.replay.periodID = ""
	a.replay.section = ""
	if st := a.scrolls["replay"]; st != nil {
		st.ScrollTo(0, 0)
		a.scrollSeen["replay"] = 0
	}
	if a.Store != nil {
		a.Store.SetReplayAccount(accountID)
		a.Store.LoadReplayIndex(accountID, false)
	}
	a.bumpReplayUI()
}

func (a *App) refreshReplay() {
	if a.Store == nil || !a.Store.ReplayAvailable() {
		return
	}
	acct := a.activeReplayAccount()
	a.Store.LoadReplayIndex(acct, true)
	periodID := a.activeReplayPeriodID()
	if periodID != "" {
		a.Store.LoadReplayPeriod(acct, periodID, true)
		if year := parseReplayPeriodYear(periodID); year > 0 {
			a.Store.LoadReplayMonths(acct, year, true)
			if a.replay.section == "milestones" {
				a.Store.LoadReplayMilestones(acct, year, true)
			}
		}
		if viewName, ok := strings.CutPrefix(a.replay.section, "view:"); ok && viewName != "" {
			a.Store.LoadReplayView(acct, periodID, viewName, client.ReplayViewQuery{
				Limit:   replayViewInitialLimit(viewName),
				Refresh: true,
			})
		}
	}
	a.bumpReplayUI()
}

func (a *App) openReplayMilestones(periodID string) {
	periodID = cmp.Or(strings.TrimSpace(periodID), a.activeReplayPeriodID())
	if periodID != "" {
		a.replay.periodID = periodID
	}
	a.replay.section = "milestones"
	if st := a.scrolls["replay"]; st != nil {
		st.ScrollTo(0, 0)
		a.scrollSeen["replay"] = 0
	}
	if a.Store != nil && a.Store.ReplayAvailable() {
		if year := parseReplayPeriodYear(periodID); year > 0 {
			a.Store.LoadReplayMilestones(a.activeReplayAccount(), year, false)
		}
	}
	a.bumpReplayUI()
}

func (a *App) openReplayView(periodID, viewName string) {
	periodID = cmp.Or(strings.TrimSpace(periodID), a.activeReplayPeriodID())
	viewName = strings.TrimSpace(viewName)
	if viewName == "" {
		return
	}
	if periodID != "" {
		a.replay.periodID = periodID
	}
	a.replay.section = "view:" + viewName
	if st := a.scrolls["replay"]; st != nil {
		st.ScrollTo(0, 0)
		a.scrollSeen["replay"] = 0
	}
	if a.Store != nil && a.Store.ReplayAvailable() && periodID != "" {
		a.Store.LoadReplayView(a.activeReplayAccount(), periodID, viewName, client.ReplayViewQuery{
			Limit: replayViewInitialLimit(viewName),
		})
	}
	a.bumpReplayUI()
}

func (a *App) closeReplaySubView() {
	if a.replay.section == "" {
		return
	}
	a.replay.section = ""
	if st := a.scrolls["replay"]; st != nil {
		st.ScrollTo(0, 0)
		a.scrollSeen["replay"] = 0
	}
	a.bumpReplayUI()
}

func replayViewInitialLimit(viewName string) int {
	if strings.HasPrefix(viewName, "top-songs") {
		return 100
	}
	return 30
}

func replayShareAssetKindForPeriod(periodID, periodKind string) string {
	switch {
	case periodID == "all-time" || strings.EqualFold(periodKind, "all-time"):
		return "all-time-summary"
	case strings.HasPrefix(periodID, "month-") || strings.EqualFold(periodKind, "month"):
		return "monthly-summary"
	default:
		return "yearly-summary"
	}
}

func (a *App) openReplayShare(periodID, periodKind string) {
	periodID = cmp.Or(strings.TrimSpace(periodID), a.activeReplayPeriodID())
	if periodID == "" || a.Store == nil {
		return
	}
	kind := replayShareAssetKindForPeriod(periodID, periodKind)
	colorTheme := "dark"
	if !a.isDark(a.uiCtx()) {
		colorTheme = "light"
	}
	year := parseReplayPeriodYear(periodID)
	scheme := ""
	if idx := replayPaletteScheme(periodID, year); idx >= 0 {
		scheme = strconv.Itoa(idx)
	}
	a.replay.shareOpen = true
	a.replay.shareAssetKind = kind
	a.replay.shareURL = ""
	a.replay.shareLoading = true
	a.replay.shareErr = ""
	a.bumpReplayUI()

	a.Store.FetchReplayShareAsset(a.activeReplayAccount(), periodID, client.ReplayShareAssetQuery{
		AssetKind:  kind,
		ColorTheme: colorTheme,
		Scheme:     scheme,
	}, func(asset client.ReplayShareAsset, err error) {
		if !a.replay.shareOpen || a.replay.shareAssetKind != kind {
			return
		}
		a.replay.shareLoading = false
		if err != nil {
			a.replay.shareErr = store.Reason(err)
			a.bumpReplayUI()
			return
		}
		a.replay.shareURL = strings.TrimSpace(asset.URL)
		a.replay.shareErr = ""
		a.bumpReplayUI()
	})
}

func (a *App) closeReplayShare() {
	if !a.replay.shareOpen {
		return
	}
	a.replay.shareOpen = false
	a.replay.shareLoading = false
	a.bumpReplayUI()
}

// replayView is the native ScreenReplay view: Dashboard, Milestones timeline
// drill-in, or See-All paginated list inside a single ambient scroll stage.
func (a *App) replayView() {
	a.ensureSignals()
	c := ui.Current()

	// Automatically trigger index -> default period -> months fetches as data arrives.
	ui.Effect(func() {
		if a.sig.screen.Get() != ScreenReplay {
			return
		}
		_ = a.sig.revServer.Get()
		_ = a.sig.revConn.Get()
		_ = a.sig.revReplay.Get()
		_ = a.sig.revReplayUI.Get()
		a.ensureReplayLoaded()
	})

	ui.Show(func() bool {
		_ = a.sig.revConn.Get()
		return a.Store != nil && a.Store.Conn.Phase == client.Offline
	}, func() {
		a.offlineBanner()
	})

	padX := func() float32 {
		if a.isPhone() {
			return 16
		}
		if a.isCompact() {
			return 20
		}
		return 32
	}

	a.scrollArea("replay", 0, func() {
		ui.Column().Style(
			style.Width(style.Fill),
			style.Align(style.Center),
			style.Dynamic(func() style.Attr {
				return style.Padding(0, padX(), a.pageBottomInset()+36, padX())
			}),
		).Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.MaxWidth(1040), style.MinWidth(0)).Children(func() {
				type replayModeKey struct {
					offline     bool
					unavailable bool
					section     string
					periodID    string
					locale      string
				}
				ui.DynamicOn(func() replayModeKey {
					_ = a.sig.revConn.Get()
					_ = a.sig.revServer.Get()
					_ = a.sig.revReplay.Get()
					_ = a.sig.revReplayUI.Get()
					loc := c.Locale()
					if a.Store == nil || a.Store.Client() == nil || a.Store.Conn.Phase == client.Offline {
						return replayModeKey{offline: true, locale: loc}
					}
					idxSt := a.Store.Replay.Index
					unavail := !a.Store.ReplayAvailable() || idxSt.ErrCode == "replay_unavailable"
					return replayModeKey{
						unavailable: unavail,
						section:     a.replay.section,
						periodID:    a.activeReplayPeriodID(),
						locale:      loc,
					}
				}, func(mk replayModeKey) {
					if mk.offline {
						a.replayEmptyState(locales.ReplayEmptyOffline(), false)
						return
					}
					if mk.unavailable {
						a.replayEmptyState(locales.ReplayEmptyNoAccount(), true)
						return
					}
					if mk.section == "milestones" {
						a.replayMilestonesScreen(mk.periodID)
						return
					}
					if viewName, ok := strings.CutPrefix(mk.section, "view:"); ok && viewName != "" {
						a.replaySeeAllScreen(mk.periodID, viewName)
						return
					}
					a.replayDashboard(mk.periodID)
				})
			})
		})
	}).Style(style.Grow(1), style.Width(style.Fill))
}

func (a *App) replayEmptyState(message string, showSettings bool) {
	ui.Column().Style(
		style.Width(style.Fill),
		style.Padding(72, 16, 48, 16),
		style.Align(style.Center),
		style.Justify(style.Center),
		style.Gap(14),
	).Children(func() {
		uikit.IconWell(52, adaptiveInk.Wash).Children(func() {
			ui.Icon(icReplay).Style(style.FontSize(22), style.TextColor(adaptiveInk.Muted))
		})
		uikit.Display(locales.ReplayTitle(), 24)
		ui.Text(message).Style(
			style.FontSize(13),
			style.TextColor(adaptiveInk.Muted),
			style.TextAlign(style.Center),
			style.MaxWidth(520),
		)
		if showSettings {
			button(buttonPrimary, locales.NavSettings(), nil).Key("replay-empty-settings").
				Style(style.Height(34), style.Padding(0, 18), style.Margin(4, 0, 0, 0)).
				OnClick(func() { a.GoSettings("account") })
		}
	})
}

func (a *App) replayDashboard(periodID string) {
	a.replayHeaderBar(periodID)
	a.replayPeriodStrip(periodID)

	type dashStateKey struct {
		periodID     string
		idxLoading   bool
		idxLoaded    bool
		idxErr       string
		pLoading     bool
		pLoaded      bool
		pErr         string
		monthsLoaded bool
		rev          uint64
	}
	ui.DynamicOn(func() dashStateKey {
		_ = a.sig.revReplay.Get()
		_ = a.sig.revReplayUI.Get()
		if a.Store == nil {
			return dashStateKey{periodID: periodID}
		}
		st := a.Store.Replay
		pSt := st.Periods[periodID]
		year := parseReplayPeriodYear(periodID)
		mLoaded := year > 0 && st.Months[year].Loaded
		return dashStateKey{
			periodID:     periodID,
			idxLoading:   st.Index.Loading,
			idxLoaded:    st.Index.Loaded,
			idxErr:       st.Index.Err,
			pLoading:     pSt.Loading,
			pLoaded:      pSt.Loaded,
			pErr:         pSt.Err,
			monthsLoaded: mLoaded,
			rev:          st.Rev,
		}
	}, func(dk dashStateKey) {
		if a.Store == nil {
			return
		}
		st := a.Store.ReplayState()
		if dk.idxErr != "" && st.Index.Data == nil {
			a.replayErrorState(dk.idxErr)
			return
		}
		pSt := st.Period(dk.periodID)
		if (dk.idxLoading && st.Index.Data == nil) || (dk.pLoading && pSt.Data == nil) || (dk.periodID == "" && !dk.idxLoaded) {
			a.replayLoadingSkeleton()
			return
		}
		if dk.pErr != "" && pSt.Data == nil {
			a.replayErrorState(dk.pErr)
			return
		}
		if pSt.Data == nil {
			a.replayEmptyState(locales.ReplayEmptyNoSummary(), false)
			return
		}
		var months *domain.ReplayMonthIndex
		if year := parseReplayPeriodYear(dk.periodID); year > 0 {
			months = st.MonthIndex(year).Data
		}
		a.replayHeroBand(pSt.Data, st.Index.Data)
		a.replayShelves(pSt.Data, months)
	})
}

func (a *App) replayErrorState(errMsg string) {
	ui.Column().Style(style.Width(style.Fill), style.Padding(20, 0, 12, 0), style.Gap(12)).Children(func() {
		uikit.InlineBanner("replay-load-err", bannerBad, style.Justify(style.SpaceBetween)).Children(func() {
			ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Grow(1), style.MinWidth(0)).Children(func() {
				ui.Icon(icWarn).Style(style.FontSize(14), style.TextColor(adaptiveInk.Bad), style.NoShrink(true))
				ui.Text(cmp.Or(errMsg, locales.ReplayLoadFailed())).Style(
					style.FontSize(12.5), style.TextColor(adaptiveInk.Fg),
					style.SingleLine(true), style.Ellipsis("…"), style.Shrink(1), style.MinWidth(0),
				)
			})
			button(buttonPlain, locales.ActionRetry(), nil).Key("replay-retry").OnClick(func() {
				a.refreshReplay()
			})
		})
	})
}

func (a *App) replayHeaderBar(periodID string) {
	ui.Row().Key("replay-header").Style(
		style.Width(style.Fill),
		style.Padding(12, 0, 10, 0),
		style.Gap(12),
		style.Align(style.Center),
		style.Justify(style.SpaceBetween),
		style.Wrap(true),
	).Children(func() {
		ui.Row().Style(style.Gap(14), style.Align(style.Center), style.MinWidth(0), style.Shrink(1), style.Wrap(true)).Children(func() {
			uikit.Display(locales.ReplayTitle(), 28).Style(style.SingleLine(true), style.NoShrink(true))
			a.replayAccountSwitcher()
		})
		ui.Row().Style(style.Gap(8), style.Align(style.Center), style.NoShrink(true), style.Wrap(true)).Children(func() {
			type actionState struct {
				canReel   bool
				reelLabel string
				canShare  bool
				kind      string
				loading   bool
			}
			ui.DynamicOn(func() actionState {
				_ = a.sig.revReplay.Get()
				_ = a.sig.revReplayUI.Get()
				if a.Store == nil || periodID == "" {
					return actionState{}
				}
				pSt := a.Store.Replay.Periods[periodID]
				p := pSt.Data
				if p == nil {
					return actionState{loading: pSt.Loading || a.Store.Replay.Index.Loading}
				}
				isYear := strings.HasPrefix(periodID, "year-") || strings.EqualFold(p.Period, "year")
				canReel := isYear && (p.HighlightReel != nil || p.ListenTimeInMinutes > 0)
				reelLabel := locales.ReplayWatchReel()
				if a.replay.highlightsWatched[periodID] {
					reelLabel = locales.ReplayWatchAgain()
				} else if a.replay.highlightsResume[periodID] > 0 {
					reelLabel = locales.ReplayResumeReel()
				}
				canShare := p.ListenTimeInMinutes > 0 || p.TopSongs != nil || p.TopArtists != nil
				return actionState{
					canReel:   canReel,
					reelLabel: reelLabel,
					canShare:  canShare,
					kind:      p.Period,
					loading:   pSt.Loading || a.Store.Replay.Index.Loading,
				}
			}, func(as actionState) {
				if as.canReel {
					reelBtn := uikit.ButtonRooms(
						uikit.ButtonPill,
						as.reelLabel,
						icPlayerPlay,
						false,
						locales.ReplayWatchReel(),
						locales.ReplayResumeReel(),
						locales.ReplayWatchAgain(),
					).Key("replay-watch-reel").Label(as.reelLabel).Style(
						style.Height(34), style.Padding(0, 18),
					)
					reelBtn.OnClick(func() {
						a.openReplayHighlights(periodID, true)
					})
				}
				if as.canShare {
					button(buttonPlain, locales.ReplayShare(), icUpload).Key("replay-share-btn").
						Style(style.Height(32), style.Radius(radiusFull), style.Padding(0, 14)).
						OnClick(func() {
							a.openReplayShare(periodID, as.kind)
						})
				}
				// Bare icon-only refresh control (U-12: no rectangular hover background box).
				refreshBtn := ui.ButtonBase().Key("replay-refresh-btn").
					Label(locales.ReplayRefresh()).
					Tooltip(locales.ReplayRefresh()).
					Disabled(as.loading).
					Group().
					Style(
						style.Width(30), style.Height(30),
						style.Radius(radiusFull),
						style.Align(style.Center), style.Justify(style.Center),
						uikit.StPointerCursor,
						style.Pressed(style.Opacity(0.6)),
					)
				refreshBtn.OnClick(func() {
					a.refreshReplay()
				})
				refreshBtn.Children(func() {
					ui.Icon(icSync).Style(
						style.FontSize(14),
						uikit.StGhostChildInk,
					)
				})
			})
		})
	})
}

func (a *App) replayAccountSwitcher() {
	ui.DynamicOn(func() string {
		_ = a.sig.revServer.Get()
		if a.Store == nil {
			return ""
		}
		accts := a.Store.ReplayAccounts()
		if len(accts) < 2 {
			return ""
		}
		var sb strings.Builder
		for _, ac := range accts {
			sb.WriteString(ac.ID)
			sb.WriteByte(':')
			sb.WriteString(ac.Region)
			sb.WriteByte(',')
		}
		return sb.String()
	}, func(key string) {
		if key == "" || a.Store == nil {
			return
		}
		accts := a.Store.ReplayAccounts()
		if len(accts) < 2 {
			return
		}
		labels, tips := replayAccountLabels(accts)
		findSel := func() int {
			cur := a.activeReplayAccount()
			for i, ac := range accts {
				if ac.ID == cur {
					return i
				}
			}
			return 0
		}
		selSig := ui.NewSignal(findSel())
		ui.Watch(func() uint64 {
			return a.sig.revReplayUI.Get() ^ a.sig.revReplay.Get()
		}, func(_, _ uint64) {
			if idx := findSel(); selSig.Peek() != idx {
				selSig.Set(idx)
			}
		})
		ui.Watch(selSig.Get, func(sel, _ int) {
			if sel < 0 || sel >= len(accts) {
				return
			}
			if accts[sel].ID == a.activeReplayAccount() {
				return
			}
			a.switchReplayAccount(accts[sel].ID)
		})
		uikit.SegmentedTips("replay-account-seg", selSig, labels, labels, nil, tips)
	})
}

func replayAccountLabels(accts []client.Account) (labels, tips []string) {
	seen := map[string]int{}
	for _, ac := range accts {
		seen[region.Name(ac.Region)]++
	}
	for i, ac := range accts {
		text := region.Name(ac.Region)
		if text == "" || seen[text] > 1 {
			text = region.Label(ac.Name, "", locales.LibraryAccountFallback(i+1))
		}
		labels = append(labels, text)
		tips = append(tips, accountLabel(ac))
	}
	return labels, tips
}

type replayPeriodTab struct {
	id    string
	label string
	year  int
}

func buildReplayPeriodTabs(idx *domain.ReplayIndex) []replayPeriodTab {
	if idx == nil {
		return nil
	}
	var tabs []replayPeriodTab
	seen := map[string]bool{}
	hasAllTime := idx.HasAllTime
	for _, it := range idx.Items {
		if it.ID == "all-time" || strings.EqualFold(it.Period, "all-time") {
			hasAllTime = true
		}
	}
	if hasAllTime {
		tabs = append(tabs, replayPeriodTab{id: "all-time", label: locales.ReplayAllTime()})
		seen["all-time"] = true
	}
	years := slices.Clone(idx.Years)
	for _, it := range idx.Items {
		if it.Year > 0 && !slices.Contains(years, it.Year) {
			years = append(years, it.Year)
		}
	}
	slices.SortFunc(years, func(a, b int) int { return b - a })
	for _, y := range years {
		id := fmt.Sprintf("year-%d", y)
		if seen[id] {
			continue
		}
		seen[id] = true
		tabs = append(tabs, replayPeriodTab{id: id, label: strconv.Itoa(y), year: y})
	}
	for _, it := range idx.Items {
		if it.ID == "" || seen[it.ID] {
			continue
		}
		seen[it.ID] = true
		lbl := cmp.Or(it.Name, it.ID)
		if it.Year > 0 {
			lbl = strconv.Itoa(it.Year)
		}
		tabs = append(tabs, replayPeriodTab{id: it.ID, label: lbl, year: it.Year})
	}
	return tabs
}

func (a *App) replayPeriodStrip(periodID string) {
	ui.Column().Style(style.Width(style.Fill), style.Gap(10), style.Padding(2, 0, 6, 0)).Children(func() {
		// Top segmented period strip: All Time, 2026, 2025, 2024...
		ui.DynamicOn(func() string {
			_ = a.sig.revReplay.Get()
			if a.Store == nil || a.Store.Replay.Index.Data == nil {
				return ""
			}
			tabs := buildReplayPeriodTabs(a.Store.Replay.Index.Data)
			var sb strings.Builder
			for _, t := range tabs {
				sb.WriteString(t.id)
				sb.WriteByte(',')
			}
			return sb.String()
		}, func(tabKey string) {
			if tabKey == "" || a.Store == nil || a.Store.Replay.Index.Data == nil {
				return
			}
			tabs := buildReplayPeriodTabs(a.Store.Replay.Index.Data)
			if len(tabs) == 0 {
				return
			}
			labels := make([]string, len(tabs))
			for i, t := range tabs {
				labels[i] = t.label
			}
			findIdx := func() int {
				cur := a.activeReplayPeriodID()
				if cur == "all-time" {
					for i, t := range tabs {
						if t.id == "all-time" {
							return i
						}
					}
				}
				curYear := parseReplayPeriodYear(cur)
				for i, t := range tabs {
					if t.id == cur || (curYear > 0 && t.year == curYear) {
						return i
					}
				}
				return 0
			}
			selSig := ui.NewSignal(findIdx())
			ui.Watch(func() string {
				_ = a.sig.revReplayUI.Get()
				_ = a.sig.revReplay.Get()
				return a.activeReplayPeriodID()
			}, func(_, _ string) {
				if idx := findIdx(); selSig.Peek() != idx {
					selSig.Set(idx)
				}
			})
			ui.Watch(selSig.Get, func(sel, _ int) {
				if sel < 0 || sel >= len(tabs) {
					return
				}
				want := tabs[sel]
				cur := a.activeReplayPeriodID()
				if want.id == cur {
					return
				}
				if want.year > 0 && parseReplayPeriodYear(cur) == want.year && strings.HasPrefix(cur, "month-") {
					// Already on a month inside this year: clicking the year tab returns to Full Year.
					a.selectReplayPeriod(want.id, true)
					return
				}
				a.selectReplayPeriod(want.id, true)
			})
			uikit.ScrollXStrip("replay-period-scroll", func() {
				uikit.Segmented("replay-period-seg", selSig, labels, nil)
			}).Style(style.Width(style.Fill))
		})

		// Month Strip directly beneath when viewing a Yearly or Monthly period.
		year := parseReplayPeriodYear(periodID)
		if year <= 0 {
			return
		}
		ui.DynamicOn(func() string {
			_ = a.sig.revReplay.Get()
			_ = a.sig.revReplayUI.Get()
			if a.Store == nil {
				return ""
			}
			mSt := a.Store.Replay.Months[year]
			if mSt.Data == nil || len(mSt.Data.Months) == 0 {
				return ""
			}
			return fmt.Sprintf("%d:%d:%s:%t", year, len(mSt.Data.Months), a.activeReplayPeriodID(), mSt.Data.IsEndOfYear)
		}, func(mKey string) {
			if mKey == "" || a.Store == nil {
				return
			}
			mIdx := a.Store.Replay.Months[year].Data
			if mIdx == nil || len(mIdx.Months) == 0 {
				return
			}
			curID := a.activeReplayPeriodID()
			yearID := fmt.Sprintf("year-%d", year)
			showFullYear := mIdx.IsEndOfYear || mIdx.LatestYear == 0 || year < mIdx.LatestYear || curID == yearID
			uikit.ScrollXStrip("replay-month-scroll", func() {
				ui.Row().Style(style.Gap(4), style.Align(style.Center)).Children(func() {
					if showFullYear {
						a.replayMonthPill("month-full", locales.ReplayFullYear(), curID == yearID, false, func() {
							a.selectReplayPeriod(yearID, true)
						})
					}
					for _, m := range mIdx.Months {
						month := m
						label := cmp.Or(strings.TrimSpace(month.Name), replayShortMonth(month.Month))
						active := curID == month.ID
						dimmed := month.ListenTimeInMinutes == 0 && !active
						a.replayMonthPill("month-"+month.ID, label, active, dimmed, func() {
							a.selectReplayPeriod(month.ID, true)
						})
					}
				})
			}).Style(style.Width(style.Fill))
		})
	})
}

func (a *App) replayMonthPill(key, label string, active, dimmed bool, onClick func()) {
	btn := ui.ButtonBase().Key(key).Label(label).Style(
		style.Height(28),
		style.Padding(0, 12),
		style.Radius(radiusFull),
		style.Align(style.Center),
		style.Justify(style.Center),
		style.NoShrink(true),
		uikit.StPointerCursor,
		style.When(func() bool { return active }, style.Background(adaptiveInk.Track)),
		style.When(func() bool { return !active }, style.Hover(style.Background(adaptiveInk.Wash))),
		style.Pressed(style.Background(adaptiveInk.TrackPressed)),
		style.When(func() bool { return dimmed }, style.Opacity(0.55)),
	)
	btn.OnClick(onClick)
	btn.Children(func() {
		col := adaptiveInk.Muted
		w := style.Weight(500)
		if active {
			col = adaptiveInk.Fg
			w = style.Weight(650)
		}
		ui.Text(label).Style(
			style.FontSize(12.5),
			style.FontWeight(w),
			style.FontFeatures("tnum"),
			style.TextColor(col),
			style.SingleLine(true),
		)
	})
}

func (a *App) replayHeroBand(p *domain.ReplayPeriod, idx *domain.ReplayIndex) {
	c := ui.Current()
	accent := replayAccentColor(p.ID, p.Year, a.isDark(c))

	// In-progress or empty period with Apple's localized editorial notice (no dead KPI zeros).
	if p.ListenTimeInMinutes == 0 && !replayPeriodHasContent(p) {
		ui.Column().Key("replay-hero-empty").Style(
			style.Width(style.Fill),
			style.Padding(24, 0, 24, 0),
			style.Gap(10),
			style.BorderColor(adaptiveInk.Line),
			style.BorderWidth(0, 0, 1, 0),
		).Children(func() {
			uikit.Label(replayPeriodEyebrow(p))
			uikit.Display(replayPeriodTitleText(p), 34)
			msg := strings.TrimSpace(p.Description)
			if msg == "" {
				msg = locales.ReplayEmptyNoSummary()
			}
			ui.Text(msg).Style(
				style.FontSize(13.5),
				style.TextColor(adaptiveInk.Muted),
				style.LineHeight(1.45),
				style.MaxWidth(640),
			)
		})
		return
	}

	ui.Column().Key("replay-hero").Style(
		style.Width(style.Fill),
		style.Padding(16, 0, 20, 0),
		style.Gap(14),
		style.BorderColor(adaptiveInk.Line),
		style.BorderWidth(0, 0, 1, 0),
	).Children(func() {
		// Kicker + subtle period accent dot.
		ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
			ui.Box().Style(style.Width(7), style.Height(7), style.Radius(radiusFull), style.Background(accent))
			uikit.Label(replayPeriodEyebrow(p))
			if line := replayHeroEditorialSubtitle(p, idx); line != "" {
				ui.Text("·").Style(style.FontSize(11), style.TextColor(adaptiveInk.Faint))
				ui.Text(line).Style(
					style.FontSize(12),
					style.TextColor(adaptiveInk.Muted),
					style.SingleLine(true),
					style.Ellipsis("…"),
					style.Shrink(1),
					style.MinWidth(0),
				)
			}
		})

		// Frameless giant listening-time numeral over the soft ambient backdrop.
		numSize := float32(52)
		if a.isPhone() {
			numSize = 38
		}
		ui.Row().Style(style.Align(style.Baseline), style.Gap(10), style.Wrap(true)).Children(func() {
			uikit.Display(formatCommaInt(p.ListenTimeInMinutes), numSize).Style(
				style.FontFeatures("tnum"),
				style.SingleLine(true),
			)
			ui.Text(locales.ReplayUnitMin()).Style(
				style.FontSize(18),
				style.FontWeight(600),
				style.TextColor(adaptiveInk.Muted),
				style.SingleLine(true),
			)
			if hours := (p.ListenTimeInMinutes + 30) / 60; hours > 0 {
				uikit.MetaText(fmt.Sprintf("≈ %s %s", formatCommaInt(hours), locales.ReplayUnitHr()), 13).Style(
					style.TextColor(adaptiveInk.Faint),
					style.Margin(0, 0, 0, 4),
				)
			}
		})

		// 4-column frameless stat band matching 37-album-discs.png rhythm.
		stats := buildReplayHeroStats(p)
		if len(stats) > 0 {
			ui.Row().Style(
				style.Width(style.Fill),
				style.MaxWidth(900),
				style.Gap(24),
				style.Padding(4, 0, 0, 0),
				style.Align(style.Start),
				style.Wrap(true),
			).Children(func() {
				for i, st := range stats {
					ui.Column().Key(i).Style(style.Grow(1), style.Basis(0), style.MinWidth(132), style.Gap(3)).Children(func() {
						uikit.Label(st.label)
						ui.Row().Style(style.Align(style.Baseline), style.Gap(4)).Children(func() {
							uikit.MetaText(st.value, 22).Style(
								style.FontWeight(600),
								style.TextColor(adaptiveInk.Fg),
							)
							if st.unit != "" {
								uikit.MetaText(st.unit, 13).Style(style.TextColor(adaptiveInk.Muted))
							}
						})
						if st.caption != "" {
							uikit.MetaText(st.caption, 11).Style(
								style.TextColor(adaptiveInk.Faint),
								style.SingleLine(true),
								style.Ellipsis("…"),
							)
						}
					})
				}
			})
		}

		// Understated editorial mood/highlight line (hairline text, never noisy rainbow pills).
		if moodLine := formatReplayEditorialTags(p.EditorialTags); moodLine != "" {
			ui.Text(moodLine).Style(
				style.FontSize(12),
				style.TextColor(adaptiveInk.Muted),
				style.SingleLine(true),
				style.Ellipsis("…"),
			)
		}
	})
}

type replayHeroStat struct {
	label   string
	value   string
	unit    string
	caption string
}

func buildReplayHeroStats(p *domain.ReplayPeriod) []replayHeroStat {
	isYear := strings.HasPrefix(p.ID, "year-") || strings.EqualFold(p.Period, "year")
	isAllTime := p.ID == "all-time" || strings.EqualFold(p.Period, "all-time")
	if isYear {
		daily := p.DailyAverageListenTimeInMinutes
		if daily <= 0 && p.ListenTimeInMinutes > 0 {
			daily = p.ListenTimeInMinutes / 365
		}
		fourth := replayHeroStat{
			label: locales.ReplayKpiAlbums(),
			value: formatCommaInt(p.UniqueAlbumCount),
		}
		if best, ok := longestReplayStreak(p.ListeningStreaks); ok {
			fourth = replayHeroStat{
				label:   locales.ReplayKpiStreak(),
				value:   formatCommaInt(best.LengthInDays),
				unit:    locales.ReplayUnitDays(),
				caption: shortStreakRange(best),
			}
		} else if p.AchievedMilestoneCount > 0 {
			fourth = replayHeroStat{
				label: locales.ReplayKpiMilestones(),
				value: formatCommaInt(p.AchievedMilestoneCount),
			}
		}
		return []replayHeroStat{
			{label: locales.ReplayKpiDailyAvg(), value: formatCommaInt(daily), unit: locales.ReplayUnitMinPerDay()},
			{label: locales.ReplayKpiSongs(), value: formatCommaInt(p.UniqueSongCount)},
			{label: locales.ReplayKpiArtists(), value: formatCommaInt(p.UniqueArtistCount)},
			fourth,
		}
	}
	if isAllTime {
		songs := p.TopSongCount
		if songs <= 0 {
			songs = p.UniqueSongCount
		}
		artists := p.UniqueArtistCount
		if artists <= 0 {
			artists = len(p.AllTimeTopArtists)
		}
		out := []replayHeroStat{
			{label: locales.ReplayKpiSongs(), value: formatCommaInt(songs)},
			{label: locales.ReplayKpiArtists(), value: formatCommaInt(artists)},
		}
		if p.UniqueAlbumCount > 0 {
			out = append(out, replayHeroStat{label: locales.ReplayKpiAlbums(), value: formatCommaInt(p.UniqueAlbumCount)})
		}
		if p.UniqueGenreCount > 0 {
			out = append(out, replayHeroStat{label: locales.ReplayKpiGenres(), value: formatCommaInt(p.UniqueGenreCount)})
		} else if p.AchievedMilestoneCount > 0 {
			out = append(out, replayHeroStat{label: locales.ReplayKpiMilestones(), value: formatCommaInt(p.AchievedMilestoneCount)})
		}
		return out
	}
	return []replayHeroStat{
		{label: locales.ReplayKpiSongs(), value: formatCommaInt(p.UniqueSongCount)},
		{label: locales.ReplayKpiArtists(), value: formatCommaInt(p.UniqueArtistCount)},
		{label: locales.ReplayKpiAlbums(), value: formatCommaInt(p.UniqueAlbumCount)},
		{label: locales.ReplayKpiGenres(), value: formatCommaInt(p.UniqueGenreCount)},
	}
}

func longestReplayStreak(streaks []domain.ReplayStreak) (domain.ReplayStreak, bool) {
	var best domain.ReplayStreak
	for _, s := range streaks {
		if s.LengthInDays > best.LengthInDays {
			best = s
		}
	}
	return best, best.LengthInDays > 0
}

func shortStreakRange(st domain.ReplayStreak) string {
	start := strings.TrimSpace(st.StartDate)
	end := strings.TrimSpace(st.EndDate)
	if start == "" || end == "" {
		return cmp.Or(start, end)
	}
	if len(start) >= 10 && len(end) >= 10 && start[:5] == end[:5] {
		return start[5:10] + " – " + end[5:10]
	}
	return start + " – " + end
}

func formatReplayEditorialTags(tags []domain.ReplayEditorialTag) string {
	if len(tags) == 0 {
		return ""
	}
	limit := min(len(tags), 6)
	parts := make([]string, 0, limit)
	for _, t := range tags[:limit] {
		if s := strings.TrimSpace(t.Tag); s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, " · ")
}

func replayPeriodHasContent(p *domain.ReplayPeriod) bool {
	if p == nil {
		return false
	}
	return (p.TopArtists != nil && len(p.TopArtists.Items) > 0) ||
		(p.TopSongs != nil && len(p.TopSongs.Items) > 0) ||
		(p.TopAlbums != nil && len(p.TopAlbums.Items) > 0) ||
		(p.TopGenres != nil && len(p.TopGenres.Items) > 0) ||
		len(p.AllTimeTopArtists) > 0 ||
		p.Playlist != nil
}

func replayPeriodEyebrow(p *domain.ReplayPeriod) string {
	if p == nil {
		return locales.ReplayTitle()
	}
	if p.ID == "all-time" || strings.EqualFold(p.Period, "all-time") {
		return locales.ReplayAllTime()
	}
	if p.Month > 0 && p.Year > 0 {
		if name := strings.TrimSpace(p.Name); name != "" {
			return fmt.Sprintf("%d · %s", p.Year, name)
		}
		return fmt.Sprintf("%d · %s", p.Year, replayShortMonth(p.Month))
	}
	if p.Year > 0 {
		return strconv.Itoa(p.Year)
	}
	return cmp.Or(strings.TrimSpace(p.Name), locales.ReplayTitle())
}

func replayPeriodTitleText(p *domain.ReplayPeriod) string {
	if p == nil {
		return locales.ReplayTitle()
	}
	if name := strings.TrimSpace(p.Name); name != "" {
		return name
	}
	return replayPeriodEyebrow(p)
}

func replayHeroEditorialSubtitle(p *domain.ReplayPeriod, idx *domain.ReplayIndex) string {
	if p == nil || p.ListenTimeInMinutes <= 0 {
		return ""
	}
	if (p.ID == "all-time" || strings.EqualFold(p.Period, "all-time")) && idx != nil && idx.FirstYear > 0 {
		return locales.ReplayEditorialMinutesSince(formatCommaInt(p.ListenTimeInMinutes), strconv.Itoa(idx.FirstYear))
	}
	if p.Month > 0 {
		monthName := cmp.Or(strings.TrimSpace(p.Name), replayShortMonth(p.Month))
		return locales.ReplayEditorialMinutesMonth(formatCommaInt(p.ListenTimeInMinutes), monthName)
	}
	return ""
}

func (a *App) replayLoadingSkeleton() {
	ui.Column().Key("replay-skeleton").Style(style.Width(style.Fill), style.Gap(24), style.Padding(16, 0, 12, 0)).Children(func() {
		ui.Column().Style(style.Gap(12), style.Padding(0, 0, 18, 0), style.BorderColor(adaptiveInk.Line), style.BorderWidth(0, 0, 1, 0)).Children(func() {
			uikit.Skeleton(88, 11)
			uikit.Skeleton(240, 46)
			ui.Row().Style(style.Width(style.Fill), style.MaxWidth(900), style.Gap(24), style.Padding(6, 0, 0, 0)).Children(func() {
				for i := range 4 {
					ui.Column().Key(i).Style(style.Grow(1), style.Basis(0), style.Gap(6)).Children(func() {
						uikit.Skeleton(68, 10)
						uikit.Skeleton(96, 22)
					})
				}
			})
		})
		ui.Column().Style(style.Gap(14)).Children(func() {
			uikit.Skeleton(120, 18)
			ui.Row().Style(style.Gap(18), style.Overflow(style.Clip)).Children(func() {
				for i := range 5 {
					ui.Column().Key(i).Style(style.Width(128), style.Align(style.Center), style.Gap(8)).Children(func() {
						uikit.Skeleton(128, 128).Style(style.Radius(radiusFull))
						uikit.Skeleton(88, 12)
						uikit.Skeleton(56, 10)
					})
				}
			})
		})
		ui.Column().Style(style.Gap(6)).Children(func() {
			uikit.Skeleton(112, 18)
			for i := range 5 {
				ui.Row().Key(i).Style(style.Height(trackRowHeight), style.Align(style.Center), style.Gap(12), style.BorderColor(adaptiveInk.Line), style.BorderWidth(0, 0, 1, 0)).Children(func() {
					uikit.Skeleton(18, 11)
					uikit.Skeleton(40, 40)
					ui.Column().Style(style.Grow(1), style.Gap(6)).Children(func() {
						uikit.Skeleton(float32(150+(i*47)%140), 12)
						uikit.Skeleton(float32(90+(i*31)%80), 10)
					})
					uikit.Skeleton(60, 11)
				})
			}
		})
	})
}

func formatCommaInt(n int) string {
	neg := n < 0
	if neg {
		n = -n
	}
	s := strconv.Itoa(n)
	if len(s) <= 3 {
		if neg {
			return "-" + s
		}
		return s
	}
	var b strings.Builder
	if neg {
		b.WriteByte('-')
	}
	rem := len(s) % 3
	if rem > 0 {
		b.WriteString(s[:rem])
		if len(s) > rem {
			b.WriteByte(',')
		}
	}
	for i := rem; i < len(s); i += 3 {
		if i > rem {
			b.WriteByte(',')
		}
		b.WriteString(s[i : i+3])
	}
	return b.String()
}

var (
	replayMonthsEN = [12]string{"Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"}
)

func replayShortMonth(m int) string {
	if m < 1 || m > 12 {
		return ""
	}
	if isCJK() {
		return strconv.Itoa(m) + "月"
	}
	return replayMonthsEN[m-1]
}

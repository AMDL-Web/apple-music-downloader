package ui

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/region"
	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/ui/uikit"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/domain"
)

// replayLayoutProbes lets tests register a per-App callback to inspect mounted
// Replay layout bounds (header, period/month strips, hero, skeletons) without
// polluting accessibility labels or production App state.
var replayLayoutProbes sync.Map // *App -> func(key string, el ui.Element)

func (a *App) noteReplayLayoutEl(key string, el ui.Element) {
	if fn, ok := replayLayoutProbes.Load(a); ok {
		fn.(func(string, ui.Element))(key, el)
	}
}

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

func latestReplayYearPeriodID(idx *domain.ReplayIndex) string {
	if idx == nil {
		return ""
	}
	bestYear := 0
	for _, y := range idx.Years {
		if y > bestYear {
			bestYear = y
		}
	}
	for _, it := range idx.Items {
		if it.Year > bestYear {
			bestYear = it.Year
		}
	}
	if bestYear > 0 {
		return fmt.Sprintf("year-%d", bestYear)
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
	// Default to the latest concrete year (e.g. year-2026) rather than All Time.
	if latest := latestReplayYearPeriodID(idx); latest != "" {
		return latest
	}
	if id := strings.TrimSpace(idx.DefaultPeriodID); id != "" {
		return id
	}
	if len(idx.Items) > 0 {
		return strings.TrimSpace(idx.Items[0].ID)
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
	a.selectReplayPeriodWithMotion(periodID, resetSection, true)
}

func (a *App) selectReplayPeriodWithMotion(periodID string, resetSection, animate bool) {
	periodID = strings.TrimSpace(periodID)
	if periodID == "" {
		return
	}
	prevID := a.activeReplayPeriodID()
	wasOnDashboard := replayContentSection(a.replay.section) == ""
	changed := prevID != "" && prevID != periodID
	if resetSection && a.replay.highlightsOpen {
		a.closeReplayHighlights(false)
	}
	a.replay.periodID = periodID
	if resetSection {
		a.replay.section = ""
	}
	if changed {
		a.clearSavedReplayScroll()
		a.resetReplayScroll()
		if animate && wasOnDashboard {
			a.startReplayPeriodTurn(prevID, periodID)
		} else {
			a.replay.dashSlide.Reset()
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
	a.replay.dashSlide.Reset()
	a.clearSavedReplayScroll()
	a.replay.account = accountID
	a.replay.periodID = ""
	a.replay.section = ""
	a.resetReplayScroll()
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
	prevPeriod := a.activeReplayPeriodID()
	periodID = cmp.Or(strings.TrimSpace(periodID), prevPeriod)
	if periodID == prevPeriod {
		if replayContentSection(a.replay.section) == "" {
			a.saveReplayDashboardScroll(periodID)
		}
	} else {
		a.clearSavedReplayScroll()
	}
	alreadySame := a.replay.section == "milestones" && a.replay.periodID == periodID
	if periodID != "" {
		a.replay.periodID = periodID
	}
	a.replay.dashSlide.Reset()
	a.replay.section = "milestones"
	if !alreadySame {
		a.resetReplayScroll()
	}
	if a.Store != nil && a.Store.ReplayAvailable() {
		if year := parseReplayPeriodYear(periodID); year > 0 {
			a.Store.LoadReplayMilestones(a.activeReplayAccount(), year, false)
		}
	}
	a.bumpReplayUI()
}

func (a *App) openReplayView(periodID, viewName string) {
	prevPeriod := a.activeReplayPeriodID()
	periodID = cmp.Or(strings.TrimSpace(periodID), prevPeriod)
	viewName = strings.TrimSpace(viewName)
	if viewName == "" {
		return
	}
	if periodID == prevPeriod {
		if replayContentSection(a.replay.section) == "" {
			a.saveReplayDashboardScroll(periodID)
		}
	} else {
		a.clearSavedReplayScroll()
	}
	targetSection := "view:" + viewName
	alreadySame := a.replay.section == targetSection && a.replay.periodID == periodID
	if periodID != "" {
		a.replay.periodID = periodID
	}
	a.replay.dashSlide.Reset()
	a.replay.section = targetSection
	if !alreadySame {
		a.resetReplayScroll()
	}
	if a.Store != nil && a.Store.ReplayAvailable() && periodID != "" {
		a.Store.LoadReplayView(a.activeReplayAccount(), periodID, viewName, client.ReplayViewQuery{
			Limit: replayViewInitialLimit(viewName),
		})
	}
	a.bumpReplayUI()
}

func (a *App) closeReplaySubView() {
	if replayContentSection(a.replay.section) == "" {
		if a.replay.section == "" {
			return
		}
		a.replay.section = ""
		a.bumpReplayUI()
		return
	}
	a.replay.dashSlide.Reset()
	a.replay.section = ""
	if a.hasSavedReplayDashboardScroll() {
		a.replay.scrollRestore = true
	} else {
		a.resetReplayScroll()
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
	a.requestReplayShare(periodID, replayShareAssetKindForPeriod(periodID, periodKind))
}

func (a *App) requestReplayShare(periodID, kind string) {
	a.replay.shareRequest++
	request := a.replay.shareRequest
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
	a.replay.sharePeriodID = periodID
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
		if !a.replay.shareOpen || a.replay.shareRequest != request {
			return
		}
		a.replay.shareLoading = false
		if err != nil {
			a.replay.shareErr = store.Reason(err)
			a.bumpReplayUI()
			return
		}
		a.replay.shareURL = strings.TrimSpace(asset.URL)
		if a.replay.shareURL == "" {
			a.replay.shareErr = locales.StatusLoadFailed()
		}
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

// replayView renders Replay inside Library's Replay tab: Dashboard, Milestones
// timeline drill-in, or See-All paginated list inside a single scroll stage.
func (a *App) replayView() {
	a.ensureSignals()
	c := ui.Current()

	// Automatically trigger index -> default period -> months fetches as data arrives.
	ui.Effect(func() {
		if a.sig.screen.Get() != ScreenLibrary || !a.isLibraryReplayTracked() {
			return
		}
		_ = a.sig.revServer.Get()
		_ = a.sig.revConn.Get()
		_ = a.sig.revReplay.Get()
		_ = a.sig.revReplayUI.Get()
		a.ensureReplayLoaded()
	})

	padX := func() float32 {
		return a.libraryGutterX()
	}

	a.bindReplayScrollRestoreEffect(a.scrollState("replay"))

	scroll := a.scrollArea("replay", 0, func() {
		ui.Column().Style(
			style.Width(style.Fill),
			style.Align(style.Start),
			style.Dynamic(func() style.Attr {
				return style.Padding(0, padX(), a.pageBottomInset()+36, padX())
			}),
		).Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.MinWidth(0)).Children(func() {
				type replayModeKey struct {
					offline     bool
					unavailable bool
					section     string
					subPeriodID string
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
					sec := replayContentSection(a.replay.section)
					subPeriodID := ""
					if sec != "" {
						subPeriodID = a.activeReplayPeriodID()
					}
					return replayModeKey{
						unavailable: unavail,
						section:     sec,
						subPeriodID: subPeriodID,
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
						a.replayMilestonesScreen(mk.subPeriodID)
						return
					}
					if viewName, ok := strings.CutPrefix(mk.section, "view:"); ok && viewName != "" {
						a.replaySeeAllScreen(mk.subPeriodID, viewName)
						return
					}
					a.replayDashboard()
				})
			})
		})
	})
	scroll.Style(style.Grow(1), style.Width(style.Fill))
	a.replay.viewport = scroll
	ui.OnCleanup(func() {
		if a.replay.viewport == scroll {
			a.replay.viewport = ui.Element{}
		}
	})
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

func (a *App) replayDashboard() {
	a.replayPeriodStrip()
	// A new account never shares layers with the previous account.
	ui.DynamicOn(func() string { a.watchReplayRevs(); return a.activeReplayAccount() }, func(string) {
		a.replayPeriodStage()
	})
}

// A request finishing under the selected period changes its content in
// place. The entrance belongs to the period change, never the network.
func (a *App) replayDashboardPeriod(id string) {
	type state struct {
		phase   replayDashboardPhase
		message string
		period  *domain.ReplayPeriod
		months  *domain.ReplayMonthIndex
	}
	ui.DynamicOn(func() state {
		_ = a.sig.revReplay.Get()
		if a.Store == nil {
			return state{}
		}
		st := &a.Store.Replay
		if st.Index.Err != "" && st.Index.Data == nil {
			return state{phase: replayDashError, message: st.Index.Err}
		}
		p := st.Periods[id]
		if p.Data == nil {
			if p.Loading || st.Index.Loading && st.Index.Data == nil || id == "" && !st.Index.Loaded {
				return state{phase: replayDashLoading}
			}
			if p.Err != "" {
				return state{phase: replayDashError, message: p.Err}
			}
			return state{}
		}
		data := state{phase: replayDashReady, period: p.Data}
		if strings.HasPrefix(id, "year-") {
			if m := st.Months[parseReplayPeriodYear(id)].Data; replayMonthsHasRhythm(m) {
				data.months = m
			}
		}
		return data
	}, func(view state) {
		switch view.phase {
		case replayDashError:
			a.replayPeriodBand(id, func() { a.replayErrorState(view.message) })
		case replayDashLoading:
			a.replayLoadingSkeleton(id)
		case replayDashReady:
			a.applyReplayScrollRestoreNow()
			a.replayHeroBand(view.period, a.Store.Replay.Index.Data)
			a.replayShelves(view.period, view.months)
		default:
			a.replayPeriodBand(id, func() { a.replayEmptyState(locales.ReplayEmptyNoSummary(), false) })
		}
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

func replayPeriodShareable(p *domain.ReplayPeriod) bool {
	return p != nil && (p.ListenTimeInMinutes > 0 || p.TopSongs != nil || p.TopArtists != nil)
}

func (a *App) replayShareHeaderAction() {
	ui.Show(func() bool {
		a.watchReplayRevs()
		_ = a.sig.revConn.Get()
		_ = a.sig.revServer.Get()
		if a.Store == nil || a.Store.Client() == nil || a.Store.Conn.Phase == client.Offline || !a.Store.ReplayAvailable() {
			return false
		}
		if replayContentSection(a.replay.section) != "" {
			return false
		}
		id := a.activeReplayPeriodID()
		if id == "" {
			return false
		}
		st := a.Store.Replay.Periods[id]
		if replayPeriodShareable(st.Data) {
			return true
		}
		// Keep the Share button mounted in place while a newly selected year or
		// month is fetching so switching periods never flashes it out and back in.
		return st.Loading || (!st.Loaded && st.Err == "")
	}, func() {
		btn := button(buttonPlain, locales.ReplayShare(), icUpload).Key("replay-share-btn").
			OnClick(func() {
				id := a.activeReplayPeriodID()
				if id == "" || a.Store == nil {
					return
				}
				kind := ""
				if p := a.Store.Replay.Periods[id].Data; p != nil {
					kind = p.Period
				}
				a.openReplayShare(id, kind)
			})
		a.noteReplayLayoutEl("replay-share-btn", btn)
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
		if it.ID == "" || it.ID == "all-time" || strings.EqualFold(it.Period, "all-time") || seen[it.ID] {
			continue
		}
		seen[it.ID] = true
		lbl := cmp.Or(it.Name, it.ID)
		if it.Year > 0 {
			lbl = strconv.Itoa(it.Year)
		}
		tabs = append(tabs, replayPeriodTab{id: it.ID, label: lbl, year: it.Year})
	}
	if hasAllTime && !seen["all-time"] {
		tabs = append(tabs, replayPeriodTab{id: "all-time", label: locales.ReplayAllTime()})
		seen["all-time"] = true
	}
	return tabs
}

// replayPeriodSelect renders the year/All-Time dropdown on Library's segmented
// row so Replay shares the same compact toolbar height without stacking three
// capsule bars vertically.
func (a *App) replayPeriodSelect() {
	c := ui.Current()
	type selectKey struct {
		account string
		ids     string
		locale  string
		loading bool
		hidden  bool
	}
	ui.DynamicOn(func() selectKey {
		_ = a.sig.revConn.Get()
		_ = a.sig.revServer.Get()
		_ = a.sig.revReplay.Get()
		_ = a.sig.revReplayUI.Get()
		loc := c.Locale()
		if a.Store == nil || a.Store.Client() == nil || a.Store.Conn.Phase == client.Offline || !a.Store.ReplayAvailable() {
			return selectKey{hidden: true, locale: loc}
		}
		if replayContentSection(a.replay.section) != "" {
			return selectKey{hidden: true, locale: loc}
		}
		acct := a.activeReplayAccount()
		idxSt := a.Store.Replay.Index
		if idxSt.Data == nil {
			if (idxSt.Loading || !idxSt.Loaded) && idxSt.Err == "" {
				return selectKey{account: acct, loading: true, locale: loc}
			}
			return selectKey{hidden: true, locale: loc}
		}
		tabs := buildReplayPeriodTabs(idxSt.Data)
		var sb strings.Builder
		for _, t := range tabs {
			sb.WriteString(t.id)
			sb.WriteByte(',')
		}
		return selectKey{account: acct, ids: sb.String(), locale: loc}
	}, func(sk selectKey) {
		if sk.hidden {
			return
		}
		if sk.ids == "" {
			if sk.loading {
				el := uikit.Skeleton(74, 30).Key("replay-period-seg-skeleton").Style(
					style.Height(func() style.Length {
						if uikit.PhoneLayout() {
							return style.Px(40)
						}
						return style.Px(30)
					}),
					style.Radius(radiusFull),
				)
				a.noteReplayLayoutEl("replay-period-seg-skeleton", el)
			}
			return
		}
		if a.Store == nil || a.Store.Replay.Index.Data == nil {
			return
		}
		tabs := buildReplayPeriodTabs(a.Store.Replay.Index.Data)
		if len(tabs) == 0 {
			return
		}
		choices := make([]uikit.SettingsChoice, len(tabs))
		maxLabelW := float32(0)
		for i, t := range tabs {
			choices[i] = uikit.SettingsChoice{Value: t.id, Label: t.label}
			if w := c.ShapeText(t.label, style.Of(style.FontSize(12.5), style.SingleLine(true)), 0).Width; w > maxLabelW {
				maxLabelW = w
			}
		}
		resolveValue := func() string {
			cur := a.activeReplayPeriodID()
			if cur == "all-time" {
				for _, t := range tabs {
					if t.id == "all-time" {
						return t.id
					}
				}
			}
			curYear := parseReplayPeriodYear(cur)
			for _, t := range tabs {
				if t.id == cur || (curYear > 0 && t.year == curYear) {
					return t.id
				}
			}
			return tabs[0].id
		}
		valSig := ui.NewSignal(resolveValue())
		ui.Watch(func() string {
			_ = a.sig.revReplayUI.Get()
			_ = a.sig.revReplay.Get()
			return a.activeReplayPeriodID()
		}, func(_, _ string) {
			if want := resolveValue(); valSig.Peek() != want {
				valSig.Set(want)
			}
		})
		ui.Watch(valSig.Get, func(sel, _ string) {
			if sel == "" {
				return
			}
			cur := a.activeReplayPeriodID()
			if sel == cur {
				return
			}
			if y := parseReplayPeriodYear(sel); y > 0 && parseReplayPeriodYear(cur) == y && strings.HasPrefix(cur, "month-") {
				return
			}
			a.selectReplayPeriod(sel, true)
		})
		currentLabel := func() string {
			cur := valSig.Get()
			for _, ch := range choices {
				if ch.Value == cur {
					return ch.Label
				}
			}
			return cur
		}
		sel := ui.SelectBase(valSig)
		trigger := sel.Trigger.Key("replay-period-select").Label(locales.ReplaySectionYearInReview()).Style(
			style.Height(func() style.Length {
				if uikit.PhoneLayout() {
					return style.Px(40)
				}
				return style.Px(30)
			}),
			// Right padding 8px + chevron's internal ~3.4px right inset matches
			// the 12px left padding visually and eliminates dead internal gap.
			style.Padding(0, 8, 0, 12), style.Gap(6),
			style.Radius(radiusFull),
			style.Background(func() style.Color {
				if sel.Open() {
					return adaptiveInk.Track
				}
				return adaptiveInk.Wash
			}),
			style.Hover(style.Background(adaptiveInk.Track)),
			style.Pressed(style.Background(adaptiveInk.TrackPressed)),
			style.Align(style.Center), style.NoShrink(true),
			uikit.StPointerCursor,
		)
		uikit.BindSelectA11y(trigger, locales.ReplaySectionYearInReview(), sel.Open, currentLabel)
		trigger.Children(func() {
			ui.Text(currentLabel).Style(
				style.FontSize(12.5), style.FontWeight(500), style.FontFeatures("tnum"),
				style.TextColor(adaptiveInk.Fg), style.SingleLine(true),
			)
			ui.Icon(icChevron).Style(style.FontSize(12), style.TextColor(adaptiveInk.Muted), style.NoShrink(true))
		})
		sel.Popup(func(panel ui.Element) {
			panelW := max(trigger.LayoutBounds().W, maxLabelW+24)
			uikit.SettingsSelectPanel(panel, panelW)
			for _, ch := range choices {
				choice := ch
				uikit.SettingsSelectItem(sel.Item(choice.Value), choice.Label, func() bool { return valSig.Get() == choice.Value })
			}
		}, ui.Placement{Align: style.End, Offset: 4})
		a.glassSurface(trigger)
		a.noteReplayLayoutEl("replay-period-select", trigger)
	})
}

func (a *App) replayPeriodStrip() {
	ui.Column().Style(style.Width(style.Fill), style.Gap(8), style.Padding(4, 0, 6, 0)).Children(func() {
		// Secondary 28px sub-range strip directly beneath the Library toolbar:
		//   - Yearly / Monthly / initial load: fixed Full Year + Jan..Dec pills
		//     that stay mounted across year switches (zero skeleton flash),
		//     dimming months with no data once that year's summary loads.
		//   - All Time: active year-span scope pill (e.g. "2019–2026") so
		//     switching between All Time and Yearly produces 0px vertical shift.
		type monthStripKey struct {
			allTimeSpan string
			showMonths  bool
			locale      string
		}
		ui.DynamicOn(func() monthStripKey {
			_ = a.sig.revReplay.Get()
			_ = a.sig.revReplayUI.Get()
			loc := ui.Current().Locale()
			if a.Store == nil {
				return monthStripKey{locale: loc}
			}
			curID := a.activeReplayPeriodID()
			if curID == "all-time" {
				span := cmp.Or(replayAllTimeYearSpan(a.Store.Replay.Index.Data), locales.ReplayAllTime())
				return monthStripKey{allTimeSpan: span, locale: loc}
			}
			if parseReplayPeriodYear(curID) > 0 {
				return monthStripKey{showMonths: true, locale: loc}
			}
			idxSt := a.Store.Replay.Index
			if idxSt.Data == nil && (idxSt.Loading || !idxSt.Loaded) && idxSt.Err == "" {
				return monthStripKey{showMonths: true, locale: loc}
			}
			return monthStripKey{locale: loc}
		}, func(mk monthStripKey) {
			if mk.allTimeSpan != "" {
				scope := ui.Row().Key("replay-alltime-scope").Style(
					style.Width(style.Fill),
					style.Height(28),
					style.Align(style.Center),
				)
				a.noteReplayLayoutEl("replay-alltime-scope", scope)
				scope.Children(func() {
					uikit.Pill(uikit.PillWait, nil, mk.allTimeSpan).Style(
						style.Height(28),
						style.Padding(0, 12),
						style.Radius(radiusFull),
						style.Background(adaptiveInk.Track),
						style.Justify(style.Center),
						style.NoShrink(true),
						style.FontSize(12.5),
						style.FontWeight(650),
						style.FontFeatures("tnum"),
						style.TextColor(adaptiveInk.Fg),
					)
				})
				return
			}
			if !mk.showMonths || a.Store == nil {
				return
			}
			findMonthIdx := func() int {
				cur := a.activeReplayPeriodID()
				if m := parseReplayPeriodMonth(cur); m >= 1 && m <= 12 {
					return m
				}
				return 0
			}
			selSig := ui.NewSignal(findMonthIdx())
			ui.Watch(func() string {
				_ = a.sig.revReplayUI.Get()
				_ = a.sig.revReplay.Get()
				return a.activeReplayPeriodID()
			}, func(_, _ string) {
				if idx := findMonthIdx(); selSig.Peek() != idx {
					selSig.Set(idx)
				}
			})
			selIdx := ui.NewSelector(selSig)
			a.replayDateStrip("replay-month-scroll", locales.ReplaySectionMonthlyHighlights(), selSig, func() (ui.Element, []ui.Element) {
				pills := make([]ui.Element, 13)
				row := ui.Row().Style(style.Gap(4), style.Align(style.Center))
				still := a.bindReplayMonthPillSelection(row, selSig, pills)
				row.Children(func() {
					pills[0] = a.replayMonthPill("month-full", locales.ReplayFullYear(), func() bool { return selIdx.Is(0) }, still, nil, func() {
						if year := parseReplayPeriodYear(a.activeReplayPeriodID()); year > 0 {
							a.selectReplayPeriod(fmt.Sprintf("year-%d", year), true)
						}
					})
					for m := 1; m <= 12; m++ {
						monthNum := m
						label := replayShortMonth(monthNum)
						dimmed := func() bool {
							_ = a.sig.revReplay.Get()
							_ = a.sig.revReplayUI.Get()
							if a.Store == nil {
								return false
							}
							year := parseReplayPeriodYear(a.activeReplayPeriodID())
							if year <= 0 {
								return false
							}
							mSt := a.Store.Replay.Months[year]
							if mSt.Data == nil {
								return false
							}
							for _, ms := range mSt.Data.Months {
								if ms.Month == monthNum {
									return ms.ListenTimeInMinutes == 0
								}
							}
							return true
						}
						pills[monthNum] = a.replayMonthPill(fmt.Sprintf("month-%d", monthNum), label, func() bool { return selIdx.Is(monthNum) }, still, dimmed, func() {
							year := parseReplayPeriodYear(a.activeReplayPeriodID())
							if year <= 0 {
								return
							}
							targetID := fmt.Sprintf("month-%d-%d", year, monthNum)
							if a.Store != nil {
								if mSt := a.Store.Replay.Months[year]; mSt.Data != nil {
									for _, ms := range mSt.Data.Months {
										if ms.Month == monthNum && ms.ID != "" {
											targetID = ms.ID
											break
										}
									}
								}
							}
							a.selectReplayPeriod(targetID, true)
						})
					}
				})
				return row, pills
			})
		})
	})
}

func (a *App) replayMonthPill(key, label string, active, still, dimmed func() bool, onClick func()) ui.Element {
	btn := ui.ButtonBase().Key(key).Label(label).Style(
		style.Height(28),
		style.Padding(0, 12),
		style.Radius(radiusFull),
		style.Align(style.Center),
		style.Justify(style.Center),
		style.NoShrink(true),
		uikit.StPointerCursor,
		style.When(func() bool { return active() && still() }, style.Background(adaptiveInk.Track)),
		style.When(func() bool { return !active() }, style.Hover(style.Background(adaptiveInk.Wash))),
		style.Pressed(style.Background(adaptiveInk.TrackPressed)),
		style.Opacity(func() float32 {
			if dimmed != nil && dimmed() && !active() {
				return 0.55
			}
			return 1
		}),
		ui.Animate(&ui.Transition{Opacity: true, Animation: ui.Animation{Duration: 140 * time.Millisecond, Ease: ui.EaseOut}}),
	)
	btn.OnClick(onClick)
	btn.Children(func() {
		ui.Text(label).Style(
			style.FontSize(12.5),
			style.FontFeatures("tnum"),
			style.SingleLine(true),
			style.Dynamic(func() style.Attr {
				if active() {
					return style.Of(style.FontWeight(650), style.TextColor(adaptiveInk.Fg))
				}
				return style.Of(style.FontWeight(500), style.TextColor(adaptiveInk.Muted))
			}),
		)
	})
	return btn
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
		stats := []replayHeroStat{}
		if daily > 0 {
			stats = append(stats, replayHeroStat{label: locales.ReplayKpiDailyAvg(), value: formatCommaInt(daily), unit: locales.ReplayUnitMinPerDay()})
		}
		return append(stats, []replayHeroStat{
			{label: locales.ReplayKpiSongs(), value: formatCommaInt(p.UniqueSongCount)},
			{label: locales.ReplayKpiArtists(), value: formatCommaInt(p.UniqueArtistCount)},
			fourth,
		}...)
	}
	if isAllTime {
		songs := p.UniqueSongCount
		if songs <= 0 {
			songs = p.TopSongCount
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

type replayEditorialTagLabel struct {
	en     string
	zhHans string
	zhHant string
	ja     string
}

var replayEditorialTagLabels = map[string]replayEditorialTagLabel{
	"workout":          {en: "Workout", zhHans: "健身", zhHant: "健身", ja: "ワークアウト"},
	"fitness":          {en: "Fitness", zhHans: "运动", zhHant: "運動", ja: "フィットネス"},
	"party":            {en: "Party", zhHans: "派对", zhHant: "派對", ja: "パーティー"},
	"family-time":      {en: "Family Time", zhHans: "家庭时光", zhHant: "家庭時光", ja: "ファミリー"},
	"family":           {en: "Family", zhHans: "家庭", zhHant: "家庭", ja: "ファミリー"},
	"romantic-in-love": {en: "Romantic", zhHans: "浪漫心动", zhHant: "浪漫心動", ja: "ロマンチック"},
	"in-love":          {en: "In Love", zhHans: "热恋", zhHant: "熱戀", ja: "恋心"},
	"romance":          {en: "Romance", zhHans: "浪漫", zhHant: "浪漫", ja: "ロマンス"},
	"romantic":         {en: "Romantic", zhHans: "浪漫", zhHant: "浪漫", ja: "ロマンチック"},
	"gaming":           {en: "Gaming", zhHans: "游戏", zhHant: "遊戲", ja: "ゲーム"},
	"chill":            {en: "Chill", zhHans: "惬意", zhHant: "愜意", ja: "チル"},
	"chilling":         {en: "Chill", zhHans: "惬意", zhHant: "愜意", ja: "チル"},
	"focus":            {en: "Focus", zhHans: "专注", zhHant: "專注", ja: "集中"},
	"focusing":         {en: "Focus", zhHans: "专注", zhHant: "專注", ja: "集中"},
	"happy":            {en: "Happy", zhHans: "愉悦", zhHant: "愉悅", ja: "ハッピー"},
	"sad":              {en: "Sad", zhHans: "伤感", zhHant: "傷感", ja: "切ない"},
	"feeling-blue":     {en: "Feeling Blue", zhHans: "忧郁", zhHant: "憂鬱", ja: "ブルー"},
	"heartbreak":       {en: "Heartbreak", zhHans: "心碎", zhHant: "心碎", ja: "失恋"},
	"sleep":            {en: "Sleep", zhHans: "助眠", zhHant: "助眠", ja: "スリープ"},
	"bedtime":          {en: "Bedtime", zhHans: "睡前", zhHant: "睡前", ja: "おやすみ"},
	"commute":          {en: "Commute", zhHans: "通勤", zhHant: "通勤", ja: "通勤・通学"},
	"driving":          {en: "Driving", zhHans: "驾车", zhHant: "駕車", ja: "ドライブ"},
	"motivation":       {en: "Motivation", zhHans: "激励", zhHant: "激勵", ja: "モチベーション"},
	"motivational":     {en: "Motivation", zhHans: "激励", zhHant: "激勵", ja: "モチベーション"},
	"feel-good":        {en: "Feel Good", zhHans: "好心情", zhHant: "好心情", ja: "フィールグッド"},
	"relax":            {en: "Relax", zhHans: "放松", zhHant: "放鬆", ja: "リラックス"},
	"relaxing":         {en: "Relax", zhHans: "放松", zhHant: "放鬆", ja: "リラックス"},
	"calm":             {en: "Calm", zhHans: "平静", zhHant: "平靜", ja: "穏やか"},
	"energy":           {en: "Energy", zhHans: "活力", zhHant: "活力", ja: "エナジー"},
	"energetic":        {en: "Energetic", zhHans: "活力", zhHant: "活力", ja: "エネルギッシュ"},
	"high-energy":      {en: "High Energy", zhHans: "高能", zhHant: "高能", ja: "ハイエナジー"},
	"study":            {en: "Study", zhHans: "学习", zhHant: "學習", ja: "勉強"},
	"studying":         {en: "Study", zhHans: "学习", zhHant: "學習", ja: "勉強"},
	"running":          {en: "Running", zhHans: "跑步", zhHant: "跑步", ja: "ランニング"},
	"cardio":           {en: "Cardio", zhHans: "有氧", zhHant: "有氧", ja: "有酸素運動"},
	"yoga":             {en: "Yoga", zhHans: "瑜伽", zhHant: "瑜伽", ja: "ヨガ"},
	"mindfulness":      {en: "Mindfulness", zhHans: "正念", zhHant: "正念", ja: "マインドフルネス"},
	"meditation":       {en: "Meditation", zhHans: "冥想", zhHant: "冥想", ja: "瞑想"},
	"cooking":          {en: "Cooking", zhHans: "烹饪", zhHant: "烹飪", ja: "クッキング"},
	"dinner-party":     {en: "Dinner Party", zhHans: "晚宴", zhHant: "晚宴", ja: "ディナー"},
	"wake-up":          {en: "Wake Up", zhHans: "晨起", zhHant: "晨起", ja: "目覚め"},
	"morning":          {en: "Morning", zhHans: "晨间", zhHant: "晨間", ja: "モーニング"},
	"late-night":       {en: "Late Night", zhHans: "深夜", zhHant: "深夜", ja: "レイトナイト"},
	"nostalgia":        {en: "Nostalgia", zhHans: "怀旧", zhHant: "懷舊", ja: "ノスタルジー"},
	"throwback":        {en: "Throwback", zhHans: "复古怀旧", zhHant: "復古懷舊", ja: "スローバック"},
	"upbeat":           {en: "Upbeat", zhHans: "欢快", zhHant: "歡快", ja: "アップビート"},
	"mellow":           {en: "Mellow", zhHans: "舒缓", zhHant: "舒緩", ja: "メロウ"},
	"confidence":       {en: "Confidence", zhHans: "自信", zhHant: "自信", ja: "自信"},
	"confident":        {en: "Confident", zhHans: "自信", zhHant: "自信", ja: "自信"},
	"rainy-day":        {en: "Rainy Day", zhHans: "雨天", zhHant: "雨天", ja: "雨の日"},
	"road-trip":        {en: "Road Trip", zhHans: "公路旅行", zhHant: "公路旅行", ja: "ロードトリップ"},
	"spring":           {en: "Spring", zhHans: "春日", zhHant: "春日", ja: "春"},
	"summer":           {en: "Summer", zhHans: "夏日", zhHant: "夏日", ja: "夏"},
	"autumn":           {en: "Autumn", zhHans: "秋日", zhHant: "秋日", ja: "秋"},
	"fall":             {en: "Fall", zhHans: "秋日", zhHant: "秋日", ja: "秋"},
	"winter":           {en: "Winter", zhHans: "冬日", zhHant: "冬日", ja: "冬"},
	"holiday":          {en: "Holiday", zhHans: "假日", zhHant: "假日", ja: "ホリデー"},
}

// formatReplayEditorialTag turns Apple's lowercase hyphenated mood/activity tag
// slugs (e.g. "family-time", "romantic-in-love") into crisp localized labels
// in zh-Hans/zh-Hant/ja and clean Title Case in English.
func formatReplayEditorialTag(tag string, locale string) string {
	raw := strings.TrimSpace(tag)
	if raw == "" {
		return ""
	}
	loc := strings.ToLower(strings.TrimSpace(locale))
	if loc == "" {
		loc = strings.ToLower(strings.TrimSpace(locales.Current()))
	}
	slug := strings.ToLower(strings.ReplaceAll(raw, "_", "-"))
	if lbl, ok := replayEditorialTagLabels[slug]; ok {
		switch {
		case strings.HasPrefix(loc, "zh-hant") || strings.HasPrefix(loc, "zh-tw") || strings.HasPrefix(loc, "zh-hk") || strings.HasPrefix(loc, "zh-mo"):
			return lbl.zhHant
		case strings.HasPrefix(loc, "zh"):
			return lbl.zhHans
		case strings.HasPrefix(loc, "ja"):
			return lbl.ja
		default:
			return lbl.en
		}
	}
	// Preserve already-capitalized or non-ASCII tags (e.g. "J-Pop", "R&B").
	if raw != strings.ToLower(raw) {
		return raw
	}
	words := strings.Fields(strings.NewReplacer("-", " ", "_", " ").Replace(raw))
	for i, w := range words {
		if len(w) > 0 && w[0] >= 'a' && w[0] <= 'z' {
			words[i] = strings.ToUpper(w[:1]) + w[1:]
		}
	}
	return strings.Join(words, " ")
}

func formatReplayEditorialTags(tags []domain.ReplayEditorialTag, locale string) string {
	if len(tags) == 0 {
		return ""
	}
	limit := min(len(tags), 6)
	parts := make([]string, 0, limit)
	seen := make(map[string]struct{}, limit)
	for _, t := range tags[:limit] {
		s := formatReplayEditorialTag(t.Tag, locale)
		if s == "" {
			continue
		}
		if _, dup := seen[s]; dup {
			continue
		}
		seen[s] = struct{}{}
		parts = append(parts, s)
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
		len(p.AllTimeTopArtists) > 0
}

func replayAllTimeYearSpan(idx *domain.ReplayIndex) string {
	if idx == nil {
		return ""
	}
	first := idx.FirstYear
	latest := idx.LatestYear
	for _, y := range idx.Years {
		if y <= 0 {
			continue
		}
		if first == 0 || y < first {
			first = y
		}
		if y > latest {
			latest = y
		}
	}
	for _, it := range idx.Items {
		if it.Year <= 0 {
			continue
		}
		if first == 0 || it.Year < first {
			first = it.Year
		}
		if it.Year > latest {
			latest = it.Year
		}
	}
	if first <= 0 {
		return ""
	}
	if latest > first {
		return fmt.Sprintf("%d–%d", first, latest)
	}
	return strconv.Itoa(first)
}

func replayPeriodEyebrow(p *domain.ReplayPeriod, _ *domain.ReplayIndex) string {
	if p == nil {
		return locales.ReplayTitle()
	}
	if p.ID == "all-time" || strings.EqualFold(p.Period, "all-time") {
		// Year span ("2019–2026") is shown in the 28px sub-range pill directly
		// above, keeping the eyebrow concise with zero duplicate range text (U-08).
		return locales.ReplayAllTime()
	}
	if p.Month > 0 && p.Year > 0 {
		if name := cmp.Or(replayFullMonth(p.Month), strings.TrimSpace(p.Name)); name != "" {
			return fmt.Sprintf("%d · %s", p.Year, name)
		}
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
	if p.Month > 0 {
		if name := cmp.Or(replayFullMonth(p.Month), strings.TrimSpace(p.Name)); name != "" {
			return name
		}
	}
	if name := strings.TrimSpace(p.Name); name != "" {
		return name
	}
	return replayPeriodEyebrow(p, nil)
}

func (a *App) replayLoadingSkeleton(periodID string) {
	isAllTime := periodID == "all-time"
	isMonth := strings.HasPrefix(periodID, "month-")
	isYear := !isAllTime && !isMonth

	root := ui.Column().Key("replay-skeleton").Style(style.Width(style.Fill))
	a.noteReplayLayoutEl("replay-skeleton", root)
	root.Children(func() {
		a.replaySummary(nil, nil, periodID)

		a.replayPeriodBand(periodID, func() {
			// Top Artists shelf skeleton mirroring replaySectionHeader + replayTopArtistsShelf.
			ui.Row().Style(
				style.Width(style.Fill),
				style.Padding(26, 0, 12, 0),
				style.Gap(12),
				style.Align(style.Center),
				style.Justify(style.SpaceBetween),
			).Children(func() {
				ui.Row().Style(style.Gap(10), style.Align(style.Center)).Children(func() {
					uikit.Skeleton(124, 22)
					if isYear {
						uikit.Skeleton(48, 20).Style(style.Radius(radiusFull))
					}
				})
				ui.Row().Style(style.Height(28), style.Align(style.Center)).Children(func() {
					uikit.Skeleton(64, 14)
				})
			})
			ui.Row().Style(
				style.Width(style.Fill),
				style.Gap(18),
				style.Padding(4, 2, 8, 2),
				style.Align(style.Start),
				style.Overflow(style.Clip),
			).Children(func() {
				for i := range 7 {
					ui.Column().Key(i).Style(
						style.Width(136),
						style.Padding(6, 4),
						style.Gap(8),
						style.Align(style.Center),
						style.NoShrink(true),
					).Children(func() {
						uikit.Skeleton(128, 128).Style(style.Radius(radiusFull))
						ui.Column().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(4)).Children(func() {
							uikit.Skeleton(86, 15)
							uikit.Skeleton(62, 13)
							if isYear {
								uikit.Skeleton(78, 12)
							}
						})
					})
				}
			})

		})
		a.replayPeriodBand(periodID, func() {
			// Top Songs section skeleton mirroring replaySectionHeader + replayTopSongsSection.
			ui.Row().Style(
				style.Width(style.Fill),
				style.Padding(26, 0, 12, 0),
				style.Gap(12),
				style.Align(style.Center),
				style.Justify(style.SpaceBetween),
			).Children(func() {
				uikit.Skeleton(124, 22)
				ui.Row().Style(style.Height(28), style.Align(style.Center)).Children(func() {
					uikit.Skeleton(64, 14)
				})
			})
			for i := range 5 {
				ui.Column().Key(i).Style(
					style.Width(style.Fill),
					style.Padding(trackInset, 0, trackInset, 0),
					style.BorderColor(adaptiveInk.Line),
					style.BorderWidth(0, 0, 1, 0),
				).Children(func() {
					ui.Row().Style(
						uikit.StTrackRow,
						style.Width(style.Fill),
						style.MinHeight(trackRowHeight-2*trackInset),
						style.Gap(12),
					).Children(func() {
						ui.Row().Style(style.Width(28), style.Justify(style.Center), style.NoShrink(true)).Children(func() {
							uikit.Skeleton(14, 12)
						})
						uikit.Skeleton(40, 40).Style(style.Radius(radiusInner), style.NoShrink(true))
						ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(4)).Children(func() {
							uikit.Skeleton(float32(150+(i*47)%140), 15)
							uikit.Skeleton(float32(90+(i*31)%80), 12)
						})
						uikit.Skeleton(64, 13).Style(style.NoShrink(true))
					})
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
	replayMonthsEN     = [12]string{"Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"}
	replayMonthsFullEN = [12]string{"January", "February", "March", "April", "May", "June", "July", "August", "September", "October", "November", "December"}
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

func replayFullMonth(m int) string {
	if m < 1 || m > 12 {
		return ""
	}
	if isCJK() {
		return strconv.Itoa(m) + "月"
	}
	return replayMonthsFullEN[m-1]
}

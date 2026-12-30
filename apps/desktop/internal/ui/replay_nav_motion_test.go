package ui

import (
	"fmt"
	"math"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/testkit"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/domain"
)

func replayNavRichFixture(t *testing.T, extra map[string]http.HandlerFunc) (*App, *ui.Tester, func(func() bool)) {
	t.Helper()
	makeSongs := func(prefix string, count int) *domain.ReplayView {
		v := &domain.ReplayView{Name: "top-songs", Count: count + 5}
		for i := 1; i <= count; i++ {
			id := fmt.Sprintf("%s-%d", prefix, i)
			v.Items = append(v.Items, domain.ReplayEntry{
				Rank:      i,
				PlayCount: 200 - i,
				Item:      domain.ReplayMediaRef{ID: id, Type: "songs", Name: fmt.Sprintf("%s Song %d", prefix, i), ArtistName: "Artist"},
			})
		}
		return v
	}
	reply := func(v any) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { testkit.Reply(w, http.StatusOK, v) }
	}

	idxA := client.ReplayIndex{
		AccountID:       "a",
		Storefront:      "jp",
		DefaultPeriodID: "year-2026",
		LatestYear:      2026,
		FirstYear:       2021,
		HasAllTime:      true,
		Years:           []int{2026, 2025},
		Items: []domain.ReplayIndexItem{
			{ID: "all-time", Period: "all-time", Name: "All Time"},
			{ID: "year-2026", Period: "year", Year: 2026, Name: "2026", Default: true},
			{ID: "year-2025", Period: "year", Year: 2025, Name: "2025"},
		},
	}
	idxB := client.ReplayIndex{
		AccountID:       "b",
		Storefront:      "us",
		DefaultPeriodID: "year-2026",
		LatestYear:      2026,
		Years:           []int{2026},
		Items:           []domain.ReplayIndexItem{{ID: "year-2026", Period: "year", Year: 2026, Name: "2026", Default: true}},
	}
	months2026 := client.ReplayMonthIndex{
		AccountID: "a",
		Year:      2026,
		Months: []domain.ReplayMonthSummary{
			{ID: "month-2026-1", Year: 2026, Month: 1, Name: "Jan", ListenTimeInMinutes: 4200},
			{ID: "month-2026-6", Year: 2026, Month: 6, Name: "Jun", ListenTimeInMinutes: 8900},
			{ID: "month-2026-11", Year: 2026, Month: 11, Name: "Nov", ListenTimeInMinutes: 5100},
		},
	}
	months2025 := client.ReplayMonthIndex{
		AccountID: "a",
		Year:      2025,
		Months: []domain.ReplayMonthSummary{
			{ID: "month-2025-1", Year: 2025, Month: 1, Name: "Jan", ListenTimeInMinutes: 3100},
		},
	}
	periodFor := func(acct, id, kind string, year, month, minutes int, prefix string) client.ReplayPeriod {
		p := client.ReplayPeriod{
			AccountID:           acct,
			Storefront:          "jp",
			ID:                  id,
			Period:              kind,
			Year:                year,
			Month:               month,
			ListenTimeInMinutes: minutes,
			UniqueSongCount:     120,
			UniqueArtistCount:   40,
			UniqueAlbumCount:    20,
			TopSongs:            makeSongs(prefix, 10),
		}
		if kind == "year" {
			p.HighlightReel = &domain.ReplayHighlightReelMeta{Title: fmt.Sprintf("Replay %d", year)}
			p.Milestones = &domain.ReplayView{
				Name: "milestones",
				Milestones: []domain.ReplayMilestone{
					{ID: "ms-1", Kind: "listen-time", Value: "10000", Status: "achieved", DateReached: fmt.Sprintf("%d-06-01", year)},
				},
			}
		}
		return p
	}

	routes := map[string]http.HandlerFunc{
		"GET /api/v1/accounts": reply(client.AccountList{Accounts: []client.Account{
			{ID: "a", Region: "jp", Default: true, Enabled: true, AppleLibrary: true, State: client.AccountActive},
			{ID: "b", Region: "us", Enabled: true, AppleLibrary: true, State: client.AccountActive},
		}}),
		"GET /api/v1/replay/index": func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("account") == "b" {
				testkit.Reply(w, http.StatusOK, idxB)
				return
			}
			testkit.Reply(w, http.StatusOK, idxA)
		},
		"GET /api/v1/replay/periods/year-2026": func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("account") == "b" {
				testkit.Reply(w, http.StatusOK, periodFor("b", "year-2026", "year", 2026, 0, 77777, "B2026"))
				return
			}
			testkit.Reply(w, http.StatusOK, periodFor("a", "year-2026", "year", 2026, 0, 10093, "Y2026"))
		},
		"GET /api/v1/replay/periods/year-2025":     reply(periodFor("a", "year-2025", "year", 2025, 0, 12345, "Y2025")),
		"GET /api/v1/replay/periods/all-time":      reply(periodFor("a", "all-time", "all-time", 0, 0, 98765, "AllTime")),
		"GET /api/v1/replay/periods/month-2026-1":  reply(periodFor("a", "month-2026-1", "month", 2026, 1, 4201, "Jan26")),
		"GET /api/v1/replay/periods/month-2026-6":  reply(periodFor("a", "month-2026-6", "month", 2026, 6, 8901, "Jun26")),
		"GET /api/v1/replay/periods/month-2026-11": reply(periodFor("a", "month-2026-11", "month", 2026, 11, 5101, "Nov26")),
		"GET /api/v1/replay/years/2026/months":     reply(months2026),
		"GET /api/v1/replay/years/2025/months":     reply(months2025),
		"GET /api/v1/replay/years/2026/abridged":   reply(client.ReplayMonthsAbridged{AccountID: "a", Year: 2026}),
		"GET /api/v1/replay/years/2026/milestones": reply(client.ReplayMilestones{
			AccountID: "a",
			Year:      2026,
			Milestones: []domain.ReplayMilestoneSnapshot{
				{ReplayMilestone: domain.ReplayMilestone{ID: "ms-1", Kind: "listen-time", Value: "10000", Status: "achieved", DateReached: "2026-06-01"}},
			},
		}),
		"GET /api/v1/replay/periods/year-2026/views/top-songs": reply(client.ReplayViewPage{
			PeriodID: "year-2026",
			ReplayView: domain.ReplayView{
				Name:  "top-songs",
				Count: 1,
				Items: []domain.ReplayEntry{{Rank: 1, Item: domain.ReplayMediaRef{ID: "d1", Type: "songs", Name: "Detail Song 1"}}},
			},
		}),
		"GET /api/v1/replay/periods/year-2026/share-asset": reply(client.ReplayShareAsset{
			AccountID: "a",
			PeriodID:  "year-2026",
			URL:       "https://example.invalid/share-2026.png",
		}),
	}
	for k, h := range extra {
		routes[k] = h
	}

	a, run := demoOver(t, routes)
	a.Art = nil
	a.PageMotion = true
	tt := ui.NewTester(a.View, 1280, 720)
	t.Cleanup(tt.Close)
	until := func(cond func() bool) {
		t.Helper()
		run(func() bool { tt.Frame(); return cond() })
	}
	until(a.Store.ReplayAvailable)
	a.openReplayScreen()
	until(func() bool {
		return tt.HasText("10,093") && tt.HasText("Y2026 Song 1") && a.Store.Replay.Months[2026].Loaded
	})
	tt.Advance(time.Second)
	return a, tt, until
}

func assertDirectionalSlide(t *testing.T, tt *ui.Tester, needle string, wantDir float32, label string) {
	t.Helper()
	var xs []float32
	for range 24 {
		tt.Frame()
		if r, ok := tt.Find(needle); ok {
			xs = append(xs, r.X)
		}
	}
	if len(xs) < 3 {
		t.Fatalf("%s: %q never appeared: xs=%v", label, needle, xs)
	}
	end := xs[len(xs)-1]
	moved := 0
	for i, x := range xs {
		delta := (x - end) * wantDir
		if delta < -0.5 {
			t.Errorf("%s: frame %d overshot opposite side (x=%.2f end=%.2f dir=%.0f)", label, i, x, end, wantDir)
		}
		if delta > 0.5 {
			moved++
		}
		if i > 0 {
			prevDelta := (xs[i-1] - end) * wantDir
			if delta > prevDelta+0.25 {
				t.Errorf("%s: non-monotonic jump frame %d->%d (x=%.2f -> %.2f, end=%.2f)", label, i-1, i, xs[i-1], x, end)
			}
		}
	}
	if moved < 2 {
		t.Errorf("%s: expected directional slide dir=%.0f toward end=%.2f, got xs=%v", label, wantDir, end, xs)
	}
}

func TestReplayDirectionCoversYearsMonthsAllTimeChartAndRoute(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	a, tt, until := replayNavRichFixture(t, nil)

	// Warm caches so every period switch tests steady-state directional motion.
	for _, pid := range []string{"all-time", "year-2025", "month-2026-1", "month-2026-6", "month-2026-11", "year-2026"} {
		a.selectReplayPeriod(pid, true)
		want := pid
		until(func() bool { return a.activeReplayPeriodID() == want && a.Store.Replay.Periods[want].Loaded })
	}
	tt.Advance(time.Second)

	var mu sync.Mutex
	monthStripMounts := 0
	var headerEl, segEl ui.Element
	replayLayoutProbes.Store(a, func(key string, el ui.Element) {
		mu.Lock()
		switch key {
		case "replay-month-scroll":
			monthStripMounts++
		case "replay-header":
			headerEl = el
		case "replay-period-select":
			segEl = el
		}
		mu.Unlock()
	})
	t.Cleanup(func() { replayLayoutProbes.Delete(a) })

	// 1) Year 2026 -> All Time (rightward, +1) -> Year 2026 (leftward, -1) in
	// [2026, 2025, ..., All Time] dropdown order.
	selectReplayPeriodDropdown(t, tt, locales.ReplayAllTime())
	assertDirectionalSlide(t, tt, "98,765", 1, "2026 -> all-time")
	selectReplayPeriodDropdown(t, tt, "2026")
	assertDirectionalSlide(t, tt, "10,093", -1, "all-time -> 2026")

	// Capture baseline month strip mount count & header bounds after returning to 2026.
	mu.Lock()
	baseMonthMounts := monthStripMounts
	mu.Unlock()
	hdrBefore := headerEl.LayoutBounds()
	segBefore := segEl.LayoutBounds()

	// 2) Scroll down so the Monthly Rhythm chart is in view and click June bar -> rightward (+1) & scrolls to top!
	st := a.scrollState("replay")
	st.ScrollTo(0, st.MaxY())
	tt.Advance(time.Second)
	if st.Y() < 100 {
		t.Fatalf("expected scrolled dashboard before chart click, got y=%v", st.Y())
	}
	juneTip := fmt.Sprintf("%s · %s", replayFullMonth(6), locales.ReplayCountMinutes(8900))
	if err := tt.Click(juneTip); err != nil {
		t.Fatalf("click June rhythm bar (%q): %v", juneTip, err)
	}
	assertDirectionalSlide(t, tt, "8,901", 1, "2026 -> Jun via rhythm chart")
	if st.Y() != 0 {
		t.Fatalf("rhythm chart period jump should scroll to top, got y=%v", st.Y())
	}

	// 3) Month pills: Jun -> Nov (+1), Nov -> Jan (-1), Jan -> Full Year (-1) without remounting month strip!
	if err := tt.Click(replayShortMonth(11)); err != nil {
		t.Fatal(err)
	}
	assertDirectionalSlide(t, tt, "5,101", 1, "Jun -> Nov")
	if err := tt.Click(replayShortMonth(1)); err != nil {
		t.Fatal(err)
	}
	assertDirectionalSlide(t, tt, "4,201", -1, "Nov -> Jan")
	if err := tt.Click(locales.ReplayFullYear()); err != nil {
		t.Fatal(err)
	}
	assertDirectionalSlide(t, tt, "10,093", -1, "Jan -> Full Year")

	mu.Lock()
	afterMonthMounts := monthStripMounts
	mu.Unlock()
	if afterMonthMounts != baseMonthMounts {
		t.Fatalf("secondary month strip remounted during same-year month switches: %d -> %d", baseMonthMounts, afterMonthMounts)
	}
	if headerEl.Valid() && headerEl.LayoutBounds() != hdrBefore {
		t.Fatalf("header geometry drifted across period switches: %+v -> %+v", hdrBefore, headerEl.LayoutBounds())
	}
	if segEl.Valid() && segEl.LayoutBounds() != segBefore {
		t.Fatalf("period strip geometry drifted across period switches: %+v -> %+v", segBefore, segEl.LayoutBounds())
	}

	// 4) Route-driven switches follow real tab relative direction too.
	a.ApplyRoute(Route{Kind: RouteReplay, ID: "year-2025"}, true)
	assertDirectionalSlide(t, tt, "12,345", 1, "route 2026 -> 2025")
	a.ApplyRoute(Route{Kind: RouteReplay, ID: "all-time"}, true)
	assertDirectionalSlide(t, tt, "98,765", 1, "route 2025 -> all-time")
	a.ApplyRoute(Route{Kind: RouteReplay, ID: "month-2026-11"}, true)
	assertDirectionalSlide(t, tt, "5,101", -1, "route all-time -> month-2026-11")
	a.ApplyRoute(Route{Kind: RouteReplay, ID: "year-2026"}, true)
	assertDirectionalSlide(t, tt, "10,093", -1, "route month-2026-11 -> year-2026")
}

func TestReplayReducedMotionAndPageMotionFalseSettleImmediately(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	a, tt, until := replayNavRichFixture(t, nil)
	a.selectReplayPeriod("year-2025", true)
	until(func() bool { return tt.HasText("12,345") })
	tt.Advance(time.Second)

	assertInstant := func(label, clickTarget, wantText string) {
		t.Helper()
		selectReplayPeriodDropdown(t, tt, clickTarget)
		first, ok := tt.Find(wantText)
		if !ok {
			t.Fatalf("%s: %q missing on first frame", label, wantText)
		}
		for range 12 {
			tt.Frame()
		}
		settled, ok := tt.Find(wantText)
		if !ok {
			t.Fatalf("%s: %q missing after settle", label, wantText)
		}
		if math.Abs(float64(first.X-settled.X)) > 0.1 {
			t.Fatalf("%s: expected instant settle, got first.X=%.2f settled.X=%.2f", label, first.X, settled.X)
		}
		if active, _, _ := a.replay.dashSlide.Eval(a.PageMotion); active {
			t.Fatalf("%s: dashSlide remained active", label)
		}
	}

	// ReduceMotion=true completes immediately even when PageMotion=true.
	tt.SetReduceMotion(true)
	tt.Frame()
	assertInstant("ReduceMotion 2025->2026", "2026", "10,093")
	assertInstant("ReduceMotion 2026->2025", "2025", "12,345")

	// PageMotion=false completes immediately even when ReduceMotion=false.
	tt.SetReduceMotion(false)
	a.PageMotion = false
	tt.Frame()
	assertInstant("PageMotion=false 2025->2026", "2026", "10,093")
	assertInstant("PageMotion=false 2026->2025", "2025", "12,345")
}

func TestReplayColdLoadSingleDirectionalSwitchAndNoUnrelatedRemount(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	year2025Gate := make(chan struct{})
	var close2025 sync.Once
	release2025 := func() { close2025.Do(func() { close(year2025Gate) }) }
	t.Cleanup(release2025)

	a, tt, until := replayNavRichFixture(t, map[string]http.HandlerFunc{
		"GET /api/v1/replay/periods/year-2025": func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-year2025Gate:
			case <-r.Context().Done():
				return
			}
			testkit.Reply(w, http.StatusOK, client.ReplayPeriod{
				AccountID: "a", ID: "year-2025", Period: "year", Year: 2025,
				ListenTimeInMinutes: 12345, UniqueSongCount: 80,
			})
		},
	})

	var mu sync.Mutex
	heroMounts := 0
	shareMounts := 0
	monthMounts := 0
	var skelEl ui.Element
	replayLayoutProbes.Store(a, func(key string, el ui.Element) {
		mu.Lock()
		switch key {
		case "replay-hero":
			heroMounts++
		case "replay-hero-skeleton":
			skelEl = el
		case "replay-share-btn":
			shareMounts++
		case "replay-month-scroll":
			monthMounts++
		}
		mu.Unlock()
	})
	t.Cleanup(func() { replayLayoutProbes.Delete(a) })

	// 1) Unrelated Highlights, Share, and background UI bumps must NOT remount the dashboard or reset scroll.
	st := a.scrollState("replay")
	st.ScrollTo(0, 185)
	tt.Advance(time.Second)
	savedY := st.Y()
	if savedY < 100 {
		t.Fatalf("expected scrolled dashboard, got y=%v", savedY)
	}
	mu.Lock()
	mountsBefore := heroMounts
	mu.Unlock()

	a.openReplayHighlights("year-2026", false)
	until(func() bool { return a.replay.highlightsOpen && a.Store.Replay.Abridged[2026].Loaded })
	tt.Advance(200 * time.Millisecond)
	a.closeReplayHighlights(false)
	tt.Advance(200 * time.Millisecond)

	a.openReplayShare("year-2026", "year")
	until(func() bool { return a.replay.shareURL != "" })
	tt.Frame()
	a.closeReplayShare()
	tt.Frame()

	a.bumpReplayUI()
	tt.Frame()

	mu.Lock()
	mountsAfterUnrelated := heroMounts
	mu.Unlock()
	if mountsAfterUnrelated != mountsBefore {
		t.Fatalf("unrelated Highlights/Share/UI updates remounted dashboard hero: %d -> %d", mountsBefore, mountsAfterUnrelated)
	}
	if st.Y() != savedY {
		t.Fatalf("Highlights/Share disturbed dashboard scrollY: %v -> %v", savedY, st.Y())
	}

	// 2) Cold load 2026 -> 2025: directional slide runs ONCE (to skeleton), NOT a second time when data arrives,
	// and both the header Share button and the Full Year + Jan..Dec strip stay mounted without flickering.
	st.ScrollTo(0, 0)
	tt.Advance(200 * time.Millisecond)
	mu.Lock()
	shareMountsBefore := shareMounts
	monthMountsBefore := monthMounts
	mu.Unlock()
	if !tt.HasText(locales.ReplayShare()) {
		t.Fatal("missing Share button before cold year switch")
	}
	selectReplayPeriodDropdown(t, tt, "2025")
	if active, _, offsetX := a.replay.dashSlide.Eval(a.PageMotion); !active || offsetX <= 0.5 {
		t.Fatalf("cold switch 2026->2025 should start rightward slide onto skeleton, got active=%v offsetX=%.2f", active, offsetX)
	}
	for range 24 {
		tt.Frame()
		if !tt.HasText(locales.ReplayShare()) {
			t.Fatal("Share button disappeared while year-2025 was loading")
		}
	}
	mu.Lock()
	hasSkel := skelEl.Valid()
	mu.Unlock()
	if !hasSkel {
		t.Fatal("expected skeleton to be mounted while year-2025 is still loading")
	}
	if active, _, _ := a.replay.dashSlide.Eval(a.PageMotion); active {
		t.Fatal("initial directional slide onto skeleton did not finish before data arrived")
	}

	// Now release real year-2025 data: must appear with ZERO second directional slide.
	release2025()
	var dataXs []float32
	until(func() bool {
		if r, ok := tt.Find("12,345"); ok {
			dataXs = append(dataXs, r.X)
			return true
		}
		return false
	})
	for range 12 {
		tt.Frame()
		if !tt.HasText(locales.ReplayShare()) {
			t.Fatal("Share button disappeared after year-2025 finished loading")
		}
		if r, ok := tt.Find("12,345"); ok {
			dataXs = append(dataXs, r.X)
		}
	}
	mu.Lock()
	shareMountsAfter := shareMounts
	monthMountsAfter := monthMounts
	mu.Unlock()
	if shareMountsAfter != shareMountsBefore {
		t.Fatalf("Share button remounted during cold year switch 2026->2025: %d -> %d", shareMountsBefore, shareMountsAfter)
	}
	if monthMountsAfter != monthMountsBefore {
		t.Fatalf("month strip remounted during cold year switch 2026->2025: %d -> %d", monthMountsBefore, monthMountsAfter)
	}
	if len(dataXs) < 3 {
		t.Fatalf("year-2025 data did not stay visible: %v", dataXs)
	}
	endX := dataXs[len(dataXs)-1]
	for i, x := range dataXs {
		if math.Abs(float64(x-endX)) > 0.1 {
			t.Fatalf("skeleton -> real data ran a second horizontal slide on frame %d: x=%v", i, dataXs)
		}
	}
}

func TestReplayScrollRestorationAcrossPageBackBrowserHistoryMilestonesAndNoCrossPeriodLeak(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	a, tt, until := replayNavRichFixture(t, nil)
	st := a.scrollState("replay")
	st.ScrollTo(0, 185)
	tt.Advance(time.Second)
	savedY := st.Y()
	if savedY < 100 {
		t.Fatalf("expected scrolled dashboard, got y=%v", savedY)
	}

	// 1) Page Back from Milestones restores saved dashboard scroll position.
	a.openReplayMilestones("year-2026")
	until(func() bool { return a.replay.section == "milestones" && a.Store.Replay.Milestones[2026].Loaded })
	tt.Advance(200 * time.Millisecond)
	if st.Y() != 0 {
		t.Fatalf("milestones drill-in did not start at top: y=%v", st.Y())
	}
	a.closeReplaySubView()
	tt.Advance(200 * time.Millisecond)
	if a.replay.section != "" || st.Y() != savedY {
		t.Fatalf("page back from milestones lost scroll: section=%q y=%v want %v", a.replay.section, st.Y(), savedY)
	}

	// 2) Browser history path: Dashboard -> See All -> Browser Back -> Dashboard restores saved scroll.
	a.ApplyRoute(Route{Kind: RouteReplay, ID: "year-2026", Section: "view:top-songs"}, true)
	until(func() bool { return tt.HasText("Detail Song 1") })
	tt.Advance(200 * time.Millisecond)
	if st.Y() != 0 {
		t.Fatalf("route See All did not start at top: y=%v", st.Y())
	}
	a.ApplyRoute(Route{Kind: RouteReplay, ID: "year-2026"}, true)
	tt.Advance(200 * time.Millisecond)
	if a.replay.section != "" || st.Y() != savedY {
		t.Fatalf("browser back from See All lost scroll: section=%q y=%v want %v", a.replay.section, st.Y(), savedY)
	}

	// 3) Browser history path: Dashboard -> Milestones -> Browser Back -> Dashboard restores saved scroll.
	a.ApplyRoute(Route{Kind: RouteReplay, ID: "year-2026", Section: "milestones"}, true)
	tt.Advance(200 * time.Millisecond)
	if st.Y() != 0 {
		t.Fatalf("route milestones did not start at top: y=%v", st.Y())
	}
	a.ApplyRoute(Route{Kind: RouteReplay, ID: "year-2026"}, true)
	tt.Advance(200 * time.Millisecond)
	if a.replay.section != "" || st.Y() != savedY {
		t.Fatalf("browser back from milestones lost scroll: section=%q y=%v want %v", a.replay.section, st.Y(), savedY)
	}

	// 4) Highlights opened & closed via browser history preserves Dashboard scroll.
	a.ApplyRoute(Route{Kind: RouteReplay, ID: "year-2026", Section: "highlights"}, true)
	tt.Advance(200 * time.Millisecond)
	if !a.replay.highlightsOpen {
		t.Fatal("expected highlights overlay open")
	}
	a.ApplyRoute(Route{Kind: RouteReplay, ID: "year-2026"}, true)
	tt.Advance(200 * time.Millisecond)
	if a.replay.highlightsOpen || st.Y() != savedY {
		t.Fatalf("highlights browser back lost dashboard scroll: open=%v y=%v want %v", a.replay.highlightsOpen, st.Y(), savedY)
	}

	// 5) No cross-period position leak: drilling from 2026 then navigating to 2025 starts 2025 at top,
	//    and switching back to 2026 also starts at top.
	a.ApplyRoute(Route{Kind: RouteReplay, ID: "year-2026", Section: "view:top-songs"}, true)
	tt.Advance(200 * time.Millisecond)
	a.ApplyRoute(Route{Kind: RouteReplay, ID: "year-2025"}, true)
	until(func() bool { return tt.HasText("12,345") })
	tt.Advance(200 * time.Millisecond)
	if st.Y() != 0 {
		t.Fatalf("switching period from drill-in leaked previous scroll position: y=%v", st.Y())
	}
	a.selectReplayPeriod("year-2026", true)
	tt.Advance(200 * time.Millisecond)
	if st.Y() != 0 {
		t.Fatalf("switching back to year-2026 should reset to top, got y=%v", st.Y())
	}

	// 6) Account switch resets scroll to top.
	st.ScrollTo(0, 185)
	tt.Advance(time.Second)
	if st.Y() < 100 {
		t.Fatalf("expected scrolled dashboard before account switch, got y=%v", st.Y())
	}
	a.switchReplayAccount("b")
	until(func() bool { return tt.HasText("77,777") })
	tt.Advance(200 * time.Millisecond)
	if st.Y() != 0 {
		t.Fatalf("account switch did not reset scroll to top: y=%v", st.Y())
	}
}

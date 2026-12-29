package ui

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/testkit"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
)

// Use a short detail page so applying the saved offset before laying out
// the dashboard would clamp it to zero.
func replayNavigationFixture(t *testing.T) (*App, *ui.Tester, func(func() bool)) {
	t.Helper()
	view := client.ReplayView{Name: "top-songs", Count: 15}
	for i := 1; i <= 10; i++ {
		id := fmt.Sprint(i)
		view.Items = append(view.Items, client.ReplayEntry{Rank: i, PlayCount: 100 - i, Item: client.ReplayMediaRef{ID: id, Name: "Song " + id, Type: "songs"}})
	}
	reply := func(v any) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { testkit.Reply(w, http.StatusOK, v) }
	}
	routes := map[string]http.HandlerFunc{
		"GET /api/v1/accounts":                                 reply(client.AccountList{Accounts: []client.Account{{ID: "a", Region: "cn", Default: true, Enabled: true, State: client.AccountActive}}}),
		"GET /api/v1/replay/index":                             reply(client.ReplayIndex{AccountID: "a", DefaultPeriodID: "year-2026", Years: []int{2026, 2025}}),
		"GET /api/v1/replay/periods/year-2026/views/top-songs": reply(client.ReplayViewPage{PeriodID: "year-2026", ReplayView: client.ReplayView{Name: "top-songs", Count: 1, Items: []client.ReplayEntry{{Rank: 1, Item: client.ReplayMediaRef{Type: "songs", ID: "11", Name: "Detail song"}}}}}),
	}
	for year, minutes := range map[int]int{2026: 10093, 2025: 12345} {
		id := fmt.Sprintf("year-%d", year)
		routes["GET /api/v1/replay/periods/"+id] = reply(client.ReplayPeriod{AccountID: "a", ID: id, Year: year, Period: "year", ListenTimeInMinutes: minutes, TopSongs: &view})
		routes[fmt.Sprintf("GET /api/v1/replay/years/%d/months", year)] = reply(client.ReplayMonthIndex{Year: year, Months: []client.ReplayMonthSummary{{Month: 1, Year: year, ID: fmt.Sprintf("month-%d-1", year)}}})
	}
	a, run := demoOver(t, routes)
	a.Art = nil
	a.PageMotion = true
	tt := ui.NewTester(a.View, 1280, 720)
	t.Cleanup(tt.Close)
	until := func(cond func() bool) { t.Helper(); run(func() bool { tt.Frame(); return cond() }) }
	until(a.Store.ReplayAvailable)
	a.Go(ScreenReplay)
	until(func() bool { return tt.HasText("10,093") && tt.HasText("Song 1") && a.Store.Replay.Months[2026].Loaded })
	tt.Advance(time.Second)
	return a, tt, until
}

func TestReplayReturnsToShelf(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, tt, until := replayNavigationFixture(t)
	st := a.scrollState("replay")
	st.ScrollTo(0, 185)
	tt.Advance(time.Second)
	y := st.Y()
	before, ok := tt.Find(locales.ReplaySeeAll())
	if !ok || y < 100 || before.Y < 50 || before.Y > 660 {
		t.Fatalf("expected a scrolled, visible shelf header: y=%v header=%v", y, before)
	}
	if err := tt.Click(locales.ReplaySeeAll()); err != nil {
		t.Fatal(err)
	}
	until(func() bool { return tt.HasText("Detail song") })
	tt.Advance(time.Second)
	if a.replay.section != "view:top-songs" || st.Y() != 0 {
		t.Fatalf("drill-in did not start at the top: %q y=%v", a.replay.section, st.Y())
	}
	a.closeReplaySubView()
	tt.Advance(time.Second)
	after, ok := tt.Find(locales.ReplaySeeAll())
	if !ok || a.replay.section != "" || st.Y() != y || after.Y != before.Y {
		t.Fatalf("return lost the reading position: y=%v -> %v, header=%v -> %v", y, st.Y(), before, after)
	}
}

func TestReplayCachedPeriodFollowsTabDirection(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, tt, until := replayNavigationFixture(t)
	a.selectReplayPeriod("year-2025", true)
	until(func() bool { return tt.HasText("12,345") && a.Store.Replay.Months[2025].Loaded })
	tt.Advance(time.Second)
	for _, tc := range []struct {
		year, value string
		dir         float32
	}{{"2026", "10,093", -1}, {"2025", "12,345", 1}} {
		if err := tt.Click(tc.year); err != nil {
			t.Fatal(err)
		}
		var positions []float32
		for range 32 {
			tt.Frame()
			if r, ok := tt.Find(tc.value); ok {
				positions = append(positions, r.X)
			}
		}
		if len(positions) < 3 || a.activeReplayPeriodID() != "year-"+tc.year {
			t.Fatalf("period %s never appeared: %v", tc.year, positions)
		}
		end := positions[len(positions)-1]
		moved := 0
		for _, x := range positions {
			if (x-end)*tc.dir > 0.5 {
				moved++
			}
		}
		if moved < 2 {
			t.Errorf("year %s should come from the selected side, x=%v", tc.year, positions)
		}
	}
}

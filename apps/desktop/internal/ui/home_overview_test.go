package ui

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
)

// overviewApp is home on the demo's answer to "a", in the overview.
func overviewApp(t *testing.T) (*App, *ui.Tester, func(until func() bool)) {
	t.Helper()
	a, run := demoApp(t)
	a.Screen, a.PageMotion = ScreenHome, false
	tt := stillTester(a.View, 1280, 800)
	a.Store.SetOmniText("a")
	tt.Frame()
	run(func() bool { tt.Frame(); return a.Store.Search.Status == store.SearchReady })
	tt.Frame()
	return a, tt, run
}

// The overview keeps each group to its row: the songs a tab reads further
// stay in the tab, and the overview shows the cards it showed before.
func TestTheOverviewKeepsEachGroupToItsRows(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, tt, run := overviewApp(t)
	q := &a.Store.Search
	shown := len(q.ShownHits())
	// The demo's names repeat across groups and the queue.
	before := map[string]bool{}
	for _, x := range tt.Texts() {
		before[x] = true
	}
	a.focusGroup("songs")
	tt.Frame()
	first := len(q.Result.Songs.Items)
	run(func() bool { tt.Frame(); return len(q.Result.Songs.Items) > first })
	a.focusGroup("")
	tt.Frame()
	songs := q.Result.Songs.Items
	// Two rows of song cards at most: the page is 1280 wide, so a row holds
	// two or three.
	for _, h := range songs[6:] {
		if !before[h.Name] && tt.HasText(h.Name) {
			t.Errorf("the overview shows %q, read by the Songs tab, of %d songs", h.Name, len(songs))
		}
	}
	if n := len(q.ShownHits()); n != shown {
		t.Errorf("the keys walk %d hits of the overview, %d before the Songs tab read more", n, shown)
	}
}

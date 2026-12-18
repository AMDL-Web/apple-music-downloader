package ui

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/domain"
)

// The first account list can change the search owner and restart the
// query. Wait for that owner's first page before testing pagination.
func demoSearchReady(a *App) bool {
	return a.Store.Server.Accounts != nil && a.Store.Search.Status == store.SearchReady
}

// overviewApp is home on the demo's answer to "a", in the overview.
func overviewApp(t *testing.T) (*App, *ui.Tester, func(until func() bool)) {
	t.Helper()
	a, run := demoApp(t)
	a.Screen, a.PageMotion = ScreenHome, false
	tt := stillTester(a.View, 1280, 800)
	a.Store.SetOmniText("a")
	tt.Frame()
	run(func() bool { tt.Frame(); return demoSearchReady(a) })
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

// A retained song card must read its live SearchHit when search results refresh
// in place (e.g. after applySongs updates Resource.SongState to AudioDone),
// flipping its download button to the library checkmark without remounting Home.
func TestSongCardUpdatesMarkInPlaceWhenSearchSongsRefresh(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, tt, _ := overviewApp(t)
	q := &a.Store.Search
	if q.Result == nil || q.Result.Songs == nil || len(q.Result.Songs.Items) == 0 {
		t.Fatal("expected song search hits")
	}
	idx := -1
	for i, h := range q.Result.Songs.Items {
		if m, _ := a.Store.HitMark(h); m == store.MarkNone {
			idx = i
			break
		}
	}
	if idx < 0 {
		// Demo fixtures may pre-mark all songs for "a"; clear the first song's
		// record mark and remount Home once so songCard mounts in MarkNone.
		idx = 0
		initSongs := *q.Result.Songs
		initSongs.Items = append([]client.SearchHit(nil), q.Result.Songs.Items...)
		initSongs.Items[0].Resource = nil
		initRes := *q.Result
		initRes.Songs = &initSongs
		q.Result = &initRes
		a.Screen = ScreenQueue
		a.Sync()
		tt.Frame()
		a.Screen = ScreenHome
		a.Sync()
		tt.Frame()
	}
	h := q.Result.Songs.Items[idx]
	dlLabel := a.tileActionLabel(tileLabelDownload, h.Name)
	doneLabel := locales.TileInLibraryOpenLabel()
	if _, ok := tt.Find(dlLabel); !ok {
		t.Fatalf("expected download button %q before refresh", dlLabel)
	}

	// Simulate store.applySongs replacing Result.Songs with an updated hit whose
	// Resource.SongState is now AudioDone, while staying on ScreenHome.
	nextSongs := *q.Result.Songs
	nextSongs.Items = append([]client.SearchHit(nil), q.Result.Songs.Items...)
	updated := nextSongs.Items[idx]
	updated.Resource = &domain.ResourceMark{
		Kind:      domain.ResourceAlbum,
		ID:        "alb-done",
		SongState: domain.AudioDone,
	}
	nextSongs.Items[idx] = updated
	nextRes := *q.Result
	nextRes.Songs = &nextSongs
	q.Result = &nextRes
	a.Sync()
	tt.Frame()

	if _, ok := tt.Find(dlLabel); ok {
		t.Fatalf("song card action button stayed on %q after song completed in place", dlLabel)
	}
	if _, ok := tt.Find(doneLabel); !ok {
		t.Fatalf("expected song card action button to flip to %q in place", doneLabel)
	}
}

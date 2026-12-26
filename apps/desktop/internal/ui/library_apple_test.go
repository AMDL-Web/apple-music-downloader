package ui

import (
	"encoding/json"
	"fmt"
	"image"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/testkit"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/domain"
)

// appleAlbums answers GET /apple-library/albums from albums a page at a
// time, as the API does.
func appleAlbums(albums []domain.AppleLibraryItem) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		off, _ := strconv.Atoi(q.Get("offset"))
		limit, _ := strconv.Atoi(q.Get("limit"))
		// The API's most per page.
		limit = min(max(limit, 1), 200)
		off = min(off, len(albums))
		testkit.Reply(w, http.StatusOK, client.AppleLibraryPage{Kind: "albums", Items: albums[off:min(off+limit, len(albums))], Total: len(albums), Offset: off})
	}
}

// bulkApp is demoApp with an Apple library of n albums, "Album 0000" on,
// shown in a w×800 window on the Apple tab.
func bulkApp(t *testing.T, n, w int) (*App, *ui.Tester, func(until func() bool)) {
	t.Helper()
	var albums []domain.AppleLibraryItem
	for i := range n {
		id := strconv.Itoa(9100000 + i)
		albums = append(albums, domain.AppleLibraryItem{ID: "l." + id, CatalogID: id, URL: "https://music.apple.com/us/album/x/" + id,
			Name: fmt.Sprintf("Album %04d", i), ArtistName: fmt.Sprintf("Artist %d", i%37)})
		if i%7 == 1 {
			albums[i].Name += " (Deluxe Edition) [Remastered] and Other Songs From the Long Night"
		}
	}
	a, run := demoOver(t, map[string]http.HandlerFunc{"GET /api/v1/apple-library/albums": appleAlbums(albums)})
	s := a.Store
	run(func() bool { return s.Loaded })
	a.Go(ScreenLibrary)
	tt := stillTester(a.View, float32(w), 800)
	run(func() bool { return s.Library.AppleStatus == store.SearchReady })
	tt.Frame()
	return a, tt, run
}

// pointAt rests the pointer on the element showing text and lets what
// shows under the pointer ease in.
func pointAt(t *testing.T, tt *ui.Tester, text string) {
	t.Helper()
	r, ok := tt.Find(text)
	if !ok {
		t.Fatalf("no element shows %q in %q", text, tt.Texts())
	}
	tt.MoveTo(ui.Point{X: r.X + r.W/2, Y: r.Y + r.H/2})
	tt.Advance(300 * time.Millisecond)
	tt.Frame()
}

// builtAlbums counts the album tiles the frame built.
func builtAlbums(tt *ui.Tester) int {
	seen := map[string]bool{}
	for _, x := range tt.Texts() {
		if strings.HasPrefix(x, "Album ") {
			seen[x] = true
		}
	}
	return len(seen)
}

// A library of two thousand albums reads in whole, page by page, and the
// grid builds only the rows in view, down to the last album.
func TestTheAppleGridBuildsOnlyTheRowsInView(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, tt, _ := bulkApp(t, 2000, 1280)
	if n := len(a.Store.Library.Apple.Items); n != 2000 {
		t.Fatalf("read %d of 2000 albums", n)
	}
	tt.Frame()
	if n := builtAlbums(tt); n < 10 || n > 60 {
		t.Errorf("the grid built %d tiles at the top", n)
	}
	scrollKey := "apple-" + appleListKey(a.Store.Library.AppleAccount, "albums")
	st := a.scrolls[scrollKey]
	if st == nil || st.MaxY() <= 0 {
		t.Fatalf("missing or non-scrollable apple grid state %q: %+v", scrollKey, st)
	}
	for _, pos := range []struct {
		name string
		y    float32
	}{
		{"mid", st.MaxY() / 2},
		{"bottom", st.MaxY()},
	} {
		st.ScrollTo(0, pos.y)
		tt.Frame()
		if n := builtAlbums(tt); n < 10 || n > 60 {
			t.Fatalf("scrolled to %s (y=%.0f), the grid built %d tiles", pos.name, pos.y, n)
		}
	}
	if _, ok := tt.Find("Album 1999"); !ok {
		t.Fatalf("scrolled to the end, no last album: %q", tt.Texts())
	}
}

func appleItem(s *store.Store, name string) domain.AppleLibraryItem {
	for _, it := range s.Library.Apple.Items {
		if it.Name == name {
			return it
		}
	}
	return domain.AppleLibraryItem{}
}

// A library-only playlist's cover opens its page, as any playlist of the
// Library does, with its songs as the library copy has them: each with a
// download of its own, and no download of the whole playlist, which the
// catalog does not have.
func TestALibraryOnlyPlaylistOpensItsPageWithItsSongs(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, run := demoApp(t)
	s := a.Store
	run(func() bool { return s.Loaded })
	a.Go(ScreenLibrary)
	a.AppleKind("playlists")
	tt := stillTester(a.View, 1280, 800)
	run(func() bool { return s.Library.AppleStatus == store.SearchReady })
	tt.Frame()
	if err := tt.Click("Favourite Songs"); err != nil {
		t.Fatalf("%v in %q", err, tt.Texts())
	}
	p := &s.Search.Album
	run(func() bool { tt.Frame(); return p.Status == store.SearchReady })
	tt.Frame()
	if a.Screen != ScreenAlbum || p.From.Playlist != "p.favourites" {
		t.Fatalf("screen %v, page from %+v", a.Screen, p.From)
	}
	// The demo's library playlist holds the first four songs of Glass
	// Weather.
	for _, name := range []string{"Glass Weather", "Paper Satellites", "Slow Lightning", "Northbound"} {
		if !tt.HasText(name) {
			t.Errorf("no %q on the page: %q", name, tt.Texts())
		}
	}
	if _, ok := tt.Find("Download Favourite Songs"); ok {
		t.Error("the page offers to download the whole of a playlist only the library has")
	}
	// A song's download shows while its row is pointed at.
	row, _ := tt.Find("Paper Satellites")
	tt.MoveTo(ui.Point{X: row.X + row.W/2, Y: row.Y + row.H/2})
	tt.Advance(300 * time.Millisecond)
	tt.Frame()
	if _, ok := tt.Find("Download Paper Satellites"); !ok {
		t.Errorf("no download of a song of it: %q", tt.Texts())
	}
}

// A tile whose add was taken shows "in the queue" and, as a search tile's
// mark of a download under way does, opens the album's page when clicked.
func TestAnAppleTileInTheQueueOpensItsAlbum(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, run := demoApp(t)
	s := a.Store
	run(func() bool { return s.Loaded })
	a.Go(ScreenLibrary)
	tt := stillTester(a.View, 1280, 800)
	run(func() bool { return s.Library.AppleStatus == store.SearchReady })
	it := appleItem(s, "Salt & Static")
	if s.Library.Kept[it.CatalogID] {
		t.Fatal("Salt & Static is already kept")
	}
	s.Library.Added[it.URL] = domain.SubmitAccepted
	tt.Frame()
	r, ok := tt.Find("Salt & Static is in the queue")
	if !ok {
		t.Fatalf("no queued mark on the tile: %q", tt.Texts())
	}
	tt.ClickAt(ui.Point{X: r.X + r.W/2, Y: r.Y + r.H/2})
	tt.Advance(500 * time.Millisecond)
	if it.CatalogID == "" || a.Screen != ScreenAlbum || s.Search.Album.ID != it.CatalogID {
		t.Errorf("queued tile opened screen %v album %q, want album %q", a.Screen, s.Search.Album.ID, it.CatalogID)
	}
}

// An album whose record wants only the one track added by hand (1 of 6
// done, the record complete) reads on the Library tile as it does on the
// album's page and in the search: not fully downloaded, and one click adds
// the rest. Only the record decides; nothing reads the disk.
func TestAnAppleTileOfAPartRecordOffersTheRest(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, run := demoApp(t)
	s := a.Store
	run(func() bool { return s.Loaded })
	a.Go(ScreenLibrary)
	tt := stillTester(a.View, 1280, 800)
	run(func() bool { return s.Library.AppleStatus == store.SearchReady })
	it := appleItem(s, "Salt & Static")
	for i := range s.Library.Apple.Items {
		if s.Library.Apple.Items[i].ID == it.ID {
			s.Library.Apple.Items[i].TrackCount = 6
		}
	}
	s.Library.Kept[it.CatalogID] = true
	s.Library.Marks[domain.ResourceRef{Kind: domain.ResourceAlbum, ID: it.CatalogID}] = &domain.ResourceMark{Kind: domain.ResourceAlbum, ID: it.CatalogID,
		State: domain.RecordComplete, TracksDone: 1, TracksWanted: 1}
	a.Sync()
	tt.Frame()
	if _, ok := tt.Find("In Library: open it"); ok {
		t.Fatal("a part record shows the plain check")
	}
	r, ok := tt.Find("Salt & Static: 1 of 6 tracks downloaded, download the rest")
	if !ok {
		t.Fatalf("no partial mark on the tile: %q", tt.Texts())
	}
	tt.ClickAt(ui.Point{X: r.X + r.W/2, Y: r.Y + r.H/2})
	tt.Frame()
	if _, on := s.Search.Starting[store.HitKey(client.SearchHit{Type: "album", ID: it.CatalogID})]; !on {
		t.Error("the click started no download of the album")
	}
	if a.asking != nil {
		t.Errorf("a record that wants only some tracks asked about the library: %+v", a.asking)
	}
}

// A downloaded album's tile marks it as the search does: a click offers to
// download it again.
func TestAnAppleTileOfADownloadedRecordOffersItAgain(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, run := demoApp(t)
	s := a.Store
	run(func() bool { return s.Loaded })
	a.Go(ScreenLibrary)
	tt := stillTester(a.View, 1280, 800)
	run(func() bool { return s.Library.AppleStatus == store.SearchReady })
	it := appleItem(s, "Salt & Static")
	s.Library.Kept[it.CatalogID] = true
	s.Library.Marks[domain.ResourceRef{Kind: domain.ResourceAlbum, ID: it.CatalogID}] = &domain.ResourceMark{Kind: domain.ResourceAlbum, ID: it.CatalogID,
		State: domain.RecordComplete, TracksDone: 6, TracksWanted: 6, WantedAll: true}
	a.Sync()
	tt.Frame()
	r, ok := tt.Find("Salt & Static is in your library: download again")
	if !ok {
		t.Fatalf("no downloaded mark on the tile: %q", tt.Texts())
	}
	tt.ClickAt(ui.Point{X: r.X + r.W/2, Y: r.Y + r.H/2})
	tt.Frame()
	if a.asking == nil || !a.asking.open {
		t.Errorf("a click on a downloaded album's mark asked nothing")
	}
}

// The Library is the Apple library: it marks the albums amdl keeps and adds
// the others, from the corner of a cover pointed at.
func TestTheLibraryAddsFromTheAppleLibrary(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, run := demoApp(t)
	s := a.Store
	run(func() bool { return s.Loaded })
	a.Go(ScreenLibrary)
	tt := stillTester(a.View, 1280, 800)
	run(func() bool { return s.Library.AppleStatus == store.SearchReady })
	tt.Frame()
	// A kept album is marked as the search marks it: by its record.
	if !tt.HasText("Orchard Lights is in your library: download again") || !tt.HasText("Glass Weather is in the queue") {
		t.Errorf("no album marked: %q", tt.Texts())
	}
	if _, ok := tt.Find("Download Salt & Static"); ok {
		t.Errorf("a tile not pointed at shows its Download action")
	}
	pointAt(t, tt, "Salt & Static")
	if err := tt.Click("Download Salt & Static"); err != nil {
		t.Fatalf("%v in %q", err, tt.Texts())
	}
	run(func() bool { return s.Library.Kept["920004"] })
	tt.Frame()
	if _, ok := tt.Find("Download Salt & Static"); ok {
		t.Errorf("the downloaded album still offers Download: %q", tt.Texts())
	}
}

// An album opened from the Library has its catalog link, so its page offers
// the download as a search result's does: Download while the record has
// nothing, the rest while it holds part, Download again once it is whole.
func TestAnAppleAlbumOpenedFromTheLibraryOffersItsDownload(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	for _, c := range []struct {
		name string
		done int
		want string
	}{
		{"none", 0, "Download Salt & Static"},
		{"partial", 1, "Download the rest of Salt & Static"},
		{"done", 9, "Download Salt & Static again"},
	} {
		t.Run(c.name, func(t *testing.T) {
			a, run := demoApp(t)
			s := a.Store
			run(func() bool { return s.Loaded })
			a.Go(ScreenLibrary)
			tt := ui.NewTester(a.View, 1280, 800)
			tt.SetPreferences(ui.Preferences{ReduceMotion: true})
			tt.Frame()
			run(func() bool { return s.Library.AppleStatus == store.SearchReady })
			it := appleItem(s, "Salt & Static")
			if it.URL == "" || s.AlbumJob(domain.ResourceAlbum, it.CatalogID) != "" {
				t.Fatalf("Salt & Static needs a catalog link and no job: %+v", it)
			}
			for i := range s.Library.Apple.Items {
				if s.Library.Apple.Items[i].ID == it.ID {
					s.Library.Apple.Items[i].TrackCount = 9
				}
			}
			it = appleItem(s, "Salt & Static")
			if c.done > 0 {
				s.Library.Kept[it.CatalogID] = true
				s.Library.Marks[domain.ResourceRef{Kind: domain.ResourceAlbum, ID: it.CatalogID}] = &domain.ResourceMark{Kind: domain.ResourceAlbum,
					ID: it.CatalogID, State: domain.RecordComplete, TracksDone: c.done, TracksWanted: c.done, WantedAll: c.done == 9}
			}
			a.openAppleAlbum(it)
			tt.Advance(time.Second)
			tt.Frame()
			if _, ok := tt.Find(c.want); !ok {
				t.Errorf("no %q on the page of an album opened from the Library: %q", c.want, tt.Texts())
			}
		})
	}
}

// Switching Library tabs while a zero-match filter is active clears the filter
// so the new tab shows its items immediately without a stale "No matches" state.
func TestLibraryTabSwitchClearsZeroMatchFilter(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, run := demoApp(t)
	s := a.Store
	run(func() bool { return s.Loaded })
	a.Go(ScreenLibrary)
	tt := stillTester(a.View, 1280, 800)
	run(func() bool { return s.Library.AppleStatus == store.SearchReady && s.Library.AppleKind == "albums" })
	tt.Frame()

	a.lib.filter = "no-such-item-anywhere"
	a.Sync()
	tt.Frame()
	if !tt.HasText("No matches for “no-such-item-anywhere”") {
		t.Fatalf("expected nomatch message before switching tabs: %q", tt.Texts())
	}
	if err := tt.Click("Playlists"); err != nil {
		t.Fatal(err)
	}
	run(func() bool { return s.Library.AppleStatus == store.SearchReady && s.Library.AppleKind == "playlists" })
	tt.Frame()
	if a.lib.filter != "" || tt.HasText("No matches") || !tt.HasText("Favourite Songs") {
		t.Fatalf("switching tabs with active zero-match filter left filter=%q texts=%q", a.lib.filter, tt.Texts())
	}
}

// Each Apple Music account keeps its own Library scroll position per kind.
func TestLibraryScrollStateIsScopedPerAccount(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	makeItems := func(prefix string, n int) []domain.AppleLibraryItem {
		out := make([]domain.AppleLibraryItem, n)
		for i := range n {
			id := strconv.Itoa(9200000 + i)
			out[i] = domain.AppleLibraryItem{
				ID:         prefix + "." + id,
				CatalogID:  id,
				Name:       fmt.Sprintf("%s %03d", prefix, i),
				ArtistName: "Artist",
			}
		}
		return out
	}
	cnPlaylists := makeItems("CN Playlist", 40)
	jpPlaylists := makeItems("JP Playlist", 40)
	a, run := demoOver(t, map[string]http.HandlerFunc{
		"GET /api/v1/apple-library/status": func(w http.ResponseWriter, r *http.Request) {
			testkit.Reply(w, http.StatusOK, client.AppleLibraryStatus{Accounts: []client.AppleLibraryAccountStatus{
				{AccountID: "cn", Name: "cn@example.com", Region: "cn", Default: true, Enabled: true, Available: true},
				{AccountID: "jp", Name: "jp@example.com", Region: "jp", Enabled: true, Available: true},
			}})
		},
		"GET /api/v1/apple-library/playlists": func(w http.ResponseWriter, r *http.Request) {
			items := cnPlaylists
			if r.URL.Query().Get("account") == "jp" {
				items = jpPlaylists
			}
			testkit.Reply(w, http.StatusOK, client.AppleLibraryPage{Kind: "playlists", Items: items, Total: len(items)})
		},
	})
	s := a.Store
	run(func() bool { return s.Loaded })
	a.Go(ScreenLibrary)
	a.AppleKind("playlists")
	tt := stillTester(a.View, 1280, 800)
	run(func() bool { return s.Library.AppleStatus == store.SearchReady && s.Library.AppleAccount == "cn" })
	tt.Frame()

	tt.Scroll(ui.Point{X: 700, Y: 500}, 0, 120)
	tt.Frame()
	anchor, ok := tt.Find("CN Playlist 005")
	if !ok {
		t.Fatal("missing CN playlist anchor after scrolling")
	}
	cnKey := "apple-" + appleListKey("cn", "playlists")
	jpKey := "apple-" + appleListKey("jp", "playlists")
	if got := a.scrolls[cnKey].Y(); abs32(got-120) > 1 {
		t.Fatalf("expected CN playlists scrolled to ~120, got %.1f", got)
	}

	if err := tt.Click("Japan"); err != nil {
		t.Fatal(err)
	}
	run(func() bool { return s.Library.AppleStatus == store.SearchReady && s.Library.AppleAccount == "jp" })
	tt.Frame()
	if got := a.scrolls[jpKey].Y(); got != 0 {
		t.Errorf("JP playlists inherited CN scroll offset: got %.1f, want 0", got)
	}
	if !tt.HasText("JP Playlist 000") {
		t.Errorf("JP playlists top item missing: %q", tt.Texts())
	}

	if err := tt.Click("China"); err != nil {
		t.Fatal(err)
	}
	if s.Library.AppleAccount != "cn" {
		t.Fatalf("did not switch back to CN, got %q", s.Library.AppleAccount)
	}
	run(func() bool { return s.Library.AppleStatus == store.SearchReady })
	tt.Frame()
	if restored, ok := tt.Find("CN Playlist 005"); !ok || abs32(restored.Y-anchor.Y) > 1 || tt.HasText("JP Playlist 000") {
		t.Fatalf("restored CN playlist at %+v, want %+v", restored, anchor)
	}
	if got := a.scrolls[cnKey].Y(); abs32(got-120) > 1 {
		t.Errorf("CN playlists lost its scroll offset after switching back: got %.1f, want 120", got)
	}
}

// Regression test for #304: unrelated a.Sync() ticks (artwork loads, SSE
// progress, account polls) must not mark the virtualized Apple Library grid
// stale or clear its measured row heights, which previously caused scrollBy
// to teleport downward by many rows on both downward and upward scroll events.
func TestAppleGridScrollStaysAnchoredAcrossUnrelatedSync(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, tt, _ := bulkApp(t, 200, 1280)
	scrollKey := "apple-" + appleListKey(a.Store.Library.AppleAccount, "albums")
	st := a.scrolls[scrollKey]
	if st == nil || st.MaxY() <= 0 {
		t.Fatalf("missing or non-scrollable apple grid state %q", scrollKey)
	}

	// Scroll down into the middle of a row so v.off >> mygo's 26 DIP default
	// fallback height.
	for range 10 {
		tt.Scroll(ui.Point{X: 700, Y: 450}, 0, 150)
		tt.Frame()
	}

	// Pick an album currently visible inside the viewport to track exact motion.
	var anchorName string
	var before ui.Rect
	for i := range 200 {
		name := fmt.Sprintf("Album %04d", i)
		if r, ok := tt.Find(name); ok && r.Y > 220 && r.Y < 500 {
			anchorName, before = name, r
			break
		}
	}
	if anchorName == "" {
		t.Fatalf("no visible anchor album found in viewport: texts=%q", tt.Texts())
	}
	y0, maxY0 := st.Y(), st.MaxY()

	// 1. Unrelated Sync at rest (without scrolling) must not clear the measured
	// row-height cache or drift st.Y()/st.MaxY().
	a.Sync()
	tt.Frame()
	if abs32(st.Y()-y0) > 0.5 || abs32(st.MaxY()-maxY0) > 0.5 {
		t.Fatalf("unrelated Sync at rest drifted scroll metrics: Y %.1f->%.1f MaxY %.1f->%.1f", y0, st.Y(), maxY0, st.MaxY())
	}

	// 2. Unrelated Sync followed immediately by a +10 DIP downward scroll
	// before layout runs: anchor must move up by exactly 10 DIPs (not jump rows).
	a.Sync()
	tt.Scroll(ui.Point{X: 700, Y: 450}, 0, 10)
	tt.Frame()
	afterDown, ok := tt.Find(anchorName)
	if !ok {
		t.Fatalf("after Sync+Scroll(+10), %q jumped out of view (st.Y %.1f -> %.1f)", anchorName, y0, st.Y())
	}
	if got := before.Y - afterDown.Y; abs32(got-10) > 1 {
		t.Fatalf("after Sync+Scroll(+10), %q moved %.1f DIPs (want 10.0, st.Y %.1f -> %.1f)", anchorName, got, y0, st.Y())
	}

	// 3. Unrelated Sync followed immediately by a -20 DIP upward scroll before
	// layout runs: anchor must move down by 20 DIPs (previously jumped downward).
	y1 := st.Y()
	a.Sync()
	tt.Scroll(ui.Point{X: 700, Y: 450}, 0, -20)
	tt.Frame()
	afterUp, ok := tt.Find(anchorName)
	if !ok {
		t.Fatalf("after Sync+Scroll(-20), %q jumped out of view (st.Y %.1f -> %.1f)", anchorName, y1, st.Y())
	}
	if got := afterUp.Y - afterDown.Y; abs32(got-20) > 1 {
		t.Fatalf("after Sync+Scroll(-20), %q moved %.1f DIPs (want +20.0, st.Y %.1f -> %.1f)", anchorName, got, y1, st.Y())
	}

	// 4. Real filter updates must still propagate through the memoized list.
	a.lib.filter = "Album 0199"
	a.Sync()
	tt.Frame()
	if !tt.HasText("Album 0199") || tt.HasText(anchorName) {
		t.Errorf("filter update did not refresh memoized grid: texts=%q", tt.Texts())
	}
}

// First-time Library open during an active initial sync shows clear sync
// progress instead of "Nothing here yet", then progressively reveals albums
// with a compact progress banner as pages land, and settles cleanly once done.
func TestLibraryInitialSyncShowsProgressAndStreamsItems(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	var mu sync.Mutex
	syncedCount := 0
	syncing := true
	const totalAlbums = 20

	a, run := demoOver(t, map[string]http.HandlerFunc{
		"GET /api/v1/apple-library/status": func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			n, active := syncedCount, syncing
			mu.Unlock()
			entry := client.AppleLibraryAccountStatus{
				AccountID: "cn", Name: "user@icloud.com", Region: "cn",
				Default: true, Enabled: true, Available: true, State: "idle",
				Counts: map[string]int{"albums": n, "songs": n * 10, "playlists": 0, "artists": 0},
			}
			if active {
				entry.State = "running"
				entry.Current = &client.AppleLibraryProgress{
					ID: "als_init", Mode: "full", Trigger: "schedule", Phase: "lists", Kind: "albums",
					PagesRead: max(1, n/5), Requests: max(2, n/5+1),
					ItemsRead: map[string]int{"albums": n, "songs": n * 10},
					Totals:    map[string]int{"albums": totalAlbums, "songs": totalAlbums * 10},
				}
			} else {
				now := time.Now()
				entry.LastSync = &client.AppleLibraryRun{ID: "als_init", Mode: "full", Trigger: "schedule", FinishedAt: &now, OK: true}
			}
			testkit.Reply(w, http.StatusOK, client.AppleLibraryStatus{Accounts: []client.AppleLibraryAccountStatus{entry}})
		},
		"GET /api/v1/apple-library/albums": func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			n := syncedCount
			mu.Unlock()
			items := make([]domain.AppleLibraryItem, n)
			for i := range n {
				id := strconv.Itoa(9500000 + i)
				items[i] = domain.AppleLibraryItem{
					Kind: "albums", ID: "l." + id, CatalogID: id,
					Name: fmt.Sprintf("Synced Album %02d", i), ArtistName: "Artist",
				}
			}
			testkit.Reply(w, http.StatusOK, client.AppleLibraryPage{Kind: "albums", Items: items, Total: n})
		},
	})
	s := a.Store
	run(func() bool { return s.Loaded })
	a.Go(ScreenLibrary)
	tt := stillTester(a.View, 1280, 800)
	run(func() bool { return s.Library.AppleStatus == store.SearchReady && s.Library.AppleSyncing() })
	tt.Frame()

	// Phase 1: 0 items cached while syncing -> centered sync progress view, NOT "Nothing here yet".
	if !tt.HasText("Syncing Apple Music library") {
		t.Fatalf("expected syncing progress title, got %q", tt.Texts())
	}
	if tt.HasText("Nothing here yet") {
		t.Fatalf("initial sync showed misleading empty state: %q", tt.Texts())
	}
	if !tt.HasText("Syncing…") {
		t.Fatalf("sync button should show Syncing… while active: %q", tt.Texts())
	}

	// Phase 2: partial items arrive while sync continues -> grid appears progressively + compact banner.
	mu.Lock()
	syncedCount = 6
	mu.Unlock()
	tt.Advance(store.AppleSyncPollEvery + 50*time.Millisecond)
	run(func() bool { tt.Frame(); return len(s.Library.Apple.Items) == 6 })
	tt.Frame()
	if !tt.HasText("Synced Album 00") || !tt.HasText("Syncing library") {
		t.Fatalf("expected progressive grid + compact sync banner, got %q", tt.Texts())
	}
	if tt.HasText("Syncing Apple Music library") {
		t.Fatalf("centered empty sync view should not duplicate compact banner once items appear: %q", tt.Texts())
	}

	// Phase 3: sync finishes -> banner clears, Sync now returns, final albums show.
	mu.Lock()
	syncedCount = totalAlbums
	syncing = false
	mu.Unlock()
	tt.Advance(store.AppleSyncPollEvery + 50*time.Millisecond)
	run(func() bool { tt.Frame(); return !s.Library.AppleSyncing() && len(s.Library.Apple.Items) == totalAlbums })
	tt.Frame()
	if tt.HasText("Syncing library") || !tt.HasText("Sync now") || !tt.HasText("Synced Album 00") {
		t.Fatalf("post-sync state mismatch: %q", tt.Texts())
	}
	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("Untracked diagnostics: %v", u)
	}
	if w := tt.OwnedWrites(); len(w) > 0 {
		t.Errorf("OwnedWrites diagnostics: %v", w)
	}
	if st := tt.StaticEffects(); len(st) > 0 {
		t.Errorf("StaticEffects diagnostics: %v", st)
	}
}

// When the initial sync fails with an empty cache, Library surfaces the error
// with a retry action instead of showing a blank "Nothing here yet" state.
func TestLibrarySyncFailedShowsRetry(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	now := time.Now()
	a, run := demoOver(t, map[string]http.HandlerFunc{
		"GET /api/v1/apple-library/status": func(w http.ResponseWriter, _ *http.Request) {
			testkit.Reply(w, http.StatusOK, client.AppleLibraryStatus{Accounts: []client.AppleLibraryAccountStatus{{
				AccountID: "cn", Region: "cn", Default: true, Enabled: true, Available: true, State: "failed",
				LastSync: &client.AppleLibraryRun{ID: "als_err", Mode: "full", Trigger: "schedule", FinishedAt: &now, OK: false, Error: "upstream timeout"},
				Counts:   map[string]int{"albums": 0},
			}}})
		},
		"GET /api/v1/apple-library/albums": func(w http.ResponseWriter, _ *http.Request) {
			testkit.Reply(w, http.StatusOK, client.AppleLibraryPage{Kind: "albums", Items: []domain.AppleLibraryItem{}, Total: 0})
		},
	})
	s := a.Store
	run(func() bool { return s.Loaded })
	a.Go(ScreenLibrary)
	tt := stillTester(a.View, 1280, 800)
	run(func() bool { return s.Library.AppleStatus == store.SearchReady })
	tt.Frame()
	if !tt.HasText("Library sync failed") || !tt.HasText("upstream timeout") || !tt.HasText("Try again") {
		t.Fatalf("expected sync failure state with retry button, got %q", tt.Texts())
	}
}

// Leaving Library open while idle still picks up a later scheduled sync on the
// slower idle poll cadence and switches to live progress + refreshed items.
func TestLibraryIdleOpenPicksUpScheduledSync(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	var mu sync.Mutex
	runID := "als_1"
	albumName := "Before Scheduled Sync"
	a, run := demoOver(t, map[string]http.HandlerFunc{
		"GET /api/v1/apple-library/status": func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			rid := runID
			mu.Unlock()
			now := time.Now()
			testkit.Reply(w, http.StatusOK, client.AppleLibraryStatus{Accounts: []client.AppleLibraryAccountStatus{{
				AccountID: "cn", Region: "cn", Default: true, Enabled: true, Available: true, State: "idle",
				LastSync: &client.AppleLibraryRun{ID: rid, OK: true, FinishedAt: &now},
				Counts:   map[string]int{"albums": 1},
			}}})
		},
		"GET /api/v1/apple-library/albums": func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			rid, name := runID, albumName
			mu.Unlock()
			testkit.Reply(w, http.StatusOK, client.AppleLibraryPage{
				Kind: "albums", Total: 1,
				Items: []domain.AppleLibraryItem{{Kind: "albums", ID: "l." + rid, Name: name}},
			})
		},
	})
	s := a.Store
	run(func() bool { return s.Loaded })
	a.Go(ScreenLibrary)
	tt := stillTester(a.View, 1280, 800)
	run(func() bool {
		tt.Frame()
		return s.Library.AppleStatus == store.SearchReady && len(s.Library.Apple.Items) == 1
	})
	tt.Frame()
	if !tt.HasText("Before Scheduled Sync") {
		t.Fatalf("initial album missing: %q", tt.Texts())
	}

	mu.Lock()
	runID = "als_2"
	albumName = "After Scheduled Sync"
	mu.Unlock()
	tt.Advance(store.AppleSyncIdlePollEvery + 50*time.Millisecond)
	run(func() bool {
		tt.Frame()
		return len(s.Library.Apple.Items) == 1 && s.Library.Apple.Items[0].Name == "After Scheduled Sync"
	})
	tt.Frame()
	if !tt.HasText("After Scheduled Sync") {
		t.Fatalf("idle open Library missed scheduled sync refresh: %q", tt.Texts())
	}
}

// Regression test: clicking Add on a song row in Library -> Songs whose submit
// returns SubmitPending ("Adding") must transition in place to "In queue" and
// then "In library" as the song's album record updates over the feed, without
// leaving the Library screen.
func TestAppleLibrarySongRowUpdatesFromAddingToInLibraryInPlace(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	const (
		songID  = "987654"
		albumID = "123456"
		songURL = "https://music.apple.com/jp/song/yoru-to-ao/" + songID
	)
	var (
		mu        sync.Mutex
		songState domain.AudioState = domain.AudioPending
	)
	a, run := demoOver(t, map[string]http.HandlerFunc{
		"GET /api/v1/apple-library/songs": func(w http.ResponseWriter, _ *http.Request) {
			testkit.Reply(w, http.StatusOK, client.AppleLibraryPage{
				Kind: "songs", Total: 1,
				Items: []domain.AppleLibraryItem{{
					Kind:       "songs",
					ID:         "i.yoru",
					CatalogID:  songID,
					URL:        songURL,
					Name:       "Yoru to Ao",
					ArtistName: "supercell",
					AlbumName:  "Yoru to Ao - Single",
				}},
			})
		},
		"POST /api/v1/downloads": func(w http.ResponseWriter, _ *http.Request) {
			testkit.Reply(w, http.StatusAccepted, domain.BatchSubmitResponse{
				Accepted: 1,
				Results:  []domain.SubmitResult{{URL: songURL, Status: domain.SubmitPending}},
			})
		},
		"GET /api/v1/library/albums/" + albumID: func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			st := songState
			mu.Unlock()
			testkit.Reply(w, http.StatusOK, map[string]any{
				"id": albumID,
				"tracks": []map[string]any{{
					"song_id": songID,
					"files":   []map[string]any{{"slot": "main", "audio_state": st}},
				}},
			})
		},
	})
	s := a.Store
	run(func() bool { return s.Loaded })
	a.Go(ScreenLibrary)
	a.AppleKind("songs")
	tt := stillTester(a.View, 1280, 800)
	run(func() bool {
		tt.Frame()
		return s.Library.AppleStatus == store.SearchReady && len(s.Library.Apple.Items) == 1
	})
	tt.Frame()

	// Click "Download" on the song row.
	if err := tt.Click("Download Yoru to Ao"); err != nil {
		t.Fatalf("%v in %q", err, tt.Texts())
	}
	run(func() bool {
		tt.Frame()
		return s.Library.Added[songURL] == domain.SubmitPending
	})
	tt.Frame()
	hasExact := func(want string) bool { return slices.Contains(tt.Texts(), want) }
	if !hasExact(locales.LibraryAdding()) {
		t.Fatalf("expected %q pill after pending song submit, got %q", locales.LibraryAdding(), tt.Texts())
	}

	// Simulate SSE resource_updated when pending add resolves and queues a run.
	s.ApplyMessage(domain.DownloadFeedMessage{
		Type:         "resource_updated",
		ResourceKind: domain.ResourceAlbum,
		ResourceID:   albumID,
		Resource: client.AlbumRecord{
			Album: domain.Album{
				ID:     albumID,
				Rollup: domain.Rollup{State: domain.RecordNone, TracksWanted: 1},
			},
			ActiveJobID: "job-yoru",
		},
	})
	a.SyncStore()
	run(func() bool {
		tt.Frame()
		return s.AppleSongMark(s.Library.Apple.Items[0]) == store.MarkActive
	})
	tt.Frame()
	if !hasExact(locales.TileInQueue()) || hasExact(locales.LibraryAdding()) {
		t.Fatalf("expected song row to transition from %q to %q, got %q", locales.LibraryAdding(), locales.TileInQueue(), tt.Texts())
	}

	// Simulate SSE resource_updated when the single-song download finishes.
	mu.Lock()
	songState = domain.AudioDone
	mu.Unlock()
	s.ApplyMessage(domain.DownloadFeedMessage{
		Type:         "resource_updated",
		ResourceKind: domain.ResourceAlbum,
		ResourceID:   albumID,
		Resource: client.AlbumRecord{
			Album: domain.Album{
				ID:     albumID,
				Rollup: domain.Rollup{State: domain.RecordComplete, TracksWanted: 1, TracksDone: 1},
			},
		},
	})
	a.SyncStore()
	run(func() bool {
		tt.Frame()
		return s.AppleSongMark(s.Library.Apple.Items[0]) == store.MarkDone
	})
	tt.Frame()
	if !hasExact(locales.LibraryInLibraryBadge()) || hasExact(locales.LibraryAdding()) || hasExact(locales.TileInQueue()) {
		t.Fatalf("expected song row to flip in place to %q, got %q", locales.LibraryInLibraryBadge(), tt.Texts())
	}
	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("Untracked diagnostics: %v", u)
	}
	if w := tt.OwnedWrites(); len(w) > 0 {
		t.Errorf("OwnedWrites diagnostics: %v", w)
	}
	if st := tt.StaticEffects(); len(st) > 0 {
		t.Errorf("StaticEffects diagnostics: %v", st)
	}
}

// TestLibraryCapsuleSwitchUsesSharedStageMotion verifies that switching
// Library kind capsules (Albums <-> Songs) and account capsules (CN <-> JP)
// uses the shared Search-aligned blur-out / delayed crisp slide-in stage
// transition: exiting content stays mounted while blurring out over 140 ms
// (no 0 ms instant pop), entering content settles cleanly, and the motion
// debugger captures a bounded 360 ms clip.
func TestLibraryCapsuleSwitchUsesSharedStageMotion(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	now := time.Now()
	a, run := demoOver(t, map[string]http.HandlerFunc{
		"GET /api/v1/apple-library/status": func(w http.ResponseWriter, _ *http.Request) {
			testkit.Reply(w, http.StatusOK, client.AppleLibraryStatus{
				Accounts: []client.AppleLibraryAccountStatus{
					{
						AccountID: "cn", Name: "cn@example.com", Region: "cn",
						Default: true, Enabled: true, Available: true, State: "idle",
						LastFullSyncAt: &now, LastSync: &client.AppleLibraryRun{ID: "run-cn", OK: true},
						Counts: map[string]int{"albums": 1, "songs": 1},
					},
					{
						AccountID: "jp", Name: "jp@example.com", Region: "jp",
						Enabled: true, Available: true, State: "idle",
						LastFullSyncAt: &now, LastSync: &client.AppleLibraryRun{ID: "run-jp", OK: true},
						Counts: map[string]int{"albums": 1, "songs": 1},
					},
				},
			})
		},
		"GET /api/v1/apple-library/albums": func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("account") == "jp" {
				testkit.Reply(w, http.StatusOK, client.AppleLibraryPage{
					Kind: "albums", Total: 1,
					Items: []domain.AppleLibraryItem{{ID: "jp-alb-1", Name: "JP Library Album", ArtistName: "MyGO!!!!!"}},
				})
				return
			}
			testkit.Reply(w, http.StatusOK, client.AppleLibraryPage{
				Kind: "albums", Total: 1,
				Items: []domain.AppleLibraryItem{{ID: "cn-alb-1", Name: "CN Library Album", ArtistName: "Ave Mujica"}},
			})
		},
		"GET /api/v1/apple-library/songs": func(w http.ResponseWriter, _ *http.Request) {
			testkit.Reply(w, http.StatusOK, client.AppleLibraryPage{
				Kind: "songs", Total: 1,
				Items: []domain.AppleLibraryItem{{ID: "cn-song-1", Name: "CN Library Song", ArtistName: "Ave Mujica", AlbumName: "CN Library Album"}},
			})
		},
	})
	s := a.Store
	run(func() bool { return s.Loaded })
	a.PageMotion = true
	a.FlatBackdrop = true
	a.Go(ScreenLibrary)

	tt := ui.NewTester(a.View, 1280, 800)
	defer tt.Close()
	run(func() bool {
		tt.Frame()
		return s.Library.AppleStatus == store.SearchReady && tt.HasText("CN Library Album")
	})
	tt.Frame()

	// Warm Songs (CN) into the store cache so switching back and forth exercises
	// immediate cache-hit capsule transitions.
	if err := tt.Click(locales.SearchGroupSongs()); err != nil {
		t.Fatalf("click Songs: %v in %q", err, tt.Texts())
	}
	run(func() bool {
		tt.Frame()
		return s.Library.AppleKind == "songs" && s.Library.AppleStatus == store.SearchReady && tt.HasText("CN Library Song")
	})
	for range 25 {
		tt.Frame()
	}

	// Open motion debugger and switch Songs -> Albums (cached, dir = -1).
	a.SetTuneOpen(true)
	tt.Frame()
	stageBounds := image.Rect(250, 120, 890, 400)
	songsBefore := captureForPixelCheck(t, tt, stageBounds)
	if err := tt.Click(locales.SearchGroupAlbums()); err != nil {
		t.Fatalf("click Albums: %v in %q", err, tt.Texts())
	}
	if a.lib.slideDir != -1 {
		t.Fatalf("Songs -> Albums slideDir = %d, want -1", a.lib.slideDir)
	}
	if !a.tune.rec.recording {
		t.Fatalf("expected motion debugger to capture Songs -> Albums capsule switch")
	}

	// Mid-exit (~32ms < 55ms enter delay, < 140ms searchSwitchOut): the
	// departing Songs view must still be visibly dissolving (not hard-cut to
	// settled Albums at 0ms, and already visibly different from resting Songs).
	tt.Frame()
	tt.Frame()
	midExitImg := captureForPixelCheck(t, tt, stageBounds)

	// After 360ms+ the exit completes, only Albums remains, and the debugger clip seals.
	for range 30 {
		tt.Frame()
	}
	albumsSettled := captureForPixelCheck(t, tt, stageBounds)
	if tt.HasText("CN Library Song") || !tt.HasText("CN Library Album") {
		t.Fatalf("expected Songs view to unmount cleanly after switch settles, got %q", tt.Texts())
	}
	stageRect := ui.Rect{X: float32(stageBounds.Min.X), Y: float32(stageBounds.Min.Y), W: float32(stageBounds.Dx()), H: float32(stageBounds.Dy())}
	t.Run("songs-to-albums-pixels", func(t *testing.T) {
		skipHeadlessPixelProbe(t)
		if diff := rectMeanAbsDiff(t, midExitImg, songsBefore, stageRect); diff < 0.3 {
			t.Fatalf("expected departing Songs view to already start fading/blurring at ~32ms, diff=%.3f", diff)
		}
		if diff := rectMeanAbsDiff(t, midExitImg, albumsSettled, stageRect); diff < 1.0 {
			t.Fatalf("expected ~32ms frame to still show dissolving Songs before Albums enters at 55ms (not hard-cut), diff=%.3f", diff)
		}
	})
	if a.tune.rec.recording || a.tune.rec.duration != stageSwitchCaptureWindow {
		t.Fatalf("Library switch clip: recording=%v duration=%v, want false & %v", a.tune.rec.recording, a.tune.rec.duration, stageSwitchCaptureWindow)
	}

	// Switch Albums -> Songs with an active filter: clearing the filter must
	// preserve slideDir = +1.
	a.lib.filter = "CN"
	if a.lib.filterSig != nil {
		a.lib.filterSig.Set("CN")
	}
	tt.Frame()
	if err := tt.Click(locales.SearchGroupSongs()); err != nil {
		t.Fatalf("click Songs (with filter): %v", err)
	}
	if a.lib.filter != "" {
		t.Fatalf("switch kept filter %q", a.lib.filter)
	}
	if a.lib.slideDir != 1 {
		t.Fatalf("Albums -> Songs with filter cleared slideDir = %d, want +1", a.lib.slideDir)
	}
	for range 30 {
		tt.Frame()
	}

	// Account capsule switch (CN -> JP) also drives slideDir = +1 via shared stage motion.
	if err := tt.Click(locales.SearchGroupAlbums()); err != nil {
		t.Fatalf("click Albums before account switch: %v", err)
	}
	for range 30 {
		tt.Frame()
	}
	if err := tt.Click("Japan"); err != nil {
		t.Fatalf("click Japan account capsule: %v in %q", err, tt.Texts())
	}
	if a.lib.slideDir != 1 {
		t.Fatalf("CN -> JP account switch slideDir = %d, want +1", a.lib.slideDir)
	}
	run(func() bool {
		tt.Frame()
		return s.Library.AppleAccount == "jp" && s.Library.AppleStatus == store.SearchReady && tt.HasText("JP Library Album")
	})
	for range 30 {
		tt.Frame()
	}
	if tt.HasText("CN Library Album") || !tt.HasText("JP Library Album") {
		t.Fatalf("expected JP Library Album after account switch settles, got %q", tt.Texts())
	}

	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("Untracked diagnostics: %v", u)
	}
	if w := tt.OwnedWrites(); len(w) > 0 {
		t.Errorf("OwnedWrites diagnostics: %v", w)
	}
	if st := tt.StaticEffects(); len(st) > 0 {
		t.Errorf("StaticEffects diagnostics: %v", st)
	}
}

// A screen of covers must be ready on the first frame. Tabs and the
// screen reader should reach the rows just past it on the next one.
func TestAppleGridShowsItsVisibleRowsBeforePreparingTheNext(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	_, tt, _ := bulkApp(t, 80, 1280)
	first := builtAlbums(tt)
	tt.Frame()
	next := builtAlbums(tt)
	if first < 10 || first >= next {
		t.Errorf("grid built %d tiles to show the viewport and %d after preparing the following rows", first, next)
	}
}

// A 160 DIP grid card fits a 256 px cover on an ordinary display. Asking
// for the 384 px version there more than doubles the decoded working set.
// Re-evaluate on both display changes and zoom without remounting the card.
func TestBrowserTileTracksDisplayAndZoom(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a := &App{BrowserConsole: true}
	var bucket int
	tt := stillTester(func() {
		c := ui.Current()
		ui.Effect(func() {
			_, bucket = artKey("https://example.org/{w}x{h}.{f}", a.tileArtPixels(c, 160))
		})
	}, 320, 240)
	check := func(want int) {
		t.Helper()
		if bucket != want {
			t.Fatalf("cover request is %d px, want %d", bucket, want)
		}
	}
	tt.SetScale(1)
	check(256)
	tt.SetScale(2)
	check(384)
	tt.SetZoom(.75)
	check(256)
	tt.SetZoom(1)
	check(384)
}

// Even a laptop viewport can spend a frame measuring cold Canvas text.
// Switching away during that work must cancel it, and a ready page must
// come back in the same frame without a second loading state.
func TestColdBrowserGridYieldsWithoutDelayingReturns(t *testing.T) {
	t.Parallel()
	for _, size := range [][2]int{{1280, 800}, {2560, 1440}} {
		t.Run(fmt.Sprintf("%dx%d", size[0], size[1]), func(t *testing.T) {
			testGridReturn(t, size[0], size[1], true, false)
		})
	}
}

// There are no transparent entry frames to work in if motion is off.
// The first scroll after a response must already target the new grid.
func TestColdBrowserGridWithoutTransition(t *testing.T) {
	t.Parallel()
	t.Run("still", func(t *testing.T) { testGridReturn(t, 1280, 800, false, false) })
	t.Run("reduce-motion", func(t *testing.T) { testGridReturn(t, 1280, 800, true, true) })
}

func testGridReturn(t *testing.T, w, h int, motion, reduced bool) {
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())
	a.BrowserConsole = true
	a.PageMotion = motion
	for i := range 200 {
		a.Store.Library.Apple.Items = append(a.Store.Library.Apple.Items, domain.AppleLibraryItem{
			ID: strconv.Itoa(i), Name: fmt.Sprintf("作品 %03d", i), ArtistName: "Artist",
		})
	}
	reading := appleStageKey{account: "one", kind: "albums", state: "reading"}
	grid := appleStageKey{account: "one", kind: "albums", state: "list"}
	songs := appleStageKey{account: "one", kind: "songs", state: "list"}
	stage := ui.NewSignal(reading)
	var shown func() appleStageKey
	tt := ui.NewTesterWith(func() {
		a.ensureSignals()
		shown = a.appleGridStage(stage.Get, func() string { return "" })
	}, float32(w), float32(h), ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: reduced}})
	defer tt.Close()
	stage.Set(grid)
	tt.Frame()
	if !motion || reduced {
		if shown() != grid {
			t.Fatal("ready grid waited for a disabled transition")
		}
		return
	}
	if shown() != reading {
		t.Fatal("cold grid ran in a single frame")
	}
	stage.Set(songs)
	tt.Frame()
	tt.Advance(time.Second)
	if shown() != songs {
		t.Fatal("cancelled grid replaced the current page")
	}
	stage.Set(reading)
	tt.Frame()
	stage.Set(grid)
	tt.Advance(time.Second)
	if shown() != grid {
		t.Fatal("first grid never appeared")
	}
	stage.Set(songs)
	tt.Frame()
	stage.Set(grid)
	tt.Frame()
	if shown() != grid {
		t.Fatal("returning to a ready page re-entered loading")
	}
}

// A mounted row can outlive a sort or a refresh. Its action must still
// resolve the same item, even when its old position has been recycled.
func TestAppleItemReaderTracksReorder(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())
	a.ensureSignals()
	page := &a.Store.Library.Apple
	page.Items = []domain.AppleLibraryItem{{ID: "a"}, {ID: "b", Name: "first"}}
	read := a.appleItemReader("b")
	page.Items = []domain.AppleLibraryItem{{ID: "b", Name: "second"}, {ID: "a"}}
	if got := read(); got.ID != "b" || got.Name != "second" {
		t.Fatalf("after reorder: %+v", got)
	}
	page.Items = nil
	if got := read(); got.ID != "b" || got.Name != "second" {
		t.Fatalf("pending refresh: %+v", got)
	}
	page.Items = []domain.AppleLibraryItem{{ID: "a"}, {ID: "b", Name: "third"}}
	if got := read(); got.ID != "b" || got.Name != "third" {
		t.Fatalf("after refresh: %+v", got)
	}
}

// Reflow after a sidebar or window width change rebuilds all the affected
// rows. Put the visible ones first again, including after a second resize.
func TestAppleGridReflowsVisibleRowsBeforeOverscan(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, tt, _ := bulkApp(t, 120, 1280)
	a.BrowserConsole = true
	tt.Frame()
	for _, width := range []float32{1920, 1280} {
		tt.Resize(width, 800)
		first := builtAlbums(tt)
		tt.Frame()
		next := builtAlbums(tt)
		if first < 10 || first >= next {
			t.Errorf("width %.0f: built %d tiles in the resize frame and %d after preparing the following rows", width, first, next)
		}
	}
}

// A viewport or query change supersedes preparation of the old results.
func TestColdBrowserGridAbandonsStalePreparation(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())
	a.BrowserConsole = true
	a.PageMotion = true
	for i := range 200 {
		a.Store.Library.Apple.Items = append(a.Store.Library.Apple.Items, domain.AppleLibraryItem{
			ID: strconv.Itoa(i), Name: fmt.Sprintf("作品 %03d", i),
		})
	}
	reading := appleStageKey{account: "one", kind: "albums", state: "reading"}
	grid := appleStageKey{account: "one", kind: "albums", state: "list"}
	filter := ui.NewSignal("")
	stage := ui.NewSignal(reading)
	var shown func() appleStageKey
	tt := ui.NewTester(func() {
		a.ensureSignals()
		shown = a.appleGridStage(stage.Get, filter.Get)
	}, 2560, 1440)
	defer tt.Close()
	begin := func() {
		stage.Set(reading)
		tt.Frame()
		filter.Set("")
		stage.Set(grid)
		tt.Frame()
		if shown() != reading {
			t.Fatalf("grid was not preparing before interruption: %+v", shown())
		}
	}
	begin()
	filter.Set("no such album")
	tt.Frame()
	if shown() != grid {
		t.Fatal("a filter change waited for the old page")
	}
	begin()
	tt.Resize(1920, 1080)
	tt.Frame()
	if shown() != grid {
		t.Fatal("a resize waited for the old viewport")
	}
	stage.Set(reading)
	tt.Frame()
	tt.SetWindowHidden(true)
	stage.Set(grid)
	tt.Frame()
	tt.SetWindowHidden(false)
	if shown() != grid {
		t.Fatal("a hidden window queued viewport preparation")
	}
	begin()
	offline := appleStageKey{account: "one", kind: "albums", state: "failed"}
	stage.Set(offline)
	tt.Advance(time.Second)
	if shown() != offline {
		t.Fatal("an old grid obscured an offline error")
	}
}

// Inline server ResourceMark values render downloaded, partial, active, paused,
// and kept badges across all four Apple library kinds without any GET /library/*
// sweeps.
func TestAppleLibraryInlineMarkBadgesAcrossAllKinds(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	var (
		mu          sync.Mutex
		libraryReqs int
	)
	now := time.Now().UTC().Truncate(time.Second)
	a, run := demoOver(t, map[string]http.HandlerFunc{
		"GET /api/v1/library/albums": func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			libraryReqs++
			mu.Unlock()
			http.Error(w, "unexpected", http.StatusInternalServerError)
		},
		"GET /api/v1/library/playlists": func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			libraryReqs++
			mu.Unlock()
			http.Error(w, "unexpected", http.StatusInternalServerError)
		},
		"GET /api/v1/library/music-videos": func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			libraryReqs++
			mu.Unlock()
			http.Error(w, "unexpected", http.StatusInternalServerError)
		},
		"GET /api/v1/apple-library/status": func(w http.ResponseWriter, _ *http.Request) {
			testkit.Reply(w, http.StatusOK, client.AppleLibraryStatus{Accounts: []client.AppleLibraryAccountStatus{{
				AccountID: "us", Name: "user@example.com", Region: "us", Default: true, Enabled: true, Available: true, State: "idle",
				LastFullSyncAt: &now, LastSync: &client.AppleLibraryRun{ID: "r1", OK: true, FinishedAt: &now},
				Counts: map[string]int{"albums": 5, "songs": 3, "playlists": 2, "music-videos": 2},
			}}})
		},
		"GET /api/v1/apple-library/albums": func(w http.ResponseWriter, _ *http.Request) {
			testkit.Reply(w, http.StatusOK, client.AppleLibraryPage{
				Kind: "albums", Total: 5, SyncedAt: &now,
				Items: []domain.AppleLibraryItem{
					{
						Kind: "albums", ID: "l.done", CatalogID: "a1", URL: "https://music.apple.com/us/album/done/a1",
						Name: "Done Album", ArtistName: "Artist", TrackCount: 6,
						Resource: &domain.ResourceMark{Kind: domain.ResourceAlbum, ID: "a1", State: domain.RecordComplete, TracksDone: 6, TracksWanted: 6, WantedAll: true},
					},
					{
						Kind: "albums", ID: "l.part", CatalogID: "a2", URL: "https://music.apple.com/us/album/part/a2",
						Name: "Partial Album", ArtistName: "Artist", TrackCount: 6,
						Resource: &domain.ResourceMark{Kind: domain.ResourceAlbum, ID: "a2", State: domain.RecordComplete, TracksDone: 1, TracksWanted: 1, WantedAll: false},
					},
					{
						Kind: "albums", ID: "l.act", CatalogID: "a3", URL: "https://music.apple.com/us/album/act/a3",
						Name: "Active Album", ArtistName: "Artist", TrackCount: 6,
						Resource: &domain.ResourceMark{Kind: domain.ResourceAlbum, ID: "a3", State: domain.RecordNone, ActiveJobID: "job-a3", TracksWanted: 6, WantedAll: true},
					},
					{
						Kind: "albums", ID: "l.pau", CatalogID: "a4", URL: "https://music.apple.com/us/album/pau/a4",
						Name: "Paused Album", ArtistName: "Artist", TrackCount: 6,
						Resource: &domain.ResourceMark{Kind: domain.ResourceAlbum, ID: "a4", State: domain.RecordNone, Paused: true, TracksWanted: 6, WantedAll: true},
					},
					{
						Kind: "albums", ID: "l.kept", CatalogID: "a5", URL: "https://music.apple.com/us/album/kept/a5",
						Name: "Kept Album", ArtistName: "Artist", TrackCount: 6,
						Resource: &domain.ResourceMark{Kind: domain.ResourceAlbum, ID: "a5", State: domain.RecordNone},
					},
				},
			})
		},
		"GET /api/v1/apple-library/songs": func(w http.ResponseWriter, _ *http.Request) {
			testkit.Reply(w, http.StatusOK, client.AppleLibraryPage{
				Kind: "songs", Total: 3, SyncedAt: &now,
				Items: []domain.AppleLibraryItem{
					{
						Kind: "songs", ID: "i.s1", CatalogID: "s1", URL: "https://music.apple.com/us/song/s1/s1",
						Name: "Done Song", ArtistName: "Artist", AlbumName: "Done Album",
						Resource: &domain.ResourceMark{Kind: domain.ResourceAlbum, ID: "a1", State: domain.RecordComplete, SongState: domain.AudioDone},
					},
					{
						Kind: "songs", ID: "i.s2", CatalogID: "s2", URL: "https://music.apple.com/us/song/s2/s2",
						Name: "Active Song", ArtistName: "Artist", AlbumName: "Active Album",
						Resource: &domain.ResourceMark{Kind: domain.ResourceAlbum, ID: "a3", State: domain.RecordNone, ActiveJobID: "job-a3", SongState: domain.AudioRunning},
					},
					{
						Kind: "songs", ID: "i.s3", CatalogID: "s3", URL: "https://music.apple.com/us/song/s3/s3",
						Name: "Paused Song", ArtistName: "Artist", AlbumName: "Paused Album",
						Resource: &domain.ResourceMark{Kind: domain.ResourceAlbum, ID: "a4", State: domain.RecordNone, Paused: true, SongState: domain.AudioPending},
					},
				},
			})
		},
		"GET /api/v1/apple-library/playlists": func(w http.ResponseWriter, _ *http.Request) {
			testkit.Reply(w, http.StatusOK, client.AppleLibraryPage{
				Kind: "playlists", Total: 2, SyncedAt: &now,
				Items: []domain.AppleLibraryItem{
					{
						Kind: "playlists", ID: "p.1", CatalogID: "pl.1", URL: "https://music.apple.com/us/playlist/done/pl.1",
						Name: "Done Playlist", ArtistName: "Curator", TrackCount: 10,
						Resource: &domain.ResourceMark{Kind: domain.ResourcePlaylist, ID: "pl.1", State: domain.RecordComplete, TracksDone: 10, TracksWanted: 10, WantedAll: true},
					},
					{
						Kind: "playlists", ID: "p.2", CatalogID: "pl.2", URL: "https://music.apple.com/us/playlist/paused/pl.2",
						Name: "Paused Playlist", ArtistName: "Curator", TrackCount: 10,
						Resource: &domain.ResourceMark{Kind: domain.ResourcePlaylist, ID: "pl.2", State: domain.RecordNone, Paused: true, TracksWanted: 10, WantedAll: true},
					},
				},
			})
		},
		"GET /api/v1/apple-library/music-videos": func(w http.ResponseWriter, _ *http.Request) {
			testkit.Reply(w, http.StatusOK, client.AppleLibraryPage{
				Kind: "music-videos", Total: 2, SyncedAt: &now,
				Items: []domain.AppleLibraryItem{
					{
						Kind: "music-videos", ID: "mv.1", CatalogID: "mv1", URL: "https://music.apple.com/us/music-video/done/mv1",
						Name: "Done Video", ArtistName: "Artist",
						Resource: &domain.ResourceMark{Kind: domain.ResourceMusicVideo, ID: "mv1", State: domain.RecordComplete, TracksDone: 1, TracksWanted: 1, WantedAll: true},
					},
					{
						Kind: "music-videos", ID: "mv.2", CatalogID: "mv2", URL: "https://music.apple.com/us/music-video/act/mv2",
						Name: "Active Video", ArtistName: "Artist",
						Resource: &domain.ResourceMark{Kind: domain.ResourceMusicVideo, ID: "mv2", State: domain.RecordNone, ActiveJobID: "job-mv2", TracksWanted: 1, WantedAll: true},
					},
				},
			})
		},
	})
	s := a.Store
	run(func() bool { return s.Loaded })
	mu.Lock()
	libraryReqs = 0
	mu.Unlock()
	a.Go(ScreenLibrary)
	tt := stillTester(a.View, 1280, 800)
	run(func() bool { return s.Library.AppleStatus == store.SearchReady && s.Library.Apple.Kind == "albums" })
	tt.Frame()

	for _, want := range []string{
		"Done Album is in your library: download again",
		"Partial Album: 1 of 6 tracks downloaded, download the rest",
		"Active Album is in the queue",
		"Paused Album is paused: resume",
		"In Library: open it",
	} {
		if !tt.HasText(want) {
			t.Errorf("albums missing badge %q in %q", want, tt.Texts())
		}
	}

	a.AppleKind("songs")
	run(func() bool { return s.Library.AppleStatus == store.SearchReady && s.Library.Apple.Kind == "songs" })
	tt.Frame()
	if !tt.HasText(locales.LibraryInLibraryBadge()) || !tt.HasText(locales.TileInQueue()) || !tt.HasText(locales.TilePaused()) {
		t.Errorf("songs missing expected badges in %q", tt.Texts())
	}

	a.AppleKind("playlists")
	run(func() bool { return s.Library.AppleStatus == store.SearchReady && s.Library.Apple.Kind == "playlists" })
	tt.Frame()
	for _, want := range []string{
		"Done Playlist is in your library: download again",
		"Paused Playlist is paused: resume",
	} {
		if !tt.HasText(want) {
			t.Errorf("playlists missing badge %q in %q", want, tt.Texts())
		}
	}

	a.AppleKind("music-videos")
	run(func() bool {
		return s.Library.AppleStatus == store.SearchReady && s.Library.Apple.Kind == "music-videos"
	})
	tt.Frame()
	for _, want := range []string{
		"Done Video is in your library: download again",
		"Active Video is in the queue",
	} {
		if !tt.HasText(want) {
			t.Errorf("music-videos missing badge %q in %q", want, tt.Texts())
		}
	}

	mu.Lock()
	reqs := libraryReqs
	mu.Unlock()
	if reqs != 0 {
		t.Fatalf("unexpected %d GET /library/* requests", reqs)
	}
}

func TestAppleFilterCacheIncrementalAppend(t *testing.T) {
	t.Parallel()
	backing := make([]domain.AppleLibraryItem, 6)
	for i := range backing {
		backing[i] = domain.AppleLibraryItem{
			ID:         fmt.Sprintf("l.%d", i),
			Name:       fmt.Sprintf("Album %d", i),
			ArtistName: fmt.Sprintf("Artist %d", i),
			AlbumName:  fmt.Sprintf("Collection %d", i),
		}
	}
	var c appleFilterCache
	e1 := c.ensure(1, backing[:2:2])
	if len(e1) != 2 || e1[1].name != "album 1" {
		t.Fatalf("initial ensure = %+v", e1)
	}
	// Mutate prefix in-place ONLY in test to prove append-only path does NOT re-lowercase [0:2].
	backing[0].Name = "SHOULD NOT BE RE-LOWERCASED"
	e2 := c.ensure(2, backing[:6:6])
	if len(e2) != 6 || e2[0].name != "album 0" || e2[5].name != "album 5" {
		t.Fatalf("incremental append rebuilt prefix or missed tail: e2[0]=%+v e2[5]=%+v", e2[0], e2[5])
	}
	// Replacing with a new slice must trigger a full rebuild.
	replaced := slices.Clone(backing[:3])
	replaced[0].Name = "Fresh Name"
	e3 := c.ensure(3, replaced)
	if len(e3) != 3 || e3[0].name != "fresh name" {
		t.Fatalf("replaced slice did not rebuild: %+v", e3)
	}
}

func BenchmarkAppleFilterCacheProgressiveAppend(b *testing.B) {
	const (
		total     = 10000
		firstPage = 200
		batchSize = 800
	)
	backing := make([]domain.AppleLibraryItem, total)
	for i := range total {
		backing[i] = domain.AppleLibraryItem{
			ID:         fmt.Sprintf("l.albums%d", i),
			CatalogID:  strconv.Itoa(1000000 + i),
			Name:       fmt.Sprintf("Album Title Number %05d (Deluxe Edition)", i),
			ArtistName: fmt.Sprintf("Artist Name %03d", i%250),
			AlbumName:  fmt.Sprintf("Album Collection %04d", i%500),
		}
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		var cache appleFilterCache
		var rev uint64
		for n := firstPage; n <= total; {
			rev++
			entries := cache.ensure(rev, backing[:n:n])
			if len(entries) != n {
				b.Fatalf("len(entries) = %d, want %d", len(entries), n)
			}
			if n == total {
				break
			}
			n = min(total, n+batchSize)
		}
	}
}

func TestAppleUnavailableViewRetryAndAccountSettings(t *testing.T) {
	t.Parallel()
	t.Run("transient_fetch_error_retries", func(t *testing.T) {
		t.Parallel()
		ui.TakeTurn(t)
		var mu sync.Mutex
		calls := 0
		a, run := demoOver(t, map[string]http.HandlerFunc{
			"GET /api/v1/apple-library/albums": func(w http.ResponseWriter, _ *http.Request) {
				mu.Lock()
				calls++
				n := calls
				mu.Unlock()
				if n == 1 {
					http.Error(w, "temporary upstream failure", http.StatusInternalServerError)
					return
				}
				testkit.Reply(w, http.StatusOK, client.AppleLibraryPage{
					Kind:  "albums",
					Total: 1,
					Items: []domain.AppleLibraryItem{{ID: "l.recovered", Kind: "albums", CatalogID: "9001", Name: "Recovered Album"}},
				})
			},
		})
		run(func() bool { return a.Store.Loaded })
		a.Go(ScreenLibrary)
		tt := stillTester(a.View, 1280, 800)
		defer tt.Close()
		run(func() bool { return a.Store.Library.AppleStatus == store.SearchFailed })
		tt.Frame()
		if _, ok := tt.Find(locales.LibraryOpenAccountSettings()); ok {
			t.Fatal("transient fetch error should not show Open Account Settings")
		}
		if err := tt.Click(locales.ActionTryAgain()); err != nil {
			t.Fatalf("missing Try Again button on transient fetch error: %v in %q", err, tt.Texts())
		}
		run(func() bool {
			return a.Store.Library.AppleStatus == store.SearchReady && len(a.Store.Library.Apple.Items) == 1
		})
		tt.Frame()
		if !tt.HasText("Recovered Album") {
			t.Fatalf("retry did not render recovered album: %q", tt.Texts())
		}
		mu.Lock()
		gotCalls := calls
		mu.Unlock()
		if gotCalls < 2 {
			t.Fatalf("expected fresh readApple request after retry, got %d calls", gotCalls)
		}
	})

	for _, reason := range []string{"disabled", "no_token", "token_refused"} {
		t.Run("account_reason_"+reason, func(t *testing.T) {
			t.Parallel()
			ui.TakeTurn(t)
			a, run := demoOver(t, map[string]http.HandlerFunc{
				"GET /api/v1/apple-library/status": func(w http.ResponseWriter, _ *http.Request) {
					testkit.Reply(w, http.StatusOK, client.AppleLibraryStatus{
						Accounts: []client.AppleLibraryAccountStatus{{
							AccountID: "demo", Default: true, Enabled: false, Available: false, Reason: reason,
						}},
					})
				},
				"GET /api/v1/apple-library/albums": func(w http.ResponseWriter, _ *http.Request) {
					http.Error(w, reason, http.StatusServiceUnavailable)
				},
			})
			run(func() bool { return a.Store.Loaded })
			a.Go(ScreenLibrary)
			tt := stillTester(a.View, 1280, 800)
			defer tt.Close()
			run(func() bool { return a.Store.Library.AppleStatus == store.SearchFailed })
			tt.Frame()
			if _, ok := tt.Find(locales.LibraryOpenAccountSettings()); !ok {
				t.Fatalf("reason %q missing Open Account Settings button: %q", reason, tt.Texts())
			}
			if _, ok := tt.Find(locales.ActionTryAgain()); ok {
				t.Fatalf("reason %q should not show Try Again button", reason)
			}
		})
	}
}

// Both accounts have the same personal playlist ID. Reopen through its queue
// badge, where going through the catalog silently loses the library source.
func TestPlaylistTileKeepsItsAccountAndStartsAtTheTop(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, run := demoOver(t, map[string]http.HandlerFunc{
		"GET /api/v1/apple-library/status": func(w http.ResponseWriter, _ *http.Request) {
			testkit.Reply(w, http.StatusOK, client.AppleLibraryStatus{Accounts: []client.AppleLibraryAccountStatus{
				{AccountID: "cn", Region: "cn", Default: true, Enabled: true, Available: true},
				{AccountID: "jp", Region: "jp", Enabled: true, Available: true},
			}})
		},
		"GET /api/v1/apple-library/playlists": func(w http.ResponseWriter, r *http.Request) {
			const id = "p.favourites"
			it := domain.AppleLibraryItem{Kind: "playlists", ID: id, Name: "Favourites", TrackCount: 40, URL: "https://music.apple.com/us/library/playlist/" + id,
				Resource: &domain.ResourceMark{Kind: domain.ResourcePlaylist, ID: id, ActiveJobID: "run", WantedAll: true, TracksWanted: 40}}
			testkit.Reply(w, http.StatusOK, client.AppleLibraryPage{Kind: "playlists", Items: []domain.AppleLibraryItem{it}, Total: 1})
		},
		"GET /api/v1/apple-library/playlists/p.favourites/tracks": func(w http.ResponseWriter, r *http.Request) {
			items := make([]domain.AppleLibraryTrack, 40)
			for i := range items {
				items[i] = domain.AppleLibraryTrack{SongID: fmt.Sprintf("i.%d", i), CatalogID: strconv.Itoa(400 + i), Name: fmt.Sprintf("%s track %d", r.URL.Query().Get("account"), i)}
			}
			testkit.Reply(w, http.StatusOK, client.AppleLibraryTracks{Items: items})
		},
	})
	s := a.Store
	run(func() bool { return s.Loaded })
	a.Go(ScreenLibrary)
	a.AppleKind("playlists")
	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	for _, acct := range []string{"cn", "jp"} {
		run(func() bool {
			tt.Frame()
			return s.Library.AppleStatus == store.SearchReady && s.Library.AppleAccount == acct
		})
		badge, ok := tt.AccessByRole(ui.RoleButton, locales.TileInQueueLabel("Favourites"))
		if !ok || badge.Offscreen {
			t.Fatalf("missing queue badge for %s", acct)
		}
		tt.ClickAt(badge.Bounds.Center())
		tt.Frame()
		p := &s.Search.Album
		if p.From.Account != acct || p.From.Playlist != "p.favourites" {
			t.Fatalf("opened %+v from %s", p.From, acct)
		}
		run(func() bool { tt.Frame(); return p.Status == store.SearchReady })
		tt.Frame()
		if a.albumList.Y() != 0 || !tt.HasText(acct+" track 0") {
			t.Fatalf("%s did not open at its own first track, offset %v", acct, a.albumList.Y())
		}
		if acct == "cn" {
			a.albumList.ScrollTo(0, 900)
			tt.Frame()
			if a.albumList.Y() < 600 {
				t.Fatal("track list did not scroll")
			}
			a.Back()
			tt.Frame()
			if err := tt.Click("Japan"); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestLibraryFilterAndBulkActionStayTogetherOnReentry(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, tt, _ := bulkApp(t, 12, 1280)
	defer tt.Close()
	for _, want := range []bool{true, false} {
		a.Go(ScreenHome)
		tt.Frame()
		a.Go(ScreenLibrary)
		tt.Frame()
		if err := tt.Click(locales.LibraryFilterAlbums()); err != nil {
			t.Fatal(err)
		}
		if want {
			tt.Type("0004")
		} else {
			tt.Key(ui.Cmd, ui.KeyA)
			tt.Key(0, ui.KeyBackspace)
		}
		tt.Frame()
		if tt.HasText(locales.LibraryDownloadFiltered()) != want || tt.HasText(locales.LibraryDownloadAllAlbums()) == want {
			t.Fatalf("bulk action disagrees with active query %q: %q", a.lib.currentFilter(false), tt.Texts())
		}
	}
}

// TestAppleLibrarySongsAndTilesUseDownloadSemantics verifies that Apple Library
// song rows and tile hover actions use explicit Download wording and icDown
// across all 4 shipped locales instead of the ambiguous "+ Add" label, while
// still queueing the download flow on click.
func TestAppleLibrarySongsAndTilesUseDownloadSemantics(t *testing.T) {
	// Not t.Parallel(): setTestLocale mutates process-wide MYGO_LOCALE.
	ui.TakeTurn(t)

	const songURL = "https://music.apple.com/jp/song/idol/1680187250"
	const songName = "Idol"

	for _, loc := range []string{"en", "zh-Hans", "zh-Hant", "ja"} {
		t.Run(loc, func(t *testing.T) {
			setTestLocale(t, loc)
			var submittedURL atomic.Value
			a, run := demoOver(t, map[string]http.HandlerFunc{
				"GET /api/v1/apple-library/status": func(w http.ResponseWriter, _ *http.Request) {
					testkit.Reply(w, http.StatusOK, client.AppleLibraryStatus{
						Accounts: []client.AppleLibraryAccountStatus{{
							AccountID: "jp", Name: "jp@example.com", Region: "jp",
							Default: true, Enabled: true, Available: true, State: "idle",
							Counts: map[string]int{"songs": 1},
						}},
					})
				},
				"GET /api/v1/apple-library/songs": func(w http.ResponseWriter, _ *http.Request) {
					testkit.Reply(w, http.StatusOK, client.AppleLibraryPage{
						Kind: "songs", Total: 1,
						Items: []domain.AppleLibraryItem{{
							Kind: "songs", ID: "i.idol", CatalogID: "1680187250",
							URL: songURL, Name: songName, ArtistName: "YOASOBI", AlbumName: "THE BOOK 3",
						}},
					})
				},
				"POST /api/v1/downloads": func(w http.ResponseWriter, r *http.Request) {
					var body struct {
						URLs []string `json:"urls"`
					}
					_ = json.NewDecoder(r.Body).Decode(&body)
					if len(body.URLs) > 0 {
						submittedURL.Store(body.URLs[0])
					}
					testkit.Reply(w, http.StatusAccepted, domain.BatchSubmitResponse{
						Accepted: 1,
						Results:  []domain.SubmitResult{{URL: songURL, Status: domain.SubmitAccepted}},
					})
				},
			})
			s := a.Store
			run(func() bool { return s.Loaded })
			a.Go(ScreenLibrary)
			a.AppleKind("songs")
			tt := stillTester(a.View, 1280, 800)
			tt.SetLocale(loc)
			run(func() bool {
				tt.Frame()
				return s.Library.AppleStatus == store.SearchReady && len(s.Library.Apple.Items) == 1
			})
			tt.Frame()

			wantBtnText := locales.ActionDownload()
			wantAria := locales.TileDownloadItem(songName)
			if !tt.HasText(wantBtnText) {
				t.Fatalf("[%s] missing Download text %q on song row; texts=%q", loc, wantBtnText, tt.Texts())
			}
			if slices.Contains(tt.Texts(), locales.ActionAdd()) {
				t.Fatalf("[%s] ambiguous Add label %q still present on song row; texts=%q", loc, locales.ActionAdd(), tt.Texts())
			}
			btn, ok := tt.AccessByRole(ui.RoleButton, wantAria)
			if !ok {
				t.Fatalf("[%s] missing accessible download button %q", loc, wantAria)
			}
			if _, wrong := tt.AccessByRole(ui.RoleButton, locales.TileAddItem(songName)); wrong {
				t.Fatalf("[%s] ambiguous Add accessible label %q still present", loc, locales.TileAddItem(songName))
			}

			// Verify clicking the Download button triggers AddApple -> POST /api/v1/downloads.
			tt.ClickAt(btn.Bounds.Center())
			run(func() bool {
				tt.Frame()
				got, _ := submittedURL.Load().(string)
				return got == songURL && s.Library.Added[songURL] == domain.SubmitAccepted
			})
		})
	}

	// Verify icDown (not icPlus) is painted on the song row button.
	t.Run("icon-pixels", func(t *testing.T) {
		skipHeadlessPixelProbe(t)
		setTestLocale(t, "en")
		theme := themeFromTokens(&DarkTokens, 0)
		cropAt := func(tt *ui.Tester, r ui.Rect) *image.RGBA {
			im := testImage(t, tt)
			rect := image.Rect(int(r.X), int(r.Y), int(r.X+r.W), int(r.Y+r.H)).Intersect(im.Bounds())
			out := image.NewRGBA(image.Rect(0, 0, rect.Dx(), rect.Dy()))
			for y := range rect.Dy() {
				for x := range rect.Dx() {
					out.SetRGBA(x, y, im.RGBAAt(rect.Min.X+x, rect.Min.Y+y))
				}
			}
			return out
		}
		renderBtn := func(ic *ui.SVG) *image.RGBA {
			var el ui.Element
			bt := ui.NewTester(func() {
				ui.Themed(theme).Children(func() {
					ui.Row().Style(style.Background(adaptiveInk.Ground)).Children(func() {
						el = button(buttonPlain, locales.ActionDownload(), ic)
					})
				})
			}, 200, 60)
			bt.SetScale(1)
			bt.Frame()
			out := cropAt(bt, el.LayoutBounds())
			bt.Close()
			return out
		}
		a, _ := newTestApp(remoteSettings())
		a.ensureSignals()
		it := domain.AppleLibraryItem{ID: "i.icon", Name: songName, URL: songURL}
		a.Store.Library.Added = map[string]domain.SubmitStatus{}
		rt := ui.NewTester(func() {
			ui.Themed(theme).Children(func() {
				ui.Row().Style(style.Background(adaptiveInk.Ground)).Children(func() {
					a.appleAdd(it)
				})
			})
		}, 200, 60)
		rt.SetScale(1)
		rt.Frame()
		br, ok := rt.Find(locales.TileDownloadItem(songName))
		if !ok {
			rt.Close()
			t.Fatalf("missing Download button in appleAdd: %q", rt.Texts())
		}
		gotImg := cropAt(rt, br)
		rt.Close()

		downImg := renderBtn(icDown)
		plusImg := renderBtn(icPlus)
		w := min(gotImg.Bounds().Dx(), min(downImg.Bounds().Dx(), plusImg.Bounds().Dx()))
		h := min(gotImg.Bounds().Dy(), min(downImg.Bounds().Dy(), plusImg.Bounds().Dy()))
		if w < 40 || h < 20 {
			t.Fatalf("unexpected button crop bounds: %dx%d", w, h)
		}
		diffDown := countRegionDiff(gotImg, downImg, 0, w, 0, h)
		diffPlus := countRegionDiff(gotImg, plusImg, 0, w, 0, h)
		if diffDown != 0 || diffPlus == 0 {
			t.Fatalf("appleAdd button icon mismatch: diffVsDown=%d diffVsPlus=%d (want icDown, not icPlus)", diffDown, diffPlus)
		}
	})
}

package ui

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/testkit"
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
	if a.Screen != ScreenAlbum {
		t.Errorf("a click on the queued mark left screen %v, want the album's page", a.Screen)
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
	if _, ok := tt.Find("Add Salt & Static"); ok {
		t.Errorf("a tile not pointed at shows its Add")
	}
	pointAt(t, tt, "Salt & Static")
	if err := tt.Click("Add Salt & Static"); err != nil {
		t.Fatalf("%v in %q", err, tt.Texts())
	}
	run(func() bool { return s.Library.Kept["920004"] })
	tt.Frame()
	if _, ok := tt.Find("Add Salt & Static"); ok {
		t.Errorf("the added album still offers Add: %q", tt.Texts())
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
					ID: it.CatalogID, State: domain.RecordComplete, TracksDone: c.done, TracksWanted: c.done}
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
	tt.Frame()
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

package ui

import (
	"fmt"
	"image"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/testkit"
	"amdl/internal/client"
	"amdl/internal/demo"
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
	tt := ui.NewTester(a.View, w, 800)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.Frame()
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
	tt.Move(r.X+r.W/2, r.Y+r.H/2)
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
	a, tt, _ := bulkApp(t, 2000, 1280)
	if n := len(a.Store.Library.Apple.Items); n != 2000 {
		t.Fatalf("read %d of 2000 albums", n)
	}
	t.Logf("first frame built %d tiles", builtAlbums(tt))
	tt.Frame()
	if n := builtAlbums(tt); n < 10 || n > 60 {
		t.Errorf("the grid built %d tiles at the top", n)
	}
	var spent time.Duration
	frames := 0
	for range 400 {
		if _, ok := tt.Find("Album 1999"); ok {
			break
		}
		t0 := time.Now()
		tt.Scroll(700, 500, 0, 600)
		spent += time.Since(t0)
		frames++
		if n := builtAlbums(tt); n > 60 {
			t.Fatalf("scrolled, the grid built %d tiles", n)
		}
	}
	if _, ok := tt.Find("Album 1999"); !ok {
		t.Fatalf("scrolled to the end, no last album: %q", tt.Texts())
	}
	t.Logf("%d scroll frames over 2000 albums, %v each with the software render", frames, spent/time.Duration(max(frames, 1)))
}

// The columns fill the page between its margins at any width, a row holds
// as many tiles as tileColumns says, and its covers stay in line whatever
// their titles' lines.
func TestTheAppleGridFillsTheWidth(t *testing.T) {
	for _, w := range []int{1280, 760} {
		t.Run(strconv.Itoa(w), func(t *testing.T) {
			a, tt, _ := bulkApp(t, 60, w)
			page := float32(w)
			if a.SidebarShown() {
				page -= sidebarWidth
			}
			cols := tileColumns(page - 2*libraryPadX)
			items := a.Store.Library.Apple.Items
			cover := func(i int) ui.Rect {
				r, ok := tt.Find(items[i].Name)
				if !ok {
					t.Fatalf("no %q in %q", items[i].Name, tt.Texts())
				}
				return r
			}
			first, last, next := cover(0), cover(cols-1), cover(cols)
			// Album 0001's title takes two lines; the covers stay in line.
			for i := 1; i < cols; i++ {
				if r := cover(i); r.Y != first.Y {
					t.Errorf("cover %d of the first row at %v, the first at %v", i, r.Y, first.Y)
				}
			}
			if next.Y <= first.Y {
				t.Errorf("row of %d: first %v, next %v", cols, first, next)
			}
			if right := last.X + last.W; abs32(right-(float32(w)-libraryPadX)) > 0.5 || abs32(first.X-(float32(w)-page+libraryPadX)) > 0.5 {
				t.Errorf("the row runs %v to %v in a page of %v", first.X, right, page)
			}
			if abs32(first.W-first.H) > 0.5 {
				t.Errorf("the cover is %v", first)
			}
		})
	}
}

// A tile shows its Add only while pointed at, which moves nothing, and
// adding shows the answer without a frame of waiting between.
func TestAnAppleTileAddsWithoutAFlash(t *testing.T) {
	a, run := demoApp(t)
	s := a.Store
	run(func() bool { return s.Loaded })
	a.Go(ScreenLibrary)
	tt := ui.NewTester(a.View, 1280, 800)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.Frame()
	run(func() bool { return s.Library.AppleStatus == store.SearchReady })
	tt.Frame()
	if _, ok := tt.Find("Add Salt & Static"); ok {
		t.Fatal("a tile not pointed at shows its Add")
	}
	before := snapFrame(tt)
	pointAt(t, tt, "Salt & Static")
	after := snapFrame(tt)
	for text, r := range before.rects {
		if o, ok := after.rects[text]; ok && o != r {
			t.Errorf("pointing at a tile moves %q: %v to %v", text, r, o)
		}
	}
	if it := appleItem(s, "Salt & Static"); it.URL == "" {
		t.Fatalf("no Salt & Static in %+v", s.Library.Apple.Items)
	}
	noFlash(t, tt, "Add Salt & Static", func() {
		run(func() bool { return s.Library.Added[appleItem(s, "Salt & Static").URL] != "" })
	})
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
	a, run := demoApp(t)
	s := a.Store
	run(func() bool { return s.Loaded })
	a.Go(ScreenLibrary)
	a.AppleKind("playlists")
	tt := ui.NewTester(a.View, 1280, 800)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.Frame()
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
	tt.Move(row.X+row.W/2, row.Y+row.H/2)
	tt.Advance(300 * time.Millisecond)
	tt.Frame()
	if _, ok := tt.Find("Download Paper Satellites"); !ok {
		t.Errorf("no download of a song of it: %q", tt.Texts())
	}
}

// A tile whose add was taken shows "in the queue" and, as a search tile's
// mark of a download under way does, opens the album's page when clicked.
func TestAnAppleTileInTheQueueOpensItsAlbum(t *testing.T) {
	a, run := demoApp(t)
	s := a.Store
	run(func() bool { return s.Loaded })
	a.Go(ScreenLibrary)
	tt := ui.NewTester(a.View, 1280, 800)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.Frame()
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
	tt.ClickAt(r.X+r.W/2, r.Y+r.H/2)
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
	a, run := demoApp(t)
	s := a.Store
	run(func() bool { return s.Loaded })
	a.Go(ScreenLibrary)
	tt := ui.NewTester(a.View, 1280, 800)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.Frame()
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
	tt.Frame()
	if _, ok := tt.Find("In Library: open it"); ok {
		t.Fatal("a part record shows the plain check")
	}
	r, ok := tt.Find("Salt & Static: 1 of 6 tracks downloaded, download the rest")
	if !ok {
		t.Fatalf("no partial mark on the tile: %q", tt.Texts())
	}
	tt.ClickAt(r.X+r.W/2, r.Y+r.H/2)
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
	a, run := demoApp(t)
	s := a.Store
	run(func() bool { return s.Loaded })
	a.Go(ScreenLibrary)
	tt := ui.NewTester(a.View, 1280, 800)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.Frame()
	run(func() bool { return s.Library.AppleStatus == store.SearchReady })
	it := appleItem(s, "Salt & Static")
	s.Library.Kept[it.CatalogID] = true
	s.Library.Marks[domain.ResourceRef{Kind: domain.ResourceAlbum, ID: it.CatalogID}] = &domain.ResourceMark{Kind: domain.ResourceAlbum, ID: it.CatalogID,
		State: domain.RecordComplete, TracksDone: 6, TracksWanted: 6, WantedAll: true}
	tt.Frame()
	r, ok := tt.Find("Salt & Static is in your library: download again")
	if !ok {
		t.Fatalf("no downloaded mark on the tile: %q", tt.Texts())
	}
	tt.ClickAt(r.X+r.W/2, r.Y+r.H/2)
	tt.Frame()
	if a.asking == nil || !a.asking.open {
		t.Errorf("a click on a downloaded album's mark asked nothing")
	}
}

// The Library is the Apple library: it marks the albums amdl keeps and adds
// the others, from the corner of a cover pointed at.
func TestTheLibraryAddsFromTheAppleLibrary(t *testing.T) {
	a, run := demoApp(t)
	s := a.Store
	run(func() bool { return s.Loaded })
	a.Go(ScreenLibrary)
	tt := ui.NewTester(a.View, 1280, 800)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.Frame()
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

// Switching between cached Library tabs (Albums, Playlists, Songs) with
// PageMotion enabled must not flash blank ground mid-transition (~60ms),
// must not snap a scrolled list back to Y=0 on exit or return, must keep
// scroll state across background async refreshes, and must smoothly fade in
// on an initial load from "reading" -> "list".
func TestLibraryTabSwitchNoFlashAndKeepsScroll(t *testing.T) {
	artIDs := []string{"920001", "920002", "920003", "920004", "920005", "920006", "920007", "920008"}
	makeItems := func(prefix string, n, offset int) []domain.AppleLibraryItem {
		out := make([]domain.AppleLibraryItem, n)
		for i := range n {
			id := strconv.Itoa(9100000 + offset*1000 + i)
			artID := artIDs[(i+offset*3)%len(artIDs)]
			out[i] = domain.AppleLibraryItem{
				ID:         prefix + "." + id,
				CatalogID:  id,
				URL:        "https://music.apple.com/us/album/x/" + id,
				Name:       fmt.Sprintf("%s %03d", prefix, i),
				ArtistName: fmt.Sprintf("Artist %d", i%10),
				ArtworkURL: demo.Address + "/art/" + artID + "/{w}x{h}bb.{f}",
			}
		}
		return out
	}
	albums := makeItems("Album", 60, 0)
	playlists := makeItems("Playlist", 40, 1)
	songs := makeItems("Song", 40, 2)

	songsGate := make(chan struct{})
	var gateMu sync.Mutex
	playlistsGate := make(chan struct{})
	close(playlistsGate)
	getGate := func(ch *chan struct{}) <-chan struct{} {
		gateMu.Lock()
		defer gateMu.Unlock()
		return *ch
	}
	pageOf := func(kind string, items []domain.AppleLibraryItem, gate *chan struct{}) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if gate != nil {
				<-getGate(gate)
			}
			q := r.URL.Query()
			off, _ := strconv.Atoi(q.Get("offset"))
			limit, _ := strconv.Atoi(q.Get("limit"))
			limit = min(max(limit, 1), 200)
			off = min(off, len(items))
			testkit.Reply(w, http.StatusOK, client.AppleLibraryPage{
				Kind:   kind,
				Items:  items[off:min(off+limit, len(items))],
				Total:  len(items),
				Offset: off,
			})
		}
	}

	a, run := demoOver(t, map[string]http.HandlerFunc{
		"GET /api/v1/apple-library/albums":    pageOf("albums", albums, nil),
		"GET /api/v1/apple-library/playlists": pageOf("playlists", playlists, &playlistsGate),
		"GET /api/v1/apple-library/songs":     pageOf("songs", songs, &songsGate),
	})
	a.Theme = "light"
	a.PageMotion = true
	s := a.Store
	run(func() bool { return s.Loaded })
	a.Go(ScreenLibrary)
	tt := ui.NewTester(a.View, 1280, 800)
	tt.SetScale(1)
	tt.Frame()
	run(func() bool { return s.Library.AppleStatus == store.SearchReady })
	// Wait for demo cover artwork to decode so luminance reflects real covers.
	run(func() bool {
		tt.Frame()
		for _, id := range artIDs {
			if a.Art.Get(demo.Address+"/art/"+id+"/{w}x{h}bb.{f}", 400) == nil {
				return false
			}
		}
		return true
	})
	tt.Advance(500 * time.Millisecond)

	meanLum := func(img *image.RGBA) float64 {
		var sum float64
		var cnt int
		for y := 150; y < 780; y += 4 {
			for x := 240; x < 1240; x += 4 {
				o := img.PixOffset(x, y)
				sum += 0.2126*float64(img.Pix[o]) + 0.7152*float64(img.Pix[o+1]) + 0.0722*float64(img.Pix[o+2])
				cnt++
			}
		}
		return sum / float64(cnt)
	}

	// Path 1 ("placeholder / reading -> ready"): first visit to Songs waits in
	// "reading", then fades in smoothly around ~60ms once items arrive.
	if err := tt.Click("Songs"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if s.Library.AppleStatus == store.SearchReady {
		t.Fatal("expected uncached Songs tab to wait in reading state")
	}
	emptyLum := meanLum(tt.Image())
	close(songsGate)
	run(func() bool { return s.Library.AppleStatus == store.SearchReady && s.Library.AppleKind == "songs" })
	tt.Frame()
	tt.Advance(60 * time.Millisecond)
	midSongImg := cloneRGBAForTest(tt.Image())
	tt.Advance(400 * time.Millisecond)
	settledSongImg := cloneRGBAForTest(tt.Image())
	songRect, ok := tt.Find("Song 000")
	if !ok {
		t.Fatalf("Song 000 not shown after Songs loaded: %q", tt.Texts())
	}
	if regionDiffPixels(midSongImg, settledSongImg, songRect) == 0 {
		t.Error("expected initial reading -> list load of Songs to still be fading in at ~60ms")
	}
	if emptyLum < 220 {
		t.Fatalf("unexpected non-light empty ground luminance %.1f", emptyLum)
	}

	// Populate Playlists cache, then scroll Playlists down by 90px.
	if err := tt.Click("Playlists"); err != nil {
		t.Fatal(err)
	}
	run(func() bool { return s.Library.AppleStatus == store.SearchReady && s.Library.AppleKind == "playlists" })
	tt.Advance(500 * time.Millisecond)
	tt.Scroll(700, 500, 0, 90)
	// Move pointer off tiles and let overlay scrollbar fade out so baseline
	// pixels reflect only the scrolled grid.
	tt.Move(10, 10)
	tt.Advance(1200 * time.Millisecond)
	scrolledPlaylists := cloneRGBAForTest(tt.Image())
	playlistsLum := meanLum(scrolledPlaylists)
	scrollKey := "apple-" + appleListKey(s.Library.AppleAccount, "playlists")
	if got := a.scrolls[scrollKey].Y; abs32(got-90) > 1 {
		t.Fatalf("expected Playlists scrolled to ~90px, got %.1f", got)
	}

	// Path 2 ("existing cached data -> switch + async refresh"):
	// Hold the background refresh for Playlists so we test both the live
	// crossfade switch and the later async refresh arriving over live content.
	gateMu.Lock()
	playlistsGate = make(chan struct{})
	gateMu.Unlock()

	contentRect := ui.Rect{X: 240, Y: 160, W: 980, H: 600}

	// Switch Playlists -> Albums (moving left: dir == -1): outgoing Playlists
	// unmounts immediately with zero overlap, Albums enters via the 140 ms
	// directional micro-slide, and Playlists keeps its Y=90 scroll position.
	if err := tt.Click("Albums"); err != nil {
		t.Fatal(err)
	}
	if !tt.HasText("Album 000") || tt.HasText("Playlist 000") {
		t.Fatalf("switch Playlists -> Albums should swap cleanly to Albums on click frame: %q", tt.Texts())
	}
	if a.lib.slide.dir != -1 || a.lib.slide.at.IsZero() {
		t.Fatalf("expected Playlists -> Albums to start leftward slide (dir=-1), got %+v", a.lib.slide)
	}
	tt.Advance(40 * time.Millisecond)
	midP2A := cloneRGBAForTest(tt.Image())
	if lum := meanLum(midP2A); lum > emptyLum-45 {
		t.Errorf("Playlists -> Albums flashed toward blank ground at 40ms (lum=%.1f, baseline=%.1f, empty=%.1f)", lum, playlistsLum, emptyLum)
	}
	if got := a.scrolls[scrollKey].Y; abs32(got-90) > 1 {
		t.Errorf("Playlists scroll drifted during switch: got %.1f, want 90", got)
	}
	run(func() bool { return s.Library.AppleStatus == store.SearchReady && s.Library.AppleKind == "albums" })
	tt.Advance(200 * time.Millisecond)
	settledAlbums := cloneRGBAForTest(tt.Image())
	if tt.HasText("Playlist 000") || !a.lib.slide.at.IsZero() {
		t.Fatalf("Playlists -> Albums slide failed to settle cleanly: slide=%+v texts=%q", a.lib.slide, tt.Texts())
	}
	if regionDiffPixels(midP2A, scrolledPlaylists, contentRect) == 0 || regionDiffPixels(midP2A, settledAlbums, contentRect) == 0 {
		t.Error("expected Playlists -> Albums at 40ms to be mid-slide before settling")
	}

	// Switch Albums -> Playlists (cached, with async refresh held open):
	// slides in from the right (dir == +1) without overlap and preserves Y=90 scroll.
	if err := tt.Click("Playlists"); err != nil {
		t.Fatal(err)
	}
	if !tt.HasText("Playlist 000") || tt.HasText("Album 000") {
		t.Fatalf("switch Albums -> Playlists should swap cleanly to Playlists on click frame: %q", tt.Texts())
	}
	if a.lib.slide.dir != 1 || a.lib.slide.at.IsZero() {
		t.Fatalf("expected Albums -> Playlists to start rightward slide (dir=+1), got %+v", a.lib.slide)
	}
	for _, dt := range []time.Duration{32 * time.Millisecond, 28 * time.Millisecond} {
		tt.Advance(dt)
		lum := meanLum(tt.Image())
		if lum > emptyLum-45 {
			t.Errorf("Albums -> Playlists flashed toward blank ground (lum=%.1f, baseline=%.1f, empty=%.1f)", lum, playlistsLum, emptyLum)
		}
		if got := a.scrolls[scrollKey].Y; abs32(got-90) > 1 {
			t.Errorf("Playlists scroll drifted mid-switch: got %.1f, want 90", got)
		}
	}
	tt.Advance(200 * time.Millisecond)
	if tt.HasText("Album 000") || !a.lib.slide.at.IsZero() {
		t.Fatalf("Albums -> Playlists slide stayed active after settling: slide=%+v texts=%q", a.lib.slide, tt.Texts())
	}

	// Release the background refresh ("existing local data -> async enrichment"):
	// pixels and scroll position remain steady (~60ms after refresh arrives).
	beforeRefresh := cloneRGBAForTest(tt.Image())
	close(playlistsGate)
	tt.Advance(60 * time.Millisecond)
	run(func() bool { return s.Library.AppleStatus == store.SearchReady })
	tt.Advance(60 * time.Millisecond)
	if got := a.scrolls[scrollKey].Y; abs32(got-90) > 1 {
		t.Errorf("Playlists scroll jumped after async refresh: got %.1f, want 90", got)
	}
	if lum := meanLum(tt.Image()); lum > playlistsLum+20 {
		t.Errorf("async refresh flashed toward blank ground: lum=%.1f, baseline=%.1f", lum, playlistsLum)
	}
	if diff := regionDiffPixels(beforeRefresh, tt.Image(), contentRect); diff != 0 {
		t.Errorf("unchanged async refresh altered %d content pixels", diff)
	}

	// ReduceMotion disables the directional slide and swaps immediately.
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	if err := tt.Click("Albums"); err != nil {
		t.Fatal(err)
	}
	if tt.HasText("Playlist 000") || !tt.HasText("Album 000") || !a.lib.slide.at.IsZero() {
		t.Fatalf("ReduceMotion switch started slide: slide=%+v texts=%q", a.lib.slide, tt.Texts())
	}
	tt.SetPreferences(ui.Preferences{})
	if err := tt.Click("Playlists"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(200 * time.Millisecond)

	// Switching tabs while a zero-match filter is active must clear the filter
	// and never flash "No matches" on the new tab.
	a.lib.filter = "no-such-item-anywhere"
	tt.Frame()
	if !tt.HasText("No matches for “no-such-item-anywhere”") {
		t.Fatalf("expected nomatch message before switching tabs: %q", tt.Texts())
	}
	if err := tt.Click("Albums"); err != nil {
		t.Fatal(err)
	}
	if tt.HasText("No matches") || !tt.HasText("Album 000") {
		t.Fatalf("switching tabs with active zero-match filter showed stale state: %q", tt.Texts())
	}
}

// Each Apple Music account keeps its own Library scroll position per kind.
func TestLibraryScrollStateIsScopedPerAccount(t *testing.T) {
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
	tt := ui.NewTester(a.View, 1280, 800)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.Frame()
	run(func() bool { return s.Library.AppleStatus == store.SearchReady && s.Library.AppleAccount == "cn" })
	tt.Frame()

	tt.Scroll(700, 500, 0, 120)
	tt.Frame()
	cnKey := "apple-" + appleListKey("cn", "playlists")
	jpKey := "apple-" + appleListKey("jp", "playlists")
	if got := a.scrolls[cnKey].Y; abs32(got-120) > 1 {
		t.Fatalf("expected CN playlists scrolled to ~120, got %.1f", got)
	}

	if err := tt.Click("Japan"); err != nil {
		t.Fatal(err)
	}
	run(func() bool { return s.Library.AppleStatus == store.SearchReady && s.Library.AppleAccount == "jp" })
	tt.Frame()
	if got := a.scrolls[jpKey].Y; got != 0 {
		t.Errorf("JP playlists inherited CN scroll offset: got %.1f, want 0", got)
	}
	if !tt.HasText("JP Playlist 000") {
		t.Errorf("JP playlists top item missing: %q", tt.Texts())
	}

	if err := tt.Click("China"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if got := a.scrolls[cnKey].Y; abs32(got-120) > 1 {
		t.Errorf("CN playlists lost its scroll offset after switching back: got %.1f, want 120", got)
	}
}

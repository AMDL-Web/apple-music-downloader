package ui

import (
	"fmt"
	"image"
	"image/png"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/testkit"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/demo"
	"amdl/internal/domain"
)

func switchMeanLum(img *image.RGBA, r ui.Rect) float64 {
	x0, y0 := max(0, int(r.X)), max(0, int(r.Y))
	x1, y1 := min(img.Bounds().Dx(), int(r.X+r.W)), min(img.Bounds().Dy(), int(r.Y+r.H))
	var sum float64
	var cnt int
	for y := y0; y < y1; y += 4 {
		for x := x0; x < x1; x += 4 {
			o := img.PixOffset(x, y)
			sum += 0.2126*float64(img.Pix[o]) + 0.7152*float64(img.Pix[o+1]) + 0.0722*float64(img.Pix[o+2])
			cnt++
		}
	}
	if cnt == 0 {
		return 0
	}
	return sum / float64(cnt)
}

func saveOptionalSwitchShot(t *testing.T, name string, tt *ui.Tester) {
	t.Helper()
	dir := os.Getenv("AMDL_SWITCH_SHOT_DIR")
	if dir == "" {
		return
	}
	prefix := os.Getenv("AMDL_SWITCH_SHOT_PREFIX")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(filepath.Join(dir, prefix+"_"+name+".png"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := png.Encode(f, tt.Image()); err != nil {
		t.Fatal(err)
	}
}

// Single-group search tab switches (Albums -> Playlists) and search region
// switches (Japan -> United States) both unmount outgoing content immediately
// (zero overlap) and animate the incoming view via the unified 140 ms
// directional micro-slide, and clicking a region capsule does not yank
// keyboard focus onto the search input field.
func TestSearchGroupAndRegionSwitchSlide(t *testing.T) {
	a, run := demoOver(t, map[string]http.HandlerFunc{
		"GET /api/v1/accounts": func(w http.ResponseWriter, r *http.Request) {
			testkit.Reply(w, http.StatusOK, map[string]any{"accounts": regionAccounts("us", "jp")})
		},
		"GET /api/v1/search": func(w http.ResponseWriter, r *http.Request) {
			sf := r.URL.Query().Get("storefront")
			if sf == "jp" {
				testkit.Reply(w, http.StatusOK, client.SearchResult{
					Albums: &client.HitGroup{Items: []client.SearchHit{
						{Type: "album", ID: "jp1", Name: "THE BOOK 3", ArtistName: "YOASOBI", ReleaseDate: "2023-10-04", ArtworkURL: demo.Address + "/art/920001/{w}x{h}bb.{f}"},
						{Type: "album", ID: "jp2", Name: "Idol", ArtistName: "YOASOBI", ReleaseDate: "2023-04-12", ArtworkURL: demo.Address + "/art/920002/{w}x{h}bb.{f}"},
						{Type: "album", ID: "jp3", Name: "THE BOOK 2", ArtistName: "YOASOBI", ReleaseDate: "2021-12-01", ArtworkURL: demo.Address + "/art/920003/{w}x{h}bb.{f}"},
						{Type: "album", ID: "jp4", Name: "UNDEAD", ArtistName: "YOASOBI", ReleaseDate: "2024-07-01", ArtworkURL: demo.Address + "/art/920004/{w}x{h}bb.{f}"},
						{Type: "album", ID: "jp5", Name: "Gunjou", ArtistName: "YOASOBI", ReleaseDate: "2020-09-01", ArtworkURL: demo.Address + "/art/920005/{w}x{h}bb.{f}"},
					}},
					Playlists: &client.HitGroup{Items: []client.SearchHit{
						{Type: "playlist", ID: "pl1", Name: "YOASOBI Essentials", ArtistName: "Apple Music", ArtworkURL: demo.Address + "/art/920006/{w}x{h}bb.{f}"},
						{Type: "playlist", ID: "pl2", Name: "J-Pop Hits", ArtistName: "Apple Music", ArtworkURL: demo.Address + "/art/920007/{w}x{h}bb.{f}"},
						{Type: "playlist", ID: "pl3", Name: "Anime Soundtracks", ArtistName: "Apple Music", ArtworkURL: demo.Address + "/art/920008/{w}x{h}bb.{f}"},
					}},
				})
				return
			}
			testkit.Reply(w, http.StatusOK, client.SearchResult{
				Albums: &client.HitGroup{Items: []client.SearchHit{
					{Type: "album", ID: "us1", Name: "E-SIDE 3", ArtistName: "YOASOBI", ReleaseDate: "2024-04-12", ArtworkURL: demo.Address + "/art/920006/{w}x{h}bb.{f}"},
					{Type: "album", ID: "us2", Name: "E-SIDE 2", ArtistName: "YOASOBI", ReleaseDate: "2022-11-18", ArtworkURL: demo.Address + "/art/920007/{w}x{h}bb.{f}"},
					{Type: "album", ID: "us3", Name: "E-SIDE", ArtistName: "YOASOBI", ReleaseDate: "2021-11-12", ArtworkURL: demo.Address + "/art/920008/{w}x{h}bb.{f}"},
					{Type: "album", ID: "us4", Name: "Into The Night", ArtistName: "YOASOBI", ReleaseDate: "2021-07-02", ArtworkURL: demo.Address + "/art/920002/{w}x{h}bb.{f}"},
					{Type: "album", ID: "us5", Name: "Biri-Biri", ArtistName: "YOASOBI", ReleaseDate: "2023-11-18", ArtworkURL: demo.Address + "/art/920004/{w}x{h}bb.{f}"},
				}},
				Playlists: &client.HitGroup{Items: []client.SearchHit{
					{Type: "playlist", ID: "pl1", Name: "YOASOBI Essentials", ArtistName: "Apple Music", ArtworkURL: demo.Address + "/art/920006/{w}x{h}bb.{f}"},
					{Type: "playlist", ID: "pl2", Name: "J-Pop Hits", ArtistName: "Apple Music", ArtworkURL: demo.Address + "/art/920007/{w}x{h}bb.{f}"},
					{Type: "playlist", ID: "pl3", Name: "Anime Soundtracks", ArtistName: "Apple Music", ArtworkURL: demo.Address + "/art/920008/{w}x{h}bb.{f}"},
				}},
			})
		},
	})
	a.Theme, a.PageMotion = "light", true
	s := a.Store
	run(func() bool { return s.Loaded })
	s.Server.Accounts = regionAccounts("us", "jp")
	s.SetOmniText("yoasobi")
	tt := ui.NewTester(a.View, 1280, 800)
	tt.SetScale(1)
	tt.Frame()
	run(func() bool { tt.Frame(); return s.Search.Status == store.SearchReady && s.Search.Result != nil })
	// Warm JP cache and decode artwork.
	s.SetSearchRegion("jp")
	run(func() bool { tt.Frame(); return s.Search.Status == store.SearchReady && !s.Search.Stale })
	tt.Advance(400 * time.Millisecond)
	run(func() bool {
		tt.Frame()
		for _, id := range []string{"920001", "920002", "920003", "920004", "920005", "920006", "920007", "920008"} {
			if a.Art.Get(demo.Address+"/art/"+id+"/{w}x{h}bb.{f}", 400) == nil {
				return false
			}
		}
		return true
	})
	a.focusGroup("albums")
	tt.Advance(500 * time.Millisecond)

	gridRect := ui.Rect{X: 240, Y: 210, W: 980, H: 260}
	jpAlbumsImg := cloneRGBAForTest(tt.Image())

	// 1. Single-group switch: Albums -> Playlists (moving right: dir == +1).
	// Outgoing Albums unmounts immediately (no overlap), @40ms is mid-slide,
	// and settles after switchSlideDuration.
	if err := tt.Click("Playlists"); err != nil {
		t.Fatal(err)
	}
	if a.searchSlide.slide.dir != 1 || a.searchSlide.slide.at.IsZero() {
		t.Fatalf("expected Albums -> Playlists to start rightward slide (dir=+1), got %+v", a.searchSlide.slide)
	}
	if tt.HasText("THE BOOK 3") || !tt.HasText("YOASOBI Essentials") {
		t.Fatalf("expected outgoing Albums unmounted immediately with Playlists live, got %q", tt.Texts())
	}
	tt.Advance(40 * time.Millisecond)
	midTabImg := cloneRGBAForTest(tt.Image())
	saveOptionalSwitchShot(t, "search_tabs_40ms", tt)
	tt.Advance(200 * time.Millisecond)
	settledPlaylistsImg := cloneRGBAForTest(tt.Image())
	if !a.searchSlide.slide.at.IsZero() {
		t.Fatal("expected search slide to settle after switchSlideDuration")
	}
	settledPlaylistsLum := switchMeanLum(settledPlaylistsImg, gridRect)
	if lum := switchMeanLum(midTabImg, gridRect); lum > settledPlaylistsLum+25 {
		t.Errorf("Albums -> Playlists flashed toward blank white at 40ms (lum=%.1f, settled=%.1f)", lum, settledPlaylistsLum)
	}
	if regionDiffPixels(midTabImg, jpAlbumsImg, gridRect) == 0 || regionDiffPixels(midTabImg, settledPlaylistsImg, gridRect) == 0 {
		t.Error("expected Albums -> Playlists at 40ms to be mid-slide before settling")
	}

	// 2. Cached region switch: Japan -> United States (moving left: dir == -1)
	// slides cleanly without overlap and does not steal focus back to search field.
	if err := tt.Click("Albums"); err != nil {
		t.Fatal(err)
	}
	if a.searchSlide.slide.dir != -1 {
		t.Fatalf("expected Playlists -> Albums to start leftward slide (dir=-1), got %+v", a.searchSlide.slide)
	}
	tt.Advance(250 * time.Millisecond)
	jpBeforeRegion := cloneRGBAForTest(tt.Image())
	if err := tt.Click("United States"); err != nil {
		t.Fatal(err)
	}
	if tt.Focused(fieldLabel) {
		t.Error("clicking region capsule unexpectedly stole keyboard focus to search field")
	}
	if a.searchSlide.slide.dir != -1 || a.searchSlide.slide.at.IsZero() {
		t.Fatalf("expected cached region switch Japan -> United States to start leftward slide (dir=-1), got %+v", a.searchSlide.slide)
	}
	if tt.HasText("THE BOOK 3") || !tt.HasText("E-SIDE 3") {
		t.Fatalf("expected Japan results unmounted immediately with US results live, got %q", tt.Texts())
	}
	tt.Advance(40 * time.Millisecond)
	midRegionImg := cloneRGBAForTest(tt.Image())
	saveOptionalSwitchShot(t, "search_region_40ms", tt)
	tt.Advance(200 * time.Millisecond)
	settledUSImg := cloneRGBAForTest(tt.Image())
	if !a.searchSlide.slide.at.IsZero() {
		t.Fatal("expected region slide to settle after switchSlideDuration")
	}
	if regionDiffPixels(midRegionImg, jpBeforeRegion, gridRect) == 0 || regionDiffPixels(midRegionImg, settledUSImg, gridRect) == 0 {
		t.Error("expected region switch at 40ms to be mid-slide rather than a 0ms hard cut")
	}

	// 3. ReduceMotion disables the directional slide and swaps immediately.
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	if err := tt.Click("Playlists"); err != nil {
		t.Fatal(err)
	}
	if !a.searchSlide.slide.at.IsZero() || !tt.HasText("YOASOBI Essentials") {
		t.Fatalf("ReduceMotion started slide or missed target: slide=%+v texts=%q", a.searchSlide.slide, tt.Texts())
	}
}

// Queue filter tabs enter via the unified 140 ms directional micro-slide
// without overlapping old content or losing per-tab scroll offsets.
func TestQueueTabSwitchSlideAndPerTabScroll(t *testing.T) {
	a, run := demoApp(t)
	a.Theme, a.PageMotion = "light", true
	a.Go(ScreenQueue)
	run(func() bool { return a.Store.Loaded })
	tt := ui.NewTester(a.View, 1280, 800)
	tt.SetScale(1)
	tt.Advance(500 * time.Millisecond)

	doneTab := locales.QueueTabDone(fmt.Sprint(a.Store.QueueCount(store.TabDone)))
	// Warm Done tab.
	if err := tt.Click(doneTab); err != nil {
		t.Fatal(err)
	}
	run(func() bool { tt.Frame(); return a.Store.Queue.List(store.TabDone).Status == store.SearchReady })
	tt.Advance(300 * time.Millisecond)
	if err := tt.Click(locales.QueueTabAll()); err != nil {
		t.Fatal(err)
	}
	tt.Advance(300 * time.Millisecond)

	listRect := ui.Rect{X: 240, Y: 430, W: 980, H: 340}
	allSettled := cloneRGBAForTest(tt.Image())
	allLum := switchMeanLum(allSettled, listRect)

	// Switch All -> Done (moving right: dir == +1) @40ms: mid-slide without blank-ground flash.
	if err := tt.Click(doneTab); err != nil {
		t.Fatal(err)
	}
	if a.qf.slide.dir != 1 || a.qf.slide.at.IsZero() {
		t.Fatalf("expected Queue tab switch All -> Done to start rightward slide, got %+v", a.qf.slide)
	}
	tt.Advance(40 * time.Millisecond)
	midQueueImg := cloneRGBAForTest(tt.Image())
	saveOptionalSwitchShot(t, "queue_tabs_40ms", tt)
	if lum := switchMeanLum(midQueueImg, listRect); lum > allLum+25 {
		t.Errorf("Queue All -> Done flashed toward blank ground at 40ms (lum=%.1f, baseline=%.1f)", lum, allLum)
	}
	tt.Advance(200 * time.Millisecond)
	doneSettled := cloneRGBAForTest(tt.Image())
	if !a.qf.slide.at.IsZero() {
		t.Fatal("expected Queue slide to settle after switchSlideDuration")
	}
	if regionDiffPixels(midQueueImg, allSettled, listRect) == 0 || regionDiffPixels(midQueueImg, doneSettled, listRect) == 0 {
		t.Error("expected Queue All -> Done at 40ms to be mid-slide")
	}

	// Verify independent per-tab scroll keys exist.
	if a.scrolls[queueScrollKey(store.TabAll)] == nil || a.scrolls[queueScrollKey(store.TabDone)] == nil {
		t.Fatalf("expected separate scroll states per queue tab: keys=%v", a.scrolls)
	}
}

// Artist shelf switches slide directionally on cached switches without overlap,
// restore Title Case on the download action button ("Download All", "Download
// Albums"), and avoid flashing a 50% dim on fast uncached switches.
func TestArtistShelfSlideAndDownloadTitleCase(t *testing.T) {
	artist := client.SearchHit{Type: "artist", ID: "9", Name: "YOASOBI", Genre: "J-Pop", URL: "https://music.apple.com/jp/artist/yoasobi/9", ArtworkURL: demo.Address + "/art/920001/{w}x{h}bb.{f}"}
	a, run := demoOver(t, map[string]http.HandlerFunc{
		"GET /api/v1/artists/9/albums": func(w http.ResponseWriter, r *http.Request) {
			inc := r.URL.Query().Get("include")
			if inc == "" {
				inc = domain.ArtistIncludeAll
			}
			items := []client.SearchHit{
				{Type: "album", ID: "90", Name: "THE BOOK 3", ArtistName: "YOASOBI", ReleaseDate: "2023-10-04", ArtworkURL: demo.Address + "/art/920001/{w}x{h}bb.{f}"},
				{Type: "album", ID: "91", Name: "THE BOOK 2", ArtistName: "YOASOBI", ReleaseDate: "2021-12-01", ArtworkURL: demo.Address + "/art/920003/{w}x{h}bb.{f}"},
			}
			if inc == domain.ArtistIncludeAlbums {
				items = []client.SearchHit{
					{Type: "album", ID: "92", Name: "THE BOOK", ArtistName: "YOASOBI", ReleaseDate: "2021-01-06", ArtworkURL: demo.Address + "/art/920005/{w}x{h}bb.{f}"},
				}
			}
			testkit.Reply(w, http.StatusOK, client.ArtistAlbums{
				Storefront:   "jp",
				Artist:       artist,
				Include:      inc,
				PrimaryTotal: 73,
				Sections: []client.ArtistSection{
					{ID: domain.ArtistIncludeAlbums, Label: "Albums", Count: 6},
					{ID: domain.ArtistIncludeSingles, Label: "Singles & EPs", Count: 60},
					{ID: domain.ArtistIncludeLive, Label: "Live", Count: 6},
				},
				Albums: client.HitGroup{Items: items},
			})
		},
	})
	a.Theme, a.PageMotion = "light", true
	s := a.Store
	run(func() bool { return s.Loaded })
	s.SetOmniText("yoasobi")
	s.WantSearch("yoasobi")
	s.OpenArtistHit(artist)
	run(func() bool { return s.Search.Artist.Status == store.SearchReady })

	tt := ui.NewTester(a.View, 1280, 800)
	tt.SetScale(1)
	run(func() bool {
		tt.Frame()
		for _, id := range []string{"920001", "920003", "920005"} {
			if a.Art.Get(demo.Address+"/art/"+id+"/{w}x{h}bb.{f}", 400) == nil {
				return false
			}
		}
		return true
	})
	tt.Advance(1500 * time.Millisecond)

	if !tt.HasText("Download All") {
		t.Fatalf("expected 'Download All' on All shelf, got %q", tt.Texts())
	}
	saveOptionalSwitchShot(t, "artist_all", tt)

	// Switch All -> Albums (uncached): should not immediately dim before waited()
	// and should crossfade once Albums arrives.
	gridRect := ui.Rect{X: 240, Y: 330, W: 760, H: 260}
	allBeforeUncached := cloneRGBAForTest(tt.Image())
	if err := tt.Click("Albums"); err != nil {
		t.Fatal(err)
	}
	if s.Search.Artist.Switching {
		// Immediate frame before waited() threshold must not flash 50% dim.
		if diff := regionDiffPixels(allBeforeUncached, tt.Image(), gridRect); diff != 0 {
			t.Errorf("uncached artist shelf switch altered %d grid pixels immediately before waited()", diff)
		}
	}
	run(func() bool {
		tt.Frame()
		return s.Search.Artist.Include == domain.ArtistIncludeAlbums && !s.Search.Artist.Switching
	})
	tt.Advance(400 * time.Millisecond)
	if !tt.HasText("Download Albums") {
		t.Fatalf("expected 'Download Albums' on Albums shelf, got %q", tt.Texts())
	}
	saveOptionalSwitchShot(t, "artist_albums", tt)

	// Return to All (ensuring both All and Albums are cached under the settled storefront).
	if err := tt.Click("All"); err != nil {
		t.Fatal(err)
	}
	run(func() bool {
		tt.Frame()
		return s.Search.Artist.Include == domain.ArtistIncludeAll && !s.Search.Artist.Switching
	})
	tt.Advance(400 * time.Millisecond)

	// Cached switch All -> Albums (moving right: dir == +1) @40ms slides smoothly
	// without overlapping All's tiles.
	allSettled := cloneRGBAForTest(tt.Image())
	if err := tt.Click("Albums"); err != nil {
		t.Fatal(err)
	}
	if a.artistSlide.slide.dir != 1 || a.artistSlide.slide.at.IsZero() {
		t.Fatalf("expected cached artist shelf switch All -> Albums to start rightward slide: slide=%+v include=%q switching=%v",
			a.artistSlide.slide, s.Search.Artist.Include, s.Search.Artist.Switching)
	}
	if tt.HasText("THE BOOK 3") || !tt.HasText("THE BOOK") {
		t.Fatalf("expected All shelf unmounted immediately with Albums shelf live, got %q", tt.Texts())
	}
	tt.Advance(40 * time.Millisecond)
	midArtistImg := cloneRGBAForTest(tt.Image())
	saveOptionalSwitchShot(t, "artist_shelf_40ms", tt)
	tt.Advance(200 * time.Millisecond)
	albumsSettled := cloneRGBAForTest(tt.Image())
	if !a.artistSlide.slide.at.IsZero() {
		t.Fatal("expected artist shelf slide to settle after switchSlideDuration")
	}
	if regionDiffPixels(midArtistImg, allSettled, gridRect) == 0 || regionDiffPixels(midArtistImg, albumsSettled, gridRect) == 0 {
		t.Error("expected artist shelf switch at 40ms to be mid-slide")
	}
}

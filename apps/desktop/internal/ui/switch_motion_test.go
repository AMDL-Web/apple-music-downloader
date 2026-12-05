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
// switches (Japan -> United States) both dissolve via the unified 160 ms
// crossfade without flashing blank ground or snapping at 0 ms, and clicking a
// region capsule does not yank keyboard focus onto the search input field.
func TestSearchGroupAndRegionSwitchCrossfade(t *testing.T) {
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
	jpAlbumsLum := switchMeanLum(jpAlbumsImg, gridRect)

	// 1. Single-group switch: Albums -> Playlists @60ms dissolves cleanly (no white trough).
	if err := tt.Click("Playlists"); err != nil {
		t.Fatal(err)
	}
	if a.searchCF.leave == nil {
		t.Fatal("expected single-group switch Albums -> Playlists to mount crossfade underlay")
	}
	tt.Advance(60 * time.Millisecond)
	midTabImg := cloneRGBAForTest(tt.Image())
	saveOptionalSwitchShot(t, "search_tabs_60ms", tt)
	if lum := switchMeanLum(midTabImg, gridRect); lum > jpAlbumsLum+45 {
		t.Errorf("Albums -> Playlists flashed toward blank white at 60ms (lum=%.1f, baseline=%.1f)", lum, jpAlbumsLum)
	}
	tt.Advance(250 * time.Millisecond)
	settledPlaylistsImg := cloneRGBAForTest(tt.Image())
	if a.searchCF.leave != nil {
		t.Fatal("expected Albums underlay to unmount after switchCrossfade")
	}
	if regionDiffPixels(midTabImg, jpAlbumsImg, gridRect) == 0 || regionDiffPixels(midTabImg, settledPlaylistsImg, gridRect) == 0 {
		t.Error("expected Albums -> Playlists at 60ms to be mid-crossfade between Albums and Playlists")
	}

	// 2. Cached region switch: Japan -> United States @60ms crossfades (not 0ms hard cut)
	// and does not steal focus back to the search input.
	if err := tt.Click("Albums"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(400 * time.Millisecond)
	jpBeforeRegion := cloneRGBAForTest(tt.Image())
	if err := tt.Click("United States"); err != nil {
		t.Fatal(err)
	}
	if tt.Focused(fieldLabel) {
		t.Error("clicking region capsule unexpectedly stole keyboard focus to search field")
	}
	if a.searchCF.leave == nil {
		t.Fatal("expected cached region switch Japan -> United States to mount crossfade underlay")
	}
	tt.Advance(60 * time.Millisecond)
	midRegionImg := cloneRGBAForTest(tt.Image())
	saveOptionalSwitchShot(t, "search_region_60ms", tt)
	tt.Advance(250 * time.Millisecond)
	settledUSImg := cloneRGBAForTest(tt.Image())
	if a.searchCF.leave != nil {
		t.Fatal("expected Japan region underlay to unmount after switchCrossfade")
	}
	if regionDiffPixels(midRegionImg, jpBeforeRegion, gridRect) == 0 || regionDiffPixels(midRegionImg, settledUSImg, gridRect) == 0 {
		t.Error("expected region switch at 60ms to be mid-crossfade rather than a 0ms hard cut")
	}

	// 3. ReduceMotion disables the crossfade underlay and swaps immediately.
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	if err := tt.Click("Playlists"); err != nil {
		t.Fatal(err)
	}
	if a.searchCF.leave != nil || !tt.HasText("YOASOBI Essentials") {
		t.Fatalf("ReduceMotion mounted crossfade underlay or missed target: leave=%v texts=%q", a.searchCF.leave != nil, tt.Texts())
	}
}

// Queue filter tabs dissolve via the unified 160 ms live-underlay crossfade
// without flashing blank ground or losing per-tab scroll offsets.
func TestQueueTabSwitchCrossfadeAndPerTabScroll(t *testing.T) {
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
	tt.Advance(400 * time.Millisecond)
	if err := tt.Click(locales.QueueTabAll()); err != nil {
		t.Fatal(err)
	}
	tt.Advance(400 * time.Millisecond)

	listRect := ui.Rect{X: 240, Y: 430, W: 980, H: 340}
	allSettled := cloneRGBAForTest(tt.Image())
	allLum := switchMeanLum(allSettled, listRect)

	// Switch All -> Done @60ms: mid-crossfade without blank-ground flash.
	if err := tt.Click(doneTab); err != nil {
		t.Fatal(err)
	}
	if a.qf.leave == nil {
		t.Fatal("expected Queue tab switch All -> Done to mount crossfade underlay")
	}
	tt.Advance(60 * time.Millisecond)
	midQueueImg := cloneRGBAForTest(tt.Image())
	saveOptionalSwitchShot(t, "queue_tabs_60ms", tt)
	if lum := switchMeanLum(midQueueImg, listRect); lum > allLum+25 {
		t.Errorf("Queue All -> Done flashed toward blank ground at 60ms (lum=%.1f, baseline=%.1f)", lum, allLum)
	}
	tt.Advance(250 * time.Millisecond)
	doneSettled := cloneRGBAForTest(tt.Image())
	if a.qf.leave != nil {
		t.Fatal("expected Queue underlay to unmount after switchCrossfade")
	}
	if regionDiffPixels(midQueueImg, allSettled, listRect) == 0 || regionDiffPixels(midQueueImg, doneSettled, listRect) == 0 {
		t.Error("expected Queue All -> Done at 60ms to be mid-crossfade")
	}

	// Verify independent per-tab scroll keys exist.
	if a.scrolls[queueScrollKey(store.TabAll)] == nil || a.scrolls[queueScrollKey(store.TabDone)] == nil {
		t.Fatalf("expected separate scroll states per queue tab: keys=%v", a.scrolls)
	}
}

// Artist shelf switches crossfade cleanly on cached switches, restore Title
// Case on the download action button ("Download All", "Download Albums"), and
// avoid flashing a 50% dim on fast uncached switches.
func TestArtistShelfCrossfadeAndDownloadTitleCase(t *testing.T) {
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

	// Cached switch All -> Albums @60ms crossfades smoothly without a hard cut.
	allSettled := cloneRGBAForTest(tt.Image())
	if err := tt.Click("Albums"); err != nil {
		t.Fatal(err)
	}
	if a.artistCF.leave == nil {
		t.Fatalf("expected cached artist shelf switch All -> Albums to mount crossfade underlay: include=%q switching=%v",
			s.Search.Artist.Include, s.Search.Artist.Switching)
	}
	tt.Advance(60 * time.Millisecond)
	midArtistImg := cloneRGBAForTest(tt.Image())
	saveOptionalSwitchShot(t, "artist_shelf_60ms", tt)
	tt.Advance(250 * time.Millisecond)
	albumsSettled := cloneRGBAForTest(tt.Image())
	if a.artistCF.leave != nil {
		t.Fatal("expected artist shelf underlay to unmount after switchCrossfade")
	}
	if regionDiffPixels(midArtistImg, allSettled, gridRect) == 0 || regionDiffPixels(midArtistImg, albumsSettled, gridRect) == 0 {
		t.Error("expected artist shelf switch at 60ms to be mid-crossfade")
	}
}

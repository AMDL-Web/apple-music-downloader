package ui

import (
	"net/http"
	"slices"
	"sync"
	"testing"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/testkit"
	"amdl/internal/client"
	"amdl/internal/domain"
)

func TestSidebarSettingsItemOpensSettings(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())
	a.Screen = ScreenHome
	tt := ui.NewTester(a.View, 1280, 800)
	tt.Frame()
	if err := tt.Click("Settings"); err != nil {
		t.Fatalf("click sidebar Settings: %v", err)
	}
	tt.Frame()
	if a.Screen != ScreenSettings {
		t.Fatalf("screen = %v, want ScreenSettings", a.Screen)
	}
}

func TestSinglePastedLinkEnterDoesNotSplitURL(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())
	a.Screen = ScreenHome
	url := "https://music.apple.com/cn/album/1739659134"
	a.Store.SetOmniText(url)
	a.Store.Omni.Links[0].State = store.LinkReady
	a.Store.Omni.Links[0].Lookup = client.Lookup{
		Type: "album", ID: "1739659134", Title: "Test Album", Storefront: "cn", TrackCount: 10,
		Resource: &domain.ResourceMark{Kind: domain.ResourceAlbum, ID: "1739659134", State: domain.RecordComplete, TracksDone: 10, TracksWanted: 10, WantedAll: true},
	}
	tt := ui.NewTester(a.View, 1280, 800)
	a.FocusField()
	tt.Frame()
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if a.Store.Omni.Text != url {
		t.Fatalf("Enter mutated single link text to %q, want %q", a.Store.Omni.Text, url)
	}
	// Clicking the held "In your library" pill opens the album page.
	if err := tt.Click("Open Test Album in library"); err != nil {
		t.Fatalf("click held link pill: %v", err)
	}
	tt.Frame()
	if a.Screen != ScreenAlbum || a.Store.Search.Album.ID != "1739659134" {
		t.Fatalf("after clicking held pill: screen=%v albumID=%q", a.Screen, a.Store.Search.Album.ID)
	}
}

func TestSearchPartialBadgeAndClickableSongCard(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())
	a.Screen = ScreenHome
	s := a.Store
	s.SetOmniText("yoasobi")
	s.WantSearch("yoasobi")
	partialAlbum := client.SearchHit{
		Type: "album", ID: "100", Name: "THE BOOK", ArtistName: "YOASOBI", TrackCount: 9,
		Resource: &domain.ResourceMark{Kind: domain.ResourceAlbum, ID: "100", State: domain.RecordPartial, TracksDone: 2, TracksWanted: 9, WantedAll: true},
	}
	song := client.SearchHit{
		Type: "song", ID: "200", Name: "Idol", ArtistName: "YOASOBI", AlbumName: "Idol - Single",
		DurationMS: 213000, URL: "https://music.apple.com/cn/album/idol-single/1680744348?i=200",
	}
	s.Search.Result = &client.SearchResult{
		Albums: &client.HitGroup{Items: []client.SearchHit{partialAlbum}},
		Songs:  &client.HitGroup{Items: []client.SearchHit{song}},
	}
	s.Search.Status = store.SearchReady
	tt := ui.NewTester(a.View, 1280, 800)
	tt.Frame()
	r, ok := tt.Find("2/9")
	if !ok {
		t.Errorf("partial album tile does not show 2/9 fraction badge: %q", tt.Texts())
	} else if r.W < 20 {
		t.Errorf("partial badge width = %v, looks clipped", r.W)
	}
	if !tt.HasText("3:33") {
		t.Errorf("song card missing duration 3:33: %q", tt.Texts())
	}
	if err := tt.Click("Open Idol"); err != nil {
		t.Fatalf("click song card: %v", err)
	}
	tt.Frame()
	if a.Screen != ScreenAlbum || a.Store.Search.Album.ID != "1680744348" {
		t.Fatalf("clicking song card navigated to screen=%v albumID=%q, want album 1680744348", a.Screen, a.Store.Search.Album.ID)
	}
}

func TestAlbumPageCopyLinkAndArtistJump(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, act := newTestApp(remoteSettings())
	hit := client.SearchHit{
		Type: "album", ID: "123", Name: "Elma", ArtistName: "Yorushika", ArtistID: "123456789",
		URL: "https://music.apple.com/cn/album/elma/123",
	}
	a.OpenAlbum(hit)
	a.Store.Search.Album.Status = store.SearchReady
	a.Store.Search.Album.Album = client.Album{
		Storefront: "cn", ID: "123", Title: "Elma", ArtistName: "Yorushika", ArtistID: "123456789",
		ArtistURL: "https://music.apple.com/cn/artist/yorushika/123456789",
		Tracks:    []client.AlbumTrack{{ID: "t1", TrackNumber: 1, Name: "Track 1", URL: "https://music.apple.com/cn/song/t1"}},
	}
	tt := ui.NewTester(a.View, 1280, 800)
	tt.Frame()
	if err := tt.Click("Copy link"); err != nil {
		t.Fatalf("click Copy link: %v", err)
	}
	tt.Frame()
	if act.copied != hit.URL {
		t.Errorf("copied = %q, want %q", act.copied, hit.URL)
	}
	if _, ok := tt.Find("Search Yorushika"); ok {
		t.Fatal("artist button still labeled 'Search Yorushika'; expected 'Open Yorushika'")
	}
	if err := tt.Click("Open Yorushika"); err != nil {
		t.Fatalf("click artist name: %v", err)
	}
	tt.Frame()
	if a.Screen != ScreenHome || a.Store.Search.Artist.ID != "123456789" {
		t.Errorf("after artist click: screen=%v artistID=%q, want ScreenHome and 123456789", a.Screen, a.Store.Search.Artist.ID)
	}
	if a.Store.Omni.Text != "" || a.Store.Search.Term != "" {
		t.Errorf("artist click unexpectedly populated search: omni=%q term=%q", a.Store.Omni.Text, a.Store.Search.Term)
	}
}

// Clicking an artist on an album page must navigate directly by exact Apple
// Music catalog artist ID (distinguishing e.g. LiSA 573943518 from LISA
// 1583908668) without running a name search.
func TestAlbumPageArtistJumpDistinguishesSameNameArtistsByID(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	var mu sync.Mutex
	var searchCalls int
	var artistPaths []string
	var artistStorefronts []string
	lisa := client.SearchHit{
		Type: "artist", ID: "573943518", Name: "LiSA", Genre: "Anime",
		URL: "https://music.apple.com/us/artist/lisa/573943518",
	}
	a, run := demoOver(t, map[string]http.HandlerFunc{
		"GET /api/v1/search": func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			searchCalls++
			mu.Unlock()
			testkit.Reply(w, http.StatusOK, client.SearchResult{Term: r.URL.Query().Get("term"), Storefront: "us"})
		},
		"GET /api/v1/artists/573943518/albums": func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			artistPaths = append(artistPaths, r.URL.Path)
			artistStorefronts = append(artistStorefronts, r.URL.Query().Get("storefront"))
			mu.Unlock()
			testkit.Reply(w, http.StatusOK, client.ArtistAlbums{
				Storefront:   "us",
				Artist:       lisa,
				Include:      domain.ArtistIncludeAll,
				PrimaryTotal: 1,
				Sections:     []client.ArtistSection{{ID: domain.ArtistIncludeAlbums, Label: "Albums", Count: 1}},
				Albums: client.HitGroup{Items: []client.SearchHit{{
					Type: "album", ID: "1538286722", Name: "LEO-NiNE", ArtistName: "LiSA", ArtistID: "573943518",
				}}},
			})
		},
	})
	a.OpenAlbum(client.SearchHit{
		Type: "album", ID: "1538286722", Name: "LEO-NiNE", ArtistName: "LiSA",
		URL: "https://music.apple.com/us/album/leo-nine/1538286722",
	})
	a.Store.Search.Album.Status = store.SearchReady
	a.Store.Search.Album.Album = client.Album{
		Storefront: "us", ID: "1538286722", Title: "LEO-NiNE", ArtistName: "LiSA",
		ArtistID: "573943518", ArtistURL: "https://music.apple.com/us/artist/lisa/573943518",
		Tracks: []client.AlbumTrack{{ID: "t1", TrackNumber: 1, Name: "Gurenge", ArtistName: "LiSA"}},
	}
	tt := ui.NewTester(a.View, 1280, 800)
	tt.Frame()
	if err := tt.Click("Open LiSA"); err != nil {
		t.Fatalf("click Open LiSA: %v in %q", err, tt.Texts())
	}
	run(func() bool { return a.Store.Search.Artist.Status == store.SearchReady })
	tt.Frame()

	mu.Lock()
	gotSearch, gotPaths, gotSFs := searchCalls, slices.Clone(artistPaths), slices.Clone(artistStorefronts)
	mu.Unlock()
	if gotSearch != 0 {
		t.Fatalf("search calls = %d, want 0 (must open artist directly by ID)", gotSearch)
	}
	if !slices.Equal(gotPaths, []string{"/api/v1/artists/573943518/albums"}) {
		t.Fatalf("artist paths = %v, want [/api/v1/artists/573943518/albums]", gotPaths)
	}
	if !slices.Equal(gotSFs, []string{"us"}) {
		t.Fatalf("artist storefronts = %v, want [us]", gotSFs)
	}
	if !tt.HasText("LEO-NiNE") || !tt.HasText("Home") {
		t.Fatalf("expected artist page with Home back button, got %q", tt.Texts())
	}
	// Escape closes the direct artist view back to Home cleanly.
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if a.Store.Search.Artist.ID != "" {
		t.Fatalf("after Escape: artist ID = %q, want empty", a.Store.Search.Artist.ID)
	}
}

// Compilations ("Various Artists") have no single catalog artist ID, so the
// artist label stays plain text instead of falling back to an ambiguous search.
func TestAlbumPageArtistWithoutIDIsNotClickable(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())
	a.OpenAlbum(client.SearchHit{
		Type: "album", ID: "1440812619", Name: "NOW That's What I Call Disney 3", ArtistName: "Various Artists",
		URL: "https://music.apple.com/us/album/1440812619",
	})
	a.Store.Search.Album.Status = store.SearchReady
	a.Store.Search.Album.Album = client.Album{
		Storefront: "us", ID: "1440812619", Title: "NOW That's What I Call Disney 3", ArtistName: "Various Artists",
	}
	tt := ui.NewTester(a.View, 1280, 800)
	tt.Frame()
	if _, ok := tt.Find("Open Various Artists"); ok {
		t.Fatal("compilation album without artist ID should not render an Open button")
	}
	if _, ok := tt.Find("Search Various Artists"); ok {
		t.Fatal("compilation album without artist ID should not render a Search button")
	}
	if !tt.HasText("Various Artists") {
		t.Fatalf("missing plain artist label in %q", tt.Texts())
	}
}

// A pasted artist link card opens that artist's page directly by ID and hides
// the link download dock while the artist view is open; Back returns to Links.
func TestPastedArtistLinkOpensByIDAndReturnsToLinks(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())
	a.Screen = ScreenHome
	const link = "https://music.apple.com/cn/artist/mygo/1653702916"
	a.Store.SetOmniText(link)
	a.Store.Omni.Links[0].State = store.LinkReady
	a.Store.Omni.Links[0].Lookup = client.Lookup{
		Type: "artist", ID: "1653702916", Title: "MyGO!!!!!", ArtistName: "MyGO!!!!!",
		ArtistID: "1653702916", ArtistURL: link, Storefront: "cn", Genre: "Anime",
	}
	tt := ui.NewTester(a.View, 1280, 800)
	tt.Frame()
	if err := tt.Click("Open MyGO!!!!!"); err != nil {
		t.Fatalf("click pasted artist cover: %v in %q", err, tt.Texts())
	}
	tt.Frame()
	if a.Store.Search.Artist.ID != "1653702916" {
		t.Fatalf("artist ID = %q, want 1653702916", a.Store.Search.Artist.ID)
	}
	if a.dockShown() {
		t.Fatal("link download dock should hide while viewing an artist page")
	}
	if err := tt.Click("Links"); err != nil {
		t.Fatalf("click Links back button: %v in %q", err, tt.Texts())
	}
	tt.Frame()
	if a.Store.Search.Artist.ID != "" {
		t.Fatalf("after clicking Links: artist ID = %q, want empty", a.Store.Search.Artist.ID)
	}
	if !a.dockShown() {
		t.Fatal("link download dock should reappear after returning to Links")
	}
}

func TestAppleLibraryFilterAndSuffixStripping(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())
	a.Screen = ScreenLibrary
	a.Store.Library.AppleKind = "albums"
	a.Store.Library.AppleStatus = store.SearchReady
	a.Store.Library.Apple = client.AppleLibraryPage{
		Kind:  "albums",
		Total: 2,
		Items: []domain.AppleLibraryItem{
			{ID: "l.1", CatalogID: "1", URL: "https://music.apple.com/cn/album/1", Name: "Idol - Single", ArtistName: "YOASOBI"},
			{ID: "l.2", CatalogID: "2", URL: "https://music.apple.com/cn/album/2", Name: "Elma", ArtistName: "Yorushika"},
		},
	}
	tt := ui.NewTester(a.View, 1280, 800)
	tt.Frame()
	if !tt.HasText("2 albums") {
		t.Errorf("missing total count '2 albums': %q", tt.Texts())
	}
	if tt.HasText("Idol - Single") || !tt.HasText("Idol") || !tt.HasText("YOASOBI · Single") {
		t.Errorf("did not strip - Single suffix cleanly: %q", tt.Texts())
	}
	if err := tt.Click("Filter albums…"); err != nil {
		t.Fatalf("click filter field: %v", err)
	}
	tt.Type("yorushika")
	tt.Frame()
	if !tt.HasText("1 of 2 albums") || tt.HasText("Idol") || !tt.HasText("Elma") {
		t.Errorf("filter did not narrow list cleanly: %q", tt.Texts())
	}
}

func TestCodecOneClickToggleAddsAndRemoves(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, tt, run := qualityApp(t)
	if err := tt.Click("Enable Dolby Digital (AC-3)"); err != nil {
		t.Fatalf("click Enable AC-3: %v", err)
	}
	run(func() bool { return !a.Store.Config.Saving[priorityKey] })
	tt.Frame()
	if got := priority(a); !slices.Equal(got, []string{"alac", "ec3", "ac3"}) {
		t.Fatalf("after Enable AC-3: priority = %v", got)
	}
	if err := tt.Click("Move Dolby Digital (AC-3) up"); err != nil {
		t.Fatalf("click Move AC-3 up: %v", err)
	}
	run(func() bool { return !a.Store.Config.Saving[priorityKey] })
	tt.Frame()
	if got := priority(a); !slices.Equal(got, []string{"alac", "ac3", "ec3"}) {
		t.Fatalf("after Move AC-3 up: priority = %v", got)
	}
	if err := tt.Click("Move ALAC (lossless) down"); err != nil {
		t.Fatalf("click Move ALAC down: %v", err)
	}
	run(func() bool { return !a.Store.Config.Saving[priorityKey] })
	tt.Frame()
	if got := priority(a); !slices.Equal(got, []string{"ac3", "alac", "ec3"}) {
		t.Fatalf("after Move ALAC down: priority = %v", got)
	}
	if err := tt.Click("Disable Dolby Atmos (E-AC-3)"); err != nil {
		t.Fatalf("click Disable Atmos: %v", err)
	}
	run(func() bool { return !a.Store.Config.Saving[priorityKey] })
	tt.Frame()
	if got := priority(a); !slices.Equal(got, []string{"ac3", "alac"}) {
		t.Fatalf("after Disable Atmos: priority = %v", got)
	}
}

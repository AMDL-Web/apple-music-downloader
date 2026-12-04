package ui

import (
	"slices"
	"testing"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/internal/client"
	"amdl/internal/domain"
)

func TestSidebarSettingsItemOpensSettings(t *testing.T) {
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
	a, act := newTestApp(remoteSettings())
	hit := client.SearchHit{
		Type: "album", ID: "123", Name: "Elma", ArtistName: "Yorushika",
		URL: "https://music.apple.com/cn/album/elma/123",
	}
	a.OpenAlbum(hit)
	a.Store.Search.Album.Status = store.SearchReady
	a.Store.Search.Album.Album = client.Album{
		ID: "123", Title: "Elma", ArtistName: "Yorushika",
		Tracks: []client.AlbumTrack{{ID: "t1", TrackNumber: 1, Name: "Track 1", URL: "https://music.apple.com/cn/song/t1"}},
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
	if err := tt.Click("Search Yorushika"); err != nil {
		t.Fatalf("click artist name: %v", err)
	}
	tt.Frame()
	if a.Screen != ScreenHome || a.Store.Omni.Text != "Yorushika" {
		t.Errorf("after artist click: screen=%v omni=%q", a.Screen, a.Store.Omni.Text)
	}
}

func TestAppleLibraryFilterAndSuffixStripping(t *testing.T) {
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

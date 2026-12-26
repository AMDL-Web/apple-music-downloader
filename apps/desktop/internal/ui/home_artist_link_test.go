package ui

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/testkit"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/domain"
)

func TestArtistURLPreviewCardDeduplicatesNameFiltersShelvesAndOpensArtist(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	const artistURL = "https://music.apple.com/us/artist/taylor-swift/159260351"
	var mu sync.Mutex
	var submitted []domain.DownloadRequest

	a, run := demoOver(t, map[string]http.HandlerFunc{
		"POST /api/v1/lookup": func(w http.ResponseWriter, r *http.Request) {
			testkit.Reply(w, http.StatusOK, client.Lookup{
				Type:       "artist",
				ID:         "159260351",
				Title:      "Taylor Swift",
				ArtistName: "Taylor Swift",
				ArtistID:   "159260351",
				ArtistURL:  artistURL,
				Storefront: "us",
				Genre:      "Pop",
			})
		},
		"GET /api/v1/artists/159260351/albums": func(w http.ResponseWriter, r *http.Request) {
			testkit.Reply(w, http.StatusOK, client.ArtistAlbums{
				Storefront:        "us",
				Include:           domain.ArtistIncludeAll,
				PrimaryTotal:      16,
				PrimaryTrackCount: 180,
				Artist: client.SearchHit{
					Type:  "artist",
					ID:    "159260351",
					Name:  "Taylor Swift",
					URL:   artistURL,
					Genre: "Pop",
				},
				Sections: []client.ArtistSection{
					{ID: domain.ArtistIncludeAlbums, Label: "Albums", Count: 6, TrackCount: 120},
					{ID: domain.ArtistIncludeSingles, Label: "Singles & EPs", Count: 10, TrackCount: 60},
					{ID: domain.ArtistIncludeMusicVideos, Label: "Music Videos", Count: 12},
				},
				Albums: client.HitGroup{
					Items: []client.SearchHit{{Type: "album", ID: "alb-1", Name: "Midnights"}},
				},
			})
		},
		"POST /api/v1/downloads": func(w http.ResponseWriter, r *http.Request) {
			var req domain.DownloadRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			submitted = append(submitted, req)
			mu.Unlock()
			testkit.Reply(w, http.StatusAccepted, domain.BatchSubmitResponse{
				Accepted: len(req.URLs),
				Results:  []domain.SubmitResult{{URL: req.URLs[0], Status: domain.SubmitPending}},
			})
		},
	})
	s := a.Store
	run(func() bool { return s.Loaded })
	a.Go(ScreenHome)
	s.SetOmniText(artistURL)
	run(func() bool {
		return len(s.Omni.Links) == 1 && s.Omni.Links[0].State == store.LinkReady && len(s.Omni.Links[0].ArtistSections) == 3
	})

	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	tt.Frame()

	// 1. Artist name must NOT be duplicated in the facts line.
	texts := tt.Texts()
	for _, txt := range texts {
		if strings.Contains(txt, "Taylor Swift · Artist") {
			t.Fatalf("duplicate artist name in preview meta: %q", txt)
		}
	}
	if !tt.HasText("Artist · 16 releases · 180 tracks · us") {
		t.Fatalf("missing deduplicated artist facts with scale: %q", texts)
	}
	// 2. Dock summary includes selected artist scale.
	if !tt.HasText("1 artist · 16 releases · 180 tracks") {
		t.Fatalf("dock missing artist release/track scale: %q", texts)
	}

	// 3. Toggle shelves: uncheck Singles & EPs, check Music Videos -> albums,music_videos.
	if err := tt.Click(locales.ArtistSectionLabel(domain.ArtistIncludeSingles, "Singles & EPs")); err != nil {
		t.Fatalf("uncheck Singles & EPs: %v", err)
	}
	if err := tt.Click(locales.ArtistSectionLabel(domain.ArtistIncludeMusicVideos, "Music Videos")); err != nil {
		t.Fatalf("check Music Videos: %v", err)
	}
	tt.Frame()
	if got := s.Omni.Links[0].ArtistInclude(); got != "albums,music_videos" {
		t.Fatalf("ArtistInclude after toggles = %q, want albums,music_videos", got)
	}
	if !tt.HasText("1 artist · 6 releases · 120 tracks · 12 music videos") {
		t.Fatalf("dock did not update for filtered shelves: %q", tt.Texts())
	}

	// 4. Unchecking every shelf marks card not startable with clear warning.
	if err := tt.Click(locales.ArtistSectionLabel(domain.ArtistIncludeAlbums, "Albums")); err != nil {
		t.Fatalf("uncheck Albums: %v", err)
	}
	if err := tt.Click(locales.ArtistSectionLabel(domain.ArtistIncludeMusicVideos, "Music Videos")); err != nil {
		t.Fatalf("uncheck Music Videos: %v", err)
	}
	tt.Frame()
	if s.CanSubmit() {
		t.Fatal("CanSubmit should be false when zero artist shelves are selected")
	}
	if !tt.HasText(locales.LinkNoShelvesSelected()) {
		t.Fatalf("missing %q pill when no shelves selected: %q", locales.LinkNoShelvesSelected(), tt.Texts())
	}

	// Re-select Albums + Music Videos, verify clicking the artist name opens the
	// artist detail page, then return and verify Download sends the filtered include.
	if err := tt.Click(locales.ArtistSectionLabel(domain.ArtistIncludeAlbums, "Albums")); err != nil {
		t.Fatalf("recheck Albums: %v", err)
	}
	if err := tt.Click(locales.ArtistSectionLabel(domain.ArtistIncludeMusicVideos, "Music Videos")); err != nil {
		t.Fatalf("recheck Music Videos: %v", err)
	}
	tt.Frame()

	// 5. Clicking the artist title navigates directly to the artist page.
	if err := tt.Click("Taylor Swift"); err != nil {
		t.Fatalf("click artist title: %v", err)
	}
	run(func() bool { return s.Search.Artist.ID == "159260351" && s.Search.Artist.Status == store.SearchReady })
	a.closeArtist(false)
	tt.Frame()

	// 6. Submitting sends the exact selected multi-shelf include to POST /downloads.
	if !a.submitLinks() {
		t.Fatal("submitLinks returned false")
	}
	run(func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(submitted) == 1 && !s.Omni.Submitting
	})
	mu.Lock()
	gotReq := submitted[0]
	mu.Unlock()
	if gotReq.Include != "albums,music_videos" {
		t.Fatalf("POST /downloads include = %q, want albums,music_videos", gotReq.Include)
	}
}

func TestMixedArtistAndPlaylistLinksIncludeArtistScaleInDock(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	a, _ := newTestApp(remoteSettings())
	a.Screen = ScreenHome
	s := a.Store

	artistURL := "https://music.apple.com/us/artist/taylor-swift/159260351"
	playlistURL := "https://music.apple.com/us/playlist/top-100/pl.u-100"
	s.SetOmniText(artistURL + "\n" + playlistURL)
	if len(s.Omni.Links) != 2 {
		t.Fatalf("links = %d, want 2", len(s.Omni.Links))
	}

	arLink, plLink := s.Omni.Links[0], s.Omni.Links[1]
	arLink.State = store.LinkReady
	arLink.Lookup = client.Lookup{
		Type: "artist", ID: "159260351", Title: "Taylor Swift", ArtistName: "Taylor Swift", Storefront: "us",
	}
	plLink.State = store.LinkReady
	plLink.Lookup = client.Lookup{
		Type: "playlist", ID: "pl.u-100", Title: "Top 100", CuratorName: "Apple Music", TrackCount: 100, Storefront: "us",
	}

	// Case A: Before/without artist shelf metadata, mixed dock explicitly
	// discloses the artist rather than silently showing "2 links · 100 tracks".
	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	tt.Frame()
	if !tt.HasText("2 links · 100 tracks · incl. 1 artist") {
		t.Fatalf("mixed dock without artist counts hid artist: %q", tt.Texts())
	}

	// Case B: Once artist shelves resolve, mixed dock sums artist tracks and
	// displays selected release scale alongside playlist tracks.
	arLink.InitArtistShelves([]client.ArtistSection{
		{ID: domain.ArtistIncludeAlbums, Label: "Albums", Count: 12, TrackCount: 180},
		{ID: domain.ArtistIncludeSingles, Label: "Singles & EPs", Count: 8, TrackCount: 20},
	}, 20, 200)
	a.Sync()
	tt.Frame()
	if !tt.HasText("2 links · 20 releases · 300 tracks") {
		t.Fatalf("mixed dock with artist shelves = %q, want 2 links · 20 releases · 300 tracks", tt.Texts())
	}
}

func TestArtistCrossShelfOverlapDeduplicatedAcrossAllCheckboxCombos(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	a, _ := newTestApp(remoteSettings())
	a.Screen = ScreenHome
	s := a.Store

	artistURL := "https://music.apple.com/us/artist/overlap-artist/555"
	albumURL := "https://music.apple.com/us/album/extra-album/999"
	s.SetOmniText(artistURL + "\n" + albumURL)
	arLink, alLink := s.Omni.Links[0], s.Omni.Links[1]

	arLink.State = store.LinkReady
	arLink.Lookup = client.Lookup{
		Type: "artist", ID: "555", Title: "Overlap Artist", ArtistName: "Overlap Artist", Storefront: "us",
	}
	alLink.State = store.LinkReady
	alLink.Lookup = client.Lookup{
		Type: "album", ID: "999", Title: "Extra Album", ArtistName: "Other", TrackCount: 10, Storefront: "us",
	}

	// Albums and Live both list the same 12-track album; Music Videos has 2 MVs.
	// Backend reports deduplicated primary_total=1, primary_track_count=12 plus
	// exact release_groups=[{shelves:[albums,live], count:1, track_count:12}].
	sections := []client.ArtistSection{
		{ID: domain.ArtistIncludeAlbums, Label: "Albums", Count: 1, TrackCount: 12},
		{ID: domain.ArtistIncludeLive, Label: "Live", Count: 1, TrackCount: 12},
		{ID: domain.ArtistIncludeMusicVideos, Label: "Music Videos", Count: 2},
	}
	groups := []client.ArtistReleaseGroup{
		{Shelves: []string{domain.ArtistIncludeAlbums, domain.ArtistIncludeLive}, Count: 1, TrackCount: 12},
	}
	arLink.InitArtistShelvesWithGroups(sections, 1, 12, groups)

	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	tt.Frame()

	// 1. Default (Albums + Live): 1 deduplicated release, 12+10 = 22 tracks.
	if !tt.HasText("2 links · 1 release · 22 tracks") {
		t.Fatalf("default dock = %q, want 2 links · 1 release · 22 tracks", tt.Texts())
	}

	// 2. Checking Music Videos MUST NOT double-count the Albums+Live overlap!
	if err := tt.Click(locales.ArtistSectionLabel(domain.ArtistIncludeMusicVideos, "Music Videos")); err != nil {
		t.Fatalf("check Music Videos: %v", err)
	}
	tt.Frame()
	if !tt.HasText("2 links · 1 release · 22 tracks · 2 music videos") {
		t.Fatalf("dock after checking MV double-counted cross-shelf album: %q", tt.Texts())
	}

	// 3. Even against an older backend omitting release_groups, checking MV
	// alongside all primary shelves must still use deduplicated primary totals.
	arLink.ArtistReleaseGroups = nil
	a.Sync()
	tt.Frame()
	if !tt.HasText("2 links · 1 release · 22 tracks · 2 music videos") {
		t.Fatalf("fallback dock without release_groups double-counted: %q", tt.Texts())
	}

	// 4. Partial overlap subset (Albums + Live selected while Singles unchecked)
	// with release_groups must still deduplicate Albums+Live accurately.
	arLink.SelectedShelves = nil
	arLink.InitArtistShelvesWithGroups(
		[]client.ArtistSection{
			{ID: domain.ArtistIncludeAlbums, Label: "Albums", Count: 1, TrackCount: 12},
			{ID: domain.ArtistIncludeLive, Label: "Live", Count: 1, TrackCount: 12},
			{ID: domain.ArtistIncludeSingles, Label: "Singles & EPs", Count: 1, TrackCount: 3},
		},
		2, 15,
		[]client.ArtistReleaseGroup{
			{Shelves: []string{domain.ArtistIncludeAlbums, domain.ArtistIncludeLive}, Count: 1, TrackCount: 12},
			{Shelves: []string{domain.ArtistIncludeSingles}, Count: 1, TrackCount: 3},
		},
	)
	arLink.ToggleArtistShelf(domain.ArtistIncludeSingles) // leaves Albums + Live
	a.Sync()
	tt.Frame()
	if !tt.HasText("2 links · 1 release · 22 tracks") {
		t.Fatalf("partial-subset overlap dock = %q, want 2 links · 1 release · 22 tracks", tt.Texts())
	}
}

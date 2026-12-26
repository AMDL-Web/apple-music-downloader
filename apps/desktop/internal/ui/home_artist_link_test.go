package ui

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/transfer"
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

	// Case A: Before artist shelves resolve, the artist link MUST NOT be
	// startable (preventing implicit include="" submission); dock counts only
	// the ready playlist and marks the unloaded artist as not ready.
	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	tt.Frame()
	if !tt.HasText("1 playlist · 100 tracks") || !tt.HasText(locales.LinkSummaryNotReady(1)) {
		t.Fatalf("mixed dock while artist shelves unloaded = %q, want 1 playlist · 100 tracks + 1 not ready", tt.Texts())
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

func TestArtistURLPreviewBlocksDownloadWhileShelvesLoadingAndRetries504(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	const artistURL = "https://music.apple.com/us/artist/timeout-artist/6061"
	shelfStarted := make(chan struct{}, 1)
	releaseShelf := make(chan struct{})
	var closeShelf sync.Once
	t.Cleanup(func() { closeShelf.Do(func() { close(releaseShelf) }) })

	var shelfCalls int
	var mu sync.Mutex
	var submitted []domain.DownloadRequest

	a, run := demoOver(t, map[string]http.HandlerFunc{
		"POST /api/v1/lookup": func(w http.ResponseWriter, r *http.Request) {
			testkit.Reply(w, http.StatusOK, client.Lookup{
				Type: "artist", ID: "6061", Title: "Timeout Artist", ArtistName: "Timeout Artist",
				ArtistID: "6061", ArtistURL: artistURL, Storefront: "us",
			})
		},
		"GET /api/v1/artists/6061/albums": func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			shelfCalls++
			call := shelfCalls
			mu.Unlock()
			if call == 1 {
				select {
				case shelfStarted <- struct{}{}:
				default:
				}
				select {
				case <-releaseShelf:
				case <-r.Context().Done():
					return
				}
				testkit.Fail(w, http.StatusGatewayTimeout, "upstream_timeout", "the Apple Music catalog did not answer within 15s")
				return
			}
			testkit.Reply(w, http.StatusOK, client.ArtistAlbums{
				Storefront: "us", Include: domain.ArtistIncludeAll, PrimaryTotal: 1, PrimaryTrackCount: 10,
				Artist: client.SearchHit{Type: "artist", ID: "6061", Name: "Timeout Artist"},
				Sections: []client.ArtistSection{
					{ID: domain.ArtistIncludeAlbums, Label: "Albums", Count: 1, TrackCount: 10},
				},
				ReleaseGroups: []client.ArtistReleaseGroup{
					{Shelves: []string{domain.ArtistIncludeAlbums}, Count: 1, TrackCount: 10},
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
		return len(s.Omni.Links) == 1 && s.Omni.Links[0].State == store.LinkReady
	})
	testkit.Await(t, shelfStarted)

	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	tt.Frame()

	// 1. While shelves are loading: pill is Looking up…, NOT Ready, and submit is blocked.
	if tt.HasText(locales.LinkReady()) {
		t.Fatalf("artist card falsely showed Ready while shelves were still loading: %q", tt.Texts())
	}
	if !tt.HasText(locales.LinkLookingUp()) {
		t.Fatalf("artist card missing Looking up… pill while shelves load: %q", tt.Texts())
	}
	if a.submitLinks() {
		t.Fatal("submitLinks succeeded while artist shelves were still loading")
	}

	// 2. Release 504: card shows Lookup failed + Retry button, submit still blocked.
	closeShelf.Do(func() { close(releaseShelf) })
	run(func() bool {
		return len(s.Omni.Links) == 1 && s.Omni.Links[0].Err != ""
	})
	tt.Frame()
	if !tt.HasText(locales.LinkLookupFailed()) {
		t.Fatalf("missing Lookup failed pill after 504 shelves: %q", tt.Texts())
	}
	if a.submitLinks() {
		t.Fatal("submitLinks succeeded after 504 shelves")
	}

	// 3. Clicking Retry recovers shelves and allows submit.
	if err := tt.Click(locales.ActionRetry()); err != nil {
		t.Fatalf("click Retry after 504 shelves: %v in %q", err, tt.Texts())
	}
	run(func() bool {
		return len(s.Omni.Links) == 1 && len(s.Omni.Links[0].ArtistSections) == 1
	})
	tt.Frame()
	if !tt.HasText(locales.LinkReady()) || !tt.HasText("1 artist · 1 release · 10 tracks") {
		t.Fatalf("after Retry did not recover ready artist card: %q", tt.Texts())
	}
	if !a.submitLinks() {
		t.Fatal("submitLinks failed after shelf retry succeeded")
	}
	run(func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(submitted) == 1 && !s.Omni.Submitting
	})
}

func TestArtistURLPreviewDisplaysEffectiveAccountStorefrontAndOpensInSameRegion(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	const artistURL = "https://music.apple.com/us/artist/jp-fallback/7071"
	var mu sync.Mutex
	var requestedSFs []string

	a, run := demoOver(t, map[string]http.HandlerFunc{
		"GET /api/v1/accounts": func(w http.ResponseWriter, r *http.Request) {
			testkit.Reply(w, http.StatusOK, map[string]any{
				"accounts": []client.Account{
					{ID: "acc-jp", Region: "jp", Default: true, Enabled: true, State: client.AccountActive},
				},
			})
		},
		"POST /api/v1/lookup": func(w http.ResponseWriter, r *http.Request) {
			testkit.Reply(w, http.StatusOK, client.Lookup{
				Type:           "artist",
				ID:             "7071",
				Title:          "JP Fallback Artist",
				ArtistName:     "JP Fallback Artist",
				ArtistID:       "7071",
				ArtistURL:      "https://music.apple.com/jp/artist/jp-fallback/7071",
				Storefront:     "us",
				StorefrontRead: "jp",
			})
		},
		"GET /api/v1/artists/7071/albums": func(w http.ResponseWriter, r *http.Request) {
			sf := r.URL.Query().Get("storefront")
			mu.Lock()
			requestedSFs = append(requestedSFs, sf)
			mu.Unlock()
			if sf == "jp" {
				testkit.Reply(w, http.StatusOK, client.ArtistAlbums{
					Storefront:        "jp",
					Include:           domain.ArtistIncludeAll,
					PrimaryTotal:      2,
					PrimaryTrackCount: 12,
					Artist:            client.SearchHit{Type: "artist", ID: "7071", Name: "JP Fallback Artist"},
					Sections: []client.ArtistSection{
						{ID: domain.ArtistIncludeAlbums, Label: "Albums", Count: 1, TrackCount: 10},
						{ID: domain.ArtistIncludeSingles, Label: "Singles & EPs", Count: 1, TrackCount: 2},
					},
					ReleaseGroups: []client.ArtistReleaseGroup{
						{Shelves: []string{domain.ArtistIncludeAlbums}, Count: 1, TrackCount: 10},
						{Shelves: []string{domain.ArtistIncludeSingles}, Count: 1, TrackCount: 2},
					},
					Albums: client.HitGroup{Items: []client.SearchHit{{Type: "album", ID: "jp-alb", Name: "JP Album"}}},
				})
				return
			}
			testkit.Reply(w, http.StatusOK, client.ArtistAlbums{
				Storefront:        "us",
				Include:           domain.ArtistIncludeAll,
				PrimaryTotal:      1,
				PrimaryTrackCount: 10,
				Artist:            client.SearchHit{Type: "artist", ID: "7071", Name: "JP Fallback Artist"},
				Sections: []client.ArtistSection{
					{ID: domain.ArtistIncludeAlbums, Label: "Albums", Count: 1, TrackCount: 10},
				},
			})
		},
	})
	s := a.Store
	run(func() bool { return s.Loaded })
	a.Go(ScreenHome)
	s.SetOmniText(artistURL)
	run(func() bool {
		return len(s.Omni.Links) == 1 && len(s.Omni.Links[0].ArtistSections) == 2
	})

	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	tt.Frame()

	// Preview card MUST display the effective JP catalog scope (2 releases, 12 tracks, jp),
	// NOT the unserved US link's 1 release / 10 tracks / us.
	if !tt.HasText("Artist · 2 releases · 12 tracks · jp") {
		t.Fatalf("artist preview facts did not reflect effective JP scope: %q", tt.Texts())
	}
	if !tt.HasText("1 artist · 2 releases · 12 tracks") {
		t.Fatalf("dock did not reflect effective JP scope: %q", tt.Texts())
	}
	// Clicking artist title opens the artist page in JP (consistent with preview) without setting Search.Region.
	if err := tt.Click("JP Fallback Artist"); err != nil {
		t.Fatalf("click artist title: %v", err)
	}
	run(func() bool { return s.Search.Artist.ID == "7071" && s.Search.Artist.Status == store.SearchReady })
	if s.Search.Artist.Storefront != "jp" {
		t.Fatalf("opened artist page storefront = %q, want jp", s.Search.Artist.Storefront)
	}
	if s.Search.Region != "" {
		t.Fatalf("Search.Region mutated to %q, want empty", s.Search.Region)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, sf := range requestedSFs {
		if sf != "jp" {
			t.Fatalf("unexpected non-jp artist albums request storefront %q (all=%v)", sf, requestedSFs)
		}
	}
}

func TestDroppedArtistUsesShelfPreviewAndPreservesChoices(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	const url = "https://music.apple.com/us/artist/example/5051"
	var shelves, posts atomic.Int32
	a, run := demoOver(t, map[string]http.HandlerFunc{
		"POST /api/v1/lookup": func(w http.ResponseWriter, r *http.Request) {
			testkit.Reply(w, 200, client.Lookup{Type: "artist", ID: "5051", Storefront: "us", StorefrontRead: "jp"})
		},
		"GET /api/v1/artists/5051/albums": func(w http.ResponseWriter, r *http.Request) {
			if shelves.Add(1) == 1 {
				testkit.Fail(w, 504, "upstream_timeout", "timeout")
				return
			}
			testkit.Reply(w, 200, client.ArtistAlbums{Storefront: "jp", Sections: []client.ArtistSection{{ID: "albums"}, {ID: "singles"}}, ReleaseGroups: []client.ArtistReleaseGroup{{Shelves: []string{"albums"}, Count: 1}}})
		},
		"POST /api/v1/downloads": func(w http.ResponseWriter, r *http.Request) {
			posts.Add(1)
			testkit.Reply(w, 202, domain.BatchSubmitResponse{Accepted: 1})
		},
	})
	s := a.Store
	run(func() bool { return s.Loaded })
	a.Go(ScreenQueue)
	drop := func() { a.dropLinks(time.Now(), transfer.TextData(url)) }
	drop()
	if a.Screen != ScreenHome || len(s.Omni.Links) != 1 {
		t.Fatal("single artist drop did not open a link card")
	}
	run(func() bool { return s.Omni.Links[0].ArtistShelvesFailed() })
	if s.CanSubmit() {
		t.Fatal("failed shelves were startable")
	}
	drop()
	run(func() bool { return s.Omni.Links[0].ArtistShelvesLoaded() })
	s.ToggleLinkShelf(url, "singles")
	drop()
	if s.Omni.Text != url || len(s.Omni.Links) != 1 || s.Omni.Links[0].ArtistInclude() != "albums" || posts.Load() != 0 || shelves.Load() != 2 {
		t.Fatalf("duplicate drop: text=%q, cards=%d, posts=%d, shelves=%d", s.Omni.Text, len(s.Omni.Links), posts.Load(), shelves.Load())
	}
}

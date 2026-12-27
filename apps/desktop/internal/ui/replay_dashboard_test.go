package ui

import (
	"image"
	"image/color"
	"image/png"
	"net/http"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/testkit"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/domain"
)

func TestReplayDashboardShelvesRoutesMilestonesAndShare(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	idx := client.ReplayIndex{
		AccountID:       "a1",
		Storefront:      "jp",
		DefaultPeriodID: "year-2026",
		LatestYear:      2026,
		HasAllTime:      true,
		FirstYear:       2021,
		IsEndOfYear:     true,
		Years:           []int{2026, 2025},
		Items: []domain.ReplayIndexItem{
			{ID: "all-time", Period: "all-time", Name: "All Time"},
			{ID: "year-2026", Period: "year", Year: 2026, Name: "2026", Default: true},
			{ID: "year-2025", Period: "year", Year: 2025, Name: "2025"},
		},
	}
	period2026 := client.ReplayPeriod{
		AccountID:                       "a1",
		Storefront:                      "jp",
		ID:                              "year-2026",
		Period:                          "year",
		Year:                            2026,
		ListenTimeInMinutes:             126483,
		DailyAverageListenTimeInMinutes: 347,
		UniqueSongCount:                 1439,
		UniqueArtistCount:               533,
		UniqueAlbumCount:                218,
		UniqueGenreCount:                14,
		AchievedMilestoneCount:          3,
		ListeningStreaks:                []domain.ReplayStreak{{LengthInDays: 226, StartDate: "2026-05-15", EndDate: "2026-12-26"}},
		EditorialTags:                   []domain.ReplayEditorialTag{{Tag: "Energetic", Frequency: 0.4}, {Tag: "J-Pop", Frequency: 0.3}},
		HighlightReel:                   &domain.ReplayHighlightReelMeta{Title: "Replay 2026"},
		ViewOrder:                       []string{"top-artists", "top-songs", "top-albums", "top-genres", "year-summary-comparison", "milestones"},
		TopArtists: &domain.ReplayView{
			Name:  "top-artists",
			Count: 25,
			Highlights: []domain.ReplayViewHighlight{
				{Kind: "loyalty"},
			},
			Items: []domain.ReplayEntry{
				{
					Rank:                1,
					ListenTimeInMinutes: 10406,
					FirstListenYear:     2024,
					InsightKinds:        []string{"top-100"},
					Item:                domain.ReplayMediaRef{ID: "art-1", Type: "artists", Name: "Aimer"},
				},
			},
		},
		TopSongs: &domain.ReplayView{
			Name:  "top-songs",
			Count: 100,
			Next:  "/v1/me/music-summaries/year-2026/view/top-songs?offset=10",
			Items: []domain.ReplayEntry{
				{
					Rank:      1,
					PlayCount: 1126,
					PeakMonth: 1,
					Item:      domain.ReplayMediaRef{ID: "song-1", Type: "songs", Name: "Zankyosanka", ArtistName: "Aimer"},
				},
			},
		},
		TopAlbums: &domain.ReplayView{
			Name:  "top-albums",
			Count: 15,
			Items: []domain.ReplayEntry{
				{
					Rank:                1,
					ListenTimeInMinutes: 4200,
					Item:                domain.ReplayMediaRef{ID: "alb-1", Type: "albums", Name: "Open a Door", ArtistName: "Aimer"},
				},
			},
		},
		TopGenres: &domain.ReplayView{
			Name:  "top-genres",
			Count: 2,
			Items: []domain.ReplayEntry{
				{Rank: 1, GenreID: "g1", GenreName: "J-Pop", ListenTimeInMinutes: 80000},
				{Rank: 2, GenreID: "g2", GenreName: "Anime", ListenTimeInMinutes: 46483},
			},
		},
		YearComparison: &domain.ReplayYearComparison{
			Year:      2026,
			PriorYear: 2025,
			Cards: []domain.ReplayComparisonCard{
				{
					Type:    "artist",
					Current: &domain.ReplayEntry{ListenTimeInMinutes: 10406, Item: domain.ReplayMediaRef{ID: "art-1", Type: "artists", Name: "Aimer"}},
					Prior:   &domain.ReplayEntry{ListenTimeInMinutes: 8200, Item: domain.ReplayMediaRef{ID: "art-2", Type: "artists", Name: "YOASOBI"}},
				},
			},
		},
		Milestones: &domain.ReplayView{
			Name: "milestones",
			Milestones: []domain.ReplayMilestone{
				{ID: "ms-1", Name: "100,000 Minutes", Status: "achieved", DateReached: "2026-10-29", ListenTimeInMinutes: 100000},
			},
		},
		Playlist: &domain.ReplayPlaylistRef{
			ID:          "pl.rp-2026",
			Title:       "Replay 2026",
			ArtistNames: "Aimer, YOASOBI",
		},
	}
	months2026 := client.ReplayMonthIndex{
		AccountID:   "a1",
		Storefront:  "jp",
		Year:        2026,
		LatestYear:  2026,
		IsEndOfYear: true,
		Months: []domain.ReplayMonthSummary{
			{ID: "month-2026-1", Year: 2026, Month: 1, Name: "Jan", ListenTimeInMinutes: 12000},
			{ID: "month-2026-12", Year: 2026, Month: 12, Name: "Dec", Description: "Keep listening to unlock December."},
		},
	}
	milestones2026 := client.ReplayMilestones{
		AccountID:  "a1",
		Storefront: "jp",
		Year:       2026,
		Milestones: []domain.ReplayMilestoneSnapshot{
			{
				ReplayMilestone: domain.ReplayMilestone{ID: "ms-1", Name: "100,000 Minutes", Status: "achieved", DateReached: "2026-10-29", ListenTimeInMinutes: 100000},
				TopArtists:      []domain.ReplayMediaRef{{ID: "art-1", Type: "artists", Name: "Aimer"}},
				TopSongs:        []domain.ReplayMediaRef{{ID: "song-1", Type: "songs", Name: "Zankyosanka", ArtistName: "Aimer"}},
				TopAlbums:       []domain.ReplayMediaRef{{ID: "alb-1", Type: "albums", Name: "Open a Door", ArtistName: "Aimer"}},
			},
		},
	}
	songsPage1 := client.ReplayViewPage{
		AccountID:  "a1",
		Storefront: "jp",
		PeriodID:   "year-2026",
		ReplayView: domain.ReplayView{
			Name:  "top-songs",
			Count: 2,
			Next:  "/v1/me/music-summaries/year-2026/view/top-songs?offset=1",
			Items: []domain.ReplayEntry{{Rank: 1, PlayCount: 1126, Item: domain.ReplayMediaRef{ID: "song-1", Type: "songs", Name: "Zankyosanka", ArtistName: "Aimer"}}},
		},
	}
	songsPage2 := client.ReplayViewPage{
		AccountID:  "a1",
		Storefront: "jp",
		PeriodID:   "year-2026",
		ReplayView: domain.ReplayView{
			Name:  "top-songs",
			Count: 2,
			Items: []domain.ReplayEntry{{Rank: 2, PlayCount: 840, Item: domain.ReplayMediaRef{ID: "song-2", Type: "songs", Name: "Brave Shine", ArtistName: "Aimer"}}},
		},
	}

	a, run := demoOver(t, map[string]http.HandlerFunc{
		"GET /api/v1/accounts": func(w http.ResponseWriter, _ *http.Request) {
			testkit.Reply(w, http.StatusOK, client.AccountList{
				Accounts: []client.Account{{ID: "a1", Region: "jp", Default: true, Enabled: true, State: client.AccountActive}},
			})
		},
		"GET /api/v1/replay/index": func(w http.ResponseWriter, _ *http.Request) {
			testkit.Reply(w, http.StatusOK, idx)
		},
		"GET /api/v1/replay/periods/year-2026": func(w http.ResponseWriter, _ *http.Request) {
			testkit.Reply(w, http.StatusOK, period2026)
		},
		"GET /api/v1/replay/years/2026/months": func(w http.ResponseWriter, _ *http.Request) {
			testkit.Reply(w, http.StatusOK, months2026)
		},
		"GET /api/v1/replay/years/2026/milestones": func(w http.ResponseWriter, _ *http.Request) {
			testkit.Reply(w, http.StatusOK, milestones2026)
		},
		"GET /api/v1/replay/periods/year-2026/views/top-songs": func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Query().Get("next"), "offset=1") {
				testkit.Reply(w, http.StatusOK, songsPage2)
				return
			}
			testkit.Reply(w, http.StatusOK, songsPage1)
		},
		"GET /api/v1/replay/periods/year-2026/share-asset": func(w http.ResponseWriter, r *http.Request) {
			testkit.Reply(w, http.StatusOK, client.ReplayShareAsset{
				AccountID: "a1", Storefront: "jp", PeriodID: "year-2026",
				URL: "http://" + r.Host + "/replay-2026-card.png", Format: "png", Width: 1080, Height: 1920,
			})
		},
		"GET /replay-2026-card.png": func(w http.ResponseWriter, _ *http.Request) {
			img := image.NewRGBA(image.Rect(0, 0, 2, 4))
			img.Set(0, 0, color.RGBA{R: 254, G: 185, B: 3, A: 255})
			w.Header().Set("Content-Type", "image/png")
			_ = png.Encode(w, img)
		},
	})
	tt := stillTester(a.View, 1280, 900)
	defer tt.Close()
	until := func(cond func() bool) {
		t.Helper()
		run(func() bool { tt.Frame(); return cond() })
	}

	until(func() bool { return a.Store.ReplayAvailable() })
	a.Go(ScreenReplay)
	until(func() bool {
		return tt.HasText("126,483") && tt.HasText("Aimer") && tt.HasText("Zankyosanka") && tt.HasText("Open a Door") && tt.HasText("J-Pop")
	})

	// Hero metrics, gilt top-listener badge, and Playlist superhero render cleanly.
	for _, want := range []string{"347", "1,439", "533", "226", locales.ReplayBadgeTop100(), locales.ReplayActionDownloadPlaylist()} {
		if !tt.HasText(want) {
			t.Fatalf("missing Replay dashboard element %q in %q", want, tt.Texts())
		}
	}

	// Opening an album from Replay sets Back label to Replay and returns to Replay.
	a.openReplayAlbum(period2026.TopAlbums.Items[0].Item, "jp")
	tt.Frame()
	if a.Screen != ScreenAlbum || a.backLabel() != locales.NavReplay() {
		t.Fatalf("album from Replay: screen=%v backLabel=%q want %q", a.Screen, a.backLabel(), locales.NavReplay())
	}
	a.Back()
	tt.Frame()
	if a.Screen != ScreenReplay {
		t.Fatalf("Back from album landed on %v, want ScreenReplay", a.Screen)
	}

	// Route deep-link to Milestones loads timeline + historical Top-3 snapshot.
	if res := a.ApplyRoute(Route{Kind: RouteReplay, ID: "year-2026", Section: "milestones"}, false); res != RouteApplied {
		t.Fatalf("ApplyRoute milestones = %v", res)
	}
	until(func() bool { return tt.HasText("100,000 Minutes") && tt.HasText("Open a Door") })
	if got, ok := a.CurrentRoute(); !ok || got != (Route{Kind: RouteReplay, ID: "year-2026", Section: "milestones"}) {
		t.Fatalf("CurrentRoute = (%+v, %v), want milestones", got, ok)
	}

	// Route deep-link to See All top-songs + pagination via Next cursor.
	if res := a.ApplyRoute(Route{Kind: RouteReplay, ID: "year-2026", Section: "view:top-songs"}, false); res != RouteApplied {
		t.Fatalf("ApplyRoute view = %v", res)
	}
	until(func() bool { return tt.HasText("Zankyosanka") && tt.HasText(locales.ActionShowMore()) })
	if err := tt.Click(locales.ActionShowMore()); err != nil {
		t.Fatal(err)
	}
	until(func() bool { return tt.HasText("Brave Shine") })

	// Route deep-link to Highlights opens with viaClick=false (muted, non-intrusive).
	if res := a.ApplyRoute(Route{Kind: RouteReplay, ID: "year-2026", Section: "highlights"}, false); res != RouteApplied {
		t.Fatalf("ApplyRoute highlights = %v", res)
	}
	tt.Frame()
	if !a.replay.highlightsOpen || a.replay.highlightsViaClick {
		t.Fatalf("highlights route state: open=%v viaClick=%v, want open=true viaClick=false", a.replay.highlightsOpen, a.replay.highlightsViaClick)
	}
	a.closeReplayHighlights(false)
	tt.Frame()

	// Share modal fetches and displays share asset cleanly.
	a.openReplayShare("year-2026", "year")
	until(func() bool {
		return strings.HasSuffix(a.replay.shareURL, "/replay-2026-card.png") && tt.HasText(locales.ActionCopyLink())
	})
	a.closeReplayShare()
	tt.Frame()
	if a.replay.shareOpen {
		t.Fatal("share modal stayed open after closeReplayShare")
	}
}

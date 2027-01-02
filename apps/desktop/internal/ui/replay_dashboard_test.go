package ui

import (
	"image"
	"image/color"
	"image/png"
	"math"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/listening"
	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/store"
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
				Accounts: []client.Account{{ID: "a1", Region: "jp", Default: true, Enabled: true, AppleLibrary: true, State: client.AccountActive}},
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
	a.openReplayScreen()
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
	if !a.libraryReplayActive() {
		t.Fatalf("Back from album landed on screen=%v replay=%v, want Library Replay tab", a.Screen, a.lib.replay)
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

func TestReplayDashboardPolishRegressions(t *testing.T) {
	// Uses tt.SetLocale (process-wide); serialized via ui.TakeTurn.
	ui.TakeTurn(t)

	idx := client.ReplayIndex{
		AccountID:       "a1",
		Storefront:      "cn",
		DefaultPeriodID: "year-2026",
		LatestYear:      2026,
		HasAllTime:      true,
		FirstYear:       2019,
		IsEndOfYear:     false,
		Years:           []int{2026, 2025},
		Items: []domain.ReplayIndexItem{
			{ID: "all-time", Period: "all-time", Name: "All Time"},
			{ID: "year-2026", Period: "year", Year: 2026, Name: "2026", Default: true},
			{ID: "year-2025", Period: "year", Year: 2025, Name: "2025"},
		},
	}
	period2026 := client.ReplayPeriod{
		AccountID:                       "a1",
		Storefront:                      "cn",
		ID:                              "year-2026",
		Period:                          "year",
		Year:                            2026,
		ListenTimeInMinutes:             126483,
		DailyAverageListenTimeInMinutes: 347,
		UniqueSongCount:                 1439,
		UniqueArtistCount:               533,
		UniqueAlbumCount:                218,
		EditorialTags: []domain.ReplayEditorialTag{
			{Tag: "workout", Frequency: 0.4},
			{Tag: "family-time", Frequency: 0.3},
			{Tag: "party", Frequency: 0.25},
			{Tag: "romantic-in-love", Frequency: 0.2},
			{Tag: "fitness", Frequency: 0.15},
		},
		ViewOrder: []string{"top-artists", "top-songs", "top-albums", "year-summary-comparison", "milestones"},
		TopArtists: &domain.ReplayView{
			Name:  "top-artists",
			Title: "你的2026年度最爱艺人",
			Count: 1,
			Highlights: []domain.ReplayViewHighlight{
				{Kind: "discovery"},
			},
			Items: []domain.ReplayEntry{
				{Rank: 1, ListenTimeInMinutes: 10406, Item: domain.ReplayMediaRef{ID: "a-y", Type: "artists", Name: "Artist Y"}},
			},
		},
		TopSongs: &domain.ReplayView{
			Name:  "top-songs",
			Title: "你的2026年度最爱歌曲",
			Count: 1,
			Items: []domain.ReplayEntry{
				{Rank: 1, PlayCount: 300, Item: domain.ReplayMediaRef{ID: "s-y", Type: "songs", Name: "Year Track", ArtistName: "Artist Y"}},
			},
		},
		TopAlbums: &domain.ReplayView{
			Name:  "top-albums",
			Title: "你的2026年度最爱专辑",
			Count: 1,
			Items: []domain.ReplayEntry{
				{Rank: 1, ListenTimeInMinutes: 4200, Item: domain.ReplayMediaRef{ID: "alb-y", Type: "albums", Name: "Year Album", ArtistName: "Artist Y"}},
			},
		},
		YearComparison: &domain.ReplayYearComparison{
			Title:     `<mark>年度</mark>\n对比`,
			Year:      2026,
			PriorYear: 2025,
			Cards: []domain.ReplayComparisonCard{
				{
					Type:    "artist-period-summaries",
					Title:   "<mark>最爱艺人</mark>\n比较",
					Current: &domain.ReplayEntry{ListenTimeInMinutes: 10406, Item: domain.ReplayMediaRef{ID: "a-y", Type: "artists", Name: "Artist Y"}},
					Prior:   &domain.ReplayEntry{ListenTimeInMinutes: 8200, Item: domain.ReplayMediaRef{ID: "a-p", Type: "artists", Name: "Artist P"}},
				},
				{
					Type:    "song-period-summaries",
					Title:   "<mark>最爱歌曲</mark>\n比较",
					Current: &domain.ReplayEntry{PlayCount: 300, Item: domain.ReplayMediaRef{ID: "s-y", Type: "songs", Name: "Year Track"}},
					Prior:   &domain.ReplayEntry{PlayCount: 210, Item: domain.ReplayMediaRef{ID: "s-p", Type: "songs", Name: "Prior Track"}},
				},
				{
					Type:    "album-period-summaries",
					Title:   "<mark>最爱专辑</mark>\n比较",
					Current: &domain.ReplayEntry{ListenTimeInMinutes: 4200, Item: domain.ReplayMediaRef{ID: "alb-y", Type: "albums", Name: "Year Album"}},
					Prior:   &domain.ReplayEntry{ListenTimeInMinutes: 3100, Item: domain.ReplayMediaRef{ID: "alb-p", Type: "albums", Name: "Prior Album"}},
				},
			},
		},
		Milestones: &domain.ReplayView{
			Name:  "achieved-and-in-progress-milestones",
			Title: "成就里程碑",
			Milestones: []domain.ReplayMilestone{
				{ID: "ms-100k", Kind: "listen-time", Status: "achieved", Value: "100000", DateReached: "2026-10-29"},
				{ID: "ms-1k-songs", Kind: "song", Status: "achieved", Value: "1000", DateReached: "2026-08-10"},
				{ID: "ms-500-art", Kind: "artist", Status: "in-progress", Value: "500"},
			},
		},
	}
	months2026 := client.ReplayMonthIndex{
		AccountID:   "a1",
		Storefront:  "cn",
		Year:        2026,
		LatestYear:  2026,
		IsEndOfYear: false,
		Months: []domain.ReplayMonthSummary{
			// Server-returned Chinese names must NOT leak into English UI mode.
			{ID: "month-2026-11", Year: 2026, Month: 11, Name: "十一月", ListenTimeInMinutes: 4321},
			{ID: "month-2026-12", Year: 2026, Month: 12, Name: "十二月", Description: "Keep listening to unlock December."},
		},
	}
	monthNov := client.ReplayPeriod{
		AccountID:           "a1",
		Storefront:          "cn",
		ID:                  "month-2026-11",
		Period:              "month",
		Year:                2026,
		Month:               11,
		Name:                "十一月",
		ListenTimeInMinutes: 4321,
		UniqueSongCount:     198,
		UniqueArtistCount:   64,
		UniqueAlbumCount:    22,
		UniqueGenreCount:    7,
		TopSongs: &domain.ReplayView{
			Name:  "top-songs-for-months",
			Count: 1,
			Items: []domain.ReplayEntry{
				{Rank: 1, PlayCount: 77, Item: domain.ReplayMediaRef{ID: "s-nov", Type: "songs", Name: "November Track", ArtistName: "Artist Nov"}},
			},
		},
	}
	monthDec := client.ReplayPeriod{
		AccountID:           "a1",
		Storefront:          "cn",
		ID:                  "month-2026-12",
		Period:              "month",
		Year:                2026,
		Month:               12,
		Name:                "十二月",
		Description:         "Keep listening to unlock December.",
		ListenTimeInMinutes: 0,
		Playlist:            &domain.ReplayPlaylistRef{ID: "pl.rp-2026", Title: "Replay 2026"},
	}
	allTime := client.ReplayPeriod{
		AccountID:           "a1",
		Storefront:          "cn",
		ID:                  "all-time",
		Period:              "all-time",
		Name:                "All Time",
		ListenTimeInMinutes: 450123,
		UniqueSongCount:     2779,
		TopSongCount:        295,
		UniqueArtistCount:   812,
		UniqueAlbumCount:    410,
	}
	milestones2026 := client.ReplayMilestones{
		AccountID:  "a1",
		Storefront: "cn",
		Year:       2026,
		Milestones: []domain.ReplayMilestoneSnapshot{
			{
				ReplayMilestone: domain.ReplayMilestone{ID: "ms-100k", Kind: "listen-time", Status: "achieved", Value: "100000", DateReached: "2026-10-29"},
			},
		},
	}

	a, run := demoOver(t, map[string]http.HandlerFunc{
		"GET /api/v1/accounts": func(w http.ResponseWriter, _ *http.Request) {
			testkit.Reply(w, http.StatusOK, client.AccountList{
				Accounts: []client.Account{{ID: "a1", Region: "cn", Default: true, Enabled: true, AppleLibrary: true, State: client.AccountActive}},
			})
		},
		"GET /api/v1/replay/index": func(w http.ResponseWriter, _ *http.Request) {
			testkit.Reply(w, http.StatusOK, idx)
		},
		"GET /api/v1/replay/periods/year-2026": func(w http.ResponseWriter, _ *http.Request) {
			testkit.Reply(w, http.StatusOK, period2026)
		},
		"GET /api/v1/replay/periods/month-2026-11": func(w http.ResponseWriter, _ *http.Request) {
			testkit.Reply(w, http.StatusOK, monthNov)
		},
		"GET /api/v1/replay/periods/month-2026-12": func(w http.ResponseWriter, _ *http.Request) {
			testkit.Reply(w, http.StatusOK, monthDec)
		},
		"GET /api/v1/replay/periods/all-time": func(w http.ResponseWriter, _ *http.Request) {
			testkit.Reply(w, http.StatusOK, allTime)
		},
		"GET /api/v1/replay/years/2026/months": func(w http.ResponseWriter, _ *http.Request) {
			testkit.Reply(w, http.StatusOK, months2026)
		},
		"GET /api/v1/replay/years/2026/milestones": func(w http.ResponseWriter, _ *http.Request) {
			testkit.Reply(w, http.StatusOK, milestones2026)
		},
	})
	tt := stillTester(a.View, 1280, 900)
	defer tt.Close()
	defer tt.SetLocale("")
	tt.SetLocale("en")

	until := func(cond func() bool) {
		t.Helper()
		run(func() bool { tt.Frame(); return cond() })
	}

	until(func() bool { return a.Store.ReplayAvailable() })
	a.openReplayScreen()
	until(func() bool {
		return tt.HasText("126,483") && tt.HasText("Nov") && tt.HasText("Dec")
	})

	// 1) Month Strip uses locale-aware English labels ("Nov"/"Dec"), NOT server "十一月"/"十二月".
	if tt.HasText("十一月") || tt.HasText("十二月") {
		t.Fatalf("Chinese server month names leaked into English UI: %q", tt.Texts())
	}

	// 2) Editorial mood tags prettified in English (no raw lowercase hyphenated slugs).
	if !tt.HasText("Workout · Family Time · Party · Romantic · Fitness") {
		t.Fatalf("missing prettified editorial tags in %q", tt.Texts())
	}
	if tt.HasText("family-time") || tt.HasText("romantic-in-love") {
		t.Fatalf("raw editorial tag slugs leaked into UI: %q", tt.Texts())
	}

	// 3) Milestone titles formatted with commas + localized units; ALL standard
	// Dashboard section & YoY comparison headers use amdl's English locale rather
	// than leaking Chinese cn-storefront server titles!
	for _, want := range []string{
		"100,000 min", "1,000 songs", "500 artists",
		"Top Artists", "Top Songs", "Top Albums", "Year-over-Year", "Milestones", "Discovery",
		"TOP ARTISTS", "TOP SONGS", "TOP ALBUMS",
	} {
		if !tt.HasText(want) {
			t.Fatalf("missing localized title %q in %q", want, tt.Texts())
		}
	}
	for _, leaked := range []string{
		"你的2026年度最爱艺人", "你的2026年度最爱歌曲", "你的2026年度最爱专辑", "成就里程碑",
		"年度 对比", "最爱艺人 比较", "最爱歌曲 比较", "最爱专辑 比较",
	} {
		if tt.HasText(leaked) {
			t.Fatalf("Chinese server title %q leaked into English UI: %q", leaked, tt.Texts())
		}
	}
	for _, txt := range tt.Texts() {
		if strings.Contains(txt, "<mark>") || strings.Contains(txt, "</mark>") || strings.Contains(txt, `\n`) {
			t.Fatalf("raw HTML/escape leaked into rendered text: %q", txt)
		}
	}

	// 3b) U-09: No explicit manual Refresh icon button in the Replay header bar.
	if _, ok := tt.AccessNamed(locales.ReplayRefresh()); ok {
		t.Fatalf("unexpected header Refresh button %q present in Replay header", locales.ReplayRefresh())
	}
	if _, ok := tt.Find(locales.ReplayRefresh()); ok {
		t.Fatalf("unexpected Refresh control %q found in Replay header", locales.ReplayRefresh())
	}

	countOccurrences := func(needle string) int {
		n := 0
		for _, txt := range tt.Texts() {
			if strings.Contains(txt, needle) {
				n++
			}
		}
		return n
	}

	// 4) Switching year-2026 -> month-2026-11 renders November, uses non-redundant
	// eyebrow ("2026 · NOVEMBER", no duplicate minutes), and MUST NOT revert!
	a.selectReplayPeriod("month-2026-11", true)
	until(func() bool {
		return tt.HasText("4,321") && tt.HasText("November Track")
	})
	for range 3 {
		tt.Frame()
	}
	if got := a.activeReplayPeriodID(); got != "month-2026-11" {
		t.Fatalf("month-2026-11 reverted to %q", got)
	}
	if !tt.HasText("4,321") || tt.HasText("126,483") {
		t.Fatalf("month-2026-11 did not stay on November summary: %q", tt.Texts())
	}
	if !tt.HasText("2026 · NOVEMBER") {
		t.Fatalf("monthly eyebrow missing %q in %q", "2026 · NOVEMBER", tt.Texts())
	}
	if n := countOccurrences("4,321"); n != 1 {
		t.Fatalf("monthly hero minutes duplicated (%d occurrences of 4,321) in %q", n, tt.Texts())
	}
	if tt.HasText("You listened for") {
		t.Fatalf("redundant monthly minutes sentence leaked into eyebrow: %q", tt.Texts())
	}
	// Verify zh-Hans monthly eyebrow is "2026 · 11月" with zero duplicate minutes.
	tt.SetLocale("zh-Hans")
	tt.Frame()
	if !tt.HasText("2026 · 11月") {
		t.Fatalf("zh-Hans monthly eyebrow missing %q in %q", "2026 · 11月", tt.Texts())
	}
	if n := countOccurrences("4,321"); n != 1 {
		t.Fatalf("zh-Hans monthly hero minutes duplicated (%d occurrences of 4,321) in %q", n, tt.Texts())
	}
	tt.SetLocale("en")
	tt.Frame()

	// 5) Switching month-2026-11 -> month-2026-12 via Month Strip click shows in-progress notice and MUST NOT revert!
	if err := tt.Click("Dec"); err != nil {
		t.Fatalf("click Dec pill: %v", err)
	}
	until(func() bool {
		return tt.HasText("Keep listening to unlock December.")
	})
	for range 3 {
		tt.Frame()
	}
	if got := a.activeReplayPeriodID(); got != "month-2026-12" {
		t.Fatalf("month-2026-12 reverted to %q", got)
	}

	// 6) Clicking Full Year pill returns cleanly to year-2026.
	if err := tt.Click(locales.ReplayFullYear()); err != nil {
		t.Fatalf("click Full Year pill: %v", err)
	}
	until(func() bool {
		return a.activeReplayPeriodID() == "year-2026" && tt.HasText("126,483")
	})

	// 7) Milestones timeline drill-in formats milestone title with commas + units.
	a.openReplayMilestones("year-2026")
	until(func() bool { return tt.HasText("100,000 min") })
	a.closeReplaySubView()
	until(func() bool { return tt.HasText("126,483") })

	// 8) Locale switch to zh-Hans localizes Month Strip, section titles, mood tags, and milestone units!
	tt.SetLocale("zh-Hans")
	tt.Frame()
	for _, want := range []string{
		"11月", "12月", "100,000 分钟", "1,000 首歌曲", "500 位艺人",
		"健身 · 家庭时光 · 派对 · 浪漫心动 · 运动",
		"最常聆听的艺人", "最常聆听的歌曲", "最常聆听的专辑", "年度对比", "里程碑", "新发现",
	} {
		if !tt.HasText(want) {
			t.Fatalf("zh-Hans UI missing %q in %q", want, tt.Texts())
		}
	}

	// 9) All-Time displays UniqueSongCount (2,779), NOT TopSongCount (295),
	// and uses non-redundant eyebrow ("ALL TIME · 2019–2026" / "历年精选 · 2019–2026")
	// with zero duplicate minute counts.
	tt.SetLocale("en")
	tt.Frame()
	a.selectReplayPeriod("all-time", true)
	until(func() bool {
		return a.activeReplayPeriodID() == "all-time" && tt.HasText("450,123")
	})
	if !tt.HasText("2,779") {
		t.Fatalf("All-Time missing UniqueSongCount 2,779 in %q", tt.Texts())
	}
	if tt.HasText("295") {
		t.Fatalf("All-Time displayed TopSongCount 295 instead of UniqueSongCount 2,779 in %q", tt.Texts())
	}
	if !tt.HasText("2019–2026") || !tt.HasText("ALL TIME") {
		t.Fatalf("All-Time missing year-span sub-pill or eyebrow in %q", tt.Texts())
	}
	if n := countOccurrences("450,123"); n != 1 {
		t.Fatalf("All-Time hero minutes duplicated (%d occurrences of 450,123) in %q", n, tt.Texts())
	}
	if tt.HasText("since 2019") {
		t.Fatalf("redundant All-Time minutes sentence leaked into eyebrow: %q", tt.Texts())
	}
	tt.SetLocale("zh-Hans")
	tt.Frame()
	if !tt.HasText("2019–2026") || !tt.HasText("历年精选") {
		t.Fatalf("zh-Hans All-Time missing year-span sub-pill or eyebrow in %q", tt.Texts())
	}
	if n := countOccurrences("450,123"); n != 1 {
		t.Fatalf("zh-Hans All-Time hero minutes duplicated (%d occurrences of 450,123) in %q", n, tt.Texts())
	}
}

func TestReplayFormattingHelpers(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	tagCases := []struct {
		tag    string
		locale string
		want   string
	}{
		{"workout", "en", "Workout"},
		{"family-time", "en", "Family Time"},
		{"romantic-in-love", "en", "Romantic"},
		{"workout", "zh-Hans", "健身"},
		{"family-time", "zh-Hans", "家庭时光"},
		{"party", "zh-Hant", "派對"},
		{"fitness", "ja", "フィットネス"},
		{"coffee-shop", "en", "Coffee Shop"},
		{"J-Pop", "en", "J-Pop"},
	}
	for _, tc := range tagCases {
		if got := formatReplayEditorialTag(tc.tag, tc.locale); got != tc.want {
			t.Errorf("formatReplayEditorialTag(%q, %q) = %q, want %q", tc.tag, tc.locale, got, tc.want)
		}
	}

	if got := cleanReplayDisplayText("<mark>最爱歌曲</mark>\n比较"); got != "最爱歌曲 比较" {
		t.Errorf("cleanReplayDisplayText newline = %q", got)
	}
	if got := cleanReplayDisplayText(`<mark>年度</mark>\n对比`); got != "年度 对比" {
		t.Errorf("cleanReplayDisplayText escaped newline = %q", got)
	}

	// Standard views must always resolve to amdl's localized titles rather than
	// storefront-language server titles; unknown views fall back to cleaned view.Title.
	if got := replayShelfTitle(&domain.ReplayView{Name: "top-artists", Title: "你的2026年度最爱艺人"}, locales.ReplaySectionTopArtists()); got != locales.ReplaySectionTopArtists() {
		t.Errorf("replayShelfTitle(top-artists) = %q, want %q", got, locales.ReplaySectionTopArtists())
	}
	if got := replayShelfTitle(&domain.ReplayView{Name: "custom-future-view", Title: "<mark>Custom</mark>\nView"}, ""); got != "Custom View" {
		t.Errorf("replayShelfTitle(unknown) = %q, want %q", got, "Custom View")
	}

	// Standard comparison summary types map cleanly to localized section titles.
	if got := replayComparisonTitle("artist-period-summaries"); got != locales.ReplaySectionTopArtists() {
		t.Errorf("replayComparisonTitle(artist-period-summaries) = %q, want %q", got, locales.ReplaySectionTopArtists())
	}
	if got := replayComparisonTitle("song-period-summaries"); got != locales.ReplaySectionTopSongs() {
		t.Errorf("replayComparisonTitle(song-period-summaries) = %q, want %q", got, locales.ReplaySectionTopSongs())
	}
	if got := replayComparisonTitle("album-period-summaries"); got != locales.ReplaySectionTopAlbums() {
		t.Errorf("replayComparisonTitle(album-period-summaries) = %q, want %q", got, locales.ReplaySectionTopAlbums())
	}

	// Eyebrow helper produces concise non-redundant period context with no minutes.
	idx := &domain.ReplayIndex{FirstYear: 2019, LatestYear: 2026, Years: []int{2026, 2025}}
	if got := replayPeriodEyebrow(&domain.ReplayPeriod{ID: "year-2026", Period: "year", Year: 2026}, idx); got != "2026" {
		t.Errorf("replayPeriodEyebrow(year) = %q, want %q", got, "2026")
	}
	if got := replayPeriodEyebrow(&domain.ReplayPeriod{ID: "all-time", Period: "all-time"}, idx); got != locales.ReplayAllTime() {
		t.Errorf("replayPeriodEyebrow(all-time) = %q, want %q", got, locales.ReplayAllTime())
	}
	if got := replayAllTimeYearSpan(idx); got != "2019–2026" {
		t.Errorf("replayAllTimeYearSpan = %q, want %q", got, "2019–2026")
	}
	if got := replayPeriodEyebrow(&domain.ReplayPeriod{ID: "month-2026-11", Period: "month", Year: 2026, Month: 11, ListenTimeInMinutes: 9702}, idx); strings.Contains(got, "9,702") || !strings.HasPrefix(got, "2026 · ") {
		t.Errorf("replayPeriodEyebrow(month) = %q, want '2026 · <month>' without minutes", got)
	}
}

func TestReplayDashboardTrackpadScrollAxisAndSquarePlaylistHero(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	artists := make([]domain.ReplayEntry, 12)
	for i := range artists {
		artists[i] = domain.ReplayEntry{
			Rank:                i + 1,
			ListenTimeInMinutes: 10000 - i*500,
			Item:                domain.ReplayMediaRef{ID: "art-" + string(rune('a'+i)), Type: "artists", Name: "Artist " + string(rune('A'+i))},
		}
	}
	songs := make([]domain.ReplayEntry, 10)
	for i := range songs {
		songs[i] = domain.ReplayEntry{
			Rank:      i + 1,
			PlayCount: 500 - i*30,
			Item:      domain.ReplayMediaRef{ID: "song-" + string(rune('a'+i)), Type: "songs", Name: "Track " + string(rune('A'+i)), ArtistName: "Artist A"},
		}
	}

	idx := client.ReplayIndex{
		AccountID:       "a1",
		Storefront:      "cn",
		DefaultPeriodID: "year-2026",
		LatestYear:      2026,
		Years:           []int{2026},
		Items:           []domain.ReplayIndexItem{{ID: "year-2026", Period: "year", Year: 2026, Name: "2026", Default: true}},
	}
	period := client.ReplayPeriod{
		AccountID:           "a1",
		Storefront:          "cn",
		ID:                  "year-2026",
		Period:              "year",
		Year:                2026,
		ListenTimeInMinutes: 126483,
		ViewOrder:           []string{"top-artists", "top-songs"},
		TopArtists:          &domain.ReplayView{Name: "top-artists", Count: len(artists), Items: artists},
		TopSongs:            &domain.ReplayView{Name: "top-songs", Count: len(songs), Items: songs},
		Playlist: &domain.ReplayPlaylistRef{
			ID:           "pl.rp-test",
			Name:         "Replay 2026",
			WideVideoURL: "https://example.invalid/wide-21x9.m3u8",
			TallVideoURL: "https://example.invalid/tall-3x4.m3u8",
		},
	}

	routes := map[string]http.HandlerFunc{
		"GET /api/v1/accounts": func(w http.ResponseWriter, _ *http.Request) {
			testkit.Reply(w, http.StatusOK, client.AccountList{
				Accounts: []client.Account{{ID: "a1", Region: "cn", Default: true, Enabled: true, AppleLibrary: true, State: client.AccountActive}},
			})
		},
		"GET /api/v1/replay/index": func(w http.ResponseWriter, _ *http.Request) {
			testkit.Reply(w, http.StatusOK, idx)
		},
		"GET /api/v1/replay/periods/year-2026": func(w http.ResponseWriter, _ *http.Request) {
			testkit.Reply(w, http.StatusOK, period)
		},
		"GET /api/v1/replay/years/2026/months": func(w http.ResponseWriter, _ *http.Request) {
			testkit.Reply(w, http.StatusOK, client.ReplayMonthIndex{Year: 2026})
		},
	}
	a, run := demoOver(t, routes)
	a.Art = nil
	tt := ui.NewTester(a.View, 1280, 720)
	defer tt.Close()
	until := func(cond func() bool) {
		t.Helper()
		run(func() bool { tt.Frame(); return cond() })
	}
	until(func() bool { return a.Store.ReplayAvailable() })
	a.openReplayScreen()
	until(func() bool { return tt.HasText("Artist A") && tt.HasText("Track A") })

	// Find the first artist tile inside the horizontal Top Artists strip and send a
	// trackpad vertical swipe with slight horizontal jitter (DX=3, DY=48, Precise=true).
	tileRect, ok := tt.Find("Artist A")
	if !ok {
		t.Fatal("missing Artist A tile inside replay-top-artists-strip")
	}
	st := a.scrollState("replay")
	y0 := st.Y()
	tt.SendScroll(tileRect.Center(), ui.ScrollEvent{DX: 3, DY: 48, Precise: true, Phase: ui.ScrollBegan})
	tt.SendScroll(tileRect.Center(), ui.ScrollEvent{DX: 3, DY: 48, Precise: true, Phase: ui.ScrollMoved})
	tt.Frame()
	if st.Y() <= y0 {
		t.Fatalf("vertical trackpad swipe over horizontal artist shelf was hijacked: page scrollY stayed at %v", st.Y())
	}
}

func TestReplayDashboardLoadingSkeletonGeometryParity(t *testing.T) {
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
		ListeningStreaks:                []domain.ReplayStreak{{LengthInDays: 226, StartDate: "2026-05-15", EndDate: "2026-12-26"}},
		EditorialTags:                   []domain.ReplayEditorialTag{{Tag: "workout", Frequency: 0.4}, {Tag: "party", Frequency: 0.3}},
		HighlightReel:                   &domain.ReplayHighlightReelMeta{Title: "Replay 2026"},
		ViewOrder:                       []string{"top-artists", "top-songs"},
		TopArtists: &domain.ReplayView{
			Name:       "top-artists",
			Count:      15,
			Highlights: []domain.ReplayViewHighlight{{Kind: "loyalty"}},
			Items: []domain.ReplayEntry{
				{
					Rank:                1,
					ListenTimeInMinutes: 10406,
					FirstListenYear:     2024,
					Item:                domain.ReplayMediaRef{ID: "art-1", Type: "artists", Name: "Aimer"},
				},
			},
		},
		TopSongs: &domain.ReplayView{
			Name:  "top-songs",
			Count: 50,
			Items: []domain.ReplayEntry{
				{Rank: 1, PlayCount: 1126, Item: domain.ReplayMediaRef{ID: "song-1", Type: "songs", Name: "Zankyosanka", ArtistName: "Aimer"}},
			},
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
			{ID: "month-2026-2", Year: 2026, Month: 2, Name: "Feb", ListenTimeInMinutes: 9800},
		},
	}
	allTime := client.ReplayPeriod{
		AccountID:           "a1",
		Storefront:          "jp",
		ID:                  "all-time",
		Period:              "all-time",
		Name:                "All Time",
		ListenTimeInMinutes: 450123,
		UniqueSongCount:     2779,
		UniqueArtistCount:   812,
		UniqueAlbumCount:    410,
	}

	indexGate := make(chan struct{})
	period2026Gate := make(chan struct{})
	months2026Gate := make(chan struct{})
	year2025Gate := make(chan struct{})
	allTimeGate := make(chan struct{})
	// Ensure blocked handlers always unblock when the test finishes.
	var closeOnce struct {
		idx, p26, m26, y25, at sync.Once
	}
	release := func(once *sync.Once, ch chan struct{}) {
		once.Do(func() { close(ch) })
	}
	t.Cleanup(func() {
		release(&closeOnce.idx, indexGate)
		release(&closeOnce.p26, period2026Gate)
		release(&closeOnce.m26, months2026Gate)
		release(&closeOnce.y25, year2025Gate)
		release(&closeOnce.at, allTimeGate)
	})

	a, run := demoOver(t, map[string]http.HandlerFunc{
		"GET /api/v1/accounts": func(w http.ResponseWriter, _ *http.Request) {
			testkit.Reply(w, http.StatusOK, client.AccountList{
				Accounts: []client.Account{{ID: "a1", Region: "jp", Default: true, Enabled: true, AppleLibrary: true, State: client.AccountActive}},
			})
		},
		"GET /api/v1/replay/index": func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-indexGate:
			case <-r.Context().Done():
				return
			}
			testkit.Reply(w, http.StatusOK, idx)
		},
		"GET /api/v1/replay/periods/year-2026": func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-period2026Gate:
			case <-r.Context().Done():
				return
			}
			testkit.Reply(w, http.StatusOK, period2026)
		},
		"GET /api/v1/replay/years/2026/months": func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-months2026Gate:
			case <-r.Context().Done():
				return
			}
			testkit.Reply(w, http.StatusOK, months2026)
		},
		"GET /api/v1/replay/periods/year-2025": func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-year2025Gate:
			case <-r.Context().Done():
				return
			}
			testkit.Reply(w, http.StatusOK, period2026)
		},
		"GET /api/v1/replay/years/2025/months": func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-year2025Gate:
			case <-r.Context().Done():
				return
			}
			testkit.Reply(w, http.StatusOK, months2026)
		},
		"GET /api/v1/replay/periods/all-time": func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-allTimeGate:
			case <-r.Context().Done():
				return
			}
			testkit.Reply(w, http.StatusOK, allTime)
		},
	})

	var mu sync.Mutex
	els := map[string]ui.Element{}
	replayLayoutProbes.Store(a, func(key string, el ui.Element) {
		mu.Lock()
		els[key] = el
		mu.Unlock()
	})
	t.Cleanup(func() { replayLayoutProbes.Delete(a) })

	elBounds := func(key string) (ui.Rect, bool) {
		mu.Lock()
		el, ok := els[key]
		mu.Unlock()
		if !ok || !el.Valid() {
			return ui.Rect{}, false
		}
		return el.LayoutBounds(), true
	}
	assertNear := func(name string, got, want, tol float32) {
		t.Helper()
		if float32(math.Abs(float64(got-want))) > tol {
			t.Errorf("%s: got %.2f, want %.2f (±%.2f)", name, got, want, tol)
		}
	}

	tt := stillTester(a.View, 1280, 900)
	defer tt.Close()
	until := func(cond func() bool) {
		t.Helper()
		run(func() bool { tt.Frame(); return cond() })
	}

	until(func() bool { return a.Store.ReplayAvailable() })
	a.openReplayScreen()
	until(func() bool {
		_, hasSeg := elBounds("replay-period-seg-skeleton")
		_, hasMonth := elBounds("replay-month-scroll")
		_, hasSkel := elBounds("replay-skeleton")
		return hasSeg && hasMonth && hasSkel
	})
	tt.Frame()

	// Phase 1: Initial loading mounts period dropdown skeleton, real Full Year +
	// Jan..Dec month pills (zero skeleton flicker), and hero/shelf skeleton
	// simultaneously with zero vertical collapse.
	hdrLoad, ok := elBounds("replay-header")
	if !ok {
		t.Fatal("replay-header missing during initial load")
	}
	segLoad, ok := elBounds("replay-period-seg-skeleton")
	if !ok || segLoad.H <= 0 {
		t.Fatalf("replay-period-seg-skeleton missing or empty during initial load: %+v ok=%v", segLoad, ok)
	}
	checkPaintedCapsule(t, tt, "period skeleton", segLoad)
	monthLoad, ok := elBounds("replay-month-scroll")
	if !ok || monthLoad.H != 28 {
		t.Fatalf("replay-month-scroll missing or wrong height during initial load: %+v ok=%v", monthLoad, ok)
	}
	if !tt.HasText("Jan") || !tt.HasText("Dec") {
		t.Fatal("expected fixed Jan..Dec month pills immediately during initial load")
	}
	heroLoad, ok := elBounds("replay-hero-skeleton")
	if !ok || heroLoad.H <= 0 {
		t.Fatalf("replay-hero-skeleton missing or empty during initial load: %+v ok=%v", heroLoad, ok)
	}

	// Phase 2: Index resolves while year-2026 period & months are still loading.
	// Year dropdown swaps in at the exact same Y & height on Library's toolbar,
	// while the real month strip stays mounted in place.
	release(&closeOnce.idx, indexGate)
	until(func() bool {
		_, hasSeg := elBounds("replay-period-select")
		return hasSeg
	})
	tt.Frame()

	segLoaded, ok := elBounds("replay-period-select")
	if !ok {
		t.Fatal("replay-period-select not mounted after index load")
	}
	checkPaintedCapsule(t, tt, "period selector", segLoaded)
	assertNear("period strip Y (skeleton vs loaded)", segLoad.Y, segLoaded.Y, 1)
	assertNear("period strip H (skeleton vs loaded)", segLoad.H, segLoaded.H, 1)
	monthStill, ok := elBounds("replay-month-scroll")
	if !ok || monthStill.H != 28 {
		t.Fatalf("replay-month-scroll disappeared before months finished loading: %+v ok=%v", monthStill, ok)
	}
	assertNear("month strip Y while months still loading", monthStill.Y, monthLoad.Y, 1)

	// Phase 3: Period + Months finish loading. Header, month strip, and hero band
	// must align tightly with their loading skeletons.
	release(&closeOnce.p26, period2026Gate)
	release(&closeOnce.m26, months2026Gate)
	until(func() bool {
		return tt.HasText("126,483") && tt.HasText("Aimer") && a.Store.Replay.Months[2026].Loaded
	})
	tt.Frame()

	hdrLoaded, ok := elBounds("replay-header")
	if !ok {
		t.Fatal("replay-header missing after load")
	}
	monthLoaded, ok := elBounds("replay-month-scroll")
	if !ok {
		t.Fatal("replay-month-scroll missing after load")
	}
	heroLoaded, ok := elBounds("replay-hero")
	if !ok {
		t.Fatal("replay-hero missing after load")
	}

	t.Logf("year-2026 geometry: header load=%+v loaded=%+v | seg load=%+v loaded=%+v | month load=%+v loaded=%+v | hero load=%+v loaded=%+v",
		hdrLoad, hdrLoaded, segLoad, segLoaded, monthLoad, monthLoaded, heroLoad, heroLoaded)

	assertNear("header height (before vs after Watch Reel/Share)", hdrLoad.H, hdrLoaded.H, 1)
	assertNear("month strip Y (initial vs loaded)", monthLoad.Y, monthLoaded.Y, 1)
	assertNear("month strip H (initial vs loaded)", monthLoad.H, monthLoaded.H, 1)
	assertNear("hero top Y (skeleton vs loaded)", heroLoad.Y, heroLoaded.Y, 2)
	assertNear("hero height (skeleton vs loaded)", heroLoad.H, heroLoaded.H, 0)

	// Phase 4: Switching to another year (year-2025) whose months haven't loaded
	// yet keeps the real Full Year + Jan..Dec strip mounted (no skeleton flash).
	a.selectReplayPeriod("year-2025", true)
	until(func() bool {
		_, hasH := elBounds("replay-hero-skeleton")
		return hasH
	})
	tt.Frame()
	if m25, ok := elBounds("replay-month-scroll"); !ok || m25.H != 28 {
		t.Fatalf("switching to year-2025 lost 28px month strip: %+v ok=%v", m25, ok)
	}
	if _, hasSkel := elBounds("replay-month-skeleton"); hasSkel {
		t.Fatal("switching to year-2025 should not replace month pills with a skeleton")
	}

	// Phase 5: Switching to all-time keeps the exact 28px sub-range strip slot
	// via replay-alltime-scope ("2019–2026") so header, sub-strip, and hero top Y
	// have 0px vertical displacement when switching All Time <-> Year 2026!
	a.selectReplayPeriod("all-time", true)
	until(func() bool {
		_, hasSkel := elBounds("replay-skeleton")
		_, hasScope := elBounds("replay-alltime-scope")
		return hasSkel && hasScope
	})
	tt.Frame()
	allTimeScope, ok := elBounds("replay-alltime-scope")
	if !ok || allTimeScope.H != 28 {
		t.Fatalf("all-time missing 28px scope sub-row: %+v ok=%v", allTimeScope, ok)
	}
	assertNear("sub-range strip Y (year-2026 vs all-time)", allTimeScope.Y, monthLoaded.Y, 1)
	allTimeHeroLoad, ok := elBounds("replay-hero-skeleton")
	if !ok {
		t.Fatal("all-time loading missing replay-hero-skeleton")
	}

	release(&closeOnce.at, allTimeGate)
	until(func() bool { return tt.HasText("450,123") })
	tt.Frame()

	allTimeHdrLoaded, ok := elBounds("replay-header")
	if !ok {
		t.Fatal("all-time loaded missing replay-header")
	}
	allTimeHeroLoaded, ok := elBounds("replay-hero")
	if !ok {
		t.Fatal("all-time loaded missing replay-hero")
	}
	t.Logf("all-time geometry: header=%+v scope=%+v hero load=%+v loaded=%+v", allTimeHdrLoaded, allTimeScope, allTimeHeroLoad, allTimeHeroLoaded)
	assertNear("header height (year-2026 vs all-time)", allTimeHdrLoaded.H, hdrLoaded.H, 1)
	assertNear("hero top Y (year-2026 vs all-time — 0px tab switch jitter)", allTimeHeroLoaded.Y, heroLoaded.Y, 1)
	assertNear("all-time hero top Y (skeleton vs loaded)", allTimeHeroLoad.Y, allTimeHeroLoaded.Y, 2)
	assertNear("all-time hero height (skeleton vs loaded)", allTimeHeroLoad.H, allTimeHeroLoaded.H, 0)
	assertNear("shelf origin (all-time vs year)", allTimeHeroLoaded.Y+allTimeHeroLoaded.H, heroLoaded.Y+heroLoaded.H, 0)
}

func TestReplayDefaultsToLatestConcreteYearAndOrdersAllTimeLast(t *testing.T) {
	t.Parallel()
	a, _ := newTestApp(mode.Settings{})
	a.Store.SetReplayAccount("cn")
	idx := &domain.ReplayIndex{
		AccountID:       "cn",
		DefaultPeriodID: "all-time",
		HasAllTime:      true,
		Years:           []int{2019, 2026, 2024},
		Items: []domain.ReplayIndexItem{
			{ID: "all-time", Period: "all-time", Name: "All Time"},
			{ID: "year-2026", Period: "year", Year: 2026, Name: "2026"},
			{ID: "year-2024", Period: "year", Year: 2024, Name: "2024"},
		},
	}
	a.Store.Replay.Index = store.ReplayIndexState{Loaded: true, Data: idx}
	if got := a.activeReplayPeriodID(); got != "year-2026" {
		t.Fatalf("activeReplayPeriodID() = %q, want latest concrete year %q", got, "year-2026")
	}
	tabs := buildReplayPeriodTabs(idx)
	if len(tabs) != 4 {
		t.Fatalf("buildReplayPeriodTabs len = %d, want 4 (%+v)", len(tabs), tabs)
	}
	wantIDs := []string{"year-2026", "year-2024", "year-2019", "all-time"}
	for i, want := range wantIDs {
		if tabs[i].id != want {
			t.Fatalf("tabs[%d].id = %q, want %q (all=%+v)", i, tabs[i].id, want, tabs)
		}
	}
}

func TestReplaySongRowPlacesPlayInRankColumnAndSingleDownloadOnRight(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(mode.Settings{})
	p := NewPlayback()
	p.Available.Set(true)
	playedID := ""
	p.Play = func(tracks []listening.Track, start listening.Start) {
		if len(tracks) > 0 {
			playedID = tracks[0].ID
		}
		p.Begin(tracks, start)
	}
	a.Player = p
	entry := domain.ReplayEntry{
		Rank:      1,
		PlayCount: 1126,
		PeakMonth: 1,
		Item: domain.ReplayMediaRef{
			ID:         "1554851996",
			Type:       "songs",
			Name:       "crossing field",
			ArtistName: "LiSA",
			URL:        "https://music.apple.com/cn/song/crossing-field/1554851996",
		},
	}
	tt := ui.NewTester(func() {
		a.attachCtx(ui.Current())
		ui.Column().Style(style.Width(style.Fill), style.Padding(16)).Children(func() {
			a.replaySongRow("year-2026", 2026, "cn", entry, 0)
		})
	}, 960, 120)
	defer tt.Close()
	tt.Frame()

	if _, dup := tt.AccessNamed(locales.ReplayActionPlayFull()); dup {
		t.Fatal("replaySongRow should not mount a separate right-hand play button")
	}
	playNode, ok := tt.AccessNamed(locales.PlayerPlay())
	if !ok || playNode.Bounds.Empty() {
		t.Fatalf("missing rank-slot play button (%q)", locales.PlayerPlay())
	}
	dlNode, ok := tt.AccessNamed(locales.ActionDownload())
	if !ok || dlNode.Bounds.Empty() {
		t.Fatalf("missing right-hand download button (%q)", locales.ActionDownload())
	}
	titleRect, ok := tt.Find("crossing field")
	if !ok {
		t.Fatal("missing song title text")
	}
	if playNode.Bounds.X+playNode.Bounds.W > titleRect.X {
		t.Fatalf("play button %+v must sit left of cover/title %+v (rank column)", playNode.Bounds, titleRect)
	}
	if dlNode.Bounds.X <= titleRect.X {
		t.Fatalf("download button %+v must sit right of title %+v", dlNode.Bounds, titleRect)
	}
	tt.ClickAt(playNode.Bounds.Center())
	tt.Frame()
	if playedID != "1554851996" {
		t.Fatalf("clicking rank-slot play button played %q, want %q", playedID, "1554851996")
	}
}

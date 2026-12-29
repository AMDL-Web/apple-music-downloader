package ui

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/artwork"
	"amdl/apps/desktop/internal/listening"
	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
)

type replayTestRoundTripper func(*http.Request) (*http.Response, error)

func (f replayTestRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func replayNoopHTTPTransport() http.RoundTripper {
	return replayTestRoundTripper(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusNotFound,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader("")),
			Request:    r,
		}, nil
	})
}

func makeFull2026ReplayFixture() (*client.ReplayPeriod, *client.ReplayMonthsAbridged) {
	period := &client.ReplayPeriod{
		AccountID:                       "jp",
		Storefront:                      "jp",
		ID:                              "year-2026",
		Period:                          "year",
		Name:                            "Replay 2026",
		Year:                            2026,
		ListenTimeInMinutes:             126483,
		DailyAverageListenTimeInMinutes: 347,
		UniqueSongCount:                 1420,
		UniqueArtistCount:               312,
		UniqueAlbumCount:                245,
		UniqueGenreCount:                18,
		AchievedMilestoneCount:          13,
		ListeningStreaks: []client.ReplayStreak{
			{LengthInDays: 42, StartDate: "2026-01-10", EndDate: "2026-02-20"},
			{LengthInDays: 226, StartDate: "2026-05-15", EndDate: "2026-12-26"},
		},
		EditorialTags: []client.ReplayEditorialTag{
			{Tag: "late-night", Frequency: 0.42},
			{Tag: "chill", Frequency: 0.31},
		},
		AllTimeTopArtists: []client.ReplayEntry{
			{
				Rank:                1,
				ListenTimeInMinutes: 48200,
				Item: client.ReplayMediaRef{
					ID:         "artist-alltime",
					Type:       "artists",
					Name:       "YOASOBI",
					ArtworkURL: "https://example.invalid/art/yoasobi/{w}x{h}.jpg",
				},
			},
		},
		TopArtists: &client.ReplayView{
			Name: "top-artists",
			Items: []client.ReplayEntry{
				{
					Rank:                1,
					ListenTimeInMinutes: 10406,
					FirstListenYear:     2024,
					InsightKinds:        []string{"top-500"},
					InsightHistory: []client.ReplayInsightHistory{
						{Kind: "top-500", AchievedYears: []int{2026}, OccurrenceCount: 2},
						{Kind: "top-100", AchievedYears: []int{2025}, OccurrenceCount: 2},
					},
					Item: client.ReplayMediaRef{
						ID:             "artist-1",
						Type:           "artists",
						Name:           "LiSA",
						ArtworkURL:     "https://example.invalid/art/lisa/{w}x{h}.jpg",
						SquareVideoURL: "https://example.invalid/video/lisa.m3u8",
					},
					TrackPreviews: []client.ReplayMediaRef{
						{ID: "song-lisa-2", Name: "Gurenge", ArtistName: "LiSA", PreviewURL: "https://example.invalid/preview/song-lisa-2.m4a"},
					},
				},
				{
					Rank:                2,
					ListenTimeInMinutes: 6120,
					Item: client.ReplayMediaRef{
						ID:         "artist-2",
						Type:       "artists",
						Name:       "Aimer",
						ArtworkURL: "https://example.invalid/art/aimer/{w}x{h}.jpg",
					},
				},
			},
		},
		TopSongs: &client.ReplayView{
			Name: "top-songs",
			Items: []client.ReplayEntry{
				{
					Rank:      1,
					PlayCount: 1126,
					PeakMonth: 1,
					Item: client.ReplayMediaRef{
						ID:             "100001",
						Type:           "songs",
						Name:           "crossing field",
						ArtistName:     "LiSA",
						AlbumName:      "LANDSPACE",
						ArtworkURL:     "https://example.invalid/art/song1/{w}x{h}.jpg",
						PreviewURL:     "https://example.invalid/preview/song1.m4a",
						SquareVideoURL: "https://example.invalid/video/song1.m3u8",
					},
				},
				{
					Rank:      2,
					PlayCount: 740,
					PeakMonth: 4,
					Item: client.ReplayMediaRef{
						ID:         "100002",
						Type:       "songs",
						Name:       "Zankyosanka",
						ArtistName: "Aimer",
						AlbumName:  "Open a Door",
						ArtworkURL: "https://example.invalid/art/song2/{w}x{h}.jpg",
						PreviewURL: "https://example.invalid/preview/song2.m4a",
					},
				},
				{
					Rank:      3,
					PlayCount: 530,
					Item: client.ReplayMediaRef{
						ID:         "100003",
						Type:       "songs",
						Name:       "Idol",
						ArtistName: "YOASOBI",
						ArtworkURL: "https://example.invalid/art/song3/{w}x{h}.jpg",
						PreviewURL: "https://example.invalid/preview/song3.m4a",
					},
				},
				{
					Rank:      4,
					PlayCount: 410,
					Item: client.ReplayMediaRef{
						ID:         "100004",
						Type:       "songs",
						Name:       "KICK BACK",
						ArtistName: "Kenshi Yonezu",
						ArtworkURL: "https://example.invalid/art/song4/{w}x{h}.jpg",
						PreviewURL: "https://example.invalid/preview/song4.m4a",
					},
				},
				{
					Rank:      5,
					PlayCount: 380,
					Item: client.ReplayMediaRef{
						ID:         "100005",
						Type:       "songs",
						Name:       "Night Dancer",
						ArtistName: "imase",
						ArtworkURL: "https://example.invalid/art/song5/{w}x{h}.jpg",
						PreviewURL: "https://example.invalid/preview/song5.m4a",
					},
				},
				{
					Rank:      6,
					PlayCount: 310,
					Item: client.ReplayMediaRef{
						ID:         "100006",
						Type:       "songs",
						Name:       "Bling-Bang-Bang-Born",
						ArtistName: "Creepy Nuts",
						ArtworkURL: "https://example.invalid/art/song6/{w}x{h}.jpg",
						PreviewURL: "https://example.invalid/preview/song6.m4a",
					},
				},
				{
					Rank:      7,
					PlayCount: 290,
					Item: client.ReplayMediaRef{
						ID:         "100007",
						Type:       "songs",
						Name:       "Otonoke",
						ArtistName: "Creepy Nuts",
						ArtworkURL: "https://example.invalid/art/song7/{w}x{h}.jpg",
						PreviewURL: "https://example.invalid/preview/song7.m4a",
					},
				},
				{
					Rank:      8,
					PlayCount: 250,
					Item: client.ReplayMediaRef{
						ID:         "100008",
						Type:       "songs",
						Name:       "Suzume",
						ArtistName: "RADWIMPS",
						ArtworkURL: "https://example.invalid/art/song8/{w}x{h}.jpg",
						PreviewURL: "https://example.invalid/preview/song8.m4a",
					},
				},
			},
		},
		TopAlbums: &client.ReplayView{
			Name: "top-albums",
			Items: []client.ReplayEntry{
				{
					Rank:                1,
					ListenTimeInMinutes: 5822,
					Item: client.ReplayMediaRef{
						ID:             "alb-1",
						Type:           "albums",
						Name:           "HALO - EP",
						ArtistName:     "NOMELON NOLEMON",
						ArtworkURL:     "https://example.invalid/art/alb1/{w}x{h}.jpg",
						SquareVideoURL: "https://example.invalid/video/alb1.m3u8",
					},
					TopSong: &client.ReplayMediaRef{
						ID:         "100099",
						Type:       "songs",
						Name:       "ミッドナイト・リフレクション",
						ArtistName: "NOMELON NOLEMON",
						PreviewURL: "https://example.invalid/preview/alb-loop.m4a",
					},
				},
				{
					Rank:                2,
					ListenTimeInMinutes: 3400,
					Item: client.ReplayMediaRef{
						ID:         "alb-2",
						Type:       "albums",
						Name:       "LANDSPACE",
						ArtistName: "LiSA",
						ArtworkURL: "https://example.invalid/art/alb2/{w}x{h}.jpg",
					},
				},
				{
					Rank:                3,
					ListenTimeInMinutes: 2100,
					Item: client.ReplayMediaRef{
						ID:         "alb-3",
						Type:       "albums",
						Name:       "THE BOOK",
						ArtistName: "YOASOBI",
						ArtworkURL: "https://example.invalid/art/alb3/{w}x{h}.jpg",
					},
				},
			},
		},
		TopGenres: &client.ReplayView{
			Name: "top-genres",
			Items: []client.ReplayEntry{
				{Rank: 1, GenreName: "Anime", ListenTimeInMinutes: 42000},
				{Rank: 2, GenreName: "J-Pop", ListenTimeInMinutes: 31500},
				{Rank: 3, GenreName: "Rock", ListenTimeInMinutes: 18400},
				{Rank: 4, GenreName: "Electronic", ListenTimeInMinutes: 9100},
				{Rank: 5, GenreName: "Soundtrack", ListenTimeInMinutes: 6200},
			},
		},
		HighestMilestones: []client.ReplayMilestone{
			{ID: "ms-min", Kind: "listen-time", Name: "100,000 min", Value: "100000", DateReached: "2026-10-14", ListenTimeInMinutes: 100063, ArtworkDarkURL: "https://example.invalid/ms/100k.png"},
			{ID: "ms-songs", Kind: "song", Name: "1,000 songs", Value: "1000", DateReached: "2026-08-03", ListenTimeInMinutes: 69891, ArtworkDarkURL: "https://example.invalid/ms/1k.png"},
			{ID: "ms-artists", Kind: "artist", Name: "500 artists", Value: "500", DateReached: "2026-11-22", ListenTimeInMinutes: 108769, ArtworkDarkURL: "https://example.invalid/ms/500.png"},
		},
		Milestones: &client.ReplayView{
			Name:  "milestones",
			Count: 20,
			Milestones: []client.ReplayMilestone{
				{ID: "m-1", Kind: "listen-time", DateReached: "2026-01-15"},
				{ID: "m-2", Kind: "listen-time", DateReached: "2026-03-01"},
				{ID: "m-3", Kind: "listen-time", DateReached: "2026-05-10"},
				{ID: "m-4", Kind: "listen-time", DateReached: "2026-07-20"},
				{ID: "m-5", Kind: "listen-time", DateReached: "2026-10-14"},
				{ID: "m-6", Kind: "listen-time", Status: "in-progress"},
				{ID: "m-7", Kind: "listen-time", Status: "in-progress"},
				{ID: "m-8", Kind: "listen-time", Status: "in-progress"},
				{ID: "s-1", Kind: "song", DateReached: "2026-02-01"},
				{ID: "s-2", Kind: "song", DateReached: "2026-04-12"},
				{ID: "s-3", Kind: "song", DateReached: "2026-06-18"},
				{ID: "s-4", Kind: "song", DateReached: "2026-08-03"},
				{ID: "s-5", Kind: "song", Status: "in-progress"},
				{ID: "s-6", Kind: "song", Status: "in-progress"},
				{ID: "a-1", Kind: "artist", DateReached: "2026-02-14"},
				{ID: "a-2", Kind: "artist", DateReached: "2026-05-22"},
				{ID: "a-3", Kind: "artist", DateReached: "2026-09-09"},
				{ID: "a-4", Kind: "artist", DateReached: "2026-11-22"},
				{ID: "a-5", Kind: "artist", Status: "in-progress"},
				{ID: "a-6", Kind: "artist", Status: "in-progress"},
			},
		},
		Playlist: &client.ReplayPlaylistRef{
			ID:         "pl.rp-2026test",
			Name:       "Replay 2026",
			Title:      "Replay 2026",
			ArtworkURL: "https://example.invalid/art/replay2026/{w}x{h}.jpg",
		},
	}

	months := make([]client.ReplayMonthAbridged, 0, 12)
	for m := 1; m <= 12; m++ {
		artist := "LiSA"
		if m%2 == 0 {
			artist = "Aimer"
		}
		months = append(months, client.ReplayMonthAbridged{
			ID:                  fmt.Sprintf("month-2026-%d", m),
			Year:                2026,
			Month:               m,
			ListenTimeInMinutes: 8000 + m*250,
			TopArtists: []client.ReplayMediaRef{
				{ID: fmt.Sprintf("ma-%d", m), Name: artist, ArtworkURL: fmt.Sprintf("https://example.invalid/art/m%d/{w}x{h}.jpg", m)},
			},
		})
	}
	abridged := &client.ReplayMonthsAbridged{
		AccountID:  "jp",
		Storefront: "jp",
		Year:       2026,
		Months:     months,
	}
	return period, abridged
}

func TestReplayHighlightSlidesFull2026Deck(t *testing.T) {
	t.Parallel()
	period, abridged := makeFull2026ReplayFixture()
	slides := buildReplayHighlightSlides(period, abridged)

	wantKinds := []replayHighlightSlideKind{
		slideCover,
		slideIntro,
		slideTopArtist,
		slideMonthlyArtists,
		slideTopListener,
		slideTopSong,
		slideTopAlbum,
		slideMilestones,
		slideStreakGenres,
		slideOutro,
	}
	if len(slides) != len(wantKinds) {
		t.Fatalf("buildReplayHighlightSlides built %d slides, want %d", len(slides), len(wantKinds))
	}
	for i, want := range wantKinds {
		if slides[i].Kind != want {
			t.Errorf("slide[%d].Kind = %q, want %q", i, slides[i].Kind, want)
		}
	}

	if slides[0].FallbackRGB != replayCoverFallbackRGB || len(slides[0].CoverArtworks) != 3 {
		t.Errorf("cover slide = %+v, want fallback #F28D09 and 3 collage covers", slides[0])
	}
	if wantTrio := []string{"LiSA", "crossing field", "HALO - EP"}; !slices.Equal(slides[0].CoverTrio, wantTrio) {
		t.Errorf("cover slide CoverTrio = %v, want %v", slides[0].CoverTrio, wantTrio)
	}
	if slides[1].TotalMinutes != 126483 || slides[1].DailyMinutes != 347 || slides[1].MoodTag != "Late Night" {
		t.Errorf("intro slide = %+v", slides[1])
	}
	if slides[2].PrimaryName != "LiSA" || slides[2].FirstYear != 2024 || slides[2].MotionVideoURL == "" {
		t.Errorf("top artist slide = %+v", slides[2])
	}
	if len(slides[3].MonthlyArtists) != 12 {
		t.Errorf("monthly artists len = %d, want 12", len(slides[3].MonthlyArtists))
	}
	if slides[4].ListenerNum != "500" || slides[4].ListenerHist != "2026 Top 500 · 2025 Top 100" || slides[4].MotionVideoURL == "" {
		t.Errorf("top listener slide = %+v", slides[4])
	}
	if slides[5].PrimaryName != "crossing field" || slides[5].PeakMonth != 1 || slides[5].MotionVideoURL == "" {
		t.Errorf("top song slide = %+v", slides[5])
	}
	if slides[6].PrimaryName != "HALO - EP" || slides[6].LoopSongName != "ミッドナイト・リフレクション" || slides[6].MotionVideoURL == "" {
		t.Errorf("top album slide = %+v", slides[6])
	}
	if !slides[7].FixedColor || slides[7].FallbackRGB != replayMilestoneRGB || slides[7].AchievedCount != 13 || len(slides[7].Milestones) != 3 {
		t.Errorf("milestones slide = %+v", slides[7])
	}
	if slides[7].MilestoneTotal != 20 || len(slides[7].MilestoneBreakdown) != 3 {
		t.Errorf("milestones summary = total=%d breakdown=%+v, want total=20 and 3 breakdown rows", slides[7].MilestoneTotal, slides[7].MilestoneBreakdown)
	}
	if slides[8].Streak == nil || slides[8].Streak.LengthInDays != 226 || len(slides[8].GenreBars) != 5 {
		t.Errorf("streak/genres slide = %+v", slides[8])
	}
	if slides[9].FallbackRGB != replayOutroFallbackRGB || slides[9].Playlist == nil || slides[9].Playlist.ID != "pl.rp-2026test" {
		t.Errorf("outro slide = %+v", slides[9])
	}
}

func TestReplayHighlightSlidesConditionalOmissions(t *testing.T) {
	t.Parallel()
	period, _ := makeFull2026ReplayFixture()
	// Strip TopSong from TopAlbum, InsightKinds from TopArtists, HighestMilestones,
	// ListeningStreaks, TopGenres, and pass nil abridged months.
	period.TopAlbums.Items[0].TopSong = nil
	for i := range period.TopArtists.Items {
		period.TopArtists.Items[i].InsightKinds = nil
		period.TopArtists.Items[i].InsightHistory = nil
	}
	period.HighestMilestones = nil
	period.ListeningStreaks = nil
	period.TopGenres = nil

	slides := buildReplayHighlightSlides(period, nil)
	byKind := map[replayHighlightSlideKind]replayHighlightSlide{}
	for _, sl := range slides {
		byKind[sl.Kind] = sl
	}

	if _, has := byKind[slideTopListener]; has {
		t.Error("expected slideTopListener to be skipped when InsightKinds is absent")
	}
	if _, has := byKind[slideMilestones]; has {
		t.Error("expected slideMilestones to be skipped when HighestMilestones is absent")
	}
	if _, has := byKind[slideMonthlyArtists]; has {
		t.Error("expected slideMonthlyArtists to be skipped when both abridged and TopArtistByMonth are absent")
	}
	if _, has := byKind[slideStreakGenres]; has {
		t.Error("expected slideStreakGenres to be skipped when both ListeningStreaks and TopGenres are absent")
	}
	alb, ok := byKind[slideTopAlbum]
	if !ok {
		t.Fatal("expected slideTopAlbum to remain present")
	}
	if alb.LoopSongName != "" {
		t.Errorf("top album LoopSongName = %q, want empty when TopSong is nil", alb.LoopSongName)
	}

	// Verify TopArtistByMonth fallback produces monthly artists slide when abridged is nil.
	period.TopArtistByMonth = &client.ReplayView{
		Name: "top-artist-by-month",
		Items: []client.ReplayEntry{
			{Rank: 1, Months: []int{3}, ListenTimeInMinutes: 2100, Item: client.ReplayMediaRef{ID: "a1", Name: "LiSA"}},
		},
	}
	withFallback := buildReplayHighlightSlides(period, nil)
	foundMonthly := false
	for _, sl := range withFallback {
		if sl.Kind == slideMonthlyArtists && len(sl.MonthlyArtists) == 1 && sl.MonthlyArtists[0].Month == 3 {
			foundMonthly = true
		}
	}
	if !foundMonthly {
		t.Error("expected slideMonthlyArtists fallback from TopArtistByMonth")
	}
}

func TestReplayHighlightSlidePreviewDeduplication(t *testing.T) {
	t.Parallel()
	period, abridged := makeFull2026ReplayFixture()
	slides := buildReplayHighlightSlides(period, abridged)

	seenURL := map[string]replayHighlightSlideKind{}
	for _, sl := range slides {
		if sl.Kind == slideCover || sl.Kind == slideOutro {
			if !sl.Silent || sl.PreviewURL != "" || sl.PreviewTrackID != "" {
				t.Errorf("%s must be silent, got silent=%v url=%q id=%q", sl.Kind, sl.Silent, sl.PreviewURL, sl.PreviewTrackID)
			}
			continue
		}
		if sl.PreviewURL == "" {
			t.Errorf("musical slide %s got empty PreviewURL", sl.Kind)
			continue
		}
		if prevKind, dup := seenURL[sl.PreviewURL]; dup {
			t.Errorf("duplicate preview URL %q assigned to both %s and %s", sl.PreviewURL, prevKind, sl.Kind)
		}
		seenURL[sl.PreviewURL] = sl.Kind
	}

	// Verify IPe priority: Top Song keeps #1 Song, Top Album gets its loop TopSong,
	// Top Artist gets its own TrackPreview rather than stealing #1 Song.
	for _, sl := range slides {
		switch sl.Kind {
		case slideTopSong:
			if sl.PreviewURL != "https://example.invalid/preview/song1.m4a" {
				t.Errorf("top-song preview = %q, want song1", sl.PreviewURL)
			}
		case slideTopArtist:
			if sl.PreviewURL != "https://example.invalid/preview/song-lisa-2.m4a" {
				t.Errorf("top-artist preview = %q, want song-lisa-2", sl.PreviewURL)
			}
		case slideTopAlbum:
			if sl.PreviewURL != "https://example.invalid/preview/alb-loop.m4a" {
				t.Errorf("top-album preview = %q, want alb-loop", sl.PreviewURL)
			}
		}
	}
}

func TestReplayHighlightDiscreteWheelCooldown(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(mode.Settings{})
	a.Art = nil // deterministic layout/keyboard test with zero background cover I/O
	period, abridged := makeFull2026ReplayFixture()
	a.Store.Replay.Periods = map[string]store.ReplayPeriodState{
		"year-2026": {PeriodID: "year-2026", Loaded: true, Data: period},
	}
	a.Store.Replay.Abridged = map[int]store.ReplayAbridgedState{
		2026: {Year: 2026, Loaded: true, Data: abridged},
	}
	a.replay.periodID = "year-2026"
	a.replay.highlightsOpen = true
	a.replay.highlightsSlide = 0

	t0 := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)

	// 1. Initial scroll down advances strictly by +1.
	if !a.handleReplayHighlightsScroll(ui.ScrollEvent{DY: 40}, t0) {
		t.Fatal("expected scroll event to be consumed while Reel is open")
	}
	if a.replay.highlightsSlide != 1 {
		t.Fatalf("after first wheel down: slide = %d, want 1", a.replay.highlightsSlide)
	}

	// 2. Inertial events within 150ms are absorbed without skipping slides.
	a.handleReplayHighlightsScroll(ui.ScrollEvent{DY: 40}, t0.Add(40*time.Millisecond))
	a.handleReplayHighlightsScroll(ui.ScrollEvent{DY: 80}, t0.Add(149*time.Millisecond))
	if a.replay.highlightsSlide != 1 {
		t.Fatalf("rapid wheel events within 150ms skipped slides: got %d, want 1", a.replay.highlightsSlide)
	}

	// 3. After >= 150ms cooldown, next scroll advances cleanly by +1.
	a.handleReplayHighlightsScroll(ui.ScrollEvent{DY: 40}, t0.Add(150*time.Millisecond))
	if a.replay.highlightsSlide != 2 {
		t.Fatalf("after 150ms cooldown: slide = %d, want 2", a.replay.highlightsSlide)
	}

	// 4. Trackpad momentum tail inside 2x cooldown is ignored.
	a.handleReplayHighlightsScroll(ui.ScrollEvent{DY: 25, Momentum: true}, t0.Add(320*time.Millisecond))
	if a.replay.highlightsSlide != 2 {
		t.Fatalf("momentum tail within 2x cooldown advanced slide to %d, want 2", a.replay.highlightsSlide)
	}

	// 5. Upward scroll after cooldown steps back strictly by -1.
	a.handleReplayHighlightsScroll(ui.ScrollEvent{DY: -40}, t0.Add(500*time.Millisecond))
	if a.replay.highlightsSlide != 1 {
		t.Fatalf("wheel up after cooldown: slide = %d, want 1", a.replay.highlightsSlide)
	}

	// 6. Predominantly horizontal trackpad swipe or tiny vertical jitter must NOT flip slides.
	a.handleReplayHighlightsScroll(ui.ScrollEvent{DX: 28, DY: 5, Precise: true}, t0.Add(800*time.Millisecond))
	a.handleReplayHighlightsScroll(ui.ScrollEvent{DX: 0, DY: 1.2, Precise: true}, t0.Add(1100*time.Millisecond))
	if a.replay.highlightsSlide != 1 {
		t.Fatalf("horizontal swipe or sub-2px jitter flipped slide to %d, want 1", a.replay.highlightsSlide)
	}

	// 7. Predominantly vertical trackpad swipe with small horizontal jitter steps cleanly.
	a.handleReplayHighlightsScroll(ui.ScrollEvent{DX: 4, DY: 24, Precise: true}, t0.Add(1400*time.Millisecond))
	if a.replay.highlightsSlide != 2 {
		t.Fatalf("vertical trackpad swipe with minor dx jitter: slide = %d, want 2", a.replay.highlightsSlide)
	}
}

// Note: not t.Parallel() because this test temporarily hooks package-level
// ReplayUnlockAudio and replayPreviewDeckFactory.
func TestReplayHighlightAudioGestureAndMainPlayerHandoff(t *testing.T) {
	ui.TakeTurn(t)
	prevUnlock := ReplayUnlockAudio
	prevFactory := replayPreviewDeckFactory
	t.Cleanup(func() {
		ReplayUnlockAudio = prevUnlock
		replayPreviewDeckFactory = prevFactory
	})

	unlockCalls := 0
	ReplayUnlockAudio = func() error {
		unlockCalls++
		return nil
	}
	var lastOnExclusive func()
	replayPreviewDeckFactory = func(opts listening.PreviewDeckOptions) *listening.PreviewDeck {
		lastOnExclusive = opts.OnExclusive
		opts.Transport = replayNoopHTTPTransport()
		return listening.NewPreviewDeck(opts)
	}

	a, _ := newTestApp(mode.Settings{})
	period, abridged := makeFull2026ReplayFixture()
	a.Store.Replay.Periods = map[string]store.ReplayPeriodState{
		"year-2026": {PeriodID: "year-2026", Loaded: true, Data: period},
	}
	a.Store.Replay.Abridged = map[int]store.ReplayAbridgedState{
		2026: {Year: 2026, Loaded: true, Data: abridged},
	}

	var sent []string
	p := NewPlayback()
	p.Available.Set(true)
	p.Send = func(action string, _ float64) {
		sent = append(sent, action)
		switch action {
		case "pause":
			p.PlayingSignal.Set(false)
		case "resume":
			p.PlayingSignal.Set(true)
		}
	}
	p.PlayingSignal.Set(true)
	a.Player = p

	// --- Case 1: Deep-link (viaClick=false) starts muted and NEVER pauses main player ---
	a.openReplayHighlights("year-2026", false)
	if unlockCalls != 0 {
		t.Fatalf("deep-link called ReplayUnlockAudio %d times, want 0", unlockCalls)
	}
	if !a.replay.highlightsMuted || a.replay.preview == nil || !a.replay.preview.Muted() {
		t.Fatalf("deep-link must start muted: stateMuted=%v deck=%v", a.replay.highlightsMuted, a.replay.preview)
	}
	if a.replay.wasMainPlaying || !p.PlayingSignal.Peek() || len(sent) != 0 {
		t.Fatalf("deep-link must not pause main player: wasMainPlaying=%v playing=%v sent=%v", a.replay.wasMainPlaying, p.PlayingSignal.Peek(), sent)
	}

	// Clicking Unmute inside deep-linked Reel unlocks audio & pauses main player cleanly.
	a.toggleReplayHighlightsMute()
	if unlockCalls != 1 {
		t.Fatalf("unmute click called ReplayUnlockAudio %d times, want 1", unlockCalls)
	}
	if a.replay.highlightsMuted || a.replay.preview.Muted() {
		t.Fatal("expected PreviewDeck to be unmuted after toggle")
	}
	if !a.replay.wasMainPlaying || p.PlayingSignal.Peek() || len(sent) != 1 || sent[0] != "pause" {
		t.Fatalf("unmute click must pause main player via Playback.Pause(): wasMainPlaying=%v playing=%v sent=%v", a.replay.wasMainPlaying, p.PlayingSignal.Peek(), sent)
	}

	// Window blur pauses preview deck; visibility return clears background pause.
	a.setReplayWindowHidden(true)
	if !a.replay.preview.BackgroundPaused() {
		t.Fatal("expected PreviewDeck.BackgroundPaused() == true when window hidden")
	}
	a.setReplayWindowHidden(false)
	if a.replay.preview.BackgroundPaused() {
		t.Fatal("expected PreviewDeck.BackgroundPaused() == false when window visible")
	}

	// Advance to slide 3, close with resumeMain=true -> main player resumes and slide 3 is saved.
	a.replay.highlightsSlide = 3
	a.closeReplayHighlights(true)
	if !p.PlayingSignal.Peek() || len(sent) != 2 || sent[1] != "resume" {
		t.Fatalf("closeReplayHighlights(true) must resume main player: playing=%v sent=%v", p.PlayingSignal.Peek(), sent)
	}
	if a.replay.preview != nil {
		t.Fatal("expected preview deck to be closed and cleared on close")
	}
	if got := a.replay.highlightsResume["year-2026"]; got != 3 {
		t.Fatalf("saved resume slide = %d, want 3", got)
	}

	// --- Case 2: Direct click (viaClick=true) unlocks audio, pauses main player, restores slide 3 ---
	sent = nil
	a.openReplayHighlights("year-2026", true)
	if unlockCalls != 2 {
		t.Fatalf("direct click called ReplayUnlockAudio %d times, want 2", unlockCalls)
	}
	if a.replay.highlightsSlide != 3 {
		t.Fatalf("direct click resumed slide = %d, want 3", a.replay.highlightsSlide)
	}
	if a.replay.highlightsMuted || a.replay.preview.Muted() {
		t.Fatal("direct click should start unmuted when user did not mute")
	}
	if !a.replay.wasMainPlaying || p.PlayingSignal.Peek() || len(sent) != 1 || sent[0] != "pause" {
		t.Fatalf("direct click must pause main player: wasMainPlaying=%v playing=%v sent=%v", a.replay.wasMainPlaying, p.PlayingSignal.Peek(), sent)
	}

	// Exclusive-output callback sets highlightsExcl and mutes cleanly.
	if lastOnExclusive == nil {
		t.Fatal("expected OnExclusive callback to be wired")
	}
	lastOnExclusive()
	if !a.replay.highlightsExcl || !a.replay.highlightsMuted {
		t.Fatalf("OnExclusive must set highlightsExcl=true and highlightsMuted=true: excl=%v muted=%v", a.replay.highlightsExcl, a.replay.highlightsMuted)
	}

	// External main-player resume silences preview and clears wasMainPlaying.
	a.replay.highlightsMuted = false
	a.replay.wasMainPlaying = true
	a.silenceReplayPreviewForMainPlayer()
	if !a.replay.highlightsMuted || a.replay.wasMainPlaying || !a.replay.preview.Muted() {
		t.Fatal("external main player resume must silence preview and clear wasMainPlaying")
	}

	// Closing on final slide with resumeMain=false marks watched & does NOT resume main player.
	slides := buildReplayHighlightSlides(period, abridged)
	a.replay.highlightsSlide = len(slides) - 1
	a.replay.wasMainPlaying = true
	sent = nil
	a.closeReplayHighlights(false)
	if len(sent) != 0 {
		t.Fatalf("closeReplayHighlights(false) must not resume main player, sent=%v", sent)
	}
	if !a.replay.highlightsWatched["year-2026"] {
		t.Fatal("closing on final slide must mark highlightsWatched[periodID]=true")
	}
	if _, hasResume := a.replay.highlightsResume["year-2026"]; hasResume {
		t.Fatal("closing on final slide must clear highlightsResume[periodID]")
	}

	// Re-opening a completed period resets cleanly to slide 0.
	a.openReplayHighlights("year-2026", true)
	if a.replay.highlightsSlide != 0 {
		t.Fatalf("re-opening completed period started at slide %d, want 0", a.replay.highlightsSlide)
	}
	a.closeReplayHighlights(false)
}

func TestReplayHighlightOverlayRenderAndKeyboardNav(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(mode.Settings{})
	a.Art = nil // deterministic layout/keyboard test with zero background cover I/O
	period, abridged := makeFull2026ReplayFixture()
	a.Store.Replay.Periods = map[string]store.ReplayPeriodState{
		"year-2026": {PeriodID: "year-2026", Loaded: true, Data: period},
	}
	a.Store.Replay.Abridged = map[int]store.ReplayAbridgedState{
		2026: {Year: 2026, Loaded: true, Data: abridged},
	}
	// Pre-seed sampled color so rendering doesn't hit network artwork decode.
	a.replay.sampledColors = map[string][3]uint8{
		"https://example.invalid/art/lisa/{w}x{h}.jpg":  {0x8A, 0x22, 0x56},
		"https://example.invalid/art/song1/{w}x{h}.jpg": {0x1E, 0x4E, 0x8C},
		"https://example.invalid/art/alb1/{w}x{h}.jpg":  {0x2B, 0x5B, 0x44},
	}
	a.replay.highlightsOpen = true
	a.replay.periodID = "year-2026"
	a.replay.section = "highlights"
	a.replay.highlightsMuted = true
	a.replay.highlightsSlide = 0

	tt := stillTester(func() {
		a.attachCtx(ui.Current())
		a.replayHighlightsOverlay()
	}, 1280, 800)
	defer tt.Close()

	// Slide 0: Cover must show year + Top Trio preview and hide outer Share button.
	if !tt.HasText("2026") {
		t.Fatalf("cover slide missing year numeral 2026 in %q", tt.Texts())
	}
	if !tt.HasText("LiSA · crossing field · HALO - EP") {
		t.Errorf("cover slide missing Top Trio preview in %q", tt.Texts())
	}
	if slices.Contains(tt.Texts(), locales.ReplayShare()) {
		t.Errorf("cover slide must hide outer Share button, found %q in %q", locales.ReplayShare(), tt.Texts())
	}

	// Step through every slide via Down arrow and verify key slide landmarks.
	wantPerSlide := []string{
		"126,483",                     // 1: Intro
		"LiSA",                        // 2: Top Artist
		"2026",                        // 3: Monthly Top Artists
		"2026 Top 500 · 2025 Top 100", // 4: Top Listener
		"crossing field",              // 5: Top Song
		"On loop: ミッドナイト・リフレクション", // 6: Top Album
		"100,000 min",             // 7: Milestones
		"2026-05-15 – 2026-12-26", // 8: Longest Streak & Top Genres
		"Replay 2026",             // 9: Outro CTA
	}
	for i, want := range wantPerSlide {
		tt.Key(0, ui.KeyDown)
		tt.Advance(20 * time.Millisecond)
		if a.replay.highlightsSlide != i+1 {
			t.Fatalf("after ArrowDown #%d: slide = %d, want %d", i+1, a.replay.highlightsSlide, i+1)
		}
		if !tt.HasText(want) {
			t.Errorf("slide %d missing expected text %q in %q", i+1, want, tt.Texts())
		}
		if i+1 == len(wantPerSlide) {
			// Outro must hide the redundant floating outer Share button (it has in-card Export Share Card).
			if slices.Contains(tt.Texts(), locales.ReplayShare()) {
				t.Errorf("outro slide must hide duplicate outer Share button, found %q in %q", locales.ReplayShare(), tt.Texts())
			}
		} else if !slices.Contains(tt.Texts(), locales.ReplayShare()) {
			t.Errorf("slide %d missing outer Share button %q in %q", i+1, locales.ReplayShare(), tt.Texts())
		}
	}

	// Verify localized zh-Hans album loop copy & formatted raw numeric milestones.
	period.HighestMilestones = []client.ReplayMilestone{
		{ID: "year-2026-listen-time-minutes-100000", Kind: "listen-time", Value: "100000", DateReached: "2026-10-29", ListenTimeInMinutes: 100063},
		{ID: "year-2026-songs-1000", Kind: "song", Value: "1000", DateReached: "2026-08-03", ListenTimeInMinutes: 69891},
		{ID: "year-2026-artists-500", Kind: "artist", Value: "500", DateReached: "2026-11-22", ListenTimeInMinutes: 108769},
	}
	tt.SetLocale("zh-Hans")
	a.bumpReplayUI()
	tt.Advance(20 * time.Millisecond)

	// Step back to slide 7 (Milestones) and verify formatted commas + localized units + progress/cumulative minutes.
	tt.Key(0, ui.KeyUp) // 8
	tt.Key(0, ui.KeyUp) // 7
	tt.Advance(20 * time.Millisecond)
	for _, wantMS := range []string{"100,000 分钟", "1,000 首歌曲", "500 位艺人", "13 / 20", "65%", "100,063 分钟"} {
		if !tt.HasText(wantMS) {
			t.Errorf("milestones slide (zh-Hans) missing %q in %q", wantMS, tt.Texts())
		}
	}

	// Step back to slide 6 (Top Album) and verify localized "单曲循环：" copy (never hardcoded English).
	tt.Key(0, ui.KeyUp) // 6
	tt.Advance(20 * time.Millisecond)
	if !tt.HasText("单曲循环：ミッドナイト・リフレクション") {
		t.Errorf("top album slide (zh-Hans) missing localized loop copy in %q", tt.Texts())
	}
	if tt.HasText("On loop:") {
		t.Errorf("top album slide (zh-Hans) leaked hardcoded English 'On loop:' in %q", tt.Texts())
	}

	// Verify exclusive-output notice appears cleanly on musical slides.
	tt.SetLocale("en")
	tt.Key(0, ui.KeyDown) // 7
	tt.Key(0, ui.KeyDown) // 8 (musical)
	a.replay.highlightsExcl = true
	a.bumpReplayUI()
	tt.Advance(20 * time.Millisecond)
	if !tt.HasText(locales.ReplayPreviewExclusiveNotice()) {
		t.Errorf("expected exclusive audio notice %q in %q", locales.ReplayPreviewExclusiveNotice(), tt.Texts())
	}

	// Escape closes Highlight Reel overlay cleanly.
	tt.Key(0, ui.KeyEscape)
	tt.Advance(20 * time.Millisecond)
	if a.replay.highlightsOpen {
		t.Fatal("expected Escape to close Highlight Reel overlay")
	}
}

func TestReplayHighlightNeutralSampledColorFallsBackToVibrantPalette(t *testing.T) {
	t.Parallel()
	a, _ := newTestApp(mode.Settings{})
	const artURL = "https://example.invalid/art/gray-studio/{w}x{h}.jpg"
	a.replay.sampledColors = map[string][3]uint8{
		artURL: {0x52, 0x54, 0x55}, // neutral gray studio portrait border
	}
	fallback := [3]uint8{0xFF, 0x3B, 0x3B}
	slide := replayHighlightSlide{
		Kind:           slideTopArtist,
		FixedColor:     false,
		FallbackRGB:    fallback,
		PrimaryArtwork: artURL,
	}
	r, g, b := a.resolveReplaySlideRGB("year-2026", nil, slide)
	if [3]uint8{r, g, b} != fallback {
		t.Fatalf("neutral gray sampled color returned (%d,%d,%d), want vibrant fallback %v", r, g, b, fallback)
	}
}

func TestReplayHighlightNarrowViewportRendersAllSlides(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(mode.Settings{})
	a.Art = nil
	period, abridged := makeFull2026ReplayFixture()
	a.Store.Replay.Periods = map[string]store.ReplayPeriodState{
		"year-2026": {PeriodID: "year-2026", Loaded: true, Data: period},
	}
	a.Store.Replay.Abridged = map[int]store.ReplayAbridgedState{
		2026: {Year: 2026, Loaded: true, Data: abridged},
	}
	a.replay.highlightsOpen = true
	a.replay.periodID = "year-2026"
	a.replay.section = "highlights"
	a.replay.highlightsMuted = true
	a.replay.highlightsSlide = 0

	tt := stillTester(func() {
		a.attachCtx(ui.Current())
		a.replayHighlightsOverlay()
	}, 640, 760)
	defer tt.Close()

	if !tt.HasText("2026") {
		t.Fatalf("narrow cover slide missing 2026 in %q", tt.Texts())
	}
	for step := 1; step <= 9; step++ {
		tt.Key(0, ui.KeyDown)
		tt.Advance(20 * time.Millisecond)
		if a.replay.highlightsSlide != step {
			t.Fatalf("narrow viewport step %d: got slide %d", step, a.replay.highlightsSlide)
		}
	}
	if !tt.HasText("Replay 2026") || slices.Contains(tt.Texts(), locales.ReplayShare()) {
		t.Fatalf("narrow outro slide unexpected chrome texts: %q", tt.Texts())
	}
}

func TestReplayHighlightEdgeSampledColorFromCache(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	// Build a 40x40 PNG with a rich deep-crimson outer 10% border and white center.
	img := image.NewNRGBA(image.Rect(0, 0, 40, 40))
	for y := 0; y < 40; y++ {
		for x := 0; x < 40; x++ {
			if x < 4 || x >= 36 || y < 4 || y >= 36 {
				img.SetNRGBA(x, y, color.NRGBA{R: 150, G: 24, B: 68, A: 255})
			} else {
				img.SetNRGBA(x, y, color.NRGBA{R: 240, G: 240, B: 240, A: 255})
			}
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png encode: %v", err)
	}
	pngBytes := buf.Bytes()

	fetchCount := 0
	artPosted := make(chan func(), 16)
	rt := replayTestRoundTripper(func(r *http.Request) (*http.Response, error) {
		fetchCount++
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"image/png"}},
			Body:       io.NopCloser(bytes.NewReader(pngBytes)),
			Request:    r,
		}, nil
	})

	a, _ := newTestApp(mode.Settings{})
	a.Art = artwork.NewWith(func(fn func()) { artPosted <- fn }, rt)

	const artURL = "https://example.invalid/art/crimson/{w}x{h}.jpg"
	sig, rel := a.Art.Hold(artURL, 128)
	defer rel()
	deadline := time.After(3 * time.Second)
	for sig.Peek() == nil {
		select {
		case fn := <-artPosted:
			fn()
		case <-deadline:
			t.Fatal("timed out waiting for artwork cache load")
		}
	}
	if fetchCount != 1 {
		t.Fatalf("artwork fetchCount = %d, want 1", fetchCount)
	}

	// Sample color synchronously without a mounted window ctx (uses a.Art.PeekBytes -> 0 extra fetches).
	inFlight := map[string]bool{}
	a.trySampleReplayArtworkColor(artURL, inFlight)
	rgb, ok := a.replay.sampledColors[artURL]
	if !ok {
		t.Fatal("expected sampledColors entry populated from a.Art.PeekBytes")
	}
	if fetchCount != 1 {
		t.Fatalf("trySampleReplayArtworkColor triggered extra network fetch: fetchCount = %d, want 1", fetchCount)
	}
	if rgb[0] <= rgb[1] || rgb[0] <= rgb[2] {
		t.Errorf("expected crimson-dominant edge-sampled RGB, got %v", rgb)
	}
}

func TestReplayHighlightGenreBarsTruthfulShares(t *testing.T) {
	t.Parallel()
	genres := []client.ReplayEntry{
		{Rank: 1, GenreName: "Anime", ListenTimeInMinutes: 42600},
		{Rank: 2, GenreName: "J-Pop", ListenTimeInMinutes: 42000},
		{Rank: 3, GenreName: "Rock", ListenTimeInMinutes: 7000},
		{Rank: 4, GenreName: "Electronic", ListenTimeInMinutes: 6900},
		{Rank: 5, GenreName: "Soundtrack", ListenTimeInMinutes: 1500},
	}

	bars := replayHighlightGenreBars(genres, 5)
	if len(bars) != 5 {
		t.Fatalf("len(bars) = %d, want 5", len(bars))
	}

	assertClose := func(name string, got, want float32) {
		t.Helper()
		diff := got - want
		if diff < 0 {
			diff = -diff
		}
		if diff > 0.002 {
			t.Errorf("%s = %.4f, want %.4f", name, got, want)
		}
	}

	// #1 genre at 42.6% must have Ratio ~0.426 (NEVER normalized to 1.0!).
	assertClose("bars[0].Share", bars[0].Share, 42.6)
	assertClose("bars[0].Ratio", bars[0].Ratio, 0.426)
	if bars[0].Ratio >= 0.9 {
		t.Fatalf("bars[0].Ratio = %.3f, must not normalize #1 genre to 100%%", bars[0].Ratio)
	}
	assertClose("bars[1].Ratio", bars[1].Ratio, 0.420)
	assertClose("bars[2].Ratio", bars[2].Ratio, 0.070)
	assertClose("bars[3].Ratio", bars[3].Ratio, 0.069)
	// Tiny 1.5% genre gets a 2% minimum visible sliver (Ratio == 0.02).
	assertClose("bars[4].Share", bars[4].Share, 1.5)
	assertClose("bars[4].Ratio", bars[4].Ratio, 0.020)

	// Top-3 subset preserves truthful shares summing to 91.6% (< 100%, leaving 8.4% trailing track).
	top3 := replayHighlightGenreBars(genres, 3)
	sum3 := top3[0].Share + top3[1].Share + top3[2].Share
	assertClose("top3 share sum", sum3, 91.6)
}

func TestReplayHighlightDualLayerSlideTransition(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	// Minimal valid 8x8 PNG served instantaneously by an in-memory RoundTripper
	// so overlay-scope pre-holding populates a.Art before any slide flip.
	img := image.NewNRGBA(image.Rect(0, 0, 8, 8))
	for y := 0; y < 8; y++ {
		for x := 0; x < 8; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: 210, G: 80, B: 60, A: 255})
		}
	}
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, img); err != nil {
		t.Fatalf("png encode: %v", err)
	}
	pngBytes := pngBuf.Bytes()

	artPosted := make(chan func(), 128)
	rt := replayTestRoundTripper(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"image/png"}},
			Body:       io.NopCloser(bytes.NewReader(pngBytes)),
			Request:    r,
		}, nil
	})

	a, _ := newTestApp(mode.Settings{})
	a.Art = artwork.NewWith(func(fn func()) { artPosted <- fn }, rt)
	period, abridged := makeFull2026ReplayFixture()
	a.Store.Replay.Periods = map[string]store.ReplayPeriodState{
		"year-2026": {PeriodID: "year-2026", Loaded: true, Data: period},
	}
	a.Store.Replay.Abridged = map[int]store.ReplayAbridgedState{
		2026: {Year: 2026, Loaded: true, Data: abridged},
	}
	a.replay.sampledColors = map[string][3]uint8{
		"https://example.invalid/art/lisa/{w}x{h}.jpg":  {0x8A, 0x22, 0x56},
		"https://example.invalid/art/song1/{w}x{h}.jpg": {0x1E, 0x4E, 0x8C},
		"https://example.invalid/art/alb1/{w}x{h}.jpg":  {0x2B, 0x5B, 0x44},
	}
	a.replay.highlightsOpen = true
	a.replay.periodID = "year-2026"
	a.replay.section = "highlights"
	a.replay.highlightsMuted = true
	a.replay.highlightsSlide = 0
	a.replay.slideFrom = 0

	// Use NewTester (ReduceMotion=false) so slideAnim runs across frames.
	tt := ui.NewTester(func() {
		a.attachCtx(ui.Current())
		a.replayHighlightsOverlay()
	}, 1280, 800)
	defer tt.Close()

	// Drain artwork callbacks until Slide 3's 720px full-bleed cover is already
	// resident in a.Art while still viewing Slide 0 (proving overlay-scope pre-hold).
	const slide3Art = "https://example.invalid/art/lisa/{w}x{h}.jpg"
	deadline := time.After(3 * time.Second)
	for a.Art.Peek(slide3Art, 720) == nil {
		select {
		case fn := <-artPosted:
			fn()
		case <-deadline:
			t.Fatal("timed out waiting for overlay-scope pre-hold to decode Slide 3 full-bleed artwork")
		}
	}

	// Transition Slide 0 (Cover) -> Slide 1 (Intro): verify smooth outer controls fade-in.
	tt.Key(0, ui.KeyDown)
	tt.Advance(60 * time.Millisecond)
	if !a.replaySlideTransitionActive() {
		t.Fatal("expected dual-layer transition active at 60ms after Cover -> Intro")
	}
	isInner := func(sl replayHighlightSlide) bool { return sl.Kind != slideCover && sl.Kind != slideOutro }
	mountedMid, opMid := a.replayControlPresence(isInner)
	if !mountedMid || opMid <= 0 || opMid >= 1 {
		t.Fatalf("Cover -> Intro mid-transition bottom controls = (mounted=%v, op=%.3f), want mounted=true and 0 < op < 1", mountedMid, opMid)
	}
	// Wait for Cover -> Intro to settle cleanly.
	tt.Advance(320 * time.Millisecond)
	if a.replaySlideTransitionActive() {
		t.Fatal("expected Cover -> Intro transition settled after 380ms")
	}

	// Transition Slide 1 (Intro: "126,483") -> Slide 2 (Top Artist: "10,406 min out of 312 artists").
	tt.Key(0, ui.KeyDown)
	tt.Advance(60 * time.Millisecond)
	if a.replay.slideFrom != 1 || a.replay.highlightsSlide != 2 {
		t.Fatalf("slide transition state = from:%d to:%d, want from:1 to:2", a.replay.slideFrom, a.replay.highlightsSlide)
	}
	if !a.replaySlideTransitionActive() {
		t.Fatal("expected dual-layer transition active at 60ms after Intro -> Top Artist")
	}
	// While slideAnim < 1, BOTH outgoing (Intro: "126,483") and incoming (Top Artist: "10,406") must be mounted.
	if !tt.HasText("126,483") {
		t.Errorf("mid-transition missing outgoing Intro slide text '126,483' in %q", tt.Texts())
	}
	if !tt.HasText("10,406") {
		t.Errorf("mid-transition missing incoming Top Artist slide text '10,406' in %q", tt.Texts())
	}

	// Once slideAnim reaches 1, outgoing layer must unmount cleanly while incoming stays mounted.
	tt.Advance(320 * time.Millisecond)
	if a.replaySlideTransitionActive() {
		t.Fatal("expected outgoing layer unmounted once slideAnim == 1")
	}
	if tt.HasText("126,483") {
		t.Errorf("settled Top Artist slide still mounted outgoing Intro text '126,483' in %q", tt.Texts())
	}
	if !tt.HasText("10,406") {
		t.Errorf("settled Top Artist slide missing active text '10,406' in %q", tt.Texts())
	}

	// Jump to Slide 8 (Streak & Genres) then step to Slide 9 (Outro) and verify smooth Share fade-out + unmount.
	slides := buildReplayHighlightSlides(period, abridged)
	a.goToReplayHighlightSlide(slides, period, 8)
	tt.Advance(350 * time.Millisecond)
	tt.Key(0, ui.KeyDown)
	tt.Advance(60 * time.Millisecond)
	mountedOut, opOut := a.replayControlPresence(isInner)
	if !mountedOut || opOut <= 0 || opOut >= 1 {
		t.Fatalf("Streak -> Outro mid-transition bottom controls = (mounted=%v, op=%.3f), want mounted=true and 0 < op < 1", mountedOut, opOut)
	}
	tt.Advance(320 * time.Millisecond)
	mountedDone, opDone := a.replayControlPresence(isInner)
	if mountedDone || opDone != 0 {
		t.Fatalf("Outro settled bottom controls = (mounted=%v, op=%.3f), want mounted=false and op=0", mountedDone, opDone)
	}
	if slices.Contains(tt.Texts(), locales.ReplayShare()) {
		t.Errorf("Outro settled must unmount outer Share pill, found in %q", tt.Texts())
	}
}

func TestReplayHighlightPrismBackdrop(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	stops := replayPaletteStops("year-2026", 2026, true)
	samples := []struct {
		name string
		col  s.Color
		deep s.Color
	}{
		{
			name: "cover",
			col:  s.RGB(replayCoverFallbackRGB[0], replayCoverFallbackRGB[1], replayCoverFallbackRGB[2]),
			deep: replayHeroColors(replayCoverFallbackRGB[0], replayCoverFallbackRGB[1], replayCoverFallbackRGB[2]).Text4,
		},
		{
			name: "milestones",
			col:  s.RGB(replayMilestoneRGB[0], replayMilestoneRGB[1], replayMilestoneRGB[2]),
			deep: s.RGB(replayMilestoneDeepRGB[0], replayMilestoneDeepRGB[1], replayMilestoneDeepRGB[2]),
		},
		{
			name: "sampled-crimson",
			col:  s.RGB(0x8A, 0x22, 0x56),
			deep: replayHeroColors(0x8A, 0x22, 0x56).Text4,
		},
	}
	for _, tc := range samples {
		outer := replayPrismColors(tc.col, tc.deep, stops, true)
		inner := replayPrismColors(tc.col, tc.deep, stops, false)
		seenOuter := make(map[s.Color]struct{}, 5)
		seenInner := make(map[s.Color]struct{}, 5)
		for i := range 5 {
			if outer[i].A == 0 {
				t.Errorf("%s outer[%d] has zero alpha: %v", tc.name, i, outer[i])
			}
			if inner[i].A == 0 {
				t.Errorf("%s inner[%d] has zero alpha: %v", tc.name, i, inner[i])
			}
			if inner[i].A >= outer[i].A {
				t.Errorf("%s inner[%d] alpha %d not softer than outer %d", tc.name, i, inner[i].A, outer[i].A)
			}
			if inner[i].A > 62 { // <= 0.24 * 255
				t.Errorf("%s inner[%d] alpha %d exceeds 0.24 contrast cap", tc.name, i, inner[i].A)
			}
			seenOuter[outer[i]] = struct{}{}
			seenInner[inner[i]] = struct{}{}
		}
		if len(seenOuter) != 5 {
			t.Errorf("%s outer produced %d distinct colors, want 5: %v", tc.name, len(seenOuter), outer)
		}
		if len(seenInner) != 5 {
			t.Errorf("%s inner produced %d distinct colors, want 5: %v", tc.name, len(seenInner), inner)
		}
	}

	for _, flat := range []bool{true, false} {
		t.Run(fmt.Sprintf("flat=%v", flat), func(t *testing.T) {
			a, _ := newTestApp(mode.Settings{})
			a.Art = nil
			a.FlatBackdrop = flat
			period, abridged := makeFull2026ReplayFixture()
			a.Store.Replay.Periods = map[string]store.ReplayPeriodState{
				"year-2026": {PeriodID: "year-2026", Loaded: true, Data: period},
			}
			a.Store.Replay.Abridged = map[int]store.ReplayAbridgedState{
				2026: {Year: 2026, Loaded: true, Data: abridged},
			}
			a.replay.highlightsOpen = true
			a.replay.periodID = "year-2026"
			a.replay.section = "highlights"
			a.replay.highlightsMuted = true
			a.replay.highlightsSlide = 0

			tt := ui.NewTester(func() {
				a.attachCtx(ui.Current())
				a.replayHighlightsOverlay()
			}, 1280, 800)
			defer tt.Close()

			tt.Frame()
			if !tt.HasText("2026") {
				t.Fatalf("flat=%v cover slide missing 2026 in %q", flat, tt.Texts())
			}
			if flat {
				if td, ok := tt.NextTimer(); ok {
					t.Fatalf("flat=true Highlight Reel scheduled prism animation timer (%v)", td)
				}
			} else {
				if _, ok := tt.NextTimer(); !ok {
					t.Fatal("flat=false Highlight Reel did not schedule 30 fps prism aurora timer")
				}
			}

			// Step slides and ensure backdrop color transitions & rendering stay healthy.
			tt.Key(0, ui.KeyDown)
			tt.Advance(80 * time.Millisecond)
			if a.replay.highlightsSlide != 1 || !tt.HasText("126,483") {
				t.Fatalf("flat=%v failed stepping to Intro slide: idx=%d texts=%q", flat, a.replay.highlightsSlide, tt.Texts())
			}
			tt.Key(0, ui.KeyEscape)
			tt.Advance(20 * time.Millisecond)
			if a.replay.highlightsOpen {
				t.Fatalf("flat=%v Escape did not close Highlight Reel", flat)
			}
		})
	}
}

package ui

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"amdl/apps/desktop/internal/listening"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
)

// replayHighlightSlideKind identifies each native Highlight Reel slide.
type replayHighlightSlideKind string

const (
	slideCover          replayHighlightSlideKind = "cover"
	slideIntro          replayHighlightSlideKind = "intro"
	slideTopArtist      replayHighlightSlideKind = "top-artist"
	slideMonthlyArtists replayHighlightSlideKind = "monthly-artists"
	slideTopListener    replayHighlightSlideKind = "top-listener"
	slideTopSong        replayHighlightSlideKind = "top-song"
	slideTopAlbum       replayHighlightSlideKind = "top-album"
	slideMilestones     replayHighlightSlideKind = "milestones"
	slideStreakGenres   replayHighlightSlideKind = "streak-genres"
	slideOutro          replayHighlightSlideKind = "outro"
)

type replayMonthlyArtistItem struct {
	Month      int
	ArtistID   string
	ArtistName string
	ArtworkURL string
}

func (m replayMonthlyArtistItem) sameArtist(n replayMonthlyArtistItem) bool {
	return m.Month == n.Month || m.ArtistID != "" && m.ArtistID == n.ArtistID
}

type replayRankRow struct {
	Title      string
	Detail     string
	ArtworkURL string
}

type replayGenreBar struct {
	Name    string
	Minutes int
	Ratio   float32
	Share   float32 // 0..100 percentage of total genre listening minutes
}

type replayMilestoneBreakdown struct {
	Category string // "minutes" | "songs" | "artists" | "albums"
	Achieved int
	Total    int
}

// replayHighlightSlide holds the normalized view model for one native
// Highlight Reel slide, decoupled from MyGo rendering for deterministic testing.
type replayHighlightSlide struct {
	Key            string
	Kind           replayHighlightSlideKind
	Silent         bool
	FixedColor     bool
	FallbackRGB    [3]uint8
	DeepRGB        [3]uint8
	PrimaryArtwork string
	MotionVideoURL string
	ShareAssetKind string

	// Preview audio assignment populated by AssignSlidePreviews.
	PreviewCandidates []listening.PreviewCandidate
	PreviewURL        string
	PreviewTrackID    string
	Track             *client.ReplayMediaRef

	// Slide-specific structured fields.
	YearLabel string

	CoverArtworks []string

	OutroArtworks []string
	TotalMinutes  int
	DailyMinutes  int
	UniqueCount   int

	PrimaryName    string
	SecondaryName  string
	ArtworkURL     string
	TopArtistBadge string

	MoodTag            string
	PlayCount          int
	Minutes            int
	FirstYear          int
	PeakMonth          int
	LoopSongName       string
	ListenerTier       string
	ListenerNum        string
	ListenerHist       string
	ListenerCount      int
	OtherListeners     []replayRankRow
	RunnerUp           string
	MinuteLead         int
	MonthlyArtists     []replayMonthlyArtistItem
	Milestones         []client.ReplayMilestone
	AchievedCount      int
	MilestoneTotal     int
	MilestoneBreakdown []replayMilestoneBreakdown
	Streak             *client.ReplayStreak
	GenreBars          []replayGenreBar

	Playlist *client.ReplayPlaylistRef
}

// buildReplayHighlightSlides builds the ordered native Highlight Reel
// slide sequence from period and optional abridged monthly breakdown, omitting
// any slide whose underlying data is absent and assigning deduplicated preview
// URLs via listening.AssignSlidePreviews in Apple's IPe priority order.
func buildReplayHighlightSlides(period *client.ReplayPeriod, abridged *client.ReplayMonthsAbridged) []replayHighlightSlide {
	if period == nil {
		return nil
	}
	year := period.Year
	if year <= 0 {
		year = parseReplayPeriodYear(period.ID)
	}
	yearLabel := strconv.Itoa(year)
	if year <= 0 {
		yearLabel = cmp.Or(strings.TrimSpace(period.Name), locales.ReplayAllTime())
	}

	topSongs := viewItems(period.TopSongs)
	topArtists := viewItems(period.TopArtists)
	topAlbums := viewItems(period.TopAlbums)
	topGenres := viewItems(period.TopGenres)
	longestStreak := pickLongestStreak(period.ListeningStreaks)
	genreBars := replayHighlightGenreBars(topGenres, 5)
	allSongCandidates := replayCandidatesFromEntries(topSongs)
	songRefByID := make(map[string]*client.ReplayMediaRef, len(topSongs))
	for i := range topSongs {
		ref := topSongs[i].Item
		if ref.ID != "" {
			cp := ref
			songRefByID[ref.ID] = &cp
		}
	}

	stop0 := replayStopRGB(period.ID, year, 0)
	stop1 := replayStopRGB(period.ID, year, 1)
	stop2 := replayStopRGB(period.ID, year, 2)

	var slides []replayHighlightSlide

	// 1. Cover Slide (always present, silent, rich warm year palette).
	coverArts := collectCoverCollage(topAlbums, topSongs, topArtists, 3)
	coverPrimary := ""
	if len(coverArts) > 0 {
		coverPrimary = coverArts[0]
	}
	slides = append(slides, replayHighlightSlide{
		Key:            "cover",
		Kind:           slideCover,
		Silent:         true,
		FixedColor:     true,
		FallbackRGB:    replayCoverFallbackRGB,
		DeepRGB:        stop2,
		PrimaryArtwork: coverPrimary,
		YearLabel:      yearLabel,

		CoverArtworks: coverArts,

		TotalMinutes: period.ListenTimeInMinutes,

		AchievedCount:  period.AchievedMilestoneCount,
		ShareAssetKind: "yearly-summary",
	})

	// 2. Intro Summary (when total listening minutes > 0, rich warm year palette).
	if period.ListenTimeInMinutes > 0 {
		daily := period.DailyAverageListenTimeInMinutes
		var topArtistArt string
		if len(topArtists) > 0 {

			topArtistArt = replayMediaArtwork(topArtists[0].Item)

		}
		moodTag := ""
		if len(period.EditorialTags) > 0 {
			moodTag = replayHighlightFormatTag(period.EditorialTags[0].Tag)
		}
		introArt := topArtistArt
		if introArt == "" && len(topSongs) > 0 {
			introArt = replayMediaArtwork(topSongs[0].Item)
		}
		slides = append(slides, replayHighlightSlide{
			Key:               "intro",
			Kind:              slideIntro,
			FixedColor:        true,
			FallbackRGB:       stop1,
			DeepRGB:           stop2,
			PrimaryArtwork:    introArt,
			ShareAssetKind:    "yearly-summary",
			PreviewCandidates: allSongCandidates,
			YearLabel:         yearLabel,
			TotalMinutes:      period.ListenTimeInMinutes,
			DailyMinutes:      daily,

			ArtworkURL: topArtistArt,

			MoodTag: moodTag,
		})
	}

	// 3. Top Artist (when TopArtists has at least 1 entry).
	if len(topArtists) > 0 {
		top := topArtists[0]
		runner, lead := "", 0
		if len(topArtists) > 1 {
			other := topArtists[1]
			if top.Rank == 1 && other.Rank == 2 && other.ListenTimeInMinutes > 0 && top.ListenTimeInMinutes > other.ListenTimeInMinutes && top.Item.ID != "" && other.Item.ID != "" && top.Item.ID != other.Item.ID && strings.TrimSpace(other.Item.Name) != "" {
				runner, lead = strings.TrimSpace(other.Item.Name), top.ListenTimeInMinutes-other.ListenTimeInMinutes
			}
		}
		firstYear := 0
		if top.FirstListenYear > 0 && (year <= 0 || top.FirstListenYear < year) {
			firstYear = top.FirstListenYear
		}
		topBadge := ""
		for _, kind := range top.InsightKinds {
			if b, _, tier := replayHighlightTierLabel(kind); tier > 0 {
				topBadge = b
				break
			}
		}
		artistArt := replayMediaArtwork(top.Item)
		artistCands := replayArtistCandidates(top, topSongs)
		slides = append(slides, replayHighlightSlide{
			Key:               "top-artist",
			Kind:              slideTopArtist,
			FallbackRGB:       stop2,
			DeepRGB:           stop1,
			PrimaryArtwork:    artistArt,
			MotionVideoURL:    strings.TrimSpace(top.Item.SquareVideoURL),
			ShareAssetKind:    "yearly-summary",
			PreviewCandidates: artistCands,
			YearLabel:         yearLabel,
			PrimaryName:       strings.TrimSpace(top.Item.Name),
			ArtworkURL:        artistArt,
			TopArtistBadge:    topBadge,
			Minutes:           top.ListenTimeInMinutes,
			UniqueCount:       period.UniqueArtistCount,
			FirstYear:         firstYear,
			RunnerUp:          runner, MinuteLead: lead,
		})
	}

	// 4. Monthly Top Artists (from abridged months or TopArtistByMonth fallback, warm year palette).
	if abridged != nil && year > 0 && abridged.Year > 0 && year != abridged.Year {
		abridged = nil
	}
	monthly := buildMonthlyArtistItems(abridged, period.TopArtistByMonth)
	if len(monthly) > 0 {
		monthArt := ""
		var monthNames []string
		for _, m := range monthly {
			if monthArt == "" && m.ArtworkURL != "" {
				monthArt = m.ArtworkURL
			}
			if m.ArtistName != "" {
				monthNames = append(monthNames, m.ArtistName)
			}
		}
		slides = append(slides, replayHighlightSlide{
			Key:               "monthly-artists",
			Kind:              slideMonthlyArtists,
			FixedColor:        true,
			FallbackRGB:       stop0,
			DeepRGB:           stop2,
			PrimaryArtwork:    monthArt,
			ShareAssetKind:    "yearly-summary",
			PreviewCandidates: replayCandidatesMatchingArtists(monthNames, topSongs),
			YearLabel:         yearLabel,
			MonthlyArtists:    monthly,
		})
	}

	// 5. Top 100 / 500 / 1000 Listener (only when any top artist has InsightKinds).
	if listener, badge, num, others, ok := pickTopListenerEntries(topArtists); ok {
		lArt := replayMediaArtwork(listener.Item)
		occ := 0
		for _, h := range listener.InsightHistory {
			if h.OccurrenceCount > occ {
				occ = h.OccurrenceCount
			}
		}
		slides = append(slides, replayHighlightSlide{
			Key:               "top-listener",
			Kind:              slideTopListener,
			FallbackRGB:       stop0,
			DeepRGB:           stop1,
			PrimaryArtwork:    lArt,
			MotionVideoURL:    strings.TrimSpace(listener.Item.SquareVideoURL),
			ShareAssetKind:    "yearly-summary",
			PreviewCandidates: replayArtistCandidates(listener, topSongs),
			YearLabel:         yearLabel,
			PrimaryName:       strings.TrimSpace(listener.Item.Name),
			ArtworkURL:        lArt,
			Minutes:           listener.ListenTimeInMinutes,
			ListenerTier:      badge,
			ListenerNum:       num,
			ListenerHist:      replayHighlightFormatHistory(listener.InsightHistory, year),
			ListenerCount:     occ,
			OtherListeners:    others,
		})
	}

	// 6. Top Song (when TopSongs has at least 1 entry).
	if len(topSongs) > 0 {
		top := topSongs[0]
		songArt := replayMediaArtwork(top.Item)
		songRef := top.Item
		slides = append(slides, replayHighlightSlide{
			Key:               "top-song",
			Kind:              slideTopSong,
			FallbackRGB:       stop1,
			DeepRGB:           stop2,
			PrimaryArtwork:    songArt,
			MotionVideoURL:    strings.TrimSpace(top.Item.SquareVideoURL),
			ShareAssetKind:    "yearly-summary",
			PreviewCandidates: allSongCandidates,
			Track:             &songRef,
			YearLabel:         yearLabel,
			PrimaryName:       strings.TrimSpace(top.Item.Name),
			SecondaryName:     strings.TrimSpace(top.Item.ArtistName),
			ArtworkURL:        songArt,
			PlayCount:         top.PlayCount,
			UniqueCount:       period.UniqueSongCount,
			PeakMonth:         top.PeakMonth,
		})
	}

	// 7. Top Album (when TopAlbums has at least 1 entry).
	if len(topAlbums) > 0 {
		top := topAlbums[0]
		albumArt := replayMediaArtwork(top.Item)
		loopName := ""
		var albumTrack *client.ReplayMediaRef
		if top.TopSong != nil {
			loopName = strings.TrimSpace(top.TopSong.Name)
			cp := *top.TopSong
			albumTrack = &cp
		}
		slides = append(slides, replayHighlightSlide{
			Key:               "top-album",
			Kind:              slideTopAlbum,
			FallbackRGB:       stop2,
			DeepRGB:           stop0,
			PrimaryArtwork:    albumArt,
			MotionVideoURL:    strings.TrimSpace(top.Item.SquareVideoURL),
			ShareAssetKind:    "yearly-summary",
			PreviewCandidates: replayAlbumCandidates(top, topSongs),
			Track:             albumTrack,
			YearLabel:         yearLabel,
			PrimaryName:       strings.TrimSpace(top.Item.Name),
			SecondaryName:     strings.TrimSpace(top.Item.ArtistName),
			ArtworkURL:        albumArt,
			Minutes:           top.ListenTimeInMinutes,
			UniqueCount:       period.UniqueAlbumCount,
			LoopSongName:      loopName,
		})
	}

	// 8. Highest Milestones (fixed #0A99F8 azure backdrop, only when HighestMilestones present).
	if len(period.HighestMilestones) > 0 {
		achieved := period.AchievedMilestoneCount
		if achieved <= 0 {
			achieved = len(period.HighestMilestones)
		}
		ms := slices.Clone(period.HighestMilestones)
		if len(ms) > 3 {
			ms = ms[:3]
		}
		msTotal, msBreakdown := buildMilestoneSummary(period.Milestones, achieved)
		slides = append(slides, replayHighlightSlide{
			Key:                "milestones",
			Kind:               slideMilestones,
			FixedColor:         true,
			FallbackRGB:        replayMilestoneRGB,
			DeepRGB:            replayMilestoneDeepRGB,
			ShareAssetKind:     "milestone",
			PreviewCandidates:  allSongCandidates,
			YearLabel:          yearLabel,
			Milestones:         ms,
			AchievedCount:      achieved,
			MilestoneTotal:     msTotal,
			MilestoneBreakdown: msBreakdown,
		})
	}

	// 9. Longest Streak & Top Genres (when either streaks or genres are present).
	if longestStreak != nil || len(genreBars) > 0 {
		streakArt := ""
		if len(topAlbums) > 0 {
			streakArt = replayMediaArtwork(topAlbums[0].Item)
		} else if len(topSongs) > 0 {
			streakArt = replayMediaArtwork(topSongs[0].Item)
		}
		slides = append(slides, replayHighlightSlide{
			Key:               "streak-genres",
			Kind:              slideStreakGenres,
			FixedColor:        true,
			FallbackRGB:       stop1,
			DeepRGB:           stop2,
			PrimaryArtwork:    streakArt,
			ShareAssetKind:    "yearly-summary",
			PreviewCandidates: allSongCandidates,
			YearLabel:         yearLabel,
			Streak:            longestStreak,
			GenreBars:         genreBars,
		})
	}

	// 10. Outro Summary (always present, silent, #FF9B24 warm amber backdrop).
	outroArts := collectOutroMosaic(topArtists, topSongs, topAlbums, period.Playlist, 4)
	slides = append(slides, replayHighlightSlide{
		Key:            "outro",
		Kind:           slideOutro,
		Silent:         true,
		FixedColor:     true,
		FallbackRGB:    replayOutroFallbackRGB,
		DeepRGB:        stop2,
		CoverArtworks:  coverArts,
		OutroArtworks:  outroArts,
		ShareAssetKind: "yearly-summary",
		YearLabel:      yearLabel,
		TotalMinutes:   period.ListenTimeInMinutes,

		Playlist: period.Playlist,
	})

	assignReplayHighlightPreviews(slides, songRefByID)
	return slides
}

// assignReplayHighlightPreviews runs Apple Replay's greedy deduplicator
// (listening.AssignSlidePreviews) in IPe priority order so Top Song always
// wins its #1 track, followed by Top Artist, Top Album, Top Listener, Monthly,
// Intro, Milestones, and Streak/Genres, while Cover and Outro remain silent.
func assignReplayHighlightPreviews(slides []replayHighlightSlide, songRefByID map[string]*client.ReplayMediaRef) {
	priority := func(k replayHighlightSlideKind) int {
		switch k {
		case slideTopSong:
			return 0
		case slideTopArtist:
			return 1
		case slideTopAlbum:
			return 2
		case slideTopListener:
			return 3
		case slideMonthlyArtists:
			return 4
		case slideIntro:
			return 5
		case slideMilestones:
			return 6
		case slideStreakGenres:
			return 7
		default:
			return 8
		}
	}

	order := make([]int, len(slides))
	for i := range slides {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int {
		return cmp.Compare(priority(slides[a].Kind), priority(slides[b].Kind))
	})

	reqs := make([]listening.SlidePreviewRequest, len(order))
	for i, slideIdx := range order {
		sl := &slides[slideIdx]
		if sl.Silent {
			reqs[i] = listening.SlidePreviewRequest{SlideKey: sl.Key}
		} else {
			reqs[i] = listening.SlidePreviewRequest{
				SlideKey:   sl.Key,
				Candidates: sl.PreviewCandidates,
			}
		}
	}

	assigned := listening.AssignSlidePreviews(reqs)
	for i, slideIdx := range order {
		sl := &slides[slideIdx]
		if sl.Silent {
			sl.PreviewURL = ""
			sl.PreviewTrackID = ""
			continue
		}
		sl.PreviewURL = assigned[i].URL
		sl.PreviewTrackID = assigned[i].TrackID
		if sl.Track == nil && assigned[i].TrackID != "" {
			if ref, ok := songRefByID[assigned[i].TrackID]; ok {
				sl.Track = ref
			}
		}
	}
}

func viewItems(v *client.ReplayView) []client.ReplayEntry {
	if v == nil {
		return nil
	}
	return v.Items
}

func replayMediaArtwork(ref client.ReplayMediaRef) string {
	return cmp.Or(strings.TrimSpace(ref.ArtworkURL), strings.TrimSpace(ref.FallbackArtworkURL), strings.TrimSpace(ref.VideoPreviewURL))
}

func collectCoverCollage(albums, songs, artists []client.ReplayEntry, limit int) []string {
	seen := make(map[string]struct{}, limit)
	out := make([]string, 0, limit)
	addOne := func(u string) {
		if len(out) >= limit || u == "" {
			return
		}
		if _, dup := seen[u]; dup {
			return
		}
		seen[u] = struct{}{}
		out = append(out, u)
	}
	addList := func(entries []client.ReplayEntry) {
		for _, e := range entries {
			if len(out) >= limit {
				return
			}
			addOne(replayMediaArtwork(e.Item))
		}
	}
	// Prefer Top Album #1 (hero center), Top Song #1, and Top Artist #1 first.
	if len(albums) > 0 {
		addOne(replayMediaArtwork(albums[0].Item))
	}
	if len(songs) > 0 {
		addOne(replayMediaArtwork(songs[0].Item))
	}
	if len(artists) > 0 {
		addOne(replayMediaArtwork(artists[0].Item))
	}
	addList(albums)
	addList(songs)
	addList(artists)
	return out
}

func collectOutroMosaic(artists, songs, albums []client.ReplayEntry, pl *client.ReplayPlaylistRef, limit int) []string {
	seen := make(map[string]struct{}, limit)
	out := make([]string, 0, limit)
	addOne := func(u string) {
		u = strings.TrimSpace(u)
		if len(out) >= limit || u == "" {
			return
		}
		if _, dup := seen[u]; dup {
			return
		}
		seen[u] = struct{}{}
		out = append(out, u)
	}
	if len(artists) > 0 {
		addOne(replayMediaArtwork(artists[0].Item))
	}
	if len(songs) > 0 {
		addOne(replayMediaArtwork(songs[0].Item))
	}
	if len(albums) > 0 {
		addOne(replayMediaArtwork(albums[0].Item))
	}
	if pl != nil {
		addOne(pl.ArtworkURL)
	}
	for _, list := range [][]client.ReplayEntry{albums, songs, artists} {
		for _, e := range list {
			addOne(replayMediaArtwork(e.Item))
		}
	}
	return out
}

func replayCandidatesFromEntries(entries []client.ReplayEntry) []listening.PreviewCandidate {
	out := make([]listening.PreviewCandidate, 0, len(entries))
	for _, e := range entries {
		if u := strings.TrimSpace(e.Item.PreviewURL); u != "" {
			out = append(out, listening.PreviewCandidate{TrackID: e.Item.ID, URL: u})
		}
	}
	return out
}

func replayArtistCandidates(artist client.ReplayEntry, topSongs []client.ReplayEntry) []listening.PreviewCandidate {
	var out []listening.PreviewCandidate
	for _, p := range artist.TrackPreviews {
		if u := strings.TrimSpace(p.PreviewURL); u != "" {
			out = append(out, listening.PreviewCandidate{TrackID: p.ID, URL: u})
		}
	}
	if artist.TopSong != nil {
		if u := strings.TrimSpace(artist.TopSong.PreviewURL); u != "" {
			out = append(out, listening.PreviewCandidate{TrackID: artist.TopSong.ID, URL: u})
		}
	}
	name := strings.ToLower(strings.TrimSpace(artist.Item.Name))
	if name != "" {
		for _, s := range topSongs {
			u := strings.TrimSpace(s.Item.PreviewURL)
			if u == "" {
				continue
			}
			if strings.EqualFold(strings.TrimSpace(s.Item.ArtistName), name) ||
				strings.Contains(strings.ToLower(s.Item.ArtistName), name) {
				out = append(out, listening.PreviewCandidate{TrackID: s.Item.ID, URL: u})
			}
		}
	}
	return append(out, replayCandidatesFromEntries(topSongs)...)
}

func replayAlbumCandidates(album client.ReplayEntry, topSongs []client.ReplayEntry) []listening.PreviewCandidate {
	var out []listening.PreviewCandidate
	if album.TopSong != nil {
		if u := strings.TrimSpace(album.TopSong.PreviewURL); u != "" {
			out = append(out, listening.PreviewCandidate{TrackID: album.TopSong.ID, URL: u})
		}
	}
	for _, p := range album.TrackPreviews {
		if u := strings.TrimSpace(p.PreviewURL); u != "" {
			out = append(out, listening.PreviewCandidate{TrackID: p.ID, URL: u})
		}
	}
	albumName := strings.TrimSpace(album.Item.Name)
	artistName := strings.TrimSpace(album.Item.ArtistName)
	for _, s := range topSongs {
		u := strings.TrimSpace(s.Item.PreviewURL)
		if u == "" {
			continue
		}
		if (albumName != "" && strings.EqualFold(strings.TrimSpace(s.Item.AlbumName), albumName)) ||
			(artistName != "" && strings.EqualFold(strings.TrimSpace(s.Item.ArtistName), artistName)) {
			out = append(out, listening.PreviewCandidate{TrackID: s.Item.ID, URL: u})
		}
	}
	return append(out, replayCandidatesFromEntries(topSongs)...)
}

func replayCandidatesMatchingArtists(names []string, topSongs []client.ReplayEntry) []listening.PreviewCandidate {
	var out []listening.PreviewCandidate
	for _, raw := range names {
		target := strings.ToLower(strings.TrimSpace(raw))
		if target == "" {
			continue
		}
		for _, s := range topSongs {
			u := strings.TrimSpace(s.Item.PreviewURL)
			if u == "" {
				continue
			}
			if strings.EqualFold(strings.TrimSpace(s.Item.ArtistName), target) {
				out = append(out, listening.PreviewCandidate{TrackID: s.Item.ID, URL: u})
			}
		}
	}
	return append(out, replayCandidatesFromEntries(topSongs)...)
}

// The abridged listen time belongs to the entire month, and the annual
// entry's time to the entire year. Neither is a monthly artist total.
func buildMonthlyArtistItems(abridged *client.ReplayMonthsAbridged, fallback *client.ReplayView) []replayMonthlyArtistItem {
	var calendar [12]replayMonthlyArtistItem
	put := func(month int, artist client.ReplayMediaRef) {
		if month < 1 || month > 12 || strings.TrimSpace(artist.Name) == "" || calendar[month-1].Month != 0 {
			return
		}
		calendar[month-1] = replayMonthlyArtistItem{Month: month, ArtistID: strings.TrimSpace(artist.ID), ArtistName: strings.TrimSpace(artist.Name), ArtworkURL: replayMediaArtwork(artist)}
	}
	if abridged != nil {
		for _, m := range abridged.Months {
			if (abridged.Year > 0 && m.Year > 0 && m.Year != abridged.Year) || len(m.TopArtists) == 0 {
				continue
			}
			put(m.Month, m.TopArtists[0])
		}
	}
	// The annual view groups wins by artist, not in calendar order. A peak
	// within one artist's history says nothing about their monthly rank.
	for _, e := range viewItems(fallback) {
		for _, m := range e.Months {
			put(m, e.Item)
		}
	}
	var items []replayMonthlyArtistItem
	for _, m := range calendar {
		if m.Month > 0 {
			items = append(items, m)
		}
	}
	return items
}

func pickTopListenerEntries(artists []client.ReplayEntry) (client.ReplayEntry, string, string, []replayRankRow, bool) {
	type matched struct {
		idx   int
		tier  int
		badge string
		num   string
	}
	var all []matched
	for i, e := range artists {
		bestTier := math.MaxInt
		var bestBadge, bestNum string
		for _, kind := range e.InsightKinds {
			badge, num, tier := replayHighlightTierLabel(kind)
			if tier <= 0 {
				continue
			}
			if tier < bestTier {
				bestTier = tier
				bestBadge = badge
				bestNum = num
			}
		}
		if bestTier < math.MaxInt {
			all = append(all, matched{idx: i, tier: bestTier, badge: bestBadge, num: bestNum})
		}
	}
	if len(all) == 0 {
		return client.ReplayEntry{}, "", "", nil, false
	}
	slices.SortStableFunc(all, func(a, b matched) int {
		return cmp.Compare(a.tier, b.tier)
	})
	primary := all[0]
	var others []replayRankRow
	for _, m := range all[1:] {
		if len(others) >= 4 {
			break
		}
		e := artists[m.idx]
		others = append(others, replayRankRow{

			Title:      strings.TrimSpace(e.Item.Name),
			Detail:     m.badge,
			ArtworkURL: replayMediaArtwork(e.Item),
		})
	}
	return artists[primary.idx], primary.badge, primary.num, others, true
}

func replayHighlightTierLabel(kind string) (badge, num string, tier int) {
	norm := strings.ToLower(strings.TrimSpace(kind))
	switch {
	case strings.Contains(norm, "1000"):
		return locales.ReplayBadgeTop1000(), "1000", 1000
	case strings.Contains(norm, "500"):
		return locales.ReplayBadgeTop500(), "500", 500
	case strings.Contains(norm, "100"):
		return locales.ReplayBadgeTop100(), "100", 100
	default:
		return "", "", 0
	}
}

// The current badge is the title. Show only the strongest confirmed
// tier for each earlier year, with the most recent year first.
func replayHighlightFormatHistory(history []client.ReplayInsightHistory, year int) string {
	type badge struct {
		tier  int
		label string
	}
	tiers := map[int]badge{}
	var years []int
	for _, entry := range history {
		label, _, tier := replayHighlightTierLabel(entry.Kind)
		if tier == 0 {
			continue
		}
		for _, y := range entry.AchievedYears {
			if y <= 0 || year > 0 && y >= year {
				continue
			}
			if prev, exists := tiers[y]; !exists {
				years = append(years, y)
			} else if prev.tier <= tier {
				continue
			}
			tiers[y] = badge{tier, label}
		}
	}
	slices.Sort(years)
	var parts []string
	for i := len(years) - 1; i >= 0; i-- {
		y := years[i]
		parts = append(parts, fmt.Sprintf("%d · %s", y, tiers[y].label))
	}
	return strings.Join(parts, "   ")

}

func pickLongestStreak(streaks []client.ReplayStreak) *client.ReplayStreak {
	bestIdx := -1
	for i, st := range streaks {
		if st.LengthInDays <= 0 {
			continue
		}
		if bestIdx < 0 || st.LengthInDays > streaks[bestIdx].LengthInDays {
			bestIdx = i
		}
	}
	if bestIdx < 0 {
		return nil
	}
	cp := streaks[bestIdx]
	return &cp
}

func replayHighlightGenreBars(genres []client.ReplayEntry, limit int) []replayGenreBar {
	if len(genres) == 0 {
		return nil
	}
	totalMin := 0
	for _, g := range genres {
		if g.ListenTimeInMinutes > 0 {
			totalMin += g.ListenTimeInMinutes
		}
	}
	n := min(len(genres), limit)
	out := make([]replayGenreBar, 0, n)
	for i := 0; i < n; i++ {
		name := replayGenreDisplayName(genres[i])
		if name == "" {
			continue
		}
		share := float32(0)
		ratio := float32(0)
		if totalMin > 0 && genres[i].ListenTimeInMinutes > 0 {
			share = float32(genres[i].ListenTimeInMinutes) * 100 / float32(totalMin)
			ratio = max(.02, share/100) // minimum visible width for a known, positive value
		}
		out = append(out, replayGenreBar{
			Name:    name,
			Minutes: genres[i].ListenTimeInMinutes,
			Ratio:   ratio,
			Share:   share,
		})
	}
	return out
}

func classifyReplayMilestoneCategory(m client.ReplayMilestone) string {
	hint := strings.ToLower(strings.TrimSpace(m.Kind) + " " + strings.TrimSpace(m.ID) + " " + strings.TrimSpace(m.Href))
	switch {
	case strings.Contains(hint, "minute") || strings.Contains(hint, "listen-time") || strings.Contains(hint, "time") || strings.Contains(hint, "ms-min"):
		return "minutes"
	case strings.Contains(hint, "song") || strings.Contains(hint, "track"):
		return "songs"
	case strings.Contains(hint, "artist"):
		return "artists"
	case strings.Contains(hint, "album"):
		return "albums"
	default:
		return ""
	}
}

func isReplayMilestoneAchieved(m client.ReplayMilestone) bool {
	return !strings.Contains(strings.ToLower(m.Status), "progress") && strings.TrimSpace(m.DateReached) != ""
}

func buildMilestoneSummary(view *client.ReplayView, achieved int) (int, []replayMilestoneBreakdown) {
	if view == nil || len(view.Milestones) == 0 {
		return 0, nil
	}
	total := max(len(view.Milestones), view.Count)
	if total < achieved {
		total = achieved
	}
	order := [...]string{"minutes", "songs", "artists", "albums"}
	counts := make(map[string]*replayMilestoneBreakdown, len(order))
	for _, cat := range order {
		counts[cat] = &replayMilestoneBreakdown{Category: cat}
	}
	for _, m := range view.Milestones {
		cat := classifyReplayMilestoneCategory(m)
		if cat == "" {
			continue
		}
		b := counts[cat]
		b.Total++
		if isReplayMilestoneAchieved(m) {
			b.Achieved++
		}
	}
	var breakdown []replayMilestoneBreakdown
	for _, cat := range order {
		if b := counts[cat]; b.Total > 0 {
			breakdown = append(breakdown, *b)
		}
	}
	return total, breakdown
}

func replayGenreDisplayName(e client.ReplayEntry) string {
	return cmp.Or(strings.TrimSpace(e.GenreName), strings.TrimSpace(e.Item.Name), strings.TrimSpace(e.ParentName))
}

func replayStopRGB(periodID string, year, stopIdx int) [3]uint8 {
	stops := replayPaletteStops(periodID, year, true)
	c := stops[stopIdx%len(stops)]
	return [3]uint8{c.R, c.G, c.B}
}

func replayFormatLocalizedCount(raw string, n int) string {
	plain := strconv.Itoa(n)
	comma := formatCommaInt(n)
	if plain == comma {
		return raw
	}
	return strings.Replace(raw, plain, comma, 1)
}

func replayFormatMinutes(n int) string {
	return replayFormatLocalizedCount(locales.ReplayCountMinutes(n), n)
}

func replayFormatPlays(n int) string {
	return replayFormatLocalizedCount(locales.ReplayCountPlays(n), n)
}

func replayFormatSongs(n int) string {
	return replayFormatLocalizedCount(locales.CountSongs(n), n)
}

func replayFormatArtists(n int) string {
	return replayFormatLocalizedCount(locales.CountArtists(n), n)
}

func replayFormatAlbums(n int) string {
	return replayFormatLocalizedCount(locales.CountAlbums(n), n)
}

func replayHasNonNumericText(text string) bool {
	for _, r := range text {
		if !unicode.IsDigit(r) && r != ',' && r != '.' && !unicode.IsSpace(r) && r != '+' && r != '-' {
			return true
		}
	}
	return false
}

// replayHighlightMilestoneTitle formats a Replay milestone title with commas
// and localized units (e.g. "100,000 分钟", "1,000 首歌曲", "500 位艺人") when
// Apple's payload supplies a raw numeric value without a pre-formatted name.
func replayHighlightMilestoneTitle(m client.ReplayMilestone) string {
	name := strings.TrimSpace(m.Name)
	if name != "" && replayHasNonNumericText(name) {
		return name
	}
	raw := cmp.Or(strings.TrimSpace(m.Value), name)
	cleaned := strings.ReplaceAll(strings.TrimSpace(raw), ",", "")
	n, err := strconv.Atoi(cleaned)
	if (err != nil || n <= 0) && m.ListenTimeInMinutes > 0 {
		n = m.ListenTimeInMinutes
	}
	if n <= 0 {
		return cmp.Or(name, strings.TrimSpace(m.Value))
	}
	hint := strings.ToLower(strings.TrimSpace(m.Kind) + " " + strings.TrimSpace(m.ID) + " " + strings.TrimSpace(m.Href))
	switch {
	case strings.Contains(hint, "minute") || strings.Contains(hint, "listen-time") || strings.Contains(hint, "time") || strings.Contains(hint, "ms-min"):
		return replayFormatMinutes(n)
	case strings.Contains(hint, "song") || strings.Contains(hint, "track"):
		return replayFormatSongs(n)
	case strings.Contains(hint, "artist"):
		return replayFormatArtists(n)
	case strings.Contains(hint, "album"):
		return replayFormatAlbums(n)
	default:
		return formatCommaInt(n)
	}
}

func replayHighlightMonthName(month int, short bool) string {
	if month < 1 || month > 12 {
		return ""
	}
	if locales.IsCJK(locales.Current()) {
		return strconv.Itoa(month) + "月"
	}
	if short {
		names := [...]string{"Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"}
		return names[month-1]
	}
	names := [...]string{"January", "February", "March", "April", "May", "June", "July", "August", "September", "October", "November", "December"}
	return names[month-1]
}

func replayHighlightFormatTag(tag string) string {
	t := strings.TrimSpace(tag)
	if t == "" {
		return ""
	}
	parts := strings.FieldsFunc(t, func(r rune) bool { return r == '-' || r == '_' || r == ' ' })
	for i, p := range parts {
		if len(p) > 0 {
			parts[i] = strings.ToUpper(p[:1]) + strings.ToLower(p[1:])
		}
	}
	return strings.Join(parts, " ")
}

// The store replaces immutable responses on refresh. Reuse the formatted
// chapter model while their identity and the presentation locale are stable.
type replayDeckCache struct {
	period *client.ReplayPeriod
	months *client.ReplayMonthsAbridged
	locale string
	slides []replayHighlightSlide
}

func (a *App) replayDeck(pid string) (*client.ReplayPeriod, []replayHighlightSlide) {
	p, months := a.replayPeriodData(pid)
	cache := &a.replay.deck
	loc := locales.Current()
	if cache.period != p || cache.months != months || cache.locale != loc {
		*cache = replayDeckCache{p, months, loc, buildReplayHighlightSlides(p, months)}
	}
	return p, cache.slides
}

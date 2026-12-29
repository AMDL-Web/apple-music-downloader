package ui

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/SyngUp/amcore-hiro-go/player"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	_ "golang.org/x/image/webp"

	"amdl/apps/desktop/internal/artwork"
	"amdl/apps/desktop/internal/listening"
	"amdl/apps/desktop/internal/store"
	playerui "amdl/apps/desktop/internal/ui/player"
	uitheme "amdl/apps/desktop/internal/ui/theme"
	"amdl/apps/desktop/internal/ui/uikit"
	"amdl/apps/desktop/internal/widgets"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
)

const (
	replayWheelCooldown   = 150 * time.Millisecond
	replaySlideAnimDur    = 300 * time.Millisecond
	replayColorAnimDur    = 300 * time.Millisecond
	replayStoryCardRadius = float32(28)
	replayWideBreakpoint  = float32(920)
	replayStageWideMaxW   = float32(920)
	replayStageWideMaxH   = float32(560)
	replayStageNarrowMaxW = float32(540)
	replayStageNarrowMaxH = float32(660)
	replayBottomBarHeight = float32(40)
	replayStageStackGap   = float32(14)
	replayDotActiveW      = float32(8)
	replayDotActiveH      = float32(22)
	replayDotIdleSize     = float32(6)
)

var (
	replayCoverFallbackRGB = [3]uint8{0xF2, 0x8D, 0x09} // #F28D09
	replayMilestoneRGB     = [3]uint8{0x0A, 0x99, 0xF8} // #0A99F8
	replayMilestoneDeepRGB = [3]uint8{0x07, 0x5E, 0xB8} // #075EB8
	replayOutroFallbackRGB = [3]uint8{0xFF, 0x9B, 0x24} // #FF9B24

	replayWhite    = s.RGB(255, 255, 255)
	replayGoldText = s.Hex("#f5d88b")
	replayDarkInk  = s.Hex("#14151a")
)

// ReplayUnlockAudio, when wired by the host application (such as js/wasm Web
// Audio unlock), is invoked synchronously inside user click gestures before
// starting Highlight Reel preview audio.
var ReplayUnlockAudio func() error

// replayPreviewDeckFactory allows unit tests to inject a deterministic
// PreviewDeck without opening real audio output devices.
var replayPreviewDeckFactory func(opts listening.PreviewDeckOptions) *listening.PreviewDeck

// replayHighlightSlideKind identifies each native 2026 Highlight Reel slide.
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
	ArtistName string
	ArtworkURL string
	Minutes    int
}

type replayRankRow struct {
	Rank       int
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

// replayHighlightSlide holds the normalized view model for one native 2026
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
	YearLabel          string
	PeriodName         string
	CoverArtworks      []string
	CoverTrio          []string
	EditorialTags      []client.ReplayEditorialTag
	OutroArtworks      []string
	TotalMinutes       int
	DailyMinutes       int
	UniqueCount        int
	UniqueSongs        int
	UniqueArtists      int
	UniqueAlbums       int
	StreakDays         int
	PrimaryName        string
	SecondaryName      string
	ArtworkURL         string
	TopArtistBadge     string
	AllTimeArtist      *client.ReplayEntry
	TopGenreNames      []string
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
	MiniList           []replayRankRow
	MonthlyArtists     []replayMonthlyArtistItem
	Milestones         []client.ReplayMilestone
	AchievedCount      int
	MilestoneTotal     int
	MilestoneBreakdown []replayMilestoneBreakdown
	Streak             *client.ReplayStreak
	GenreBars          []replayGenreBar
	OutroArtist        string
	OutroSong          string
	OutroAlbum         string
	OutroGenre         string
	Playlist           *client.ReplayPlaylistRef
}

func (a *App) unlockReplayAudio() {
	if ReplayUnlockAudio != nil {
		_ = ReplayUnlockAudio()
	}
}

func (a *App) newReplayPreviewDeck() *listening.PreviewDeck {
	c := a.sig.ctx
	opts := listening.PreviewDeckOptions{
		OnExclusive: func() {
			apply := func() {
				if !a.replay.highlightsOpen {
					return
				}
				a.replay.highlightsExcl = true
				a.replay.highlightsMuted = true
				a.bumpReplayUI()
			}
			if c != nil {
				c.Post(apply)
			} else {
				apply()
			}
		},
	}
	if replayPreviewDeckFactory != nil {
		return replayPreviewDeckFactory(opts)
	}
	return listening.NewPreviewDeck(opts)
}

func (a *App) replayPeriodData(periodID string) (*client.ReplayPeriod, *client.ReplayMonthsAbridged) {
	if a.Store == nil || periodID == "" {
		return nil, nil
	}
	rs := a.Store.ReplayState()
	period := rs.Period(periodID).Data
	year := parseReplayPeriodYear(periodID)
	if year <= 0 && period != nil {
		year = period.Year
	}
	var abridged *client.ReplayMonthsAbridged
	if year > 0 {
		abridged = rs.AbridgedYear(year).Data
	}
	return period, abridged
}

// openReplayHighlights opens the vertical-snap Highlight Reel overlay for
// periodID. Direct click gestures (viaClick=true) unlock browser audio
// synchronously and auto-pause an active main player session; deep-links and
// browser history navigation (viaClick=false) start muted without disturbing
// the main player.
func (a *App) openReplayHighlights(periodID string, viaClick bool) {
	pid := strings.TrimSpace(periodID)
	if pid == "" {
		pid = strings.TrimSpace(a.replay.periodID)
	}
	if pid == "" {
		return
	}

	// Ensure backing Replay period and abridged monthly breakdown are loading.
	year := parseReplayPeriodYear(pid)
	if a.Store != nil {
		rs := a.Store.ReplayState()
		if st := rs.Period(pid); !st.Loaded && !st.Loading {
			a.Store.LoadReplayPeriod(a.replay.account, pid, false)
		}
		if year > 0 {
			if ab := rs.AbridgedYear(year); !ab.Loaded && !ab.Loading {
				a.Store.LoadReplayAbridged(a.replay.account, year, false)
			}
		}
	}

	// Retire any previous preview deck before re-initializing.
	if a.replay.preview != nil {
		a.replay.preview.Close()
		a.replay.preview = nil
		a.replay.previewSlideURL = ""
	}

	a.replay.periodID = pid
	a.replay.section = "highlights"
	a.replay.highlightsOpen = true
	a.replay.highlightsViaClick = viaClick
	a.replay.highlightsExcl = false
	a.replay.prevSlideAt = time.Time{}

	period, abridged := a.replayPeriodData(pid)
	slides := buildReplayHighlightSlides(period, abridged)

	// Restore saved resume index unless the period was already watched to the end.
	startIdx := 0
	if !a.replay.highlightsWatched[pid] {
		if saved, ok := a.replay.highlightsResume[pid]; ok && saved > 0 {
			startIdx = saved
		}
	}
	if len(slides) > 0 {
		if startIdx >= len(slides)-1 {
			startIdx = 0
		}
		startIdx = max(0, min(startIdx, len(slides)-1))
	} else if startIdx < 0 {
		startIdx = 0
	}
	a.replay.highlightsSlide = startIdx
	a.replay.slideFrom = startIdx
	a.replay.slideDir = 0
	if a.replay.slideAnim != nil {
		a.replay.slideAnim.Jump(1)
	}

	// Audio gesture and main-player coordination.
	if viaClick {
		a.unlockReplayAudio()
		a.replay.wasMainPlaying = false
		if a.Player != nil && a.Player.PlayingSignal != nil && a.Player.PlayingSignal.Peek() {
			a.replay.wasMainPlaying = true
			a.Player.Pause()
		}
	} else {
		// Deep-link / history navigation starts muted and leaves main playback untouched.
		a.replay.highlightsMuted = true
		a.replay.wasMainPlaying = false
	}

	deck := a.newReplayPreviewDeck()
	if a.replay.highlightsMuted {
		deck.SetMuted(true)
	}
	if a.replay.windowHidden {
		deck.SetBackgroundPaused(true)
	}
	a.replay.preview = deck

	// Sync slide color and Stage-1/Stage-2 preview playback immediately if data is ready.
	a.syncReplayHighlightSlideAudio(slides, startIdx, true)
	if len(slides) > 0 && a.replay.slideColor != nil {
		r, g, b := a.resolveReplaySlideRGB(pid, period, slides[startIdx])
		a.replay.slideColor.Jump(s.RGB(r, g, b))
	}
	a.bumpReplayUI()
}

// closeReplayHighlights dismisses the Highlight Reel overlay, persists the
// resume index (or marks the period watched on the final slide), closes the
// preview deck, and optionally resumes the previously paused main player.
func (a *App) closeReplayHighlights(resumeMain bool) {
	pid := strings.TrimSpace(a.replay.periodID)
	wasOpen := a.replay.highlightsOpen

	if wasOpen && pid != "" {
		period, abridged := a.replayPeriodData(pid)
		slides := buildReplayHighlightSlides(period, abridged)
		if a.replay.highlightsResume == nil {
			a.replay.highlightsResume = map[string]int{}
		}
		if a.replay.highlightsWatched == nil {
			a.replay.highlightsWatched = map[string]bool{}
		}
		if len(slides) > 0 && a.replay.highlightsSlide >= len(slides)-1 {
			delete(a.replay.highlightsResume, pid)
			a.replay.highlightsWatched[pid] = true
		} else if a.replay.highlightsSlide > 0 {
			a.replay.highlightsResume[pid] = a.replay.highlightsSlide
			a.replay.highlightsWatched[pid] = false
		} else {
			delete(a.replay.highlightsResume, pid)
		}
	}

	if a.replay.preview != nil {
		a.replay.preview.Close()
		a.replay.preview = nil
	}
	a.replay.previewSlideURL = ""
	a.replay.highlightsExcl = false

	wasMainPlaying := a.replay.wasMainPlaying
	a.replay.wasMainPlaying = false
	if resumeMain && wasMainPlaying && a.Player != nil {
		a.Player.Resume()
	}

	a.replay.highlightsOpen = false
	if a.replay.section == "highlights" {
		a.replay.section = ""
	}
	a.bumpReplayUI()
}

// setReplayWindowHidden pauses Highlight Reel preview playback while the main
// window or browser tab is hidden and resumes cleanly when visible again.
func (a *App) setReplayWindowHidden(hidden bool) {
	a.replay.windowHidden = hidden
	if a.replay.preview != nil {
		a.replay.preview.SetBackgroundPaused(hidden)
	}
}

func (a *App) silenceReplayPreviewForMainPlayer() {
	a.replay.wasMainPlaying = false
	a.replay.highlightsMuted = true
	if a.replay.preview != nil {
		a.replay.preview.SetMuted(true)
		a.replay.preview.StopFade()
	}
	a.replay.previewSlideURL = ""
	a.bumpReplayUI()
}

func (a *App) toggleReplayHighlightsMute() {
	if !a.replay.highlightsOpen {
		return
	}
	if a.replay.highlightsMuted {
		// Explicit user unmute gesture unlocks browser Web Audio and pauses any
		// active main player stream before starting preview playback.
		a.unlockReplayAudio()
		if a.Player != nil && a.Player.PlayingSignal != nil && a.Player.PlayingSignal.Peek() {
			a.replay.wasMainPlaying = true
			a.Player.Pause()
		}
		a.replay.highlightsExcl = false
		a.replay.highlightsMuted = false
		if a.replay.preview == nil {
			a.replay.preview = a.newReplayPreviewDeck()
			if a.replay.windowHidden {
				a.replay.preview.SetBackgroundPaused(true)
			}
		}
		a.replay.preview.SetMuted(false)
		period, abridged := a.replayPeriodData(a.replay.periodID)
		slides := buildReplayHighlightSlides(period, abridged)
		a.syncReplayHighlightSlideAudio(slides, a.replay.highlightsSlide, true)
	} else {
		a.replay.highlightsMuted = true
		if a.replay.preview != nil {
			a.replay.preview.SetMuted(true)
		}
	}
	a.bumpReplayUI()
}

func (a *App) syncReplayHighlightSlideAudio(slides []replayHighlightSlide, idx int, prefetch bool) {
	deck := a.replay.preview
	if deck == nil || !a.replay.highlightsOpen {
		return
	}
	if idx < 0 || idx >= len(slides) {
		if a.replay.previewSlideURL != "" {
			a.replay.previewSlideURL = ""
			deck.StopFade()
		}
		return
	}

	active := slides[idx]
	targetURL := ""
	if !active.Silent {
		targetURL = strings.TrimSpace(active.PreviewURL)
	}
	if targetURL == "" {
		if a.replay.previewSlideURL != "" {
			a.replay.previewSlideURL = ""
			deck.StopFade()
		}
	} else if a.replay.previewSlideURL != targetURL {
		a.replay.previewSlideURL = targetURL
		deck.PlayURL(context.Background(), targetURL)
	}

	if prefetch && len(slides) > 0 {
		var urls []string
		for i, sl := range slides {
			if i == idx || sl.Silent || sl.PreviewURL == "" {
				continue
			}
			urls = append(urls, sl.PreviewURL)
		}
		if len(urls) > 0 {
			deck.Prefetch(urls)
		}
	}
}

func (a *App) replayNow() time.Time {
	if c := a.sig.ctx; c != nil {
		return c.Now()
	}
	return time.Now()
}

func (a *App) replayReduceMotion() bool {
	if c := a.sig.ctx; c != nil {
		return ui.Untrack(func() bool { return c.Preferences().ReduceMotion })
	}
	return false
}

// handleReplayHighlightsScroll enforces a strict 1-slide-per-gesture discrete
// vertical pager with a 150ms cooldown so inertial trackpad momentum and
// predominantly horizontal trackpad swipes never skip slides unintentionally.
func (a *App) handleReplayHighlightsScroll(ev ui.ScrollEvent, now time.Time) bool {
	if !a.replay.highlightsOpen {
		return false
	}
	dx, dy := ev.Distance()
	absX := float32(math.Abs(float64(dx)))
	absY := float32(math.Abs(float64(dy)))
	if dy == 0 || absX > absY || (ev.Precise && absY < 2) {
		return true
	}
	if !a.replay.prevSlideAt.IsZero() && now.Sub(a.replay.prevSlideAt) < replayWheelCooldown {
		return true
	}
	// Ignore residual momentum coasting shortly after an already-snapped swipe.
	if ev.Momentum && !a.replay.prevSlideAt.IsZero() && now.Sub(a.replay.prevSlideAt) < 2*replayWheelCooldown {
		return true
	}
	delta := 1
	if dy < 0 {
		delta = -1
	}
	a.stepReplayHighlightSlide(delta, now)
	return true
}

func (a *App) stepReplayHighlightSlide(delta int, now time.Time) bool {
	if delta == 0 || !a.replay.highlightsOpen {
		return false
	}
	period, abridged := a.replayPeriodData(a.replay.periodID)
	slides := buildReplayHighlightSlides(period, abridged)
	if len(slides) == 0 {
		return false
	}
	next := max(0, min(len(slides)-1, a.replay.highlightsSlide+delta))
	if next == a.replay.highlightsSlide {
		return false
	}
	a.replay.prevSlideAt = now
	return a.goToReplayHighlightSlide(slides, period, next)
}

func (a *App) goToReplayHighlightSlide(slides []replayHighlightSlide, period *client.ReplayPeriod, next int) bool {
	if len(slides) == 0 {
		return false
	}
	next = max(0, min(len(slides)-1, next))
	cur := a.replay.highlightsSlide
	if next == cur {
		return false
	}
	dir := 1
	if next < cur {
		dir = -1
	}
	a.replay.slideFrom = cur
	a.replay.slideDir = dir
	a.replay.highlightsSlide = next

	if a.replay.slideAnim != nil {
		if a.replayReduceMotion() {
			a.replay.slideAnim.Jump(1)
		} else {
			a.replay.slideAnim.Jump(0)
			a.replay.slideAnim.Animate(1, a.tune.slowed(ui.Animation{Duration: replaySlideAnimDur, Ease: uikit.RevealEase}))
		}
	}

	a.syncReplayHighlightSlideAudio(slides, next, false)
	if a.replay.slideColor != nil {
		r, g, b := a.resolveReplaySlideRGB(a.replay.periodID, period, slides[next])
		target := s.RGB(r, g, b)
		if a.replayReduceMotion() {
			a.replay.slideColor.Jump(target)
		} else {
			a.replay.slideColor.Animate(target, ui.Animation{Duration: replayColorAnimDur, Ease: uikit.RevealEase, NonMotion: true})
		}
	}
	a.bumpReplayUI()
	return true
}

// ---------------------------------------------------------------------------
// 10-Slide 2026 Deck Builder & Deduplicated Preview Assignment
// ---------------------------------------------------------------------------

// buildReplayHighlightSlides builds the ordered native 2026 Highlight Reel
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
	streakDays := 0
	if longestStreak != nil {
		streakDays = longestStreak.LengthInDays
	}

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
	var coverTrio []string
	addTrio := func(raw string) {
		name := strings.TrimSpace(raw)
		if name == "" || slices.Contains(coverTrio, name) {
			return
		}
		coverTrio = append(coverTrio, name)
	}
	if len(topArtists) > 0 {
		addTrio(topArtists[0].Item.Name)
	}
	if len(topSongs) > 0 {
		addTrio(topSongs[0].Item.Name)
	}
	if len(topAlbums) > 0 {
		addTrio(topAlbums[0].Item.Name)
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
		PeriodName:     strings.TrimSpace(period.Name),
		CoverArtworks:  coverArts,
		CoverTrio:      coverTrio,
		EditorialTags:  slices.Clone(period.EditorialTags),
		TotalMinutes:   period.ListenTimeInMinutes,
		UniqueSongs:    period.UniqueSongCount,
		UniqueArtists:  period.UniqueArtistCount,
		UniqueAlbums:   period.UniqueAlbumCount,
		StreakDays:     streakDays,
		AchievedCount:  period.AchievedMilestoneCount,
		ShareAssetKind: "yearly-summary",
	})

	// 2. Intro Summary (when total listening minutes > 0, rich warm year palette).
	if period.ListenTimeInMinutes > 0 {
		daily := period.DailyAverageListenTimeInMinutes
		if daily <= 0 {
			daily = max(1, (period.ListenTimeInMinutes+182)/365)
		}
		var topArtistName, topArtistArt string
		var topArtistMin int
		if len(topArtists) > 0 {
			topArtistName = strings.TrimSpace(topArtists[0].Item.Name)
			topArtistArt = replayMediaArtwork(topArtists[0].Item)
			topArtistMin = topArtists[0].ListenTimeInMinutes
		}
		var allTime *client.ReplayEntry
		if len(period.AllTimeTopArtists) > 0 {
			cp := period.AllTimeTopArtists[0]
			allTime = &cp
		}
		var genreNames []string
		for i := 0; i < len(topGenres) && len(genreNames) < 3; i++ {
			if gn := replayGenreDisplayName(topGenres[i]); gn != "" {
				genreNames = append(genreNames, gn)
			}
		}
		moodTag := ""
		if len(period.EditorialTags) > 0 {
			moodTag = replayHighlightFormatTag(period.EditorialTags[0].Tag)
		}
		introArt := topArtistArt
		if introArt == "" && len(topSongs) > 0 {
			introArt = replayMediaArtwork(topSongs[0].Item)
		}
		introGenres := genreBars
		if len(introGenres) > 3 {
			introGenres = introGenres[:3]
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
			PrimaryName:       topArtistName,
			ArtworkURL:        topArtistArt,
			Minutes:           topArtistMin,
			AllTimeArtist:     allTime,
			TopGenreNames:     genreNames,
			GenreBars:         introGenres,
			MoodTag:           moodTag,
		})
	}

	// 3. Top Artist (when TopArtists has at least 1 entry).
	if len(topArtists) > 0 {
		top := topArtists[0]
		mini := make([]replayRankRow, 0, min(5, len(topArtists)))
		for i := 0; i < len(topArtists) && i < 5; i++ {
			e := topArtists[i]
			rank := e.Rank
			if rank <= 0 {
				rank = i + 1
			}
			mini = append(mini, replayRankRow{
				Rank:       rank,
				Title:      strings.TrimSpace(e.Item.Name),
				Detail:     replayFormatMinutes(e.ListenTimeInMinutes),
				ArtworkURL: replayMediaArtwork(e.Item),
			})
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
			MiniList:          mini,
		})
	}

	// 4. Monthly Top Artists (from abridged months or TopArtistByMonth fallback, warm year palette).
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
			ListenerHist:      replayHighlightFormatHistory(listener.InsightHistory),
			ListenerCount:     occ,
			OtherListeners:    others,
		})
	}

	// 6. Top Song (when TopSongs has at least 1 entry).
	if len(topSongs) > 0 {
		top := topSongs[0]
		mini := make([]replayRankRow, 0, min(5, len(topSongs)))
		for i := 0; i < len(topSongs) && i < 5; i++ {
			e := topSongs[i]
			rank := e.Rank
			if rank <= 0 {
				rank = i + 1
			}
			mini = append(mini, replayRankRow{
				Rank:       rank,
				Title:      strings.TrimSpace(e.Item.Name),
				Detail:     replayFormatPlays(e.PlayCount),
				ArtworkURL: replayMediaArtwork(e.Item),
			})
		}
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
			MiniList:          mini,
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
		mini := make([]replayRankRow, 0, min(5, len(topAlbums)))
		for i := 0; i < len(topAlbums) && i < 5; i++ {
			e := topAlbums[i]
			rank := e.Rank
			if rank <= 0 {
				rank = i + 1
			}
			mini = append(mini, replayRankRow{
				Rank:       rank,
				Title:      strings.TrimSpace(e.Item.Name),
				Detail:     replayFormatMinutes(e.ListenTimeInMinutes),
				ArtworkURL: replayMediaArtwork(e.Item),
			})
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
			MiniList:          mini,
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
	outroArtist := ""
	if len(topArtists) > 0 {
		outroArtist = strings.TrimSpace(topArtists[0].Item.Name)
	}
	outroSong := ""
	if len(topSongs) > 0 {
		outroSong = strings.TrimSpace(topSongs[0].Item.Name)
	}
	outroAlbum := ""
	if len(topAlbums) > 0 {
		outroAlbum = strings.TrimSpace(topAlbums[0].Item.Name)
	}
	outroGenre := ""
	if len(topGenres) > 0 {
		outroGenre = replayGenreDisplayName(topGenres[0])
	}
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
		OutroArtist:    outroArtist,
		OutroSong:      outroSong,
		OutroAlbum:     outroAlbum,
		OutroGenre:     outroGenre,
		Playlist:       period.Playlist,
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

func buildMonthlyArtistItems(abridged *client.ReplayMonthsAbridged, fallback *client.ReplayView) []replayMonthlyArtistItem {
	byMonth := make(map[int]replayMonthlyArtistItem, 12)
	if abridged != nil {
		for _, m := range abridged.Months {
			if m.Month < 1 || m.Month > 12 || len(m.TopArtists) == 0 {
				continue
			}
			top := m.TopArtists[0]
			name := strings.TrimSpace(top.Name)
			if name == "" {
				continue
			}
			byMonth[m.Month] = replayMonthlyArtistItem{
				Month:      m.Month,
				ArtistName: name,
				ArtworkURL: replayMediaArtwork(top),
				Minutes:    m.ListenTimeInMinutes,
			}
		}
	}
	if len(byMonth) == 0 && fallback != nil {
		for i, e := range fallback.Items {
			month := i + 1
			if len(e.Months) > 0 && e.Months[0] >= 1 && e.Months[0] <= 12 {
				month = e.Months[0]
			} else if e.PeakMonth >= 1 && e.PeakMonth <= 12 {
				month = e.PeakMonth
			}
			if month < 1 || month > 12 {
				continue
			}
			name := strings.TrimSpace(e.Item.Name)
			if name == "" {
				continue
			}
			if _, exists := byMonth[month]; !exists {
				byMonth[month] = replayMonthlyArtistItem{
					Month:      month,
					ArtistName: name,
					ArtworkURL: replayMediaArtwork(e.Item),
					Minutes:    e.ListenTimeInMinutes,
				}
			}
		}
	}
	if len(byMonth) == 0 {
		return nil
	}
	out := make([]replayMonthlyArtistItem, 0, len(byMonth))
	for m := 1; m <= 12; m++ {
		if item, ok := byMonth[m]; ok {
			out = append(out, item)
		}
	}
	return out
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
			Rank:       len(others) + 1,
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

func replayHighlightFormatHistory(history []client.ReplayInsightHistory) string {
	type yearTier struct {
		year int
		num  string
	}
	var pairs []yearTier
	seen := map[int]string{}
	for _, h := range history {
		_, num, tier := replayHighlightTierLabel(h.Kind)
		if tier <= 0 {
			continue
		}
		for _, y := range h.AchievedYears {
			if y <= 0 {
				continue
			}
			if prev, exists := seen[y]; !exists || len(num) < len(prev) {
				seen[y] = num
			}
		}
	}
	for y, num := range seen {
		pairs = append(pairs, yearTier{year: y, num: num})
	}
	slices.SortFunc(pairs, func(a, b yearTier) int {
		return cmp.Compare(b.year, a.year)
	})
	parts := make([]string, 0, len(pairs))
	for _, p := range pairs {
		parts = append(parts, fmt.Sprintf("%d Top %s", p.year, p.num))
	}
	return strings.Join(parts, " · ")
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
		ratio := max(float32(0.08), 0.40-float32(i)*0.07)
		if totalMin > 0 && genres[i].ListenTimeInMinutes > 0 {
			share = float32(genres[i].ListenTimeInMinutes) * 100 / float32(totalMin)
			ratio = min(float32(1), max(float32(0.02), share/100))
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

func replayHighlightFormatInt(n int) string {
	if n < 0 {
		return "-" + replayHighlightFormatInt(-n)
	}
	raw := strconv.Itoa(n)
	if len(raw) <= 3 {
		return raw
	}
	var b strings.Builder
	rem := len(raw) % 3
	if rem > 0 {
		b.WriteString(raw[:rem])
		if rem < len(raw) {
			b.WriteByte(',')
		}
	}
	for i := rem; i < len(raw); i += 3 {
		if i > rem {
			b.WriteByte(',')
		}
		b.WriteString(raw[i : i+3])
	}
	return b.String()
}

func replayFormatLocalizedCount(raw string, n int) string {
	plain := strconv.Itoa(n)
	comma := replayHighlightFormatInt(n)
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
		return replayHighlightFormatInt(n)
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

// ---------------------------------------------------------------------------
// Edge-Sampled Color Resolution (Zero Extra Network Fetches, Never Dull Gray)
// ---------------------------------------------------------------------------

func replayIsNeutralRGB(rgb [3]uint8) bool {
	hi := max(rgb[0], max(rgb[1], rgb[2]))
	lo := min(rgb[0], min(rgb[1], rgb[2]))
	return int(hi)-int(lo) < 22
}

func (a *App) resolveReplaySlideRGB(periodID string, period *client.ReplayPeriod, slide replayHighlightSlide) (uint8, uint8, uint8) {
	if slide.FixedColor {
		return slide.FallbackRGB[0], slide.FallbackRGB[1], slide.FallbackRGB[2]
	}
	artURL := strings.TrimSpace(slide.PrimaryArtwork)
	if artURL != "" {
		if rgb, ok := a.replay.sampledColors[artURL]; ok && !replayIsNeutralRGB(rgb) {
			return rgb[0], rgb[1], rgb[2]
		}
	}
	if slide.FallbackRGB != ([3]uint8{}) {
		return slide.FallbackRGB[0], slide.FallbackRGB[1], slide.FallbackRGB[2]
	}
	year := parseReplayPeriodYear(periodID)
	if year <= 0 && period != nil {
		year = period.Year
	}
	rgb := replayStopRGB(periodID, year, 0)
	return rgb[0], rgb[1], rgb[2]
}

func (a *App) resolveReplaySlideDeepColor(periodID string, period *client.ReplayPeriod, slide replayHighlightSlide) s.Color {
	if slide.FixedColor && slide.DeepRGB != ([3]uint8{}) {
		return s.RGB(slide.DeepRGB[0], slide.DeepRGB[1], slide.DeepRGB[2])
	}
	r, g, b := a.resolveReplaySlideRGB(periodID, period, slide)
	return replayHeroColors(r, g, b).Text4
}

// replayPrismColors expands a slide's primary and deep colors plus the period's
// three Replay stops into the five-orbit flowing aurora spectrum for either the
// full-viewport outer stage (outer=true) or the inner floating editorial card
// (outer=false, capped <= 0.24 alpha over dark RGB(18,20,28) for WCAG AA+ text).
func replayPrismColors(col, deep s.Color, stops [3]s.Color, outer bool) [5]s.Color {
	if outer {
		return [5]s.Color{
			col.Alpha(0.42),
			deep.Alpha(0.38),
			col.Mix(stops[0], 0.45).Alpha(0.28),
			deep.Mix(stops[2], 0.50).Alpha(0.36),
			col.Mix(stops[1], 0.40).Alpha(0.34),
		}
	}
	return [5]s.Color{
		col.Alpha(0.24),
		deep.Alpha(0.20),
		col.Mix(stops[0], 0.45).Alpha(0.15),
		deep.Mix(stops[2], 0.50).Alpha(0.20),
		col.Mix(stops[1], 0.40).Alpha(0.18),
	}
}

// trySampleReplayArtworkColor reads already-cached compressed bytes from a.Art
// (zero extra network fetches), runs artwork.ExtractReplayColor off the UI
// thread, caches the RGB result on a.replay.sampledColors, and smoothly
// updates a.replay.slideColor when the sampled slide is still active.
func (a *App) trySampleReplayArtworkColor(artURL string, inFlight map[string]bool) {
	url := strings.TrimSpace(artURL)
	if url == "" || a.Art == nil {
		return
	}
	if _, cached := a.replay.sampledColors[url]; cached {
		return
	}
	if inFlight[url] {
		return
	}
	raw, ok := a.Art.PeekBytes(url)
	if !ok || len(raw) == 0 {
		return
	}
	inFlight[url] = true
	data := bytes.Clone(raw)
	c := a.sig.ctx
	extract := func() ([3]uint8, bool) {
		img, _, err := image.Decode(bytes.NewReader(data))
		if err != nil || img == nil {
			return [3]uint8{}, false
		}
		r, g, b, ok := artwork.ExtractReplayColor(img)
		if !ok {
			return [3]uint8{}, false
		}
		return [3]uint8{r, g, b}, true
	}
	finish := func(rgb [3]uint8, extracted bool) {
		delete(inFlight, url)
		if !extracted {
			return
		}
		if a.replay.sampledColors == nil {
			a.replay.sampledColors = map[string][3]uint8{}
		}
		a.replay.sampledColors[url] = rgb
		if a.replay.highlightsOpen {
			period, abridged := a.replayPeriodData(a.replay.periodID)
			slides := buildReplayHighlightSlides(period, abridged)
			if idx := a.replay.highlightsSlide; idx >= 0 && idx < len(slides) && slides[idx].PrimaryArtwork == url && !slides[idx].FixedColor {
				if a.replay.slideColor != nil {
					r, g, b := a.resolveReplaySlideRGB(a.replay.periodID, period, slides[idx])
					target := s.RGB(r, g, b)
					if a.replayReduceMotion() {
						a.replay.slideColor.Jump(target)
					} else {
						a.replay.slideColor.Animate(target, ui.Animation{Duration: replayColorAnimDur, Ease: uikit.RevealEase, NonMotion: true})
					}
				}
				a.bumpReplayUI()
			}
		}
	}
	if c == nil {
		rgb, extracted := extract()
		finish(rgb, extracted)
		return
	}
	go func() {
		rgb, extracted := extract()
		c.Post(func() {
			finish(rgb, extracted)
		})
	}()
}

// ---------------------------------------------------------------------------
// Playback & Share Handoffs from Highlight Reel
// ---------------------------------------------------------------------------

func (a *App) canPlayReplayTrack(ref *client.ReplayMediaRef) bool {
	if ref == nil || a.Player == nil || a.Player.Available == nil || !a.Player.Available.Get() {
		return false
	}
	return playerui.IsPlayableSongID(strings.TrimSpace(ref.ID))
}

func (a *App) playReplayFullTrack(period *client.ReplayPeriod, ref *client.ReplayMediaRef) {
	if ref == nil || a.Player == nil {
		return
	}
	sf := ""
	if period != nil {
		sf = period.Storefront
	}
	hit := client.SearchHit{
		ID:         strings.TrimSpace(ref.ID),
		Type:       "song",
		Name:       strings.TrimSpace(ref.Name),
		ArtistName: strings.TrimSpace(ref.ArtistName),
		AlbumName:  strings.TrimSpace(ref.AlbumName),
		URL:        strings.TrimSpace(ref.URL),
		ArtworkURL: replayMediaArtwork(*ref),
	}
	if ref.ArtworkColors != nil {
		hit.ArtworkBgColor = ref.ArtworkColors.Bg
	}
	// Close Highlight Reel WITHOUT resuming the previously paused queue.
	a.closeReplayHighlights(false)
	a.playSongSynced(hit, a.replay.account, sf, player.SyncAnchor{})
}

func (a *App) playReplayHighlightPlaylist(period *client.ReplayPeriod) {
	if period == nil || period.Playlist == nil || strings.TrimSpace(period.Playlist.ID) == "" {
		return
	}
	pl := period.Playlist
	hit := client.SearchHit{
		ID:         strings.TrimSpace(pl.ID),
		Type:       "playlist",
		Name:       cmp.Or(strings.TrimSpace(pl.Title), strings.TrimSpace(pl.Name)),
		ArtistName: strings.TrimSpace(pl.ArtistNames),
		URL:        strings.TrimSpace(pl.URL),
		ArtworkURL: strings.TrimSpace(pl.ArtworkURL),
	}
	if pl.ArtworkColors != nil {
		hit.ArtworkBgColor = pl.ArtworkColors.Bg
	}
	a.closeReplayHighlights(false)
	if a.Player != nil && a.Player.Available != nil && a.Player.Available.Peek() {
		a.playApplePage(hit, store.PageSource{Account: a.replay.account})
		return
	}
	a.OpenAlbum(hit)
}

func (a *App) requestReplayHighlightShare(period *client.ReplayPeriod, slide replayHighlightSlide) {
	if a.Store == nil || period == nil || strings.TrimSpace(period.ID) == "" {
		return
	}
	kind := strings.TrimSpace(slide.ShareAssetKind)
	if kind == "" {
		kind = "yearly-summary"
	}
	colorTheme := "dark"
	if c := a.sig.ctx; c != nil && !a.isDark(c) {
		colorTheme = "light"
	}
	scheme := strconv.Itoa(replayPaletteScheme(period.ID, period.Year))

	a.replay.shareOpen = true
	a.replay.shareAssetKind = kind
	a.replay.shareLoading = true
	a.replay.shareURL = ""
	a.replay.shareErr = ""
	a.bumpReplayUI()

	a.Store.FetchReplayShareAsset(a.activeReplayAccount(), period.ID, client.ReplayShareAssetQuery{
		AssetKind:  kind,
		ColorTheme: colorTheme,
		Scheme:     scheme,
	}, func(asset client.ReplayShareAsset, err error) {
		if !a.replay.shareOpen || a.replay.shareAssetKind != kind {
			return
		}
		a.replay.shareLoading = false
		if err != nil {
			a.replay.shareErr = store.Reason(err)
			a.replay.shareURL = ""
		} else {
			a.replay.shareErr = ""
			a.replay.shareURL = strings.TrimSpace(asset.URL)
		}
		a.bumpReplayUI()
	})
}

// ---------------------------------------------------------------------------
// Native Desktop Widescreen Editorial Story Stage Overlay
// ---------------------------------------------------------------------------

func (a *App) watchReplayRevs() {
	a.ensureSignals()
	_ = a.sig.revReplay.Get()
	_ = a.sig.revReplayUI.Get()
}

func replayStageMetrics(sz ui.Size) (wide bool, cardW, cardH float32) {
	wide = sz.Width >= replayWideBreakpoint
	availH := max(float32(360), sz.Height-120-replayBottomBarHeight-replayStageStackGap)
	if wide {
		cardW = min(replayStageWideMaxW, max(float32(640), sz.Width-180))
		cardH = min(replayStageWideMaxH, max(float32(440), availH))
		return true, cardW, cardH
	}
	cardW = min(replayStageNarrowMaxW, max(float32(280), sz.Width-104))
	cardH = min(replayStageNarrowMaxH, max(float32(420), availH))
	return false, cardW, cardH
}

type replayArtHoldReq struct {
	url string
	px  int
}

// collectReplayHighlightArtHolds enumerates every unique (url, px) artwork used
// across the current Highlight Reel deck, ordered starting from activeIdx and
// expanding outward so adjacent slides decode first and stay resident in a.Art
// for the lifetime of the open overlay (zero 1-frame placeholder flash on flip).
func collectReplayHighlightArtHolds(slides []replayHighlightSlide, activeIdx int, wide bool) []replayArtHoldReq {
	if len(slides) == 0 {
		return nil
	}
	if activeIdx < 0 || activeIdx >= len(slides) {
		activeIdx = 0
	}
	order := make([]int, 0, len(slides))
	order = append(order, activeIdx)
	for dist := 1; len(order) < len(slides); dist++ {
		if i := activeIdx + dist; i < len(slides) {
			order = append(order, i)
		}
		if i := activeIdx - dist; i >= 0 {
			order = append(order, i)
		}
	}

	type holdKey struct {
		key    string
		bucket int
	}
	seen := make(map[holdKey]struct{}, len(slides)*4)
	var out []replayArtHoldReq
	add := func(raw string, px int) {
		u := strings.TrimSpace(raw)
		if u == "" || px <= 0 {
			return
		}
		k, b := artwork.ViewKey(u, px)
		if k == "" {
			return
		}
		hk := holdKey{key: k, bucket: b}
		if _, dup := seen[hk]; dup {
			return
		}
		seen[hk] = struct{}{}
		out = append(out, replayArtHoldReq{url: u, px: px})
	}

	for _, idx := range order {
		sl := slides[idx]
		if sl.PrimaryArtwork != "" && !sl.FixedColor {
			add(sl.PrimaryArtwork, 256)
		}
		switch sl.Kind {
		case slideCover:
			if len(sl.CoverArtworks) >= 3 {
				if wide {
					add(sl.CoverArtworks[0], 392)
					add(sl.CoverArtworks[1], 320)
					add(sl.CoverArtworks[2], 320)
				} else {
					for _, u := range sl.CoverArtworks[:3] {
						add(u, 256)
					}
				}
			} else {
				px := 320
				if !wide {
					px = 256
				}
				for _, u := range sl.CoverArtworks {
					add(u, px)
				}
			}
		case slideIntro:
			px := 256
			if !wide {
				px = 128
			}
			add(sl.ArtworkURL, px)
			if sl.AllTimeArtist != nil {
				add(replayMediaArtwork(sl.AllTimeArtist.Item), px)
			}
		case slideTopArtist, slideTopListener, slideTopSong, slideTopAlbum:
			add(sl.ArtworkURL, 720)
			for _, r := range sl.MiniList {
				add(r.ArtworkURL, 128)
			}
			for _, r := range sl.OtherListeners {
				add(r.ArtworkURL, 128)
			}
		case slideMonthlyArtists:
			for _, m := range sl.MonthlyArtists {
				add(m.ArtworkURL, 128)
			}
		case slideMilestones:
			for _, m := range sl.Milestones {
				add(cmp.Or(strings.TrimSpace(m.ArtworkDarkURL), strings.TrimSpace(m.ArtworkLightURL)), 128)
			}
		case slideOutro:
			arts := sl.OutroArtworks
			if len(arts) == 0 {
				arts = sl.CoverArtworks
			}
			switch {
			case len(arts) == 1:
				add(arts[0], 720)
			case len(arts) > 1 && len(arts) < 4:
				for _, u := range arts[:min(2, len(arts))] {
					add(u, 480)
				}
			case len(arts) >= 4:
				px := 320
				if !wide {
					px = 256
				}
				for _, u := range arts[:4] {
					add(u, px)
				}
			}
		}
	}
	return out
}

func (a *App) peekArtOrPreview(artURL string, px int) ui.ImageSource {
	if artURL == "" || a.Art == nil {
		return nil
	}
	if img := a.Art.Peek(artURL, px); img != nil {
		return img
	}
	return a.Art.Preview(artURL)
}

func (a *App) replaySlideTransitionActive() bool {
	a.watchReplayRevs()
	if a.replay.slideAnim == nil {
		return false
	}
	return a.replay.slideAnim.Get() < 0.999 &&
		a.replay.slideDir != 0 &&
		a.replay.slideFrom >= 0 &&
		a.replay.slideFrom != a.replay.highlightsSlide
}

func (a *App) replayControlPresence(match func(replayHighlightSlide) bool) (mounted bool, opacity float32) {
	_, sls, idx := a.activeHighlightSlide()
	if len(sls) == 0 {
		return false, 0
	}
	curMatch := idx >= 0 && idx < len(sls) && match(sls[idx])
	if a.replay.slideAnim == nil {
		if curMatch {
			return true, 1
		}
		return false, 0
	}
	t := a.replay.slideAnim.Get()
	from := a.replay.slideFrom
	inFlight := t < 0.999 && a.replay.slideDir != 0 && from >= 0 && from < len(sls) && from != idx
	if !inFlight {
		if curMatch {
			return true, 1
		}
		return false, 0
	}
	fromMatch := match(sls[from])
	switch {
	case fromMatch && curMatch:
		return true, 1
	case !fromMatch && curMatch:
		return true, min(float32(1), max(float32(0), t))
	case fromMatch && !curMatch:
		return true, min(float32(1), max(float32(0), 1-t))
	default:
		return false, 0
	}
}

// replayHighlightsOverlay renders the 2026 vertical-snap Highlight Reel inside
// a full-window ui.Overlay strictly while a.replay.highlightsOpen is true.
func (a *App) replayHighlightsOverlay() {
	a.ensureSignals()
	ui.Show(func() bool {
		a.watchReplayRevs()
		return a.replay.highlightsOpen
	}, func() {
		c := ui.Current()
		winSize := c.Size()
		samplingInFlight := map[string]bool{}

		// Initialize smooth transition tracks for this overlay session.
		initPeriod, initAbridged := a.replayPeriodData(a.replay.periodID)
		initSlides := buildReplayHighlightSlides(initPeriod, initAbridged)
		initRGB := replayCoverFallbackRGB
		initDeep := replayHeroColors(initRGB[0], initRGB[1], initRGB[2]).Text4
		if idx := a.replay.highlightsSlide; idx >= 0 && idx < len(initSlides) {
			r, g, b := a.resolveReplaySlideRGB(a.replay.periodID, initPeriod, initSlides[idx])
			initRGB = [3]uint8{r, g, b}
			initDeep = a.resolveReplaySlideDeepColor(a.replay.periodID, initPeriod, initSlides[idx])
		}
		a.replay.slideAnim = ui.NewAnimated(1, ui.Animation{Duration: replaySlideAnimDur, Ease: uikit.RevealEase})
		a.replay.slideColor = ui.NewAnimatedColor(s.RGB(initRGB[0], initRGB[1], initRGB[2]), ui.Animation{
			Duration: replayColorAnimDur, Ease: uikit.RevealEase, NonMotion: true,
		})
		slideDeepColor := ui.NewAnimatedColor(initDeep, ui.Animation{
			Duration: replayColorAnimDur, Ease: uikit.RevealEase, NonMotion: true,
		})

		// Pre-hold every unique slide artwork across the current deck at the
		// persistent overlay scope (outside per-slide DynamicOn) so decoded
		// ui.ImageSources stay resident in a.Art before the user flips slides,
		// eliminating 1-frame blank placeholder flashes on transition.
		type artPreholdKey struct {
			key    string
			bucket int
		}
		preheld := map[artPreholdKey]func(){}
		syncPreholds := func() {
			if a.Art == nil {
				return
			}
			p, ab := a.replayPeriodData(a.replay.periodID)
			sls := buildReplayHighlightSlides(p, ab)
			if len(sls) == 0 {
				return
			}
			wide, _, _ := replayStageMetrics(winSize.Peek())
			reqs := collectReplayHighlightArtHolds(sls, a.replay.highlightsSlide, wide)
			wanted := make(map[artPreholdKey]struct{}, len(reqs))
			for _, req := range reqs {
				k, b := artwork.ViewKey(req.url, req.px)
				if k == "" {
					continue
				}
				pk := artPreholdKey{key: k, bucket: b}
				wanted[pk] = struct{}{}
				if _, exists := preheld[pk]; !exists {
					if sig, rel := a.holdArt(req.url, req.px); sig != nil && rel != nil {
						preheld[pk] = rel
						if req.px == 256 && sig.Peek() != nil {
							a.trySampleReplayArtworkColor(req.url, samplingInFlight)
						}
					}
				}
			}
			for pk, rel := range preheld {
				if _, keep := wanted[pk]; !keep {
					rel()
					delete(preheld, pk)
				}
			}
		}
		syncPreholds()

		type preholdWatchKey struct {
			periodID string
			dataRev  uint64
			wide     bool
		}
		ui.Watch(func() preholdWatchKey {
			_ = a.sig.revReplay.Get()
			wide, _, _ := replayStageMetrics(winSize.Get())
			return preholdWatchKey{
				periodID: a.replay.periodID,
				dataRev:  a.sig.revReplay.Peek(),
				wide:     wide,
			}
		}, func(_, _ preholdWatchKey) {
			if a.replay.highlightsOpen {
				syncPreholds()
			}
		})

		// Ensure PreviewDeck and all pre-held artworks are torn down cleanly on unmount.
		ui.OnCleanup(func() {
			for pk, rel := range preheld {
				rel()
				delete(preheld, pk)
			}
			if a.replay.preview != nil {
				a.replay.preview.Close()
				a.replay.preview = nil
				a.replay.previewSlideURL = ""
			}
		})

		// Watch external main-player resume (mini-player / OS media key): on a
		// rising edge into Playing, immediately silence PreviewDeck and clear
		// wasMainPlaying so two audio streams never overlap.
		if a.Player != nil && a.Player.PlayingSignal != nil {
			ui.Watch(a.Player.PlayingSignal.Get, func(playing, prev bool) {
				if playing && !prev && a.replay.highlightsOpen {
					a.silenceReplayPreviewForMainPlayer()
				}
			})
		}

		// Keep secondary backdrop disc color smoothly synced with active slide.
		ui.Watch(func() struct {
			slide int
			rev   uint64
		} {
			a.watchReplayRevs()
			return struct {
				slide int
				rev   uint64
			}{slide: a.replay.highlightsSlide, rev: a.sig.revReplay.Peek()}
		}, func(_, _ struct {
			slide int
			rev   uint64
		}) {
			if !a.replay.highlightsOpen {
				return
			}
			p, ab := a.replayPeriodData(a.replay.periodID)
			sls := buildReplayHighlightSlides(p, ab)
			if len(sls) == 0 {
				return
			}
			idx := max(0, min(a.replay.highlightsSlide, len(sls)-1))
			targetDeep := a.resolveReplaySlideDeepColor(a.replay.periodID, p, sls[idx])
			if a.replayReduceMotion() {
				slideDeepColor.Jump(targetDeep)
			} else {
				slideDeepColor.Animate(targetDeep, ui.Animation{Duration: replayColorAnimDur, Ease: uikit.RevealEase, NonMotion: true})
			}
		})

		// Sync slide preview audio & target color whenever async Replay data arrives.
		ui.Watch(func() uint64 {
			_ = a.sig.revReplay.Get()
			return a.sig.revReplay.Peek()
		}, func(_, _ uint64) {
			if !a.replay.highlightsOpen {
				return
			}
			p, ab := a.replayPeriodData(a.replay.periodID)
			sls := buildReplayHighlightSlides(p, ab)
			if len(sls) == 0 {
				return
			}
			if a.replay.highlightsSlide >= len(sls) {
				a.replay.highlightsSlide = len(sls) - 1
			}
			a.syncReplayHighlightSlideAudio(sls, a.replay.highlightsSlide, true)
			cur := sls[a.replay.highlightsSlide]
			a.trySampleReplayArtworkColor(cur.PrimaryArtwork, samplingInFlight)
			if a.replay.slideColor != nil {
				r, g, b := a.resolveReplaySlideRGB(a.replay.periodID, p, cur)
				a.replay.slideColor.Animate(s.RGB(r, g, b), ui.Animation{Duration: replayColorAnimDur, Ease: uikit.RevealEase, NonMotion: true})
			}
			slideDeepColor.Animate(a.resolveReplaySlideDeepColor(a.replay.periodID, p, cur), ui.Animation{Duration: replayColorAnimDur, Ease: uikit.RevealEase, NonMotion: true})
		})

		// Keyboard navigation strictly scoped to the open Highlight Reel overlay.
		ui.Shortcut(0, ui.KeyEscape, func() {
			if a.replay.shareOpen {
				a.replay.shareOpen = false
				a.bumpReplayUI()
				return
			}
			a.closeReplayHighlights(true)
		})
		ui.Shortcut(0, ui.KeyDown, func() { a.stepReplayHighlightSlide(1, a.replayNow()) })
		ui.Shortcut(0, ui.KeyPageDown, func() { a.stepReplayHighlightSlide(1, a.replayNow()) })
		ui.Shortcut(0, ui.KeySpace, func() { a.stepReplayHighlightSlide(1, a.replayNow()) })
		ui.Shortcut(0, ui.KeyUp, func() { a.stepReplayHighlightSlide(-1, a.replayNow()) })
		ui.Shortcut(0, ui.KeyPageUp, func() { a.stepReplayHighlightSlide(-1, a.replayNow()) })
		ui.Shortcut(0, ui.KeyM, func() { a.toggleReplayHighlightsMute() })

		ui.Overlay(func() {
			var storyCardEl ui.Element
			cardShadowSrc := &widgets.BackdropShadowSource{
				Fn: func(host ui.Rect) widgets.BackdropShadow {
					var box ui.Rect
					if storyCardEl.Valid() {
						box = storyCardEl.Bounds()
						box.X -= host.X
						box.Y -= host.Y
					} else {
						_, cw, ch := replayStageMetrics(ui.Size{Width: host.W, Height: host.H})
						totalH := ch + replayStageStackGap + replayBottomBarHeight
						box = ui.Rect{
							X: (host.W - cw) / 2,
							Y: (host.H - totalH) / 2,
							W: cw,
							H: ch,
						}
					}
					if box.W <= 0 || box.H <= 0 {
						return widgets.BackdropShadow{}
					}
					return widgets.BackdropShadow{
						Rect:    box,
						Radius:  replayStoryCardRadius,
						OffsetY: 16,
						Blur:    42,
						Color:   s.RGBA(0, 0, 0, 0.56),
					}
				},
			}

			// Full-stage opaque dark ground + float32 IGN-dithered atmospheric backdrop
			// (opaque Ground avoids double-alpha quantization -> passes motion-lint -banding).
			stageRoot := ui.Box().Key("replay-highlights-stage").Style(
				s.Position(s.Absolute), s.Top(0), s.Left(0), s.Right(0), s.Bottom(0),
				s.Align(s.Center), s.Justify(s.Center),
				s.Background(s.RGB(10, 11, 16)),
			).OnScroll(func(ev ui.ScrollEvent) bool {
				return a.handleReplayHighlightsScroll(ev, a.replayNow())
			})

			stageRoot.Children(func() {
				replayStops := func() [3]s.Color {
					a.watchReplayRevs()
					pid := a.replay.periodID
					year := parseReplayPeriodYear(pid)
					if year <= 0 {
						if p, _ := a.replayPeriodData(pid); p != nil {
							year = p.Year
						}
					}
					return replayPaletteStops(pid, year, true)
				}

				// Full-stage slowly flowing five-color float32 IGN-dithered aurora
				// + single-pass card drop shadow (opaque Ground -> zero 8-bit banding).
				widgets.ShowPrismBackdropWith(func() widgets.PrismBackdrop {
					_ = winSize.Get()
					col := a.replay.slideColor.Get()
					deep := slideDeepColor.Get()
					return widgets.PrismBackdrop{
						Ground: s.RGB(10, 11, 16),
						Colors: replayPrismColors(col, deep, replayStops(), true),
						Shadow: cardShadowSrc,
						Flat:   a.FlatBackdrop,
					}
				})

				// Clicking the atmospheric scrim outside the card closes the Reel.
				ui.ButtonBase().Key("replay-highlights-scrim-close").TabStop(false).
					Label(locales.ActionClose()).
					Style(s.Position(s.Absolute), s.Top(0), s.Left(0), s.Right(0), s.Bottom(0)).
					OnClick(func() { a.closeReplayHighlights(true) })

				cardW := func() float32 {
					_, w, _ := replayStageMetrics(winSize.Get())
					return w
				}
				cardH := func() float32 {
					_, _, h := replayStageMetrics(winSize.Get())
					return h
				}

				// Centered Editorial Stage Column:
				//   - Widescreen Story Card (920 x 560 on 1280x800)
				//   - Bottom Chrome Bar (0px left/right aligned with card edges, fixed 40px slot -> zero vertical jitter)
				ui.Column().Key("replay-highlights-center-stack").Style(
					s.Width(func() s.Length { return s.Px(cardW()) }),
					s.Align(s.Stretch),
					s.Gap(replayStageStackGap),
				).Children(func() {
					storyCardEl = ui.Box().Key("replay-highlights-card").Style(
						s.Width(s.Fill),
						s.Height(func() s.Length { return s.Px(cardH()) }),
						s.Radius(replayStoryCardRadius),
						s.Overflow(s.Clip),
						s.Background(s.RGB(18, 20, 28)),
						s.BorderWidth(1),
						s.BorderColor(replayWhite.Alpha(0.14)),
					)

					storyCardEl.Children(func() {
						// Subtle internal five-color flowing float32 IGN-dithered wash
						// bathing the dark elevated card surface (shifted phase from outer stage).
						widgets.ShowPrismBackdropWith(func() widgets.PrismBackdrop {
							col := a.replay.slideColor.Get()
							deep := slideDeepColor.Get()
							return widgets.PrismBackdrop{
								Ground:       s.RGB(18, 20, 28),
								Colors:       replayPrismColors(col, deep, replayStops(), false),
								InitialPhase: 4.1,
								Flat:         a.FlatBackdrop,
							}
						})

						type slideRenderKey struct {
							periodID  string
							slideIdx  int
							slideKey  string
							dataRev   uint64
							locale    string
							shareBusy bool
							wide      bool
						}

						// Dual-layer vertical cross-glide: outgoing slide glides smoothly
						// out of frame while fading to 0, then unmounts cleanly at t >= 0.999
						// with 0px / 0-alpha handover pop.
						ui.Show(a.replaySlideTransitionActive, func() {
							ui.Box().Key("replay-slide-outgoing").PassThrough(true).AccessHidden(true).Style(
								s.Position(s.Absolute), s.Top(0), s.Left(0), s.Right(0), s.Bottom(0),
								ui.LivePose(func() s.Transform {
									t := a.replay.slideAnim.Get()
									dy := -float32(a.replay.slideDir) * t * 44
									return s.Transform{Y: uikit.SnapAnimatedOffset(c, dy)}
								}),
								ui.LiveOpacity(func() float32 {
									t := a.replay.slideAnim.Get()
									return max(float32(0), 1-t*1.35)
								}),
							).Children(func() {
								ui.DynamicOn(func() slideRenderKey {
									a.watchReplayRevs()
									loc := c.Locale()
									p, ab := a.replayPeriodData(a.replay.periodID)
									sls := buildReplayHighlightSlides(p, ab)
									idx := a.replay.slideFrom
									sk := ""
									if idx >= 0 && idx < len(sls) {
										sk = sls[idx].Key
									}
									wide, _, _ := replayStageMetrics(winSize.Get())
									return slideRenderKey{
										periodID:  a.replay.periodID,
										slideIdx:  idx,
										slideKey:  sk,
										dataRev:   a.sig.revReplay.Peek(),
										locale:    loc,
										shareBusy: a.replay.shareLoading,
										wide:      wide,
									}
								}, func(rk slideRenderKey) {
									p, ab := a.replayPeriodData(rk.periodID)
									sls := buildReplayHighlightSlides(p, ab)
									if rk.slideIdx < 0 || rk.slideIdx >= len(sls) {
										return
									}
									sl := sls[rk.slideIdx]
									// Avoid VideoPlayer contention if outgoing and incoming share the same motion URL.
									if curIdx := a.replay.highlightsSlide; curIdx >= 0 && curIdx < len(sls) &&
										sl.MotionVideoURL != "" && sl.MotionVideoURL == sls[curIdx].MotionVideoURL {
										sl.MotionVideoURL = ""
									}
									a.renderReplayHighlightSlide(p, sl, rk.slideIdx, len(sls), rk.wide)
								})
							})
						})

						// Stably mounted incoming/active slide layer gliding smoothly into
						// rest (Y=0, Opacity=1) with zero remount on handover.
						ui.Box().Key("replay-slide-motion").Style(
							s.Position(s.Absolute), s.Top(0), s.Left(0), s.Right(0), s.Bottom(0),
							ui.LivePose(func() s.Transform {
								t := a.replay.slideAnim.Get()
								if t >= 0.999 || a.replay.slideDir == 0 {
									return s.Transform{}
								}
								dy := float32(a.replay.slideDir) * (1 - t) * 44
								return s.Transform{Y: uikit.SnapAnimatedOffset(c, dy)}
							}),
							ui.LiveOpacity(func() float32 {
								t := a.replay.slideAnim.Get()
								if t >= 0.999 || a.replay.slideDir == 0 {
									return 1
								}
								return min(float32(1), max(float32(0), t*1.15))
							}),
						).Children(func() {
							ui.DynamicOn(func() slideRenderKey {
								a.watchReplayRevs()
								loc := c.Locale()
								p, ab := a.replayPeriodData(a.replay.periodID)
								sls := buildReplayHighlightSlides(p, ab)
								idx := a.replay.highlightsSlide
								sk := ""
								if idx >= 0 && idx < len(sls) {
									sk = sls[idx].Key
								}
								wide, _, _ := replayStageMetrics(winSize.Get())
								return slideRenderKey{
									periodID:  a.replay.periodID,
									slideIdx:  idx,
									slideKey:  sk,
									dataRev:   a.sig.revReplay.Peek(),
									locale:    loc,
									shareBusy: a.replay.shareLoading,
									wide:      wide,
								}
							}, func(rk slideRenderKey) {
								p, ab := a.replayPeriodData(rk.periodID)
								sls := buildReplayHighlightSlides(p, ab)
								if len(sls) == 0 {
									a.renderReplayHighlightLoading(rk.periodID)
									return
								}
								idx := max(0, min(rk.slideIdx, len(sls)-1))
								sl := sls[idx]

								// Watch active slide primary artwork so edge-sampling fires once bytes arrive.
								if sl.PrimaryArtwork != "" && !sl.FixedColor && a.Art != nil {
									if sig, rel := a.holdArt(sl.PrimaryArtwork, 256); sig != nil {
										if rel != nil {
											ui.OnCleanup(rel)
										}
										if sig.Peek() != nil {
											a.trySampleReplayArtworkColor(sl.PrimaryArtwork, samplingInFlight)
										}
										ui.Watch(sig.Get, func(img, prev ui.ImageSource) {
											if img != nil && prev == nil {
												a.trySampleReplayArtworkColor(sl.PrimaryArtwork, samplingInFlight)
											}
										})
									}
								}

								a.renderReplayHighlightSlide(p, sl, idx, len(sls), rk.wide)
							})
						})
					})

					// Bottom Chrome Bar — 0px aligned with Story Card left & right edges.
					a.replayHighlightsBottomBar()
				})

				// Outer Frosted Close (top-right) & Vertical Nav Rail (right margin beside card).
				a.replayHighlightsFloatingChrome(winSize)
			})
		})
	})
}

func (a *App) activeHighlightSlide() (*client.ReplayPeriod, []replayHighlightSlide, int) {
	a.watchReplayRevs()
	p, ab := a.replayPeriodData(a.replay.periodID)
	sls := buildReplayHighlightSlides(p, ab)
	idx := a.replay.highlightsSlide
	if len(sls) > 0 {
		idx = max(0, min(idx, len(sls)-1))
	}
	return p, sls, idx
}

func replayFrostedCircle(key, label string, size float32, onClick func(), disabled func() bool, body func()) ui.Element {
	b := ui.ButtonBase().Key(key).Label(label).Tooltip(label).Style(
		s.Width(size), s.Height(size), s.Radius(radiusFull),
		s.Align(s.Center), s.Justify(s.Center),
		s.Background(replayWhite.Alpha(0.12)),
		s.BorderWidth(1), s.BorderColor(replayWhite.Alpha(0.20)),
		s.Hover(s.Background(replayWhite.Alpha(0.22))),
		s.Pressed(s.Background(replayWhite.Alpha(0.28))),
		s.Disabled(s.Opacity(0.32)),
		uikit.StPointerCursor,
	).OnClick(onClick)
	if disabled != nil {
		b.Disabled(disabled)
	}
	b.Children(body)
	return b
}

func replayFrostedPill(key, label string, ic *ui.SVG, onClick func()) ui.Element {
	b := ui.ButtonBase().Key(key).Label(label).Style(
		s.Height(replayBottomBarHeight), s.Padding(0, 16), s.Gap(7), s.Radius(radiusFull),
		s.Align(s.Center), s.Justify(s.Center),
		s.Background(replayWhite.Alpha(0.12)),
		s.BorderWidth(1), s.BorderColor(replayWhite.Alpha(0.20)),
		s.Hover(s.Background(replayWhite.Alpha(0.22))),
		s.Pressed(s.Background(replayWhite.Alpha(0.28))),
		uikit.StPointerCursor,
	).OnClick(onClick)
	b.Children(func() {
		if ic != nil {
			ui.Icon(ic).Style(s.FontSize(14), s.TextColor(replayWhite), s.NoShrink(true))
		}
		ui.Text(label).Style(
			s.FontSize(13), s.FontWeight(600), s.TextColor(replayWhite),
			s.SingleLine(true),
		)
	})
	return b
}

func (a *App) replayHighlightsBottomBar() {
	isMusical := func(sl replayHighlightSlide) bool { return !sl.Silent }
	isInner := func(sl replayHighlightSlide) bool { return sl.Kind != slideCover && sl.Kind != slideOutro }

	ui.Row().Key("replay-highlights-bottom-bar").Style(
		s.Width(s.Fill),
		s.Height(replayBottomBarHeight),
		s.Align(s.Center),
		s.Justify(s.SpaceBetween),
		s.Gap(12),
	).Children(func() {
		// Left-aligned with card's left edge: Mute/Unmute (fades smoothly to 0 on Cover/Outro)
		// + calm 1-line exclusive-audio pill ONLY when highlightsExcl is true.
		ui.Row().Style(s.Align(s.Center), s.Gap(10), s.Shrink(1), s.MinWidth(0)).Children(func() {
			ui.Show(func() bool {
				mounted, _ := a.replayControlPresence(isMusical)
				return mounted
			}, func() {
				ui.Row().Style(
					s.Align(s.Center), s.Gap(10), s.Shrink(1), s.MinWidth(0),
					ui.LiveOpacity(func() float32 {
						_, op := a.replayControlPresence(isMusical)
						return op
					}),
				).Children(func() {
					muteLabel := func() string {
						a.watchReplayRevs()
						if a.replay.highlightsMuted {
							return locales.ReplayReelUnmute()
						}
						return locales.ReplayReelMute()
					}
					b := ui.ButtonBase().Key("replay-highlights-mute").Label(muteLabel).Tooltip(muteLabel).Style(
						s.Width(40), s.Height(40), s.Radius(radiusFull), s.NoShrink(true),
						s.Align(s.Center), s.Justify(s.Center),
						s.Background(replayWhite.Alpha(0.12)),
						s.BorderWidth(1), s.BorderColor(replayWhite.Alpha(0.20)),
						s.Hover(s.Background(replayWhite.Alpha(0.22))),
						s.Pressed(s.Background(replayWhite.Alpha(0.28))),
						uikit.StPointerCursor,
					).OnClick(func() {
						_, sls, idx := a.activeHighlightSlide()
						if idx >= 0 && idx < len(sls) && !sls[idx].Silent {
							a.toggleReplayHighlightsMute()
						}
					})
					b.Children(func() {
						ui.Box().Style(s.Width(17), s.Height(17)).Children(func() {
							layer := s.Of(s.Position(s.Absolute), s.Left(0), s.Top(0), s.FontSize(17), s.TextColor(replayWhite))
							ui.Icon(uitheme.IcSpeaker).Style(layer)
							ui.Show(func() bool {
								a.watchReplayRevs()
								return a.replay.highlightsMuted
							}, func() {
								ui.Icon(uitheme.IcMuteMark).Style(layer)
							}, func() {
								ui.Icon(uitheme.IcWaveNear).Style(layer)
								ui.Icon(uitheme.IcWaveFar).Style(layer)
							})
						})
					})

					ui.Show(func() bool {
						a.watchReplayRevs()
						return a.replay.highlightsExcl
					}, func() {
						ui.Box().Key("replay-highlights-excl-notice").Style(
							s.Shrink(1), s.MinWidth(0),
							s.Radius(radiusFull),
							s.Background(s.RGBA(18, 20, 28, 0.78)),
							s.BorderWidth(1), s.BorderColor(replayWhite.Alpha(0.16)),
						).Children(func() {
							ui.Row().Style(s.Height(34), s.Padding(0, 12), s.Gap(7), s.Align(s.Center)).Children(func() {
								ui.Box().Style(s.Width(6), s.Height(6), s.Radius(radiusFull), s.NoShrink(true), s.Background(s.Hex("#f3b75e")))
								ui.Text(locales.ReplayPreviewExclusiveNotice).Style(
									s.FontSize(12), s.FontWeight(500), s.TextColor(replayWhite.Alpha(0.92)),
									s.SingleLine(true), s.Ellipsis("…"), s.Shrink(1), s.MinWidth(0),
								)
							})
						})
					})
				})
			})
		})

		// Right-aligned with card's right edge: "Play Full Track" + "Share"
		// (fades smoothly to 0 and unmounts on Cover & Outro so Outro never shows a duplicate Share button).
		ui.Row().Style(s.Align(s.Center), s.Gap(10), s.NoShrink(true)).Children(func() {
			ui.Show(func() bool {
				mounted, _ := a.replayControlPresence(isInner)
				return mounted
			}, func() {
				ui.Row().Style(
					s.Align(s.Center), s.Gap(10), s.NoShrink(true),
					ui.LiveOpacity(func() float32 {
						_, op := a.replayControlPresence(isInner)
						return op
					}),
				).Children(func() {
					ui.Show(func() bool {
						_, sls, idx := a.activeHighlightSlide()
						return len(sls) > 0 && !sls[idx].Silent && a.canPlayReplayTrack(sls[idx].Track)
					}, func() {
						replayFrostedPill("replay-highlights-play-full", locales.ReplayActionPlayFull(), icPlayerPlay, func() {
							p, sls, idx := a.activeHighlightSlide()
							if idx >= 0 && idx < len(sls) && !sls[idx].Silent {
								a.playReplayFullTrack(p, sls[idx].Track)
							}
						})
					})
					replayFrostedPill("replay-highlights-share", locales.ReplayShare(), icUpload, func() {
						p, sls, idx := a.activeHighlightSlide()
						if idx >= 0 && idx < len(sls) && isInner(sls[idx]) {
							a.requestReplayHighlightShare(p, sls[idx])
						}
					})
				})
			})
		})
	})
}

func (a *App) replayHighlightsFloatingChrome(winSize ui.Reader[ui.Size]) {
	// 1. Top-Right: Circular frosted Close (×) button (40×40).
	ui.Row().Style(s.Position(s.Absolute), s.Top(24), s.Right(24), s.Align(s.Center)).Children(func() {
		replayFrostedCircle("replay-highlights-close", locales.ActionClose(), 40, func() {
			a.closeReplayHighlights(true)
		}, nil, func() {
			ui.Icon(icCross).Style(s.FontSize(15), s.TextColor(replayWhite))
		})
	})

	// 2. Right Margin beside Story Card: Up chevron, clickable vertical progress dots, Down chevron.
	ui.Column().Key("replay-highlights-nav").Style(
		s.Position(s.Absolute),
		s.Left(func() s.Length {
			sz := winSize.Get()
			_, cw, _ := replayStageMetrics(sz)
			ideal := (sz.Width+cw)/2 + 22
			return s.Px(min(sz.Width-48, ideal))
		}),
		s.Top(func() s.Length {
			sz := winSize.Get()
			_, _, ch := replayStageMetrics(sz)
			totalH := ch + replayStageStackGap + replayBottomBarHeight
			return s.Px(max(float32(16), (sz.Height-totalH)/2))
		}),
		s.Height(func() s.Length {
			_, _, ch := replayStageMetrics(winSize.Get())
			return s.Px(ch)
		}),
		s.Align(s.Center), s.Justify(s.Center), s.Gap(10),
	).Children(func() {
		replayFrostedCircle("replay-highlights-prev", locales.ReplayReelPrevSlide(), 36, func() {
			a.stepReplayHighlightSlide(-1, a.replayNow())
		}, func() bool {
			_, sls, idx := a.activeHighlightSlide()
			return len(sls) == 0 || idx <= 0
		}, func() {
			ui.Icon(icChevronUp).Style(s.FontSize(14), s.TextColor(replayWhite))
		})

		// Vertical progress dots (8×22 white pill active / 6×6 muted dots).
		ui.DynamicOn(func() int {
			_, sls, _ := a.activeHighlightSlide()
			return len(sls)
		}, func(count int) {
			if count <= 0 {
				return
			}
			ui.Column().Style(s.Align(s.Center), s.Gap(5), s.Padding(4, 0)).Children(func() {
				for i := 0; i < count; i++ {
					slideIdx := i
					isActive := func() bool {
						a.watchReplayRevs()
						return a.replay.highlightsSlide == slideIdx
					}
					ui.ButtonBase().Key("replay-dot-"+strconv.Itoa(slideIdx)).
						Label(fmt.Sprintf("%d / %d", slideIdx+1, count)).
						Style(
							s.Width(20), s.Height(func() s.Length {
								if isActive() {
									return s.Px(replayDotActiveH + 4)
								}
								return s.Px(14)
							}),
							s.Align(s.Center), s.Justify(s.Center),
							uikit.StPointerCursor,
						).OnClick(func() {
						p, ab := a.replayPeriodData(a.replay.periodID)
						sls := buildReplayHighlightSlides(p, ab)
						a.goToReplayHighlightSlide(sls, p, slideIdx)
					}).Children(func() {
						ui.Box().Style(
							s.Width(func() s.Length {
								if isActive() {
									return s.Px(replayDotActiveW)
								}
								return s.Px(replayDotIdleSize)
							}),
							s.Height(func() s.Length {
								if isActive() {
									return s.Px(replayDotActiveH)
								}
								return s.Px(replayDotIdleSize)
							}),
							s.Radius(radiusFull),
							s.Background(func() s.Color {
								if isActive() {
									return replayWhite
								}
								return replayWhite.Alpha(0.36)
							}),
						)
					})
				}
			})
		})

		replayFrostedCircle("replay-highlights-next", locales.ReplayReelNextSlide(), 36, func() {
			a.stepReplayHighlightSlide(1, a.replayNow())
		}, func() bool {
			_, sls, idx := a.activeHighlightSlide()
			return len(sls) == 0 || idx >= len(sls)-1
		}, func() {
			ui.Icon(icChevron).Style(s.FontSize(14), s.TextColor(replayWhite))
		})
	})
}

// ---------------------------------------------------------------------------
// Native Desktop Widescreen Slide Renderers (10 Slides)
// ---------------------------------------------------------------------------

func (a *App) renderReplayHighlightLoading(periodID string) {
	ui.Column().Style(
		s.Width(s.Fill), s.Height(s.Fill), s.Padding(32),
		s.Align(s.Center), s.Justify(s.Center), s.Gap(12),
	).Children(func() {
		ui.Spinner().Style(s.FontSize(24), s.TextColor(replayWhite))
		year := parseReplayPeriodYear(periodID)
		title := locales.ReplayTitle()
		if year > 0 {
			title = fmt.Sprintf("%s %d", title, year)
		}
		ui.Text(title).Style(displayStyleFor(title, 24), s.TextColor(replayWhite))
	})
}

func (a *App) renderReplayHighlightSlide(period *client.ReplayPeriod, sl replayHighlightSlide, idx, total int, wide bool) {
	ui.Box().Key("replay-slide-"+sl.Key).Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
		switch sl.Kind {
		case slideCover:
			a.renderSlideCover(sl, wide)
		case slideIntro:
			a.renderSlideIntro(period, sl, idx, total, wide)
		case slideTopArtist:
			a.renderSlideTopArtist(sl, idx, total, wide)
		case slideMonthlyArtists:
			a.renderSlideMonthlyArtists(period, sl, idx, total, wide)
		case slideTopListener:
			a.renderSlideTopListener(sl, idx, total, wide)
		case slideTopSong:
			a.renderSlideTopSong(sl, idx, total, wide)
		case slideTopAlbum:
			a.renderSlideTopAlbum(sl, idx, total, wide)
		case slideMilestones:
			a.renderSlideMilestones(sl, idx, total, wide)
		case slideStreakGenres:
			a.renderSlideStreakGenres(period, sl, idx, total, wide)
		case slideOutro:
			a.renderSlideOutro(period, sl, idx, total, wide)
		}
	})
}

func renderReplaySlideHeader(yearLabel string, idx, total int) {
	ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.NoShrink(true)).Children(func() {
		ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
			ui.Icon(icReplay).Style(s.FontSize(13), s.TextColor(replayWhite.Alpha(0.76)))
			wordmark := locales.ReplayTitle()
			if !isCJK() {
				wordmark = strings.ToUpper(wordmark)
			}
			if yearLabel != "" {
				wordmark += " " + yearLabel
			}
			ui.Text(wordmark).Style(
				s.FontSize(11.5), s.FontWeight(700), s.LetterSpacing(1.0),
				s.TextColor(replayWhite.Alpha(0.76)), s.SingleLine(true),
			)
		})
		ui.Text(fmt.Sprintf("%d / %d", idx+1, total)).Style(
			s.FontSize(11.5), s.FontWeight(600), s.FontFeatures("tnum"),
			s.TextColor(replayWhite.Alpha(0.58)), s.SingleLine(true),
		)
	})
}

func replaySlideHairline() {
	ui.Box().Style(s.Width(s.Fill), s.Height(1), s.Background(replayWhite.Alpha(0.14)), s.NoShrink(true))
}

func replaySlideVerticalHairline() {
	ui.Box().Style(s.Width(1), s.Height(s.Fill), s.Background(replayWhite.Alpha(0.14)), s.NoShrink(true))
}

func replaySlideEyebrow(text string, col s.Color) {
	if col.A == 0 {
		col = replayWhite.Alpha(0.72)
	}
	label := text
	if !isCJK() {
		label = strings.ToUpper(text)
	}
	ui.Text(label).Style(
		s.FontSize(11.5), s.FontWeight(700), s.LetterSpacing(0.9),
		s.TextColor(col), s.SingleLine(true), s.Ellipsis("…"),
	)
}

func (a *App) replaySlideArtwork(artURL, videoURL string, size, radius float32, fallbackBg s.Color) {
	placeholder := fallbackBg
	if placeholder.A == 0 {
		placeholder = replayWhite.Alpha(0.12)
	}
	if videoURL != "" && a.Motion != nil && !a.NoMotion {
		artPx := max(128, int(size*2))
		fallbackImg := a.peekArtOrPreview(artURL, artPx)
		widgets.ShowCover(func() widgets.Cover {
			return widgets.Cover{
				Image:           fallbackImg,
				ArtTemplate:     artURL,
				ArtPx:           artPx,
				HoldArt:         a.holdArt,
				ArtKey:          artKey,
				UpdateArtSource: a.updateArtSource,
				Placeholder:     placeholder,
				Size:            size,
				Radius:          radius,
				Color:           1,
				Border:          replayWhite.Alpha(0.16),
				Video:           a.motionPlayer(videoURL),
				HoldVideo:       a.holdMotion,
			}
		})
		return
	}
	artPx := max(96, int(size*2))
	widgets.Cover{
		Image:           a.peekArtOrPreview(artURL, artPx),
		ArtTemplate:     artURL,
		ArtPx:           artPx,
		HoldArt:         a.holdArt,
		ArtKey:          artKey,
		UpdateArtSource: a.updateArtSource,
		Placeholder:     placeholder,
		Size:            size,
		Radius:          radius,
		Color:           1,
		Border:          replayWhite.Alpha(0.14),
	}.Show()
}

// replayFullBleedMedia fills its parent container edge-to-edge (Cover fit)
// with high-res artwork and optional live Apple Music editorialVideo HLS,
// retaining the active slide's motion player via Hold and releasing via OnCleanup.
func (a *App) replayFullBleedMedia(artURL, videoURL string, fallbackBg s.Color, artPx int) {
	if fallbackBg.A == 0 {
		fallbackBg = replayWhite.Alpha(0.10)
	}
	ui.Box().Style(
		s.Width(s.Fill), s.Height(s.Fill),
		s.Background(fallbackBg),
		s.Overflow(s.Clip),
		s.Align(s.Center), s.Justify(s.Center),
	).Children(func() {
		if artURL != "" && a.Art != nil {
			sig, rel := a.holdArt(artURL, artPx)
			if rel != nil {
				ui.OnCleanup(rel)
			}
			if sig != nil {
				initialImg := sig.Peek()
				if initialImg == nil {
					initialImg = a.Art.Preview(artURL)
				}
				resolveImg := func() ui.ImageSource {
					if img := sig.Get(); img != nil {
						return img
					}
					if a.Art != nil {
						if prev := a.Art.Preview(artURL); prev != nil {
							return prev
						}
					}
					return initialImg
				}
				// When already resident in a.Art (pre-held at overlay scope),
				// mount ui.Image directly so frame 0 paints real pixels with
				// zero 1-frame blank placeholder flash.
				if initialImg != nil {
					ui.Image(resolveImg).Fit(ui.Cover).Style(
						s.Position(s.Absolute), s.Top(0), s.Left(0),
						s.Width(s.Fill), s.Height(s.Fill),
					)
				} else {
					ui.Show(func() bool { return resolveImg() != nil }, func() {
						ui.Image(resolveImg).Fit(ui.Cover).Style(
							s.Position(s.Absolute), s.Top(0), s.Left(0),
							s.Width(s.Fill), s.Height(s.Fill),
						)
					})
				}
			}
		} else {
			ui.Icon(icReplay).Style(s.FontSize(42), s.TextColor(replayWhite.Alpha(0.24)))
		}

		if videoURL != "" && a.Motion != nil && !a.NoMotion {
			ui.DynamicOn(func() *ui.VideoPlayer {
				return a.motionPlayer(videoURL)
			}, func(p *ui.VideoPlayer) {
				if p == nil {
					return
				}
				if rel := a.holdMotion(p); rel != nil {
					ui.OnCleanup(rel)
				}
				ui.Video(p).Fit(ui.Cover).Style(
					s.Position(s.Absolute), s.Top(0), s.Left(0),
					s.Width(s.Fill), s.Height(s.Fill),
					ui.LiveOpacity(func() float32 {
						if p.IsPlaying() && p.Ready() && p.Err() == nil {
							return 1
						}
						return 0
					}),
				)
			})
		}
	})
}

func (a *App) replayMilestoneBadgeArt(m client.ReplayMilestone, size float32) {
	artURL := cmp.Or(strings.TrimSpace(m.ArtworkDarkURL), strings.TrimSpace(m.ArtworkLightURL))
	fallbackImg := a.peekArtOrPreview(artURL, 128)
	ui.Box().Style(
		s.Width(size), s.Height(size), s.NoShrink(true),
		s.Radius(radiusTile), s.Overflow(s.Clip),
		s.Background(replayWhite.Alpha(0.14)),
		s.BorderWidth(1), s.BorderColor(replayWhite.Alpha(0.18)),
		s.Align(s.Center), s.Justify(s.Center),
	).Children(func() {
		ui.Icon(icReplay).Style(s.FontSize(size*0.38), s.TextColor(replayWhite.Alpha(0.84)))
		if artURL != "" {
			ui.Box().Style(s.Position(s.Absolute), s.Top(0), s.Left(0)).Children(func() {
				widgets.ShowCover(func() widgets.Cover {
					return widgets.Cover{
						Image:           fallbackImg,
						ArtTemplate:     artURL,
						ArtPx:           128,
						HoldArt:         a.holdArt,
						ArtKey:          artKey,
						UpdateArtSource: a.updateArtSource,
						EntityKey:       "replay-hl-ms:" + m.ID,
						Placeholder:     s.Transparent,
						Size:            size,
						Radius:          radiusTile,
						Color:           1,
					}
				})
			})
		}
	})
}

// renderReplaySplitEditorial lays out a full-bleed left media pane (44% wide,
// full card height on desktop; top 200px banner on narrow screens) paired with
// a right editorial story & ledger pane (56% wide).
func (a *App) renderReplaySplitEditorial(wide bool, mediaPane func(), rightPane func()) {
	if wide {
		ui.Row().Style(s.Width(s.Fill), s.Height(s.Fill), s.Align(s.Stretch)).Children(func() {
			ui.Box().Style(
				s.Width(s.Percent(44)), s.Height(s.Fill), s.NoShrink(true), s.Overflow(s.Clip),
			).Children(func() {
				mediaPane()
				ui.Box().PassThrough(true).AccessHidden(true).Style(
					s.Position(s.Absolute), s.Top(0), s.Bottom(0), s.Right(0), s.Width(1),
					s.Background(replayWhite.Alpha(0.12)),
				)
			})
			ui.Column().Style(
				s.Grow(1), s.MinWidth(0), s.Height(s.Fill),
				s.Padding(26, 34, 26, 34),
				s.Justify(s.SpaceBetween), s.Gap(14),
			).Children(rightPane)
		})
		return
	}
	ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
		ui.Box().Style(
			s.Width(s.Fill), s.Height(196), s.NoShrink(true), s.Overflow(s.Clip),
		).Children(func() {
			mediaPane()
			ui.Box().PassThrough(true).AccessHidden(true).Style(
				s.Position(s.Absolute), s.Left(0), s.Right(0), s.Bottom(0), s.Height(1),
				s.Background(replayWhite.Alpha(0.12)),
			)
		})
		ui.Column().Style(
			s.Width(s.Fill), s.Grow(1), s.MinHeight(0),
			s.Padding(18, 22, 20, 22),
			s.Justify(s.SpaceBetween), s.Gap(10),
		).Children(rightPane)
	})
}

// ---------------------------------------------------------------------------
// Slide 1 — Cover (2026)
// ---------------------------------------------------------------------------

func (a *App) renderSlideCover(sl replayHighlightSlide, wide bool) {
	type coverMetric struct {
		label string
		value string
		unit  string
	}
	var metrics []coverMetric
	if sl.TotalMinutes > 0 {
		metrics = append(metrics, coverMetric{
			label: locales.ReplayKpiMinutes(),
			value: replayHighlightFormatInt(sl.TotalMinutes),
			unit:  locales.ReplayUnitMin(),
		})
	}
	if sl.UniqueSongs > 0 {
		metrics = append(metrics, coverMetric{
			label: locales.ReplayKpiSongs(),
			value: replayHighlightFormatInt(sl.UniqueSongs),
		})
	}
	if sl.UniqueArtists > 0 {
		metrics = append(metrics, coverMetric{
			label: locales.ReplayKpiArtists(),
			value: replayHighlightFormatInt(sl.UniqueArtists),
		})
	}
	if sl.StreakDays > 0 {
		metrics = append(metrics, coverMetric{
			label: locales.ReplayKpiStreak(),
			value: replayHighlightFormatInt(sl.StreakDays),
			unit:  locales.ReplayUnitDays(),
		})
	} else if sl.UniqueAlbums > 0 {
		metrics = append(metrics, coverMetric{
			label: locales.ReplayKpiAlbums(),
			value: replayHighlightFormatInt(sl.UniqueAlbums),
		})
	} else if sl.AchievedCount > 0 {
		metrics = append(metrics, coverMetric{
			label: locales.ReplayKpiMilestones(),
			value: replayHighlightFormatInt(sl.AchievedCount),
		})
	}

	renderMetricsGrid := func() {
		if len(metrics) == 0 {
			return
		}
		renderPair := func(pair []coverMetric) {
			ui.Row().Style(s.Width(s.Fill), s.Gap(20)).Children(func() {
				for _, m := range pair {
					ui.Column().Style(s.Grow(1), s.Basis(0), s.MinWidth(0), s.Gap(3)).Children(func() {
						replaySlideEyebrow(m.label, replayWhite.Alpha(0.62))
						ui.Row().Style(s.Align(s.Baseline), s.Gap(5)).Children(func() {
							ui.Text(m.value).Style(
								s.FontSize(24), s.FontWeight(800), s.FontFeatures("tnum"),
								s.LetterSpacing(-0.5), s.TextColor(replayWhite), s.SingleLine(true),
							)
							if m.unit != "" {
								ui.Text(m.unit).Style(
									s.FontSize(12.5), s.FontWeight(600),
									s.TextColor(replayWhite.Alpha(0.72)), s.SingleLine(true),
								)
							}
						})
					})
				}
			})
		}
		ui.Column().Style(s.Width(s.Fill), s.Gap(16)).Children(func() {
			if len(metrics) >= 2 {
				renderPair(metrics[:2])
			} else {
				renderPair(metrics)
			}
			if len(metrics) > 2 {
				renderPair(metrics[2:])
			}
		})
	}

	renderCue := func() {
		ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
			ui.Icon(icChevron).Style(s.FontSize(13), s.TextColor(replayWhite.Alpha(0.72)))
			ui.Text(locales.ReplayReelCoverHint()).Style(
				s.FontSize(12.5), s.FontWeight(600), s.TextColor(replayWhite.Alpha(0.74)),
				s.SingleLine(true), s.Ellipsis("…"),
			)
		})
	}

	if wide {
		ui.Row().Style(s.Width(s.Fill), s.Height(s.Fill), s.Align(s.Stretch)).Children(func() {
			// Left 46%: Lush staggered 3-cover editorial collage.
			ui.Box().Style(
				s.Width(s.Percent(46)), s.Height(s.Fill), s.NoShrink(true),
				s.Align(s.Center), s.Justify(s.Center),
			).Children(func() {
				if len(sl.CoverArtworks) >= 3 {
					ui.Box().Style(s.Width(356), s.Height(432)).Children(func() {
						// Upper-left flanking cover (148×148).
						ui.Box().Style(s.Position(s.Absolute), s.Top(16), s.Left(12)).Children(func() {
							widgets.ShowSoftShadowStatic(widgets.SoftShadow{
								Radius: radiusCover, OffsetY: 8, Blur: 22, Color: s.RGBA(0, 0, 0, 0.38),
							})
							a.replaySlideArtwork(sl.CoverArtworks[1], "", 148, radiusCover, replayWhite.Alpha(0.14))
						})
						// Lower-right flanking cover (148×148).
						ui.Box().Style(s.Position(s.Absolute), s.Bottom(16), s.Right(12)).Children(func() {
							widgets.ShowSoftShadowStatic(widgets.SoftShadow{
								Radius: radiusCover, OffsetY: 8, Blur: 22, Color: s.RGBA(0, 0, 0, 0.38),
							})
							a.replaySlideArtwork(sl.CoverArtworks[2], "", 148, radiusCover, replayWhite.Alpha(0.14))
						})
						// Front-center hero cover (196×196).
						ui.Box().Style(s.Position(s.Absolute), s.Top(118), s.Left(80)).Children(func() {
							widgets.ShowSoftShadowStatic(widgets.SoftShadow{
								Radius: radiusCover, OffsetY: 12, Blur: 28, Color: s.RGBA(0, 0, 0, 0.48),
							})
							a.replaySlideArtwork(sl.CoverArtworks[0], "", 196, radiusCover, replayWhite.Alpha(0.16))
						})
					})
				} else if len(sl.CoverArtworks) > 0 {
					ui.Row().Style(s.Align(s.Center), s.Justify(s.Center), s.Gap(14)).Children(func() {
						for i, u := range sl.CoverArtworks {
							sz := float32(160)
							if i == 0 {
								sz = 190
							}
							a.replaySlideArtwork(u, "", sz, radiusCover, replayWhite.Alpha(0.16))
						}
					})
				} else {
					ui.Icon(icReplay).Style(s.FontSize(72), s.TextColor(replayWhite.Alpha(0.26)))
				}
			})

			// Right 54%: Tightly balanced editorial hero + Top Trio + 2×2 metrics,
			// vertically centered above the bottom-anchored scroll cue (zero vertical void).
			trioLine := strings.Join(sl.CoverTrio, " · ")
			moodTags := sl.EditorialTags
			if len(moodTags) > 3 {
				moodTags = moodTags[:3]
			}
			moodLine := formatReplayEditorialTags(moodTags, locales.Current())

			ui.Column().Style(
				s.Grow(1), s.MinWidth(0), s.Height(s.Fill),
				s.Padding(36, 42, 32, 16),
				s.Gap(14),
			).Children(func() {
				ui.Column().Style(
					s.Width(s.Fill), s.Grow(1), s.Justify(s.Center), s.Gap(20),
				).Children(func() {
					ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
						ui.Row().Style(s.Align(s.Center), s.Gap(7)).Children(func() {
							ui.Icon(icReplay).Style(s.FontSize(15), s.TextColor(replayWhite.Alpha(0.86)))
							kicker := locales.ReplayReelCoverKicker()
							if !isCJK() {
								kicker = strings.ToUpper(kicker)
							}
							ui.Text(kicker).Style(
								s.FontSize(12.5), s.FontWeight(700), s.LetterSpacing(1.6),
								s.TextColor(replayWhite.Alpha(0.84)), s.SingleLine(true),
							)
						})
						// Crisp monumental year numeral — ZERO offset ghost duplicate.
						ui.Text(sl.YearLabel).Style(
							s.FontSize(88), s.FontWeight(800), s.LetterSpacing(-3), s.LineHeight(0.95),
							s.FontFeatures("tnum"), s.TextColor(replayWhite), s.SingleLine(true),
						)
						if trioLine != "" {
							ui.Text(trioLine).Style(
								s.FontSize(14.5), s.FontWeight(600), s.TextColor(replayWhite.Alpha(0.84)),
								s.SingleLine(true), s.Ellipsis("…"),
							)
						} else if sl.PeriodName != "" && !strings.EqualFold(sl.PeriodName, sl.YearLabel) {
							ui.Text(sl.PeriodName).Style(
								s.FontSize(15), s.FontWeight(600), s.TextColor(replayWhite.Alpha(0.76)),
								s.SingleLine(true), s.Ellipsis("…"),
							)
						}
						if moodLine != "" {
							ui.Text(moodLine).Style(
								s.FontSize(12.5), s.FontWeight(600), s.TextColor(replayWhite.Alpha(0.64)),
								s.SingleLine(true), s.Ellipsis("…"),
							)
						}
					})

					if len(metrics) > 0 {
						ui.Column().Style(s.Width(s.Fill), s.Gap(18)).Children(func() {
							replaySlideHairline()
							renderMetricsGrid()
						})
					}
				})

				ui.Box().Style(s.NoShrink(true)).Children(renderCue)
			})
		})
		return
	}

	// Narrow responsive layout.
	ui.Column().Style(
		s.Width(s.Fill), s.Height(s.Fill), s.Padding(28, 24, 24, 24),
		s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(16),
	).Children(func() {
		if len(sl.CoverArtworks) > 0 {
			ui.Row().Style(s.Align(s.Center), s.Justify(s.Center), s.Gap(12)).Children(func() {
				for i, u := range sl.CoverArtworks {
					sz := float32(96)
					if i == 0 {
						sz = 116
					}
					a.replaySlideArtwork(u, "", sz, radiusCover, replayWhite.Alpha(0.16))
				}
			})
		}
		ui.Column().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
			ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
				ui.Icon(icReplay).Style(s.FontSize(15), s.TextColor(replayWhite.Alpha(0.86)))
				ui.Text(locales.ReplayReelCoverKicker()).Style(
					s.FontSize(12.5), s.FontWeight(700), s.LetterSpacing(1.4),
					s.TextColor(replayWhite.Alpha(0.84)), s.SingleLine(true),
				)
			})
			ui.Text(sl.YearLabel).Style(
				s.FontSize(76), s.FontWeight(800), s.LetterSpacing(-2.5), s.LineHeight(0.95),
				s.FontFeatures("tnum"), s.TextColor(replayWhite), s.SingleLine(true),
			)
		})
		if len(metrics) > 0 {
			ui.Column().Style(s.Width(s.Fill), s.Gap(12)).Children(func() {
				replaySlideHairline()
				renderMetricsGrid()
			})
		}
		renderCue()
	})
}

// ---------------------------------------------------------------------------
// Slide 2 — Intro Summary
// ---------------------------------------------------------------------------

func (a *App) renderSlideIntro(period *client.ReplayPeriod, sl replayHighlightSlide, idx, total int, wide bool) {
	fmtMin := replayHighlightFormatInt(sl.TotalMinutes)
	fmtDaily := replayHighlightFormatInt(sl.DailyMinutes)
	hours := (sl.TotalMinutes + 30) / 60
	var stops [3]s.Color
	if period != nil {
		stops = replayPaletteStops(period.ID, period.Year, true)
	} else {
		stops = replayPaletteStops(a.replay.periodID, 0, true)
	}

	renderProportionalGenreBar := func() {
		if len(sl.GenreBars) == 0 {
			return
		}
		hasShare := false
		for _, g := range sl.GenreBars {
			if g.Share > 0 {
				hasShare = true
				break
			}
		}
		segs := make([]float32, len(sl.GenreBars))
		var usedPct float32
		if hasShare {
			for i, g := range sl.GenreBars {
				pct := max(float32(2), g.Share)
				segs[i] = pct
				usedPct += pct
			}
			if usedPct > 100 {
				scale := 100 / usedPct
				for i := range segs {
					segs[i] *= scale
				}
				usedPct = 100
			}
		} else {
			var sum float32
			for _, g := range sl.GenreBars {
				sum += g.Ratio
			}
			if sum <= 0 {
				return
			}
			for i, g := range sl.GenreBars {
				segs[i] = max(float32(8), g.Ratio*100/sum)
			}
			usedPct = 100
		}
		remPct := max(float32(0), 100-usedPct)

		barColors := [3]s.Color{stops[0], stops[1], stops[2]}
		ui.Column().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
			// Frameless continuous proportional bar truthful to 100% (U-11):
			// top 3 genres fill their true share (e.g. 43%+42%+7% = 92%) and
			// any remaining share renders as a subtle muted trailing track.
			ui.Row().Style(
				s.Width(s.Fill), s.Height(8), s.Radius(radiusFull),
				s.Background(replayWhite.Alpha(0.08)), s.Overflow(s.Clip), s.Gap(2),
			).Children(func() {
				for i, seg := range segs {
					ui.Box().Style(
						s.Grow(seg), s.Basis(0), s.Height(s.Fill),
						s.Background(barColors[i%len(barColors)]),
					)
				}
				if remPct > 0.5 {
					ui.Box().Style(
						s.Grow(remPct), s.Basis(0), s.Height(s.Fill),
						s.Background(replayWhite.Alpha(0.16)),
					)
				}
			})
			ui.Row().Style(s.Width(s.Fill), s.Gap(14), s.Align(s.Center), s.Wrap(true)).Children(func() {
				for i, g := range sl.GenreBars {
					ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
						ui.Box().Style(
							s.Width(7), s.Height(7), s.Radius(radiusFull), s.NoShrink(true),
							s.Background(barColors[i%len(barColors)]),
						)
						lbl := g.Name
						if g.Share >= 1 {
							lbl = fmt.Sprintf("%s %.0f%%", g.Name, g.Share)
						}
						ui.Text(lbl).Style(
							s.FontSize(12), s.FontWeight(600), s.FontFeatures("tnum"),
							s.TextColor(replayWhite.Alpha(0.84)), s.SingleLine(true),
						)
					})
				}
			})
		})
	}

	renderLeft := func() {
		ui.Column().Style(s.Width(s.Fill), s.Gap(18), s.Justify(s.Center)).Children(func() {
			ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
				replaySlideEyebrow(locales.ReplayReelIntroTitle(), s.Color{})
				numSize := float32(60)
				if !wide {
					numSize = 48
				}
				ui.Row().Style(s.Align(s.Baseline), s.Gap(8)).Children(func() {
					ui.Text(fmtMin).Style(
						s.FontSize(numSize), s.FontWeight(800), s.LetterSpacing(-1.8), s.LineHeight(1.0),
						s.FontFeatures("tnum"), s.TextColor(replayWhite), s.SingleLine(true),
					)
					ui.Text(locales.ReplayUnitMin()).Style(
						s.FontSize(20), s.FontWeight(700), s.TextColor(replayWhite.Alpha(0.78)),
						s.SingleLine(true),
					)
				})
				sub := fmt.Sprintf("≈ %s %s · %s %s %s",
					replayHighlightFormatInt(hours), locales.ReplayUnitHr(),
					locales.ReplayKpiDailyAvg(), fmtDaily, locales.ReplayUnitMin(),
				)
				ui.Text(sub).Style(
					s.FontSize(13.5), s.FontWeight(600), s.FontFeatures("tnum"),
					s.TextColor(replayWhite.Alpha(0.80)), s.SingleLine(true), s.Ellipsis("…"),
				)
			})

			if len(sl.GenreBars) > 0 {
				replaySlideHairline()
				renderProportionalGenreBar()
			}

			if sl.MoodTag != "" {
				moodText := formatReplayEditorialTag(sl.MoodTag, locales.Current())
				ui.Text(moodText).Style(
					s.FontSize(13), s.FontWeight(600), s.TextColor(replayWhite.Alpha(0.72)),
					s.SingleLine(true), s.Ellipsis("…"),
				)
			}
		})
	}

	renderRight := func() {
		portraitSz := float32(68)
		if !wide {
			portraitSz = 50
		}
		ui.Column().Style(s.Width(s.Fill), s.Gap(16), s.Justify(s.Center)).Children(func() {
			if sl.PrimaryName != "" {
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(14)).Children(func() {
					a.replaySlideArtwork(sl.ArtworkURL, "", portraitSz, radiusFull, replayWhite.Alpha(0.14))
					ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(3)).Children(func() {
						replaySlideEyebrow(locales.ReplayReelTopArtistTitle(), replayWhite.Alpha(0.66))
						ui.Text(sl.PrimaryName).Style(
							displayStyleFor(sl.PrimaryName, 22), s.TextColor(replayWhite),
							s.SingleLine(true), s.Ellipsis("…"),
						)
						if sl.Minutes > 0 {
							ui.Text(replayFormatMinutes(sl.Minutes)).Style(
								s.FontSize(13), s.FontWeight(600), s.FontFeatures("tnum"),
								s.TextColor(replayWhite.Alpha(0.76)), s.SingleLine(true),
							)
						}
					})
				})
			}

			if sl.AllTimeArtist != nil && strings.TrimSpace(sl.AllTimeArtist.Item.Name) != "" {
				if sl.PrimaryName != "" {
					replaySlideHairline()
				}
				atName := strings.TrimSpace(sl.AllTimeArtist.Item.Name)
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(14)).Children(func() {
					a.replaySlideArtwork(replayMediaArtwork(sl.AllTimeArtist.Item), "", portraitSz, radiusFull, replayWhite.Alpha(0.14))
					ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(3)).Children(func() {
						replaySlideEyebrow(locales.ReplayAllTime()+" #1", replayGoldText)
						ui.Text(atName).Style(
							displayStyleFor(atName, 20), s.TextColor(replayWhite),
							s.SingleLine(true), s.Ellipsis("…"),
						)
						if sl.AllTimeArtist.ListenTimeInMinutes > 0 {
							ui.Text(replayFormatMinutes(sl.AllTimeArtist.ListenTimeInMinutes)).Style(
								s.FontSize(13), s.FontWeight(600), s.FontFeatures("tnum"),
								s.TextColor(replayWhite.Alpha(0.76)), s.SingleLine(true),
							)
						}
					})
				})
			}

			if len(sl.TopGenreNames) > 0 {
				replaySlideHairline()
				ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
					replaySlideEyebrow(locales.ReplaySectionTopGenres(), replayWhite.Alpha(0.66))
					ui.Text(strings.Join(sl.TopGenreNames, " · ")).Style(
						displayStyleFor(sl.TopGenreNames[0], 19), s.TextColor(replayWhite),
						s.SingleLine(true), s.Ellipsis("…"),
					)
				})
			}
		})
	}

	padY, padX := float32(28), float32(36)
	if !wide {
		padY, padX = 22, 24
	}
	ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Padding(padY, padX, padY, padX), s.Gap(20)).Children(func() {
		renderReplaySlideHeader(sl.YearLabel, idx, total)
		if wide {
			ui.Row().Style(s.Width(s.Fill), s.Grow(1), s.Gap(32), s.Align(s.Stretch)).Children(func() {
				ui.Column().Style(s.Width(s.Percent(52)), s.Justify(s.Center)).Children(renderLeft)
				replaySlideVerticalHairline()
				ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Justify(s.Center)).Children(renderRight)
			})
		} else {
			ui.Column().Style(s.Width(s.Fill), s.Grow(1), s.Justify(s.SpaceBetween), s.Gap(16)).Children(func() {
				renderLeft()
				replaySlideHairline()
				renderRight()
			})
		}
	})
}

// ---------------------------------------------------------------------------
// Slide 3 — Top Artist
// ---------------------------------------------------------------------------

func (a *App) renderSlideTopArtist(sl replayHighlightSlide, idx, total int, wide bool) {
	fallbackBg := s.RGB(sl.FallbackRGB[0], sl.FallbackRGB[1], sl.FallbackRGB[2]).Alpha(0.32)
	a.renderReplaySplitEditorial(wide, func() {
		a.replayFullBleedMedia(sl.ArtworkURL, sl.MotionVideoURL, fallbackBg, 720)
	}, func() {
		renderReplaySlideHeader(sl.YearLabel, idx, total)

		ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
			replaySlideEyebrow(locales.ReplayReelTopArtistTitle(), s.Color{})
			titleSize := float32(38)
			if !wide {
				titleSize = 28
			}
			ui.Text(sl.PrimaryName).Style(
				displayStyleFor(sl.PrimaryName, titleSize), s.TextColor(replayWhite),
				s.SingleLine(true), s.Ellipsis("…"),
			)
			fmtMin := replayHighlightFormatInt(sl.Minutes)
			sub := replayFormatMinutes(sl.Minutes)
			if sl.UniqueCount > 0 {
				sub = locales.ReplayReelTopArtistSub(fmtMin, sl.UniqueCount)
			}
			ui.Text(sub).Style(
				s.FontSize(13.5), s.FontWeight(600), s.FontFeatures("tnum"),
				s.TextColor(replayWhite.Alpha(0.84)), s.SingleLine(true), s.Ellipsis("…"),
			)
			if sl.FirstYear > 0 || sl.TopArtistBadge != "" {
				ui.Row().Style(s.Align(s.Center), s.Gap(8), s.Wrap(true)).Children(func() {
					if sl.FirstYear > 0 {
						ui.Text(locales.ReplayInsightFirstHeard(strconv.Itoa(sl.FirstYear))).Style(
							s.FontSize(12.5), s.FontWeight(500), s.TextColor(replayWhite.Alpha(0.72)),
							s.SingleLine(true),
						)
					}
					if sl.FirstYear > 0 && sl.TopArtistBadge != "" {
						ui.Text("·").Style(s.FontSize(12), s.TextColor(replayWhite.Alpha(0.45)))
					}
					if sl.TopArtistBadge != "" {
						ui.Text(sl.TopArtistBadge).Style(
							s.FontSize(12.5), s.FontWeight(700), s.FontFeatures("tnum"),
							s.TextColor(replayGoldText), s.SingleLine(true),
						)
					}
				})
			}
		})

		if len(sl.MiniList) > 1 {
			ui.Column().Style(s.Width(s.Fill), s.Gap(12)).Children(func() {
				replaySlideHairline()
				a.renderReplayMiniLadder(sl.MiniList, radiusFull, false)
			})
		} else {
			ui.Box().Style(s.Height(1))
		}
	})
}

// ---------------------------------------------------------------------------
// Slide 4 — Monthly Top Artists (4×3 Dense Visual Tile Grid)
// ---------------------------------------------------------------------------

func (a *App) renderSlideMonthlyArtists(period *client.ReplayPeriod, sl replayHighlightSlide, idx, total int, wide bool) {
	var stops [3]s.Color
	if period != nil {
		stops = replayPaletteStops(period.ID, period.Year, true)
	} else {
		stops = replayPaletteStops(a.replay.periodID, 0, true)
	}
	maxMonthMin := 0
	for _, it := range sl.MonthlyArtists {
		if it.Minutes > maxMonthMin {
			maxMonthMin = it.Minutes
		}
	}

	padY, padX := float32(26), float32(34)
	if !wide {
		padY, padX = 20, 22
	}
	ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Padding(padY, padX, padY, padX), s.Gap(12)).Children(func() {
		renderReplaySlideHeader(sl.YearLabel, idx, total)

		ui.Row().Style(s.Width(s.Fill), s.Align(s.Baseline), s.Justify(s.SpaceBetween), s.Gap(12)).Children(func() {
			heading := locales.ReplayReelMonthlyArtistsTitle()
			if sl.YearLabel != "" {
				heading = sl.YearLabel + " " + heading
			}
			titleSz := float32(24)
			if !wide {
				titleSz = 20
			}
			ui.Text(heading).Style(
				displayStyleFor(heading, titleSz), s.TextColor(replayWhite),
				s.SingleLine(true), s.Ellipsis("…"), s.Shrink(1), s.MinWidth(0),
			)
			ui.Text(locales.ReplayCountMonths(len(sl.MonthlyArtists))).Style(
				s.FontSize(12.5), s.FontWeight(600), s.FontFeatures("tnum"),
				s.TextColor(replayWhite.Alpha(0.68)), s.SingleLine(true), s.NoShrink(true),
			)
		})

		replaySlideHairline()

		if wide {
			// 4-column × 3-row tightly proportioned spark-grid (no vertical Grow stretch).
			const cols = 4
			rows := (len(sl.MonthlyArtists) + cols - 1) / cols
			ui.Column().Style(s.Width(s.Fill), s.Grow(1), s.Justify(s.Center), s.Gap(10)).Children(func() {
				for r := 0; r < rows; r++ {
					ui.Row().Style(s.Width(s.Fill), s.Gap(10), s.Align(s.Stretch)).Children(func() {
						for col := 0; col < cols; col++ {
							i := r*cols + col
							if i >= len(sl.MonthlyArtists) {
								ui.Box().Style(s.Grow(1), s.Basis(0), s.MinWidth(0))
								continue
							}
							it := sl.MonthlyArtists[i]
							isPeak := maxMonthMin > 0 && it.Minutes == maxMonthMin
							pct := float32(0)
							if maxMonthMin > 0 && it.Minutes > 0 {
								pct = min(float32(100), max(float32(4), float32(it.Minutes)*100/float32(maxMonthMin)))
							}
							barFill := stops[0].Alpha(0.82)
							if isPeak {
								barFill = stops[0]
							}
							ui.Box().Style(
								s.Grow(1), s.Basis(0), s.MinWidth(0), s.Height(118),
								s.Radius(radiusTile),
								s.Background(replayWhite.Alpha(0.08)),
								s.BorderWidth(1), s.BorderColor(replayWhite.Alpha(0.12)),
							).Children(func() {
								ui.Column().Style(
									s.Width(s.Fill), s.Height(s.Fill),
									s.Padding(14, 14), s.Justify(s.SpaceBetween), s.Gap(10),
								).Children(func() {
									ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(11)).Children(func() {
										a.replaySlideArtwork(it.ArtworkURL, "", 44, radiusFull, replayWhite.Alpha(0.14))
										ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(3)).Children(func() {
											ui.Text(replayHighlightMonthName(it.Month, true)).Style(
												s.FontSize(11), s.FontWeight(700), s.FontFeatures("tnum"),
												s.TextColor(replayWhite.Alpha(0.66)), s.SingleLine(true),
											)
											ui.Text(it.ArtistName).Style(
												s.FontSize(13.5), s.FontWeight(700), s.TextColor(replayWhite),
												s.SingleLine(true), s.Ellipsis("…"),
											)
										})
									})
									if maxMonthMin > 0 {
										ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
											ui.Row().Style(s.Width(s.Fill), s.Align(s.Baseline), s.Justify(s.SpaceBetween), s.Gap(6)).Children(func() {
												minLbl := "—"
												if it.Minutes > 0 {
													minLbl = replayFormatMinutes(it.Minutes)
												}
												ui.Text(minLbl).Style(
													s.FontSize(11.5), s.FontWeight(600), s.FontFeatures("tnum"),
													s.TextColor(replayWhite.Alpha(0.84)), s.SingleLine(true), s.Ellipsis("…"),
													s.Shrink(1), s.MinWidth(0),
												)
												pctCol := replayWhite.Alpha(0.58)
												if isPeak {
													pctCol = replayWhite.Alpha(0.92)
												}
												ui.Text(fmt.Sprintf("%.0f%%", pct)).Style(
													s.FontSize(11), s.FontWeight(700), s.FontFeatures("tnum"),
													s.TextColor(pctCol), s.SingleLine(true), s.NoShrink(true),
												)
											})
											// Crisp continuous proportional spark-bar vs peak month (U-11).
											ui.Box().Style(
												s.Width(s.Fill), s.Height(4), s.Radius(radiusFull),
												s.Background(replayWhite.Alpha(0.14)), s.Overflow(s.Clip),
											).Children(func() {
												if pct > 0 {
													ui.Box().Style(
														s.Width(s.Percent(pct)), s.Height(s.Fill),
														s.Radius(radiusFull), s.Background(barFill),
													)
												}
											})
										})
									}
								})
							})
						}
					})
				}
			})
		} else {
			// Compact 2-column grid for narrow screens.
			half := (len(sl.MonthlyArtists) + 1) / 2
			ui.Row().Style(s.Width(s.Fill), s.Grow(1), s.Gap(12)).Children(func() {
				renderCol := func(items []replayMonthlyArtistItem) {
					ui.Column().Style(s.Grow(1), s.Basis(0), s.MinWidth(0), s.Gap(8)).Children(func() {
						for _, it := range items {
							pct := float32(0)
							if maxMonthMin > 0 && it.Minutes > 0 {
								pct = min(float32(100), max(float32(4), float32(it.Minutes)*100/float32(maxMonthMin)))
							}
							ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
								ui.Text(replayHighlightMonthName(it.Month, true)).Style(
									s.Width(28), s.NoShrink(true),
									s.FontSize(11), s.FontWeight(700), s.FontFeatures("tnum"),
									s.TextColor(replayWhite.Alpha(0.64)), s.SingleLine(true),
								)
								a.replaySlideArtwork(it.ArtworkURL, "", 28, radiusFull, replayWhite.Alpha(0.14))
								ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(3)).Children(func() {
									ui.Text(it.ArtistName).Style(
										s.FontSize(12.5), s.FontWeight(600), s.TextColor(replayWhite),
										s.SingleLine(true), s.Ellipsis("…"),
									)
									if it.Minutes > 0 {
										ui.Text(replayFormatMinutes(it.Minutes)).Style(
											s.FontSize(10.5), s.FontWeight(500), s.FontFeatures("tnum"),
											s.TextColor(replayWhite.Alpha(0.68)), s.SingleLine(true),
										)
									}
									if pct > 0 {
										ui.Box().Style(
											s.Width(s.Fill), s.Height(3), s.Radius(radiusFull),
											s.Background(replayWhite.Alpha(0.14)), s.Overflow(s.Clip),
										).Children(func() {
											ui.Box().Style(
												s.Width(s.Percent(pct)), s.Height(s.Fill),
												s.Radius(radiusFull), s.Background(stops[0].Alpha(0.84)),
											)
										})
									}
								})
							})
						}
					})
				}
				renderCol(sl.MonthlyArtists[:half])
				if half < len(sl.MonthlyArtists) {
					renderCol(sl.MonthlyArtists[half:])
				}
			})
		}
	})
}

// ---------------------------------------------------------------------------
// Slide 5 — Top 100 / 500 / 1000 Listener
// ---------------------------------------------------------------------------

func (a *App) renderSlideTopListener(sl replayHighlightSlide, idx, total int, wide bool) {
	fallbackBg := s.RGB(sl.FallbackRGB[0], sl.FallbackRGB[1], sl.FallbackRGB[2]).Alpha(0.32)
	a.renderReplaySplitEditorial(wide, func() {
		a.replayFullBleedMedia(sl.ArtworkURL, sl.MotionVideoURL, fallbackBg, 720)
	}, func() {
		renderReplaySlideHeader(sl.YearLabel, idx, total)

		ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
			replaySlideEyebrow(locales.ReplayReelTopListenerTitle(), replayGoldText)
			tierSize := float32(44)
			if !wide {
				tierSize = 32
			}
			ui.Text(sl.ListenerTier).Style(
				displayStyleFor(sl.ListenerTier, tierSize),
				s.FontFeatures("tnum"), s.TextColor(replayGoldText),
				s.SingleLine(true), s.Ellipsis("…"),
			)
			ui.Text(sl.PrimaryName).Style(
				displayStyleFor(sl.PrimaryName, 26), s.TextColor(replayWhite),
				s.SingleLine(true), s.Ellipsis("…"),
			)
			ui.Row().Style(s.Align(s.Center), s.Gap(8), s.Wrap(true)).Children(func() {
				if sl.Minutes > 0 {
					ui.Text(replayFormatMinutes(sl.Minutes)).Style(
						s.FontSize(14), s.FontWeight(600), s.FontFeatures("tnum"),
						s.TextColor(replayWhite.Alpha(0.86)), s.SingleLine(true),
					)
				}
				if sl.Minutes > 0 && sl.ListenerCount > 1 {
					ui.Text("·").Style(s.FontSize(12), s.TextColor(replayWhite.Alpha(0.45)))
				}
				if sl.ListenerCount > 1 {
					ui.Text(locales.ReplayInsightTopListenerTimes(sl.ListenerCount)).Style(
						s.FontSize(13), s.FontWeight(600), s.TextColor(replayWhite.Alpha(0.78)),
						s.SingleLine(true),
					)
				}
			})
			if sl.ListenerHist != "" {
				ui.Text(sl.ListenerHist).Style(
					s.FontSize(13), s.FontWeight(600), s.FontFeatures("tnum"),
					s.TextColor(replayGoldText.Alpha(0.92)), s.SingleLine(true), s.Ellipsis("…"),
				)
			}
		})

		if len(sl.OtherListeners) > 0 {
			ui.Column().Style(s.Width(s.Fill), s.Gap(12)).Children(func() {
				replaySlideHairline()
				a.renderReplayMiniLadder(sl.OtherListeners, radiusFull, true)
			})
		} else {
			ui.Box().Style(s.Height(1))
		}
	})
}

// ---------------------------------------------------------------------------
// Slide 6 — Top Song
// ---------------------------------------------------------------------------

func (a *App) renderSlideTopSong(sl replayHighlightSlide, idx, total int, wide bool) {
	fallbackBg := s.RGB(sl.FallbackRGB[0], sl.FallbackRGB[1], sl.FallbackRGB[2]).Alpha(0.32)
	a.renderReplaySplitEditorial(wide, func() {
		a.replayFullBleedMedia(sl.ArtworkURL, sl.MotionVideoURL, fallbackBg, 720)
	}, func() {
		renderReplaySlideHeader(sl.YearLabel, idx, total)

		ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
			replaySlideEyebrow("#1 "+locales.ReplayReelTopSongTitle(), s.Color{})
			titleSize := float32(34)
			if !wide {
				titleSize = 24
			}
			ui.Text(sl.PrimaryName).Style(
				displayStyleFor(sl.PrimaryName, titleSize), s.TextColor(replayWhite),
				s.SingleLine(true), s.Ellipsis("…"),
			)
			if sl.SecondaryName != "" || (sl.PeakMonth >= 1 && sl.PeakMonth <= 12) {
				var parts []string
				if sl.SecondaryName != "" {
					parts = append(parts, sl.SecondaryName)
				}
				if sl.PeakMonth >= 1 && sl.PeakMonth <= 12 {
					parts = append(parts, locales.ReplayInsightPeakMonth(replayHighlightMonthName(sl.PeakMonth, false)))
				}
				ui.Text(strings.Join(parts, " · ")).Style(
					s.FontSize(14), s.FontWeight(600), s.TextColor(replayWhite.Alpha(0.82)),
					s.SingleLine(true), s.Ellipsis("…"),
				)
			}
			fmtPlays := replayHighlightFormatInt(sl.PlayCount)
			sub := replayFormatPlays(sl.PlayCount)
			if sl.UniqueCount > 0 {
				sub = locales.ReplayReelTopSongSub(fmtPlays, sl.UniqueCount)
			}
			ui.Text(sub).Style(
				s.FontSize(13), s.FontWeight(600), s.FontFeatures("tnum"),
				s.TextColor(replayWhite.Alpha(0.76)), s.SingleLine(true), s.Ellipsis("…"),
			)
		})

		if len(sl.MiniList) > 1 {
			ui.Column().Style(s.Width(s.Fill), s.Gap(12)).Children(func() {
				replaySlideHairline()
				a.renderReplayMiniLadder(sl.MiniList, radiusInner, false)
			})
		} else {
			ui.Box().Style(s.Height(1))
		}
	})
}

// ---------------------------------------------------------------------------
// Slide 7 — Top Album
// ---------------------------------------------------------------------------

func (a *App) renderSlideTopAlbum(sl replayHighlightSlide, idx, total int, wide bool) {
	fallbackBg := s.RGB(sl.FallbackRGB[0], sl.FallbackRGB[1], sl.FallbackRGB[2]).Alpha(0.32)
	a.renderReplaySplitEditorial(wide, func() {
		a.replayFullBleedMedia(sl.ArtworkURL, sl.MotionVideoURL, fallbackBg, 720)
	}, func() {
		renderReplaySlideHeader(sl.YearLabel, idx, total)

		ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
			replaySlideEyebrow("#1 "+locales.ReplayReelTopAlbumTitle(), s.Color{})
			titleSize := float32(34)
			if !wide {
				titleSize = 24
			}
			ui.Text(sl.PrimaryName).Style(
				displayStyleFor(sl.PrimaryName, titleSize), s.TextColor(replayWhite),
				s.SingleLine(true), s.Ellipsis("…"),
			)
			if sl.SecondaryName != "" {
				ui.Text(sl.SecondaryName).Style(
					s.FontSize(14.5), s.FontWeight(600), s.TextColor(replayWhite.Alpha(0.84)),
					s.SingleLine(true), s.Ellipsis("…"),
				)
			}
			fmtMin := replayHighlightFormatInt(sl.Minutes)
			sub := replayFormatMinutes(sl.Minutes)
			if sl.UniqueCount > 0 {
				sub = locales.ReplayReelTopAlbumSub(fmtMin, sl.UniqueCount)
			}
			ui.Text(sub).Style(
				s.FontSize(13), s.FontWeight(600), s.FontFeatures("tnum"),
				s.TextColor(replayWhite.Alpha(0.76)), s.SingleLine(true), s.Ellipsis("…"),
			)
			// Localized loop callout ONLY when TopSong != nil.
			if sl.LoopSongName != "" {
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6), s.Padding(4, 0, 0, 0)).Children(func() {
					ui.Icon(icNote).Style(s.FontSize(13), s.TextColor(replayGoldText), s.NoShrink(true))
					ui.Text(locales.ReplayAlbumOnLoop(sl.LoopSongName)).Style(
						s.FontSize(13), s.FontWeight(600), s.TextColor(replayWhite.Alpha(0.92)),
						s.SingleLine(true), s.Ellipsis("…"), s.Shrink(1), s.MinWidth(0),
					)
				})
			}
		})

		if len(sl.MiniList) > 1 {
			ui.Column().Style(s.Width(s.Fill), s.Gap(12)).Children(func() {
				replaySlideHairline()
				a.renderReplayMiniLadder(sl.MiniList, radiusInner, false)
			})
		} else {
			ui.Box().Style(s.Height(1))
		}
	})
}

// ---------------------------------------------------------------------------
// Slide 8 — Highest Milestones
// ---------------------------------------------------------------------------

func replayMilestoneCategoryLabel(cat string) string {
	switch cat {
	case "minutes":
		return locales.ReplayKpiMinutes()
	case "songs":
		return locales.ReplayKpiSongs()
	case "artists":
		return locales.ReplayKpiArtists()
	case "albums":
		return locales.ReplayKpiAlbums()
	default:
		return cat
	}
}

func (a *App) renderSlideMilestones(sl replayHighlightSlide, idx, total int, wide bool) {
	renderLeft := func() {
		ui.Column().Style(s.Width(s.Fill), s.Gap(16), s.Justify(s.Center)).Children(func() {
			ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
				replaySlideEyebrow(locales.ReplayReelMilestonesTitle(), s.Color{})
				numSize := float32(76)
				if !wide {
					numSize = 54
				}
				ui.Text(replayHighlightFormatInt(sl.AchievedCount)).Style(
					s.FontSize(numSize), s.FontWeight(800), s.LetterSpacing(-2.5), s.LineHeight(0.95),
					s.FontFeatures("tnum"), s.TextColor(replayWhite), s.SingleLine(true),
				)
				sub := locales.ReplayReelMilestonesSub(sl.AchievedCount)
				ui.Text(sub).Style(
					displayStyleFor(sub, 18), s.TextColor(replayWhite.Alpha(0.90)),
					s.SingleLine(true), s.Ellipsis("…"),
				)
			})

			if sl.MilestoneTotal > 0 {
				pct := min(float32(100), max(float32(4), float32(sl.AchievedCount)*100/float32(sl.MilestoneTotal)))
				ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
					ui.Box().Style(
						s.Width(s.Fill), s.Height(7), s.Radius(radiusFull),
						s.Background(replayWhite.Alpha(0.20)), s.Overflow(s.Clip),
					).Children(func() {
						ui.Box().Style(
							s.Width(s.Percent(pct)), s.Height(s.Fill),
							s.Radius(radiusFull), s.Background(replayWhite),
						)
					})
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
						ui.Text(fmt.Sprintf("%d / %d", sl.AchievedCount, sl.MilestoneTotal)).Style(
							s.FontSize(12.5), s.FontWeight(600), s.FontFeatures("tnum"),
							s.TextColor(replayWhite.Alpha(0.78)), s.SingleLine(true),
						)
						ui.Text(fmt.Sprintf("%.0f%%", pct)).Style(
							s.FontSize(12.5), s.FontWeight(700), s.FontFeatures("tnum"),
							s.TextColor(replayWhite), s.SingleLine(true),
						)
					})
				})
			}

			if len(sl.MilestoneBreakdown) > 0 {
				replaySlideHairline()
				ui.Column().Style(s.Width(s.Fill), s.Gap(9)).Children(func() {
					for _, b := range sl.MilestoneBreakdown {
						ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(10)).Children(func() {
							ui.Text(replayMilestoneCategoryLabel(b.Category)).Style(
								s.FontSize(13), s.FontWeight(600), s.TextColor(replayWhite.Alpha(0.76)),
								s.SingleLine(true), s.Ellipsis("…"), s.Shrink(1), s.MinWidth(0),
							)
							ui.Text(fmt.Sprintf("%d / %d", b.Achieved, b.Total)).Style(
								s.FontSize(13), s.FontWeight(700), s.FontFeatures("tnum"),
								s.TextColor(replayWhite), s.SingleLine(true), s.NoShrink(true),
							)
						})
					}
				})
			} else if sl.YearLabel != "" {
				ui.Text(fmt.Sprintf("%s %s", locales.ReplayTitle(), sl.YearLabel)).Style(
					s.FontSize(13), s.FontWeight(600), s.TextColor(replayWhite.Alpha(0.66)),
					s.SingleLine(true),
				)
			}
		})
	}

	renderRight := func() {
		badgeSz := float32(84)
		if !wide {
			badgeSz = 60
		}
		ui.Column().Style(s.Width(s.Fill), s.Gap(18), s.Justify(s.Center)).Children(func() {
			for i, m := range sl.Milestones {
				if i > 0 {
					replaySlideHairline()
				}
				title := replayHighlightMilestoneTitle(m)
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(18)).Children(func() {
					a.replayMilestoneBadgeArt(m, badgeSz)
					ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(4)).Children(func() {
						ui.Text(title).Style(
							displayStyleFor(title, 24), s.FontFeatures("tnum"), s.TextColor(replayWhite),
							s.SingleLine(true), s.Ellipsis("…"),
						)
						if d := strings.TrimSpace(m.DateReached); d != "" {
							ui.Text(locales.ReplayMilestoneReached(d)).Style(
								s.FontSize(13.5), s.FontWeight(600), s.FontFeatures("tnum"),
								s.TextColor(replayWhite.Alpha(0.84)), s.SingleLine(true),
							)
						}
						if m.ListenTimeInMinutes > 0 {
							ui.Text(locales.ReplayKpiMinutes()+" · "+replayFormatMinutes(m.ListenTimeInMinutes)).Style(
								s.FontSize(12.5), s.FontWeight(600), s.FontFeatures("tnum"),
								s.TextColor(replayWhite.Alpha(0.68)), s.SingleLine(true), s.Ellipsis("…"),
							)
						}
					})
				})
			}
		})
	}

	padY, padX := float32(28), float32(36)
	if !wide {
		padY, padX = 22, 24
	}
	ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Padding(padY, padX, padY, padX), s.Gap(20)).Children(func() {
		renderReplaySlideHeader(sl.YearLabel, idx, total)
		if wide {
			ui.Row().Style(s.Width(s.Fill), s.Grow(1), s.Gap(32), s.Align(s.Stretch)).Children(func() {
				ui.Column().Style(s.Width(s.Percent(40)), s.Justify(s.Center)).Children(renderLeft)
				replaySlideVerticalHairline()
				ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Justify(s.Center)).Children(renderRight)
			})
		} else {
			ui.Column().Style(s.Width(s.Fill), s.Grow(1), s.Justify(s.SpaceBetween), s.Gap(14)).Children(func() {
				renderLeft()
				replaySlideHairline()
				renderRight()
			})
		}
	})
}

// ---------------------------------------------------------------------------
// Slide 9 — Longest Streak & Top Genres
// ---------------------------------------------------------------------------

func (a *App) renderSlideStreakGenres(period *client.ReplayPeriod, sl replayHighlightSlide, idx, total int, wide bool) {
	var stops [3]s.Color
	if period != nil {
		stops = replayPaletteStops(period.ID, period.Year, true)
	} else {
		stops = replayPaletteStops(a.replay.periodID, 0, true)
	}

	renderStreak := func() {
		if sl.Streak == nil {
			return
		}
		days := sl.Streak.LengthInDays
		pct := min(float32(100), max(float32(4), float32(days)*100/365))
		ui.Column().Style(s.Width(s.Fill), s.Gap(14), s.Justify(s.Center)).Children(func() {
			replaySlideEyebrow(locales.ReplayKpiStreak(), s.Color{})
			numSize := float32(68)
			if !wide {
				numSize = 50
			}
			ui.Row().Style(s.Align(s.Baseline), s.Gap(8)).Children(func() {
				ui.Text(replayHighlightFormatInt(days)).Style(
					s.FontSize(numSize), s.FontWeight(800), s.LetterSpacing(-2), s.LineHeight(0.95),
					s.FontFeatures("tnum"), s.TextColor(replayWhite), s.SingleLine(true),
				)
				ui.Text(locales.ReplayUnitDays()).Style(
					s.FontSize(22), s.FontWeight(700), s.TextColor(replayWhite.Alpha(0.80)),
					s.SingleLine(true),
				)
			})
			if sl.Streak.StartDate != "" || sl.Streak.EndDate != "" {
				span := strings.TrimSpace(sl.Streak.StartDate)
				if sl.Streak.EndDate != "" {
					span += " – " + strings.TrimSpace(sl.Streak.EndDate)
				}
				ui.Text(span).Style(
					s.FontSize(14), s.FontWeight(600), s.FontFeatures("tnum"),
					s.TextColor(replayWhite.Alpha(0.82)), s.SingleLine(true),
				)
			}
			// Frameless continuous calendar/year progress bar (U-11).
			ui.Column().Style(s.Width(s.Fill), s.Gap(6), s.Padding(4, 0, 0, 0)).Children(func() {
				ui.Box().Style(
					s.Width(s.Fill), s.Height(8), s.Radius(radiusFull),
					s.Background(replayWhite.Alpha(0.18)), s.Overflow(s.Clip),
				).Children(func() {
					ui.Box().Style(
						s.Width(s.Percent(pct)), s.Height(s.Fill),
						s.Radius(radiusFull), s.Background(stops[0]),
					)
				})
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
					ui.Text(fmt.Sprintf("%d / 365", days)).Style(
						s.FontSize(12), s.FontWeight(600), s.FontFeatures("tnum"),
						s.TextColor(replayWhite.Alpha(0.72)), s.SingleLine(true),
					)
					ui.Text(fmt.Sprintf("%.0f%%", pct)).Style(
						s.FontSize(12), s.FontWeight(700), s.FontFeatures("tnum"),
						s.TextColor(replayWhite.Alpha(0.84)), s.SingleLine(true),
					)
				})
			})
		})
	}

	renderGenres := func() {
		if len(sl.GenreBars) == 0 {
			return
		}
		barTints := [5]s.Color{
			stops[0],
			stops[1],
			stops[2],
			replayWhite.Alpha(0.88),
			replayWhite.Alpha(0.70),
		}
		ui.Column().Style(s.Width(s.Fill), s.Gap(13), s.Justify(s.Center)).Children(func() {
			replaySlideEyebrow(locales.ReplaySectionTopGenres(), s.Color{})
			for i, g := range sl.GenreBars {
				ratio := g.Ratio
				ui.Column().Style(s.Width(s.Fill), s.Gap(5)).Children(func() {
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(10)).Children(func() {
						ui.Text(g.Name).Style(
							s.FontSize(14), s.FontWeight(600), s.TextColor(replayWhite),
							s.SingleLine(true), s.Ellipsis("…"), s.Shrink(1), s.MinWidth(0),
						)
						ui.Row().Style(s.Align(s.Center), s.Gap(8), s.NoShrink(true)).Children(func() {
							if g.Minutes > 0 {
								ui.Text(replayFormatMinutes(g.Minutes)).Style(
									s.FontSize(12), s.FontWeight(600), s.FontFeatures("tnum"),
									s.TextColor(replayWhite.Alpha(0.74)), s.SingleLine(true),
								)
							}
							if g.Share >= 0.1 {
								ui.Text(fmt.Sprintf("%.1f%%", g.Share)).Style(
									s.Width(42), s.TextAlign(s.End),
									s.FontSize(12), s.FontWeight(700), s.FontFeatures("tnum"),
									s.TextColor(replayWhite.Alpha(0.92)), s.SingleLine(true),
								)
							}
						})
					})
					// Frameless continuous proportional bar truthful to 100% share (U-11).
					pct := ratio * 100
					if g.Share > 0 {
						pct = min(float32(100), max(float32(2), g.Share))
					}
					ui.Box().Style(
						s.Width(s.Fill), s.Height(6), s.Radius(radiusFull),
						s.Background(replayWhite.Alpha(0.18)), s.Overflow(s.Clip),
					).Children(func() {
						ui.Box().Style(
							s.Width(s.Percent(pct)), s.Height(s.Fill),
							s.Radius(radiusFull), s.Background(barTints[i%len(barTints)]),
						)
					})
				})
			}
		})
	}

	padY, padX := float32(28), float32(36)
	if !wide {
		padY, padX = 22, 24
	}
	ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Padding(padY, padX, padY, padX), s.Gap(20)).Children(func() {
		renderReplaySlideHeader(sl.YearLabel, idx, total)
		if wide && sl.Streak != nil && len(sl.GenreBars) > 0 {
			ui.Row().Style(s.Width(s.Fill), s.Grow(1), s.Gap(32), s.Align(s.Stretch)).Children(func() {
				ui.Column().Style(s.Width(s.Percent(44)), s.Justify(s.Center)).Children(renderStreak)
				replaySlideVerticalHairline()
				ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Justify(s.Center)).Children(renderGenres)
			})
		} else {
			ui.Column().Style(s.Width(s.Fill), s.Grow(1), s.Justify(s.Center), s.Gap(18)).Children(func() {
				if sl.Streak != nil {
					renderStreak()
				}
				if sl.Streak != nil && len(sl.GenreBars) > 0 {
					replaySlideHairline()
				}
				if len(sl.GenreBars) > 0 {
					renderGenres()
				}
			})
		}
	})
}

// ---------------------------------------------------------------------------
// Slide 10 — Outro (Your 2026)
// ---------------------------------------------------------------------------

func (a *App) renderSlideOutro(period *client.ReplayPeriod, sl replayHighlightSlide, idx, total int, wide bool) {
	arts := sl.OutroArtworks
	if len(arts) == 0 {
		arts = sl.CoverArtworks
	}
	fallbackBg := s.RGB(sl.FallbackRGB[0], sl.FallbackRGB[1], sl.FallbackRGB[2]).Alpha(0.28)

	renderMosaic := func() {
		if len(arts) == 0 {
			a.replayFullBleedMedia("", "", fallbackBg, 512)
			return
		}
		if len(arts) == 1 {
			a.replayFullBleedMedia(arts[0], "", fallbackBg, 720)
			return
		}
		if len(arts) < 4 {
			// Clean side-by-side / stacked full-bleed tiles when fewer than 4 artworks exist.
			ui.Row().Style(s.Width(s.Fill), s.Height(s.Fill), s.Gap(2), s.Background(s.RGBA(10, 12, 18, 0.85))).Children(func() {
				for _, u := range arts[:min(2, len(arts))] {
					ui.Box().Style(s.Grow(1), s.Basis(0), s.Height(s.Fill), s.Overflow(s.Clip)).Children(func() {
						a.replayFullBleedMedia(u, "", fallbackBg, 480)
					})
				}
			})
			return
		}
		// Balanced square 2×2 artwork mosaic (zero cropped square text like "音乐回忆 '26").
		tileSz := float32(166)
		if !wide {
			tileSz = 112
		}
		ui.Box().Style(
			s.Width(s.Fill), s.Height(s.Fill),
			s.Align(s.Center), s.Justify(s.Center),
		).Children(func() {
			ui.Column().Style(s.Gap(12)).Children(func() {
				for row := 0; row < 2; row++ {
					ui.Row().Style(s.Gap(12)).Children(func() {
						for col := 0; col < 2; col++ {
							u := arts[row*2+col]
							ui.Box().Style(s.Width(tileSz), s.Height(tileSz)).Children(func() {
								widgets.ShowSoftShadowStatic(widgets.SoftShadow{
									Radius: radiusCover, OffsetY: 8, Blur: 22, Color: s.RGBA(0, 0, 0, 0.40),
								})
								a.replaySlideArtwork(u, "", tileSz, radiusCover, fallbackBg)
							})
						}
					})
				}
			})
		})
	}

	a.renderReplaySplitEditorial(wide, renderMosaic, func() {
		renderReplaySlideHeader(sl.YearLabel, idx, total)

		ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
			title := locales.ReplayReelOutroTitle(sl.YearLabel)
			titleSize := float32(38)
			if !wide {
				titleSize = 30
			}
			ui.Text(title).Style(
				displayStyleFor(title, titleSize), s.TextColor(replayWhite),
				s.SingleLine(true), s.Ellipsis("…"),
			)
			if sl.TotalMinutes > 0 {
				ui.Row().Style(s.Align(s.Baseline), s.Gap(6)).Children(func() {
					ui.Text(replayHighlightFormatInt(sl.TotalMinutes)).Style(
						s.FontSize(22), s.FontWeight(800), s.FontFeatures("tnum"),
						s.TextColor(replayWhite), s.SingleLine(true),
					)
					ui.Text(locales.ReplayUnitMin()).Style(
						s.FontSize(13), s.FontWeight(600), s.TextColor(replayWhite.Alpha(0.78)),
						s.SingleLine(true),
					)
				})
			}
		})

		// Crisp 4-row hairline ledger.
		type summaryPair struct {
			label string
			value string
		}
		var rows []summaryPair
		if sl.OutroArtist != "" {
			rows = append(rows, summaryPair{locales.ReplayReelTopArtistTitle(), sl.OutroArtist})
		}
		if sl.OutroSong != "" {
			rows = append(rows, summaryPair{locales.ReplayReelTopSongTitle(), sl.OutroSong})
		}
		if sl.OutroAlbum != "" {
			rows = append(rows, summaryPair{locales.ReplayReelTopAlbumTitle(), sl.OutroAlbum})
		}
		if sl.OutroGenre != "" {
			rows = append(rows, summaryPair{locales.ReplaySectionTopGenres(), sl.OutroGenre})
		}
		if len(rows) > 0 {
			ui.Column().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
				for i, row := range rows {
					if i > 0 {
						replaySlideHairline()
					}
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(12)).Children(func() {
						ui.Text(row.label).Style(
							s.FontSize(12.5), s.FontWeight(600), s.TextColor(replayWhite.Alpha(0.70)),
							s.SingleLine(true), s.NoShrink(true),
						)
						ui.Text(row.value).Style(
							s.FontSize(14.5), s.FontWeight(700), s.TextColor(replayWhite),
							s.SingleLine(true), s.Ellipsis("…"), s.Shrink(1), s.MinWidth(0),
						)
					})
				}
			})
		}

		// Side-by-side primary Outro CTAs (NO duplicate floating outer Share button).
		ui.Row().Style(s.Width(s.Fill), s.Gap(10), s.Align(s.Center)).Children(func() {
			exportLbl := locales.ReplayExportCard()
			if a.replay.shareLoading {
				exportLbl = locales.ReplayExporting()
			}
			exportBtn := ui.ButtonBase().Key("replay-outro-export").Label(exportLbl).Disabled(a.replay.shareLoading).Style(
				s.Grow(1), s.Basis(0), s.Height(42), s.Radius(radiusFull), s.Padding(0, 16), s.Gap(7),
				s.Align(s.Center), s.Justify(s.Center),
				s.Background(replayWhite),
				s.Hover(s.Opacity(0.92)),
				s.Pressed(s.Opacity(0.84)),
				s.Disabled(s.Opacity(0.60)),
				uikit.StPointerCursor,
			).OnClick(func() {
				a.requestReplayHighlightShare(period, sl)
			})
			exportBtn.Children(func() {
				ui.Icon(icUpload).Style(s.FontSize(14), s.TextColor(replayDarkInk), s.NoShrink(true))
				ui.Text(exportLbl).Style(
					s.FontSize(13), s.FontWeight(700), s.TextColor(replayDarkInk),
					s.SingleLine(true), s.Ellipsis("…"),
				)
			})

			if sl.Playlist != nil && strings.TrimSpace(sl.Playlist.ID) != "" {
				plTitle := cmp.Or(strings.TrimSpace(sl.Playlist.Title), strings.TrimSpace(sl.Playlist.Name))
				if plTitle == "" {
					plTitle = fmt.Sprintf("%s %s", locales.ReplayTitle(), sl.YearLabel)
				}
				playLbl := locales.PlayerPlay() + " " + plTitle
				playBtn := ui.ButtonBase().Key("replay-outro-play-playlist").Label(playLbl).Style(
					s.Grow(1), s.Basis(0), s.Height(42), s.Radius(radiusFull), s.Padding(0, 16), s.Gap(7),
					s.Align(s.Center), s.Justify(s.Center),
					s.Background(replayWhite.Alpha(0.14)),
					s.BorderWidth(1), s.BorderColor(replayWhite.Alpha(0.24)),
					s.Hover(s.Background(replayWhite.Alpha(0.24))),
					s.Pressed(s.Background(replayWhite.Alpha(0.30))),
					uikit.StPointerCursor,
				).OnClick(func() {
					a.playReplayHighlightPlaylist(period)
				})
				playBtn.Children(func() {
					ui.Icon(icPlayerPlay).Style(s.FontSize(14), s.TextColor(replayWhite), s.NoShrink(true))
					ui.Text(playLbl).Style(
						s.FontSize(13), s.FontWeight(600), s.TextColor(replayWhite),
						s.SingleLine(true), s.Ellipsis("…"),
					)
				})
			}
		})
	})
}

func (a *App) renderReplayMiniLadder(rows []replayRankRow, artRadius float32, goldDetail bool) {
	detailColor := replayWhite.Alpha(0.74)
	if goldDetail {
		detailColor = replayGoldText
	}
	ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
		for _, r := range rows {
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(10)).Children(func() {
				if !goldDetail {
					ui.Text(strconv.Itoa(r.Rank)).Style(
						s.Width(16), s.NoShrink(true),
						s.FontSize(12), s.FontWeight(700), s.FontFeatures("tnum"),
						s.TextColor(replayWhite.Alpha(0.54)), s.SingleLine(true),
					)
				}
				if r.ArtworkURL != "" {
					a.replaySlideArtwork(r.ArtworkURL, "", 28, artRadius, replayWhite.Alpha(0.12))
				}
				ui.Text(r.Title).Style(
					s.Grow(1), s.MinWidth(0),
					s.FontSize(13), s.FontWeight(600), s.TextColor(replayWhite),
					s.SingleLine(true), s.Ellipsis("…"),
				)
				ui.Text(r.Detail).Style(
					s.NoShrink(true),
					s.FontSize(12), s.FontWeight(600), s.FontFeatures("tnum"),
					s.TextColor(detailColor), s.SingleLine(true),
				)
			})
		}
	})
}

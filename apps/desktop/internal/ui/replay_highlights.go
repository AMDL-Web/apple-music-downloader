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
	replaySlideAnimDur    = 280 * time.Millisecond
	replayColorAnimDur    = 520 * time.Millisecond
	replayStoryCardRadius = float32(34)
	replayStageCardMaxW   = float32(420)
	replayStageCardMaxH   = float32(760)
	replayDotActiveW      = float32(8)
	replayDotActiveH      = float32(20)
	replayDotIdleSize     = float32(6)
)

var (
	replayCoverFallbackRGB = [3]uint8{0xF2, 0x8D, 0x09} // #F28D09
	replayMilestoneRGB     = [3]uint8{0x0A, 0x99, 0xF8} // #0A99F8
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
	Rank   int
	Title  string
	Detail string
}

type replayGenreBar struct {
	Name    string
	Minutes int
	Ratio   float32
}

// replayHighlightSlide holds the normalized view model for one native 2026
// Highlight Reel slide, decoupled from MyGo rendering for deterministic testing.
type replayHighlightSlide struct {
	Key            string
	Kind           replayHighlightSlideKind
	Silent         bool
	FixedColor     bool
	FallbackRGB    [3]uint8
	PrimaryArtwork string
	MotionVideoURL string
	ShareAssetKind string

	// Preview audio assignment populated by AssignSlidePreviews.
	PreviewCandidates []listening.PreviewCandidate
	PreviewURL        string
	PreviewTrackID    string
	Track             *client.ReplayMediaRef

	// Slide-specific structured fields.
	YearLabel      string
	PeriodName     string
	CoverArtworks  []string
	TotalMinutes   int
	DailyMinutes   int
	UniqueCount    int
	PrimaryName    string
	SecondaryName  string
	ArtworkURL     string
	AllTimeArtist  *client.ReplayEntry
	TopGenreNames  []string
	MoodTag        string
	PlayCount      int
	Minutes        int
	FirstYear      int
	PeakMonth      int
	LoopSongName   string
	ListenerTier   string
	ListenerNum    string
	ListenerHist   string
	ListenerCount  int
	MiniList       []replayRankRow
	MonthlyArtists []replayMonthlyArtistItem
	Milestones     []client.ReplayMilestone
	AchievedCount  int
	Streak         *client.ReplayStreak
	GenreBars      []replayGenreBar
	OutroArtist    string
	OutroSong      string
	OutroAlbum     string
	OutroGenre     string
	Playlist       *client.ReplayPlaylistRef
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
// vertical pager with a 150ms cooldown so inertial trackpad momentum never
// skips multiple slides at once.
func (a *App) handleReplayHighlightsScroll(ev ui.ScrollEvent, now time.Time) bool {
	if !a.replay.highlightsOpen {
		return false
	}
	_, dy := ev.Distance()
	if dy == 0 {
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

	allSongCandidates := replayCandidatesFromEntries(topSongs)
	songRefByID := make(map[string]*client.ReplayMediaRef, len(topSongs))
	for i := range topSongs {
		ref := topSongs[i].Item
		if ref.ID != "" {
			cp := ref
			songRefByID[ref.ID] = &cp
		}
	}

	var slides []replayHighlightSlide

	// 1. Cover Slide (always present, silent).
	coverArts := collectCoverCollage(topAlbums, topSongs, 3)
	coverPrimary := ""
	if len(coverArts) >= 3 {
		coverPrimary = coverArts[2]
	} else if len(coverArts) > 0 {
		coverPrimary = coverArts[0]
	}
	slides = append(slides, replayHighlightSlide{
		Key:            "cover",
		Kind:           slideCover,
		Silent:         true,
		FallbackRGB:    replayCoverFallbackRGB,
		PrimaryArtwork: coverPrimary,
		YearLabel:      yearLabel,
		PeriodName:     strings.TrimSpace(period.Name),
		CoverArtworks:  coverArts,
		ShareAssetKind: "yearly-summary",
	})

	// 2. Intro Summary (when total listening minutes > 0).
	if period.ListenTimeInMinutes > 0 {
		daily := period.DailyAverageListenTimeInMinutes
		if daily <= 0 {
			daily = max(1, (period.ListenTimeInMinutes+182)/365)
		}
		var topArtistName, topArtistArt string
		if len(topArtists) > 0 {
			topArtistName = strings.TrimSpace(topArtists[0].Item.Name)
			topArtistArt = replayMediaArtwork(topArtists[0].Item)
		}
		var allTime *client.ReplayEntry
		if len(period.AllTimeTopArtists) > 0 {
			cp := period.AllTimeTopArtists[0]
			allTime = &cp
		}
		var genreNames []string
		for i := 0; i < len(topGenres) && len(genreNames) < 2; i++ {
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
		slides = append(slides, replayHighlightSlide{
			Key:               "intro",
			Kind:              slideIntro,
			FallbackRGB:       replayStopRGB(period.ID, year, 0),
			PrimaryArtwork:    introArt,
			ShareAssetKind:    "yearly-summary",
			PreviewCandidates: allSongCandidates,
			YearLabel:         yearLabel,
			TotalMinutes:      period.ListenTimeInMinutes,
			DailyMinutes:      daily,
			PrimaryName:       topArtistName,
			ArtworkURL:        topArtistArt,
			AllTimeArtist:     allTime,
			TopGenreNames:     genreNames,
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
				Rank:   rank,
				Title:  strings.TrimSpace(e.Item.Name),
				Detail: locales.ReplayCountMinutes(e.ListenTimeInMinutes),
			})
		}
		firstYear := 0
		if top.FirstListenYear > 0 && (year <= 0 || top.FirstListenYear < year) {
			firstYear = top.FirstListenYear
		}
		artistArt := replayMediaArtwork(top.Item)
		artistCands := replayArtistCandidates(top, topSongs)
		slides = append(slides, replayHighlightSlide{
			Key:               "top-artist",
			Kind:              slideTopArtist,
			FallbackRGB:       replayStopRGB(period.ID, year, 1),
			PrimaryArtwork:    artistArt,
			MotionVideoURL:    strings.TrimSpace(top.Item.SquareVideoURL),
			ShareAssetKind:    "yearly-summary",
			PreviewCandidates: artistCands,
			YearLabel:         yearLabel,
			PrimaryName:       strings.TrimSpace(top.Item.Name),
			ArtworkURL:        artistArt,
			Minutes:           top.ListenTimeInMinutes,
			UniqueCount:       period.UniqueArtistCount,
			FirstYear:         firstYear,
			MiniList:          mini,
		})
	}

	// 4. Monthly Top Artists (from abridged months or TopArtistByMonth fallback).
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
			FallbackRGB:       replayStopRGB(period.ID, year, 2),
			PrimaryArtwork:    monthArt,
			ShareAssetKind:    "yearly-summary",
			PreviewCandidates: replayCandidatesMatchingArtists(monthNames, topSongs),
			YearLabel:         yearLabel,
			MonthlyArtists:    monthly,
		})
	}

	// 5. Top 100 / 500 / 1000 Listener (only when any top artist has InsightKinds).
	if listener, badge, num, ok := pickTopListenerEntry(topArtists); ok {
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
			FallbackRGB:       replayStopRGB(period.ID, year, 0),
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
				Rank:   rank,
				Title:  strings.TrimSpace(e.Item.Name),
				Detail: locales.ReplayCountPlays(e.PlayCount),
			})
		}
		songArt := replayMediaArtwork(top.Item)
		songRef := top.Item
		slides = append(slides, replayHighlightSlide{
			Key:               "top-song",
			Kind:              slideTopSong,
			FallbackRGB:       replayStopRGB(period.ID, year, 1),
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
		slides = append(slides, replayHighlightSlide{
			Key:               "top-album",
			Kind:              slideTopAlbum,
			FallbackRGB:       replayStopRGB(period.ID, year, 2),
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

	// 8. Highest Milestones (fixed #0A99F8 backdrop, only when HighestMilestones present).
	if len(period.HighestMilestones) > 0 {
		achieved := period.AchievedMilestoneCount
		if achieved <= 0 {
			achieved = len(period.HighestMilestones)
		}
		ms := slices.Clone(period.HighestMilestones)
		if len(ms) > 3 {
			ms = ms[:3]
		}
		slides = append(slides, replayHighlightSlide{
			Key:               "milestones",
			Kind:              slideMilestones,
			FixedColor:        true,
			FallbackRGB:       replayMilestoneRGB,
			ShareAssetKind:    "milestone",
			PreviewCandidates: allSongCandidates,
			YearLabel:         yearLabel,
			Milestones:        ms,
			AchievedCount:     achieved,
		})
	}

	// 9. Longest Streak & Top Genres (when either streaks or genres are present).
	longestStreak := pickLongestStreak(period.ListeningStreaks)
	genreBars := buildGenreBars(topGenres, 5)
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
			FallbackRGB:       replayStopRGB(period.ID, year, 0),
			PrimaryArtwork:    streakArt,
			ShareAssetKind:    "yearly-summary",
			PreviewCandidates: allSongCandidates,
			YearLabel:         yearLabel,
			Streak:            longestStreak,
			GenreBars:         genreBars,
		})
	}

	// 10. Outro Summary (always present, silent, #FF9B24 fallback).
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
	slides = append(slides, replayHighlightSlide{
		Key:            "outro",
		Kind:           slideOutro,
		Silent:         true,
		FallbackRGB:    replayOutroFallbackRGB,
		CoverArtworks:  coverArts,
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

func collectCoverCollage(albums, songs []client.ReplayEntry, limit int) []string {
	seen := make(map[string]struct{}, limit)
	out := make([]string, 0, limit)
	add := func(entries []client.ReplayEntry) {
		for _, e := range entries {
			if len(out) >= limit {
				return
			}
			u := replayMediaArtwork(e.Item)
			if u == "" {
				continue
			}
			if _, dup := seen[u]; dup {
				continue
			}
			seen[u] = struct{}{}
			out = append(out, u)
		}
	}
	add(albums)
	add(songs)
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

func pickTopListenerEntry(artists []client.ReplayEntry) (client.ReplayEntry, string, string, bool) {
	bestTier := math.MaxInt
	bestIdx := -1
	var bestBadge, bestNum string
	for i, e := range artists {
		for _, kind := range e.InsightKinds {
			badge, num, tier := replayHighlightTierLabel(kind)
			if tier <= 0 {
				continue
			}
			if bestIdx < 0 || tier < bestTier {
				bestIdx = i
				bestTier = tier
				bestBadge = badge
				bestNum = num
			}
		}
	}
	if bestIdx < 0 {
		return client.ReplayEntry{}, "", "", false
	}
	return artists[bestIdx], bestBadge, bestNum, true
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

func buildGenreBars(genres []client.ReplayEntry, limit int) []replayGenreBar {
	if len(genres) == 0 {
		return nil
	}
	n := min(len(genres), limit)
	maxMin := 0
	for i := 0; i < n; i++ {
		if genres[i].ListenTimeInMinutes > maxMin {
			maxMin = genres[i].ListenTimeInMinutes
		}
	}
	out := make([]replayGenreBar, 0, n)
	for i := 0; i < n; i++ {
		name := replayGenreDisplayName(genres[i])
		if name == "" {
			continue
		}
		ratio := float32(1)
		if maxMin > 0 {
			ratio = max(0.12, float32(genres[i].ListenTimeInMinutes)/float32(maxMin))
		} else {
			ratio = max(0.20, 1-float32(i)*0.16)
		}
		out = append(out, replayGenreBar{
			Name:    name,
			Minutes: genres[i].ListenTimeInMinutes,
			Ratio:   ratio,
		})
	}
	return out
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
// Edge-Sampled Color Resolution (Zero Extra Network Fetches)
// ---------------------------------------------------------------------------

func (a *App) resolveReplaySlideRGB(periodID string, period *client.ReplayPeriod, slide replayHighlightSlide) (uint8, uint8, uint8) {
	if slide.FixedColor {
		return slide.FallbackRGB[0], slide.FallbackRGB[1], slide.FallbackRGB[2]
	}
	artURL := strings.TrimSpace(slide.PrimaryArtwork)
	if artURL != "" {
		if rgb, ok := a.replay.sampledColors[artURL]; ok {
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
					target := s.RGB(rgb[0], rgb[1], rgb[2])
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
// Vertical-Snap Highlight Reel Overlay View
// ---------------------------------------------------------------------------

func (a *App) watchReplayRevs() {
	a.ensureSignals()
	_ = a.sig.revReplay.Get()
	_ = a.sig.revReplayUI.Get()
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
		samplingInFlight := map[string]bool{}

		// Initialize smooth transition tracks for this overlay session.
		initPeriod, initAbridged := a.replayPeriodData(a.replay.periodID)
		initSlides := buildReplayHighlightSlides(initPeriod, initAbridged)
		initRGB := replayCoverFallbackRGB
		if idx := a.replay.highlightsSlide; idx >= 0 && idx < len(initSlides) {
			r, g, b := a.resolveReplaySlideRGB(a.replay.periodID, initPeriod, initSlides[idx])
			initRGB = [3]uint8{r, g, b}
		}
		a.replay.slideAnim = ui.NewAnimated(1, ui.Animation{Duration: replaySlideAnimDur, Ease: uikit.RevealEase})
		a.replay.slideColor = ui.NewAnimatedColor(s.RGB(initRGB[0], initRGB[1], initRGB[2]), ui.Animation{
			Duration: replayColorAnimDur, Ease: uikit.RevealEase, NonMotion: true,
		})

		// Ensure PreviewDeck is always torn down cleanly if the view unmounts.
		ui.OnCleanup(func() {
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
			winSize := c.Size()
			stageRoot := ui.Box().Key("replay-highlights-stage").Style(
				s.Position(s.Absolute), s.Top(0), s.Left(0), s.Right(0), s.Bottom(0),
				s.Align(s.Center), s.Justify(s.Center),
				s.Background(s.RGBA(8, 9, 14, 0.84)),
			).OnScroll(func(ev ui.ScrollEvent) bool {
				return a.handleReplayHighlightsScroll(ev, a.replayNow())
			})

			stageRoot.Children(func() {
				// Clicking the dark scrim outside the stage panel closes the Reel.
				ui.ButtonBase().Key("replay-highlights-scrim-close").TabStop(false).
					Label(locales.ActionClose()).
					Style(s.Position(s.Absolute), s.Top(0), s.Left(0), s.Right(0), s.Bottom(0)).
					OnClick(func() { a.closeReplayHighlights(true) })

				panelMarginY := func() float32 {
					sz := winSize.Get()
					if sz.Width < 960 || sz.Height < 640 {
						return 0
					}
					return 36
				}
				panelMarginX := func() float32 {
					sz := winSize.Get()
					if sz.Width < 960 || sz.Height < 640 {
						return 0
					}
					return 48
				}
				panelRadius := func() float32 {
					if panelMarginX() == 0 {
						return 0
					}
					return radiusCard
				}

				// Color-reactive rounded desktop stage panel.
				panel := ui.Box().Key("replay-highlights-panel").Style(
					s.Position(s.Absolute),
					s.Top(func() s.Length { return s.Px(panelMarginY()) }),
					s.Bottom(func() s.Length { return s.Px(panelMarginY()) }),
					s.Left(func() s.Length { return s.Px(panelMarginX()) }),
					s.Right(func() s.Length { return s.Px(panelMarginX()) }),
					s.Radius(panelRadius),
					s.Overflow(s.Clip),
					s.Align(s.Center), s.Justify(s.Center),
					s.Background(func() s.Color {
						col := a.replay.slideColor.Get()
						return s.Hex("#0b0d14").Mix(col, 0.42)
					}),
					s.BorderWidth(func() float32 {
						if panelMarginX() == 0 {
							return 0
						}
						return 1
					}),
					s.BorderColor(replayWhite.Alpha(0.14)),
					s.Shadow(s.BoxShadow{Y: 16, Blur: 28, Color: s.RGBA(0, 0, 0, 0.46)}),
				)

				panel.Children(func() {
					// Zero-banding float32 ambient glow driven by replayHeroColors.
					widgets.ShowBackdrop(func() widgets.Backdrop {
						col := a.replay.slideColor.Get()
						pal := replayHeroColors(col.R, col.G, col.B)
						sz := winSize.Get()
						h := max(float32(420), sz.Height-2*panelMarginY())
						return widgets.Backdrop{
							Ground:   s.Hex("#0b0d14").Mix(pal.Bg, 0.36),
							Light:    pal.Bg,
							Deep:     pal.Text4,
							Strength: 0.62,
							Height:   h,
							Flat:     a.FlatBackdrop,
						}
					})

					// Apple-style 40% bottom black legibility scrim over panel.
					ui.Box().PassThrough(true).AccessHidden(true).Style(
						s.Position(s.Absolute), s.Top(0), s.Left(0), s.Right(0), s.Bottom(0),
						ui.GradientFill(ui.LinearGradient{
							From:  s.Transparent,
							To:    s.RGBA(0, 0, 0, 0.42),
							Angle: 180,
						}),
					)

					// Centered portrait Story Card (420 x min(760, stageH - 48)).
					cardW := func() float32 {
						sz := winSize.Get()
						stageW := max(float32(320), sz.Width-2*panelMarginX())
						if stageW < 620 {
							return min(replayStageCardMaxW, max(float32(280), stageW-32))
						}
						return min(replayStageCardMaxW, max(float32(300), stageW-156))
					}
					cardH := func() float32 {
						sz := winSize.Get()
						stageH := max(float32(420), sz.Height-2*panelMarginY())
						return min(replayStageCardMaxH, max(float32(420), stageH-48))
					}

					storyCard := ui.Box().Key("replay-highlights-card").Style(
						s.Width(func() s.Length { return s.Px(cardW()) }),
						s.Height(func() s.Length { return s.Px(cardH()) }),
						s.Radius(replayStoryCardRadius),
						s.Overflow(s.Clip),
						s.Background(func() s.Color {
							return a.replay.slideColor.Get()
						}),
						s.BorderWidth(1),
						s.BorderColor(replayWhite.Alpha(0.18)),
						s.Shadow(s.BoxShadow{Y: 14, Blur: 28, Color: s.RGBA(0, 0, 0, 0.42)}),
					)

					storyCard.Children(func() {
						// Subtle vertical vignette for crisp white typography readability.
						ui.Box().PassThrough(true).AccessHidden(true).Style(
							s.Position(s.Absolute), s.Top(0), s.Left(0), s.Right(0), s.Bottom(0),
							ui.GradientFill(ui.LinearGradient{
								From:  s.RGBA(0, 0, 0, 0.16),
								To:    s.RGBA(0, 0, 0, 0.56),
								Angle: 180,
							}),
						)

						type slideRenderKey struct {
							periodID  string
							slideIdx  int
							slideKey  string
							dataRev   uint64
							locale    string
							shareBusy bool
						}

						// Stably mounted motion wrapper applying one-shot ease-out
						// vertical glide + subtle fade on slide changes.
						ui.Box().Key("replay-slide-motion").Style(
							s.Width(s.Fill), s.Height(s.Fill),
							ui.LivePose(func() s.Transform {
								t := a.replay.slideAnim.Get()
								if t >= 0.999 || a.replay.slideDir == 0 {
									return s.Transform{}
								}
								dy := float32(a.replay.slideDir) * (1 - t) * 32
								return s.Transform{Y: uikit.SnapAnimatedOffset(c, dy)}
							}),
							ui.LiveOpacity(func() float32 {
								t := a.replay.slideAnim.Get()
								if t >= 0.999 {
									return 1
								}
								return 0.24 + 0.76*t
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
								return slideRenderKey{
									periodID:  a.replay.periodID,
									slideIdx:  idx,
									slideKey:  sk,
									dataRev:   a.sig.revReplay.Peek(),
									locale:    loc,
									shareBusy: a.replay.shareLoading,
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

								// Hold primary artwork so edge-sampling fires once bytes arrive.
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

								a.renderReplayHighlightSlide(p, sl, idx, len(sls))
							})
						})
					})

					// Outer Frosted Chrome Controls (never obscuring the portrait card).
					a.replayHighlightsChrome()
				})
			})
		})
	})
}

func (a *App) replayHighlightsChrome() {
	frostedCircle := func(key, label string, onClick func(), disabled func() bool, body func()) ui.Element {
		b := ui.ButtonBase().Key(key).Label(label).Tooltip(label).Style(
			s.Width(40), s.Height(40), s.Radius(radiusFull),
			s.Align(s.Center), s.Justify(s.Center),
			s.Background(replayWhite.Alpha(0.14)),
			s.BorderWidth(1), s.BorderColor(replayWhite.Alpha(0.22)),
			s.Hover(s.Background(replayWhite.Alpha(0.24))),
			s.Pressed(s.Background(replayWhite.Alpha(0.30))),
			s.Disabled(s.Opacity(0.35)),
			uikit.StPointerCursor,
		).OnClick(onClick)
		if disabled != nil {
			b.Disabled(disabled)
		}
		b.Children(body)
		return b
	}

	frostedPill := func(key, label string, ic *ui.SVG, onClick func()) ui.Element {
		b := ui.ButtonBase().Key(key).Label(label).Style(
			s.Height(40), s.Padding(0, 16), s.Gap(7), s.Radius(radiusFull),
			s.Align(s.Center), s.Justify(s.Center),
			s.Background(replayWhite.Alpha(0.14)),
			s.BorderWidth(1), s.BorderColor(replayWhite.Alpha(0.22)),
			s.Hover(s.Background(replayWhite.Alpha(0.24))),
			s.Pressed(s.Background(replayWhite.Alpha(0.30))),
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

	activeSlide := func() (*client.ReplayPeriod, []replayHighlightSlide, int) {
		a.watchReplayRevs()
		p, ab := a.replayPeriodData(a.replay.periodID)
		sls := buildReplayHighlightSlides(p, ab)
		idx := a.replay.highlightsSlide
		if len(sls) > 0 {
			idx = max(0, min(idx, len(sls)-1))
		}
		return p, sls, idx
	}

	// 1. Top-Right: Circular frosted Close (×) button.
	ui.Row().Style(s.Position(s.Absolute), s.Top(24), s.Right(24), s.Align(s.Center)).Children(func() {
		frostedCircle("replay-highlights-close", locales.ActionClose(), func() {
			a.closeReplayHighlights(true)
		}, nil, func() {
			ui.Icon(icCross).Style(s.FontSize(15), s.TextColor(replayWhite))
		})
	})

	// 2. Bottom-Left: Mute/Unmute toggle (hidden on Cover & Outro) + calm
	//    1-line exclusive-audio notice ONLY when highlightsExcl is true.
	ui.Show(func() bool {
		_, sls, idx := activeSlide()
		return len(sls) > 0 && !sls[idx].Silent
	}, func() {
		ui.Row().Style(
			s.Position(s.Absolute), s.Bottom(24), s.Left(24),
			s.Align(s.Center), s.Gap(10),
		).Children(func() {
			muteLabel := func() string {
				a.watchReplayRevs()
				if a.replay.highlightsMuted {
					return locales.ReplayReelUnmute()
				}
				return locales.ReplayReelMute()
			}
			b := ui.ButtonBase().Key("replay-highlights-mute").Label(muteLabel).Tooltip(muteLabel).Style(
				s.Width(40), s.Height(40), s.Radius(radiusFull),
				s.Align(s.Center), s.Justify(s.Center),
				s.Background(replayWhite.Alpha(0.14)),
				s.BorderWidth(1), s.BorderColor(replayWhite.Alpha(0.22)),
				s.Hover(s.Background(replayWhite.Alpha(0.24))),
				s.Pressed(s.Background(replayWhite.Alpha(0.30))),
				uikit.StPointerCursor,
			).OnClick(func() {
				a.toggleReplayHighlightsMute()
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
					s.MaxWidth(func() s.Length {
						sz := ui.Current().Size().Get()
						stageW := sz.Width
						if sz.Width >= 960 && sz.Height >= 640 {
							stageW -= 96
						}
						sideRoom := (stageW-replayStageCardMaxW)/2 - 84
						return s.Px(max(float32(160), sideRoom))
					}),
					s.Radius(radiusFull),
					s.Background(s.RGBA(12, 14, 20, 0.72)),
					s.BorderWidth(1), s.BorderColor(replayWhite.Alpha(0.16)),
				).Children(func() {
					ui.Row().Style(s.Height(34), s.Padding(0, 12), s.Gap(7), s.Align(s.Center)).Children(func() {
						ui.Box().Style(s.Width(6), s.Height(6), s.Radius(3), s.NoShrink(true), s.Background(s.Hex("#f3b75e")))
						ui.Text(locales.ReplayPreviewExclusiveNotice).Style(
							s.FontSize(12), s.FontWeight(500), s.TextColor(replayWhite.Alpha(0.92)),
							s.SingleLine(true), s.Ellipsis("…"),
						)
					})
				})
			})
		})
	})

	// 3. Bottom-Right: "Play Full Track" pill (on musical slides with track) +
	//    frosted "Share" button (hidden on Cover).
	ui.Show(func() bool {
		_, sls, idx := activeSlide()
		return len(sls) > 0 && sls[idx].Kind != slideCover
	}, func() {
		ui.Row().Style(
			s.Position(s.Absolute), s.Bottom(24), s.Right(24),
			s.Dynamic(func() s.Attr {
				sz := ui.Current().Size().Get()
				stageW := sz.Width
				if sz.Width >= 960 && sz.Height >= 640 {
					stageW -= 96
				}
				if stageW-replayStageCardMaxW < 580 {
					return s.Of(s.Direction(s.Vertical), s.Align(s.End), s.Gap(8))
				}
				return s.Of(s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(10))
			}),
		).Children(func() {
			ui.Show(func() bool {
				_, sls, idx := activeSlide()
				return len(sls) > 0 && !sls[idx].Silent && a.canPlayReplayTrack(sls[idx].Track)
			}, func() {
				frostedPill("replay-highlights-play-full", locales.ReplayActionPlayFull(), icPlayerPlay, func() {
					p, sls, idx := activeSlide()
					if idx >= 0 && idx < len(sls) {
						a.playReplayFullTrack(p, sls[idx].Track)
					}
				})
			})
			frostedPill("replay-highlights-share", locales.ReplayShare(), icUpload, func() {
				p, sls, idx := activeSlide()
				if idx >= 0 && idx < len(sls) {
					a.requestReplayHighlightShare(p, sls[idx])
				}
			})
		})
	})

	// 4. Right-Center: Up chevron, clickable vertical progress dots, Down chevron.
	ui.Column().Key("replay-highlights-nav").Style(
		s.Position(s.Absolute), s.Right(24),
		s.Top(0), s.Bottom(0),
		s.Align(s.Center), s.Justify(s.Center), s.Gap(10),
	).Children(func() {
		frostedCircle("replay-highlights-prev", locales.ReplayReelPrevSlide(), func() {
			a.stepReplayHighlightSlide(-1, a.replayNow())
		}, func() bool {
			_, sls, idx := activeSlide()
			return len(sls) == 0 || idx <= 0
		}, func() {
			ui.Icon(icChevronUp).Style(s.FontSize(15), s.TextColor(replayWhite))
		})

		// Vertical progress dots (8x20 active pill / 6x6 muted dots).
		ui.DynamicOn(func() int {
			_, sls, _ := activeSlide()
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
								return replayWhite.Alpha(0.38)
							}),
						)
					})
				}
			})
		})

		frostedCircle("replay-highlights-next", locales.ReplayReelNextSlide(), func() {
			a.stepReplayHighlightSlide(1, a.replayNow())
		}, func() bool {
			_, sls, idx := activeSlide()
			return len(sls) == 0 || idx >= len(sls)-1
		}, func() {
			ui.Icon(icChevron).Style(s.FontSize(15), s.TextColor(replayWhite))
		})
	})
}

// ---------------------------------------------------------------------------
// Native MyGo Slide Renderers (10 Slides)
// ---------------------------------------------------------------------------

func (a *App) renderReplayHighlightLoading(periodID string) {
	ui.Column().Style(
		s.Width(s.Fill), s.Height(s.Fill), s.Padding(28),
		s.Align(s.Center), s.Justify(s.Center), s.Gap(12),
	).Children(func() {
		ui.Spinner().Style(s.FontSize(22), s.TextColor(replayWhite))
		year := parseReplayPeriodYear(periodID)
		title := locales.ReplayTitle()
		if year > 0 {
			title = fmt.Sprintf("%s %d", title, year)
		}
		ui.Text(title).Style(displayStyleFor(title, 22), s.TextColor(replayWhite))
	})
}

func (a *App) renderReplayHighlightSlide(period *client.ReplayPeriod, sl replayHighlightSlide, idx, total int) {
	ui.Column().Key("replay-slide-"+sl.Key).Style(
		s.Width(s.Fill), s.Height(s.Fill),
		s.Padding(22, 24, 24, 24),
		s.Gap(14),
	).Children(func() {
		if sl.Kind != slideCover {
			// Compact wordmark & slide step indicator at top of card.
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
				ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
					ui.Icon(icReplay).Style(s.FontSize(13), s.TextColor(replayWhite.Alpha(0.76)))
					wordmark := strings.ToUpper(locales.ReplayTitle())
					if sl.YearLabel != "" {
						wordmark += " " + sl.YearLabel
					}
					ui.Text(wordmark).Style(
						s.FontSize(11), s.FontWeight(700), s.LetterSpacing(1.2),
						s.TextColor(replayWhite.Alpha(0.76)), s.SingleLine(true),
					)
				})
				ui.Text(fmt.Sprintf("%d / %d", idx+1, total)).Style(
					s.FontSize(11), s.FontWeight(600), s.FontFeatures("tnum"),
					s.TextColor(replayWhite.Alpha(0.62)), s.SingleLine(true),
				)
			})
		}

		switch sl.Kind {
		case slideCover:
			a.renderSlideCover(sl)
		case slideIntro:
			a.renderSlideIntro(sl)
		case slideTopArtist:
			a.renderSlideTopArtist(sl)
		case slideMonthlyArtists:
			a.renderSlideMonthlyArtists(sl)
		case slideTopListener:
			a.renderSlideTopListener(sl)
		case slideTopSong:
			a.renderSlideTopSong(sl)
		case slideTopAlbum:
			a.renderSlideTopAlbum(sl)
		case slideMilestones:
			a.renderSlideMilestones(sl)
		case slideStreakGenres:
			a.renderSlideStreakGenres(sl)
		case slideOutro:
			a.renderSlideOutro(period, sl)
		}
	})
}

func (a *App) replaySlideArtwork(artURL, videoURL string, size, radius float32, fallbackBg s.Color) {
	placeholder := fallbackBg
	if placeholder.A == 0 {
		placeholder = replayWhite.Alpha(0.14)
	}
	if videoURL != "" && a.Motion != nil && !a.NoMotion {
		widgets.ShowCover(func() widgets.Cover {
			return widgets.Cover{
				ArtTemplate:     artURL,
				ArtPx:           int(size * 2),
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
	widgets.Cover{
		ArtTemplate:     artURL,
		ArtPx:           int(size * 2),
		HoldArt:         a.holdArt,
		ArtKey:          artKey,
		UpdateArtSource: a.updateArtSource,
		Placeholder:     placeholder,
		Size:            size,
		Radius:          radius,
		Color:           1,
		Border:          replayWhite.Alpha(0.16),
	}.Show()
}

func replaySlideHairline() {
	ui.Box().Style(s.Width(s.Fill), s.Height(1), s.Background(replayWhite.Alpha(0.18)))
}

func replaySlideEyebrow(text string, col s.Color) {
	if col.A == 0 {
		col = replayWhite.Alpha(0.76)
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

func (a *App) renderSlideCover(sl replayHighlightSlide) {
	ui.Column().Style(
		s.Width(s.Fill), s.Grow(1), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Padding(12, 0, 4, 0),
	).Children(func() {
		// Collage of top 3 album/song covers.
		if len(sl.CoverArtworks) > 0 {
			ui.Row().Style(s.Align(s.Center), s.Justify(s.Center), s.Gap(12)).Children(func() {
				for i, u := range sl.CoverArtworks {
					sz := float32(96)
					if i == 1 || len(sl.CoverArtworks) == 1 {
						sz = 114
					}
					a.replaySlideArtwork(u, "", sz, radiusTile, replayWhite.Alpha(0.16))
				}
			})
		} else {
			ui.Box().Style(s.Height(24))
		}

		// Massive layered year numeral + REPLAY wordmark kicker.
		ui.Column().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
			ui.Row().Style(s.Align(s.Center), s.Gap(7)).Children(func() {
				ui.Icon(icReplay).Style(s.FontSize(16), s.TextColor(replayWhite.Alpha(0.88)))
				ui.Text(strings.ToUpper(locales.ReplayReelCoverKicker())).Style(
					s.FontSize(12.5), s.FontWeight(700), s.LetterSpacing(2.0),
					s.TextColor(replayWhite.Alpha(0.84)), s.SingleLine(true),
				)
			})
			ui.Box().Style(s.Align(s.Center), s.Justify(s.Center)).Children(func() {
				ui.Text(sl.YearLabel).Style(
					s.Position(s.Absolute), s.Top(-8),
					s.FontSize(92), s.FontWeight(800), s.LetterSpacing(-3), s.LineHeight(0.95),
					s.TextColor(replayWhite.Alpha(0.18)), s.SingleLine(true),
				).AccessHidden(true)
				ui.Text(sl.YearLabel).Style(
					s.FontSize(88), s.FontWeight(800), s.LetterSpacing(-3), s.LineHeight(0.95),
					s.TextColor(replayWhite), s.SingleLine(true),
				)
			})
			if sl.PeriodName != "" && !strings.EqualFold(sl.PeriodName, sl.YearLabel) {
				ui.Text(sl.PeriodName).Style(
					s.FontSize(15), s.FontWeight(600), s.TextColor(replayWhite.Alpha(0.82)),
					s.SingleLine(true), s.Ellipsis("…"),
				)
			}
		})

		// Subtle scroll hint at bottom.
		ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
			ui.Icon(icChevron).Style(s.FontSize(13), s.TextColor(replayWhite.Alpha(0.78)))
			ui.Text(locales.ReplayReelCoverHint()).Style(
				s.FontSize(12.5), s.FontWeight(600), s.TextColor(replayWhite.Alpha(0.78)),
				s.SingleLine(true),
			)
		})
	})
}

func (a *App) renderSlideIntro(sl replayHighlightSlide) {
	fmtMin := replayHighlightFormatInt(sl.TotalMinutes)
	fmtDaily := replayHighlightFormatInt(sl.DailyMinutes)

	ui.Column().Style(s.Width(s.Fill), s.Grow(1), s.Justify(s.SpaceBetween), s.Gap(16)).Children(func() {
		ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
			replaySlideEyebrow(locales.ReplayReelIntroTitle(), s.Color{})
			ui.Row().Style(s.Align(s.Baseline), s.Gap(8)).Children(func() {
				ui.Text(fmtMin).Style(
					s.FontSize(54), s.FontWeight(800), s.LetterSpacing(-1.8), s.LineHeight(1.0),
					s.FontFeatures("tnum"), s.TextColor(replayWhite), s.SingleLine(true),
				)
				ui.Text(locales.ReplayUnitMin()).Style(
					s.FontSize(18), s.FontWeight(700), s.TextColor(replayWhite.Alpha(0.78)),
					s.SingleLine(true),
				)
			})
			ui.Text(locales.ReplayReelIntroSummary(fmtMin, fmtDaily)).Style(
				s.FontSize(13.5), s.FontWeight(500), s.TextColor(replayWhite.Alpha(0.84)),
				s.SingleLine(true), s.Ellipsis("…"),
			)
		})

		replaySlideHairline()

		// #1 Year Artist & All-Time #1 Artist spotlight.
		ui.Column().Style(s.Width(s.Fill), s.Gap(14)).Children(func() {
			if sl.PrimaryName != "" {
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(12)).Children(func() {
					a.replaySlideArtwork(sl.ArtworkURL, "", 48, radiusFull, replayWhite.Alpha(0.14))
					ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
						replaySlideEyebrow(locales.ReplayReelTopArtistTitle(), replayWhite.Alpha(0.68))
						ui.Text(sl.PrimaryName).Style(
							displayStyleFor(sl.PrimaryName, 20), s.TextColor(replayWhite),
							s.SingleLine(true), s.Ellipsis("…"),
						)
					})
				})
			}
			if sl.AllTimeArtist != nil && strings.TrimSpace(sl.AllTimeArtist.Item.Name) != "" {
				atName := strings.TrimSpace(sl.AllTimeArtist.Item.Name)
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(12)).Children(func() {
					a.replaySlideArtwork(replayMediaArtwork(sl.AllTimeArtist.Item), "", 48, radiusFull, replayWhite.Alpha(0.14))
					ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
						replaySlideEyebrow(locales.ReplayAllTime()+" #1", replayGoldText)
						ui.Text(atName).Style(
							displayStyleFor(atName, 18), s.TextColor(replayWhite),
							s.SingleLine(true), s.Ellipsis("…"),
						)
					})
				})
			}
		})

		replaySlideHairline()

		// Top 2 Genres & EditorialTag mood line.
		ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
			if len(sl.TopGenreNames) > 0 {
				replaySlideEyebrow(locales.ReplaySectionTopGenres(), replayWhite.Alpha(0.68))
				ui.Text(strings.Join(sl.TopGenreNames, " · ")).Style(
					displayStyleFor(sl.TopGenreNames[0], 19), s.TextColor(replayWhite),
					s.SingleLine(true), s.Ellipsis("…"),
				)
			}
			if sl.MoodTag != "" {
				ui.Text(sl.MoodTag).Style(
					s.FontSize(13), s.FontWeight(600), s.TextColor(replayWhite.Alpha(0.76)),
					s.SingleLine(true), s.Ellipsis("…"),
				)
			}
		})
	})
}

func (a *App) replaySlideArtworkVignette(artURL, videoURL string, size, radius float32, fallbackBg s.Color, vignetteAngle float32) {
	ui.Box().Style(
		s.Width(size), s.Height(size), s.Radius(radius), s.Overflow(s.Clip),
	).Children(func() {
		a.replaySlideArtwork(artURL, videoURL, size, radius, fallbackBg)
		ui.Box().PassThrough(true).AccessHidden(true).Style(
			s.Position(s.Absolute), s.Top(0), s.Left(0), s.Right(0), s.Bottom(0),
			ui.GradientFill(ui.LinearGradient{
				From:  s.Transparent,
				To:    s.RGBA(0, 0, 0, 0.36),
				Angle: vignetteAngle,
				Start: 0.45,
				End:   1.0,
			}),
		)
	})
}

func (a *App) renderSlideTopArtist(sl replayHighlightSlide) {
	ui.Column().Style(s.Width(s.Fill), s.Grow(1), s.Justify(s.SpaceBetween), s.Gap(12)).Children(func() {
		ui.Column().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(12)).Children(func() {
			a.replaySlideArtworkVignette(sl.ArtworkURL, sl.MotionVideoURL, 184, radiusFull, replayWhite.Alpha(0.14), 180)
			ui.Column().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(4)).Children(func() {
				replaySlideEyebrow(locales.ReplayReelTopArtistTitle(), s.Color{})
				ui.Text(sl.PrimaryName).Style(
					displayStyleFor(sl.PrimaryName, 28), s.TextColor(replayWhite),
					s.SingleLine(true), s.Ellipsis("…"),
				)
				fmtMin := replayHighlightFormatInt(sl.Minutes)
				sub := locales.ReplayCountMinutes(sl.Minutes)
				if sl.UniqueCount > 0 {
					sub = locales.ReplayReelTopArtistSub(fmtMin, sl.UniqueCount)
				}
				ui.Text(sub).Style(
					s.FontSize(13), s.FontWeight(600), s.FontFeatures("tnum"),
					s.TextColor(replayWhite.Alpha(0.84)), s.SingleLine(true), s.Ellipsis("…"),
				)
				if sl.FirstYear > 0 {
					ui.Text(locales.ReplayInsightFirstHeard(strconv.Itoa(sl.FirstYear))).Style(
						s.FontSize(12), s.FontWeight(500), s.TextColor(replayWhite.Alpha(0.72)),
						s.SingleLine(true),
					)
				}
			})
		})

		if len(sl.MiniList) > 1 {
			replaySlideHairline()
			renderReplayMiniLadder(sl.MiniList)
		}
	})
}

func (a *App) renderSlideMonthlyArtists(sl replayHighlightSlide) {
	ui.Column().Style(s.Width(s.Fill), s.Grow(1), s.Gap(12)).Children(func() {
		ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
			replaySlideEyebrow(locales.ReplayReelMonthlyArtistsTitle(), s.Color{})
			ui.Text(sl.YearLabel).Style(
				displayStyleFor(sl.YearLabel, 24), s.TextColor(replayWhite), s.SingleLine(true),
			)
		})

		replaySlideHairline()

		// 2-column compact 12-month grid (fits cleanly without inner scroll).
		half := (len(sl.MonthlyArtists) + 1) / 2
		ui.Row().Style(s.Width(s.Fill), s.Grow(1), s.Gap(12)).Children(func() {
			renderCol := func(items []replayMonthlyArtistItem) {
				ui.Column().Style(s.Grow(1), s.Basis(0), s.MinWidth(0), s.Gap(10)).Children(func() {
					for _, it := range items {
						ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
							ui.Text(replayHighlightMonthName(it.Month, true)).Style(
								s.Width(30), s.NoShrink(true),
								s.FontSize(11), s.FontWeight(700), s.FontFeatures("tnum"),
								s.TextColor(replayWhite.Alpha(0.68)), s.SingleLine(true),
							)
							a.replaySlideArtwork(it.ArtworkURL, "", 28, radiusFull, replayWhite.Alpha(0.14))
							ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(1)).Children(func() {
								ui.Text(it.ArtistName).Style(
									s.FontSize(12.5), s.FontWeight(600), s.TextColor(replayWhite),
									s.SingleLine(true), s.Ellipsis("…"),
								)
								if it.Minutes > 0 {
									ui.Text(locales.ReplayCountMinutes(it.Minutes)).Style(
										s.FontSize(10.5), s.FontWeight(500), s.FontFeatures("tnum"),
										s.TextColor(replayWhite.Alpha(0.68)), s.SingleLine(true),
									)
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
	})
}

func (a *App) renderSlideTopListener(sl replayHighlightSlide) {
	ui.Column().Style(
		s.Width(s.Fill), s.Grow(1), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(14),
	).Children(func() {
		ui.Column().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(4)).Children(func() {
			replaySlideEyebrow(locales.ReplayReelTopListenerTitle(), replayGoldText)
			ui.Text(sl.ListenerNum).Style(
				s.FontSize(60), s.FontWeight(800), s.LetterSpacing(-2), s.LineHeight(0.95),
				s.FontFeatures("tnum"), s.TextColor(replayGoldText), s.SingleLine(true),
			)
			ui.Text(sl.ListenerTier).Style(
				displayStyleFor(sl.ListenerTier, 22), s.TextColor(replayGoldText),
				s.SingleLine(true), s.Ellipsis("…"),
			)
		})

		a.replaySlideArtwork(sl.ArtworkURL, sl.MotionVideoURL, 184, radiusFull, replayWhite.Alpha(0.14))

		ui.Column().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
			ui.Text(sl.PrimaryName).Style(
				displayStyleFor(sl.PrimaryName, 26), s.TextColor(replayWhite),
				s.SingleLine(true), s.Ellipsis("…"),
			)
			if sl.Minutes > 0 {
				ui.Text(locales.ReplayCountMinutes(sl.Minutes)).Style(
					s.FontSize(13.5), s.FontWeight(600), s.FontFeatures("tnum"),
					s.TextColor(replayWhite.Alpha(0.84)), s.SingleLine(true),
				)
			}
			if sl.ListenerHist != "" {
				ui.Text(sl.ListenerHist).Style(
					s.FontSize(12.5), s.FontWeight(600), s.FontFeatures("tnum"),
					s.TextColor(replayGoldText.Alpha(0.92)), s.SingleLine(true), s.Ellipsis("…"),
				)
			}
			if sl.ListenerCount > 1 {
				ui.Text(locales.ReplayInsightTopListenerTimes(sl.ListenerCount)).Style(
					s.FontSize(12), s.FontWeight(500), s.TextColor(replayWhite.Alpha(0.76)),
					s.SingleLine(true),
				)
			}
		})
	})
}

func (a *App) renderSlideTopSong(sl replayHighlightSlide) {
	ui.Column().Style(s.Width(s.Fill), s.Grow(1), s.Justify(s.SpaceBetween), s.Gap(12)).Children(func() {
		ui.Column().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(12)).Children(func() {
			a.replaySlideArtworkVignette(sl.ArtworkURL, sl.MotionVideoURL, 176, radiusTile, replayWhite.Alpha(0.14), 0)
			ui.Column().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(4)).Children(func() {
				replaySlideEyebrow(locales.ReplayReelTopSongTitle(), s.Color{})
				ui.Text(sl.PrimaryName).Style(
					displayStyleFor(sl.PrimaryName, 24), s.TextColor(replayWhite),
					s.SingleLine(true), s.Ellipsis("…"),
				)
				if sl.SecondaryName != "" {
					ui.Text(sl.SecondaryName).Style(
						s.FontSize(14), s.FontWeight(600), s.TextColor(replayWhite.Alpha(0.80)),
						s.SingleLine(true), s.Ellipsis("…"),
					)
				}
				fmtPlays := replayHighlightFormatInt(sl.PlayCount)
				sub := locales.ReplayCountPlays(sl.PlayCount)
				if sl.UniqueCount > 0 {
					sub = locales.ReplayReelTopSongSub(fmtPlays, sl.UniqueCount)
				}
				ui.Text(sub).Style(
					s.FontSize(12.5), s.FontWeight(600), s.FontFeatures("tnum"),
					s.TextColor(replayWhite.Alpha(0.86)), s.SingleLine(true), s.Ellipsis("…"),
				)
				if sl.PeakMonth >= 1 && sl.PeakMonth <= 12 {
					ui.Text(locales.ReplayInsightPeakMonth(replayHighlightMonthName(sl.PeakMonth, false))).Style(
						s.FontSize(12), s.FontWeight(500), s.TextColor(replayWhite.Alpha(0.72)),
						s.SingleLine(true),
					)
				}
			})
		})

		if len(sl.MiniList) > 1 {
			replaySlideHairline()
			renderReplayMiniLadder(sl.MiniList)
		}
	})
}

func (a *App) renderSlideTopAlbum(sl replayHighlightSlide) {
	ui.Column().Style(
		s.Width(s.Fill), s.Grow(1), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(14),
	).Children(func() {
		ui.Box().Style(s.Height(2))

		ui.Column().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(16)).Children(func() {
			a.replaySlideArtwork(sl.ArtworkURL, sl.MotionVideoURL, 212, radiusTile, replayWhite.Alpha(0.14))
			ui.Column().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(5)).Children(func() {
				replaySlideEyebrow(locales.ReplayReelTopAlbumTitle(), s.Color{})
				ui.Text(sl.PrimaryName).Style(
					displayStyleFor(sl.PrimaryName, 26), s.TextColor(replayWhite),
					s.SingleLine(true), s.Ellipsis("…"),
				)
				if sl.SecondaryName != "" {
					ui.Text(sl.SecondaryName).Style(
						s.FontSize(14.5), s.FontWeight(600), s.TextColor(replayWhite.Alpha(0.82)),
						s.SingleLine(true), s.Ellipsis("…"),
					)
				}
				fmtMin := replayHighlightFormatInt(sl.Minutes)
				sub := locales.ReplayCountMinutes(sl.Minutes)
				if sl.UniqueCount > 0 {
					sub = locales.ReplayReelTopAlbumSub(fmtMin, sl.UniqueCount)
				}
				ui.Text(sub).Style(
					s.FontSize(13.5), s.FontWeight(600), s.FontFeatures("tnum"),
					s.TextColor(replayWhite.Alpha(0.86)), s.SingleLine(true), s.Ellipsis("…"),
				)
			})
		})

		// Loop song callout ONLY when TopSong != nil.
		if sl.LoopSongName != "" {
			ui.Column().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
				replaySlideHairline()
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.Center), s.Gap(7)).Children(func() {
					ui.Icon(icNote).Style(s.FontSize(13), s.TextColor(replayWhite.Alpha(0.80)), s.NoShrink(true))
					ui.Text("On loop: "+sl.LoopSongName).Style(
						s.FontSize(13), s.FontWeight(600), s.TextColor(replayWhite.Alpha(0.92)),
						s.SingleLine(true), s.Ellipsis("…"),
					)
				})
			})
		} else {
			ui.Box().Style(s.Height(2))
		}
	})
}

func (a *App) renderSlideMilestones(sl replayHighlightSlide) {
	ui.Column().Style(s.Width(s.Fill), s.Grow(1), s.Gap(14)).Children(func() {
		ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
			replaySlideEyebrow(locales.ReplayReelMilestonesTitle(), s.Color{})
			sub := locales.ReplayReelMilestonesSub(sl.AchievedCount)
			ui.Text(sub).Style(
				displayStyleFor(sub, 24), s.TextColor(replayWhite),
				s.SingleLine(true), s.Ellipsis("…"),
			)
		})

		replaySlideHairline()

		ui.Column().Style(s.Width(s.Fill), s.Grow(1), s.Justify(s.SpaceBetween), s.Gap(12)).Children(func() {
			for i, m := range sl.Milestones {
				if i > 0 {
					replaySlideHairline()
				}
				badgeArt := cmp.Or(strings.TrimSpace(m.ArtworkDarkURL), strings.TrimSpace(m.ArtworkLightURL))
				title := cmp.Or(strings.TrimSpace(m.Name), strings.TrimSpace(m.Value))
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(14)).Children(func() {
					a.replaySlideArtwork(badgeArt, "", 76, radiusTile, replayWhite.Alpha(0.16))
					ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(4)).Children(func() {
						ui.Text(title).Style(
							displayStyleFor(title, 20), s.FontFeatures("tnum"), s.TextColor(replayWhite),
							s.SingleLine(true), s.Ellipsis("…"),
						)
						if d := strings.TrimSpace(m.DateReached); d != "" {
							ui.Text(locales.ReplayMilestoneReached(d)).Style(
								s.FontSize(12.5), s.FontWeight(600), s.FontFeatures("tnum"),
								s.TextColor(replayWhite.Alpha(0.80)), s.SingleLine(true),
							)
						}
					})
				})
			}
		})
	})
}

func (a *App) renderSlideStreakGenres(sl replayHighlightSlide) {
	ui.Column().Style(s.Width(s.Fill), s.Grow(1), s.Justify(s.SpaceBetween), s.Gap(16)).Children(func() {
		if sl.Streak != nil {
			ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
				replaySlideEyebrow(locales.ReplayKpiStreak(), s.Color{})
				days := locales.ReplayCountDays(sl.Streak.LengthInDays)
				ui.Text(days).Style(
					s.FontSize(44), s.FontWeight(800), s.LetterSpacing(-1.5), s.LineHeight(1.02),
					s.FontFeatures("tnum"), s.TextColor(replayWhite), s.SingleLine(true),
				)
				if sl.Streak.StartDate != "" || sl.Streak.EndDate != "" {
					span := strings.TrimSpace(sl.Streak.StartDate)
					if sl.Streak.EndDate != "" {
						span += " – " + strings.TrimSpace(sl.Streak.EndDate)
					}
					ui.Text(span).Style(
						s.FontSize(13), s.FontWeight(600), s.FontFeatures("tnum"),
						s.TextColor(replayWhite.Alpha(0.76)), s.SingleLine(true),
					)
				}
			})
		}

		if sl.Streak != nil && len(sl.GenreBars) > 0 {
			replaySlideHairline()
		}

		if len(sl.GenreBars) > 0 {
			ui.Column().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
				replaySlideEyebrow(locales.ReplaySectionTopGenres(), s.Color{})
				for _, g := range sl.GenreBars {
					ratio := g.Ratio
					ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
						ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
							ui.Text(g.Name).Style(
								s.FontSize(13.5), s.FontWeight(600), s.TextColor(replayWhite),
								s.SingleLine(true), s.Ellipsis("…"), s.Shrink(1),
							)
							if g.Minutes > 0 {
								ui.Text(locales.ReplayCountMinutes(g.Minutes)).Style(
									s.FontSize(12), s.FontWeight(600), s.FontFeatures("tnum"),
									s.TextColor(replayWhite.Alpha(0.76)), s.SingleLine(true), s.NoShrink(true),
								)
							}
						})
						// Frameless continuous proportional bar (U-11).
						ui.Box().Style(
							s.Width(s.Fill), s.Height(5), s.Radius(radiusFull),
							s.Background(replayWhite.Alpha(0.20)), s.Overflow(s.Clip),
						).Children(func() {
							ui.Box().Style(
								s.Width(s.Percent(ratio*100)), s.Height(s.Fill),
								s.Radius(radiusFull), s.Background(replayWhite.Alpha(0.92)),
							)
						})
					})
				}
			})
		}
	})
}

func (a *App) renderSlideOutro(period *client.ReplayPeriod, sl replayHighlightSlide) {
	ui.Column().Style(s.Width(s.Fill), s.Grow(1), s.Justify(s.SpaceBetween), s.Gap(12)).Children(func() {
		ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
			title := locales.ReplayReelOutroTitle(sl.YearLabel)
			ui.Text(title).Style(
				displayStyleFor(title, 34), s.TextColor(replayWhite), s.SingleLine(true), s.Ellipsis("…"),
			)
			if sl.TotalMinutes > 0 {
				ui.Row().Style(s.Align(s.Baseline), s.Gap(6)).Children(func() {
					ui.Text(replayHighlightFormatInt(sl.TotalMinutes)).Style(
						s.FontSize(26), s.FontWeight(800), s.FontFeatures("tnum"),
						s.TextColor(replayWhite), s.SingleLine(true),
					)
					ui.Text(locales.ReplayUnitMin()).Style(
						s.FontSize(13), s.FontWeight(600), s.TextColor(replayWhite.Alpha(0.80)),
						s.SingleLine(true),
					)
				})
			}
		})

		if len(sl.CoverArtworks) > 0 {
			ui.Row().Style(s.Align(s.Center), s.Gap(10)).Children(func() {
				for _, u := range sl.CoverArtworks {
					a.replaySlideArtwork(u, "", 62, radiusMenu, replayWhite.Alpha(0.16))
				}
			})
		}

		// Clean hairline-separated summary poster rows.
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
			ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
				for i, row := range rows {
					if i > 0 {
						replaySlideHairline()
					}
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(10)).Children(func() {
						ui.Text(row.label).Style(
							s.FontSize(12), s.FontWeight(600), s.TextColor(replayWhite.Alpha(0.74)),
							s.SingleLine(true), s.NoShrink(true),
						)
						ui.Text(row.value).Style(
							s.FontSize(14), s.FontWeight(700), s.TextColor(replayWhite),
							s.SingleLine(true), s.Ellipsis("…"), s.Shrink(1),
						)
					})
				}
			})
		}

		// Primary Outro CTAs: Export Share Card & Play Replay Playlist.
		ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
			exportLbl := locales.ReplayExportCard()
			if a.replay.shareLoading {
				exportLbl = locales.ReplayExporting()
			}
			exportBtn := ui.ButtonBase().Key("replay-outro-export").Label(exportLbl).Disabled(a.replay.shareLoading).Style(
				s.Width(s.Fill), s.Height(42), s.Radius(radiusFull), s.Padding(0, 18), s.Gap(8),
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
					s.FontSize(13.5), s.FontWeight(700), s.TextColor(replayDarkInk), s.SingleLine(true),
				)
			})

			if sl.Playlist != nil && strings.TrimSpace(sl.Playlist.ID) != "" {
				plTitle := cmp.Or(strings.TrimSpace(sl.Playlist.Title), strings.TrimSpace(sl.Playlist.Name))
				if plTitle == "" {
					plTitle = fmt.Sprintf("%s %s", locales.ReplayTitle(), sl.YearLabel)
				}
				playLbl := locales.PlayerPlay() + " " + plTitle
				playBtn := ui.ButtonBase().Key("replay-outro-play-playlist").Label(playLbl).Style(
					s.Width(s.Fill), s.Height(40), s.Radius(radiusFull), s.Padding(0, 18), s.Gap(8),
					s.Align(s.Center), s.Justify(s.Center),
					s.Background(replayWhite.Alpha(0.18)),
					s.BorderWidth(1), s.BorderColor(replayWhite.Alpha(0.28)),
					s.Hover(s.Background(replayWhite.Alpha(0.26))),
					s.Pressed(s.Background(replayWhite.Alpha(0.32))),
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

func renderReplayMiniLadder(rows []replayRankRow) {
	ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
		for _, r := range rows {
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
				ui.Text(strconv.Itoa(r.Rank)).Style(
					s.Width(18), s.NoShrink(true),
					s.FontSize(11.5), s.FontWeight(700), s.FontFeatures("tnum"),
					s.TextColor(replayWhite.Alpha(0.62)), s.SingleLine(true),
				)
				ui.Text(r.Title).Style(
					s.Grow(1), s.MinWidth(0),
					s.FontSize(12.5), s.FontWeight(600), s.TextColor(replayWhite),
					s.SingleLine(true), s.Ellipsis("…"),
				)
				ui.Text(r.Detail).Style(
					s.NoShrink(true),
					s.FontSize(11.5), s.FontWeight(600), s.FontFeatures("tnum"),
					s.TextColor(replayWhite.Alpha(0.74)), s.SingleLine(true),
				)
			})
		}
	})
}

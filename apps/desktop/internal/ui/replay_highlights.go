package ui

import (
	"cmp"
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/SyngUp/amcore-hiro-go/player"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/listening"
	"amdl/apps/desktop/internal/store"
	playerui "amdl/apps/desktop/internal/ui/player"
	"amdl/internal/client"
)

const (
	replayWheelCooldown   = 150 * time.Millisecond
	replaySlideAnimDur    = 360 * time.Millisecond
	replayColorAnimDur    = 350 * time.Millisecond
	replayMonthDur        = 230 * time.Millisecond
	replayOpenDur         = 470 * time.Millisecond
	replayBottomBarHeight = float32(40)
)

// ReplayUnlockAudio, when wired by the host application (such as js/wasm Web
// Audio unlock), is invoked synchronously inside user click gestures before
// starting Highlight Reel preview audio.
var ReplayUnlockAudio func() error

// replayPreviewDeckFactory allows unit tests to inject a deterministic
// PreviewDeck without opening real audio output devices.
var replayPreviewDeckFactory func(opts listening.PreviewDeckOptions) *listening.PreviewDeck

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
	rs := &a.Store.Replay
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
		rs := &a.Store.Replay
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
	a.replay.gesture = replayGesture{}

	_, slides := a.replayDeck(pid)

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
	a.replay.chapter = ""
	if len(slides) > 0 {
		a.replay.chapter = slides[startIdx].Kind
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

	// Sync preview playback immediately if data is ready.
	a.syncReplayHighlightSlideAudio(slides, startIdx, true)
	a.bumpReplayUI()
}

// closeReplayHighlights dismisses the Highlight Reel overlay, persists the
// resume index (or marks the period watched on the final slide), closes the
// preview deck, and optionally resumes the previously paused main player.
func (a *App) closeReplayHighlights(resumeMain bool) {
	pid := strings.TrimSpace(a.replay.periodID)
	wasOpen := a.replay.highlightsOpen

	if wasOpen && pid != "" {
		_, slides := a.replayDeck(pid)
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
		_, slides := a.replayDeck(a.replay.periodID)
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
		return !a.PageMotion || ui.Untrack(func() bool { return c.Preferences().ReduceMotion })
	}
	return false
}

func (a *App) stepReplayHighlightSlide(delta int) bool {
	if delta == 0 || !a.replay.highlightsOpen || a.replay.shareOpen {
		return false
	}
	_, slides := a.replayDeck(a.replay.periodID)
	if len(slides) == 0 {
		return false
	}
	next := max(0, min(len(slides)-1, a.replay.highlightsSlide+delta))
	if next == a.replay.highlightsSlide {
		return false
	}
	return a.goToReplayHighlightSlide(slides, next)
}

func (a *App) goToReplayHighlightSlide(slides []replayHighlightSlide, next int) bool {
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
	a.startReplayTurn(cur, next, dir)
	a.replay.chapter = slides[next].Kind
	a.replay.highlightsSlide = next

	a.syncReplayHighlightSlideAudio(slides, next, false)
	a.bumpReplayUI()
	return true
}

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

func (a *App) watchReplayRevs() {
	a.ensureSignals()
	_ = a.sig.revReplay.Get()
	_ = a.sig.revReplayUI.Get()
}

func (a *App) replaySlideTransitionActive() bool {
	a.watchReplayRevs()
	if a.replay.slideAnim == nil {
		return false
	}
	return a.replay.slideAnim.Get() < 1 &&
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
	inFlight := t < 1 && a.replay.slideDir != 0 && from >= 0 && from < len(sls) && from != idx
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

func (a *App) activeHighlightSlide() (*client.ReplayPeriod, []replayHighlightSlide, int) {
	a.watchReplayRevs()
	p, sls := a.replayDeck(a.replay.periodID)
	idx := a.replay.highlightsSlide
	if len(sls) > 0 {
		idx = max(0, min(idx, len(sls)-1))
	}
	return p, sls, idx
}

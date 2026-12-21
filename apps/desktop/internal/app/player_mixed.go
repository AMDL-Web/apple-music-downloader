package app

import (
	"context"
	"errors"
	"os"
	"slices"
	"time"

	"github.com/SyngUp/amcore-hiro-go/queue"
	"github.com/egoist/mygo"

	"amdl/apps/desktop/internal/listening"
	"amdl/apps/desktop/internal/playerstate"
	"amdl/apps/desktop/locales"
)

const mixedPreviousRestartThreshold = 3 * time.Second

type mixedQueue struct {
	tracks              []listening.Track
	order               queue.Order
	displayIndex        int
	selectionID         uint64
	orderDirty          bool
	audioRunStart       int
	audioRunEnd         int
	audioRunInvalidated bool
	audioRunPinnedIdx   int
}

func (m *mixedQueue) trackAt(displayIdx int) (listening.Track, bool) {
	if m == nil || displayIdx < 0 || displayIdx >= len(m.order.Order) {
		return listening.Track{}, false
	}
	origIdx := m.order.Occurrence(displayIdx)
	if origIdx < 0 || origIdx >= len(m.tracks) {
		return listening.Track{}, false
	}
	return m.tracks[origIdx], true
}

func (m *mixedQueue) current() (listening.Track, bool) {
	if m == nil {
		return listening.Track{}, false
	}
	return m.trackAt(m.displayIndex)
}

func (m *mixedQueue) orderSlice() []int {
	if m == nil {
		return nil
	}
	return append([]int(nil), m.order.Order...)
}

func (m *mixedQueue) takeOrderUpdate() []int {
	if m == nil || !m.orderDirty {
		return nil
	}
	m.orderDirty = false
	return m.orderSlice()
}

// audioRunBounds returns the half-open display range [start, end) of contiguous
// audio tracks surrounding displayIdx so adjacent songs inside a mixed queue
// share one embedded audio session (gapless playback, crossfade, prefetch, and
// lyrics lookahead) without crossing the video decoder boundary.
func (m *mixedQueue) audioRunBounds(displayIdx int) (start, end int) {
	if m == nil || displayIdx < 0 || displayIdx >= len(m.order.Order) {
		return 0, 0
	}
	t, ok := m.trackAt(displayIdx)
	if !ok || t.IsVideo {
		return 0, 0
	}
	start, end = displayIdx, displayIdx+1
	for start > 0 {
		prev, ok := m.trackAt(start - 1)
		if !ok || prev.IsVideo {
			break
		}
		start--
	}
	for end < len(m.order.Order) {
		next, ok := m.trackAt(end)
		if !ok || next.IsVideo {
			break
		}
		end++
	}
	return start, end
}

func (m *mixedQueue) inValidAudioRun(displayIdx int) bool {
	return m != nil && !m.audioRunInvalidated && m.audioRunEnd > m.audioRunStart &&
		displayIdx >= m.audioRunStart && displayIdx < m.audioRunEnd
}

func queueHasVideo(q []listening.Track) bool {
	return slices.ContainsFunc(q, func(t listening.Track) bool { return t.IsVideo })
}

func (a *App) stopAudioSessionOnly() {
	if a.player.session != nil {
		if a.log != nil {
			a.log.Debug("player stop audio", "queue", a.player.sequence)
		}
		a.player.session.cancel()
		a.player.session = nil
	}
}

func (a *App) playMixedQueue(q []listening.Track, start listening.Start) {
	p := a.view.Player
	if p == nil || !p.CanPlayVideo() || a.quitting || a.player.library == nil {
		return
	}
	if start.Index < 0 || start.Index >= len(q) {
		return
	}
	a.endInspection()
	a.cancelDormantLyrics()
	a.stopAudioSessionOnly()
	a.stopVideoSessionOnly()

	mq := &mixedQueue{
		tracks: append([]listening.Track(nil), q...),
		order:  queue.Order{Repeat: start.Repeat},
	}
	if listening.ValidOrder(start.Order, len(q)) {
		mq.order.Order = slices.Clone(start.Order)
		mq.order.Shuffle = start.Shuffle
	} else {
		mq.order.Reorder(len(q), start.Index, start.Shuffle)
	}
	mq.displayIndex = mq.order.IndexOf(start.Index)
	if mq.displayIndex < 0 {
		mq.displayIndex = 0
	}
	a.player.mixed = mq

	start.Volume = a.playerVolume()
	start.Order = mq.orderSlice()
	if start.Origin == (listening.Origin{}) {
		start.Origin = q[start.Index].Origin
	}
	if start.Account == "" {
		start.Account = q[start.Index].Account
	}
	if start.Storefront == "" {
		start.Storefront = q[start.Index].Storefront
	}
	p.SwitchingStream.Set("")
	p.Begin(q, start)
	a.syncPlayerSnapshot(true)
	if a.player.off == nil && a.headless == nil && a.preview == nil {
		a.player.off = mygo.NowPlaying.OnCommand(a.mediaCommand)
	}
	if a.player.off != nil {
		a.updateMedia(listening.Status{}, p.State.Peek())
	}
	a.startMixedDisplayIndex(mq, mq.displayIndex, "", start.Position)
}

func (a *App) currentMixedSelectionID(mq *mixedQueue) uint64 {
	var cur uint64
	if mq != nil {
		cur = mq.selectionID
	}
	if a.view != nil && a.view.Player != nil {
		if uiSel := a.view.Player.State.Peek().SelectionID; uiSel > cur {
			cur = uiSel
		}
	}
	return cur
}

func (a *App) advanceMixedSelectionID(mq *mixedQueue) uint64 {
	sel := a.currentMixedSelectionID(mq) + 1
	if mq != nil {
		mq.selectionID = sel
	}
	return sel
}

func (a *App) startMixedDisplayIndex(mq *mixedQueue, displayIndex int, quality string, resumePos time.Duration) {
	if mq == nil || displayIndex < 0 || displayIndex >= len(mq.order.Order) {
		return
	}
	mq.displayIndex = displayIndex
	track, ok := mq.current()
	if !ok {
		return
	}
	a.advanceMixedSelectionID(mq)
	if a.view != nil && a.view.Player != nil {
		a.view.Player.SwitchingStream.Set("")
	}

	if track.IsVideo {
		mq.audioRunStart, mq.audioRunEnd, mq.audioRunInvalidated, mq.audioRunPinnedIdx = 0, 0, false, 0
		a.stopAudioSessionOnly()
		a.startVideoTrack(mq, track, displayIndex, quality, resumePos, true)
		return
	}

	// Contiguous audio tracks inside a mixed queue run on the shared embedded
	// PCM audio engine so adjacent songs keep prefetch and seamless handoff.
	a.stopVideoSessionOnly()
	a.startAudioRunInMixed(mq, displayIndex, resumePos)
}

func (a *App) startAudioRunInMixed(mq *mixedQueue, displayIndex int, resumePos time.Duration) {
	p, lib := a.view.Player, a.player.library
	if p == nil || lib == nil || a.quitting {
		return
	}
	track, ok := mq.trackAt(displayIndex)
	if !ok || track.IsVideo {
		return
	}
	runStart, runEnd := mq.audioRunBounds(displayIndex)
	if runEnd <= runStart {
		return
	}
	mq.audioRunStart = runStart
	mq.audioRunEnd = runEnd
	mq.audioRunInvalidated = false
	mq.audioRunPinnedIdx = displayIndex - runStart

	wait := a.player.lastDone
	if old := a.player.session; old != nil {
		old.cancel()
		a.player.session = nil
	}
	if err := unlockPlayer(); err != nil {
		a.pushMixedStatus(mq, listening.Status{
			ID: track.ID, Index: displayIndex, Volume: a.playerVolume(),
			Shuffle: mq.order.Shuffle, Repeat: mq.order.Repeat, Failure: "session",
		})
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &session{
		cancel: cancel, done: make(chan struct{}),
		commands:    make(chan listening.Command, 16),
		volume:      make(chan float64, 1),
		preferences: make(chan playerstate.AudioPreferences, 1),
	}
	a.player.sequence++
	a.player.session = s
	a.player.lastDone = s.done

	runLen := runEnd - runStart
	runIDs := make([]string, runLen)
	runTracks := make([]listening.Track, runLen)
	queueOverrides := p.StreamOverrides()
	for i := range runLen {
		occ := mq.order.Occurrence(runStart + i)
		tr := mq.tracks[occ]
		if ov, ok := queueOverrides[occ]; ok {
			tr.StreamOverride = ov
		}
		runTracks[i] = tr
		runIDs[i] = tr.ID
	}
	engineRepeat := queue.RepeatOff
	if mq.order.Repeat == queue.RepeatOne {
		engineRepeat = queue.RepeatOne
	}
	start := listening.Start{
		IDs:              runIDs,
		Index:            displayIndex - runStart,
		Position:         max(0, resumePos),
		Volume:           a.playerVolume(),
		Cache:            a.playerCache(),
		AudioPreferences: a.playerPreferences(a.settings.AudioPreferences),
		StreamOverrides:  streamOverridesForTracks(runTracks),
		PreferredStream:  p.PreferredStream(),
		Origin:           track.Origin,
		Account:          track.Account,
		Storefront:       track.Storefront,
		Repeat:           engineRepeat,
	}
	baseSelection := a.currentMixedSelectionID(mq)
	lib.SetListeningHistory(start.ListeningHistory)
	a.pushMixedStatus(mq, listening.Status{
		SelectionID: baseSelection,
		ID:          track.ID,
		Index:       displayIndex,
		Loading:     true,
		Position:    start.Position,
		Duration:    track.Duration,
		Volume:      a.playerVolume(),
		Shuffle:     mq.order.Shuffle,
		Repeat:      mq.order.Repeat,
	})

	language := locales.Current()
	go func() {
		defer close(s.done)
		defer cancel()
		if wait != nil {
			<-wait
		}
		if ctx.Err() != nil {
			return
		}
		post := func(fn func()) {
			a.postNoSync(func() {
				if a.player.session == s && a.player.mixed == mq && !a.quitting {
					fn()
				}
			})
		}
		controls := listening.Controls{
			Commands: s.commands, Volume: s.volume, Preferences: s.preferences, LyricLanguage: language,
			BypassResolverCache: s.clearResolver.Load,
			NoPrefetch:          os.Getenv("BROWSER_LOW_PRESSURE") == "1",
		}
		var advanced bool
		err := lib.Play(ctx, start, controls, func(st listening.Status) {
			post(func() {
				a.handleMixedAudioStatus(mq, s, runStart, runEnd, baseSelection, &advanced, st)
			})
		}, func(id string, lines []listening.Line) {
			post(func() {
				if p.State.Peek().ID == id {
					p.Lines.Set(lines)
				}
			})
		})
		if start.Cache != "" && s.clearResolver.Load() {
			if clearErr := lib.ClearResolverCache(start.Cache); clearErr != nil && a.log != nil {
				a.log.Warn("clear playback metadata", "reason", playerError(clearErr))
			}
		}
		post(func() {
			if errors.Is(err, context.Canceled) {
				return
			}
			a.failPlayback(err)
		})
	}()
}

func (a *App) handleMixedAudioStatus(mq *mixedQueue, s *session, runStart, runEnd int, baseSelection uint64, advanced *bool, st listening.Status) {
	if a.view == nil || a.view.Player == nil || mq == nil {
		return
	}
	p := a.view.Player
	if st.SelectionID == 0 {
		st.SelectionID = baseSelection
	}
	curSelection := p.State.Peek().SelectionID
	if mq.audioRunInvalidated {
		if !*advanced && st.SelectionID == curSelection && st.Failure == "" && (st.Ended || st.Index != mq.audioRunPinnedIdx) {
			if nextIdx := mq.order.AutoNext(mq.displayIndex); nextIdx >= 0 {
				*advanced = true
				a.startMixedDisplayIndex(mq, nextIdx, "", 0)
				return
			}
			if st.Index != mq.audioRunPinnedIdx {
				*advanced = true
				a.stopAudioSessionOnly()
				st.ID = p.State.Peek().ID
				st.Index = mq.displayIndex
				st.Playing = false
				st.Loading = false
				st.Ended = true
				st.Shuffle = mq.order.Shuffle
				st.Repeat = mq.order.Repeat
				st.Order = mq.takeOrderUpdate()
				a.commitAudioStatus(s, st)
				return
			}
		}
		st.Index = mq.displayIndex
	} else {
		dispIdx := runStart + st.Index
		if st.SelectionID == curSelection && dispIdx >= runStart && dispIdx < runEnd {
			mq.displayIndex = dispIdx
		}
		if dispIdx >= runStart && dispIdx < runEnd {
			st.Index = dispIdx
		} else {
			st.Index = mq.displayIndex
		}
		// Advance through the mixed queue strictly on authoritative natural end.
		if !*advanced && st.SelectionID == curSelection && st.Ended && st.Failure == "" {
			if nextIdx := mq.order.AutoNext(mq.displayIndex); nextIdx >= 0 {
				*advanced = true
				a.startMixedDisplayIndex(mq, nextIdx, "", 0)
				return
			}
		}
	}
	st.Shuffle = mq.order.Shuffle
	st.Repeat = mq.order.Repeat
	st.Order = mq.takeOrderUpdate()
	a.commitAudioStatus(s, st)
}

func (a *App) pushMixedStatus(mq *mixedQueue, st listening.Status) {
	if mq != nil {
		if sel := a.currentMixedSelectionID(mq); st.SelectionID < sel {
			st.SelectionID = sel
		} else if st.SelectionID > mq.selectionID {
			mq.selectionID = st.SelectionID
		}
		if st.Order == nil {
			st.Order = mq.takeOrderUpdate()
		}
	} else if a.view != nil && a.view.Player != nil {
		if sel := a.view.Player.State.Peek().SelectionID; st.SelectionID < sel {
			st.SelectionID = sel
		}
	}
	a.commitPlayerStatus(st)
}

func (a *App) sendMixedAudioSeek(seconds float64) bool {
	s := a.player.session
	if s == nil || a.view == nil || a.view.Player == nil {
		return false
	}
	p := a.view.Player
	cmd := listening.Command{Action: "seek", Value: seconds}
	seek := p.State.Peek().SeekTarget
	if seek != nil {
		cmd.SeekToken = seek.Token
	}
	select {
	case s.commands <- cmd:
		a.syncPlayerSeekSnapshot(seconds)
		if a.log != nil {
			a.log.Debug("player command", "queue", a.player.sequence, "action", "seek", "value", seconds)
		}
		return true
	default:
		if seek != nil {
			seek.Prepare(-1)
		}
		if a.log != nil {
			a.log.Warn("player busy", "action", "seek")
		}
		return false
	}
}

func (a *App) jumpMixedAudioRun(mq *mixedQueue, displayIdx int) bool {
	s := a.player.session
	if s == nil || !mq.inValidAudioRun(displayIdx) || a.view == nil || a.view.Player == nil {
		return false
	}
	if err := unlockPlayer(); err != nil {
		a.failPlayback(err)
		return true
	}
	p := a.view.Player
	before := p.State.Peek()
	selID := a.currentMixedSelectionID(mq) + 1
	cmd := listening.Command{
		Action:      "playAt",
		Value:       float64(displayIdx - mq.audioRunStart),
		SelectionID: selID,
	}
	select {
	case s.commands <- cmd:
		mq.selectionID = selID
		mq.displayIndex = displayIdx
		p.PreviewSelection(listening.Command{
			Action:      "playAt",
			Value:       float64(displayIdx),
			SelectionID: selID,
		})
		if a.player.off != nil {
			a.updateMedia(before, p.State.Peek())
		}
		a.syncPlayerSnapshot(true)
		if a.log != nil {
			a.log.Debug("player command", "queue", a.player.sequence, "action", "playAt", "value", displayIdx)
		}
		return true
	default:
		if a.log != nil {
			a.log.Warn("player busy", "action", "playAt")
		}
		return false
	}
}

func (a *App) handleMixedCommand(action string, value float64) bool {
	mq := a.player.mixed
	if mq == nil && !a.hasActiveVideoSession() {
		return false
	}
	if a.handleVideoCommand(mq, action, value) {
		return true
	}
	if mq == nil {
		return false
	}
	switch action {
	case "next":
		if nextIdx := mq.order.Step(mq.displayIndex, 1); nextIdx >= 0 {
			if !a.jumpMixedAudioRun(mq, nextIdx) {
				a.startMixedDisplayIndex(mq, nextIdx, "", 0)
			}
		}
		return true
	case "previous":
		if a.view != nil && a.view.Player != nil && a.view.Player.State.Peek().Position > mixedPreviousRestartThreshold {
			if !a.sendMixedAudioSeek(0) && a.player.session == nil {
				a.startMixedDisplayIndex(mq, mq.displayIndex, "", 0)
			}
			return true
		}
		if prevIdx := mq.order.Step(mq.displayIndex, -1); prevIdx >= 0 {
			if !a.jumpMixedAudioRun(mq, prevIdx) {
				a.startMixedDisplayIndex(mq, prevIdx, "", 0)
			}
		} else {
			a.sendMixedAudioSeek(0)
		}
		return true
	case "playAt":
		idx := int(value)
		if idx >= 0 && idx < len(mq.order.Order) {
			if !a.jumpMixedAudioRun(mq, idx) {
				a.startMixedDisplayIndex(mq, idx, "", 0)
			}
		}
		return true
	case "shuffle":
		on := value != 0
		oldDisplayIdx := mq.displayIndex
		origIdx := mq.order.Occurrence(oldDisplayIdx)
		if origIdx < 0 {
			origIdx = 0
		}
		mq.order.Reorder(len(mq.tracks), origIdx, on)
		mq.displayIndex = mq.order.IndexOf(origIdx)
		if mq.displayIndex < 0 {
			mq.displayIndex = 0
		}
		mq.orderDirty = true
		if a.player.session != nil && !mq.audioRunInvalidated {
			mq.audioRunPinnedIdx = oldDisplayIdx - mq.audioRunStart
			mq.audioRunInvalidated = true
		}
		if !a.syncVideoMixedOrder(mq) && a.view != nil && a.view.Player != nil {
			st := a.view.Player.State.Peek()
			st.Index = mq.displayIndex
			st.Shuffle = mq.order.Shuffle
			a.pushMixedStatus(mq, st)
		}
		return true
	case "repeat":
		mq.order.Repeat = ((int(value) % 3) + 3) % 3
		if s := a.player.session; s != nil {
			engineRepeat := queue.RepeatOff
			if mq.order.Repeat == queue.RepeatOne {
				engineRepeat = queue.RepeatOne
			}
			select {
			case s.commands <- listening.Command{Action: "repeat", Value: float64(engineRepeat)}:
			default:
			}
		}
		if !a.syncVideoMixedOrder(mq) && a.view != nil && a.view.Player != nil {
			st := a.view.Player.State.Peek()
			st.Repeat = mq.order.Repeat
			a.pushMixedStatus(mq, st)
		}
		return true
	}
	return false
}

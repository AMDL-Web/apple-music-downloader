package app

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/SyngUp/amcore-hiro-go/queue"
	"github.com/egoist/mygo"

	"amdl/apps/desktop/internal/listening"
	"amdl/apps/desktop/internal/playerstate"
	"amdl/apps/desktop/locales"
)

type mixedQueue struct {
	tracks       []listening.Track
	order        queue.Order
	displayIndex int
}

func (m *mixedQueue) current() (listening.Track, bool) {
	if m == nil || m.displayIndex < 0 || m.displayIndex >= len(m.order.Order) {
		return listening.Track{}, false
	}
	origIdx := m.order.Occurrence(m.displayIndex)
	if origIdx < 0 || origIdx >= len(m.tracks) {
		return listening.Track{}, false
	}
	return m.tracks[origIdx], true
}

func (m *mixedQueue) orderSlice() []int {
	if m == nil {
		return nil
	}
	return append([]int(nil), m.order.Order...)
}

func queueHasVideo(q []listening.Track) bool {
	return slices.ContainsFunc(q, func(t listening.Track) bool { return t.IsVideo })
}

func (a *App) stopAudioSessionOnly() {
	if a.player.session != nil {
		a.log.Debug("player stop audio", "queue", a.player.sequence)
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
	a.stopAudioSessionOnly()
	a.stopVideoSessionOnly()

	mq := &mixedQueue{
		tracks: append([]listening.Track(nil), q...),
		order:  queue.Order{Repeat: start.Repeat},
	}
	mq.order.Reorder(len(q), start.Index, start.Shuffle)
	mq.displayIndex = mq.order.IndexOf(start.Index)
	if mq.displayIndex < 0 {
		mq.displayIndex = 0
	}
	a.player.mixed = mq

	start.Volume = a.playerVolume()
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
	if a.player.off == nil && a.headless == nil && a.preview == nil {
		a.player.off = mygo.NowPlaying.OnCommand(a.mediaCommand)
	}
	a.startMixedDisplayIndex(mq, mq.displayIndex, "", 0)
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

	if track.IsVideo {
		a.stopAudioSessionOnly()
		a.startVideoTrack(mq, track, displayIndex, quality, resumePos, true)
		return
	}

	// Audio song inside a mixed queue uses the shared embedded audio engine.
	a.stopVideoSessionOnly()
	a.startSingleAudioInMixed(mq, track, displayIndex)
}

func (a *App) startSingleAudioInMixed(mq *mixedQueue, track listening.Track, displayIndex int) {
	p, lib := a.view.Player, a.player.library
	if p == nil || lib == nil || a.quitting {
		return
	}
	wait := a.player.lastDone
	if old := a.player.session; old != nil {
		old.cancel()
		a.player.session = nil
	}
	if err := unlockPlayer(); err != nil {
		a.pushMixedStatus(mq, listening.Status{
			ID: track.ID, Index: displayIndex, Volume: a.playerVolume(),
			Shuffle: mq.order.Shuffle, Repeat: mq.order.Repeat, Order: mq.orderSlice(), Failure: "session",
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

	start := listening.Start{
		IDs:              []string{track.ID},
		Index:            0,
		Volume:           a.playerVolume(),
		Cache:            a.playerCache(),
		AudioPreferences: a.playerPreferences(a.settings.AudioPreferences),
		Origin:           track.Origin,
		Account:          track.Account,
		Storefront:       track.Storefront,
		Repeat:           0,
	}
	lib.SetListeningHistory(start.ListeningHistory)
	a.pushMixedStatus(mq, listening.Status{
		ID:       track.ID,
		Index:    displayIndex,
		Loading:  true,
		Duration: track.Duration,
		Volume:   a.playerVolume(),
		Shuffle:  mq.order.Shuffle,
		Repeat:   mq.order.Repeat,
		Order:    mq.orderSlice(),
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
		}
		var advanced bool
		err := lib.Play(ctx, start, controls, func(st listening.Status) {
			post(func() {
				before := p.State.Peek()
				curIdx := mq.displayIndex
				st.Index = curIdx
				st.Shuffle = mq.order.Shuffle
				st.Repeat = mq.order.Repeat
				st.Order = mq.orderSlice()
				if st.SwitchID == s.switchID && !st.Switching && p.SwitchingStream.Peek() != "" {
					p.SwitchingStream.Set("")
				}
				// Advance through the mixed queue strictly on authoritative natural end.
				if !advanced && st.Ended && st.Failure == "" {
					if nextIdx := mq.order.AutoNext(curIdx); nextIdx >= 0 {
						advanced = true
						a.startMixedDisplayIndex(mq, nextIdx, "", 0)
						return
					}
				}
				p.Update(st)
				if a.player.off != nil {
					updateMedia(p, before, st)
				}
			})
		}, func(id string, lines []listening.Line) {
			post(func() {
				if p.State.Peek().ID == id {
					p.Lines.Set(lines)
				}
			})
		})
		if start.Cache != "" && s.clearResolver.Load() {
			if clearErr := lib.ClearResolverCache(start.Cache); clearErr != nil {
				a.log.Warn("clear playback metadata", "reason", playerError(clearErr))
			}
		}
		post(func() {
			if errors.Is(err, context.Canceled) {
				return
			}
			a.player.session = nil
			st := p.State.Peek()
			st.SeekTarget = nil
			st.Playing, st.Loading, st.Switching, st.Failure = false, false, false, "session"
			p.Update(st)
		})
	}()
}

func (a *App) pushMixedStatus(_ *mixedQueue, st listening.Status) {
	if a.view == nil || a.view.Player == nil {
		return
	}
	before := a.view.Player.State.Peek()
	a.view.Player.Update(st)
	if a.player.off != nil {
		updateMedia(a.view.Player, before, st)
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
			a.startMixedDisplayIndex(mq, nextIdx, "", 0)
		}
		return true
	case "previous":
		if prevIdx := mq.order.Step(mq.displayIndex, -1); prevIdx >= 0 {
			a.startMixedDisplayIndex(mq, prevIdx, "", 0)
		}
		return true
	case "playAt":
		idx := int(value)
		if idx >= 0 && idx < len(mq.order.Order) {
			a.startMixedDisplayIndex(mq, idx, "", 0)
		}
		return true
	case "shuffle":
		on := value != 0
		origIdx := mq.order.Occurrence(mq.displayIndex)
		if origIdx < 0 {
			origIdx = 0
		}
		mq.order.Reorder(len(mq.tracks), origIdx, on)
		mq.displayIndex = mq.order.IndexOf(origIdx)
		if mq.displayIndex < 0 {
			mq.displayIndex = 0
		}
		if !a.syncVideoMixedOrder(mq) && a.view != nil && a.view.Player != nil {
			st := a.view.Player.State.Peek()
			st.Index = mq.displayIndex
			st.Shuffle = mq.order.Shuffle
			st.Order = mq.orderSlice()
			a.pushMixedStatus(mq, st)
		}
		return true
	case "repeat":
		mq.order.Repeat = int(value)
		if !a.syncVideoMixedOrder(mq) && a.view != nil && a.view.Player != nil {
			st := a.view.Player.State.Peek()
			st.Repeat = mq.order.Repeat
			a.pushMixedStatus(mq, st)
		}
		return true
	}
	return false
}

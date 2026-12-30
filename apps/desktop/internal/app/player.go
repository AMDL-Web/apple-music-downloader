package app

import (
	"context"
	"runtime"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"

	"amdl/apps/desktop/internal/listening"
	"amdl/apps/desktop/internal/playerstate"
	appui "amdl/apps/desktop/internal/ui"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
)

func init() {
	appui.ReplayUnlockAudio = unlockPlayer
}

type playerHost struct {
	sequence     uint64
	library      *listening.Library
	detachRemote func()
	session      *session
	mixed        *mixedQueue
	videoHost
	lastDone         <-chan struct{} // serialize queue and idle inspection lifetimes
	inspectCancel    context.CancelFunc
	lyricsCancel     context.CancelFunc
	mediaArtCover    string
	mediaArtCancel   context.CancelFunc
	mediaUpdates     uint64
	off              func()
	volume           float64
	hasInitialVolume bool
	pendingDormant   struct {
		active  bool
		occ     int
		trackID string
		entry   string
		pos     time.Duration
		gen     uint64
	}
	state playerStateStore
}

func (a *App) clearPendingDormant() {
	wasActive := a.player.pendingDormant.active
	a.player.pendingDormant.active = false
	a.player.pendingDormant.gen++
	if wasActive && a.view != nil && a.view.Player != nil && a.player.session == nil && !a.hasActiveVideoSession() {
		a.view.Player.PlayingSignal.Set(false)
	}
}

type session struct {
	cancel        context.CancelFunc
	done          chan struct{}
	commands      chan listening.Command
	volume        chan float64
	preferences   chan playerstate.AudioPreferences
	lastVolumeLog time.Time
	switchID      uint64
	clearResolver atomic.Bool
}

func streamOverridesForTracks(tracks []listening.Track) map[int]playerstate.StreamSwitch {
	var overrides map[int]playerstate.StreamSwitch
	for i, track := range tracks {
		if !playerstate.IsKnownStreamSlot(track.StreamOverride.Slot) {
			continue
		}
		if overrides == nil {
			overrides = make(map[int]playerstate.StreamSwitch)
		}
		overrides[i] = track.StreamOverride
	}
	return overrides
}

func (a *App) playerVolume() float64 {
	if !a.player.hasInitialVolume {
		return listening.DefaultVolume
	}
	return a.player.volume
}

func (a *App) setPlayerVolume(v float64) {
	a.player.volume = clampUnit(v)
	a.player.hasInitialVolume = true
}

func (a *App) persistPlayerPrefs() {
	if runtime.GOOS != "js" || a.demo != nil {
		return
	}
	s := &a.player.state
	s.mu.Lock()
	if s.prefsTimer != nil {
		s.prefsTimer.Stop()
		s.prefsTimer = nil
	}
	s.prefsDirty = false
	s.mu.Unlock()
	saveBrowserPlayerPrefs(encodeBrowserPlayerPrefs(a.settings.AudioPreferences, a.settings.LyricDetail, a.settings.LyricSize, a.settings.SubtitleOffsetMS, a.settings.QualityMenu, a.playerVolume()))
}

func (a *App) initPlayer() {
	if a.demo != nil {
		return
	}
	p := appui.NewPlayback()
	p.HideCache = runtime.GOOS == "js"
	p.HideOutputDevice = !playerOutputSelectable()
	p.NotchAvailable = runtime.GOOS == "darwin"
	p.Configure = a.configurePlayer
	p.Inspect = a.inspectPlayer
	p.Play = a.play
	p.PreparePage = a.preparePlaybackPage
	p.Send = a.sendPlayer
	p.SwitchStream = a.switchPlayerStream
	p.SwitchVideoQuality = a.switchVideoQuality
	p.SwitchVideoAudio = a.switchVideoAudio
	p.SelectVideoSubtitle = a.selectVideoSubtitle
	p.LoadVideoChoices = a.loadVideoChoices
	if runtime.GOOS != "js" {
		p.ToggleVideoWindow = a.toggleVideoWindow
	}
	p.OnPaneChange = func(string) { a.syncPlayerSnapshot(true) }
	p.OnExpand = a.loadDormantLyrics
	a.view.Player = p
	a.loadInitialPlayerState()
	// Restore the persisted dormant queue before the window renders frame 0 so
	// the sidebar and mobile mini-players never pop in after backend connect.
	a.restorePlayerIfReady()
}

func (a *App) attachRemotePlayer(c *client.Client, showSourceChoice bool) {
	if a.view == nil || a.view.Player == nil || a.demo != nil || c == nil {
		return
	}
	lib := &listening.Library{Log: a.log}
	a.bindPlayer(lib, lib.AttachRemote(c), showSourceChoice)
}

func (a *App) bindPlayer(lib *listening.Library, detach func(), showSourceChoice bool) {
	if a.player.library != nil {
		a.disconnectPlayer()
	}
	a.player.library, a.player.detachRemote = lib, detach
	p := a.view.Player
	p.SongMotion = lib.SongMotion
	p.SongCredits = lib.SongCredits
	p.TrackStreams = lib.TrackStreams
	p.RemoteSource.Set(showSourceChoice)
	p.Available.Set(true)
	a.restorePlayerIfReady()
	if a.player.pendingDormant.active {
		req := a.player.pendingDormant
		a.player.pendingDormant.active = false
		a.player.pendingDormant.gen++
		if req.occ >= 0 && req.occ < len(p.Original) &&
			p.Original[req.occ].ID == req.trackID &&
			p.Original[req.occ].Entry == req.entry {
			if displayIdx, ok := p.DormantDisplayIndex(req.occ); ok {
				a.materializeDormant(displayIdx, req.pos)
				return
			}
		}
		p.PlayingSignal.Set(false)
		return
	}
	if p.Expanded.Peek() && p.Lines.Peek() == nil && p.Current().ID != "" {
		a.loadDormantLyrics()
	}
}

// rebindDisconnectPlayer detaches an active backend player during a same-target
// reconnect while keeping the restored dormant mini-player mounted on screen
// (retiring live audio/video streams and normalizing back to paused dormant).
func (a *App) rebindDisconnectPlayer() <-chan struct{} {
	a.clearPendingDormant()
	if a.view == nil || a.view.Player == nil {
		return nil
	}
	p := a.view.Player
	hasQueue := p.Current().ID != "" || a.hasActivePlayerSession()
	if hasQueue {
		a.syncPlayerSnapshot(true)
	}
	p.Available.Set(false)
	p.RemoteSource.Set(false)
	a.retirePlayback()
	p.SongMotion, p.SongCredits, p.TrackStreams = nil, nil, nil
	lib, detach := a.player.library, a.player.detachRemote
	a.player.library, a.player.detachRemote = nil, nil
	if hasQueue {
		s := &a.player.state
		s.mu.Lock()
		snap, ok := s.latest, s.hasLatest
		s.mu.Unlock()
		if ok && len(snap.Tracks) > 0 {
			if snap.Volume == nil {
				vol := a.playerVolume()
				snap.Volume = &vol
			}
			p.Restore(snap)
			a.syncNotchPlayback()
		} else {
			p.Clear()
			a.syncNotchPlayback()
		}
	} else {
		p.Clear()
		a.syncNotchPlayback()
	}
	_ = lib
	if detach == nil {
		return nil
	}
	if runtime.GOOS != "js" {
		detach()
		return nil
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		detach()
	}()
	return done
}

// Cut off the old UI immediately. The browser needs its JS event loop to
// settle RPCs and audio promises, so only native callers can wait in place.
func (a *App) disconnectPlayer() <-chan struct{} {
	a.clearPendingDormant()
	if a.view == nil || a.view.Player == nil {
		return nil
	}
	p := a.view.Player
	if p.Current().ID != "" || a.hasActivePlayerSession() {
		a.syncPlayerSnapshot(true)
	}
	if a.quitting {
		a.stopPlayerStateTimers()
		a.flushPlayerStateNow()
	}
	p.Available.Set(false)
	p.RemoteSource.Set(false)
	a.stopPlayback()
	p.SongMotion, p.SongCredits, p.TrackStreams = nil, nil, nil
	lib, detach, wait := a.player.library, a.player.detachRemote, a.player.lastDone
	a.player.library, a.player.detachRemote = nil, nil
	quit, history := a.quitting, a.settings.ListeningHistory
	if !quit && detach == nil {
		return nil
	}
	release := func() {
		if quit && history && lib != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
			lib.FinishHistory(ctx, wait)
			cancel()
		}
		if detach != nil {
			detach()
		}
		if quit {
			closePlayerOutput(wait)
		}
	}
	if runtime.GOOS != "js" {
		release()
		return nil
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		release()
	}()
	return done
}

func (a *App) stopPlayback() {
	a.retirePlayback()
	a.view.Player.Clear()
	a.syncNotchPlayback()
}

func (a *App) syncNotchPlayback() {
	if a.notch != nil {
		a.notch.syncPlayback()
	}
}

func (a *App) notchNeedsSpectrum() bool {
	return a.notch != nil && a.notch.needsSpectrum()
}

// The selected collection has artwork but no songs yet. Retire the old
// session now, without unmounting the player or waiting for teardown.
func (a *App) preparePlaybackPage() (float64, error) {
	a.retirePlayback()
	return a.playerVolume(), unlockPlayer()
}

func (a *App) retirePlayback() {
	a.endInspection()
	a.cancelDormantLyrics()
	a.cancelMediaArtwork()
	a.stopAudioSessionOnly()
	a.stopVideoSessionOnly()
	a.player.mixed = nil
	if a.player.off != nil {
		a.player.off()
		a.player.off = nil
		mygo.NowPlaying.Clear()
	}
}

func (a *App) sendPlayer(action string, value float64) {
	if action == "stop" {
		a.clearPendingDormant()
		a.stopPlayback()
		a.syncPlayerSnapshot(true)
		return
	}
	if action == "pause" {
		a.clearPendingDormant()
	}
	if a.handleMixedCommand(action, value) {
		return
	}
	if action == "volume" {
		a.setPlayerVolume(value)
		value = a.player.volume
		a.scheduleBrowserPlayerPrefsSave()
		s := a.player.session
		if s == nil {
			if a.view != nil && a.view.Player != nil {
				a.view.Player.DormantVolume(value)
			}
			a.scheduleVolumeStateSave()
			return
		}
		a.scheduleVolumeStateSave()
		// Only the UI writes this one-slot channel. Replace a pending
		// level instead of filling the FIFO reserved for transport keys.
		select {
		case <-s.volume:
		default:
		}
		s.volume <- value
		if value == 0 || time.Since(s.lastVolumeLog) >= time.Second {
			a.log.Debug("player volume", "queue", a.player.sequence, "value", value)
			s.lastVolumeLog = time.Now()
		}
		return
	}
	if s := a.player.session; s != nil {
		p := a.view.Player
		cmd := listening.Command{Action: action, Value: value}
		var seek *playerstate.SeekTarget
		switch action {
		case "seek":
			seek = p.State.Peek().SeekTarget
			if seek != nil {
				cmd.SeekToken = seek.Token
			}
		case "resume", "playAt", "next", "previous":
			if err := unlockPlayer(); err != nil {
				a.failPlayback(err)
				return
			}
			if action != "resume" {
				cmd.SelectionID = p.State.Peek().SelectionID + 1
			}
		}
		select {
		case s.commands <- cmd:
			if cmd.SelectionID != 0 {
				before := p.State.Peek()
				p.PreviewSelection(cmd)
				if a.player.off != nil {
					a.updateMedia(before, p.State.Peek())
				}
				a.syncPlayerSnapshot(true)
			}
			if action == "seek" {
				a.syncPlayerSeekSnapshot(value)
			}
			a.log.Debug("player command", "queue", a.player.sequence, "action", action, "value", value)
			// While opening a track, the decoder can only report Loading.
			// Mirror the requested transport state for a second media key.
			if a.player.off != nil && (action == "pause" || action == "resume") {
				if st := a.view.Player.State.Peek(); st.Loading {
					a.updateMedia(listening.Status{}, st)
				}
			}
		default:
			if seek != nil {
				seek.Prepare(-1)
			}
			a.log.Warn("player busy", "action", action)
		}
		return
	}
	a.sendDormantPlayer(action, value)
}

func (a *App) sendDormantPlayer(action string, value float64) {
	if a.view == nil || a.view.Player == nil {
		return
	}
	p := a.view.Player
	st := p.State.Peek()
	if p.Current().ID == "" || st.Loading {
		return
	}
	switch action {
	case "resume":
		a.materializeDormant(st.Index, st.Position)
	case "playAt":
		a.materializeDormant(int(value), 0)
	case "next", "previous":
		delta := 1
		if action == "previous" {
			delta = -1
		}
		if target := p.DormantStep(delta); target >= 0 {
			a.materializeDormant(target, 0)
		} else if delta < 0 && p.DormantSeek(0) {
			a.syncPlayerSnapshot(true)
		}
	case "seek":
		if p.DormantSeek(value) {
			if a.player.pendingDormant.active {
				if occ, tr, ok := p.DormantOccurrence(p.State.Peek().Index); ok &&
					occ == a.player.pendingDormant.occ &&
					tr.ID == a.player.pendingDormant.trackID &&
					tr.Entry == a.player.pendingDormant.entry {
					a.player.pendingDormant.pos = p.State.Peek().Position
				}
			}
			a.syncPlayerSnapshot(true)
		}
	case "shuffle":
		if p.DormantShuffle(value != 0) {
			if a.player.pendingDormant.active {
				p.PlayingSignal.Set(true)
			}
			a.syncPlayerSnapshot(true)
		}
	case "repeat":
		if p.DormantRepeat(int(value)) {
			a.syncPlayerSnapshot(true)
		}
	}
}

func (a *App) materializeDormant(displayIndex int, pos time.Duration) {
	if a.view == nil || a.view.Player == nil || a.quitting {
		return
	}
	if a.player.library == nil || !a.view.Player.Enabled() {
		// User clicked play/skip on the frame-0 dormant mini-player before the
		// backend finished binding: unlock browser AudioContext inside this
		// gesture call stack and bind the deferred intent to the canonical
		// queue occurrence so wait-time shuffle/seek stay coherent.
		if err := unlockPlayer(); err != nil {
			a.clearPendingDormant()
			a.failPlayback(err)
			return
		}
		occ, tr, ok := a.view.Player.DormantOccurrence(displayIndex)
		if !ok {
			return
		}
		a.player.pendingDormant.active = true
		a.player.pendingDormant.occ = occ
		a.player.pendingDormant.trackID = tr.ID
		a.player.pendingDormant.entry = tr.Entry
		a.player.pendingDormant.pos = max(0, pos)
		a.player.pendingDormant.gen++
		a.view.Player.PlayingSignal.Set(true)
		return
	}
	q, start, ok := a.view.Player.DormantStart(displayIndex, pos)
	if !ok {
		return
	}
	a.play(q, start)
}

func (a *App) cancelDormantLyrics() {
	if a.player.lyricsCancel != nil {
		a.player.lyricsCancel()
		a.player.lyricsCancel = nil
	}
}

func (a *App) loadDormantLyrics() {
	if a.quitting || a.hasActivePlayerSession() || a.player.library == nil || a.view == nil || a.view.Player == nil {
		return
	}
	p := a.view.Player
	if p.Lines.Peek() != nil {
		return
	}
	t := p.Current()
	if t.ID == "" || t.IsVideo {
		return
	}
	a.cancelDormantLyrics()
	ctx, cancel := context.WithCancel(context.Background())
	a.player.lyricsCancel = cancel
	lib, lang := a.player.library, locales.Current()
	go func() {
		defer cancel()
		lines, err := lib.SongLyrics(ctx, t, lang)
		if ctx.Err() != nil {
			return
		}
		if err != nil || lines == nil {
			lines = []listening.Line{}
		}
		a.postNoSync(func() {
			if a.quitting || a.player.session != nil || a.view == nil || a.view.Player != p {
				return
			}
			if p.Current().ID == t.ID && p.Lines.Peek() == nil {
				p.Lines.Set(lines)
			}
		})
	}()
}

func (a *App) switchPlayerStream(target playerstate.StreamSwitch) {
	if !playerstate.IsKnownStreamSlot(target.Slot) {
		return
	}
	s := a.player.session
	if s == nil {
		if a.view == nil || a.view.Player == nil || a.hasActiveVideoSession() {
			return
		}
		p := a.view.Player
		st := p.State.Peek()
		cur := p.Current()
		if cur.ID == "" || cur.IsVideo || st.Loading {
			return
		}
		if !p.RememberStream(target) {
			return
		}
		a.syncPlayerSnapshot(true)
		// Restored queues stay paused. A failed session needs reopening
		// to retry with the newly selected stream.
		if st.Failure == "" {
			return
		}
		pos := st.Position
		if st.Ended {
			pos = 0
		}
		a.materializeDormant(st.Index, pos)
		return
	}
	select {
	case s.commands <- listening.Command{Action: "switchStream", StreamSwitch: &target, SwitchID: s.switchID + 1}:
		s.switchID++
		a.log.Debug("player switch stream", "queue", a.player.sequence, "slot", target.Slot, "local_index", target.LocalIndex)
		if a.view != nil && a.view.Player != nil {
			a.view.Player.SwitchingStream.Set(target)
		}
	default:
		a.log.Warn("player busy", "action", "switchStream")
	}
}

func (a *App) play(queue []listening.Track, start listening.Start) {
	a.clearPendingDormant()
	index := start.Index
	p, lib := a.view.Player, a.player.library
	if index < 0 || index >= len(queue) || lib == nil || a.quitting {
		return
	}
	if queueHasVideo(queue) {
		a.playMixedQueue(queue, start)
		return
	}
	if !p.Enabled() {
		return
	}
	a.endInspection()
	a.cancelDormantLyrics()
	a.stopVideoSessionOnly()
	a.player.mixed = nil
	wait := a.player.lastDone
	if old := a.player.session; old != nil {
		old.cancel()
		a.player.session = nil
	}
	a.player.sequence++
	start.Cache, start.Volume = a.playerCache(), a.playerVolume()
	start.AudioPreferences = a.playerPreferences(a.settings.AudioPreferences)
	start.StreamOverrides = streamOverridesForTracks(queue)
	if start.Origin == (listening.Origin{}) {
		start.Origin = queue[index].Origin
	}
	if start.Account == "" {
		start.Account = queue[index].Account
	}
	if start.Storefront == "" {
		start.Storefront = queue[index].Storefront
	}
	p.ClearSwitchingStream()
	p.Begin(queue, start)
	a.syncNotchPlayback()
	a.syncPlayerSnapshot(true)
	if err := unlockPlayer(); err != nil {
		a.failPlayback(err)
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &session{
		cancel: cancel, done: make(chan struct{}),
		commands:    make(chan listening.Command, 16),
		volume:      make(chan float64, 1),
		preferences: make(chan playerstate.AudioPreferences, 1),
	}
	a.player.session = s
	a.player.lastDone = s.done
	lib.SetListeningHistory(start.ListeningHistory)
	start.IDs = make([]string, len(queue))
	for i, t := range queue {
		start.IDs[i] = t.ID
	}
	a.log.Debug("player start", "queue", a.player.sequence, "count", len(queue), "index", index, "start_pos_ms", start.Position.Milliseconds(),
		"shuffle", start.Shuffle, "repeat", start.Repeat, "match_rate", start.MatchRate, "sound_check", start.SoundCheck,
		"quality", start.Stream.Level, "policy", start.Stream.Policy, "atmos", start.Stream.Atmos, "crossfade", start.CrossfadeSeconds)
	language := locales.Current()
	enableSpectrum := a.notch != nil
	initialSpectrum := a.notchNeedsSpectrum()
	if a.player.off == nil && a.headless == nil && a.preview == nil {
		a.player.off = mygo.NowPlaying.OnCommand(a.mediaCommand)
	}
	if a.player.off != nil {
		// Bind the new queue before waiting on the old session, account
		// lookup or decoder. A key pressed now belongs to the new track.
		a.updateMedia(listening.Status{}, p.State.Peek())
	}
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
				if a.player.session == s && !a.quitting {
					fn()
				}
			})
		}
		controls := listening.Controls{
			Commands: s.commands, Volume: s.volume, Preferences: s.preferences, LyricLanguage: language,
			BypassResolverCache: s.clearResolver.Load,
			EnableSpectrum:      enableSpectrum,
			SpectrumActive:      initialSpectrum,
		}
		err := lib.Play(ctx, start, controls, func(st listening.Status) {
			post(func() {
				a.commitAudioStatus(s, st)
			})
		}, func(id string, lines []listening.Line) {
			post(func() {
				if p.State.Peek().ID == id {
					a.log.Debug("player lyrics", "queue", a.player.sequence, "lines", len(lines))
					p.Lines.Set(lines)
				}
			})
		})
		// A live clear must not invalidate the stream that is still playing.
		if start.Cache != "" && s.clearResolver.Load() {
			if clearErr := lib.ClearResolverCache(start.Cache); clearErr != nil {
				a.log.Warn("clear playback metadata", "reason", playerError(clearErr))
			}
		}
		post(func() { a.failPlayback(err) })
	}()
}

// Stop and replacement already unbind the session before cancellation.
// If a still-current session exits, retry must open a new one: there is no
// live command receiver left for an ordinary track-level playAt.
func (a *App) failPlayback(err error) {
	if s := a.player.session; s != nil {
		s.cancel()
		a.player.session = nil
	}
	p := a.view.Player
	p.Inspecting.Set(false)
	p.ClearSwitchingStream()
	a.log.Warn("player session failed", "queue", a.player.sequence, "reason", playerError(err))
	st := p.State.Peek()
	st.SeekTarget = nil
	st.Playing, st.Loading, st.Switching, st.Failure = false, false, false, "session"
	p.Update(st)
	a.syncNotchPlayback()
	if a.player.off != nil {
		a.cancelMediaArtwork()
		mygo.NowPlaying.Clear()
	}
}

func (a *App) commitPlayerStatus(st listening.Status) {
	a.commitAudioStatus(nil, st)
}

func (a *App) commitAudioStatus(s *session, st listening.Status) {
	if a.view == nil || a.view.Player == nil {
		return
	}
	p := a.view.Player
	before := p.State.Peek()
	a.logPlayback(before, st)
	p.Update(st)
	a.syncNotchPlayback()
	var remembered bool
	if s != nil && st.SwitchID == s.switchID && !st.Switching && p.SwitchingStream.Peek().Slot != "" {
		if st.SwitchFailure != "" {
			if a.log != nil {
				a.log.Warn("player switch failed", "reason", playerFailureClass(st.SwitchFailure))
			}
		} else {
			if a.log != nil {
				a.log.Debug("player switch complete", "slot", playerstate.SlotOfStatus(st), "position_ms", st.Position.Milliseconds())
			}
			if slot := playerstate.SlotOfStatus(st); slot != "" {
				remembered = p.RememberStream(playerstate.StreamSwitch{Slot: slot, LocalIndex: st.Signal.LocalIndex})
			}
		}
		p.ClearSwitchingStream()
	}
	if a.player.off != nil && st.SelectionID >= before.SelectionID {
		a.updateMedia(before, st)
	}
	discrete := remembered ||
		before.ID != st.ID || before.Index != st.Index ||
		before.Playing != st.Playing || before.Shuffle != st.Shuffle ||
		before.Repeat != st.Repeat || before.Ended != st.Ended ||
		st.Order != nil
	a.syncPlayerSnapshot(discrete)
}

func (a *App) hasActivePlayerSession() bool {
	return a.player.session != nil || a.hasActiveVideoSession()
}

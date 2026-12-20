package app

import (
	"sync"
	"time"

	"amdl/apps/desktop/internal/listening"
)

const (
	playerStateSaveInterval = 5 * time.Second
	playerVolumeSaveDelay   = 250 * time.Millisecond
)

type playerStateStore struct {
	playerLifecycleHooks
	mu            sync.Mutex
	dataDir       string
	latest        listening.Snapshot
	latestAt      time.Time
	latestPlaying bool
	hasLatest     bool
	lastSaved     string
	lastWrite     time.Time
	volumeTimer   *time.Timer
}

func (a *App) canPersistPlayer() bool {
	return a.demo == nil && a.opts.Shots == "" && a.opts.Preview == ""
}

func (a *App) loadInitialPlayerState() {
	if !a.canPersistPlayer() {
		return
	}
	s := &a.player.state
	s.mu.Lock()
	s.dataDir = a.dirs.Data
	s.mu.Unlock()

	raw := loadPlayerStateRaw(a.dirs.Data)
	if snap, ok := listening.UnmarshalSnapshot(raw); ok {
		if snap.Volume != nil {
			a.setPlayerVolume(*snap.Volume)
		}
		s.mu.Lock()
		s.latest = snap
		s.latestAt = time.Now()
		s.latestPlaying = false
		s.hasLatest = true
		s.lastSaved = string(raw)
		s.mu.Unlock()
	}
	s.install(a.flushPlayerStateNow)
}

func (a *App) restorePlayerIfReady() {
	if !a.canPersistPlayer() || a.view == nil || a.view.Player == nil || a.player.session != nil {
		return
	}
	p := a.view.Player
	if p.Current().ID != "" || p.State.Peek().Loading {
		return
	}
	s := &a.player.state
	s.mu.Lock()
	snap, ok := s.latest, s.hasLatest
	s.mu.Unlock()
	if !ok {
		return
	}
	if snap.Volume == nil {
		vol := a.playerVolume()
		snap.Volume = &vol
	}
	p.Restore(snap)
}

func (a *App) syncPlayerSnapshot(force bool) {
	if a.view == nil || a.view.Player == nil || !a.canPersistPlayer() {
		return
	}
	p := a.view.Player
	st := p.State.Peek()
	// Never overwrite a durable queue with a transient collection preview whose
	// tracks have not resolved yet.
	if st.Loading && st.ID == "" {
		return
	}
	snap := p.Snapshot(a.playerVolume())
	now := time.Now()
	s := &a.player.state
	s.mu.Lock()
	s.dataDir = a.dirs.Data
	s.latest = snap
	s.latestAt = now
	s.latestPlaying = st.Playing && !st.Loading && st.Failure == ""
	s.hasLatest = true
	due := force || s.lastWrite.IsZero() || now.Sub(s.lastWrite) >= playerStateSaveInterval
	s.mu.Unlock()
	if due {
		a.flushPlayerStateNow()
	}
}

func (a *App) syncPlayerSeekSnapshot(seconds float64) {
	if a.view == nil || a.view.Player == nil || !a.canPersistPlayer() {
		return
	}
	p := a.view.Player
	snap := p.Snapshot(a.playerVolume())
	if len(snap.Tracks) > 0 {
		posMS := max(int64(0), int64(seconds*1000))
		if snap.DurationMS > 0 && posMS > snap.DurationMS {
			posMS = snap.DurationMS
		}
		snap.PositionMS = posMS
	}
	st := p.State.Peek()
	now := time.Now()
	s := &a.player.state
	s.mu.Lock()
	s.dataDir = a.dirs.Data
	s.latest = snap
	s.latestAt = now
	s.latestPlaying = st.Playing && !st.Loading && st.Failure == ""
	s.hasLatest = true
	s.mu.Unlock()
	a.flushPlayerStateNow()
}

func (a *App) scheduleVolumeStateSave() {
	if a.view == nil || a.view.Player == nil || !a.canPersistPlayer() {
		return
	}
	p := a.view.Player
	snap := p.Snapshot(a.playerVolume())
	st := p.State.Peek()
	now := time.Now()
	s := &a.player.state
	s.mu.Lock()
	s.dataDir = a.dirs.Data
	// If a transient album preview is loading, preserve the previously stored
	// queue while updating the latest volume.
	if st.Loading && st.ID == "" && s.hasLatest {
		vol := a.playerVolume()
		s.latest.Volume = &vol
	} else {
		s.latest = snap
		s.latestAt = now
		s.latestPlaying = st.Playing && !st.Loading && st.Failure == ""
		s.hasLatest = true
	}
	if s.volumeTimer != nil {
		s.volumeTimer.Reset(playerVolumeSaveDelay)
	} else {
		s.volumeTimer = time.AfterFunc(playerVolumeSaveDelay, a.flushPlayerStateNow)
	}
	s.mu.Unlock()
}

// flushPlayerStateNow serializes and persists the latest cached snapshot.
// It only touches playerStateStore.mu and never calls into UI signals, so it
// is safe to invoke synchronously from quit hooks, timers, and browser
// pagehide/beforeunload listeners.
func (a *App) flushPlayerStateNow() {
	s := &a.player.state
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.hasLatest {
		return
	}
	snap := s.latest
	if s.latestPlaying && len(snap.Tracks) > 0 {
		if dt := time.Since(s.latestAt); dt > 0 {
			snap = snap.AdvancePosition(min(dt, 500*time.Millisecond))
		}
	}
	raw, err := snap.MarshalBounded(playerStateMaxBytes())
	if err != nil {
		if a.log != nil {
			a.log.Warn("encode player state", "error", err)
		}
		return
	}
	encoded := string(raw)
	if encoded == s.lastSaved {
		return
	}
	if err := savePlayerStateRaw(s.dataDir, raw); err != nil {
		if a.log != nil {
			a.log.Warn("save player state", "error", err)
		}
		return
	}
	s.lastSaved = encoded
	s.lastWrite = time.Now()
}

func (a *App) stopPlayerStateTimers() {
	s := &a.player.state
	s.mu.Lock()
	if s.volumeTimer != nil {
		s.volumeTimer.Stop()
		s.volumeTimer = nil
	}
	s.mu.Unlock()
	s.remove()
}

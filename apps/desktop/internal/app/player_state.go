package app

import (
	"runtime"
	"sync"
	"time"

	"amdl/apps/desktop/internal/listening"
	"amdl/apps/desktop/internal/playerstate"
	"amdl/apps/desktop/internal/shellcache"
)

const (
	playerStateSaveInterval = 5 * time.Second
	playerVolumeSaveDelay   = 250 * time.Millisecond
	playerSeekSaveDelay     = 250 * time.Millisecond
)

type browserPrefsSnapshot struct {
	prefs            playerstate.AudioPreferences
	lyricDetail      string
	lyricSize        string
	subtitleOffsetMS int
	qualityMenu      string
	volume           float64
}

type playerStateStore struct {
	playerLifecycleHooks
	mu             sync.Mutex
	dataDir        string
	scope          string
	latest         listening.Snapshot
	latestAt       time.Time
	latestPlaying  bool
	latestID       string
	latestIndex    int
	latestShuffle  bool
	latestRepeat   int
	latestEnded    bool
	latestHasQueue bool
	hasLatest      bool
	lastWrite      time.Time
	saveTimer      *time.Timer
	prefsTimer     *time.Timer
	prefsDirty     bool
	prefsSnap      browserPrefsSnapshot
	stopped        bool

	// saveMu serializes MarshalBounded, savePlayerStateRaw, and lastSaved
	// without holding mu across encoding or I/O. Always acquire before mu.
	saveMu    sync.Mutex
	lastSaved string

	// Background coalesced writer state (native only).
	writerOn   bool
	writerWake chan struct{}
	writerStop chan struct{}
	writerDone chan struct{}
}

func (s *playerStateStore) sameQueueMetaLocked(st listening.Status) bool {
	return s.hasLatest &&
		s.latestHasQueue == (st.ID != "") &&
		s.latestID == st.ID &&
		s.latestIndex == st.Index &&
		s.latestShuffle == st.Shuffle &&
		s.latestRepeat == st.Repeat &&
		s.latestEnded == st.Ended &&
		st.Order == nil
}

func (s *playerStateStore) setLatestLocked(snap listening.Snapshot, st listening.Status, now time.Time) {
	s.latest = snap
	s.latestAt = now
	s.latestPlaying = st.Playing && !st.Loading && st.Failure == ""
	s.latestID = st.ID
	s.latestIndex = st.Index
	s.latestShuffle = st.Shuffle
	s.latestRepeat = st.Repeat
	s.latestEnded = st.Ended
	s.latestHasQueue = st.ID != ""
	s.hasLatest = true
}

func (a *App) canPersistPlayer() bool {
	return a.demo == nil && a.opts.Shots == "" && a.opts.Preview == ""
}

func (a *App) loadInitialPlayerState() {
	if !a.canPersistPlayer() {
		return
	}
	if a.shellCache.Version == 0 && a.canPersistShell() {
		a.shellCache = shellcache.Load(a.dirs.Data)
	}
	scope := a.currentShellScope()
	if scope == "" {
		return
	}
	s := &a.player.state
	s.mu.Lock()
	s.dataDir = a.dirs.Data
	s.scope = scope
	s.stopped = false
	s.mu.Unlock()

	raw := loadScopedPlayerStateRaw(a.dirs.Data, scope)
	var snap listening.Snapshot
	var hasSnap bool
	if len(raw) > 0 {
		snap, hasSnap = listening.UnmarshalSnapshot(raw)
	} else if legacyRaw := loadPlayerStateRaw(a.dirs.Data); len(legacyRaw) > 0 {
		if legacySnap, ok := listening.UnmarshalSnapshot(legacyRaw); ok {
			switch {
			case legacySnap.Scope != "" && legacySnap.Scope == scope:
				snap, raw, hasSnap = legacySnap, legacyRaw, true
			case legacySnap.Scope == "":
				// Migrate an unscoped pre-SWR player_state.json at most once
				// for the real configured target; temporary -remote/?remote=
				// overrides or subsequent targets never claim the legacy queue
				// and only inherit non-queue audio preferences.
				if !a.isTemporaryRemoteOverride() && !a.shellCache.LegacyPlayerMigrated {
					legacySnap.Scope = scope
					if migratedRaw, err := legacySnap.MarshalBounded(playerStateMaxBytes()); err != nil {
						if a.log != nil {
							a.log.Warn("encode migrated player state", "error", err)
						}
					} else if err := savePlayerStateRaw(a.dirs.Data, migratedRaw); err != nil {
						// Atomically seal ownership onto the legacy file FIRST;
						// if ownership cannot be durably persisted, refuse to
						// claim the queue and only inherit non-queue prefs.
						if a.log != nil {
							a.log.Warn("seal legacy player state ownership", "error", err)
						}
					} else {
						if err := saveScopedPlayerStateRaw(a.dirs.Data, scope, migratedRaw); err != nil && a.log != nil {
							a.log.Warn("save scoped migrated player state", "error", err)
						}
						a.shellCache.LegacyPlayerMigrated = true
						a.saveShellCache()
						snap, raw, hasSnap = legacySnap, migratedRaw, true
					}
				}
				if !hasSnap {
					if legacySnap.Volume != nil {
						a.setPlayerVolume(*legacySnap.Volume)
					}
					if legacySnap.BeforeMute > 0 && a.view != nil && a.view.Player != nil {
						a.view.Player.PreMuteVolume = legacySnap.BeforeMute
					}
				}
			}
		}
	}
	if hasSnap {
		if snap.Volume != nil {
			a.setPlayerVolume(*snap.Volume)
		}
		s.saveMu.Lock()
		s.lastSaved = string(raw)
		s.saveMu.Unlock()
		_, _, idx, st, hasQ := snap.Normalized()
		s.mu.Lock()
		s.latest = snap
		s.latestAt = time.Now()
		s.latestPlaying = false
		s.latestID = st.ID
		s.latestIndex = idx
		s.latestShuffle = st.Shuffle
		s.latestRepeat = st.Repeat
		s.latestHasQueue = hasQ
		s.hasLatest = true
		s.mu.Unlock()
	}
	s.install(a.flushOnLifecycle)
}

// ensurePlayerScope stamps scope onto the player persistence store if initial
// launch computed the concrete scope after initPlayer ran.
func (a *App) ensurePlayerScope(scope string) {
	if !a.canPersistPlayer() || scope == "" {
		return
	}
	s := &a.player.state
	s.mu.Lock()
	if s.scope == "" {
		s.dataDir = a.dirs.Data
		s.scope = scope
	}
	s.mu.Unlock()
}

// switchPlayerScope isolates persisted and in-memory playback queues when
// switching to a different backend target: flushes the outgoing target first,
// clears memory and pending timers, and loads only the new target's own scope
// (never adopting an unscoped legacy file across a target switch).
func (a *App) switchPlayerScope(nextScope string) {
	if !a.canPersistPlayer() {
		return
	}
	s := &a.player.state
	s.mu.Lock()
	if s.saveTimer != nil {
		s.saveTimer.Stop()
		s.saveTimer = nil
	}
	s.mu.Unlock()
	a.flushPlayerStateNow()

	s.saveMu.Lock()
	s.mu.Lock()
	s.dataDir = a.dirs.Data
	s.scope = nextScope
	s.latest = listening.Snapshot{}
	s.latestAt = time.Time{}
	s.latestPlaying = false
	s.latestID = ""
	s.latestIndex = 0
	s.latestShuffle = false
	s.latestRepeat = 0
	s.latestEnded = false
	s.latestHasQueue = false
	s.hasLatest = false
	s.lastWrite = time.Time{}
	s.lastSaved = ""
	s.mu.Unlock()
	s.saveMu.Unlock()

	raw := loadScopedPlayerStateRaw(a.dirs.Data, nextScope)
	if snap, ok := listening.UnmarshalSnapshot(raw); ok {
		if snap.Volume != nil {
			a.setPlayerVolume(*snap.Volume)
		}
		s.saveMu.Lock()
		s.lastSaved = string(raw)
		s.saveMu.Unlock()
		_, _, idx, st, hasQ := snap.Normalized()
		s.mu.Lock()
		s.latest = snap
		s.latestAt = time.Now()
		s.latestPlaying = false
		s.latestID = st.ID
		s.latestIndex = idx
		s.latestShuffle = st.Shuffle
		s.latestRepeat = st.Repeat
		s.latestHasQueue = hasQ
		s.hasLatest = true
		s.mu.Unlock()
	}
}

func (a *App) restorePlayerIfReady() {
	if !a.canPersistPlayer() || a.view == nil || a.view.Player == nil || a.hasActivePlayerSession() {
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
	if p.Restore(snap) {
		a.syncNotchPlayback()
	}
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
	vol := a.playerVolume()
	beforeMute := clampUnit(p.BeforeMute())
	now := time.Now()
	s := &a.player.state
	s.mu.Lock()
	s.dataDir = a.dirs.Data
	due := force || s.lastWrite.IsZero() || now.Sub(s.lastWrite) >= playerStateSaveInterval
	if s.sameQueueMetaLocked(st) && s.latest.Volume != nil && *s.latest.Volume == vol {
		durMS := s.latest.DurationMS
		posMS := s.latest.PositionMS
		if len(s.latest.Tracks) > 0 {
			if d := max(int64(0), st.Duration.Milliseconds()); d > 0 {
				durMS = d
			}
			posMS = max(int64(0), st.Position.Milliseconds())
			if st.Ended {
				posMS = 0
			} else if durMS > 0 && posMS > durMS {
				posMS = durMS
			}
		}
		nextPlaying := st.Playing && !st.Loading && st.Failure == ""
		unchangedPaused := !force && !s.lastWrite.IsZero() && !nextPlaying && !s.latestPlaying && !st.Loading &&
			durMS == s.latest.DurationMS && posMS == s.latest.PositionMS && s.latest.BeforeMute == beforeMute
		if !due || unchangedPaused {
			s.latest.DurationMS = durMS
			s.latest.PositionMS = posMS
			s.latest.BeforeMute = beforeMute
			s.latestAt = now
			s.latestPlaying = nextPlaying
			if unchangedPaused && due {
				s.lastWrite = now
			}
			s.mu.Unlock()
			return
		}
	}
	s.mu.Unlock()

	snap := p.Snapshot(vol)
	s.mu.Lock()
	s.dataDir = a.dirs.Data
	s.setLatestLocked(snap, st, now)
	s.mu.Unlock()
	if due {
		a.schedulePlayerStateSave()
	}
}

func (a *App) syncPlayerSeekSnapshot(seconds float64) {
	if a.view == nil || a.view.Player == nil || !a.canPersistPlayer() {
		return
	}
	p := a.view.Player
	st := p.State.Peek()
	vol := a.playerVolume()
	posMS := max(int64(0), int64(seconds*1000))
	now := time.Now()
	s := &a.player.state
	s.mu.Lock()
	s.dataDir = a.dirs.Data
	if s.sameQueueMetaLocked(st) && s.latest.Volume != nil && *s.latest.Volume == vol {
		if len(s.latest.Tracks) > 0 {
			if s.latest.DurationMS > 0 && posMS > s.latest.DurationMS {
				posMS = s.latest.DurationMS
			}
			s.latest.PositionMS = posMS
		}
		s.latestAt = now
		s.latestPlaying = st.Playing && !st.Loading && st.Failure == ""
		s.mu.Unlock()
	} else {
		s.mu.Unlock()
		snap := p.Snapshot(vol)
		if len(snap.Tracks) > 0 {
			if snap.DurationMS > 0 && posMS > snap.DurationMS {
				posMS = snap.DurationMS
			}
			snap.PositionMS = posMS
		}
		s.mu.Lock()
		s.dataDir = a.dirs.Data
		s.setLatestLocked(snap, st, now)
		s.mu.Unlock()
	}
	if runtime.GOOS == "js" {
		a.scheduleDebouncedPlayerStateSave(playerSeekSaveDelay)
		return
	}
	a.schedulePlayerStateSave()
}

func (a *App) scheduleVolumeStateSave() {
	if a.view == nil || a.view.Player == nil || !a.canPersistPlayer() {
		return
	}
	p := a.view.Player
	st := p.State.Peek()
	vol := a.playerVolume()
	beforeMute := clampUnit(p.BeforeMute())
	now := time.Now()
	s := &a.player.state
	s.mu.Lock()
	s.dataDir = a.dirs.Data
	// If a transient album preview is loading, preserve the previously stored
	// queue while updating the latest volume and pre-mute memory.
	if (st.Loading && st.ID == "" && s.hasLatest) || s.sameQueueMetaLocked(st) {
		v := vol
		s.latest.Volume = &v
		s.latest.BeforeMute = beforeMute
		if !(st.Loading && st.ID == "") {
			s.latestAt = now
			s.latestPlaying = st.Playing && !st.Loading && st.Failure == ""
		}
		s.mu.Unlock()
	} else {
		s.mu.Unlock()
		snap := p.Snapshot(vol)
		s.mu.Lock()
		s.dataDir = a.dirs.Data
		s.setLatestLocked(snap, st, now)
		s.mu.Unlock()
	}
	a.scheduleDebouncedPlayerStateSave(playerVolumeSaveDelay)
}

func (a *App) scheduleDebouncedPlayerStateSave(delay time.Duration) {
	s := &a.player.state
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return
	}
	if s.saveTimer != nil {
		s.saveTimer.Reset(delay)
	} else {
		s.saveTimer = time.AfterFunc(delay, a.schedulePlayerStateSave)
	}
	s.mu.Unlock()
}

func (a *App) schedulePlayerStateSave() {
	if runtime.GOOS == "js" {
		a.flushPlayerStateNow()
		return
	}
	s := &a.player.state
	s.mu.Lock()
	if s.stopped || s.dataDir == "" {
		s.mu.Unlock()
		return
	}
	if !s.writerOn {
		s.writerOn = true
		s.writerWake = make(chan struct{}, 1)
		s.writerStop = make(chan struct{})
		s.writerDone = make(chan struct{})
		wake, stop, done := s.writerWake, s.writerStop, s.writerDone
		go a.playerStateWriterLoop(wake, stop, done)
	}
	select {
	case s.writerWake <- struct{}{}:
	default:
	}
	s.mu.Unlock()
}

func (a *App) playerStateWriterLoop(wake, stop <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	for {
		select {
		case <-wake:
			a.flushPlayerStateNow()
		case <-stop:
			// Drain any coalesced write requested before shutdown.
			select {
			case <-wake:
				a.flushPlayerStateNow()
			default:
			}
			return
		}
	}
}

func (a *App) scheduleBrowserPlayerPrefsSave() {
	if runtime.GOOS != "js" || a.demo != nil {
		return
	}
	snap := browserPrefsSnapshot{
		prefs:            a.settings.AudioPreferences,
		lyricDetail:      a.settings.LyricDetail,
		lyricSize:        a.settings.LyricSize,
		subtitleOffsetMS: a.settings.SubtitleOffsetMS,
		qualityMenu:      a.settings.QualityMenu,
		volume:           a.playerVolume(),
	}
	s := &a.player.state
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return
	}
	s.prefsSnap = snap
	s.prefsDirty = true
	if s.prefsTimer != nil {
		s.prefsTimer.Reset(playerVolumeSaveDelay)
	} else {
		s.prefsTimer = time.AfterFunc(playerVolumeSaveDelay, a.flushPlayerPrefsNow)
	}
	s.mu.Unlock()
}

func (a *App) flushPlayerPrefsNow() {
	if runtime.GOOS != "js" || a.demo != nil {
		return
	}
	s := &a.player.state
	s.mu.Lock()
	if !s.prefsDirty {
		s.mu.Unlock()
		return
	}
	snap := s.prefsSnap
	s.prefsDirty = false
	if s.prefsTimer != nil {
		s.prefsTimer.Stop()
		s.prefsTimer = nil
	}
	s.mu.Unlock()
	saveBrowserPlayerPrefs(encodeBrowserPlayerPrefs(snap.prefs, snap.lyricDetail, snap.lyricSize, snap.subtitleOffsetMS, snap.qualityMenu, snap.volume))
}

func (a *App) flushOnLifecycle() {
	a.flushPlayerPrefsNow()
	a.flushPlayerStateNow()
}

// flushPlayerStateNow serializes and persists the latest cached snapshot.
// It never holds playerStateStore.mu across encoding or storage I/O and never
// calls into UI signals, so it is safe to invoke from quit hooks, background
// writer loops, timers, and browser pagehide/beforeunload listeners.
func (a *App) flushPlayerStateNow() {
	s := &a.player.state
	s.saveMu.Lock()
	defer s.saveMu.Unlock()

	s.mu.Lock()
	if !s.hasLatest {
		s.mu.Unlock()
		return
	}
	dataDir := s.dataDir
	scope := s.scope
	snap := s.latest
	playing := s.latestPlaying
	at := s.latestAt
	s.mu.Unlock()

	if scope == "" {
		return
	}
	snap.Scope = scope
	if playing && len(snap.Tracks) > 0 {
		if dt := time.Since(at); dt > 0 {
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
		s.mu.Lock()
		s.lastWrite = time.Now()
		s.mu.Unlock()
		return
	}
	if err := saveScopedPlayerStateRaw(dataDir, scope, raw); err != nil {
		if a.log != nil {
			a.log.Warn("save player state", "error", err)
		}
		return
	}
	s.lastSaved = encoded
	s.mu.Lock()
	s.lastWrite = time.Now()
	s.mu.Unlock()
}

func (a *App) stopPlayerStateTimers() {
	s := &a.player.state
	s.mu.Lock()
	s.stopped = true
	if s.saveTimer != nil {
		s.saveTimer.Stop()
		s.saveTimer = nil
	}
	if s.prefsTimer != nil {
		s.prefsTimer.Stop()
		s.prefsTimer = nil
	}
	prefsDirty := s.prefsDirty
	prefsSnap := s.prefsSnap
	s.prefsDirty = false
	var stop chan struct{}
	var done chan struct{}
	if s.writerOn {
		stop = s.writerStop
		done = s.writerDone
		s.writerOn = false
		s.writerStop = nil
		s.writerDone = nil
		s.writerWake = nil
	}
	s.mu.Unlock()
	if stop != nil {
		close(stop)
		<-done
	}
	if prefsDirty && runtime.GOOS == "js" && a.demo == nil {
		saveBrowserPlayerPrefs(encodeBrowserPlayerPrefs(prefsSnap.prefs, prefsSnap.lyricDetail, prefsSnap.lyricSize, prefsSnap.subtitleOffsetMS, prefsSnap.qualityMenu, prefsSnap.volume))
	}
	s.remove()
}

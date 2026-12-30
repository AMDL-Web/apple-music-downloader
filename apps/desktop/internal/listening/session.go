package listening

import (
	"cmp"
	"context"
	"errors"
	"io"
	"log/slog"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/SyngUp/amcore-hiro-go/amsdk"
	"github.com/SyngUp/amcore-hiro-go/eac3"
	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
	"github.com/SyngUp/amcore-hiro-go/playback"
	"github.com/SyngUp/amcore-hiro-go/player"
	"github.com/SyngUp/amcore-hiro-go/player/audio"
	"github.com/SyngUp/amcore-hiro-go/player/headtrack"
	"github.com/SyngUp/amcore-hiro-go/player/spatial"

	"amdl/apps/desktop/internal/playerstate"
)

func effectiveSpatialLayout(prefs playerstate.AudioPreferences) spatial.Layout {
	if runtime.GOOS == "js" {
		return spatial.Binaural
	}
	return prefs.Spatial.Layout()
}

// renditionForSlot resolves a non-strict stream slot against the user's
// configured playback stream. Standalone Atmos slots ("atmos-ec3",
// "atmos-binaural", "atmos-downmix") keep the user's stereo fallback tier
// (e.g. "hires+ec3") instead of collapsing to playback.SplitAsk's default
// "high" (AAC-256) fallback when a following track lacks Dolby Atmos.
func renditionForSlot(base playerstate.Stream, slot string) (string, playback.QualityPolicy) {
	base = base.Normalized()
	ask := slot
	if playerstate.IsAtmos(slot) {
		_, atmos := playback.SplitAsk(slot)
		ask = playback.Ask(base.Level, atmos)
	}
	return ask, playback.QualityPolicy{Mode: playback.QualityMode(base.Policy)}
}

// streamOverrideForQueue applies the queue preference without turning a
// per-track fallback into a new preference. The queue preference wins over
// legacy per-track overrides; a track-specific choice is used only when no
// queue preference was saved.
func streamOverrideForQueue(index int, order []int, ids []string, overrides map[int]playerstate.StreamSwitch, preferred *playerstate.StreamSwitch) *streamOverride {
	if index < 0 || index >= len(order) {
		return nil
	}
	occurrence := order[index]
	if occurrence < 0 || occurrence >= len(ids) {
		return nil
	}
	if preferred != nil {
		return &streamOverride{song: ids[occurrence], sw: *preferred}
	}
	target, ok := overrides[occurrence]
	if ok {
		return &streamOverride{song: ids[occurrence], sw: target, strict: true}
	}
	return nil
}

type sessionHeadTracker struct {
	engine  *player.Engine
	log     *slog.Logger
	mu      sync.Mutex
	tracker *headtrack.Tracker
	closed  bool
}

func (h *sessionHeadTracker) setEnabled(on bool) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !on {
		err := h.engine.SetHeadTracker(nil)
		h.stopLocked()
		if err != nil && h.log != nil {
			h.log.Warn("head tracking toggle failed", "enabled", false, "err", err)
		}
		return err
	}
	if h.closed {
		return context.Canceled
	}
	if !headtrack.Supported() {
		if h.log != nil {
			h.log.Warn("head tracking toggle failed", "enabled", true, "err", headtrack.ErrUnsupported)
		}
		return headtrack.ErrUnsupported
	}
	if h.tracker == nil {
		h.tracker = headtrack.New()
	}
	if err := h.tracker.Start(); err != nil {
		if h.log != nil {
			h.log.Warn("head tracking toggle failed", "enabled", true, "err", err)
		}
		return err
	}
	if err := h.engine.SetHeadTracker(h.tracker); err != nil {
		h.tracker.Stop()
		if h.log != nil {
			h.log.Warn("head tracking toggle failed", "enabled", true, "err", err)
		}
		return err
	}
	return nil
}

func (h *sessionHeadTracker) recenter() {
	h.mu.Lock()
	tr := h.tracker
	h.mu.Unlock()
	if tr != nil && h.engine.HeadTracking() {
		tr.Recenter()
		return
	}
	_ = h.engine.SetHeadOrientation(spatial.Orientation{})
}

func (h *sessionHeadTracker) stop() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.stopLocked()
}

func (h *sessionHeadTracker) stopLocked() {
	if h.tracker != nil {
		_ = h.tracker.Close()
		h.tracker = nil
	}
}

func (h *sessionHeadTracker) close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closed = true
	_ = h.engine.SetHeadTracker(nil)
	h.stopLocked()
}

func songTrackID(s amsdk.Song) string {
	return cmp.Or(s.CatalogID, s.LibraryID)
}

// Controls keeps transport commands independent from the latest volume
// and settings, so slider drags cannot fill the media key queue.
type Controls struct {
	BypassResolverCache func() bool // checked before each online resolution
	EnableSpectrum      bool        // configure the audio engine with lazy FFT spectrum support
	SpectrumActive      bool        // initial audio spectrum capture state for visualizers
	LyricLanguage       string      // catalog and sidecar lyrics
	Commands            <-chan Command
	Volume              <-chan float64
	Preferences         <-chan playerstate.AudioPreferences
}

// execute borrows the bound session. Keep it valid through Close so the
// SDK can deliver the last stop before the host retires this queue.
func execute(ctx context.Context, session player.Session, log *slog.Logger, start Start, commands Controls, report func(Status)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if start.Index < 0 || start.Index >= len(start.IDs) {
		return player.ErrQueueBoundary
	}
	prefs := start.AudioPreferences.Normalized()
	src := newSource(session, start)
	// PrepareSong may run concurrently for the current song and a prefetch.
	var stream atomic.Value
	stream.Store(prefs.Stream)
	output := &playerOutput{report: report}
	var sink player.Activity
	if session.Scope().AccountID != "" {
		sink = output
		output.setHistory(prefs.ListeningHistory)
	}
	engineOpts := []player.EngineOption{
		player.WithAudioStore(src),
		player.WithFades(),
		player.WithSpatialOutput(effectiveSpatialLayout(prefs)),
		player.WithBinauralOptions(prefs.Spatial.BinauralOptions()),
	}
	if commands.EnableSpectrum {
		engineOpts = append(engineOpts, player.WithSpectrum())
	}
	playerOpts := []player.Option{
		player.WithActivity(sink),
		player.WithRetry(2, func(ev player.RetryEvent) {
			if log == nil {
				return
			}
			log.Warn("player transfer retry",
				"attempt", ev.Attempt,
				"offset_bytes", ev.Offset,
				"reason", ev.Cause.Code,
				"status", ev.Cause.Status,
				"retryable", ev.Cause.Retryable,
				"refresh", ev.Refresh,
				"delay_ms", ev.Delay.Milliseconds(),
			)
		}),
		player.WithQualityFor(func(song amsdk.Song) (string, playback.QualityPolicy) {
			cur := stream.Load().(playerstate.Stream)
			sid := songTrackID(song)
			if ov := src.override.Load(); ov != nil && ov.song == sid && playerstate.IsPlayableOnlineSlot(ov.sw.Slot) {
				if ov.strict {
					return ov.sw.Slot, playback.QualityPolicy{Mode: playback.Strict}
				}
				return renditionForSlot(cur, ov.sw.Slot)
			}
			if ov := src.preference.Load(); ov != nil && playerstate.IsPlayableOnlineSlot(ov.sw.Slot) {
				return renditionForSlot(cur, ov.sw.Slot)
			}
			return cur.Rendition()
		}),
		player.WithCrossfade(time.Duration(prefs.CrossfadeSeconds) * time.Second),
		player.WithNext(func(i int, _ []amsdk.Song) int { return output.plan.Load().next(i) }),
		player.WithEngineOptions(engineOpts...),
	}
	p, err := player.New(src, playerOpts...)
	if err != nil {
		return err
	}
	engine := p.Engine()
	var spectrumCtrl *playerstate.SpectrumControl
	if commands.EnableSpectrum {
		engine.SetSpectrumActive(commands.SpectrumActive)
		spectrumCtrl = &playerstate.SpectrumControl{
			Levels:    engine.Levels,
			SetActive: engine.SetSpectrumActive,
		}
	}
	ht := &sessionHeadTracker{engine: engine, log: log}
	spatialCtrl := &playerstate.SpatialControl{
		Scene:          engine.SpatialScene,
		SetInteractive: engine.SetSpatialInteractive,
		SetOrientation: func(o spatial.Orientation) error {
			err := engine.SetHeadOrientation(o)
			if err == nil {
				ht.stop()
			}
			return err
		},
		HeadOrientation:    engine.HeadOrientation,
		SetObjectMix:       engine.SetSpatialObjectMix,
		ObjectMix:          engine.SpatialObjectMix,
		SetTuning:          engine.SetSpatialTuning,
		Tuning:             engine.SpatialTuning,
		SetBinaural:        engine.SetBinauralOptions,
		Binaural:           engine.BinauralOptions,
		HeadTrackSupported: headtrack.Supported,
		HeadTrackActive:    engine.HeadTracking,
		SetHeadTracking:    ht.setEnabled,
		RecenterHead:       ht.recenter,
	}
	var starts sync.WaitGroup
	defer starts.Wait()
	defer p.Close()
	defer ht.close()
	// These outputs cannot flush the SDK's playback-sized buffer on a
	// manual cut. Use its interactive buffer instead of draining ~250 ms
	// of the previous song after the UI has switched.
	if runtime.GOOS == "linux" || runtime.GOOS == "windows" {
		audio.SetLatency(audio.LatencyInteractive)
	}
	// Pause requests an immediate device flush where supported. Close alone
	// stops mixing but can leave buffered audio playing. Don't wait behind a
	// device probe or cache inspection, and finish the flush before Close.
	interrupt := sync.OnceFunc(func() { p.Engine().Pause() })
	defer context.AfterFunc(ctx, interrupt)()
	defer interrupt()
	// The SDK's shared route survives Player.Close. Honor an explicit return
	// to the system default even if the previous queue used a named device.
	unavailable := !selectOutput(ctx, p.Engine(), prefs.DeviceID)
	if unavailable && prefs.DeviceID != "" {
		selectOutput(ctx, p.Engine(), "")
	}
	p.Engine().Configure(prefs.SoundCheck, prefs.MatchRate)
	p.Engine().SetVolume(start.Volume)
	if err := p.SetRepeat(player.RepeatMode(start.Repeat)); err != nil {
		return err
	}
	// Serialize selection, not resolution. Once State reflects the selection,
	// the SDK can supersede that start (including a blocked prefetch claim).
	// Only State owns playback errors; a retired start may return much later.
	open := func(before int, fn func(context.Context) error) {
		done := make(chan struct{})
		starts.Go(func() {
			defer close(done)
			open, cancel := context.WithTimeout(ctx, 45*time.Second)
			defer cancel()
			_ = fn(open)
		})
		for p.State().Index == before {
			select {
			case <-ctx.Done():
				return
			case <-done:
				return
			case _, ok := <-p.Changes():
				if !ok {
					return
				}
			}
		}
	}
	q := playOrder{repeat: player.RepeatMode(start.Repeat)}
	q.restore(len(start.IDs), start.Index, start.Shuffle, start.Order)
	overrides := make(map[int]playerstate.StreamSwitch, len(start.StreamOverrides))
	for occurrence, target := range start.StreamOverrides {
		if occurrence >= 0 && occurrence < len(start.IDs) && playerstate.IsKnownStreamSlot(target.Slot) {
			overrides[occurrence] = target
		}
	}
	var preferred *playerstate.StreamSwitch
	if playerstate.IsKnownStreamSlot(start.PreferredStream.Slot) {
		target := start.PreferredStream
		preferred = &target
	}
	overrideFor := func(index int) *streamOverride {
		return streamOverrideForQueue(index, q.order, start.IDs, overrides, preferred)
	}
	playAt := func(index int, position time.Duration, anchor player.SyncAnchor, override *streamOverride) {
		p.Stop()
		if override == nil {
			override = overrideFor(index)
		}
		src.override.Store(override)
		if override != nil {
			target := override.sw
			preferred = &target
			src.preference.Store(&streamOverride{sw: target})
		} else {
			preferred = nil
			src.preference.Store(nil)
		}
		songs := q.rotate(start.IDs, index)
		output.plan.Store(q.snapshot())
		if anchor.IsLive() {
			open(-1, func(ctx context.Context) error { return p.PlaySynced(ctx, anchor, songs...) })
			return
		}
		open(-1, func(ctx context.Context) error { return p.PlayAt(ctx, position, songs...) })
	}
	playAt(q.indexOf(start.Index), max(0, start.Position), start.SyncAnchor, nil)
	orderChanged := true
	var selectionID uint64
	var details *playerstate.Details
	var switchID uint64
	var switched <-chan error
	var cancelSwitch context.CancelFunc
	var pendingOverride *playerstate.StreamSwitch
	var pendingOccurrence int
	retireSwitch := func() {
		if cancelSwitch != nil {
			cancelSwitch()
			cancelSwitch = nil
		}
		switched = nil
		pendingOverride = nil
	}
	defer retireSwitch()
	applyPreferences := func(next playerstate.AudioPreferences) error {
		next = next.Normalized()
		output.setHistory(next.ListeningHistory)
		old := prefs
		if old.SoundCheck != next.SoundCheck || old.MatchRate != next.MatchRate {
			p.Engine().Configure(next.SoundCheck, next.MatchRate)
		}
		if old.DeviceID != next.DeviceID {
			unavailable = !selectOutput(ctx, p.Engine(), next.DeviceID)
		}
		if old.CacheMiB != next.CacheMiB {
			details = inspect(ctx, src.Cache, "limit", next.CacheBytes())
		}
		var spatialErr error
		if old.Spatial != next.Spatial {
			spatialErr = engine.SetBinauralOptions(next.Spatial.BinauralOptions())
			if oldLayout, nextLayout := effectiveSpatialLayout(old), effectiveSpatialLayout(next); oldLayout != nextLayout {
				if nextLayout != spatial.Binaural {
					ht.stop()
				}
				spatialErr = errors.Join(spatialErr, engine.SetSpatialOutput(nextLayout))
			}
		}
		prefs = next
		if old.Stream != next.Stream {
			stream.Store(next.Stream)
			return errors.Join(spatialErr, p.RefreshPrefetch()) // replace the prefetch, keep current audio
		}
		return spatialErr
	}
	command := func(c Command) error {
		s := p.State()
		if s.Index < 0 {
			return nil
		}
		index := q.index(s.Index)
		switch c.Action {
		case "inspect", "clear":
			details = inspect(ctx, src.Cache, c.Action, prefs.CacheBytes())
		case "preferences":
			if c.Preferences != nil {
				return applyPreferences(*c.Preferences)
			}
		case "switchStream":
			if c.StreamSwitch == nil || !playerstate.IsKnownStreamSlot(c.StreamSwitch.Slot) {
				return nil
			}
			retireSwitch()
			switchID = c.SwitchID
			target := *c.StreamSwitch
			occurrence := q.order[index]
			if s.Token == 0 || s.Failed {
				// Only a failed or not-yet-open selection has no live voice.
				overrides[occurrence] = target
				playAt(index, 0, player.SyncAnchor{}, &streamOverride{song: songTrackID(s.Song), sw: target, strict: true})
				return nil
			}
			quality, policy := prefs.Stream.Rendition()
			if playerstate.IsPlayableOnlineSlot(target.Slot) {
				quality, policy = target.Slot, playback.QualityPolicy{Mode: playback.Strict}
			}
			r := player.Rendition{Quality: quality, Policy: policy, Store: &selectedStore{src, target}}
			stage, cancel := context.WithTimeout(ctx, 45*time.Second)
			result := make(chan error, 1)
			switched, cancelSwitch = result, cancel
			pendingOverride = &target
			pendingOccurrence = occurrence
			starts.Go(func() {
				defer cancel()
				result <- p.SwitchRendition(stage, s.Token, r)
			})
		case "playAt":
			if i := int(c.Value); i >= 0 && i < len(q.order) {
				selectionID = c.SelectionID
				p.Engine().Pause()
				retireSwitch()
				playAt(i, 0, player.SyncAnchor{}, nil)
			}
		case "next", "previous":
			selectionID = c.SelectionID
			delta, skip := 1, p.Next
			if c.Action == "previous" {
				delta, skip = -1, p.Previous
			}
			target := q.step(index, delta)
			if target < 0 {
				if delta < 0 && !s.Loading && !s.Failed {
					return p.Seek(0)
				}
				return nil
			}
			p.Engine().Pause()
			retireSwitch()
			// Prefer native skips: Next can claim an in-flight prefetch.
			if target != index && overrideFor(target) == nil && q.step(s.Index, delta) == q.slot(target) {
				src.override.Store(nil)
				preferred = nil
				src.preference.Store(nil)
				open(s.Index, skip)
			} else {
				playAt(target, 0, player.SyncAnchor{}, nil)
			}
		case "shuffle":
			q.reorder(len(start.IDs), q.order[index], c.Value != 0)
			orderChanged = true
			output.plan.Store(q.snapshot())
			return p.RefreshPrefetch() // replan the ahead slot
		case "repeat":
			q.repeat = player.RepeatMode(c.Value)
			output.plan.Store(q.snapshot())
			return p.SetRepeat(q.repeat)
		default:
			return control(p, c)
		}
		return nil
	}
	const (
		statusTickInterval = 250 * time.Millisecond
		pauseFadeSettle    = 350 * time.Millisecond
	)
	var (
		tick         *time.Ticker
		tickC        <-chan time.Time
		pauseSettle  *time.Timer
		pauseSettleC <-chan time.Time
		wasPlaying   bool
	)
	stopTick := func() {
		if tick != nil {
			tick.Stop()
			tick = nil
			tickC = nil
		}
	}
	stopPauseSettle := func() {
		if pauseSettle != nil {
			pauseSettle.Stop()
			pauseSettle = nil
			pauseSettleC = nil
		}
	}
	defer stopTick()
	defer stopPauseSettle()
	var failure error
	var switchFailure string
	lastSongID := ""
	var lastToken uint64
	// The engine checks the activation under its lock, even if a handoff
	// happens between this status post and the next pointer event.
	var target *playerstate.SeekTarget
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		s := p.State()
		if s.Index < 0 {
			return s.Err
		}
		curID := songTrackID(s.Song)
		if (lastSongID != "" && curID != lastSongID) || (lastToken != 0 && s.Token != lastToken) {
			stopPauseSettle()
		}
		if lastSongID != "" && curID != lastSongID {
			src.override.Store(nil)
			engine.SetSpatialObjectMix(spatial.ObjectMix{})
		}
		lastSongID = curID
		lastToken = s.Token
		if token := s.Token; token == 0 {
			target = nil
		} else if target == nil || target.Token != token {
			target = &playerstate.SeekTarget{Token: token, Prepare: func(pos time.Duration) {
				engine.PrepareSeek(token, pos)
			}}
		}
		buffered, _ := p.Engine().Downloaded()
		st := Status{
			SeekTarget:  target,
			Spatial:     spatialCtrl,
			Spectrum:    spectrumCtrl,
			SelectionID: selectionID,
			PrefetchID:  s.PrefetchID,
			ID:          curID, Index: q.index(s.Index), Playing: s.Playing,
			Loading: s.Loading || s.Starved, Starved: s.Starved, Buffered: buffered,
			Ended: s.Ended, Position: s.Position, Duration: s.Duration, Volume: s.Volume,
			Shuffle: q.shuffle, Repeat: int(s.Repeat),
			Details: details, DeviceUnavailable: unavailable,
			SwitchID: switchID, Switching: switched != nil || switchID != 0 && s.Loading, SwitchFailure: switchFailure,
		}
		details = nil
		if s.Failed || failure != nil {
			joined := errors.Join(s.Err, failure)
			st.Failure = playbackFailure(joined)
			st.FailureDetail = playbackFailureDetail(joined)
		}
		path := p.Engine().SignalPath()
		if path.TrackID == st.ID {
			st.Codec, st.Signal = path.Decoded.Codec, signal(path)
			st.Local = st.Signal.Quality == localQuality
		}
		if orderChanged {
			st.Order = slices.Clone(q.order)
			orderChanged = false
		}
		output.write(st)
		failure = nil
		switchFailure = ""
		if s.Playing || s.Loading || s.Starved {
			stopPauseSettle()
			if tick == nil {
				tick = time.NewTicker(statusTickInterval)
				tickC = tick.C
			}
		} else {
			stopTick()
			if s.Ended || s.Failed {
				stopPauseSettle()
			} else if wasPlaying {
				// Engine.Pause() clears Playing before the async fade-out
				// finishes without emitting another Changes() signal. Schedule
				// a single delayed resample so the post-fade position settles,
				// then stay at 0 Hz while paused.
				stopPauseSettle()
				pauseSettle = time.NewTimer(pauseFadeSettle)
				pauseSettleC = pauseSettle.C
			}
		}
		wasPlaying = s.Playing
		select {
		case <-ctx.Done():
			return ctx.Err()
		case c, ok := <-commands.Commands:
			if !ok {
				return ctx.Err()
			}
			// If both channels were ready, a skip still needs the latest
			// quality. Flush at most one snapshot to avoid starving keys.
			select {
			case next, ok := <-commands.Preferences:
				if !ok {
					return ctx.Err()
				}
				failure = applyPreferences(next)
			default:
			}
			failure = errors.Join(failure, command(c))
		case next, ok := <-commands.Preferences:
			if !ok {
				return ctx.Err()
			}
			failure = applyPreferences(next)
		case v, ok := <-commands.Volume:
			if !ok {
				return ctx.Err()
			}
			p.Engine().SetVolume(v)
		case err := <-switched:
			if err == nil && pendingOverride != nil {
				overrides[pendingOccurrence] = *pendingOverride
				src.override.Store(&streamOverride{song: songTrackID(s.Song), sw: *pendingOverride})
				target := *pendingOverride
				preferred = &target
				src.preference.Store(&streamOverride{sw: *pendingOverride})
				_ = p.RefreshPrefetch() // refresh a prefetched successor with the inherited quality
			}
			retireSwitch()
			if err != nil && !errors.Is(err, context.Canceled) {
				switchFailure = playbackFailure(err)
			}
		case _, ok := <-p.Changes():
			if !ok {
				return p.State().Err
			}
		case <-tickC:
		case <-pauseSettleC:
			pauseSettle = nil
			pauseSettleC = nil
		}
	}
}

// Only report closed categories to the UI. Errors can contain
// file paths or private URLs, including in wrapped decoder failures.
func playbackFailure(err error) string {
	switch {
	case errors.Is(err, errNoAccount):
		return "account"
	case errors.Is(err, audio.ErrDevice), errors.Is(err, audio.ErrExclusive):
		return "device"
	case errors.Is(err, audio.ErrFormat):
		return "format"
	case errors.Is(err, player.ErrStreamChanged):
		return "stream_changed"
	case errors.Is(err, player.ErrQueueBoundary):
		return "queue"
	}
	switch d := playback.Diagnose(err); d.Code {
	case playback.DiagNetwork, playback.DiagTimeout, playback.DiagUnavailable, playback.DiagQuality, playback.DiagRateLimited:
		return d.Code
	}
	return "play"
}

// Closed-set diagnostic detail for client logs so spatial/decoder failures
// stay distinguishable without leaking file paths or signed stream URLs.
func playbackFailureDetail(err error) string {
	switch {
	case errors.Is(err, spatial.ErrInvalid):
		return "spatial_invalid"
	case errors.Is(err, spatial.ErrNoJOC):
		return "spatial_no_joc"
	case errors.Is(err, spatial.ErrUnsupported):
		return "spatial_unsupported"
	case errors.Is(err, eac3.ErrNoDolbyTrack), errors.Is(err, eac3.ErrBadConfig):
		return "eac3_config"
	case errors.Is(err, ammp4.ErrPlausibilityFailed):
		return "plausibility"
	case errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, io.EOF):
		return "eof"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "canceled"
	default:
		return ""
	}
}

func control(p *player.Player, c Command) error {
	switch c.Action {
	case "pause":
		return p.Pause()
	case "resume":
		return p.Resume()
	case "seek":
		err := p.SeekFor(c.SeekToken, time.Duration(c.Value*float64(time.Second)))
		if c.SeekToken != 0 && errors.Is(err, context.Canceled) {
			return nil // release from a retired activation
		}
		return err
	case "volume":
		p.Engine().SetVolume(c.Value)
	}
	return nil
}

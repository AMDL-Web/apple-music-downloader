//go:build js

package app

import (
	"context"
	"strings"
	"time"

	"github.com/SyngUp/amcore-hiro-go/ampapi"
	"github.com/egoist/mygo"

	"amdl/apps/desktop/internal/listening"
	"amdl/apps/desktop/internal/playeripc"
	appui "amdl/apps/desktop/internal/ui"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
)

type playerHost struct {
	sequence          uint64
	volume            float64
	hasInitialVolume  bool
	engine            *webAudioEngine
	session           *webSession
	off               func()
	deviceUnavailable bool
}

type prefetchedTrack struct {
	displayIndex int
	songID       string
	stream       playeripc.Stream
	res          client.PlayerResolveResponse
}

type webSession struct {
	id              uint64
	ctx             context.Context
	cancel          context.CancelFunc
	queue           []listening.Track
	order           playeripc.QueueOrder
	displayIndex    int
	activeSlot      int
	activeGen       uint64
	activeMeta      client.PlayerResolveResponse
	activeLoaded    bool
	loading         bool
	playing         bool
	ended           bool
	failure         string
	wantPlaying     bool
	pendingSeek     float64
	hasPendingSeek  bool
	crossfadeSec    int
	crossfading     bool
	crossfadeCancel context.CancelFunc
	trackSeq        uint64
	trackCancel     context.CancelFunc
	lyricsSeq       uint64
	lyricsCancel    context.CancelFunc
	prefetchSeq     uint64
	prefetchCancel  context.CancelFunc
	prefetch        *prefetchedTrack
	historyActiveID string
	lastReportedPos time.Duration
	tickStop        chan struct{}
}

func (a *App) playerVolume() float64 {
	if a.player.hasInitialVolume {
		return a.player.volume
	}
	return listening.DefaultVolume
}

func (a *App) setInitialPlayerVolume(v float64) {
	a.player.volume = clampUnit(v)
	a.player.hasInitialVolume = true
}

func (a *App) hasActivePlayerSession() bool {
	return a.player.session != nil
}

func (a *App) initPlayer() {
	if a.demo != nil {
		return
	}
	if !a.player.hasInitialVolume {
		a.player.volume = listening.DefaultVolume
		a.player.hasInitialVolume = true
	}
	a.player.engine = newWebAudioEngine(func(ev audioEvent) {
		a.postNoSync(func() { a.handleAudioEvent(ev) })
	})
	p := appui.NewPlayback(true)
	p.HideInstall = true
	p.HideOutputDevice = !a.player.engine.SupportsSinkID()
	p.Configure = a.configurePlayer
	p.Inspect = a.inspectPlayer
	p.Play = a.play
	p.Send = a.sendPlayer
	p.SongCredits = a.webSongCredits
	p.SongMotion = a.webSongMotion
	a.view.Player = p
}

func (a *App) updatePlayer() {}

func (a *App) onRemoteConnected() {
	if a.view != nil && a.view.Player != nil {
		a.view.Player.Available.Set(a.demo == nil && a.store.Client() != nil)
	}
	if a.demo == nil && a.settings.DeviceID != "" && a.player.engine != nil && a.player.engine.SupportsSinkID() {
		a.player.engine.SetSinkID(a.settings.DeviceID, func(ok bool) {
			a.postNoSync(func() {
				a.player.deviceUnavailable = !ok
				a.pushWebPlayerStatus(false)
			})
		})
	}
}

func (a *App) disconnectPlayer() {
	if a.view == nil || a.view.Player == nil {
		return
	}
	a.view.Player.Available.Set(false)
	a.stopPlayback()
	if a.quitting && a.player.engine != nil {
		a.player.engine.Close()
		a.player.engine = nil
	}
}

func (a *App) stopPlayback() {
	if s := a.player.session; s != nil {
		a.finishHistoryOnStop(s, 3)
		s.close()
		a.player.session = nil
	}
	if a.player.engine != nil {
		a.player.engine.StopAll()
	}
	if a.player.off != nil {
		a.player.off()
		a.player.off = nil
		mygo.NowPlaying.Clear()
	}
	if a.view != nil && a.view.Player != nil {
		a.view.Player.Clear()
	}
}

func (s *webSession) close() {
	if s.tickStop != nil {
		close(s.tickStop)
		s.tickStop = nil
	}
	if s.trackCancel != nil {
		s.trackCancel()
		s.trackCancel = nil
	}
	if s.lyricsCancel != nil {
		s.lyricsCancel()
		s.lyricsCancel = nil
	}
	if s.prefetchCancel != nil {
		s.prefetchCancel()
		s.prefetchCancel = nil
	}
	if s.crossfadeCancel != nil {
		s.crossfadeCancel()
		s.crossfadeCancel = nil
	}
	if s.cancel != nil {
		s.cancel()
	}
}

func (a *App) play(queue []listening.Track, start listening.Start) {
	p := a.view.Player
	c := a.store.Client()
	if start.Index < 0 || start.Index >= len(queue) || c == nil || p == nil || !p.Enabled() || a.quitting || a.player.engine == nil {
		return
	}
	// Unlock Web Audio synchronously inside the user's click/key gesture before
	// any asynchronous resolve call runs.
	a.player.engine.Unlock()

	if old := a.player.session; old != nil {
		a.finishHistoryOnStop(old, 1)
		old.close()
		a.player.session = nil
	}
	a.player.engine.StopAll()

	prefs := a.settings.AudioPreferences.Normalized()
	start.Volume = a.playerVolume()
	start.AudioPreferences = prefs

	ctx, cancel := context.WithCancel(context.Background())
	a.player.sequence++
	s := &webSession{
		id:           a.player.sequence,
		ctx:          ctx,
		cancel:       cancel,
		queue:        append([]listening.Track(nil), queue...),
		order:        playeripc.QueueOrder{Repeat: start.Repeat},
		activeSlot:   0,
		wantPlaying:  true,
		crossfadeSec: prefs.CrossfadeSeconds,
		tickStop:     make(chan struct{}),
	}
	s.order.Reorder(len(s.queue), start.Index, start.Shuffle)
	s.displayIndex = s.order.IndexOf(start.Index)
	a.player.session = s

	p.Begin(s.queue, start)
	if a.player.off == nil {
		a.player.off = mygo.NowPlaying.OnCommand(a.mediaCommand)
	}
	a.pushWebPlayerStatus(true)
	a.startSessionTicker(s)
	a.startTrack(s, s.displayIndex, true, false)
}

func (a *App) startSessionTicker(s *webSession) {
	stop := s.tickStop
	go func() {
		ticker := time.NewTicker(250 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				a.postNoSync(func() {
					if a.player.session != s || a.quitting {
						return
					}
					a.maybeStartCrossfade(s)
					a.pushWebPlayerStatus(false)
				})
			}
		}
	}()
}

func (a *App) currentTrack(s *webSession) (listening.Track, bool) {
	occ := s.order.Occurrence(s.displayIndex)
	if occ < 0 || occ >= len(s.queue) {
		return listening.Track{}, false
	}
	return s.queue[occ], true
}

func (a *App) startTrack(s *webSession, displayIndex int, autoplay bool, refresh bool) {
	if s.trackCancel != nil {
		s.trackCancel()
		s.trackCancel = nil
	}
	if s.lyricsCancel != nil {
		s.lyricsCancel()
		s.lyricsCancel = nil
	}
	if s.crossfadeCancel != nil {
		s.crossfadeCancel()
		s.crossfadeCancel = nil
	}
	s.crossfading = false
	s.displayIndex = displayIndex
	s.loading = true
	s.playing = false
	s.ended = false
	s.failure = ""
	s.activeLoaded = false
	s.activeMeta = client.PlayerResolveResponse{}
	s.hasPendingSeek = false
	s.wantPlaying = autoplay

	track, ok := a.currentTrack(s)
	if !ok {
		a.stopPlayback()
		return
	}
	a.player.engine.StopAll()
	a.pushWebPlayerStatus(false)

	// Consume matching prefetch immediately if available and settings unchanged.
	prefs := a.settings.AudioPreferences.Normalized()
	if !refresh && s.prefetch != nil && s.prefetch.songID == track.ID && s.prefetch.stream == prefs.Stream {
		pf := s.prefetch
		s.prefetch = nil
		a.activateResolvedTrack(s, track, pf.res, autoplay)
		return
	}

	c := a.store.Client()
	if c == nil {
		s.loading = false
		s.failure = "network"
		a.pushWebPlayerStatus(false)
		return
	}
	s.trackSeq++
	seq := s.trackSeq
	tctx, cancel := context.WithTimeout(s.ctx, 45*time.Second)
	s.trackCancel = cancel
	req := client.PlayerResolveRequest{
		SongID:        track.ID,
		Level:         prefs.Stream.Level,
		Policy:        prefs.Stream.Policy,
		Atmos:         prefs.Stream.Atmos,
		ALACSupported: a.player.engine.ALACSupported(),
		Refresh:       refresh,
	}
	go func() {
		defer cancel()
		res, err := c.ResolvePlayer(tctx, req)
		a.postNoSync(func() {
			if a.player.session != s || s.trackSeq != seq || a.quitting {
				return
			}
			cur, ok := a.currentTrack(s)
			if !ok || cur.ID != track.ID || s.displayIndex != displayIndex {
				return
			}
			if err != nil {
				s.loading = false
				s.playing = false
				s.failure = webPlayerFailureCategory(err)
				a.pushWebPlayerStatus(false)
				return
			}
			a.activateResolvedTrack(s, track, res, s.wantPlaying)
		})
	}()
}

func (a *App) activateResolvedTrack(s *webSession, track listening.Track, res client.PlayerResolveResponse, autoplay bool) {
	c := a.store.Client()
	if c == nil || a.player.engine == nil {
		return
	}
	s.activeMeta = res
	s.activeLoaded = true
	s.loading = true
	s.failure = ""
	gain := soundCheckLinearGain(res.LoudnessGainDB, res.LoudnessPeak, res.HasLoudness, a.settings.SoundCheck)
	streamURL := c.PlayerStreamURL(res.StreamURL)
	s.activeGen = a.player.engine.Load(s.activeSlot, streamURL, a.playerVolume(), gain, autoplay)
	a.pushWebPlayerStatus(false)
	a.fetchLyrics(s, track.ID)
	a.schedulePrefetch(s)
}

func (a *App) fetchLyrics(s *webSession, songID string) {
	if s.lyricsCancel != nil {
		s.lyricsCancel()
		s.lyricsCancel = nil
	}
	c := a.store.Client()
	if c == nil {
		return
	}
	s.lyricsSeq++
	seq := s.lyricsSeq
	ctx, cancel := context.WithTimeout(s.ctx, 15*time.Second)
	s.lyricsCancel = cancel
	lang := locales.Current()
	go func() {
		defer cancel()
		lines, err := c.PlayerLyrics(ctx, songID, lang)
		a.postNoSync(func() {
			if a.player.session != s || s.lyricsSeq != seq || a.quitting {
				return
			}
			if a.view.Player.State.Peek().ID != songID {
				return
			}
			if err != nil || lines == nil {
				lines = []listening.Line{}
			}
			a.view.Player.Lines.Set(lines)
		})
	}()
}

func (a *App) schedulePrefetch(s *webSession) {
	if s.prefetchCancel != nil {
		s.prefetchCancel()
		s.prefetchCancel = nil
	}
	nextDisplay := s.order.AutoNext(s.displayIndex)
	if nextDisplay < 0 || nextDisplay == s.displayIndex {
		s.prefetch = nil
		return
	}
	occ := s.order.Occurrence(nextDisplay)
	if occ < 0 || occ >= len(s.queue) {
		return
	}
	nextTrack := s.queue[occ]
	prefs := a.settings.AudioPreferences.Normalized()
	if s.prefetch != nil && s.prefetch.songID == nextTrack.ID && s.prefetch.stream == prefs.Stream {
		s.prefetch.displayIndex = nextDisplay
		return
	}
	c := a.store.Client()
	if c == nil || a.player.engine == nil {
		return
	}
	s.prefetchSeq++
	seq := s.prefetchSeq
	ctx, cancel := context.WithTimeout(s.ctx, 30*time.Second)
	s.prefetchCancel = cancel
	req := client.PlayerResolveRequest{
		SongID:        nextTrack.ID,
		Level:         prefs.Stream.Level,
		Policy:        prefs.Stream.Policy,
		Atmos:         prefs.Stream.Atmos,
		ALACSupported: a.player.engine.ALACSupported(),
		Ahead:         true,
	}
	go func() {
		defer cancel()
		res, err := c.ResolvePlayer(ctx, req)
		if err != nil {
			return
		}
		a.postNoSync(func() {
			if a.player.session != s || s.prefetchSeq != seq || a.quitting {
				return
			}
			s.prefetch = &prefetchedTrack{
				displayIndex: nextDisplay,
				songID:       nextTrack.ID,
				stream:       prefs.Stream,
				res:          res,
			}
		})
	}()
}

func (a *App) maybeStartCrossfade(s *webSession) {
	if s.crossfadeSec <= 0 || s.crossfading || !s.playing || s.loading || a.player.engine == nil {
		return
	}
	if s.order.Repeat == playeripc.RepeatOne || s.prefetch == nil {
		return
	}
	nextDisplay := s.order.AutoNext(s.displayIndex)
	if nextDisplay < 0 || nextDisplay == s.displayIndex || s.prefetch.displayIndex != nextDisplay {
		return
	}
	dur := a.effectiveDuration(s)
	pos := a.player.engine.Position(s.activeSlot)
	cf := float64(s.crossfadeSec)
	if dur <= cf*2 || pos <= 0 || dur-pos > cf {
		return
	}
	c := a.store.Client()
	if c == nil {
		return
	}
	occ := s.order.Occurrence(nextDisplay)
	if occ < 0 || occ >= len(s.queue) {
		return
	}
	nextTrack := s.queue[occ]
	pf := s.prefetch
	s.prefetch = nil

	oldSlot := s.activeSlot
	newSlot := 1 - oldSlot
	a.finishHistoryOnStop(s, 0)

	s.crossfading = true
	s.displayIndex = nextDisplay
	s.activeSlot = newSlot
	s.activeMeta = pf.res
	s.activeLoaded = true
	s.loading = false
	s.playing = true
	s.ended = false
	s.failure = ""

	gain := soundCheckLinearGain(pf.res.LoudnessGainDB, pf.res.LoudnessPeak, pf.res.HasLoudness, a.settings.SoundCheck)
	streamURL := c.PlayerStreamURL(pf.res.StreamURL)
	s.activeGen = a.player.engine.Load(newSlot, streamURL, a.playerVolume(), gain, false)
	a.player.engine.Crossfade(oldSlot, newSlot, cf, a.playerVolume(), gain)

	cfCtx, cfCancel := context.WithCancel(s.ctx)
	s.crossfadeCancel = cfCancel
	go func() {
		timer := time.NewTimer(time.Duration(cf*float64(time.Second)) + 150*time.Millisecond)
		defer timer.Stop()
		select {
		case <-cfCtx.Done():
			return
		case <-timer.C:
			a.postNoSync(func() {
				if a.player.session != s || cfCtx.Err() != nil {
					return
				}
				if a.player.engine != nil {
					a.player.engine.StopSlot(oldSlot)
				}
				s.crossfading = false
			})
		}
	}()

	a.recordHistoryStart(s, nextTrack, 0, false)
	a.pushWebPlayerStatus(false)
	a.fetchLyrics(s, nextTrack.ID)
	a.schedulePrefetch(s)
}

func (a *App) handleAudioEvent(ev audioEvent) {
	s := a.player.session
	if s == nil || a.quitting || ev.slot != s.activeSlot || ev.gen != s.activeGen {
		return
	}
	switch ev.kind {
	case audioEvtLoadedMeta:
		if s.hasPendingSeek {
			target := s.pendingSeek
			s.hasPendingSeek = false
			a.player.engine.Seek(s.activeSlot, target)
			if s.wantPlaying {
				a.player.engine.Resume(s.activeSlot)
			}
		}
		a.pushWebPlayerStatus(false)
	case audioEvtPlaying:
		wasPlaying := s.playing
		s.loading = false
		s.playing = true
		s.ended = false
		s.failure = ""
		if !wasPlaying {
			if tr, ok := a.currentTrack(s); ok {
				pos := time.Duration(a.player.engine.Position(s.activeSlot) * float64(time.Second))
				a.recordHistoryStart(s, tr, pos, s.historyActiveID == tr.ID)
			}
		}
		a.pushWebPlayerStatus(false)
	case audioEvtPause:
		if !a.player.engine.Ended(s.activeSlot) {
			s.playing = false
			s.loading = false
			a.pushWebPlayerStatus(false)
		}
	case audioEvtWaiting:
		if s.wantPlaying {
			s.loading = true
			a.pushWebPlayerStatus(false)
		}
	case audioEvtTimeUpdate:
		a.maybeStartCrossfade(s)
		a.pushWebPlayerStatus(false)
	case audioEvtEnded:
		a.finishHistoryOnStop(s, 0)
		nextDisplay := s.order.AutoNext(s.displayIndex)
		if nextDisplay < 0 {
			s.playing = false
			s.loading = false
			s.ended = true
			a.pushWebPlayerStatus(false)
			return
		}
		if nextDisplay == s.displayIndex {
			a.player.engine.Seek(s.activeSlot, 0)
			a.player.engine.Resume(s.activeSlot)
			return
		}
		a.startTrack(s, nextDisplay, true, false)
	case audioEvtError:
		s.loading = false
		s.playing = false
		s.failure = "play"
		a.pushWebPlayerStatus(false)
	}
}

func (a *App) sendPlayer(action string, value float64) {
	if action == "stop" {
		a.stopPlayback()
		return
	}
	if action == "volume" {
		v := clampUnit(value)
		a.player.volume = v
		a.player.hasInitialVolume = true
		saveBrowserPlayerPrefs(encodeBrowserPlayerPrefs(a.settings.AudioPreferences, a.settings.LyricDetail, v))
		if s := a.player.session; s != nil && a.player.engine != nil {
			gain := soundCheckLinearGain(s.activeMeta.LoudnessGainDB, s.activeMeta.LoudnessPeak, s.activeMeta.HasLoudness, a.settings.SoundCheck)
			a.player.engine.SetGain(s.activeSlot, v, gain)
			a.pushWebPlayerStatus(false)
		}
		return
	}
	s := a.player.session
	if s == nil || a.player.engine == nil {
		return
	}
	switch action {
	case "pause":
		s.wantPlaying = false
		s.playing = false
		a.player.engine.Pause(s.activeSlot)
		a.pushWebPlayerStatus(false)
	case "resume":
		s.wantPlaying = true
		if s.ended {
			a.player.engine.Seek(s.activeSlot, 0)
			s.ended = false
		}
		if !s.activeLoaded && !s.loading {
			a.startTrack(s, s.displayIndex, true, false)
			return
		}
		a.player.engine.Resume(s.activeSlot)
		a.pushWebPlayerStatus(false)
	case "seek":
		a.seekSession(s, value)
	case "playAt":
		i := int(value)
		if i >= 0 && i < len(s.order.Order) {
			a.finishHistoryOnStop(s, 1)
			a.startTrack(s, i, true, false)
		}
	case "next", "previous":
		delta := 1
		if action == "previous" {
			delta = -1
		}
		target := s.order.Step(s.displayIndex, delta)
		if target < 0 {
			if delta < 0 && !s.loading && s.failure == "" {
				a.seekSession(s, 0)
			}
			return
		}
		a.finishHistoryOnStop(s, 1)
		a.startTrack(s, target, true, false)
	case "shuffle":
		occ := s.order.Occurrence(s.displayIndex)
		if occ < 0 {
			occ = 0
		}
		s.order.Reorder(len(s.queue), occ, value != 0)
		s.displayIndex = s.order.IndexOf(occ)
		s.prefetch = nil
		a.pushWebPlayerStatus(true)
		a.schedulePrefetch(s)
	case "repeat":
		s.order.Repeat = int(value)
		a.pushWebPlayerStatus(false)
		a.schedulePrefetch(s)
	}
}

func (a *App) seekSession(s *webSession, targetSec float64) {
	if targetSec < 0 {
		targetSec = 0
	}
	fromPos := time.Duration(a.player.engine.Position(s.activeSlot) * float64(time.Second))
	if s.activeLoaded && !s.activeMeta.Complete {
		seekableEnd := a.player.engine.SeekableEnd(s.activeSlot)
		if targetSec > seekableEnd+0.25 {
			c := a.store.Client()
			if c != nil {
				u := c.PlayerStreamURL(s.activeMeta.StreamURL)
				if strings.Contains(u, "?") {
					u += "&complete=1"
				} else {
					u += "?complete=1"
				}
				s.activeMeta.Complete = true
				s.hasPendingSeek = true
				s.pendingSeek = targetSec
				s.loading = true
				gain := soundCheckLinearGain(s.activeMeta.LoudnessGainDB, s.activeMeta.LoudnessPeak, s.activeMeta.HasLoudness, a.settings.SoundCheck)
				s.activeGen = a.player.engine.Load(s.activeSlot, u, a.playerVolume(), gain, false)
				a.pushWebPlayerStatus(false)
				return
			}
		}
	}
	a.player.engine.Seek(s.activeSlot, targetSec)
	if tr, ok := a.currentTrack(s); ok {
		a.recordHistorySeek(s, tr, fromPos, time.Duration(targetSec*float64(time.Second)))
	}
	a.pushWebPlayerStatus(false)
}

func (a *App) configurePlayer(prefs playeripc.AudioPreferences) {
	prefs = prefs.Normalized()
	c := a.store.Client()
	if !prefs.ListeningHistory && c != nil {
		if s := a.player.session; s != nil {
			s.historyActiveID = ""
		}
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = c.RevokePlayerActivity(ctx)
		}()
	}
	if a.player.engine != nil && a.player.engine.SupportsSinkID() {
		a.player.engine.SetSinkID(prefs.DeviceID, func(ok bool) {
			a.postNoSync(func() {
				a.player.deviceUnavailable = !ok
				a.pushWebPlayerStatus(false)
			})
		})
	}
	if s := a.player.session; s != nil {
		if a.player.engine != nil && s.activeLoaded {
			gain := soundCheckLinearGain(s.activeMeta.LoudnessGainDB, s.activeMeta.LoudnessPeak, s.activeMeta.HasLoudness, prefs.SoundCheck)
			a.player.engine.SetGain(s.activeSlot, a.playerVolume(), gain)
		}
		if s.prefetch != nil && s.prefetch.stream != prefs.Stream {
			s.prefetch = nil
			a.schedulePrefetch(s)
		}
	}
}

func (a *App) inspectPlayer(action string) {
	p := a.view.Player
	c := a.store.Client()
	if p == nil || c == nil || a.quitting {
		return
	}
	p.Inspecting.Set(true)
	limitBytes := a.settings.AudioPreferences.CacheBytes()

	doneCache := make(chan struct {
		st  client.PlayerCacheStatus
		err error
	}, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		var (
			st  client.PlayerCacheStatus
			err error
		)
		switch action {
		case "clear":
			st, err = c.ClearPlayerCache(ctx)
		case "limit":
			st, err = c.SetPlayerCacheLimit(ctx, limitBytes)
		default:
			st, err = c.PlayerCache(ctx)
		}
		doneCache <- struct {
			st  client.PlayerCacheStatus
			err error
		}{st, err}
	}()

	finish := func(devices []playeripc.Device, devErr bool) {
		go func() {
			res := <-doneCache
			a.postNoSync(func() {
				if a.quitting {
					return
				}
				p.Inspecting.Set(false)
				p.Details.Set(&playeripc.Details{
					Devices:     devices,
					DeviceError: devErr,
					CacheBytes:  res.st.Bytes,
					CacheError:  res.err != nil,
				})
			})
		}()
	}
	if a.player.engine != nil && a.player.engine.SupportsSinkID() {
		a.player.engine.EnumerateOutputs(finish)
	} else {
		finish(nil, false)
	}
}

func (a *App) webSongCredits(ctx context.Context, t listening.Track) listening.Track {
	c := a.store.Client()
	if c == nil || !ampapi.IsCatalogID(t.ID) {
		return t
	}
	got, err := c.PlayerSongCredits(ctx, t.Storefront, t.ID)
	if err != nil {
		return t
	}
	if !ampapi.IsCatalogID(t.ArtistID) {
		t.ArtistID = got.ArtistID
	}
	if !ampapi.IsCatalogID(t.AlbumID) {
		t.AlbumID = got.AlbumID
	}
	if t.Artist == "" {
		t.Artist = got.ArtistName
	}
	if t.Album == "" {
		t.Album = got.AlbumName
	}
	return t
}

func (a *App) webSongMotion(ctx context.Context, storefront, id string) string {
	c := a.store.Client()
	if c == nil || !ampapi.IsCatalogID(id) {
		return ""
	}
	master, err := c.PlayerSongMotion(ctx, storefront, id)
	if err != nil {
		return ""
	}
	return master
}

func (a *App) effectiveDuration(s *webSession) float64 {
	if a.player.engine != nil {
		if d := a.player.engine.Duration(s.activeSlot); d > 0 {
			return d
		}
	}
	if s.activeMeta.DurationMS > 0 {
		return float64(s.activeMeta.DurationMS) / 1000.0
	}
	if tr, ok := a.currentTrack(s); ok && tr.Duration > 0 {
		return tr.Duration.Seconds()
	}
	return 0
}

func (a *App) pushWebPlayerStatus(includeOrder bool) {
	p := a.view.Player
	s := a.player.session
	if p == nil || s == nil {
		return
	}
	tr, ok := a.currentTrack(s)
	if !ok {
		return
	}
	var pos time.Duration
	if a.player.engine != nil && s.activeLoaded {
		pos = time.Duration(a.player.engine.Position(s.activeSlot) * float64(time.Second))
	}
	dur := time.Duration(a.effectiveDuration(s) * float64(time.Second))
	s.lastReportedPos = pos

	st := listening.Status{
		ID:                tr.ID,
		Index:             s.displayIndex,
		Playing:           s.playing,
		Loading:           s.loading,
		Ended:             s.ended,
		Failure:           s.failure,
		Local:             s.activeMeta.Local,
		Codec:             s.activeMeta.Codec,
		DeviceUnavailable: a.player.deviceUnavailable,
		Position:          pos,
		Duration:          dur,
		Volume:            a.playerVolume(),
		Shuffle:           s.order.Shuffle,
		Repeat:            s.order.Repeat,
	}
	if s.activeMeta.Codec != "" {
		st.Signal = playeripc.Signal{
			Bitrate:    s.activeMeta.Bitrate,
			BitDepth:   s.activeMeta.BitDepth,
			SampleRate: s.activeMeta.SampleRate,
			Quality:    s.activeMeta.Quality,
			Fallback:   s.activeMeta.Fallback,
		}
	}
	if includeOrder {
		st.Order = append([]int(nil), s.order.Order...)
	}
	before := p.State.Peek()
	p.Update(st)
	if a.player.off != nil {
		updateMedia(p, before, st)
	}
}

func (a *App) recordHistoryStart(s *webSession, tr listening.Track, pos time.Duration, resumed bool) {
	if !a.settings.ListeningHistory {
		return
	}
	c := a.store.Client()
	if c == nil || !ampapi.IsCatalogID(tr.ID) {
		return
	}
	s.historyActiveID = tr.ID
	durMS := int64(a.effectiveDuration(s) * 1000)
	ev := client.PlayerActivityEvent{
		Kind:       "start",
		SongID:     tr.ID,
		PositionMS: pos.Milliseconds(),
		DurationMS: durMS,
		Repeat:     s.order.Repeat,
		Shuffle:    s.order.Shuffle,
		Resumed:    resumed,
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = c.RecordPlayerActivity(ctx, ev)
	}()
}

func (a *App) finishHistoryOnStop(s *webSession, reason int) {
	if !a.settings.ListeningHistory || s.historyActiveID == "" {
		s.historyActiveID = ""
		return
	}
	c := a.store.Client()
	id := s.historyActiveID
	s.historyActiveID = ""
	if c == nil {
		return
	}
	ev := client.PlayerActivityEvent{
		Kind:       "end",
		SongID:     id,
		PositionMS: s.lastReportedPos.Milliseconds(),
		DurationMS: int64(a.effectiveDuration(s) * 1000),
		Reason:     reason,
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = c.RecordPlayerActivity(ctx, ev)
	}()
}

func (a *App) recordHistorySeek(s *webSession, tr listening.Track, from, to time.Duration) {
	if !a.settings.ListeningHistory || s.historyActiveID != tr.ID {
		return
	}
	c := a.store.Client()
	if c == nil {
		return
	}
	ev := client.PlayerActivityEvent{
		Kind:       "seek",
		SongID:     tr.ID,
		FromMS:     from.Milliseconds(),
		PositionMS: to.Milliseconds(),
		DurationMS: int64(a.effectiveDuration(s) * 1000),
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = c.RecordPlayerActivity(ctx, ev)
	}()
}

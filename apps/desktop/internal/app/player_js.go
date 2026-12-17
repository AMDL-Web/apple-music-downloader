//go:build js

package app

import (
	"context"
	"errors"
	"strings"
	"syscall/js"
	"time"

	"github.com/SyngUp/amcore-hiro-go/activity"
	"github.com/SyngUp/amcore-hiro-go/ampapi"
	"github.com/egoist/mygo"

	"amdl/apps/desktop/internal/listening"
	"amdl/apps/desktop/internal/playeripc"
	appui "amdl/apps/desktop/internal/ui"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
)

type webActivityItem struct {
	client *client.Client
	ev     client.PlayerActivityEvent
}

type playerHost struct {
	sequence          uint64
	volume            float64
	hasInitialVolume  bool
	engine            *webAudioEngine
	session           *webSession
	off               func()
	deviceUnavailable bool
	blobURLs          [2]string
	historyCancel     context.CancelFunc
	historyCh         chan webActivityItem
}

type prefetchedTrack struct {
	displayIndex int
	songID       string
	stream       playeripc.Stream
	preferRemote bool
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
	crossfadeSec    int
	crossfading     bool
	crossfadeCancel context.CancelFunc
	trackSeq        uint64
	trackCancel     context.CancelFunc
	streamCancel    context.CancelFunc
	lyricsSeq       uint64
	lyricsCancel    context.CancelFunc
	prefetchSeq     uint64
	prefetchCancel  context.CancelFunc
	prefetch        *prefetchedTrack
	historyActiveID string
	historyPausedID string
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
	p.HideCache = true
	p.HideOutputDevice = !a.player.engine.SupportsSinkID()
	p.RemoteSource.Set(true)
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
	a.stopWebHistory()
	if a.quitting && a.player.engine != nil {
		a.player.engine.Close()
		a.player.engine = nil
	}
}

func (a *App) stopPlayback() {
	if s := a.player.session; s != nil {
		a.finishHistoryOnStop(s, activity.EndExited)
		s.close()
		a.player.session = nil
	}
	if a.player.engine != nil {
		a.player.engine.StopAll()
	}
	a.revokeAllPlayerBlobURLs()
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
	if s.streamCancel != nil {
		s.streamCancel()
		s.streamCancel = nil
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
	if p == nil || !p.Enabled() || a.quitting || a.store.Client() == nil || a.player.engine == nil {
		return
	}
	if start.Index < 0 || start.Index >= len(queue) {
		return
	}

	// Synchronously unlock AudioContext inside the browser user-gesture call stack.
	a.player.engine.Unlock()

	if old := a.player.session; old != nil {
		a.finishHistoryOnStop(old, activity.EndChangedItem)
		old.close()
		a.player.session = nil
	}
	a.player.engine.StopAll()

	prefs := a.settings.AudioPreferences.Normalized()
	start.AudioPreferences = prefs
	start.Volume = a.playerVolume()
	for _, t := range queue {
		start.IDs = append(start.IDs, t.ID)
	}

	ctx, cancel := context.WithCancel(context.Background())
	a.player.sequence++
	s := &webSession{
		id:           a.player.sequence,
		ctx:          ctx,
		cancel:       cancel,
		queue:        append([]listening.Track(nil), queue...),
		order:        playeripc.QueueOrder{Repeat: start.Repeat},
		crossfadeSec: prefs.CrossfadeSeconds,
		wantPlaying:  true,
		tickStop:     make(chan struct{}),
	}
	s.order.Reorder(len(queue), start.Index, start.Shuffle)
	s.displayIndex = s.order.IndexOf(start.Index)
	if s.displayIndex < 0 {
		s.displayIndex = 0
	}
	a.player.session = s

	p.Begin(queue, start)
	if a.player.off == nil && a.headless == nil && a.preview == nil {
		a.player.off = mygo.NowPlaying.OnCommand(a.mediaCommand)
	}
	if a.player.off != nil {
		updateMedia(p, listening.Status{}, p.State.Peek())
	}

	a.startWebTick(s)
	a.pushWebPlayerStatus(true)
	a.startTrack(s, s.displayIndex, true, false)
}

func (a *App) startWebTick(s *webSession) {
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
					if s.playing || s.loading {
						a.maybeStartCrossfade(s)
						a.pushWebPlayerStatus(false)
					}
				})
			}
		}
	}()
}

func (a *App) currentTrack(s *webSession) (listening.Track, bool) {
	if s == nil {
		return listening.Track{}, false
	}
	occ := s.order.Occurrence(s.displayIndex)
	if occ < 0 || occ >= len(s.queue) {
		return listening.Track{}, false
	}
	return s.queue[occ], true
}

func (a *App) usesPCMPipeline(res client.PlayerResolveResponse) bool {
	if res.Mode == "direct" {
		return true
	}
	return strings.EqualFold(res.Codec, "alac") && !a.player.engine.SupportsALAC()
}

func (a *App) startTrack(s *webSession, displayIndex int, autoplay bool, refresh bool) {
	if s == nil || a.player.session != s || a.quitting {
		return
	}
	occ := s.order.Occurrence(displayIndex)
	if occ < 0 || occ >= len(s.queue) {
		return
	}
	track := s.queue[occ]

	if s.trackCancel != nil {
		s.trackCancel()
		s.trackCancel = nil
	}
	if s.streamCancel != nil {
		s.streamCancel()
		s.streamCancel = nil
	}
	if s.crossfadeCancel != nil {
		s.crossfadeCancel()
		s.crossfadeCancel = nil
		s.crossfading = false
	}
	a.player.engine.StopAll()

	s.displayIndex = displayIndex
	s.activeLoaded = false
	s.activeMeta = client.PlayerResolveResponse{}
	s.loading = true
	s.playing = false
	s.ended = false
	s.failure = ""
	s.wantPlaying = autoplay
	s.lastReportedPos = 0

	prefs := a.settings.AudioPreferences.Normalized()
	streamPref := prefs.Stream

	// Reuse prefetched control-plane manifest + keys if they match.
	if !refresh && s.prefetch != nil &&
		s.prefetch.displayIndex == displayIndex &&
		s.prefetch.songID == track.ID &&
		s.prefetch.stream == streamPref &&
		s.prefetch.preferRemote == prefs.PreferRemoteSource {
		pre := s.prefetch
		s.prefetch = nil
		a.activateResolved(s, pre.res, 0, autoplay)
		a.fetchLyrics(s, track.ID)
		a.schedulePrefetch(s)
		return
	}
	s.prefetch = nil
	a.pushWebPlayerStatus(false)
	a.fetchLyrics(s, track.ID)

	c := a.store.Client()
	if c == nil {
		s.loading = false
		s.failure = "play"
		a.pushWebPlayerStatus(false)
		return
	}
	s.trackSeq++
	seq := s.trackSeq
	tctx, cancel := context.WithTimeout(s.ctx, 45*time.Second)
	s.trackCancel = cancel
	req := client.PlayerResolveRequest{
		SongID:       track.ID,
		Level:        streamPref.Level,
		Policy:       streamPref.Policy,
		Atmos:        streamPref.Atmos,
		PreferRemote: prefs.PreferRemoteSource,
		Refresh:      refresh,
	}
	go func() {
		defer cancel()
		res, err := c.ResolvePlayer(tctx, req)
		a.postNoSync(func() {
			if a.player.session != s || s.trackSeq != seq || a.quitting {
				return
			}
			cur, ok := a.currentTrack(s)
			if !ok || cur.ID != track.ID {
				return
			}
			if err != nil {
				s.loading = false
				s.playing = false
				s.failure = webPlayerFailureCategory(err)
				a.pushWebPlayerStatus(false)
				return
			}
			a.activateResolved(s, res, 0, autoplay)
			a.schedulePrefetch(s)
		})
	}()
}

func isInProcClient(c *client.Client) bool {
	return c != nil && strings.HasPrefix(c.BaseURL(), "http://amdl.browser")
}

func (a *App) setPlayerBlobURL(slot int, url string) {
	if slot < 0 || slot >= len(a.player.blobURLs) {
		return
	}
	if old := a.player.blobURLs[slot]; old != "" {
		js.Global().Get("URL").Call("revokeObjectURL", old)
	}
	a.player.blobURLs[slot] = url
}

func (a *App) revokeAllPlayerBlobURLs() {
	for i := range a.player.blobURLs {
		a.setPlayerBlobURL(i, "")
	}
}

func createBrowserBlobURL(data []byte, contentType string) string {
	u8 := js.Global().Get("Uint8Array").New(len(data))
	js.CopyBytesToJS(u8, data)
	parts := js.Global().Get("Array").New(u8)
	opts := js.Global().Get("Object").New()
	if contentType != "" {
		opts.Set("type", contentType)
	}
	blob := js.Global().Get("Blob").New(parts, opts)
	return js.Global().Get("URL").Call("createObjectURL", blob).String()
}

func (a *App) activateResolved(s *webSession, res client.PlayerResolveResponse, startSec float64, autoplay bool) {
	c := a.store.Client()
	if c == nil || a.player.engine == nil {
		return
	}
	if s.streamCancel != nil {
		s.streamCancel()
		s.streamCancel = nil
	}
	s.activeMeta = res
	s.activeLoaded = true
	s.loading = true
	s.ended = false
	s.failure = ""
	gain := soundCheckLinearGain(res.LoudnessGainDB, res.LoudnessPeak, res.HasLoudness, a.settings.SoundCheck)

	if a.usesPCMPipeline(res) {
		slot := s.activeSlot
		gen := a.player.engine.BeginPCM(slot, startSec, a.playerVolume(), gain, autoplay)
		s.activeGen = gen
		streamCtx, cancel := context.WithCancel(s.ctx)
		s.streamCancel = cancel
		a.launchPCMStream(s, streamCtx, slot, gen, res, startSec)
		a.pushWebPlayerStatus(false)
		return
	}

	if isInProcClient(c) {
		slot := s.activeSlot
		streamCtx, cancel := context.WithCancel(s.ctx)
		s.streamCancel = cancel
		vol := a.playerVolume()
		go func() {
			data, _, ct, err := c.FetchPlayerBytes(streamCtx, res.StreamURL, "")
			if err != nil {
				if streamCtx.Err() == nil {
					a.postNoSync(func() {
						if a.player.session != s || s.activeSlot != slot || a.quitting {
							return
						}
						s.loading = false
						s.playing = false
						s.failure = "play"
						a.pushWebPlayerStatus(false)
					})
				}
				return
			}
			if ct == "" {
				ct = res.ContentType
			}
			a.postNoSync(func() {
				if a.player.session != s || s.activeSlot != slot || streamCtx.Err() != nil || a.quitting {
					return
				}
				blobURL := createBrowserBlobURL(data, ct)
				a.setPlayerBlobURL(slot, blobURL)
				s.activeGen = a.player.engine.Load(slot, blobURL, vol, gain, autoplay)
				if startSec > 0 {
					a.player.engine.SeekMedia(slot, startSec)
				}
				a.pushWebPlayerStatus(false)
			})
		}()
		a.pushWebPlayerStatus(false)
		return
	}

	u := c.PlayerStreamURL(res.StreamURL)
	s.activeGen = a.player.engine.Load(s.activeSlot, u, a.playerVolume(), gain, autoplay)
	if startSec > 0 {
		a.player.engine.SeekMedia(s.activeSlot, startSec)
	}
	a.pushWebPlayerStatus(false)
}

func (a *App) launchPCMStream(s *webSession, ctx context.Context, slot int, gen uint64, res client.PlayerResolveResponse, startSec float64) {
	c := a.store.Client()
	engine := a.player.engine
	if c == nil || engine == nil {
		return
	}
	songID := ""
	if cur, ok := a.currentTrack(s); ok {
		songID = cur.ID
	}
	prefs := a.settings.AudioPreferences.Normalized()
	go func() {
		var err error
		if res.Mode == "direct" {
			var fallbackFetch fallbackBytesFetcher
			if res.ProxyURL != "" {
				if isInProcClient(c) {
					fallbackFetch = func(fctx context.Context, targetURL, rangeHeader string) ([]byte, error) {
						data, _, _, ferr := c.FetchPlayerBytes(fctx, c.PlayerProxyURL(res.ProxyURL, targetURL), rangeHeader)
						return data, ferr
					}
				} else {
					fallbackFetch = func(fctx context.Context, targetURL, rangeHeader string) ([]byte, error) {
						return doSingleFetch(fctx, c.PlayerProxyURL(res.ProxyURL, targetURL), rangeHeader, false)
					}
				}
			}
			err = streamDirectTrack(ctx, engine, slot, gen, res, fallbackFetch, startSec, directStreamCallbacks{
				onLoudness: func(gainDB, peak float64) {
					a.postNoSync(func() {
						if a.player.session != s || s.activeSlot != slot || s.activeGen != gen || a.quitting {
							return
						}
						s.activeMeta.LoudnessGainDB = gainDB
						s.activeMeta.LoudnessPeak = peak
						s.activeMeta.HasLoudness = true
						g := soundCheckLinearGain(gainDB, peak, true, a.settings.SoundCheck)
						engine.SetGain(slot, a.playerVolume(), g)
					})
				},
				onRefreshKeys: func(rctx context.Context) ([]client.PlayerKeyMaterial, error) {
					freshRes, rerr := c.ResolvePlayer(rctx, client.PlayerResolveRequest{
						SongID:       songID,
						Level:        prefs.Stream.Level,
						Policy:       prefs.Stream.Policy,
						Atmos:        prefs.Stream.Atmos,
						PreferRemote: true,
						Refresh:      true,
					})
					if rerr != nil {
						return nil, rerr
					}
					return freshRes.Keys, nil
				},
			})
		} else {
			if isInProcClient(c) {
				err = streamLocalALACWithFetcher(ctx, engine, slot, gen, res.StreamURL, startSec, c.FetchPlayerBytes)
			} else {
				audioURL := c.PlayerStreamURL(res.StreamURL)
				err = streamLocalALAC(ctx, engine, slot, gen, audioURL, startSec)
			}
		}
		if err != nil && !errors.Is(err, context.Canceled) && ctx.Err() == nil {
			a.postNoSync(func() {
				if a.player.session != s || s.activeSlot != slot || s.activeGen != gen || a.quitting {
					return
				}
				s.loading = false
				s.playing = false
				s.failure = "play"
				a.pushWebPlayerStatus(false)
			})
		}
	}()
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
		return
	}
	occ := s.order.Occurrence(nextDisplay)
	if occ < 0 || occ >= len(s.queue) {
		return
	}
	nextTrack := s.queue[occ]
	prefs := a.settings.AudioPreferences.Normalized()
	streamPref := prefs.Stream
	if s.prefetch != nil &&
		s.prefetch.displayIndex == nextDisplay &&
		s.prefetch.songID == nextTrack.ID &&
		s.prefetch.stream == streamPref &&
		s.prefetch.preferRemote == prefs.PreferRemoteSource {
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
		SongID:       nextTrack.ID,
		Level:        streamPref.Level,
		Policy:       streamPref.Policy,
		Atmos:        streamPref.Atmos,
		PreferRemote: prefs.PreferRemoteSource,
		Ahead:        true,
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
				stream:       streamPref,
				preferRemote: prefs.PreferRemoteSource,
				res:          res,
			}
		})
	}()
}

func (a *App) maybeStartCrossfade(s *webSession) {
	if s == nil || !s.playing || s.loading || s.crossfading || s.crossfadeSec <= 0 || s.prefetch == nil || a.player.engine == nil {
		return
	}
	dur := a.effectiveDurationSec(s)
	pos := a.player.engine.Position(s.activeSlot)
	if dur <= float64(s.crossfadeSec)+1.5 || pos <= 0 {
		return
	}
	remaining := dur - pos
	if remaining > float64(s.crossfadeSec) || remaining < 0.25 {
		return
	}
	pre := s.prefetch
	nextDisplay := s.order.AutoNext(s.displayIndex)
	if nextDisplay != pre.displayIndex {
		return
	}
	occ := s.order.Occurrence(nextDisplay)
	if occ < 0 || occ >= len(s.queue) {
		return
	}
	c := a.store.Client()
	if c == nil {
		return
	}
	nextTrack := s.queue[occ]
	fromSlot := s.activeSlot
	toSlot := 1 - fromSlot
	s.prefetch = nil
	s.crossfading = true

	gain := soundCheckLinearGain(pre.res.LoudnessGainDB, pre.res.LoudnessPeak, pre.res.HasLoudness, a.settings.SoundCheck)
	if s.streamCancel != nil {
		s.streamCancel()
		s.streamCancel = nil
	}
	var toGen uint64
	if a.usesPCMPipeline(pre.res) {
		toGen = a.player.engine.BeginPCM(toSlot, 0, 0, gain, false)
		streamCtx, cancel := context.WithCancel(s.ctx)
		s.streamCancel = cancel
		a.launchPCMStream(s, streamCtx, toSlot, toGen, pre.res, 0)
	} else {
		u := c.PlayerStreamURL(pre.res.StreamURL)
		toGen = a.player.engine.Load(toSlot, u, 0, gain, false)
	}

	fadeSec := remaining
	a.player.engine.Crossfade(fromSlot, toSlot, fadeSec, a.playerVolume(), gain)

	a.finishHistoryOnStop(s, activity.EndNaturalEnd)
	s.displayIndex = nextDisplay
	s.activeSlot = toSlot
	s.activeGen = toGen
	s.activeMeta = pre.res
	s.activeLoaded = true
	s.loading = false
	s.playing = true
	s.ended = false
	s.failure = ""

	cfCtx, cancel := context.WithCancel(s.ctx)
	s.crossfadeCancel = cancel
	go func() {
		defer cancel()
		timer := time.NewTimer(time.Duration(fadeSec*float64(time.Second)) + 150*time.Millisecond)
		defer timer.Stop()
		select {
		case <-cfCtx.Done():
			return
		case <-timer.C:
			a.postNoSync(func() {
				if a.player.session != s || a.quitting {
					return
				}
				if s.activeSlot != fromSlot {
					a.player.engine.StopSlot(fromSlot)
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
		a.pushWebPlayerStatus(false)
	case audioEvtPlaying:
		s.loading = false
		s.playing = true
		s.ended = false
		s.failure = ""
		if tr, ok := a.currentTrack(s); ok && s.historyActiveID != tr.ID {
			pos := time.Duration(a.player.engine.Position(s.activeSlot) * float64(time.Second))
			resumed := s.historyPausedID == tr.ID
			s.historyPausedID = ""
			a.recordHistoryStart(s, tr, pos, resumed)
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
		a.finishHistoryOnStop(s, activity.EndNaturalEnd)
		nextDisplay := s.order.AutoNext(s.displayIndex)
		if nextDisplay < 0 {
			s.playing = false
			s.loading = false
			s.ended = true
			a.pushWebPlayerStatus(false)
			return
		}
		if nextDisplay == s.displayIndex {
			a.seekSession(s, 0)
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
		a.finishHistoryOnStop(s, activity.EndPaused)
		a.pushWebPlayerStatus(false)
	case "resume":
		s.wantPlaying = true
		if s.ended {
			s.ended = false
			a.seekSession(s, 0)
			return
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
			a.finishHistoryOnStop(s, activity.EndChangedItem)
			a.startTrack(s, i, true, false)
		}
	case "next", "previous":
		delta := 1
		reason := activity.EndSkippedForward
		if action == "previous" {
			delta = -1
			reason = activity.EndSkippedBackward
		}
		target := s.order.Step(s.displayIndex, delta)
		if target < 0 {
			if delta < 0 && !s.loading && s.failure == "" {
				a.seekSession(s, 0)
			}
			return
		}
		a.finishHistoryOnStop(s, reason)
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
	if s.activeLoaded && a.usesPCMPipeline(s.activeMeta) {
		a.activateResolved(s, s.activeMeta, targetSec, s.wantPlaying)
	} else {
		a.player.engine.SeekMedia(s.activeSlot, targetSec)
	}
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
			s.historyPausedID = ""
		}
		a.stopWebHistory()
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
		if s.prefetch != nil && (s.prefetch.stream != prefs.Stream || s.prefetch.preferRemote != prefs.PreferRemoteSource) {
			s.prefetch = nil
			a.schedulePrefetch(s)
		}
	}
}

func (a *App) inspectPlayer(action string) {
	p := a.view.Player
	if p == nil || a.quitting || a.player.engine == nil || !a.player.engine.SupportsSinkID() {
		return
	}
	p.Inspecting.Set(true)
	a.player.engine.EnumerateOutputDevices(func(devices []playeripc.Device) {
		a.postNoSync(func() {
			if a.quitting {
				return
			}
			p.Details.Set(&playeripc.Details{Devices: devices})
			p.Inspecting.Set(false)
		})
	})
}

func (a *App) webSongCredits(ctx context.Context, t listening.Track) listening.Track {
	c := a.store.Client()
	if c == nil || !ampapi.IsCatalogID(t.ID) {
		return t
	}
	tctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	cr, err := c.PlayerSongCredits(tctx, t.Storefront, t.ID)
	if err != nil {
		return t
	}
	if !ampapi.IsCatalogID(t.ArtistID) && ampapi.IsCatalogID(cr.ArtistID) {
		t.ArtistID = cr.ArtistID
	}
	if !ampapi.IsCatalogID(t.AlbumID) && ampapi.IsCatalogID(cr.AlbumID) {
		t.AlbumID = cr.AlbumID
	}
	if t.Artist == "" && cr.ArtistName != "" {
		t.Artist = cr.ArtistName
	}
	if t.Album == "" && cr.AlbumName != "" {
		t.Album = cr.AlbumName
	}
	return t
}

func (a *App) webSongMotion(ctx context.Context, storefront, songID string) string {
	c := a.store.Client()
	if c == nil || !ampapi.IsCatalogID(songID) {
		return ""
	}
	tctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	master, err := c.PlayerSongMotion(tctx, storefront, songID)
	if err != nil {
		return ""
	}
	return master
}

func (a *App) effectiveDurationSec(s *webSession) float64 {
	if s == nil {
		return 0
	}
	if a.player.engine != nil && s.activeLoaded {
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
	s := a.player.session
	p := a.view.Player
	if s == nil || p == nil {
		return
	}
	tr, ok := a.currentTrack(s)
	if !ok {
		return
	}
	var pos time.Duration
	if a.player.engine != nil && s.activeLoaded {
		pos = time.Duration(a.player.engine.Position(s.activeSlot) * float64(time.Second))
		s.lastReportedPos = pos
	}
	dur := time.Duration(a.effectiveDurationSec(s) * float64(time.Second))
	if pos > dur && dur > 0 {
		pos = dur
	}
	st := listening.Status{
		ID:                tr.ID,
		Index:             s.displayIndex,
		Playing:           s.playing,
		Loading:           s.loading,
		Ended:             s.ended,
		Failure:           s.failure,
		Position:          pos,
		Duration:          dur,
		Volume:            a.playerVolume(),
		Shuffle:           s.order.Shuffle,
		Repeat:            s.order.Repeat,
		Local:             s.activeMeta.Local,
		Codec:             s.activeMeta.Codec,
		DeviceUnavailable: a.player.deviceUnavailable,
		Signal: playeripc.Signal{
			Quality:    s.activeMeta.Quality,
			BitDepth:   s.activeMeta.BitDepth,
			SampleRate: s.activeMeta.SampleRate,
			Bitrate:    s.activeMeta.Bitrate,
			Fallback:   s.activeMeta.FallbackReason,
		},
	}
	if includeOrder {
		st.Order = append([]int(nil), s.order.Order...)
	}
	prev := p.State.Peek()
	p.Update(st)
	if a.player.off != nil {
		updateMedia(p, prev, p.State.Peek())
	}
}

func webActivityRepeat(mode int) int {
	switch mode {
	case playeripc.RepeatAll:
		return 1
	case playeripc.RepeatOne:
		return 2
	default:
		return 0
	}
}

func (a *App) stopWebHistory() {
	if a.player.historyCancel != nil {
		a.player.historyCancel()
		a.player.historyCancel = nil
	}
	a.player.historyCh = nil
}

func (a *App) enqueueWebActivity(c *client.Client, ev client.PlayerActivityEvent) {
	if c == nil {
		return
	}
	if a.player.historyCh == nil {
		ctx, cancel := context.WithCancel(context.Background())
		ch := make(chan webActivityItem, 32)
		a.player.historyCancel = cancel
		a.player.historyCh = ch
		go runWebHistory(ctx, ch)
	}
	select {
	case a.player.historyCh <- webActivityItem{client: c, ev: ev}:
	default:
		a.stopWebHistory()
	}
}

func runWebHistory(ctx context.Context, events <-chan webActivityItem) {
	for {
		select {
		case <-ctx.Done():
			return
		case item, ok := <-events:
			if !ok || ctx.Err() != nil {
				return
			}
			reqCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			_ = item.client.RecordPlayerActivity(reqCtx, item.ev)
			cancel()
		}
	}
}

func (a *App) recordHistoryStart(s *webSession, tr listening.Track, pos time.Duration, resumed bool) {
	if !a.settings.ListeningHistory || s == nil || !ampapi.IsCatalogID(tr.ID) {
		return
	}
	c := a.store.Client()
	if c == nil {
		return
	}
	s.historyActiveID = tr.ID
	s.historyPausedID = ""
	ev := client.PlayerActivityEvent{
		Kind:       "start",
		SongID:     tr.ID,
		PositionMS: pos.Milliseconds(),
		DurationMS: int64(a.effectiveDurationSec(s) * 1000),
		Resumed:    resumed,
		Shuffle:    s.order.Shuffle,
		Repeat:     webActivityRepeat(s.order.Repeat),
		Container:  listening.RemoteContainer(tr.Origin),
	}
	a.enqueueWebActivity(c, ev)
}

func (a *App) recordHistorySeek(s *webSession, tr listening.Track, from, to time.Duration) {
	if !a.settings.ListeningHistory || s == nil || s.historyActiveID != tr.ID {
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
		DurationMS: int64(a.effectiveDurationSec(s) * 1000),
	}
	a.enqueueWebActivity(c, ev)
}

func (a *App) finishHistoryOnStop(s *webSession, reason int) {
	if !a.settings.ListeningHistory || s == nil || s.historyActiveID == "" {
		return
	}
	c := a.store.Client()
	songID := s.historyActiveID
	s.historyActiveID = ""
	if reason == activity.EndPaused {
		s.historyPausedID = songID
	} else {
		s.historyPausedID = ""
	}
	if c == nil {
		return
	}
	pos := s.lastReportedPos
	if a.player.engine != nil && s.activeLoaded {
		pos = time.Duration(a.player.engine.Position(s.activeSlot) * float64(time.Second))
	}
	ev := client.PlayerActivityEvent{
		Kind:       "end",
		SongID:     songID,
		PositionMS: pos.Milliseconds(),
		DurationMS: int64(a.effectiveDurationSec(s) * 1000),
		Reason:     reason,
	}
	a.enqueueWebActivity(c, ev)
}

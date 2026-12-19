//go:build !js

package app

import (
	"context"
	"errors"
	"runtime"
	"slices"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/video"

	"amdl/apps/desktop/internal/listening"
	"amdl/apps/desktop/internal/playeripc"
	"amdl/internal/mvstream"
)

type mixedQueue struct {
	tracks       []listening.Track
	order        playeripc.QueueOrder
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

type videoSession struct {
	id                           uint64
	track                        listening.Track
	displayIndex                 int
	ctx                          context.Context
	cancel                       context.CancelFunc
	stopLoopback                 func()
	player                       *ui.VideoPlayer
	tickStop                     chan struct{}
	wantPlaying                  bool
	pendingSeek                  time.Duration
	seekApplied                  bool
	endedHandled                 bool
	resolved                     listening.ResolvedVideo
	requestedQuality             string
	failure                      string
	deadline                     time.Time
	switchStart, opened, readyAt time.Time
	resolvedAt, loopbackAt       time.Time
	stalledSince                 time.Time
	lastPosition                 time.Duration
	retryURL                     string
	seeks                        int
	resuming                     bool
	handoff                      videoHandoff
	hlsStartup                   time.Duration
	// The detached, audible source survives online quality changes. Never
	// chain sessions: a replacement takes ownership of this one source.
	audio *videoSession
}

func (v *videoSession) stopTicks() {
	if v.tickStop != nil {
		close(v.tickStop)
		v.tickStop = nil
	}
}

func (v *videoSession) sound() *videoSession {
	if v.audio != nil {
		return v.audio
	}
	return v
}

func (v *videoSession) close() {
	if v == nil {
		return
	}
	v.audio.close()
	v.audio = nil
	v.stopTicks()
	if v.cancel != nil {
		v.cancel()
		v.cancel = nil
	}
	if v.player != nil {
		v.player.Close()
		v.player = nil
	}
	if v.stopLoopback != nil {
		v.stopLoopback()
		v.stopLoopback = nil
	}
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

func (a *App) stopVideoSessionOnly() {
	a.closeVideoWindow()
	a.dropStandbyVideo()
	a.cancelVideoSwitch()
	if a.player.video != nil {
		a.log.Debug("player stop video", "queue", a.player.sequence)
		a.player.video.close()
		a.player.video = nil
	}
	if a.view != nil && a.view.Player != nil {
		a.view.Player.Video.Set(nil)
		a.view.Player.VideoQuality.Set("")
		a.view.Player.VideoQualities.Set(nil)
		a.view.Player.VideoChoicesLoading.Set(false)
		a.view.Player.VideoSwitchFailed.Set(false)
	}
}

func (a *App) playMixedQueue(queue []listening.Track, start listening.Start) {
	p := a.view.Player
	if p == nil || !p.CanPlayVideo() || a.quitting || a.player.library == nil {
		return
	}
	if start.Index < 0 || start.Index >= len(queue) {
		return
	}
	a.endInspection()
	a.stopAudioSessionOnly()
	a.stopVideoSessionOnly()

	mq := &mixedQueue{
		tracks: append([]listening.Track(nil), queue...),
		order:  playeripc.QueueOrder{Repeat: start.Repeat},
	}
	mq.order.Reorder(len(queue), start.Index, start.Shuffle)
	mq.displayIndex = mq.order.IndexOf(start.Index)
	if mq.displayIndex < 0 {
		mq.displayIndex = 0
	}
	a.player.mixed = mq

	start.Volume = a.player.volume
	if start.Origin == (listening.Origin{}) {
		start.Origin = queue[start.Index].Origin
	}
	p.SongMotion = a.player.library.SongMotion
	p.SongCredits = a.player.library.SongCredits
	p.TrackStreams = a.player.library.TrackStreams
	p.Begin(queue, start)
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

	// Audio song inside a mixed queue.
	a.stopVideoSessionOnly()
	p := a.view.Player
	if !p.Installed.Peek() {
		a.pushMixedStatus(mq, listening.Status{
			ID:      track.ID,
			Index:   displayIndex,
			Volume:  a.player.volume,
			Shuffle: mq.order.Shuffle,
			Repeat:  mq.order.Repeat,
			Order:   mq.orderSlice(),
			Failure: "component",
		})
		return
	}
	a.startSingleAudioInMixed(mq, track, displayIndex)
}

func (a *App) startVideoTrack(mq *mixedQueue, track listening.Track, displayIndex int, quality string, resumePos time.Duration, autoplay bool) {
	switching := quality != "" && a.player.video != nil && a.player.video.track.ID == track.ID
	a.startVideoSource(mq, track, displayIndex, quality, resumePos, autoplay, true, switching)
}

func (a *App) startVideoSource(mq *mixedQueue, track listening.Track, displayIndex int, quality string, resumePos time.Duration, autoplay, enhanced, switching bool) {
	lib := a.player.library
	if lib == nil || a.view == nil || a.view.Player == nil {
		return
	}
	if switching {
		a.cancelVideoSwitch()
		a.dropStandbyVideo()
	} else {
		a.stopVideoSessionOnly()
	}

	ctx, cancel := context.WithCancel(context.Background())
	a.player.sequence++
	vs := &videoSession{
		id:               a.player.sequence,
		track:            track,
		displayIndex:     displayIndex,
		ctx:              ctx,
		cancel:           cancel,
		wantPlaying:      autoplay,
		pendingSeek:      resumePos,
		requestedQuality: quality,
	}
	if switching {
		a.beginVideoSwitch(vs)
	} else {
		a.player.video = vs
		a.pushMixedStatus(mq, listening.Status{
			ID:       track.ID,
			Index:    displayIndex,
			Loading:  true,
			Playing:  false,
			Position: resumePos,
			Duration: track.Duration,
			Volume:   a.player.volume,
			Shuffle:  mq.order.Shuffle,
			Repeat:   mq.order.Repeat,
			Order:    mq.orderSlice(),
		})
	}

	var startup *mvstream.Startup
	if switching {
		startup = a.player.video.resolved.Startup
	}
	if startup == nil {
		startup = &mvstream.Startup{}
	}
	go func() {
		resolved, err := lib.ResolveVideo(ctx, mvstream.Request{Storefront: track.Storefront, VideoID: track.ID, Quality: quality, Enhanced: enhanced})
		resolvedAt := time.Now()
		if resolved.Protocol == "hls" || resolved.Protocol == "classic" {
			resolved.Startup = startup
		}
		var stopLoopback func()
		openURL := resolved.MediaURL
		if err == nil && (resolved.Protocol == "classic" || resolved.Protocol == "hls") {
			start := listening.StartClassicVideoLoopback
			if resolved.Protocol == "hls" {
				start = listening.StartHLSVideoLoopback
			}
			openURL, stopLoopback, err = start(ctx, resolved)
		}
		loopbackAt := time.Now()
		if errors.Is(err, context.Canceled) {
			if stopLoopback != nil {
				stopLoopback()
			}
			return
		}
		a.postNoSync(func() {
			if (a.player.video != vs && a.player.nextVideo != vs) || a.quitting {
				if stopLoopback != nil {
					stopLoopback()
				}
				return
			}
			vs.resolved = resolved
			vs.resolvedAt, vs.loopbackAt = resolvedAt, loopbackAt
			vs.stopLoopback = stopLoopback

			if err == nil {
				switch resolved.Protocol {
				case "local":
					vs.player, err = video.Open(resolved.LocalPath)
				case "classic", "hls", "preview":
					vs.player, err = video.OpenURL(openURL)
				default:
					err = errors.New("unknown video protocol")
				}
			}
			if err != nil {
				a.log.Warn("video source failed", "video", track.ID, "protocol", resolved.Protocol, "error", err)
				if a.retryClassicVideo(vs, mq) {
					return
				}
				if switching {
					a.failVideoSwitch()
					return
				}
				vs.failure = "play"
				var ve *listening.VideoError
				if errors.As(err, &ve) && ve.Category != "" {
					vs.failure = ve.Category
				}
				vs.close()
				a.pushVideoStatus(vs, mq)
				return
			}
			if switching {
				// Muted is MyGo's decorative-video mode (held under
				// Reduce Motion). Zero gain keeps the media clock running.
				vs.player.SetVolume(0)
				vs.opened = time.Now()
				// GStreamer's seekLocked queues a seek issued before preroll.
				// Other engines can drop it until the item is ready.
				if runtime.GOOS == "linux" && resolved.Protocol != "local" {
					if resolved.Protocol == "classic" {
						vs.retryURL = openURL
					}
					old := a.player.video
					if old.player != nil && old.wantPlaying && old.player.Playing() && !old.player.Buffering() {
						vs.primeVideoSwitch(vs.opened, old.sound())
					}
				}
				a.view.Player.NextVideo.Set(vs.player)
				a.startVideoTicker(vs, mq)
				return
			}
			a.publishVideo(vs, mq)
		})
	}()
}

func (v *videoSession) primeVideoSwitch(now time.Time, clock *videoSession) {
	live := clock.player.Position()
	setup := v.loopbackAt.Sub(v.resolvedAt)
	if v.resolved.Protocol == "hls" {
		v.player.Seek(v.handoff.primeHLS(now, live, setup, clock.hlsStartup))
	} else {
		lead := min(480*time.Millisecond, 300*time.Millisecond+setup)
		if v.resolved.Protocol == "classic" {
			lead = 550 * time.Millisecond
			if v.resolved.Quality == "480p" {
				lead = 400 * time.Millisecond
			}
		}
		v.player.Seek(v.handoff.prime(now, live, lead))
	}
	v.seeks++
}

// Some system decoders accept the HLS URL but fail asynchronously on
// HEVC, HDR or multichannel audio. Restart once without HLS, preserving
// the latest play/pause intent and seek position.
func (a *App) retryClassicVideo(vs *videoSession, mq *mixedQueue) bool {
	if vs.resolved.Protocol != "hls" || vs.requestedQuality == "2160p" {
		return false
	}
	isSwitch := a.player.nextVideo == vs
	pos := vs.pendingSeek
	if !isSwitch && vs.player != nil && (pos == 0 || vs.seekApplied) {
		pos = vs.player.Position()
	}
	a.startVideoSource(mq, vs.track, vs.displayIndex, vs.requestedQuality, pos, vs.wantPlaying, false, isSwitch)
	return true
}

func (a *App) publishVideo(vs *videoSession, mq *mixedQueue) {
	p := a.view.Player
	if vs.audio == nil {
		vs.player.SetVolume(a.player.volume)
	}
	if !vs.wantPlaying {
		vs.player.Pause()
	} else if !vs.player.Playing() {
		vs.player.Play()
	}
	p.Video.Set(vs.player)
	p.VideoQuality.Set(vs.resolved.Quality)
	p.VideoQualities.Set(vs.resolved.Available)
	p.VideoChoicesLoading.Set(false)
	a.startVideoTicker(vs, mq)
	a.pushVideoStatus(vs, mq)
}

func (a *App) startVideoTicker(vs *videoSession, mq *mixedQueue) {
	stop := make(chan struct{})
	vs.tickStop = stop
	interval := 150 * time.Millisecond
	if a.player.nextVideo == vs {
		interval = videoSwitchTick
	}
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				a.postNoSync(func() {
					if vs.tickStop != stop || a.quitting {
						return
					}
					if a.player.nextVideo == vs {
						a.pollVideoSwitch(vs, mq)
					} else if a.player.video == vs {
						a.pollVideoSession(vs, mq)
					}
				})
			}
		}
	}()
}

func (a *App) pollVideoSession(vs *videoSession, mq *mixedQueue) {
	if spare := a.player.standbyVideo; spare != nil && time.Now().After(spare.deadline) {
		a.dropStandbyVideo()
	}
	if next := a.player.nextVideo; next != nil && !next.resuming && time.Now().After(next.deadline) {
		a.log.Warn("video switch timed out", "video", vs.track.ID)
		a.failVideoSwitch()
	}
	vp := vs.player
	if vp == nil {
		return
	}
	if vs.audio != nil && (vp.Ended() || vp.Err() != nil || vp.Buffering() || !vp.Playing() ||
		(vs.audio.player.Position()-vp.Position()).Abs() > 80*time.Millisecond) {
		a.unifyVideoAudio(vs)
	}
	if err := vp.Err(); err != nil && vs.failure == "" {
		if a.retryClassicVideo(vs, mq) {
			return
		}
		vs.failure = "play"
		a.log.Warn("video playback error", "video", vs.track.ID, "error", err)
	}
	if vs.pendingSeek > 0 && !vs.seekApplied && vp.Ready() {
		vs.seekApplied = true
		vp.Seek(vs.pendingSeek)
	}
	if vp.Ended() && !vs.endedHandled && vs.failure == "" {
		vs.endedHandled = true
		if mq != nil && mq.order.Repeat == playeripc.RepeatOne {
			vs.endedHandled = false
			vp.Seek(0)
			vp.Play()
		} else if mq != nil {
			if nextIdx := mq.order.AutoNext(mq.displayIndex); nextIdx >= 0 {
				a.startMixedDisplayIndex(mq, nextIdx, "", 0)
				return
			}
		}
	}
	a.pushVideoStatus(vs, mq)
}

func (a *App) pushVideoStatus(vs *videoSession, mq *mixedQueue) {
	st := listening.Status{
		ID:       vs.track.ID,
		Index:    vs.displayIndex,
		Volume:   a.player.volume,
		Failure:  vs.failure,
		Codec:    vs.resolved.Codec,
		Signal:   playeripc.Signal{Quality: vs.resolved.Quality},
		Local:    vs.resolved.Protocol == "local",
		Duration: vs.track.Duration,
	}
	if vs.resolved.Duration > 0 {
		st.Duration = vs.resolved.Duration
	}
	if mq != nil {
		st.Shuffle = mq.order.Shuffle
		st.Repeat = mq.order.Repeat
		st.Order = mq.orderSlice()
	}
	if vp := vs.player; vp != nil && vs.failure == "" {
		if d := vp.Duration(); d > 0 {
			st.Duration = d
		}
		st.Position = vp.Position()
		st.Loading = !vp.Ready() || vp.Buffering()
		st.Playing = vp.IsPlaying() && !vp.Ended()
	} else if vs.failure == "" {
		st.Loading = true
	}
	a.pushMixedStatus(mq, st)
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
	vs := a.player.video
	if mq == nil && vs == nil {
		return false
	}

	switch action {
	case "volume":
		a.player.volume = value
		if vs != nil && vs.player != nil {
			a.setVideoMix(vs)
			a.pushVideoStatus(vs, mq)
			return true
		}
		return false // let audio session handle volume when playing a song inside mixed queue

	case "pause":
		if vs != nil {
			vs.wantPlaying = false
			if vs.player != nil {
				vs.player.Pause()
				a.unifyVideoAudio(vs)
			}
			a.pushVideoStatus(vs, mq)
			return true
		}
		return false

	case "resume":
		if vs != nil {
			vs.wantPlaying = true
			vs.endedHandled = false
			if vs.player != nil {
				vs.player.Play()
			}
			a.pushVideoStatus(vs, mq)
			return true
		}
		return false

	case "seek":
		if vs != nil {
			a.unifyVideoAudio(vs)
			target := time.Duration(value * float64(time.Second))
			if target < 0 {
				target = 0
			}
			vs.endedHandled = false
			if vs.player != nil && vs.player.Ready() {
				vs.player.Seek(target)
			} else {
				vs.pendingSeek = target
				vs.seekApplied = false
			}
			a.pushVideoStatus(vs, mq)
			return true
		}
		return false

	case "next":
		if mq != nil {
			if nextIdx := mq.order.Step(mq.displayIndex, 1); nextIdx >= 0 {
				a.startMixedDisplayIndex(mq, nextIdx, "", 0)
			}
			return true
		}
		return false

	case "previous":
		if mq != nil {
			if vs != nil {
				a.unifyVideoAudio(vs)
			}
			if vs != nil && vs.player != nil && vs.player.Position() > 3*time.Second {
				vs.player.Seek(0)
				a.pushVideoStatus(vs, mq)
				return true
			}
			if prevIdx := mq.order.Step(mq.displayIndex, -1); prevIdx >= 0 {
				a.startMixedDisplayIndex(mq, prevIdx, "", 0)
			} else if vs != nil && vs.player != nil {
				vs.player.Seek(0)
				a.pushVideoStatus(vs, mq)
			}
			return true
		}
		return false

	case "playAt":
		if mq != nil {
			idx := int(value)
			if idx >= 0 && idx < len(mq.order.Order) {
				a.startMixedDisplayIndex(mq, idx, "", 0)
			}
			return true
		}
		return false

	case "shuffle":
		if mq != nil {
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
			if vs != nil {
				vs.displayIndex = mq.displayIndex
				a.pushVideoStatus(vs, mq)
			} else if a.view != nil && a.view.Player != nil {
				st := a.view.Player.State.Peek()
				st.Index = mq.displayIndex
				st.Shuffle = mq.order.Shuffle
				st.Order = mq.orderSlice()
				a.pushMixedStatus(mq, st)
			}
			return true
		}
		return false

	case "repeat":
		if mq != nil {
			mq.order.Repeat = int(value)
			if vs != nil {
				a.pushVideoStatus(vs, mq)
			} else if a.view != nil && a.view.Player != nil {
				st := a.view.Player.State.Peek()
				st.Repeat = mq.order.Repeat
				a.pushMixedStatus(mq, st)
			}
			return true
		}
		return false
	}
	return false
}

func (a *App) loadVideoChoices() {
	vs, lib := a.player.video, a.player.library
	p := a.view.Player
	if vs == nil || lib == nil || p.VideoChoicesLoading.Peek() {
		return
	}
	p.VideoChoicesLoading.Set(true)
	go func() {
		choices, err := lib.VideoChoices(vs.ctx, vs.track, vs.resolved)
		a.postNoSync(func() {
			if a.player.video != vs || a.quitting {
				return
			}
			p.VideoChoicesLoading.Set(false)
			if err != nil {
				a.log.Warn("video sources unavailable", "video", vs.track.ID, "error", err)
			}
			p.VideoQualities.Set(choices)
		})
	}()
}

func (a *App) switchVideoQuality(quality string) {
	vs := a.player.video
	mq := a.player.mixed
	if vs == nil || mq == nil || quality == "" {
		return
	}
	if pending := a.player.nextVideo; pending != nil && pending.requestedQuality == quality {
		return
	}
	if vs.resolved.Quality == quality {
		a.cancelVideoSwitch()
		return
	}
	if a.resumeStandbyVideo(vs, mq, quality) {
		return
	}
	// The original online source is still decoding as the audio clock.
	// Switching back needs no network request, seek, or audio handoff.
	if audio := vs.audio; audio != nil && vs.player != nil && audio.resolved.Quality == quality && audio.resolved.Protocol == vs.resolved.Protocol &&
		(audio.resolved.CanResume == nil || audio.resolved.CanResume()) &&
		vs.wantPlaying && audio.player != nil && audio.player.Playing() && audio.player.Ready() && !audio.player.Buffering() &&
		audio.player.Err() == nil && (audio.player.Position()-vs.player.Position()).Abs() <= 24*time.Millisecond {
		a.cancelVideoSwitch()
		vs.audio = nil
		a.player.video = audio
		a.view.Player.VideoSwitchFailed.Set(false)
		audio.displayIndex = vs.displayIndex
		a.publishVideo(audio, mq)
		// Preserve only the silent player we already own. Never start
		// another stream speculatively or keep a third decoder in reserve.
		if vs.resolved.CanResume != nil && vs.resolved.CanResume() && vs.player.Ready() && !vs.player.Buffering() && vs.player.Err() == nil && !vs.player.Ended() {
			vs.stopTicks()
			vs.player.Pause()
			vs.deadline = time.Now().Add(6 * time.Second)
			a.player.standbyVideo = vs
		} else {
			vs.close()
		}
		return
	}
	a.startVideoTrack(mq, vs.track, vs.displayIndex, quality, 0, vs.wantPlaying)
}

func (a *App) dropStandbyVideo() {
	a.player.standbyVideo.close()
	a.player.standbyVideo = nil
}

func (a *App) beginVideoSwitch(v *videoSession) {
	v.switchStart = time.Now()
	v.deadline = v.switchStart.Add(30 * time.Second)
	a.player.nextVideo = v
	p := a.view.Player
	p.VideoQuality.Set(v.requestedQuality)
	p.VideoSwitching.Set(true)
	p.VideoSwitchFailed.Set(false)
}

func (a *App) resumeStandbyVideo(old *videoSession, mq *mixedQueue, quality string) bool {
	v := a.player.standbyVideo
	if v == nil {
		return false
	}
	a.player.standbyVideo = nil
	if v.track.ID != old.track.ID || v.track.Storefront != old.track.Storefront || v.resolved.Quality != quality ||
		!old.wantPlaying || old.player == nil || !old.player.Playing() || old.player.Buffering() ||
		time.Now().After(v.deadline) || v.ctx.Err() != nil || !v.resolved.CanResume() {
		v.close()
		return false
	}
	a.cancelVideoSwitch()
	v.requestedQuality = quality
	v.resuming = true
	v.handoff = videoHandoff{}
	v.readyAt = time.Time{}
	v.seeks = 1
	a.beginVideoSwitch(v)
	v.opened = v.switchStart
	v.resolvedAt, v.loopbackAt = v.switchStart, v.switchStart
	v.deadline = v.switchStart.Add(1500 * time.Millisecond)
	v.player.Seek(v.handoff.prime(v.opened, old.player.Position(), 100*time.Millisecond))
	v.player.Play()
	a.view.Player.NextVideo.Set(v.player)
	a.startVideoTicker(v, mq)
	return true
}

func (a *App) cancelVideoSwitch() {
	if next := a.player.nextVideo; next != nil {
		a.player.nextVideo = nil
		if next.handoff.mix > 0 {
			a.setVideoMix(a.player.video)
		}
		a.view.Player.VideoQuality.Set(a.player.video.resolved.Quality)
		a.view.Player.NextVideo.Set(nil)
		a.view.Player.VideoSwitching.Set(false)
		next.close()
	}
}

func (a *App) failVideoSwitch() {
	a.cancelVideoSwitch()
	a.view.Player.VideoSwitchFailed.Set(true)
}

// Play on one clock again at a transport discontinuity, or if the old
// stream stalls. In particular, never keep streaming after going local.
func (a *App) unifyVideoAudio(vs *videoSession) {
	a.dropStandbyVideo()
	if n := a.player.nextVideo; n != nil {
		if n.player != nil {
			n.player.SetVolume(0)
		}
		n.handoff = videoHandoff{}
	}
	if vs.audio != nil {
		vs.audio.close()
		vs.audio = nil
	}
	if vs.player != nil {
		vs.player.SetVolume(a.player.volume)
	}
}

func (a *App) setVideoMix(vs *videoSession) {
	mix := 0.0
	if n := a.player.nextVideo; n != nil && n.player != nil {
		mix = n.handoff.mix
		n.player.SetVolume(a.player.volume * mix)
	}
	vs.sound().player.SetVolume(a.player.volume * (1 - mix))
}

// GStreamer queues further seeks behind an unfinished one. If the very
// first picture arrived but the seek stalls, reopen the same loopback once
// without resolving the stream again or extending the handoff deadline.
func (v *videoSession) stalledSource(now time.Time, advancing bool, position time.Duration) string {
	if v.retryURL == "" || v.readyAt.IsZero() {
		return ""
	}
	// A pending Range request can leave Playing true and Buffering false
	// with the clock frozen at the seek target. Ignore intentional holds.
	if !advancing || v.handoff.waiting {
		v.stalledSince = time.Time{}
	} else if v.stalledSince.IsZero() || position != v.lastPosition {
		v.stalledSince, v.lastPosition = now, position
	} else if now.Sub(v.stalledSince) >= 2*time.Second {
		url := v.retryURL
		v.retryURL = ""
		return url
	}
	return ""
}

func (a *App) pollVideoSwitch(next *videoSession, mq *mixedQueue) {
	old, vp := a.player.video, next.player
	if next.resuming && (vp.Err() != nil || vp.Ended() || time.Now().After(next.deadline)) {
		a.startVideoTrack(mq, old.track, old.displayIndex, next.requestedQuality, 0, old.wantPlaying)
		return
	}
	if err := vp.Err(); err != nil || vp.Ended() {
		a.log.Warn("video preroll failed", "video", next.track.ID, "error", err)
		if err != nil && a.retryClassicVideo(next, mq) {
			return
		}
		a.failVideoSwitch()
		return
	}
	now := time.Now()
	advancing := old.wantPlaying && old.player != nil && old.player.Playing() && !old.player.Buffering()
	position := vp.Position()
	if url := next.stalledSource(now, advancing, position); url != "" {
		a.log.Warn("restarting stalled video seek", "video", next.track.ID, "quality", next.resolved.Quality)
		vp.Close()
		replacement, err := video.OpenURL(url)
		if err != nil {
			a.log.Warn("video restart failed", "video", next.track.ID, "error", err)
			a.failVideoSwitch()
			return
		}
		next.player = replacement
		next.handoff = videoHandoff{}
		replacement.SetVolume(0)
		next.primeVideoSwitch(time.Now(), old.sound())
		a.view.Player.NextVideo.Set(replacement)
		return
	}
	if !vp.Ready() || vp.Buffering() || old.player == nil {
		if next.handoff.mix > 0 {
			next.handoff = videoHandoff{}
			a.setVideoMix(old)
		}
		return
	}
	h := &next.handoff
	if next.readyAt.IsZero() {
		next.readyAt = now
	}
	seek, hold, ready := h.align(now, old.sound().player.Position(), position, advancing)
	if !ready && h.mix > 0 {
		next.handoff = videoHandoff{}
		a.setVideoMix(old)
		return
	}
	switch {
	case seek >= 0:
		next.seeks++
		vp.Seek(seek)
		if !vp.Playing() {
			vp.Play()
		}
	case hold && vp.Playing():
		vp.Pause()
	case !hold && !ready && !vp.Playing():
		vp.Play()
	case ready:
		if next.resuming && !next.resolved.CanResume() {
			a.startVideoTrack(mq, old.track, old.displayIndex, next.requestedQuality, 0, old.wantPlaying)
			return
		}
		keepSound := advancing && old.resolved.Protocol != "local" && next.resolved.Protocol != "local"
		if advancing && !keepSound {
			if h.fade.IsZero() {
				h.fade = now
			}
			h.mix = min(1, float64(now.Sub(h.fade))/float64(70*time.Millisecond))
			a.setVideoMix(old)
			if h.mix < 1 {
				return
			}
		}
		a.commitVideoSwitch(mq, keepSound)
	}
}

func (a *App) commitVideoSwitch(mq *mixedQueue, keepSound bool) {
	old, next := a.player.video, a.player.nextVideo
	next.stopTicks()
	next.retryURL = ""
	if !next.switchStart.IsZero() {
		now := time.Now()
		a.log.Debug("video handoff", "video", next.track.ID, "protocol", next.resolved.Protocol, "quality", next.resolved.Quality, "resume", next.resuming,
			"resolve_ms", next.resolvedAt.Sub(next.switchStart).Milliseconds(), "loopback_ms", next.loopbackAt.Sub(next.resolvedAt).Milliseconds(),
			"open_ms", next.opened.Sub(next.switchStart).Milliseconds(), "ready_ms", next.readyAt.Sub(next.switchStart).Milliseconds(),
			"align_ms", now.Sub(next.readyAt).Milliseconds(), "seeks", next.seeks, "total_ms", now.Sub(next.switchStart).Milliseconds())
	}
	next.displayIndex, next.wantPlaying = old.displayIndex, old.wantPlaying
	if !next.wantPlaying {
		next.player.Pause()
		next.player.Seek(old.player.Position())
	}
	a.player.video, a.player.nextVideo = next, nil
	if keepSound {
		// MyGo keeps unmuted native audio playing after the last Video
		// detaches. Don't restart its device queue or reset its volume.
		next.audio = old.sound()
		if sample := next.handoff.hlsStartup; sample > 0 {
			next.audio.hlsStartup = sample
		}
		next.audio.stopTicks()
		old.audio = nil
	}
	a.publishVideo(next, mq)
	a.view.Player.NextVideo.Set(nil)
	a.view.Player.VideoSwitching.Set(false)
	if old != next.audio {
		old.close()
	}
}

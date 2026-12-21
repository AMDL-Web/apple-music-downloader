//go:build !js

package app

import (
	"context"
	"errors"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/SyngUp/amcore-hiro-go/subtitles"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/video"

	"amdl/apps/desktop/internal/listening"
	"amdl/apps/desktop/internal/playerstate"
	"amdl/internal/mvstream"
	"amdl/internal/playerrpc"
)

type videoHost struct {
	video        *videoSession
	nextVideo    *videoSession
	standbyVideo *videoSession
	videoWindow  *mygo.Window
}

func (a *App) hasActiveVideoSession() bool {
	return a.player.video != nil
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
	requestedStreamID            string
	requestedAudioGroup          string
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
	audio          *videoSession
	liveCCCues     []subtitles.Cue
	localSubtitles []subtitles.Track
	mediaOrigin    *time.Duration
	webVTTRaw      map[string][]string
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
		a.view.Player.VideoStreamID.Set("")
		a.view.Player.VideoStreams.Set(nil)
		a.view.Player.VideoAudioGroup.Set("")
		a.view.Player.VideoAudioTracks.Set(nil)
		a.view.Player.VideoSubtitles.Set(nil)
		a.view.Player.VideoSubtitleID.Set("")
		a.view.Player.VideoSubtitleCues.Set(nil)
		a.view.Player.VideoChoicesLoading.Set(false)
		a.view.Player.VideoSwitchFailed.Set(false)
	}
}

func splitVideoTarget(target string) (quality, streamID string) {
	t := strings.TrimSpace(target)
	if t == "local" {
		return "local", "local"
	}
	if strings.HasPrefix(t, "hls:") || strings.HasPrefix(t, "classic:") {
		return "", t
	}
	return t, ""
}

func (a *App) startVideoTrack(mq *mixedQueue, track listening.Track, displayIndex int, quality string, resumePos time.Duration, autoplay bool) {
	switching := quality != "" && a.player.video != nil && a.player.video.track.ID == track.ID
	var audioGroup string
	if switching && a.player.video != nil {
		audioGroup = a.player.video.resolved.AudioGroup
	}
	a.startVideoSourceWithAudio(mq, track, displayIndex, quality, audioGroup, resumePos, autoplay, true, switching)
}

func (a *App) startVideoSource(mq *mixedQueue, track listening.Track, displayIndex int, quality string, resumePos time.Duration, autoplay, enhanced, switching bool) {
	a.startVideoSourceWithAudio(mq, track, displayIndex, quality, "", resumePos, autoplay, enhanced, switching)
}

func (a *App) startVideoSourceWithAudio(mq *mixedQueue, track listening.Track, displayIndex int, quality, audioGroup string, resumePos time.Duration, autoplay, enhanced, switching bool) {
	lib := a.player.library
	if lib == nil || a.view == nil || a.view.Player == nil {
		return
	}
	reqQuality, reqStreamID := splitVideoTarget(quality)
	if switching {
		a.cancelVideoSwitch()
		a.dropStandbyVideo()
	} else {
		a.stopVideoSessionOnly()
	}

	ctx, cancel := context.WithCancel(context.Background())
	a.player.sequence++
	vs := &videoSession{
		id:                  a.player.sequence,
		track:               track,
		displayIndex:        displayIndex,
		ctx:                 ctx,
		cancel:              cancel,
		wantPlaying:         autoplay,
		pendingSeek:         resumePos,
		requestedQuality:    reqQuality,
		requestedStreamID:   reqStreamID,
		requestedAudioGroup: strings.TrimSpace(audioGroup),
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
			Volume:   a.playerVolume(),
			Shuffle:  mq.order.Shuffle,
			Repeat:   mq.order.Repeat,
		})
	}

	var startup *mvstream.Startup
	var switchStartAt time.Duration
	if switching && a.player.video != nil {
		startup = a.player.video.resolved.Startup
		if cur := a.player.video.sound(); cur != nil && cur.player != nil {
			live := cur.player.Position()
			if live > 2*time.Second {
				if a.player.video.wantPlaying && cur.player.Playing() && !cur.player.Buffering() {
					switchStartAt = live + 550*time.Millisecond
				} else {
					switchStartAt = live
				}
			}
		}
	}
	if startup == nil {
		startup = &mvstream.Startup{}
	}
	go func() {
		resolved, err := lib.ResolveVideo(ctx, mvstream.Request{
			Storefront: track.Storefront,
			VideoID:    track.ID,
			Quality:    reqQuality,
			StreamID:   reqStreamID,
			AudioGroup: vs.requestedAudioGroup,
			Enhanced:   enhanced,
		})
		resolvedAt := time.Now()
		if resolved.Protocol == "hls" || resolved.Protocol == "classic" {
			resolved.Startup = startup
		}
		if err == nil && resolved.Protocol == "hls" {
			if switchStartAt > 0 {
				resolved.StartAt = switchStartAt
			}
			resolved.OnCaptions = func(cues []subtitles.Cue) {
				a.postNoSync(func() {
					if a.quitting || (a.player.video != vs && a.player.nextVideo != vs) {
						return
					}
					vs.liveCCCues = cues
					if a.player.video == vs && a.view != nil && a.view.Player != nil {
						activeID := a.view.Player.VideoSubtitleID.Peek()
						if strings.HasPrefix(activeID, "cc:") {
							a.view.Player.VideoSubtitleCues.Set(cues)
						}
					}
				})
			}
			resolved.OnMediaOrigin = func(origin time.Duration) {
				a.postNoSync(func() {
					if a.quitting || (a.player.video != vs && a.player.nextVideo != vs) {
						return
					}
					o := origin
					vs.mediaOrigin = &o
					if a.player.video == vs && a.view != nil && a.view.Player != nil {
						activeID := a.view.Player.VideoSubtitleID.Peek()
						if uri, ok := strings.CutPrefix(activeID, "vtt:"); ok && uri != "" {
							if raw, hit := vs.webVTTRaw[uri]; hit {
								cues := subtitles.MergeWebVTTSegmentsWithOptions(raw, subtitles.WebVTTOptions{MediaOrigin: vs.mediaOrigin})
								a.view.Player.VideoSubtitleCues.Set(cues)
							}
						}
					}
				})
			}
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
	if vs.resolved.Protocol != "hls" || vs.requestedQuality == "2160p" || vs.requestedStreamID != "" {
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

func mergeVideoStreams(existing, incoming []mvstream.StreamOption) []mvstream.StreamOption {
	if len(incoming) == 0 {
		return existing
	}
	if len(existing) <= len(incoming) {
		// Preserve any already-discovered local/classic entries not in incoming.
		seen := make(map[string]bool, len(incoming))
		for _, s := range incoming {
			seen[s.ID] = true
		}
		out := make([]mvstream.StreamOption, 0, len(existing)+len(incoming))
		for _, s := range existing {
			if s.Protocol == "local" && !seen[s.ID] {
				out = append(out, s)
				seen[s.ID] = true
			}
		}
		out = append(out, incoming...)
		for _, s := range existing {
			if s.Protocol != "local" && !seen[s.ID] {
				out = append(out, s)
				seen[s.ID] = true
			}
		}
		return out
	}
	return existing
}

func (a *App) publishVideo(vs *videoSession, mq *mixedQueue) {
	p := a.view.Player
	if vs.audio == nil {
		vs.player.SetVolume(a.playerVolume())
	}
	if !vs.wantPlaying {
		vs.player.Pause()
	} else if !vs.player.Playing() {
		vs.player.Play()
	}
	p.Video.Set(vs.player)
	p.VideoQuality.Set(vs.resolved.Quality)
	p.VideoStreamID.Set(vs.resolved.StreamID)
	p.VideoAudioGroup.Set(vs.resolved.AudioGroup)
	if len(vs.resolved.Available) > 0 {
		p.VideoQualities.Set(vs.resolved.Available)
	}
	if len(vs.resolved.Streams) > 0 {
		p.VideoStreams.Set(mergeVideoStreams(p.VideoStreams.Peek(), vs.resolved.Streams))
	}
	if len(vs.resolved.AudioTracks) > 0 {
		p.VideoAudioTracks.Set(vs.resolved.AudioTracks)
	}
	if vs.resolved.Protocol == "local" && vs.resolved.LocalPath != "" {
		a.loadLocalVideoSubtitles(vs)
	} else {
		p.VideoSubtitles.Set(vs.resolved.Subtitles)
		activeSub := p.VideoSubtitleID.Peek()
		if activeSub != "" {
			// Preserve active CC/subtitle selection across quality switches on the same MV.
			matched := false
			for _, sub := range vs.resolved.Subtitles {
				if sub.ID == activeSub {
					matched = true
					break
				}
			}
			if !matched && len(vs.resolved.Subtitles) > 0 && strings.HasPrefix(activeSub, "cc:") {
				for _, sub := range vs.resolved.Subtitles {
					if strings.HasPrefix(sub.ID, "cc:") {
						activeSub = sub.ID
						matched = true
						break
					}
				}
			}
			if matched {
				a.selectVideoSubtitle(activeSub)
			} else {
				p.VideoSubtitleID.Set("")
				p.VideoSubtitleCues.Set(nil)
			}
		}
	}
	p.VideoChoicesLoading.Set(false)
	a.startVideoTicker(vs, mq)
	a.pushVideoStatus(vs, mq)
}

func (a *App) startVideoTicker(vs *videoSession, mq *mixedQueue) {
	stop := make(chan struct{})
	vs.tickStop = stop
	switching := a.player.nextVideo == vs
	interval := 50 * time.Millisecond
	if switching {
		interval = videoSwitchTick
	}
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		var subTick uint8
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
						subsActive := a.view != nil && a.view.Player != nil && a.view.Player.VideoSubtitleID.Peek() != ""
						if !subsActive {
							subTick++
							if subTick%3 != 0 {
								return
							}
						}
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
		if mq != nil && mq.order.Repeat == 1 {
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
		Volume:   a.playerVolume(),
		Failure:  vs.failure,
		Codec:    vs.resolved.Codec,
		Signal:   playerstate.Signal{Quality: vs.resolved.Quality},
		Local:    vs.resolved.Protocol == "local",
		Duration: vs.track.Duration,
	}
	if vs.resolved.Duration > 0 {
		st.Duration = vs.resolved.Duration
	}
	if mq != nil {
		st.Shuffle = mq.order.Shuffle
		st.Repeat = mq.order.Repeat
	}
	if vp := vs.player; vp != nil && vs.failure == "" {
		if d := vp.Duration(); d > 0 {
			st.Duration = d
		}
		st.Position = vp.Position()
		if vs.pendingSeek > 0 && !vs.seekApplied && st.Position == 0 {
			st.Position = vs.pendingSeek
		}
		st.Loading = !vp.Ready() || vp.Buffering()
		st.Playing = vp.IsPlaying() && !vp.Ended()
	} else if vs.failure == "" {
		st.Loading = true
		st.Position = vs.pendingSeek
	}
	a.pushMixedStatus(mq, st)
}

func (a *App) syncVideoMixedOrder(mq *mixedQueue) bool {
	vs := a.player.video
	if vs == nil {
		return false
	}
	vs.displayIndex = mq.displayIndex
	a.pushVideoStatus(vs, mq)
	return true
}

func (a *App) handleVideoCommand(mq *mixedQueue, action string, value float64) bool {
	vs := a.player.video
	if vs == nil {
		return false
	}

	switch action {
	case "volume":
		a.setPlayerVolume(value)
		a.scheduleBrowserPlayerPrefsSave()
		a.scheduleVolumeStateSave()
		if vs.player != nil {
			a.setVideoMix(vs)
		}
		a.pushVideoStatus(vs, mq)
		return true

	case "pause":
		vs.wantPlaying = false
		if vs.player != nil {
			vs.player.Pause()
			a.unifyVideoAudio(vs)
		}
		a.pushVideoStatus(vs, mq)
		return true

	case "resume":
		vs.wantPlaying = true
		vs.endedHandled = false
		if vs.player != nil {
			vs.player.Play()
		}
		a.pushVideoStatus(vs, mq)
		return true

	case "seek":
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
		a.syncPlayerSeekSnapshot(target.Seconds())
		return true

	case "previous":
		a.unifyVideoAudio(vs)
		if vs.player != nil && vs.player.Position() > 3*time.Second {
			vs.player.Seek(0)
			a.pushVideoStatus(vs, mq)
			return true
		}
		if mq != nil {
			if prevIdx := mq.order.Step(mq.displayIndex, -1); prevIdx >= 0 {
				a.startMixedDisplayIndex(mq, prevIdx, "", 0)
			} else if vs.player != nil {
				vs.player.Seek(0)
				a.pushVideoStatus(vs, mq)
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
		choices, streams, audioTracks, err := lib.VideoStreamChoices(vs.ctx, vs.track, vs.resolved)
		a.postNoSync(func() {
			if a.player.video != vs || a.quitting {
				return
			}
			p.VideoChoicesLoading.Set(false)
			if err != nil {
				a.log.Warn("video sources unavailable", "video", vs.track.ID, "error", err)
			}
			if len(choices) > 0 {
				p.VideoQualities.Set(choices)
			}
			if len(streams) > 0 {
				p.VideoStreams.Set(streams)
			}
			if len(audioTracks) > 0 {
				p.VideoAudioTracks.Set(audioTracks)
			}
		})
	}()
}

func (a *App) switchVideoAudio(audioGroup string) {
	vs := a.player.video
	mq := a.player.mixed
	ag := strings.TrimSpace(audioGroup)
	if vs == nil || mq == nil || ag == "" || vs.resolved.Protocol != "hls" {
		return
	}
	if strings.EqualFold(vs.resolved.AudioGroup, ag) {
		a.cancelVideoSwitch()
		return
	}
	target := vs.resolved.StreamID
	if target == "" {
		target = vs.resolved.Quality
	}
	a.startVideoSourceWithAudio(mq, vs.track, vs.displayIndex, target, ag, 0, vs.wantPlaying, true, true)
}

func (a *App) switchVideoQuality(quality string) {
	vs := a.player.video
	mq := a.player.mixed
	if vs == nil || mq == nil || quality == "" {
		return
	}
	reqQuality, reqStreamID := splitVideoTarget(quality)
	if pending := a.player.nextVideo; pending != nil {
		if reqStreamID != "" && pending.requestedStreamID == reqStreamID {
			return
		}
		if reqStreamID == "" && pending.requestedStreamID == "" && pending.requestedQuality == reqQuality {
			return
		}
	}
	if (reqStreamID != "" && vs.resolved.StreamID == reqStreamID) || (reqStreamID == "" && vs.resolved.Quality == reqQuality) {
		a.cancelVideoSwitch()
		return
	}
	if a.resumeStandbyVideo(vs, mq, quality) {
		return
	}
	// The original online source is still decoding as the audio clock.
	// Switching back needs no network request, seek, or audio handoff.
	sameAudio := func(audio *videoSession) bool {
		if reqStreamID != "" {
			return audio.resolved.StreamID == reqStreamID
		}
		return audio.resolved.Quality == reqQuality && audio.resolved.Protocol == vs.resolved.Protocol
	}
	if audio := vs.audio; audio != nil && vs.player != nil && sameAudio(audio) &&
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
	if v.requestedQuality != "" {
		p.VideoQuality.Set(v.requestedQuality)
	}
	if v.requestedStreamID != "" {
		p.VideoStreamID.Set(v.requestedStreamID)
	}
	if v.requestedAudioGroup != "" {
		p.VideoAudioGroup.Set(v.requestedAudioGroup)
	}
	p.VideoSwitching.Set(true)
	p.VideoSwitchFailed.Set(false)
}

func (a *App) resumeStandbyVideo(old *videoSession, mq *mixedQueue, quality string) bool {
	v := a.player.standbyVideo
	if v == nil {
		return false
	}
	a.player.standbyVideo = nil
	reqQuality, reqStreamID := splitVideoTarget(quality)
	matched := (reqStreamID != "" && v.resolved.StreamID == reqStreamID) || (reqStreamID == "" && v.resolved.Quality == reqQuality)
	if v.track.ID != old.track.ID || v.track.Storefront != old.track.Storefront || !matched ||
		!old.wantPlaying || old.player == nil || !old.player.Playing() || old.player.Buffering() ||
		time.Now().After(v.deadline) || v.ctx.Err() != nil || !v.resolved.CanResume() {
		v.close()
		return false
	}
	a.cancelVideoSwitch()
	v.requestedQuality = reqQuality
	v.requestedStreamID = reqStreamID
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
		a.view.Player.VideoStreamID.Set(a.player.video.resolved.StreamID)
		a.view.Player.VideoAudioGroup.Set(a.player.video.resolved.AudioGroup)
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
		vs.player.SetVolume(a.playerVolume())
	}
}

func (a *App) setVideoMix(vs *videoSession) {
	mix := 0.0
	vol := a.playerVolume()
	if n := a.player.nextVideo; n != nil && n.player != nil {
		mix = n.handoff.mix
		n.player.SetVolume(vol * mix)
	}
	vs.sound().player.SetVolume(vol * (1 - mix))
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
		// On macOS/Windows, pre-Ready seeks can be dropped. If #EXT-X-START
		// already landed the decoder near the live clock, let align() accept or
		// briefly hold without issuing a redundant seek; otherwise prime now.
		if runtime.GOOS != "linux" && h.started.IsZero() && next.resolved.Protocol != "local" && advancing {
			live := old.sound().player.Position()
			if next.resolved.StartAt > 0 && position >= live-150*time.Millisecond && position <= live+1500*time.Millisecond {
				h.hls = next.resolved.Protocol == "hls"
				h.started = now
				h.target = max(0, position-40*time.Millisecond)
				h.lead = max(300*time.Millisecond, position-live)
				if !vp.Playing() {
					vp.Play()
				}
			} else {
				next.primeVideoSwitch(now, old.sound())
				if !vp.Playing() {
					vp.Play()
				}
				return
			}
		}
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
		// When changing audio tracks on HLS, always crossfade to the new audio
		// rather than keeping the old audio player pinned.
		audioChanged := next.requestedAudioGroup != "" && !strings.EqualFold(old.resolved.AudioGroup, next.resolved.AudioGroup)
		keepSound := advancing && !audioChanged && old.resolved.Protocol != "local" && next.resolved.Protocol != "local"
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
		a.log.Info("video handoff", "video", next.track.ID, "protocol", next.resolved.Protocol, "quality", next.resolved.Quality, "stream_id", next.resolved.StreamID, "resume", next.resuming,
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

func (a *App) loadLocalVideoSubtitles(vs *videoSession) {
	path := vs.resolved.LocalPath
	if path == "" {
		return
	}
	go func() {
		f, err := os.Open(path)
		if err != nil {
			return
		}
		tracks, err := subtitles.ExtractFromMP4(f)
		_ = f.Close()
		if err != nil || len(tracks) == 0 {
			return
		}
		opts := make([]playerrpc.VideoSubtitleOption, 0, len(tracks))
		for i, tr := range tracks {
			name := strings.TrimSpace(tr.Name)
			if name == "" {
				name = strings.ToUpper(strings.TrimSpace(tr.Language))
			}
			if name == "" {
				name = "Closed Captions"
			}
			if tr.Kind == subtitles.KindCLCP || tr.Kind == subtitles.KindCC {
				if !strings.Contains(strings.ToUpper(name), "CC") {
					name += " (CC)"
				}
			}
			opts = append(opts, playerrpc.VideoSubtitleOption{
				ID:       "local:" + strconv.Itoa(i),
				Language: tr.Language,
				Name:     name,
				Kind:     tr.Kind,
				Forced:   tr.Forced,
			})
		}
		a.postNoSync(func() {
			if a.quitting || a.player.video != vs || a.view == nil || a.view.Player == nil {
				return
			}
			vs.localSubtitles = tracks
			a.view.Player.VideoSubtitles.Set(opts)
			if activeID := a.view.Player.VideoSubtitleID.Peek(); activeID != "" {
				// Keep captions enabled across source switches (e.g. online -> local).
				a.selectVideoSubtitle(opts[0].ID)
			}
		})
	}()
}

func (a *App) selectVideoSubtitle(id string) {
	if a.view == nil || a.view.Player == nil {
		return
	}
	p := a.view.Player
	vs := a.player.video
	id = strings.TrimSpace(id)
	p.VideoSubtitleID.Set(id)
	if id == "" || vs == nil {
		p.VideoSubtitleCues.Set(nil)
		return
	}
	if idxStr, ok := strings.CutPrefix(id, "local:"); ok {
		if idx, err := strconv.Atoi(idxStr); err == nil && idx >= 0 && idx < len(vs.localSubtitles) {
			p.VideoSubtitleCues.Set(vs.localSubtitles[idx].Cues)
			return
		}
		p.VideoSubtitleCues.Set(nil)
		return
	}
	if strings.HasPrefix(id, "cc:") {
		p.VideoSubtitleCues.Set(vs.liveCCCues)
		return
	}
	if uri, ok := strings.CutPrefix(id, "vtt:"); ok && uri != "" {
		if raw, hit := vs.webVTTRaw[uri]; hit {
			p.VideoSubtitleCues.Set(subtitles.MergeWebVTTSegmentsWithOptions(raw, subtitles.WebVTTOptions{MediaOrigin: vs.mediaOrigin}))
			return
		}
		ctx := vs.ctx
		hc := vs.resolved.HTTPClient
		go func() {
			raw, err := listening.FetchWebVTTSegments(ctx, hc, uri)
			if err != nil {
				return
			}
			a.postNoSync(func() {
				if a.quitting || a.player.video != vs || a.view == nil || a.view.Player == nil {
					return
				}
				if vs.webVTTRaw == nil {
					vs.webVTTRaw = make(map[string][]string)
				}
				vs.webVTTRaw[uri] = raw
				if a.view.Player.VideoSubtitleID.Peek() == id {
					cues := subtitles.MergeWebVTTSegmentsWithOptions(raw, subtitles.WebVTTOptions{MediaOrigin: vs.mediaOrigin})
					a.view.Player.VideoSubtitleCues.Set(cues)
				}
			})
		}()
	}
}

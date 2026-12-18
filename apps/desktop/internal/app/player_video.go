//go:build !js

package app

import (
	"context"
	"errors"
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
	id               uint64
	track            listening.Track
	displayIndex     int
	ctx              context.Context
	cancel           context.CancelFunc
	stopLoopback     func()
	player           *ui.VideoPlayer
	tickStop         chan struct{}
	wantPlaying      bool
	pendingSeek      time.Duration
	seekApplied      bool
	endedHandled     bool
	resolved         listening.ResolvedVideo
	requestedQuality string
	failure          string
}

func (v *videoSession) close() {
	if v == nil {
		return
	}
	if v.tickStop != nil {
		close(v.tickStop)
		v.tickStop = nil
	}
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
	if a.player.video != nil {
		a.log.Debug("player stop video", "queue", a.player.sequence)
		a.player.video.close()
		a.player.video = nil
	}
	if a.view != nil && a.view.Player != nil {
		a.view.Player.Video.Set(nil)
		a.view.Player.VideoQuality.Set("")
		a.view.Player.VideoQualities.Set(nil)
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
	a.startVideoSource(mq, track, displayIndex, quality, resumePos, autoplay, true)
}

func (a *App) startVideoSource(mq *mixedQueue, track listening.Track, displayIndex int, quality string, resumePos time.Duration, autoplay, enhanced bool) {
	sameTrack := a.player.video != nil && a.player.video.track.ID == track.ID && quality != ""
	if sameTrack {
		a.player.video.close()
		a.player.video = nil
		if a.view != nil && a.view.Player != nil {
			a.view.Player.Video.Set(nil)
			a.view.Player.VideoQuality.Set(quality)
		}
	} else {
		a.stopVideoSessionOnly()
	}
	lib := a.player.library
	if lib == nil || a.view == nil || a.view.Player == nil {
		return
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

	go func() {
		resolved, err := lib.ResolveVideo(ctx, mvstream.Request{Storefront: track.Storefront, VideoID: track.ID, Quality: quality, Enhanced: enhanced})
		if err != nil {
			if errors.Is(err, context.Canceled) {
				return
			}
			cat := "play"
			var ve *listening.VideoError
			if errors.As(err, &ve) && ve.Category != "" {
				cat = ve.Category
			}
			a.postNoSync(func() {
				if a.player.video != vs || a.quitting {
					return
				}
				vs.failure = cat
				a.log.Warn("video resolve failed", "video", track.ID, "category", cat, "error", err)
				a.pushVideoStatus(vs, mq)
			})
			return
		}

		var (
			openPath     string
			openURL      string
			stopLoopback func()
		)
		switch resolved.Protocol {
		case "local":
			openPath = resolved.LocalPath
		case "preview":
			openURL = resolved.MediaURL
		case "classic", "hls":
			start := listening.StartClassicVideoLoopback
			if resolved.Protocol == "hls" {
				start = listening.StartHLSVideoLoopback
			}
			u, stop, lerr := start(ctx, resolved)
			if lerr != nil {
				if errors.Is(lerr, context.Canceled) {
					return
				}
				a.postNoSync(func() {
					if a.player.video != vs || a.quitting {
						return
					}
					vs.resolved = resolved
					if a.retryClassicVideo(vs, mq) {
						return
					}
					vs.failure = "play"
					a.log.Warn("video loopback failed", "video", track.ID, "protocol", resolved.Protocol)
					a.pushVideoStatus(vs, mq)
				})
				return
			}
			openURL = u
			stopLoopback = stop
		default:
			a.postNoSync(func() {
				if a.player.video != vs || a.quitting {
					return
				}
				vs.failure = "play"
				a.pushVideoStatus(vs, mq)
			})
			return
		}

		a.postNoSync(func() {
			if a.player.video != vs || a.quitting {
				if stopLoopback != nil {
					stopLoopback()
				}
				return
			}
			vs.resolved = resolved
			vs.stopLoopback = stopLoopback

			var (
				vp   *ui.VideoPlayer
				oerr error
			)
			if openPath != "" {
				vp, oerr = video.Open(openPath)
			} else {
				vp, oerr = video.OpenURL(openURL)
			}
			if oerr != nil {
				if stopLoopback != nil {
					stopLoopback()
					vs.stopLoopback = nil
				}
				if a.retryClassicVideo(vs, mq) {
					return
				}
				vs.failure = "play"
				a.log.Warn("video open failed", "video", track.ID, "protocol", resolved.Protocol, "error", oerr)
				a.pushVideoStatus(vs, mq)
				return
			}
			vp.SetVolume(a.player.volume)
			vp.SetMuted(a.player.volume <= 0)
			if !vs.wantPlaying {
				vp.Pause()
			}
			vs.player = vp
			a.view.Player.Video.Set(vp)
			a.view.Player.VideoQuality.Set(resolved.Quality)
			a.view.Player.VideoQualities.Set(resolved.Available)
			a.startVideoTicker(vs, mq)
			a.pushVideoStatus(vs, mq)
		})
	}()
}

// Some system decoders accept the HLS URL but fail asynchronously on
// HEVC, HDR or multichannel audio. Restart once without HLS, preserving
// the latest play/pause intent and seek position.
func (a *App) retryClassicVideo(vs *videoSession, mq *mixedQueue) bool {
	if vs.resolved.Protocol != "hls" || vs.requestedQuality == "2160p" {
		return false
	}
	pos := vs.pendingSeek
	if vs.player != nil && (pos == 0 || vs.seekApplied) {
		pos = vs.player.Position()
	}
	a.startVideoSource(mq, vs.track, vs.displayIndex, vs.requestedQuality, pos, vs.wantPlaying, false)
	return true
}

func (a *App) startVideoTicker(vs *videoSession, mq *mixedQueue) {
	stop := make(chan struct{})
	vs.tickStop = stop
	go func() {
		ticker := time.NewTicker(150 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				a.postNoSync(func() {
					if a.player.video != vs || a.quitting {
						return
					}
					a.pollVideoSession(vs, mq)
				})
			}
		}
	}()
}

func (a *App) pollVideoSession(vs *videoSession, mq *mixedQueue) {
	vp := vs.player
	if vp == nil {
		return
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
			vs.player.SetVolume(value)
			vs.player.SetMuted(value <= 0)
			a.pushVideoStatus(vs, mq)
			return true
		}
		return false // let audio session handle volume when playing a song inside mixed queue

	case "pause":
		if vs != nil {
			vs.wantPlaying = false
			if vs.player != nil {
				vs.player.Pause()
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

func (a *App) switchVideoQuality(quality string) {
	vs := a.player.video
	mq := a.player.mixed
	if vs == nil || mq == nil || quality == "" {
		return
	}
	pos := vs.pendingSeek
	if vs.player != nil && (vs.pendingSeek == 0 || vs.seekApplied) {
		pos = vs.player.Position()
	}
	a.startVideoTrack(mq, vs.track, vs.displayIndex, quality, pos, vs.wantPlaying)
}

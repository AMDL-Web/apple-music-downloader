//go:build !js

package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"

	"amdl/apps/desktop/internal/listening"
	"amdl/apps/desktop/internal/playerinstall"
	"amdl/apps/desktop/internal/playeripc"
	appui "amdl/apps/desktop/internal/ui"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
)

type playerHost struct {
	sequence      uint64
	library       *listening.Library
	detachRemote  func()
	session       *session
	video         *videoSession
	nextVideo     *videoSession
	standbyVideo  *videoSession
	videoWindow   *mygo.Window
	mixed         *mixedQueue
	lastDone      <-chan struct{} // stop is asynchronous, including before an uninstall
	installCancel context.CancelFunc
	inspectCancel context.CancelFunc
	off           func()
	volume        float64
}

type session struct {
	cancel        context.CancelFunc
	done          chan struct{}
	commands      chan listening.Command
	volume        chan float64
	preferences   chan playeripc.AudioPreferences
	lastVolumeLog time.Time
	switchID      uint64
	clearResolver atomic.Bool
}

func (a *App) initPlayer() {
	if a.demo != nil || a.dirs.Data == "" || a.dirs.Cache == "" {
		return
	}
	a.player.volume = listening.DefaultVolume
	p := appui.NewPlayback(playerinstall.Installed(a.dirs.Data))
	p.Outdated.Set(!p.Installed.Peek() && playerinstall.Present(a.dirs.Data))
	p.Manage = a.managePlayer
	p.Configure = a.configurePlayer
	p.Inspect = a.inspectPlayer
	p.Play = a.play
	p.Send = a.sendPlayer
	p.SwitchStream = a.switchPlayerStream
	p.SwitchVideoQuality = a.switchVideoQuality
	p.LoadVideoChoices = a.loadVideoChoices
	p.ToggleVideoWindow = a.toggleVideoWindow
	a.view.Player = p
}

// Run once after the window is ready, independently of library connections.
// Reconnecting during playback must never trigger a replacement or a restart.
func (a *App) updatePlayer() {
	p := a.view.Player
	if p != nil && p.Outdated.Peek() && a.opts.Shots == "" && playerinstall.CanUpdate() && a.player.session == nil {
		a.managePlayer(false)
	}
}

func (a *App) attachRemotePlayer(c *client.Client, showSourceChoice bool) {
	if a.view == nil || a.view.Player == nil || a.demo != nil || c == nil {
		return
	}
	if a.player.detachRemote != nil {
		a.player.detachRemote()
		a.player.detachRemote = nil
	}
	lib := &listening.Library{Log: a.log}
	a.player.detachRemote = lib.AttachRemote(c)
	a.player.library = lib
	a.view.Player.RemoteSource.Set(showSourceChoice)
	a.view.Player.Available.Set(true)
}

func (a *App) disconnectPlayer() {
	if a.view == nil || a.view.Player == nil {
		return
	}
	if a.quitting && a.player.installCancel != nil {
		a.player.installCancel()
	}
	a.view.Player.Available.Set(false)
	a.view.Player.RemoteSource.Set(false)
	a.stopPlayback()
	if lib := a.player.library; a.quitting && lib != nil && a.settings.ListeningHistory {
		ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
		lib.FinishHistory(ctx, a.player.lastDone)
		cancel()
	}
	if a.player.detachRemote != nil {
		a.player.detachRemote()
		a.player.detachRemote = nil
	}
	a.player.library = nil
}

func (a *App) stopPlayback() {
	a.endInspection()
	a.stopAudioSessionOnly()
	a.stopVideoSessionOnly()
	a.player.mixed = nil
	if a.player.off != nil {
		a.player.off()
		a.player.off = nil
		mygo.NowPlaying.Clear()
	}
	a.view.Player.Clear()
}

func (a *App) managePlayer(remove bool) {
	p := a.view.Player
	update := p.Outdated.Peek() && !remove
	if p.Busy.Peek() || !remove && !update && !p.Available.Peek() {
		return
	}
	wait := a.player.lastDone
	a.stopPlayback()
	p.Details.Set(nil)
	p.Busy.Set(true)
	p.InstallError.Set(false)
	ctx, cancel := context.WithCancel(context.Background())
	a.player.installCancel = cancel
	lib := a.player.library
	data, cache := a.dirs.Data, filepath.Join(a.dirs.Cache, "player")
	go func() {
		defer cancel()
		var err error
		if wait != nil {
			<-wait // Windows cannot replace or remove a running executable.
		}
		if remove {
			if err = playerinstall.Remove(data); err == nil {
				if lib != nil {
					lib.ReleasePlayer()
				}
				err = os.RemoveAll(cache)
			}
		} else if update {
			err = playerinstall.Update(ctx, data)
		} else {
			err = playerinstall.Install(ctx, data)
		}
		installed := playerinstall.Installed(data)
		outdated := !installed && playerinstall.Present(data)
		a.postNoSync(func() {
			if a.quitting {
				return
			}
			a.player.installCancel = nil
			p.Installed.Set(installed)
			p.Outdated.Set(outdated)
			p.Busy.Set(false)
			p.InstallError.Set(err != nil)
			if err != nil {
				a.log.Warn("change player installation", "remove", remove, "reason", playerError(err))
			} else {
				a.log.Debug("player installation", "installed", installed)
			}
		})
	}()
}

func (a *App) sendPlayer(action string, value float64) {
	if action == "stop" {
		a.stopPlayback()
		return
	}
	if a.handleMixedCommand(action, value) {
		return
	}
	if action == "volume" {
		a.player.volume = value
		s := a.player.session
		if s == nil {
			return
		}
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
		select {
		case s.commands <- listening.Command{Action: action, Value: value}:
			a.log.Debug("player command", "queue", a.player.sequence, "action", action, "value", value)
			// While opening a track, the decoder can only report Loading.
			// Mirror the requested transport state for a second media key.
			if a.player.off != nil && (action == "pause" || action == "resume") {
				if st := a.view.Player.State.Peek(); st.Loading {
					updateMedia(a.view.Player, listening.Status{}, st)
				}
			}
		default:
			a.log.Warn("player busy", "action", action)
		}
	}
}

func (a *App) switchPlayerStream(target playeripc.StreamSwitch) {
	if !playeripc.IsKnownStreamSlot(target.Slot) {
		return
	}
	s := a.player.session
	if s == nil {
		return
	}
	select {
	case s.commands <- listening.Command{Action: "switchStream", StreamSwitch: &target, SwitchID: s.switchID + 1}:
		s.switchID++
		a.log.Debug("player switch stream", "queue", a.player.sequence, "slot", target.Slot, "local_index", target.LocalIndex)
		if a.view != nil && a.view.Player != nil {
			a.view.Player.SwitchingStream.Set(target.Slot)
		}
	default:
		a.log.Warn("player busy", "action", "switchStream")
	}
}

func (a *App) play(queue []listening.Track, start listening.Start) {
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
	a.stopVideoSessionOnly()
	a.player.mixed = nil
	wait := a.player.lastDone
	if old := a.player.session; old != nil {
		old.cancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &session{cancel: cancel, done: make(chan struct{}), commands: make(chan listening.Command, 16), volume: make(chan float64, 1), preferences: make(chan playeripc.AudioPreferences, 1)}
	a.player.sequence++
	a.player.session = s
	a.player.lastDone = s.done
	start.Cache, start.Volume = filepath.Join(a.dirs.Cache, "player"), a.player.volume
	start.AudioPreferences = a.settings.AudioPreferences.Normalized()
	if start.Origin == (listening.Origin{}) {
		start.Origin = queue[index].Origin
	}
	lib.SetListeningHistory(start.ListeningHistory)
	for _, t := range queue {
		start.IDs = append(start.IDs, t.ID)
	}
	p.SongMotion = lib.SongMotion
	p.SongCredits = lib.SongCredits
	p.TrackStreams = lib.TrackStreams
	p.Begin(queue, start)
	a.log.Debug("player start", "queue", a.player.sequence, "count", len(queue), "index", index, "shuffle", start.Shuffle, "repeat", start.Repeat, "match_rate", start.MatchRate, "sound_check", start.SoundCheck,
		"quality", start.Stream.Level, "policy", start.Stream.Policy, "atmos", start.Stream.Atmos, "crossfade", start.CrossfadeSeconds)
	language := locales.Current()
	data := a.dirs.Data
	if a.player.off == nil && a.headless == nil && a.preview == nil {
		a.player.off = mygo.NowPlaying.OnCommand(a.mediaCommand)
	}
	if a.player.off != nil {
		// Bind the new queue before waiting on the old process, account
		// lookup or decoder. A key pressed now belongs to the new track.
		updateMedia(p, listening.Status{}, p.State.Peek())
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
		if !playerinstall.Installed(data) {
			outdated := playerinstall.Present(data)
			post(func() {
				a.log.Warn("player unavailable", "outdated", outdated)
				a.stopPlayback()
				p.Installed.Set(false)
				p.Outdated.Set(outdated)
				p.InstallError.Set(true)
			})
			return
		}
		controls := listening.Controls{
			Commands: s.commands, Volume: s.volume, Preferences: s.preferences, LyricLanguage: language,
			BypassResolverCache: s.clearResolver.Load,
		}
		err := lib.Play(ctx, playerinstall.Path(data), start, controls, func(st listening.Status) {
			post(func() {
				before := p.State.Peek()
				a.logPlayback(before, st)
				if st.SwitchID == s.switchID && !st.Switching && p.SwitchingStream.Peek() != "" {
					if st.SwitchFailure != "" {
						a.log.Warn("player switch failed", "reason", playerFailureClass(st.SwitchFailure))
					} else {
						a.log.Debug("player switch complete", "slot", playeripc.SlotOfStatus(st), "position_ms", st.Position.Milliseconds())
					}
					p.SwitchingStream.Set("")
				}
				p.Update(st)
				if a.player.off != nil {
					updateMedia(p, before, st)
				}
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
		if s.clearResolver.Load() {
			if clearErr := lib.ClearResolverCache(start.Cache); clearErr != nil {
				a.log.Warn("clear playback metadata", "reason", playerError(clearErr))
			}
		}
		post(func() {
			if errors.Is(err, context.Canceled) {
				a.stopPlayback()
				return
			}
			a.player.session = nil
			p.Inspecting.Set(false)
			a.log.Warn("player session failed", "queue", a.player.sequence, "reason", playerError(err))
			st := p.State.Peek()
			st.Playing, st.Loading, st.Failure = false, false, "component"
			if errors.Is(err, listening.ErrIncompatible) {
				st.Failure = "version"
			}
			p.Update(st)
			if a.player.off != nil {
				mygo.NowPlaying.Clear()
			}
		})
	}()
}

func (a *App) hasActivePlayerSession() bool {
	return a.player.session != nil || a.player.video != nil
}

func (a *App) startSingleAudioInMixed(mq *mixedQueue, track listening.Track, displayIndex int) {
	p, lib := a.view.Player, a.player.library
	if p == nil || lib == nil || a.quitting {
		return
	}
	wait := a.player.lastDone
	if old := a.player.session; old != nil {
		old.cancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &session{cancel: cancel, done: make(chan struct{}), commands: make(chan listening.Command, 16), volume: make(chan float64, 1), preferences: make(chan playeripc.AudioPreferences, 1)}
	a.player.sequence++
	a.player.session = s
	a.player.lastDone = s.done

	start := listening.Start{
		IDs:              []string{track.ID},
		Index:            0,
		Volume:           a.player.volume,
		Cache:            filepath.Join(a.dirs.Cache, "player"),
		AudioPreferences: a.settings.AudioPreferences.Normalized(),
		Origin:           track.Origin,
		Repeat:           0,
	}
	lib.SetListeningHistory(start.ListeningHistory)
	a.pushMixedStatus(mq, listening.Status{
		ID:       track.ID,
		Index:    displayIndex,
		Loading:  true,
		Duration: track.Duration,
		Volume:   a.player.volume,
		Shuffle:  mq.order.Shuffle,
		Repeat:   mq.order.Repeat,
		Order:    mq.orderSlice(),
	})

	language := locales.Current()
	data := a.dirs.Data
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
		if !playerinstall.Installed(data) {
			post(func() {
				a.player.session = nil
				a.pushMixedStatus(mq, listening.Status{
					ID: track.ID, Index: mq.displayIndex, Volume: a.player.volume,
					Shuffle: mq.order.Shuffle, Repeat: mq.order.Repeat, Order: mq.orderSlice(), Failure: "component",
				})
			})
			return
		}
		controls := listening.Controls{
			Commands: s.commands, Volume: s.volume, Preferences: s.preferences, LyricLanguage: language,
			BypassResolverCache: s.clearResolver.Load,
		}
		var advanced bool
		err := lib.Play(ctx, playerinstall.Path(data), start, controls, func(st listening.Status) {
			post(func() {
				before := p.State.Peek()
				curIdx := mq.displayIndex
				st.Index = curIdx
				st.Shuffle = mq.order.Shuffle
				st.Repeat = mq.order.Repeat
				st.Order = mq.orderSlice()
				if !st.Loading && p.SwitchingStream.Peek() != "" {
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
		post(func() {
			if errors.Is(err, context.Canceled) {
				return
			}
			a.player.session = nil
			st := p.State.Peek()
			st.Playing, st.Loading, st.Failure = false, false, "component"
			if errors.Is(err, listening.ErrIncompatible) {
				st.Failure = "version"
			}
			p.Update(st)
		})
	}()
}

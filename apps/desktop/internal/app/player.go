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
)

type playerHost struct {
	sequence      uint64
	library       *listening.Library
	session       *session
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

func (a *App) disconnectPlayer() {
	if a.view == nil || a.view.Player == nil {
		return
	}
	if a.quitting && a.player.installCancel != nil {
		a.player.installCancel()
	}
	a.view.Player.Available.Set(false)
	a.stopPlayback()
	if lib := a.player.library; a.quitting && lib != nil && a.settings.ListeningHistory {
		ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
		lib.FinishHistory(ctx, a.player.lastDone)
		cancel()
	}
	a.player.library = nil
}

func (a *App) stopPlayback() {
	a.endInspection()
	if a.player.session != nil {
		a.log.Debug("player stop", "queue", a.player.sequence)
		a.player.session.cancel()
		a.player.session = nil
	}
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

func (a *App) play(queue []listening.Track, start listening.Start) {
	index := start.Index
	p, lib := a.view.Player, a.player.library
	if index < 0 || index >= len(queue) || lib == nil || !p.Enabled() || a.quitting {
		return
	}
	a.endInspection()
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
	lib.SetListeningHistory(start.ListeningHistory)
	for _, t := range queue {
		start.IDs = append(start.IDs, t.ID)
	}
	p.SongMotion = lib.SongMotion
	p.SongCredits = lib.SongCredits
	p.Begin(queue, start)
	a.log.Debug("player start", "queue", a.player.sequence, "count", len(queue), "index", index, "shuffle", start.Shuffle, "repeat", start.Repeat, "match_rate", start.MatchRate, "sound_check", start.SoundCheck,
		"quality", start.Stream.Level, "policy", start.Stream.Policy, "atmos", start.Stream.Atmos, "crossfade", start.CrossfadeSeconds)
	language := locales.Current()
	data := a.dirs.Data
	if a.player.off == nil && a.headless == nil {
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

func (a *App) mediaCommand(cmd mygo.MediaCommand, pos time.Duration) {
	if a.quitting || a.player.session == nil {
		return
	}
	p := a.view.Player
	var action string
	switch cmd {
	case mygo.MediaPlay:
		action = "resume"
	case mygo.MediaPause:
		action = "pause"
	case mygo.MediaStop:
		action = "stop"
	case mygo.MediaNext:
		action = "next"
	case mygo.MediaPrevious:
		action = "previous"
	case mygo.MediaSeek:
		action = "seek"
	default:
		return
	}
	a.log.Debug("player remote", "queue", a.player.sequence, "action", action)
	switch cmd {
	case mygo.MediaPlay:
		p.Resume()
	case mygo.MediaPause:
		p.Pause()
	case mygo.MediaSeek:
		a.sendPlayer(action, pos.Seconds())
	default:
		a.sendPlayer(action, 0)
	}
}

func updateMedia(p *appui.Playback, before, st listening.Status) {
	if st.Failure != "" {
		mygo.NowPlaying.Clear()
		return
	}
	if before.ID == st.ID && before.Index == st.Index && before.Playing == st.Playing &&
		before.Loading == st.Loading && before.Failure == "" && before.Ended == st.Ended &&
		before.Repeat == st.Repeat && st.Order == nil && before.Duration == st.Duration &&
		(before.Position-st.Position).Abs() < time.Second {
		return
	}
	t := p.Current()
	duration := st.Duration
	if duration == 0 {
		duration = t.Duration
	}
	info := mygo.NowPlayingInfo{
		Title: t.Title, Artist: t.Artist, Album: t.Album, Position: st.Position, Duration: duration,
		Commands: mygo.MediaPlay | mygo.MediaPause | mygo.MediaStop | mygo.MediaPrevious | mygo.MediaSeek,
	}
	if p.HasNext() {
		info.Commands |= mygo.MediaNext
	}
	if !p.Playing() {
		info.State = mygo.PlaybackPaused
	}
	mygo.NowPlaying.Set(info)
}

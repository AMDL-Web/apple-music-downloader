//go:build !js

package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/egoist/mygo"

	"amdl/apps/desktop/internal/listening"
	"amdl/apps/desktop/internal/playerinstall"
	appui "amdl/apps/desktop/internal/ui"
)

type playerHost struct {
	library       *listening.Library
	session       *session
	lastDone      <-chan struct{} // stop is asynchronous, including before an uninstall
	installCancel context.CancelFunc
	off           func()
	volume        float64
}

type session struct {
	cancel   context.CancelFunc
	done     chan struct{}
	commands chan listening.Command
}

func (a *App) initPlayer() {
	if a.demo != nil || a.dirs.Data == "" || a.dirs.Cache == "" {
		return
	}
	a.player.volume = listening.DefaultVolume
	p := appui.NewPlayback(playerinstall.Installed(a.dirs.Data))
	p.Outdated.Set(!p.Installed.Peek() && playerinstall.Present(a.dirs.Data))
	p.Manage = a.managePlayer
	p.Play = a.play
	p.Send = a.sendPlayer
	a.view.Player = p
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
	a.player.library = nil
}

func (a *App) stopPlayback() {
	if a.player.session != nil {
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
	if p.Busy.Peek() || !remove && !p.Available.Peek() {
		return
	}
	wait := a.player.lastDone
	a.stopPlayback()
	p.Busy.Set(true)
	p.InstallError.Set(false)
	ctx, cancel := context.WithCancel(context.Background())
	a.player.installCancel = cancel
	data, cache := a.dirs.Data, filepath.Join(a.dirs.Cache, "player")
	go func() {
		defer cancel()
		var err error
		if wait != nil {
			<-wait // Windows cannot replace or remove a running executable.
		}
		if remove {
			if err = playerinstall.Remove(data); err == nil {
				err = os.RemoveAll(cache)
			}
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
				a.log.Warn("change player installation", "remove", remove, "error", err)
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
	}
	if s := a.player.session; s != nil {
		select {
		case s.commands <- listening.Command{Action: action, Value: value}:
		default:
			a.log.Warn("player busy", "action", action)
		}
	}
}

func (a *App) play(queue []listening.Track, index int) {
	p, lib := a.view.Player, a.player.library
	if index < 0 || index >= len(queue) || lib == nil || !p.Enabled() || a.quitting {
		return
	}
	wait := a.player.lastDone
	if old := a.player.session; old != nil {
		old.cancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &session{cancel: cancel, done: make(chan struct{}), commands: make(chan listening.Command, 16)}
	a.player.session = s
	a.player.lastDone = s.done
	prev := p.State.Peek()
	start := listening.Start{
		Cache: filepath.Join(a.dirs.Cache, "player"), Volume: a.player.volume,
		SoundCheck: a.settings.SoundCheck, MatchRate: a.settings.MatchRate,
		Shuffle: prev.Shuffle, Repeat: prev.Repeat, Index: index,
	}
	for _, t := range queue {
		start.IDs = append(start.IDs, t.ID)
	}
	p.Begin(queue, start)
	data := a.dirs.Data
	if a.player.off == nil && a.headless == nil {
		a.player.off = mygo.NowPlaying.OnCommand(func(cmd mygo.MediaCommand, pos time.Duration) {
			switch cmd {
			case mygo.MediaPlay:
				p.Resume()
			case mygo.MediaPause:
				p.Pause()
			case mygo.MediaStop:
				a.stopPlayback()
			case mygo.MediaNext:
				a.sendPlayer("next", 0)
			case mygo.MediaPrevious:
				p.Previous()
			case mygo.MediaSeek:
				a.sendPlayer("seek", pos.Seconds())
			}
		})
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
				a.stopPlayback()
				p.Installed.Set(false)
				p.Outdated.Set(outdated)
				p.InstallError.Set(true)
			})
			return
		}
		err := lib.Play(ctx, playerinstall.Path(data), start, s.commands, func(st listening.Status) {
			post(func() {
				before := p.State.Peek()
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
				a.stopPlayback()
				return
			}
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

func updateMedia(p *appui.Playback, before, st listening.Status) {
	if st.Failure != "" {
		mygo.NowPlaying.Clear()
		return
	}
	if before.ID == st.ID && before.Index == st.Index && before.Playing == st.Playing &&
		before.Duration == st.Duration && (before.Position-st.Position).Abs() < time.Second {
		return
	}
	t := p.Current()
	info := mygo.NowPlayingInfo{
		Title: t.Title, Artist: t.Artist, Album: t.Album, Position: st.Position, Duration: st.Duration,
		Commands: mygo.MediaPlay | mygo.MediaPause | mygo.MediaStop | mygo.MediaPrevious | mygo.MediaSeek,
	}
	if p.HasNext() {
		info.Commands |= mygo.MediaNext
	}
	if !st.Playing {
		info.State = mygo.PlaybackPaused
	}
	mygo.NowPlaying.Set(info)
}

//go:build !js

package app

import (
	"context"
	"path/filepath"
	"time"

	"amdl/apps/desktop/internal/listening"
	"amdl/apps/desktop/internal/playerinstall"
	"amdl/apps/desktop/internal/playeripc"
)

// Configuration is a snapshot: a slow player may skip intermediate presets
// but must apply the last choice, without filling the transport command FIFO.
func (a *App) configurePlayer(prefs playeripc.AudioPreferences) {
	if lib := a.player.library; lib != nil {
		lib.SetListeningHistory(prefs.ListeningHistory)
		lib.SetPreferRemote(prefs.PreferRemoteSource)
	}
	if s := a.player.session; s != nil {
		select {
		case <-s.preferences:
		default:
		}
		if prefs.CacheBytes() == 0 {
			s.clearResolver.Store(true)
		}
		s.preferences <- prefs
	}
}

func (a *App) inspectPlayer(action string) {
	p := a.view.Player
	if !p.Installed.Peek() || p.Busy.Peek() || a.quitting {
		return
	}
	if s := a.player.session; s != nil {
		if action == "limit" {
			return // live player applies the limit with the settings snapshot
		}
		if p.Inspecting.Peek() {
			return
		}
		select {
		case s.commands <- listening.Command{Action: action}:
			if action == "clear" {
				s.clearResolver.Store(true)
			}
			p.Inspecting.Set(true)
		default:
			a.log.Warn("player busy", "action", action)
			p.Details.Set(&playeripc.Details{DeviceError: true, CacheError: true})
		}
		return
	}
	// Serialize maintenance with queue startup and removal (on Windows an
	// open component cannot be replaced). A replaced probe cannot overwrite
	// the next request's result or revive the previous player.
	if a.player.inspectCancel != nil {
		if action == "inspect" {
			return
		}
		a.player.inspectCancel()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	a.player.inspectCancel = cancel
	wait, done := a.player.lastDone, make(chan struct{})
	a.player.lastDone = done
	p.Inspecting.Set(true)
	data, cache := a.dirs.Data, filepath.Join(a.dirs.Cache, "player")
	lib, prefs := a.player.library, a.settings.AudioPreferences
	go func() {
		defer cancel()
		defer close(done)
		if wait != nil {
			<-wait
		}
		if ctx.Err() == context.Canceled {
			return
		}
		var details *playeripc.Details
		err := listening.ErrIncompatible
		if playerinstall.Installed(data) {
			details, err = listening.Inspect(ctx, playerinstall.Path(data), cache, action, prefs)
			if action == "clear" || action == "limit" && prefs.CacheBytes() == 0 {
				if clearErr := lib.ClearResolverCache(cache); clearErr != nil {
					if details != nil {
						details.CacheError = true
					}
					a.log.Warn("clear playback metadata", "reason", playerError(clearErr))
				}
			}
		}
		a.postNoSync(func() {
			if a.quitting || a.player.lastDone != done || a.player.inspectCancel == nil {
				return
			}
			a.player.inspectCancel = nil
			p.Inspecting.Set(false)
			if err != nil {
				a.log.Warn("player settings", "action", action, "reason", playerError(err))
				details = &playeripc.Details{DeviceError: true, CacheError: true}
			}
			p.Details.Set(details)
		})
	}()
}

func (a *App) endInspection() {
	if a.player.inspectCancel != nil {
		a.player.inspectCancel()
		a.player.inspectCancel = nil
	}
	a.view.Player.Inspecting.Set(false)
}

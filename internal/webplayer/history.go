package webplayer

import (
	"context"
	"time"

	"github.com/SyngUp/amcore-hiro-go/activity"

	"amdl/internal/browsernet"
)

type playHistory struct {
	owner  *playbackOwner
	cancel context.CancelFunc
	events chan ActivityEvent
	done   chan struct{}
}

func (s *Service) stopHistoryLocked() {
	if h := s.history; h != nil && h.cancel != nil {
		h.cancel()
	}
	s.history = nil
}

// RevokeActivity cancels any queued or in-flight listening history reports
// immediately when the browser user disables Listening History.
func (s *Service) RevokeActivity() {
	s.histMu.Lock()
	defer s.histMu.Unlock()
	s.stopHistoryLocked()
}

// RecordActivity queues a discrete listening history event for the currently
// bound Apple Music playback account.
func (s *Service) RecordActivity(e ActivityEvent) {
	if e.SongID == "" {
		return
	}
	owner, err := s.selectAccount()
	if err != nil || owner == nil || owner.ctx.Err() != nil {
		return
	}
	s.histMu.Lock()
	defer s.histMu.Unlock()
	if s.ctx.Err() != nil {
		return
	}
	if s.history == nil || s.history.owner != owner {
		if e.Kind != "start" {
			return
		}
		s.stopHistoryLocked()
		s.startHistoryLocked(owner)
	}
	select {
	case s.history.events <- e:
	default:
		s.stopHistoryLocked()
		if s.cfg.Logger != nil {
			s.cfg.Logger.Warn("webplayer history unavailable", "stage", "busy")
		}
	}
}

func (s *Service) startHistoryLocked(owner *playbackOwner) {
	ctx, cancel := context.WithCancel(owner.ctx)
	h := &playHistory{
		owner:  owner,
		cancel: cancel,
		events: make(chan ActivityEvent, 32),
		done:   make(chan struct{}),
	}
	s.history = h
	go func() {
		defer close(h.done)
		defer cancel()
		r := owner.account.Reporter(ctx, browsernet.ControlOrDefaultRoundTripper(), func(error) {
			if s.cfg.Logger != nil && ctx.Err() == nil {
				s.cfg.Logger.Warn("webplayer history unavailable", "stage", "report")
			}
		})
		activity.Forward(r, h.events, historyEvent)
	}()
}

func historyEvent(e ActivityEvent) activity.Event {
	var origin activity.Origin
	if e.Container != nil {
		origin = activity.Origin(*e.Container)
	}
	return activity.Event{
		Kind: e.Kind, Reason: e.Reason, Resumed: e.Resumed,
		Position: time.Duration(e.PositionMS) * time.Millisecond,
		From:     time.Duration(e.FromMS) * time.Millisecond,
		Song: activity.Song{ID: e.SongID, Duration: time.Duration(e.DurationMS) * time.Millisecond,
			Container: origin.Container(), Mode: activity.Mode{Shuffle: e.Shuffle, Repeat: e.Repeat}},
	}
}

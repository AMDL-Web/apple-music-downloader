package webplayer

import (
	"context"
	"time"

	"github.com/SyngUp/amcore-hiro-go/activity"

	"amdl/internal/browsernet"
	"amdl/internal/playerrpc"
)

type playHistory struct {
	owner  *playbackOwner
	cancel context.CancelFunc
	events chan playerrpc.ActivityEvent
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
func (s *Service) RevokeActivity(_ context.Context) error {
	s.histMu.Lock()
	defer s.histMu.Unlock()
	s.stopHistoryLocked()
	return nil
}

// RecordActivity queues a discrete listening history event for the currently
// bound Apple Music playback account.
func (s *Service) RecordActivity(ctx context.Context, e playerrpc.ActivityEvent) error {
	if e.SongID == "" {
		return ErrInvalidSongID
	}
	owner, _, err := s.selectAccount(ctx, e.Account, e.Storefront)
	if err != nil || owner == nil || !owner.binding.SupportsActivity() {
		return err
	}
	s.histMu.Lock()
	defer s.histMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.ctx.Err() != nil || owner.ctx.Err() != nil {
		return context.Canceled
	}
	if s.history == nil || s.history.owner != owner {
		if e.Kind != "start" {
			return nil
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
	return nil
}

func (s *Service) startHistoryLocked(owner *playbackOwner) {
	ctx, cancel := context.WithCancel(owner.ctx)
	h := &playHistory{
		owner:  owner,
		cancel: cancel,
		events: make(chan playerrpc.ActivityEvent, 32),
		done:   make(chan struct{}),
	}
	s.history = h
	go func() {
		defer close(h.done)
		defer cancel()
		r := owner.binding.Reporter(ctx, browsernet.ControlOrDefaultRoundTripper(), func(error) {
			if s.cfg.Logger != nil && ctx.Err() == nil {
				s.cfg.Logger.Warn("webplayer history unavailable", "stage", "report")
			}
		})
		if r == nil {
			return
		}
		activity.Forward(r, h.events, historyEvent)
	}()
}

func historyEvent(e playerrpc.ActivityEvent) activity.Event {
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

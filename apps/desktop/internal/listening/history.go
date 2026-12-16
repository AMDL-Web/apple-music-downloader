//go:build !js

package listening

import (
	"context"
	"log/slog"

	"github.com/SyngUp/amcore-hiro-go/activity"

	"amdl/apps/desktop/internal/playeripc"
)

// A nil history is an opt-out. A non-nil one acquires its account and
// starts its worker only on the first actual play. Keep the worker across
// queue changes so a stop cannot arrive after the next queue's start.
type playHistory struct {
	owner  *playbackOwner
	cancel context.CancelFunc
	events chan playeripc.Activity
}

// SetListeningHistory gates the desktop immediately, even when the component
// is still starting or a preferences command is waiting in its pipe.
func (l *Library) SetListeningHistory(on bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !on {
		l.stopHistoryLocked()
	} else if l.history == nil {
		l.history = &playHistory{}
	}
}

func (l *Library) stopHistoryLocked() {
	if h := l.history; h != nil && h.cancel != nil {
		h.cancel()
	}
	l.history = nil
}

func (l *Library) record(b *binding, owner *playbackOwner, e playeripc.Activity) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.history == nil || l.b != b || owner.ctx.Err() != nil {
		return
	}
	if l.history.owner != owner {
		// Opting in mid-song never reconstructs a play from seeks or stops.
		if e.Kind != "start" {
			return
		}
		l.stopHistoryLocked()
		ctx, cancel := context.WithCancel(owner.ctx)
		events := make(chan playeripc.Activity, 32)
		l.history = &playHistory{owner, cancel, events}
		b.users.Go(func() {
			runHistory(ctx, events, func() (*activity.Reporter, error) {
				session, err := b.session(ctx, owner)
				if err != nil {
					return nil, err
				}
				return session.Reporter(func(error) { historyFailure(l.Log, "report") }), nil
			}, l.Log)
			// Do not retain an expired account or its discarded events.
			l.mu.Lock()
			if l.history != nil && l.history.events == events {
				l.history = &playHistory{}
			}
			l.mu.Unlock()
		})
	}
	select {
	case l.history.events <- e:
	default:
		// Account lookup can stall. Do not block audio status, and do not
		// pair a later stop with a start from the interrupted sequence.
		l.stopHistoryLocked()
		l.history = &playHistory{}
		historyFailure(l.Log, "busy")
	}
}

func historyFailure(log *slog.Logger, stage string) {
	if log != nil {
		log.Warn("player history unavailable", "stage", stage)
	}
}

func runHistory(ctx context.Context, events <-chan playeripc.Activity, open func() (*activity.Reporter, error), log *slog.Logger) {
	var r *activity.Reporter
	for {
		select {
		case <-ctx.Done():
			return
		case e, ok := <-events:
			if !ok || ctx.Err() != nil {
				return
			}
			if r == nil && e.Kind == "start" {
				var err error
				r, err = open()
				if err != nil {
					historyFailure(log, "session")
					continue
				}
			}
			if r == nil || ctx.Err() != nil {
				continue
			}
			switch e.Kind {
			case "start":
				song := activity.Song{ID: e.ID, Duration: e.Duration, Mode: activity.Mode{Shuffle: e.Shuffle, Repeat: e.Repeat}}
				r.Start(song, e.Position, e.Resumed)
			case "end":
				r.End(e.ID, e.Position, e.Reason, e.Duration)
			case "seek":
				r.Seek(e.ID, e.From, e.Position, e.Duration)
			}
		}
	}
}

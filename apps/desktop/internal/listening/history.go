package listening

import (
	"context"
	"sync"

	"amdl/apps/desktop/internal/playerstate"
)

// Nil means opted out. Only a real start binds the reporter to an account.
// Keep one worker across queues so a stop cannot overtake the next start.
type playHistory struct {
	owner    historyOwner
	cancel   context.CancelFunc
	events   chan playerstate.Activity
	done     chan struct{}
	draining bool // protected by Library.mu, still revocable during normal shutdown
}

func (l *Library) SetListeningHistory(on bool) {
	l.mu.Lock()
	rb := l.remote
	if !on {
		l.stopHistoryLocked()
	} else if l.history == nil {
		l.history = &playHistory{}
	}
	l.mu.Unlock()
	if !on && rb != nil {
		go RevokeRemoteHistory(rb.player)
	}
}

func (l *Library) stopHistoryLocked() {
	if h := l.history; h != nil && h.cancel != nil {
		h.cancel()
	}
	l.history = nil
}

// FinishHistory is for normal app exit only. Give the player time to send
// EndExited, then drain the SDK while its account is still available. Opt-out
// and revocation always cancel instead of draining.
func (l *Library) FinishHistory(ctx context.Context, playerDone <-chan struct{}) {
	if playerDone != nil {
		select {
		case <-playerDone:
		case <-ctx.Done():
			l.SetListeningHistory(false)
			return
		}
	}
	l.mu.Lock()
	h := l.history
	if h == nil || h.owner == nil {
		l.mu.Unlock()
		return
	}
	if !h.draining {
		h.draining = true
		close(h.events)
	}
	l.mu.Unlock()
	select {
	case <-h.done:
	case <-ctx.Done():
	}
	h.cancel()
	l.mu.Lock()
	if l.history == h {
		l.history = nil
	}
	l.mu.Unlock()
}

type historyOwner interface {
	forward(context.Context, *Library, <-chan playerstate.Activity)
}

// One bounded, ordered queue per binding on all platforms. A canceled
// account or a full queue must never pair a later stop with an old start.
func (l *Library) recordLocked(owner historyOwner, parent context.Context, users *sync.WaitGroup, e playerstate.Activity) {
	if l.history == nil || l.history.draining || parent.Err() != nil {
		return
	}
	if l.history.owner != owner {
		if e.Kind != "start" {
			return
		}
		l.stopHistoryLocked()
		ctx, cancel := context.WithCancel(parent)
		h := &playHistory{owner: owner, cancel: cancel, events: make(chan playerstate.Activity, 32), done: make(chan struct{})}
		l.history = h
		users.Go(func() {
			defer close(h.done)
			defer cancel()
			owner.forward(ctx, l, h.events)
			l.mu.Lock()
			if l.history == h && !h.draining {
				l.history = &playHistory{}
			}
			l.mu.Unlock()
		})
	}
	select {
	case l.history.events <- e:
	default:
		l.stopHistoryLocked()
		l.history = &playHistory{}
		if l.Log != nil {
			l.Log.Warn("player history unavailable", "stage", "busy")
		}
	}
}

//go:build !js

package listening

import (
	"context"

	"github.com/SyngUp/amcore-hiro-go/activity"

	"amdl/apps/desktop/internal/playerstate"
)

func (l *Library) record(b *binding, owner *playbackOwner, e playerstate.Activity) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.b == b {
		l.recordLocked(owner, owner.ctx, &b.users, e)
	}
}

func (owner *playbackOwner) forward(ctx context.Context, l *Library, events <-chan playerstate.Activity) {
	// Session.Reporter shares the streaming lifetime. History needs a
	// shorter, revocable lifetime even while the same song keeps playing.
	r := owner.binding.Reporter(ctx, nil, func(error) {
		if l.Log != nil && ctx.Err() == nil {
			l.Log.Warn("player history unavailable", "stage", "report")
		}
	})
	if r == nil {
		return
	}
	activity.Forward(r, events, historyEvent)
}

func historyEvent(e playerstate.Activity) activity.Event {
	return activity.Event{
		Kind: e.Kind, Reason: e.Reason, Resumed: e.Resumed, Position: e.Position, From: e.From,
		Song: activity.Song{ID: e.ID, Duration: e.Duration, Container: activity.Origin(e.Origin).Container(),
			Mode: activity.Mode{Shuffle: e.Shuffle, Repeat: e.Repeat}},
	}
}

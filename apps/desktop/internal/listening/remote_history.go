package listening

import (
	"context"
	"time"

	"amdl/apps/desktop/internal/playerstate"
	"amdl/internal/playerrpc"
)

const historyTimeout = 5 * time.Second

// ForwardRemoteHistory sends committed events in order for both the browser
// and native remote player. Closing events drains; opt-out cancels the RPC.
func ForwardRemoteHistory(ctx context.Context, events <-chan playerstate.Activity, player playerrpc.Service) {
	for {
		select {
		case <-ctx.Done():
			return
		case e, ok := <-events:
			if ctx.Err() != nil || !ok {
				return
			}
			ev := playerrpc.ActivityEvent{
				Kind: e.Kind, SongID: e.ID, Account: e.Account, Storefront: e.Storefront,
				PositionMS: e.Position.Milliseconds(),
				FromMS:     e.From.Milliseconds(), DurationMS: e.Duration.Milliseconds(),
				Resumed: e.Resumed, Reason: e.Reason, Shuffle: e.Shuffle, Repeat: e.Repeat,
			}
			if e.Kind == "start" {
				ev.Container = remoteContainer(e.Origin)
			}
			reqCtx, cancel := context.WithTimeout(ctx, historyTimeout)
			// Best effort: a timed-out event may already have been accepted.
			_ = player.RecordActivity(reqCtx, ev)
			cancel()
		}
	}
}

// RevokeRemoteHistory outlives the canceled forwarding context.
func RevokeRemoteHistory(player playerrpc.Service) {
	ctx, cancel := context.WithTimeout(context.Background(), historyTimeout)
	defer cancel()
	_ = player.RevokeActivity(ctx)
}

func remoteContainer(o Origin) *playerrpc.ActivityContainer {
	switch o.Kind {
	case OriginAlbum, OriginStation:
		if o.ID == "" {
			return nil
		}
		return &playerrpc.ActivityContainer{Kind: o.Kind, ID: o.ID}
	case OriginPlaylist:
		if o.ID == "" && o.CatalogID == "" {
			return nil
		}
		return &playerrpc.ActivityContainer{Kind: o.Kind, ID: o.ID, CatalogID: o.CatalogID, Version: o.Version}
	case OriginArtist:
		return &playerrpc.ActivityContainer{Kind: o.Kind, ID: o.ID}
	default:
		return nil
	}
}

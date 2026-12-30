//go:build !js

package listening

import (
	"context"

	"github.com/SyngUp/amcore-hiro-go/videoloop"

	"amdl/internal/mvstream"
)

// The system player owns A/V synchronization and seeking. Only this session's
// opaque loopback path exposes the VOD playlists; no upstream URL appears in
// them and the AMDL backend handles no media requests.
func StartHLSVideoLoopback(ctx context.Context, resolved ResolvedVideo) (string, func(), error) {
	return videoloop.ServeHLS(ctx, mvstream.ToFMP4Plan(resolved.HLS), videoloop.HLSOptions{
		HTTPClient:    resolved.HTTPClient,
		InitCache:     resolved.Startup,
		StartAt:       resolved.StartAt,
		OnCaptions:    resolved.OnCaptions,
		OnMediaOrigin: resolved.OnMediaOrigin,
	})
}

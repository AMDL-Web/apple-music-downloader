//go:build js

package listening

import (
	"context"
	"errors"

	"amdl/internal/mvstream"
)

func classifyLocalVideoError(error) string { return "" }

func (*Library) resolveLocalVideo(context.Context, mvstream.Request) (ResolvedVideo, error) {
	return ResolvedVideo{}, &VideoError{Category: "play", Err: errors.New("library unavailable")}
}

func (*Library) discoverLocalVideoStreams(context.Context, Track, mvstream.Request) (*mvstream.StreamOption, mvstream.Result, bool, error) {
	return nil, mvstream.Result{}, false, nil
}

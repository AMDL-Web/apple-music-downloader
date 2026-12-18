//go:build !js

package app

import (
	"context"
	"errors"
	"io"
	"os"

	"amdl/apps/desktop/internal/listening"
)

// Record transitions, never the 4 Hz progress stream. Queue positions are
// local to this run. Keep titles, IDs, file names and URLs out of diagnostics.
func (a *App) logPlayback(before, st listening.Status) {
	if before.Index == st.Index && before.ID == st.ID && before.Playing == st.Playing &&
		before.Loading == st.Loading && before.Ended == st.Ended && before.Failure == st.Failure &&
		before.Local == st.Local && before.Codec == st.Codec {
		return
	}
	state := "paused"
	switch {
	case st.Failure != "":
		state = "failed"
	case st.Ended:
		state = "ended"
	case st.Loading:
		state = "loading"
	case st.Playing:
		state = "playing"
	}
	// Only known wire values may pass through, even from a mismatched add-on.
	codec := st.Codec
	switch codec {
	case "", "alac", "aac", "mp4a", "flac", "ec-3":
	default:
		codec = "other"
	}
	log := a.log.With("queue", a.player.sequence, "index", st.Index, "position_ms", st.Position.Milliseconds(), "state", state, "local", st.Local, "codec", codec, "volume", st.Volume)
	if st.Failure != "" {
		log.Warn("player state", "reason", playerFailureClass(st.Failure))
		return
	}
	log.Debug("player state")
}

func playerFailureClass(reason string) string {
	switch reason {
	case "account", "play", "version", "component", "device", "format", "stream_changed", "queue",
		"network", "timeout", "unavailable", "quality", "rateLimited":
		return reason
	default:
		return "unknown"
	}
}

// Component and installation errors can contain private paths or stream
// capabilities. Log a class, never the original error.
func playerError(err error) string {
	switch {
	case errors.Is(err, listening.ErrIncompatible):
		return "protocol"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, os.ErrNotExist):
		return "missing"
	case errors.Is(err, os.ErrPermission):
		return "permission"
	case errors.Is(err, io.ErrUnexpectedEOF):
		return "unexpected_exit"
	case errors.Is(err, io.ErrClosedPipe):
		return "pipe_closed"
	default:
		return "other"
	}
}

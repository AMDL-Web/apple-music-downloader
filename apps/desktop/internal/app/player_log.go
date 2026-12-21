package app

import (
	"context"
	"errors"
	"os"

	"amdl/apps/desktop/internal/listening"
)

// Record transitions, never the 4 Hz progress stream. Queue positions are
// local to this run. Keep titles, IDs, file names and URLs out of diagnostics.
func (a *App) logPlayback(before, st listening.Status) {
	if a.log == nil {
		return
	}
	if before.Index == st.Index && before.ID == st.ID && before.Playing == st.Playing &&
		before.Loading == st.Loading && before.Starved == st.Starved && before.Ended == st.Ended &&
		before.Failure == st.Failure && before.Local == st.Local && before.Codec == st.Codec {
		return
	}
	state := "paused"
	switch {
	case st.Failure != "":
		state = "failed"
	case st.Ended:
		state = "ended"
	case st.Starved:
		state = "buffering"
	case st.Loading:
		state = "loading"
	case st.Playing:
		state = "playing"
	}
	// Only known codec/quality/fallback tokens may pass through.
	codec := playerCodecClass(st.Codec)
	attrs := []any{
		"queue", a.player.sequence,
		"index", st.Index,
		"position_ms", st.Position.Milliseconds(),
		"state", state,
		"local", st.Local,
		"codec", codec,
		"volume", st.Volume,
	}
	if q := playerQualityClass(st.Signal.Quality); q != "" {
		attrs = append(attrs, "quality", q)
	}
	if fb := playerFallbackClass(st.Signal.Fallback); fb != "" {
		attrs = append(attrs, "fallback", fb)
	}
	if st.Signal.SampleRate > 0 {
		attrs = append(attrs, "sample_rate", st.Signal.SampleRate)
	}
	if st.Signal.BitDepth > 0 {
		attrs = append(attrs, "bit_depth", st.Signal.BitDepth)
	}
	if st.Signal.Cached {
		attrs = append(attrs, "cached", true)
	}
	if !st.Local && st.Buffered > 0 {
		pct := min(max(int(st.Buffered*100), 0), 100)
		attrs = append(attrs, "buffered_pct", pct)
	}
	log := a.log.With(attrs...)
	if st.Failure != "" {
		if detail := playerFailureDetailClass(st.FailureDetail); detail != "" {
			log.Warn("player state", "reason", playerFailureClass(st.Failure), "detail", detail)
			return
		}
		log.Warn("player state", "reason", playerFailureClass(st.Failure))
		return
	}
	log.Debug("player state")
}

func playerCodecClass(codec string) string {
	switch codec {
	case "", "alac", "aac", "mp4a", "flac", "ec-3", "ec3", "ac-3", "ac3":
		return codec
	default:
		return "other"
	}
}

func playerQualityClass(quality string) string {
	switch quality {
	case "", "hires", "lossless", "high", "standard", "atmos-ec3", "atmos-ac3", "local", "live":
		return quality
	default:
		return "other"
	}
}

func playerFallbackClass(reason string) string {
	switch reason {
	case "", "unavailable", "policy", "codec", "device", "quality", "network", "spatial":
		return reason
	default:
		return "other"
	}
}

func playerFailureClass(reason string) string {
	switch reason {
	case "account", "play", "session", "device", "format", "stream_changed", "queue",
		"network", "timeout", "unavailable", "quality", "rateLimited":
		return reason
	default:
		return "unknown"
	}
}

func playerFailureDetailClass(detail string) string {
	switch detail {
	case "":
		return ""
	case "spatial_invalid", "spatial_no_joc", "spatial_unsupported", "eac3_config", "plausibility", "eof", "timeout", "canceled":
		return detail
	default:
		return "other"
	}
}

// Errors can contain private paths or stream URLs. Log only a class.
func playerError(err error) string {
	switch {
	case err == nil:
		return "unexpected_exit"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, os.ErrNotExist):
		return "missing"
	case errors.Is(err, os.ErrPermission):
		return "permission"
	default:
		return "other"
	}
}

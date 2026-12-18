package app

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strings"

	"amdl/apps/desktop/internal/playeripc"
	"amdl/internal/client"
)

// soundCheckLinearGain converts Apple Music track loudness (dB relative to
// -16 LUFS) and sample peak into a linear Web Audio GainNode multiplier.
// Mirrors amcore-hiro-go/player Sound Check peak limiting (headroom <= 0.99).
func soundCheckLinearGain(gainDB, peak float64, hasLoudness, enabled bool) float64 {
	if !enabled || !hasLoudness || math.IsNaN(gainDB) || math.IsInf(gainDB, 0) {
		return 1.0
	}
	linear := math.Pow(10, gainDB/20.0)
	if peak > 0 && !math.IsNaN(peak) && !math.IsInf(peak, 0) {
		if maxLinear := 0.99 / peak; linear > maxLinear {
			linear = maxLinear
		}
	}
	if linear < 0.05 {
		return 0.05
	}
	if linear > 4.0 {
		return 4.0
	}
	return linear
}

// webPlayerFailureCategory maps a backend API error onto the desktop player UI's
// failure taxonomy ("account", "quality", "network", "play").
func webPlayerFailureCategory(err error) string {
	if err == nil {
		return ""
	}
	apiErr, ok := err.(*client.APIError)
	if !ok {
		return "play"
	}
	if len(apiErr.Details) > 0 {
		var det struct {
			Category string `json:"category"`
		}
		if json.Unmarshal(apiErr.Details, &det) == nil && det.Category != "" {
			return det.Category
		}
	}
	switch apiErr.Status {
	case http.StatusForbidden, http.StatusUnauthorized:
		return "account"
	case http.StatusNotAcceptable:
		return "quality"
	case http.StatusTooManyRequests:
		return "rateLimited"
	case http.StatusServiceUnavailable:
		return "network"
	default:
		msg := strings.ToLower(apiErr.Message)
		switch {
		case strings.Contains(msg, "account"):
			return "account"
		case strings.Contains(msg, "quality"):
			return "quality"
		case strings.Contains(msg, "rate"):
			return "rateLimited"
		default:
			return "play"
		}
	}
}

// findSegmentForTime locates the HLS segment containing targetSec and the
// intra-segment offset (seconds) to skip before emitting audio samples.
func findSegmentForTime(segs []client.PlayerSegment, targetSec float64) (segIdx int, skipSec float64) {
	if len(segs) == 0 || targetSec <= 0 {
		return 0, 0
	}
	var cursor float64
	for i, seg := range segs {
		dur := float64(seg.DurationMS) / 1000.0
		if dur <= 0 {
			continue
		}
		if cursor+dur > targetSec {
			return i, max(0, targetSec-cursor)
		}
		cursor += dur
	}
	return len(segs) - 1, 0
}

// segmentByteRangeHeader formats an HTTP Range header for an explicit byte range,
// or returns "" when length <= 0 (whole-object segment URI).
func segmentByteRangeHeader(offset, length int64) string {
	if length <= 0 || offset < 0 {
		return ""
	}
	return fmt.Sprintf("bytes=%d-%d", offset, offset+length-1)
}

type browserPlayerPrefsPayload struct {
	SoundCheck       bool             `json:"sound_check"`
	ListeningHistory bool             `json:"listening_history,omitempty"`
	Stream           playeripc.Stream `json:"stream,omitzero"`
	CrossfadeSeconds int              `json:"crossfade_seconds,omitempty"`
	CacheMiB         int              `json:"cache_mib,omitempty"`
	DeviceID         string           `json:"device_id,omitempty"`
	LyricDetail      string           `json:"lyric_detail,omitempty"`
	QualityMenu      string           `json:"quality_menu,omitempty"`
	Volume           float64          `json:"volume"`
}

func encodeBrowserPlayerPrefs(prefs playeripc.AudioPreferences, lyricDetail, qualityMenu string, volume float64) string {
	p := prefs.Normalized()
	b, err := json.Marshal(browserPlayerPrefsPayload{
		SoundCheck:       p.SoundCheck,
		ListeningHistory: p.ListeningHistory,
		Stream:           p.Stream,
		CrossfadeSeconds: p.CrossfadeSeconds,
		CacheMiB:         p.CacheMiB,
		DeviceID:         p.DeviceID,
		LyricDetail:      lyricDetail,
		QualityMenu:      qualityMenu,
		Volume:           clampUnit(volume),
	})
	if err != nil {
		return ""
	}
	return string(b)
}

func decodeBrowserPlayerPrefs(raw string) (playeripc.AudioPreferences, string, string, float64, bool) {
	if strings.TrimSpace(raw) == "" {
		return playeripc.AudioPreferences{}, "", "", 0, false
	}
	var p browserPlayerPrefsPayload
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		return playeripc.AudioPreferences{}, "", "", 0, false
	}
	prefs := playeripc.AudioPreferences{
		SoundCheck:       p.SoundCheck,
		ListeningHistory: p.ListeningHistory,
		Stream:           p.Stream,
		CrossfadeSeconds: p.CrossfadeSeconds,
		CacheMiB:         p.CacheMiB,
		DeviceID:         p.DeviceID,
	}.Normalized()
	vol := p.Volume
	if vol <= 0 || vol > 1 || math.IsNaN(vol) {
		vol = 1.0
	}
	qm := strings.TrimSpace(p.QualityMenu)
	if qm != "" {
		qm = playeripc.EncodeQualityMenu(playeripc.NormalizeQualityMenu(qm))
	}
	return prefs, p.LyricDetail, qm, vol, true
}

func clampUnit(v float64) float64 {
	if math.IsNaN(v) || v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

const (
	// seamlessSwapFadeSec is the short linear crossfade window for in-track
	// codec switches. Correlated renditions of the same song sum linearly to
	// unity gain without a 3 dB bump, while masking codec phase/loudness steps.
	seamlessSwapFadeSec = 0.035
	// seamlessSwapLeadSec gives the AudioWorklet render thread headroom to
	// receive the cue message strictly before the scheduled AudioContext time.
	seamlessSwapLeadSec = 0.025
	// seamlessMinHeadroomSec is the minimum pre-decoded PCM required beyond
	// the scheduled swap timestamp before notifying the UI loop to swap.
	seamlessMinHeadroomSec = 0.30
	// seamlessCommitMinHeadroomSec is the minimum remaining PCM required when
	// SeamlessSwapPCM actually commits on the UI loop, providing 200ms of
	// scheduling slack while still guaranteeing a glitch-free 35ms crossfade.
	seamlessCommitMinHeadroomSec = 0.10
)

// exactPlaybackPosition projects a worklet slot's track timestamp forward from
// its last reported (clockPlayed, clockCtx) pair to targetCtx.
func exactPlaybackPosition(fallbackPlayed, clockPlayed, clockCtx, targetCtx float64, clockValid, playing bool) float64 {
	if playing && clockValid && !math.IsNaN(clockCtx) && !math.IsNaN(targetCtx) {
		delta := targetCtx - clockCtx
		if delta > 0 && delta < 2.0 {
			return max(0, clockPlayed+delta)
		}
		if delta <= 0 {
			return max(0, clockPlayed)
		}
	}
	if math.IsNaN(fallbackPlayed) || math.IsInf(fallbackPlayed, 0) || fallbackPlayed < 0 {
		return 0
	}
	return fallbackPlayed
}

// seamlessReadyState classifies whether a staged PCM slot covering
// [toBaseSec, toBaseSec+toBufferedSec] is ready to seamlessly take over at
// swapTrackSec. Returns:
//   - +1 when ready to execute the seamless crossfade,
//   -  0 when still buffering toward swapTrackSec + headroom,
//   - -1 when the live track has run past what the staged slot can catch up to
//     under backpressure (caller should fall back to re-activating at live pos).
func seamlessReadyState(toBaseSec, toBufferedSec, swapTrackSec, maxBackpressureSec float64, toEOS bool) int {
	toEnd := toBaseSec + toBufferedSec
	if toEOS {
		if toEnd > swapTrackSec+0.05 {
			return 1
		}
		return -1
	}
	if toEnd >= swapTrackSec+seamlessMinHeadroomSec {
		return 1
	}
	if maxBackpressureSec > 0 && toBufferedSec >= maxBackpressureSec-0.5 && toEnd < swapTrackSec+seamlessMinHeadroomSec {
		return -1
	}
	return 0
}

// canCommitSeamlessSwap reports whether a staged slot still has enough decoded
// PCM past swapTrackSec to complete the micro-crossfade without starving.
func canCommitSeamlessSwap(toBaseSec, toBufferedSec, swapTrackSec float64, toEOS bool) bool {
	toEnd := toBaseSec + toBufferedSec
	if toEOS {
		return toEnd > swapTrackSec+0.04
	}
	return toEnd >= swapTrackSec+seamlessCommitMinHeadroomSec
}

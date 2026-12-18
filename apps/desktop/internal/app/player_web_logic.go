package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strings"

	mp4ff "github.com/Eyevinn/mp4ff/mp4"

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
	// seamlessSwapLeadSec gives the AudioWorklet render thread generous
	// headroom to receive the cue message strictly before AudioContext tSwap,
	// even under main-thread UI/GC activity.
	seamlessSwapLeadSec = 0.080
	// seamlessMinHeadroomSec is the minimum pre-decoded PCM required beyond
	// the scheduled swap timestamp before notifying the UI loop to swap.
	seamlessMinHeadroomSec = 0.35
	// seamlessCommitMinHeadroomSec is the minimum remaining PCM required when
	// SeamlessSwapPCM actually commits on the UI loop, providing 250ms of
	// scheduling slack while still guaranteeing a glitch-free 35ms crossfade.
	seamlessCommitMinHeadroomSec = 0.10
)

// extractAudioEditMediaTimeSec returns the leading encoder-priming trim (in
// seconds) declared by the audio track's MP4 edit list (elst), e.g. 2112/48000
// (~44 ms) for Apple AAC-LC/Atmos or 2112/24000 (~88 ms) for HE-AAC.
func extractAudioEditMediaTimeSec(init *mp4ff.InitSegment) float64 {
	if init == nil || init.Moov == nil {
		return 0
	}
	for _, trak := range init.Moov.Traks {
		if trak.Mdia == nil || trak.Mdia.Mdhd == nil || trak.Mdia.Mdhd.Timescale == 0 || trak.Edts == nil {
			continue
		}
		ts := float64(trak.Mdia.Mdhd.Timescale)
		for _, elst := range trak.Edts.Elst {
			for _, entry := range elst.Entries {
				if entry.MediaTime > 0 {
					return float64(entry.MediaTime) / ts
				}
			}
		}
	}
	return 0
}

// initBytesEditMediaTimeSec parses an fMP4 init segment's elst priming trim
// before selecting which HLS segment to fetch.
func initBytesEditMediaTimeSec(initBytes []byte) float64 {
	if len(initBytes) == 0 {
		return 0
	}
	f, err := mp4ff.DecodeFile(bytes.NewReader(initBytes))
	if err != nil || f == nil || f.Init == nil {
		return 0
	}
	return extractAudioEditMediaTimeSec(f.Init)
}

// findSegmentForTimeWithEdit maps a unified presentation timestamp startSec to
// the HLS segment index taking elst priming delay into account, stepping back
// one segment near boundaries so slight #EXTINF rounding or AAC MDCT warm-up
// never starts past startSec.
func findSegmentForTimeWithEdit(segs []client.PlayerSegment, startSec, elstMediaTimeSec float64) (segIdx int, approxSkipSec float64) {
	decodeTarget := max(0, startSec+max(0, elstMediaTimeSec))
	idx, skip := findSegmentForTime(segs, decodeTarget)
	if idx > 0 && skip < 0.05 {
		prevDur := float64(segs[idx-1].DurationMS) / 1000.0
		return idx - 1, prevDur + skip
	}
	return idx, skip
}

// exactFragmentSkipSec computes the exact intra-fragment skip (in seconds)
// needed to start emitting audio at unified presentation time startSec, given
// the fragment's actual fMP4 tfdt BaseMediaDecodeTime and track timescale.
func exactFragmentSkipSec(startSec, elstMediaTimeSec float64, bmdt uint64, timescale uint32, fallbackSkipSec float64) float64 {
	if timescale == 0 {
		return max(0, fallbackSkipSec)
	}
	fragStartPresSec := float64(bmdt)/float64(timescale) - max(0, elstMediaTimeSec)
	return max(0, startSec-fragStartPresSec)
}

// aacDecoderOutputDelaySamples returns the extra output-rate decoder
// filterbank delay introduced by WebCodecs AudioDecoder beyond MP4 elst.
// Per ISO/IEC 14496-3 §4.6.18.4, HE-AAC SBR QMF synthesis adds exactly 962
// output-rate samples (481 core ticks = 20.04 ms at 48 kHz). Apple Music
// signals SBR via backwards-compatible AAC-LC (mp4a.40.2) where the decoded
// output rate doubles the container's core sampleRate (e.g. 24k -> 48k).
func aacDecoderOutputDelaySamples(codec string, coreRate, outRate int) int64 {
	if codec == "mp4a.40.5" || codec == "mp4a.40.29" || (coreRate > 0 && outRate >= coreRate*2) {
		return 962
	}
	return 0
}

func isAtmosQualitySlot(slot string) bool {
	return slot == playeripc.SlotAtmosBinaural || slot == playeripc.SlotAtmosDownmix
}

const (
	previewSampleRate     = 4000
	previewMaxDurationSec = 10
	atmosStageLookbackSec = 0.25
	atmosStageHeadroomSec = 0.55
	atmosMaxAlignLagSec   = 0.18
	atmosMinAlignCorr     = 0.45
)

// pcmTimelinePreview maintains a compact 4 kHz mono timeline of recently
// decoded PCM for a playback slot so stereo <-> Atmos switches can measure
// and compensate per-master timing offsets in <1 ms without server round-trips.
type pcmTimelinePreview struct {
	startSec float64
	samples  []float32
	accum    float64
}

func (p *pcmTimelinePreview) reset(baseSec float64) {
	p.startSec = max(0, baseSec)
	p.samples = p.samples[:0]
	p.accum = 0
}

func (p *pcmTimelinePreview) appendDecimated(samples []float32) {
	if len(samples) == 0 {
		return
	}
	p.samples = append(p.samples, samples...)
	maxLen := previewSampleRate * previewMaxDurationSec
	if len(p.samples) > maxLen {
		drop := len(p.samples) - maxLen
		copy(p.samples, p.samples[drop:])
		p.samples = p.samples[:maxLen]
		p.startSec += float64(drop) / previewSampleRate
	}
}

// appendPlanar downsamples planar float32 PCM at srcRate to 4 kHz mono with
// boxcar anti-aliasing and appends it to the timeline preview.
func (p *pcmTimelinePreview) appendPlanar(planes [][]float32, srcRate int) {
	if len(planes) == 0 || len(planes[0]) == 0 || srcRate <= 0 {
		return
	}
	n := len(planes[0])
	step := float64(srcRate) / previewSampleRate
	if step < 1 {
		step = 1
	}
	win := max(1, int(math.Round(step)))
	l := planes[0]
	var r []float32
	if len(planes) > 1 && len(planes[1]) >= n {
		r = planes[1]
	}
	pos := p.accum
	for pos < float64(n) {
		idx := int(pos)
		end := min(n, idx+win)
		var sum float32
		if r != nil {
			for k := idx; k < end; k++ {
				sum += 0.5 * (l[k] + r[k])
			}
		} else {
			for k := idx; k < end; k++ {
				sum += l[k]
			}
		}
		p.samples = append(p.samples, sum/float32(end-idx))
		pos += step
	}
	p.accum = pos - float64(n)
	maxLen := previewSampleRate * previewMaxDurationSec
	if len(p.samples) > maxLen {
		drop := len(p.samples) - maxLen
		copy(p.samples, p.samples[drop:])
		p.samples = p.samples[:maxLen]
		p.startSec += float64(drop) / previewSampleRate
	}
}

func (p *pcmTimelinePreview) shiftTimeline(deltaSec float64) {
	p.startSec += deltaSec
}

func (p *pcmTimelinePreview) endSec() float64 {
	return p.startSec + float64(len(p.samples))/previewSampleRate
}

// estimateMasterOffset cross-correlates a 400 ms window from `from` around
// centerSec against `to` within ±maxLagSec. Returns deltaSec such that
// `to` at (centerSec + deltaSec) matches `from` at centerSec.
func estimateMasterOffset(from, to *pcmTimelinePreview, centerSec, maxLagSec float64) (deltaSec, bestCorr float64, ok bool) {
	if from == nil || to == nil || len(from.samples) < 400 || len(to.samples) < 400 {
		return 0, 0, false
	}
	const winSec = 0.40
	winLen := int(winSec * previewSampleRate)
	// Pick a 400 ms reference window in `from` near centerSec that fits inside
	// both `from` and `to`'s ±maxLagSec search range.
	winStart := centerSec - 0.05
	if maxStart := from.endSec() - winSec; winStart > maxStart {
		winStart = maxStart
	}
	if maxStart := to.endSec() - maxLagSec - winSec; winStart > maxStart {
		winStart = maxStart
	}
	if minStart := to.startSec + maxLagSec; winStart < minStart {
		winStart = minStart
	}
	if winStart < from.startSec || winStart+winSec > from.endSec() {
		return 0, 0, false
	}
	fromIdx := int(math.Round((winStart - from.startSec) * previewSampleRate))
	if fromIdx < 0 || fromIdx+winLen > len(from.samples) {
		return 0, 0, false
	}
	seg := from.samples[fromIdx : fromIdx+winLen]
	var segE float64
	for _, v := range seg {
		segE += float64(v) * float64(v)
	}
	if segE < 1e-4 {
		return 0, 0, false
	}

	maxLag := int(math.Round(maxLagSec * previewSampleRate))
	baseToIdx := int(math.Round((winStart - to.startSec) * previewSampleRate))
	loLag := max(-maxLag, -baseToIdx)
	hiLag := min(maxLag, len(to.samples)-winLen-baseToIdx)
	if loLag > hiLag {
		return 0, 0, false
	}

	corrAt := func(lag int) float64 {
		off := baseToIdx + lag
		var dot, refE float64
		for i := range winLen {
			a := float64(seg[i])
			b := float64(to.samples[off+i])
			dot += a * b
			refE += b * b
		}
		if refE < 1e-6 {
			return -1
		}
		return dot / math.Sqrt(segE*refE)
	}

	bestCorr = -2
	bestLag := 0
	for lag := loLag; lag <= hiLag; lag++ {
		c := corrAt(lag)
		if c > bestCorr {
			bestCorr = c
			bestLag = lag
		}
	}
	if bestCorr < atmosMinAlignCorr {
		return 0, bestCorr, false
	}
	// Parabolic sub-sample peak refinement for <0.1 ms accuracy.
	fracLag := float64(bestLag)
	if bestLag > loLag && bestLag < hiLag {
		cL := corrAt(bestLag - 1)
		cC := bestCorr
		cR := corrAt(bestLag + 1)
		if denom := cL - 2*cC + cR; math.Abs(denom) > 1e-9 {
			fracLag += 0.5 * (cL - cR) / denom
		}
	}
	return fracLag / previewSampleRate, bestCorr, true
}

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
//   - 0 when still buffering toward swapTrackSec + headroom,
//   - -1 when the live track has run past what the staged slot can catch up to
//     under backpressure (caller should fall back to re-activating at live pos).
func seamlessReadyState(toBaseSec, toBufferedSec, swapTrackSec, maxBackpressureSec, minHeadroomSec float64, toEOS bool) int {
	if minHeadroomSec <= 0 {
		minHeadroomSec = seamlessMinHeadroomSec
	}
	toEnd := toBaseSec + toBufferedSec
	if toEOS {
		if toEnd > swapTrackSec+0.05 {
			return 1
		}
		return -1
	}
	if toEnd >= swapTrackSec+minHeadroomSec {
		return 1
	}
	if maxBackpressureSec > 0 && toBufferedSec >= maxBackpressureSec-0.5 && toEnd < swapTrackSec+minHeadroomSec {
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

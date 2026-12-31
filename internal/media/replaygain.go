package media

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"amdl/internal/domain"
	"amdl/internal/jobs"
	"amdl/internal/logging"
	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
	flacpcm "github.com/tphakala/go-flac/pcm"
)

const (
	// replayGainTargetLUFS is the ReplayGain 2.0 (rsgain / foobar2000 / Navidrome)
	// reference loudness level (-18.0 LUFS).
	replayGainTargetLUFS = -18.0

	// bs1770AbsGateLUFS is the ITU-R BS.1770-4 absolute silence gating threshold.
	bs1770AbsGateLUFS = -70.0

	// bs1770RelGateLU is the ITU-R BS.1770-4 relative gating offset below the
	// ungated mean loudness (-10.0 LU).
	bs1770RelGateLU = -10.0

	// bs1770HistogramBins covers [-70.0, +5.0] LUFS at 0.075 LU resolution
	// (matching libebur128's fixed-size histogram), plus 1 overflow bin for
	// blocks above +5.0 LUFS.
	bs1770HistogramMinLUFS = -70.0
	bs1770HistogramMaxLUFS = 5.0
	bs1770HistogramBins    = 1000
)

var (
	// bs1770AbsGateEnergy is the linear weighted mean-square energy at -70.0 LUFS.
	bs1770AbsGateEnergy = math.Pow(10.0, (bs1770AbsGateLUFS+0.691)/10.0)
	// bs1770HistogramScale maps (lufs - min) into [0, bs1770HistogramBins).
	bs1770HistogramScale = float64(bs1770HistogramBins) / (bs1770HistogramMaxLUFS - bs1770HistogramMinLUFS)
)

// replayGainTags holds formatted ReplayGain 2.0 values for a single track.
type replayGainTags struct {
	TrackGain string
	TrackPeak string
	AlbumGain string
	AlbumPeak string
}

func (r replayGainTags) hasAny() bool {
	return r.TrackGain != "" || r.TrackPeak != "" || r.AlbumGain != "" || r.AlbumPeak != ""
}

// mp4CustomMap returns lowercase com.apple.iTunes freeform atom names for M4A
// (compatible with TagLib, Navidrome, and foobar2000).
func (r replayGainTags) mp4CustomMap() map[string]string {
	out := make(map[string]string, 4)
	if r.TrackGain != "" {
		out["replaygain_track_gain"] = r.TrackGain
	}
	if r.TrackPeak != "" {
		out["replaygain_track_peak"] = r.TrackPeak
	}
	if r.AlbumGain != "" {
		out["replaygain_album_gain"] = r.AlbumGain
	}
	if r.AlbumPeak != "" {
		out["replaygain_album_peak"] = r.AlbumPeak
	}
	return out
}

// flacTags returns uppercase Vorbis Comment ReplayGain 2.0 entries for FLAC.
func (r replayGainTags) flacTags() []flacTag {
	out := make([]flacTag, 0, 4)
	if r.TrackGain != "" {
		out = append(out, flacTag{Key: "REPLAYGAIN_TRACK_GAIN", Value: r.TrackGain})
	}
	if r.TrackPeak != "" {
		out = append(out, flacTag{Key: "REPLAYGAIN_TRACK_PEAK", Value: r.TrackPeak})
	}
	if r.AlbumGain != "" {
		out = append(out, flacTag{Key: "REPLAYGAIN_ALBUM_GAIN", Value: r.AlbumGain})
	}
	if r.AlbumPeak != "" {
		out = append(out, flacTag{Key: "REPLAYGAIN_ALBUM_PEAK", Value: r.AlbumPeak})
	}
	return out
}

func formatReplayGainDB(gainDB float64) string {
	if math.IsNaN(gainDB) || math.IsInf(gainDB, 0) {
		return ""
	}
	// Avoid "-0.00 dB" from negative floating-point zero or sub-half-cent rounding.
	if math.Abs(gainDB) < 0.005 {
		gainDB = 0
	}
	return fmt.Sprintf("%+.2f dB", gainDB)
}

func formatReplayGainPeak(peak float64) string {
	if peak <= 0 || math.IsNaN(peak) || math.IsInf(peak, 0) {
		return ""
	}
	return fmt.Sprintf("%.6f", peak)
}

func parseReplayGainDB(s string) (float64, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, false
	}
	lower := strings.ToLower(s)
	lower = strings.TrimSpace(strings.TrimSuffix(lower, "db"))
	v, err := strconv.ParseFloat(lower, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, false
	}
	return v, true
}

func parseReplayGainPeak(s string) (float64, bool) {
	v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0, false
	}
	return v, true
}

// isReplayGainStereoCodec reports whether codec is a stereo format eligible
// for ReplayGain tagging. Multichannel Dolby formats (Atmos E-AC-3 and AC-3)
// are excluded per ReplayGain / user preference while retaining container ludt.
func isReplayGainStereoCodec(codec string) bool {
	switch strings.ToLower(strings.TrimSpace(codec)) {
	case "alac", "flac", "aac", "aac-classic", "he", "xhe",
		"aac-binaural", "aac-downmix", "he-binaural", "he-downmix", "mp4a":
		return true
	default:
		return false
	}
}

// biquadCoeffs holds second-order IIR filter coefficients.
type biquadCoeffs struct {
	b0, b1, b2 float64
	a1, a2     float64
}

// kWeightingFilters builds the ITU-R BS.1770-4 two-stage K-weighting filters
// (high-shelf acoustic head model + RLB high-pass) using exact bilinear
// transform coefficients for sampleRate Hz (matching libebur128).
func kWeightingFilters(sampleRate int) (stage1, stage2 biquadCoeffs) {
	fs := float64(sampleRate)

	// Stage 1: pre-filter high-shelf.
	const (
		f0Stage1 = 1681.974450955533
		gStage1  = 3.999843853973347
		qStage1  = 0.7071752369554196
	)
	k1 := math.Tan(math.Pi * f0Stage1 / fs)
	vh := math.Pow(10.0, gStage1/20.0)
	vb := math.Pow(vh, 0.4996667741545416)
	a0Stage1 := 1.0 + k1/qStage1 + k1*k1
	stage1 = biquadCoeffs{
		b0: (vh + vb*k1/qStage1 + k1*k1) / a0Stage1,
		b1: 2.0 * (k1*k1 - vh) / a0Stage1,
		b2: (vh - vb*k1/qStage1 + k1*k1) / a0Stage1,
		a1: 2.0 * (k1*k1 - 1.0) / a0Stage1,
		a2: (1.0 - k1/qStage1 + k1*k1) / a0Stage1,
	}

	// Stage 2: RLB high-pass (b0=1, b1=-2, b2=1 per ITU-R BS.1770-4 / libebur128).
	const (
		f0Stage2 = 38.13547087602444
		qStage2  = 0.5003270373238773
	)
	k2 := math.Tan(math.Pi * f0Stage2 / fs)
	a0Stage2 := 1.0 + k2/qStage2 + k2*k2
	stage2 = biquadCoeffs{
		b0: 1.0,
		b1: -2.0,
		b2: 1.0,
		a1: 2.0 * (k2*k2 - 1.0) / a0Stage2,
		a2: (1.0 - k2/qStage2 + k2*k2) / a0Stage2,
	}
	return stage1, stage2
}

// loudnessHistogram accumulates ITU-R BS.1770-4 400 ms gating blocks in a
// fixed-size (~16 KiB) additive histogram so tracks of any duration can be
// combined for exact energy-integrated album loudness without retaining PCM.
type loudnessHistogram struct {
	counts    [bs1770HistogramBins + 1]uint64
	energySum [bs1770HistogramBins + 1]float64
	// Short-track fallback when total audio is shorter than one 400 ms block.
	fallbackEnergy  float64
	fallbackSamples uint64
}

func (h *loudnessHistogram) addBlock(energy float64) {
	if energy <= bs1770AbsGateEnergy || math.IsNaN(energy) || math.IsInf(energy, 0) {
		return
	}
	lufs := -0.691 + 10.0*math.Log10(energy)
	idx := int((lufs - bs1770HistogramMinLUFS) * bs1770HistogramScale)
	if idx < 0 {
		idx = 0
	} else if idx >= bs1770HistogramBins {
		idx = bs1770HistogramBins
	}
	h.counts[idx]++
	h.energySum[idx] += energy
}

func (h *loudnessHistogram) merge(other *loudnessHistogram) {
	if other == nil {
		return
	}
	for i := range h.counts {
		h.counts[i] += other.counts[i]
		h.energySum[i] += other.energySum[i]
	}
	h.fallbackEnergy += other.fallbackEnergy
	h.fallbackSamples += other.fallbackSamples
}

// integratedLUFS computes the ITU-R BS.1770-4 two-stage gated integrated
// loudness in LUFS. ok is false only for digital silence (no energy above gate).
func (h *loudnessHistogram) integratedLUFS() (float64, bool) {
	var totalCount uint64
	var totalEnergy float64
	for i := range h.counts {
		totalCount += h.counts[i]
		totalEnergy += h.energySum[i]
	}
	if totalCount == 0 {
		if h.fallbackSamples > 0 {
			mean := h.fallbackEnergy / float64(h.fallbackSamples)
			if mean > bs1770AbsGateEnergy {
				return -0.691 + 10.0*math.Log10(mean), true
			}
		}
		return 0, false
	}

	ungatedLUFS := -0.691 + 10.0*math.Log10(totalEnergy/float64(totalCount))
	relThreshLUFS := ungatedLUFS + bs1770RelGateLU

	startBin := int(math.Floor((relThreshLUFS - bs1770HistogramMinLUFS) * bs1770HistogramScale))
	if startBin < 0 {
		startBin = 0
	}
	if startBin > bs1770HistogramBins {
		startBin = bs1770HistogramBins
	}

	var gatedCount uint64
	var gatedEnergy float64
	for i := startBin; i < len(h.counts); i++ {
		c := h.counts[i]
		if c == 0 {
			continue
		}
		// Boundary bin: check the bin's own average loudness against relThreshLUFS.
		if i == startBin {
			binLUFS := -0.691 + 10.0*math.Log10(h.energySum[i]/float64(c))
			if binLUFS <= relThreshLUFS {
				continue
			}
		}
		gatedCount += c
		gatedEnergy += h.energySum[i]
	}
	if gatedCount == 0 {
		return ungatedLUFS, true
	}
	return -0.691 + 10.0*math.Log10(gatedEnergy/float64(gatedCount)), true
}

// loudnessMeter streams mono or stereo PCM through ITU-R BS.1770-4 K-weighting,
// 400 ms gating blocks (75% overlap / 100 ms hop), and sample peak tracking.
type loudnessMeter struct {
	sampleRate     int
	channels       int
	bitDepth       int
	bytesPerSample int
	invFullScale   float64
	stepSamples    int

	kw kWeightingStereoState

	subEnergy    [4]float64
	subPos       int
	subCount     int
	curSubEnergy float64
	curSubFrames int

	totalSamples uint64
	totalEnergy  float64
	peakAbs      float64
	hist         loudnessHistogram
}

func newLoudnessMeter(sampleRate, channels, bitDepth int) (*loudnessMeter, error) {
	if sampleRate < 8000 || sampleRate > 384000 {
		return nil, fmt.Errorf("replaygain: unsupported sample rate %d", sampleRate)
	}
	if channels < 1 || channels > 2 {
		return nil, fmt.Errorf("replaygain: unsupported channel count %d (stereo/mono only)", channels)
	}
	if bitDepth != 16 && bitDepth != 24 {
		return nil, fmt.Errorf("replaygain: unsupported bit depth %d", bitDepth)
	}
	stepSamples := sampleRate / 10
	if stepSamples < 1 {
		stepSamples = 1
	}
	invFullScale := 1.0 / float64(uint64(1)<<(bitDepth-1))
	return &loudnessMeter{
		sampleRate:     sampleRate,
		channels:       channels,
		bitDepth:       bitDepth,
		bytesPerSample: bitDepth / 8,
		invFullScale:   invFullScale,
		stepSamples:    stepSamples,
		kw:             newKWeightingStereoState(sampleRate, invFullScale),
	}, nil
}

func (m *loudnessMeter) commitSubBlock() {
	m.subEnergy[m.subPos] = m.curSubEnergy
	m.subPos = (m.subPos + 1) & 3
	m.subCount++
	if m.subCount >= 4 {
		blockE := m.subEnergy[0] + m.subEnergy[1] + m.subEnergy[2] + m.subEnergy[3]
		m.hist.addBlock(blockE / float64(m.stepSamples*4))
	}
	m.curSubEnergy = 0
	m.curSubFrames = 0
	m.kw.flushSubnormals()
}

// WriteInterleavedLE ingests packed signed little-endian PCM bytes matching
// the meter's channels and bitDepth (same layout fed to flacStreamWriter.md5).
func (m *loudnessMeter) WriteInterleavedLE(pcm []byte) {
	if m == nil || len(pcm) == 0 {
		return
	}
	frameBytes := m.channels * m.bytesPerSample
	frames := len(pcm) / frameBytes
	if frames == 0 {
		return
	}
	step := m.stepSamples
	peak := m.peakAbs
	totalE := m.totalEnergy

	var lbuf, rbuf [interleavedUnpackChunk]int32
	if m.channels == 2 {
		if m.bytesPerSample == 2 {
			for off := 0; off < frames; {
				chunk := min(interleavedUnpackChunk, min(frames-off, step-m.curSubFrames))
				byteBase := off * 4
				src := pcm[byteBase : byteBase+chunk*4]
				_ = src[chunk*4-1]
				for i := range chunk {
					b := i * 4
					lbuf[i] = int32(int16(uint16(src[b]) | uint16(src[b+1])<<8))
					rbuf[i] = int32(int16(uint16(src[b+2]) | uint16(src[b+3])<<8))
				}
				e, p := kWeightStereoPlanar(&m.kw, &lbuf[0], &rbuf[0], chunk)
				if p > peak {
					peak = p
				}
				m.curSubEnergy += e
				totalE += e
				m.curSubFrames += chunk
				off += chunk
				if m.curSubFrames == step {
					m.commitSubBlock()
				}
			}
		} else {
			for off := 0; off < frames; {
				chunk := min(interleavedUnpackChunk, min(frames-off, step-m.curSubFrames))
				byteBase := off * 6
				src := pcm[byteBase : byteBase+chunk*6]
				_ = src[chunk*6-1]
				for i := range chunk {
					b := i * 6
					lbuf[i] = int32(src[b]) | int32(src[b+1])<<8 | int32(int8(src[b+2]))<<16
					rbuf[i] = int32(src[b+3]) | int32(src[b+4])<<8 | int32(int8(src[b+5]))<<16
				}
				e, p := kWeightStereoPlanar(&m.kw, &lbuf[0], &rbuf[0], chunk)
				if p > peak {
					peak = p
				}
				m.curSubEnergy += e
				totalE += e
				m.curSubFrames += chunk
				off += chunk
				if m.curSubFrames == step {
					m.commitSubBlock()
				}
			}
		}
	} else {
		bps := m.bytesPerSample
		for off := 0; off < frames; {
			chunk := min(interleavedUnpackChunk, min(frames-off, step-m.curSubFrames))
			byteBase := off * bps
			src := pcm[byteBase : byteBase+chunk*bps]
			if bps == 2 {
				for i := range chunk {
					b := i * 2
					lbuf[i] = int32(int16(uint16(src[b]) | uint16(src[b+1])<<8))
				}
			} else {
				for i := range chunk {
					b := i * 3
					lbuf[i] = int32(src[b]) | int32(src[b+1])<<8 | int32(int8(src[b+2]))<<16
				}
			}
			e, p := kWeightMonoPlanar(&m.kw, &lbuf[0], chunk)
			if p > peak {
				peak = p
			}
			m.curSubEnergy += e
			totalE += e
			m.curSubFrames += chunk
			off += chunk
			if m.curSubFrames == step {
				m.commitSubBlock()
			}
		}
	}

	m.peakAbs = peak
	m.totalEnergy = totalE
	m.totalSamples += uint64(frames)
}

// WritePlanar ingests planar int32 PCM frames returned directly by ALACDecoder.
func (m *loudnessMeter) WritePlanar(chans [][]int32, n int) {
	if m == nil || n <= 0 || len(chans) < m.channels {
		return
	}
	step := m.stepSamples
	peak := m.peakAbs
	totalE := m.totalEnergy

	if m.channels == 2 {
		left, right := chans[0][:n], chans[1][:n]
		for off := 0; off < n; {
			chunk := min(n-off, step-m.curSubFrames)
			e, p := kWeightStereoPlanar(&m.kw, &left[off], &right[off], chunk)
			if p > peak {
				peak = p
			}
			m.curSubEnergy += e
			totalE += e
			m.curSubFrames += chunk
			off += chunk
			if m.curSubFrames == step {
				m.commitSubBlock()
			}
		}
	} else {
		ch0 := chans[0][:n]
		for off := 0; off < n; {
			chunk := min(n-off, step-m.curSubFrames)
			e, p := kWeightMonoPlanar(&m.kw, &ch0[off], chunk)
			if p > peak {
				peak = p
			}
			m.curSubEnergy += e
			totalE += e
			m.curSubFrames += chunk
			off += chunk
			if m.curSubFrames == step {
				m.commitSubBlock()
			}
		}
	}

	m.peakAbs = peak
	m.totalEnergy = totalE
	m.totalSamples += uint64(n)
}

// trackLoudness captures the per-track ReplayGain measurement and optional
// fixed-size BS.1770-4 histogram for exact album-level aggregation.
type trackLoudness struct {
	LUFS        float64
	Peak        float64
	DurationSec float64
	Hist        *loudnessHistogram
}

func (l trackLoudness) trackGainDB() float64 {
	return replayGainTargetLUFS - l.LUFS
}

func (l trackLoudness) toTrackTags() replayGainTags {
	return replayGainTags{
		TrackGain: formatReplayGainDB(l.trackGainDB()),
		TrackPeak: formatReplayGainPeak(l.Peak),
	}
}

// Result finalizes the meter and returns the track's integrated loudness,
// sample peak, duration, and BS.1770-4 histogram. ok is false for digital silence.
func (m *loudnessMeter) Result() (trackLoudness, bool) {
	if m == nil || m.totalSamples == 0 {
		return trackLoudness{}, false
	}
	histCopy := m.hist
	histCopy.fallbackEnergy = m.totalEnergy
	histCopy.fallbackSamples = m.totalSamples
	lufs, ok := histCopy.integratedLUFS()
	if !ok {
		return trackLoudness{}, false
	}
	return trackLoudness{
		LUFS:        lufs,
		Peak:        m.peakAbs * m.invFullScale,
		DurationSec: float64(m.totalSamples) / float64(m.sampleRate),
		Hist:        &histCopy,
	}, true
}

// takeResult finalizes the meter and transfers ownership of its histogram
// without copying (~16 KiB saved on stream finalize). Callers must not write
// to m afterwards.
func (m *loudnessMeter) takeResult() (trackLoudness, bool) {
	if m == nil || m.totalSamples == 0 {
		return trackLoudness{}, false
	}
	m.hist.fallbackEnergy = m.totalEnergy
	m.hist.fallbackSamples = m.totalSamples
	lufs, ok := m.hist.integratedLUFS()
	if !ok {
		return trackLoudness{}, false
	}
	return trackLoudness{
		LUFS:        lufs,
		Peak:        m.peakAbs * m.invFullScale,
		DurationSec: float64(m.totalSamples) / float64(m.sampleRate),
		Hist:        &m.hist,
	}, true
}

// trackLoudnessFromAppleLudt converts Apple Music's ISO/IEC 14496-12 ludt
// loudness metadata (tlou) into a ReplayGain track measurement using SamplePeak
// (falling back to Peak when SamplePeak is absent).
func trackLoudnessFromAppleLudt(l *ammp4.Loudness, durationSec float64) (trackLoudness, bool) {
	if l == nil || l.LKFS == 0 {
		return trackLoudness{}, false
	}
	peak := l.SamplePeak
	if peak <= 0 {
		peak = l.Peak
	}
	return trackLoudness{
		LUFS:        l.LKFS,
		Peak:        peak,
		DurationSec: durationSec,
	}, true
}

// computeAlbumReplayGain aggregates per-track measurements into an album-level
// ReplayGain 2.0 gain (dB relative to -18 LUFS) and peak.
//
// When every stereo track carries a PCM BS.1770-4 histogram (lossless ALAC/FLAC
// albums), the merged histogram produces exact EBU R128 integrated album
// loudness. For lossy stereo or mixed-codec albums without full PCM histograms,
// duration-weighted linear energy integration with BS.1770's -10 LU relative
// gate approximates integrated album loudness accurately (avoiding Apple's
// alou=max(tlou) bias).
func computeAlbumReplayGain(tracks []trackLoudness) (albumGainDB, albumPeak float64, ok bool) {
	if len(tracks) == 0 {
		return 0, 0, false
	}
	if len(tracks) == 1 {
		t := tracks[0]
		if t.LUFS <= bs1770AbsGateLUFS || math.IsNaN(t.LUFS) || math.IsInf(t.LUFS, 0) {
			return 0, 0, false
		}
		peak := t.Peak
		if math.IsNaN(peak) || math.IsInf(peak, 0) || peak < 0 {
			peak = 0
		}
		return t.trackGainDB(), peak, true
	}

	allHist := true
	for _, t := range tracks {
		if t.Peak > albumPeak {
			albumPeak = t.Peak
		}
		if t.Hist == nil {
			allHist = false
		}
	}

	if allHist {
		var merged loudnessHistogram
		for _, t := range tracks {
			merged.merge(t.Hist)
		}
		if albumLUFS, valid := merged.integratedLUFS(); valid {
			return replayGainTargetLUFS - albumLUFS, albumPeak, true
		}
	}

	// Duration-weighted linear energy integration with -10 LU relative gate.
	var (
		totalWeight float64
		totalEnergy float64
	)
	type weightedTrack struct {
		lufs   float64
		energy float64
		weight float64
	}
	valid := make([]weightedTrack, 0, len(tracks))
	for _, t := range tracks {
		if t.LUFS <= bs1770AbsGateLUFS || math.IsNaN(t.LUFS) || math.IsInf(t.LUFS, 0) {
			continue
		}
		w := t.DurationSec
		if w <= 0 {
			w = 1.0
		}
		e := math.Pow(10.0, (t.LUFS+0.691)/10.0)
		valid = append(valid, weightedTrack{lufs: t.LUFS, energy: e, weight: w})
		totalWeight += w
		totalEnergy += w * e
	}
	if totalWeight == 0 || totalEnergy <= 0 {
		return 0, 0, false
	}
	ungatedLUFS := -0.691 + 10.0*math.Log10(totalEnergy/totalWeight)
	relThresh := ungatedLUFS + bs1770RelGateLU

	var gatedWeight, gatedEnergy float64
	for _, vt := range valid {
		if vt.lufs > relThresh {
			gatedWeight += vt.weight
			gatedEnergy += vt.weight * vt.energy
		}
	}
	if gatedWeight > 0 && gatedEnergy > 0 {
		albumLUFS := -0.691 + 10.0*math.Log10(gatedEnergy/gatedWeight)
		return replayGainTargetLUFS - albumLUFS, albumPeak, true
	}
	return replayGainTargetLUFS - ungatedLUFS, albumPeak, true
}

const (
	alacLoudnessMinPacketsPerWorker = 4
	alacLoudnessMaxBatchPackets     = 64
)

var activeALACLoudnessCompute atomic.Int32

type alacLoudnessWorker struct {
	dec     *ammp4.ALACDecoder
	rgSlice loudnessSliceMeter
	err     error
	errIdx  int
}

// alacLoudnessAnalyzer decodes ALAC packet batches into planar PCM and runs
// BS.1770-4 K-weighting loudness measurement. Large batches run parallel
// overlap-warmed decode + SIMD filtering across CPU cores without buffering
// whole-chunk planar PCM, falling back to sequential metering on irregular
// mid-stream packet sizes.
type alacLoudnessAnalyzer struct {
	params   ammp4.ALACParams
	channels int
	workers  int
	meter    *loudnessMeter
	seqDec   *ammp4.ALACDecoder
	pool     []alacLoudnessWorker
}

func newALACLoudnessAnalyzer(params ammp4.ALACParams, sampleRate, requestedWorkers int) (*alacLoudnessAnalyzer, error) {
	if params.Channels < 1 || params.Channels > 2 {
		return nil, fmt.Errorf("replaygain: unsupported ALAC channel count %d", params.Channels)
	}
	meter, err := newLoudnessMeter(sampleRate, int(params.Channels), int(params.SampleSize))
	if err != nil {
		return nil, err
	}
	seqDec, err := ammp4.NewALACDecoder(params)
	if err != nil {
		return nil, fmt.Errorf("init ALAC decoder: %w", err)
	}
	return &alacLoudnessAnalyzer{
		params:   params,
		channels: int(params.Channels),
		workers:  requestedWorkers,
		meter:    meter,
		seqDec:   seqDec,
	}, nil
}

func (a *alacLoudnessAnalyzer) WritePackets(ctx context.Context, packets [][]byte) error {
	for off := 0; off < len(packets); off += alacLoudnessMaxBatchPackets {
		end := min(off+alacLoudnessMaxBatchPackets, len(packets))
		if err := a.writeChunk(ctx, packets[off:end], off); err != nil {
			return err
		}
	}
	return nil
}

func (a *alacLoudnessAnalyzer) writeChunk(ctx context.Context, packets [][]byte, baseIdx int) error {
	if len(packets) == 0 {
		return nil
	}
	hasEmpty := false
	for _, pkt := range packets {
		if len(pkt) == 0 {
			hasEmpty = true
			break
		}
	}
	if hasEmpty {
		compact := make([][]byte, 0, len(packets))
		for _, pkt := range packets {
			if len(pkt) > 0 {
				compact = append(compact, pkt)
			}
		}
		packets = compact
		if len(packets) == 0 {
			return nil
		}
	}

	active := int(activeALACLoudnessCompute.Add(1))
	defer activeALACLoudnessCompute.Add(-1)

	maxW := resolveALACMaxWorkers(a.workers)
	numWorkers := 1
	if maxW > 1 && len(packets) >= alacLoudnessMinPacketsPerWorker*2 {
		budget := maxW
		if active > 1 {
			budget = max(1, maxW/active)
		}
		numWorkers = min(budget, len(packets)/alacLoudnessMinPacketsPerWorker)
		if numWorkers < 1 {
			numWorkers = 1
		}
	}

	runSequential := func() error {
		for i, pkt := range packets {
			if i&31 == 0 && ctx != nil {
				if err := ctx.Err(); err != nil {
					return err
				}
			}
			chans, n, err := decodeALACPacketWithFallback(a.seqDec, a.params, pkt)
			if err != nil {
				return fmt.Errorf("decode ALAC packet %d: %w", baseIdx+i, err)
			}
			a.meter.WritePlanar(chans, n)
		}
		return nil
	}

	if numWorkers <= 1 {
		return runSequential()
	}

	if len(a.pool) < numWorkers {
		prev := len(a.pool)
		grown := make([]alacLoudnessWorker, numWorkers)
		copy(grown, a.pool)
		for i := prev; i < numWorkers; i++ {
			dec, err := ammp4.NewALACDecoder(a.params)
			if err != nil {
				return fmt.Errorf("init ALAC worker decoder: %w", err)
			}
			grown[i] = alacLoudnessWorker{dec: dec}
		}
		a.pool = grown
	}

	expectedPktSamples := int(a.params.MaxSamplesPerFrame)
	if expectedPktSamples <= 0 {
		expectedPktSamples = flacEncoderBlockSize
	}
	warmupPkts := loudnessWarmupPackets(a.meter.sampleRate, expectedPktSamples)
	baseCurSubFrames := a.meter.curSubFrames
	step := a.meter.stepSamples

	base := len(packets) / numWorkers
	rem := len(packets) % numWorkers
	for worker := range numWorkers {
		start := worker*base + min(worker, rem)
		expOffset := (baseCurSubFrames + start*expectedPktSamples) % step
		a.pool[worker].rgSlice.prepare(a.meter, expOffset, worker == 0)
	}

	runWorker := func(workerIdx, start, end int) {
		w := &a.pool[workerIdx]
		w.err = nil
		w.errIdx = 0
		if workerIdx > 0 && warmupPkts > 0 {
			wStart := max(0, start-warmupPkts)
			for i := wStart; i < start; i++ {
				if ctx != nil {
					if err := ctx.Err(); err != nil {
						w.err = err
						w.errIdx = baseIdx + i
						return
					}
				}
				chans, n, err := decodeALACPacketWithFallback(w.dec, a.params, packets[i])
				if err != nil {
					w.err = err
					w.errIdx = baseIdx + i
					return
				}
				w.rgSlice.WarmupPlanar(chans, n)
			}
		}
		for i := start; i < end; i++ {
			if (i-start)&15 == 0 && ctx != nil {
				if err := ctx.Err(); err != nil {
					w.err = err
					w.errIdx = baseIdx + i
					return
				}
			}
			chans, n, err := decodeALACPacketWithFallback(w.dec, a.params, packets[i])
			if err != nil {
				w.err = err
				w.errIdx = baseIdx + i
				return
			}
			if n > 0 {
				w.rgSlice.WritePlanar(chans, n)
			}
		}
	}

	var wg sync.WaitGroup
	wg.Add(numWorkers - 1)
	for worker := 1; worker < numWorkers; worker++ {
		start := worker*base + min(worker, rem)
		end := start + base
		if worker < rem {
			end++
		}
		go func(worker, start, end int) {
			defer wg.Done()
			runWorker(worker, start, end)
		}(worker, start, end)
	}

	end0 := base
	if rem > 0 {
		end0++
	}
	runWorker(0, 0, end0)
	wg.Wait()

	for worker := range numWorkers {
		w := &a.pool[worker]
		if w.err != nil {
			if errors.Is(w.err, context.Canceled) || errors.Is(w.err, context.DeadlineExceeded) {
				return w.err
			}
			return fmt.Errorf("decode ALAC packet %d: %w", w.errIdx, w.err)
		}
	}

	if a.meter.canMergeSlices(numWorkers, func(i int) *loudnessSliceMeter { return &a.pool[i].rgSlice }) {
		for worker := range numWorkers {
			a.meter.mergeSlice(&a.pool[worker].rgSlice, worker == numWorkers-1)
		}
		return nil
	}
	return runSequential()
}

func (a *alacLoudnessAnalyzer) Result() (trackLoudness, bool) {
	if a == nil || a.meter == nil {
		return trackLoudness{}, false
	}
	return a.meter.Result()
}

// alacLoudnessObserver implements ammp4.DecodedALACSampleHandler (extending
// ammp4.SampleStreamHandler) so progressive ALAC M4A downloads reuse the PCM
// decoded during inline ALAC verification to measure ITU-R BS.1770-4 loudness
// in a single pass, avoiding both a second ALAC decode and a post-download
// file re-read.
type alacLoudnessObserver struct {
	workers  int
	analyzer *alacLoudnessAnalyzer
	failed   bool
}

var _ ammp4.DecodedALACSampleHandler = (*alacLoudnessObserver)(nil)

// sampleOnlyObserver exposes only ammp4.SampleStreamHandler (hiding
// DecodedALACSampleHandler) so callers with verifyInline=false keep ReplayGain
// measurement non-fatal on corrupt ALAC packets instead of failing the mux
// inside upstream's fused verify+decode path.
type sampleOnlyObserver struct {
	o *alacLoudnessObserver
}

func (s sampleOnlyObserver) OnInit(info ammp4.SampleStreamInfo) error {
	return s.o.OnInit(info)
}

func (s sampleOnlyObserver) OnSamples(ctx context.Context, samples [][]byte, sampleIndex int) error {
	return s.o.OnSamples(ctx, samples, sampleIndex)
}

func newALACLoudnessObserver(workers int) *alacLoudnessObserver {
	return &alacLoudnessObserver{workers: workers}
}

func (o *alacLoudnessObserver) OnInit(info ammp4.SampleStreamInfo) error {
	if info.Codec != "alac" || info.ALAC == nil {
		return nil
	}
	params := *info.ALAC
	if params.Channels < 1 || params.Channels > 2 {
		return nil
	}
	sampleRate := int(info.ALACSampleRate)
	if sampleRate <= 0 {
		sampleRate = int(info.Timescale)
	}
	if sampleRate <= 0 {
		sampleRate = int(params.SampleRate)
	}
	if sampleRate <= 0 {
		o.failed = true
		return nil
	}
	a, err := newALACLoudnessAnalyzer(params, sampleRate, o.workers)
	if err != nil {
		o.failed = true
		return nil
	}
	o.analyzer = a
	return nil
}

func (o *alacLoudnessObserver) OnDecodedALAC(ctx context.Context, channels [][]int32, sampleCount int, sampleIndex int) error {
	if o.failed || o.analyzer == nil || sampleCount <= 0 {
		return nil
	}
	if sampleIndex&31 == 0 && ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	if len(channels) < o.analyzer.meter.channels {
		o.failed = true
		o.analyzer = nil
		return nil
	}
	o.analyzer.meter.WritePlanar(channels, sampleCount)
	return nil
}

func (o *alacLoudnessObserver) OnSamples(ctx context.Context, samples [][]byte, _ int) error {
	if o.failed || o.analyzer == nil || len(samples) == 0 {
		return nil
	}
	if err := o.analyzer.WritePackets(ctx, samples); err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		// Keep ReplayGain measurement non-fatal to progressive M4A output on
		// corrupt ALAC packets so the download itself still commits cleanly.
		o.failed = true
		o.analyzer = nil
		return nil
	}
	return nil
}

func (o *alacLoudnessObserver) Result() (trackLoudness, bool) {
	if o.failed || o.analyzer == nil {
		return trackLoudness{}, false
	}
	return o.analyzer.Result()
}

// analyzeALACFileLoudness decodes a progressive ALAC .m4a file in pure Go via
// amcore-hiro-go/mp4.ALACDecoder and measures its BS.1770-4 loudness and peak.
func analyzeALACFileLoudness(ctx context.Context, path string) (trackLoudness, bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return trackLoudness{}, false, err
	}
	defer f.Close()
	stat, err := f.Stat()
	if err != nil {
		return trackLoudness{}, false, err
	}
	return analyzeALACReaderLoudness(ctx, f, stat.Size(), 0)
}

// analyzeALACReaderLoudness decodes an already-open progressive ALAC .m4a file
// handle without reopening the path.
func analyzeALACReaderLoudness(ctx context.Context, f *os.File, size int64, fallbackSampleRate int) (trackLoudness, bool, error) {
	layout, err := ammp4.InspectMP4Layout(f, size)
	if err != nil {
		return trackLoudness{}, false, fmt.Errorf("inspect ALAC layout: %w", err)
	}
	var audioTrack *ammp4.SoundTrackInfo
	for i := range layout.Tracks {
		if layout.Tracks[i].Format == "alac" && layout.Tracks[i].ALAC != nil {
			audioTrack = &layout.Tracks[i]
			break
		}
	}
	if audioTrack == nil {
		return trackLoudness{}, false, nil
	}
	params := *audioTrack.ALAC
	if params.Channels < 1 || params.Channels > 2 {
		return trackLoudness{}, false, nil
	}
	sampleRate := int(params.SampleRate)
	if sampleRate <= 0 {
		sampleRate = fallbackSampleRate
	}
	if sampleRate <= 0 {
		if info, probeErr := ammp4.ProbeAudioInfo(f, size); probeErr == nil && info.SampleRate > 0 {
			sampleRate = info.SampleRate
		}
	}
	if sampleRate <= 0 {
		return trackLoudness{}, false, errors.New("replaygain: ALAC track reports no sample rate")
	}
	analyzer, err := newALACLoudnessAnalyzer(params, sampleRate, 0)
	if err != nil {
		return trackLoudness{}, false, err
	}

	win := &seqWindowReader{r: f, buf: make([]byte, progressiveMuxWriteBufSize)}
	var pktScratch []byte
	var batchBuf []byte
	batchLens := make([]int, 0, alacLoudnessMaxBatchPackets)
	batchPkts := make([][]byte, 0, alacLoudnessMaxBatchPackets)
	flushBatch := func() error {
		if len(batchLens) == 0 {
			return nil
		}
		batchPkts = batchPkts[:0]
		off := 0
		for _, sz := range batchLens {
			batchPkts = append(batchPkts, batchBuf[off:off+sz])
			off += sz
		}
		err := analyzer.WritePackets(ctx, batchPkts)
		batchBuf = batchBuf[:0]
		batchLens = batchLens[:0]
		return err
	}

	for i, loc := range audioTrack.Samples {
		if i&31 == 0 && ctx != nil {
			if err := ctx.Err(); err != nil {
				return trackLoudness{}, false, err
			}
		}
		if loc.Size == 0 {
			continue
		}
		pkt, err := win.readPacket(loc.Offset, int(loc.Size), &pktScratch)
		if err != nil {
			return trackLoudness{}, false, fmt.Errorf("read ALAC packet %d: %w", i, err)
		}
		batchBuf = append(batchBuf, pkt...)
		batchLens = append(batchLens, len(pkt))
		if len(batchLens) >= alacLoudnessMaxBatchPackets {
			if err := flushBatch(); err != nil {
				return trackLoudness{}, false, err
			}
		}
	}
	if err := flushBatch(); err != nil {
		return trackLoudness{}, false, err
	}
	res, ok := analyzer.Result()
	return res, ok, nil
}

// analyzeFLACFileLoudness decodes an existing native .flac file in pure Go via
// go-flac/pcm.NewDecoder and measures its BS.1770-4 loudness and sample peak.
func analyzeFLACFileLoudness(ctx context.Context, path string) (trackLoudness, bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return trackLoudness{}, false, err
	}
	defer f.Close()
	return analyzeFLACReaderLoudness(ctx, f)
}

func analyzeFLACReaderLoudness(ctx context.Context, r io.Reader) (trackLoudness, bool, error) {
	dec, err := flacpcm.NewDecoder(r)
	if err != nil {
		return trackLoudness{}, false, fmt.Errorf("init FLAC decoder: %w", err)
	}

	info := dec.Info()
	if info.Channels < 1 || info.Channels > 2 {
		return trackLoudness{}, false, nil
	}
	meter, err := newLoudnessMeter(info.SampleRate, info.Channels, info.BitDepth)
	if err != nil {
		return trackLoudness{}, false, err
	}
	buf := make([]byte, 64<<10)
	var leftover []byte
	frameBytes := info.Channels * (info.BitDepth / 8)
	for i := 0; ; i++ {
		if i&15 == 0 && ctx != nil {
			if err := ctx.Err(); err != nil {
				return trackLoudness{}, false, err
			}
		}
		n, readErr := dec.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			if len(leftover) > 0 {
				leftover = append(leftover, chunk...)
				aligned := (len(leftover) / frameBytes) * frameBytes
				if aligned > 0 {
					meter.WriteInterleavedLE(leftover[:aligned])
				}
				rem := len(leftover) - aligned
				if rem > 0 {
					copy(leftover[:rem], leftover[aligned:])
					leftover = leftover[:rem]
				} else {
					leftover = leftover[:0]
				}
			} else {
				aligned := (len(chunk) / frameBytes) * frameBytes
				if aligned > 0 {
					meter.WriteInterleavedLE(chunk[:aligned])
				}
				if aligned < len(chunk) {
					leftover = append(leftover[:0], chunk[aligned:]...)
				}
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			return trackLoudness{}, false, fmt.Errorf("decode FLAC PCM: %w", readErr)
		}
	}
	res, ok := meter.Result()
	return res, ok, nil
}

// analyzeExistingOutputLoudness inspects a previously committed audio track on
// disk (e.g. a skipped_existing track during an album retry) and extracts its
// loudness measurement for album-gain aggregation: exact PCM EBU R128 for
// lossless stereo (FLAC / ALAC), or container ludt / existing ReplayGain tags
// for lossy stereo M4A. Multichannel Dolby tracks return ok=false.
func analyzeExistingOutputLoudness(ctx context.Context, path string, durationMS int) (trackLoudness, bool, error) {
	unlock, err := processOutputLocks.acquireContext(ctx, path)
	if err != nil {
		return trackLoudness{}, false, err
	}
	defer unlock()
	if isFLACFilePath(path) {
		return analyzeFLACFileLoudness(ctx, path)
	}
	f, err := os.Open(path)
	if err != nil {
		return trackLoudness{}, false, err
	}
	defer f.Close()
	// Check for fLaC magic on the already-open handle (ReadAt leaves offset at 0)
	// so misnamed FLAC files do not reopen the path.
	var magic [4]byte
	if _, err := f.ReadAt(magic[:], 0); err == nil && string(magic[:]) == "fLaC" {
		return analyzeFLACReaderLoudness(ctx, f)
	}
	stat, err := f.Stat()
	if err != nil {
		return trackLoudness{}, false, err
	}
	info, probeErr := ammp4.ProbeAudioInfo(f, stat.Size())
	if probeErr != nil {
		return trackLoudness{}, false, probeErr
	}
	if !isReplayGainStereoCodec(info.Codec) {
		return trackLoudness{}, false, nil
	}
	if info.Codec == "alac" {
		return analyzeALACReaderLoudness(ctx, f, stat.Size(), info.SampleRate)
	}

	durSec := float64(durationMS) / 1000.0
	if l, ok := ammp4.ReadLoudnessAt(f, stat.Size()); ok {
		tl, valid := trackLoudnessFromAppleLudt(&l, durSec)
		return tl, valid, nil
	}
	// Fallback: read previously written ReplayGain track tags from ilst if ludt was absent.
	tags, tagErr := ammp4.ReadTags(f, stat.Size())
	if tagErr != nil {
		return trackLoudness{}, false, nil
	}
	var gainStr, peakStr string
	for k, v := range tags.Custom {
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "replaygain_track_gain":
			gainStr = v
		case "replaygain_track_peak":
			peakStr = v
		}
	}
	gainDB, ok := parseReplayGainDB(gainStr)
	if !ok {
		return trackLoudness{}, false, nil
	}
	peak, _ := parseReplayGainPeak(peakStr)
	return trackLoudness{
		LUFS:        replayGainTargetLUFS - gainDB,
		Peak:        peak,
		DurationSec: durSec,
	}, true, nil
}

// albumTrackReplayGain records one track's path and loudness state during an
// album download so album-level ReplayGain can be aggregated once the album
// finishes without re-decoding tracks downloaded in the same run.
type albumTrackReplayGain struct {
	path            string
	codec           string
	durationMS      int
	loudness        *trackLoudness
	newlyDownloaded bool
	headFaststart   bool
}

type albumReplayGainCollector struct {
	mu     sync.Mutex
	byPath map[string]albumTrackReplayGain
	order  []string
}

func newAlbumReplayGainCollector() *albumReplayGainCollector {
	return &albumReplayGainCollector{
		byPath: make(map[string]albumTrackReplayGain),
	}
}

func (c *albumReplayGainCollector) recordDownloaded(path, codec string, durationMS int, l *trackLoudness) {
	c.recordDownloadedWithLayout(path, codec, durationMS, l, false)
}

func (c *albumReplayGainCollector) recordDownloadedWithLayout(path, codec string, durationMS int, l *trackLoudness, headFaststart bool) {
	if c == nil || path == "" {
		return
	}
	key := filepath.Clean(domain.AbsolutePath(path))
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, exists := c.byPath[key]; !exists {
		c.order = append(c.order, key)
	}
	var cp *trackLoudness
	if l != nil {
		v := *l
		cp = &v
	}
	c.byPath[key] = albumTrackReplayGain{
		path:            key,
		codec:           codec,
		durationMS:      durationMS,
		loudness:        cp,
		newlyDownloaded: true,
		headFaststart:   headFaststart,
	}
}

func (c *albumReplayGainCollector) recordSkipped(path, codec string, durationMS int) {
	if c == nil || path == "" {
		return
	}
	key := filepath.Clean(domain.AbsolutePath(path))
	c.mu.Lock()
	defer c.mu.Unlock()
	if existing, exists := c.byPath[key]; exists && existing.newlyDownloaded {
		return
	}
	if _, exists := c.byPath[key]; !exists {
		c.order = append(c.order, key)
	}
	c.byPath[key] = albumTrackReplayGain{
		path:            key,
		codec:           codec,
		durationMS:      durationMS,
		newlyDownloaded: false,
	}
}

func (c *albumReplayGainCollector) lookup(path string) (albumTrackReplayGain, bool) {
	if c == nil || path == "" {
		return albumTrackReplayGain{}, false
	}
	key := filepath.Clean(domain.AbsolutePath(path))
	c.mu.Lock()
	defer c.mu.Unlock()
	rec, ok := c.byPath[key]
	return rec, ok
}

func (c *albumReplayGainCollector) snapshot() []albumTrackReplayGain {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]albumTrackReplayGain, 0, len(c.order))
	for _, k := range c.order {
		out = append(out, c.byPath[k])
	}
	return out
}

type recordFilesReader interface {
	ListRecordFiles(ctx context.Context, kind domain.ResourceKind, id string) ([]domain.File, error)
}

// finalizeAlbumReplayGain computes and writes album-level ReplayGain 2.0 tags
// across every completed stereo slot of an album record run. Slots that still
// have pending/failed/given_up tracks are left with track-only tags until a
// subsequent retry completes the album.
func (d *Downloader) finalizeAlbumReplayGain(ctx context.Context, job domain.Job, resolved resolvedCollection, record jobs.RecordReporter) {
	if d == nil || d.albumRG == nil || ctx.Err() != nil {
		return
	}
	reader, ok := record.(recordFilesReader)
	if !ok {
		d.finalizeOneOffAlbumReplayGain(ctx)
		return
	}
	files, err := reader.ListRecordFiles(ctx, domain.ResourceAlbum, job.ResourceID)
	if err != nil {
		logging.FromContext(ctx, d.logger).Warn("replaygain: list album files failed; skipping album gain",
			"job_id", job.ID, "album_id", job.ResourceID, "error", err)
		return
	}
	durationBySong := make(map[string]int, len(resolved.Tracks))
	for _, s := range resolved.Tracks {
		if s.ID != "" {
			durationBySong[s.ID] = s.DurationInMillis
		}
	}

	// Group album files by slot (main vs extra quality slot).
	bySlot := make(map[string][]domain.File)
	var slotOrder []string
	for _, f := range files {
		if _, exists := bySlot[f.Slot]; !exists {
			slotOrder = append(slotOrder, f.Slot)
		}
		bySlot[f.Slot] = append(bySlot[f.Slot], f)
	}

	backend := d.backend()
	log := logging.FromContext(ctx, d.logger)
	for _, slot := range slotOrder {
		slotFiles := bySlot[slot]
		complete := true
		anyNewStereo := false
		type targetFile struct {
			absPath    string
			codec      string
			durationMS int
			rec        *albumTrackReplayGain
		}
		var targets []targetFile
		for _, f := range slotFiles {
			switch f.AudioState {
			case domain.AudioDone:
				if f.Path == "" {
					complete = false
					continue
				}
				absPath := filepath.Clean(domain.ResolveStoredPath(d.cfg.Download.DownloadsDir, f.Path))
				rec, hasRec := d.albumRG.lookup(absPath)
				codec := f.Codec
				if codec == "" && hasRec {
					codec = rec.codec
				}
				if codec != "" && !isReplayGainStereoCodec(codec) {
					continue
				}
				durMS := durationBySong[f.SongID]
				if durMS == 0 && hasRec {
					durMS = rec.durationMS
				}
				if hasRec && rec.newlyDownloaded {
					anyNewStereo = true
				}
				var recPtr *albumTrackReplayGain
				if hasRec {
					cp := rec
					recPtr = &cp
				}
				targets = append(targets, targetFile{
					absPath:    absPath,
					codec:      codec,
					durationMS: durMS,
					rec:        recPtr,
				})
			case domain.AudioUnavailable:
				// Unavailable tracks are permanently absent and do not block album gain.
			default:
				complete = false
			}
		}
		if !complete || !anyNewStereo || len(targets) == 0 {
			continue
		}

		type measuredTarget struct {
			absPath         string
			loudness        trackLoudness
			needsTrackPatch bool
			knownFaststart  bool
		}
		var measured []measuredTarget
		var measurements []trackLoudness
		for _, tf := range targets {
			if ctx.Err() != nil {
				return
			}
			if tf.rec != nil && tf.rec.loudness != nil {
				measured = append(measured, measuredTarget{
					absPath:        tf.absPath,
					loudness:       *tf.rec.loudness,
					knownFaststart: tf.rec.headFaststart,
				})
				measurements = append(measurements, *tf.rec.loudness)
				continue
			}
			// Previously completed or skipped_existing track: analyze from disk.
			if d.cfg.Simulate.Enabled {
				l := simulatedTrackLoudness(tf.absPath, tf.durationMS)
				measured = append(measured, measuredTarget{absPath: tf.absPath, loudness: l, needsTrackPatch: true})
				measurements = append(measurements, l)
				continue
			}
			l, valid, aerr := analyzeExistingOutputLoudness(ctx, tf.absPath, tf.durationMS)
			if aerr != nil {
				log.Warn("replaygain: analyze existing album track failed",
					"job_id", job.ID, "slot", slot, "path", tf.absPath, "error", aerr)
				continue
			}
			if !valid {
				continue
			}
			measured = append(measured, measuredTarget{absPath: tf.absPath, loudness: l, needsTrackPatch: true})
			measurements = append(measurements, l)
		}

		albumGainDB, albumPeak, ok := computeAlbumReplayGain(measurements)
		if !ok {
			continue
		}
		albumGainStr := formatReplayGainDB(albumGainDB)
		albumPeakStr := formatReplayGainPeak(albumPeak)
		span := logging.BeginPerfSpan(ctx, d.logger, "replaygain_album_patch", "slot", slot, "tracks", len(measured))
		fastPatcher, hasFastPatcher := backend.(interface {
			patchReplayGainFast(context.Context, string, replayGainTags, bool, bool) error
		})
		for _, mt := range measured {
			if ctx.Err() != nil {
				span.End("err", ctx.Err().Error())
				return
			}
			rg := replayGainTags{
				AlbumGain: albumGainStr,
				AlbumPeak: albumPeakStr,
			}
			if mt.needsTrackPatch {
				rg.TrackGain = formatReplayGainDB(mt.loudness.trackGainDB())
				rg.TrackPeak = formatReplayGainPeak(mt.loudness.Peak)
			}
			var patchErr error
			if hasFastPatcher {
				// Per-file lock inside patchReplayGainFast serializes both
				// orphan .part sweeping and in-place metadata edits without
				// risking multi-track lock-order deadlocks.
				patchErr = fastPatcher.patchReplayGainFast(ctx, mt.absPath, rg, mt.knownFaststart, false)
			} else {
				patchErr = backend.patchReplayGain(ctx, mt.absPath, rg)
			}
			if patchErr != nil {
				log.Warn("replaygain: patch album tags failed",
					"job_id", job.ID, "slot", slot, "path", mt.absPath, "error", patchErr)
			}
		}
		span.End()
	}
}

// finalizeOneOffAlbumReplayGain computes and writes album-level ReplayGain tags
// for a non-record one-off album download (processJob).
func (d *Downloader) finalizeOneOffAlbumReplayGain(ctx context.Context) {
	if d == nil || d.albumRG == nil || ctx.Err() != nil {
		return
	}
	records := d.albumRG.snapshot()
	if len(records) == 0 {
		return
	}
	anyNewStereo := false
	for _, r := range records {
		if r.newlyDownloaded && isReplayGainStereoCodec(r.codec) {
			anyNewStereo = true
			break
		}
	}
	if !anyNewStereo {
		return
	}

	type measuredTarget struct {
		absPath         string
		loudness        trackLoudness
		needsTrackPatch bool
		knownFaststart  bool
	}
	var measured []measuredTarget
	var measurements []trackLoudness
	log := logging.FromContext(ctx, d.logger)
	for _, r := range records {
		if ctx.Err() != nil {
			return
		}
		if r.codec != "" && !isReplayGainStereoCodec(r.codec) {
			continue
		}
		if r.loudness != nil {
			measured = append(measured, measuredTarget{absPath: r.path, loudness: *r.loudness, knownFaststart: r.headFaststart})
			measurements = append(measurements, *r.loudness)
			continue
		}
		if d.cfg.Simulate.Enabled {
			l := simulatedTrackLoudness(r.path, r.durationMS)
			measured = append(measured, measuredTarget{absPath: r.path, loudness: l, needsTrackPatch: true})
			measurements = append(measurements, l)
			continue
		}
		l, valid, err := analyzeExistingOutputLoudness(ctx, r.path, r.durationMS)
		if err != nil {
			log.Warn("replaygain: analyze existing album track failed", "path", r.path, "error", err)
			continue
		}
		if !valid {
			continue
		}
		measured = append(measured, measuredTarget{absPath: r.path, loudness: l, needsTrackPatch: true})
		measurements = append(measurements, l)
	}
	albumGainDB, albumPeak, ok := computeAlbumReplayGain(measurements)
	if !ok {
		return
	}
	albumGainStr := formatReplayGainDB(albumGainDB)
	albumPeakStr := formatReplayGainPeak(albumPeak)
	backend := d.backend()
	fastPatcher, hasFastPatcher := backend.(interface {
		patchReplayGainFast(context.Context, string, replayGainTags, bool, bool) error
	})
	for _, mt := range measured {
		if ctx.Err() != nil {
			return
		}
		rg := replayGainTags{
			AlbumGain: albumGainStr,
			AlbumPeak: albumPeakStr,
		}
		if mt.needsTrackPatch {
			rg.TrackGain = formatReplayGainDB(mt.loudness.trackGainDB())
			rg.TrackPeak = formatReplayGainPeak(mt.loudness.Peak)
		}
		var patchErr error
		if hasFastPatcher {
			patchErr = fastPatcher.patchReplayGainFast(ctx, mt.absPath, rg, mt.knownFaststart, false)
		} else {
			patchErr = backend.patchReplayGain(ctx, mt.absPath, rg)
		}
		if patchErr != nil {
			log.Warn("replaygain: patch album tags failed", "path", mt.absPath, "error", patchErr)
		}
	}
}

func simulatedTrackLoudness(_ string, durationMS int) trackLoudness {
	durSec := float64(durationMS) / 1000.0
	if durSec <= 0 {
		durSec = 180
	}
	return trackLoudness{
		LUFS:        -14.0,
		Peak:        0.95,
		DurationSec: durSec,
	}
}

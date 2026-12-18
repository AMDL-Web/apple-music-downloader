package app

import (
	"bytes"
	"encoding/json"
	"math"
	"net/http"
	"testing"

	mp4ff "github.com/Eyevinn/mp4ff/mp4"

	"amdl/apps/desktop/internal/playeripc"
	"amdl/internal/client"
)

func TestSoundCheckLinearGain(t *testing.T) {
	t.Parallel()
	if got := soundCheckLinearGain(-6, 1.0, true, false); got != 1.0 {
		t.Fatalf("disabled soundcheck = %v, want 1", got)
	}
	if got := soundCheckLinearGain(-6, 1.0, false, true); got != 1.0 {
		t.Fatalf("missing loudness = %v, want 1", got)
	}
	got := soundCheckLinearGain(-6.0206, 0.95, true, true)
	if math.Abs(got-0.5) > 0.01 {
		t.Fatalf("-6 dB gain = %v, want ~0.5", got)
	}
	// Positive gain must be peak-limited so g*peak <= 0.99.
	limited := soundCheckLinearGain(12.0, 0.99, true, true)
	if math.Abs(limited-1.0) > 0.01 {
		t.Fatalf("peak limited gain = %v, want ~1.0", limited)
	}
}

func TestBrowserPlayerPrefsRoundTrip(t *testing.T) {
	t.Parallel()
	prefs := playeripc.AudioPreferences{
		SoundCheck:       false,
		ListeningHistory: true,
		Stream:           playeripc.Stream{Level: "lossless", Policy: "stable", Atmos: "headphones"},
		CrossfadeSeconds: 6,
		CacheMiB:         1024,
		DeviceID:         "sink-1",
	}
	raw := encodeBrowserPlayerPrefs(prefs, "translation", "hires,atmos-binaural,high", 0.42)
	gotPrefs, gotLyric, gotMenu, gotVol, ok := decodeBrowserPlayerPrefs(raw)
	if !ok {
		t.Fatal("decode failed")
	}
	if gotPrefs != prefs || gotLyric != "translation" || gotMenu != "hires,atmos-binaural,high" || math.Abs(gotVol-0.42) > 1e-6 {
		t.Fatalf("roundtrip mismatch: prefs=%+v lyric=%q menu=%q vol=%v", gotPrefs, gotLyric, gotMenu, gotVol)
	}
}

func TestFindSegmentForTime(t *testing.T) {
	t.Parallel()
	segs := []client.PlayerSegment{
		{DurationMS: 4000},
		{DurationMS: 4000},
		{DurationMS: 2500},
	}
	idx, skip := findSegmentForTime(segs, 0)
	if idx != 0 || skip != 0 {
		t.Fatalf("t=0 -> (%d, %v), want (0, 0)", idx, skip)
	}
	idx, skip = findSegmentForTime(segs, 5.25)
	if idx != 1 || math.Abs(skip-1.25) > 1e-6 {
		t.Fatalf("t=5.25 -> (%d, %v), want (1, 1.25)", idx, skip)
	}
	idx, skip = findSegmentForTime(segs, 99.0)
	if idx != 2 || skip != 0 {
		t.Fatalf("t=99 -> (%d, %v), want (2, 0)", idx, skip)
	}
	if got := segmentByteRangeHeader(100, 50); got != "bytes=100-149" {
		t.Fatalf("byte range header = %q, want bytes=100-149", got)
	}
}

func TestWebPlayerFailureCategory(t *testing.T) {
	t.Parallel()
	details, _ := json.Marshal(map[string]string{"category": "quality"})
	if got := webPlayerFailureCategory(&client.APIError{Status: http.StatusNotAcceptable, Details: details}); got != "quality" {
		t.Fatalf("got %q, want quality", got)
	}
	if got := webPlayerFailureCategory(&client.APIError{Status: http.StatusForbidden}); got != "account" {
		t.Fatalf("got %q, want account", got)
	}
}

func TestExactPlaybackPositionAndSeamlessReadyState(t *testing.T) {
	t.Parallel()
	// Live playing slot projects forward from AudioContext clock pair.
	got := exactPlaybackPosition(68.0, 68.12, 10.0, 10.045, true, true)
	if math.Abs(got-68.165) > 1e-6 {
		t.Fatalf("exactPlaybackPosition(playing) = %v, want 68.165", got)
	}
	// Paused slot does not advance with AudioContext time.
	if p := exactPlaybackPosition(68.12, 68.12, 10.0, 10.5, true, false); math.Abs(p-68.12) > 1e-6 {
		t.Fatalf("exactPlaybackPosition(paused) = %v, want 68.12", p)
	}

	// Still buffering before catching up to live position + headroom.
	if st := seamlessReadyState(68.0, 0.40, 68.20, 6.0, seamlessMinHeadroomSec, false); st != 0 {
		t.Fatalf("buffering state = %d, want 0", st)
	}
	// Caught up inside first segment with >= headroom.
	if st := seamlessReadyState(68.0, 0.60, 68.20, 6.0, seamlessMinHeadroomSec, false); st != 1 {
		t.Fatalf("ready state = %d, want 1", st)
	}
	// Slower CDN (1.2s elapsed) still catches up inside a 6s segment.
	if st := seamlessReadyState(68.0, 1.60, 69.20, 6.0, seamlessMinHeadroomSec, false); st != 1 {
		t.Fatalf("slow-CDN catch-up state = %d, want 1", st)
	}
	// UI-loop scheduling slack (e.g. 50ms later) still commits cleanly.
	if !canCommitSeamlessSwap(68.0, 0.50, 68.35, false) {
		t.Fatal("canCommitSeamlessSwap rejected valid 150ms headroom")
	}
	if canCommitSeamlessSwap(68.0, 0.50, 68.45, false) {
		t.Fatal("canCommitSeamlessSwap accepted insufficient 50ms headroom")
	}
	// Extreme stall where backpressure is full while live track ran past staged end.
	if st := seamlessReadyState(68.0, 5.8, 76.0, 6.0, seamlessMinHeadroomSec, false); st != -1 {
		t.Fatalf("stalled fallback state = %d, want -1", st)
	}
	// Near track end: EOS with remaining audio swaps cleanly; already past end falls back.
	if st := seamlessReadyState(212.0, 0.40, 212.20, 6.0, seamlessMinHeadroomSec, true); st != 1 {
		t.Fatalf("near-EOS ready state = %d, want 1", st)
	}
	if st := seamlessReadyState(212.0, 0.20, 212.25, 6.0, seamlessMinHeadroomSec, true); st != -1 {
		t.Fatalf("past-EOS state = %d, want -1", st)
	}
}

func TestEditListAndTfdtExactSkip(t *testing.T) {
	t.Parallel()
	// AAC-LC 48kHz with 2112-tick elst (44ms) at start of song trims priming.
	aacElst := 2112.0 / 48000.0
	if got := exactFragmentSkipSec(0, aacElst, 0, 48000, 0); math.Abs(got-aacElst) > 1e-6 {
		t.Fatalf("AAC start skip = %v, want %v", got, aacElst)
	}
	// HE-AAC (mdhd timescale 24kHz, 2112 ticks = 88ms) mid-song aligns with ALAC.
	heElst := 2112.0 / 24000.0
	bmdt := uint64(149.7600 * 24000)
	if got := exactFragmentSkipSec(152.0, heElst, bmdt, 24000, 0); math.Abs(got-(152.0-(149.76-heElst))) > 1e-5 {
		t.Fatalf("HE-AAC mid-song skip = %v, want %v", got, 152.0-(149.76-heElst))
	}
	if got := aacDecoderOutputDelaySamples("mp4a.40.5", 24000, 48000); got != 962 {
		t.Fatalf("HE-AAC explicit SBR delay = %d, want 962", got)
	}
	if got := aacDecoderOutputDelaySamples("mp4a.40.2", 24000, 48000); got != 962 {
		t.Fatalf("HE-AAC backwards-compat SBR delay = %d, want 962", got)
	}
	if got := aacDecoderOutputDelaySamples("mp4a.40.2", 48000, 48000); got != 0 {
		t.Fatalf("AAC-LC extra delay = %d, want 0", got)
	}
	// Verify initBytesEditMediaTimeSec parses a real fMP4 moov/trak/edts/elst.
	init := mp4ff.CreateEmptyInit()
	trak := mp4ff.CreateEmptyTrak(1, 48000, "soun", "und")
	edts := &mp4ff.EdtsBox{}
	edts.AddChild(&mp4ff.ElstBox{Entries: []mp4ff.ElstEntry{{SegmentDuration: 0, MediaTime: 2112, MediaRateInteger: 1}}})
	trak.AddChild(edts)
	init.Moov.AddChild(trak)
	var initBuf bytes.Buffer
	if err := init.Encode(&initBuf); err != nil {
		t.Fatalf("encode init: %v", err)
	}
	if got := initBytesEditMediaTimeSec(initBuf.Bytes()); math.Abs(got-aacElst) > 1e-6 {
		t.Fatalf("initBytesEditMediaTimeSec = %v, want %v", got, aacElst)
	}
	if !isAtmosQualitySlot(playeripc.SlotAtmosBinaural) || !isAtmosQualitySlot(playeripc.SlotAtmosDownmix) || isAtmosQualitySlot(playeripc.SlotHiRes) {
		t.Fatal("isAtmosQualitySlot classified slots unexpectedly")
	}
	// Segment boundary step-back prevents #EXTINF rounding from starting past startSec.
	segs := []client.PlayerSegment{{DurationMS: 14997}, {DurationMS: 14997}, {DurationMS: 14997}}
	idx, _ := findSegmentForTimeWithEdit(segs, 14.960, aacElst) // decodeTarget = 15.004 (<50ms into seg 1)
	if idx != 0 {
		t.Fatalf("boundary step-back segIdx = %d, want 0", idx)
	}
	idx2, _ := findSegmentForTimeWithEdit(segs, 16.0, aacElst)
	if idx2 != 1 {
		t.Fatalf("mid-segment segIdx = %d, want 1", idx2)
	}
}

func TestEstimateMasterOffsetDetectsPositiveAndNegativeAtmosShift(t *testing.T) {
	t.Parallel()
	// Synthesize a broadband chirp+pulse test signal at 48 kHz covering [18.0s, 22.0s].
	sig := func(tSec float64) float32 {
		if tSec < 0 {
			return 0
		}
		v := 0.4*math.Sin(2*math.Pi*(180*tSec+120*tSec*tSec)) +
			0.3*math.Sin(2*math.Pi*(510*tSec)) +
			0.3*math.Cos(2*math.Pi*(930*tSec+40*math.Sin(7*tSec)))
		return float32(v)
	}
	makePreview := func(startSec, durSec, shiftSec float64, sr int) *pcmTimelinePreview {
		p := &pcmTimelinePreview{}
		p.reset(startSec)
		n := int(durSec * float64(sr))
		buf := make([]float32, n)
		for i := range n {
			ts := startSec + float64(i)/float64(sr) - shiftSec
			buf[i] = sig(ts)
		}
		// Feed in small chunks to verify fractional accumulator continuity.
		for off := 0; off < n; off += 1024 {
			end := min(n, off+1024)
			p.appendPlanar([][]float32{buf[off:end]}, sr)
		}
		return p
	}

	// Stereo -> Atmos delayed by +68.06 ms (matches real YOASOBI Idol master).
	fromStereo := makePreview(18.0, 3.0, 0.0, 96000)
	toAtmos := makePreview(19.55, 1.4, +0.06806, 48000)
	delta, corr, ok := estimateMasterOffset(fromStereo, toAtmos, 19.82, atmosMaxAlignLagSec)
	if !ok || corr < 0.9 || math.Abs(delta-0.06806) > 0.001 {
		t.Fatalf("stereo->atmos offset = %.5fs (corr=%.3f ok=%v), want +0.06806s", delta, corr, ok)
	}

	// Shifting Atmos onto the unified timeline brings subsequent alignment to ~0.
	toAtmos.shiftTimeline(-delta)
	deltaZero, corrZero, okZero := estimateMasterOffset(fromStereo, toAtmos, 19.82, atmosMaxAlignLagSec)
	if !okZero || corrZero < 0.9 || math.Abs(deltaZero) > 0.001 {
		t.Fatalf("post-shift offset = %.5fs (corr=%.3f ok=%v), want ~0", deltaZero, corrZero, okZero)
	}

	// Reverse (Atmos -> Stereo): Stereo is 68.06 ms earlier (-0.06806s).
	fromAtmos := makePreview(18.0, 3.0, +0.06806, 48000)
	toStereo := makePreview(19.55, 1.4, 0.0, 48000)
	delta2, corr2, ok2 := estimateMasterOffset(fromAtmos, toStereo, 19.82, atmosMaxAlignLagSec)
	if !ok2 || corr2 < 0.9 || math.Abs(delta2-(-0.06806)) > 0.001 {
		t.Fatalf("atmos->stereo offset = %.5fs (corr=%.3f ok=%v), want -0.06806s", delta2, corr2, ok2)
	}
}

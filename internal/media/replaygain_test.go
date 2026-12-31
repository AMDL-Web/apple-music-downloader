package media

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"amdl/internal/applemusic"
	"amdl/internal/config"
	"amdl/internal/domain"
	"amdl/internal/jobs"
	mp4ff "github.com/Eyevinn/mp4ff/mp4"
	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
	flacpcm "github.com/tphakala/go-flac/pcm"
)

func generateStereoSinePlanar(sampleRate, bitDepth int, freqHz, peakAmp, durSec float64) [][]int32 {
	n := int(math.Round(float64(sampleRate) * durSec))
	scale := float64(uint64(1)<<(bitDepth-1)) - 1
	left := make([]int32, n)
	right := make([]int32, n)
	omega := 2.0 * math.Pi * freqHz / float64(sampleRate)
	for i := range n {
		s := int32(math.Round(peakAmp * scale * math.Sin(omega*float64(i))))
		left[i] = s
		right[i] = s
	}
	return [][]int32{left, right}
}

func TestLoudnessMeterBS1770CalibrationAcrossSampleRates(t *testing.T) {
	t.Parallel()
	// EBU Tech 3341 seq-3341-1 reference: dual-channel 1 kHz sine wave at
	// -23 dBFS peak (-26 dBFS RMS per channel) sums to -23.00 LUFS (±0.05 LU).
	peakAmp := math.Pow(10.0, -23.0/20.0)
	cases := []struct {
		name       string
		sampleRate int
		bitDepth   int
	}{
		{"44.1kHz-16bit", 44100, 16},
		{"48kHz-16bit", 48000, 16},
		{"48kHz-24bit", 48000, 24},
		{"96kHz-24bit", 96000, 24},
		{"192kHz-24bit", 192000, 24},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			chans := generateStereoSinePlanar(tc.sampleRate, tc.bitDepth, 1000.0, peakAmp, 2.0)
			n := len(chans[0])

			// Measure via planar API.
			mPlanar, err := newLoudnessMeter(tc.sampleRate, 2, tc.bitDepth)
			if err != nil {
				t.Fatal(err)
			}
			mPlanar.WritePlanar(chans, n)
			resP, ok := mPlanar.Result()
			if !ok {
				t.Fatal("planar Result ok = false")
			}

			// Measure via interleaved LE API and verify exact parity.
			bps := tc.bitDepth / 8
			pcm := make([]byte, n*2*bps)
			packInterleavedLE(pcm, chans, []int{0, 1}, n, bps)
			mInterleaved, err := newLoudnessMeter(tc.sampleRate, 2, tc.bitDepth)
			if err != nil {
				t.Fatal(err)
			}
			mInterleaved.WriteInterleavedLE(pcm)
			resI, ok := mInterleaved.Result()
			if !ok {
				t.Fatal("interleaved Result ok = false")
			}

			if math.Abs(resP.LUFS-resI.LUFS) > 1e-9 || math.Abs(resP.Peak-resI.Peak) > 1e-9 {
				t.Fatalf("planar (%+v) != interleaved (%+v)", resP, resI)
			}
			if math.Abs(resP.LUFS-(-23.0)) > 0.08 {
				t.Fatalf("LUFS = %.4f, want -23.00 ± 0.08", resP.LUFS)
			}
			if math.Abs(resP.Peak-peakAmp) > 0.001 {
				t.Fatalf("Peak = %.6f, want %.6f", resP.Peak, peakAmp)
			}
			if gotGain := resP.trackGainDB(); math.Abs(gotGain-5.0) > 0.08 {
				t.Fatalf("TrackGain = %.2f dB, want +5.00 dB", gotGain)
			}
		})
	}
}

func TestLoudnessMeterRelativeGatingAndAlbumHistogramMerge(t *testing.T) {
	t.Parallel()
	// 1. Relative-gating case: quiet track (-36 LUFS) + loud track (-12 LUFS).
	// Under ITU-R BS.1770-4 relative gating (-10 LU below ungated mean ~-15 LUFS),
	// every block of the -36 LUFS track falls below -25 LUFS and is excluded, so
	// album loudness equals the loud track (-12 LUFS -> -6.00 dB gain).
	quiet := generateStereoSinePlanar(48000, 16, 1000.0, math.Pow(10, -36.0/20.0), 2.0)
	loud := generateStereoSinePlanar(48000, 16, 1000.0, math.Pow(10, -12.0/20.0), 2.0)

	mQuiet, _ := newLoudnessMeter(48000, 2, 16)
	mQuiet.WritePlanar(quiet, len(quiet[0]))
	resQuiet, ok := mQuiet.Result()
	if !ok {
		t.Fatal("quiet track ok = false")
	}

	mLoud, _ := newLoudnessMeter(48000, 2, 16)
	mLoud.WritePlanar(loud, len(loud[0]))
	resLoud, ok := mLoud.Result()
	if !ok {
		t.Fatal("loud track ok = false")
	}

	albumGain, albumPeak, ok := computeAlbumReplayGain([]trackLoudness{resQuiet, resLoud})
	if !ok {
		t.Fatal("computeAlbumReplayGain ok = false")
	}
	if math.Abs(albumGain-resLoud.trackGainDB()) > 0.05 {
		t.Fatalf("gated album gain = %.3f dB, want loud track %.3f dB ± 0.05", albumGain, resLoud.trackGainDB())
	}
	if math.Abs(albumPeak-resLoud.Peak) > 1e-6 {
		t.Fatalf("albumPeak = %.6f, want %.6f", albumPeak, resLoud.Peak)
	}

	// 2. Energy-integration case: two equal-length tracks both above relative gate
	// (-16 LUFS and -10 LUFS). Exact analytical energy mean is:
	// 10*log10((10^-1.6 + 10^-1.0)/2) = -12.037 LUFS -> gain = -5.963 dB.
	mid := generateStereoSinePlanar(48000, 16, 1000.0, math.Pow(10, -16.0/20.0), 2.0)
	hot := generateStereoSinePlanar(48000, 16, 1000.0, math.Pow(10, -10.0/20.0), 2.0)
	mMid, _ := newLoudnessMeter(48000, 2, 16)
	mMid.WritePlanar(mid, len(mid[0]))
	resMid, _ := mMid.Result()
	mHot, _ := newLoudnessMeter(48000, 2, 16)
	mHot.WritePlanar(hot, len(hot[0]))
	resHot, _ := mHot.Result()

	wantLUFS := 10.0 * math.Log10((math.Pow(10, resMid.LUFS/10.0)+math.Pow(10, resHot.LUFS/10.0))/2.0)
	wantGain := replayGainTargetLUFS - wantLUFS
	gotGain, gotPeak, ok := computeAlbumReplayGain([]trackLoudness{resMid, resHot})
	if !ok {
		t.Fatal("computeAlbumReplayGain(mid+hot) ok = false")
	}
	if math.Abs(gotGain-wantGain) > 0.05 {
		t.Fatalf("integrated album gain = %.3f dB, want %.3f dB ± 0.05", gotGain, wantGain)
	}
	if math.Abs(gotPeak-resHot.Peak) > 1e-6 {
		t.Fatalf("integrated albumPeak = %.6f, want %.6f", gotPeak, resHot.Peak)
	}
}

func TestComputeAlbumReplayGainLossyDurationWeighted(t *testing.T) {
	t.Parallel()
	// Empirical tlou values from Dark Side of the Moon (where Apple alou=-11.25).
	tracks := []struct {
		lkfs float64
		peak float64
		dur  float64
	}{
		{-27.25, 0.30, 67},
		{-17.00, 0.85, 169},
		{-18.75, 0.72, 216},
		{-15.00, 0.96, 426},
		{-15.25, 0.91, 284},
		{-14.50, 0.98, 382},
		{-16.00, 0.88, 469},
		{-15.00, 0.94, 206},
		{-16.25, 0.89, 226},
		{-11.25, 0.99, 126},
	}
	measurements := make([]trackLoudness, 0, len(tracks))
	for _, tr := range tracks {
		tl, ok := trackLoudnessFromAppleLudt(&ammp4.Loudness{
			LKFS:       tr.lkfs,
			SamplePeak: tr.peak,
		}, tr.dur)
		if !ok {
			t.Fatalf("trackLoudnessFromAppleLudt failed for %+v", tr)
		}
		measurements = append(measurements, tl)
	}
	albumGain, albumPeak, ok := computeAlbumReplayGain(measurements)
	if !ok {
		t.Fatal("computeAlbumReplayGain ok = false")
	}
	albumLUFS := replayGainTargetLUFS - albumGain
	// Must reflect integrated album loudness (~-15.2 LUFS), NOT Apple alou (-11.25).
	if albumLUFS < -16.0 || albumLUFS > -14.5 {
		t.Fatalf("duration-weighted album LUFS = %.2f, want in [-16.0, -14.5]", albumLUFS)
	}
	if math.Abs(albumPeak-0.99) > 1e-9 {
		t.Fatalf("albumPeak = %.6f, want 0.990000", albumPeak)
	}
}

func TestIsReplayGainStereoCodec(t *testing.T) {
	t.Parallel()
	for _, stereo := range []string{"alac", "flac", "aac", "aac-classic", "he", "xhe", "aac-binaural", "aac-downmix", "he-binaural", "he-downmix", "mp4a"} {
		if !isReplayGainStereoCodec(stereo) {
			t.Errorf("expected stereo codec %q to be eligible", stereo)
		}
	}
	for _, excluded := range []string{"ec3", "ec-3", "ac3", "ac-3", ""} {
		if isReplayGainStereoCodec(excluded) {
			t.Errorf("expected multichannel/empty codec %q to be excluded", excluded)
		}
	}
}

func TestReplayGainFormatting(t *testing.T) {
	t.Parallel()
	if got := formatReplayGainDB(-0.001); got != "+0.00 dB" {
		t.Fatalf("formatReplayGainDB(-0.001) = %q, want +0.00 dB", got)
	}
	if got := formatReplayGainDB(-7.424); got != "-7.42 dB" {
		t.Fatalf("formatReplayGainDB(-7.424) = %q, want -7.42 dB", got)
	}
	if got := formatReplayGainDB(2.356); got != "+2.36 dB" {
		t.Fatalf("formatReplayGainDB(2.356) = %q, want +2.36 dB", got)
	}
	if got := formatReplayGainPeak(0.9885534); got != "0.988553" {
		t.Fatalf("formatReplayGainPeak = %q, want 0.988553", got)
	}
}

func buildSineALACPackets(sampleRate, bitDepth int, freqHz, peakAmp float64, packetCount int) [][]byte {
	total := packetCount * flacEncoderBlockSize
	scale := float64(uint64(1)<<(bitDepth-1)) - 1
	omega := 2.0 * math.Pi * freqHz / float64(sampleRate)
	mask := uint32((uint64(1) << uint(bitDepth)) - 1)
	pkts := make([][]byte, packetCount)
	for p := range packetCount {
		totalBits := 23 + flacEncoderBlockSize*2*bitDepth + 3
		pkt := make([]byte, (totalBits+7)/8)
		writeBits := func(bitPos int, val uint32, n int) {
			for i := range n {
				if (val>>uint(n-1-i))&1 != 0 {
					pos := bitPos + i
					pkt[pos>>3] |= 1 << uint(7-(pos&7))
				}
			}
		}
		// CPE(1, 3b) | instance(0, 4b) | unused(0, 12b) | hasSize(0) | shift(0, 2b) | notCompressed(1, 1b)
		writeBits(0, uint32(1<<20)|1, 23)
		pos := 23
		base := p * flacEncoderBlockSize
		for i := range flacEncoderBlockSize {
			s := int32(math.Round(peakAmp * scale * math.Sin(omega*float64(base+i))))
			v := uint32(s) & mask
			writeBits(pos, v, bitDepth)
			pos += bitDepth
			writeBits(pos, v, bitDepth)
			pos += bitDepth
		}
		writeBits(pos, 0b111, 3)
		pkts[p] = pkt
	}
	_ = total
	return pkts
}

func makeRawTestMP4Box(typ string, payload []byte) []byte {
	out := make([]byte, 8+len(payload))
	binary.BigEndian.PutUint32(out[0:4], uint32(len(out)))
	copy(out[4:8], typ)
	copy(out[8:], payload)
	return out
}

func makeTestLudtBox(tlouLKFS float64, samplePeakCode, truePeakCode uint16) []byte {
	lkfsCode := byte(math.Round((tlouLKFS + 57.75) / 0.25))
	peaks := uint32(samplePeakCode&0xfff)<<12 | uint32(truePeakCode&0xfff)
	tlouBody := []byte{
		1, 0, 0, 0, 1, // version=1, flags=0, count=1
		0,    // eq=0
		0, 0, // downmix=0, drc=0
		byte(peaks >> 16), byte(peaks >> 8), byte(peaks),
		0x23, // measurement system / reliability
		1,    // measurement_count
		1, lkfsCode, 0x23,
	}
	return makeRawTestMP4Box("ludt", makeRawTestMP4Box("tlou", tlouBody))
}

func buildTestALACFragmentedMP4WithLudt(t *testing.T, sampleRate, bitDepth int, frags [][][]byte, ludtRaw []byte) []byte {
	t.Helper()
	initSeg := mp4ff.CreateEmptyInit()
	trak := initSeg.AddEmptyTrack(uint32(sampleRate), "audio", "und")
	entry := mp4ff.CreateAudioSampleEntryBox("alac", 2, uint16(bitDepth), uint16(min(sampleRate, 48000)), nil)
	cookie := make([]byte, 28)
	binary.BigEndian.PutUint32(cookie[4:8], flacEncoderBlockSize)
	cookie[9] = byte(bitDepth)
	cookie[10] = 40
	cookie[11] = 10
	cookie[12] = 14
	cookie[13] = 2
	binary.BigEndian.PutUint32(cookie[24:28], uint32(sampleRate))
	alacAtom := makeRawTestMP4Box("alac", cookie)
	unknownALAC, err := mp4ff.DecodeBox(0, bytes.NewReader(alacAtom))
	if err != nil {
		t.Fatalf("decode alac atom: %v", err)
	}
	entry.AddChild(unknownALAC)
	trak.Mdia.Minf.Stbl.Stsd.AddChild(entry)
	if len(ludtRaw) > 0 {
		ludtBox, err := mp4ff.DecodeBox(0, bytes.NewReader(ludtRaw))
		if err != nil {
			t.Fatalf("decode ludt box: %v", err)
		}
		udta := &mp4ff.UdtaBox{}
		udta.AddChild(ludtBox)
		trak.AddChild(udta)
	}

	var buf bytes.Buffer
	if err := initSeg.Encode(&buf); err != nil {
		t.Fatalf("encode init: %v", err)
	}
	var baseDecode uint64
	for idx, pkts := range frags {
		frag, err := mp4ff.CreateFragment(uint32(idx+1), 1)
		if err != nil {
			t.Fatalf("create fragment %d: %v", idx+1, err)
		}
		frag.Moof.Traf.Tfdt = mp4ff.CreateTfdt(baseDecode)
		for _, pkt := range pkts {
			frag.AddFullSample(mp4ff.FullSample{
				Sample: mp4ff.Sample{Flags: 0, Dur: flacEncoderBlockSize, Size: uint32(len(pkt))},
				Data:   pkt,
			})
			baseDecode += flacEncoderBlockSize
		}
		if err := frag.Encode(&buf); err != nil {
			t.Fatalf("encode fragment %d: %v", idx+1, err)
		}
	}
	return buf.Bytes()
}

func readFLACVorbisTagMap(t *testing.T, path string) (map[string]string, int64) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	blocks, audioStart, err := readFLACMetadataBlocks(f, fi.Size())
	if err != nil {
		t.Fatal(err)
	}
	out := make(map[string]string)
	for _, b := range blocks {
		if b.typ != flacBlockVorbisComment {
			continue
		}
		payload := make([]byte, b.payloadLen)
		if _, err := io.ReadFull(io.NewSectionReader(f, b.payloadOff, b.payloadLen), payload); err != nil {
			t.Fatal(err)
		}
		_, tags, err := parseVorbisCommentPayload(payload)
		if err != nil {
			t.Fatal(err)
		}
		for _, tag := range tags {
			out[tag.Key] = tag.Value
		}
	}
	return out, audioStart
}

func TestReplayGainProgressiveFLACInlineAndZeroCopyAlbumPatch(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	proc := newMP4Processor(config.Default())
	noopKey := func(int, bool) (ammp4.SampleDecrypter, error) {
		return ammp4.SampleDecrypterFunc(func([]byte, ammp4.SampleEncryption) error { return nil }), nil
	}

	// 12 packets * 4096 / 48000 = 1.024s per track (multiple 400 ms gating blocks).
	quietPkts := buildSineALACPackets(48000, 16, 1000.0, math.Pow(10, -16.0/20.0), 12)
	hotPkts := buildSineALACPackets(48000, 16, 1000.0, math.Pow(10, -10.0/20.0), 12)

	flac1 := filepath.Join(dir, "01.flac")
	res1, err := proc.decryptToFlatAudioFile(context.Background(), bytes.NewReader(buildTestALACFragmentedMP4WithLudt(t, 48000, 16, [][][]byte{quietPkts}, nil)), flac1, noopKey, decryptToFlatOptions{
		outputFLAC:           true,
		flacCompressionLevel: 5,
		measureReplayGain:    true,
		workers:              2,
	})
	if err != nil {
		t.Fatalf("decrypt track 1 to FLAC: %v", err)
	}
	if res1.pcmLoudness == nil {
		t.Fatal("track 1 pcmLoudness is nil")
	}

	flac2 := filepath.Join(dir, "02.flac")
	res2, err := proc.decryptToFlatAudioFile(context.Background(), bytes.NewReader(buildTestALACFragmentedMP4WithLudt(t, 48000, 16, [][][]byte{hotPkts}, nil)), flac2, noopKey, decryptToFlatOptions{
		outputFLAC:           true,
		flacCompressionLevel: 5,
		measureReplayGain:    true,
		workers:              2,
	})
	if err != nil {
		t.Fatalf("decrypt track 2 to FLAC: %v", err)
	}
	if res2.pcmLoudness == nil {
		t.Fatal("track 2 pcmLoudness is nil")
	}

	// Write initial track tags via zero-copy writeFLACMetadata.
	song1 := applemusic.Song{ID: "1", Name: "Track 1", ArtistName: "Artist", AlbumName: "Album", TrackNumber: 1, TrackCount: 2}
	song2 := applemusic.Song{ID: "2", Name: "Track 2", ArtistName: "Artist", AlbumName: "Album", TrackNumber: 2, TrackCount: 2}
	tags1 := append(buildFLACTags(config.Default().Download, song1, ""), res1.pcmLoudness.toTrackTags().flacTags()...)
	tags2 := append(buildFLACTags(config.Default().Download, song2, ""), res2.pcmLoudness.toTrackTags().flacTags()...)
	if _, err := writeFLACMetadata(context.Background(), flac1, tags1, nil, nil); err != nil {
		t.Fatalf("writeFLACMetadata 1: %v", err)
	}
	if _, err := writeFLACMetadata(context.Background(), flac2, tags2, nil, nil); err != nil {
		t.Fatalf("writeFLACMetadata 2: %v", err)
	}
	_, audioStart1Before := readFLACVorbisTagMap(t, flac1)
	_, audioStart2Before := readFLACVorbisTagMap(t, flac2)

	// Compute merged album gain and zero-copy patch both FLACs in place.
	albumGainDB, albumPeak, ok := computeAlbumReplayGain([]trackLoudness{*res1.pcmLoudness, *res2.pcmLoudness})
	if !ok {
		t.Fatal("computeAlbumReplayGain ok = false")
	}
	albumPatch := replayGainTags{
		AlbumGain: formatReplayGainDB(albumGainDB),
		AlbumPeak: formatReplayGainPeak(albumPeak),
	}
	if err := patchFLACReplayGain(context.Background(), flac1, albumPatch, nil); err != nil {
		t.Fatalf("patchFLACReplayGain 1: %v", err)
	}
	if err := patchFLACReplayGain(context.Background(), flac2, albumPatch, nil); err != nil {
		t.Fatalf("patchFLACReplayGain 2: %v", err)
	}

	got1, audioStart1After := readFLACVorbisTagMap(t, flac1)
	got2, audioStart2After := readFLACVorbisTagMap(t, flac2)
	if audioStart1After != audioStart1Before || audioStart2After != audioStart2Before {
		t.Fatalf("album patch moved audioStart (expected zero-copy in-place): (%d->%d, %d->%d)", audioStart1Before, audioStart1After, audioStart2Before, audioStart2After)
	}
	if got1["TITLE"] != "Track 1" || got2["TITLE"] != "Track 2" {
		t.Fatalf("existing Vorbis tags lost: %v / %v", got1["TITLE"], got2["TITLE"])
	}
	if got1["REPLAYGAIN_TRACK_GAIN"] != "-2.00 dB" && !strings.HasPrefix(got1["REPLAYGAIN_TRACK_GAIN"], "-2.") {
		t.Fatalf("track 1 gain = %q, want ~ -2.00 dB", got1["REPLAYGAIN_TRACK_GAIN"])
	}
	if got2["REPLAYGAIN_TRACK_GAIN"] != "-8.00 dB" && !strings.HasPrefix(got2["REPLAYGAIN_TRACK_GAIN"], "-8.") {
		t.Fatalf("track 2 gain = %q, want ~ -8.00 dB", got2["REPLAYGAIN_TRACK_GAIN"])
	}
	if got1["REPLAYGAIN_ALBUM_GAIN"] != albumPatch.AlbumGain || got2["REPLAYGAIN_ALBUM_GAIN"] != albumPatch.AlbumGain {
		t.Fatalf("album gains mismatch: %q / %q, want %q", got1["REPLAYGAIN_ALBUM_GAIN"], got2["REPLAYGAIN_ALBUM_GAIN"], albumPatch.AlbumGain)
	}

	// Verify both FLAC files still decode cleanly with MD5 verification via go-flac/pcm.
	for _, p := range []string{flac1, flac2} {
		f, err := os.Open(p)
		if err != nil {
			t.Fatal(err)
		}
		dec, err := flacpcm.NewDecoder(f)
		if err != nil {
			_ = f.Close()
			t.Fatalf("NewDecoder(%s): %v", p, err)
		}
		if _, err := io.Copy(io.Discard, dec); err != nil {
			_ = f.Close()
			t.Fatalf("decode %s: %v", p, err)
		}
		_ = f.Close()
	}
}

func TestReplayGainALACM4APreservesLudtAndLowercaseTagsInPlace(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cfg := config.Default()
	proc := newMP4Processor(cfg)
	noopKey := func(int, bool) (ammp4.SampleDecrypter, error) {
		return ammp4.SampleDecrypterFunc(func([]byte, ammp4.SampleEncryption) error { return nil }), nil
	}

	pkts := buildSineALACPackets(48000, 16, 1000.0, math.Pow(10, -14.0/20.0), 12)
	ludt := makeTestLudtBox(-14.0, 800, 782) // samplePeak = -5 dB, truePeak = -4.4375 dB
	wire := buildTestALACFragmentedMP4WithLudt(t, 48000, 16, [][][]byte{pkts}, ludt)

	m4aPath := filepath.Join(dir, "track.m4a")
	res, err := proc.decryptToFlatAudioFile(context.Background(), bytes.NewReader(wire), m4aPath, noopKey, decryptToFlatOptions{
		headReserveHint: &headReserveHint{durationMS: 2000},
	})
	if err != nil {
		t.Fatalf("decryptToFlatAudioFile: %v", err)
	}
	if res.appleLoudness == nil || res.appleLoudness.LKFS != -14.0 {
		t.Fatalf("appleLoudness = %+v, want -14.0 LKFS", res.appleLoudness)
	}

	measured, ok, err := analyzeALACFileLoudness(context.Background(), m4aPath)
	if err != nil || !ok {
		t.Fatalf("analyzeALACFileLoudness = (%+v, %v, %v)", measured, ok, err)
	}
	song := applemusic.Song{ID: "100", Name: "ALAC Song", ArtistName: "Artist", AlbumName: "Album", TrackNumber: 1, TrackCount: 1}
	if err := proc.writeMetadataWithReplayGain(context.Background(), m4aPath, song, "", nil, measured.toTrackTags()); err != nil {
		t.Fatalf("writeMetadataWithReplayGain: %v", err)
	}
	layoutBefore, err := ammp4.InspectMP4Layout(mustOpenTestFile(t, m4aPath))
	if err != nil {
		t.Fatalf("InspectMP4Layout before: %v", err)
	}

	albumPatch := replayGainTags{
		AlbumGain: formatReplayGainDB(measured.trackGainDB()),
		AlbumPeak: formatReplayGainPeak(measured.Peak),
	}
	if err := writeMP4ReplayGainWithLimit(context.Background(), m4aPath, albumPatch, nil); err != nil {
		t.Fatalf("writeMP4ReplayGainWithLimit: %v", err)
	}
	f, size := mustOpenTestFile(t, m4aPath)
	layoutAfter, err := ammp4.InspectMP4Layout(f, size)
	if err != nil {
		t.Fatalf("InspectMP4Layout after: %v", err)
	}
	if layoutAfter.Tracks[0].Samples[0].Offset != layoutBefore.Tracks[0].Samples[0].Offset {
		t.Fatalf("M4A sample offset shifted on album patch (%d -> %d); expected zero-copy in-place",
			layoutBefore.Tracks[0].Samples[0].Offset, layoutAfter.Tracks[0].Samples[0].Offset)
	}

	gotTags, err := ammp4.ReadTags(f, size)
	if err != nil {
		t.Fatalf("ReadTags: %v", err)
	}
	for _, key := range []string{"replaygain_track_gain", "replaygain_track_peak", "replaygain_album_gain", "replaygain_album_peak"} {
		if gotTags.Custom[key] == "" {
			t.Errorf("missing lowercase M4A ReplayGain tag %q in %+v", key, gotTags.Custom)
		}
	}
	if gotLoud, ok := ammp4.ReadLoudnessAt(f, size); !ok || gotLoud.LKFS != -14.0 {
		t.Fatalf("preserved ludt lost after tagging: (%+v, %v)", gotLoud, ok)
	}
}

func mustOpenTestFile(t *testing.T, path string) (*os.File, int64) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	fi, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	return f, fi.Size()
}

type fakeAlbumRecordReporter struct {
	jobs.RecordReporter
	files []domain.File
}

func (f fakeAlbumRecordReporter) ListRecordFiles(context.Context, domain.ResourceKind, string) ([]domain.File, error) {
	return f.files, nil
}

func TestFinalizeAlbumReplayGainRetryScansExistingAndSkipsIncomplete(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Download.DownloadsDir = dir
	cfg.Download.ReplayGain = config.ReplayGainAlbum

	proc := newMP4Processor(cfg)
	noopKey := func(int, bool) (ammp4.SampleDecrypter, error) {
		return ammp4.SampleDecrypterFunc(func([]byte, ammp4.SampleEncryption) error { return nil }), nil
	}

	// Track 1: already completed on disk from an earlier run (no ALBUM_* tags yet).
	flac1 := filepath.Join(dir, "01.flac")
	p1 := buildSineALACPackets(48000, 16, 1000.0, math.Pow(10, -16.0/20.0), 12)
	if _, err := proc.decryptToFlatAudioFile(context.Background(), bytes.NewReader(buildTestALACFragmentedMP4WithLudt(t, 48000, 16, [][][]byte{p1}, nil)), flac1, noopKey, decryptToFlatOptions{
		outputFLAC: true, flacCompressionLevel: 5,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := writeFLACMetadata(context.Background(), flac1, buildFLACTags(cfg.Download, applemusic.Song{ID: "s1", Name: "One"}, ""), nil, nil); err != nil {
		t.Fatal(err)
	}

	// Track 2: newly downloaded in this run with inline loudness.
	flac2 := filepath.Join(dir, "02.flac")
	p2 := buildSineALACPackets(48000, 16, 1000.0, math.Pow(10, -10.0/20.0), 12)
	res2, err := proc.decryptToFlatAudioFile(context.Background(), bytes.NewReader(buildTestALACFragmentedMP4WithLudt(t, 48000, 16, [][][]byte{p2}, nil)), flac2, noopKey, decryptToFlatOptions{
		outputFLAC: true, flacCompressionLevel: 5, measureReplayGain: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	tags2 := append(buildFLACTags(cfg.Download, applemusic.Song{ID: "s2", Name: "Two"}, ""), res2.pcmLoudness.toTrackTags().flacTags()...)
	if _, err := writeFLACMetadata(context.Background(), flac2, tags2, nil, nil); err != nil {
		t.Fatal(err)
	}

	d := &Downloader{cfg: cfg, mp4: proc, albumRG: newAlbumReplayGainCollector()}
	d.albumRG.recordDownloaded(flac2, "flac", 1024, res2.pcmLoudness)
	resolved := resolvedCollection{Tracks: []applemusic.Song{{ID: "s1", DurationInMillis: 1024}, {ID: "s2", DurationInMillis: 1024}}}

	// 1. Incomplete album (track 3 still failed): must NOT write ALBUM_* yet.
	incompleteRec := fakeAlbumRecordReporter{files: []domain.File{
		{FileKey: domain.FileKey{SongID: "s1", Slot: domain.SlotMain}, AudioState: domain.AudioDone, Codec: "flac", Path: flac1},
		{FileKey: domain.FileKey{SongID: "s2", Slot: domain.SlotMain}, AudioState: domain.AudioDone, Codec: "flac", Path: flac2},
		{FileKey: domain.FileKey{SongID: "s3", Slot: domain.SlotMain}, AudioState: domain.AudioFailed, Codec: "flac"},
	}}
	d.finalizeAlbumReplayGain(context.Background(), domain.Job{ID: "j1", ResourceID: "alb1"}, resolved, incompleteRec)
	got2Before, _ := readFLACVorbisTagMap(t, flac2)
	if got2Before["REPLAYGAIN_ALBUM_GAIN"] != "" {
		t.Fatalf("incomplete album wrote REPLAYGAIN_ALBUM_GAIN = %q", got2Before["REPLAYGAIN_ALBUM_GAIN"])
	}

	// 2. Complete album (track 3 unavailable, tracks 1+2 done): scans track 1, merges histograms, patches both.
	completeRec := fakeAlbumRecordReporter{files: []domain.File{
		{FileKey: domain.FileKey{SongID: "s1", Slot: domain.SlotMain}, AudioState: domain.AudioDone, Codec: "flac", Path: flac1},
		{FileKey: domain.FileKey{SongID: "s2", Slot: domain.SlotMain}, AudioState: domain.AudioDone, Codec: "flac", Path: flac2},
		{FileKey: domain.FileKey{SongID: "s3", Slot: domain.SlotMain}, AudioState: domain.AudioUnavailable},
	}}
	d.finalizeAlbumReplayGain(context.Background(), domain.Job{ID: "j1", ResourceID: "alb1"}, resolved, completeRec)
	got1, _ := readFLACVorbisTagMap(t, flac1)
	got2, _ := readFLACVorbisTagMap(t, flac2)
	if got1["REPLAYGAIN_TRACK_GAIN"] == "" || got1["REPLAYGAIN_ALBUM_GAIN"] == "" {
		t.Fatalf("track 1 missing patched tags: %+v", got1)
	}
	if got1["REPLAYGAIN_ALBUM_GAIN"] != got2["REPLAYGAIN_ALBUM_GAIN"] || got1["REPLAYGAIN_ALBUM_PEAK"] != got2["REPLAYGAIN_ALBUM_PEAK"] {
		t.Fatalf("album tags diverged across tracks: t1=(%s,%s) t2=(%s,%s)",
			got1["REPLAYGAIN_ALBUM_GAIN"], got1["REPLAYGAIN_ALBUM_PEAK"],
			got2["REPLAYGAIN_ALBUM_GAIN"], got2["REPLAYGAIN_ALBUM_PEAK"])
	}
}

func TestMeasureLoudnessUsesLudtForLossyStereoAndSkipsAtmos(t *testing.T) {
	t.Parallel()
	m := realMedia{d: &Downloader{cfg: config.Default()}}
	al := &ammp4.Loudness{LKFS: -12.5, SamplePeak: 0.85, TruePeak: 1.02, Peak: 1.02}

	gotAAC, err := m.measureLoudness(context.Background(), stagedFile{appleLoudness: al}, "aac", 200000)
	if err != nil || gotAAC == nil {
		t.Fatalf("measureLoudness(aac) = (%+v, %v), want non-nil", gotAAC, err)
	}
	if gotAAC.LUFS != -12.5 || math.Abs(gotAAC.Peak-0.85) > 1e-9 {
		t.Fatalf("AAC loudness = %+v, want LKFS=-12.5 SamplePeak=0.85", gotAAC)
	}

	gotAtmos, err := m.measureLoudness(context.Background(), stagedFile{appleLoudness: al}, "ec3", 200000)
	if err != nil || gotAtmos != nil {
		t.Fatalf("measureLoudness(ec3) = (%+v, %v), want (nil, nil)", gotAtmos, err)
	}
}

func TestReplayGainProgressiveM4AInlineALACObserverMatchesDiskAnalysis(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	proc := newMP4Processor(config.Default())
	noopKey := func(int, bool) (ammp4.SampleDecrypter, error) {
		return ammp4.SampleDecrypterFunc(func([]byte, ammp4.SampleEncryption) error { return nil }), nil
	}

	// Build two fragments totaling 80 packets (> alacLoudnessMaxBatchPackets) with
	// different amplitudes so both parallel chunking and sequential histogram merge
	// across fragments are exercised.
	frag1 := buildSineALACPackets(48000, 16, 1000.0, math.Pow(10, -18.0/20.0), 40)
	frag2 := buildSineALACPackets(48000, 16, 1000.0, math.Pow(10, -10.0/20.0), 40)
	wire := buildTestALACFragmentedMP4WithLudt(t, 48000, 16, [][][]byte{frag1, frag2}, nil)

	// Run both verifyInline=false (sample-only non-fatal observer) and verifyInline=true
	// (fused OnDecodedALAC single-pass verify+decode+ReplayGain) and compare both to disk analysis.
	m4aPath := filepath.Join(dir, "streamed.m4a")
	res, err := proc.decryptToFlatAudioFile(context.Background(), bytes.NewReader(wire), m4aPath, noopKey, decryptToFlatOptions{
		headReserveHint:   &headReserveHint{durationMS: 8000},
		measureReplayGain: true,
		workers:           4,
	})
	if err != nil {
		t.Fatalf("decryptToFlatAudioFile(verifyInline=false): %v", err)
	}
	if res.pcmLoudness == nil {
		t.Fatal("expected inline pcmLoudness from progressive M4A ALAC SampleObserver")
	}
	fusedPath := filepath.Join(dir, "streamed-fused.m4a")
	fusedRes, err := proc.decryptToFlatAudioFile(context.Background(), bytes.NewReader(wire), fusedPath, noopKey, decryptToFlatOptions{
		verifyInline:      true,
		headReserveHint:   &headReserveHint{durationMS: 8000},
		measureReplayGain: true,
		workers:           4,
	})
	if err != nil {
		t.Fatalf("decryptToFlatAudioFile(verifyInline=true): %v", err)
	}
	if !fusedRes.check.verified {
		t.Fatalf("expected inline verification to succeed alongside OnDecodedALAC, got %+v", fusedRes.check)
	}
	if fusedRes.pcmLoudness == nil || math.Abs(fusedRes.pcmLoudness.LUFS-res.pcmLoudness.LUFS) > 1e-6 || math.Abs(fusedRes.pcmLoudness.Peak-res.pcmLoudness.Peak) > 1e-6 {
		t.Fatalf("fused OnDecodedALAC loudness %+v != sample-only %+v", fusedRes.pcmLoudness, res.pcmLoudness)
	}

	// With verifyInline=false, a corrupt ALAC packet must keep ReplayGain non-fatal so mux still succeeds.
	corruptFrag1 := append([][]byte(nil), frag1...)
	corruptFrag1[4] = []byte{0xde, 0xad, 0xbe, 0xef}
	corruptWire := buildTestALACFragmentedMP4WithLudt(t, 48000, 16, [][][]byte{corruptFrag1, frag2}, nil)
	corruptRes, err := proc.decryptToFlatAudioFile(context.Background(), bytes.NewReader(corruptWire), filepath.Join(dir, "corrupt-nonfatal.m4a"), noopKey, decryptToFlatOptions{
		verifyInline:      false,
		headReserveHint:   &headReserveHint{durationMS: 8000},
		measureReplayGain: true,
		workers:           4,
	})
	if err != nil {
		t.Fatalf("decryptToFlatAudioFile(verifyInline=false, corrupt packet) unexpectedly failed: %v", err)
	}
	if corruptRes.pcmLoudness != nil {
		t.Fatalf("expected nil pcmLoudness on corrupt packet when verifyInline=false, got %+v", *corruptRes.pcmLoudness)
	}
	if !res.headFaststart {
		t.Fatal("expected res.headFaststart = true for head-reserved progressive M4A")
	}
	// Verify analyzeExistingOutputLoudness single-open ALAC path matches inline analysis.
	diskL, ok, err := analyzeExistingOutputLoudness(context.Background(), m4aPath, 8000)
	if err != nil || !ok {
		t.Fatalf("analyzeExistingOutputLoudness(alac) = (%+v, %v, %v), want ok", diskL, ok, err)
	}
	if math.Abs(diskL.LUFS-res.pcmLoudness.LUFS) > 0.01 || math.Abs(diskL.Peak-res.pcmLoudness.Peak) > 1e-6 {
		t.Fatalf("single-open ALAC loudness %+v != inline %+v", diskL, *res.pcmLoudness)
	}

	// Disk-based parallel analysis must match inline SampleObserver bit-for-bit.
	diskRes, ok, err := analyzeALACFileLoudness(context.Background(), m4aPath)
	if err != nil || !ok {
		t.Fatalf("analyzeALACFileLoudness = (%+v, %v, %v)", diskRes, ok, err)
	}

	// Sequential (1-worker) analysis must also match bit-for-bit.
	allPkts := append(append([][]byte(nil), frag1...), frag2...)
	seqAnalyzer, err := newALACLoudnessAnalyzer(ammp4.ALACParams{
		MaxSamplesPerFrame: 4096,
		SampleSize:         16,
		RiceHistoryMult:    40,
		RiceInitialHistory: 10,
		RiceLimit:          14,
		Channels:           2,
		SampleRate:         48000,
	}, 48000, 1)
	if err != nil {
		t.Fatalf("newALACLoudnessAnalyzer: %v", err)
	}
	if err := seqAnalyzer.WritePackets(context.Background(), allPkts); err != nil {
		t.Fatalf("seq WritePackets: %v", err)
	}
	seqRes, ok := seqAnalyzer.Result()
	if !ok {
		t.Fatal("seq Result returned ok=false")
	}

	for label, got := range map[string]trackLoudness{
		"inline_observer": *res.pcmLoudness,
		"disk_parallel":   diskRes,
	} {
		assertTrackLoudnessClose(t, label, got, seqRes, 1e-6)
	}

	// measureLoudness must reuse staged.pcmLoudness without re-opening disk.
	m := realMedia{d: &Downloader{cfg: config.Default()}}
	gotMeasured, err := m.measureLoudness(context.Background(), stagedFile{
		path:        filepath.Join(dir, "nonexistent.m4a"),
		pcmLoudness: res.pcmLoudness,
	}, "alac", 8000)
	if err != nil || gotMeasured == nil || gotMeasured.LUFS != res.pcmLoudness.LUFS {
		t.Fatalf("measureLoudness did not reuse inline pcmLoudness: (%+v, %v)", gotMeasured, err)
	}
}

func TestALACLoudnessObserverEdgeCases(t *testing.T) {
	t.Parallel()

	// 1. Non-ALAC and multichannel streams are ignored cleanly.
	for _, info := range []ammp4.SampleStreamInfo{
		{Codec: "mp4a", Timescale: 44100},
		{Codec: "ec-3", Timescale: 48000},
		{Codec: "alac", Timescale: 48000, ALAC: &ammp4.ALACParams{MaxSamplesPerFrame: 4096, SampleSize: 24, Channels: 6}},
	} {
		obs := newALACLoudnessObserver(2)
		if err := obs.OnInit(info); err != nil {
			t.Fatalf("OnInit(%s): %v", info.Codec, err)
		}
		if err := obs.OnSamples(context.Background(), [][]byte{{0x01, 0x02}}, 0); err != nil {
			t.Fatalf("OnSamples(%s): %v", info.Codec, err)
		}
		if _, ok := obs.Result(); ok {
			t.Fatalf("Result(%s) = ok, want false", info.Codec)
		}
	}

	// 2. Corrupt ALAC packets fail open (non-fatal to M4A muxing) and drop result.
	validALAC := &ammp4.ALACParams{
		MaxSamplesPerFrame: 4096,
		SampleSize:         16,
		RiceHistoryMult:    40,
		RiceInitialHistory: 10,
		RiceLimit:          14,
		Channels:           2,
		SampleRate:         48000,
	}
	obs := newALACLoudnessObserver(2)
	if err := obs.OnInit(ammp4.SampleStreamInfo{
		Codec:          "alac",
		Timescale:      48000,
		ALACSampleRate: 48000,
		ALAC:           validALAC,
	}); err != nil {
		t.Fatalf("OnInit(alac): %v", err)
	}
	if err := obs.OnSamples(context.Background(), [][]byte{{0xff, 0xff}}, 0); err != nil {
		t.Fatalf("corrupt packet should be non-fatal, got err=%v", err)
	}
	if _, ok := obs.Result(); ok {
		t.Fatal("expected Result()=false after corrupt ALAC packet")
	}

	// 3. Context cancellation is propagated promptly.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	obs2 := newALACLoudnessObserver(2)
	_ = obs2.OnInit(ammp4.SampleStreamInfo{
		Codec:          "alac",
		Timescale:      48000,
		ALACSampleRate: 48000,
		ALAC:           validALAC,
	})
	pkts := buildSineALACPackets(48000, 16, 1000.0, 0.25, 16)
	if err := obs2.OnSamples(ctx, pkts, 0); !errors.Is(err, context.Canceled) {
		t.Fatalf("OnSamples(canceled) = %v, want context.Canceled", err)
	}
}

func TestFinalizeOneOffAlbumReplayGainRespectsOutputLock(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		proc := newMP4Processor(config.Default())
		noopKey := func(int, bool) (ammp4.SampleDecrypter, error) {
			return ammp4.SampleDecrypterFunc(func([]byte, ammp4.SampleEncryption) error { return nil }), nil
		}
		pkts := buildSineALACPackets(48000, 16, 1000.0, math.Pow(10, -14.0/20.0), 12)
		flacPath := filepath.Join(dir, "01. Track.flac")
		res, err := proc.decryptToFlatAudioFile(t.Context(), bytes.NewReader(buildTestALACFragmentedMP4WithLudt(t, 48000, 16, [][][]byte{pkts}, nil)), flacPath, noopKey, decryptToFlatOptions{
			outputFLAC:           true,
			flacCompressionLevel: 5,
			measureReplayGain:    true,
			workers:              2,
		})
		if err != nil {
			t.Fatalf("decrypt to FLAC: %v", err)
		}
		song := applemusic.Song{ID: "1", Name: "Track 1", ArtistName: "Artist", AlbumName: "Album", TrackNumber: 1, TrackCount: 1}
		tags := append(buildFLACTags(config.Default().Download, song, ""), res.pcmLoudness.toTrackTags().flacTags()...)
		if _, err := writeFLACMetadata(t.Context(), flacPath, tags, nil, nil); err != nil {
			t.Fatalf("writeFLACMetadata: %v", err)
		}

		// Simulate a concurrent writer holding processOutputLocks with a live .part file.
		unlock, err := processOutputLocks.acquireContext(t.Context(), flacPath)
		if err != nil {
			t.Fatalf("acquire output lock: %v", err)
		}
		unlocked := false
		releaseLock := func() {
			if !unlocked {
				unlocked = true
				unlock()
			}
		}
		defer releaseLock()
		livePart, err := os.CreateTemp(dir, stagingPattern(flacPath))
		if err != nil {
			t.Fatalf("create live .part: %v", err)
		}
		livePartPath := livePart.Name()
		if err := livePart.Close(); err != nil {
			t.Fatal(err)
		}

		cfg := config.Default()
		cfg.Download.ReplayGain = config.ReplayGainAlbum
		d := newTestDownloader(&Downloader{cfg: cfg})
		d.albumRG = newAlbumReplayGainCollector()
		d.albumRG.recordDownloadedWithLayout(flacPath, "flac", 1024, res.pcmLoudness, true)

		// While processOutputLocks is held, finalizeOneOffAlbumReplayGain must NOT
		// sweep the lock holder's live .part file.
		shortCtx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()
		d.finalizeOneOffAlbumReplayGain(shortCtx)

		if _, err := os.Stat(livePartPath); err != nil {
			t.Fatalf("live .part file was deleted while processOutputLocks was held: %v", err)
		}

		// Once released, a subsequent finalize acquires the lock, sweeps genuine
		// orphaned .part leftovers, and patches album ReplayGain tags.
		releaseLock()
		d.finalizeOneOffAlbumReplayGain(t.Context())
		if _, err := os.Stat(livePartPath); !os.IsNotExist(err) {
			t.Fatalf("orphaned .part survived unlocked finalize: stat err=%v", err)
		}
		gotTags, _ := readFLACVorbisTagMap(t, flacPath)
		if gotTags["REPLAYGAIN_ALBUM_GAIN"] == "" {
			t.Fatalf("expected REPLAYGAIN_ALBUM_GAIN written after unlock, got tags=%v", gotTags)
		}
	})
}

func TestWriteMP4ReplayGainDirectSerializesWithProcessOutputLocks(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		proc := newMP4Processor(config.Default())
		noopKey := func(int, bool) (ammp4.SampleDecrypter, error) {
			return ammp4.SampleDecrypterFunc(func([]byte, ammp4.SampleEncryption) error { return nil }), nil
		}
		pkts := buildSineALACPackets(48000, 16, 1000.0, math.Pow(10, -14.0/20.0), 12)
		m4aPath := filepath.Join(dir, "01. Track.m4a")
		if _, err := proc.decryptToFlatAudioFile(t.Context(), bytes.NewReader(buildTestALACFragmentedMP4WithLudt(t, 48000, 16, [][][]byte{pkts}, nil)), m4aPath, noopKey, decryptToFlatOptions{
			workers: 2,
		}); err != nil {
			t.Fatalf("decrypt to M4A: %v", err)
		}

		unlock, err := processOutputLocks.acquireContext(t.Context(), m4aPath)
		if err != nil {
			t.Fatalf("acquire output lock: %v", err)
		}
		unlocked := false
		releaseLock := func() {
			if !unlocked {
				unlocked = true
				unlock()
			}
		}

		done := make(chan error, 1)
		drained := false
		defer func() {
			releaseLock()
			if !drained {
				<-done
			}
		}()
		go func() {
			done <- writeMP4ReplayGainDirect(t.Context(), m4aPath, replayGainTags{
				AlbumGain: "-4.00 dB",
				AlbumPeak: "0.900000",
			}, nil, true)
		}()

		synctest.Wait()
		select {
		case err := <-done:
			drained = true
			t.Fatalf("writeMP4ReplayGainDirect bypassed processOutputLocks (err=%v)", err)
		default:
		}

		// Simulate MigrateALACToFLAC removing the superseded .m4a before releasing lock.
		if err := os.Remove(m4aPath); err != nil {
			t.Fatal(err)
		}
		releaseLock()

		err = <-done
		drained = true
		if !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("writeMP4ReplayGainDirect after unlink = %v, want os.ErrNotExist", err)
		}
		if _, statErr := os.Stat(m4aPath); !os.IsNotExist(statErr) {
			t.Fatalf("deleted .m4a was resurrected: stat err=%v", statErr)
		}
	})
}

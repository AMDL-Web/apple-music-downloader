package media

import (
	"bytes"
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	"amdl/internal/applemusic"
	"amdl/internal/config"
	"amdl/internal/domain"
	"amdl/internal/wrapper"

	mp4ff "github.com/Eyevinn/mp4ff/mp4"
	"github.com/SyngUp/amcore-hiro-go/cdnhttp"
	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
	flacpcm "github.com/tphakala/go-flac/pcm"
)

// buildTestALACEscapePacket constructs a valid uncompressed stereo ALAC packet
// of sampleCount samples (when sampleCount != 4096, sets hasSize=1 with explicit
// 32-bit output_samples header per Apple's ALAC bitstream format).
func buildTestALACEscapePacket(sampleCount, bitDepth, seed int, corruptTail bool) []byte {
	hasSize := sampleCount != flacEncoderBlockSize
	headerBits := 23
	if hasSize {
		headerBits += 32
	}
	totalBits := headerBits + sampleCount*2*bitDepth + 3
	pkt := make([]byte, (totalBits+7)/8)
	writeBits := func(bitPos int, val uint32, n int) {
		for i := range n {
			if (val>>uint(n-1-i))&1 != 0 {
				pos := bitPos + i
				pkt[pos>>3] |= 1 << uint(7-(pos&7))
			}
		}
	}
	// CPE(1, 3b) | instance(0, 4b) | unused(0, 12b) | hasSize(1b) | shift(0, 2b) | notCompressed(1, 1b)
	hdr := uint32(1<<20) | 1
	if hasSize {
		hdr |= 1 << 3
	}
	writeBits(0, hdr, 23)
	pos := 23
	if hasSize {
		writeBits(pos, uint32(sampleCount), 32)
		pos += 32
	}
	mask := uint32((uint64(1) << uint(bitDepth)) - 1)
	scale := int32(256)
	if bitDepth == 24 {
		scale = 4096
	}
	for i := range sampleCount {
		x := seed + i
		lv := int32((x%97)-48) * scale
		rv := int32(((x*13)%101)-50) * scale
		writeBits(pos, uint32(lv)&mask, bitDepth)
		pos += bitDepth
		writeBits(pos, uint32(rv)&mask, bitDepth)
		pos += bitDepth
	}
	writeBits(pos, 0b111, 3) // ID_END
	if corruptTail && len(pkt) >= 4 {
		copy(pkt[len(pkt)-4:], []byte{0x10, 0x60, 0x00, 0x00})
	}
	return pkt
}

func buildTestALACFragmentedMP4(t *testing.T, sampleRate, bitDepth int, frags [][][]byte) []byte {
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
	alacAtom := make([]byte, 8+len(cookie))
	binary.BigEndian.PutUint32(alacAtom[0:4], uint32(len(alacAtom)))
	copy(alacAtom[4:8], "alac")
	copy(alacAtom[8:], cookie)
	unknownALAC, err := mp4ff.DecodeBox(0, bytes.NewReader(alacAtom))
	if err != nil {
		t.Fatalf("decode alac atom: %v", err)
	}
	entry.AddChild(unknownALAC)
	trak.Mdia.Minf.Stbl.Stsd.AddChild(entry)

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

func TestRewriteFLACFrameNumberBoundaries(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name       string
		sampleRate int
		bitDepth   int
		blockSize  int
	}{
		{"16bit_44k1_full", 44100, 16, flacEncoderBlockSize},
		{"24bit_96k_full", 96000, 24, flacEncoderBlockSize},
		{"odd_rate_srExt_and_short_bsExt", 44101, 16, 1234},
	}

	targets := []uint64{0, 1, 127, 128, 2047, 2048, 65535, 65536}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pcm := synthFLACTestPCM(tc.blockSize, 2, tc.bitDepth)
			bps := tc.bitDepth / 8
			raw := make([]byte, tc.blockSize*2*bps)
			packInterleavedLE(raw, pcm, []int{0, 1}, tc.blockSize, bps)

			enc, err := flacpcm.NewFrameEncoder(flacpcm.Config{
				SampleRate:       tc.sampleRate,
				BitDepth:         tc.bitDepth,
				Channels:         2,
				CompressionLevel: 5,
				SkipMD5:          true,
			})
			if err != nil {
				t.Fatalf("NewFrameEncoder: %v", err)
			}
			var frame0 []byte
			if err := enc.EncodeInterleaved(raw, func(f []byte, _ int) error {
				frame0 = append([]byte(nil), f...)
				return nil
			}); err != nil {
				t.Fatalf("EncodeInterleaved: %v", err)
			}

			dec, err := flacpcm.NewFrameDecoder(enc.StreamInfoBytes())
			if err != nil {
				t.Fatalf("NewFrameDecoder: %v", err)
			}

			var scratch []byte
			for _, target := range targets {
				rewritten, err := rewriteFLACFrameNumber(frame0, 0, target, scratch)
				if err != nil {
					t.Fatalf("rewriteFLACFrameNumber(0 -> %d): %v", target, err)
				}
				gotPCM, gotBS, err := dec.DecodeInterleaved(rewritten)
				if err != nil {
					t.Fatalf("DecodeInterleaved(target=%d): %v", target, err)
				}
				if gotBS != tc.blockSize || !bytes.Equal(gotPCM, raw) {
					t.Fatalf("target=%d: decoded PCM mismatch (bs=%d want %d)", target, gotBS, tc.blockSize)
				}
				// Rewriting back from target -> 0 must reproduce frame0 byte-for-byte.
				back, err := rewriteFLACFrameNumber(rewritten, target, 0, nil)
				if err != nil {
					t.Fatalf("rewriteFLACFrameNumber(%d -> 0): %v", target, err)
				}
				if !bytes.Equal(back, frame0) {
					t.Fatalf("round-trip rewrite(%d -> 0) differed from original frame0", target)
				}
			}
		})
	}
}

func TestParallelFLACEncodeByteIdenticalToSequential(t *testing.T) {
	t.Parallel()

	params := ammp4.ALACParams{
		MaxSamplesPerFrame: flacEncoderBlockSize,
		SampleSize:         16,
		RiceHistoryMult:    40,
		RiceInitialHistory: 10,
		RiceLimit:          14,
		Channels:           2,
	}

	// Build 140 full 4096-sample packets (crossing the 127->128 2-byte UTF-8
	// frame number boundary) + 1 trailing short 1357-sample packet.
	const fullPkts = 140
	regularPkts := make([][]byte, 0, fullPkts+1)
	for i := range fullPkts {
		regularPkts = append(regularPkts, buildTestALACEscapePacket(flacEncoderBlockSize, 16, i*flacEncoderBlockSize, false))
	}
	regularPkts = append(regularPkts, buildTestALACEscapePacket(1357, 16, fullPkts*flacEncoderBlockSize, false))

	// Also test an irregular mid-stream packet size (2048 samples) to verify
	// automatic sequential fallback preserves byte-for-byte determinism.
	irregularPkts := make([][]byte, 0, 24)
	for i := range 24 {
		n := flacEncoderBlockSize
		if i == 7 {
			n = 2048
		}
		irregularPkts = append(irregularPkts, buildTestALACEscapePacket(n, 16, i*flacEncoderBlockSize, false))
	}

	run := func(t *testing.T, pkts [][]byte, workers int) []byte {
		t.Helper()
		outPath := filepath.Join(t.TempDir(), "out.flac")
		w, err := newFLACStreamWriter(flacStreamConfig{
			dstPath:          outPath,
			alacParams:       params,
			sampleRate:       44100,
			compressionLevel: 5,
			estSeconds:       20,
			tags:             []flacTag{{Key: "TITLE", Value: "Parallel Bit Exact"}},
		})
		if err != nil {
			t.Fatalf("newFLACStreamWriter: %v", err)
		}
		defer w.Abort()

		// Feed in two waves to exercise worker encoder reuse across waves.
		mid := len(pkts) / 2
		if err := w.WriteALACPackets(context.Background(), pkts[:mid], 0, workers); err != nil {
			t.Fatalf("WriteALACPackets wave 1: %v", err)
		}
		if err := w.WriteALACPackets(context.Background(), pkts[mid:], mid, workers); err != nil {
			t.Fatalf("WriteALACPackets wave 2: %v", err)
		}
		if _, err := w.Finalize(); err != nil {
			t.Fatalf("Finalize: %v", err)
		}
		raw, err := os.ReadFile(outPath)
		if err != nil {
			t.Fatalf("ReadFile: %v", err)
		}
		if _, _, err := flacpcm.DecodeInterleaved(bytes.NewReader(raw)); err != nil {
			t.Fatalf("DecodeInterleaved (MD5 + CRC check, workers=%d): %v", workers, err)
		}
		return raw
	}

	t.Run("regular_crosses_utf8_boundary_with_short_tail", func(t *testing.T) {
		t.Parallel()
		seqBytes := run(t, regularPkts, 1)
		parBytes := run(t, regularPkts, 8)
		if !bytes.Equal(seqBytes, parBytes) {
			t.Fatalf("parallel FLAC output (%d B) differs from sequential (%d B)", len(parBytes), len(seqBytes))
		}
	})

	t.Run("irregular_midstream_packet_fallback", func(t *testing.T) {
		t.Parallel()
		seqBytes := run(t, irregularPkts, 1)
		parBytes := run(t, irregularPkts, 8)
		if !bytes.Equal(seqBytes, parBytes) {
			t.Fatalf("irregular parallel FLAC output (%d B) differs from sequential (%d B)", len(parBytes), len(seqBytes))
		}
	})
}

func TestProgressiveFLACDecryptAndZeroCopyTagging(t *testing.T) {
	t.Parallel()

	// Build a 2-fragment ALAC fMP4 with 16 packets total, including a damaged
	// escape packet on the last sample of fragment 1 (cross-fragment conceal).
	frag1 := make([][]byte, 12)
	for i := range frag1 {
		frag1[i] = buildTestALACEscapePacket(flacEncoderBlockSize, 24, i*flacEncoderBlockSize, i == 11)
	}
	frag2 := [][]byte{
		buildTestALACEscapePacket(flacEncoderBlockSize, 24, 12*flacEncoderBlockSize, false),
		buildTestALACEscapePacket(flacEncoderBlockSize, 24, 13*flacEncoderBlockSize, false),
		buildTestALACEscapePacket(flacEncoderBlockSize, 24, 14*flacEncoderBlockSize, false),
		buildTestALACEscapePacket(flacEncoderBlockSize, 24, 15*flacEncoderBlockSize, false),
	}
	wire := buildTestALACFragmentedMP4(t, 48000, 24, [][][]byte{frag1, frag2})

	proc := newMP4Processor(config.Default())
	identityKeySource := func(int, bool) (ammp4.SampleDecrypter, error) {
		return ammp4.SampleDecrypterFunc(func([]byte, ammp4.SampleEncryption) error { return nil }), nil
	}
	cover := makeTestJPEG(t, 64, 64)
	tags := []flacTag{
		{Key: "TITLE", Value: "Progressive FLAC"},
		{Key: "ARTIST", Value: "Test Artist"},
		{Key: "LYRICS", Value: "[00:01.00]Instant tag write"},
	}

	audioStartOf := func(t *testing.T, path string) (int64, int64) {
		t.Helper()
		f, err := os.Open(path)
		if err != nil {
			t.Fatalf("open %s: %v", path, err)
		}
		defer f.Close()
		st, err := f.Stat()
		if err != nil {
			t.Fatalf("stat %s: %v", path, err)
		}
		_, audioStart, err := readFLACMetadataBlocks(f, st.Size())
		if err != nil {
			t.Fatalf("readFLACMetadataBlocks: %v", err)
		}
		return audioStart, st.Size()
	}

	t.Run("head_reserve_hit_is_zero_copy_inplace_with_conceal", func(t *testing.T) {
		t.Parallel()
		outPath := filepath.Join(t.TempDir(), "progressive.flac")
		res, err := proc.decryptToFlatAudioFile(context.Background(), bytes.NewReader(wire), outPath, identityKeySource, decryptToFlatOptions{
			verifyInline:         true,
			concealALACEscape:    true,
			outputFLAC:           true,
			flacCompressionLevel: 5,
			headReserveHint: &headReserveHint{
				durationMS:  2000,
				hasLyrics:   true,
				embedCover:  true,
				embedLyrics: true,
				coverBytes:  len(cover),
			},
			workers: 4,
		})
		if err != nil {
			t.Fatalf("decryptToFlatAudioFile(outputFLAC): %v", err)
		}
		if res.outputCodec != "flac" {
			t.Fatalf("outputCodec = %q, want flac", res.outputCodec)
		}
		if !res.check.verified || res.check.err != nil {
			t.Fatalf("inlineCheck = %+v, want verified with nil err", res.check)
		}
		if res.check.alacDamage == nil || !res.check.alacDamage.Concealed {
			t.Fatalf("expected concealed ALACDamage from cross-fragment escape frame, got %+v", res.check.alacDamage)
		}

		audioStartBefore, sizeBefore := audioStartOf(t, outPath)
		skipped, err := writeFLACMetadata(context.Background(), outPath, tags, cover, nil)
		if err != nil {
			t.Fatalf("writeFLACMetadata: %v", err)
		}
		if skipped != 0 {
			t.Fatalf("coverSkippedSize = %d, want 0", skipped)
		}
		audioStartAfter, sizeAfter := audioStartOf(t, outPath)
		if audioStartAfter != audioStartBefore || sizeAfter != sizeBefore {
			t.Fatalf("expected zero-copy in-place tag write: audioStart %d->%d size %d->%d",
				audioStartBefore, audioStartAfter, sizeBefore, sizeAfter)
		}

		// Verify FLAC decodes cleanly with MD5 verification and retains tags + lyrics.
		f, err := os.Open(outPath)
		if err != nil {
			t.Fatal(err)
		}
		_, si, err := flacpcm.DecodeInterleaved(f)
		_ = f.Close()
		if err != nil {
			t.Fatalf("DecodeInterleaved: %v", err)
		}
		if si.SampleRate != 48000 || si.BitDepth != 24 || si.TotalSamples != 16*flacEncoderBlockSize {
			t.Fatalf("unexpected STREAMINFO: %+v", si)
		}
		if got, ok := readFLACLyrics(outPath); !ok || got != "[00:01.00]Instant tag write" {
			t.Fatalf("readFLACLyrics = (%q, %v)", got, ok)
		}
		// Subsequent lyrics rewrite must also remain in-place (zero audio copy).
		if err := rewriteFLACLyrics(context.Background(), outPath, "[00:02.00]Updated in place", nil); err != nil {
			t.Fatalf("rewriteFLACLyrics: %v", err)
		}
		if _, sizeAfterLyrics := audioStartOf(t, outPath); sizeAfterLyrics != sizeAfter {
			t.Fatalf("rewriteFLACLyrics shifted file size: %d -> %d", sizeAfter, sizeAfterLyrics)
		}
	})

	t.Run("head_reserve_overflow_and_excess_slack_fallback", func(t *testing.T) {
		t.Parallel()
		// 1. Overflow: reserve only 64 bytes, write cover > 64 bytes -> streaming fallback.
		overflowPath := filepath.Join(t.TempDir(), "overflow.flac")
		if _, err := proc.decryptToFlatAudioFile(context.Background(), bytes.NewReader(wire), overflowPath, identityKeySource, decryptToFlatOptions{
			verifyInline:         true,
			outputFLAC:           true,
			flacCompressionLevel: 5,
			headReserve:          64,
			workers:              4,
		}); err != nil {
			t.Fatalf("decrypt overflow fixture: %v", err)
		}
		if _, err := writeFLACMetadata(context.Background(), overflowPath, tags, cover, nil); err != nil {
			t.Fatalf("writeFLACMetadata overflow: %v", err)
		}
		f, err := os.Open(overflowPath)
		if err != nil {
			t.Fatal(err)
		}
		_, _, err = flacpcm.DecodeInterleaved(f)
		_ = f.Close()
		if err != nil {
			t.Fatalf("DecodeInterleaved after overflow fallback: %v", err)
		}

		// 2. Excess slack: reserve 512 KiB for a cover, then pass cover=nil -> trims padding to ~16 KiB.
		slackPath := filepath.Join(t.TempDir(), "slack.flac")
		if _, err := proc.decryptToFlatAudioFile(context.Background(), bytes.NewReader(wire), slackPath, identityKeySource, decryptToFlatOptions{
			verifyInline:         true,
			outputFLAC:           true,
			flacCompressionLevel: 5,
			headReserve:          512 << 10,
			workers:              4,
		}); err != nil {
			t.Fatalf("decrypt slack fixture: %v", err)
		}
		_, sizeBefore := audioStartOf(t, slackPath)
		if _, err := writeFLACMetadata(context.Background(), slackPath, tags, nil, nil); err != nil {
			t.Fatalf("writeFLACMetadata slack trim: %v", err)
		}
		_, sizeAfter := audioStartOf(t, slackPath)
		if sizeAfter >= sizeBefore-(256<<10) {
			t.Fatalf("expected excess slack to be trimmed: before=%d after=%d", sizeBefore, sizeAfter)
		}
		f2, err := os.Open(slackPath)
		if err != nil {
			t.Fatal(err)
		}
		_, _, err = flacpcm.DecodeInterleaved(f2)
		_ = f2.Close()
		if err != nil {
			t.Fatalf("DecodeInterleaved after slack trim: %v", err)
		}
	})
}

type progressiveFLACSpyBackend struct {
	mediaBackend
	tagFLACCalled   bool
	transcodeCalled bool
	coverSkipped    int
}

func (s *progressiveFLACSpyBackend) tagFLAC(_ context.Context, _ stagedFile, _ applemusic.Song, _ embeddedTags, _ []byte) (int, error) {
	s.tagFLACCalled = true
	return s.coverSkipped, nil
}

func (s *progressiveFLACSpyBackend) transcodeToFLAC(ctx context.Context, staged stagedFile, song applemusic.Song, extra embeddedTags, cover []byte, level int) (stagedFile, flacTranscodeResult, func(), error) {
	s.transcodeCalled = true
	return s.mediaBackend.transcodeToFLAC(ctx, staged, song, extra, cover, level)
}

func TestFinalizeTrackOutputProgressiveFLACSkipsTranscode(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	cfg.Download.LosslessFormat = config.LosslessFormatFLAC
	cfg.Download.CheckIntegrity = false

	d := newTestDownloader(&Downloader{cfg: cfg})
	spy := &progressiveFLACSpyBackend{
		mediaBackend: simulatedMedia{cfg: cfg, outputs: newOutputSet()},
		coverSkipped: flacMaxMetadataBlockBytes + 1024,
	}
	rep := &recordingReporter{}
	item := &domain.JobItem{ID: "i1", AdamID: "100", Codec: "alac"}

	var taggingMessages []string
	set := func(status domain.ItemStatus, msg string, _ func(*domain.ItemProgress)) {
		if status == domain.ItemTagging {
			taggingMessages = append(taggingMessages, msg)
		}
	}

	err := d.finalizeTrackOutput(context.Background(), spy, trackOutput{
		job:      domain.Job{ID: "j1"},
		item:     item,
		reporter: rep,
		song:     applemusic.Song{ID: "100", Name: "Track"},
		codec:    "alac",
		staged:   stagedFile{path: "/tmp/flat-1.flac", codec: "flac"},
		outPath:  "/music/01. Track.flac",
		labels:   enhancedOutputLabels,
	}, set)
	if err != nil {
		t.Fatalf("finalizeTrackOutput: %v", err)
	}
	if !spy.tagFLACCalled {
		t.Fatal("expected backend.tagFLAC to be called for already-FLAC staged file")
	}
	if spy.transcodeCalled {
		t.Fatal("backend.transcodeToFLAC must NOT be called when progressive FLAC already ran")
	}
	if item.Codec != "flac" {
		t.Fatalf("item.Codec = %q, want flac", item.Codec)
	}
	if len(taggingMessages) == 0 || taggingMessages[0] != enhancedOutputLabels.tagging {
		t.Fatalf("taggingMessages = %v, want first=%q", taggingMessages, enhancedOutputLabels.tagging)
	}
	foundOversizedEvent := false
	for _, ev := range rep.events {
		if ev.Type == domain.EventStandaloneCoverFailed && ev.Phase == "embed_cover" {
			foundOversizedEvent = true
			break
		}
	}
	if !foundOversizedEvent {
		t.Fatal("expected EventStandaloneCoverFailed for oversized FLAC cover")
	}
}

type noopWrapperDecrypter struct{}

func (noopWrapperDecrypter) DecryptSample([]byte) {}

func TestProgressiveFLACRealMediaLiveDecryptAndVerify(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Download.TempDir = dir
	cfg.Download.DownloadsDir = dir
	cfg.Download.LosslessFormat = config.LosslessFormatFLAC
	cfg.Download.FLACCompressionLevel = 5
	cfg.Download.CheckIntegrity = true
	cfg.Download.EmbedCover = true

	frag1 := make([][]byte, 12)
	for i := range frag1 {
		frag1[i] = buildTestALACEscapePacket(flacEncoderBlockSize, 16, i*flacEncoderBlockSize, false)
	}
	wire := buildTestALACFragmentedMP4(t, 44100, 16, [][][]byte{frag1})

	// Write checkpoint file and stream it through liveDecryptSession (no keys).
	ckptPath := filepath.Join(dir, "track.ckpt")
	if err := os.WriteFile(ckptPath, wire, 0o644); err != nil {
		t.Fatal(err)
	}

	w := fakeDownloaderWrapper{
		keys: func(context.Context, string, []string, bool) error { return nil },
		key: func(context.Context, string, string) (wrapper.SampleDecrypter, error) {
			return noopWrapperDecrypter{}, nil
		},
	}
	d := newTestDownloader(&Downloader{cfg: cfg, wrapper: w})
	rm := realMedia{d: d}
	stream := cdnhttp.NewCheckpointStream(ckptPath, int64(len(wire)), int64(len(wire)))
	stream.MarkEOF()
	live := startLiveDecrypt(context.Background(), d, rm, "alac", "100", []string{"skd://k1"}, headReserveSpec{
		durationMS: 1200,
		hasLyrics:  true,
	}, closedKeyPrefetchCh, func() bool { return true }, stream)
	<-live.done

	staged, cleanup, _, err := live.takeResult()
	if err != nil {
		t.Fatalf("liveDecrypt(lossless_format=flac): %v", err)
	}
	defer cleanup()

	if staged.codec != "flac" {
		t.Fatalf("staged.codec = %q, want flac", staged.codec)
	}
	if !isFLACFilePath(staged.path) {
		t.Fatalf("staged.path = %q, want .flac temp file", staged.path)
	}
	if err := rm.verify(context.Background(), staged); err != nil {
		t.Fatalf("realMedia.verify(staged flac): %v", err)
	}
	if sr, err := rm.sampleRate(staged); err != nil || sr != 44100 {
		t.Fatalf("realMedia.sampleRate(staged flac) = (%d, %v), want (44100, nil)", sr, err)
	}

	cover := makeTestJPEG(t, 64, 64)
	skipped, err := rm.tagFLAC(context.Background(), staged, applemusic.Song{
		ID:         "100",
		Name:       "Live FLAC Track",
		ArtistName: "Live Artist",
		AlbumName:  "Live Album",
	}, embeddedTags{lyrics: "[00:01.00]Hello live FLAC"}, cover)
	if err != nil || skipped != 0 {
		t.Fatalf("realMedia.tagFLAC = (%d, %v), want (0, nil)", skipped, err)
	}
	if got, ok := readFLACLyrics(staged.path); !ok || got != "[00:01.00]Hello live FLAC" {
		t.Fatalf("readFLACLyrics = (%q, %v)", got, ok)
	}
	f, err := os.Open(staged.path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, _, err := flacpcm.DecodeInterleaved(f); err != nil {
		t.Fatalf("DecodeInterleaved after live FLAC + tagFLAC: %v", err)
	}
}

func TestLiveDecryptSlotsForStorage(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name         string
		decryptSlots int
		maxProcs     int
		localFast    bool
		want         int
	}{
		{"network_fs_stays_conservative", 12, 12, false, maxLiveDecryptSessions},
		{"low_core_local_stays_conservative", 12, 2, true, maxLiveDecryptSessions},
		{"multi_core_local_scales_to_6", 12, 8, true, maxLocalLiveDecryptSessions},
		{"bounded_by_decrypt_slots", 4, 12, true, 4},
		{"minimum_one_slot", 0, 12, true, 1},
	}
	for _, tc := range cases {
		if got := liveDecryptSlotsForStorage(tc.decryptSlots, tc.maxProcs, tc.localFast); got != tc.want {
			t.Errorf("%s: liveDecryptSlotsForStorage(%d, %d, %v) = %d, want %d",
				tc.name, tc.decryptSlots, tc.maxProcs, tc.localFast, got, tc.want)
		}
	}

	// Non-existent nested temp dir must resolve its existing ancestor cleanly.
	dir := t.TempDir()
	nested := filepath.Join(dir, "does", "not", "exist", "yet")
	if got := existingTempAncestor(nested); got != dir {
		t.Fatalf("existingTempAncestor(%q) = %q, want %q", nested, got, dir)
	}
}

func BenchmarkWriteFLACMetadataInPlace(b *testing.B) {
	dir := b.TempDir()
	frags := make([][][]byte, 1)
	frags[0] = make([][]byte, 64)
	for i := range frags[0] {
		frags[0][i] = buildTestALACEscapePacket(flacEncoderBlockSize, 16, i*flacEncoderBlockSize, false)
	}
	wire := buildTestALACFragmentedMP4(&testing.T{}, 44100, 16, frags)
	cover := makeTestJPEG(&testing.T{}, 128, 128)
	tags := []flacTag{
		{Key: "TITLE", Value: "Bench Track"},
		{Key: "ARTIST", Value: "Bench Artist"},
		{Key: "ALBUM", Value: "Bench Album"},
		{Key: "LYRICS", Value: "[00:01.00]Bench lyrics line"},
	}

	proc := newMP4Processor(config.Default())
	identityKeySource := func(int, bool) (ammp4.SampleDecrypter, error) {
		return ammp4.SampleDecrypterFunc(func([]byte, ammp4.SampleEncryption) error { return nil }), nil
	}
	flacPath := filepath.Join(dir, "bench.flac")
	if _, err := proc.decryptToFlatAudioFile(context.Background(), bytes.NewReader(wire), flacPath, identityKeySource, decryptToFlatOptions{
		verifyInline:         true,
		outputFLAC:           true,
		flacCompressionLevel: 5,
		headReserveHint: &headReserveHint{
			durationMS:  6000,
			hasLyrics:   true,
			embedCover:  true,
			embedLyrics: true,
			coverBytes:  len(cover),
		},
		workers: 4,
	}); err != nil {
		b.Fatalf("setup progressive flac: %v", err)
	}

	b.ResetTimer()
	for b.Loop() {
		if _, err := writeFLACMetadata(context.Background(), flacPath, tags, cover, nil); err != nil {
			b.Fatalf("writeFLACMetadata: %v", err)
		}
	}
}

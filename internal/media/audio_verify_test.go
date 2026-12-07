package media

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"amdl/internal/config"
	"amdl/internal/wrapper"
	ammp4 "github.com/AMDL-Web/amcore-go/mp4"
	mp4ff "github.com/Eyevinn/mp4ff/mp4"
)

func generateProgressiveCodecFile(t testing.TB, encoder, channels, rate, bitrate string) string {
	t.Helper()
	return generateProgressiveCodecFileWithDuration(t, encoder, channels, rate, bitrate, "3")
}

func generateProgressiveCodecFileWithDuration(t testing.TB, encoder, channels, rate, bitrate, duration string) string {
	t.Helper()
	args := []string{
		"-nostdin", "-y", "-v", "error",
		"-f", "lavfi", "-i", "anoisesrc=d=" + duration + ":a=0.3:r=" + rate,
		"-ac", channels,
		"-c:a", encoder,
	}
	if bitrate != "" {
		args = append(args, "-b:a", bitrate)
	}
	args = append(args, "-f", "mp4")
	key := "prog-" + encoder + "-" + channels + "-" + rate + "-" + bitrate + "-d" + duration
	return writeCachedFFmpegFixture(t, key, encoder+"-"+channels+"ch-"+duration+"s.m4a", args...)
}

func TestQuickIntegrityPureGoDolbyAC3AndEAC3(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		encoder  string
		codec    string
		channels string
		rate     string
		bitrate  string
	}{
		{"ac3-stereo-48k", "ac3", "ac-3", "2", "48000", "256k"},
		{"ac3-51-48k", "ac3", "ac-3", "6", "48000", "384k"},
		{"ac3-stereo-44k1", "ac3", "ac-3", "2", "44100", "192k"},
		{"eac3-stereo-48k", "eac3", "ec-3", "2", "48000", "256k"},
		{"eac3-51-48k", "eac3", "ec-3", "6", "48000", "448k"},
	}

	cfg := config.Default()
	proc := newMP4Processor(cfg)

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := generateProgressiveCodecFile(t, tc.encoder, tc.channels, tc.rate, tc.bitrate)
			if err := proc.checkIntegrityQuick(context.Background(), path); err != nil {
				t.Fatalf("clean %s failed pure-Go quick check: %v", tc.name, err)
			}

			f := loadQuickFixture(t, path)
			mid := f.locs[len(f.locs)/2]

			// Single-bit flip in the middle of a mid-track packet must fail CRC-16.
			bitFlipped := f.save(t, f.damaged(func(d []byte) {
				d[mid.Offset+int64(mid.Size/2)] ^= 0x01
			}))
			err := proc.checkIntegrityQuick(context.Background(), bitFlipped)
			if err == nil || !strings.Contains(err.Error(), "crc") {
				t.Fatalf("%s single-bit flip quick check = %v, want crc error", tc.name, err)
			}

			// Corrupt syncword must fail.
			badSync := f.save(t, f.damaged(func(d []byte) {
				d[mid.Offset] ^= 0xff
			}))
			err = proc.checkIntegrityQuick(context.Background(), badSync)
			if err == nil || !strings.Contains(err.Error(), "syncword") {
				t.Fatalf("%s bad syncword quick check = %v, want syncword error", tc.name, err)
			}

			// AC-3 track must reject a packet with an E-AC-3 bsid; E-AC-3 multi-substream
			// concatenation of two valid syncframes must pass.
			pkt := append([]byte(nil), f.data[mid.Offset:mid.Offset+int64(mid.Size)]...)
			if tc.codec == "ac-3" {
				// Flip a bit in the first 5/8 (crc1 region) -> must report crc1.
				badCRC1 := append([]byte(nil), pkt...)
				badCRC1[len(badCRC1)/4] ^= 0x01
				if err := verifyDolbyPacket("ac-3", badCRC1); err == nil || !strings.Contains(err.Error(), "crc1") {
					t.Fatalf("%s crc1-region flip = %v, want crc1 error", tc.name, err)
				}
				// Flip a bit in the trailing 3/8 (crc2-only region, after crc1End) -> must pass crc1 and fail crc2.
				badCRC2 := append([]byte(nil), pkt...)
				badCRC2[len(badCRC2)-1] ^= 0x01
				if err := verifyDolbyPacket("ac-3", badCRC2); err == nil || !strings.Contains(err.Error(), "crc2") {
					t.Fatalf("%s crc2-region flip = %v, want crc2 error", tc.name, err)
				}
			}
			if tc.codec == "ec-3" {
				doubled := append(append([]byte(nil), pkt...), pkt...)
				if err := verifyDolbyPacket("ec-3", doubled); err != nil {
					t.Fatalf("multi-substream ec-3 packet rejected: %v", err)
				}
				// Trailing stray byte after valid syncframe must fail.
				if err := verifyDolbyPacket("ec-3", append(pkt, 0x00)); err == nil {
					t.Fatal("ec-3 packet with trailing stray byte passed")
				}
			}
		})
	}
}

func TestVerifyAACPacketSyntacticChecks(t *testing.T) {
	t.Parallel()
	// Generate real mono, stereo, and 5.1 AAC files and ensure every single packet passes.
	cfg := config.Default()
	proc := newMP4Processor(cfg)

	for _, tc := range []struct {
		name     string
		channels string
		bitrate  string
	}{
		{"mono", "1", "96k"},
		{"stereo", "2", "192k"},
		{"5.1", "6", "384k"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := generateProgressiveCodecFile(t, "aac", tc.channels, "48000", tc.bitrate)
			if err := proc.checkIntegrityQuick(context.Background(), path); err != nil {
				t.Fatalf("clean %s AAC failed quick check without ffmpeg: %v", tc.name, err)
			}
		})
	}

	// Valid leading DSE + CPE (instance 0, common_window=1, ics_reserved=0, long max_sfb=40, ms_mask=1).
	// DSE: id=4 (100), tag=0 (0000), byte_align=1 (1) -> 0x81; count=2 -> 0x02; 2 payload bytes -> 0xaa, 0xbb.
	// CPE: id=1 (001), tag=0 (0000), common_window=1 (1) -> 0x21;
	//      ics_reserved=0 (0), window_seq=0 (00), window_shape=0 (0), max_sfb=40 (101000) -> 0x0a, 0x0...
	//      predictor=0 (0), ms_mask=1 (01), pad -> 0b00001010_00001000 = 0x0a, 0x08.
	dsePlusCPE := []byte{0x81, 0x02, 0xaa, 0xbb, 0x21, 0x0a, 0x08, 0x00}
	if err := verifyAACPacket(dsePlusCPE, 2); err != nil {
		t.Fatalf("valid DSE+CPE packet rejected: %v", err)
	}

	// Valid leading FIL (count=2 bytes) + SCE (instance 0, global_gain=0x80, ics_reserved=0, long max_sfb=20).
	// FIL: id=6 (110), count=2 (0010) -> 0xc2 (7 bits), 2 bytes payload = 16 bits -> 23 bits total;
	// easier to test exact bit layout with verifyAACPacket on clean error cases below:
	badCases := []struct {
		name          string
		pkt           []byte
		channelConfig byte
	}{
		{"empty", nil, 2},
		{"all-0xff", []byte{0xff, 0xff, 0xff, 0xff}, 2},
		{"bare-ID_END-nonzero-pad", []byte{0xe1}, 2},
		{"ID_END-with-extra-bytes", []byte{0xe0, 0x00}, 2},
		{"stereo-nonzero-CPE-instance", []byte{0x23, 0x00, 0x00, 0x00}, 2},
		{"stereo-LFE-element", []byte{0x60, 0x00, 0x00, 0x00}, 2},
		{"non-zero-ics_reserved_bit", []byte{0x21, 0x80, 0x00, 0x00}, 2},
		{"invalid-max_sfb-63", []byte{0x21, 0x0f, 0xc0, 0x00}, 2},
		{"reserved-ms_mask-3", []byte{0x21, 0x0a, 0x18, 0x00}, 2},
		{"truncated-DSE", []byte{0x81, 0x10, 0xaa, 0xbb}, 2},
		{"truncated-FIL", []byte{0xc5, 0xaa, 0xbb}, 2},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			if err := verifyAACPacket(tc.pkt, tc.channelConfig); err == nil {
				t.Fatalf("verifyAACPacket(%s) = nil, want error", tc.name)
			}
		})
	}
}

func TestProgressiveMuxInlineVerifyAndPlausibilityForAACAndDolby(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}

	cases := []struct {
		name     string
		encoder  string
		codecArg string
		movflags string
	}{
		{"aac", "aac", "aac", "frag_keyframe+empty_moov+default_base_moof"},
		{"ec3", "eac3", "ec3", "frag_keyframe+empty_moov+default_base_moof+delay_moov"},
		{"ac3", "ac3", "ac3", "frag_keyframe+empty_moov+default_base_moof+delay_moov"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			plain := generateFragmentedAudio(t, tc.encoder, tc.movflags, "2", "500000")

			// 1. Clean stream verifies inline with zero ffmpeg, and stale key is refreshed via plausibility!
			const xorKey byte = 0x5a
			inFile, err := mp4ff.DecodeFile(bytes.NewReader(plain))
			if err != nil {
				t.Fatalf("DecodeFile: %v", err)
			}
			for _, seg := range inFile.Segments {
				for _, frag := range seg.Fragments {
					for i := range frag.Mdat.Data {
						frag.Mdat.Data[i] ^= xorKey
					}
				}
			}
			var encrypted bytes.Buffer
			if err := inFile.Encode(&encrypted); err != nil {
				t.Fatalf("Encode encrypted: %v", err)
			}

			tmp := t.TempDir()
			cfg := config.Default()
			cfg.Download.CheckIntegrity = true

			var invalidated []string
			keyCalls := 0
			d := newTestDownloader(&Downloader{
				cfg: cfg,
				mp4: newMP4Processor(cfg),
				wrapper: fakeDownloaderWrapper{
					invalidateKey: func(uri string) { invalidated = append(invalidated, uri) },
					key: func(_ context.Context, _, _ string) (wrapper.SampleDecrypter, error) {
						keyCalls++
						if keyCalls == 1 {
							return xorSampleDecrypter{mask: 0x00}, nil // stale key -> garbage
						}
						return xorSampleDecrypter{mask: xorKey}, nil // fresh key -> clean
					},
				},
			})

			outPath := filepath.Join(tmp, tc.name+"-refreshed.m4a")
			var gotCheck inlineAudioCheck
			media := realMedia{d: d}
			if err := media.decrypt(context.Background(), decryptRequest{
				codec:  tc.codecArg,
				songID: "song-1",
				input:  bytes.NewReader(encrypted.Bytes()),
				size:   int64(encrypted.Len()),
				staged: stagedFile{path: outPath},
				keys:   []string{"skd://stale-" + tc.name},
			}, decryptHooks{
				ready:         func() {},
				inlineChecked: func(c inlineAudioCheck) { gotCheck = c },
			}); err != nil {
				t.Fatalf("%s decrypt with stale key failed: %v", tc.name, err)
			}
			if len(invalidated) != 1 || keyCalls != 2 {
				t.Fatalf("%s invalidated=%v keyCalls=%d, want 1 invalidation and 2 key calls", tc.name, invalidated, keyCalls)
			}
			if !gotCheck.verified || gotCheck.err != nil || gotCheck.sampleCount == 0 {
				t.Fatalf("%s inline check = %+v, want verified clean", tc.name, gotCheck)
			}
			// Verify uses inline result + header-only container layout check, never ffmpeg.
			if err := media.verify(context.Background(), stagedFile{path: outPath, inlineCheck: &gotCheck}); err != nil {
				t.Fatalf("%s verify after inline pass failed: %v", tc.name, err)
			}

			// 2. Mid-track single corrupted packet is caught inline without ffmpeg!
			corruptFile, err := mp4ff.DecodeFile(bytes.NewReader(plain))
			if err != nil {
				t.Fatalf("DecodeFile plain: %v", err)
			}
			if len(corruptFile.Segments) == 0 || len(corruptFile.Segments[0].Fragments) == 0 {
				t.Fatal("fixture has no fragments")
			}
			lastFrag := corruptFile.Segments[0].Fragments[len(corruptFile.Segments[0].Fragments)-1]
			for i := range lastFrag.Mdat.Data {
				lastFrag.Mdat.Data[i] = 0xff
			}
			var corruptBuf bytes.Buffer
			if err := corruptFile.Encode(&corruptBuf); err != nil {
				t.Fatalf("Encode corrupt: %v", err)
			}
			badOut := filepath.Join(tmp, tc.name+"-corrupt.m4a")
			res, err := d.mp4.decryptToFlatAudioFile(context.Background(), bytes.NewReader(corruptBuf.Bytes()), badOut, identityKeySource, decryptToFlatOptions{
				verifyInline: true,
			})
			if err != nil {
				t.Fatalf("%s corrupt decryptToFlatAudioFile failed unexpectedly: %v", tc.name, err)
			}
			if !res.check.verified || res.check.err == nil {
				t.Fatalf("%s corrupt inline check = %+v, want verified with non-nil err", tc.name, res.check)
			}
			checkCopy := res.check
			if err := media.verify(context.Background(), stagedFile{path: badOut, inlineCheck: &checkCopy}); err == nil {
				t.Fatalf("%s verify passed corrupt inline result", tc.name)
			}
		})
	}

	// Ensure checkIntegrityQuick works on an empty file error cleanly.
	empty := filepath.Join(t.TempDir(), "empty.m4a")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	if err := newMP4Processor(cfg).checkIntegrityQuick(context.Background(), empty); err == nil {
		t.Fatal("checkIntegrityQuick passed empty file")
	}
}

// ac3CRC16Bitwise is an independent bit-at-a-time oracle for ETSI TS 102 366
// CRC-16 (poly 0x8005, MSB-first, init 0x0000, no final XOR).
func ac3CRC16Bitwise(data []byte) uint16 {
	const poly uint16 = 0x8005
	var crc uint16
	for _, b := range data {
		crc ^= uint16(b) << 8
		for range 8 {
			if crc&0x8000 != 0 {
				crc = (crc << 1) ^ poly
			} else {
				crc <<= 1
			}
		}
	}
	return crc
}

func TestAC3CRC16ReferenceAndEdges(t *testing.T) {
	t.Parallel()

	// Standard CRC-16/BUYPASS check vector ("123456789" -> 0xFEE8).
	if got := ac3CRC16([]byte("123456789")); got != 0xFEE8 {
		t.Fatalf("ac3CRC16(\"123456789\") = 0x%04x, want 0xfee8", got)
	}

	// Deterministic pseudo-random payload buffer large enough for all alignments and sizes.
	const maxSize = 65536
	buf := make([]byte, maxSize+16)
	var state uint64 = 0x9e3779b97f4a7c15
	for i := range buf {
		state ^= state >> 12
		state ^= state << 25
		state ^= state >> 27
		buf[i] = byte((state * 0x2545f4914f6cdd1d) >> 56)
	}

	// Exhaustive lengths 0..128 across every alignment mod 8.
	for n := 0; n <= 128; n++ {
		for align := range 8 {
			in := buf[align : align+n]
			want := ac3CRC16Bitwise(in)
			if got := ac3CRC16(in); got != want {
				t.Fatalf("len=%d align=%d: ac3CRC16 = 0x%04x, want 0x%04x", n, align, got, want)
			}
		}
	}

	// Realistic Dolby AC-3 / E-AC-3 payload sizes, 3-way block boundaries, and bulk sizes.
	for _, n := range []int{
		191, 192, 193, 255, 256, 257, 382, 383, 384, 385, 391, 392, 393,
		518, 638, 767, 768, 769, 832, 958, 1022, 1534, 1598, 1790, 2558, 3070, 3072, 4094, 4096, maxSize,
	} {
		for _, align := range []int{0, 2, 7} {
			in := buf[align : align+n]
			want := ac3CRC16Bitwise(in)
			if got := ac3CRC16(in); got != want {
				t.Fatalf("len=%d align=%d: ac3CRC16 = 0x%04x, want 0x%04x", n, align, got, want)
			}
		}
	}

	// Edge patterns: all-zero, all-0xFF, and single-bit impulses across a full 3-way block + tail.
	zeros := make([]byte, 512)
	if got := ac3CRC16(zeros); got != 0 {
		t.Fatalf("all-zero ac3CRC16 = 0x%04x, want 0", got)
	}
	ones := bytes.Repeat([]byte{0xff}, 512)
	if got, want := ac3CRC16(ones), ac3CRC16Bitwise(ones); got != want {
		t.Fatalf("all-0xff ac3CRC16 = 0x%04x, want 0x%04x", got, want)
	}
	impulse := make([]byte, 400)
	for byteIdx := range impulse {
		for bit := range 8 {
			impulse[byteIdx] = 1 << bit
			if got, want := ac3CRC16(impulse), ac3CRC16Bitwise(impulse); got != want {
				t.Fatalf("impulse byte=%d bit=%d: got 0x%04x, want 0x%04x", byteIdx, bit, got, want)
			}
			impulse[byteIdx] = 0
		}
	}

	// CRC self-check property: appending big-endian CRC yields 0, single-bit flip breaks it.
	for _, n := range []int{0, 1, 7, 8, 9, 15, 16, 17, 63, 64, 65, 3070} {
		msg := append([]byte(nil), buf[2:2+n]...)
		crc := ac3CRC16(msg)
		withCRC := append(msg, byte(crc>>8), byte(crc))
		if got := ac3CRC16(withCRC); got != 0 {
			t.Fatalf("self-check len=%d: got 0x%04x, want 0", n, got)
		}
		withCRC[len(withCRC)/2] ^= 0x01
		if got := ac3CRC16(withCRC); got == 0 {
			t.Fatalf("flipped bit len=%d unexpectedly passed CRC", n)
		}
	}
}

var ac3CRC16BenchSink uint16

func BenchmarkAC3CRC16(b *testing.B) {
	const maxSize = 65536
	buf := make([]byte, maxSize+16)
	var state uint64 = 0x123456789abcdef0
	for i := range buf {
		state ^= state >> 12
		state ^= state << 25
		state ^= state >> 27
		buf[i] = byte((state * 0x2545f4914f6cdd1d) >> 56)
	}

	sizes := []struct {
		name string
		n    int
	}{
		{"518B_ac3_192k_crc1", 518},
		{"1022B_ac3_256k", 1022},
		{"1534B_ac3_384k", 1534},
		{"1790B_eac3_448k", 1790},
		{"3070B_eac3_768k_atmos", 3070},
		{"64KiB_bulk", 65536},
	}

	for _, tc := range sizes {
		b.Run(tc.name, func(b *testing.B) {
			// Match real verifyDolbyPacket slice alignment (frame[2:frameBytes]).
			data := buf[2 : 2+tc.n]
			b.SetBytes(int64(tc.n))
			b.ReportAllocs()
			var acc uint16
			for b.Loop() {
				acc ^= ac3CRC16(data)
			}
			ac3CRC16BenchSink = acc
		})
	}
}

func firstSampleFromMP4(b *testing.B, path string) []byte {
	b.Helper()
	f, err := os.Open(path)
	if err != nil {
		b.Fatal(err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		b.Fatal(err)
	}
	layout, err := ammp4.InspectMP4Layout(f, info.Size())
	if err != nil {
		b.Fatal(err)
	}
	if len(layout.Tracks) == 0 || len(layout.Tracks[0].Samples) == 0 {
		b.Fatalf("no samples in %s", path)
	}
	loc := layout.Tracks[0].Samples[len(layout.Tracks[0].Samples)/2]
	pkt := make([]byte, loc.Size)
	if _, err := f.ReadAt(pkt, loc.Offset); err != nil {
		b.Fatal(err)
	}
	return pkt
}

func BenchmarkVerifyDolbyPacket(b *testing.B) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		b.Skip("ffmpeg not available")
	}
	cases := []struct {
		name     string
		encoder  string
		codec    string
		channels string
		bitrate  string
	}{
		{"ac3_51_384k", "ac3", "ac-3", "6", "384k"},
		{"eac3_51_448k", "eac3", "ec-3", "6", "448k"},
		{"eac3_51_768k_atmos", "eac3", "ec-3", "6", "768k"},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			path := generateProgressiveCodecFile(b, tc.encoder, tc.channels, "48000", tc.bitrate)
			pkt := firstSampleFromMP4(b, path)
			b.SetBytes(int64(len(pkt)))
			b.ReportAllocs()
			for b.Loop() {
				if err := verifyDolbyPacket(tc.codec, pkt); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkScanNonALACPacketsDolby(b *testing.B) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		b.Skip("ffmpeg not available")
	}
	cases := []struct {
		name     string
		encoder  string
		channels string
		bitrate  string
		duration string
	}{
		{"ac3_51_384k_60s", "ac3", "6", "384k", "60"},
		{"eac3_51_768k_60s", "eac3", "6", "768k", "60"},
	}

	ctx := context.Background()
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			path := generateProgressiveCodecFileWithDuration(b, tc.encoder, tc.channels, "48000", tc.bitrate, tc.duration)
			info, err := os.Stat(path)
			if err != nil {
				b.Fatal(err)
			}
			b.SetBytes(info.Size())
			b.ReportAllocs()
			for b.Loop() {
				if err := scanNonALACPackets(ctx, path); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkDecryptToFlatAudioFileDolby(b *testing.B) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		b.Skip("ffmpeg not available")
	}
	args := []string{
		"-nostdin", "-y", "-v", "error",
		"-f", "lavfi", "-i", "anoisesrc=d=60:a=0.3:r=48000",
		"-ac", "6", "-c:a", "eac3", "-b:a", "768k",
		"-f", "mp4",
		"-movflags", "frag_keyframe+empty_moov+default_base_moof+delay_moov",
		"-frag_duration", "4000000",
	}
	plainPath := writeCachedFFmpegFixture(b, "frag-eac3-6ch-48000-768k-d60", "eac3-6ch-60s-frag.m4a", args...)
	plain, err := os.ReadFile(plainPath)
	if err != nil {
		b.Fatal(err)
	}

	key := bytes.Repeat([]byte{0x42}, 16)
	iv16 := bytes.Repeat([]byte{0x24}, 16)
	fpDec, err := ammp4.NewFairPlayDecrypter(newBenchCBCSDecrypter(b, key, iv16))
	if err != nil {
		b.Fatal(err)
	}
	cbcsKeyOf := func(int, bool) (ammp4.SampleDecrypter, error) { return fpDec, nil }
	raw := encryptPlainMP4WithBenchCBCS(b, plain, key, iv16)

	tmp := b.TempDir()
	proc := newMP4Processor(config.Default())
	ctx := context.Background()

	for _, w := range []int{1, 0} {
		label := "parallel"
		if w == 1 {
			label = "1w"
		}
		b.Run(fmt.Sprintf("EAC3_768k_60s/%s", label), func(b *testing.B) {
			outPath := filepath.Join(tmp, "eac3-"+label+".m4a")
			b.SetBytes(int64(len(raw)))
			b.ReportAllocs()
			for b.Loop() {
				res, err := proc.decryptToFlatAudioFile(ctx, bytes.NewReader(raw), outPath, cbcsKeyOf, decryptToFlatOptions{
					verifyInline: true,
					workers:      w,
				})
				if err != nil || !res.check.verified || res.check.err != nil {
					b.Fatalf("decryptToFlatAudioFile: res=%+v err=%v", res, err)
				}
			}
		})
	}
}

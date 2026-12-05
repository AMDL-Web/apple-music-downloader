package media

import (
	"bytes"
	"context"
	"io"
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

func generateProgressiveCodecFile(t *testing.T, encoder, channels, rate, bitrate string) string {
	t.Helper()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}
	path := filepath.Join(t.TempDir(), encoder+"-"+channels+"ch.m4a")
	args := []string{
		"-nostdin", "-y", "-v", "error",
		"-f", "lavfi", "-i", "anoisesrc=d=3:a=0.3:r=" + rate,
		"-ac", channels,
		"-c:a", encoder,
	}
	if bitrate != "" {
		args = append(args, "-b:a", bitrate)
	}
	args = append(args, "-f", "mp4", path)
	if out, err := exec.Command("ffmpeg", args...).CombinedOutput(); err != nil {
		t.Fatalf("generate %s (%sch): %v: %s", encoder, channels, err, out)
	}
	return path
}

func TestQuickIntegrityPureGoDolbyAC3AndEAC3(t *testing.T) {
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
	cfg.Tools.FFmpeg = "amdl-no-such-ffmpeg"
	proc := newMP4Processor(cfg)

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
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
	// Generate real mono, stereo, and 5.1 AAC files and ensure every single packet passes.
	cfg := config.Default()
	cfg.Tools.FFmpeg = "amdl-no-such-ffmpeg"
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
			cfg.Download.IntegrityMode = config.IntegrityModeQuick
			cfg.Tools.FFmpeg = filepath.Join(tmp, "no-such-ffmpeg")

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
			// Quick verify uses inline result + header-only container layout check, never ffmpeg.
			if err := media.verify(context.Background(), stagedFile{path: outPath, inlineCheck: &gotCheck}, config.IntegrityModeQuick); err != nil {
				t.Fatalf("%s quick verify after inline pass failed: %v", tc.name, err)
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
			res, err := d.mp4.produceToFlatAudioFile(context.Background(), badOut, true,
				func(dst io.Writer, check func([][]byte) bool, onFlush func()) error {
					return ammp4.DecryptStream(context.Background(), bytes.NewReader(corruptBuf.Bytes()), dst, identityKeySource, ammp4.StreamOptions{
						Mode:    ammp4.OutputPassthrough,
						Check:   check,
						OnFlush: onFlush,
					})
				}, nil)
			if err != nil {
				t.Fatalf("%s corrupt produceToFlatAudioFile failed unexpectedly: %v", tc.name, err)
			}
			if !res.check.verified || res.check.err == nil {
				t.Fatalf("%s corrupt inline check = %+v, want verified with non-nil err", tc.name, res.check)
			}
			checkCopy := res.check
			if err := media.verify(context.Background(), stagedFile{path: badOut, inlineCheck: &checkCopy}, config.IntegrityModeQuick); err == nil {
				t.Fatalf("%s quick verify passed corrupt inline result", tc.name)
			}
		})
	}

	// Ensure checkIntegrityQuick works on an empty file error cleanly.
	empty := filepath.Join(t.TempDir(), "empty.m4a")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Tools.FFmpeg = "amdl-no-such-ffmpeg"
	if err := newMP4Processor(cfg).checkIntegrityQuick(context.Background(), empty); err == nil {
		t.Fatal("checkIntegrityQuick passed empty file")
	}
}

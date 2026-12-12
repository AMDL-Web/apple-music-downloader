package media

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"amdl/internal/config"
	"amdl/internal/wrapper"
	mp4ff "github.com/Eyevinn/mp4ff/mp4"
)

func generateProgressiveCodecFile(t *testing.T, encoder, channels, rate, bitrate string) string {
	t.Helper()
	args := []string{
		"-nostdin", "-y", "-v", "error",
		"-f", "lavfi", "-i", "anoisesrc=d=3:a=0.3:r=" + rate,
		"-ac", channels,
		"-c:a", encoder,
	}
	if bitrate != "" {
		args = append(args, "-b:a", bitrate)
	}
	args = append(args, "-f", "mp4")
	key := "prog-" + encoder + "-" + channels + "-" + rate + "-" + bitrate
	return writeCachedFFmpegFixture(t, key, encoder+"-"+channels+"ch.m4a", args...)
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

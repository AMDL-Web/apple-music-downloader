package media

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"amdl/internal/applemusic"
	"amdl/internal/config"
	"amdl/internal/domain"
	"amdl/internal/wrapper"
	ammp4 "github.com/AMDL-Web/amcore-go/mp4"
	mp4ff "github.com/Eyevinn/mp4ff/mp4"
	"github.com/zhaarey/go-mp4tag"
)

func generateFragmentedALAC(t testing.TB, seconds string, sampleRate int, sampleFmt string, fragDuration string) []byte {
	t.Helper()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}
	src := filepath.Join(t.TempDir(), "alac-frag.m4a")
	args := []string{
		"-nostdin", "-y", "-v", "error",
		"-f", "lavfi", "-i", fmt.Sprintf("anoisesrc=d=%s:a=0.3:r=%d", seconds, sampleRate),
		"-ac", "2", "-sample_fmt", sampleFmt, "-c:a", "alac",
		"-f", "mp4", "-movflags", "frag_keyframe+empty_moov+default_base_moof",
	}
	if fragDuration != "" {
		args = append(args, "-frag_duration", fragDuration)
	}
	args = append(args, src)
	if out, err := exec.Command("ffmpeg", args...).CombinedOutput(); err != nil {
		t.Fatalf("generate fragmented ALAC (%d Hz %s): %v: %s", sampleRate, sampleFmt, err, out)
	}
	raw, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func decodePCMSHA256(t testing.TB, path string, extraArgs ...string) [32]byte {
	t.Helper()
	args := []string{"-nostdin", "-v", "error"}
	args = append(args, extraArgs...)
	args = append(args, "-i", path, "-f", "s32le", "-c:a", "pcm_s32le", "pipe:1")
	out, err := exec.Command("ffmpeg", args...).Output()
	if err != nil {
		t.Fatalf("decode PCM from %s: %v", path, err)
	}
	if len(out) == 0 {
		t.Fatalf("decoded 0 PCM bytes from %s", path)
	}
	return sha256.Sum256(out)
}

func cencKeySourceForFixture(t testing.TB, key []byte) ammp4.KeySource {
	t.Helper()
	dec, err := ammp4.NewCENCDecrypter(key)
	if err != nil {
		t.Fatal(err)
	}
	return func(int, bool) (ammp4.SampleDecrypter, error) { return dec, nil }
}

func TestALACProgressiveMuxBitExactParity(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}
	key := make([]byte, 16)
	iv := make([]byte, 8)
	kid := mp4ff.UUID(make([]byte, 16))
	for _, b := range [][]byte{key, iv, kid} {
		if _, err := rand.Read(b); err != nil {
			t.Fatal(err)
		}
	}

	cases := []struct {
		name         string
		sampleRate   int
		bitDepth     int
		sampleFmt    string
		duration     string
		fragDuration string
	}{
		{name: "44.1k-16bit-single", sampleRate: 44100, bitDepth: 16, sampleFmt: "s16p", duration: "2"},
		{name: "44.1k-16bit-multi", sampleRate: 44100, bitDepth: 16, sampleFmt: "s16p", duration: "3", fragDuration: "500000"},
		{name: "48k-24bit-multi", sampleRate: 48000, bitDepth: 24, sampleFmt: "s32p", duration: "3", fragDuration: "500000"},
		{name: "96k-24bit-hires", sampleRate: 96000, bitDepth: 24, sampleFmt: "s32p", duration: "2", fragDuration: "500000"},
		{name: "192k-24bit-hires", sampleRate: 192000, bitDepth: 24, sampleFmt: "s32p", duration: "2", fragDuration: "500000"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			plain := generateFragmentedALAC(t, tc.duration, tc.sampleRate, tc.sampleFmt, tc.fragDuration)
			fixture := buildEncryptedFixture(t, plain, key, iv, kid)
			keyOf := cencKeySourceForFixture(t, key)

			tmp := t.TempDir()
			plainPath := filepath.Join(tmp, "plain-source.m4a")
			purePath := filepath.Join(tmp, "pure-go.m4a")
			if err := os.WriteFile(plainPath, plain, 0o644); err != nil {
				t.Fatal(err)
			}

			refCfg := config.Default()
			refCfg.Tools.FFmpeg = "ffmpeg"
			refProc := newMP4Processor(refCfg)

			// Point Tools.FFmpeg at a nonexistent binary to prove zero ffmpeg invocations.
			pureCfg := config.Default()
			pureCfg.Tools.FFmpeg = filepath.Join(tmp, "no-such-ffmpeg")
			pureProc := newMP4Processor(pureCfg)

			afterInputCalled := false
			res, err := pureProc.produceToFlatALACFile(context.Background(), purePath, true,
				func(dst io.Writer, check func([][]byte) bool, onFlush func()) error {
					return ammp4.DecryptStream(context.Background(), bytes.NewReader(fixture.raw), dst, keyOf, ammp4.StreamOptions{
						Mode:    ammp4.OutputPassthrough,
						Check:   check,
						OnFlush: onFlush,
					})
				}, func() { afterInputCalled = true })
			if err != nil {
				t.Fatalf("produceToFlatALACFile: %v", err)
			}
			if !afterInputCalled {
				t.Fatal("afterInput hook was not called")
			}
			if !res.usedPureGo {
				t.Fatal("expected pure-Go ALAC muxer path, got ffmpeg fallback")
			}
			if !res.check.verified || res.check.err != nil || res.check.repairedPackets != 0 {
				t.Fatalf("unexpected inline check result: %+v", res.check)
			}

			if err := ammp4.VerifyMP4FileLayout(context.Background(), purePath); err != nil {
				t.Fatalf("VerifyMP4FileLayout(pure-go): %v", err)
			}
			if err := refProc.checkIntegrityFile(context.Background(), purePath); err != nil {
				t.Fatalf("full ffmpeg integrity check(pure-go): %v", err)
			}

			// Compare against the unencrypted ground-truth source (ffmpeg 6.1's
			// pipe remuxer can drop the trailing partial frame on 192 kHz ALAC).
			wantPCM := decodePCMSHA256(t, plainPath)
			gotPCM := decodePCMSHA256(t, purePath)
			if gotPCM != wantPCM {
				t.Fatalf("PCM SHA-256 mismatch: got %x, want %x", gotPCM, wantPCM)
			}

			// Verify random-access seeking parity (stts/stsc/stsz/stco accuracy).
			wantSeekPCM := decodePCMSHA256(t, plainPath, "-ss", "1.0")
			gotSeekPCM := decodePCMSHA256(t, purePath, "-ss", "1.0")
			if gotSeekPCM != wantSeekPCM {
				t.Fatalf("seeked PCM SHA-256 mismatch: got %x, want %x", gotSeekPCM, wantSeekPCM)
			}

			// Verify header-only container inspection matches native codec/rate/bit-depth.
			info := readAdoptedAudioInfo(purePath)
			if info.codec != "alac" || info.sampleRate != tc.sampleRate || info.bitDepth != tc.bitDepth {
				t.Fatalf("readAdoptedAudioInfo = %+v, want codec=alac rate=%d depth=%d", info, tc.sampleRate, tc.bitDepth)
			}

			// Verify tail-moov fast tagging + cnID + multi-value ARTISTS + cover + readback.
			cover := []byte{0xff, 0xd8, 0xff, 0xe0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00, 0x01, 0x01, 0x00, 0x00, 0x01, 0x00, 0x01, 0x00, 0x00, 0xff, 0xd9}
			song := applemusic.Song{
				ID:          "123456789",
				Name:        "Pure Go Track",
				ArtistName:  "Primary Artist",
				Artists:     []string{"Primary Artist", "Featured Artist"},
				AlbumName:   "Pure Go Album",
				TrackNumber: 1,
				TrackCount:  10,
			}
			if err := pureProc.writeMetadata(context.Background(), purePath, song, "[00:00.50]hello", cover); err != nil {
				t.Fatalf("writeMetadata on pure-go M4A: %v", err)
			}
			mp4f, err := mp4tag.Open(purePath)
			if err != nil {
				t.Fatalf("mp4tag.Open: %v", err)
			}
			tags, err := mp4f.Read()
			_ = mp4f.Close()
			if err != nil {
				t.Fatalf("mp4tag.Read: %v", err)
			}
			if tags.Title != song.Name || tags.Album != song.AlbumName || tags.Lyrics != "[00:00.50]hello" || len(tags.Pictures) != 1 {
				t.Fatalf("unexpected tags after writeMetadata: title=%q album=%q lyrics=%q pics=%d",
					tags.Title, tags.Album, tags.Lyrics, len(tags.Pictures))
			}
			if gotCNID := readMP4CatalogID(purePath); gotCNID != 123456789 {
				t.Fatalf("cnID = %d, want 123456789", gotCNID)
			}
			// PCM must remain bit-exact after tail-moov tagging.
			afterTagPCM := decodePCMSHA256(t, purePath)
			if afterTagPCM != wantPCM {
				t.Fatalf("post-tag PCM SHA-256 mismatch: got %x, want %x", afterTagPCM, wantPCM)
			}
		})
	}
}

func stripMoovUdtaForTest(t testing.TB, raw []byte) []byte {
	t.Helper()
	f, err := mp4ff.DecodeFile(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("DecodeFile before stripping udta: %v", err)
	}
	children := f.Init.Moov.Children[:0]
	for _, child := range f.Init.Moov.Children {
		if child.Type() != "udta" {
			children = append(children, child)
		}
	}
	f.Init.Moov.Children = children
	var out bytes.Buffer
	if err := f.Encode(&out); err != nil {
		t.Fatalf("encode stream without udta: %v", err)
	}
	return out.Bytes()
}

func TestALACProgressiveMuxAddsMetadataShellWhenInitLacksUdta(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}
	plain := stripMoovUdtaForTest(t, generateFragmentedALAC(t, "2", 44100, "s16p", "500000"))

	tmp := t.TempDir()
	outPath := filepath.Join(tmp, "no-input-udta.m4a")
	cfg := config.Default()
	cfg.Tools.FFmpeg = filepath.Join(tmp, "no-such-ffmpeg")
	proc := newMP4Processor(cfg)
	res, err := proc.produceToFlatALACFile(context.Background(), outPath, true,
		func(dst io.Writer, check func([][]byte) bool, onFlush func()) error {
			return ammp4.DecryptStream(context.Background(), bytes.NewReader(plain), dst, identityKeySource, ammp4.StreamOptions{
				Mode:    ammp4.OutputPassthrough,
				Check:   check,
				OnFlush: onFlush,
			})
		}, nil)
	if err != nil {
		t.Fatalf("produceToFlatALACFile: %v", err)
	}
	if !res.usedPureGo || !res.check.verified || res.check.err != nil {
		t.Fatalf("unexpected result: %+v", res)
	}

	f, err := os.Open(outPath)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := mp4ff.DecodeFile(f)
	_ = f.Close()
	if err != nil {
		t.Fatalf("DecodeFile(output): %v", err)
	}
	var udta *mp4ff.UdtaBox
	for _, child := range decoded.Moov.Children {
		if box, ok := child.(*mp4ff.UdtaBox); ok {
			udta = box
		}
	}
	if udta == nil {
		t.Fatal("output moov has no udta metadata shell")
	}
	var meta *mp4ff.MetaBox
	for _, child := range udta.Children {
		if box, ok := child.(*mp4ff.MetaBox); ok {
			meta = box
		}
	}
	if meta == nil {
		t.Fatal("output moov.udta has no meta box")
	}
	hasIlst := false
	for _, child := range meta.Children {
		if child.Type() == "ilst" {
			hasIlst = true
		}
	}
	if !hasIlst {
		t.Fatal("output moov.udta.meta has no ilst box")
	}

	song := applemusic.Song{ID: "1490555703", Name: "nameless story", ArtistName: "岸田教団&THE明星ロケッツ", AlbumName: "nameless story EP", TrackNumber: 1}
	if err := proc.writeMetadata(context.Background(), outPath, song, "[00:01.00]hello", nil); err != nil {
		t.Fatalf("writeMetadata on output whose input init lacked udta: %v", err)
	}
	mp4f, err := mp4tag.Open(outPath)
	if err != nil {
		t.Fatalf("mp4tag.Open after metadata write: %v", err)
	}
	tags, err := mp4f.Read()
	_ = mp4f.Close()
	if err != nil {
		t.Fatalf("mp4tag.Read after metadata write: %v", err)
	}
	if tags.Title != song.Name || tags.Lyrics != "[00:01.00]hello" {
		t.Fatalf("unexpected tags: title=%q lyrics=%q", tags.Title, tags.Lyrics)
	}
}

// appleShapeInitForTest rewrites an ffmpeg-made fragmented ALAC stream's init
// segment into the shape Apple Music serves (seen on live 16/44.1, 24/48,
// 24/96 and 24/192 downloads): moov.udta holds only a "swre" box with no meta,
// and the AudioSampleEntry declares 16 bits and, above 65535 Hz, 1 Hz. The
// ffmpeg-made fixture instead carries udta.meta.ilst(©too) and the real values.
func appleShapeInitForTest(t testing.TB, raw []byte, sampleRate int) []byte {
	t.Helper()
	f, err := mp4ff.DecodeFile(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("DecodeFile: %v", err)
	}
	swreRaw := append([]byte{0, 0, 0, 20, 's', 'w', 'r', 'e'}, []byte("U\xc41.25.36.42")...)
	swre, err := mp4ff.DecodeBox(0, bytes.NewReader(swreRaw))
	if err != nil {
		t.Fatalf("decode swre: %v", err)
	}
	udta := &mp4ff.UdtaBox{}
	udta.AddChild(swre)
	children := f.Init.Moov.Children[:0]
	for _, child := range f.Init.Moov.Children {
		if child.Type() != "udta" {
			children = append(children, child)
		}
	}
	f.Init.Moov.Children = append(children, udta)
	entry := f.Init.Moov.Traks[0].Mdia.Minf.Stbl.Stsd.Children[0].(*mp4ff.AudioSampleEntryBox)
	entry.SampleSize = 16
	entry.SampleRate = uint16(sampleRate)
	if sampleRate > 65535 {
		entry.SampleRate = 1
	}
	var out bytes.Buffer
	if err := f.Encode(&out); err != nil {
		t.Fatalf("encode Apple-shaped stream: %v", err)
	}
	return out.Bytes()
}

func TestALACProgressiveMuxAppleShapedInit(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}
	cases := []struct {
		name       string
		sampleRate int
		bitDepth   int
		sampleFmt  string
		wantRate   uint16
	}{
		{name: "44.1k-16bit", sampleRate: 44100, bitDepth: 16, sampleFmt: "s16p", wantRate: 44100},
		{name: "48k-24bit", sampleRate: 48000, bitDepth: 24, sampleFmt: "s32p", wantRate: 48000},
		{name: "88.2k-24bit", sampleRate: 88200, bitDepth: 24, sampleFmt: "s32p", wantRate: 44100},
		{name: "96k-24bit", sampleRate: 96000, bitDepth: 24, sampleFmt: "s32p", wantRate: 48000},
		{name: "176.4k-24bit", sampleRate: 176400, bitDepth: 24, sampleFmt: "s32p", wantRate: 44100},
		{name: "192k-24bit", sampleRate: 192000, bitDepth: 24, sampleFmt: "s32p", wantRate: 48000},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw := generateFragmentedALAC(t, "2", tc.sampleRate, tc.sampleFmt, "500000")
			plain := appleShapeInitForTest(t, raw, tc.sampleRate)
			tmp := t.TempDir()
			srcPath := filepath.Join(tmp, "source.m4a")
			outPath := filepath.Join(tmp, "apple-shaped.m4a")
			if err := os.WriteFile(srcPath, raw, 0o644); err != nil {
				t.Fatal(err)
			}
			cfg := config.Default()
			cfg.Tools.FFmpeg = filepath.Join(tmp, "no-such-ffmpeg")
			proc := newMP4Processor(cfg)
			res, err := proc.produceToFlatALACFile(context.Background(), outPath, true,
				func(dst io.Writer, check func([][]byte) bool, onFlush func()) error {
					return ammp4.DecryptStream(context.Background(), bytes.NewReader(plain), dst, identityKeySource, ammp4.StreamOptions{
						Mode:    ammp4.OutputPassthrough,
						Check:   check,
						OnFlush: onFlush,
					})
				}, nil)
			if err != nil {
				t.Fatalf("produceToFlatALACFile: %v", err)
			}
			if !res.usedPureGo || !res.check.verified || res.check.err != nil {
				t.Fatalf("unexpected result: %+v", res)
			}

			f, err := os.Open(outPath)
			if err != nil {
				t.Fatal(err)
			}
			decoded, err := mp4ff.DecodeFile(f)
			_ = f.Close()
			if err != nil {
				t.Fatalf("DecodeFile(output): %v", err)
			}
			entry := decoded.Moov.Traks[0].Mdia.Minf.Stbl.Stsd.Children[0].(*mp4ff.AudioSampleEntryBox)
			if int(entry.SampleSize) != tc.bitDepth || entry.SampleRate != tc.wantRate {
				t.Fatalf("sample entry = %d bits / %d Hz, want %d / %d (ffmpeg remux parity)", entry.SampleSize, entry.SampleRate, tc.bitDepth, tc.wantRate)
			}
			var types []string
			for _, child := range decoded.Moov.Children {
				if udta, ok := child.(*mp4ff.UdtaBox); ok {
					for _, c := range udta.Children {
						types = append(types, c.Type())
					}
				}
			}
			if strings.Join(types, ",") != "swre,meta" {
				t.Fatalf("output udta children = %v, want [swre meta]", types)
			}

			song := applemusic.Song{ID: "123456789", Name: "Apple Shaped", ArtistName: "Artist", AlbumName: "Album", TrackNumber: 1}
			if err := proc.writeMetadata(context.Background(), outPath, song, "[00:00.50]hello", nil); err != nil {
				t.Fatalf("writeMetadata: %v", err)
			}
			mp4f, err := mp4tag.Open(outPath)
			if err != nil {
				t.Fatalf("mp4tag.Open: %v", err)
			}
			tags, err := mp4f.Read()
			_ = mp4f.Close()
			if err != nil {
				t.Fatalf("mp4tag.Read: %v", err)
			}
			if tags.Title != song.Name || tags.Lyrics != "[00:00.50]hello" {
				t.Fatalf("unexpected tags: title=%q lyrics=%q", tags.Title, tags.Lyrics)
			}
			if info := readAdoptedAudioInfo(outPath); info.sampleRate != tc.sampleRate || info.bitDepth != tc.bitDepth {
				t.Fatalf("readAdoptedAudioInfo = %+v, want rate=%d depth=%d", info, tc.sampleRate, tc.bitDepth)
			}
			if got, want := decodePCMSHA256(t, outPath), decodePCMSHA256(t, srcPath); got != want {
				t.Fatalf("PCM SHA-256 mismatch: got %x, want %x", got, want)
			}
		})
	}
}

func TestALACProgressiveMuxInlineTerminatorRepair(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}
	plain := generateFragmentedALAC(t, "4", 48000, "s32p", "1000000")

	// Decode the fragmented stream, find a middle ALAC packet, and clear its
	// 3-bit TYPE_END (0b111) terminator to reproduce the malformed-packet defect.
	f, err := mp4ff.DecodeFile(bytes.NewReader(plain))
	if err != nil {
		t.Fatalf("DecodeFile: %v", err)
	}
	alacEntry := f.Init.Moov.Traks[0].Mdia.Minf.Stbl.Stsd.Children[0].(*mp4ff.AudioSampleEntryBox)
	params, _, err := extractALACParamsFromAudioEntry(alacEntry)
	if err != nil {
		t.Fatalf("extractALACParamsFromAudioEntry: %v", err)
	}
	trex := f.Init.Moov.Mvex.Trexs[0]

	var frags []*mp4ff.Fragment
	for _, seg := range f.Segments {
		frags = append(frags, seg.Fragments...)
	}
	midFrag := frags[len(frags)/2]
	full, err := midFrag.GetFullSamples(trex)
	if err != nil || len(full) == 0 {
		t.Fatalf("GetFullSamples: %v (n=%d)", err, len(full))
	}
	targetIdx := len(full) / 2
	// Locate target sample inside midFrag.Mdat.Data.
	offsetInMdat := 0
	for i := 0; i < targetIdx; i++ {
		offsetInMdat += len(full[i].Data)
	}
	pkt := midFrag.Mdat.Data[offsetInMdat : offsetInMdat+len(full[targetIdx].Data)]
	bodyEnd := ammp4.FindALACBodyEndBit(pkt, params)
	if bodyEnd < 0 || !ammp4.HasALACEndTag(pkt, bodyEnd) {
		t.Fatalf("sample has no clean END tag to corrupt (bodyEnd=%d)", bodyEnd)
	}
	// Reference PCM from clean input before corrupting.
	tmp := t.TempDir()
	cleanPath := filepath.Join(tmp, "clean.m4a")
	if err := os.WriteFile(cleanPath, plain, 0o644); err != nil {
		t.Fatal(err)
	}
	wantPCM := decodePCMSHA256(t, cleanPath)

	for bit := bodyEnd; bit < bodyEnd+3; bit++ {
		pkt[bit/8] &^= 1 << uint(7-(bit&7))
	}
	var broken bytes.Buffer
	if err := f.Encode(&broken); err != nil {
		t.Fatalf("encode broken fragmented stream: %v", err)
	}

	outPath := filepath.Join(tmp, "repaired-inline.m4a")
	cfg := config.Default()
	cfg.Tools.FFmpeg = "ffmpeg"
	proc := newMP4Processor(cfg)

	res, err := proc.produceToFlatALACFile(context.Background(), outPath, true,
		func(dst io.Writer, _ func([][]byte) bool, onFlush func()) error {
			return ammp4.DecryptStream(context.Background(), bytes.NewReader(broken.Bytes()), dst, identityKeySource, ammp4.StreamOptions{
				Mode:    ammp4.OutputPassthrough,
				OnFlush: onFlush,
			})
		}, nil)
	if err != nil {
		t.Fatalf("produceToFlatALACFile: %v", err)
	}
	if !res.usedPureGo || !res.check.verified || res.check.err != nil {
		t.Fatalf("unexpected result: %+v", res)
	}
	if res.check.repairedPackets != 1 {
		t.Fatalf("repairedPackets = %d, want 1", res.check.repairedPackets)
	}
	if err := ammp4.VerifyMP4FileLayout(context.Background(), outPath); err != nil {
		t.Fatalf("VerifyMP4FileLayout after inline repair: %v", err)
	}
	if err := proc.checkIntegrityFile(context.Background(), outPath); err != nil {
		t.Fatalf("full ffmpeg decode after inline repair: %v", err)
	}
	if gotPCM := decodePCMSHA256(t, outPath); gotPCM != wantPCM {
		t.Fatalf("repaired PCM SHA-256 = %x, want %x", gotPCM, wantPCM)
	}

	// Verify finalizeTrackOutput emits EventALACRepaired and skips disk re-read in quick mode.
	cfg.Download.DownloadsDir = filepath.Join(tmp, "dl")
	cfg.Download.TempDir = tmp
	cfg.Download.CheckIntegrity = true
	cfg.Download.IntegrityMode = config.IntegrityModeQuick
	cfg.Download.EmbedCover = false
	d := newTestDownloader(&Downloader{cfg: cfg, mp4: proc})
	reporter := &recordingReporter{}
	checkCopy := res.check
	staged := stagedFile{path: outPath, alacCheck: &checkCopy}
	item := &domain.JobItem{ID: "item-1", Codec: "alac"}
	finalPath := filepath.Join(cfg.Download.DownloadsDir, "01. Repaired.m4a")
	if err := d.finalizeTrackOutput(context.Background(), sidecarOnlyMedia{realMedia{d: d}}, trackOutput{
		job: domain.Job{ID: "job-1"}, item: item, reporter: reporter,
		song:  applemusic.Song{ID: "1", Name: "Repaired", ArtistName: "Artist", AlbumName: "Album"},
		codec: "alac", quality: "24-bit/48 kHz", staged: staged, outPath: finalPath,
		labels: enhancedOutputLabels, allowALACRepair: true,
	}, func(domain.ItemStatus, string, func(*domain.ItemProgress)) {}); err != nil {
		t.Fatalf("finalizeTrackOutput: %v", err)
	}
	repairedEvents := 0
	for _, ev := range reporter.events {
		if ev.Type == domain.EventALACRepaired {
			repairedEvents++
			var p struct {
				Patched int `json:"patched_packets"`
			}
			if err := json.Unmarshal(ev.Payload, &p); err != nil || p.Patched != 1 {
				t.Fatalf("EventALACRepaired payload = %s, want patched_packets=1", ev.Payload)
			}
		}
	}
	if repairedEvents != 1 {
		t.Fatalf("EventALACRepaired count = %d, want 1", repairedEvents)
	}
}

func TestALACProgressiveMuxCo64Encoding(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}
	plain := generateFragmentedALAC(t, "2", 48000, "s32p", "500000")
	tmp := t.TempDir()
	refPath := filepath.Join(tmp, "ref.m4a")
	co64Path := filepath.Join(tmp, "co64.m4a")
	if err := os.WriteFile(refPath, plain, 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	cfg.Tools.FFmpeg = "ffmpeg"
	proc := newMP4Processor(cfg)

	res, err := proc.produceToFlatALACFileOpts(context.Background(), co64Path, true, true,
		func(dst io.Writer, _ func([][]byte) bool, onFlush func()) error {
			return ammp4.DecryptStream(context.Background(), bytes.NewReader(plain), dst, identityKeySource, ammp4.StreamOptions{
				Mode:    ammp4.OutputPassthrough,
				OnFlush: onFlush,
			})
		}, nil)
	if err != nil {
		t.Fatalf("produceToFlatALACFileOpts(co64): %v", err)
	}
	if !res.usedPureGo || !res.check.verified || res.check.err != nil {
		t.Fatalf("unexpected co64 result: %+v", res)
	}

	f, err := os.Open(co64Path)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := mp4ff.DecodeFile(f)
	_ = f.Close()
	if err != nil {
		t.Fatalf("DecodeFile(co64): %v", err)
	}
	stbl := decoded.Moov.Traks[0].Mdia.Minf.Stbl
	if stbl.Co64 == nil || stbl.Stco != nil {
		t.Fatalf("expected co64 without stco, got co64=%v stco=%v", stbl.Co64 != nil, stbl.Stco != nil)
	}
	if err := ammp4.VerifyMP4FileLayout(context.Background(), co64Path); err != nil {
		t.Fatalf("VerifyMP4FileLayout(co64): %v", err)
	}
	if err := proc.checkIntegrityFile(context.Background(), co64Path); err != nil {
		t.Fatalf("ffmpeg integrity check(co64): %v", err)
	}
	if got, want := decodePCMSHA256(t, co64Path), decodePCMSHA256(t, refPath); got != want {
		t.Fatalf("co64 PCM mismatch: got %x, want %x", got, want)
	}
	if got, want := decodePCMSHA256(t, co64Path, "-ss", "1.0"), decodePCMSHA256(t, refPath, "-ss", "1.0"); got != want {
		t.Fatalf("co64 seeked PCM mismatch: got %x, want %x", got, want)
	}
}

func TestALACProgressiveMuxFallbackToFFmpeg(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}
	cfg := config.Default()
	cfg.Tools.FFmpeg = "ffmpeg"
	proc := newMP4Processor(cfg)

	t.Run("non-alac codec", func(t *testing.T) {
		aacRaw := fragmentedAAC(t, "1")
		outPath := filepath.Join(t.TempDir(), "aac-fallback.m4a")
		res, err := proc.produceToFlatALACFile(context.Background(), outPath, true,
			func(dst io.Writer, check func([][]byte) bool, onFlush func()) error {
				return ammp4.DecryptStream(context.Background(), bytes.NewReader(aacRaw), dst, identityKeySource, ammp4.StreamOptions{
					Mode:    ammp4.OutputPassthrough,
					Check:   check,
					OnFlush: onFlush,
				})
			}, nil)
		if err != nil {
			t.Fatalf("produceToFlatALACFile(aac): %v", err)
		}
		if res.usedPureGo {
			t.Fatal("expected ffmpeg fallback for AAC input")
		}
		if err := proc.checkIntegrityFile(context.Background(), outPath); err != nil {
			t.Fatalf("ffmpeg fallback output invalid: %v", err)
		}
	})

	t.Run("alac with edit list", func(t *testing.T) {
		alacRaw := generateFragmentedALAC(t, "1", 44100, "s16p", "")
		f, err := mp4ff.DecodeFile(bytes.NewReader(alacRaw))
		if err != nil {
			t.Fatal(err)
		}
		edts := &mp4ff.EdtsBox{}
		edts.AddChild(&mp4ff.ElstBox{Entries: []mp4ff.ElstEntry{{SegmentDuration: 44100, MediaTime: 0, MediaRateInteger: 1}}})
		f.Init.Moov.Traks[0].AddChild(edts)
		var withEdts bytes.Buffer
		if err := f.Encode(&withEdts); err != nil {
			t.Fatal(err)
		}
		outPath := filepath.Join(t.TempDir(), "edts-fallback.m4a")
		res, err := proc.produceToFlatALACFile(context.Background(), outPath, true,
			func(dst io.Writer, check func([][]byte) bool, onFlush func()) error {
				return ammp4.DecryptStream(context.Background(), bytes.NewReader(withEdts.Bytes()), dst, identityKeySource, ammp4.StreamOptions{
					Mode:    ammp4.OutputPassthrough,
					Check:   check,
					OnFlush: onFlush,
				})
			}, nil)
		if err != nil {
			t.Fatalf("produceToFlatALACFile(edts): %v", err)
		}
		if res.usedPureGo {
			t.Fatal("expected ffmpeg fallback when trak has edts")
		}
		if err := proc.checkIntegrityFile(context.Background(), outPath); err != nil {
			t.Fatalf("edts fallback output invalid: %v", err)
		}
	})
}

func TestALACProgressiveMuxWrongKeyRefreshesViaPlausibility(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}
	plain := generateFragmentedALAC(t, "2", 44100, "s16p", "500000")
	// Simulate FairPlay CBCS-like per-sample XOR encryption so realMedia.decrypt
	// can exercise wrapper.Key + InvalidateKey end-to-end.
	f, err := mp4ff.DecodeFile(bytes.NewReader(plain))
	if err != nil {
		t.Fatal(err)
	}
	const xorKey byte = 0x5a
	for _, seg := range f.Segments {
		for _, frag := range seg.Fragments {
			for i := range frag.Mdat.Data {
				frag.Mdat.Data[i] ^= xorKey
			}
		}
	}
	var encrypted bytes.Buffer
	if err := f.Encode(&encrypted); err != nil {
		t.Fatal(err)
	}

	tmp := t.TempDir()
	cleanPath := filepath.Join(tmp, "clean.m4a")
	if err := os.WriteFile(cleanPath, plain, 0o644); err != nil {
		t.Fatal(err)
	}
	wantPCM := decodePCMSHA256(t, cleanPath)

	var (
		invalidated []string
		keyCalls    int
	)
	cfg := config.Default()
	cfg.Tools.FFmpeg = filepath.Join(tmp, "no-such-ffmpeg")
	cfg.Download.CheckIntegrity = true
	d := newTestDownloader(&Downloader{
		cfg: cfg,
		mp4: newMP4Processor(cfg),
		wrapper: fakeDownloaderWrapper{
			invalidateKey: func(uri string) { invalidated = append(invalidated, uri) },
			key: func(context.Context, string, string) (wrapper.SampleDecrypter, error) {
				keyCalls++
				if keyCalls == 1 {
					// Stale/wrong key leaves garbage bytes.
					return xorSampleDecrypter{mask: 0x11}, nil
				}
				return xorSampleDecrypter{mask: xorKey}, nil
			},
		},
	})
	stagedPath := filepath.Join(tmp, "refreshed.m4a")
	var gotCheck alacInlineCheck
	err = (realMedia{d: d}).decrypt(context.Background(), decryptRequest{
		codec:  "alac",
		songID: "song-1",
		input:  bytes.NewReader(encrypted.Bytes()),
		size:   int64(encrypted.Len()),
		staged: stagedFile{path: stagedPath},
		keys:   []string{"skd://stale-key"},
	}, decryptHooks{
		alacChecked: func(c alacInlineCheck) { gotCheck = c },
	})
	if err != nil {
		t.Fatalf("realMedia.decrypt with stale key: %v", err)
	}
	if len(invalidated) != 1 || invalidated[0] != "skd://stale-key" || keyCalls != 2 {
		t.Fatalf("invalidated=%v keyCalls=%d, want 1 invalidation and 2 key calls", invalidated, keyCalls)
	}
	if !gotCheck.verified || gotCheck.err != nil {
		t.Fatalf("gotCheck = %+v, want verified with nil err", gotCheck)
	}
	if gotPCM := decodePCMSHA256(t, stagedPath); gotPCM != wantPCM {
		t.Fatalf("refreshed PCM mismatch: got %x, want %x", gotPCM, wantPCM)
	}
}

type xorSampleDecrypter struct{ mask byte }

func (x xorSampleDecrypter) DecryptSample(sample []byte) {
	for i := range sample {
		sample[i] ^= x.mask
	}
}

func TestALACProgressiveMuxCorruptPacketSurfacesInlineError(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}
	plain := generateFragmentedALAC(t, "2", 48000, "s32p", "1000000")
	f, err := mp4ff.DecodeFile(bytes.NewReader(plain))
	if err != nil {
		t.Fatal(err)
	}
	// Overwrite the second fragment's mdat payload with 0x40 (element tag 2,
	// invalid in ALAC) so FindALACBodyEndBit returns -1 ("does not parse").
	frags := f.Segments[0].Fragments
	if len(frags) < 2 {
		t.Fatalf("need >=2 fragments, got %d", len(frags))
	}
	for i := range frags[1].Mdat.Data {
		frags[1].Mdat.Data[i] = 0x40
	}
	var corrupt bytes.Buffer
	if err := f.Encode(&corrupt); err != nil {
		t.Fatal(err)
	}

	tmp := t.TempDir()
	outPath := filepath.Join(tmp, "corrupt.m4a")
	cfg := config.Default()
	cfg.Tools.FFmpeg = filepath.Join(tmp, "no-such-ffmpeg")
	proc := newMP4Processor(cfg)

	res, err := proc.produceToFlatALACFile(context.Background(), outPath, true,
		func(dst io.Writer, _ func([][]byte) bool, onFlush func()) error {
			return ammp4.DecryptStream(context.Background(), bytes.NewReader(corrupt.Bytes()), dst, identityKeySource, ammp4.StreamOptions{
				Mode:    ammp4.OutputPassthrough,
				OnFlush: onFlush,
			})
		}, nil)
	if err != nil {
		t.Fatalf("produceToFlatALACFile(corrupt): %v", err)
	}
	if !res.usedPureGo || !res.check.verified || res.check.err == nil {
		t.Fatalf("expected inline parse error, got %+v", res)
	}
	if !strings.Contains(res.check.err.Error(), "does not parse") {
		t.Fatalf("inline error = %v, want 'does not parse'", res.check.err)
	}

	// realMedia.verify in quick mode must surface the inline error directly without
	// invoking ffmpeg or re-reading the file from disk.
	d := newTestDownloader(&Downloader{cfg: cfg, mp4: proc})
	checkCopy := res.check
	verifyErr := (realMedia{d: d}).verify(context.Background(), stagedFile{
		path:      filepath.Join(tmp, "does-not-exist.m4a"),
		alacCheck: &checkCopy,
	}, config.IntegrityModeQuick)
	if verifyErr == nil || verifyErr.Error() != res.check.err.Error() {
		t.Fatalf("verify quick = %v, want %v", verifyErr, res.check.err)
	}
}

func TestALACQuickVerifyChecksContainerLayoutAfterInlinePass(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}
	plain := generateFragmentedALAC(t, "2", 48000, "s32p", "500000")
	tmp := t.TempDir()
	outPath := filepath.Join(tmp, "pure-go.m4a")
	cfg := config.Default()
	cfg.Tools.FFmpeg = filepath.Join(tmp, "no-such-ffmpeg")
	proc := newMP4Processor(cfg)

	res, err := proc.produceToFlatALACFile(context.Background(), outPath, true,
		func(dst io.Writer, check func([][]byte) bool, onFlush func()) error {
			return ammp4.DecryptStream(context.Background(), bytes.NewReader(plain), dst, identityKeySource, ammp4.StreamOptions{
				Mode:    ammp4.OutputPassthrough,
				Check:   check,
				OnFlush: onFlush,
			})
		}, nil)
	if err != nil {
		t.Fatalf("produceToFlatALACFile: %v", err)
	}
	if !res.usedPureGo || !res.check.verified || res.check.err != nil || res.check.sampleCount == 0 {
		t.Fatalf("unexpected inline check result: %+v", res.check)
	}

	d := newTestDownloader(&Downloader{cfg: cfg, mp4: proc})
	media := realMedia{d: d}

	// Intact container passes header-only quick layout check without invoking ffmpeg.
	okCheck := res.check
	if err := media.verify(context.Background(), stagedFile{path: outPath, alacCheck: &okCheck}, config.IntegrityModeQuick); err != nil {
		t.Fatalf("verify quick on intact file: %v", err)
	}

	// Sample-count mismatch between inline muxer accounting and on-disk moov is caught.
	wrongCount := res.check
	wrongCount.sampleCount++
	if err := media.verify(context.Background(), stagedFile{path: outPath, alacCheck: &wrongCount}, config.IntegrityModeQuick); err == nil || !strings.Contains(err.Error(), "muxed") {
		t.Fatalf("verify quick with wrong sampleCount = %v, want sample count mismatch", err)
	}

	// Corrupted stco chunk offset pointing outside mdat is caught even when inline check passed.
	f, err := os.Open(outPath)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := mp4ff.DecodeFile(f)
	_ = f.Close()
	if err != nil {
		t.Fatalf("DecodeFile: %v", err)
	}
	decoded.Moov.Traks[0].Mdia.Minf.Stbl.Stco.ChunkOffset[0] = 0x7fffffff
	badOffsetPath := filepath.Join(tmp, "bad-offset.m4a")
	badFile, err := os.Create(badOffsetPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := decoded.Encode(badFile); err != nil {
		_ = badFile.Close()
		t.Fatal(err)
	}
	if err := badFile.Close(); err != nil {
		t.Fatal(err)
	}
	if err := media.verify(context.Background(), stagedFile{path: badOffsetPath, alacCheck: &okCheck}, config.IntegrityModeQuick); err == nil || !strings.Contains(err.Error(), "lies outside the media data") {
		t.Fatalf("verify quick with out-of-bounds stco = %v, want out-of-bounds error", err)
	}

	// Truncated container is caught on disk even when inline check passed.
	raw, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	truncPath := filepath.Join(tmp, "truncated.m4a")
	if err := os.WriteFile(truncPath, raw[:len(raw)-32], 0o644); err != nil {
		t.Fatal(err)
	}
	if err := media.verify(context.Background(), stagedFile{path: truncPath, alacCheck: &okCheck}, config.IntegrityModeQuick); err == nil {
		t.Fatal("verify quick passed on truncated file")
	}
}

func BenchmarkALACFlattenAndQuickVerify(b *testing.B) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		b.Skip("ffmpeg not available")
	}
	plain := generateFragmentedALAC(b, strconv.Itoa(12), 48000, "s32p", "1000000")
	tmp := b.TempDir()
	cfg := config.Default()
	cfg.Tools.FFmpeg = "ffmpeg"
	proc := newMP4Processor(cfg)
	ctx := context.Background()

	b.Run("ffmpeg+diskQuickVerify", func(b *testing.B) {
		outPath := filepath.Join(tmp, "bench-ffmpeg.m4a")
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			if err := proc.produceToFlatFile(ctx, outPath, func(dst io.Writer) error {
				return ammp4.DecryptStream(ctx, bytes.NewReader(plain), dst, identityKeySource, ammp4.StreamOptions{
					Mode: ammp4.OutputPassthrough,
				})
			}, nil); err != nil {
				b.Fatal(err)
			}
			if err := proc.checkIntegrityQuick(ctx, outPath); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("pureGo+inlineVerify", func(b *testing.B) {
		outPath := filepath.Join(tmp, "bench-purego.m4a")
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			res, err := proc.produceToFlatALACFile(ctx, outPath, true,
				func(dst io.Writer, check func([][]byte) bool, onFlush func()) error {
					return ammp4.DecryptStream(ctx, bytes.NewReader(plain), dst, identityKeySource, ammp4.StreamOptions{
						Mode:    ammp4.OutputPassthrough,
						Check:   check,
						OnFlush: onFlush,
					})
				}, nil)
			if err != nil {
				b.Fatal(err)
			}
			if !res.usedPureGo || !res.check.verified || res.check.err != nil {
				b.Fatalf("unexpected result: %+v", res)
			}
		}
	})
}

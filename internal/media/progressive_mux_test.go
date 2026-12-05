package media

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"math"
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
	"github.com/AMDL-Web/amcore-go/widevine"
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

func decodePCMBytes(t testing.TB, path string, extraArgs ...string) []byte {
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
	return out
}

func decodePCMSHA256(t testing.TB, path string, extraArgs ...string) [32]byte {
	t.Helper()
	return sha256.Sum256(decodePCMBytes(t, path, extraArgs...))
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
			res, err := pureProc.produceToFlatAudioFile(context.Background(), purePath, true,
				func(dst io.Writer, check func([][]byte) bool, onFlush func()) error {
					return ammp4.DecryptStream(context.Background(), bytes.NewReader(fixture.raw), dst, keyOf, ammp4.StreamOptions{
						Mode:    ammp4.OutputPassthrough,
						Check:   check,
						OnFlush: onFlush,
					})
				}, func() { afterInputCalled = true })
			if err != nil {
				t.Fatalf("produceToFlatAudioFile: %v", err)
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
	res, err := proc.produceToFlatAudioFile(context.Background(), outPath, true,
		func(dst io.Writer, check func([][]byte) bool, onFlush func()) error {
			return ammp4.DecryptStream(context.Background(), bytes.NewReader(plain), dst, identityKeySource, ammp4.StreamOptions{
				Mode:    ammp4.OutputPassthrough,
				Check:   check,
				OnFlush: onFlush,
			})
		}, nil)
	if err != nil {
		t.Fatalf("produceToFlatAudioFile: %v", err)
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
			res, err := proc.produceToFlatAudioFile(context.Background(), outPath, true,
				func(dst io.Writer, check func([][]byte) bool, onFlush func()) error {
					return ammp4.DecryptStream(context.Background(), bytes.NewReader(plain), dst, identityKeySource, ammp4.StreamOptions{
						Mode:    ammp4.OutputPassthrough,
						Check:   check,
						OnFlush: onFlush,
					})
				}, nil)
			if err != nil {
				t.Fatalf("produceToFlatAudioFile: %v", err)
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

	res, err := proc.produceToFlatAudioFile(context.Background(), outPath, true,
		func(dst io.Writer, _ func([][]byte) bool, onFlush func()) error {
			return ammp4.DecryptStream(context.Background(), bytes.NewReader(broken.Bytes()), dst, identityKeySource, ammp4.StreamOptions{
				Mode:    ammp4.OutputPassthrough,
				OnFlush: onFlush,
			})
		}, nil)
	if err != nil {
		t.Fatalf("produceToFlatAudioFile: %v", err)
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
	staged := stagedFile{path: outPath, inlineCheck: &checkCopy}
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

	res, err := proc.produceToFlatAudioFileOpts(context.Background(), co64Path, true, true,
		func(dst io.Writer, _ func([][]byte) bool, onFlush func()) error {
			return ammp4.DecryptStream(context.Background(), bytes.NewReader(plain), dst, identityKeySource, ammp4.StreamOptions{
				Mode:    ammp4.OutputPassthrough,
				OnFlush: onFlush,
			})
		}, nil)
	if err != nil {
		t.Fatalf("produceToFlatAudioFileOpts(co64): %v", err)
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

func TestProgressiveMuxFallbackToFFmpeg(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}
	cfg := config.Default()
	cfg.Tools.FFmpeg = "ffmpeg"
	proc := newMP4Processor(cfg)

	t.Run("multi-entry edit list", func(t *testing.T) {
		alacRaw := generateFragmentedALAC(t, "1", 44100, "s16p", "")
		f, err := mp4ff.DecodeFile(bytes.NewReader(alacRaw))
		if err != nil {
			t.Fatal(err)
		}
		edts := &mp4ff.EdtsBox{}
		edts.AddChild(&mp4ff.ElstBox{Entries: []mp4ff.ElstEntry{
			{SegmentDuration: 1000, MediaTime: -1, MediaRateInteger: 1},
			{SegmentDuration: 44100, MediaTime: 0, MediaRateInteger: 1},
		}})
		f.Init.Moov.Traks[0].AddChild(edts)
		var withEdts bytes.Buffer
		if err := f.Encode(&withEdts); err != nil {
			t.Fatal(err)
		}
		outPath := filepath.Join(t.TempDir(), "edts-fallback.m4a")
		res, err := proc.produceToFlatAudioFile(context.Background(), outPath, true,
			func(dst io.Writer, check func([][]byte) bool, onFlush func()) error {
				return ammp4.DecryptStream(context.Background(), bytes.NewReader(withEdts.Bytes()), dst, identityKeySource, ammp4.StreamOptions{
					Mode:    ammp4.OutputPassthrough,
					Check:   check,
					OnFlush: onFlush,
				})
			}, nil)
		if err != nil {
			t.Fatalf("produceToFlatAudioFile(edts): %v", err)
		}
		if res.usedPureGo {
			t.Fatal("expected ffmpeg fallback for multi-entry empty edit list")
		}
		if err := proc.checkIntegrityFile(context.Background(), outPath); err != nil {
			t.Fatalf("edts fallback output invalid: %v", err)
		}
	})

	t.Run("unsupported stbl sample group", func(t *testing.T) {
		aacRaw := fragmentedAAC(t, "1")
		f, err := mp4ff.DecodeFile(bytes.NewReader(aacRaw))
		if err != nil {
			t.Fatal(err)
		}
		f.Init.Moov.Traks[0].Mdia.Minf.Stbl.AddChild(&mp4ff.SgpdBox{
			Version:       1,
			GroupingType:  "rap ",
			DefaultLength: 1,
			SampleGroupEntries: []mp4ff.SampleGroupEntry{
				&mp4ff.RapSampleGroupEntry{NumLeadingSamplesKnown: 0, NumLeadingSamples: 0},
			},
		})
		var withSgpd bytes.Buffer
		if err := f.Encode(&withSgpd); err != nil {
			t.Fatal(err)
		}
		outPath := filepath.Join(t.TempDir(), "sgpd-fallback.m4a")
		res, err := proc.produceToFlatAudioFile(context.Background(), outPath, false,
			func(dst io.Writer, check func([][]byte) bool, onFlush func()) error {
				return ammp4.DecryptStream(context.Background(), bytes.NewReader(withSgpd.Bytes()), dst, identityKeySource, ammp4.StreamOptions{
					Mode:    ammp4.OutputPassthrough,
					Check:   check,
					OnFlush: onFlush,
				})
			}, nil)
		if err != nil {
			t.Fatalf("produceToFlatAudioFile(sgpd): %v", err)
		}
		if res.usedPureGo {
			t.Fatal("expected ffmpeg fallback for non-roll sgpd")
		}
		if err := proc.checkIntegrityFile(context.Background(), outPath); err != nil {
			t.Fatalf("sgpd fallback output invalid: %v", err)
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
	var gotCheck inlineAudioCheck
	err = (realMedia{d: d}).decrypt(context.Background(), decryptRequest{
		codec:  "alac",
		songID: "song-1",
		input:  bytes.NewReader(encrypted.Bytes()),
		size:   int64(encrypted.Len()),
		staged: stagedFile{path: stagedPath},
		keys:   []string{"skd://stale-key"},
	}, decryptHooks{
		inlineChecked: func(c inlineAudioCheck) { gotCheck = c },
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

	res, err := proc.produceToFlatAudioFile(context.Background(), outPath, true,
		func(dst io.Writer, _ func([][]byte) bool, onFlush func()) error {
			return ammp4.DecryptStream(context.Background(), bytes.NewReader(corrupt.Bytes()), dst, identityKeySource, ammp4.StreamOptions{
				Mode:    ammp4.OutputPassthrough,
				OnFlush: onFlush,
			})
		}, nil)
	if err != nil {
		t.Fatalf("produceToFlatAudioFile(corrupt): %v", err)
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
		path:        filepath.Join(tmp, "does-not-exist.m4a"),
		inlineCheck: &checkCopy,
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

	res, err := proc.produceToFlatAudioFile(context.Background(), outPath, true,
		func(dst io.Writer, check func([][]byte) bool, onFlush func()) error {
			return ammp4.DecryptStream(context.Background(), bytes.NewReader(plain), dst, identityKeySource, ammp4.StreamOptions{
				Mode:    ammp4.OutputPassthrough,
				Check:   check,
				OnFlush: onFlush,
			})
		}, nil)
	if err != nil {
		t.Fatalf("produceToFlatAudioFile: %v", err)
	}
	if !res.usedPureGo || !res.check.verified || res.check.err != nil || res.check.sampleCount == 0 {
		t.Fatalf("unexpected inline check result: %+v", res.check)
	}

	d := newTestDownloader(&Downloader{cfg: cfg, mp4: proc})
	media := realMedia{d: d}

	// Intact container passes header-only quick layout check without invoking ffmpeg.
	okCheck := res.check
	if err := media.verify(context.Background(), stagedFile{path: outPath, inlineCheck: &okCheck}, config.IntegrityModeQuick); err != nil {
		t.Fatalf("verify quick on intact file: %v", err)
	}

	// Sample-count mismatch between inline muxer accounting and on-disk moov is caught.
	wrongCount := res.check
	wrongCount.sampleCount++
	if err := media.verify(context.Background(), stagedFile{path: outPath, inlineCheck: &wrongCount}, config.IntegrityModeQuick); err == nil || !strings.Contains(err.Error(), "muxed") {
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
	if err := media.verify(context.Background(), stagedFile{path: badOffsetPath, inlineCheck: &okCheck}, config.IntegrityModeQuick); err == nil || !strings.Contains(err.Error(), "lies outside the media data") {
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
	if err := media.verify(context.Background(), stagedFile{path: truncPath, inlineCheck: &okCheck}, config.IntegrityModeQuick); err == nil {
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
			res, err := proc.produceToFlatAudioFile(ctx, outPath, true,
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

func generateFragmentedAudio(t testing.TB, encoder string, movflags string, duration string, fragDuration string) []byte {
	t.Helper()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}
	src := filepath.Join(t.TempDir(), encoder+"-frag.m4a")
	args := []string{
		"-nostdin", "-y", "-v", "error",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=" + duration,
		"-c:a", encoder, "-f", "mp4",
		"-movflags", movflags,
	}
	if fragDuration != "" {
		args = append(args, "-frag_duration", fragDuration)
	}
	args = append(args, src)
	if out, err := exec.Command("ffmpeg", args...).CombinedOutput(); err != nil {
		t.Fatalf("generate fragmented %s: %v: %s", encoder, err, out)
	}
	raw, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestProgressiveMuxAllAudioCodecsParity(t *testing.T) {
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
		encoder      string
		wantCodec    string
		movflags     string
		duration     string
		fragDuration string
	}{
		{name: "aac-single", encoder: "aac", wantCodec: "mp4a", movflags: "frag_keyframe+empty_moov+default_base_moof", duration: "2"},
		{name: "aac-multi", encoder: "aac", wantCodec: "mp4a", movflags: "frag_keyframe+empty_moov+default_base_moof", duration: "3", fragDuration: "500000"},
		{name: "ec3-single", encoder: "eac3", wantCodec: "ec-3", movflags: "frag_keyframe+empty_moov+default_base_moof+delay_moov", duration: "2"},
		{name: "ec3-multi", encoder: "eac3", wantCodec: "ec-3", movflags: "frag_keyframe+empty_moov+default_base_moof+delay_moov", duration: "3", fragDuration: "500000"},
		{name: "ac3-single", encoder: "ac3", wantCodec: "ac-3", movflags: "frag_keyframe+empty_moov+default_base_moof+delay_moov", duration: "2"},
		{name: "ac3-multi", encoder: "ac3", wantCodec: "ac-3", movflags: "frag_keyframe+empty_moov+default_base_moof+delay_moov", duration: "3", fragDuration: "500000"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			plain := generateFragmentedAudio(t, tc.encoder, tc.movflags, tc.duration, tc.fragDuration)
			fixture := buildEncryptedFixture(t, plain, key, iv, kid)
			keyOf := cencKeySourceForFixture(t, key)

			tmp := t.TempDir()
			refPath := filepath.Join(tmp, "ffmpeg-ref.m4a")
			purePath := filepath.Join(tmp, "pure-go.m4a")

			refCfg := config.Default()
			refCfg.Tools.FFmpeg = "ffmpeg"
			refProc := newMP4Processor(refCfg)
			if err := refProc.produceToFlatFile(context.Background(), refPath, func(dst io.Writer) error {
				return ammp4.DecryptStream(context.Background(), bytes.NewReader(fixture.raw), dst, keyOf, ammp4.StreamOptions{
					Mode: ammp4.OutputPassthrough,
				})
			}, nil); err != nil {
				t.Fatalf("ffmpeg reference flatten: %v", err)
			}

			// Point ffmpeg at a nonexistent binary to prove the pure-Go path never spawns it.
			pureCfg := config.Default()
			pureCfg.Tools.FFmpeg = filepath.Join(tmp, "no-such-ffmpeg")
			pureProc := newMP4Processor(pureCfg)
			var afterCalled bool
			res, err := pureProc.produceToFlatAudioFile(context.Background(), purePath, false,
				func(dst io.Writer, check func([][]byte) bool, onFlush func()) error {
					return ammp4.DecryptStream(context.Background(), bytes.NewReader(fixture.raw), dst, keyOf, ammp4.StreamOptions{
						Mode:    ammp4.OutputPassthrough,
						Check:   check,
						OnFlush: onFlush,
					})
				}, func() { afterCalled = true })
			if err != nil {
				t.Fatalf("produceToFlatAudioFile(%s): %v", tc.name, err)
			}
			if !afterCalled {
				t.Fatal("afterInput hook was not called")
			}
			if !res.usedPureGo {
				t.Fatalf("expected pure-Go mux for %s", tc.name)
			}
			if res.codec != tc.wantCodec {
				t.Fatalf("codec = %q, want %q", res.codec, tc.wantCodec)
			}

			raw, err := os.ReadFile(purePath)
			if err != nil {
				t.Fatal(err)
			}
			if len(raw) < 12 || string(raw[8:12]) != "M4A " {
				t.Fatalf("ftyp major_brand = %q, want \"M4A \"", raw[:min(len(raw), 12)])
			}
			if err := ammp4.VerifyMP4FileLayout(context.Background(), purePath); err != nil {
				t.Fatalf("VerifyMP4FileLayout: %v", err)
			}
			if err := refProc.checkIntegrityFile(context.Background(), purePath); err != nil {
				t.Fatalf("ffmpeg full decode check failed: %v", err)
			}

			// Tagging via writeMetadata (fast tail-moov path) must work without ffmpeg.
			song := applemusic.Song{
				ID: "149257852", Name: "Parity " + tc.name, ArtistName: "Test Artist",
				AlbumName: "Test Album", AlbumID: "149257850", ArtistID: "123456", TrackNumber: 1,
			}
			if err := pureProc.writeMetadata(context.Background(), purePath, song, "[00:00.00]Hello", nil); err != nil {
				t.Fatalf("writeMetadata(%s): %v", tc.name, err)
			}
			tr, err := mp4tag.Open(purePath)
			if err != nil {
				t.Fatalf("mp4tag.Open: %v", err)
			}
			tags, err := tr.Read()
			_ = tr.Close()
			if err != nil {
				t.Fatalf("mp4tag.Read: %v", err)
			}
			if tags.Title != song.Name || tags.Artist != song.ArtistName || tags.Lyrics != "[00:00.00]Hello" {
				t.Fatalf("round-tripped tags mismatch: %+v", tags)
			}
			if got := readMP4CatalogID(purePath); got != 149257852 {
				t.Fatalf("cnID = %d, want 149257852", got)
			}
			if err := refProc.checkIntegrityFile(context.Background(), purePath); err != nil {
				t.Fatalf("ffmpeg full decode check failed after tagging: %v", err)
			}

			// Verify bit-exact coded samples and durations against the unencrypted
			// fragmented source (lossless stream copy, including the final partial
			// frame's duration which ffmpeg's pipe remux drops on EC-3/AC-3).
			plainPath := filepath.Join(tmp, "plain-src.m4a")
			if err := os.WriteFile(plainPath, plain, 0o644); err != nil {
				t.Fatal(err)
			}
			gotSamples, wantSamples := readAudioSamples(t, purePath), readAudioSamples(t, plainPath)
			if len(gotSamples) != len(wantSamples) || len(wantSamples) == 0 {
				t.Fatalf("%s sample count = %d, want %d", tc.name, len(gotSamples), len(wantSamples))
			}
			for i := range wantSamples {
				if gotSamples[i].dur != wantSamples[i].dur || !bytes.Equal(gotSamples[i].data, wantSamples[i].data) {
					t.Fatalf("%s sample %d differs: got %d bytes/dur %d, want %d bytes/dur %d",
						tc.name, i, len(gotSamples[i].data), gotSamples[i].dur, len(wantSamples[i].data), wantSamples[i].dur)
				}
			}
			if tc.wantCodec == "mp4a" {
				if got, want := decodePCMSHA256(t, purePath), decodePCMSHA256(t, refPath); got != want {
					t.Fatalf("PCM SHA256 mismatch for %s: got %x, want %x", tc.name, got, want)
				}
			} else {
				// For EC-3/AC-3, pure-Go preserves both the priming media_time
				// and the final frame's partial stts duration while ffmpeg's
				// pipe-copy drops both. Depending on ffmpeg version, the decoder
				// trims leading priming alone (ffmpeg 6) or both priming and
				// trailing partial-frame padding (ffmpeg 8/9). Either way every
				// decoded sample must match refPCM starting at priming.
				purePCM := decodePCMBytes(t, purePath)
				refPCM := decodePCMBytes(t, refPath)
				outF, err := os.Open(purePath)
				if err != nil {
					t.Fatal(err)
				}
				decOut, err := mp4ff.DecodeFile(outF)
				_ = outF.Close()
				if err != nil {
					t.Fatal(err)
				}
				mdhdDur := decOut.Moov.Traks[0].Mdia.Mdhd.Duration
				var priming uint64
				if edts := decOut.Moov.Traks[0].Edts; edts != nil && len(edts.Elst) > 0 && len(edts.Elst[0].Entries) > 0 {
					priming = uint64(edts.Elst[0].Entries[0].MediaTime)
				}
				start := int(priming * 4)
				wantTrimmedLen := int((mdhdDur - priming) * 4)
				wantFullLen := len(refPCM) - start
				if len(purePCM) != wantTrimmedLen && len(purePCM) != wantFullLen {
					t.Fatalf("%s PCM length = %d bytes, want %d (trimmed) or %d (full after priming=%d)",
						tc.name, len(purePCM), wantTrimmedLen, wantFullLen, priming)
				}
				if !bytes.Equal(purePCM, refPCM[start:start+len(purePCM)]) {
					t.Fatalf("%s PCM (%d bytes) does not match refPCM[%d:%d]",
						tc.name, len(purePCM), start, start+len(purePCM))
				}
			}
		})
	}
}

func TestProgressiveMuxWidevineAACLCWithoutFFmpeg(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}
	plain := generateFragmentedAudio(t, "aac", "frag_keyframe+empty_moov+default_base_moof", "2", "500000")
	key := []byte("0123456789abcdef")
	iv := []byte("12345678")
	kid := mp4ff.UUID([]byte("fedcba9876543210"))
	fixture := buildEncryptedFixture(t, plain, key, iv, kid)
	keys := []widevine.Key{{Type: widevine.KeyTypeContent, KID: kid, Key: key}}

	tmp := t.TempDir()
	pureCfg := config.Default()
	pureCfg.Tools.FFmpeg = filepath.Join(tmp, "no-such-ffmpeg")
	pureProc := newMP4Processor(pureCfg)

	outPath := filepath.Join(tmp, "widevine-aaclc.m4a")
	afterCalled := false
	res, err := pureProc.decryptWidevineToFlatFile(context.Background(), bytes.NewReader(fixture.raw), keys, outPath, true, func() {
		afterCalled = true
	})
	if err != nil {
		t.Fatalf("decryptWidevineToFlatFile without ffmpeg: %v", err)
	}
	if !res.usedPureGo || !res.check.verified || res.check.err != nil || res.check.sampleCount == 0 {
		t.Fatalf("unexpected Widevine AAC-LC inline check: %+v", res)
	}
	if !afterCalled {
		t.Fatal("afterInput callback not invoked")
	}
	song := applemusic.Song{ID: "999", Name: "AAC-LC Track", ArtistName: "Artist", AlbumName: "Album", TrackNumber: 1}
	if err := pureProc.writeMetadata(context.Background(), outPath, song, "", nil); err != nil {
		t.Fatalf("writeMetadata on Widevine AAC-LC: %v", err)
	}
	if err := ammp4.VerifyMP4FileLayout(context.Background(), outPath); err != nil {
		t.Fatalf("VerifyMP4FileLayout: %v", err)
	}
	refCfg := config.Default()
	refCfg.Tools.FFmpeg = "ffmpeg"
	if err := newMP4Processor(refCfg).checkIntegrityFile(context.Background(), outPath); err != nil {
		t.Fatalf("ffmpeg decode check on Widevine AAC-LC: %v", err)
	}
}

func TestProgressiveMuxEditListPriming(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}

	cases := []struct {
		name           string
		encoder        string
		movflags       string
		movieTimescale uint32 // 0 keeps default
		priming        int64
	}{
		{name: "aac-2112-same-timescale", encoder: "aac", movflags: "frag_keyframe+empty_moov+default_base_moof", movieTimescale: 0, priming: 2112},
		{name: "aac-2112-movie-1000", encoder: "aac", movflags: "frag_keyframe+empty_moov+default_base_moof", movieTimescale: 1000, priming: 2112},
		{name: "ec3-3072-movie-1000", encoder: "eac3", movflags: "frag_keyframe+empty_moov+default_base_moof+delay_moov", movieTimescale: 1000, priming: 3072},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw := generateFragmentedAudio(t, tc.encoder, tc.movflags, "2", "500000")
			f, err := mp4ff.DecodeFile(bytes.NewReader(raw))
			if err != nil {
				t.Fatal(err)
			}
			if tc.movieTimescale > 0 {
				f.Init.Moov.Mvhd.Timescale = tc.movieTimescale
			}
			trak := f.Init.Moov.Traks[0]
			// Replace or add an Apple-style fMP4 priming placeholder edit list (segment_duration=0).
			var kept []mp4ff.Box
			for _, c := range trak.Children {
				if c.Type() != "edts" {
					kept = append(kept, c)
				}
			}
			trak.Children = kept
			trak.Edts = nil
			edts := &mp4ff.EdtsBox{}
			edts.AddChild(&mp4ff.ElstBox{Entries: []mp4ff.ElstEntry{{
				SegmentDuration:  0,
				MediaTime:        tc.priming,
				MediaRateInteger: 1,
			}}})
			trak.AddChild(edts)

			var withEdts bytes.Buffer
			if err := f.Encode(&withEdts); err != nil {
				t.Fatal(err)
			}

			tmp := t.TempDir()
			purePath := filepath.Join(tmp, "pure-edts.m4a")
			refPath := filepath.Join(tmp, "ref-edts.m4a")

			pureCfg := config.Default()
			pureCfg.Tools.FFmpeg = filepath.Join(tmp, "no-such-ffmpeg")
			res, err := newMP4Processor(pureCfg).produceToFlatAudioFile(context.Background(), purePath, false,
				func(dst io.Writer, check func([][]byte) bool, onFlush func()) error {
					return ammp4.DecryptStream(context.Background(), bytes.NewReader(withEdts.Bytes()), dst, identityKeySource, ammp4.StreamOptions{
						Mode:    ammp4.OutputPassthrough,
						Check:   check,
						OnFlush: onFlush,
					})
				}, nil)
			if err != nil {
				t.Fatalf("produceToFlatAudioFile: %v", err)
			}
			if !res.usedPureGo {
				t.Fatal("expected pure-Go mux for single forward priming edit list")
			}

			outFile, err := os.Open(purePath)
			if err != nil {
				t.Fatal(err)
			}
			decoded, err := mp4ff.DecodeFile(outFile)
			_ = outFile.Close()
			if err != nil {
				t.Fatalf("DecodeFile: %v", err)
			}
			outTrak := decoded.Moov.Traks[0]
			if outTrak.Edts == nil || len(outTrak.Edts.Elst) != 1 || len(outTrak.Edts.Elst[0].Entries) != 1 {
				t.Fatalf("expected single elst entry in output, got %+v", outTrak.Edts)
			}
			elstEntry := outTrak.Edts.Elst[0].Entries[0]
			mdhdDur := outTrak.Mdia.Mdhd.Duration
			mdhdTS := uint64(outTrak.Mdia.Mdhd.Timescale)
			mvhdTS := uint64(decoded.Moov.Mvhd.Timescale)
			if mvhdTS != mdhdTS {
				t.Fatalf("mvhd timescale = %d, want sample-exact mdhd timescale %d", mvhdTS, mdhdTS)
			}
			wantSegDur := mdhdDur - uint64(tc.priming)
			if elstEntry.MediaTime != tc.priming {
				t.Fatalf("elst MediaTime = %d, want %d", elstEntry.MediaTime, tc.priming)
			}
			if elstEntry.SegmentDuration != wantSegDur {
				t.Fatalf("elst SegmentDuration = %d, want %d (mdhdDur=%d mdhdTS=%d mvhdTS=%d)",
					elstEntry.SegmentDuration, wantSegDur, mdhdDur, mdhdTS, mvhdTS)
			}
			if outTrak.Tkhd.Duration != wantSegDur || decoded.Moov.Mvhd.Duration != wantSegDur {
				t.Fatalf("tkhd=%d mvhd=%d, want %d", outTrak.Tkhd.Duration, decoded.Moov.Mvhd.Duration, wantSegDur)
			}

			refCfg := config.Default()
			refCfg.Tools.FFmpeg = "ffmpeg"
			refProc := newMP4Processor(refCfg)
			if err := refProc.produceToFlatFile(context.Background(), refPath, func(dst io.Writer) error {
				return ammp4.DecryptStream(context.Background(), bytes.NewReader(withEdts.Bytes()), dst, identityKeySource, ammp4.StreamOptions{
					Mode: ammp4.OutputPassthrough,
				})
			}, nil); err != nil {
				t.Fatalf("ffmpeg reference flatten: %v", err)
			}
			if err := refProc.checkIntegrityFile(context.Background(), purePath); err != nil {
				t.Fatalf("ffmpeg integrity check failed: %v", err)
			}
			if tc.encoder == "aac" {
				if got, want := decodePCMSHA256(t, purePath), decodePCMSHA256(t, refPath); got != want {
					t.Fatalf("PCM mismatch with priming edit list: got %x, want %x", got, want)
				}
			} else {
				// ffmpeg pipe-copy drops EC-3 priming media_time and final
				// partial frame duration; depending on ffmpeg version, decoding
				// trims leading priming alone (ffmpeg 6) or both priming and
				// trailing partial-frame padding (ffmpeg 8/9). Verify every
				// decoded sample matches refPCM starting at tc.priming.
				purePCM := decodePCMBytes(t, purePath)
				refPCM := decodePCMBytes(t, refPath)
				start := int(tc.priming * 4)
				wantTrimmedLen := int((mdhdDur - uint64(tc.priming)) * 4)
				wantFullLen := len(refPCM) - start
				if len(purePCM) != wantTrimmedLen && len(purePCM) != wantFullLen {
					t.Fatalf("EC-3 priming PCM length = %d bytes, want %d (trimmed) or %d (full after priming=%d)",
						len(purePCM), wantTrimmedLen, wantFullLen, tc.priming)
				}
				if !bytes.Equal(purePCM, refPCM[start:start+len(purePCM)]) {
					t.Fatalf("EC-3 priming PCM (%d bytes) differs from refPCM[%d:%d]",
						len(purePCM), start, start+len(purePCM))
				}
			}
		})
	}

	t.Run("elst-v1-upgrade-on-64bit-duration", func(t *testing.T) {
		raw := generateFragmentedAudio(t, "aac", "frag_keyframe+empty_moov+default_base_moof", "1", "")
		f, err := mp4ff.DecodeFile(bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		largeDur := uint64(math.MaxUint32) + 42
		edts := &mp4ff.EdtsBox{}
		edts.AddChild(&mp4ff.ElstBox{Version: 1, Entries: []mp4ff.ElstEntry{{
			SegmentDuration:  largeDur,
			MediaTime:        2112,
			MediaRateInteger: 1,
		}}})
		f.Init.Moov.Traks[0].AddChild(edts)
		var buf bytes.Buffer
		if err := f.Encode(&buf); err != nil {
			t.Fatal(err)
		}
		tmp := t.TempDir()
		outPath := filepath.Join(tmp, "elst-v1.m4a")
		pureCfg := config.Default()
		pureCfg.Tools.FFmpeg = filepath.Join(tmp, "no-such-ffmpeg")
		res, err := newMP4Processor(pureCfg).produceToFlatAudioFile(context.Background(), outPath, false,
			func(dst io.Writer, check func([][]byte) bool, onFlush func()) error {
				return ammp4.DecryptStream(context.Background(), bytes.NewReader(buf.Bytes()), dst, identityKeySource, ammp4.StreamOptions{
					Mode:    ammp4.OutputPassthrough,
					Check:   check,
					OnFlush: onFlush,
				})
			}, nil)
		if err != nil || !res.usedPureGo {
			t.Fatalf("produceToFlatAudioFile(elst v1): usedPureGo=%v err=%v", res.usedPureGo, err)
		}
		outFile, err := os.Open(outPath)
		if err != nil {
			t.Fatal(err)
		}
		decoded, err := mp4ff.DecodeFile(outFile)
		_ = outFile.Close()
		if err != nil {
			t.Fatal(err)
		}
		elst := decoded.Moov.Traks[0].Edts.Elst[0]
		if elst.Version != 1 || elst.Entries[0].SegmentDuration != largeDur {
			t.Fatalf("elst = v%d dur=%d, want v1 dur=%d", elst.Version, elst.Entries[0].SegmentDuration, largeDur)
		}
	})
}

func TestProgressiveMuxRollSampleGroups(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}

	t.Run("init-sgpd-and-fragment-sbgp", func(t *testing.T) {
		raw := generateFragmentedAudio(t, "aac", "frag_keyframe+empty_moov+default_base_moof", "2", "500000")
		f, err := mp4ff.DecodeFile(bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		stbl := f.Init.Moov.Traks[0].Mdia.Minf.Stbl
		stbl.AddChild(&mp4ff.SgpdBox{
			Version:       1,
			GroupingType:  "roll",
			DefaultLength: 2,
			SampleGroupEntries: []mp4ff.SampleGroupEntry{
				&mp4ff.RollSampleGroupEntry{RollDistance: -1},
			},
		})
		totalSamples := uint32(0)
		for _, seg := range f.Segments {
			for _, frag := range seg.Fragments {
				traf := frag.Moof.Trafs[0]
				cnt := uint32(len(traf.Truns[0].Samples))
				totalSamples += cnt
				sbgp := &mp4ff.SbgpBox{
					GroupingType:            "roll",
					SampleCounts:            []uint32{cnt},
					GroupDescriptionIndices: []uint32{1},
				}
				_ = traf.AddChild(sbgp)
				if traf.Truns[0].HasDataOffset() {
					traf.Truns[0].DataOffset += int32(sbgp.Size())
				}
			}
		}
		var buf bytes.Buffer
		if err := f.Encode(&buf); err != nil {
			t.Fatal(err)
		}

		tmp := t.TempDir()
		outPath := filepath.Join(tmp, "roll-init.m4a")
		pureCfg := config.Default()
		pureCfg.Tools.FFmpeg = filepath.Join(tmp, "no-such-ffmpeg")
		res, err := newMP4Processor(pureCfg).produceToFlatAudioFile(context.Background(), outPath, false,
			func(dst io.Writer, check func([][]byte) bool, onFlush func()) error {
				return ammp4.DecryptStream(context.Background(), bytes.NewReader(buf.Bytes()), dst, identityKeySource, ammp4.StreamOptions{
					Mode:    ammp4.OutputPassthrough,
					Check:   check,
					OnFlush: onFlush,
				})
			}, nil)
		if err != nil || !res.usedPureGo {
			t.Fatalf("produceToFlatAudioFile(roll init): usedPureGo=%v err=%v", res.usedPureGo, err)
		}

		outFile, err := os.Open(outPath)
		if err != nil {
			t.Fatal(err)
		}
		decoded, err := mp4ff.DecodeFile(outFile)
		_ = outFile.Close()
		if err != nil {
			t.Fatal(err)
		}
		outStbl := decoded.Moov.Traks[0].Mdia.Minf.Stbl
		if len(outStbl.Sgpds) != 1 || outStbl.Sgpds[0].GroupingType != "roll" || len(outStbl.Sgpds[0].SampleGroupEntries) != 1 {
			t.Fatalf("unexpected output sgpds: %+v", outStbl.Sgpds)
		}
		if len(outStbl.Sbgps) != 1 || outStbl.Sbgps[0].GroupingType != "roll" ||
			len(outStbl.Sbgps[0].SampleCounts) != 1 || outStbl.Sbgps[0].SampleCounts[0] != totalSamples ||
			outStbl.Sbgps[0].GroupDescriptionIndices[0] != 1 {
			t.Fatalf("unexpected RLE output sbgps: %+v (want single run of %d -> 1)", outStbl.Sbgps, totalSamples)
		}
		refCfg := config.Default()
		refCfg.Tools.FFmpeg = "ffmpeg"
		if err := newMP4Processor(refCfg).checkIntegrityFile(context.Background(), outPath); err != nil {
			t.Fatalf("ffmpeg decode check failed: %v", err)
		}
	})

	t.Run("fragment-local-sgpd-dedup", func(t *testing.T) {
		raw := generateFragmentedAudio(t, "aac", "frag_keyframe+empty_moov+default_base_moof", "2", "500000")
		f, err := mp4ff.DecodeFile(bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		totalSamples := uint32(0)
		for _, seg := range f.Segments {
			for _, frag := range seg.Fragments {
				traf := frag.Moof.Trafs[0]
				cnt := uint32(len(traf.Truns[0].Samples))
				totalSamples += cnt
				sgpd := &mp4ff.SgpdBox{
					Version:       1,
					GroupingType:  "roll",
					DefaultLength: 2,
					SampleGroupEntries: []mp4ff.SampleGroupEntry{
						&mp4ff.RollSampleGroupEntry{RollDistance: -1},
					},
				}
				sbgp := &mp4ff.SbgpBox{
					GroupingType:            "roll",
					SampleCounts:            []uint32{cnt},
					GroupDescriptionIndices: []uint32{sbgpFragmentIndexBase + 1},
				}
				_ = traf.AddChild(sgpd)
				_ = traf.AddChild(sbgp)
				if traf.Truns[0].HasDataOffset() {
					traf.Truns[0].DataOffset += int32(sgpd.Size() + sbgp.Size())
				}
			}
		}
		var buf bytes.Buffer
		if err := f.Encode(&buf); err != nil {
			t.Fatal(err)
		}

		tmp := t.TempDir()
		outPath := filepath.Join(tmp, "roll-frag-local.m4a")
		pureCfg := config.Default()
		pureCfg.Tools.FFmpeg = filepath.Join(tmp, "no-such-ffmpeg")
		res, err := newMP4Processor(pureCfg).produceToFlatAudioFile(context.Background(), outPath, false,
			func(dst io.Writer, check func([][]byte) bool, onFlush func()) error {
				return ammp4.DecryptStream(context.Background(), bytes.NewReader(buf.Bytes()), dst, identityKeySource, ammp4.StreamOptions{
					Mode:    ammp4.OutputPassthrough,
					Check:   check,
					OnFlush: onFlush,
				})
			}, nil)
		if err != nil || !res.usedPureGo {
			t.Fatalf("produceToFlatAudioFile(roll frag-local): usedPureGo=%v err=%v", res.usedPureGo, err)
		}

		outFile, err := os.Open(outPath)
		if err != nil {
			t.Fatal(err)
		}
		decoded, err := mp4ff.DecodeFile(outFile)
		_ = outFile.Close()
		if err != nil {
			t.Fatal(err)
		}
		outStbl := decoded.Moov.Traks[0].Mdia.Minf.Stbl
		if len(outStbl.Sgpds) != 1 || len(outStbl.Sgpds[0].SampleGroupEntries) != 1 {
			t.Fatalf("expected deduplicated single roll sgpd entry, got %+v", outStbl.Sgpds)
		}
		if len(outStbl.Sbgps) != 1 || len(outStbl.Sbgps[0].SampleCounts) != 1 ||
			outStbl.Sbgps[0].SampleCounts[0] != totalSamples || outStbl.Sbgps[0].GroupDescriptionIndices[0] != 1 {
			t.Fatalf("unexpected deduplicated sbgps: %+v (want %d -> 1)", outStbl.Sbgps, totalSamples)
		}
		refCfg := config.Default()
		refCfg.Tools.FFmpeg = "ffmpeg"
		if err := newMP4Processor(refCfg).checkIntegrityFile(context.Background(), outPath); err != nil {
			t.Fatalf("ffmpeg decode check failed: %v", err)
		}
	})
}

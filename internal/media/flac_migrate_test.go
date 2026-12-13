package media

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"amdl/internal/applemusic"
	"amdl/internal/config"

	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
	flacpcm "github.com/tphakala/go-flac/pcm"
)

func TestProbeAndMigrateALACToFLAC(t *testing.T) {
	t.Parallel()
	ffmpegPath, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not found on PATH")
	}

	dir := t.TempDir()
	wavPath := filepath.Join(dir, "src.wav")
	alacPath := filepath.Join(dir, "01. Test Song.m4a")
	aacPath := filepath.Join(dir, "02. Lossy Song.m4a")
	lrcPath := filepath.Join(dir, "01. Test Song.lrc")

	pcm := synthFLACTestPCM(6000, 2, 24)
	if err := writeFLACTestWAV(wavPath, 96000, 2, 24, pcm); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(ffmpegPath, "-v", "error", "-y", "-i", wavPath, "-c:a", "alac", "-sample_fmt", "s32p", alacPath).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg alac: %v (%s)", err, string(out))
	}
	if out, err := exec.Command(ffmpegPath, "-v", "error", "-y", "-i", wavPath, "-c:a", "aac", "-b:a", "256k", aacPath).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg aac: %v (%s)", err, string(out))
	}
	if err := os.WriteFile(lrcPath, []byte("[00:01.00]Sidecar lyrics"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Tag ALAC file using AMDL's own MP4 tagger (including multi-value ARTISTS, cnID, cover, lyrics).
	proc := newMP4Processor(config.Default())
	song := applemusic.Song{
		ID:            "1591893573",
		Name:          "Test Song",
		ArtistName:    "Artist A & Artist B",
		Artists:       []string{"Artist A", "Artist B"},
		AlbumName:     "Test Album",
		AlbumArtist:   "Artist A & Artist B",
		AlbumArtists:  []string{"Artist A", "Artist B"},
		TrackNumber:   1,
		TrackCount:    10,
		ISRC:          "USTEST2600009",
		ContentRating: "explicit",
	}
	if err := proc.writeMetadata(context.Background(), alacPath, song, "[00:01.00]Embedded lyrics", makeTestJPEG(t, 48, 48)); err != nil {
		t.Fatalf("writeMetadata: %v", err)
	}
	origMod := time.Date(2025, 6, 15, 10, 30, 0, 0, time.UTC)
	_ = os.Chtimes(alacPath, origMod, origMod)

	// 1. Probe ALAC -> needs_migration; Probe AAC -> unsupported (not_alac).
	alacProbe, err := ProbeALACToFLAC(alacPath)
	if err != nil {
		t.Fatalf("ProbeALACToFLAC(alac): %v", err)
	}
	if alacProbe.Status != ALACToFLACNeedsMigration || alacProbe.BitDepth != 24 || alacProbe.SampleRate != 96000 {
		t.Fatalf("alacProbe = %+v", alacProbe)
	}
	aacProbe, err := ProbeALACToFLAC(aacPath)
	if err != nil {
		t.Fatalf("ProbeALACToFLAC(aac): %v", err)
	}
	if aacProbe.Status != ALACToFLACUnsupported || aacProbe.Reason != "not_alac" {
		t.Fatalf("aacProbe = %+v, want unsupported/not_alac", aacProbe)
	}

	// 2. Migrate ALAC -> FLAC with PreserveModTime & OnCommitted callback.
	var committedPath string
	var committedSize int64
	res, err := MigrateALACToFLAC(context.Background(), alacPath, ALACToFLACMigrateOptions{
		CompressionLevel: 5,
		PreserveModTime:  true,
		OnCommitted: func(newPath string, newSize int64) error {
			committedPath = newPath
			committedSize = newSize
			return nil
		},
	})
	if err != nil {
		t.Fatalf("MigrateALACToFLAC: %v", err)
	}
	wantFLAC := filepath.Join(dir, "01. Test Song.flac")
	if !res.Migrated || res.NewPath != wantFLAC || committedPath != wantFLAC || committedSize != res.NewSize {
		t.Fatalf("migrate result = %+v, committed=(%q, %d)", res, committedPath, committedSize)
	}
	if _, err := os.Stat(alacPath); !os.IsNotExist(err) {
		t.Fatalf("expected source .m4a to be removed after commit, stat err = %v", err)
	}
	if _, err := os.Stat(lrcPath); err != nil {
		t.Fatalf("sidecar .lrc must stay intact: %v", err)
	}
	flacStat, err := os.Stat(wantFLAC)
	if err != nil {
		t.Fatalf("stat new flac: %v", err)
	}
	if !flacStat.ModTime().UTC().Equal(origMod) {
		t.Fatalf("mtime = %v, want %v", flacStat.ModTime().UTC(), origMod)
	}

	// 3. Probe migrated FLAC -> compliant.
	flacProbe, err := ProbeALACToFLAC(wantFLAC)
	if err != nil {
		t.Fatalf("ProbeALACToFLAC(flac): %v", err)
	}
	if flacProbe.Status != ALACToFLACCompliant || flacProbe.BitDepth != 24 || flacProbe.SampleRate != 96000 {
		t.Fatalf("flacProbe = %+v", flacProbe)
	}

	// 4. Verify MD5/PCM & preserved tags (including multi-value ARTISTS, cnID, lyrics).
	f, err := os.Open(wantFLAC)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := flacpcm.DecodeInterleaved(f); err != nil {
		_ = f.Close()
		t.Fatalf("FLAC decode/MD5 failed: %v", err)
	}
	st, _ := f.Stat()
	blocks, _, err := readFLACMetadataBlocks(f, st.Size())
	if err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	var gotArtists []string
	var gotCatID, gotISRC string
	for _, b := range blocks {
		if b.typ == flacBlockVorbisComment {
			raw := make([]byte, b.payloadLen)
			_, _ = f.ReadAt(raw, b.payloadOff)
			_, vtags, _ := parseVorbisCommentPayload(raw)
			for _, tag := range vtags {
				switch tag.Key {
				case "ARTISTS":
					gotArtists = append(gotArtists, tag.Value)
				case "ITUNESCATALOGID":
					gotCatID = tag.Value
				case "ISRC":
					gotISRC = tag.Value
				}
			}
		}
	}
	_ = f.Close()
	if !reflect.DeepEqual(gotArtists, []string{"Artist A", "Artist B"}) {
		t.Fatalf("migrated ARTISTS = %v", gotArtists)
	}
	if gotCatID != "1591893573" || gotISRC != "USTEST2600009" {
		t.Fatalf("migrated catalog/ISRC = (%q, %q)", gotCatID, gotISRC)
	}
	if lyr, ok := readFLACLyrics(wantFLAC); !ok || lyr != "[00:01.00]Embedded lyrics" {
		t.Fatalf("migrated lyrics = (%q, %v)", lyr, ok)
	}
}

func TestMigrateALACToFLACOversizedCoverRefetchAndRollback(t *testing.T) {
	t.Parallel()
	ffmpegPath, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not found on PATH")
	}

	dir := t.TempDir()
	wavPath := filepath.Join(dir, "src.wav")
	alacPath := filepath.Join(dir, "01. Oversized Cover.m4a")
	pcm := synthFLACTestPCM(2048, 2, 16)
	if err := writeFLACTestWAV(wavPath, 44100, 2, 16, pcm); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(ffmpegPath, "-v", "error", "-y", "-i", wavPath, "-c:a", "alac", alacPath).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg alac: %v (%s)", err, string(out))
	}

	// Build a >16 MiB PNG payload (valid PNG header + zero padding) so
	// ProbeALACToFLAC detects OversizedCover and MigrateALACToFLAC invokes RefetchCoverJPEG.
	oversizedPNG := make([]byte, flacMaxMetadataBlockBytes+1024)
	copy(oversizedPNG, []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A})

	proc := newMP4Processor(config.Default())
	song := applemusic.Song{
		ID:          "1591893573",
		Name:        "Oversized Cover",
		ArtistName:  "Coldplay",
		AlbumName:   "Music Of The Spheres",
		TrackNumber: 1,
		TrackCount:  12,
	}
	if err := proc.writeMetadata(context.Background(), alacPath, song, "", oversizedPNG); err != nil {
		t.Fatalf("writeMetadata oversized: %v", err)
	}

	probe, err := ProbeALACToFLAC(alacPath)
	if err != nil {
		t.Fatalf("ProbeALACToFLAC: %v", err)
	}
	if probe.Status != ALACToFLACNeedsMigration || !probe.OversizedCover {
		t.Fatalf("probe = %+v, want needs_migration with OversizedCover=true", probe)
	}

	// FLACCoverModeNone returns ErrOversizedCover directly and keeps source .m4a intact.
	if _, err := MigrateALACToFLAC(context.Background(), alacPath, ALACToFLACMigrateOptions{
		CompressionLevel: 5,
		CoverMode:        FLACCoverModeNone,
	}); !errors.Is(err, ErrOversizedCover) {
		t.Fatalf("FLACCoverModeNone on oversized cover: got %v, want ErrOversizedCover", err)
	}
	if _, err := os.Stat(alacPath); err != nil {
		t.Fatalf("source .m4a must remain untouched when FLACCoverModeNone skips oversized cover: %v", err)
	}
	wantFLAC := filepath.Join(dir, "01. Oversized Cover.flac")
	if _, err := os.Stat(wantFLAC); !os.IsNotExist(err) {
		t.Fatalf("no .flac should be created on ErrOversizedCover, stat err = %v", err)
	}

	// FLACCoverModeOversized without a valid replacement must also return
	// ErrOversizedCover rather than silently stripping artwork and deleting .m4a.
	if _, err := MigrateALACToFLAC(context.Background(), alacPath, ALACToFLACMigrateOptions{
		CompressionLevel: 5,
		CoverMode:        FLACCoverModeOversized,
	}); !errors.Is(err, ErrOversizedCover) {
		t.Fatalf("FLACCoverModeOversized without replacement: got %v, want ErrOversizedCover", err)
	}
	if _, err := os.Stat(alacPath); err != nil {
		t.Fatalf("source .m4a must remain untouched when FLACCoverModeOversized cannot replace cover: %v", err)
	}

	// Verify OnCommitted error rolls back .flac and keeps source .m4a intact.
	smallJPEG := makeTestJPEG(t, 64, 64)
	rollbackErr := os.ErrPermission
	if _, err := MigrateALACToFLAC(context.Background(), alacPath, ALACToFLACMigrateOptions{
		CompressionLevel: 5,
		CoverMode:        FLACCoverModeOversized,
		RefetchCoverJPEG: func(context.Context, string) ([]byte, error) {
			return smallJPEG, nil
		},
		OnCommitted: func(string, int64) error {
			return rollbackErr
		},
	}); err != rollbackErr {
		t.Fatalf("expected rollbackErr, got %v", err)
	}
	if _, err := os.Stat(alacPath); err != nil {
		t.Fatalf("source .m4a must remain on rollback: %v", err)
	}
	if _, err := os.Stat(wantFLAC); !os.IsNotExist(err) {
		t.Fatalf("rolled-back .flac must be removed, stat err = %v", err)
	}

	// Migrate with RefetchCoverJPEG returning a compact JPEG.
	var gotSongID string
	res, err := MigrateALACToFLAC(context.Background(), alacPath, ALACToFLACMigrateOptions{
		CompressionLevel: 5,
		CoverMode:        FLACCoverModeOversized,
		RefetchCoverJPEG: func(_ context.Context, songID string) ([]byte, error) {
			gotSongID = songID
			return smallJPEG, nil
		},
	})
	if err != nil {
		t.Fatalf("MigrateALACToFLAC refetch: %v", err)
	}
	if !res.Migrated || !res.CoverRefetchedJPEG || res.CoverSkippedOversized {
		t.Fatalf("unexpected migrate result: %+v", res)
	}
	if gotSongID != "1591893573" {
		t.Fatalf("RefetchCoverJPEG songID = %q, want 1591893573", gotSongID)
	}

	// Confirm the resulting FLAC carries a METADATA_BLOCK_PICTURE block.
	f, err := os.Open(wantFLAC)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	st, _ := f.Stat()
	blocks, _, err := readFLACMetadataBlocks(f, st.Size())
	if err != nil {
		t.Fatal(err)
	}
	hasPicture := false
	for _, b := range blocks {
		if b.typ == flacBlockPicture {
			hasPicture = true
		}
	}
	if !hasPicture {
		t.Fatalf("expected refetched JPEG picture block in migrated FLAC")
	}

	// Default CoverMode (empty -> FLACCoverModeAllJPEG) converts a normal
	// (non-oversized) PNG cover to JPEG using local PNG->JPEG fallback when
	// RefetchCoverJPEG is nil.
	pngTrackPath := filepath.Join(dir, "02. Small PNG.m4a")
	if out, err := exec.Command(ffmpegPath, "-v", "error", "-y", "-i", wavPath, "-c:a", "alac", pngTrackPath).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg alac for small png: %v (%s)", err, string(out))
	}
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, image.NewRGBA(image.Rect(0, 0, 32, 32))); err != nil {
		t.Fatal(err)
	}
	if err := proc.writeMetadata(context.Background(), pngTrackPath, song, "", pngBuf.Bytes()); err != nil {
		t.Fatalf("writeMetadata small png: %v", err)
	}
	allRes, err := MigrateALACToFLAC(context.Background(), pngTrackPath, ALACToFLACMigrateOptions{
		CompressionLevel: 5,
	})
	if err != nil {
		t.Fatalf("MigrateALACToFLAC all_jpeg: %v", err)
	}
	if !allRes.Migrated || !allRes.CoverRefetchedJPEG {
		t.Fatalf("expected all_jpeg to convert PNG cover to JPEG: %+v", allRes)
	}
	rawFLAC, err := os.ReadFile(allRes.NewPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(rawFLAC, []byte("image/jpeg")) {
		t.Fatalf("expected image/jpeg PICTURE block in all_jpeg output")
	}
}

func TestProbeALACToFLACRejectsMultiTrackAndTruncatedFLAC(t *testing.T) {
	t.Parallel()
	ffmpegPath, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not found on PATH")
	}

	dir := t.TempDir()
	wavPath := filepath.Join(dir, "src.wav")
	multiPath := filepath.Join(dir, "multi.m4a")
	pcm := synthFLACTestPCM(2048, 2, 16)
	if err := writeFLACTestWAV(wavPath, 44100, 2, 16, pcm); err != nil {
		t.Fatal(err)
	}
	// Mux one ALAC track + one AAC track into the same .m4a container.
	if out, err := exec.Command(
		ffmpegPath, "-v", "error", "-y",
		"-i", wavPath, "-i", wavPath,
		"-map", "0:a", "-map", "1:a",
		"-c:a:0", "alac", "-c:a:1", "aac", "-b:a:1", "128k",
		multiPath,
	).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg multi-track: %v (%s)", err, string(out))
	}

	probe, err := ProbeALACToFLAC(multiPath)
	if err != nil {
		t.Fatalf("ProbeALACToFLAC(multi): %v", err)
	}
	if probe.Status != ALACToFLACUnsupported || probe.Reason != "multi_track" {
		t.Fatalf("multi-track probe = %+v, want unsupported/multi_track", probe)
	}
	res, err := MigrateALACToFLAC(context.Background(), multiPath, ALACToFLACMigrateOptions{CompressionLevel: 5})
	if err != nil {
		t.Fatalf("MigrateALACToFLAC(multi): %v", err)
	}
	if res.Migrated || res.Reason != "multi_track" {
		t.Fatalf("expected multi-track skip, got %+v", res)
	}
	if _, err := os.Stat(multiPath); err != nil {
		t.Fatalf("multi-track source must stay intact: %v", err)
	}

	// Verify truncated 42-byte FLAC (STREAMINFO only, no audio frames) is NOT compliant.
	alacPath := filepath.Join(dir, "valid.m4a")
	flacPath := filepath.Join(dir, "valid.flac")
	if out, err := exec.Command(ffmpegPath, "-v", "error", "-y", "-i", wavPath, "-c:a", "alac", alacPath).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg alac: %v (%s)", err, string(out))
	}
	if _, err := transcodeALACToFLAC(context.Background(), alacPath, flacPath, 5, nil, nil); err != nil {
		t.Fatalf("transcode: %v", err)
	}
	raw, err := os.ReadFile(flacPath)
	if err != nil {
		t.Fatal(err)
	}
	truncPath := filepath.Join(dir, "truncated.flac")
	// Keep 42 bytes and set last-metadata-block bit on STREAMINFO to mimic a header-only truncated FLAC.
	trunc := append([]byte(nil), raw[:42]...)
	trunc[4] |= 0x80
	if err := os.WriteFile(truncPath, trunc, 0o644); err != nil {
		t.Fatal(err)
	}
	truncProbe, err := ProbeALACToFLAC(truncPath)
	if err != nil {
		t.Fatalf("ProbeALACToFLAC(truncated): %v", err)
	}
	if truncProbe.Status != ALACToFLACUnsupported {
		t.Fatalf("truncated FLAC probe = %+v, want unsupported", truncProbe)
	}

	// Verify installFileNoOverwrite refuses to clobber an existing target.
	tmpFile := filepath.Join(dir, "staged.flac")
	existing := filepath.Join(dir, "existing.flac")
	if err := os.WriteFile(tmpFile, []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(existing, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := installFileNoOverwrite(tmpFile, existing); !os.IsExist(err) {
		t.Fatalf("installFileNoOverwrite err = %v, want os.ErrExist", err)
	}
	got, _ := os.ReadFile(existing)
	if string(got) != "keep" {
		t.Fatalf("existing file clobbered: %q", string(got))
	}
}

func TestProbeAndMigrateUntouchedDamagedALACEscapeFrame(t *testing.T) {
	t.Parallel()
	ffmpegPath, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not found on PATH")
	}

	dir := t.TempDir()
	wavPath := filepath.Join(dir, "noise.wav")
	// Independent full-scale stereo white noise forces ffmpeg's standard ALAC
	// encoder (with RiceLimit=10) to emit real uncompressed escape frames.
	noisePCM := [][]int32{make([]int32, 4096*2), make([]int32, 4096*2)}
	var rng uint64 = 0x9e3779b97f4a7c15
	for ch := range noisePCM {
		for i := range noisePCM[ch] {
			rng ^= rng << 13
			rng ^= rng >> 7
			rng ^= rng << 17
			noisePCM[ch][i] = int32(int16(rng))
		}
	}
	if err := writeFLACTestWAV(wavPath, 44100, 2, 16, noisePCM); err != nil {
		t.Fatal(err)
	}
	alacPath := filepath.Join(dir, "untouched-damaged.m4a")
	cmd := exec.Command(ffmpegPath, "-nostdin", "-y", "-v", "error", "-i", wavPath, "-c:a", "alac", alacPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg escape fixture: %v (%s)", err, string(out))
	}

	raw, err := os.ReadFile(alacPath)
	if err != nil {
		t.Fatal(err)
	}
	layout, err := ammp4.InspectMP4Layout(bytes.NewReader(raw), int64(len(raw)))
	if err != nil || len(layout.Tracks) == 0 || layout.Tracks[0].ALAC == nil {
		t.Fatalf("InspectMP4Layout = %v", err)
	}
	loc := layout.Tracks[0].Samples[0]
	pkt := raw[loc.Offset : loc.Offset+int64(loc.Size)]
	if st := ammp4.InspectALACPacket(pkt, *layout.Tracks[0].ALAC); !st.IsEscape || !st.CleanTerminator() {
		t.Fatalf("fixture packet 0 not a clean escape frame: %+v", st)
	}
	// Overwrite the final byte so TYPE_END (0b111) is destroyed, mimicking an
	// untouched Apple Music upstream-damaged escape frame (alac_escape_repair=none).
	pkt[len(pkt)-1] = 0x15
	if err := os.WriteFile(alacPath, raw, 0o644); err != nil {
		t.Fatal(err)
	}

	probe, err := ProbeALACToFLAC(alacPath)
	if err != nil {
		t.Fatalf("ProbeALACToFLAC: %v", err)
	}
	if probe.Status != ALACToFLACNeedsMigration {
		t.Fatalf("probe status = %q, want needs_migration", probe.Status)
	}
	if probe.ALACDamage == nil || !probe.ALACDamage.HasEscapeDamage() || !probe.ALACDamage.Untouched() {
		t.Fatalf("probe ALACDamage = %+v, want untouched escape damage", probe.ALACDamage)
	}

	// Converting the untouched damaged track must still succeed by normalizing
	// TYPE_END on an in-memory packet copy before decoding.
	res, err := MigrateALACToFLAC(context.Background(), alacPath, ALACToFLACMigrateOptions{
		CompressionLevel: 5,
		PreserveModTime:  true,
	})
	if err != nil {
		t.Fatalf("MigrateALACToFLAC(damaged): %v", err)
	}
	if !res.Migrated || filepath.Ext(res.NewPath) != ".flac" {
		t.Fatalf("unexpected migrate result: %+v", res)
	}
	if _, err := readFLACStreamInfo(res.NewPath); err != nil {
		t.Fatalf("migrated FLAC invalid: %v", err)
	}
}

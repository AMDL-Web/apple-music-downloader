package media

import (
	"bytes"
	"context"
	"encoding/binary"
	"image"
	"image/color"
	"image/png"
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
	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
)

func TestMP4ClearLyricsAndTagCompat(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "track.m4a")
	base := metadataHeadSlotTestMP4([]byte("audio-payload"), 4096)
	if err := os.WriteFile(path, base, 0o600); err != nil {
		t.Fatal(err)
	}

	bigAlbumID := int64(math.MaxInt32) + 4242
	song := applemusic.Song{
		ID:            "1234567",
		AlbumID:       strconv.FormatInt(bigAlbumID, 10),
		ArtistID:      "7654321",
		Name:          "Track",
		ArtistName:    "Artist",
		AlbumName:     "Comp Album",
		GenreNames:    []string{"Music", "Electronic"},
		IsCompilation: true,
	}
	cfg := config.Default()
	cfg.Download.EmbedCover = false
	if err := newMP4Processor(cfg).writeMetadata(context.Background(), path, song, "[00:01.00]Line", nil); err != nil {
		t.Fatalf("writeMetadata: %v", err)
	}

	f, size := mustOpenTestFile(t, path)
	tags, err := ammp4.ReadTags(f, size)
	_ = f.Close()
	if err != nil {
		t.Fatalf("ReadTags: %v", err)
	}
	if tags.AlbumID != bigAlbumID {
		t.Fatalf("plID AlbumID = %d, want %d", tags.AlbumID, bigAlbumID)
	}
	if !tags.Compilation {
		t.Fatal("cpil Compilation = false, want true")
	}
	if tags.Genre != "Electronic" {
		t.Fatalf("Genre = %q, want Electronic (skipping generic Music)", tags.Genre)
	}
	if tags.Lyrics != "[00:01.00]Line" {
		t.Fatalf("initial lyrics = %q", tags.Lyrics)
	}

	// Clearing lyrics with "" must delete ©lyr while preserving other tags.
	if err := writeMP4LyricsWithLimit(context.Background(), path, "", nil); err != nil {
		t.Fatalf("writeMP4LyricsWithLimit clear: %v", err)
	}
	f, size = mustOpenTestFile(t, path)
	after, err := ammp4.ReadTags(f, size)
	_ = f.Close()
	if err != nil {
		t.Fatalf("ReadTags after clear: %v", err)
	}
	if after.Lyrics != "" {
		t.Fatalf("Lyrics after clear = %q, want empty", after.Lyrics)
	}
	if after.Title != "Track" || !after.Compilation || after.AlbumID != bigAlbumID {
		t.Fatalf("other tags mutated on lyrics clear: %+v", after)
	}
}

func TestFLACVorbisKeyValidationPictureMetricsAndMigrationSanitization(t *testing.T) {
	t.Parallel()

	// 1. Invalid RFC 9639 §8.6 field names must be rejected by encoder, while 0x7E ('~') is valid.
	for _, bad := range []string{"", "BAD=KEY", "BAD\x7fKEY", "BAD\nKEY", "非ASCII"} {
		if _, err := encodeVorbisCommentPayload("amdl", []flacTag{{Key: bad, Value: "v"}}); err == nil {
			t.Errorf("encodeVorbisCommentPayload accepted invalid key %q", bad)
		}
	}
	if _, err := encodeVorbisCommentPayload("amdl", []flacTag{{Key: "VALID~KEY", Value: "v"}}); err != nil {
		t.Fatalf("encodeVorbisCommentPayload rejected valid RFC 9639 §8.6 key VALID~KEY: %v", err)
	}

	// 2. Picture block reports real depth & palette colors (24-bit RGB PNG vs 32-bit RGBA PNG vs paletted) and rejects unrecognized bytes.
	rgbImg := image.NewRGBA(image.Rect(0, 0, 4, 4))
	for y := range 4 {
		for x := range 4 {
			rgbImg.SetRGBA(x, y, color.RGBA{R: 120, G: 60, B: 30, A: 255}) // opaque -> Go png.Encode writes colorType 2 (24-bit RGB)
		}
	}
	var rgbPNG bytes.Buffer
	if err := png.Encode(&rgbPNG, rgbImg); err != nil {
		t.Fatal(err)
	}
	rgbPayload, oversized, err := encodeFLACPicturePayload(rgbPNG.Bytes())
	if err != nil || oversized || len(rgbPayload) == 0 {
		t.Fatalf("encodeFLACPicturePayload(RGB PNG) = (len=%d, oversized=%v, err=%v)", len(rgbPayload), oversized, err)
	}
	rgbMimeLen := int(binary.BigEndian.Uint32(rgbPayload[4:8]))
	rgbDescOff := 8 + rgbMimeLen
	rgbDescLen := int(binary.BigEndian.Uint32(rgbPayload[rgbDescOff : rgbDescOff+4]))
	rgbMetricsOff := rgbDescOff + 4 + rgbDescLen
	if gotDepth, gotColors := binary.BigEndian.Uint32(rgbPayload[rgbMetricsOff+8:rgbMetricsOff+12]), binary.BigEndian.Uint32(rgbPayload[rgbMetricsOff+12:rgbMetricsOff+16]); gotDepth != 24 || gotColors != 0 {
		t.Fatalf("24-bit RGB PNG picture metrics = (depth=%d, colors=%d), want (24, 0)", gotDepth, gotColors)
	}
	rgbaImg := image.NewNRGBA(image.Rect(0, 0, 4, 4))
	rgbaImg.SetNRGBA(0, 0, color.NRGBA{R: 255, G: 0, B: 0, A: 0})
	var rgbaPNG bytes.Buffer
	if err := png.Encode(&rgbaPNG, rgbaImg); err != nil {
		t.Fatal(err)
	}
	picPayload, oversized, err := encodeFLACPicturePayload(rgbaPNG.Bytes())
	if err != nil || oversized || len(picPayload) == 0 {
		t.Fatalf("encodeFLACPicturePayload(RGBA PNG) = (len=%d, oversized=%v, err=%v)", len(picPayload), oversized, err)
	}
	mimeLen := int(binary.BigEndian.Uint32(picPayload[4:8]))
	descOff := 8 + mimeLen
	descLen := int(binary.BigEndian.Uint32(picPayload[descOff : descOff+4]))
	metricsOff := descOff + 4 + descLen
	depth := binary.BigEndian.Uint32(picPayload[metricsOff+8 : metricsOff+12])
	colors := binary.BigEndian.Uint32(picPayload[metricsOff+12 : metricsOff+16])
	if depth != 32 || colors != 0 {
		t.Fatalf("RGBA PNG picture metrics = (depth=%d, colors=%d), want (32, 0)", depth, colors)
	}

	pal := color.Palette{color.Black, color.White, color.RGBA{R: 255, A: 255}}
	palImg := image.NewPaletted(image.Rect(0, 0, 4, 4), pal)
	var palPNG bytes.Buffer
	if err := png.Encode(&palPNG, palImg); err != nil {
		t.Fatal(err)
	}
	palPayload, oversized, err := encodeFLACPicturePayload(palPNG.Bytes())
	if err != nil || oversized || len(palPayload) == 0 {
		t.Fatalf("encodeFLACPicturePayload(paletted PNG) failed: %v", err)
	}
	mimeLen = int(binary.BigEndian.Uint32(palPayload[4:8]))
	descOff = 8 + mimeLen
	descLen = int(binary.BigEndian.Uint32(palPayload[descOff : descOff+4]))
	metricsOff = descOff + 4 + descLen
	depth = binary.BigEndian.Uint32(palPayload[metricsOff+8 : metricsOff+12])
	colors = binary.BigEndian.Uint32(palPayload[metricsOff+12 : metricsOff+16])
	if depth != 24 || colors != 3 {
		t.Fatalf("paletted PNG picture metrics = (depth=%d, colors=%d), want (24, 3) matching libFLAC", depth, colors)
	}

	// Unrecognized WebP bytes must be omitted rather than mislabeled as image/jpeg.
	webp := []byte("RIFF\x10\x00\x00\x00WEBPVP8 ")
	if p, ov, err := encodeFLACPicturePayload(webp); err != nil || ov || p != nil {
		t.Fatalf("WebP picture = (len=%d, ov=%v, err=%v), want (0, false, nil)", len(p), ov, err)
	}

	// Non-image refetch payload must NOT pass replaceCoverAsJPEG (preventing silent cover loss on oversized migration).
	if got, ok := replaceCoverAsJPEG(context.Background(), []byte("oversized-untranscodable"), "12345", func(context.Context, string) ([]byte, error) {
		return []byte("<html>502 Bad Gateway</html>"), nil
	}); ok || got != nil {
		t.Fatalf("replaceCoverAsJPEG accepted non-JPEG refetch response: ok=%v len=%d", ok, len(got))
	}

	// 3. Transparent PNG flattened onto opaque white (not black) for JPEG conversion.
	flat := flattenImageOpaque(rgbaImg)
	r, g, b, _ := flat.At(0, 0).RGBA()
	if r>>8 != 255 || g>>8 != 255 || b>>8 != 255 {
		t.Fatalf("transparent pixel flattened to RGB(%d,%d,%d), want (255,255,255)", r>>8, g>>8, b>>8)
	}

	// 4. MP4 -> FLAC metadata migration filters invalid/Apple-internal keys and maps Picard MBIDs.
	m4aPath := filepath.Join(t.TempDir(), "mbid.m4a")
	if err := os.WriteFile(m4aPath, metadataHeadSlotTestMP4([]byte("audio-payload"), 4096), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ammp4.WriteTags(context.Background(), m4aPath, ammp4.TrackTags{
		Title:       "Migrated",
		Publisher:   "LabelCo",
		Lyrics:      "[00:01.00]Hi",
		Compilation: true,
		Custom: map[string]string{
			"iTunSMPB":             "00000000 00000840 000001C0",
			"iTunNORM":             "000003E8 000003E8",
			"MusicBrainz Track Id": "11111111-2222-3333-4444-555555555555",
			"BAD=KEY":              "should-drop",
			"PUBLISHER":            "DuplicateLabel",
			"LYRICS":               "DuplicateLyrics",
		},
	}, ammp4.TagWriteOptions{}); err != nil {
		t.Fatalf("WriteTags: %v", err)
	}
	flacTags, _, _, err := readMP4MetadataAsFLAC(m4aPath)
	if err != nil {
		t.Fatalf("readMP4MetadataAsFLAC: %v", err)
	}
	if _, err := encodeVorbisCommentPayload("amdl", flacTags); err != nil {
		t.Fatalf("migrated Vorbis comments failed RFC 9639 validation: %v", err)
	}
	counts := map[string]int{}
	vals := map[string]string{}
	for _, ft := range flacTags {
		counts[ft.Key]++
		vals[ft.Key] = ft.Value
	}
	if vals["MUSICBRAINZ_TRACKID"] != "11111111-2222-3333-4444-555555555555" {
		t.Fatalf("MUSICBRAINZ_TRACKID = %q", vals["MUSICBRAINZ_TRACKID"])
	}
	if vals["COMPILATION"] != "1" {
		t.Fatalf("COMPILATION = %q, want 1", vals["COMPILATION"])
	}
	for _, dropped := range []string{"ITUNSMPB", "ITUNNORM", "BAD=KEY"} {
		if counts[dropped] > 0 {
			t.Errorf("unexpected migrated key %q present", dropped)
		}
	}
	if counts["PUBLISHER"] != 1 || counts["LYRICS"] != 1 {
		t.Fatalf("duplicate standard tags leaked: PUBLISHER=%d LYRICS=%d", counts["PUBLISHER"], counts["LYRICS"])
	}
}

func TestReplayGainOmitsUnknownZeroPeakAndLyricsSuppressesUntimedLRCSidecar(t *testing.T) {
	t.Parallel()

	// ReplayGain from Apple ludt without peak must omit *_PEAK rather than emitting 0.000000.
	l, ok := trackLoudnessFromAppleLudt(&ammp4.Loudness{LKFS: -14.5}, 180)
	if !ok {
		t.Fatal("trackLoudnessFromAppleLudt ok = false")
	}
	rg := l.toTrackTags()
	if rg.TrackGain != "-3.50 dB" || rg.TrackPeak != "" {
		t.Fatalf("toTrackTags(zero peak) = %+v, want TrackGain=-3.50 dB TrackPeak=\"\"", rg)
	}
	if _, hasPeak := rg.mp4CustomMap()["replaygain_track_peak"]; hasPeak {
		t.Fatalf("mp4CustomMap emitted replaygain_track_peak for unknown peak: %+v", rg.mp4CustomMap())
	}

	// Plain/untimed lyrics must embed in audio tags but NOT write a .lrc sidecar.
	cfg := config.Default().Download
	cfg.EmbedLyrics = true
	cfg.LyricsFiles = []string{"lrc", "ttml"}
	plainRes, err := renderLyrics("plain line 1\nplain line 2", cfg, "")
	if err != nil {
		t.Fatalf("renderLyrics plain: %v", err)
	}
	if plainRes.embedded != "plain line 1\nplain line 2" {
		t.Fatalf("plain embedded = %q", plainRes.embedded)
	}
	if plainRes.sidecar("lrc") != "" || plainRes.sidecar("ttml") != "" {
		t.Fatalf("plain lyrics emitted sidecars: lrc=%q ttml=%q", plainRes.lrc, plainRes.ttml)
	}

	// When EmbedLyrics is false and only .lrc sidecar is requested, valid plain-text lyrics
	// skip the untimed .lrc write while remaining valid (LyricsFetched, not LyricsFailed).
	lrcOnlyCfg := config.Default()
	lrcOnlyCfg.Download.EmbedLyrics = false
	lrcOnlyCfg.Download.LyricsFiles = []string{"lrc"}
	lrcOnlyD := newTestDownloader(&Downloader{
		cfg: lrcOnlyCfg,
		wrapper: fakeDownloaderWrapper{lyricsFor: func(wrapper.LyricsRequestOptions) (string, error) {
			return "plain line 1\nplain line 2", nil
		}},
	})
	lrcOnlyRes := fetchLyricsAsync(context.Background(), realMedia{d: lrcOnlyD}, lrcOnlyCfg, applemusic.Song{ID: "42", HasLyrics: true}, 1)
	if lrcOnlyRes.status != domain.LyricsFetched || lrcOnlyRes.lyrics.sidecar("lrc") != "" {
		t.Fatalf("LRC-only plain lyrics status=%q sidecar=%q, want fetched and empty sidecar", lrcOnlyRes.status, lrcOnlyRes.lyrics.sidecar("lrc"))
	}

	// Catalog language selects matching translation track (including underscore locale tags).
	multiLangTTML := `<tt xmlns:itunes="http://music.apple.com/lyric-ttml-internal" itunes:timing="Line"><head><metadata><iTunesMetadata><translations>` +
		`<translation xml:lang="fr-FR"><text for="L1">Bonjour</text></translation>` +
		`<translation xml:lang="zh-Hans"><text for="L1">你好</text></translation>` +
		`</translations></iTunesMetadata></metadata></head><body><div><p begin="1.000" itunes:key="L1">Hello</p></div></body></tt>`
	cfg.LyricsExtras = []string{"translation"}
	zhRes, err := renderLyrics(multiLangTTML, cfg, "zh-Hans_CN")
	if err != nil {
		t.Fatalf("renderLyrics multiLang: %v", err)
	}
	if !strings.Contains(zhRes.embedded, "你好") || strings.Contains(zhRes.embedded, "Bonjour") {
		t.Fatalf("catalog language selection failed: %q", zhRes.embedded)
	}
}

func TestThirdPartyFLACMetaflacRoundtrip(t *testing.T) {
	t.Parallel()

	ffmpegBin, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed")
	}
	flacBin, err := exec.LookPath("flac")
	if err != nil {
		t.Skip("flac not installed")
	}
	metaflacBin, err := exec.LookPath("metaflac")
	if err != nil {
		t.Skip("metaflac not installed")
	}

	dir := t.TempDir()
	wavPath := filepath.Join(dir, "src.wav")
	alacPath := filepath.Join(dir, "source.m4a")
	pcm := synthFLACTestPCM(6000, 2, 16)
	if err := writeFLACTestWAV(wavPath, 44100, 2, 16, pcm); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(ffmpegBin, "-v", "error", "-y", "-i", wavPath, "-c:a", "alac", alacPath).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg alac: %v (%s)", err, out)
	}
	cover := makeTestJPEG(t, 32, 32)
	if err := ammp4.WriteTags(context.Background(), alacPath, ammp4.TrackTags{
		Title:       "FLAC Interop",
		Artist:      "Artist",
		Album:       "Album",
		Lyrics:      "[00:00.00]Initial",
		Compilation: true,
		Pictures:    []ammp4.TrackPicture{{Format: ammp4.ImageJPEG, Data: cover}},
	}, ammp4.TagWriteOptions{}); err != nil {
		t.Fatalf("WriteTags: %v", err)
	}

	res, err := MigrateALACToFLAC(context.Background(), alacPath, ALACToFLACMigrateOptions{
		CompressionLevel: 5,
		CoverMode:        FLACCoverModeAllJPEG,
	})
	if err != nil || !res.Migrated {
		t.Fatalf("MigrateALACToFLAC = (%+v, %v)", res, err)
	}
	flacPath := filepath.Join(dir, "source.flac")

	audioOffset := func(p string) int64 {
		f, size := mustOpenTestFile(t, p)
		defer func() { _ = f.Close() }()
		_, off, err := readFLACMetadataBlocks(f, size)
		if err != nil {
			t.Fatalf("readFLACMetadataBlocks: %v", err)
		}
		return off
	}

	// 1. Official flac -t must pass cleanly.
	if out, err := exec.Command(flacBin, "-t", "--silent", flacPath).CombinedOutput(); err != nil {
		t.Fatalf("flac -t initial failed: %v (%s)", err, out)
	}
	off0 := audioOffset(flacPath)

	// 2. Third-party metaflac writes COMMENT -> must edit in-place with 0 audio-frame shift!
	if out, err := exec.Command(metaflacBin, "--set-tag=COMMENT=from-metaflac", flacPath).CombinedOutput(); err != nil {
		t.Fatalf("metaflac edit 1 failed: %v (%s)", err, out)
	}
	if off1 := audioOffset(flacPath); off1 != off0 {
		t.Fatalf("metaflac shifted audio frames: %d -> %d", off0, off1)
	}

	// 3. AMDL updates lyrics in-place -> 0 audio-frame shift and preserves metaflac's COMMENT!
	if err := rewriteFLACLyrics(context.Background(), flacPath, "[00:00.00]Updated by AMDL", nil); err != nil {
		t.Fatalf("rewriteFLACLyrics: %v", err)
	}
	if off2 := audioOffset(flacPath); off2 != off0 {
		t.Fatalf("rewriteFLACLyrics shifted audio frames: %d -> %d", off0, off2)
	}

	// 4. Third-party metaflac edits again -> still 0 audio-frame shift and preserves all tags!
	if out, err := exec.Command(metaflacBin, "--set-tag=GENRE=Jazz", flacPath).CombinedOutput(); err != nil {
		t.Fatalf("metaflac edit 2 failed: %v (%s)", err, out)
	}
	if off3 := audioOffset(flacPath); off3 != off0 {
		t.Fatalf("metaflac second edit shifted audio frames: %d -> %d", off0, off3)
	}
	tagsOut, err := exec.Command(metaflacBin, "--export-tags-to=-", flacPath).Output()
	if err != nil {
		t.Fatalf("metaflac export tags: %v", err)
	}
	tagsStr := string(tagsOut)
	for _, want := range []string{"TITLE=FLAC Interop", "COMPILATION=1", "COMMENT=from-metaflac", "GENRE=Jazz", "LYRICS=[00:00.00]Updated by AMDL"} {
		if !strings.Contains(tagsStr, want) {
			t.Errorf("roundtrip tags missing %q:\n%s", want, tagsStr)
		}
	}
	if out, err := exec.Command(flacBin, "-t", "--silent", flacPath).CombinedOutput(); err != nil {
		t.Fatalf("flac -t after roundtrip failed: %v (%s)", err, out)
	}
}

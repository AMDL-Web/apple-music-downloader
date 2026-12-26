package media

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"amdl/internal/applemusic"
	"amdl/internal/config"
	"amdl/internal/outputrule"

	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
)

// interopMatrixSong builds a rich metadata payload exercising CJK, emoji,
// multi-line fields, multi-value artists, classical composer/work metadata,
// 64-bit AlbumID, compilation flag, and advisory rating.
func interopMatrixSong() applemusic.Song {
	return applemusic.Song{
		ID:            "1452182931",
		AlbumID:       "4294967399", // > MaxInt32, forces 64-bit plID
		ArtistID:      "9876543",
		Name:          "交響曲第9番「合唱」Op. 125 — IV. Finale 🎼✨",
		ArtistName:    "Berliner Philharmoniker & Herbert von Karajan",
		Artists:       []string{"Berliner Philharmoniker", "Herbert von Karajan", "東京混声合唱団 🎶"},
		AlbumName:     "Beethoven: Symphonien Nr. 9 — Live 東京公演 🏛️",
		AlbumArtist:   "Herbert von Karajan & Berliner Philharmoniker",
		AlbumArtists:  []string{"Herbert von Karajan", "Berliner Philharmoniker"},
		ComposerName:  "Ludwig van Beethoven (ルートヴィヒ・ヴァン・ベートーヴェン)",
		GenreNames:    []string{"Music", "Classical"},
		ReleaseDate:   "1963-02-01",
		AlbumRelease:  "1963-02-01",
		TrackNumber:   4,
		TrackCount:    4,
		DiscNumber:    2,
		DiscCount:     2,
		ISRC:          "DEF056201094",
		UPC:           "00028947775768",
		RecordLabel:   "Deutsche Grammophon 🟡",
		Copyright:     "℗ 1963 Deutsche Grammophon GmbH\nLine 2: ベルリン・フィルハーモニー管弦楽団 🎻",
		ContentRating: "clean",
		IsCompilation: true,
	}
}

func interopMatrixClassicalRules(t *testing.T) *outputrule.Pipeline {
	t.Helper()
	pipeline, err := outputrule.Compile([]outputrule.Rule{
		{
			ID:      "classical-work-movement",
			Enabled: true,
			Actions: []outputrule.Action{
				{
					Processor: outputrule.ProcessorSet,
					Params: map[string]string{
						"field":    "tag",
						"tag_key":  "WORK",
						"template": "Symphony No. 9 in D Minor, Op. 125 \"Choral\" 交響曲第九番",
						"mode":     "set",
					},
				},
				{
					Processor: outputrule.ProcessorSet,
					Params: map[string]string{
						"field":    "tag",
						"tag_key":  "MOVEMENTNAME",
						"template": "IV. Presto – Allegro assai (歓喜の歌 🎵)",
						"mode":     "set",
					},
				},
				{
					Processor: outputrule.ProcessorSet,
					Params: map[string]string{
						"field":    "tag",
						"tag_key":  "MOVEMENT",
						"template": "4",
						"mode":     "set",
					},
				},
				{
					Processor: outputrule.ProcessorSet,
					Params: map[string]string{
						"field":    "tag",
						"tag_key":  "MOVEMENTTOTAL",
						"template": "4",
						"mode":     "set",
					},
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("compile classical output rules: %v", err)
	}
	return pipeline
}

func interopMatrixMakeRGBAAlphaPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			alpha := uint8(255)
			if x < w/4 && y < h/4 {
				alpha = 0 // transparent corner verifies alpha flattening during JPEG transcode
			}
			img.SetNRGBA(x, y, color.NRGBA{
				R: uint8((x * 255) / max(1, w)),
				G: uint8((y * 255) / max(1, h)),
				B: 192,
				A: alpha,
			})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode RGBA PNG: %v", err)
	}
	return buf.Bytes()
}

// interopMatrixInjectIlstAtoms appends raw iTunes ilst child atoms (such as
// native Apple classical atoms ©wrk, ©mvn, ©mvi, ©mvc, shwm) into an existing
// faststart M4A by consuming bytes from the trailing meta.free reserve so the
// mdat offset stays strictly unchanged.
func interopMatrixInjectIlstAtoms(t *testing.T, path string, extraAtoms []byte) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read m4a: %v", err)
	}
	findBox := func(buf []byte, start, end int, want string) (int, int) {
		for off := start; off+8 <= end; {
			sz := int(binary.BigEndian.Uint32(buf[off : off+4]))
			if sz < 8 || off+sz > end {
				t.Fatalf("corrupt box at %d (size=%d, end=%d)", off, sz, end)
			}
			if string(buf[off+4:off+8]) == want {
				return off, off + sz
			}
			off += sz
		}
		t.Fatalf("box %q not found in [%d,%d)", want, start, end)
		return 0, 0
	}

	moovS, moovE := findBox(raw, 0, len(raw), "moov")
	udtaS, udtaE := findBox(raw, moovS+8, moovE, "udta")
	metaS, metaE := findBox(raw, udtaS+8, udtaE, "meta")
	ilstS, ilstE := findBox(raw, metaS+12, metaE, "ilst")
	freeS, freeE := findBox(raw, ilstE, metaE, "free")
	if freeS != ilstE {
		t.Fatalf("expected free immediately after ilst: ilstE=%d freeS=%d", ilstE, freeS)
	}
	freeSize := freeE - freeS
	newFreeSize := freeSize - len(extraAtoms)
	if newFreeSize < 8 {
		t.Fatalf("insufficient meta.free reserve (%d) for %d extra bytes", freeSize, len(extraAtoms))
	}

	var out bytes.Buffer
	out.Grow(len(raw))
	out.Write(raw[:ilstE])
	out.Write(extraAtoms)
	var freeHdr [8]byte
	binary.BigEndian.PutUint32(freeHdr[0:4], uint32(newFreeSize))
	copy(freeHdr[4:8], "free")
	out.Write(freeHdr[:])
	out.Write(make([]byte, newFreeSize-8))
	out.Write(raw[freeE:])

	patched := out.Bytes()
	if len(patched) != len(raw) {
		t.Fatalf("patched length %d != original %d", len(patched), len(raw))
	}
	// Only ilst grew (by len(extraAtoms)) while free shrank by the exact same amount,
	// so meta, udta, moov sizes and mdat offset remain identical.
	binary.BigEndian.PutUint32(patched[ilstS:ilstS+4], uint32((ilstE-ilstS)+len(extraAtoms)))
	if err := os.WriteFile(path, patched, 0o600); err != nil {
		t.Fatalf("write patched m4a: %v", err)
	}
}

func interopMatrixITunesAtom(fourCC string, dataType uint32, payload []byte) []byte {
	dataBox := make([]byte, 16+len(payload))
	binary.BigEndian.PutUint32(dataBox[0:4], uint32(len(dataBox)))
	copy(dataBox[4:8], "data")
	binary.BigEndian.PutUint32(dataBox[8:12], dataType)
	// locale bytes [12:16] = 0
	copy(dataBox[16:], payload)

	atom := make([]byte, 8+len(dataBox))
	binary.BigEndian.PutUint32(atom[0:4], uint32(len(atom)))
	copy(atom[4:8], fourCC)
	copy(atom[8:], dataBox)
	return atom
}

func interopMatrixExtractIlstRawAtom(t *testing.T, path, fourCC string) ([]byte, bool) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read m4a: %v", err)
	}
	findBox := func(buf []byte, start, end int, want string) (int, int, bool) {
		for off := start; off+8 <= end; {
			sz := int(binary.BigEndian.Uint32(buf[off : off+4]))
			if sz < 8 || off+sz > end {
				return 0, 0, false
			}
			if string(buf[off+4:off+8]) == want {
				return off, off + sz, true
			}
			off += sz
		}
		return 0, 0, false
	}
	moovS, moovE, ok := findBox(raw, 0, len(raw), "moov")
	if !ok {
		return nil, false
	}
	udtaS, udtaE, ok := findBox(raw, moovS+8, moovE, "udta")
	if !ok {
		return nil, false
	}
	metaS, metaE, ok := findBox(raw, udtaS+8, udtaE, "meta")
	if !ok {
		return nil, false
	}
	ilstS, ilstE, ok := findBox(raw, metaS+12, metaE, "ilst")
	if !ok {
		return nil, false
	}
	atomS, atomE, ok := findBox(raw, ilstS+8, ilstE, fourCC)
	if !ok {
		return nil, false
	}
	return append([]byte(nil), raw[atomS:atomE]...), true
}

// TestInteropMatrixPureGoMP4ClassicalReplayGainAndLyrics runs in standard
// `go test` without external CLI tools and verifies that AMDL's MP4 writer,
// in-place lyrics updater/clearer, and ReplayGain patcher preserve CJK/emoji/
// multi-line fields, multi-value artists, custom classical Work+Movement tags,
// native Apple classical atoms (©wrk/©mvn/©mvi/©mvc/shwm), ReplayGain atoms,
// and embedded artwork with zero mdat shift or payload mutation.
func TestInteropMatrixPureGoMP4ClassicalReplayGainAndLyrics(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "classical_faststart.m4a")
	audioPayload := bytes.Repeat([]byte{0xde, 0xad, 0xbe, 0xef, 0xca, 0xfe, 0xba, 0xbe}, 256)
	if err := os.WriteFile(path, metadataHeadSlotTestMP4(audioPayload, 24<<10), 0o600); err != nil {
		t.Fatal(err)
	}

	song := interopMatrixSong()
	rules := interopMatrixClassicalRules(t)
	cfg := config.Default()
	cfg.Download.EmbedCover = true
	cover := makeTestJPEG(t, 48, 48)
	initialRG := replayGainTags{
		TrackGain: "-6.42 dB",
		TrackPeak: "0.912345",
	}
	initialLyrics := "[00:01.20]Freude, schöner Götterfunken ✨\n[00:05.50]歓喜よ、美しき神々の火花よ 🎶"

	if err := newMP4ProcessorWithRules(cfg, rules).writeMetadataWithOptions(
		t.Context(), path, song, initialLyrics, cover, initialRG, tagRuleRuntime{codec: "alac"}, 0,
	); err != nil {
		t.Fatalf("writeMetadataWithOptions: %v", err)
	}

	// Inject native Apple Music classical atoms (©wrk, ©mvn, ©mvi, ©mvc, shwm)
	// as a third-party tagger (Mutagen/Apple Music) would store them.
	nativeWork := interopMatrixITunesAtom("\xa9wrk", 1, []byte("Symphony No. 9 in D Minor, Op. 125 交響曲第9番"))
	nativeMvmt := interopMatrixITunesAtom("\xa9mvn", 1, []byte("IV. Presto – Allegro assai 🎼"))
	nativeMvi := interopMatrixITunesAtom("\xa9mvi", 21, []byte{0x00, 0x04})
	nativeMvc := interopMatrixITunesAtom("\xa9mvc", 21, []byte{0x00, 0x04})
	nativeShwm := interopMatrixITunesAtom("shwm", 21, []byte{0x01})
	var classicalRaw bytes.Buffer
	for _, atom := range [][]byte{nativeWork, nativeMvmt, nativeMvi, nativeMvc, nativeShwm} {
		classicalRaw.Write(atom)
	}
	interopMatrixInjectIlstAtoms(t, path, classicalRaw.Bytes())

	mdatOff0, mdatHash0 := interopAudio(t, path)

	assertAudioUnmoved := func(stage string) {
		t.Helper()
		off, hash := interopAudio(t, path)
		if off != mdatOff0 || hash != mdatHash0 {
			t.Fatalf("%s: mdat moved/mutated (offset %d -> %d, hash equal=%t)", stage, mdatOff0, off, hash == mdatHash0)
		}
	}
	assertNativeClassicalPreserved := func(stage string) {
		t.Helper()
		for _, tc := range []struct {
			fourCC string
			want   []byte
		}{
			{"\xa9wrk", nativeWork},
			{"\xa9mvn", nativeMvmt},
			{"\xa9mvi", nativeMvi},
			{"\xa9mvc", nativeMvc},
			{"shwm", nativeShwm},
		} {
			got, ok := interopMatrixExtractIlstRawAtom(t, path, tc.fourCC)
			if !ok || !bytes.Equal(got, tc.want) {
				t.Fatalf("%s: native classical atom %q lost or mutated (present=%t)", stage, tc.fourCC, ok)
			}
		}
	}

	// 1. In-place album ReplayGain patch (preserves track gain + native classical atoms).
	albumRG := replayGainTags{
		TrackGain: "-6.42 dB",
		TrackPeak: "0.912345",
		AlbumGain: "-7.15 dB",
		AlbumPeak: "0.987654",
	}
	if err := writeMP4ReplayGainWithLimit(t.Context(), path, albumRG, nil); err != nil {
		t.Fatalf("writeMP4ReplayGainWithLimit: %v", err)
	}
	assertAudioUnmoved("after ReplayGain patch")
	assertNativeClassicalPreserved("after ReplayGain patch")

	// 2. In-place synced lyrics rewrite with multi-line word-timed CJK/emoji.
	updatedLyrics := "[00:01.20]<00:01.20>Freude <00:01.85>schöner 🎼\n[00:04.00]<00:04.00>歓喜 <00:04.60>の歌 ✨\nLine 3 plain"
	if err := writeMP4LyricsWithLimit(t.Context(), path, updatedLyrics, nil); err != nil {
		t.Fatalf("writeMP4LyricsWithLimit update: %v", err)
	}
	assertAudioUnmoved("after lyrics update")
	assertNativeClassicalPreserved("after lyrics update")

	// 3. Clear lyrics -> ©lyr removed, all other metadata + native classical atoms preserved.
	if err := writeMP4LyricsWithLimit(t.Context(), path, "", nil); err != nil {
		t.Fatalf("writeMP4LyricsWithLimit clear: %v", err)
	}
	assertAudioUnmoved("after lyrics clear")
	assertNativeClassicalPreserved("after lyrics clear")
	if gotLyr, ok := readMP4Lyrics(path); !ok || gotLyr != "" {
		t.Fatalf("readMP4Lyrics after clear = (%q, %t), want (\"\", true)", gotLyr, ok)
	}

	// 4. Restore lyrics and inspect every field via ammp4.ReadTags.
	if err := writeMP4LyricsWithLimit(t.Context(), path, updatedLyrics, nil); err != nil {
		t.Fatalf("writeMP4LyricsWithLimit restore: %v", err)
	}
	assertAudioUnmoved("after lyrics restore")
	assertNativeClassicalPreserved("after lyrics restore")

	f, size := mustOpenTestFile(t, path)
	tags, err := ammp4.ReadTags(f, size)
	_ = f.Close()
	if err != nil {
		t.Fatalf("ReadTags: %v", err)
	}
	if tags.Title != song.Name || tags.Album != song.AlbumName || tags.Composer != song.ComposerName {
		t.Fatalf("standard CJK/emoji tags corrupted: %+v", tags)
	}
	if tags.Copyright != song.Copyright {
		t.Fatalf("multi-line copyright = %q, want %q", tags.Copyright, song.Copyright)
	}
	if tags.Lyrics != updatedLyrics {
		t.Fatalf("lyrics = %q, want %q", tags.Lyrics, updatedLyrics)
	}
	if !slices.Equal(tags.MultiCustom["ARTISTS"], song.Artists) {
		t.Fatalf("ARTISTS = %v, want %v", tags.MultiCustom["ARTISTS"], song.Artists)
	}
	if !slices.Equal(tags.MultiCustom["ALBUMARTISTS"], song.AlbumArtists) {
		t.Fatalf("ALBUMARTISTS = %v, want %v", tags.MultiCustom["ALBUMARTISTS"], song.AlbumArtists)
	}
	for k, want := range map[string]string{
		"WORK":                  "Symphony No. 9 in D Minor, Op. 125 \"Choral\" 交響曲第九番",
		"MOVEMENTNAME":          "IV. Presto – Allegro assai (歓喜の歌 🎵)",
		"MOVEMENT":              "4",
		"MOVEMENTTOTAL":         "4",
		"replaygain_track_gain": "-6.42 dB",
		"replaygain_track_peak": "0.912345",
		"replaygain_album_gain": "-7.15 dB",
		"replaygain_album_peak": "0.987654",
	} {
		if got := tags.Custom[k]; got != want {
			t.Errorf("Custom[%q] = %q, want %q", k, got, want)
		}
	}
	if len(tags.Pictures) != 1 || !bytes.Equal(tags.Pictures[0].Data, cover) {
		t.Fatalf("embedded cover mutated (count=%d)", len(tags.Pictures))
	}
}

// TestInteropMatrixPureGoFLACMetadataReplayGainAndLyrics runs in standard
// `go test` without external CLI tools and verifies pure-Go FLAC generation,
// Vorbis Comment encoding, RGBA PNG cover metrics, in-place ReplayGain patching,
// and in-place lyrics updates/clears with zero audio-frame shift.
func TestInteropMatrixPureGoFLACMetadataReplayGainAndLyrics(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	flacPath := filepath.Join(dir, "classical_purego.flac")
	song := interopMatrixSong()
	rules := interopMatrixClassicalRules(t)
	cfg := config.Default()
	cfg.Download.EmbedCover = true
	pngCover := interopMatrixMakeRGBAAlphaPNG(t, 40, 40)

	initialLyrics := "[00:00.50]交響曲第九番 🎼\n[00:03.25]Multi-line\nLine 3 ✨"
	tags := buildFLACTagsWithRules(cfg.Download, rules, song, initialLyrics, tagRuleRuntime{codec: "flac"})
	tags = append(tags, replayGainTags{TrackGain: "-5.10 dB", TrackPeak: "0.875000"}.flacTags()...)

	params := ammp4.ALACParams{
		MaxSamplesPerFrame: flacEncoderBlockSize,
		SampleSize:         16,
		Channels:           2,
		SampleRate:         44100,
	}
	w, err := newFLACStreamWriter(flacStreamConfig{
		dstPath:          flacPath,
		alacParams:       params,
		sampleRate:       44100,
		compressionLevel: 5,
		estSeconds:       1,
		tags:             tags,
		cover:            pngCover,
		syncOnClose:      true,
	})
	if err != nil {
		t.Fatalf("newFLACStreamWriter: %v", err)
	}
	pkts := [][]byte{
		buildTestALACEscapePacket(flacEncoderBlockSize, 16, 11, false),
		buildTestALACEscapePacket(flacEncoderBlockSize, 16, 97, false),
		buildTestALACEscapePacket(1024, 16, 211, false), // short final packet
	}
	if err := w.WriteALACPackets(t.Context(), pkts, 0, 1); err != nil {
		w.Abort()
		t.Fatalf("WriteALACPackets: %v", err)
	}
	res, err := w.Finalize()
	if err != nil {
		t.Fatalf("Finalize: %v", err)
	}
	if res.TotalSamples != uint64(flacEncoderBlockSize*2+1024) {
		t.Fatalf("TotalSamples = %d, want %d", res.TotalSamples, flacEncoderBlockSize*2+1024)
	}

	audioOff0, audioHash0 := interopAudio(t, flacPath)
	assertFLACUnmoved := func(stage string) {
		t.Helper()
		off, hash := interopAudio(t, flacPath)
		if off != audioOff0 || hash != audioHash0 {
			t.Fatalf("%s: FLAC audio frames shifted/mutated (offset %d -> %d, hash equal=%t)", stage, audioOff0, off, hash == audioHash0)
		}
	}

	// Patch album ReplayGain in-place.
	albumRG := replayGainTags{
		TrackGain: "-5.10 dB",
		TrackPeak: "0.875000",
		AlbumGain: "-6.05 dB",
		AlbumPeak: "0.950123",
	}
	if err := patchFLACReplayGain(t.Context(), flacPath, albumRG, nil); err != nil {
		t.Fatalf("patchFLACReplayGain: %v", err)
	}
	assertFLACUnmoved("after patchFLACReplayGain")

	// Update synced lyrics, clear lyrics, then restore synced lyrics in-place.
	updatedLyrics := "[00:01.00]歓喜の歌 🎵\n[00:02.50]Alle Menschen werden Brüder ✨"
	if err := rewriteFLACLyrics(t.Context(), flacPath, updatedLyrics, nil); err != nil {
		t.Fatalf("rewriteFLACLyrics update: %v", err)
	}
	assertFLACUnmoved("after rewriteFLACLyrics update")
	if got, ok := readFLACLyrics(flacPath); !ok || got != updatedLyrics {
		t.Fatalf("readFLACLyrics = (%q, %t), want (%q, true)", got, ok, updatedLyrics)
	}

	if err := rewriteFLACLyrics(t.Context(), flacPath, "", nil); err != nil {
		t.Fatalf("rewriteFLACLyrics clear: %v", err)
	}
	assertFLACUnmoved("after rewriteFLACLyrics clear")
	if got, ok := readFLACLyrics(flacPath); !ok || got != "" {
		t.Fatalf("readFLACLyrics after clear = (%q, %t), want (\"\", true)", got, ok)
	}

	if err := rewriteFLACLyrics(t.Context(), flacPath, updatedLyrics, nil); err != nil {
		t.Fatalf("rewriteFLACLyrics restore: %v", err)
	}
	assertFLACUnmoved("after rewriteFLACLyrics restore")

	// Inspect parsed FLAC metadata blocks for strict RFC 9639 hygiene.
	f, size := mustOpenTestFile(t, flacPath)
	defer f.Close()
	blocks, _, err := readFLACMetadataBlocks(f, size)
	if err != nil {
		t.Fatalf("readFLACMetadataBlocks: %v", err)
	}
	if len(blocks) == 0 || blocks[0].typ != flacBlockStreamInfo {
		t.Fatalf("first FLAC block is not STREAMINFO: %+v", blocks)
	}
	var vcCount, picCount int
	tagMap := map[string][]string{}
	for _, b := range blocks {
		switch b.typ {
		case flacBlockVorbisComment:
			vcCount++
			buf := make([]byte, b.payloadLen)
			if _, err := io.ReadFull(io.NewSectionReader(f, b.payloadOff, b.payloadLen), buf); err != nil {
				t.Fatal(err)
			}
			_, parsed, err := parseVorbisCommentPayload(buf)
			if err != nil {
				t.Fatalf("parseVorbisCommentPayload: %v", err)
			}
			for _, kv := range parsed {
				tagMap[strings.ToUpper(kv.Key)] = append(tagMap[strings.ToUpper(kv.Key)], kv.Value)
			}
		case flacBlockPicture:
			picCount++
			buf := make([]byte, b.payloadLen)
			if _, err := io.ReadFull(io.NewSectionReader(f, b.payloadOff, b.payloadLen), buf); err != nil {
				t.Fatal(err)
			}
			if !bytes.HasSuffix(buf, pngCover) {
				t.Fatal("FLAC METADATA_BLOCK_PICTURE bytes mutated")
			}
		}
	}
	if vcCount != 1 || picCount != 1 {
		t.Fatalf("unexpected block counts: vorbis=%d picture=%d", vcCount, picCount)
	}
	if !slices.Equal(tagMap["ARTISTS"], song.Artists) {
		t.Fatalf("FLAC ARTISTS = %v, want %v", tagMap["ARTISTS"], song.Artists)
	}
	for k, want := range map[string]string{
		"TITLE":                 song.Name,
		"COMPOSER":              song.ComposerName,
		"COPYRIGHT":             song.Copyright,
		"WORK":                  "Symphony No. 9 in D Minor, Op. 125 \"Choral\" 交響曲第九番",
		"MOVEMENTNAME":          "IV. Presto – Allegro assai (歓喜の歌 🎵)",
		"MOVEMENT":              "4",
		"MOVEMENTTOTAL":         "4",
		"REPLAYGAIN_TRACK_GAIN": "-5.10 dB",
		"REPLAYGAIN_TRACK_PEAK": "0.875000",
		"REPLAYGAIN_ALBUM_GAIN": "-6.05 dB",
		"REPLAYGAIN_ALBUM_PEAK": "0.950123",
		"LYRICS":                updatedLyrics,
	} {
		if got := tagMap[k]; len(got) != 1 || got[0] != want {
			t.Errorf("FLAC tag %s = %v, want [%q]", k, got, want)
		}
	}
}

type interopFFProbeStream struct {
	CodecName  string `json:"codec_name"`
	SampleRate string `json:"sample_rate"`
	Channels   int    `json:"channels"`
	NbFrames   string `json:"nb_frames"`
}

func interopMatrixFFProbe(t *testing.T, path string) interopFFProbeStream {
	t.Helper()
	raw := interopCommand(t, "ffprobe", "-v", "error", "-select_streams", "a:0",
		"-show_entries", "stream=codec_name,sample_rate,channels,nb_frames",
		"-of", "json", path)
	var parsed struct {
		Streams []interopFFProbeStream `json:"streams"`
	}
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		t.Fatalf("parse ffprobe JSON for %s: %v\n%s", path, err, raw)
	}
	if len(parsed.Streams) != 1 {
		t.Fatalf("ffprobe %s returned %d audio streams, want 1", path, len(parsed.Streams))
	}
	return parsed.Streams[0]
}

func interopMatrixRequireTools(t *testing.T) (pyBin string, pyPrefix []string) {
	t.Helper()
	if os.Getenv("AMDL_MEDIA_INTEROP") != "1" {
		t.Skip("use make media-interop with the external tools installed")
	}
	for _, tool := range []string{"ffmpeg", "ffprobe", "flac", "metaflac"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Fatalf("required interop tool %q missing: %v", tool, err)
		}
	}
	pyBin, pyPrefix, err := resolveInteropPython(t.Context(), exec.LookPath, probeInteropPython)
	if err != nil {
		t.Fatal(err)
	}
	return pyBin, pyPrefix
}

func interopMatrixRunPython(t *testing.T, pyBin string, pyPrefix []string, script string, args ...string) string {
	t.Helper()
	cmdArgs := make([]string, 0, len(pyPrefix)+2+len(args))
	cmdArgs = append(cmdArgs, pyPrefix...)
	cmdArgs = append(cmdArgs, "-c", script)
	cmdArgs = append(cmdArgs, args...)
	return interopCommand(t, pyBin, cmdArgs...)
}

// pythonM4AInteropScript executes real Mutagen and TagLib verification + edits
// against an AMDL-tagged M4A (ALAC or AAC), asserting CJK/emoji/multi-line,
// native Apple classical atoms (©wrk/©mvn/©mvi/©mvc/shwm), custom classical
// freeform atoms, ReplayGain tags, synced lyrics, and cover art SHA-256.
const pythonM4AInteropScript = `
import hashlib
import json
import sys

import taglib
from mutagen.mp4 import Atoms, MP4, MP4FreeForm

stage = sys.argv[1]
path = sys.argv[2]
expected = json.loads(sys.argv[3])

def req(cond, msg):
    if not cond:
        raise AssertionError(msg)

prefix = "----:com.apple.iTunes:"
audio = MP4(path)

# Verify AMDL faststart + meta.free immediately after ilst on every stage.
with open(path, "rb") as f:
    atoms = Atoms(f)
    req([a.name for a in atoms.atoms] == [b"ftyp", b"moov", b"mdat"],
        f"{stage}: top-level layout broken: {[a.name for a in atoms.atoms]}")
    meta = atoms[b"moov", b"udta", b"meta"]
    names = [c.name for c in meta.children]
    req(b"ilst" in names and b"free" in names and names.index(b"free") == names.index(b"ilst") + 1,
        f"{stage}: expected free immediately after ilst, got {names}")

# Check cover art SHA-256.
covr = audio.get("covr", [])
req(len(covr) == 1, f"{stage}: expected 1 cover, got {len(covr)}")
req(hashlib.sha256(bytes(covr[0])).hexdigest() == expected["cover_sha256"],
    f"{stage}: cover SHA-256 mismatch")

# Check standard CJK/emoji/multi-line fields & Apple IDs.
req(audio.get("\xa9nam") == [expected["title"]], f"{stage}: title={audio.get('\xa9nam')!r}")
req(audio.get("\xa9alb") == [expected["album"]], f"{stage}: album={audio.get('\xa9alb')!r}")
req(audio.get("\xa9wrt") == [expected["composer"]], f"{stage}: composer={audio.get('\xa9wrt')!r}")
req(audio.get("cprt") == [expected["copyright"]], f"{stage}: copyright={audio.get('cprt')!r}")
req(audio.get("\xa9pub") == [expected["publisher"]], f"{stage}: publisher={audio.get('\xa9pub')!r}")
req(audio.get("trkn") == [(4, 4)], f"{stage}: trkn={audio.get('trkn')!r}")
req(audio.get("disk") == [(2, 2)], f"{stage}: disk={audio.get('disk')!r}")
req(audio.get("cpil") is True, f"{stage}: cpil={audio.get('cpil')!r}")
req(audio.get("rtng") == [2], f"{stage}: rtng={audio.get('rtng')!r}")
req(audio.get("plID") == [4294967399], f"{stage}: plID={audio.get('plID')!r}")
req(audio.get("cnID") == [1452182931], f"{stage}: cnID={audio.get('cnID')!r}")

# Check multi-value ARTISTS and custom classical WORK/MOVEMENT freeform atoms.
artists = [bytes(v).decode("utf-8") for v in audio.get(prefix + "ARTISTS", [])]
req(artists == expected["artists"], f"{stage}: ARTISTS={artists!r}")
for k, v in expected["custom"].items():
    got = [bytes(x).decode("utf-8") for x in audio.get(prefix + k, [])]
    req(got == [v], f"{stage}: freeform {k}={got!r}, want {[v]!r}")

# Check ReplayGain atoms.
for k, v in expected["replaygain"].items():
    got = [bytes(x).decode("utf-8") for x in audio.get(prefix + k, [])]
    req(got == [v], f"{stage}: replaygain {k}={got!r}, want {[v]!r}")

# Check lyrics state.
want_lyrics = expected["lyrics"]
if want_lyrics == "":
    req("\xa9lyr" not in audio, f"{stage}: expected cleared lyrics, got {audio.get('\xa9lyr')!r}")
else:
    req(audio.get("\xa9lyr") == [want_lyrics], f"{stage}: lyrics={audio.get('\xa9lyr')!r}")

if stage == "mutagen_enrich":
    # Mutagen injects native Apple classical atoms + multi-line CJK/emoji comment.
    audio["\xa9wrk"] = [expected["native_work"]]
    audio["\xa9mvn"] = [expected["native_movement"]]
    audio["\xa9mvi"] = [4]
    audio["\xa9mvc"] = [4]
    audio["shwm"] = [1]
    audio["\xa9cmt"] = [expected["mutagen_comment"]]
    audio.save()
elif stage == "taglib_retag":
    # Verify native classical atoms survived AMDL's ReplayGain + lyrics updates,
    # then re-tag via TagLib.
    req(audio.get("\xa9wrk") == [expected["native_work"]], f"{stage}: lost ©wrk")
    req(audio.get("\xa9mvn") == [expected["native_movement"]], f"{stage}: lost ©mvn")
    req(audio.get("\xa9mvi") == [4], f"{stage}: lost ©mvi: {audio.get('\xa9mvi')!r}")
    req(audio.get("\xa9mvc") == [4], f"{stage}: lost ©mvc: {audio.get('\xa9mvc')!r}")
    req(audio.get("shwm") == [1], f"{stage}: lost shwm: {audio.get('shwm')!r}")
    req(audio.get("\xa9cmt") == [expected["mutagen_comment"]], f"{stage}: lost ©cmt")
    with taglib.File(path) as tf:
        req(tf.tags.get("TITLE") == [expected["title"]], f"{stage}: taglib title mismatch")
        req(tf.tags.get("LYRICS") == [want_lyrics], f"{stage}: taglib lyrics mismatch")
        req(tf.tags.get("ARTISTS") == expected["artists"], f"{stage}: taglib ARTISTS mismatch")
        tf.tags["TAGLIB_CLASSICAL_NOTE"] = [expected["taglib_note"]]
        rejected = tf.save()
        req(not rejected, f"{stage}: taglib rejected tags: {rejected!r}")
elif stage == "verify_cleared" or stage == "verify_final":
    req(audio.get("\xa9wrk") == [expected["native_work"]], f"{stage}: lost ©wrk")
    req(audio.get("\xa9mvn") == [expected["native_movement"]], f"{stage}: lost ©mvn")
    req(audio.get("\xa9mvi") == [4], f"{stage}: lost ©mvi")
    req(audio.get("\xa9mvc") == [4], f"{stage}: lost ©mvc")
    req(audio.get("shwm") == [1], f"{stage}: lost shwm")
    req(audio.get("\xa9cmt") == [expected["mutagen_comment"]], f"{stage}: lost ©cmt")
    note = [bytes(v).decode("utf-8") for v in audio.get(prefix + "TAGLIB_CLASSICAL_NOTE", [])]
    req(note == [expected["taglib_note"]], f"{stage}: lost TAGLIB_CLASSICAL_NOTE: {note!r}")
    with taglib.File(path) as tf:
        req(tf.tags.get("TITLE") == [expected["title"]], f"{stage}: final taglib title mismatch")
        if want_lyrics == "":
            req("LYRICS" not in tf.tags, f"{stage}: taglib still saw lyrics: {tf.tags.get('LYRICS')!r}")
        else:
            req(tf.tags.get("LYRICS") == [want_lyrics], f"{stage}: final taglib lyrics mismatch")
print("ok")
`

// pythonFLACInteropScript verifies and mutates FLAC Vorbis Comments & PICTURE
// blocks using real Mutagen and TagLib bindings.
const pythonFLACInteropScript = `
import hashlib
import json
import sys

import taglib
from mutagen.flac import FLAC

stage = sys.argv[1]
path = sys.argv[2]
expected = json.loads(sys.argv[3])

def req(cond, msg):
    if not cond:
        raise AssertionError(msg)

audio = FLAC(path)
blocks = [b.code for b in audio.metadata_blocks]
req(blocks[0] == 0 and blocks.count(0) == 1 and blocks.count(4) == 1,
    f"{stage}: invalid FLAC metadata block layout: {blocks}")

req(len(audio.pictures) == 1, f"{stage}: expected 1 picture, got {len(audio.pictures)}")
pic = audio.pictures[0]
req(pic.mime == expected["cover_mime"], f"{stage}: cover mime={pic.mime!r}")
if expected.get("cover_sha256"):
    req(hashlib.sha256(pic.data).hexdigest() == expected["cover_sha256"],
        f"{stage}: cover SHA-256 mismatch")

req(audio.get("title") == [expected["title"]], f"{stage}: title={audio.get('title')!r}")
req(audio.get("album") == [expected["album"]], f"{stage}: album={audio.get('album')!r}")
req(audio.get("composer") == [expected["composer"]], f"{stage}: composer={audio.get('composer')!r}")
req(audio.get("copyright") == [expected["copyright"]], f"{stage}: copyright={audio.get('copyright')!r}")
req(audio.get("artists") == expected["artists"], f"{stage}: artists={audio.get('artists')!r}")
req(audio.get("albumartists") == expected["albumartists"], f"{stage}: albumartists={audio.get('albumartists')!r}")
req(audio.get("compilation") == ["1"], f"{stage}: compilation={audio.get('compilation')!r}")
req(audio.get("tracknumber") == ["4"] and audio.get("tracktotal") == ["4"], f"{stage}: track tags")
req(audio.get("discnumber") == ["2"] and audio.get("disctotal") == ["2"], f"{stage}: disc tags")

for k, v in expected["tags"].items():
    req(audio.get(k.lower()) == [v], f"{stage}: tag {k}={audio.get(k.lower())!r}, want {[v]!r}")

want_lyrics = expected["lyrics"]
if want_lyrics == "":
    req("lyrics" not in audio, f"{stage}: expected cleared lyrics, got {audio.get('lyrics')!r}")
else:
    req(audio.get("lyrics") == [want_lyrics], f"{stage}: lyrics={audio.get('lyrics')!r}")

if stage == "mutagen_edit":
    audio["MUTAGEN_CONDUCTOR"] = [expected["mutagen_conductor"]]
    audio.save()
elif stage == "taglib_edit":
    req(audio.get("mutagen_conductor") == [expected["mutagen_conductor"]],
        f"{stage}: lost MUTAGEN_CONDUCTOR")
    with taglib.File(path) as tf:
        req(tf.tags.get("TITLE") == [expected["title"]], f"{stage}: taglib title mismatch")
        req(tf.tags.get("LYRICS") == [want_lyrics], f"{stage}: taglib lyrics mismatch")
        req(tf.tags.get("REPLAYGAIN_ALBUM_GAIN") == [expected["tags"]["REPLAYGAIN_ALBUM_GAIN"]],
            f"{stage}: taglib REPLAYGAIN_ALBUM_GAIN mismatch")
        tf.tags["TAGLIB_EDITION"] = [expected["taglib_edition"]]
        rejected = tf.save()
        req(not rejected, f"{stage}: taglib rejected tags: {rejected!r}")
elif stage == "verify_cleared" or stage == "verify_final":
    for k, v in expected.get("extra_present", {}).items():
        req(audio.get(k.lower()) == [v], f"{stage}: missing preserved {k}={audio.get(k.lower())!r}")
    with taglib.File(path) as tf:
        req(tf.tags.get("TITLE") == [expected["title"]], f"{stage}: final taglib title mismatch")
        if want_lyrics == "":
            req("LYRICS" not in tf.tags, f"{stage}: taglib still saw cleared lyrics")
        else:
            req(tf.tags.get("LYRICS") == [want_lyrics], f"{stage}: final taglib lyrics mismatch")
print("ok")
`

// TestThirdPartyMatrixM4AALACAndAAC exercises real bidirectional M4A interop
// across both ALAC faststart and AAC-LC faststart containers using ffmpeg,
// ffprobe, Mutagen, and TagLib with CJK/emoji/multi-line tags, classical
// Work+Movement atoms, ReplayGain tags, synced lyrics, and cover artwork.
func TestThirdPartyMatrixM4AALACAndAAC(t *testing.T) {
	t.Parallel()
	pyBin, pyPrefix := interopMatrixRequireTools(t)

	variants := []struct {
		name       string
		codec      string
		ffmpegArgs []string
		wantCodec  string
		wantRate   string
	}{
		{
			name:       "ALAC-16bit-48kHz-faststart",
			codec:      "alac",
			ffmpegArgs: []string{"-f", "lavfi", "-i", "anoisesrc=r=48000:d=24:seed=101", "-ac", "2", "-c:a", "alac", "-sample_fmt", "s16p", "-movflags", "+faststart"},
			wantCodec:  "alac",
			wantRate:   "48000",
		},
		{
			name:       "AAC-LC-256k-48kHz-faststart",
			codec:      "aac",
			ffmpegArgs: []string{"-f", "lavfi", "-i", "anoisesrc=r=48000:d=24:seed=202", "-ac", "2", "-c:a", "aac", "-b:a", "256k", "-movflags", "+faststart"},
			wantCodec:  "aac",
			wantRate:   "48000",
		},
	}

	for _, tc := range variants {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			m4aPath := filepath.Join(dir, tc.name+".m4a")
			args := append([]string{"-nostdin", "-v", "error"}, tc.ffmpegArgs...)
			args = append(args, m4aPath)
			interopCommand(t, "ffmpeg", args...)

			song := interopMatrixSong()
			rules := interopMatrixClassicalRules(t)
			cfg := config.Default()
			cfg.Download.EmbedCover = true
			cover := makeTestJPEG(t, 64, 64)
			coverSum := sha256.Sum256(cover)

			initialLyrics := "[00:00.50]Freude, schöner Götterfunken ✨\n[00:04.20]歓喜よ、美しき神々の火花よ 🎼"
			initialRG := replayGainTags{TrackGain: "-6.42 dB", TrackPeak: "0.912345"}
			if err := newMP4ProcessorWithRules(cfg, rules).writeMetadataWithOptions(
				t.Context(), m4aPath, song, initialLyrics, cover, initialRG, tagRuleRuntime{codec: tc.codec}, 0,
			); err != nil {
				t.Fatalf("writeMetadataWithOptions: %v", err)
			}

			probe0 := interopMatrixFFProbe(t, m4aPath)
			if probe0.CodecName != tc.wantCodec || probe0.SampleRate != tc.wantRate || probe0.Channels != 2 {
				t.Fatalf("initial ffprobe = %+v, want codec=%s rate=%s ch=2", probe0, tc.wantCodec, tc.wantRate)
			}
			pcm0 := interopPCM(t, m4aPath)
			off0, audioHash0 := interopAudio(t, m4aPath)

			assertAudioIntegrity := func(stage string) {
				t.Helper()
				off, hash := interopAudio(t, m4aPath)
				if off != off0 || hash != audioHash0 {
					t.Fatalf("%s: mdat shifted/mutated (offset %d -> %d, payload equal=%t)", stage, off0, off, hash == audioHash0)
				}
			}

			payload := map[string]any{
				"cover_sha256":    hex.EncodeToString(coverSum[:]),
				"title":           song.Name,
				"album":           song.AlbumName,
				"composer":        song.ComposerName,
				"copyright":       song.Copyright,
				"publisher":       song.RecordLabel,
				"artists":         song.Artists,
				"custom":          map[string]string{"WORK": "Symphony No. 9 in D Minor, Op. 125 \"Choral\" 交響曲第九番", "MOVEMENTNAME": "IV. Presto – Allegro assai (歓喜の歌 🎵)", "MOVEMENT": "4", "MOVEMENTTOTAL": "4"},
				"replaygain":      map[string]string{"replaygain_track_gain": "-6.42 dB", "replaygain_track_peak": "0.912345"},
				"lyrics":          initialLyrics,
				"native_work":     "Symphony No. 9 in D Minor, Op. 125 交響曲第9番",
				"native_movement": "IV. Presto – Allegro assai 🎼",
				"mutagen_comment": "Berlin Philharmonie 🏛️\nRemastered 2026 日本盤 💿",
				"taglib_note":     "TagLib Classical Audit ✓ 日本語 🎻",
			}
			mustJSON := func() string {
				b, err := json.Marshal(payload)
				if err != nil {
					t.Fatal(err)
				}
				return string(b)
			}

			// Step 1: Mutagen verifies AMDL tags & injects native Apple classical atoms + multi-line comment.
			interopMatrixRunPython(t, pyBin, pyPrefix, pythonM4AInteropScript, "mutagen_enrich", m4aPath, mustJSON())
			assertAudioIntegrity("after Mutagen classical enrich")

			// Step 2: AMDL patches album ReplayGain & rewrites synced lyrics in-place.
			albumRG := replayGainTags{
				TrackGain: "-6.42 dB",
				TrackPeak: "0.912345",
				AlbumGain: "-7.15 dB",
				AlbumPeak: "0.987654",
			}
			if err := writeMP4ReplayGainWithLimit(t.Context(), m4aPath, albumRG, nil); err != nil {
				t.Fatalf("writeMP4ReplayGainWithLimit: %v", err)
			}
			updatedLyrics := "[00:01.00]<00:01.00>Freude <00:01.60>schöner 🎼\n[00:05.00]<00:05.00>歓喜 <00:05.80>の歌 ✨"
			if err := writeMP4LyricsWithLimit(t.Context(), m4aPath, updatedLyrics, nil); err != nil {
				t.Fatalf("writeMP4LyricsWithLimit update: %v", err)
			}
			assertAudioIntegrity("after AMDL ReplayGain + lyrics update")

			payload["replaygain"] = albumRG.mp4CustomMap()
			payload["lyrics"] = updatedLyrics

			// Step 3: TagLib verifies AMDL's updates + native classical atoms, then writes a TagLib custom tag.
			interopMatrixRunPython(t, pyBin, pyPrefix, pythonM4AInteropScript, "taglib_retag", m4aPath, mustJSON())
			assertAudioIntegrity("after TagLib re-tag")

			// Step 4: AMDL clears lyrics -> Mutagen+TagLib verify ©lyr gone & all classical/ReplayGain/cover intact.
			if err := writeMP4LyricsWithLimit(t.Context(), m4aPath, "", nil); err != nil {
				t.Fatalf("writeMP4LyricsWithLimit clear: %v", err)
			}
			assertAudioIntegrity("after AMDL lyrics clear")
			payload["lyrics"] = ""
			interopMatrixRunPython(t, pyBin, pyPrefix, pythonM4AInteropScript, "verify_cleared", m4aPath, mustJSON())

			// Step 5: AMDL restores final synced lyrics -> verify Mutagen + TagLib + ffprobe + bit-exact PCM.
			finalLyrics := "[00:02.00]Finale restored 🎵\n[00:06.00]終楽章・完全復元 ✨"
			if err := writeMP4LyricsWithLimit(t.Context(), m4aPath, finalLyrics, nil); err != nil {
				t.Fatalf("writeMP4LyricsWithLimit restore: %v", err)
			}
			assertAudioIntegrity("after AMDL lyrics restore")
			payload["lyrics"] = finalLyrics
			interopMatrixRunPython(t, pyBin, pyPrefix, pythonM4AInteropScript, "verify_final", m4aPath, mustJSON())

			probeEnd := interopMatrixFFProbe(t, m4aPath)
			if probeEnd != probe0 {
				t.Fatalf("ffprobe stream changed after roundtrip: %+v -> %+v", probe0, probeEnd)
			}
			if pcmEnd := interopPCM(t, m4aPath); pcmEnd != pcm0 {
				t.Fatalf("decoded PCM hash changed after M4A roundtrip: %s -> %s", pcm0, pcmEnd)
			}
		})
	}
}

// TestThirdPartyMatrixFLACAndHiResMigration exercises full bidirectional FLAC
// interop (AMDL + metaflac + Mutagen + TagLib + flac -t + ffprobe + bit-exact
// PCM) across both 16-bit/48kHz direct FLAC transcode with RGBA PNG cover and
// 24-bit/96kHz Hi-Res ALAC->FLAC migration with PNG->JPEG alpha flattening.
func TestThirdPartyMatrixFLACAndHiResMigration(t *testing.T) {
	t.Parallel()
	pyBin, pyPrefix := interopMatrixRequireTools(t)

	t.Run("FLAC-16bit-48kHz-metaflac-mutagen-taglib", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		srcALAC := filepath.Join(dir, "source.m4a")
		flacPath := filepath.Join(dir, "track.flac")
		interopCommand(t, "ffmpeg", "-nostdin", "-v", "error", "-f", "lavfi", "-i",
			"anoisesrc=r=48000:d=24:seed=303", "-ac", "2", "-c:a", "alac", "-sample_fmt", "s16p",
			"-movflags", "+faststart", srcALAC)

		song := interopMatrixSong()
		rules := interopMatrixClassicalRules(t)
		cfg := config.Default()
		cfg.Download.EmbedCover = true
		pngCover := interopMatrixMakeRGBAAlphaPNG(t, 64, 64)
		pngSum := sha256.Sum256(pngCover)

		initialLyrics := "[00:00.50]交響曲第9番 🎼\n[00:03.00]Alle Menschen werden Brüder ✨"
		tags := buildFLACTagsWithRules(cfg.Download, rules, song, initialLyrics, tagRuleRuntime{codec: "flac"})
		tags = append(tags, replayGainTags{TrackGain: "-5.80 dB", TrackPeak: "0.931000"}.flacTags()...)

		if _, err := transcodeALACToFLAC(t.Context(), srcALAC, flacPath, 5, tags, pngCover); err != nil {
			t.Fatalf("transcodeALACToFLAC: %v", err)
		}

		// Bit-exact lossless parity with source ALAC + strict flac -t verification.
		pcmALAC := interopPCM(t, srcALAC)
		pcm0 := interopPCM(t, flacPath)
		if pcm0 != pcmALAC {
			t.Fatalf("FLAC PCM %s != source ALAC PCM %s", pcm0, pcmALAC)
		}
		interopCommand(t, "flac", "--warnings-as-errors", "-st", flacPath)
		probe0 := interopMatrixFFProbe(t, flacPath)
		if probe0.CodecName != "flac" || probe0.SampleRate != "48000" || probe0.Channels != 2 {
			t.Fatalf("unexpected FLAC ffprobe: %+v", probe0)
		}
		off0, audioHash0 := interopAudio(t, flacPath)

		assertFLACIntegrity := func(stage string) {
			t.Helper()
			off, hash := interopAudio(t, flacPath)
			if off != off0 || hash != audioHash0 {
				t.Fatalf("%s: FLAC audio frames shifted/mutated (offset %d -> %d, payload equal=%t)", stage, off0, off, hash == audioHash0)
			}
		}

		// Step 1: metaflac exports picture + adds multi-line CJK/emoji COMMENT & ENSEMBLE.
		exportedPic := filepath.Join(dir, "exported.png")
		interopCommand(t, "metaflac", "--export-picture-to="+exportedPic, flacPath)
		gotPic, err := os.ReadFile(exportedPic)
		if err != nil || !bytes.Equal(gotPic, pngCover) {
			t.Fatalf("metaflac exported picture mismatch (err=%v, len=%d)", err, len(gotPic))
		}
		metaflacComment := "metaflac line 1 🏛️\nline 2 ベルリン・フィル 🎻"
		interopCommand(t, "metaflac",
			"--set-tag=COMMENT="+metaflacComment,
			"--set-tag=ENSEMBLE=Berliner Philharmoniker",
			flacPath)
		assertFLACIntegrity("after metaflac edit")

		payload := map[string]any{
			"cover_mime":   "image/png",
			"cover_sha256": hex.EncodeToString(pngSum[:]),
			"title":        song.Name,
			"album":        song.AlbumName,
			"composer":     song.ComposerName,
			"copyright":    song.Copyright,
			"artists":      song.Artists,
			"albumartists": song.AlbumArtists,
			"tags": map[string]string{
				"WORK":                  "Symphony No. 9 in D Minor, Op. 125 \"Choral\" 交響曲第九番",
				"MOVEMENTNAME":          "IV. Presto – Allegro assai (歓喜の歌 🎵)",
				"MOVEMENT":              "4",
				"MOVEMENTTOTAL":         "4",
				"REPLAYGAIN_TRACK_GAIN": "-5.80 dB",
				"REPLAYGAIN_TRACK_PEAK": "0.931000",
				"COMMENT":               metaflacComment,
				"ENSEMBLE":              "Berliner Philharmoniker",
			},
			"lyrics":            initialLyrics,
			"mutagen_conductor": "Herbert von Karajan (カラヤン) 🎼",
			"taglib_edition":    "2026 Interop Remaster ✨",
		}
		mustJSON := func() string {
			b, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			return string(b)
		}

		// Step 2: Mutagen verifies AMDL + metaflac tags & writes MUTAGEN_CONDUCTOR.
		interopMatrixRunPython(t, pyBin, pyPrefix, pythonFLACInteropScript, "mutagen_edit", flacPath, mustJSON())
		assertFLACIntegrity("after Mutagen edit")

		// Step 3: AMDL patches album ReplayGain & updates synced lyrics in-place.
		albumRG := replayGainTags{
			TrackGain: "-5.80 dB",
			TrackPeak: "0.931000",
			AlbumGain: "-6.25 dB",
			AlbumPeak: "0.978123",
		}
		if err := patchFLACReplayGain(t.Context(), flacPath, albumRG, nil); err != nil {
			t.Fatalf("patchFLACReplayGain: %v", err)
		}
		updatedLyrics := "[00:01.20]歓喜の歌 (Updated) 🎵\n[00:05.40]Freude! ✨"
		if err := rewriteFLACLyrics(t.Context(), flacPath, updatedLyrics, nil); err != nil {
			t.Fatalf("rewriteFLACLyrics update: %v", err)
		}
		assertFLACIntegrity("after AMDL ReplayGain + lyrics update")

		tagsMap := payload["tags"].(map[string]string)
		tagsMap["REPLAYGAIN_ALBUM_GAIN"] = albumRG.AlbumGain
		tagsMap["REPLAYGAIN_ALBUM_PEAK"] = albumRG.AlbumPeak
		payload["lyrics"] = updatedLyrics

		// Step 4: TagLib verifies AMDL updates & writes TAGLIB_EDITION.
		interopMatrixRunPython(t, pyBin, pyPrefix, pythonFLACInteropScript, "taglib_edit", flacPath, mustJSON())
		assertFLACIntegrity("after TagLib edit")

		// Step 5: AMDL clears lyrics, verifies preservation, then restores lyrics + final checks.
		if err := rewriteFLACLyrics(t.Context(), flacPath, "", nil); err != nil {
			t.Fatalf("rewriteFLACLyrics clear: %v", err)
		}
		assertFLACIntegrity("after AMDL lyrics clear")
		payload["lyrics"] = ""
		payload["extra_present"] = map[string]string{
			"MUTAGEN_CONDUCTOR": payload["mutagen_conductor"].(string),
			"TAGLIB_EDITION":    payload["taglib_edition"].(string),
		}
		interopMatrixRunPython(t, pyBin, pyPrefix, pythonFLACInteropScript, "verify_cleared", flacPath, mustJSON())

		finalLyrics := "[00:02.00]終楽章 ✨\n[00:06.00]Restored Lyrics 🎼"
		if err := rewriteFLACLyrics(t.Context(), flacPath, finalLyrics, nil); err != nil {
			t.Fatalf("rewriteFLACLyrics restore: %v", err)
		}
		assertFLACIntegrity("after AMDL lyrics restore")
		payload["lyrics"] = finalLyrics
		interopMatrixRunPython(t, pyBin, pyPrefix, pythonFLACInteropScript, "verify_final", flacPath, mustJSON())

		interopCommand(t, "flac", "--warnings-as-errors", "-st", flacPath)
		if probeEnd := interopMatrixFFProbe(t, flacPath); probeEnd != probe0 {
			t.Fatalf("FLAC ffprobe changed: %+v -> %+v", probe0, probeEnd)
		}
		if pcmEnd := interopPCM(t, flacPath); pcmEnd != pcm0 {
			t.Fatalf("FLAC decoded PCM changed: %s -> %s", pcm0, pcmEnd)
		}
	})

	t.Run("ALAC-24bit-96kHz-HiRes-MigrateToFLAC", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		m4aPath := filepath.Join(dir, "hires.m4a")
		interopCommand(t, "ffmpeg", "-nostdin", "-v", "error", "-f", "lavfi", "-i",
			"anoisesrc=r=96000:d=8:seed=404", "-ac", "2", "-c:a", "alac", "-sample_fmt", "s32p",
			"-movflags", "+faststart", m4aPath)

		song := interopMatrixSong()
		rules := interopMatrixClassicalRules(t)
		cfg := config.Default()
		cfg.Download.EmbedCover = true
		pngCover := interopMatrixMakeRGBAAlphaPNG(t, 48, 48)
		rg := replayGainTags{
			TrackGain: "-8.10 dB",
			TrackPeak: "0.945678",
			AlbumGain: "-7.95 dB",
			AlbumPeak: "0.991234",
		}
		lyrics := "[00:00.25]Hi-Res 24/96 🎼\n[00:03.50]高音質クラシック ✨"
		if err := newMP4ProcessorWithRules(cfg, rules).writeMetadataWithOptions(
			t.Context(), m4aPath, song, lyrics, pngCover, rg, tagRuleRuntime{codec: "alac"}, 0,
		); err != nil {
			t.Fatalf("writeMetadataWithOptions hires: %v", err)
		}

		pcmBefore := interopPCM(t, m4aPath)

		migRes, err := MigrateALACToFLAC(t.Context(), m4aPath, ALACToFLACMigrateOptions{
			CompressionLevel: 5,
			PreserveModTime:  true,
			CoverMode:        FLACCoverModeAllJPEG,
		})
		if err != nil || !migRes.Migrated {
			t.Fatalf("MigrateALACToFLAC hires = (%+v, %v)", migRes, err)
		}
		flacPath := migRes.NewPath
		if !migRes.CoverRefetchedJPEG {
			t.Fatalf("expected RGBA PNG cover to be transcoded to JPEG under FLACCoverModeAllJPEG: %+v", migRes)
		}

		// Bit-exact 24-bit/96kHz PCM parity between source ALAC and migrated FLAC!
		pcmAfter := interopPCM(t, flacPath)
		if pcmAfter != pcmBefore {
			t.Fatalf("24-bit/96kHz PCM mismatch after ALAC->FLAC migration: alac=%s flac=%s", pcmBefore, pcmAfter)
		}
		interopCommand(t, "flac", "--warnings-as-errors", "-st", flacPath)
		probe := interopMatrixFFProbe(t, flacPath)
		if probe.CodecName != "flac" || probe.SampleRate != "96000" || probe.Channels != 2 {
			t.Fatalf("migrated Hi-Res FLAC ffprobe = %+v, want flac 96000Hz 2ch", probe)
		}

		// Verify Mutagen + TagLib read all migrated CJK/emoji/classical/ReplayGain tags + JPEG cover cleanly.
		payload := map[string]any{
			"cover_mime":   "image/jpeg",
			"title":        song.Name,
			"album":        song.AlbumName,
			"composer":     song.ComposerName,
			"copyright":    song.Copyright,
			"artists":      song.Artists,
			"albumartists": song.AlbumArtists,
			"tags": map[string]string{
				"WORK":                  "Symphony No. 9 in D Minor, Op. 125 \"Choral\" 交響曲第九番",
				"MOVEMENTNAME":          "IV. Presto – Allegro assai (歓喜の歌 🎵)",
				"MOVEMENT":              "4",
				"MOVEMENTTOTAL":         "4",
				"REPLAYGAIN_TRACK_GAIN": rg.TrackGain,
				"REPLAYGAIN_TRACK_PEAK": rg.TrackPeak,
				"REPLAYGAIN_ALBUM_GAIN": rg.AlbumGain,
				"REPLAYGAIN_ALBUM_PEAK": rg.AlbumPeak,
			},
			"lyrics": lyrics,
		}
		b, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		interopMatrixRunPython(t, pyBin, pyPrefix, pythonFLACInteropScript, "verify_final", flacPath, string(b))
	})
}

// TestThirdPartyMatrixLegacyFaststartAndReserveOverflow exercises the two
// structural growth/migration controls from docs/media-compatibility.md:
//  1. A legacy tail-moov ALAC M4A migrated via MigrateFileToFaststart must then
//     survive AMDL + Mutagen + TagLib edits with zero mdat shift and bit-exact PCM.
//  2. A FLAC lyrics update larger than the 16 KiB PADDING reserve (forcing an
//     atomic rewrite that legitimately moves audio frames) followed by clearing
//     lyrics must keep encoded audio payload SHA-256, decoded PCM SHA-256,
//     picture bytes, unknown third-party tags, and flac -t integrity intact.
func TestThirdPartyMatrixLegacyFaststartAndReserveOverflow(t *testing.T) {
	t.Parallel()
	pyBin, pyPrefix := interopMatrixRequireTools(t)

	t.Run("LegacyTailMoovFaststartThenEditors", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		m4aPath := filepath.Join(dir, "legacy_tail.m4a")
		// Omit -movflags +faststart so ffmpeg writes ftyp -> mdat -> moov (tail-moov).
		interopCommand(t, "ffmpeg", "-nostdin", "-v", "error", "-f", "lavfi", "-i",
			"anoisesrc=r=48000:d=12:seed=505", "-ac", "2", "-c:a", "alac", "-sample_fmt", "s16p", m4aPath)

		probeBefore, err := ProbeFaststart(m4aPath)
		if err != nil || probeBefore.Status != FaststartNeedsMigration {
			t.Fatalf("ProbeFaststart before migration = (%+v, %v), want needs_migration", probeBefore, err)
		}
		pcmBefore := interopPCM(t, m4aPath)
		_, audioHashBefore := interopAudio(t, m4aPath)

		migRes, err := MigrateFileToFaststart(t.Context(), m4aPath, FaststartMigrateOptions{PreserveModTime: true})
		if err != nil || !migRes.Migrated {
			t.Fatalf("MigrateFileToFaststart = (%+v, %v)", migRes, err)
		}
		probeAfter, err := ProbeFaststart(m4aPath)
		if err != nil || probeAfter.Status != FaststartCompliant {
			t.Fatalf("ProbeFaststart after migration = (%+v, %v), want compliant", probeAfter, err)
		}
		if _, hashAfter := interopAudio(t, m4aPath); hashAfter != audioHashBefore {
			t.Fatal("MigrateFileToFaststart altered encoded mdat payload bytes")
		}
		if pcmAfter := interopPCM(t, m4aPath); pcmAfter != pcmBefore {
			t.Fatalf("MigrateFileToFaststart altered decoded PCM: %s -> %s", pcmBefore, pcmAfter)
		}

		// Now tag through AMDL and verify subsequent Mutagen + AMDL + TagLib edits never move mdat.
		song := interopMatrixSong()
		rules := interopMatrixClassicalRules(t)
		cfg := config.Default()
		cfg.Download.EmbedCover = true
		cover := makeTestJPEG(t, 48, 48)
		coverSum := sha256.Sum256(cover)
		rg := replayGainTags{TrackGain: "-4.50 dB", TrackPeak: "0.888888"}
		lyrics := "[00:00.50]Faststart migrated 🎵"

		if err := newMP4ProcessorWithRules(cfg, rules).writeMetadataWithOptions(
			t.Context(), m4aPath, song, lyrics, cover, rg, tagRuleRuntime{codec: "alac"}, 0,
		); err != nil {
			t.Fatalf("writeMetadataWithOptions after faststart: %v", err)
		}
		off0, hash0 := interopAudio(t, m4aPath)
		if hash0 != audioHashBefore {
			t.Fatal("tagging after faststart altered encoded mdat bytes")
		}

		payload := map[string]any{
			"cover_sha256":    hex.EncodeToString(coverSum[:]),
			"title":           song.Name,
			"album":           song.AlbumName,
			"composer":        song.ComposerName,
			"copyright":       song.Copyright,
			"publisher":       song.RecordLabel,
			"artists":         song.Artists,
			"custom":          map[string]string{"WORK": "Symphony No. 9 in D Minor, Op. 125 \"Choral\" 交響曲第九番", "MOVEMENTNAME": "IV. Presto – Allegro assai (歓喜の歌 🎵)", "MOVEMENT": "4", "MOVEMENTTOTAL": "4"},
			"replaygain":      rg.mp4CustomMap(),
			"lyrics":          lyrics,
			"native_work":     "Symphony No. 9 (Migrated) 🎼",
			"native_movement": "IV. Finale",
			"mutagen_comment": "Migrated tail->faststart ✓",
			"taglib_note":     "TagLib post-faststart ✓",
		}
		mustJSON := func() string {
			b, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			return string(b)
		}
		interopMatrixRunPython(t, pyBin, pyPrefix, pythonM4AInteropScript, "mutagen_enrich", m4aPath, mustJSON())
		if off, h := interopAudio(t, m4aPath); off != off0 || h != audioHashBefore {
			t.Fatalf("Mutagen moved mdat after faststart migration: %d -> %d (hash equal=%t)", off0, off, h == audioHashBefore)
		}

		nextLyrics := "[00:01.00]Updated post-migration ✨"
		if err := writeMP4LyricsWithLimit(t.Context(), m4aPath, nextLyrics, nil); err != nil {
			t.Fatal(err)
		}
		if off, h := interopAudio(t, m4aPath); off != off0 || h != audioHashBefore {
			t.Fatalf("AMDL moved mdat after faststart migration: %d -> %d", off0, off)
		}
		payload["lyrics"] = nextLyrics
		interopMatrixRunPython(t, pyBin, pyPrefix, pythonM4AInteropScript, "taglib_retag", m4aPath, mustJSON())
		if off, h := interopAudio(t, m4aPath); off != off0 || h != audioHashBefore {
			t.Fatalf("TagLib moved mdat after faststart migration: %d -> %d", off0, off)
		}
		if pcmEnd := interopPCM(t, m4aPath); pcmEnd != pcmBefore {
			t.Fatalf("PCM mismatch after legacy faststart roundtrip: %s -> %s", pcmBefore, pcmEnd)
		}
	})

	t.Run("FLACReserveOverflowAndClear", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		srcALAC := filepath.Join(dir, "overflow_src.m4a")
		flacPath := filepath.Join(dir, "overflow.flac")
		interopCommand(t, "ffmpeg", "-nostdin", "-v", "error", "-f", "lavfi", "-i",
			"anoisesrc=r=48000:d=8:seed=606", "-ac", "2", "-c:a", "alac", "-sample_fmt", "s16p",
			"-movflags", "+faststart", srcALAC)

		song := interopMatrixSong()
		rules := interopMatrixClassicalRules(t)
		cfg := config.Default()
		cfg.Download.EmbedCover = true
		pngCover := interopMatrixMakeRGBAAlphaPNG(t, 48, 48)
		pngSum := sha256.Sum256(pngCover)
		tags := buildFLACTagsWithRules(cfg.Download, rules, song, "[00:00.00]Init", tagRuleRuntime{codec: "flac"})
		tags = append(tags, replayGainTags{TrackGain: "-4.00 dB", TrackPeak: "0.800000"}.flacTags()...)

		if _, err := transcodeALACToFLAC(t.Context(), srcALAC, flacPath, 5, tags, pngCover); err != nil {
			t.Fatalf("transcodeALACToFLAC: %v", err)
		}
		// Seed a foreign third-party Vorbis Comment via metaflac.
		interopCommand(t, "metaflac", "--set-tag=FOREIGN_OPAQUE=preserve-across-overflow-日本語", flacPath)

		off0, audioHash0 := interopAudio(t, flacPath)
		pcm0 := interopPCM(t, flacPath)
		probe0 := interopMatrixFFProbe(t, flacPath)

		// Force a >24 KiB synced lyrics rewrite exceeding the 16 KiB PADDING reserve.
		var bigLyrics strings.Builder
		for i := range 320 {
			bigLyrics.WriteString("[00:01.00]歓喜の歌・長文テスト行 ✨ Alle Menschen werden Brüder ")
			bigLyrics.WriteString(strings.Repeat("🎼", 8))
			if i < 319 {
				bigLyrics.WriteByte('\n')
			}
		}
		huge := bigLyrics.String()
		if len(huge) <= flacDefaultPaddingBytes {
			t.Fatalf("test lyrics too small (%d bytes) to overflow %d-byte reserve", len(huge), flacDefaultPaddingBytes)
		}

		if err := rewriteFLACLyrics(t.Context(), flacPath, huge, nil); err != nil {
			t.Fatalf("rewriteFLACLyrics overflow: %v", err)
		}
		off1, audioHash1 := interopAudio(t, flacPath)
		if off1 <= off0 {
			t.Fatalf("expected overflow rewrite to grow metadata region: offset %d -> %d", off0, off1)
		}
		if audioHash1 != audioHash0 {
			t.Fatal("FLAC overflow rewrite corrupted encoded audio frames")
		}
		interopCommand(t, "flac", "--warnings-as-errors", "-st", flacPath)
		if pcm1 := interopPCM(t, flacPath); pcm1 != pcm0 {
			t.Fatalf("FLAC overflow rewrite altered decoded PCM: %s -> %s", pcm0, pcm1)
		}

		// Verify Mutagen + TagLib see huge lyrics, foreign tag, classical tags, ReplayGain, and intact PNG cover.
		payload := map[string]any{
			"cover_mime":   "image/png",
			"cover_sha256": hex.EncodeToString(pngSum[:]),
			"title":        song.Name,
			"album":        song.AlbumName,
			"composer":     song.ComposerName,
			"copyright":    song.Copyright,
			"artists":      song.Artists,
			"albumartists": song.AlbumArtists,
			"tags": map[string]string{
				"WORK":                  "Symphony No. 9 in D Minor, Op. 125 \"Choral\" 交響曲第九番",
				"MOVEMENTNAME":          "IV. Presto – Allegro assai (歓喜の歌 🎵)",
				"MOVEMENT":              "4",
				"MOVEMENTTOTAL":         "4",
				"REPLAYGAIN_TRACK_GAIN": "-4.00 dB",
				"REPLAYGAIN_TRACK_PEAK": "0.800000",
			},
			"extra_present": map[string]string{
				"FOREIGN_OPAQUE": "preserve-across-overflow-日本語",
			},
			"lyrics": huge,
		}
		b, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		interopMatrixRunPython(t, pyBin, pyPrefix, pythonFLACInteropScript, "verify_final", flacPath, string(b))

		// Clear the huge lyrics -> in-place shrink must not move audio frames from off1 and must keep all tags.
		if err := rewriteFLACLyrics(t.Context(), flacPath, "", nil); err != nil {
			t.Fatalf("rewriteFLACLyrics clear after overflow: %v", err)
		}
		off2, audioHash2 := interopAudio(t, flacPath)
		if off2 != off1 || audioHash2 != audioHash0 {
			t.Fatalf("clearing huge lyrics shifted/mutated audio frames: %d -> %d (hash equal=%t)", off1, off2, audioHash2 == audioHash0)
		}
		payload["lyrics"] = ""
		b, err = json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		interopMatrixRunPython(t, pyBin, pyPrefix, pythonFLACInteropScript, "verify_cleared", flacPath, string(b))
		interopCommand(t, "flac", "--warnings-as-errors", "-st", flacPath)
		if probeEnd := interopMatrixFFProbe(t, flacPath); probeEnd != probe0 {
			t.Fatalf("ffprobe changed after overflow+clear: %+v -> %+v", probe0, probeEnd)
		}
		if pcmEnd := interopPCM(t, flacPath); pcmEnd != pcm0 {
			t.Fatalf("PCM changed after overflow+clear: %s -> %s", pcm0, pcmEnd)
		}
	})
}

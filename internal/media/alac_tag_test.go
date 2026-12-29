package media

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"amdl/internal/applemusic"
	"amdl/internal/config"
	"amdl/internal/domain"
	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
)

func TestFormatAlacBrokenTag(t *testing.T) {
	t.Parallel()

	checked := time.Date(2026, 12, 15, 20, 55, 0, 0, time.UTC)

	if got := formatAlacBrokenTag(nil, 16, 44100, checked); got != "" {
		t.Fatalf("nil damage = %q, want empty", got)
	}
	if got := formatAlacBrokenTag(&domain.ALACDamage{}, 16, 44100, checked); got != "" {
		t.Fatalf("zero damage = %q, want empty", got)
	}

	dmg := &domain.ALACDamage{
		PatchedPackets:         2,
		DamagedEscapeFrames:    2,
		InvisibleDamagedFrames: 1,
		FrameIndices:           []int{125, 659}, // 1-based -> 0-based #124, #658
		DamagedFrames: []domain.ALACDamagedFrame{
			{Index: 125, Verdict: "noEnd"},
			{Index: 659, Verdict: "hidden"},
		},
		TotalFrames:     2108,
		EscapeFrames:    25,
		SamplesPerFrame: 4096,
		PackagedAt:      "2024-01-01T00:00:00Z",
		Packager:        "Apple;Pack=1.25",
	}
	got := formatAlacBrokenTag(dmg, 16, 44100, checked)
	want := "result=damaged; noEnd=1; hidden=1; oversize=0; frames=2108; escapes=25; format=16/44100; bad=#124@11.517:noEnd,#658@61.115:hidden; packaged=2024-01-01T00:00:00Z; packager=Apple Pack 1.25; endTagRepair=on; checked=2026-12-15T20:55:00Z; by=amdl"
	if got != want {
		t.Fatalf("formatAlacBrokenTag =\n  %q\nwant:\n  %q", got, want)
	}

	// Untouched escape damage (alac_escape_repair=none): endTagRepair=off, no conceal.
	untouched := dmg.Clone()
	untouched.PatchedPackets = 0
	gotUntouched := formatAlacBrokenTag(untouched, 16, 44100, checked)
	if !strings.Contains(gotUntouched, "endTagRepair=off") || strings.Contains(gotUntouched, "conceal=on") {
		t.Fatalf("untouched tag = %q, want endTagRepair=off without conceal=on", gotUntouched)
	}

	// Concealed escape damage adds conceal=on while keeping endTagRepair=on,
	// and parses back cleanly through ammp4.ParseALACBrokenTag with Concealed=true.
	concealed := dmg.Clone()
	concealed.Concealed = true
	gotConcealed := formatAlacBrokenTag(concealed, 16, 44100, checked)
	if !strings.Contains(gotConcealed, "endTagRepair=on; conceal=on") {
		t.Fatalf("concealed tag = %q, want endTagRepair=on; conceal=on", gotConcealed)
	}
	parsedConcealed, ok := ammp4.ParseALACBrokenTag(gotConcealed)
	if !ok {
		t.Fatalf("ammp4.ParseALACBrokenTag(%q) = false, want true", gotConcealed)
	}
	if !parsedConcealed.Concealed || parsedConcealed.EndTagRepair != "on" || parsedConcealed.By != "amdl" ||
		parsedConcealed.BitDepth != 16 || parsedConcealed.SampleRate != 44100 || len(parsedConcealed.BadPkt0s) != 2 ||
		parsedConcealed.BadPkt0s[0] != 124 || parsedConcealed.BadPkt0s[1] != 658 {
		t.Fatalf("parsedConcealed = %+v, want Concealed=true EndTagRepair=on BadPkt0s=[124 658]", parsedConcealed)
	}

	// Truncation indicator ",…" when damaged frame count exceeds the 50-frame cap.
	many := &domain.ALACDamage{
		PatchedPackets:      60,
		DamagedEscapeFrames: 60,
		SamplesPerFrame:     4096,
	}
	for i := 1; i <= domain.MaxALACDamageFrameIndices; i++ {
		many.FrameIndices = append(many.FrameIndices, i)
		many.DamagedFrames = append(many.DamagedFrames, domain.ALACDamagedFrame{Index: i, Verdict: "noEnd"})
	}
	gotMany := formatAlacBrokenTag(many, 24, 48000, checked)
	if !strings.Contains(gotMany, ",…; endTagRepair=on") {
		t.Fatalf("truncated tag = %q, want ,… ellipsis", gotMany)
	}

	// Mixed compressed noEnd + escape hidden frames: PatchedPackets > DamagedEscapeFrames
	// must count the compressed noEnd frame and trigger truncation when total > 50.
	mixed := &domain.ALACDamage{
		PatchedPackets:         2,
		DamagedEscapeFrames:    1,
		InvisibleDamagedFrames: 1,
		FrameIndices:           []int{1, 2},
		DamagedFrames: []domain.ALACDamagedFrame{
			{Index: 1, Verdict: "noEnd"},
			{Index: 2, Verdict: "hidden"},
		},
		TotalFrames:     2,
		EscapeFrames:    1,
		SamplesPerFrame: 4096,
	}
	gotMixed := formatAlacBrokenTag(mixed, 16, 48000, checked)
	if !strings.Contains(gotMixed, "noEnd=1; hidden=1; oversize=0") || !strings.Contains(gotMixed, "bad=#0@0.000:noEnd,#1@0.085:hidden;") {
		t.Fatalf("mixed tag = %q, want noEnd=1; hidden=1 with both frames", gotMixed)
	}

	mixedTrunc := &domain.ALACDamage{
		PatchedPackets:         51,
		DamagedEscapeFrames:    50,
		InvisibleDamagedFrames: 50,
		SamplesPerFrame:        4096,
	}
	for i := 1; i <= domain.MaxALACDamageFrameIndices; i++ {
		v := "hidden"
		if i == 1 {
			v = "noEnd"
		}
		mixedTrunc.FrameIndices = append(mixedTrunc.FrameIndices, i)
		mixedTrunc.DamagedFrames = append(mixedTrunc.DamagedFrames, domain.ALACDamagedFrame{Index: i, Verdict: v})
	}
	gotMixedTrunc := formatAlacBrokenTag(mixedTrunc, 16, 48000, checked)
	if !strings.Contains(gotMixedTrunc, "noEnd=1; hidden=50; oversize=0") || !strings.Contains(gotMixedTrunc, ",…; endTagRepair=on") {
		t.Fatalf("mixed truncated tag = %q, want noEnd=1; hidden=50 and ,… ellipsis", gotMixedTrunc)
	}
}

func TestFormatAlacRepairedTag(t *testing.T) {
	t.Parallel()
	repairedAt := time.Date(2026, 12, 25, 21, 20, 36, 0, time.UTC)
	dmg := &domain.ALACDamage{
		DamagedEscapeFrames: 1,
		FrameIndices:        []int{247},
		SamplesPerFrame:     4096,
		RemoteRepaired:      true,
		RepairedVia:         "repair.amdl.dev",
	}
	got := formatAlacRepairedTag(dmg, 44100, repairedAt)
	want := "result=repaired; repaired=1; frames=#246@22.848; verified=proof_sha256; via=repair.amdl.dev; at=2026-12-25T21:20:36Z; by=amdl"
	if got != want {
		t.Fatalf("formatAlacRepairedTag(with via) =\n  %q\nwant:\n  %q", got, want)
	}
	dmgNoVia := dmg.Clone()
	dmgNoVia.RepairedVia = ""
	gotNoVia := formatAlacRepairedTag(dmgNoVia, 44100, repairedAt)
	wantNoVia := "result=repaired; repaired=1; frames=#246@22.848; verified=proof_sha256; at=2026-12-25T21:20:36Z; by=amdl"
	if gotNoVia != wantNoVia {
		t.Fatalf("formatAlacRepairedTag(no via) =\n  %q\nwant:\n  %q", gotNoVia, wantNoVia)
	}
}

func TestReadMP4MetadataAsFLACDeduplicatesAlacBrokenTwin(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "twin.m4a")
	const val = "result=damaged; noEnd=1; hidden=0; oversize=0; bad=#0@0.000:noEnd; endTagRepair=on; by=amdl"

	// Simulate an M4A edited by TagLib where both camelCase AlacBroken and
	// uppercase ALACBROKEN atoms exist with identical values.
	makeFreeform := func(name, value string) []byte {
		mean := mp4Box("mean", append(fullBoxHeader(), []byte("com.apple.iTunes")...))
		nm := mp4Box("name", append(fullBoxHeader(), []byte(name)...))
		data := mp4Box("data", append([]byte{0, 0, 0, 1, 0, 0, 0, 0}, []byte(value)...))
		return mp4Box("----", bytes.Join([][]byte{mean, nm, data}, nil))
	}
	ilst := mp4Box("ilst", append(makeFreeform("AlacBroken", val), makeFreeform("ALACBROKEN", val)...))
	hdlr := mp4Box("hdlr", append(fullBoxHeader(), append(u32(0), append([]byte("mdirappl"), make([]byte, 9)...)...)...))
	meta := mp4Box("meta", append(fullBoxHeader(), append(hdlr, ilst...)...))
	udta := mp4Box("udta", meta)
	ftyp := mp4Box("ftyp", append([]byte("M4A \x00\x00\x00\x00M4A "), []byte("mp42")...))
	moov := mp4Box("moov", udta)
	mdat := mp4Box("mdat", []byte("audio"))
	if err := os.WriteFile(path, bytes.Join([][]byte{ftyp, moov, mdat}, nil), 0o600); err != nil {
		t.Fatal(err)
	}

	tags, _, _, err := readMP4MetadataAsFLAC(path)
	if err != nil {
		t.Fatalf("readMP4MetadataAsFLAC: %v", err)
	}
	var count int
	for _, tag := range tags {
		if tag.Key == flacALACBrokenKey {
			count++
			if tag.Value != val {
				t.Fatalf("ALACBROKEN value = %q, want %q", tag.Value, val)
			}
		}
	}
	if count != 1 {
		t.Fatalf("ALACBROKEN tag count = %d, want 1 (deduplicated): %+v", count, tags)
	}
}

func TestFinalizeTrackOutputAlacBrokenTagM4AAndFLAC(t *testing.T) {
	t.Parallel()

	song := applemusic.Song{
		ID:         "12345",
		Name:       "Damaged Song",
		ArtistName: "Artist",
		AlbumName:  "Album",
	}

	runCase := func(t *testing.T, name string, format string, disabled []string, damaged bool) string {
		t.Helper()
		dir := t.TempDir()
		cfg := config.Default()
		cfg.Download.DownloadsDir = dir
		cfg.Download.TempDir = dir
		cfg.Download.EmbedCover = false
		cfg.Download.EmbedLyrics = false
		cfg.Download.CheckIntegrity = true
		cfg.Download.LosslessFormat = format
		cfg.Download.DisabledTags = disabled

		stagedPath := filepath.Join(dir, "staged.m4a")
		pcm := synthFLACTestPCM(4096, 2, 16)
		// Build a valid ALAC MP4 using pure Go escape packet so both M4A tagging
		// and fallback ALAC->FLAC transcoding succeed without external tools.
		alacPkt := buildCleanEscapeALACPacket16(4096, pcm)
		m4aBytes := buildMinimalSingleTrackALACMP4(4096, 16, 2, 44100, [][]byte{alacPkt})
		if err := os.WriteFile(stagedPath, m4aBytes, 0o600); err != nil {
			t.Fatal(err)
		}

		var alacDmg *domain.ALACDamage
		if damaged {
			alacDmg = &domain.ALACDamage{
				PatchedPackets:         1,
				DamagedEscapeFrames:    1,
				InvisibleDamagedFrames: 1,
				FrameIndices:           []int{1},
				DamagedFrames:          []domain.ALACDamagedFrame{{Index: 1, Verdict: "hidden"}},
				TotalFrames:            1,
				EscapeFrames:           1,
				SamplesPerFrame:        4096,
			}
		}

		ext := ".m4a"
		if format == config.LosslessFormatFLAC {
			ext = ".flac"
		}
		outPath := filepath.Join(dir, "out"+ext)
		d := &Downloader{cfg: cfg, mp4: newMP4Processor(cfg)}
		backend := realMedia{d: d}
		item := &domain.JobItem{ID: "i1", AdamID: song.ID, BitDepth: 16, SampleRate: 44100}
		out := trackOutput{
			job:      domain.Job{ID: "j1"},
			item:     item,
			reporter: &recordingReporter{},
			song:     song,
			codec:    "alac",
			quality:  "16-bit/44.1 kHz",
			staged: stagedFile{
				path:       stagedPath,
				codec:      "alac",
				bitDepth:   16,
				sampleRate: 44100,
				inlineCheck: &inlineAudioCheck{
					codec:          "alac",
					verified:       true,
					sampleCount:    1,
					alacDamage:     alacDmg,
					alacBitDepth:   16,
					alacSampleRate: 44100,
				},
			},
			outPath:         outPath,
			labels:          enhancedOutputLabels,
			allowALACRepair: true,
		}
		if err := d.finalizeTrackOutput(context.Background(), backend, out, func(domain.ItemStatus, string, func(*domain.ItemProgress)) {}); err != nil {
			t.Fatalf("%s finalizeTrackOutput: %v", name, err)
		}
		return outPath
	}

	readM4AAlacBroken := func(t *testing.T, path string) (string, bool) {
		t.Helper()
		f, size := mustOpenTestFile(t, path)
		defer func() { _ = f.Close() }()
		tags, err := ammp4.ReadTags(f, size)
		if err != nil {
			t.Fatalf("ReadTags(%s): %v", path, err)
		}
		v, ok := tags.Custom[mp4ALACBrokenKey]
		return v, ok
	}

	readFLACAlacBroken := func(t *testing.T, path string) (string, bool) {
		t.Helper()
		f, size := mustOpenTestFile(t, path)
		defer func() { _ = f.Close() }()
		blocks, _, err := readFLACMetadataBlocks(f, size)
		if err != nil {
			t.Fatalf("readFLACMetadataBlocks(%s): %v", path, err)
		}
		for _, b := range blocks {
			if b.typ != flacBlockVorbisComment {
				continue
			}
			raw := make([]byte, b.payloadLen)
			if _, err := f.ReadAt(raw, b.payloadOff); err != nil {
				t.Fatal(err)
			}
			_, tags, err := parseVorbisCommentPayload(raw)
			if err != nil {
				t.Fatal(err)
			}
			for _, tag := range tags {
				if tag.Key == flacALACBrokenKey {
					return tag.Value, true
				}
			}
		}
		return "", false
	}

	// 1. Clean M4A & FLAC must NOT write AlacBroken / ALACBROKEN.
	cleanM4A := runCase(t, "clean-m4a", config.LosslessFormatALAC, nil, false)
	if v, ok := readM4AAlacBroken(t, cleanM4A); ok {
		t.Fatalf("clean M4A unexpectedly wrote AlacBroken=%q", v)
	}
	cleanFLAC := runCase(t, "clean-flac", config.LosslessFormatFLAC, nil, false)
	if v, ok := readFLACAlacBroken(t, cleanFLAC); ok {
		t.Fatalf("clean FLAC unexpectedly wrote ALACBROKEN=%q", v)
	}

	// 2. Damaged M4A writes exact camelCase ----:com.apple.iTunes:AlacBroken.
	dmgM4A := runCase(t, "damaged-m4a", config.LosslessFormatALAC, nil, true)
	valM4A, ok := readM4AAlacBroken(t, dmgM4A)
	if !ok {
		t.Fatal("damaged M4A missing AlacBroken custom tag")
	}
	for _, want := range []string{"result=damaged", "noEnd=0", "hidden=1", "format=16/44100", "bad=#0@0.000:hidden", "endTagRepair=on", "by=amdl"} {
		if !strings.Contains(valM4A, want) {
			t.Errorf("M4A AlacBroken = %q, missing %q", valM4A, want)
		}
	}

	// 3. M4A->FLAC migration preserves AlacBroken losslessly as ALACBROKEN.
	migrated, _, _, err := readMP4MetadataAsFLAC(dmgM4A)
	if err != nil {
		t.Fatalf("readMP4MetadataAsFLAC: %v", err)
	}
	var migratedVal string
	for _, tag := range migrated {
		if tag.Key == flacALACBrokenKey {
			migratedVal = tag.Value
		}
	}
	if migratedVal != valM4A {
		t.Fatalf("migrated ALACBROKEN = %q, want %q", migratedVal, valM4A)
	}

	// 4. Damaged FLAC writes ALACBROKEN Vorbis Comment.
	dmgFLAC := runCase(t, "damaged-flac", config.LosslessFormatFLAC, nil, true)
	valFLAC, ok := readFLACAlacBroken(t, dmgFLAC)
	if !ok {
		t.Fatal("damaged FLAC missing ALACBROKEN tag")
	}
	for _, want := range []string{"result=damaged", "hidden=1", "bad=#0@0.000:hidden", "by=amdl"} {
		if !strings.Contains(valFLAC, want) {
			t.Errorf("FLAC ALACBROKEN = %q, missing %q", valFLAC, want)
		}
	}

	// 5. disabled_tags: ["ALACBROKEN"] suppresses both M4A AlacBroken and FLAC ALACBROKEN.
	disabledM4A := runCase(t, "disabled-m4a", config.LosslessFormatALAC, []string{"ALACBROKEN"}, true)
	if v, ok := readM4AAlacBroken(t, disabledM4A); ok {
		t.Fatalf("disabled M4A unexpectedly wrote AlacBroken=%q", v)
	}
	disabledFLAC := runCase(t, "disabled-flac", config.LosslessFormatFLAC, []string{"ALACBROKEN"}, true)
	if v, ok := readFLACAlacBroken(t, disabledFLAC); ok {
		t.Fatalf("disabled FLAC unexpectedly wrote ALACBROKEN=%q", v)
	}
}

func buildCleanEscapeALACPacket16(samples int, pcm [][]int32) []byte {
	// 23-bit CPE header (notCompressed=1) + samples*2*16 bits PCM + 3-bit TYPE_END (0b111) + 6 zero pad bits.
	totalBits := 23 + samples*2*16 + 3
	pkt := make([]byte, (totalBits+7)/8)
	pkt[0] = 0x20 // CPE element
	pkt[2] = 0x02 // notCompressed=1 (bit 22)
	bitPos := 23
	writeBits := func(val uint32, n int) {
		for i := n - 1; i >= 0; i-- {
			if (val>>uint(i))&1 != 0 {
				pkt[bitPos>>3] |= 1 << uint(7-(bitPos&7))
			}
			bitPos++
		}
	}
	for i := 0; i < samples; i++ {
		l := uint32(uint16(int16(pcm[0][i])))
		r := uint32(uint16(int16(pcm[1][i])))
		writeBits(l, 16)
		writeBits(r, 16)
	}
	writeBits(0b111, 3)
	return pkt
}

func buildMinimalSingleTrackALACMP4(frameLen uint32, bitDepth, channels uint8, sampleRate uint32, packets [][]byte) []byte {
	ftyp := mp4Box("ftyp", append([]byte("M4A \x00\x00\x00\x00M4A "), []byte("mp42")...))
	var mdatBody []byte
	for _, p := range packets {
		mdatBody = append(mdatBody, p...)
	}
	mdat := mp4Box("mdat", mdatBody)
	chunkOffset := uint32(len(ftyp) + 8)

	cookie := make([]byte, 28)
	copy(cookie[4:8], u32(frameLen))
	cookie[9] = bitDepth
	cookie[10] = 40
	cookie[11] = 10
	cookie[12] = 14
	cookie[13] = channels
	cookie[14] = 0
	cookie[15] = 255
	copy(cookie[24:28], u32(sampleRate))

	entryPayload := make([]byte, 28)
	entryPayload[16] = 0
	entryPayload[17] = channels
	entryPayload[18] = 0
	entryPayload[19] = bitDepth
	entryPayload[24] = byte(sampleRate >> 8)
	entryPayload[25] = byte(sampleRate)
	entryPayload = append(entryPayload, mp4Box("alac", cookie)...)
	entry := mp4Box("alac", entryPayload)

	stsd := mp4Box("stsd", append(fullBoxHeader(), append(u32(1), entry...)...))
	stts := mp4Box("stts", append(fullBoxHeader(), append(u32(1), append(u32(uint32(len(packets))), u32(frameLen)...)...)...))
	stszBody := append(fullBoxHeader(), append(u32(0), u32(uint32(len(packets)))...)...)
	for _, p := range packets {
		stszBody = append(stszBody, u32(uint32(len(p)))...)
	}
	stsz := mp4Box("stsz", stszBody)
	stsc := mp4Box("stsc", append(fullBoxHeader(), append(u32(1), append(u32(1), append(u32(uint32(len(packets))), u32(1)...)...)...)...))
	stco := mp4Box("stco", append(fullBoxHeader(), append(u32(1), u32(chunkOffset)...)...))
	stbl := mp4Box("stbl", bytes.Join([][]byte{stsd, stts, stsz, stsc, stco}, nil))
	dref := mp4Box("dref", append(fullBoxHeader(), append(u32(1), mp4Box("url ", []byte{0, 0, 0, 1})...)...))
	dinf := mp4Box("dinf", dref)
	minf := mp4Box("minf", bytes.Join([][]byte{mp4Box("smhd", make([]byte, 8)), dinf, stbl}, nil))
	hdlr := mp4Box("hdlr", append(fullBoxHeader(), append(u32(0), append([]byte("soun"), make([]byte, 12)...)...)...))
	mdhdPayload := make([]byte, 24)
	copy(mdhdPayload[12:16], u32(sampleRate))
	copy(mdhdPayload[16:20], u32(uint32(len(packets))*frameLen))
	mdhd := mp4Box("mdhd", mdhdPayload)
	mdia := mp4Box("mdia", bytes.Join([][]byte{mdhd, hdlr, minf}, nil))
	tkhdPayload := make([]byte, 84)
	tkhdPayload[3] = 3
	copy(tkhdPayload[12:16], u32(1))
	copy(tkhdPayload[20:24], u32(uint32(len(packets))*frameLen))
	tkhd := mp4Box("tkhd", tkhdPayload)
	trak := mp4Box("trak", append(tkhd, mdia...))
	mvhdPayload := make([]byte, 100)
	copy(mvhdPayload[12:16], u32(sampleRate))
	copy(mvhdPayload[16:20], u32(uint32(len(packets))*frameLen))
	copy(mvhdPayload[96:100], u32(2))
	mvhd := mp4Box("mvhd", mvhdPayload)
	moov := mp4Box("moov", append(mvhd, trak...))

	return bytes.Join([][]byte{ftyp, mdat, moov}, nil)
}

// TestThirdPartyAlacBrokenInterop exercises real third-party tools (ffmpeg,
// ffprobe, flac, metaflac) on AMDL's AlacBroken (M4A) and ALACBROKEN (FLAC)
// tags, verifying readability, zero audio-payload shift on bidirectional edits,
// preservation of third-party metadata, and clean audio decoding.
func TestThirdPartyAlacBrokenInterop(t *testing.T) {
	t.Parallel()
	ffmpegBin, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed")
	}
	ffprobeBin, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe not installed")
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
	wavPath := filepath.Join(dir, "tone.wav")
	m4aPath := filepath.Join(dir, "track.m4a")
	pcm := synthFLACTestPCM(8192, 2, 16)
	if err := writeFLACTestWAV(wavPath, 44100, 2, 16, pcm); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(ffmpegBin, "-v", "error", "-y", "-i", wavPath, "-c:a", "alac", m4aPath).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg alac: %v (%s)", err, out)
	}

	// Write AlacBroken via AMDL's MP4Processor (producing head faststart + padding).
	alacBrokenVal := "result=damaged; noEnd=1; hidden=1; oversize=0; frames=2; escapes=2; format=16/44100; bad=#0@0.000:noEnd,#1@0.093:hidden; endTagRepair=on; checked=2026-12-15T20:55:00Z; by=amdl"
	cfg := config.Default()
	cfg.Download.EmbedCover = false
	song := applemusic.Song{ID: "42", Name: "Interop ALAC", ArtistName: "Artist", AlbumName: "Album"}
	if err := newMP4Processor(cfg).writeMetadataWithExtras(context.Background(), m4aPath, song, "[00:00.00]Init", nil, replayGainTags{}, alacBrokenVal); err != nil {
		t.Fatalf("writeMetadataWithExtras: %v", err)
	}

	// 1. ffprobe must read AlacBroken and ffmpeg must decode the M4A cleanly.
	probeOut, err := exec.Command(ffprobeBin, "-v", "error", "-show_entries", "format_tags", "-of", "default=noprint_wrappers=1", m4aPath).CombinedOutput()
	if err != nil {
		t.Fatalf("ffprobe m4a: %v (%s)", err, probeOut)
	}
	if !strings.Contains(string(probeOut), alacBrokenVal) {
		t.Fatalf("ffprobe m4a format_tags missing AlacBroken value:\n%s", probeOut)
	}
	if out, err := exec.Command(ffmpegBin, "-v", "error", "-i", m4aPath, "-f", "null", "-").CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg decode m4a: %v (%s)", err, out)
	}

	// 2. Record mdat offset, update lyrics in place, verify 0 mdat shift and AlacBroken preserved.
	mdatOff := func(p string) int64 {
		f, size := mustOpenTestFile(t, p)
		defer func() { _ = f.Close() }()
		layout, err := ammp4.InspectMP4Layout(f, size)
		if err != nil || len(layout.Mdats) == 0 {
			t.Fatalf("InspectMP4Layout(%s): %v", p, err)
		}
		return layout.Mdats[0].Start
	}
	mdat0 := mdatOff(m4aPath)
	if err := writeMP4LyricsWithLimit(context.Background(), m4aPath, "[00:00.00]Updated", nil); err != nil {
		t.Fatalf("writeMP4LyricsWithLimit: %v", err)
	}
	if mdat1 := mdatOff(m4aPath); mdat1 != mdat0 {
		t.Fatalf("in-place lyrics update shifted mdat: %d -> %d", mdat0, mdat1)
	}
	f, size := mustOpenTestFile(t, m4aPath)
	afterMP4, err := ammp4.ReadTags(f, size)
	_ = f.Close()
	if err != nil || afterMP4.Custom[mp4ALACBrokenKey] != alacBrokenVal {
		t.Fatalf("after lyrics rewrite: AlacBroken=%q (err=%v), want %q", afterMP4.Custom[mp4ALACBrokenKey], err, alacBrokenVal)
	}

	// 3. Migrate M4A -> FLAC: AlacBroken must land as Vorbis Comment ALACBROKEN.
	res, err := MigrateALACToFLAC(context.Background(), m4aPath, ALACToFLACMigrateOptions{
		CompressionLevel: 5,
		CoverMode:        FLACCoverModeAllJPEG,
	})
	if err != nil || !res.Migrated {
		t.Fatalf("MigrateALACToFLAC = (%+v, %v)", res, err)
	}
	flacPath := filepath.Join(dir, "track.flac")
	if out, err := exec.Command(flacBin, "-t", "--silent", flacPath).CombinedOutput(); err != nil {
		t.Fatalf("flac -t: %v (%s)", err, out)
	}

	flacAudioOff := func(p string) int64 {
		f, sz := mustOpenTestFile(t, p)
		defer func() { _ = f.Close() }()
		_, off, err := readFLACMetadataBlocks(f, sz)
		if err != nil {
			t.Fatal(err)
		}
		return off
	}
	off0 := flacAudioOff(flacPath)

	// 4. Third-party metaflac writes COMMENT -> 0 audio shift; AMDL rewrites lyrics -> 0 audio shift; both COMMENT and ALACBROKEN survive!
	if out, err := exec.Command(metaflacBin, "--set-tag=COMMENT=third-party-note", flacPath).CombinedOutput(); err != nil {
		t.Fatalf("metaflac edit: %v (%s)", err, out)
	}
	if off1 := flacAudioOff(flacPath); off1 != off0 {
		t.Fatalf("metaflac shifted FLAC audio frames: %d -> %d", off0, off1)
	}
	if err := rewriteFLACLyrics(context.Background(), flacPath, "[00:00.00]FLAC Updated", nil); err != nil {
		t.Fatalf("rewriteFLACLyrics: %v", err)
	}
	if off2 := flacAudioOff(flacPath); off2 != off0 {
		t.Fatalf("rewriteFLACLyrics shifted FLAC audio frames: %d -> %d", off0, off2)
	}
	exported, err := exec.Command(metaflacBin, "--export-tags-to=-", flacPath).Output()
	if err != nil {
		t.Fatalf("metaflac export: %v", err)
	}
	exportedStr := string(exported)
	for _, want := range []string{
		"ALACBROKEN=" + alacBrokenVal,
		"COMMENT=third-party-note",
		"LYRICS=[00:00.00]FLAC Updated",
	} {
		if !strings.Contains(exportedStr, want) {
			t.Errorf("FLAC tags missing %q:\n%s", want, exportedStr)
		}
	}
	if out, err := exec.Command(flacBin, "-t", "--silent", flacPath).CombinedOutput(); err != nil {
		t.Fatalf("flac -t after roundtrip: %v (%s)", err, out)
	}
}

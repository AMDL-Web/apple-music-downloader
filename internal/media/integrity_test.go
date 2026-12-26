package media

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"amdl/internal/applemusic"
	"amdl/internal/config"
	"amdl/internal/domain"
	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
)

// quickTestALAC writes a 24-bit stereo ALAC file of 12 seconds, long enough
// that its middle packet lies outside the five seconds quick mode decodes at
// each end. Noise keeps every packet compressed rather than verbatim.
func quickTestALAC(t *testing.T) string {
	return quickTestALACOf(t, 12)
}

func quickTestALACOf(t *testing.T, seconds int) string {
	t.Helper()
	sec := strconv.Itoa(seconds)
	return writeCachedFFmpegFixture(t, "quick-alac-"+sec, "flat.m4a",
		"-nostdin", "-y", "-v", "error",
		"-f", "lavfi", "-i", "anoisesrc=d="+sec+":a=0.3:r=48000",
		"-ac", "2", "-sample_fmt", "s32p", "-c:a", "alac")
}

// breakMiddleALACTerminator clears the END element of the file's middle
// packet, the defect repairALACTerminators exists for, and returns the packet
// index.
func breakMiddleALACTerminator(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	layout, err := ammp4.InspectMP4Layout(bytes.NewReader(data), int64(len(data)))
	if err != nil || len(layout.Tracks) != 1 || layout.Tracks[0].ALAC == nil {
		t.Fatalf("ALAC tracks = %d, err %v", len(layout.Tracks), err)
	}
	track := layout.Tracks[0]
	index := len(track.Samples) / 2
	loc := track.Samples[index]
	packet := data[loc.Offset : loc.Offset+int64(loc.Size)]
	bodyEnd := ammp4.FindALACBodyEndBit(packet, *track.ALAC)
	if bodyEnd < 0 || !ammp4.HasALACEndTag(packet, bodyEnd) {
		t.Fatalf("packet %d has no END element to break (body end %d)", index, bodyEnd)
	}
	for bit := bodyEnd; bit < bodyEnd+3; bit++ {
		packet[bit/8] &^= 1 << uint(7-bit%8)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return index
}

func quickTestProcessor() *MP4Processor {
	return newMP4Processor(config.Default())
}

// Pure-Go integrity must catch the one defect the gate is known to have caught in a
// real library: a single ALAC packet without its END element, away from the
// ends of the track. The packet scan catches it, and the repaired file passes
// both pure-Go integrity and external golden ffmpeg decoding.
func TestQuickIntegrityCatchesABrokenALACTerminatorMidTrack(t *testing.T) {
	t.Parallel()
	path := quickTestALAC(t)
	p := quickTestProcessor()
	ctx := context.Background()
	if err := p.checkIntegrityQuick(ctx, path); err != nil {
		t.Fatalf("quick check of a clean file: %v", err)
	}
	if err := ffmpegDecodeVerify(ctx, path); err != nil {
		t.Fatalf("golden ffmpeg decode of a clean file: %v", err)
	}
	clean, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	index := breakMiddleALACTerminator(t, path)
	if err := ffmpegDecodeVerify(ctx, path); err == nil {
		t.Fatal("golden ffmpeg decode passed a packet without its END element")
	}
	err = p.checkIntegrityQuick(ctx, path)
	if err == nil || !strings.Contains(err.Error(), "lack a clean END element") {
		t.Fatalf("quick check of packet %d without END = %v, want the terminator error", index, err)
	}

	broken, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	repaired, patched, err := repairALACTerminators(broken)
	if err != nil || patched != 1 {
		t.Fatalf("repair patched %d packets (err %v), want 1", patched, err)
	}
	if !bytes.Equal(repaired, clean) {
		t.Fatal("repaired file differs from the clean original")
	}
}

// A track shorter than the decoded windows (an interlude) passes: seeking
// 5 seconds before the end of a 2-second file decodes it from the start.
func TestQuickIntegrityPassesATrackShorterThanTheWindows(t *testing.T) {
	t.Parallel()
	path := quickTestALACOf(t, 2)
	if err := quickTestProcessor().checkIntegrityQuick(context.Background(), path); err != nil {
		t.Fatalf("quick check of a 2-second track: %v", err)
	}
}

// Through finalizeTrackOutput, a quick-mode failure on an ALAC track takes the
// same repair path as a full-mode failure: one alac_repaired event, then a
// verified, committed track.
func TestQuickIntegrityRunsTheALACRepair(t *testing.T) {
	t.Parallel()
	path := quickTestALAC(t)
	breakMiddleALACTerminator(t, path)
	cfg := config.Default()
	cfg.Download.CheckIntegrity = true
	d := newTestDownloader(&Downloader{cfg: cfg})
	reporter := &recordingReporter{}
	item := &domain.JobItem{ID: "item-1", JobID: "job-1"}
	out := filepath.Join(t.TempDir(), "Album", "01. Song.m4a")
	err := d.finalizeTrackOutput(context.Background(), sidecarOnlyMedia{realMedia{d: d}}, trackOutput{
		job: domain.Job{ID: "job-1"}, item: item, reporter: reporter, song: applemusic.Song{Name: "Song"}, codec: "alac",
		staged: stagedFile{path: path}, outPath: out, labels: enhancedOutputLabels, allowALACRepair: true,
	}, func(_ domain.ItemStatus, _ string, mutate func(*domain.ItemProgress)) {
		if mutate != nil {
			mutate(&item.Progress)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	repairs := 0
	for _, ev := range reporter.events {
		if ev.Type == domain.EventALACRepaired {
			repairs++
		}
	}
	if repairs != 1 || !item.Progress.Verified || item.Status != domain.ItemCompleted {
		t.Fatalf("repairs = %d, verified = %v, status = %s; want one repair and a verified, completed item",
			repairs, item.Progress.Verified, item.Status)
	}
}

// A file cut short, so its last samples point past the end, fails quick mode
// before ffmpeg runs.
func TestQuickIntegrityRejectsATruncatedFile(t *testing.T) {
	t.Parallel()
	path := quickTestALAC(t)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// ffmpeg writes moov after mdat; shrink mdat's declared size as a writer
	// that stopped early would leave it, so the sample table overruns it.
	mdat := bytes.Index(data, []byte("mdat")) - 4
	if mdat < 0 {
		t.Fatal("no mdat box")
	}
	size := binary.BigEndian.Uint32(data[mdat:])
	binary.BigEndian.PutUint32(data[mdat:], size-4096)
	moovAt := mdat + int(size)
	// Keep the boxes contiguous: drop the bytes mdat no longer covers.
	data = append(data[:moovAt-4096:moovAt-4096], data[moovAt:]...)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	err = quickTestProcessor().checkIntegrityQuick(context.Background(), path)
	if err == nil || (!strings.Contains(err.Error(), "outside the media data") && !strings.Contains(err.Error(), "exceeds file size")) {
		t.Fatalf("quick check of a truncated mdat = %v, want the sample layout error", err)
	}

	// A file missing its tail entirely fails on the box walk.
	cut := filepath.Join(t.TempDir(), "cut.m4a")
	if err := os.WriteFile(cut, data[:len(data)-100], 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkSampleLayout(context.Background(), cut); err == nil {
		t.Fatal("quick check passed a file cut short")
	}
}

// quickTestAAC writes a stereo AAC-LC file of the given length. Noise keeps
// every packet full-sized.
func quickTestAAC(t *testing.T, seconds int) string {
	t.Helper()
	sec := strconv.Itoa(seconds)
	return writeCachedFFmpegFixture(t, "quick-aac-"+sec, "lossy.m4a",
		"-nostdin", "-y", "-v", "error",
		"-f", "lavfi", "-i", "anoisesrc=d="+sec+":a=0.3:r=44100",
		"-ac", "2", "-c:a", "aac", "-b:a", "128k")
}

// quickFixture is a generated file read into memory with the places tests
// damage: the moov box and the audio packets' locations.
type quickFixture struct {
	path string
	data []byte
	moov ammp4.BoxRange
	locs []ammp4.SampleLocation
}

func loadQuickFixture(t *testing.T, path string) *quickFixture {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	layout, err := ammp4.InspectMP4Layout(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	if len(layout.Tracks) != 1 {
		t.Fatalf("sound tracks = %d", len(layout.Tracks))
	}
	locs := layout.Tracks[0].Samples
	if len(locs) < 20 {
		t.Fatalf("packets = %d", len(locs))
	}
	return &quickFixture{path: path, data: data, moov: layout.Moov, locs: locs}
}

// save writes the fixture's (possibly damaged) bytes to a new file and
// returns its path.
func (f *quickFixture) save(t *testing.T, data []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "damaged.m4a")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// atom returns the offset in the file of the nth (0-based) occurrence of a
// four-character box type inside the moov box.
func (f *quickFixture) atom(t *testing.T, typ string, nth int) int {
	t.Helper()
	moov := f.data[f.moov.Start:f.moov.End]
	from := 0
	for {
		i := bytes.Index(moov[from:], []byte(typ))
		if i < 0 {
			t.Fatalf("no %q box #%d in moov", typ, nth)
		}
		if nth == 0 {
			return int(f.moov.Start) + from + i
		}
		nth--
		from += i + len(typ)
	}
}

// damaged returns a copy of the file's bytes after apply edits them.
func (f *quickFixture) damaged(apply func(data []byte)) []byte {
	data := append([]byte(nil), f.data...)
	apply(data)
	return data
}

// garble overwrites a packet with bytes ffmpeg's decoders reject.
func garble(data []byte, loc ammp4.SampleLocation) {
	for i := 0; i < loc.Size; i++ {
		data[loc.Offset+int64(i)] = 0xFF
	}
}

func boxHeader(typ string, size uint32) []byte {
	h := make([]byte, 8)
	binary.BigEndian.PutUint32(h, size)
	copy(h[4:], typ)
	return h
}

// Every way a sample table can disagree with the file fails quick mode with an
// error naming the defect, before ffmpeg is asked to decode anything.
func TestQuickIntegrityRejectsADamagedSampleTable(t *testing.T) {
	t.Parallel()
	f := loadQuickFixture(t, quickTestALACOf(t, 2))
	p := quickTestProcessor()
	put32 := func(data []byte, at int, v uint32) { binary.BigEndian.PutUint32(data[at:], v) }
	cases := []struct {
		name  string
		apply func(data []byte)
		want  string
	}{
		{"no audio track", func(d []byte) { copy(d[f.atom(t, "soun", 0):], "vide") }, "no audio track"},
		{"stsz missing", func(d []byte) { copy(d[f.atom(t, "stsz", 0):], "free") }, "alac sample table: stsz atom missing"},
		{"stsc missing", func(d []byte) { copy(d[f.atom(t, "stsc", 0):], "free") }, "alac sample table: stsc atom missing"},
		{"stco missing", func(d []byte) { copy(d[f.atom(t, "stco", 0):], "free") }, "alac sample table: stco/co64 atom missing"},
		{"stsz lists no samples", func(d []byte) { put32(d, f.atom(t, "stsz", 0)+12, 0) }, "lists 0 samples"},
		{"chunks place no samples", func(d []byte) { put32(d, f.atom(t, "stco", 0)+8, 0) }, "its chunks place 0"},
		{"stsz count beyond its table", func(d []byte) { put32(d, f.atom(t, "stsz", 0)+12, uint32(len(f.locs)*50)) }, "stsz sample table truncated"},
		{"ALAC config missing", func(d []byte) { copy(d[f.atom(t, "alac", 1):], "free") }, "missing ALAC config atom"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := f.save(t, f.damaged(tc.apply))
			err := p.checkIntegrityQuick(context.Background(), path)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("quick check = %v, want an error containing %q", err, tc.want)
			}
		})
	}
}

// The box walk fails a file whose top-level structure is damaged, and accepts
// the legal shapes ffmpeg and other muxers write: a box running to the end of
// the file (size 0), 64-bit box sizes, even on moov itself.
func TestQuickIntegrityWalksTopLevelBoxes(t *testing.T) {
	t.Parallel()
	f := loadQuickFixture(t, quickTestALACOf(t, 2))
	p := quickTestProcessor()
	// Every case below relies on moov being the last top-level box of the
	// fixture: boxes are appended after it, and cutting at moov.start drops it.
	large := func(typ string, payload int) []byte {
		b := boxHeader(typ, 1)
		b = binary.BigEndian.AppendUint64(b, uint64(16+payload))
		return append(b, make([]byte, payload)...)
	}
	appended := func(extra []byte) func([]byte) []byte {
		return func(d []byte) []byte { return append(d, extra...) }
	}
	cases := []struct {
		name  string
		build func(data []byte) []byte
		want  string // empty: the file passes
	}{
		{"stray bytes after the last box", appended([]byte{1, 2, 3}), "stray bytes"},
		{"box smaller than its header", appended(boxHeader("junk", 4)), `box "junk"`},
		{"64-bit size header cut short", appended(boxHeader("junk", 1)), "cut short"},
		{"64-bit size beyond the file", appended(append(boxHeader("junk", 1), binary.BigEndian.AppendUint64(nil, 1<<40)...)), "runs past the end"},
		{"box beyond the file", appended(boxHeader("junk", 1<<20)), "runs past the end"},
		{"no moov box", func(d []byte) []byte { return d[:f.moov.Start] }, "no moov box"},
		{"empty file", func([]byte) []byte { return nil }, "no moov box"},
		{"box running to the end of the file", appended(append(boxHeader("free", 0), make([]byte, 10)...)), ""},
		{"64-bit sized box", appended(large("free", 4)), ""},
		{"moov with a 64-bit size", func(d []byte) []byte {
			head := binary.BigEndian.AppendUint64(boxHeader("moov", 1), uint64(f.moov.End-f.moov.Start)+8)
			return append(append(append([]byte(nil), d[:f.moov.Start]...), head...), d[f.moov.Body:]...)
		}, ""},
		{"moov running to the end of the file", func(d []byte) []byte {
			binary.BigEndian.PutUint32(d[f.moov.Start:], 0)
			return d
		}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := f.save(t, tc.build(append([]byte(nil), f.data...)))
			err := p.checkIntegrityQuick(context.Background(), path)
			switch {
			case tc.want == "" && err != nil:
				t.Fatalf("quick check = %v, want a pass", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Fatalf("quick check = %v, want an error containing %q", err, tc.want)
			}
		})
	}
}

// A packet whose first element tag the packet scan does not support cannot be parsed.
// It sits away from the ends, so only the packet scan sees it, and the error
// says which packet.
func TestQuickIntegrityRejectsAnUnparsableALACPacket(t *testing.T) {
	t.Parallel()
	f := loadQuickFixture(t, quickTestALAC(t))
	index := len(f.locs) / 2
	loc := f.locs[index]
	path := f.save(t, f.damaged(func(d []byte) { d[loc.Offset] = d[loc.Offset]&0x1f | 0xA0 }))
	p := quickTestProcessor()
	err := p.checkIntegrityQuick(context.Background(), path)
	want := "ALAC packet " + strconv.Itoa(index+1) + " of " + strconv.Itoa(len(f.locs)) + " does not parse"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("quick check = %v, want %q", err, want)
	}
}

// Several packets without their END element are counted, and the first is named.
func TestQuickIntegrityCountsUnterminatedALACPackets(t *testing.T) {
	t.Parallel()
	f := loadQuickFixture(t, quickTestALAC(t))
	layout, err := ammp4.InspectMP4Layout(bytes.NewReader(f.data), int64(len(f.data)))
	if err != nil || len(layout.Tracks) != 1 || layout.Tracks[0].ALAC == nil {
		t.Fatalf("ALAC tracks = %d, err %v", len(layout.Tracks), err)
	}
	params := *layout.Tracks[0].ALAC
	first := len(f.locs) / 2
	path := f.save(t, f.damaged(func(d []byte) {
		for _, index := range []int{first, first + 3, first + 9} {
			loc := f.locs[index]
			packet := d[loc.Offset : loc.Offset+int64(loc.Size)]
			bodyEnd := ammp4.FindALACBodyEndBit(packet, params)
			for bit := bodyEnd; bit < bodyEnd+3; bit++ {
				packet[bit/8] &^= 1 << uint(7-bit%8)
			}
		}
	}))
	err = quickTestProcessor().checkIntegrityQuick(context.Background(), path)
	want := "3 ALAC packets of " + strconv.Itoa(len(f.locs)) + " lack a clean END element (first: packet " + strconv.Itoa(first+1) + ")"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("quick check = %v, want %q", err, want)
	}
}

// A cancelled context stops the quick check immediately without passing.
func TestQuickIntegrityStopsWhenCancelled(t *testing.T) {
	t.Parallel()
	alacPath := quickTestALACOf(t, 2)
	aacPath := quickTestAAC(t, 2)
	p := quickTestProcessor()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := p.checkIntegrityQuick(ctx, alacPath); !errors.Is(err, context.Canceled) {
		t.Fatalf("quick check (ALAC) with a cancelled context = %v, want context.Canceled", err)
	}
	if err := p.checkIntegrityQuick(ctx, aacPath); !errors.Is(err, context.Canceled) {
		t.Fatalf("quick check (AAC) with a cancelled context = %v, want context.Canceled", err)
	}
}

// A lossy AAC track is scanned end-to-end in pure Go without ffmpeg, catching
// garbled packets at the start, middle, and end alike.
func TestQuickIntegrityOnALossyTrack(t *testing.T) {
	t.Parallel()
	f := loadQuickFixture(t, quickTestAAC(t, 3))
	p := quickTestProcessor()
	ctx := context.Background()
	if err := p.checkIntegrityQuick(ctx, f.path); err != nil {
		t.Fatalf("quick check of a clean AAC track without ffmpeg: %v", err)
	}
	if err := ffmpegDecodeVerify(ctx, f.path); err != nil {
		t.Fatalf("golden ffmpeg decode of a clean AAC track: %v", err)
	}
	damageRange := func(from, to int) string {
		return f.save(t, f.damaged(func(d []byte) {
			for _, loc := range f.locs[from:to] {
				garble(d, loc)
			}
		}))
	}
	mid := len(f.locs) / 2
	for _, tc := range []struct {
		name string
		path string
	}{
		{"start", damageRange(0, 20)},
		{"middle", damageRange(mid-10, mid+10)},
		{"end", damageRange(len(f.locs)-20, len(f.locs))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if err := ffmpegDecodeVerify(ctx, tc.path); err == nil {
				t.Fatal("golden ffmpeg decode passed the damaged track; the fixture does not damage what ffmpeg reports")
			}
			err := p.checkIntegrityQuick(ctx, tc.path)
			if err == nil || !strings.Contains(err.Error(), "mp4a packet") {
				t.Fatalf("quick check of damage at the %s = %v, want mp4a packet error", tc.name, err)
			}
		})
	}
}

func finalizeRealFile(t *testing.T, staged string, allowRepair bool) (*domain.JobItem, *recordingReporter, string, error) {
	t.Helper()
	cfg := config.Default()
	cfg.Download.CheckIntegrity = true
	d := newTestDownloader(&Downloader{cfg: cfg})
	reporter := &recordingReporter{}
	item := &domain.JobItem{ID: "item-1", JobID: "job-1"}
	out := filepath.Join(t.TempDir(), "Album", "01. Song.m4a")
	err := d.finalizeTrackOutput(context.Background(), sidecarOnlyMedia{realMedia{d: d}}, trackOutput{
		job: domain.Job{ID: "job-1"}, item: item, reporter: reporter, song: applemusic.Song{Name: "Song"}, codec: "alac",
		staged: stagedFile{path: staged}, outPath: out, labels: enhancedOutputLabels, allowALACRepair: allowRepair,
	}, func(_ domain.ItemStatus, _ string, mutate func(*domain.ItemProgress)) {
		if mutate != nil {
			mutate(&item.Progress)
		}
	})
	return item, reporter, out, err
}

// With the repair unavailable, a real corrupt file fails the track with the
// pure-Go integrity error and writes no output.
func TestQuickFailureOnARealCorruptFileFailsTheTrack(t *testing.T) {
	t.Parallel()
	path := quickTestALAC(t)
	breakMiddleALACTerminator(t, path)
	item, _, out, err := finalizeRealFile(t, path, false)
	if err == nil || !strings.Contains(err.Error(), "lack a clean END element") {
		t.Fatalf("finalize = %v, want the quick check's terminator error", err)
	}
	if item.Progress.Verified || item.Status == domain.ItemCompleted {
		t.Fatalf("verified = %v, status = %s; a corrupt track must not complete", item.Progress.Verified, item.Status)
	}
	if _, err := os.Stat(out); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("output after a failed check: stat err = %v, want not-exist", err)
	}
}
func eventsOfType(reporter *recordingReporter, typ domain.EventType) []domain.Event {
	var out []domain.Event
	for _, ev := range reporter.events {
		if ev.Type == typ {
			out = append(out, ev)
		}
	}
	return out
}

// Non-inline disk-readback path must detect and normalize FFmpeg-invisible
// damaged ALAC escape frames (TYPE_END=111 with non-zero trailing pad bits)
// and persist ALACDamage + emit EventALACRepaired.
func TestNonInlineInvisibleDamagedEscapeFrameCaughtAndNormalized(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}
	// Build a real playable 16-bit 44.1k stereo ALAC M4A with uncompressed escape frames.
	tmp := t.TempDir()
	staged := filepath.Join(tmp, "escape.m4a")
	cmd := exec.Command("ffmpeg",
		"-nostdin", "-y", "-v", "error",
		"-f", "lavfi", "-i", "anoisesrc=d=0.5:c=white:a=0.6:r=44100",
		"-ac", "2", "-c:a", "alac", "-compression_level", "0", "-sample_fmt", "s16p",
		staged,
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg escape fixture: %v: %s", err, out)
	}
	raw, err := os.ReadFile(staged)
	if err != nil {
		t.Fatal(err)
	}
	layout, err := ammp4.InspectMP4Layout(bytes.NewReader(raw), int64(len(raw)))
	if err != nil || len(layout.Tracks) == 0 || layout.Tracks[0].ALAC == nil {
		t.Fatalf("InspectMP4Layout = %v", err)
	}
	tr := layout.Tracks[0]
	// Dirty the trailing 6 pad bits of packet 1 while keeping TYPE_END=111 (0xC0 -> 0xFD),
	// reproducing an FFmpeg-invisible damaged escape frame.
	loc := tr.Samples[0]
	pkt := raw[loc.Offset : loc.Offset+int64(loc.Size)]
	if st := ammp4.InspectALACPacket(pkt, *tr.ALAC); !st.IsEscape || !st.CleanTerminator() {
		t.Fatalf("fixture packet 1 not a clean escape frame: %+v", st)
	}
	pkt[len(pkt)-1] |= 0x3D // keep top 2 END bits (11), dirty bottom 6 pad bits -> 0xFD
	if err := os.WriteFile(staged, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	cfg.Download.CheckIntegrity = true
	cfg.Download.EmbedCover = false
	d := newTestDownloader(&Downloader{cfg: cfg, mp4: newMP4Processor(cfg)})
	reporter := &recordingReporter{}
	item := &domain.JobItem{ID: "item-inv", JobID: "job-inv", Index: 1, Codec: "alac", SampleRate: 44100}
	outPath := filepath.Join(tmp, "out", "01. Escape.m4a")
	if err := d.finalizeTrackOutput(context.Background(), sidecarOnlyMedia{realMedia{d: d}}, trackOutput{
		job: domain.Job{ID: "job-inv"}, item: item, reporter: reporter,
		song: applemusic.Song{ID: "1", Name: "Escape"}, codec: "alac", quality: "16-bit/44.1 kHz",
		staged: stagedFile{path: staged}, outPath: outPath,
		labels: enhancedOutputLabels, allowALACRepair: true,
	}, func(_ domain.ItemStatus, _ string, mutate func(*domain.ItemProgress)) {
		if mutate != nil {
			mutate(&item.Progress)
		}
	}); err != nil {
		t.Fatalf("finalizeTrackOutput: %v", err)
	}
	if item.ALACDamage == nil || item.ALACDamage.DamagedEscapeFrames != 1 || item.ALACDamage.InvisibleDamagedFrames != 1 {
		t.Fatalf("item.ALACDamage = %+v, want damaged=1 invisible=1", item.ALACDamage)
	}
	if n := len(eventsOfType(reporter, domain.EventALACRepaired)); n != 1 {
		t.Fatalf("alac_repaired events = %d, want 1", n)
	}
	if err := ammp4.VerifyMP4FileLayout(context.Background(), outPath); err != nil {
		t.Fatalf("final file failed strict VerifyMP4FileLayout: %v", err)
	}
}

// A stale ALACDamage from an earlier failed ALAC attempt must never survive
// into a subsequent non-ALAC (e.g. AAC) finalizeTrackOutput.
func TestFinalizeTrackOutputClearsStaleALACDamageForFallbackCodec(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	cfg.Download.CheckIntegrity = false
	d := newTestDownloader(&Downloader{cfg: cfg})
	staged := filepath.Join(t.TempDir(), "aac.m4a")
	if err := os.WriteFile(staged, []byte("aac"), 0o600); err != nil {
		t.Fatal(err)
	}
	item := &domain.JobItem{
		ID: "item-1", JobID: "job-1", Codec: "aac",
		ALACDamage: &domain.ALACDamage{PatchedPackets: 2, DamagedEscapeFrames: 2},
	}
	if err := d.finalizeTrackOutput(context.Background(), sidecarOnlyMedia{realMedia{d: d}}, trackOutput{
		job: domain.Job{ID: "job-1"}, item: item, reporter: &recordingReporter{},
		song: applemusic.Song{Name: "Song"}, codec: "aac",
		staged: stagedFile{path: staged}, outPath: filepath.Join(t.TempDir(), "01. Song.m4a"),
		labels: enhancedOutputLabels, allowALACRepair: false,
	}, func(domain.ItemStatus, string, func(*domain.ItemProgress)) {}); err != nil {
		t.Fatalf("finalizeTrackOutput: %v", err)
	}
	if item.ALACDamage != nil {
		t.Fatalf("item.ALACDamage = %+v, want nil after AAC fallback", item.ALACDamage)
	}
}

func TestVerifyVideoSampleTableStrictSTSCValidation(t *testing.T) {
	t.Parallel()

	mdats := []ammp4.BoxRange{{Start: 0, Body: 8, End: 1 << 20}}
	buildSTBL := func(constSize uint32, sampleSizes []uint32, chunkOffsets []uint32, runs [][3]uint32) []byte {
		var stszBody []byte
		if constSize > 0 {
			stszBody = make([]byte, 8)
			binary.BigEndian.PutUint32(stszBody[0:4], constSize)
			binary.BigEndian.PutUint32(stszBody[4:8], uint32(len(sampleSizes)))
		} else {
			stszBody = make([]byte, 8+len(sampleSizes)*4)
			binary.BigEndian.PutUint32(stszBody[4:8], uint32(len(sampleSizes)))
			for i, sz := range sampleSizes {
				binary.BigEndian.PutUint32(stszBody[8+i*4:12+i*4], sz)
			}
		}
		stsz := fuzzMP4FullBox("stsz", 0, stszBody)

		stcoBody := make([]byte, 4+len(chunkOffsets)*4)
		binary.BigEndian.PutUint32(stcoBody[0:4], uint32(len(chunkOffsets)))
		for i, off := range chunkOffsets {
			binary.BigEndian.PutUint32(stcoBody[4+i*4:8+i*4], off)
		}
		stco := fuzzMP4FullBox("stco", 0, stcoBody)

		stscBody := make([]byte, 4+len(runs)*12)
		binary.BigEndian.PutUint32(stscBody[0:4], uint32(len(runs)))
		for i, r := range runs {
			base := 4 + i*12
			binary.BigEndian.PutUint32(stscBody[base:base+4], r[0])
			binary.BigEndian.PutUint32(stscBody[base+4:base+8], r[1])
			binary.BigEndian.PutUint32(stscBody[base+8:base+12], r[2])
		}
		stsc := fuzzMP4FullBox("stsc", 0, stscBody)
		return append(append(stsz, stco...), stsc...)
	}

	// Valid multi-run stsc placing exact sample count (2 + 1 = 3 samples across 2 chunks) passes.
	validSTBL := buildSTBL(0, []uint32{100, 120, 80}, []uint32{1000, 2000}, [][3]uint32{{1, 2, 1}, {2, 1, 1}})
	if err := verifyVideoSampleTable(validSTBL, mdats); err != nil {
		t.Fatalf("verifyVideoSampleTable(valid) = %v, want nil", err)
	}

	// Strict ISO/IEC 14496-12 stsc invariants must reject malformed or mismatched tables.
	badCases := []struct {
		name         string
		constSize    uint32
		sampleSizes  []uint32
		chunkOffsets []uint32
		runs         [][3]uint32
	}{
		{
			name:         "stsc places more samples than stsz (no silent truncation)",
			sampleSizes:  []uint32{100, 120, 80}, // 3 samples in stsz
			chunkOffsets: []uint32{1000, 2000},   // 2 chunks * 2 samples_per_chunk = 4 placed
			runs:         [][3]uint32{{1, 2, 1}},
		},
		{
			name:         "constSize stsc places more samples than stsz",
			constSize:    64,
			sampleSizes:  make([]uint32, 3),
			chunkOffsets: []uint32{1000, 2000},
			runs:         [][3]uint32{{1, 2, 1}},
		},
		{
			name:         "stsc places fewer samples than stsz",
			sampleSizes:  []uint32{100, 120, 80},
			chunkOffsets: []uint32{1000, 2000},
			runs:         [][3]uint32{{1, 1, 1}},
		},
		{
			name:         "first entry does not start at chunk 1",
			sampleSizes:  []uint32{100, 120},
			chunkOffsets: []uint32{1000, 2000},
			runs:         [][3]uint32{{2, 2, 1}},
		},
		{
			name:         "non-increasing first_chunk",
			sampleSizes:  []uint32{100, 120},
			chunkOffsets: []uint32{1000, 2000},
			runs:         [][3]uint32{{1, 1, 1}, {1, 1, 1}},
		},
		{
			name:         "decreasing first_chunk",
			sampleSizes:  []uint32{100, 120, 80},
			chunkOffsets: []uint32{1000, 2000, 3000},
			runs:         [][3]uint32{{1, 1, 1}, {3, 1, 1}, {2, 1, 1}},
		},
		{
			name:         "zero samples_per_chunk",
			sampleSizes:  []uint32{100, 120},
			chunkOffsets: []uint32{1000, 2000},
			runs:         [][3]uint32{{1, 0, 1}, {2, 2, 1}},
		},
		{
			name:         "first_chunk exceeds chunkCount",
			sampleSizes:  []uint32{100, 120},
			chunkOffsets: []uint32{1000, 2000},
			runs:         [][3]uint32{{1, 1, 1}, {3, 1, 1}},
		},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stbl := buildSTBL(tc.constSize, tc.sampleSizes, tc.chunkOffsets, tc.runs)
			if err := verifyVideoSampleTable(stbl, mdats); err == nil {
				t.Fatalf("verifyVideoSampleTable(%s) = nil, want error", tc.name)
			}
		})
	}
}

package media

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"amdl/internal/applemusic"
	"amdl/internal/config"
	"amdl/internal/domain"
	"github.com/Eyevinn/mp4ff/aac"
	"github.com/Eyevinn/mp4ff/mp4"
)

// writeAACInit writes an MP4 whose only track is AAC-LC at rate Hz.
func writeAACInit(t *testing.T, rate int) string {
	t.Helper()
	init := mp4.CreateEmptyInit()
	trak := init.AddEmptyTrack(uint32(rate), "audio", "und")
	if err := trak.SetAACDescriptor(aac.AAClc, rate); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "flat.m4a")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := init.Encode(f); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestReadSampleRateFromTheAudioSampleEntry(t *testing.T) {
	t.Parallel()
	for _, rate := range []int{44100, 48000} {
		got, err := readSampleRate(writeAACInit(t, rate))
		if err != nil || got != rate {
			t.Errorf("readSampleRate = %d, %v; want %d", got, err, rate)
		}
	}
	notMP4 := filepath.Join(t.TempDir(), "flat.m4a")
	if err := os.WriteFile(notMP4, []byte("not an MP4 file at all"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := readSampleRate(notMP4); err == nil {
		t.Errorf("readSampleRate on a non-MP4 = %d, nil; want an error", got)
	}
}

// A manifest's rate wins, and only an item without one is filled from the file.
func TestFinalizeFillsAMissingSampleRateOnly(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		have int
		want int
	}{
		{name: "missing", have: 0, want: 44100},
		{name: "from the manifest", have: 96000, want: 96000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.Default()
			cfg.Download.CheckIntegrity = false
			d := newTestDownloader(&Downloader{cfg: cfg})
			item := &domain.JobItem{ID: "item-1", SampleRate: tc.have}
			out := filepath.Join(t.TempDir(), "Album", "01. Song.m4a")
			err := d.finalizeTrackOutput(context.Background(), sidecarOnlyMedia{realMedia{d: d}}, trackOutput{
				item: item, song: applemusic.Song{Name: "Song"}, codec: "aac",
				staged: stagedFile{path: writeAACInit(t, 44100)}, outPath: out, labels: enhancedOutputLabels,
			}, noopStage)
			if err != nil {
				t.Fatal(err)
			}
			if item.SampleRate != tc.want {
				t.Fatalf("sample rate = %d, want %d", item.SampleRate, tc.want)
			}
		})
	}
}

// writeALACInit writes an MP4 whose only track is 24-bit ALAC at 48 kHz.
func writeALACInit(t *testing.T) string {
	t.Helper()
	init := mp4.CreateEmptyInit()
	trak := init.AddEmptyTrack(48000, "audio", "und")
	cookie := &mp4.AlacBox{FrameLength: 4096, BitDepth: 24, Pb: 40, Mb: 10, Kb: 14, NumChannels: 2, MaxRun: 255, SampleRate: 48000}
	trak.Mdia.Minf.Stbl.Stsd.AddChild(mp4.CreateAudioSampleEntryBox("alac", 2, 24, 0, cookie))
	path := filepath.Join(t.TempDir(), "flat.m4a")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := init.Encode(f); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestReadSampleEntryNamesTheAudioCodecKind(t *testing.T) {
	t.Parallel()
	alacPath := writeALACInit(t)
	if got, err := readSampleEntry(alacPath); err != nil || got != "alac" {
		t.Errorf("ALAC file: readSampleEntry = %q, %v; want alac", got, err)
	}
	aacPath := writeAACInit(t, 44100)
	if got, err := readSampleEntry(aacPath); err != nil || got != "mp4a" {
		t.Errorf("AAC file: readSampleEntry = %q, %v; want mp4a", got, err)
	}
	notMP4 := filepath.Join(t.TempDir(), "flat.m4a")
	if err := os.WriteFile(notMP4, []byte("hand placed"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := readSampleEntry(notMP4); err == nil {
		t.Errorf("readSampleEntry on a non-MP4 = %q, nil; want an error", got)
	}
}

// An adopted file keeps the selected codec when it is of that codec's kind,
// takes the one codec of its own kind when it is not, and stays unknown when
// its kind (AAC) has several codecs or it could not be read.
func TestAdoptedCodecReadsTheFileKind(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		entry, selected, codec string
		same                   bool
	}{
		{"alac", "alac", "alac", true},
		{"mp4a", "he", "he", true},
		{"mp4a", "aac", "aac", true},
		{"ec-3", "ec3", "ec3", true},
		{"alac", "aac", "alac", false},
		{"ec-3", "alac", "ec3", false},
		{"ac-3", "alac", "ac3", false},
		{"mp4a", "alac", "", false},
		{"", "alac", "", false},
	} {
		if codec, same := adoptedCodec(tc.entry, tc.selected); codec != tc.codec || same != tc.same {
			t.Errorf("adoptedCodec(%q, %q) = %q, %v; want %q, %v", tc.entry, tc.selected, codec, same, tc.codec, tc.same)
		}
	}
}

type sampleRateCountingMedia struct {
	sidecarOnlyMedia
	sampleRateCalls int
}

func (m *sampleRateCountingMedia) sampleRate(staged stagedFile) (int, error) {
	m.sampleRateCalls++
	return m.sidecarOnlyMedia.sampleRate(staged)
}

// When staged.sampleRate is already populated by progressive muxing, or when
// verifyWithSampleRate extracts it from the open container-check handle,
// finalizeTrackOutput must not reopen staged via backend.sampleRate.
func TestFinalizeSkipsSampleRateReopenWhenAlreadyKnown(t *testing.T) {
	t.Parallel()
	t.Run("from staged mux metadata", func(t *testing.T) {
		cfg := config.Default()
		cfg.Download.CheckIntegrity = false
		d := newTestDownloader(&Downloader{cfg: cfg})
		spy := &sampleRateCountingMedia{sidecarOnlyMedia: sidecarOnlyMedia{realMedia{d: d}}}
		item := &domain.JobItem{ID: "item-1"}
		out := filepath.Join(t.TempDir(), "Album", "01. Song.m4a")
		err := d.finalizeTrackOutput(context.Background(), spy, trackOutput{
			item: item, song: applemusic.Song{Name: "Song"}, codec: "aac",
			staged: stagedFile{path: writeAACInit(t, 44100), sampleRate: 48000}, outPath: out, labels: enhancedOutputLabels,
		}, noopStage)
		if err != nil {
			t.Fatal(err)
		}
		if item.SampleRate != 48000 {
			t.Fatalf("item.SampleRate = %d, want 48000", item.SampleRate)
		}
		if spy.sampleRateCalls != 0 {
			t.Fatalf("sampleRateCalls = %d, want 0", spy.sampleRateCalls)
		}
	})

	t.Run("reused from verify open handle", func(t *testing.T) {
		cfg := config.Default()
		cfg.Download.CheckIntegrity = true
		d := newTestDownloader(&Downloader{cfg: cfg})
		spy := &sampleRateCountingMedia{sidecarOnlyMedia: sidecarOnlyMedia{realMedia{d: d}}}
		initSeg := mp4.CreateEmptyInit()
		trak := initSeg.AddEmptyTrack(44100, "audio", "und")
		if err := trak.SetAACDescriptor(aac.AAClc, 44100); err != nil {
			t.Fatal(err)
		}
		payload := []byte{0x21, 0x10, 0x04, 0x60, 0x8c, 0x1c}
		stbl := trak.Mdia.Minf.Stbl
		stbl.Stts.SampleCount = []uint32{1}
		stbl.Stts.SampleTimeDelta = []uint32{1024}
		if err := stbl.Stsc.AddEntry(1, 1, 1); err != nil {
			t.Fatal(err)
		}
		stbl.Stsz.SampleNumber = 1
		stbl.Stsz.SampleSize = []uint32{uint32(len(payload))}
		stbl.Stco.ChunkOffset = []uint32{0}
		mediaOffset := uint32(initSeg.Ftyp.Size() + initSeg.Moov.Size() + 8)
		stbl.Stco.ChunkOffset = []uint32{mediaOffset}

		stagedPath := filepath.Join(t.TempDir(), "flat.m4a")
		f, err := os.Create(stagedPath)
		if err != nil {
			t.Fatal(err)
		}
		if err := initSeg.Encode(f); err != nil {
			f.Close()
			t.Fatal(err)
		}
		if _, err := f.Write(mp4Box("mdat", payload)); err != nil {
			f.Close()
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}

		item := &domain.JobItem{ID: "item-2"}
		out := filepath.Join(t.TempDir(), "Album", "02. Song.m4a")
		err = d.finalizeTrackOutput(context.Background(), spy, trackOutput{
			item: item, song: applemusic.Song{Name: "Song"}, codec: "aac",
			staged: stagedFile{
				path:        stagedPath,
				inlineCheck: &inlineAudioCheck{codec: "mp4a", verified: true, sampleCount: 1},
			},
			outPath: out, labels: enhancedOutputLabels,
		}, noopStage)
		if err != nil {
			t.Fatal(err)
		}
		if item.SampleRate != 44100 {
			t.Fatalf("item.SampleRate = %d, want 44100", item.SampleRate)
		}
		if spy.sampleRateCalls != 0 {
			t.Fatalf("sampleRateCalls = %d, want 0 (should reuse verify fd)", spy.sampleRateCalls)
		}
	})
}

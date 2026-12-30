package convert

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"image"
	"image/jpeg"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"amdl/internal/media"
	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
)

func TestFitKeepsBitrateTheEncoderAccepts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ in, want Profile }{
		{Profile{AAC, 128, 44100, 2}, Profile{AAC, 128, 44100, 2}},
		{Profile{AAC, 320, 44100, 1}, Profile{AAC, 256, 44100, 1}},
		{Profile{AAC, 320, 22050, 2}, Profile{AAC, 128, 22050, 2}},
		{Profile{HEAAC, 128, 44100, 2}, Profile{HEAAC, 80, 44100, 2}},
		{Profile{HEAAC, 80, 22050, 1}, Profile{HEAAC, 32, 22050, 1}},
		{Profile{MP3, 320, 22050, 2}, Profile{MP3, 160, 22050, 2}},
		{Profile{}, DefaultProfile},
	} {
		if got := tc.in.Fit(); got != tc.want {
			t.Errorf("Fit(%+v) = %+v, want %+v", tc.in, got, tc.want)
		}
	}
}

func TestScanSkipsHiddenAndForeignFiles(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	for _, p := range []string{
		"library/B/Two [12]/1.m4a", "library/A/One/1.flac", "library/A/One/._1.flac",
		"library/A/One/cover.jpg", ".hidden/1.m4a",
	} {
		full := filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	albums, err := Scan(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, al := range albums {
		for _, tr := range al.Tracks {
			got = append(got, al.Group+"|"+al.Title+"|"+filepath.ToSlash(tr.Rel))
		}
	}
	if want := []string{"A|One|library/A/One/1.flac", "B|Two|library/B/Two [12]/1.m4a"}; !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	if _, err := Scan(t.Context(), filepath.Join(root, "missing")); err == nil {
		t.Fatal("a missing folder scanned without an error")
	}
}

// library writes one tagged ALAC song whose sound is only in the last channel,
// so a conversion that drops a channel instead of mixing it turns out silent.
func library(t *testing.T, channels int) (root string, tracks []Track) {
	t.Helper()
	if len(Formats()) == 0 {
		t.Skip("needs the macOS encoders")
	}
	root = t.TempDir()
	const rate, frames = 96000, 96000
	var pcm bytes.Buffer
	for i := range frames {
		for ch := range channels {
			v := int16(0)
			if ch == channels-1 {
				v = int16(16000 * math.Sin(float64(i)*0.03))
			}
			_ = binary.Write(&pcm, binary.LittleEndian, v)
		}
	}
	var wav bytes.Buffer
	wav.WriteString("RIFF")
	_ = binary.Write(&wav, binary.LittleEndian, uint32(36+pcm.Len()))
	wav.WriteString("WAVEfmt ")
	for _, v := range []any{uint32(16), uint16(1), uint16(channels), uint32(rate), uint32(rate * channels * 2), uint16(channels * 2), uint16(16)} {
		_ = binary.Write(&wav, binary.LittleEndian, v)
	}
	wav.WriteString("data")
	_ = binary.Write(&wav, binary.LittleEndian, uint32(pcm.Len()))
	wav.Write(pcm.Bytes())
	raw := filepath.Join(t.TempDir(), "in.wav")
	if err := os.WriteFile(raw, wav.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	song := filepath.Join(root, "library", "Artist", "Álbum", "01. Canção.m4a")
	if err := os.MkdirAll(filepath.Dir(song), 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(afconvertPath(), "-f", "m4af", "-d", "alac", raw, song).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	var cover bytes.Buffer
	if err := jpeg.Encode(&cover, image.NewRGBA(image.Rect(0, 0, 1500, 1500)), nil); err != nil {
		t.Fatal(err)
	}
	err := ammp4.WriteTags(t.Context(), song, ammp4.TrackTags{
		Title: "Canção", Artist: "Artist", Album: "Álbum", AlbumArtist: "Artist", TrackNumber: 1, TrackTotal: 9,
		Date: "2001-02-03", Lyrics: "[00:01.00]Olá\n[00:02.50]mundo", CatalogID: 42,
		Pictures: []ammp4.TrackPicture{{Format: ammp4.ImageJPEG, Data: cover.Bytes()}},
	}, ammp4.TagWriteOptions{})
	if err != nil {
		t.Fatal(err)
	}
	albums, err := Scan(t.Context(), root)
	if err != nil || len(albums) != 1 {
		t.Fatalf("scan: %v, %d albums", err, len(albums))
	}
	return root, albums[0].Tracks
}

func mustRun(t *testing.T, r Request) Progress {
	t.Helper()
	p, err := Run(t.Context(), r, nil)
	if err != nil || p.Failed != 0 {
		t.Fatalf("run: %v, %+v", err, p)
	}
	return p
}

func info(t *testing.T, path string) string {
	t.Helper()
	out, err := exec.Command("/usr/bin/afinfo", path).CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return string(out)
}

func peak(t *testing.T, path string) int {
	t.Helper()
	wav := filepath.Join(t.TempDir(), "out.wav")
	if out, err := exec.Command(afconvertPath(), "-f", "WAVE", "-d", "LEI16", path, wav).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	b, err := os.ReadFile(wav)
	if err != nil {
		t.Fatal(err)
	}
	top := 0
	for i := bytes.Index(b, []byte("data")) + 8; i+1 < len(b); i += 2 {
		top = max(top, int(int16(binary.LittleEndian.Uint16(b[i:]))))
	}
	return top
}

func TestRunEncodesEveryFormatAndChannelLayout(t *testing.T) {
	t.Parallel()
	for _, srcChannels := range []int{1, 2} {
		root, tracks := library(t, srcChannels)
		for _, f := range Formats() {
			rate := "44100"
			if f == HEAAC {
				rate = "22050" // afinfo shows the core layer; SBR doubles it
			}
			for _, channels := range []int{1, 2} {
				dest := t.TempDir()
				p := Profile{Format: f, Bitrate: 128, SampleRate: 44100, Channels: channels}
				if got := mustRun(t, Request{CopyTags: media.CopyTagsToConverted, Root: root, Dest: dest, Tracks: tracks, Profile: p}); got.Done != 1 {
					t.Fatalf("%+v from %d ch: %+v", p, srcChannels, got)
				}
				out := filepath.Join(dest, "Artist", "Álbum", "01. Canção"+f.ext())
				text := info(t, out)
				if want := "Data format:     " + strconv.Itoa(channels) + " ch,  " + rate + " Hz"; !strings.Contains(text, want) {
					t.Errorf("%+v from %d ch: want %q in\n%s", p, srcChannels, want, text)
				}
				if top := peak(t, out); top < 6000 {
					t.Errorf("%+v from %d ch: peak %d, the sound was lost", p, srcChannels, top)
				}
			}
		}
	}
}

func TestRunCopiesTagsAndShrinksCover(t *testing.T) {
	t.Parallel()
	root, tracks := library(t, 2)
	dest := t.TempDir()
	mustRun(t, Request{CopyTags: media.CopyTagsToConverted, Root: root, Dest: dest, Tracks: tracks, Profile: DefaultProfile})
	f, err := os.Open(destPath(dest, tracks[0], AAC))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	st, _ := f.Stat()
	tags, err := ammp4.ReadTags(f, st.Size())
	if err != nil {
		t.Fatal(err)
	}
	if tags.Title != "Canção" || tags.Album != "Álbum" || tags.TrackNumber != 1 || tags.TrackTotal != 9 || tags.Lyrics != "Olá\nmundo" {
		t.Errorf("tags = %+v", tags)
	}
	if tags.CatalogID != 0 {
		t.Error("the copy still claims to be the store's file")
	}
	if len(tags.Pictures) != 1 {
		t.Fatalf("%d pictures", len(tags.Pictures))
	}
	if cfg, err := jpeg.DecodeConfig(bytes.NewReader(tags.Pictures[0].Data)); err != nil || cfg.Width != 600 {
		t.Errorf("cover %d px, %v", cfg.Width, err)
	}

	for _, format := range []Format{MP3, AIFF, WAV} {
		if !slices.Contains(Formats(), format) {
			continue
		}
		mustRun(t, Request{CopyTags: media.CopyTagsToConverted, Root: root, Dest: dest, Tracks: tracks, Profile: Profile{Format: format, Bitrate: 128, SampleRate: 44100, Channels: 2}})
		b, err := os.ReadFile(destPath(dest, tracks[0], format))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(b, []byte("TIT2")) || !bytes.Contains(b, []byte("APIC")) {
			t.Errorf("%s has no ID3 title and cover", format)
		}
		if format == AIFF && int(binary.BigEndian.Uint32(b[4:])) != len(b)-8 {
			t.Error("AIFF size does not cover its tag chunk")
		}
		if format == WAV && int(binary.LittleEndian.Uint32(b[4:])) != len(b)-8 {
			t.Error("WAV size does not cover its tag chunk")
		}
	}

	mustRun(t, Request{CopyTags: media.CopyTagsToConverted, Root: root, Dest: dest, Tracks: tracks, Profile: Profile{Format: FLAC, SampleRate: 44100, Channels: 2}})
	b, err := os.ReadFile(destPath(dest, tracks[0], FLAC))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"TITLE=Canção", "ALBUM=Álbum", "TRACKNUMBER=1", "TRACKTOTAL=9", "LYRICS=Olá\nmundo", "image/jpeg"} {
		if !bytes.Contains(b, []byte(want)) {
			t.Errorf("FLAC has no %q", want)
		}
	}
}

func TestRunNeverTouchesTheSource(t *testing.T) {
	t.Parallel()
	root, tracks := library(t, 2)
	before, err := os.ReadFile(tracks[0].Path)
	if err != nil {
		t.Fatal(err)
	}
	r := Request{CopyTags: media.CopyTagsToConverted, Root: root, Tracks: tracks, Profile: DefaultProfile, Replace: true}

	inside := filepath.Join(root, "iPod")
	if err := os.Mkdir(inside, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(inside, link); err != nil {
		t.Fatal(err)
	}
	for _, dest := range []string{root, inside, link} {
		r.Dest = dest
		if _, err := Run(t.Context(), r, nil); !errors.Is(err, ErrInsideLibrary) {
			t.Errorf("destination %s: %v", dest, err)
		}
	}

	// A hard link in an allowed destination is still the original.
	r.Dest = t.TempDir()
	out := destPath(r.Dest, tracks[0], AAC)
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(tracks[0].Path, out); err != nil {
		t.Fatal(err)
	}
	if p, err := Run(t.Context(), r, nil); err != nil || p.Failed != 1 {
		t.Errorf("hard link: %v, %+v", err, p)
	}
	if after, err := os.ReadFile(tracks[0].Path); err != nil || !bytes.Equal(before, after) {
		t.Fatalf("the original changed (%v)", err)
	}
}

func TestRunKeepsOrReplacesExistingCopies(t *testing.T) {
	t.Parallel()
	root, tracks := library(t, 2)
	r := Request{CopyTags: media.CopyTagsToConverted, Root: root, Dest: t.TempDir(), Tracks: tracks, Profile: DefaultProfile}
	mustRun(t, r)
	r.Profile.Bitrate = 256
	if p := mustRun(t, r); p.Skipped != 1 {
		t.Fatalf("second run: %+v", p)
	}
	r.Replace = true
	if p := mustRun(t, r); p.Done != 1 {
		t.Fatalf("replacing run: %+v", p)
	}
	broken := Track{Path: filepath.Join(root, "broken.m4a"), Rel: "broken.m4a"}
	if err := os.WriteFile(broken.Path, []byte("no audio"), 0o644); err != nil {
		t.Fatal(err)
	}
	r.Tracks = []Track{broken, tracks[0]}
	if p, err := Run(t.Context(), r, nil); err != nil || p.Failed != 1 || p.Done != 1 || p.Err == "" {
		t.Fatalf("a broken song: %v, %+v", err, p)
	}
}

func TestRunCancelledLeavesNoPartialFiles(t *testing.T) {
	t.Parallel()
	root, tracks := library(t, 2)
	many := make([]Track, 40)
	for i := range many {
		many[i] = Track{Path: tracks[0].Path, Rel: filepath.Join("a", string(rune('A'+i))+".m4a")}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	dest := t.TempDir()
	p, err := Run(ctx, Request{CopyTags: media.CopyTagsToConverted, Root: root, Dest: dest, Tracks: many, Profile: DefaultProfile}, func(Progress) { cancel() })
	if !errors.Is(err, context.Canceled) || p.Finished() == len(many) {
		t.Fatalf("%v, %+v", err, p)
	}
	entries, err := os.ReadDir(filepath.Join(dest, "a"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") {
			t.Errorf("left %s behind", e.Name())
			continue
		}
		info(t, filepath.Join(dest, "a", e.Name()))
	}
}

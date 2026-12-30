//go:build !js

package convert

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"amdl/internal/media"
	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
	"github.com/egoist/mygo/audio"
	_ "github.com/egoist/mygo/audio/aiff"
	_ "github.com/egoist/mygo/audio/mp3"
)

func TestFitKeepsBitrateTheEncoderAccepts(t *testing.T) {
	t.Parallel()
	apple := encoders{afconvert: "afconvert"}
	for _, tc := range []struct{ in, want Profile }{
		{Profile{AAC, 128, 44100, 2}, Profile{AAC, 128, 44100, 2}},
		{Profile{AAC, 320, 44100, 1}, Profile{AAC, 256, 44100, 1}},
		{Profile{AAC, 320, 22050, 2}, Profile{AAC, 128, 22050, 2}},
		{Profile{HEAAC, 128, 44100, 2}, Profile{HEAAC, 80, 44100, 2}},
		{Profile{HEAAC, 80, 22050, 1}, Profile{HEAAC, 32, 22050, 1}},
		{Profile{MP3, 320, 22050, 2}, Profile{MP3, 320, 44100, 2}},
		{Profile{AAC, 320, 44100, Original}, Profile{AAC, 320, 44100, Original}},
		{Profile{MP3, 128, 44100, Original}, Profile{MP3, 128, 44100, 2}},
		{Profile{}, DefaultProfile},
	} {
		if got := apple.fit(tc.in); got != tc.want {
			t.Errorf("Fit(%+v) = %+v, want %+v", tc.in, got, tc.want)
		}
	}
	for _, tc := range []struct{ in, want Profile }{
		{Profile{AAC, 64, 22050, Original}, Profile{AAC, 64, 44100, 2}},
		{Profile{HEAAC, 64, 48000, 1}, Profile{AAC, 64, 48000, 1}},
	} {
		if got := (encoders{}).fit(tc.in); got != tc.want {
			t.Errorf("built-in Fit(%+v) = %+v, want %+v", tc.in, got, tc.want)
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

// tones are the test songs' channels, in WAV order: each its own frequency,
// so a lost or swapped channel shows.
var tones = []float64{300, 400, 500, 60, 700, 800}

func writeTones(t *testing.T, path string, p Profile, seconds float64) {
	t.Helper()
	block := planes(p.Channels, int(seconds*float64(p.SampleRate)))
	for ch := range block {
		for i := range block[ch] {
			block[ch][i] = float32(0.5 * math.Sin(2*math.Pi*tones[ch]*float64(i)/float64(p.SampleRate)))
		}
	}
	in := &source{rate: p.SampleRate, channels: p.Channels, read: func() ([][]float32, error) {
		if block == nil {
			return nil, io.EOF
		}
		out := block
		block = nil
		return out, nil
	}}
	if err := render(t.Context(), in, p, path, newSink); err != nil {
		t.Fatal(err)
	}
}

// library writes one song: a tagged AAC .m4a of one or two channels, or a
// .flac of more.
func library(t *testing.T, channels int) (root string, tracks []Track) {
	t.Helper()
	root = t.TempDir()
	song := filepath.Join(root, "library", "Artist", "Álbum", "01. Canção.m4a")
	if err := os.MkdirAll(filepath.Dir(song), 0o755); err != nil {
		t.Fatal(err)
	}
	if channels > 2 {
		writeTones(t, strings.TrimSuffix(song, ".m4a")+".flac", Profile{Format: FLAC, SampleRate: 48000, Channels: channels}, 1)
	} else {
		writeTones(t, song, Profile{Format: AAC, Bitrate: 256, SampleRate: 48000, Channels: channels}, 1)
		tagSong(t, song)
	}
	albums, err := Scan(t.Context(), root)
	if err != nil || len(albums) != 1 {
		t.Fatalf("scan: %v, %d albums", err, len(albums))
	}
	return root, albums[0].Tracks
}

func tagSong(t *testing.T, song string) {
	t.Helper()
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
}

func mustRun(t *testing.T, r Request) Progress {
	t.Helper()
	p, err := Run(t.Context(), r, nil)
	if err != nil || p.Failed != 0 {
		t.Fatalf("run: %v, %+v", err, p)
	}
	return p
}

// everyEncoder runs f with this computer's encoders and with the built-in ones
// alone, as on a computer with neither afconvert nor lame.
func everyEncoder(t *testing.T, f func(*testing.T, encoders)) {
	for name, e := range map[string]encoders{"system": system(), "builtin": {}} {
		t.Run(name, func(t *testing.T) { t.Parallel(); f(t, e) })
	}
}

func mustRunWith(t *testing.T, e encoders, r Request) {
	t.Helper()
	if p, err := e.run(t.Context(), r, nil); err != nil || p.Done != len(r.Tracks) {
		t.Fatalf("%+v: %v, %+v", r.Profile, err, p)
	}
}

// decoded is a whole encoded file, in WAV channel order.
type decoded struct {
	rate int
	pcm  [][]float32
}

func decode(t *testing.T, path string) decoded {
	t.Helper()
	var s *source
	var err error
	switch filepath.Ext(path) {
	case ".m4a", ".flac":
		s, err = openSource(path)
		if err == nil {
			defer s.close()
		}
	default:
		f, ferr := os.Open(path)
		if ferr != nil {
			t.Fatal(ferr)
		}
		defer f.Close()
		var d audio.Decoder
		d, _, err = audio.NewDecoder(f)
		if err == nil {
			s = interleaved(d.SampleRate(), d.Channels(), d.Read)
		}
	}
	if err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	out := decoded{s.rate, make([][]float32, s.channels)}
	for {
		block, err := s.read()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatalf("decode %s: %v", path, err)
		}
		for ch := range block {
			out.pcm[ch] = append(out.pcm[ch], block[ch]...)
		}
	}
}

// level is the amplitude of a frequency in the middle of a channel.
func (d decoded) level(ch int, hz float64) float64 {
	x := d.pcm[ch][len(d.pcm[ch])/4 : len(d.pcm[ch])*3/4]
	var re, im float64
	for i, v := range x {
		sin, cos := math.Sincos(2 * math.Pi * hz * float64(i) / float64(d.rate))
		re, im = re+float64(v)*cos, im+float64(v)*sin
	}
	return 2 * math.Hypot(re, im) / float64(len(x))
}

func (d decoded) check(t *testing.T, rate, frames int, want [][]float64) {
	t.Helper()
	if d.rate != rate || len(d.pcm) != len(want) {
		t.Errorf("%d Hz, %d ch; want %d Hz, %d ch", d.rate, len(d.pcm), rate, len(want))
		return
	}
	if n := len(d.pcm[0]); max(n-frames, frames-n) > 2 {
		t.Errorf("%d frames, want %d", n, frames)
	}
	for ch, levels := range want {
		for i, l := range levels {
			if got := d.level(ch, tones[i]); math.Abs(got-l) > 0.03 {
				t.Errorf("channel %d has %.3f of tone %d, want %.3f", ch, got, i, l)
			}
		}
	}
}

func TestRunEncodesEveryFormatAndChannelLayout(t *testing.T) {
	t.Parallel()
	everyEncoder(t, func(t *testing.T, e encoders) {
		want := map[[2]int][][]float64{
			{1, 1}: {{.5}}, {1, 2}: {{.5}, {.5}},
			{2, 1}: {{.25, .25}}, {2, 2}: {{.5, 0}, {0, .5}},
			{6, 1}: {{.104, .104, .146, 0, .073, .073}},
			{6, 2}: {{.207, 0, .146, 0, .146, 0}, {0, .207, .146, 0, 0, .146}},
		}
		for _, src := range []int{1, 2, 6} {
			root, tracks := library(t, src)
			for _, f := range e.formats() {
				for _, channels := range []int{1, 2} {
					t.Run(fmt.Sprintf("%s-%d-to-%d", f, src, channels), func(t *testing.T) {
						t.Parallel()
						dest, bitrate := t.TempDir(), 128
						mustRunWith(t, e, Request{Root: root, Dest: dest, Tracks: tracks, Profile: Profile{f, bitrate, 44100, channels}})
						d := decode(t, destPath(dest, tracks[0], f))
						w := want[[2]int{src, channels}]
						if filepath.Ext(destPath(dest, tracks[0], f)) == ".m4a" && f != ALAC && channels == 1 && len(d.pcm) == 2 {
							w = [][]float64{w[0], w[0]} // the system's AAC decoder plays mono on both sides
						}
						if f == HEAAC {
							d.pcm = d.pcm[:len(w)] // its length depends on the decoder
							d.check(t, 44100, len(d.pcm[0]), w)
							return
						}
						d.check(t, 44100, 44100, w)
					})
				}
			}
		}
	})
}

func TestRunOriginalKeepsMonoStereoAndSurround(t *testing.T) {
	t.Parallel()
	discrete := make([][]float64, len(tones))
	for i := range discrete {
		discrete[i] = make([]float64, len(tones))
		discrete[i][i] = .5
	}
	everyEncoder(t, func(t *testing.T, e encoders) {
		for src, want := range map[int][][]float64{2: {{.5, 0}, {0, .5}}, 4: {{.293, 0, .207, 0}, {0, .293, 0, .207}}, 6: discrete} {
			root, tracks := library(t, src)
			for _, f := range e.formats() {
				if !slices.Contains(e.channels(f), Original) {
					continue
				}
				dest := t.TempDir()
				mustRunWith(t, e, Request{Root: root, Dest: dest, Tracks: tracks, Profile: Profile{f, 128, 48000, Original}})
				out := destPath(dest, tracks[0], f)
				if f == AAC || f == HEAAC { // decoded here to two channels at most
					if src == surround && !strings.Contains(info(t, out), "5.1") {
						t.Errorf("%s is not 5.1:\n%s", f, info(t, out))
					}
					continue
				}
				t.Log(f, src)
				decode(t, out).check(t, 48000, 48000, want)
			}
		}
	})
}

// The macOS tools read the layout of a 5.1 copy as this package means it.
func TestAppleReadsSurroundChannelsInPlace(t *testing.T) {
	t.Parallel()
	e := system()
	if e.afconvert == "" {
		t.Skip("needs macOS")
	}
	root, tracks := library(t, surround)
	for _, f := range e.formats() {
		if !slices.Contains(e.channels(f), Original) {
			continue
		}
		dest := t.TempDir()
		mustRunWith(t, e, Request{Root: root, Dest: dest, Tracks: tracks, Profile: Profile{f, 128, 48000, Original}})
		wav := filepath.Join(dest, "stereo.wav")
		if err := runTool(t.Context(), e.afconvert, "-f", "WAVE", "-d", "LEI16", "-c", "2", "--mix", destPath(dest, tracks[0], f), wav); err != nil {
			t.Fatal(err)
		}
		t.Log(f)
		d := decode(t, wav)
		front := d.level(0, tones[0]) // Apple scales the mix of some codecs
		c, s := front, front*math.Sqrt2/2
		d.check(t, 48000, len(d.pcm[0]), [][]float64{{c, 0, s, 0, s, 0}, {0, c, s, 0, 0, s}})
	}
}

func info(t *testing.T, path string) string {
	t.Helper()
	out, err := exec.Command("/usr/bin/afinfo", path).CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return string(out)
}

func TestRunReadsDolbyAndHEAAC(t *testing.T) {
	t.Parallel()
	for name, channels := range map[string]int{"ac3-5.1.m4a": 6, "eac3-5.1.m4a": 6, "he-aac.m4a": 2} {
		dest := t.TempDir()
		track := Track{Path: filepath.Join("testdata", name), Rel: name}
		if name == "he-aac.m4a" && runtime.GOOS == "linux" {
			if in, err := openSource(track.Path); err != nil {
				t.Logf("%s needs GStreamer: %v", name, err)
				continue
			} else if in.close != nil {
				in.close()
			}
		}
		mustRunWith(t, encoders{}, Request{Root: "testdata", Dest: dest, Tracks: []Track{track}, Profile: Profile{WAV, 0, 44100, Original}})
		d := decode(t, destPath(dest, track, WAV))
		var top float32
		for _, v := range d.pcm[0] {
			top = max(top, v)
		}
		if len(d.pcm) != channels || d.rate != 44100 || top < 0.01 {
			t.Errorf("%s: %d ch, %d Hz, peak %f", name, len(d.pcm), d.rate, top)
		}
	}
}

func TestLosslessCopyOfA16BitSongIsBitExact(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	src := filepath.Join(root, "a.flac")
	writeTones(t, src, Profile{Format: FLAC, SampleRate: 44100, Channels: 2}, 1)
	want := decode(t, src)
	everyEncoder(t, func(t *testing.T, e encoders) {
		for _, f := range e.formats() {
			if f.Lossy() {
				continue
			}
			dest, track := t.TempDir(), Track{Path: src, Rel: "a.flac"}
			mustRunWith(t, e, Request{Root: root, Dest: dest, Tracks: []Track{track}, Profile: Profile{f, 0, 44100, 2}})
			if got := decode(t, destPath(dest, track, f)); !slices.Equal(got.pcm[0], want.pcm[0]) || !slices.Equal(got.pcm[1], want.pcm[1]) {
				t.Errorf("%s changed samples", f)
			}
		}
	})
}

func TestResamplerKeepsMusicAndRemovesAliases(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		from, to int
		hz, want float64
	}{
		{96000, 44100, 1000, .5}, {192000, 48000, 18000, .5}, {48000, 44100, 18000, .5},
		{44100, 48000, 15000, .5}, {96000, 44100, 30000, 0}, {48000, 22050, 13000, 0}, {44100, 32000, 20000, 0},
	} {
		rs := newResampler(tc.from, tc.to, 1)
		in := make([]float32, tc.from/2)
		for i := range in {
			in[i] = float32(.5 * math.Sin(2*math.Pi*tc.hz*float64(i)/float64(tc.from)))
		}
		var out []float32
		for block := range slices.Chunk(in, 1000) {
			out = append(out, rs.push([][]float32{block})[0]...)
		}
		out = append(out, rs.push(nil)[0]...)
		if len(out) != tc.to/2 {
			t.Errorf("%d to %d Hz: %d frames, want %d", tc.from, tc.to, len(out), tc.to/2)
		}
		var peak float64
		for _, v := range out[len(out)/4 : len(out)*3/4] {
			peak = max(peak, math.Abs(float64(v)))
		}
		if math.Abs(peak-tc.want) > .005 {
			t.Errorf("%.0f Hz from %d to %d Hz: peak %.4f, want %.1f", tc.hz, tc.from, tc.to, peak, tc.want)
		}
	}
}

func TestOriginalBitratePerChannel(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		p    Profile
		n    int
		want int
	}{
		{Profile{AAC, 128, 44100, Original}, 1, 64},
		{Profile{AAC, 128, 44100, Original}, 2, 128},
		{Profile{AAC, 128, 44100, Original}, 6, 384},
		{Profile{AAC, 320, 44100, Original}, 6, 768},
		{Profile{HEAAC, 80, 44100, Original}, 6, 192},
		{Profile{AAC, 128, 44100, 2}, 6, 128},
	} {
		if got := tc.p.forSource(tc.n); got.Bitrate != tc.want {
			t.Errorf("%+v for %d ch: %d kbps, want %d", tc.p, tc.n, got.Bitrate, tc.want)
		}
	}
}

// Every choice the screen offers must be one the encoder takes.
func TestEncodersTakeEveryChoice(t *testing.T) {
	t.Parallel()
	everyEncoder(t, func(t *testing.T, e encoders) {
		_, tracks := library(t, surround)
		dir := t.TempDir()
		for _, f := range e.formats() {
			for _, rate := range e.sampleRates(f) {
				for _, channels := range e.channels(f) {
					p := Profile{f, 0, rate, channels}
					bitrates := p.bitrates()
					if len(bitrates) == 0 {
						bitrates = []int{0}
					}
					for _, p.Bitrate = range bitrates {
						if err := e.encodeFile(t.Context(), p, tracks[0].Path, filepath.Join(dir, "in.wav"), filepath.Join(dir, "out"+f.ext())); err != nil {
							t.Errorf("%+v: %v", p, err)
						}
					}
				}
			}
		}
	})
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
		decode(t, filepath.Join(dest, "a", e.Name()))
	}
}

// Linux may lack the system decoder: go-aac must play the same frames.
func TestAACLCMatchesTheSystemDecoder(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "linux" {
		t.Skip("needs a system decoder")
	}
	for _, channels := range []int{1, 2} {
		_, tracks := library(t, channels)
		path := tracks[0].Path
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		st, _ := f.Stat()
		layout, err := ammp4.InspectMP4Layout(f, st.Size())
		if err != nil {
			t.Fatal(err)
		}
		in, err := openAACLC(f, st.Size(), layout.Tracks[0])
		if err != nil {
			t.Fatal(err)
		}
		var got []float32
		for {
			block, err := in.read()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, block[0]...)
		}
		want := decode(t, path).pcm[0]
		if len(got) != len(want) || in.channels != channels {
			t.Fatalf("%d ch, %d frames; the system has %d", in.channels, len(got), len(want))
		}
		for i := range got {
			if d := got[i] - want[i]; d > .001 || d < -.001 {
				t.Fatalf("frame %d is %f, the system has %f", i, got[i], want[i])
			}
		}
	}
}

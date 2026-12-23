package cloudupload

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"image/png"
	"testing"

	"amdl/internal/applemusic"

	"github.com/SyngUp/amcore-hiro-go/cloudlibrary"
)

func TestMP3ID3AndVariableBitrate(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"Xing", "VBRI"} {
		data := append([]byte("ID3\x03\x00\x00\x00\x00\x00\x10TIT2\x00\x00\x00\x06\x00\x00\x03Title"), make([]byte, 834)...)
		frame := data[26:]
		copy(frame, "\xff\xfb\x90\x00")
		copy(frame[417:], "\xff\xfb\x90\x00")
		copy(frame[36:], kind)
		if kind == "Xing" {
			binary.BigEndian.PutUint32(frame[40:], 1)
			binary.BigEndian.PutUint32(frame[44:], 100)
		} else {
			binary.BigEndian.PutUint32(frame[50:], 100)
		}
		req, err := probeAudio("test.mp3", data, nil)
		m := req.Metadata
		if err != nil || m.Format != cloudlibrary.FormatMP3 || m.Title != "Title" || m.SampleRate != 44100 || m.DurationMS != 2612 || req.StrictAppleMP4Padding {
			t.Errorf("%s: %+v %v", kind, m, err)
		}
	}
}

func TestProbeInvalidInputs(t *testing.T) {
	t.Parallel()
	strict := true
	for _, p := range []string{"x.flac", "x.mp3"} {
		if _, err := probeAudio(p, nil, &strict); !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("%s: %v", p, err)
		}
	}
	for p, data := range map[string]string{"x.mp3": "ID3\x04\x00\x00\x7f\x7f\x7f\x7f", "x.flac": "fLaC\x80\xff\xff\xff", "x.m4a": "garbage"} {
		if _, err := probeAudio(p, []byte(data), nil); !errors.Is(err, ErrUnsupportedFormat) {
			t.Errorf("%s: %v", p, err)
		}
	}
}

func TestArtworkAspectRatio(t *testing.T) {
	t.Parallel()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 1800, 900))); err != nil {
		t.Fatal(err)
	}
	art, err := normalizeArtwork(b.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(art))
	if err != nil || cfg.Width != 1200 || cfg.Height != 600 {
		t.Fatalf("%+v %v", cfg, err)
	}
}

func TestISRCSelection(t *testing.T) {
	t.Parallel()
	src := applemusic.Song{AlbumName: "A", ContentRating: "explicit", DurationInMillis: 100000}
	good := src
	good.ID = "1"
	good.EnhancedHLS = "url"
	good.DurationInMillis += 2000
	for _, change := range []func(*applemusic.Song){
		func(s *applemusic.Song) { s.EnhancedHLS = "a.m4p" },
		func(s *applemusic.Song) { s.ContentRating = "clean" },
		func(s *applemusic.Song) { s.DurationInMillis++ },
		func(s *applemusic.Song) { s.IsCompilation = true },
		func(s *applemusic.Song) { s.AlbumName = "B" },
	} {
		other := good
		other.ID = "2"
		change(&other)
		if id, ambiguous := matchISRC(src, []applemusic.Song{other, good}); id != "1" || ambiguous {
			t.Errorf("wrong match %s %t for %+v", id, ambiguous, other)
		}
	}
	other := good
	other.ID = "2"
	if id, ambiguous := matchISRC(src, []applemusic.Song{good, other}); id != "" || !ambiguous {
		t.Fatal("accepted ambiguous ISRC")
	}
}

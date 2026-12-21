//go:build !js

package listening

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	mp4ff "github.com/Eyevinn/mp4ff/mp4"
)

func writeTestVideoMP4(t *testing.T, name, codec string, w, h uint16, paspH, paspV uint32, transfer uint16, dovi bool, frames uint32, timescale uint32, dur uint64, sampleSize uint32) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)

	vse := mp4ff.NewVisualSampleEntryBox(codec)
	vse.Width = w
	vse.Height = h
	vse.DataReferenceIndex = 1
	vse.FrameCount = 1
	vse.Depth = 0x0018
	if paspH > 0 && paspV > 0 {
		vse.AddChild(&mp4ff.PaspBox{HSpacing: paspH, VSpacing: paspV})
	}
	if transfer > 0 {
		vse.AddChild(&mp4ff.ColrBox{
			ColorType:               "nclx",
			ColorPrimaries:          9,
			TransferCharacteristics: transfer,
			MatrixCoefficients:      9,
		})
	}
	if dovi {
		vse.AddChild(&mp4ff.DoViConfigurationBox{
			DVVersionMajor: 1,
			DVVersionMinor: 0,
			DVProfile:      5,
			DVLevel:        6,
			RPUPresentFlag: true,
			BLPresentFlag:  true,
		})
	}

	stsd := mp4ff.NewStsdBox()
	stsd.AddChild(vse)
	stbl := mp4ff.NewStblBox()
	stbl.AddChild(stsd)
	stbl.AddChild(&mp4ff.SttsBox{})
	stbl.AddChild(&mp4ff.StscBox{})
	stbl.AddChild(&mp4ff.StszBox{SampleUniformSize: sampleSize, SampleNumber: frames})
	stbl.AddChild(&mp4ff.StcoBox{})

	dinf := &mp4ff.DinfBox{}
	dinf.AddChild(mp4ff.CreateDref())
	minf := mp4ff.NewMinfBox()
	minf.AddChild(mp4ff.CreateVmhd())
	minf.AddChild(dinf)
	minf.AddChild(stbl)

	hdlr, err := mp4ff.CreateHdlr("vide")
	if err != nil {
		t.Fatal(err)
	}
	mdia := mp4ff.NewMdiaBox()
	mdia.AddChild(&mp4ff.MdhdBox{Timescale: timescale, Duration: dur})
	mdia.AddChild(hdlr)
	mdia.AddChild(minf)

	trak := mp4ff.NewTrakBox()
	trak.AddChild(&mp4ff.TkhdBox{Flags: 0x3, TrackID: 1, Width: mp4ff.Fixed32(uint32(w) << 16), Height: mp4ff.Fixed32(uint32(h) << 16)})
	trak.AddChild(mdia)

	moov := mp4ff.NewMoovBox()
	moov.AddChild(&mp4ff.MvhdBox{Timescale: timescale, Duration: dur, Rate: 0x00010000, Volume: 0x0100, NextTrackID: 2})
	moov.AddChild(trak)

	file := mp4ff.NewFile()
	file.AddChild(mp4ff.NewFtyp("mp42", 0, []string{"mp42", "isom"}), 0)
	file.AddChild(moov, 0)
	file.AddChild(&mp4ff.MdatBox{Data: make([]byte, 256)}, 0)

	out, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	if err := file.Encode(out); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestProbeLocalVideoFileSpecs(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		codec     string
		w, h      uint16
		paspH     uint32
		paspV     uint32
		transfer  uint16
		dovi      bool
		frames    uint32
		timescale uint32
		dur       uint64
		sampleSz  uint32
		wantTier  string
		wantRange string
		wantFPS   float64
		wantW     int
	}{
		{
			name: "4k-dv-cinemascope.mp4", codec: "dvh1",
			w: 3832, h: 1608, transfer: 16, dovi: true,
			frames: 240, timescale: 24000, dur: 240240, sampleSz: 120_000,
			wantTier: "2160p", wantRange: "DV", wantFPS: 23.976, wantW: 3832,
		},
		{
			name: "1080p-hdr10.mp4", codec: "hvc1",
			w: 1920, h: 1080, transfer: 16,
			frames: 600, timescale: 60000, dur: 600000, sampleSz: 25_000,
			wantTier: "1080p", wantRange: "PQ", wantFPS: 60, wantW: 1920,
		},
		{
			name: "1080p-hlg.mp4", codec: "hvc1",
			w: 1920, h: 1080, transfer: 18,
			frames: 300, timescale: 30000, dur: 300300, sampleSz: 20_000,
			wantTier: "1080p", wantRange: "HLG", wantFPS: 29.97, wantW: 1920,
		},
		{
			name: "classic-sd-anamorphic.m4v", codec: "avc1",
			w: 640, h: 480, paspH: 4, paspV: 3, transfer: 1,
			frames: 250, timescale: 25000, dur: 250000, sampleSz: 10_000,
			wantTier: "480p", wantRange: "SDR", wantFPS: 25, wantW: 853,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := writeTestVideoMP4(t, tc.name, tc.codec, tc.w, tc.h, tc.paspH, tc.paspV, tc.transfer, tc.dovi, tc.frames, tc.timescale, tc.dur, tc.sampleSz)
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			got, ok := probeLocalVideoFile(path, info.Size())
			if !ok {
				t.Fatalf("probeLocalVideoFile(%s) returned ok=false", tc.name)
			}
			if got.Quality != tc.wantTier {
				t.Errorf("Quality = %q, want %q", got.Quality, tc.wantTier)
			}
			if got.VideoRange != tc.wantRange {
				t.Errorf("VideoRange = %q, want %q", got.VideoRange, tc.wantRange)
			}
			if got.VideoCodec != tc.codec {
				t.Errorf("VideoCodec = %q, want %q", got.VideoCodec, tc.codec)
			}
			if got.Width != tc.wantW || got.Height != int(tc.h) {
				t.Errorf("Size = %dx%d, want %dx%d", got.Width, got.Height, tc.wantW, tc.h)
			}
			if got.FrameRate != tc.wantFPS {
				t.Errorf("FrameRate = %v, want %v", got.FrameRate, tc.wantFPS)
			}
			if got.Bandwidth <= 0 {
				t.Errorf("Bandwidth = %d, want > 0", got.Bandwidth)
			}
			if got.Duration < 9*time.Second || got.Duration > 11*time.Second {
				t.Errorf("Duration = %v, want ~10s", got.Duration)
			}
		})
	}
}

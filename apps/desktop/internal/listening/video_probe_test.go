//go:build !js

package listening

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	mp4ff "github.com/Eyevinn/mp4ff/mp4"
)

func TestProbeLocalVideoFileFieldMapping(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "4k-dv.mp4")
	vse := mp4ff.NewVisualSampleEntryBox("dvh1")
	vse.Width = 3832
	vse.Height = 1608
	vse.DataReferenceIndex = 1
	vse.FrameCount = 1
	vse.Depth = 0x0018
	vse.AddChild(&mp4ff.DoViConfigurationBox{
		DVVersionMajor: 1, DVProfile: 5, DVLevel: 6, RPUPresentFlag: true, BLPresentFlag: true,
	})

	stsd := mp4ff.NewStsdBox()
	stsd.AddChild(vse)
	stbl := mp4ff.NewStblBox()
	stbl.AddChild(stsd)
	stbl.AddChild(&mp4ff.SttsBox{})
	stbl.AddChild(&mp4ff.StscBox{})
	stbl.AddChild(&mp4ff.StszBox{SampleUniformSize: 120_000, SampleNumber: 240})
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
	mdia.AddChild(&mp4ff.MdhdBox{Timescale: 24000, Duration: 240240})
	mdia.AddChild(hdlr)
	mdia.AddChild(minf)

	trak := mp4ff.NewTrakBox()
	trak.AddChild(&mp4ff.TkhdBox{Flags: 0x3, TrackID: 1, Width: mp4ff.Fixed32(3832 << 16), Height: mp4ff.Fixed32(1608 << 16)})
	trak.AddChild(mdia)

	moov := mp4ff.NewMoovBox()
	moov.AddChild(&mp4ff.MvhdBox{Timescale: 24000, Duration: 240240, Rate: 0x00010000, Volume: 0x0100, NextTrackID: 2})
	moov.AddChild(trak)

	file := mp4ff.NewFile()
	file.AddChild(mp4ff.NewFtyp("mp42", 0, []string{"mp42", "isom"}), 0)
	file.AddChild(moov, 0)
	file.AddChild(&mp4ff.MdatBox{Data: make([]byte, 256)}, 0)

	out, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Encode(out); err != nil {
		_ = out.Close()
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := probeLocalVideoFile(path, info.Size())
	if !ok {
		t.Fatal("probeLocalVideoFile returned ok=false")
	}
	if got.Quality != "2160p" || got.VideoRange != "DV" || got.VideoCodec != "dvh1" ||
		got.Width != 3832 || got.Height != 1608 || got.FrameRate != 23.976 ||
		got.Bandwidth <= 0 || got.Duration < 9*time.Second || got.Duration > 11*time.Second {
		t.Fatalf("unexpected localVideoProbe mapping: %+v", got)
	}

	if _, ok := probeLocalVideoFile(filepath.Join(t.TempDir(), "missing.mp4"), 0); ok {
		t.Fatal("missing file must return ok=false")
	}
}

//go:build !js

package listening

import (
	"math"
	"os"
	"strings"
	"time"

	mp4ff "github.com/Eyevinn/mp4ff/mp4"
	"github.com/SyngUp/amcore-hiro-go/hls"
)

type localVideoProbe struct {
	Quality    string
	Width      int
	Height     int
	VideoCodec string
	VideoRange string
	FrameRate  float64
	Bandwidth  int
	Duration   time.Duration
}

// probeLocalVideoFile parses only the MP4/M4V container header (lazy-skipping
// mdat via io.ReadSeeker) so downloaded music videos report their real tier,
// codec, HDR/Dolby Vision dynamic range, frame rate, and bitrate in <1 ms.
func probeLocalVideoFile(path string, fileSize int64) (localVideoProbe, bool) {
	f, err := os.Open(path)
	if err != nil {
		return localVideoProbe{}, false
	}
	defer f.Close()

	mp4File, err := mp4ff.DecodeFile(f, mp4ff.WithDecodeMode(mp4ff.DecModeLazyMdat))
	if err != nil || mp4File == nil || mp4File.Moov == nil {
		return localVideoProbe{}, false
	}

	var out localVideoProbe
	if mvhd := mp4File.Moov.Mvhd; mvhd != nil && mvhd.Timescale > 0 && mvhd.Duration > 0 {
		out.Duration = time.Duration(float64(mvhd.Duration) / float64(mvhd.Timescale) * float64(time.Second))
	}

	for _, trak := range mp4File.Moov.Traks {
		if trak == nil || trak.Mdia == nil || trak.Mdia.Hdlr == nil || trak.Mdia.Hdlr.HandlerType != "vide" {
			continue
		}
		if trak.Mdia.Minf == nil || trak.Mdia.Minf.Stbl == nil || trak.Mdia.Minf.Stbl.Stsd == nil {
			continue
		}
		vse := firstVisualSampleEntry(trak.Mdia.Minf.Stbl.Stsd)
		if vse == nil {
			continue
		}

		w, h := int(vse.Width), int(vse.Height)
		if vse.Pasp != nil && vse.Pasp.HSpacing > 0 && vse.Pasp.VSpacing > 0 && vse.Pasp.HSpacing != vse.Pasp.VSpacing {
			w = int(math.Round(float64(w) * float64(vse.Pasp.HSpacing) / float64(vse.Pasp.VSpacing)))
		}
		out.Width = w
		out.Height = h
		out.VideoCodec = strings.TrimSpace(vse.Type())
		out.VideoRange = probeVisualRange(vse)
		out.Quality = videoTierFromDimensions(w, h)

		var trackDurSec float64
		if mdhd := trak.Mdia.Mdhd; mdhd != nil && mdhd.Timescale > 0 && mdhd.Duration > 0 {
			trackDurSec = float64(mdhd.Duration) / float64(mdhd.Timescale)
			if out.Duration <= 0 {
				out.Duration = time.Duration(trackDurSec * float64(time.Second))
			}
		}
		if trackDurSec <= 0 && out.Duration > 0 {
			trackDurSec = out.Duration.Seconds()
		}

		var videoBytes uint64
		if stsz := trak.Mdia.Minf.Stbl.Stsz; stsz != nil && stsz.SampleNumber > 0 {
			if trackDurSec > 0 {
				fps := float64(stsz.SampleNumber) / trackDurSec
				if fps >= 1 && fps <= 240 {
					out.FrameRate = roundFrameRate(fps)
				}
			}
			if stsz.SampleUniformSize > 0 {
				videoBytes = uint64(stsz.SampleUniformSize) * uint64(stsz.SampleNumber)
			} else {
				for _, sz := range stsz.SampleSize {
					videoBytes += uint64(sz)
				}
			}
		}
		switch {
		case videoBytes > 0 && trackDurSec > 0:
			out.Bandwidth = int(math.Round(float64(videoBytes) * 8 / trackDurSec))
		case vse.Btrt != nil && vse.Btrt.AvgBitrate > 0:
			out.Bandwidth = int(vse.Btrt.AvgBitrate)
		case fileSize > 0 && trackDurSec > 0:
			out.Bandwidth = int(math.Round(float64(fileSize) * 8 / trackDurSec))
		}
		return out, out.Quality != "" || out.VideoCodec != ""
	}
	return localVideoProbe{}, false
}

func firstVisualSampleEntry(stsd *mp4ff.StsdBox) *mp4ff.VisualSampleEntryBox {
	for _, child := range stsd.Children {
		if vse, ok := child.(*mp4ff.VisualSampleEntryBox); ok {
			return vse
		}
	}
	return nil
}

func probeVisualRange(vse *mp4ff.VisualSampleEntryBox) string {
	lowCodec := strings.ToLower(strings.TrimSpace(vse.Type()))
	if vse.DoViConfig != nil || strings.HasPrefix(lowCodec, "dvh") {
		return "DV"
	}
	for _, child := range vse.Children {
		switch box := child.(type) {
		case *mp4ff.DoViConfigurationBox:
			return "DV"
		case *mp4ff.ColrBox:
			switch box.TransferCharacteristics {
			case 16:
				return "PQ"
			case 18:
				return "HLG"
			}
		default:
			t := strings.ToLower(child.Type())
			if t == "dvcc" || t == "dvvc" || t == "dvwc" {
				return "DV"
			}
		}
	}
	if vse.Mdcv != nil || vse.Clli != nil {
		return "PQ"
	}
	return "SDR"
}

func videoTierFromDimensions(w, h int) string {
	eff := hls.VideoVariant{Width: w, Height: h}.EffectiveHeight()
	switch {
	case eff >= 2160:
		return "2160p"
	case eff >= 1080:
		return "1080p"
	case eff >= 720:
		return "720p"
	case eff >= 480:
		return "480p"
	case eff > 0:
		return "sd"
	default:
		return ""
	}
}

func roundFrameRate(fps float64) float64 {
	// Snap common NTSC/cinema fractional rates cleanly by nearest match while
	// keeping 23.976/24, 29.97/30, and 59.94/60 strictly distinct.
	standard := []float64{23.976, 24, 25, 29.97, 30, 48, 50, 59.94, 60, 120}
	best, bestDiff := 0.0, 0.015
	for _, s := range standard {
		if d := math.Abs(fps - s); d < bestDiff {
			best, bestDiff = s, d
		}
	}
	if best > 0 {
		return best
	}
	return math.Round(fps*100) / 100
}

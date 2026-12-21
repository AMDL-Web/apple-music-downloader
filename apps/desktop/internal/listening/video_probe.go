//go:build !js

package listening

import (
	"os"
	"strings"
	"time"

	"github.com/SyngUp/amcore-hiro-go/hls"
	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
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

// probeLocalVideoFile reads MP4/M4V video track parameters via amcore's
// zero-load ReadAt box header walker (mp4.ProbeVideoInfo) so downloaded music
// videos report their real tier, codec, dynamic range, frame rate, and bitrate.
func probeLocalVideoFile(path string, fileSize int64) (localVideoProbe, bool) {
	f, err := os.Open(path)
	if err != nil {
		return localVideoProbe{}, false
	}
	defer f.Close()

	if fileSize <= 0 {
		st, err := f.Stat()
		if err != nil || st.Size() <= 0 {
			return localVideoProbe{}, false
		}
		fileSize = st.Size()
	}
	info, err := ammp4.ProbeVideoInfo(f, fileSize)
	if err != nil {
		return localVideoProbe{}, false
	}

	w, h := info.DisplayWidth, info.DisplayHeight
	if w <= 0 {
		w = info.Width
	}
	if h <= 0 {
		h = info.Height
	}
	out := localVideoProbe{
		Quality:    videoTierFromDimensions(w, h),
		Width:      w,
		Height:     h,
		VideoCodec: strings.TrimSpace(info.Codec),
		VideoRange: info.VideoRange,
		FrameRate:  info.FrameRate,
		Bandwidth:  info.Bitrate,
		Duration:   info.Duration,
	}
	return out, out.Quality != "" || out.VideoCodec != ""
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

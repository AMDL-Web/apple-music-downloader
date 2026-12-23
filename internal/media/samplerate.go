package media

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
)

// adoptedAudioInfo carries the container-level codec and quality metadata read
// from an existing output file (or simulated commit) via header-only ReadAt,
// allowing early skip-existing adoption without fetching catalog/manifest metadata.
type adoptedAudioInfo struct {
	entry      string
	codec      string
	quality    string
	bitDepth   int
	sampleRate int
	bitrate    int
}

func probeMP4AudioInfo(path string) (ammp4.AudioStreamInfo, error) {
	f, err := os.Open(path)
	if err != nil {
		return ammp4.AudioStreamInfo{}, err
	}
	defer f.Close()
	stat, err := f.Stat()
	if err != nil {
		return ammp4.AudioStreamInfo{}, err
	}
	return ammp4.ProbeAudioInfo(f, stat.Size())
}

func probeMP4VideoInfo(path string) (ammp4.VideoStreamInfo, error) {
	f, err := os.Open(path)
	if err != nil {
		return ammp4.VideoStreamInfo{}, err
	}
	defer f.Close()
	stat, err := f.Stat()
	if err != nil {
		return ammp4.VideoStreamInfo{}, err
	}
	return ammp4.ProbeVideoInfo(f, stat.Size())
}

func normalizeVideoCodecTag(tag string) string {
	switch strings.ToLower(strings.TrimSpace(tag)) {
	case "avc1", "avc3":
		return "h264"
	case "hvc1", "hev1", "dvh1", "dvhe":
		return "hevc"
	default:
		if s := strings.ToLower(strings.TrimSpace(tag)); s != "" {
			return s
		}
		return "m4v"
	}
}

func videoQualityFromDimensions(width, height int) string {
	switch {
	case height >= 2000 || width >= 3200:
		return "2160p"
	case height >= 1000 || width >= 1600:
		return "1080p"
	case height >= 680 || width >= 1100:
		return "720p"
	case height >= 440 || width >= 700:
		return "480p"
	case height > 0:
		return "sd"
	default:
		return ""
	}
}

// readSampleRate is the sample rate in Hz that the audio sample entry of the
// MP4 at path declares. It reads box headers only, never the audio data or
// embedded artwork, so it costs microseconds next to the decode check. The
// entry's rate field is 16 bits wide, which holds every rate a lossy stream
// has but not 96 kHz; ALAC takes its rate from the manifest instead.
func readSampleRate(path string) (int, error) {
	info, err := probeMP4AudioInfo(path)
	if err != nil {
		return 0, err
	}
	switch info.Codec {
	case "mp4a", "ec-3", "ac-3":
		if info.SampleRate > 0 {
			return info.SampleRate, nil
		}
	}
	return 0, errors.New("no audio sample entry with a sample rate")
}

// readSampleEntry is the type of the audio sample entry of the MP4 at path
// ("alac", "mp4a", "ec-3" or "ac-3"), reading box headers only, as
// readSampleRate does.
func readSampleEntry(path string) (string, error) {
	info := readAdoptedAudioInfo(path)
	if info.entry == "" {
		return "", errors.New("no audio sample entry")
	}
	return info.entry, nil
}

// readAdoptedAudioInfo reads the container codec and (for ALAC/FLAC) exact bit
// depth / sample rate from path using headers only.
func readAdoptedAudioInfo(path string) adoptedAudioInfo {
	if isFLACFilePath(path) || isFLACMagic(path) {
		if si, err := readFLACStreamInfo(path); err == nil {
			info := adoptedAudioInfo{
				entry:      "flac",
				codec:      "flac",
				bitDepth:   si.BitsPerSample,
				sampleRate: si.SampleRate,
			}
			if si.BitsPerSample > 0 && si.SampleRate > 0 {
				info.quality = fmt.Sprintf("%d-bit/%d kHz", si.BitsPerSample, si.SampleRate/1000)
			}
			return info
		}
		return adoptedAudioInfo{}
	}
	ext := strings.ToLower(filepath.Ext(path))
	if ext == ".mp3" {
		if sr, br, ok := probeMP3File(path, 0); ok {
			out := adoptedAudioInfo{entry: "mp3", codec: "mp3", sampleRate: sr, bitrate: br}
			if br > 0 {
				out.quality = fmt.Sprintf("MP3 %d kbps", (br+500)/1000)
			}
			return out
		}
		return adoptedAudioInfo{}
	}
	if ext == ".m4v" || ext == ".mp4" {
		if vinfo, err := probeMP4VideoInfo(path); err == nil && vinfo.Codec != "" {
			out := adoptedAudioInfo{
				entry:   strings.ToLower(strings.TrimSpace(vinfo.Codec)),
				codec:   normalizeVideoCodecTag(vinfo.Codec),
				quality: videoQualityFromDimensions(vinfo.Width, vinfo.Height),
			}
			if ainfo, aerr := probeMP4AudioInfo(path); aerr == nil && ainfo.SampleRate > 0 {
				out.sampleRate = ainfo.SampleRate
			}
			return out
		}
		if ext == ".m4v" {
			return adoptedAudioInfo{codec: "m4v"}
		}
	}
	info, err := probeMP4AudioInfo(path)
	if err != nil {
		return adoptedAudioInfo{}
	}
	switch info.Codec {
	case "alac":
		out := adoptedAudioInfo{entry: "alac", codec: "alac", bitDepth: info.BitDepth, sampleRate: info.SampleRate}
		if info.BitDepth > 0 && info.SampleRate > 0 {
			out.quality = fmt.Sprintf("%d-bit/%d kHz", info.BitDepth, info.SampleRate/1000)
		}
		return out
	case "ec-3":
		return adoptedAudioInfo{entry: "ec-3", codec: "ec3", sampleRate: info.SampleRate}
	case "ac-3":
		return adoptedAudioInfo{entry: "ac-3", codec: "ac3", sampleRate: info.SampleRate}
	case "mp4a":
		return adoptedAudioInfo{entry: "mp4a", sampleRate: info.SampleRate}
	}
	return adoptedAudioInfo{}
}

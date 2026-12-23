//go:build !js

package recognize

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/tphakala/go-flac/pcm"
	"github.com/tphakala/go-mp3"
)

const (
	// MaxAudioFileBytes bounds uploaded audio clips for recognition (64 MiB).
	MaxAudioFileBytes = 64 << 20
	// maxDecodeSeconds caps decoded audio length to 5 minutes to bound memory.
	maxDecodeSeconds = 300
)

// ErrUnsupportedAudioFormat reports an audio container/codec that could not be decoded.
var ErrUnsupportedAudioFormat = errors.New("recognize: unsupported audio format")

// DecodeTo16kMono decodes WAV, FLAC, or MP3 audio bytes in pure Go, falling
// back to ffmpeg (when installed) for M4A/AAC/ALAC/OGG/Opus/MP4 clips.
func DecodeTo16kMono(ctx context.Context, filename string, data []byte) ([]int16, error) {
	if len(data) == 0 {
		return nil, fmt.Errorf("%w: empty audio", ErrUnsupportedAudioFormat)
	}
	if len(data) > MaxAudioFileBytes {
		return nil, fmt.Errorf("%w: file exceeds %d MiB", ErrUnsupportedAudioFormat, MaxAudioFileBytes>>20)
	}

	ext := strings.ToLower(filepath.Ext(filename))
	switch {
	case isWAV(data) || ext == ".wav":
		if samples, err := decodeWAV(data); err == nil {
			return samples, nil
		}
	case isFLAC(data) || ext == ".flac":
		if samples, err := decodeFLAC(data); err == nil {
			return samples, nil
		}
	case isMP3(data) || ext == ".mp3":
		if samples, err := decodeMP3(data); err == nil {
			return samples, nil
		}
	}

	return decodeWithFFmpeg(ctx, ext, data)
}

func isWAV(b []byte) bool {
	return len(b) >= 12 && string(b[0:4]) == "RIFF" && string(b[8:12]) == "WAVE"
}

func isFLAC(b []byte) bool {
	return len(b) >= 4 && string(b[0:4]) == "fLaC"
}

func isMP3(b []byte) bool {
	if len(b) >= 3 && string(b[0:3]) == "ID3" {
		return true
	}
	return len(b) >= 2 && b[0] == 0xff && (b[1]&0xe0) == 0xe0
}

func decodeWAV(data []byte) ([]int16, error) {
	if !isWAV(data) {
		return nil, fmt.Errorf("%w: not a WAV file", ErrUnsupportedAudioFormat)
	}
	var (
		audioFormat   uint16
		channels      uint16
		sampleRate    uint32
		bitsPerSample uint16
		pcmBytes      []byte
	)
	pos := 12
	for pos+8 <= len(data) {
		id := string(data[pos : pos+4])
		size := int(binary.LittleEndian.Uint32(data[pos+4 : pos+8]))
		pos += 8
		if size < 0 || pos+size > len(data) {
			size = len(data) - pos
		}
		chunk := data[pos : pos+size]
		switch id {
		case "fmt ":
			if len(chunk) >= 16 {
				audioFormat = binary.LittleEndian.Uint16(chunk[0:2])
				channels = binary.LittleEndian.Uint16(chunk[2:4])
				sampleRate = binary.LittleEndian.Uint32(chunk[4:8])
				bitsPerSample = binary.LittleEndian.Uint16(chunk[14:16])
				// WAVE_FORMAT_EXTENSIBLE (0xFFFE): read SubFormat GUID's first 2 bytes.
				if audioFormat == 0xfffe && len(chunk) >= 26 {
					audioFormat = binary.LittleEndian.Uint16(chunk[24:26])
				}
			}
		case "data":
			pcmBytes = chunk
		}
		pos += size
		if size%2 == 1 && pos < len(data) {
			pos++
		}
	}
	if channels == 0 || sampleRate == 0 || len(pcmBytes) == 0 {
		return nil, fmt.Errorf("%w: incomplete WAV", ErrUnsupportedAudioFormat)
	}

	bytesPerSample := int(bitsPerSample) / 8
	if bytesPerSample <= 0 {
		return nil, fmt.Errorf("%w: invalid WAV bit depth %d", ErrUnsupportedAudioFormat, bitsPerSample)
	}
	frameBytes := bytesPerSample * int(channels)
	totalFrames := len(pcmBytes) / frameBytes
	maxFrames := int(sampleRate) * maxDecodeSeconds
	if totalFrames > maxFrames {
		totalFrames = maxFrames
	}
	samples := make([]float32, totalFrames*int(channels))

	switch {
	case audioFormat == 1 && bitsPerSample == 8:
		for i := range samples {
			samples[i] = (float32(pcmBytes[i]) - 128.0) / 128.0
		}
	case audioFormat == 1 && bitsPerSample == 16:
		for i := range samples {
			v := int16(binary.LittleEndian.Uint16(pcmBytes[i*2 : i*2+2]))
			samples[i] = float32(v) / 32768.0
		}
	case audioFormat == 1 && bitsPerSample == 24:
		for i := range samples {
			o := i * 3
			v := int32(pcmBytes[o]) | int32(pcmBytes[o+1])<<8 | int32(int8(pcmBytes[o+2]))<<16
			samples[i] = float32(v) / 8388608.0
		}
	case audioFormat == 1 && bitsPerSample == 32:
		for i := range samples {
			v := int32(binary.LittleEndian.Uint32(pcmBytes[i*4 : i*4+4]))
			samples[i] = float32(v) / 2147483648.0
		}
	case audioFormat == 3 && bitsPerSample == 32:
		for i := range samples {
			samples[i] = math.Float32frombits(binary.LittleEndian.Uint32(pcmBytes[i*4 : i*4+4]))
		}
	default:
		return nil, fmt.Errorf("%w: unsupported WAV format %d/%d-bit", ErrUnsupportedAudioFormat, audioFormat, bitsPerSample)
	}

	return DownmixAndResampleTo16k(samples, int(channels), int(sampleRate)), nil
}

func decodeFLAC(data []byte) ([]int16, error) {
	dec, err := pcm.NewDecoder(bytes.NewReader(data), pcm.WithConvertTo(16))
	if err != nil {
		return nil, err
	}
	info := dec.Info()
	ch := int(info.Channels)
	sr := int(info.SampleRate)
	if ch <= 0 || sr <= 0 {
		return nil, fmt.Errorf("%w: invalid FLAC stream info", ErrUnsupportedAudioFormat)
	}

	maxSamples := sr * ch * maxDecodeSeconds
	buf := make([]byte, 32768)
	var samples []float32
	for len(samples) < maxSamples {
		n, err := dec.Read(buf)
		if n > 0 {
			pairs := n / 2
			if len(samples)+pairs > maxSamples {
				pairs = maxSamples - len(samples)
			}
			for i := range pairs {
				v := int16(binary.LittleEndian.Uint16(buf[i*2 : i*2+2]))
				samples = append(samples, float32(v)/32768.0)
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	if len(samples) == 0 {
		return nil, fmt.Errorf("%w: empty FLAC audio", ErrUnsupportedAudioFormat)
	}
	return DownmixAndResampleTo16k(samples, ch, sr), nil
}

func decodeMP3(data []byte) ([]int16, error) {
	dec := mp3.NewDecoder()
	frameBuf := make([]float32, mp3.FrameSize*2)
	var (
		samples    []float32
		channels   int
		sampleRate int
		pos        int
	)
	for pos < len(data) {
		n, info, err := dec.DecodeFrame(data[pos:], frameBuf)
		if info.FrameBytes <= 0 {
			if err != nil {
				break
			}
			pos++
			continue
		}
		pos += info.FrameBytes
		if err != nil || n <= 0 || info.Channels <= 0 || info.SampleRate <= 0 {
			continue
		}
		if channels == 0 {
			channels = info.Channels
			sampleRate = info.SampleRate
		}
		if info.Channels != channels || info.SampleRate != sampleRate {
			continue
		}
		samples = append(samples, frameBuf[:n*channels]...)
		if len(samples) >= sampleRate*channels*maxDecodeSeconds {
			break
		}
	}
	if channels == 0 || sampleRate == 0 || len(samples) == 0 {
		return nil, fmt.Errorf("%w: invalid MP3 stream", ErrUnsupportedAudioFormat)
	}
	return DownmixAndResampleTo16k(samples, channels, sampleRate), nil
}

func decodeWithFFmpeg(ctx context.Context, ext string, data []byte) ([]int16, error) {
	ffmpegPath, err := exec.LookPath("ffmpeg")
	if err != nil {
		return nil, fmt.Errorf("%w: install ffmpeg to decode %s files (WAV, FLAC, and MP3 work natively)", ErrUnsupportedAudioFormat, ext)
	}
	pattern := "amdl-rec-*"
	if ext != "" && len(ext) <= 8 && !strings.ContainsAny(ext, `/\`) {
		pattern += ext
	}
	tmp, err := os.CreateTemp("", pattern)
	if err != nil {
		return nil, err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return nil, err
	}
	if err := tmp.Close(); err != nil {
		return nil, err
	}

	cmd := exec.CommandContext(ctx, ffmpegPath,
		"-v", "error",
		"-nostdin",
		"-i", tmpPath,
		"-vn",
		"-t", fmt.Sprintf("%d", maxDecodeSeconds),
		"-ac", "1",
		"-ar", fmt.Sprintf("%d", TargetSampleRate),
		"-f", "s16le",
		"pipe:1",
	)
	var out, errBuf bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errBuf
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errBuf.String())
		if msg == "" {
			msg = err.Error()
		}
		return nil, fmt.Errorf("%w: %s", ErrUnsupportedAudioFormat, msg)
	}
	raw := out.Bytes()
	if len(raw) < 2 {
		return nil, fmt.Errorf("%w: no audio stream found", ErrUnsupportedAudioFormat)
	}
	n := len(raw) / 2
	pcmOut := make([]int16, n)
	for i := range n {
		pcmOut[i] = int16(binary.LittleEndian.Uint16(raw[i*2 : i*2+2]))
	}
	return pcmOut, nil
}

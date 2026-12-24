// Package cloudprobe parses M4A, MP3, and FLAC metadata, stream traits, and
// embedded artwork purely in memory so both the backend and desktop/Wasm UI
// share a single zero-cgo implementation.
package cloudprobe

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	"image/png"
	"io"
	"path/filepath"
	"strconv"
	"strings"

	mp4ff "github.com/Eyevinn/mp4ff/mp4"
	"github.com/SyngUp/amcore-hiro-go/cloudlibrary"
	"github.com/SyngUp/amcore-hiro-go/mp4"
	"golang.org/x/image/draw"
)

// MaxArtworkDimension is the maximum width/height for normalized PNG artwork.
const MaxArtworkDimension = 1200

var (
	ErrInvalidRequest    = errors.New("cloudprobe: invalid request")
	ErrUnsupportedFormat = errors.New("cloudprobe: unsupported audio format or codec")
)

// NormalizeArtwork decodes JPEG or PNG artwork, caps dimensions to
// MaxArtworkDimension while preserving aspect ratio, and encodes PNG bytes.
func NormalizeArtwork(data []byte) ([]byte, error) {
	if len(data) == 0 {
		return nil, nil
	}
	cfg, kind, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || kind != "jpeg" && kind != "png" || cfg.Width < 1 || cfg.Height < 1 || cfg.Width > 40000000/cfg.Height {
		return nil, fmt.Errorf("%w: invalid or oversized artwork", ErrInvalidRequest)
	}
	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("%w: artwork: %w", ErrInvalidRequest, err)
	}
	if side := max(cfg.Width, cfg.Height); side > MaxArtworkDimension {
		w, h := max(1, MaxArtworkDimension*cfg.Width/side), max(1, MaxArtworkDimension*cfg.Height/side)
		dst := image.NewRGBA(image.Rect(0, 0, w, h))
		draw.ApproxBiLinear.Scale(dst, dst.Bounds(), src, src.Bounds(), draw.Src, nil)
		src = dst
	}
	var out bytes.Buffer
	err = png.Encode(&out, src)
	return out.Bytes(), err
}

// Year parses the leading four-digit year from an ISO date or year string.
func Year(date string) int {
	if len(date) < 4 {
		return 0
	}
	n, _ := strconv.Atoi(date[:4])
	return n
}

// Audio probes in-memory audio bytes for supported M4A/MP3/FLAC cloud uploads.
func Audio(path string, data []byte, strict *bool) (cloudlibrary.UploadRequest, error) {
	req := cloudlibrary.UploadRequest{Audio: data}
	m := &req.Metadata
	m.Filename = filepath.Base(path)
	ext := strings.ToLower(filepath.Ext(path))
	if strict != nil && *strict && ext != ".m4a" && ext != ".mp4" {
		return req, ErrInvalidRequest
	}
	var err error
	switch ext {
	case ".m4a", ".mp4":
		err = probeM4A(&req)
		req.StrictAppleMP4Padding = m.AudioCodec == cloudlibrary.CodecAAC
		if strict != nil {
			req.StrictAppleMP4Padding = *strict
		}
	case ".flac":
		err = probeFLAC(&req)
	case ".mp3":
		err = probeMP3(&req)
	default:
		return req, ErrUnsupportedFormat
	}
	if err != nil {
		return req, fmt.Errorf("%w: %w", ErrUnsupportedFormat, err)
	}
	if m.SampleRate <= 0 || m.DurationMS <= 0 {
		return req, ErrUnsupportedFormat
	}
	if m.BitRateKbps == 0 {
		m.BitRateKbps = max(1, 8*len(data)/m.DurationMS)
	}
	return req, nil
}

// SupportedMP4 verifies that an MP4 container carries an AAC or ALAC stream.
func SupportedMP4(r io.ReaderAt, size int64) (mp4.AudioStreamInfo, error) {
	info, err := mp4.ProbeAudioInfo(r, size)
	if err != nil {
		return info, fmt.Errorf("%w: %w", ErrUnsupportedFormat, err)
	}
	if info.Codec != "mp4a" && info.Codec != "alac" {
		return info, fmt.Errorf("%w: sample entry %q", ErrUnsupportedFormat, info.Codec)
	}
	return info, nil
}

func probeM4A(req *cloudlibrary.UploadRequest) error {
	r := bytes.NewReader(req.Audio)
	info, err := SupportedMP4(r, r.Size())
	if err != nil {
		return err
	}
	m := &req.Metadata
	m.Format = cloudlibrary.FormatM4A
	m.AudioCodec = cloudlibrary.CodecAAC
	if info.Codec == "alac" {
		m.AudioCodec = cloudlibrary.CodecALAC
	}
	m.SampleRate = info.SampleRate
	tags, err := mp4.ReadTags(r, r.Size())
	if err != nil {
		return err
	}
	m.Title, m.Artist, m.Album, m.AlbumArtist = tags.Title, tags.Artist, tags.Album, tags.AlbumArtist
	m.Genre, m.Composer, m.Year, m.Compilation, m.AlbumID = tags.Genre, tags.Composer, Year(tags.Date), tags.Compilation, tags.AlbumID
	m.TrackNumber, m.TrackCount, m.DiscNumber, m.DiscCount = tags.TrackNumber, tags.TrackTotal, tags.DiscNumber, tags.DiscTotal
	if len(tags.Pictures) > 0 {
		req.Artwork = tags.Pictures[0].Data
	}
	moov := boxBody(req.Audio, "moov")
	mvhd := boxBody(moov, "mvhd")
	m.DurationMS = headerDuration(mvhd)
	if m.DurationMS == 0 {
		m.DurationMS = headerDuration(boxBody(boxBody(boxBody(moov, "trak"), "mdia"), "mdhd"))
	}
	payload, err := cloudlibrary.ExtractMP4MdatPayload(req.Audio)
	if err != nil {
		return err
	}
	if m.DurationMS > 0 {
		m.BitRateKbps = max(1, len(payload)*8/m.DurationMS)
	}
	return nil
}

func boxBody(b []byte, name string) []byte {
	for len(b) >= 8 {
		h, err := mp4ff.DecodeHeader(bytes.NewReader(b))
		if err != nil || h.Size > uint64(len(b)) || h.Size < uint64(h.Hdrlen) {
			return nil
		}
		if h.Name == name {
			return b[h.Hdrlen:h.Size]
		}
		b = b[h.Size:]
	}
	return nil
}

func headerDuration(b []byte) int {
	if len(b) < 20 {
		return 0
	}
	scale, duration := be.Uint32(b[12:]), uint64(be.Uint32(b[16:]))
	if b[0] == 1 {
		if len(b) < 32 {
			return 0
		}
		scale, duration = be.Uint32(b[20:]), be.Uint64(b[24:])
	}
	if scale == 0 || duration > uint64(scale)*86400 {
		return 0
	}
	return int(duration * 1000 / uint64(scale))
}

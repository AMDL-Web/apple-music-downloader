// Package flacprobe shares AMDL's header-only FLAC validation across jobs and media.
package flacprobe

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// Info holds the core audio properties parsed from a FLAC STREAMINFO
// metadata block (header-only, 42 bytes total).
type Info struct {
	SampleRate    int
	Channels      int
	BitsPerSample int
	TotalSamples  uint64
}

// Read validates the FLAC file structure (fLaC magic, exact
// 34-byte STREAMINFO block, complete metadata block chain within file bounds,
// and first audio frame sync word when audio samples are declared) without
// scanning audio frames or decoding artwork.
func Read(f io.ReaderAt, fileSize int64) (Info, error) {
	var (
		validHeader   bool
		dupStreamInfo bool
	)
	audioStart, err := Walk(f, fileSize, func(typ byte, _ bool, start, length int64) {
		if start == 4 {
			validHeader = typ == 0 && length == 34
		} else if typ == 0 {
			dupStreamInfo = true
		}
	})
	if err != nil {
		return Info{}, err
	}
	if !validHeader || dupStreamInfo {
		return Info{}, errors.New("invalid or missing FLAC STREAMINFO block")
	}
	var body [34]byte
	if _, err := f.ReadAt(body[:], 8); err != nil {
		return Info{}, fmt.Errorf("read FLAC STREAMINFO body: %w", err)
	}
	// Bytes 10..17 of STREAMINFO body pack:
	//   sample_rate   (20 bits)
	//   channels - 1  ( 3 bits)
	//   bps - 1       ( 5 bits)
	//   total_samples (36 bits)
	packed := binary.BigEndian.Uint64(body[10:18])
	sampleRate := int((packed >> 44) & 0xFFFFF)
	channels := int((packed>>41)&0x7) + 1
	bps := int((packed>>36)&0x1F) + 1
	totalSamples := packed & 0xFFFFFFFFF
	if sampleRate <= 0 || channels < 1 || channels > 8 || bps < 4 || bps > 32 {
		return Info{}, errors.New("invalid FLAC STREAMINFO parameters")
	}
	// Reject truncated FLAC files that only hold metadata headers without any
	// audio frame bytes or without a valid RFC 9639 frame sync code (0xFFF8/9).
	if fileSize-audioStart < 2 {
		return Info{}, errors.New("truncated FLAC stream: missing audio frames")
	}
	var syncHdr [2]byte
	if _, err := f.ReadAt(syncHdr[:], audioStart); err != nil {
		return Info{}, fmt.Errorf("read FLAC first frame header: %w", err)
	}
	if syncHdr[0] != 0xFF || (syncHdr[1]&0xFE) != 0xF8 {
		return Info{}, errors.New("invalid FLAC first frame sync code")
	}
	return Info{
		SampleRate:    sampleRate,
		Channels:      channels,
		BitsPerSample: bps,
		TotalSamples:  totalSamples,
	}, nil
}

// Walk parses the metadata block directory at the beginning
// of r without touching audio frames. Returns the file offset
// where the first audio frame starts.
func Walk(r io.ReaderAt, fileSize int64, visit func(byte, bool, int64, int64)) (int64, error) {
	if fileSize < 42 {
		return 0, errors.New("file too small to be FLAC")
	}
	var magic [4]byte
	if _, err := r.ReadAt(magic[:], 0); err != nil {
		return 0, err
	}
	if string(magic[:]) != "fLaC" {
		return 0, errors.New("missing fLaC magic")
	}

	off := int64(4)
	for {
		if fileSize-off < 4 {
			return 0, errors.New("truncated FLAC metadata block header")
		}
		var hdr [4]byte
		if _, err := r.ReadAt(hdr[:], off); err != nil {
			return 0, err
		}
		isLast := (hdr[0] & 0x80) != 0
		typ := hdr[0] & 0x7f
		if typ == 127 {
			return 0, errors.New("invalid FLAC metadata block type 127")
		}
		length := int64(hdr[1])<<16 | int64(hdr[2])<<8 | int64(hdr[3])
		payloadOff := off + 4
		if fileSize-payloadOff < length {
			return 0, errors.New("FLAC metadata block extends past EOF")
		}
		if visit != nil {
			visit(typ, isLast, off, length)
		}
		off = payloadOff + length
		if isLast {
			return off, nil
		}
	}
}

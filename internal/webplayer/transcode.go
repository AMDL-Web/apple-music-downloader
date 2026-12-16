package webplayer

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"

	mp4ff "github.com/Eyevinn/mp4ff/mp4"
	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
	flacpcm "github.com/tphakala/go-flac/pcm"
)

// alacToFLACChannelOrder maps RFC 9639 §9.1.3 FLAC channel indices to Apple
// ALAC default element order.
func alacToFLACChannelOrder(channels int) ([]int, bool) {
	switch channels {
	case 1:
		return []int{0}, true
	case 2:
		return []int{0, 1}, true
	case 3:
		return []int{1, 2, 0}, true
	case 5:
		return []int{1, 2, 0, 3, 4}, true
	case 6:
		return []int{1, 2, 0, 5, 3, 4}, true
	case 7:
		return []int{1, 2, 0, 6, 3, 4, 5}, true
	case 8:
		return []int{1, 2, 0, 7, 5, 6, 3, 4}, true
	default:
		return nil, false
	}
}

func packInterleavedLE(dst []byte, chans [][]int32, chanOrder []int, n, bytesPerSample int) {
	numCh := len(chanOrder)
	out := 0
	switch bytesPerSample {
	case 1:
		for i := range n {
			for _, srcCh := range chanOrder {
				dst[out] = byte(chans[srcCh][i])
				out++
			}
		}
	case 2:
		for i := range n {
			for _, srcCh := range chanOrder {
				v := uint16(int16(chans[srcCh][i]))
				dst[out] = byte(v)
				dst[out+1] = byte(v >> 8)
				out += 2
			}
		}
	case 3:
		for i := range n {
			for _, srcCh := range chanOrder {
				v := uint32(chans[srcCh][i])
				dst[out] = byte(v)
				dst[out+1] = byte(v >> 8)
				dst[out+2] = byte(v >> 16)
				out += 3
			}
		}
	case 4:
		for i := range n {
			for _, srcCh := range chanOrder {
				binary.LittleEndian.PutUint32(dst[out:out+4], uint32(chans[srcCh][i]))
				out += 4
			}
		}
	default:
		_ = numCh
	}
}

type writeOnly struct{ io.Writer }

// patchFLACTotalSamples updates the 36-bit total_samples field inside the
// 34-byte STREAMINFO block (bytes 18..25 of the FLAC file) without altering
// block sizes or file length, so streaming readers see a spec-legal header
// from byte 0 while subsequent Range requests get exact total duration.
func patchFLACTotalSamples(ws io.WriteSeeker, sampleRate, channels, bitDepth int, totalSamples uint64) {
	if ws == nil || totalSamples == 0 || sampleRate <= 0 || channels < 1 || bitDepth < 4 {
		return
	}
	if _, err := ws.Seek(18, io.SeekStart); err != nil {
		return
	}
	packed := (uint64(sampleRate)&0xFFFFF)<<44 |
		(uint64(channels-1)&0x7)<<41 |
		(uint64(bitDepth-1)&0x1F)<<36 |
		(totalSamples & 0xFFFFFFFFF)
	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], packed)
	_, _ = ws.Write(buf[:])
}

// transcodeLocalALACToFLAC decodes a regular M4A ALAC file and encodes a
// lossless FLAC stream (level 0) into dst. Using a non-seekable writer wrapper
// forces go-flac to emit a spec-legal STREAMINFO upfront so progressive HTTP
// readers can start decoding immediately.
func transcodeLocalALACToFLAC(ctx context.Context, srcPath string, dst io.WriteSeeker) error {
	f, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	layout, err := ammp4.InspectMP4Layout(f, st.Size())
	if err != nil {
		return fmt.Errorf("inspect ALAC layout: %w", err)
	}
	var track *ammp4.SoundTrackInfo
	for i := range layout.Tracks {
		if layout.Tracks[i].Format == "alac" && layout.Tracks[i].ALAC != nil {
			track = &layout.Tracks[i]
			break
		}
	}
	if track == nil {
		return errors.New("source file has no ALAC track")
	}
	params := *track.ALAC
	sampleRate := int(params.SampleRate)
	if sampleRate <= 0 {
		return errors.New("ALAC track reports no sample rate")
	}
	chanOrder, ok := alacToFLACChannelOrder(int(params.Channels))
	if !ok {
		return fmt.Errorf("unsupported ALAC channel count %d", params.Channels)
	}
	dec, err := ammp4.NewALACDecoder(params)
	if err != nil {
		return err
	}
	enc, err := flacpcm.NewEncoder(writeOnly{dst}, flacpcm.Config{
		SampleRate:       sampleRate,
		Channels:         int(params.Channels),
		BitDepth:         int(params.SampleSize),
		CompressionLevel: 0,
	})
	if err != nil {
		return err
	}
	bytesPerSample := (int(params.SampleSize) + 7) / 8
	var pktBuf, pcmBuf []byte
	var totalSamples uint64
	for i, loc := range track.Samples {
		if i&31 == 0 && ctx.Err() != nil {
			return ctx.Err()
		}
		if loc.Size <= 0 {
			continue
		}
		if cap(pktBuf) < int(loc.Size) {
			pktBuf = make([]byte, loc.Size)
		} else {
			pktBuf = pktBuf[:loc.Size]
		}
		if _, err := f.ReadAt(pktBuf, loc.Offset); err != nil {
			return fmt.Errorf("read ALAC packet %d: %w", i, err)
		}
		chans, n, err := dec.DecodePacket(pktBuf)
		if err != nil {
			return fmt.Errorf("decode ALAC packet %d: %w", i, err)
		}
		if n <= 0 {
			continue
		}
		totalSamples += uint64(n)
		need := n * len(chanOrder) * bytesPerSample
		if cap(pcmBuf) < need {
			pcmBuf = make([]byte, need)
		} else {
			pcmBuf = pcmBuf[:need]
		}
		packInterleavedLE(pcmBuf, chans, chanOrder, n, bytesPerSample)
		if _, err := enc.Write(pcmBuf); err != nil {
			return err
		}
	}
	if err := enc.Close(); err != nil {
		return err
	}
	patchFLACTotalSamples(dst, sampleRate, int(params.Channels), int(params.SampleSize), totalSamples)
	return nil
}

// transcodeFragmentedALACToFLAC reads a decrypted fMP4 ALAC stream (as produced
// by amhelper) and writes lossless FLAC frames incrementally into dst so
// streaming HTTP readers can start playback immediately while the complete
// seekable FLAC file is finalized on disk.
func transcodeFragmentedALACToFLAC(ctx context.Context, src io.Reader, dst io.WriteSeeker, onProgress func()) error {
	br := bufio.NewReaderSize(src, 128<<10)
	var (
		params       ammp4.ALACParams
		hasParams    bool
		trex         *mp4ff.TrexBox
		dec          *ammp4.ALACDecoder
		enc          *flacpcm.Encoder
		chanOrder    []int
		bps          int
		pcmBuf       []byte
		pendingMoof  *mp4ff.MoofBox
		offset       uint64
		totalSamples uint64
	)

	initCodec := func(moov *mp4ff.MoovBox) error {
		if moov == nil {
			return errors.New("missing moov box")
		}
		if moov.Mvex != nil && len(moov.Mvex.Trexs) > 0 {
			trex = moov.Mvex.Trexs[0]
		}
		p, ok := extractALACParamsFromMoov(moov)
		if !ok {
			return errors.New("moov contains no ALAC sample entry")
		}
		params = p
		hasParams = true
		var err error
		chanOrder, ok = alacToFLACChannelOrder(int(params.Channels))
		if !ok {
			return fmt.Errorf("unsupported ALAC channel count %d", params.Channels)
		}
		dec, err = ammp4.NewALACDecoder(params)
		if err != nil {
			return err
		}
		enc, err = flacpcm.NewEncoder(writeOnly{dst}, flacpcm.Config{
			SampleRate:       int(params.SampleRate),
			Channels:         int(params.Channels),
			BitDepth:         int(params.SampleSize),
			CompressionLevel: 0,
		})
		if err != nil {
			return err
		}
		bps = (int(params.SampleSize) + 7) / 8
		return nil
	}

	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		box, err := mp4ff.DecodeBox(offset, br)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("decode fMP4 box: %w", err)
		}
		offset += box.Size()
		switch b := box.(type) {
		case *mp4ff.MoovBox:
			if !hasParams {
				if err := initCodec(b); err != nil {
					return err
				}
			}
		case *mp4ff.MoofBox:
			pendingMoof = b
		case *mp4ff.MdatBox:
			if !hasParams || pendingMoof == nil {
				pendingMoof = nil
				continue
			}
			frag := mp4ff.NewFragment()
			frag.AddChild(pendingMoof)
			frag.AddChild(b)
			pendingMoof = nil
			samples, err := frag.GetFullSamples(trex)
			if err != nil {
				return fmt.Errorf("extract fMP4 samples: %w", err)
			}
			for _, sample := range samples {
				if len(sample.Data) == 0 {
					continue
				}
				chans, n, err := dec.DecodePacket(sample.Data)
				if err != nil {
					return fmt.Errorf("decode ALAC fragment sample: %w", err)
				}
				if n <= 0 {
					continue
				}
				totalSamples += uint64(n)
				need := n * len(chanOrder) * bps
				if cap(pcmBuf) < need {
					pcmBuf = make([]byte, need)
				} else {
					pcmBuf = pcmBuf[:need]
				}
				packInterleavedLE(pcmBuf, chans, chanOrder, n, bps)
				if _, err := enc.Write(pcmBuf); err != nil {
					return err
				}
			}
			if onProgress != nil {
				onProgress()
			}
		}
	}
	if enc == nil {
		return errors.New("fMP4 stream contained no ALAC audio")
	}
	if err := enc.Close(); err != nil {
		return err
	}
	patchFLACTotalSamples(dst, int(params.SampleRate), int(params.Channels), int(params.SampleSize), totalSamples)
	return nil
}

func extractALACParamsFromMoov(moov *mp4ff.MoovBox) (ammp4.ALACParams, bool) {
	for _, trak := range moov.Traks {
		if trak.Mdia == nil || trak.Mdia.Minf == nil || trak.Mdia.Minf.Stbl == nil || trak.Mdia.Minf.Stbl.Stsd == nil {
			continue
		}
		for _, child := range trak.Mdia.Minf.Stbl.Stsd.Children {
			if child.Type() != "alac" {
				continue
			}
			var buf bytes.Buffer
			if err := child.Encode(&buf); err != nil {
				return ammp4.ALACParams{}, false
			}
			raw := buf.Bytes()
			// AudioSampleEntry header is 8 bytes box header + 28 bytes fields = 36 bytes;
			// followed by the nested 'alac' FullBox (8-byte header + 4-byte version/flags + 24-byte cookie).
			if len(raw) < 36+36 {
				continue
			}
			p, err := extractCookieFromALACSampleEntry(raw[36:])
			if err == nil {
				return p, true
			}
		}
	}
	return ammp4.ALACParams{}, false
}

func extractCookieFromALACSampleEntry(children []byte) (ammp4.ALACParams, error) {
	for off := 0; off+8 <= len(children); {
		sz := int(binary.BigEndian.Uint32(children[off : off+4]))
		if sz < 8 || off+sz > len(children) {
			break
		}
		typ := string(children[off+4 : off+8])
		if typ == "alac" && sz >= 12+24 {
			// FullBox: 8-byte header + 4-byte version/flags + 24-byte ALACSpecificConfig.
			return ammp4.ParseALACMagicCookie(children[off+12 : off+sz])
		}
		off += sz
	}
	return ammp4.ALACParams{}, errors.New("missing alac magic cookie box")
}

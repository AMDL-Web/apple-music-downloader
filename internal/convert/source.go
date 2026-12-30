//go:build !js

package convert

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/SyngUp/amcore-hiro-go/eac3"
	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
	_ "github.com/egoist/mygo/audio/aac" // registers AAC in MP4
	mygomp4 "github.com/egoist/mygo/audio/mp4"
	flacpcm "github.com/tphakala/go-flac/pcm"
)

// source is a song's decoded sound. Its channels are in the order of WAV and
// FLAC files: L R C LFE and then the surrounds.
type source struct {
	rate, channels int
	// read returns the next frames, one slice per channel, valid until the
	// next call, and io.EOF after the last.
	read  func() ([][]float32, error)
	close func() error
}

// openSource opens the audio of an .m4a (ALAC, AAC, AC-3 or E-AC-3) or .flac.
func openSource(path string) (_ *source, err error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			f.Close()
		}
	}()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	var s *source
	if strings.HasSuffix(strings.ToLower(path), ".flac") {
		s, err = openFLAC(f)
	} else {
		s, err = openMP4(f, st.Size())
	}
	if err != nil {
		return nil, err
	}
	if s.channels < 1 || s.rate < 1 {
		return nil, errors.New("no audio in this file")
	}
	s.close = f.Close
	return s, nil
}

func openMP4(f *os.File, size int64) (*source, error) {
	layout, err := ammp4.InspectMP4Layout(f, size)
	if err != nil {
		return nil, fmt.Errorf("read MP4: %w", err)
	}
	for _, t := range layout.Tracks {
		switch {
		case t.Format == "alac" && t.ALAC != nil:
			return openALAC(f, t)
		case t.Format == "ac-3" || t.Format == "ec-3":
			d, err := eac3.OpenMP4ReaderAt(f, size, eac3.MP4Options{})
			if err != nil {
				return nil, err
			}
			return interleaved(d.SampleRate(), d.Channels(), d.ReadInterleaved), nil
		}
	}
	d, err := mygomp4.NewDecoder(io.NewSectionReader(f, 0, size))
	if err != nil {
		return nil, err
	}
	read, channels := d.Read, d.Channels()
	// The decoder drops the priming an edit list names, but not the padding,
	// nor what only iTunes' gapless tag tells.
	if header, err := ammp4.ProbePlaybackHeader(f, size); err == nil {
		if start, left, ok := header.PCMWindow(d.SampleRate(), d.Len()); ok {
			if err := d.SetPosition(start); err != nil {
				return nil, err
			}
			read = func(dst []float32) (int, error) {
				if left <= 0 {
					return 0, io.EOF
				}
				n, err := d.Read(dst[:min(int64(len(dst)), left*int64(channels))])
				left -= int64(n / channels)
				return n, err
			}
		}
	}
	return interleaved(d.SampleRate(), channels, read), nil
}

const blockFrames = 4096

func planes(channels, frames int) [][]float32 {
	out := make([][]float32, channels)
	for i := range out {
		out[i] = make([]float32, frames)
	}
	return out
}

func interleaved(rate, channels int, read func([]float32) (int, error)) *source {
	buf := make([]float32, blockFrames*max(channels, 1))
	out, view := planes(channels, blockFrames), make([][]float32, channels)
	idle := 0
	return &source{rate: rate, channels: channels, read: func() ([][]float32, error) {
		for {
			n, err := read(buf)
			frames := n / channels
			if frames == 0 {
				if err != nil {
					return nil, err
				}
				if idle++; idle > 1000 {
					return nil, io.ErrNoProgress
				}
				continue
			}
			idle = 0
			for ch := range out {
				for i := range frames {
					out[ch][i] = buf[i*channels+ch]
				}
				view[ch] = out[ch][:frames]
			}
			if err != nil && err != io.EOF {
				return nil, err
			}
			return view, nil // EOF comes again, with no frames
		}
	}}
}

func openALAC(f *os.File, t ammp4.SoundTrackInfo) (*source, error) {
	dec, err := ammp4.NewALACDecoder(*t.ALAC)
	if err != nil {
		return nil, err
	}
	order, ok := alacOrder[int(t.ALAC.Channels)]
	if !ok {
		return nil, fmt.Errorf("unsupported ALAC layout with %d channels", t.ALAC.Channels)
	}
	channels := len(order)
	scale := 1 / float32(int64(1)<<(t.ALAC.SampleSize-1))
	var packet []byte
	next, out, view := 0, planes(channels, int(t.ALAC.MaxSamplesPerFrame)), make([][]float32, channels)
	return &source{rate: int(t.ALAC.SampleRate), channels: channels, read: func() ([][]float32, error) {
		for ; next < len(t.Samples); next++ {
			loc := t.Samples[next]
			if loc.Size <= 0 {
				continue
			}
			if cap(packet) < loc.Size {
				packet = make([]byte, loc.Size)
			}
			packet = packet[:loc.Size]
			if _, err := f.ReadAt(packet, loc.Offset); err != nil {
				return nil, err
			}
			pcm, n, err := dec.DecodePacket(packet)
			if err != nil {
				if next == len(t.Samples)-1 && loc.Size <= 16 {
					return nil, io.EOF // afconvert ends some files with a packet of no samples
				}
				return nil, fmt.Errorf("ALAC packet %d: %w", next, err)
			}
			if n == 0 {
				continue
			}
			for ch, from := range order {
				for i, v := range pcm[from][:n] {
					out[ch][i] = float32(v) * scale
				}
				view[ch] = out[ch][:n]
			}
			next++
			return view, nil
		}
		return nil, io.EOF
	}}, nil
}

// alacOrder maps the order of WAV files to that of ALAC packets, which start
// with the center channel. See alacToFLACChannelOrder in internal/media. ALAC's
// four channels are C L R Cs; the back center becomes a pair of surrounds.
var alacOrder = map[int][]int{
	1: {0}, 2: {0, 1}, 3: {1, 2, 0}, 4: {1, 2, 0, 3, 3}, 5: {1, 2, 0, 3, 4},
	6: {1, 2, 0, 5, 3, 4}, 7: {1, 2, 0, 6, 5, 3, 4}, 8: {1, 2, 0, 7, 5, 6, 3, 4},
}

func openFLAC(f *os.File) (*source, error) {
	d, err := flacpcm.NewDecoder(f, flacpcm.WithConvertTo(32))
	if err != nil {
		return nil, err
	}
	in := d.Info()
	raw := make([]byte, blockFrames*in.Channels*4)
	return interleaved(in.SampleRate, in.Channels, func(dst []float32) (int, error) {
		n, err := io.ReadFull(d, raw[:len(dst)*4])
		if err == io.ErrUnexpectedEOF {
			err = io.EOF
		}
		for i := range n / 4 {
			dst[i] = float32(int32(binary.LittleEndian.Uint32(raw[i*4:]))) / (1 << 31)
		}
		return n / 4, err
	}), nil
}

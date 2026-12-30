//go:build !js

package convert

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"math/bits"
	"os"
	"strings"

	mp4ff "github.com/Eyevinn/mp4ff/mp4"
	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
	goaac "github.com/tphakala/go-aac"
	flacpcm "github.com/tphakala/go-flac/pcm"
	mp3pcm "github.com/tphakala/go-mp3/pcm"
)

// sink encodes blocks of samples, one slice per channel in WAV order.
type sink interface {
	write([][]float32) error
	close() error
}

// intSink feeds interleaved little- or big-endian integers to an encoder.
type intSink struct {
	q     *quantizer
	bytes int
	big   bool
	buf   []byte
	put   func([]byte) error
	done  func() error
}

func (s *intSink) write(in [][]float32) error {
	s.buf = s.buf[:0]
	for i := range in[0] {
		for _, ch := range in {
			v := s.q.round(ch[i])
			switch {
			case s.bytes == 3:
				s.buf = append(s.buf, byte(v), byte(v>>8), byte(v>>16))
			case s.big:
				s.buf = append(s.buf, byte(v>>8), byte(v))
			default:
				s.buf = append(s.buf, byte(v), byte(v>>8))
			}
		}
	}
	return s.put(s.buf)
}

func (s *intSink) close() error { return s.done() }

func newFLACSink(f *os.File, p Profile) (sink, error) {
	enc, err := flacpcm.NewEncoder(f, flacpcm.Config{SampleRate: p.SampleRate, BitDepth: 16, Channels: p.Channels, CompressionLevel: 5})
	if err != nil {
		return nil, err
	}
	return &intSink{q: newQuantizer(16), bytes: 2, put: func(b []byte) error { _, err := enc.Write(b); return err }, done: enc.Close}, nil
}

func newMP3Sink(f *os.File, p Profile) (sink, error) {
	enc, err := mp3pcm.NewEncoder(f, mp3pcm.Config{SampleRate: p.SampleRate, Channels: p.Channels, Bitrate: p.Bitrate * 1000})
	if err != nil {
		return nil, err
	}
	return &intSink{q: newQuantizer(16), bytes: 2, put: func(b []byte) error { _, err := enc.Write(b); return err }, done: enc.Close}, nil
}

// newPCMSink writes a WAV or 16-bit AIFF file.
func newPCMSink(f *os.File, p Profile, depth int, aiff bool) (sink, error) {
	header := wavHeader
	if aiff {
		header = aiffHeader
	}
	w := bufio.NewWriterSize(f, 256<<10)
	if _, err := w.Write(header(p, depth, 0)); err != nil {
		return nil, err
	}
	var size int64
	put := func(b []byte) error {
		size += int64(len(b))
		_, err := w.Write(b)
		return err
	}
	return &intSink{q: newQuantizer(depth), bytes: depth / 8, big: aiff, put: put, done: func() error {
		if size > math.MaxUint32-1024 {
			return errors.New("the song is too long for this format")
		}
		if size%2 != 0 {
			_ = w.WriteByte(0)
		}
		if err := w.Flush(); err != nil {
			return err
		}
		_, err := f.WriteAt(header(p, depth, uint32(size)), 0)
		return err
	}}, nil
}

func wavHeader(p Profile, depth int, size uint32) []byte {
	var b bytes.Buffer
	le := func(vs ...any) {
		for _, v := range vs {
			_ = binary.Write(&b, binary.LittleEndian, v)
		}
	}
	frame := p.Channels * depth / 8
	extensible := p.Channels > 2
	format, chunk := uint16(1), uint32(16)
	if extensible {
		format, chunk = 0xFFFE, 40
	}
	le([]byte("RIFF"), 4+8+chunk+8+size+size%2, []byte("WAVEfmt "), chunk, format, uint16(p.Channels),
		uint32(p.SampleRate), uint32(p.SampleRate*frame), uint16(frame), uint16(depth))
	if extensible {
		// The mask is L R C LFE and the back pair, the 5.1 every reader knows;
		// the rest is the GUID of integer PCM.
		le(uint16(22), uint16(depth), uint32(0x3F), []byte("\x01\x00\x00\x00\x00\x00\x10\x00\x80\x00\x00\xaa\x00\x38\x9b\x71"))
	}
	le([]byte("data"), size)
	return b.Bytes()
}

func aiffHeader(p Profile, depth int, size uint32) []byte {
	var b, chan51 bytes.Buffer
	be := func(b *bytes.Buffer, vs ...any) {
		for _, v := range vs {
			_ = binary.Write(b, binary.BigEndian, v)
		}
	}
	if p.Channels == surround {
		// AIFF's own six-channel order is another; Apple's CHAN chunk says
		// this is L R C LFE Ls Rs (kAudioChannelLayoutTag_MPEG_5_1_A).
		be(&chan51, []byte("CHAN"), uint32(12), uint32(121<<16|6), uint32(0), uint32(0))
	}
	frame := p.Channels * depth / 8
	be(&b, []byte("FORM"), uint32(4+8+18+chan51.Len()+16)+size+size%2, []byte("AIFFCOMM"), uint32(18),
		uint16(p.Channels), size/uint32(frame), uint16(depth))
	// The sample rate as an 80-bit float: exponent, then the normalized mantissa.
	shift := bits.LeadingZeros64(uint64(p.SampleRate))
	be(&b, uint16(16383+63-shift), uint64(p.SampleRate)<<shift, chan51.Bytes(), []byte("SSND"), size+8, uint32(0), uint32(0))
	return b.Bytes()
}

// aacSink encodes AAC-LC and has amcore write the M4A around it.
type aacSink struct {
	enc     *goaac.Encoder
	mux     *ammp4.ProgressiveMuxer
	path    string
	count   uint64 // packets written
	edit    *mp4ff.ElstBox
	pending [][]float32 // less than one encoder frame per channel
	frames  uint64
	packets [][]byte
}

func newAACSink(f *os.File, p Profile) (sink, error) {
	enc, err := goaac.NewEncoder(goaac.EncoderConfig{SampleRate: p.SampleRate, Channels: p.Channels, Bitrate: p.Bitrate * 1000})
	if err != nil {
		return nil, err
	}
	init := mp4ff.CreateEmptyInit()
	init.Moov.Mvhd.Timescale = uint32(p.SampleRate) // the edit list counts in it
	track := init.AddEmptyTrack(uint32(p.SampleRate), "audio", "und")
	if err := track.SetAACDescriptorWithChannelConfig(2, byte(p.Channels), p.SampleRate); err != nil {
		return nil, err
	}
	// The edit list hides the encoder's priming and the padding at the end. Its
	// length is known only at the end, before the muxer writes the box.
	edit := &mp4ff.ElstBox{Entries: []mp4ff.ElstEntry{{SegmentDuration: 1, MediaTime: int64(enc.Delay()), MediaRateInteger: 1}}}
	track.Edts = &mp4ff.EdtsBox{}
	track.Edts.AddChild(edit)
	mux := ammp4.NewProgressiveMuxer(f, ammp4.ProgressiveMuxOptions{})
	if err := mux.Init(init); err != nil {
		return nil, err
	}
	return &aacSink{enc: enc, mux: mux, path: f.Name(), edit: edit, pending: make([][]float32, p.Channels)}, nil
}

func (s *aacSink) write(in [][]float32) error {
	s.frames += uint64(len(in[0]))
	for ch := range in {
		s.pending[ch] = append(s.pending[ch], in[ch]...)
	}
	at, view := 0, make([][]float32, len(in))
	for ; len(s.pending[0])-at >= goaac.FrameSize; at += goaac.FrameSize {
		for ch := range view {
			view[ch] = s.pending[ch][at : at+goaac.FrameSize]
		}
		if err := s.encode(view); err != nil {
			return err
		}
	}
	for ch, p := range s.pending {
		s.pending[ch] = p[:copy(p, p[at:])]
	}
	return nil
}

func (s *aacSink) encode(samples [][]float32) error {
	packet, err := s.enc.EncodeFrame(nil, samples)
	if err != nil {
		return err
	}
	if len(packet) > 0 {
		s.packets = append(s.packets, packet)
	}
	if len(s.packets) >= 64 {
		return s.flush()
	}
	return nil
}

func (s *aacSink) flush() error {
	if len(s.packets) == 0 {
		return nil
	}
	metas, total := make([]ammp4.SampleMeta, len(s.packets)), 0
	for i, p := range s.packets {
		metas[i].Duration = goaac.FrameSize
		total += len(p)
	}
	err := s.mux.WriteFragment(context.Background(), &ammp4.FragmentInput{
		Traf: &mp4ff.TrafBox{}, Samples: s.packets, Metas: metas, TotalSampleBytes: total, DecryptFrom: len(s.packets),
	})
	s.count += uint64(len(s.packets))
	s.packets = s.packets[:0]
	return err
}

func (s *aacSink) close() error {
	defer s.mux.Close()
	if s.frames == 0 {
		return errors.New("no audio in this file")
	}
	if len(s.pending[0]) > 0 {
		if err := s.encode(s.pending); err != nil {
			return err
		}
	}
	for !s.enc.Drained() {
		if err := s.encode(nil); err != nil {
			return err
		}
	}
	if err := s.flush(); err != nil {
		return err
	}
	s.edit.Entries[0].SegmentDuration = s.frames
	_, err := s.mux.Finalize()
	return err
}

// finish runs once the file is closed: Windows does not replace an open one.
func (s *aacSink) finish() error {
	// iTunes and iPods take the same lengths from this tag, for gapless albums.
	priming := uint64(s.enc.Delay())
	padding := s.count*goaac.FrameSize - priming - s.frames
	gapless := fmt.Sprintf(" 00000000 %08X %08X %016X", priming, padding, s.frames) + strings.Repeat(" 00000000", 8)
	return ammp4.WriteTags(context.Background(), s.path, ammp4.TrackTags{Custom: map[string]string{"iTunSMPB": gapless}}, ammp4.TagWriteOptions{})
}

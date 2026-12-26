package flacprobe

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"testing"
)

type flacBlockSpec struct {
	typ     byte
	payload []byte
}

func makeStreamInfoBody(sampleRate, channels, bps int, totalSamples uint64) []byte {
	var body [34]byte
	binary.BigEndian.PutUint16(body[0:2], 4096)
	binary.BigEndian.PutUint16(body[2:4], 4096)
	packed := (uint64(sampleRate&0xFFFFF) << 44) |
		(uint64((channels-1)&0x7) << 41) |
		(uint64((bps-1)&0x1F) << 36) |
		(totalSamples & 0xFFFFFFFFF)
	binary.BigEndian.PutUint64(body[10:18], packed)
	return body[:]
}

func buildFLACBytes(blocks []flacBlockSpec, audioTail []byte) []byte {
	var buf bytes.Buffer
	buf.WriteString("fLaC")
	for i, b := range blocks {
		var hdr [4]byte
		hdr[0] = b.typ & 0x7f
		if i == len(blocks)-1 {
			hdr[0] |= 0x80
		}
		n := len(b.payload)
		hdr[1] = byte(n >> 16)
		hdr[2] = byte(n >> 8)
		hdr[3] = byte(n)
		buf.Write(hdr[:])
		buf.Write(b.payload)
	}
	buf.Write(audioTail)
	return buf.Bytes()
}

func TestReadValidStreams(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name         string
		sampleRate   int
		channels     int
		bps          int
		totalSamples uint64
		extraBlocks  []flacBlockSpec
		audioTail    []byte
	}{
		{
			name:         "16bit_44k1_stereo_fixed_sync",
			sampleRate:   44100,
			channels:     2,
			bps:          16,
			totalSamples: 44100 * 180,
			audioTail:    []byte{0xFF, 0xF8, 0x69, 0x18},
		},
		{
			name:         "24bit_96k_stereo_variable_sync",
			sampleRate:   96000,
			channels:     2,
			bps:          24,
			totalSamples: 96000 * 240,
			extraBlocks: []flacBlockSpec{
				{typ: 3, payload: make([]byte, 18)}, // SEEKTABLE
				{typ: 4, payload: make([]byte, 12)}, // VORBIS_COMMENT
				{typ: 6, payload: make([]byte, 32)}, // PICTURE
				{typ: 1, payload: make([]byte, 64)}, // PADDING
			},
			audioTail: []byte{0xFF, 0xF9},
		},
		{
			name:         "32bit_192k_8ch_zero_total_samples",
			sampleRate:   192000,
			channels:     8,
			bps:          32,
			totalSamples: 0,
			audioTail:    []byte{0xFF, 0xF8},
		},
		{
			name:         "4bit_min_bps_mono_max_samples",
			sampleRate:   8000,
			channels:     1,
			bps:          4,
			totalSamples: (1 << 36) - 1,
			audioTail:    []byte{0xFF, 0xF8},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			blocks := append([]flacBlockSpec{{
				typ:     0,
				payload: makeStreamInfoBody(tc.sampleRate, tc.channels, tc.bps, tc.totalSamples),
			}}, tc.extraBlocks...)
			raw := buildFLACBytes(blocks, tc.audioTail)

			info, err := Read(bytes.NewReader(raw), int64(len(raw)))
			if err != nil {
				t.Fatalf("Read() failed: %v", err)
			}
			want := Info{
				SampleRate:    tc.sampleRate,
				Channels:      tc.channels,
				BitsPerSample: tc.bps,
				TotalSamples:  tc.totalSamples,
			}
			if info != want {
				t.Fatalf("Read() = %+v, want %+v", info, want)
			}
		})
	}
}

func TestReadRejectsInvalidStreams(t *testing.T) {
	t.Parallel()

	validSI := makeStreamInfoBody(44100, 2, 16, 4096)
	badSync := []byte{0xFF, 0xFA}
	goodSync := []byte{0xFF, 0xF8}

	cases := []struct {
		name string
		raw  []byte
	}{
		{"empty", nil},
		{"too_small", make([]byte, 41)},
		{"wrong_magic", append([]byte("RIFF"), make([]byte, 50)...)},
		{
			"first_block_not_streaminfo",
			buildFLACBytes([]flacBlockSpec{{typ: 1, payload: make([]byte, 34)}}, goodSync),
		},
		{
			"streaminfo_too_short",
			buildFLACBytes([]flacBlockSpec{{typ: 0, payload: make([]byte, 33)}, {typ: 1, payload: make([]byte, 8)}}, goodSync),
		},
		{
			"streaminfo_too_long",
			buildFLACBytes([]flacBlockSpec{{typ: 0, payload: make([]byte, 35)}}, goodSync),
		},
		{
			"duplicate_streaminfo_block",
			buildFLACBytes([]flacBlockSpec{
				{typ: 0, payload: validSI},
				{typ: 0, payload: validSI},
			}, goodSync),
		},
		{
			"forbidden_block_type_127",
			buildFLACBytes([]flacBlockSpec{
				{typ: 0, payload: validSI},
				{typ: 127, payload: []byte{1, 2, 3, 4}},
			}, goodSync),
		},
		{
			"truncated_metadata_header",
			func() []byte {
				b := buildFLACBytes([]flacBlockSpec{
					{typ: 0, payload: validSI},
					{typ: 1, payload: make([]byte, 8)},
				}, goodSync)
				return b[:4+4+34+2]
			}(),
		},
		{
			"metadata_extends_past_eof",
			func() []byte {
				b := buildFLACBytes([]flacBlockSpec{
					{typ: 0, payload: validSI},
					{typ: 1, payload: make([]byte, 64)},
				}, goodSync)
				return b[:len(b)-10]
			}(),
		},
		{
			"zero_sample_rate",
			buildFLACBytes([]flacBlockSpec{{typ: 0, payload: makeStreamInfoBody(0, 2, 16, 4096)}}, goodSync),
		},
		{
			"bps_below_minimum",
			buildFLACBytes([]flacBlockSpec{{typ: 0, payload: makeStreamInfoBody(44100, 2, 3, 4096)}}, goodSync),
		},
		{
			"missing_audio_frames",
			buildFLACBytes([]flacBlockSpec{{typ: 0, payload: validSI}}, nil),
		},
		{
			"truncated_audio_sync_one_byte",
			buildFLACBytes([]flacBlockSpec{{typ: 0, payload: validSI}}, []byte{0xFF}),
		},
		{
			"invalid_audio_sync_fffa",
			buildFLACBytes([]flacBlockSpec{{typ: 0, payload: validSI}}, badSync),
		},
		{
			"invalid_audio_sync_fff7",
			buildFLACBytes([]flacBlockSpec{{typ: 0, payload: validSI}}, []byte{0xFF, 0xF7}),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if info, err := Read(bytes.NewReader(tc.raw), int64(len(tc.raw))); err == nil {
				t.Fatalf("Read(%s) succeeded with %+v, want error", tc.name, info)
			}
		})
	}
}

func TestWalkMetadataChainAndNilVisitor(t *testing.T) {
	t.Parallel()

	raw := buildFLACBytes([]flacBlockSpec{
		{typ: 0, payload: makeStreamInfoBody(48000, 2, 24, 12345)},
		{typ: 4, payload: make([]byte, 20)},
		{typ: 1, payload: make([]byte, 12)},
	}, []byte{0xFF, 0xF8, 0x00, 0x00})

	type seenBlock struct {
		typ    byte
		isLast bool
		start  int64
		length int64
	}
	var got []seenBlock
	audioStart, err := Walk(bytes.NewReader(raw), int64(len(raw)), func(typ byte, isLast bool, start, length int64) {
		got = append(got, seenBlock{typ: typ, isLast: isLast, start: start, length: length})
	})
	if err != nil {
		t.Fatalf("Walk() failed: %v", err)
	}
	wantAudioStart := int64(4 + (4 + 34) + (4 + 20) + (4 + 12))
	if audioStart != wantAudioStart {
		t.Fatalf("audioStart = %d, want %d", audioStart, wantAudioStart)
	}
	wantBlocks := []seenBlock{
		{typ: 0, isLast: false, start: 4, length: 34},
		{typ: 4, isLast: false, start: 42, length: 20},
		{typ: 1, isLast: true, start: 66, length: 12},
	}
	if len(got) != len(wantBlocks) {
		t.Fatalf("visited %d blocks, want %d", len(got), len(wantBlocks))
	}
	for i := range wantBlocks {
		if got[i] != wantBlocks[i] {
			t.Fatalf("block[%d] = %+v, want %+v", i, got[i], wantBlocks[i])
		}
	}

	// Nil visitor must not panic and must return the same audioStart.
	audioStart2, err := Walk(bytes.NewReader(raw), int64(len(raw)), nil)
	if err != nil {
		t.Fatalf("Walk(nil visitor) failed: %v", err)
	}
	if audioStart2 != wantAudioStart {
		t.Fatalf("Walk(nil visitor) audioStart = %d, want %d", audioStart2, wantAudioStart)
	}
}

type failingOffsetReader struct {
	prefix []byte
}

func (r failingOffsetReader) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, errors.New("negative offset")
	}
	if off >= int64(len(r.prefix)) {
		return 0, io.EOF
	}
	n := copy(p, r.prefix[off:])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

func TestWalkHandlesMaxInt64FileSizeWithoutOverflow(t *testing.T) {
	t.Parallel()

	raw := buildFLACBytes([]flacBlockSpec{
		{typ: 0, payload: makeStreamInfoBody(44100, 2, 16, 4096)},
	}, nil)
	// Clear isLast so Walk attempts to advance past the prefix.
	raw[4] &^= 0x80
	if _, err := Walk(failingOffsetReader{prefix: raw}, math.MaxInt64, nil); err == nil {
		t.Fatal("Walk with EOF past prefix unexpectedly succeeded")
	}
}

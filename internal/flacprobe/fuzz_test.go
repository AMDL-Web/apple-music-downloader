package flacprobe

import (
	"bytes"
	"testing"
)

func FuzzReadAndWalk(f *testing.F) {
	si := makeStreamInfoBody(44100, 2, 16, 44100)
	f.Add(buildFLACBytes([]flacBlockSpec{{typ: 0, payload: si}}, []byte{0xFF, 0xF8, 0x69, 0x18}))
	f.Add(buildFLACBytes([]flacBlockSpec{
		{typ: 0, payload: makeStreamInfoBody(96000, 2, 24, 960000)},
		{typ: 3, payload: make([]byte, 18)},
		{typ: 4, payload: []byte("\x04\x00\x00\x00amdl\x00\x00\x00\x00")},
		{typ: 1, payload: make([]byte, 32)},
	}, []byte{0xFF, 0xF9, 0x00, 0x00}))
	f.Add(buildFLACBytes([]flacBlockSpec{{typ: 0, payload: si}, {typ: 0, payload: si}}, []byte{0xFF, 0xF8}))
	f.Add(buildFLACBytes([]flacBlockSpec{{typ: 0, payload: si}, {typ: 127, payload: []byte{1, 2}}}, []byte{0xFF, 0xF8}))
	f.Add([]byte("fLaC\x80\x00\x00\x22"))
	f.Add([]byte("not a flac file"))

	f.Fuzz(func(t *testing.T, data []byte) {
		r := bytes.NewReader(data)
		size := int64(len(data))

		var (
			blockCount int
			prevEnd    int64 = 4
			sawLast    bool
			streamInfo int
		)
		audioStart, walkErr := Walk(r, size, func(typ byte, isLast bool, start, length int64) {
			blockCount++
			if typ == 127 {
				t.Fatalf("Walk emitted forbidden metadata block type 127")
			}
			if start != prevEnd {
				t.Fatalf("Walk block %d start = %d, want contiguous %d", blockCount, start, prevEnd)
			}
			if length < 0 || start+4+length > size {
				t.Fatalf("Walk block %d [%d, +%d) exceeds size %d", blockCount, start, length, size)
			}
			if sawLast {
				t.Fatalf("Walk emitted block after isLast=true")
			}
			if isLast {
				sawLast = true
			}
			if typ == 0 {
				streamInfo++
			}
			prevEnd = start + 4 + length
		})

		audioStartNil, walkNilErr := Walk(r, size, nil)
		if (walkErr == nil) != (walkNilErr == nil) || (walkErr == nil && audioStart != audioStartNil) {
			t.Fatalf("Walk(nil) mismatch: (%d, %v) vs (%d, %v)", audioStartNil, walkNilErr, audioStart, walkErr)
		}

		if walkErr == nil {
			if blockCount == 0 || !sawLast {
				t.Fatalf("Walk succeeded without last metadata block (blocks=%d sawLast=%v)", blockCount, sawLast)
			}
			if audioStart != prevEnd || audioStart > size {
				t.Fatalf("Walk audioStart = %d, prevEnd = %d, size = %d", audioStart, prevEnd, size)
			}
		}

		info, readErr := Read(r, size)
		if readErr == nil {
			if walkErr != nil {
				t.Fatalf("Read succeeded while Walk failed: %v", walkErr)
			}
			if streamInfo != 1 {
				t.Fatalf("Read succeeded with %d STREAMINFO blocks, want exactly 1", streamInfo)
			}
			if info.SampleRate <= 0 || info.SampleRate > 0xFFFFF {
				t.Fatalf("invalid SampleRate %d", info.SampleRate)
			}
			if info.Channels < 1 || info.Channels > 8 {
				t.Fatalf("invalid Channels %d", info.Channels)
			}
			if info.BitsPerSample < 4 || info.BitsPerSample > 32 {
				t.Fatalf("invalid BitsPerSample %d", info.BitsPerSample)
			}
			if audioStart+2 > size {
				t.Fatalf("Read succeeded without 2-byte sync word: audioStart=%d size=%d", audioStart, size)
			}
			if data[audioStart] != 0xFF || (data[audioStart+1]&0xFE) != 0xF8 {
				t.Fatalf("Read accepted bad frame sync %02x %02x", data[audioStart], data[audioStart+1])
			}
			// Truncating right before the second sync byte must fail Read.
			trunc := data[:audioStart+1]
			if _, err := Read(bytes.NewReader(trunc), int64(len(trunc))); err == nil {
				t.Fatalf("Read succeeded on truncated stream of size %d (audioStart=%d)", len(trunc), audioStart)
			}
		}
	})
}

package media

import (
	"encoding/binary"
	"slices"
	"testing"

	"amdl/internal/domain"
	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
)

// Bit-level ALAC packet inspection and terminator repair are tested in
// amcore-go/mp4. This test covers amdl-owned report-to-domain conversion
// including MaxALACDamageFrameIndices capping and defensive slice copying.
func TestALACDamageFromReport(t *testing.T) {
	t.Parallel()
	if got := alacDamageFromReport(ammp4.ALACRepairReport{}); got != nil {
		t.Fatalf("empty report = %+v, want nil", got)
	}

	indices := make([]int, domain.MaxALACDamageFrameIndices+5)
	for i := range indices {
		indices[i] = i + 1
	}
	got := alacDamageFromReport(ammp4.ALACRepairReport{
		PatchedPackets:         3,
		DamagedEscapeFrames:    5,
		InvisibleDamagedFrames: 2,
		ConcealedEscapeFrames:  4,
		DamagedFrameIndices:    indices,
		SamplesPerFrame:        4096,
	})
	if got == nil {
		t.Fatal("non-empty report returned nil")
	}
	if got.PatchedPackets != 3 || got.DamagedEscapeFrames != 5 || got.InvisibleDamagedFrames != 2 || !got.Concealed || got.SamplesPerFrame != 4096 {
		t.Fatalf("damage fields = %+v", got)
	}
	if len(got.FrameIndices) != domain.MaxALACDamageFrameIndices {
		t.Fatalf("len(FrameIndices) = %d, want cap %d", len(got.FrameIndices), domain.MaxALACDamageFrameIndices)
	}
	indices[0] = 999
	if !slices.Equal(got.FrameIndices[:3], []int{1, 2, 3}) {
		t.Fatalf("FrameIndices aliased caller slice: %v", got.FrameIndices[:3])
	}
}

func minimalMoov(sampleEntryType string, sampleSize int, packetOffset uint32) []byte {
	stsd := mp4Box("stsd", append(fullBoxHeader(), append(u32(1), sampleEntry(sampleEntryType)...)...))
	stsz := mp4Box("stsz", append(fullBoxHeader(), append(append(u32(0), u32(1)...), u32(uint32(sampleSize))...)...))
	stscEntry := append(append(u32(1), u32(1)...), u32(1)...)
	stsc := mp4Box("stsc", append(fullBoxHeader(), append(u32(1), stscEntry...)...))
	stco := mp4Box("stco", append(fullBoxHeader(), append(u32(1), u32(packetOffset)...)...))
	stbl := mp4Box("stbl", append(append(append(stsd, stsz...), stsc...), stco...))
	minf := mp4Box("minf", stbl)
	hdlr := mp4Box("hdlr", append(append(fullBoxHeader(), u32(0)...), append([]byte("soun"), make([]byte, 12)...)...))
	mdia := mp4Box("mdia", append(hdlr, minf...))
	tkhdBody := append(fullBoxHeader(), make([]byte, 8)...)
	tkhdBody = append(tkhdBody, u32(1)...)
	tkhdBody = append(tkhdBody, u32(0)...)
	tkhd := mp4Box("tkhd", tkhdBody)
	trak := mp4Box("trak", append(tkhd, mdia...))
	return mp4Box("moov", trak)
}

func sampleEntry(sampleEntryType string) []byte {
	payload := make([]byte, 28)
	if sampleEntryType == "alac" {
		payload = append(payload, alacConfigAtom()...)
	}
	return mp4Box(sampleEntryType, payload)
}

func alacConfigAtom() []byte {
	cookie := make([]byte, 28)
	binary.BigEndian.PutUint32(cookie[4:8], 1) // maxSamplesPerFrame
	cookie[9] = 8                              // sample size
	cookie[10] = 40                            // rice history multiplier
	cookie[11] = 10                            // rice initial history
	cookie[12] = 14                            // rice limit
	cookie[13] = 1                             // channels
	return mp4Box("alac", cookie)
}

func mp4Box(typ string, payload []byte) []byte {
	out := make([]byte, 8+len(payload))
	binary.BigEndian.PutUint32(out[0:4], uint32(len(out)))
	copy(out[4:8], typ)
	copy(out[8:], payload)
	return out
}

func fullBoxHeader() []byte {
	return []byte{0, 0, 0, 0}
}

func u32(v uint32) []byte {
	out := make([]byte, 4)
	binary.BigEndian.PutUint32(out, v)
	return out
}

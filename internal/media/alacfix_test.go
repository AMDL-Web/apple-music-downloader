package media

import (
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"amdl/internal/domain"
	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
)

// Bit-level ALAC packet inspection, terminator repair, and in-place sliding
// window repair are thoroughly tested in amcore-hiro-go/mp4. These tests cover
// amdl-owned report-to-domain conversion and the thin repairALACFileInPlace
// adapter.
func TestALACDamageFromReport(t *testing.T) {
	t.Parallel()
	if got := alacDamageFromReport(ammp4.ALACRepairReport{}); got != nil {
		t.Fatalf("empty report = %+v, want nil", got)
	}

	indices := make([]int, domain.MaxALACDamageFrameIndices+5)
	frames := make([]ammp4.ALACDamagedFrame, domain.MaxALACDamageFrameIndices+5)
	for i := range indices {
		indices[i] = i + 1
		verdict := ammp4.ALACVerdictNoEnd
		if i%2 == 1 {
			verdict = ammp4.ALACVerdictHidden
		}
		frames[i] = ammp4.ALACDamagedFrame{Index: i + 1, Verdict: verdict}
	}
	pkgTime := time.Date(2024, 6, 1, 12, 0, 0, 0, time.UTC)
	got := alacDamageFromReport(ammp4.ALACRepairReport{
		PatchedPackets:         3,
		DamagedEscapeFrames:    5,
		InvisibleDamagedFrames: 2,
		ConcealedEscapeFrames:  4,
		EscapeFrames:           9,
		OversizeFrames:         1,
		TotalPackets:           200,
		DamagedFrameIndices:    indices,
		DamagedFrames:          frames,
		SamplesPerFrame:        4096,
		PackagedAt:             pkgTime,
		Packager:               "Apple Core Media 1.25",
	})
	if got == nil {
		t.Fatal("non-empty report returned nil")
	}
	if got.PatchedPackets != 3 || got.DamagedEscapeFrames != 5 || got.InvisibleDamagedFrames != 2 || !got.Concealed || got.SamplesPerFrame != 4096 ||
		got.TotalFrames != 200 || got.EscapeFrames != 9 || got.OversizeFrames != 1 || got.PackagedAt != "2024-06-01T12:00:00Z" || got.Packager != "Apple Core Media 1.25" {
		t.Fatalf("damage fields = %+v", got)
	}
	if len(got.FrameIndices) != domain.MaxALACDamageFrameIndices || len(got.DamagedFrames) != domain.MaxALACDamageFrameIndices {
		t.Fatalf("len(FrameIndices)=%d len(DamagedFrames)=%d, want cap %d", len(got.FrameIndices), len(got.DamagedFrames), domain.MaxALACDamageFrameIndices)
	}
	indices[0] = 999
	frames[0].Index = 999
	if !slices.Equal(got.FrameIndices[:3], []int{1, 2, 3}) {
		t.Fatalf("FrameIndices aliased caller slice: %v", got.FrameIndices[:3])
	}
	if got.DamagedFrames[0] != (domain.ALACDamagedFrame{Index: 1, Verdict: "noEnd"}) || got.DamagedFrames[1] != (domain.ALACDamagedFrame{Index: 2, Verdict: "hidden"}) {
		t.Fatalf("DamagedFrames[:2] = %+v", got.DamagedFrames[:2])
	}
}

func TestRepairALACFileInPlaceAdapter(t *testing.T) {
	t.Parallel()
	const frameLen = 4096
	ctx := context.Background()

	p0 := buildCleanEscapeALACPacket16(frameLen, synthFLACTestPCM(frameLen, 2, 16))
	p1 := buildCleanEscapeALACPacket16(frameLen, synthFLACTestPCM(frameLen, 2, 16))
	p2 := buildCleanEscapeALACPacket16(frameLen, synthFLACTestPCM(frameLen, 2, 16))

	cleanPath := filepath.Join(t.TempDir(), "clean.m4a")
	if err := os.WriteFile(cleanPath, buildMinimalSingleTrackALACMP4(frameLen, 16, 2, 44100, [][]byte{p0, p1, p2}), 0o600); err != nil {
		t.Fatal(err)
	}
	if dmg, err := repairALACFileInPlace(ctx, cleanPath, true); err != nil || dmg != nil {
		t.Fatalf("repairALACFileInPlace(clean) = (%+v, %v), want (nil, nil)", dmg, err)
	}

	// Corrupt packet 1 tail to trigger escape concealment and domain.ALACDamage mapping.
	dmgP1 := slices.Clone(p1)
	copy(dmgP1[len(dmgP1)-4:], []byte{0x10, 0x40, 0x01, 0x00})
	dmgPath := filepath.Join(t.TempDir(), "damaged.m4a")
	if err := os.WriteFile(dmgPath, buildMinimalSingleTrackALACMP4(frameLen, 16, 2, 44100, [][]byte{p0, dmgP1, p2}), 0o600); err != nil {
		t.Fatal(err)
	}
	dmg, err := repairALACFileInPlace(ctx, dmgPath, true)
	if err != nil {
		t.Fatalf("repairALACFileInPlace(damaged): %v", err)
	}
	if dmg == nil || !dmg.Concealed || dmg.DamagedEscapeFrames != 1 || dmg.PatchedPackets != 1 {
		t.Fatalf("repairALACFileInPlace(damaged) = %+v, want concealed damaged escape", dmg)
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

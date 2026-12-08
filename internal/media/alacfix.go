package media

import (
	"amdl/internal/domain"
	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
)

func repairALAC(song []byte, conceal bool) ([]byte, *domain.ALACDamage, error) {
	repaired, report, err := ammp4.RepairALACWithOptions(song, ammp4.ALACRepairOptions{
		ConcealEscapeSamples: conceal,
	})
	if err != nil {
		return nil, nil, err
	}
	return repaired, alacDamageFromReport(report), nil
}

func repairALACTerminators(song []byte) ([]byte, int, error) {
	return ammp4.RepairALACTerminators(song)
}

func alacDamageFromReport(r ammp4.ALACRepairReport) *domain.ALACDamage {
	if r.PatchedPackets == 0 && r.DamagedEscapeFrames == 0 {
		return nil
	}
	indices := r.DamagedFrameIndices
	if len(indices) > domain.MaxALACDamageFrameIndices {
		indices = indices[:domain.MaxALACDamageFrameIndices]
	}
	var copied []int
	if len(indices) > 0 {
		copied = append([]int(nil), indices...)
	}
	return &domain.ALACDamage{
		PatchedPackets:         r.PatchedPackets,
		DamagedEscapeFrames:    r.DamagedEscapeFrames,
		InvisibleDamagedFrames: r.InvisibleDamagedFrames,
		Concealed:              r.ConcealedEscapeFrames > 0,
		FrameIndices:           copied,
		SamplesPerFrame:        r.SamplesPerFrame,
	}
}

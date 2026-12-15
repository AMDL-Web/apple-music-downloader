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
	frames := r.DamagedFrames
	if len(frames) > domain.MaxALACDamageFrameIndices {
		frames = frames[:domain.MaxALACDamageFrameIndices]
	}
	var copiedFrames []domain.ALACDamagedFrame
	if len(frames) > 0 {
		copiedFrames = make([]domain.ALACDamagedFrame, len(frames))
		for i, f := range frames {
			copiedFrames[i] = domain.ALACDamagedFrame{
				Index:   f.Index,
				Verdict: string(f.Verdict),
			}
		}
	}
	var packagedAt string
	if !r.PackagedAt.IsZero() {
		packagedAt = r.PackagedAt.UTC().Format("2006-01-02T15:04:05Z")
	}
	return &domain.ALACDamage{
		PatchedPackets:         r.PatchedPackets,
		DamagedEscapeFrames:    r.DamagedEscapeFrames,
		InvisibleDamagedFrames: r.InvisibleDamagedFrames,
		Concealed:              r.ConcealedEscapeFrames > 0,
		FrameIndices:           copied,
		DamagedFrames:          copiedFrames,
		TotalFrames:            r.TotalPackets,
		EscapeFrames:           r.EscapeFrames,
		OversizeFrames:         r.OversizeFrames,
		SamplesPerFrame:        r.SamplesPerFrame,
		PackagedAt:             packagedAt,
		Packager:               r.Packager,
	}
}

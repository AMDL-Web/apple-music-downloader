package media

import (
	"context"

	"amdl/internal/domain"
	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
)

func repairALACTerminators(song []byte) ([]byte, int, error) {
	return ammp4.RepairALACTerminators(song)
}

// repairALACFileInPlace delegates bounded sliding-window in-place ALAC repair
// (with post-patch layout verification and reverse rollback) to amcore-hiro-go.
func repairALACFileInPlace(ctx context.Context, path string, conceal bool) (*domain.ALACDamage, error) {
	_, dmg, err := repairALACFileInPlaceReport(ctx, path, conceal)
	return dmg, err
}

func repairALACFileInPlaceReport(ctx context.Context, path string, conceal bool) (ammp4.ALACRepairReport, *domain.ALACDamage, error) {
	report, err := ammp4.RepairALACFileInPlace(ctx, path, ammp4.ALACRepairOptions{
		ConcealEscapeSamples: conceal,
	})
	if err != nil {
		return ammp4.ALACRepairReport{}, nil, err
	}
	return report, alacDamageFromReport(report), nil
}

func alacDamageFromReport(report ammp4.ALACRepairReport) *domain.ALACDamage {
	if report.PatchedPackets == 0 && report.DamagedEscapeFrames == 0 && report.InvisibleDamagedFrames == 0 {
		return nil
	}
	indices := report.DamagedFrameIndices
	if len(indices) > domain.MaxALACDamageFrameIndices {
		indices = indices[:domain.MaxALACDamageFrameIndices]
	}
	frames := report.DamagedFrames
	if len(frames) > domain.MaxALACDamageFrameIndices {
		frames = frames[:domain.MaxALACDamageFrameIndices]
	}
	var outFrames []domain.ALACDamagedFrame
	if len(frames) > 0 {
		outFrames = make([]domain.ALACDamagedFrame, len(frames))
		for i, f := range frames {
			outFrames[i] = domain.ALACDamagedFrame{Index: f.Index, Verdict: string(f.Verdict)}
		}
	}
	var packagedAt string
	if !report.PackagedAt.IsZero() {
		packagedAt = report.PackagedAt.UTC().Format("2006-01-02T15:04:05Z")
	}
	return &domain.ALACDamage{
		PatchedPackets:         report.PatchedPackets,
		DamagedEscapeFrames:    report.DamagedEscapeFrames,
		InvisibleDamagedFrames: report.InvisibleDamagedFrames,
		Concealed:              report.ConcealedEscapeFrames > 0,
		SamplesPerFrame:        report.SamplesPerFrame,
		TotalFrames:            report.TotalPackets,
		EscapeFrames:           report.EscapeFrames,
		OversizeFrames:         report.OversizeFrames,
		FrameIndices:           append([]int(nil), indices...),
		DamagedFrames:          outFrames,
		PackagedAt:             packagedAt,
		Packager:               report.Packager,
	}
}

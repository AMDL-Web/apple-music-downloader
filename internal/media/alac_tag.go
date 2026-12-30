package media

import (
	"strings"
	"time"

	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"

	"amdl/internal/domain"
)

const (
	// mp4ALACBrokenKey is the iTunes freeform atom name
	// (----:com.apple.iTunes:AlacBroken) shared with Hiro when writing upstream
	// Apple Music ALAC damage diagnostics on affected tracks.
	mp4ALACBrokenKey = ammp4.ALACBrokenTagKey

	// flacALACBrokenKey is the corresponding uppercase Vorbis Comment and
	// download.disabled_tags identifier.
	flacALACBrokenKey = "ALACBROKEN"

	// mp4ALACRepairedKey is the iTunes freeform atom name written when remote
	// v2 lossless repair succeeds and download.alac_repair_remote_mark == "repaired".
	mp4ALACRepairedKey = ammp4.ALACRepairedTagKey

	// flacALACRepairedKey is the corresponding uppercase Vorbis Comment key.
	flacALACRepairedKey = "ALACREPAIRED"
)

// formatAlacBrokenTag formats an am-hook-compatible semicolon-delimited
// diagnostic string for upstream-damaged ALAC tracks via
// ammp4.FormatALACBrokenTag, returning "" for clean tracks so clean audio
// files receive no AlacBroken / ALACBROKEN tag.
//
// Frame numbers in the `bad=` field are 0-based (matching am-hook and Hiro),
// with timestamps at frame start in seconds to 3 decimal places.
func formatAlacBrokenTag(dmg *domain.ALACDamage, bitDepth, sampleRate int, checkedAt time.Time) string {
	if !dmg.HasDamage() {
		return ""
	}
	report := ammp4.ALACRepairReport{
		PatchedPackets:         dmg.PatchedPackets,
		DamagedEscapeFrames:    dmg.DamagedEscapeFrames,
		InvisibleDamagedFrames: dmg.InvisibleDamagedFrames,
		TotalPackets:           dmg.TotalFrames,
		EscapeFrames:           dmg.EscapeFrames,
		OversizeFrames:         dmg.OversizeFrames,
		SamplesPerFrame:        dmg.SamplesPerFrame,
		BitDepth:               bitDepth,
		SampleRate:             sampleRate,
		Packager:               dmg.Packager,
		DamagedFrameIndices:    dmg.FrameIndices,
	}
	if dmg.Concealed {
		report.ConcealedEscapeFrames = max(1, dmg.DamagedEscapeFrames)
	}
	if raw := strings.TrimSpace(dmg.PackagedAt); raw != "" {
		if ts, err := time.Parse(time.RFC3339, raw); err == nil {
			report.PackagedAt = ts.UTC()
		}
	}
	if len(dmg.DamagedFrames) > 0 {
		report.DamagedFrames = make([]ammp4.ALACDamagedFrame, len(dmg.DamagedFrames))
		for i, f := range dmg.DamagedFrames {
			report.DamagedFrames[i] = ammp4.ALACDamagedFrame{
				Index:   f.Index,
				Verdict: ammp4.ALACFrameVerdict(f.Verdict),
			}
		}
	}
	return ammp4.FormatALACBrokenTag(report, "amdl", checkedAt)
}

// formatAlacRepairedTag formats a concise vendor-neutral diagnostic tag
// written to AlacRepaired / ALACREPAIRED via ammp4.FormatALACRepairedTag when
// a track's upstream ALAC escape frames were verified and restored losslessly
// via v2 challenge-response and download.alac_repair_remote_mark == "repaired".
func formatAlacRepairedTag(dmg *domain.ALACDamage, sampleRate int, repairedAt time.Time) string {
	if !dmg.IsRemoteRepaired() {
		return ""
	}
	frames0 := make([]int, 0, len(dmg.FrameIndices))
	for _, idx1 := range dmg.FrameIndices {
		if idx1 > 0 {
			frames0 = append(frames0, idx1-1)
		}
	}
	n := dmg.AffectedFrames()
	if len(frames0) > 0 && n <= len(frames0) {
		return ammp4.FormatALACRepairedTag(frames0, dmg.SamplesPerFrame, sampleRate, dmg.RepairedVia, "amdl", repairedAt)
	}
	spf := int64(dmg.SamplesPerFrame)
	if spf <= 0 {
		spf = 4096
	}
	limit := min(len(frames0), domain.MaxALACDamageFrameIndices)
	frames := make([]ammp4.ALACRepairedFrame, 0, limit)
	for _, frame0 := range frames0[:limit] {
		rf := ammp4.ALACRepairedFrame{Pkt0: frame0}
		if sampleRate > 0 {
			rf.Seconds = float64(int64(frame0)*spf) / float64(sampleRate)
			rf.HasSeconds = true
		}
		frames = append(frames, rf)
	}
	return (ammp4.ALACRepairedTag{
		Result:    "repaired",
		Repaired:  n,
		Frames:    frames,
		Truncated: len(frames) > 0 && n > len(frames),
		Verified:  "proof_sha256",
		Via:       dmg.RepairedVia,
		At:        repairedAt,
		By:        "amdl",
	}).String()
}

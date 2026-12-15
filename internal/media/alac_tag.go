package media

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"amdl/internal/domain"
)

const (
	// mp4ALACBrokenKey is the iTunes freeform atom name
	// (----:com.apple.iTunes:AlacBroken) shared with Hiro when writing upstream
	// Apple Music ALAC damage diagnostics on affected tracks.
	mp4ALACBrokenKey = "AlacBroken"

	// flacALACBrokenKey is the corresponding uppercase Vorbis Comment and
	// download.disabled_tags identifier.
	flacALACBrokenKey = "ALACBROKEN"
)

// formatAlacBrokenTag formats an am-hook-compatible semicolon-delimited
// diagnostic string for upstream-damaged ALAC tracks, returning "" for clean
// tracks so clean audio files receive no AlacBroken / ALACBROKEN tag.
//
// Frame numbers in the `bad=` field are 0-based (matching am-hook and Hiro),
// with timestamps at frame start in seconds to 3 decimal places.
func formatAlacBrokenTag(dmg *domain.ALACDamage, bitDepth, sampleRate int, checkedAt time.Time) string {
	if !dmg.HasDamage() {
		return ""
	}
	hidden := max(0, dmg.InvisibleDamagedFrames)
	oversize := max(0, dmg.OversizeFrames)
	totalAffected := max(dmg.PatchedPackets, dmg.DamagedEscapeFrames)
	if len(dmg.DamagedFrames) > totalAffected {
		totalAffected = len(dmg.DamagedFrames)
	}
	noEnd := max(0, totalAffected-hidden-oversize)

	spf := int64(dmg.SamplesPerFrame)
	if spf <= 0 {
		spf = 4096
	}
	bad := formatAlacBrokenBadFrames(dmg, totalAffected, spf, sampleRate)

	fields := make([]string, 0, 14)
	add := func(k, v string) {
		if v != "" {
			fields = append(fields, k+"="+v)
		}
	}
	add("result", "damaged")
	add("noEnd", strconv.Itoa(noEnd))
	add("hidden", strconv.Itoa(hidden))
	add("oversize", strconv.Itoa(oversize))
	if dmg.TotalFrames > 0 {
		add("frames", strconv.Itoa(dmg.TotalFrames))
	}
	if dmg.EscapeFrames > 0 {
		add("escapes", strconv.Itoa(dmg.EscapeFrames))
	}
	if bitDepth > 0 && sampleRate > 0 {
		add("format", fmt.Sprintf("%d/%d", bitDepth, sampleRate))
	}
	add("bad", bad)
	add("packaged", strings.TrimSpace(dmg.PackagedAt))
	add("packager", sanitizeAlacTagValue(dmg.Packager))
	if dmg.PatchedPackets > 0 {
		add("endTagRepair", "on")
	} else {
		add("endTagRepair", "off")
	}
	if dmg.Concealed {
		add("conceal", "on")
	}
	if !checkedAt.IsZero() {
		add("checked", checkedAt.UTC().Format("2006-01-02T15:04:05Z"))
	}
	add("by", "amdl")
	return strings.Join(fields, "; ")
}

func formatAlacBrokenBadFrames(dmg *domain.ALACDamage, totalAffected int, spf int64, sampleRate int) string {
	frames := dmg.DamagedFrames
	if len(frames) == 0 && len(dmg.FrameIndices) > 0 {
		fallbackVerdict := "noEnd"
		if dmg.DamagedEscapeFrames > 0 && dmg.InvisibleDamagedFrames == dmg.DamagedEscapeFrames {
			fallbackVerdict = "hidden"
		}
		frames = make([]domain.ALACDamagedFrame, 0, len(dmg.FrameIndices))
		for _, idx := range dmg.FrameIndices {
			frames = append(frames, domain.ALACDamagedFrame{Index: idx, Verdict: fallbackVerdict})
		}
	}
	if len(frames) == 0 {
		return ""
	}
	limit := min(len(frames), domain.MaxALACDamageFrameIndices)
	parts := make([]string, 0, limit)
	for _, f := range frames[:limit] {
		if f.Index <= 0 {
			continue
		}
		frame0 := f.Index - 1
		verdict := f.Verdict
		if verdict == "" {
			verdict = "noEnd"
		}
		if sampleRate > 0 {
			sec := float64(int64(frame0)*spf) / float64(sampleRate)
			parts = append(parts, fmt.Sprintf("#%d@%.3f:%s", frame0, sec, verdict))
		} else {
			parts = append(parts, fmt.Sprintf("#%d:%s", frame0, verdict))
		}
	}
	if len(parts) == 0 {
		return ""
	}
	out := strings.Join(parts, ",")
	if totalAffected > len(parts) {
		out += ",…"
	}
	return out
}

func sanitizeAlacTagValue(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	r := strings.NewReplacer(";", " ", "=", " ", "\r", " ", "\n", " ")
	return strings.TrimSpace(r.Replace(s))
}

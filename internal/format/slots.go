package format

import (
	"errors"
	"fmt"
	"strings"
)

// ErrSlotQualityConflict is returned by PlanSlotCodecs when every candidate
// codec for a track's main slot is already occupied by an active secondary
// quality slot.
var ErrSlotQualityConflict = errors.New("quality_present")

// TrackSlot captures the slot state needed to plan audio resets and predict
// post-reset target codecs. Both internal/db.ResetFiles and desktop overwrite
// preview execute PlanTrackResetWithConfig / PlanSlotCodecs /
// SlotHasExistingFile over this single model.
type TrackSlot struct {
	Slot            string
	AudioState      string
	Codec           string
	Path            string
	HasCompleted    bool
	QualityPriority []string
	WillReset       bool
}

// CodecConfig captures the effective audio/video quality policy shared across
// reset validation, slot codec planning, and desktop overwrite preview.
type CodecConfig struct {
	QualityPriority   []string
	CodecAlternative  bool
	LosslessFormat    string
	MusicVideoQuality string
	MusicVideoCodec   string
}

// CodecConfigOverrides holds optional per-record overrides layered over a
// base CodecConfig, mirroring internal/config.DownloadOverrides.Apply.
type CodecConfigOverrides struct {
	QualityPriority   *[]string
	CodecAlternative  *bool
	LosslessFormat    *string
	MusicVideoQuality *string
	MusicVideoCodec   *string
}

// NormalizeQualityPriority normalizes legacy codec tokens (such as "aac-lc"
// -> "aac") and deduplicates repeated entries while preserving precedence.
func NormalizeQualityPriority(priority []string) []string {
	if len(priority) == 0 {
		return nil
	}
	out := make([]string, 0, len(priority))
	seen := make(map[string]struct{}, len(priority))
	for _, raw := range priority {
		tok := strings.ToLower(strings.TrimSpace(raw))
		if tok == "" {
			continue
		}
		if tok == "aac-lc" {
			tok = "aac"
		}
		if _, dup := seen[tok]; dup {
			continue
		}
		seen[tok] = struct{}{}
		out = append(out, tok)
	}
	return out
}

// Apply returns base with every non-nil override substituted. Nil-safe.
func (o *CodecConfigOverrides) Apply(base CodecConfig) CodecConfig {
	out := base
	out.QualityPriority = NormalizeQualityPriority(base.QualityPriority)
	out.LosslessFormat = strings.TrimSpace(base.LosslessFormat)
	out.MusicVideoQuality = strings.TrimSpace(base.MusicVideoQuality)
	out.MusicVideoCodec = strings.TrimSpace(base.MusicVideoCodec)
	if o == nil {
		return out
	}
	if o.QualityPriority != nil {
		out.QualityPriority = NormalizeQualityPriority(*o.QualityPriority)
	}
	if o.CodecAlternative != nil {
		out.CodecAlternative = *o.CodecAlternative
	}
	if o.LosslessFormat != nil {
		out.LosslessFormat = strings.TrimSpace(*o.LosslessFormat)
	}
	if o.MusicVideoQuality != nil {
		out.MusicVideoQuality = strings.TrimSpace(*o.MusicVideoQuality)
	}
	if o.MusicVideoCodec != nil {
		out.MusicVideoCodec = strings.TrimSpace(*o.MusicVideoCodec)
	}
	return out
}

// SlotHasExistingFile reports whether slot currently refers to an existing
// completed file on disk that an overwriting audio reset would replace:
//   - "done" slots always count (including partial test fixtures without completed_at),
//   - "missing" slots do not (a disk check confirmed the file is absent),
//   - empty AudioState (minimal fixtures) counts when Path is non-empty,
//   - other states (failed, given_up, pending, running, unavailable) count
//     when a previous download completed (HasCompleted) and Path is non-empty.
func SlotHasExistingFile(slot TrackSlot) bool {
	switch slot.AudioState {
	case "done":
		return true
	case "missing":
		return false
	case "":
		return strings.TrimSpace(slot.Path) != ""
	default:
		return slot.HasCompleted && strings.TrimSpace(slot.Path) != ""
	}
}

// SlotKey formats a canonical "<song_id>:<slot>" identifier for binding
// overwrite confirmation to exact slots across preview and backend reset.
func SlotKey(songID, slot string) string {
	songID = strings.TrimSpace(songID)
	slot = strings.TrimSpace(slot)
	if slot == "" {
		slot = "main"
	}
	return songID + ":" + slot
}

// ParseSlotKey parses a "<song_id>:<slot>" identifier, splitting on the last
// colon so song IDs remain unambiguous.
func ParseSlotKey(raw string) (songID, slot string, ok bool) {
	raw = strings.TrimSpace(raw)
	idx := strings.LastIndexByte(raw, ':')
	if idx <= 0 || idx >= len(raw)-1 {
		return "", "", false
	}
	songID = strings.TrimSpace(raw[:idx])
	slot = strings.TrimSpace(raw[idx+1:])
	if songID == "" || slot == "" {
		return "", "", false
	}
	return songID, slot, true
}

// ConfiguredCodec validates and normalizes one configured audio codec token.
// Distinct codecs such as "aac" and "aac-classic" stay distinct.
func ConfiguredCodec(value string) (string, error) {
	codec := strings.ToLower(strings.TrimSpace(value))
	if codec == "" {
		return "", fmt.Errorf("codec in quality_priority cannot be empty")
	}
	switch codec {
	case "alac", "aac", "aac-classic", "he", "xhe", "aac-binaural", "aac-downmix", "he-binaural", "he-downmix", "ec3", "ac3":
		return codec, nil
	default:
		return "", fmt.Errorf("unsupported configured codec %q", value)
	}
}

// ConfiguredCodecs resolves quality_priority with codec_alternative applied,
// preserving exact backend precedence and deduplication.
func ConfiguredCodecs(priority []string, codecAlternative bool) ([]string, error) {
	values := append([]string(nil), priority...)
	if len(values) == 0 {
		return nil, fmt.Errorf("quality_priority must contain at least one codec")
	}
	if !codecAlternative && len(values) > 1 {
		values = values[:1]
	}
	codecs := make([]string, 0, len(values))
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		codec, err := ConfiguredCodec(value)
		if err != nil {
			return nil, err
		}
		if _, exists := seen[codec]; exists {
			continue
		}
		seen[codec] = struct{}{}
		codecs = append(codecs, codec)
	}
	if len(codecs) == 0 {
		return nil, fmt.Errorf("quality_priority must contain at least one codec")
	}
	return codecs, nil
}

// CodecSatisfiesSlot reports whether existingCodec already fulfills
// requestedSlot. FLAC satisfies an ALAC slot; distinct AAC variants such as
// "aac" and "aac-classic" do NOT satisfy each other.
func CodecSatisfiesSlot(existingCodec, requestedSlot string) bool {
	if existingCodec == "" || existingCodec == requestedSlot {
		return true
	}
	return requestedSlot == "alac" && existingCodec == "flac"
}

// CodecOverlapsSlot reports whether codec conflicts with a secondary slot
// identified by (slot, slotCodec).
func CodecOverlapsSlot(codec, slot, slotCodec string) bool {
	if codec == "" {
		return false
	}
	if slot != "" && (CodecSatisfiesSlot(codec, slot) || CodecSatisfiesSlot(slot, codec)) {
		return true
	}
	if slotCodec != "" && (CodecSatisfiesSlot(codec, slotCodec) || CodecSatisfiesSlot(slotCodec, codec)) {
		return true
	}
	return false
}

// QualityPriorityContains reports whether prio includes any entry overlapping
// codec.
func QualityPriorityContains(prio []string, codec string) bool {
	if len(prio) == 0 || codec == "" {
		return false
	}
	for _, p := range prio {
		if CodecOverlapsSlot(p, codec, codec) {
			return true
		}
	}
	return false
}

// SlotCodecConflictsAny reports whether candidate conflicts with any excluded
// secondary slot name or codec, matching backend media.trackRun.slotCodecs().
func SlotCodecConflictsAny(candidate string, excluded []string) bool {
	if candNorm, err := ConfiguredCodec(candidate); err == nil {
		candidate = candNorm
	}
	for _, ex := range excluded {
		norm := ex
		if exNorm, err := ConfiguredCodec(ex); err == nil {
			norm = exNorm
		}
		if candidate == norm {
			return true
		}
		if (candidate == "alac" && norm == "flac") || (candidate == "flac" && norm == "alac") {
			return true
		}
	}
	return false
}

// IsLosslessCodec reports whether a codec token represents a lossless format.
func IsLosslessCodec(codec string) bool {
	low := strings.ToLower(strings.TrimSpace(codec))
	return low == "alac" || low == "flac"
}

// PlanTrackReset evaluates one track's slots under an audio reset request
// without an explicit effective codec policy. Callers that know the effective
// (quality_priority, codec_alternative) should call PlanTrackResetWithConfig
// so implicit main-slot candidate exhaustion is caught atomically before any
// database write.
func PlanTrackReset(slots []TrackSlot, overridePriority []string, allowSkipConflicting bool) (skipSecondary map[string]bool, conflict bool, mainTarget, conflictSlot string) {
	return PlanTrackResetWithConfig(slots, overridePriority, nil, true, allowSkipConflicting)
}

// PlanTrackResetWithConfig evaluates one track's slots under an audio reset
// request against effective (effectivePriority, codecAlternative), mirroring
// internal/db.Store.ResetFiles and media.trackRun.slotCodecs() atomically:
//   - untouched tracks (no slot with WillReset) and untouched (main, sec)
//     pairs with historical overlap are ignored so missing-only or scoped
//     resets are never blocked by unrelated completed tracks;
//   - skipSecondary names secondary slots skipped (instead of conflicting)
//     when allowSkipConflicting is true and they would be reset alongside main;
//   - conflict is true when the reset would abort with db.ErrQualityPresent
//     (0 slots reset across the entire transaction).
func PlanTrackResetWithConfig(slots []TrackSlot, overridePriority, effectivePriority []string, codecAlternative, allowSkipConflicting bool) (skipSecondary map[string]bool, conflict bool, mainTarget, conflictSlot string) {
	anyReset := false
	var mainSlot *TrackSlot
	for i := range slots {
		if slots[i].WillReset {
			anyReset = true
		}
		if slots[i].Slot == "main" {
			mainSlot = &slots[i]
		}
	}
	if !anyReset || mainSlot == nil {
		return nil, false, "", ""
	}
	mActiveAfter := mainSlot.WillReset || mainSlot.AudioState != "unavailable"
	if !mActiveAfter {
		return nil, false, "", ""
	}
	switch {
	case mainSlot.WillReset && len(overridePriority) > 0:
		mainTarget = overridePriority[0]
	case mainSlot.Codec != "" && mainSlot.AudioState != "unavailable" &&
		(mainSlot.AudioState == "done" || mainSlot.AudioState == "missing" || QualityPriorityContains(mainSlot.QualityPriority, mainSlot.Codec)):
		// When main already landed a codec (done, missing on disk after
		// finishing, or retrying a previously landed fallback codec still
		// permitted by its priority list) and no new QualityPriority is
		// requested, main's occupied codec is its actual landed audio_codec
		// (e.g. alac after fallback from [ec3, alac]), not the unattained
		// head of its priority list.
		mainTarget = mainSlot.Codec
	case len(mainSlot.QualityPriority) > 0:
		mainTarget = mainSlot.QualityPriority[0]
	default:
		mainTarget = mainSlot.Codec
	}
	if mainTarget != "" {
		for _, sec := range slots {
			if sec.Slot == "main" {
				continue
			}
			if !mainSlot.WillReset && !sec.WillReset {
				continue
			}
			secActiveAfter := sec.WillReset || sec.AudioState != "unavailable"
			if !secActiveAfter {
				continue
			}
			if !CodecOverlapsSlot(mainTarget, sec.Slot, sec.Codec) {
				continue
			}
			if allowSkipConflicting && sec.WillReset {
				if skipSecondary == nil {
					skipSecondary = make(map[string]bool)
				}
				skipSecondary[sec.Slot] = true
				continue
			}
			return nil, true, mainTarget, sec.Slot
		}
	}
	if !mainSlot.WillReset {
		return skipSecondary, false, mainTarget, ""
	}
	slotPrio := mainSlot.QualityPriority
	if len(overridePriority) > 0 {
		slotPrio = overridePriority
	}
	effPrio := effectivePriority
	if len(slotPrio) > 0 {
		effPrio = slotPrio
	}
	if len(effPrio) == 0 {
		return skipSecondary, false, mainTarget, ""
	}
	// On a joint reset with allowSkipConflicting, avoid reactivating an
	// unavailable secondary slot that collides with main's first candidate
	// codec (skipping an unavailable slot leaves it inactive).
	if allowSkipConflicting {
		if candidates, cerr := ConfiguredCodecs(NormalizeQualityPriority(effPrio), codecAlternative); cerr == nil && len(candidates) > 0 {
			first := candidates[0]
			for _, sec := range slots {
				if sec.Slot == "main" || !sec.WillReset || sec.AudioState != "unavailable" || skipSecondary[sec.Slot] {
					continue
				}
				if CodecOverlapsSlot(first, sec.Slot, sec.Codec) {
					if skipSecondary == nil {
						skipSecondary = make(map[string]bool)
					}
					skipSecondary[sec.Slot] = true
				}
			}
		}
	}
	excluded := SecondaryExcludedCodecs(slots, skipSecondary)
	if len(excluded) == 0 {
		return skipSecondary, false, mainTarget, ""
	}
	_, planErr := PlanSlotCodecs("main", slotPrio, effectivePriority, codecAlternative, excluded)
	if errors.Is(planErr, ErrSlotQualityConflict) {
		conflictTarget := mainTarget
		if candidates, cerr := ConfiguredCodecs(NormalizeQualityPriority(effPrio), codecAlternative); cerr == nil && len(candidates) > 0 {
			conflictTarget = candidates[0]
		}
		conflictSec := excluded[0]
		for _, sec := range slots {
			if sec.Slot == "main" {
				continue
			}
			willReset := sec.WillReset && !skipSecondary[sec.Slot]
			if !willReset && sec.AudioState == "unavailable" {
				continue
			}
			if CodecOverlapsSlot(conflictTarget, sec.Slot, sec.Codec) {
				conflictSec = sec.Slot
				break
			}
		}
		return nil, true, conflictTarget, conflictSec
	}
	return skipSecondary, false, mainTarget, ""
}

// SecondaryExcludedCodecs collects the slot names and landed codecs of every
// secondary slot that will be active (non-unavailable) after a reset, matching
// the SQL GROUP_CONCAT in internal/db.Store.planSlots.
func SecondaryExcludedCodecs(slots []TrackSlot, skipSecondary map[string]bool) []string {
	var excluded []string
	seen := make(map[string]bool)
	add := func(v string) {
		v = strings.TrimSpace(v)
		if v != "" && !seen[v] {
			seen[v] = true
			excluded = append(excluded, v)
		}
	}
	for _, sec := range slots {
		if sec.Slot == "main" {
			continue
		}
		willReset := sec.WillReset && !skipSecondary[sec.Slot]
		secActiveAfter := willReset || sec.AudioState != "unavailable"
		if !secActiveAfter {
			continue
		}
		add(sec.Slot)
		if sec.Codec != "" && sec.Codec != sec.Slot {
			add(sec.Codec)
		}
	}
	return excluded
}

// PlanSlotCodecs computes the exact ordered codec candidate list that
// media.trackRun.slotCodecs() will attempt for one planned slot.
func PlanSlotCodecs(slot string, slotPriority, globalPriority []string, codecAlternative bool, excludedCodecs []string) ([]string, error) {
	if slot != "" && slot != "main" {
		codec, err := ConfiguredCodec(slot)
		if err != nil {
			return nil, err
		}
		return []string{codec}, nil
	}
	prio := NormalizeQualityPriority(globalPriority)
	if len(slotPriority) > 0 {
		prio = NormalizeQualityPriority(slotPriority)
	}
	codecs, err := ConfiguredCodecs(prio, codecAlternative)
	if err != nil || len(excludedCodecs) == 0 {
		return codecs, err
	}
	filtered := make([]string, 0, len(codecs))
	for _, c := range codecs {
		if SlotCodecConflictsAny(c, excludedCodecs) {
			continue
		}
		filtered = append(filtered, c)
	}
	if len(filtered) == 0 {
		return nil, fmt.Errorf("%w: all candidate codecs already exist in secondary quality slots", ErrSlotQualityConflict)
	}
	return filtered, nil
}

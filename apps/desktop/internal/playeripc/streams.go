package playeripc

import (
	"slices"
	"strings"
)

// Canonical playback stream slots ordered for menu display and customization.
// EC-3 / AC-3 are intentionally omitted until standalone multichannel decoding
// is wired into the player.
const (
	SlotLocal         = "local"
	SlotHiRes         = "hires"
	SlotLossless      = "lossless"
	SlotAtmosBinaural = "atmos-binaural"
	SlotAtmosDownmix  = "atmos-downmix"
	SlotHigh          = "high"
	SlotEfficient     = "efficient"
)

// AllStreamSlots lists every supported playable stream slot in canonical order.
var AllStreamSlots = []string{
	SlotLocal,
	SlotHiRes,
	SlotLossless,
	SlotAtmosBinaural,
	SlotAtmosDownmix,
	SlotHigh,
	SlotEfficient,
}

// DefaultQualityMenuSlots is the default set of encodings shown in the outer
// player quality popover; the remaining slots start tucked under "More codecs".
var DefaultQualityMenuSlots = []string{
	SlotLocal,
	SlotHiRes,
	SlotLossless,
	SlotAtmosBinaural,
	SlotHigh,
}

// IsKnownStreamSlot reports whether slot is one of AllStreamSlots.
func IsKnownStreamSlot(slot string) bool {
	return slices.Contains(AllStreamSlots, slot)
}

// IsPlayableOnlineSlot reports whether slot names a playable online rendition
// (everything in AllStreamSlots except SlotLocal).
func IsPlayableOnlineSlot(slot string) bool {
	return slot != SlotLocal && IsKnownStreamSlot(slot)
}

// NormalizeQualityMenu parses a comma-separated list of pinned outer-layer
// stream slots, dropping unknown or duplicate entries. An empty or all-invalid
// string yields a fresh copy of DefaultQualityMenuSlots.
func NormalizeQualityMenu(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return slices.Clone(DefaultQualityMenuSlots)
	}
	var out []string
	for part := range strings.SplitSeq(raw, ",") {
		s := strings.TrimSpace(part)
		if IsKnownStreamSlot(s) && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		return slices.Clone(DefaultQualityMenuSlots)
	}
	return out
}

// EncodeQualityMenu serializes pinned slots to a canonical comparable string.
func EncodeQualityMenu(slots []string) string {
	var clean []string
	for _, s := range slots {
		s = strings.TrimSpace(s)
		if IsKnownStreamSlot(s) && !slices.Contains(clean, s) {
			clean = append(clean, s)
		}
	}
	if len(clean) == 0 {
		clean = DefaultQualityMenuSlots
	}
	return strings.Join(clean, ",")
}

// UnusedQualitySlots returns every slot in AllStreamSlots absent from pinned,
// in canonical order.
func UnusedQualitySlots(pinned []string) []string {
	var rest []string
	for _, s := range AllStreamSlots {
		if !slices.Contains(pinned, s) {
			rest = append(rest, s)
		}
	}
	return rest
}

// TrackStream describes one concrete playable rendition available for a track,
// either a completed local download or a live Apple Music HLS audio stream.
type TrackStream struct {
	Slot       string `json:"slot"`
	LocalIndex int    `json:"local_index,omitempty"`
	Codec      string `json:"codec"`
	BitDepth   int    `json:"bit_depth,omitempty"`
	SampleRate int    `json:"sample_rate,omitempty"`
	BitRate    int    `json:"bitrate,omitempty"`
	Quality    string `json:"quality,omitempty"`
	AudioGroup string `json:"audio_group,omitempty"`
}

// StreamSwitch identifies a per-track stream selection without modifying the
// listener's global playback preferences.
type StreamSwitch struct {
	Slot       string `json:"slot"`
	LocalIndex int    `json:"local_index,omitempty"`
	AudioGroup string `json:"audio_group,omitempty"`
}

// SlotOfStatus maps the decoder's active Status to its canonical stream slot.
func SlotOfStatus(st Status) string {
	if st.Local {
		return SlotLocal
	}
	switch {
	case IsAtmos(st.Signal.Quality):
		return st.Signal.Quality
	case IsLosslessCodec(st.Codec) && st.Signal.SampleRate > 48000:
		return SlotHiRes
	case IsLosslessCodec(st.Codec):
		return SlotLossless
	case st.Signal.Quality == SlotEfficient:
		return SlotEfficient
	case st.Signal.Quality == SlotHigh:
		return SlotHigh
	case st.Codec == "aac" && st.Signal.Bitrate > 0 && st.Signal.Bitrate <= 64000:
		return SlotEfficient
	case st.Codec != "":
		return SlotHigh
	default:
		return ""
	}
}

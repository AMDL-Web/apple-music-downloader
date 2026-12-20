package playerstate

import (
	"slices"
	"strings"

	"github.com/SyngUp/amcore-hiro-go/playback/stereo"
)

// Canonical playback stream slots ordered for menu display and customization.
const (
	SlotLocal         = "local"
	SlotHiRes         = stereo.HiRes
	SlotLossless      = stereo.Lossless
	SlotAtmosEC3      = stereo.AtmosEC3
	SlotAtmosBinaural = stereo.AtmosBinaural
	SlotAtmosDownmix  = stereo.AtmosDownmix
	SlotHigh          = stereo.High
	SlotEfficient     = stereo.Efficient
)

// AllStreamSlots lists every supported playable stream slot in canonical order.
var AllStreamSlots = append([]string{SlotLocal}, stereo.SpatialSlots()...)

// DefaultQualityMenuSlots is the default set of encodings shown in the outer
// player quality popover; the remaining slots start tucked under "More codecs".
var DefaultQualityMenuSlots = []string{
	SlotLocal,
	SlotHiRes,
	SlotLossless,
	SlotAtmosEC3,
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
	return stereo.SlotForSignal(st.Signal.Quality, st.Codec, st.Signal.SampleRate, st.Signal.Bitrate)
}

// CorrespondingOnlineSlot returns the online stream slot that matches a local
// download, or "" when the download has no unambiguous online equivalent.
func CorrespondingOnlineSlot(st TrackStream) string {
	if st.Slot != SlotLocal {
		return ""
	}
	switch strings.ToLower(strings.TrimSpace(st.Codec)) {
	case "ac3", "ac-3":
		return ""
	case "ec3", "ec-3":
		return SlotAtmosEC3
	case "alac", "flac":
		if st.SampleRate <= 0 {
			return ""
		}
		return stereo.SlotForSignal("", st.Codec, st.SampleRate, st.BitRate)
	case "aac":
		switch st.Quality {
		case SlotAtmosBinaural, SlotAtmosDownmix, SlotEfficient, SlotHigh:
			return st.Quality
		}
		if st.BitRate <= 0 {
			return ""
		}
		return stereo.SlotForSignal("", st.Codec, st.SampleRate, st.BitRate)
	default:
		return ""
	}
}

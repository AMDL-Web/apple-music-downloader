package playerstate

import "github.com/SyngUp/amcore-hiro-go/playback"

// AudioPreferences is kept comparable so a settings change can update the
// active player without resetting the queue. A missing stream level selects
// Hi-Res Lossless. Persist false for Sound Check to remember an opt-out.
type AudioPreferences struct {
	SoundCheck       bool   `json:"sound_check"`
	ListeningHistory bool   `json:"player_listening_history,omitempty"`
	MatchRate        bool   `json:"match_rate,omitempty"`
	Stream           Stream `json:"player_stream,omitzero"`
	CrossfadeSeconds int    `json:"player_crossfade_seconds,omitempty"`
	CacheMiB         int    `json:"player_cache_mib,omitempty"`
	DeviceID         string `json:"player_device,omitempty"`
}

type Stream struct {
	Level  string `json:"level,omitempty"`
	Policy string `json:"policy,omitempty"`
	Atmos  string `json:"atmos,omitempty"`
}

func (s Stream) Normalized() Stream {
	switch s.Level {
	case "efficient", "high", "lossless":
	default:
		s.Level = "hires"
	}
	if s.Policy != "stable" && s.Policy != "strict" {
		s.Policy = ""
	}
	if s.Atmos != "headphones" && s.Atmos != "speakers" {
		s.Atmos = ""
	}
	return s
}

func (p AudioPreferences) Normalized() AudioPreferences {
	p.Stream = p.Stream.Normalized()
	switch p.CrossfadeSeconds {
	case 3, 6, 9:
	default:
		p.CrossfadeSeconds = 0
	}
	switch p.CacheMiB {
	case -1, 1024, 2048, 5120, 10240:
	default:
		p.CacheMiB = 512
	}
	return p
}

func (p AudioPreferences) CacheBytes() int64 {
	return int64(max(0, p.Normalized().CacheMiB)) << 20
}

// IsAtmos reports whether quality names one of Apple Music's stereo Dolby Atmos
// renderings.
func IsAtmos(quality string) bool {
	return quality == SlotAtmosBinaural || quality == SlotAtmosDownmix
}

// AtmosMix returns the mix used by a stereo rendition.
func AtmosMix(quality string) string {
	_, mix := playback.SplitAsk(quality)
	return mix
}

// IsLosslessCodec reports whether codec is an Apple Music lossless codec.
func IsLosslessCodec(codec string) bool {
	return codec == "alac" || codec == "flac"
}

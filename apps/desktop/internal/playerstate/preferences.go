package playerstate

import (
	"github.com/SyngUp/amcore-hiro-go/playback"
	"github.com/SyngUp/amcore-hiro-go/player/spatial"
)

// SpatialPreferences configures Dolby Atmos (EC-3 JOC) output layout and
// binaural headphone rendering. Kept comparable so settings updates never
// reset the active queue.
type SpatialPreferences struct {
	Output   string `json:"output,omitempty"` // "", "binaural", "5.1", "7.1", "5.1.2", "7.1.4" ("" normalizes to "binaural")
	Head     string `json:"head,omitempty"`   // SADIE II model ID ("D2", "D1", "H3".."H20"; "" normalizes to "D2")
	Room     string `json:"room,omitempty"`   // "", "near", "mid", "far" ("" = dry)
	Dynamics bool   `json:"dynamics"`         // +3.5 dB makeup & -1.0 dBTP limiter (default on; persist false for opt-out)
}

// Normalized returns s with canonical defaults for missing or invalid fields.
func (s SpatialPreferences) Normalized() SpatialPreferences {
	switch s.Output {
	case "5.1", "7.1", "5.1.2", "7.1.4":
	default:
		s.Output = string(spatial.Binaural)
	}
	if norm, err := (spatial.BinauralOptions{Head: s.Head}).Validate(); err == nil {
		s.Head = norm.Head
	} else {
		s.Head = spatial.DefaultHeadModel
	}
	switch s.Room {
	case "near", "mid", "far":
	default:
		s.Room = ""
	}
	return s
}

// Layout returns the normalized spatial output layout.
func (s SpatialPreferences) Layout() spatial.Layout {
	return spatial.Layout(s.Normalized().Output)
}

// BinauralOptions returns the normalized binaural renderer configuration.
func (s SpatialPreferences) BinauralOptions() spatial.BinauralOptions {
	norm := s.Normalized()
	return spatial.BinauralOptions{
		Head:     norm.Head,
		Room:     spatial.BinauralRoom(norm.Room),
		Dynamics: norm.Dynamics,
	}
}

// AudioPreferences is kept comparable so a settings change can update the
// active player without resetting the queue. A missing stream level selects
// Hi-Res Lossless. Persist false for Sound Check to remember an opt-out.
type AudioPreferences struct {
	SoundCheck       bool               `json:"sound_check"`
	ListeningHistory bool               `json:"player_listening_history,omitempty"`
	MatchRate        bool               `json:"match_rate,omitempty"`
	Stream           Stream             `json:"player_stream,omitzero"`
	Spatial          SpatialPreferences `json:"player_spatial,omitzero"`
	CrossfadeSeconds int                `json:"player_crossfade_seconds,omitempty"`
	CacheMiB         int                `json:"player_cache_mib,omitempty"`
	DeviceID         string             `json:"player_device,omitempty"`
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
	if s.Atmos != "ec3" && s.Atmos != "headphones" && s.Atmos != "speakers" {
		s.Atmos = ""
	}
	return s
}

func (p AudioPreferences) Normalized() AudioPreferences {
	p.Stream = p.Stream.Normalized()
	p.Spatial = p.Spatial.Normalized()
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

// IsAtmos reports whether quality names one of Apple Music's Dolby Atmos
// renditions (standalone EC-3 JOC or stereo binaural/downmix).
func IsAtmos(quality string) bool {
	return quality == SlotAtmosEC3 || quality == SlotAtmosBinaural || quality == SlotAtmosDownmix
}

// IsSpatialEC3 reports whether quality or codec identifies a standalone Dolby
// Atmos EC-3 JOC stream.
func IsSpatialEC3(quality, codec string) bool {
	return quality == SlotAtmosEC3 || codec == "ec3" || codec == "ec-3"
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

package playeripc

// AudioPreferences is kept comparable so a settings change can update the
// active player without resetting the queue. Zero preserves the original
// desktop defaults, including lossless streaming and a 512 MiB audio cache.
type AudioPreferences struct {
	SoundCheck       bool   `json:"sound_check,omitempty"`
	MatchRate        bool   `json:"match_rate,omitempty"`
	Stream           Stream `json:"player_stream,omitzero"`
	Equalizer        string `json:"player_equalizer,omitempty"`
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
	case "efficient", "high", "hires":
	default:
		s.Level = "lossless"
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
	if p.Equalizer != "bass" && p.Equalizer != "vocal" {
		p.Equalizer = ""
	}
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

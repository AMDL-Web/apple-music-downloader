package app

import (
	"encoding/json"
	"errors"
	"math"
	"net/http"

	"amdl/apps/desktop/internal/listening"
	"amdl/apps/desktop/internal/playeripc"
	"amdl/internal/client"
)

type browserPlayerPrefs struct {
	playeripc.AudioPreferences
	LyricDetail string  `json:"player_lyric_detail,omitempty"`
	Volume      float64 `json:"player_volume,omitempty"`
	HasVolume   bool    `json:"player_has_volume,omitempty"`
}

func encodeBrowserPlayerPrefs(prefs playeripc.AudioPreferences, lyricDetail string, volume float64) string {
	p := browserPlayerPrefs{
		AudioPreferences: prefs.Normalized(),
		LyricDetail:      normalizeLyricDetail(lyricDetail),
		Volume:           clampUnit(volume),
		HasVolume:        true,
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return ""
	}
	return string(raw)
}

func decodeBrowserPlayerPrefs(raw string) (playeripc.AudioPreferences, string, float64, bool) {
	if raw == "" {
		return playeripc.AudioPreferences{SoundCheck: true}.Normalized(), "", listening.DefaultVolume, false
	}
	p := browserPlayerPrefs{
		AudioPreferences: playeripc.AudioPreferences{SoundCheck: true},
		Volume:           listening.DefaultVolume,
	}
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		return playeripc.AudioPreferences{SoundCheck: true}.Normalized(), "", listening.DefaultVolume, false
	}
	vol := listening.DefaultVolume
	if p.HasVolume {
		vol = clampUnit(p.Volume)
	}
	return p.AudioPreferences.Normalized(), normalizeLyricDetail(p.LyricDetail), vol, true
}

func normalizeLyricDetail(v string) string {
	if v == "translation" || v == "pronunciation" {
		return v
	}
	return ""
}

func clampUnit(v float64) float64 {
	if math.IsNaN(v) || v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

// soundCheckLinearGain computes the linear amplitude multiplier for Apple Music
// Sound Check loudness metadata, preventing digital clipping via true-peak
// limiting when peak is available.
func soundCheckLinearGain(gainDB, peak float64, hasLoudness, enabled bool) float64 {
	if !enabled || !hasLoudness || math.IsNaN(gainDB) || math.IsInf(gainDB, 0) {
		return 1.0
	}
	g := math.Pow(10, gainDB/20.0)
	if peak > 0 && !math.IsNaN(peak) && !math.IsInf(peak, 0) && g*peak > 0.99 {
		g = 0.99 / peak
	}
	if g < 0.05 {
		return 0.05
	}
	if g > 4.0 {
		return 4.0
	}
	return g
}

// webPlayerFailureCategory maps a backend API or transport error from
// /api/v1/player/resolve into the desktop UI's closed failure vocabulary.
func webPlayerFailureCategory(err error) string {
	if err == nil {
		return ""
	}
	var apiErr *client.APIError
	if errors.As(err, &apiErr) {
		if len(apiErr.Details) > 0 {
			var d struct {
				Category string `json:"category"`
			}
			if json.Unmarshal(apiErr.Details, &d) == nil && d.Category != "" {
				return d.Category
			}
		}
		switch apiErr.Status {
		case http.StatusForbidden, http.StatusUnauthorized:
			return "account"
		case http.StatusNotAcceptable:
			return "quality"
		case http.StatusTooManyRequests:
			return "rateLimited"
		case http.StatusServiceUnavailable:
			return "unavailable"
		}
	}
	return "play"
}

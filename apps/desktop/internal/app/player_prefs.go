package app

import (
	"encoding/json"
	"math"
	"strings"

	"amdl/apps/desktop/internal/playerstate"
)

type browserPlayerPrefsPayload struct {
	SoundCheck       bool                           `json:"sound_check"`
	ListeningHistory bool                           `json:"listening_history,omitempty"`
	Stream           playerstate.Stream             `json:"stream,omitzero"`
	Spatial          playerstate.SpatialPreferences `json:"spatial,omitzero"`
	CrossfadeSeconds int                            `json:"crossfade_seconds,omitempty"`
	CacheMiB         int                            `json:"cache_mib,omitempty"`
	DeviceID         string                         `json:"device_id,omitempty"`
	LyricDetail      string                         `json:"lyric_detail,omitempty"`
	QualityMenu      string                         `json:"quality_menu,omitempty"`
	Volume           *float64                       `json:"volume"`
}

func encodeBrowserPlayerPrefs(prefs playerstate.AudioPreferences, lyricDetail, qualityMenu string, volume float64) string {
	p := prefs.Normalized()
	volume = clampUnit(volume)
	b, err := json.Marshal(browserPlayerPrefsPayload{
		SoundCheck:       p.SoundCheck,
		ListeningHistory: p.ListeningHistory,
		Stream:           p.Stream,
		Spatial:          p.Spatial,
		CrossfadeSeconds: p.CrossfadeSeconds,
		CacheMiB:         p.CacheMiB,
		DeviceID:         p.DeviceID,
		LyricDetail:      lyricDetail,
		QualityMenu:      qualityMenu,
		Volume:           &volume,
	})
	if err != nil {
		return ""
	}
	return string(b)
}

func decodeBrowserPlayerPrefs(raw string) (playerstate.AudioPreferences, string, string, float64, bool) {
	p := browserPlayerPrefsPayload{
		Spatial: playerstate.SpatialPreferences{Dynamics: true},
	}
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		return playerstate.AudioPreferences{}, "", "", 0, false
	}
	prefs := playerstate.AudioPreferences{
		SoundCheck:       p.SoundCheck,
		ListeningHistory: p.ListeningHistory,
		Stream:           p.Stream,
		Spatial:          p.Spatial,
		CrossfadeSeconds: p.CrossfadeSeconds,
		CacheMiB:         p.CacheMiB,
		DeviceID:         p.DeviceID,
	}.Normalized()
	vol := 1.0
	if p.Volume != nil && *p.Volume >= 0 && *p.Volume <= 1 {
		vol = *p.Volume
	}
	qm := strings.TrimSpace(p.QualityMenu)
	if qm != "" {
		qm = playerstate.EncodeQualityMenu(playerstate.NormalizeQualityMenu(qm))
	}
	return prefs, p.LyricDetail, qm, vol, true
}

func clampUnit(v float64) float64 {
	if math.IsNaN(v) || v < 0 {
		return 0
	}
	return min(v, 1)
}

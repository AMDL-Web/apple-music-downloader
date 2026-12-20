package app

import (
	"testing"

	"amdl/apps/desktop/internal/playerstate"
)

func TestBrowserPlayerPrefsRoundTrip(t *testing.T) {
	t.Parallel()
	prefs := playerstate.AudioPreferences{
		SoundCheck:       false,
		ListeningHistory: true,
		Stream:           playerstate.Stream{Level: "lossless", Policy: "stable", Atmos: "ec3"},
		Spatial:          playerstate.SpatialPreferences{Output: "7.1.4", Head: "D1", Room: "mid", Dynamics: true},
		CrossfadeSeconds: 6,
		CacheMiB:         1024,
		DeviceID:         "sink-1",
	}
	for _, volume := range []float64{0.42, 0} {
		raw := encodeBrowserPlayerPrefs(prefs, "translation", "hires,atmos-binaural,high", volume)
		gotPrefs, gotLyric, gotMenu, gotVol, ok := decodeBrowserPlayerPrefs(raw)
		if !ok {
			t.Fatal("decode failed")
		}
		if gotPrefs != prefs || gotLyric != "translation" || gotMenu != "hires,atmos-binaural,high" || gotVol != volume {
			t.Fatalf("roundtrip mismatch: prefs=%+v lyric=%q menu=%q vol=%v", gotPrefs, gotLyric, gotMenu, gotVol)
		}
	}
}

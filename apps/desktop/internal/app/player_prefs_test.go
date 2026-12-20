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
		raw := encodeBrowserPlayerPrefs(prefs, "translation", "large", "hires,atmos-binaural,high", volume)
		gotPrefs, gotLyric, gotSize, gotMenu, gotVol, ok := decodeBrowserPlayerPrefs(raw)
		if !ok {
			t.Fatal("decode failed")
		}
		if gotPrefs != prefs || gotLyric != "translation" || gotSize != "large" || gotMenu != "hires,atmos-binaural,high" || gotVol != volume {
			t.Fatalf("roundtrip mismatch: prefs=%+v lyric=%q size=%q menu=%q vol=%v", gotPrefs, gotLyric, gotSize, gotMenu, gotVol)
		}
	}
	raw := encodeBrowserPlayerPrefs(prefs, "", "invalid-size", "", 1)
	_, _, gotSize, _, _, ok := decodeBrowserPlayerPrefs(raw)
	if !ok || gotSize != "" {
		t.Fatalf("expected invalid lyric size to normalize to standard, got %q (ok=%v)", gotSize, ok)
	}
}

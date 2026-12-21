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
		raw := encodeBrowserPlayerPrefs(prefs, "translation", "125", 900, "hires,atmos-binaural,high", volume)
		gotPrefs, gotLyric, gotSize, gotSubOff, gotMenu, gotVol, ok := decodeBrowserPlayerPrefs(raw)
		if !ok {
			t.Fatal("decode failed")
		}
		if gotPrefs != prefs || gotLyric != "translation" || gotSize != "125" || gotSubOff != 900 || gotMenu != "hires,atmos-binaural,high" || gotVol != volume {
			t.Fatalf("roundtrip mismatch: prefs=%+v lyric=%q size=%q subOff=%d menu=%q vol=%v", gotPrefs, gotLyric, gotSize, gotSubOff, gotMenu, gotVol)
		}
	}
	raw := encodeBrowserPlayerPrefs(prefs, "", "350", 99999, "", 1)
	_, _, gotSize, gotSubOff, _, _, ok := decodeBrowserPlayerPrefs(raw)
	if !ok || gotSize != "" || gotSubOff != 5000 {
		t.Fatalf("expected out-of-range lyric size & subtitle offset to normalize, got size=%q subOff=%d (ok=%v)", gotSize, gotSubOff, ok)
	}
}

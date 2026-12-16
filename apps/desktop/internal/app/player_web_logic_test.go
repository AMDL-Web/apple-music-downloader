package app

import (
	"encoding/json"
	"math"
	"net/http"
	"testing"

	"amdl/apps/desktop/internal/playeripc"
	"amdl/internal/client"
)

func TestSoundCheckLinearGain(t *testing.T) {
	t.Parallel()
	if got := soundCheckLinearGain(-6, 1.0, true, false); got != 1.0 {
		t.Fatalf("disabled soundcheck = %v, want 1", got)
	}
	if got := soundCheckLinearGain(-6, 1.0, false, true); got != 1.0 {
		t.Fatalf("missing loudness = %v, want 1", got)
	}
	got := soundCheckLinearGain(-6.0206, 0.95, true, true)
	if math.Abs(got-0.5) > 0.01 {
		t.Fatalf("-6 dB gain = %v, want ~0.5", got)
	}
	// Positive gain must be peak-limited so g*peak <= 0.99.
	limited := soundCheckLinearGain(12.0, 0.99, true, true)
	if math.Abs(limited-1.0) > 0.01 {
		t.Fatalf("peak limited gain = %v, want ~1.0", limited)
	}
}

func TestBrowserPlayerPrefsRoundTrip(t *testing.T) {
	t.Parallel()
	prefs := playeripc.AudioPreferences{
		SoundCheck:       false,
		ListeningHistory: true,
		Stream:           playeripc.Stream{Level: "lossless", Policy: "stable", Atmos: "headphones"},
		CrossfadeSeconds: 6,
		CacheMiB:         1024,
		DeviceID:         "sink-1",
	}
	raw := encodeBrowserPlayerPrefs(prefs, "translation", 0.42)
	gotPrefs, gotLyric, gotVol, ok := decodeBrowserPlayerPrefs(raw)
	if !ok {
		t.Fatal("decode failed")
	}
	if gotPrefs != prefs || gotLyric != "translation" || math.Abs(gotVol-0.42) > 1e-6 {
		t.Fatalf("roundtrip mismatch: prefs=%+v lyric=%q vol=%v", gotPrefs, gotLyric, gotVol)
	}
}

func TestWebPlayerFailureCategory(t *testing.T) {
	t.Parallel()
	details, _ := json.Marshal(map[string]string{"category": "quality"})
	if got := webPlayerFailureCategory(&client.APIError{Status: http.StatusNotAcceptable, Details: details}); got != "quality" {
		t.Fatalf("got %q, want quality", got)
	}
	if got := webPlayerFailureCategory(&client.APIError{Status: http.StatusForbidden}); got != "account" {
		t.Fatalf("got %q, want account", got)
	}
}

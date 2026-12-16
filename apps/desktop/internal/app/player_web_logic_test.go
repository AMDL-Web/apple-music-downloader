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

func TestBrowserSourcePreference(t *testing.T) {
	t.Parallel()
	prefs, _, _, ok := decodeBrowserPlayerPrefs(`{"volume":0.5}`)
	if !ok || !prefs.PreferRemoteSource {
		t.Fatal("missing source should default to online")
	}
	prefs.PreferRemoteSource = false
	got, _, _, ok := decodeBrowserPlayerPrefs(encodeBrowserPlayerPrefs(prefs, "", 0.5))
	if !ok || got.PreferRemoteSource {
		t.Fatal("explicit local preference lost on reload")
	}
}

func TestBrowserPlayerPrefsRoundTrip(t *testing.T) {
	t.Parallel()
	prefs := playeripc.AudioPreferences{
		SoundCheck:         false,
		ListeningHistory:   true,
		PreferRemoteSource: true,
		Stream:             playeripc.Stream{Level: "lossless", Policy: "stable", Atmos: "headphones"},
		CrossfadeSeconds:   6,
		CacheMiB:           1024,
		DeviceID:           "sink-1",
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

func TestFindSegmentForTime(t *testing.T) {
	t.Parallel()
	segs := []client.PlayerSegment{
		{DurationMS: 4000},
		{DurationMS: 4000},
		{DurationMS: 2500},
	}
	idx, skip := findSegmentForTime(segs, 0)
	if idx != 0 || skip != 0 {
		t.Fatalf("t=0 -> (%d, %v), want (0, 0)", idx, skip)
	}
	idx, skip = findSegmentForTime(segs, 5.25)
	if idx != 1 || math.Abs(skip-1.25) > 1e-6 {
		t.Fatalf("t=5.25 -> (%d, %v), want (1, 1.25)", idx, skip)
	}
	idx, skip = findSegmentForTime(segs, 99.0)
	if idx != 2 || skip != 0 {
		t.Fatalf("t=99 -> (%d, %v), want (2, 0)", idx, skip)
	}
	if got := segmentByteRangeHeader(100, 50); got != "bytes=100-149" {
		t.Fatalf("byte range header = %q, want bytes=100-149", got)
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

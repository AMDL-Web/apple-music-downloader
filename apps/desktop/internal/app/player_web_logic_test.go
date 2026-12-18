package app

import (
	"encoding/json"
	"math"
	"net/http"
	"testing"

	"amdl/apps/desktop/internal/playeripc"
	"amdl/internal/client"
)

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
	raw := encodeBrowserPlayerPrefs(prefs, "translation", "hires,atmos-binaural,high", 0.42)
	gotPrefs, gotLyric, gotMenu, gotVol, ok := decodeBrowserPlayerPrefs(raw)
	if !ok {
		t.Fatal("decode failed")
	}
	if gotPrefs != prefs || gotLyric != "translation" || gotMenu != "hires,atmos-binaural,high" || math.Abs(gotVol-0.42) > 1e-6 {
		t.Fatalf("roundtrip mismatch: prefs=%+v lyric=%q menu=%q vol=%v", gotPrefs, gotLyric, gotMenu, gotVol)
	}
}

func TestSegmentByteRangeHeader(t *testing.T) {
	t.Parallel()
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

func TestExactPlaybackPositionAndSeamlessReadyState(t *testing.T) {
	t.Parallel()
	// Live playing slot projects forward from AudioContext clock pair.
	got := exactPlaybackPosition(68.0, 68.12, 10.0, 10.045, true, true)
	if math.Abs(got-68.165) > 1e-6 {
		t.Fatalf("exactPlaybackPosition(playing) = %v, want 68.165", got)
	}
	// Paused slot does not advance with AudioContext time.
	if p := exactPlaybackPosition(68.12, 68.12, 10.0, 10.5, true, false); math.Abs(p-68.12) > 1e-6 {
		t.Fatalf("exactPlaybackPosition(paused) = %v, want 68.12", p)
	}

	// Still buffering before catching up to live position + headroom.
	if st := seamlessReadyState(68.0, 0.40, 68.20, 6.0, seamlessMinHeadroomSec, false); st != 0 {
		t.Fatalf("buffering state = %d, want 0", st)
	}
	// Caught up inside first segment with >= headroom.
	if st := seamlessReadyState(68.0, 0.60, 68.20, 6.0, seamlessMinHeadroomSec, false); st != 1 {
		t.Fatalf("ready state = %d, want 1", st)
	}
	// Slower CDN (1.2s elapsed) still catches up inside a 6s segment.
	if st := seamlessReadyState(68.0, 1.60, 69.20, 6.0, seamlessMinHeadroomSec, false); st != 1 {
		t.Fatalf("slow-CDN catch-up state = %d, want 1", st)
	}
	// UI-loop scheduling slack (e.g. 50ms later) still commits cleanly.
	if !canCommitSeamlessSwap(68.0, 0.50, 68.35, false) {
		t.Fatal("canCommitSeamlessSwap rejected valid 150ms headroom")
	}
	if canCommitSeamlessSwap(68.0, 0.50, 68.45, false) {
		t.Fatal("canCommitSeamlessSwap accepted insufficient 50ms headroom")
	}
	// Extreme stall where backpressure is full while live track ran past staged end.
	if st := seamlessReadyState(68.0, 5.8, 76.0, 6.0, seamlessMinHeadroomSec, false); st != -1 {
		t.Fatalf("stalled fallback state = %d, want -1", st)
	}
	// Near track end: EOS with remaining audio swaps cleanly; already past end falls back.
	if st := seamlessReadyState(212.0, 0.40, 212.20, 6.0, seamlessMinHeadroomSec, true); st != 1 {
		t.Fatalf("near-EOS ready state = %d, want 1", st)
	}
	if st := seamlessReadyState(212.0, 0.20, 212.25, 6.0, seamlessMinHeadroomSec, true); st != -1 {
		t.Fatalf("past-EOS state = %d, want -1", st)
	}
}

func TestAtmosQualitySlots(t *testing.T) {
	t.Parallel()
	if !isAtmosQualitySlot(playeripc.SlotAtmosBinaural) || !isAtmosQualitySlot(playeripc.SlotAtmosDownmix) || isAtmosQualitySlot(playeripc.SlotHiRes) {
		t.Fatal("isAtmosQualitySlot classified slots unexpectedly")
	}
}

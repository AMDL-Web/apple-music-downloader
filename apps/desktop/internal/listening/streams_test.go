//go:build !js

package listening

import (
	"testing"

	"amdl/apps/desktop/internal/playerstate"
)

func TestPlayableLocalCodecAcceptsDolbyAtmos(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]string{
		"ec3": "ec3", "EC-3": "ec3", "ac3": "ac3", "ac-3": "ac3", "alac": "alac", "flac": "flac",
	} {
		got, ok := playableLocalCodec(raw)
		if !ok || got != want {
			t.Fatalf("playableLocalCodec(%q) = (%q, %v), want (%q, true)", raw, got, ok, want)
		}
	}
	if _, ok := playableLocalCodec("xhe"); ok {
		t.Fatal("xhe should remain unsupported")
	}
	for raw, want := range map[string]string{
		"aac-binaural": playerstate.SlotAtmosBinaural,
		"he-binaural":  playerstate.SlotAtmosBinaural,
		"aac-downmix":  playerstate.SlotAtmosDownmix,
		"he-downmix":   playerstate.SlotAtmosDownmix,
		"he":           playerstate.SlotEfficient,
		"he-aac":       playerstate.SlotEfficient,
		"alac":         playerstate.SlotLocal,
	} {
		if got := localStreamQuality(raw); got != want {
			t.Fatalf("localStreamQuality(%q) = %q, want %q", raw, got, want)
		}
	}
}

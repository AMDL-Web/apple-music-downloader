package store

import (
	"encoding/json"
	"strings"
	"testing"

	"amdl/internal/domain"
)

func TestDescribeALACRepairedEmitsWarningWithTrackAndTimestamps(t *testing.T) {
	t.Parallel()
	payload, err := json.Marshal(map[string]any{
		"index":                    1,
		"sample_rate":              48000,
		"patched_packets":          3,
		"damaged_escape_frames":    3,
		"invisible_damaged_frames": 1,
		"frame_indices":            []int{1831, 1858, 1977},
		"samples_per_frame":        4096,
	})
	if err != nil {
		t.Fatal(err)
	}
	text, kind, ok := describe(&Job{}, domain.Event{
		ItemID:  "item-1",
		Type:    domain.EventALACRepaired,
		Phase:   "alac",
		Payload: payload,
	})
	if !ok {
		t.Fatal("describe(EventALACRepaired) returned ok=false")
	}
	if kind != ActivityWarn {
		t.Fatalf("activity kind = %v, want ActivityWarn", kind)
	}
	for _, want := range []string{"1", "3", "2:36.2", "2:38.5", "2:48.7"} {
		if !strings.Contains(text, want) {
			t.Errorf("activity text = %q, missing %q", text, want)
		}
	}

	// Patched-only / legacy payloads without damaged_escape_frames must not
	// report confirmed source sample loss.
	legacyPayload, err := json.Marshal(map[string]any{
		"index":           2,
		"patched_packets": 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	legacyText, legacyKind, legacyOK := describe(&Job{}, domain.Event{
		ItemID:  "item-2",
		Type:    domain.EventALACRepaired,
		Phase:   "alac",
		Payload: legacyPayload,
	})
	if !legacyOK || legacyKind != ActivityWarn {
		t.Fatalf("legacy describe = (%v, %v), want (true, ActivityWarn)", legacyOK, legacyKind)
	}
	if strings.Contains(legacyText, "not lossless") || strings.Contains(legacyText, "not bit-perfect") || strings.Contains(legacyText, "escape frame damaged") {
		t.Errorf("legacy activity text = %q, must not claim confirmed escape-frame sample loss", legacyText)
	}

	// Untouched mode (alac_escape_repair=none: patched_packets=0, concealed=false)
	// must not claim that END tags were patched or concealed.
	untouchedPayload, err := json.Marshal(map[string]any{
		"index":                 1,
		"sample_rate":           44100,
		"patched_packets":       0,
		"damaged_escape_frames": 4,
		"frame_indices":         []int{997, 1252, 1253, 1879},
		"samples_per_frame":     4096,
	})
	if err != nil {
		t.Fatal(err)
	}
	untouchedText, untouchedKind, untouchedOK := describe(&Job{}, domain.Event{
		ItemID:  "item-3",
		Type:    domain.EventALACRepaired,
		Phase:   "alac",
		Payload: untouchedPayload,
	})
	if !untouchedOK || untouchedKind != ActivityWarn {
		t.Fatalf("untouched describe = (%v, %v), want (true, ActivityWarn)", untouchedOK, untouchedKind)
	}
	for _, want := range []string{"4", "1:32.6", "kept untouched"} {
		if !strings.Contains(untouchedText, want) {
			t.Errorf("untouched activity text = %q, missing %q", untouchedText, want)
		}
	}
	if strings.Contains(untouchedText, "patched") || strings.Contains(untouchedText, "AR24") {
		t.Errorf("untouched activity text = %q, must not claim patching or concealment", untouchedText)
	}
}

func TestDescribeCodecFallbackDistinguishesDowngradeAndLateral(t *testing.T) {
	t.Parallel()
	downPayload, err := json.Marshal(map[string]any{
		"index":           1,
		"from_codec":      "alac",
		"to_codec":        "aac-lc",
		"requested_codec": "alac",
		"reason":          "no enhanced hls manifest",
		"is_downgrade":    true,
	})
	if err != nil {
		t.Fatal(err)
	}
	text, kind, ok := describe(&Job{}, domain.Event{
		ItemID:  "item-1",
		Type:    domain.EventCodecFallback,
		Phase:   "aac-lc",
		Payload: downPayload,
	})
	if !ok || kind != ActivityWarn {
		t.Fatalf("downgrade describe = (%v, %v), want (true, ActivityWarn)", ok, kind)
	}
	for _, want := range []string{"ALAC", "AAC-LC", "no enhanced hls manifest"} {
		if !strings.Contains(text, want) {
			t.Errorf("downgrade activity text = %q, missing %q", text, want)
		}
	}

	latPayload, err := json.Marshal(map[string]any{
		"index":           2,
		"from_codec":      "ec3",
		"to_codec":        "alac",
		"requested_codec": "ec3",
		"reason":          "codec ec3 not found in manifest",
		"is_downgrade":    false,
	})
	if err != nil {
		t.Fatal(err)
	}
	latText, latKind, latOK := describe(&Job{}, domain.Event{
		ItemID:  "item-2",
		Type:    domain.EventCodecFallback,
		Phase:   "alac",
		Payload: latPayload,
	})
	if !latOK || latKind != ActivityInfo {
		t.Fatalf("lateral fallback describe = (%v, %v), want (true, ActivityInfo)", latOK, latKind)
	}
	for _, want := range []string{"Atmos", "ALAC", "codec ec3 not found in manifest"} {
		if !strings.Contains(latText, want) {
			t.Errorf("lateral activity text = %q, missing %q", latText, want)
		}
	}
}

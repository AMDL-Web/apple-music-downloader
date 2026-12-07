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
}

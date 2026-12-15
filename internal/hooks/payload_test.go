package hooks

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"amdl/internal/domain"
)

// The hook payload carries the API's disjoint job counters and timing, so a
// script reads the same numbers as GET /downloads/{id}.
func TestJobPayloadCarriesTheAPICountersAndTiming(t *testing.T) {
	t.Parallel()
	started := time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC)
	finished := started.Add(90 * time.Second)
	raw, err := json.Marshal(jobPayload(domain.Job{
		ID: "job_1", Status: domain.JobFailed, TotalItems: 8,
		CompletedItems: 3, SkippedItems: 2, FailedItems: 1, CancelledItems: 2,
		StartedAt: &started, FinishedAt: &finished,
	}))
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]float64{"total_items": 8, "completed_items": 3, "skipped_items": 2, "failed_items": 1, "cancelled_items": 2}
	for key, value := range want {
		if got[key] != value {
			t.Errorf("%s = %v, want %v (payload %s)", key, got[key], value, raw)
		}
	}
	if _, ok := got["done_items"]; ok {
		t.Errorf("payload still carries done_items: %s", raw)
	}
	if got["started_at"] != "2026-10-28T12:00:00Z" || got["finished_at"] != "2026-10-28T12:01:30Z" {
		t.Errorf("timing = %v / %v, want RFC 3339 started_at and finished_at", got["started_at"], got["finished_at"])
	}
	if _, ok := got["error"]; ok {
		t.Errorf("empty error is present: %s", raw)
	}

	raw, err = json.Marshal(jobPayload(domain.Job{ID: "job_2", Status: domain.JobQueued}))
	if err != nil {
		t.Fatal(err)
	}
	got = nil
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"started_at", "finished_at"} {
		if _, ok := got[key]; ok {
			t.Errorf("queued job payload carries %s: %s", key, raw)
		}
	}
	if got["cancelled_items"] != float64(0) {
		t.Errorf("zero counter missing from %s; counters are always present", raw)
	}
}

func TestItemPayloadOutputPathIsAbsolute(t *testing.T) {
	t.Parallel()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	absolute := filepath.Join(t.TempDir(), "albums", "A", "01. Song.m4a")
	items := itemPayloads([]domain.JobItem{
		{ID: "relative", OutputPath: filepath.Join("data", "downloads", "albums", "A", "01. Song.m4a")},
		{ID: "absolute", OutputPath: absolute},
		{ID: "none"},
	})
	if want := filepath.Join(wd, "data", "downloads", "albums", "A", "01. Song.m4a"); items[0].OutputPath != want {
		t.Errorf("relative output path = %q, want %q", items[0].OutputPath, want)
	}
	if items[1].OutputPath != absolute {
		t.Errorf("absolute output path = %q, want it unchanged (%q)", items[1].OutputPath, absolute)
	}
	if items[2].OutputPath != "" {
		t.Errorf("missing output path = %q, want empty", items[2].OutputPath)
	}
}

func TestItemPayloadExposesALACDamageWhenPresent(t *testing.T) {
	t.Parallel()
	dmg := &domain.ALACDamage{
		PatchedPackets:         2,
		DamagedEscapeFrames:    2,
		InvisibleDamagedFrames: 1,
		FrameIndices:           []int{125, 659},
		DamagedFrames: []domain.ALACDamagedFrame{
			{Index: 125, Verdict: "noEnd"},
			{Index: 659, Verdict: "hidden"},
		},
		TotalFrames:     2108,
		EscapeFrames:    25,
		SamplesPerFrame: 4096,
		PackagedAt:      "2024-01-01T00:00:00Z",
		Packager:        "Apple Core Media 1.25",
	}
	items := itemPayloads([]domain.JobItem{
		{ID: "damaged", Status: domain.ItemCompleted, Codec: "alac", ALACDamage: dmg},
		{ID: "clean", Status: domain.ItemCompleted, Codec: "alac"},
	})
	// Mutating source must not affect cloned payload.
	dmg.FrameIndices[0] = 999
	dmg.DamagedFrames[0].Index = 999

	raw, err := json.Marshal(items)
	if err != nil {
		t.Fatal(err)
	}
	var got []map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if _, ok := got[1]["alac_damage"]; ok {
		t.Fatalf("clean item unexpectedly included alac_damage: %s", raw)
	}
	gotDmg, ok := got[0]["alac_damage"].(map[string]any)
	if !ok {
		t.Fatalf("damaged item missing alac_damage: %s", raw)
	}
	if gotDmg["damaged_escape_frames"] != float64(2) || gotDmg["invisible_damaged_frames"] != float64(1) ||
		gotDmg["total_frames"] != float64(2108) || gotDmg["escape_frames"] != float64(25) ||
		gotDmg["packaged_at"] != "2024-01-01T00:00:00Z" || gotDmg["packager"] != "Apple Core Media 1.25" {
		t.Fatalf("unexpected alac_damage JSON: %v", gotDmg)
	}
	if items[0].ALACDamage.FrameIndices[0] != 125 || items[0].ALACDamage.DamagedFrames[0].Index != 125 {
		t.Fatalf("ALACDamage aliased source slices: %+v", items[0].ALACDamage)
	}
}

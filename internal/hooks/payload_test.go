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
	items, dirs := itemPayloads([]domain.JobItem{
		{ID: "relative", Status: domain.ItemCompleted, OutputPath: filepath.Join("data", "downloads", "albums", "A", "01. Song.m4a")},
		{ID: "absolute", Status: domain.ItemCompleted, OutputPath: absolute},
		{ID: "skipped", Status: domain.ItemSkipped, OutputPath: filepath.Join(filepath.Dir(absolute), "skipped-dir", "02. Song.m4a")},
		{ID: "none", Status: domain.ItemCompleted},
	}, nil)
	if want := filepath.Join(wd, "data", "downloads", "albums", "A", "01. Song.m4a"); items[0].OutputPath != want {
		t.Errorf("relative output path = %q, want %q", items[0].OutputPath, want)
	}
	if items[1].OutputPath != absolute {
		t.Errorf("absolute output path = %q, want it unchanged (%q)", items[1].OutputPath, absolute)
	}
	if items[3].OutputPath != "" {
		t.Errorf("missing output path = %q, want empty", items[3].OutputPath)
	}
	wantDirs := []string{filepath.Dir(absolute), filepath.Join(wd, "data", "downloads", "albums", "A")}
	if wantDirs[0] > wantDirs[1] {
		wantDirs[0], wantDirs[1] = wantDirs[1], wantDirs[0]
	}
	if len(dirs) != 2 || dirs[0] != wantDirs[0] || dirs[1] != wantDirs[1] {
		t.Errorf("output dirs = %v, want %v (skipped item dir must be excluded)", dirs, wantDirs)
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
	items, _ := itemPayloads([]domain.JobItem{
		{ID: "damaged", Status: domain.ItemCompleted, Codec: "alac", ALACDamage: dmg},
		{ID: "clean", Status: domain.ItemCompleted, Codec: "alac"},
	}, nil)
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

func TestItemPayloadAuthoritativeMetadataAndEnv(t *testing.T) {
	t.Parallel()
	fb := &domain.CodecFallback{RequestedCodec: "alac", ActualCodec: "aac", Reason: "unavailable", IsDowngrade: true}
	items, dirs := itemPayloads([]domain.JobItem{
		{
			ID: "item_1", AdamID: "123456", DurationMS: 215000,
			Title: "Track 1", Artist: "Artist", Album: "Album",
			Status: domain.ItemCompleted, Codec: "aac",
			BitDepth: 16, SampleRate: 44100, Bitrate: 256000, FileSize: 7123456,
			LyricsStatus: domain.LyricsFetched, Slot: "main",
			OutputPath:    "/music/Artist/Album/01. Track 1.m4a",
			CodecFallback: fb,
		},
		{
			ID: "item_2", AdamID: "999999",
			Title: "Track 2", Status: domain.ItemCompleted, Codec: "alac",
			OutputPath: "/music/Artist/Album/02. Track 2.m4a",
		},
	}, map[string]TrackMeta{
		"123456": {ISRC: "USRC17607839", DiscNumber: 1, TrackNumber: 3},
	})
	fb.ActualCodec = "mutated"

	if items[0].AdamID != "123456" || items[0].ISRC != "USRC17607839" || items[0].DiscNumber != 1 || items[0].TrackNumber != 3 {
		t.Fatalf("unexpected authoritative track metadata: %+v", items[0])
	}
	if items[0].DurationMS != 215000 || items[0].BitDepth != 16 || items[0].SampleRate != 44100 || items[0].Bitrate != 256000 || items[0].FileSize != 7123456 {
		t.Fatalf("unexpected audio specs: %+v", items[0])
	}
	if items[0].LyricsStatus != "fetched" || items[0].Slot != "main" {
		t.Fatalf("unexpected lyrics/slot: %+v", items[0])
	}
	if items[0].CodecFallback == nil || items[0].CodecFallback.ActualCodec != "aac" || !items[0].CodecFallback.IsDowngrade {
		t.Fatalf("unexpected codec_fallback: %+v", items[0].CodecFallback)
	}
	if items[1].ISRC != "" || items[1].DiscNumber != 0 || items[1].TrackNumber != 0 {
		t.Fatalf("track without TrackMeta should omit ISRC/disc/track: %+v", items[1])
	}
	if len(dirs) != 1 || dirs[0] != "/music/Artist/Album" {
		t.Fatalf("output dirs = %v, want [/music/Artist/Album]", dirs)
	}

	env := buildEnv(Payload{
		Event:      "job_finished",
		Resource:   &ResourcePayload{Kind: "album", ID: "alb_1", UPC: "00602557000001"},
		OutputDirs: dirs,
		Items:      items,
	})
	envMap := map[string]string{}
	for _, kv := range env {
		if k, v, ok := splitEnv(kv); ok {
			envMap[k] = v
		}
	}
	if envMap["AMDL_OUTPUT_DIRS"] != "/music/Artist/Album" {
		t.Errorf("AMDL_OUTPUT_DIRS = %q, want /music/Artist/Album", envMap["AMDL_OUTPUT_DIRS"])
	}
	if envMap["AMDL_ALBUM_UPC"] != "00602557000001" {
		t.Errorf("AMDL_ALBUM_UPC = %q, want 00602557000001", envMap["AMDL_ALBUM_UPC"])
	}
}

func splitEnv(kv string) (string, string, bool) {
	for i := 0; i < len(kv); i++ {
		if kv[i] == '=' {
			return kv[:i], kv[i+1:], true
		}
	}
	return "", "", false
}

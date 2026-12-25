package domain

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"amdl/internal/config"
)

func TestJobItemMarshalsOutputPathOnlyWhenFinished(t *testing.T) {
	absPath := filepath.Join(t.TempDir(), "music", "A", "01.m4a")
	for _, tc := range []struct {
		status ItemStatus
		shown  bool
	}{
		{ItemCompleted, true}, {ItemSkipped, true},
		{ItemFailed, false}, {ItemCancelled, false}, {ItemDownloading, false}, {ItemQueued, false},
	} {
		raw, err := json.Marshal(JobItem{ID: "i", Status: tc.status, OutputPath: absPath})
		if err != nil {
			t.Fatal(err)
		}
		var obj map[string]any
		if err := json.Unmarshal(raw, &obj); err != nil {
			t.Fatal(err)
		}
		gotVal, has := obj["output_path"]
		if has != tc.shown || (tc.shown && gotVal != absPath) {
			t.Errorf("%s: output_path = (%v, %v), want (%q, %v) in %s", tc.status, gotVal, has, absPath, tc.shown, raw)
		}
	}
	relative, err := json.Marshal(JobItem{Status: ItemCompleted, OutputPath: "data/downloads/01.m4a"})
	if err != nil {
		t.Fatal(err)
	}
	var got JobItem
	if err := json.Unmarshal(relative, &got); err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(got.OutputPath) || !strings.HasSuffix(got.OutputPath, filepath.Join("data", "downloads", "01.m4a")) {
		t.Errorf("relative output path marshaled as %q, want its absolute form", got.OutputPath)
	}
}

func TestMarshalEventPayloadKeepsSnapshotFields(t *testing.T) {
	force := true
	payload := MarshalEventPayload(Job{
		ID: "job-1", Status: JobCompleted,
		Overrides: &config.DownloadOverrides{CodecAlternative: &force},
	}, map[string]any{"message": "completed", "attempts": 2})
	if len(payload) == 0 {
		t.Fatal("MarshalEventPayload returned an empty payload")
	}
	var got map[string]any
	if err := json.Unmarshal(payload, &got); err != nil {
		t.Fatal(err)
	}
	if got["id"] != "job-1" || got["status"] != string(JobCompleted) || got["message"] != "completed" || got["attempts"] != float64(2) {
		t.Fatalf("event payload = %#v, want snapshot plus event fields", got)
	}
	if _, ok := got["overrides"]; !ok {
		t.Fatalf("event payload lost the override: %#v", got)
	}
}

func TestSummarizeHooks(t *testing.T) {
	started := []Event{{ID: 1, Type: "hook_started", Phase: "notify"}}
	tests := []struct {
		name         string
		events       []Event
		stillRunning bool
		want         []HookState
	}{
		{name: "empty", events: nil, want: nil},
		{
			name: "latest state per hook",
			events: []Event{
				{ID: 1, Type: "hook_started", Phase: "emby-refresh"},
				{ID: 2, Type: "hook_started", Phase: "notify"},
				{ID: 3, Type: "job_finished"}, // non-hook events must be ignored
				{ID: 4, Type: "hook_succeeded", Phase: "emby-refresh"},
				{ID: 5, Type: "hook_failed", Phase: "notify", Message: "connect: refused"},
			},
			want: []HookState{
				{Name: "emby-refresh", Status: "succeeded"},
				{Name: "notify", Status: "failed", Error: "connect: refused"},
			},
		},
		{name: "started while the job runs", events: started, stillRunning: true, want: []HookState{{Name: "notify", Status: "running"}}},
		// Started but nothing in flight anymore (e.g. restart mid-hook): its
		// terminal event will never arrive, so it must not read as running forever.
		{name: "started, nothing in flight", events: started, want: []HookState{{Name: "notify", Status: "interrupted"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := SummarizeHooks(tt.events, tt.stillRunning); !slices.Equal(got, tt.want) {
				t.Fatalf("SummarizeHooks(stillRunning=%v) = %+v, want %+v", tt.stillRunning, got, tt.want)
			}
		})
	}
}

func TestIsOverviewMilestone(t *testing.T) {
	milestones := []EventType{
		"job_queued", "job_recovered", "job_retried", "job_started", "job_moved", "resolved_input", "motion_artwork_resolved",
		"item_completed", "item_skipped", "item_unavailable", "lyrics_refreshed", "item_failed",
		"job_finished", "job_failed", "job_cancelled", "job_deleted", "record_changed",
	}
	for _, ty := range milestones {
		if !IsOverviewMilestone(ty) {
			t.Errorf("IsOverviewMilestone(%q) = false, want true", ty)
		}
	}
	if len(OverviewMilestones) != len(milestones) {
		t.Errorf("OverviewMilestones has %d types, want exactly the %d list-level ones", len(OverviewMilestones), len(milestones))
	}
	// Per-item detail and hook events must not wake the overview feed, or it
	// degenerates into the per-item stream it exists to filter.
	for _, ty := range []EventType{"item_progress", "codec_selected", "codec_fallback", "codec_failed", "item_overwrite", "operation_retry", "hook_started", ""} {
		if IsOverviewMilestone(ty) {
			t.Errorf("IsOverviewMilestone(%q) = true, want false", ty)
		}
	}
}

func TestEventTypesAreUnique(t *testing.T) {
	seen := map[EventType]bool{}
	for _, ty := range EventTypes {
		if seen[ty] {
			t.Fatalf("EventTypes lists %q twice", ty)
		}
		seen[ty] = true
	}
	for _, ty := range append(append([]EventType{}, OverviewMilestones...), HookEventTypes...) {
		if !seen[ty] {
			t.Fatalf("%q is used by a filter list but missing from EventTypes", ty)
		}
	}
}

func TestJobJSONCarriesQueueOrderOnlyWhileQueued(t *testing.T) {
	order := int64(3 << 20)
	for status, want := range map[JobStatus]bool{JobQueued: true, JobRunning: false, JobCompleted: false, JobFailed: false, JobCancelled: false} {
		raw, err := json.Marshal(Job{ID: "job_1", Status: status, QueueOrder: &order})
		if err != nil {
			t.Fatal(err)
		}
		var got map[string]any
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		if _, has := got["queue_order"]; has != want {
			t.Errorf("%s job JSON %s: queue_order present = %v, want %v", status, raw, has, want)
		}
		var back Job
		if err := json.Unmarshal(raw, &back); err != nil {
			t.Fatal(err)
		}
		if want && (back.QueueOrder == nil || *back.QueueOrder != order) {
			t.Errorf("decoded %s job queue_order = %v, want %d", status, back.QueueOrder, order)
		}
	}
	// A pointer marshals through the same method.
	raw, err := json.Marshal(&Job{ID: "job_2", Status: JobRunning, QueueOrder: &order})
	if err != nil || strings.Contains(string(raw), "queue_order") {
		t.Fatalf("*Job JSON = %s (%v), want no queue_order for a running job", raw, err)
	}
}

package jobview

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"amdl/internal/client"
	"amdl/internal/domain"
)

func TestSummaryShowsRunningHooksAndOnlySavedQualities(t *testing.T) {
	t.Parallel()
	d := client.DownloadDetail{
		Job: domain.Job{ID: "job_1", Status: domain.JobFailed},
		Items: []domain.JobItem{
			{Index: 1, Status: domain.ItemCompleted, Codec: "alac", BitDepth: 24, SampleRate: 48000},
			{Index: 2, Status: domain.ItemFailed, Codec: "ec3", Error: "codec ec3 not found in manifest"},
		},
		Hooks: []domain.HookState{{Name: "slow-exec", Status: "running"}},
	}
	s := Summary(d)
	if s["hooks_running"] != true {
		t.Errorf("hooks_running = %v, want true for a finished job whose hook still runs", s["hooks_running"])
	}
	tracks := s["tracks"].([]Track)
	if tracks[0].Quality == "" || tracks[1].Quality != "" {
		t.Errorf("qualities = %q, %q; want the saved track's only", tracks[0].Quality, tracks[1].Quality)
	}
	d.Job.Status = domain.JobRunning
	if _, ok := Summary(d)["hooks_running"]; ok {
		t.Error("a running job's summary carries hooks_running")
	}
}

func TestSummaryAlbumProgressSeparatesEndedFromDone(t *testing.T) {
	t.Parallel()
	d := client.DownloadDetail{
		Job: domain.Job{ID: "job_1", Status: domain.JobCancelled},
		Items: []domain.JobItem{
			{Index: 1, Status: domain.ItemCancelled},
			{Index: 2, Status: domain.ItemCancelled},
			{Index: 3, Status: domain.ItemFailed},
			{Index: 4, Status: domain.ItemCompleted},
		},
	}
	a := Summary(d)["album_progress"].(AlbumProgress)
	if a.Total != 4 || a.Finished != 4 || a.Done != 1 || a.Failed != 1 {
		t.Errorf("album_progress = %+v, want total 4, finished 4, done 1, failed 1", a)
	}
}

func TestRowMatchesJobJSONProjection(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)
	prog := 0.75
	j := domain.Job{
		ID:             "job_42",
		Type:           "album",
		Status:         domain.JobCompleted,
		Title:          "Test Album",
		ArtistName:     "Artist",
		Input:          "https://music.apple.com/us/album/x/1",
		ResourceKind:   domain.ResourceAlbum,
		ResourceID:     "1",
		TotalItems:     10,
		CompletedItems: 9,
		SkippedItems:   1,
		Progress:       &prog,
		CreatedAt:      now,
		FinishedAt:     &now,
		ArtworkBgColor: "112233",
	}
	got, err := json.Marshal(Row(j))
	if err != nil {
		t.Fatal(err)
	}
	full := jobMap(j)
	wantMap := map[string]any{}
	for _, k := range []string{"id", "type", "status", "title", "artist_name", "curator_name", "input", "resource",
		"total_items", "completed_items", "skipped_items", "failed_items", "cancelled_items",
		"progress", "error", "created_at", "finished_at"} {
		if v, ok := full[k]; ok {
			wantMap[k] = v
		}
	}
	want, err := json.Marshal(wantMap)
	if err != nil {
		t.Fatal(err)
	}
	var gotDecoded, wantDecoded map[string]any
	if err := json.Unmarshal(got, &gotDecoded); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(want, &wantDecoded); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(gotDecoded, wantDecoded) {
		t.Fatalf("Row JSON mismatch:\n got: %s\nwant: %s", got, want)
	}
}

func TestSummarySurfacesCodecFallbackCountsAndWarnings(t *testing.T) {
	t.Parallel()
	d := client.DownloadDetail{
		Job: domain.Job{ID: "job_fb", Status: domain.JobCompleted, TotalItems: 3, CompletedItems: 3},
		Items: []domain.JobItem{
			{Index: 1, Title: "One", Status: domain.ItemCompleted, Codec: "alac", BitDepth: 24, SampleRate: 48000},
			{Index: 2, Title: "Two", Status: domain.ItemCompleted, Codec: "aac-lc", CodecFallback: domain.NewCodecFallback("alac", "aac-lc", "no enhanced hls manifest")},
			{Index: 3, Title: "Three", Status: domain.ItemCompleted, Codec: "alac", BitDepth: 24, SampleRate: 48000, CodecFallback: domain.NewCodecFallback("ec3", "alac", "codec ec3 not found")},
		},
	}
	s := Summary(d)
	if s["downgraded_tracks"] != 1 || s["fallback_tracks"] != 2 {
		t.Fatalf("counts = downgraded:%v fallback:%v, want 1 and 2", s["downgraded_tracks"], s["fallback_tracks"])
	}
	tracks := s["tracks"].([]Track)
	if tracks[0].CodecFallback != nil || tracks[0].CodecFallbackWarning != "" {
		t.Errorf("clean track[0] unexpectedly has fallback: %+v", tracks[0])
	}
	if tracks[1].CodecFallback == nil || !tracks[1].CodecFallback.IsLossyDowngrade() || tracks[1].CodecFallbackWarning == "" {
		t.Errorf("downgraded track[1] missing fallback metadata/warning: %+v", tracks[1])
	}
	if tracks[2].CodecFallback == nil || tracks[2].CodecFallback.IsLossyDowngrade() || tracks[2].CodecFallbackWarning == "" {
		t.Errorf("lateral track[2] missing non-downgrade fallback metadata: %+v", tracks[2])
	}
}

func TestApplyClearsWaitNoticeWhenOmittedFromItemProgress(t *testing.T) {
	t.Parallel()
	d := client.DownloadDetail{
		Job:   domain.Job{ID: "job_1", Status: domain.JobRunning},
		Items: []domain.JobItem{{ID: "item_1", Title: "One", Status: domain.ItemDownloading}},
	}
	idx := Index(d)

	stalled := domain.JobItem{
		ID:     "item_1",
		Title:  "One",
		Status: domain.ItemDownloading,
		WaitNotice: &domain.WaitNotice{
			Code:   domain.WaitCDNStalled,
			Stage:  "download",
			Detail: "CDN transfer stalled",
		},
	}
	Apply(&d, idx, domain.Event{
		ID:      1,
		JobID:   "job_1",
		ItemID:  "item_1",
		Type:    domain.EventItemProgress,
		Payload: domain.MarshalEventPayload(stalled, nil),
	})
	if d.Items[0].WaitNotice == nil || d.Items[0].WaitNotice.Code != domain.WaitCDNStalled {
		t.Fatalf("after stalled event WaitNotice = %+v, want cdn_stalled", d.Items[0].WaitNotice)
	}

	resumed := domain.JobItem{
		ID:     "item_1",
		Title:  "One",
		Status: domain.ItemDownloading,
	}
	Apply(&d, idx, domain.Event{
		ID:      2,
		JobID:   "job_1",
		ItemID:  "item_1",
		Type:    domain.EventItemProgress,
		Payload: domain.MarshalEventPayload(resumed, nil),
	})
	if d.Items[0].WaitNotice != nil {
		t.Fatalf("after resumed event WaitNotice = %+v, want nil", d.Items[0].WaitNotice)
	}
}

func TestCompactJobKeepsRunAndAlbumScopes(t *testing.T) {
	t.Parallel()
	d := client.DownloadDetail{Job: domain.Job{Type: "album", Status: domain.JobCompleted, TotalItems: 1, AlbumProgress: &domain.AlbumProgress{TracksDone: 1, TracksWanted: 1, ReleaseTrackCount: 12}}, Items: []domain.JobItem{{Status: domain.ItemCompleted}}}
	for _, v := range []map[string]any{Row(d.Job), Summary(d)} {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		var j domain.Job
		if err := json.Unmarshal(raw, &j); err != nil || j.TotalItems != 1 || j.AlbumProgress == nil || j.AlbumProgress.Total() != 12 {
			t.Fatalf("compact job lost album coverage: %s, %v", raw, err)
		}
	}
}

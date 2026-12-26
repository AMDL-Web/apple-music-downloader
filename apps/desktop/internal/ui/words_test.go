package ui

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/internal/domain"
)

func TestJobAlbumHandlesPartialItemsAndOutcomeCounters(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())

	// Partial track list: 1 completed item out of 11 total must not jump to 100%.
	partial := &store.Job{
		Job:   domain.Job{Status: domain.JobRunning, TotalItems: 11, CompletedItems: 1},
		Items: []domain.JobItem{{Index: 1, Status: domain.ItemCompleted}},
	}
	al, resolving := a.jobAlbum(partial)
	if resolving || al.Total != 11 || al.Ticks != 11 || al.Done >= 0.2 {
		t.Fatalf("partial items: album=%+v resolving=%v, want 11-track counter bar", al, resolving)
	}

	// Counter-only list job preserves completed, skipped, failed, and cancelled runs.
	mixed := &store.Job{
		Job: domain.Job{Status: domain.JobCancelled, TotalItems: 5, CompletedItems: 1, SkippedItems: 1, FailedItems: 1, CancelledItems: 1},
	}
	al, resolving = a.jobAlbum(mixed)
	if resolving || len(al.Runs) != 4 {
		t.Fatalf("mixed counters: runs=%+v resolving=%v, want 4 outcome runs", al.Runs, resolving)
	}
	wantStatuses := []domain.ItemStatus{domain.ItemCompleted, domain.ItemSkipped, domain.ItemFailed, domain.ItemCancelled}
	for i, want := range wantStatuses {
		if al.Runs[i].Status != want {
			t.Errorf("run %d status = %v, want %v", i, al.Runs[i].Status, want)
		}
	}

	// Failed job before tracks resolve must not paint a misleading 100% full
	// red progress bar (w07-desk-queue-scale-14).
	failedEarly := &store.Job{Job: domain.Job{Status: domain.JobFailed}}
	al, resolving = a.jobAlbum(failedEarly)
	if resolving || len(al.Runs) != 0 || al.Done != 0 || al.Failed != 1 {
		t.Fatalf("failed before resolve: album=%+v resolving=%v, want empty 0-progress failed state", al, resolving)
	}

	// Regression: partial lookahead items (e.g. 12 of 96 tracks) must keep
	// jobAlbum, j.Percent(), computeAlbumProgress, and jobTracks aligned on
	// TotalItems (96), never dividing by len(Items) or pairing an empty bar
	// with a non-zero percentage.
	partialLarge := &store.Job{
		Job: domain.Job{Status: domain.JobRunning, TotalItems: 96, CompletedItems: 0},
		Items: []domain.JobItem{
			{ID: "t1", Index: 1, Status: domain.ItemDownloading, Progress: domain.ItemProgress{Resolved: true, Download: 1}},
			{ID: "t2", Index: 2, Status: domain.ItemDownloading, Progress: domain.ItemProgress{Resolved: true, Download: 1}},
			{ID: "t3", Index: 3, Status: domain.ItemDownloading, Progress: domain.ItemProgress{Resolved: true, Download: 1}},
			{ID: "t4", Index: 4, Status: domain.ItemDownloading, Progress: domain.ItemProgress{Resolved: true, Download: 1}},
			{ID: "t5", Index: 5, Status: domain.ItemWaitingDownload, Progress: domain.ItemProgress{Resolved: true}},
			{ID: "t6", Index: 6, Status: domain.ItemWaitingDownload, Progress: domain.ItemProgress{Resolved: true}},
		},
	}
	al, resolving = a.jobAlbum(partialLarge)
	pct := partialLarge.Percent()
	// 4 tracks * 0.90 / 96 = 0.0375 -> 4% (NOT 4 * 0.90 / 6 = 60%!).
	if resolving || al.Total != 96 || pct != 4 || al.Percent != pct || al.Live <= 0 || al.Live > 0.05 {
		t.Fatalf("partial 96-track job: album=%+v pct=%d, want total=96 pct=4 live≈0.0375", al, pct)
	}
	snap := computeAlbumProgress(partialLarge, false)
	if snap.total != 96 || snap.album.Percent != pct || snap.album.Live != al.Live {
		t.Fatalf("detail snap for partial 96-track job = %+v, want total=96 pct=%d live=%v", snap, pct, al.Live)
	}
	if d, tot := jobTracks(partialLarge); d != 0 || tot != 96 {
		t.Fatalf("jobTracks(partial 96-track) = (%d, %d), want (0, 96)", d, tot)
	}

	// Regression: unavailable tracks must not inflate j.Done() past Album().OnDisk
	// once the full track list is loaded.
	withUnavail := &store.Job{
		Job: domain.Job{Status: domain.JobCompleted, TotalItems: 2, CompletedItems: 1, SkippedItems: 1},
		Items: []domain.JobItem{
			{ID: "u1", Index: 1, Status: domain.ItemCompleted},
			{ID: "u2", Index: 2, Status: domain.ItemUnavailable},
		},
	}
	if withUnavail.Done() != 1 || withUnavail.Album().OnDisk != 1 {
		t.Fatalf("unavailable track count: Done=%d OnDisk=%d, want both 1", withUnavail.Done(), withUnavail.Album().OnDisk)
	}
}

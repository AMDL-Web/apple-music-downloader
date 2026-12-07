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

	// Failed job before tracks resolve renders a full failed bar.
	failedEarly := &store.Job{Job: domain.Job{Status: domain.JobFailed}}
	al, resolving = a.jobAlbum(failedEarly)
	if resolving || len(al.Runs) != 1 || al.Runs[0].Status != domain.ItemFailed || al.Done != 1 {
		t.Fatalf("failed before resolve: album=%+v resolving=%v, want full failed bar", al, resolving)
	}
}

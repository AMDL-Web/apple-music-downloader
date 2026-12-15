package store

import (
	"testing"
	"time"

	"amdl/internal/client"
	"amdl/internal/domain"
)

func TestBatchNotifyWaitsUntilWholeQueueCompletes(t *testing.T) {
	t.Parallel()
	s, rec := newTestStore(t)

	// Queue 5 songs at once; individual completions must not fire notifications
	// until the last song finishes.
	s.ApplySnapshot(client.DownloadList{
		Downloads: []domain.Job{
			{ID: "s1", Type: "song", Status: domain.JobRunning, TotalItems: 1},
			{ID: "s2", Type: "song", Status: domain.JobQueued, TotalItems: 1},
			{ID: "s3", Type: "song", Status: domain.JobQueued, TotalItems: 1},
			{ID: "s4", Type: "song", Status: domain.JobQueued, TotalItems: 1},
			{ID: "s5", Type: "song", Status: domain.JobQueued, TotalItems: 1},
		},
		StatusCounts: domain.JobStatusCounts{Running: 1, Queued: 4, Total: 5},
	})

	finish := func(id string, running, queued, completed int) {
		s.ApplyMessage(domain.DownloadFeedMessage{
			Type: "download_upserted",
			Job: &domain.Job{
				ID: id, Type: "song", Status: domain.JobCompleted,
				TotalItems: 1, CompletedItems: 1,
			},
			StatusCounts: domain.JobStatusCounts{
				Running: running, Queued: queued, Completed: completed, Total: 5,
			},
		})
	}

	finish("s1", 1, 3, 1)
	finish("s2", 1, 2, 2)
	finish("s3", 1, 1, 3)
	finish("s4", 1, 0, 4)
	if len(rec.batches) != 0 {
		t.Fatalf("notified before queue drained: %+v", rec.batches)
	}

	finish("s5", 0, 0, 5)
	if len(rec.batches) != 1 {
		t.Fatalf("got %d batch notifications, want 1: %+v", len(rec.batches), rec.batches)
	}
	got := rec.batches[0]
	if got.CompletedJobs != 5 || got.FailedJobs != 0 || got.TracksDownloaded != 5 || got.SingleJob != nil {
		t.Fatalf("summary = %+v, want 5 completed / 5 tracks / multi-job", got)
	}
}

func TestBatchNotifyMidBatchAdditionsMergeIntoSameBatch(t *testing.T) {
	t.Parallel()
	s, rec := newTestStore(t)

	s.ApplySnapshot(client.DownloadList{
		Downloads: []domain.Job{
			{ID: "a1", Type: "album", Status: domain.JobRunning, TotalItems: 10},
			{ID: "a2", Type: "album", Status: domain.JobQueued, TotalItems: 8},
		},
		StatusCounts: domain.JobStatusCounts{Running: 1, Queued: 1, Total: 2},
	})

	// First album completes while second is still active.
	s.ApplyMessage(domain.DownloadFeedMessage{
		Type: "download_upserted",
		Job: &domain.Job{
			ID: "a1", Type: "album", Status: domain.JobCompleted,
			TotalItems: 10, CompletedItems: 10,
		},
		StatusCounts: domain.JobStatusCounts{Running: 1, Completed: 1, Total: 2},
	})
	// User adds a 3rd album mid-batch.
	s.ApplyMessage(domain.DownloadFeedMessage{
		Type: "download_upserted",
		Job:  &domain.Job{ID: "a3", Type: "album", Status: domain.JobQueued, TotalItems: 6},
		StatusCounts: domain.JobStatusCounts{
			Running: 1, Queued: 1, Completed: 1, Total: 3,
		},
	})
	// Second album finishes; a3 still queued.
	s.ApplyMessage(domain.DownloadFeedMessage{
		Type: "download_upserted",
		Job: &domain.Job{
			ID: "a2", Type: "album", Status: domain.JobCompleted,
			TotalItems: 8, CompletedItems: 7, SkippedItems: 1,
		},
		StatusCounts: domain.JobStatusCounts{Running: 1, Completed: 2, Total: 3},
	})
	if len(rec.batches) != 0 {
		t.Fatalf("notified while mid-batch addition still active: %+v", rec.batches)
	}
	// Third album completes with detailed track bytes.
	s.applyDetail("a3", client.DownloadDetail{
		Job: domain.Job{
			ID: "a3", Type: "album", Status: domain.JobCompleted,
			TotalItems: 6, CompletedItems: 6,
		},
		Items: []domain.JobItem{
			{ID: "t1", Index: 1, Status: domain.ItemCompleted, FileSize: 10 << 20},
			{ID: "t2", Index: 2, Status: domain.ItemCompleted, FileSize: 12 << 20},
			{ID: "t3", Index: 3, Status: domain.ItemCompleted, FileSize: 8 << 20},
			{ID: "t4", Index: 4, Status: domain.ItemCompleted, FileSize: 9 << 20},
			{ID: "t5", Index: 5, Status: domain.ItemCompleted, FileSize: 11 << 20},
			{ID: "t6", Index: 6, Status: domain.ItemCompleted, FileSize: 10 << 20},
		},
	})

	if len(rec.batches) != 1 {
		t.Fatalf("got %d notifications, want 1", len(rec.batches))
	}
	got := rec.batches[0]
	if got.CompletedJobs != 3 || got.TracksDownloaded != 24 || got.Bytes != 60<<20 {
		t.Fatalf("summary = %+v, want 3 jobs / 24 tracks / 60 MiB", got)
	}
}

func TestBatchNotifyHandlesMixedFailuresCancelsAndRetries(t *testing.T) {
	t.Parallel()
	s, rec := newTestStore(t)

	// 1. Mixed completed + failed + cancelled in one batch.
	s.ApplySnapshot(client.DownloadList{
		Downloads: []domain.Job{
			{ID: "j1", Type: "song", Status: domain.JobRunning, TotalItems: 1},
			{ID: "j2", Type: "song", Status: domain.JobQueued, TotalItems: 1},
			{ID: "j3", Type: "song", Status: domain.JobQueued, TotalItems: 1},
			{ID: "j4", Type: "song", Status: domain.JobQueued, TotalItems: 1},
		},
		StatusCounts: domain.JobStatusCounts{Running: 1, Queued: 3, Total: 4},
	})
	s.ApplyMessage(domain.DownloadFeedMessage{
		Type:         "download_upserted",
		Job:          &domain.Job{ID: "j1", Type: "song", Status: domain.JobCompleted, TotalItems: 1, CompletedItems: 1},
		StatusCounts: domain.JobStatusCounts{Running: 1, Queued: 2, Completed: 1, Total: 4},
	})
	s.ApplyMessage(domain.DownloadFeedMessage{
		Type:         "download_upserted",
		Job:          &domain.Job{ID: "j2", Type: "song", Status: domain.JobFailed, TotalItems: 1, FailedItems: 1},
		StatusCounts: domain.JobStatusCounts{Running: 1, Queued: 1, Completed: 1, Failed: 1, Total: 4},
	})
	// Retry j2 before batch finishes -> j2's earlier failure is cleared.
	s.ApplyMessage(domain.DownloadFeedMessage{
		Type:         "download_upserted",
		Job:          &domain.Job{ID: "j2", Type: "song", Status: domain.JobQueued, TotalItems: 1},
		StatusCounts: domain.JobStatusCounts{Running: 1, Queued: 2, Completed: 1, Total: 4},
	})
	s.ApplyMessage(domain.DownloadFeedMessage{
		Type:         "download_upserted",
		Job:          &domain.Job{ID: "j3", Type: "song", Status: domain.JobFailed, TotalItems: 1, FailedItems: 1},
		StatusCounts: domain.JobStatusCounts{Running: 1, Queued: 1, Completed: 1, Failed: 1, Total: 4},
	})
	s.ApplyMessage(domain.DownloadFeedMessage{
		Type:         "download_upserted",
		Job:          &domain.Job{ID: "j2", Type: "song", Status: domain.JobCompleted, TotalItems: 1, CompletedItems: 1},
		StatusCounts: domain.JobStatusCounts{Running: 1, Completed: 2, Failed: 1, Total: 4},
	})
	// Last active job j4 is cancelled -> batch drains with 2 completed + 1 failed.
	s.ApplyMessage(domain.DownloadFeedMessage{
		Type:         "download_upserted",
		Job:          &domain.Job{ID: "j4", Type: "song", Status: domain.JobCancelled, TotalItems: 1, CancelledItems: 1},
		StatusCounts: domain.JobStatusCounts{Completed: 2, Failed: 1, Cancelled: 1, Total: 4},
	})

	if len(rec.batches) != 1 {
		t.Fatalf("got %d notifications, want 1", len(rec.batches))
	}
	got := rec.batches[0]
	if got.CompletedJobs != 2 || got.FailedJobs != 1 || got.TracksDownloaded != 2 || got.SingleJob != nil {
		t.Fatalf("summary = %+v, want 2 completed / 1 failed / 2 tracks", got)
	}

	// 2. All-cancelled batch emits no notification.
	s.ApplyMessage(domain.DownloadFeedMessage{
		Type:         "download_upserted",
		Job:          &domain.Job{ID: "c1", Type: "song", Status: domain.JobRunning, TotalItems: 1},
		StatusCounts: domain.JobStatusCounts{Running: 1, Completed: 2, Failed: 1, Cancelled: 1, Total: 5},
	})
	s.ApplyMessage(domain.DownloadFeedMessage{
		Type:         "download_upserted",
		Job:          &domain.Job{ID: "c1", Type: "song", Status: domain.JobCancelled, TotalItems: 1, CancelledItems: 1},
		StatusCounts: domain.JobStatusCounts{Completed: 2, Failed: 1, Cancelled: 2, Total: 5},
	})
	if len(rec.batches) != 1 {
		t.Fatalf("cancelled-only batch emitted notification: %+v", rec.batches)
	}
}

func TestBatchNotifyPartialPaginatedQueueWaitsForUnseenTail(t *testing.T) {
	t.Parallel()
	s, rec := newTestStore(t)

	// Paginated snapshot: 1 visible running job + 2 unseen queued jobs.
	s.ApplySnapshot(client.DownloadList{
		Downloads: []domain.Job{
			{ID: "a", Type: "song", Status: domain.JobRunning, TotalItems: 1},
		},
		StatusCounts: domain.JobStatusCounts{Running: 1, Queued: 2, Total: 3},
	})

	// Visible job completes while 2 unseen queued jobs remain -> must NOT notify.
	s.ApplyMessage(domain.DownloadFeedMessage{
		Type:         "download_upserted",
		Job:          &domain.Job{ID: "a", Type: "song", Status: domain.JobCompleted, TotalItems: 1, CompletedItems: 1},
		StatusCounts: domain.JobStatusCounts{Queued: 2, Completed: 1, Total: 3},
	})
	if len(rec.batches) != 0 {
		t.Fatalf("notified while unseen queued tail remained: %+v", rec.batches)
	}

	// Second job arrives directly as completed (fast completion) while 1 remains.
	s.ApplyMessage(domain.DownloadFeedMessage{
		Type:         "download_upserted",
		Job:          &domain.Job{ID: "b", Type: "song", Status: domain.JobCompleted, TotalItems: 2, CompletedItems: 2},
		StatusCounts: domain.JobStatusCounts{Running: 1, Completed: 2, Total: 3},
	})
	if len(rec.batches) != 0 {
		t.Fatalf("notified while 1 unseen job still running: %+v", rec.batches)
	}

	// Final unseen job completes and StatusCounts drains to 0 active.
	s.ApplyMessage(domain.DownloadFeedMessage{
		Type:         "download_upserted",
		Job:          &domain.Job{ID: "c", Type: "song", Status: domain.JobCompleted, TotalItems: 3, CompletedItems: 3},
		StatusCounts: domain.JobStatusCounts{Completed: 3, Total: 3},
	})
	if len(rec.batches) != 1 {
		t.Fatalf("got %d notifications, want 1", len(rec.batches))
	}
	got := rec.batches[0]
	if got.CompletedJobs != 3 || got.TracksDownloaded != 6 {
		t.Fatalf("summary = %+v, want 3 jobs / 6 tracks", got)
	}
}

func TestBatchNotifyReconnectSnapshotCapturesCompletedActiveJobs(t *testing.T) {
	t.Parallel()
	s, rec := newTestStore(t)

	s.ApplySnapshot(client.DownloadList{
		Downloads: []domain.Job{
			{ID: "old", Type: "album", Status: domain.JobCompleted, TotalItems: 10, CompletedItems: 10},
			{ID: "r1", Type: "song", Status: domain.JobRunning, TotalItems: 1},
			{ID: "r2", Type: "song", Status: domain.JobQueued, TotalItems: 1},
		},
		StatusCounts: domain.JobStatusCounts{Completed: 1, Running: 1, Queued: 1, Total: 3},
	})
	if len(rec.batches) != 0 {
		t.Fatalf("initial snapshot notified: %+v", rec.batches)
	}

	// Reconnect snapshot: both active jobs finished while disconnected; old stays ignored.
	s.ApplySnapshot(client.DownloadList{
		Downloads: []domain.Job{
			{ID: "old", Type: "album", Status: domain.JobCompleted, TotalItems: 10, CompletedItems: 10},
			{ID: "r1", Type: "song", Status: domain.JobCompleted, TotalItems: 1, CompletedItems: 1},
			{ID: "r2", Type: "song", Status: domain.JobCompleted, TotalItems: 1, CompletedItems: 1},
		},
		StatusCounts: domain.JobStatusCounts{Completed: 3, Total: 3},
	})
	if len(rec.batches) != 1 {
		t.Fatalf("got %d notifications after reconnect, want 1", len(rec.batches))
	}
	got := rec.batches[0]
	if got.CompletedJobs != 2 || got.TracksDownloaded != 2 {
		t.Fatalf("summary = %+v, want 2 jobs / 2 tracks (excluding historical old)", got)
	}
}

func TestBatchNotifyDeleteLastActiveFlushesEarlierCompletions(t *testing.T) {
	t.Parallel()
	s, rec := newTestStore(t)

	s.ApplySnapshot(client.DownloadList{
		Downloads: []domain.Job{
			{ID: "j1", Type: "song", Status: domain.JobRunning, TotalItems: 1},
			{ID: "j2", Type: "song", Status: domain.JobQueued, TotalItems: 1},
		},
		StatusCounts: domain.JobStatusCounts{Running: 1, Queued: 1, Total: 2},
	})
	s.ApplyMessage(domain.DownloadFeedMessage{
		Type:         "download_upserted",
		Job:          &domain.Job{ID: "j1", Type: "song", Status: domain.JobCompleted, TotalItems: 1, CompletedItems: 1},
		StatusCounts: domain.JobStatusCounts{Queued: 1, Completed: 1, Total: 2},
	})
	if len(rec.batches) != 0 {
		t.Fatalf("notified before queued job deleted: %+v", rec.batches)
	}
	s.ApplyMessage(domain.DownloadFeedMessage{
		Type:         "download_deleted",
		JobID:        "j2",
		StatusCounts: domain.JobStatusCounts{Completed: 1, Total: 1},
	})
	if len(rec.batches) != 1 {
		t.Fatalf("got %d notifications after queue drained via delete, want 1", len(rec.batches))
	}
	got := rec.batches[0]
	if got.CompletedJobs != 1 || got.TracksDownloaded != 1 || got.SingleJob == nil || got.SingleJob.ID != "j1" {
		t.Fatalf("summary = %+v, want single job j1", got)
	}
}

func TestBatchNotifyOpeningHistoricalDetailDoesNotNotify(t *testing.T) {
	t.Parallel()
	s, rec := newTestStore(t)

	s.ApplySnapshot(client.DownloadList{
		Downloads:    nil,
		StatusCounts: domain.JobStatusCounts{Completed: 1, Total: 1},
	})
	// Opening a historical completed job from outside the initial snapshot page.
	s.applyDetail("hist-1", client.DownloadDetail{
		Job: domain.Job{ID: "hist-1", Type: "album", Status: domain.JobCompleted, TotalItems: 10, CompletedItems: 10},
	})
	if len(rec.batches) != 0 {
		t.Fatalf("opening historical detail emitted notification: %+v", rec.batches)
	}
}

func TestBatchNotifyIgnoresStaleRunningFeedAfterJobStreamFinished(t *testing.T) {
	t.Parallel()
	s, rec := newTestStore(t)

	started := time.Date(2026, 12, 15, 15, 0, 0, 0, time.UTC)
	mid := started.Add(2 * time.Second)
	finished := started.Add(4 * time.Second)

	s.ApplySnapshot(client.DownloadList{
		Downloads: []domain.Job{
			{ID: "s1", Type: "song", Status: domain.JobRunning, TotalItems: 1, StartedAt: &started, UpdatedAt: started},
		},
		StatusCounts: domain.JobStatusCounts{Running: 1, Total: 1},
	})

	// FollowJob delivers EventJobFinished ahead of the overview feed batcher.
	s.ApplyEvent("s1", domain.Event{
		ID: 10, Type: domain.EventJobFinished, CreatedAt: finished,
		Payload: mustJSON(domain.Job{
			ID: "s1", Type: "song", Status: domain.JobCompleted,
			TotalItems: 1, CompletedItems: 1,
			StartedAt: &started, FinishedAt: &finished, UpdatedAt: finished,
		}),
	})
	if len(rec.batches) != 1 {
		t.Fatalf("got %d notifications after EventJobFinished, want 1", len(rec.batches))
	}

	// 33ms later, FollowFeed flushes an older Running upsert followed by the
	// matching Completed upsert: must NOT regress status or notify a second time.
	s.ApplyMessage(domain.DownloadFeedMessage{
		Type: "download_upserted",
		Job: &domain.Job{
			ID: "s1", Type: "song", Status: domain.JobRunning,
			TotalItems: 1, StartedAt: &started, UpdatedAt: mid,
		},
		StatusCounts: domain.JobStatusCounts{Running: 1, Total: 1},
	})
	s.ApplyMessage(domain.DownloadFeedMessage{
		Type: "download_upserted",
		Job: &domain.Job{
			ID: "s1", Type: "song", Status: domain.JobCompleted,
			TotalItems: 1, CompletedItems: 1,
			StartedAt: &started, FinishedAt: &finished, UpdatedAt: finished,
		},
		StatusCounts: domain.JobStatusCounts{Completed: 1, Total: 1},
	})

	if len(rec.batches) != 1 {
		t.Fatalf("stale overview Running upsert caused duplicate notification: got %d (%+v)", len(rec.batches), rec.batches)
	}
	if got := s.Job("s1").Status; got != domain.JobCompleted {
		t.Fatalf("job status regressed to %s, want completed", got)
	}
}

func TestBatchNotifyCountsSavedTracksFromPartiallyFailedAlbums(t *testing.T) {
	t.Parallel()
	s, rec := newTestStore(t)

	s.ApplySnapshot(client.DownloadList{
		Downloads: []domain.Job{
			{ID: "alb1", Type: "album", Status: domain.JobRunning, TotalItems: 10},
			{ID: "alb2", Type: "album", Status: domain.JobQueued, TotalItems: 10},
		},
		StatusCounts: domain.JobStatusCounts{Running: 1, Queued: 1, Total: 2},
	})
	s.ApplyMessage(domain.DownloadFeedMessage{
		Type: "download_upserted",
		Job: &domain.Job{
			ID: "alb1", Type: "album", Status: domain.JobCompleted,
			TotalItems: 10, CompletedItems: 10,
		},
		StatusCounts: domain.JobStatusCounts{Running: 1, Completed: 1, Total: 2},
	})
	// Second album saved 9 tracks (90 MiB) before failing on track 10.
	items := make([]domain.JobItem, 10)
	for i := range 9 {
		items[i] = domain.JobItem{ID: string(rune('a' + i)), Index: i + 1, Status: domain.ItemCompleted, FileSize: 10 << 20}
	}
	items[9] = domain.JobItem{ID: "j", Index: 10, Status: domain.ItemFailed}
	s.applyDetail("alb2", client.DownloadDetail{
		Job: domain.Job{
			ID: "alb2", Type: "album", Status: domain.JobFailed,
			TotalItems: 10, CompletedItems: 9, FailedItems: 1, Error: "track 10 failed",
		},
		Items: items,
	})

	if len(rec.batches) != 1 {
		t.Fatalf("got %d notifications, want 1", len(rec.batches))
	}
	got := rec.batches[0]
	if got.CompletedJobs != 1 || got.FailedJobs != 1 || got.TracksDownloaded != 19 || got.Bytes != 90<<20 {
		t.Fatalf("summary = %+v, want 1 completed / 1 failed / 19 tracks / 90 MiB", got)
	}
}

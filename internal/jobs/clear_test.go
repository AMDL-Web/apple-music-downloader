package jobs

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"amdl/internal/db"
	"amdl/internal/db/dbtest"
	"amdl/internal/domain"
	"amdl/internal/events"
)

type blockingProcessor struct {
	keyedProcessor
	started chan string
	release chan struct{}
}

func (p *blockingProcessor) ProcessJob(ctx context.Context, job domain.Job, _ Reporter) error {
	select {
	case p.started <- job.ID:
	default:
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-p.release:
		return nil
	}
}

func TestClearQueueSkipsRunningAndRemovesUnstartedRecords(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := dbtest.Open(t)

	proc := &blockingProcessor{started: make(chan string, 4), release: make(chan struct{})}
	m := NewManager(store, events.NewHub(), proc, 1, slog.Default())

	// Start worker and submit run1 first so it owns the sole worker before any
	// other record exists for the picker to pick up.
	m.Start(ctx)
	t.Cleanup(func() {
		close(proc.release)
		_ = m.Shutdown(context.Background())
	})

	r1 := m.SubmitBatch(ctx, []string{"album|us|run1"}, nil)
	if r1.Accepted != 1 || r1.Results[0].Job == nil {
		t.Fatalf("submit run1: %+v", r1)
	}
	runID := r1.Results[0].Job.ID
	select {
	case got := <-proc.started:
		if got != runID {
			t.Fatalf("started %s, want %s", got, runID)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for run1 to start")
	}

	// Seed a partial record that already has one completed track (paused until
	// DownloadRecord queues it so the picker cannot race), then queue the
	// remaining runs plus a pending add.
	now := time.Now().UTC()
	paused := true
	if _, err := store.AddAlbum(ctx, db.AlbumAdd{ID: "partial1", WantedAll: true, Source: domain.SourceManual, Paused: &paused, Now: now}); err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyAlbumRead(ctx, db.AlbumRead{
		Album: domain.Album{ID: "partial1", Name: "Partial Album", ArtistName: "Artist"}, Storefront: "us", Now: now,
		Tracks: []domain.Track{
			{SongID: "s1", TrackNumber: 1, Name: "Done Song", Availability: domain.Available},
			{SongID: "s2", TrackNumber: 2, Name: "Pending Song", Availability: domain.Available},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkFileDone(ctx, domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "partial1", SongID: "s1", Slot: domain.SlotMain},
		db.FileOutcome{Path: "a/s1.m4a", Codec: "alac", Now: now}); err != nil {
		t.Fatal(err)
	}

	r2 := m.SubmitBatch(ctx, []string{"album|us|queued1", "station|us|st1"}, nil)
	if r2.Accepted != 2 {
		t.Fatalf("submit queued1 + st1: %+v", r2)
	}
	if _, err := m.DownloadRecord(ctx, RecordDownload{Kind: domain.ResourceAlbum, ID: "partial1"}); err != nil {
		t.Fatalf("queue partial1: %v", err)
	}
	if _, err := store.AddPending(ctx, domain.PendingAdd{
		Kind: domain.PendingArtist, CatalogID: "art1", Source: domain.SourceManual, AddedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	// Clear queued only (default IncludeRunning=false).
	res, err := m.ClearQueue(ctx, ClearQueueRequest{})
	if err != nil {
		t.Fatalf("ClearQueue: %v", err)
	}
	if res.CancelledRuns != 3 || res.RemovedRecords != 1 || res.PausedRecords != 1 || res.RemovedPending != 1 || res.SkippedRunning != 1 {
		t.Fatalf("unexpected ClearQueue result: %+v", res)
	}

	// Unstarted album queued1 was removed (with tombstone).
	if _, err := store.GetAlbum(ctx, "queued1"); !errors.Is(err, db.ErrRecordNotFound) {
		t.Fatalf("queued1 should be removed, got err=%v", err)
	}
	tomb, err := store.Tombstoned(ctx, domain.ResourceAlbum, []string{"queued1"})
	if err != nil || !tomb["queued1"] {
		t.Fatalf("queued1 should be tombstoned, got %v err=%v", tomb, err)
	}
	// Partially downloaded album partial1 stays paused (so picker does not re-queue it).
	partial, err := store.GetAlbum(ctx, "partial1")
	if err != nil {
		t.Fatalf("partial1 should remain: %v", err)
	}
	if !partial.Paused {
		t.Fatalf("partial1 should be paused")
	}
	// Running job is still running.
	runningJob, err := store.GetJob(ctx, runID)
	if err != nil || runningJob.Status != domain.JobRunning {
		t.Fatalf("run1 should still be running, got %+v err=%v", runningJob, err)
	}
	// Picker pass must not re-queue partial1.
	m.pickOnce(ctx)
	queuedLeft, err := store.ListActiveJobs(ctx, false)
	if err != nil || len(queuedLeft) != 0 {
		t.Fatalf("expected 0 queued jobs after picker pass, got %d (err=%v)", len(queuedLeft), err)
	}

	// Now clear including running.
	res2, err := m.ClearQueue(ctx, ClearQueueRequest{IncludeRunning: true})
	if err != nil {
		t.Fatalf("ClearQueue(include_running): %v", err)
	}
	if res2.CancelledRuns != 1 || res2.RemovedRecords != 1 || res2.SkippedRunning != 0 {
		t.Fatalf("unexpected ClearQueue(include_running) result: %+v", res2)
	}
	if _, err := store.GetAlbum(ctx, "run1"); !errors.Is(err, db.ErrRecordNotFound) {
		t.Fatalf("run1 (0 tracks done) should be removed, got err=%v", err)
	}
}

func TestClearDownloadsScopesAndSkipsActive(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m := newTestManager(t)
	store := m.store
	now := time.Now().UTC()

	// 1. Complete album record.
	if _, err := store.AddAlbum(ctx, db.AlbumAdd{ID: "done1", WantedAll: true, Source: domain.SourceManual, Now: now}); err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyAlbumRead(ctx, db.AlbumRead{
		Album: domain.Album{ID: "done1", Name: "Done Album", ArtistName: "A"}, Storefront: "us", Now: now,
		Tracks: []domain.Track{{SongID: "d1", TrackNumber: 1, Name: "T1", Availability: domain.Available}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkFileDone(ctx, domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "done1", SongID: "d1", Slot: domain.SlotMain},
		db.FileOutcome{Path: "done/d1.m4a", Codec: "alac", Now: now}); err != nil {
		t.Fatal(err)
	}

	// 2. Failed album record.
	if _, err := store.AddAlbum(ctx, db.AlbumAdd{ID: "fail1", WantedAll: true, Source: domain.SourceManual, Now: now}); err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyAlbumRead(ctx, db.AlbumRead{
		Album: domain.Album{ID: "fail1", Name: "Failed Album", ArtistName: "B"}, Storefront: "us", Now: now,
		Tracks: []domain.Track{{SongID: "f1", TrackNumber: 1, Name: "T1", Availability: domain.Available}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.MarkFileFailed(ctx, domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "fail1", SongID: "f1", Slot: domain.SlotMain},
		db.FileFailure{Error: "boom", NonRetryable: true, Now: now}); err != nil {
		t.Fatal(err)
	}

	// 3. Active album record (has queued run) — must be skipped by ClearAll.
	sub := m.SubmitBatch(ctx, []string{"album|us|active1"}, nil)
	if sub.Accepted != 1 {
		t.Fatalf("submit active1: %+v", sub)
	}

	// 4. Record-less terminal runs (station completed, station failed, station cancelled).
	for _, st := range []struct {
		id     string
		status domain.JobStatus
	}{
		{"job_st_done", domain.JobCompleted},
		{"job_st_fail", domain.JobFailed},
		{"job_st_canc", domain.JobCancelled},
	} {
		if err := store.CreateJob(ctx, domain.Job{
			ID: st.id, Input: "station|us|" + st.id, Type: "station", Storefront: "us",
			Status: st.status, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
	}

	// 5. Pending adds: one pending, one failed.
	if _, err := store.AddPending(ctx, domain.PendingAdd{Kind: domain.PendingSong, CatalogID: "p_ok", Source: domain.SourceManual, AddedAt: now}); err != nil {
		t.Fatal(err)
	}
	pFail, err := store.AddPending(ctx, domain.PendingAdd{Kind: domain.PendingSong, CatalogID: "p_bad", Source: domain.SourceManual, AddedAt: now})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.RecordPendingFailure(ctx, pFail.ID, "not found", true); err != nil {
		t.Fatal(err)
	}

	// Scope: completed — removes done1 + job_st_done, keeps fail1, active1, pending adds.
	resDone, err := m.ClearDownloads(ctx, ClearCompleted)
	if err != nil {
		t.Fatalf("ClearDownloads(completed): %v", err)
	}
	if resDone.RemovedRecords != 1 || resDone.RemovedRuns != 1 || resDone.RemovedPending != 0 || resDone.SkippedActive != 0 {
		t.Fatalf("unexpected completed result: %+v", resDone)
	}
	if _, err := store.GetAlbum(ctx, "done1"); !errors.Is(err, db.ErrRecordNotFound) {
		t.Fatalf("done1 should be gone, err=%v", err)
	}
	tomb, err := store.Tombstoned(ctx, domain.ResourceAlbum, []string{"done1"})
	if err != nil || !tomb["done1"] {
		t.Fatalf("done1 should be tombstoned for library sync safety: %v err=%v", tomb, err)
	}
	if _, err := store.GetAlbum(ctx, "fail1"); err != nil {
		t.Fatalf("fail1 should still exist: %v", err)
	}

	// Scope: failed — removes fail1 + job_st_fail + failed pending add, keeps pending p_ok and job_st_canc.
	resFail, err := m.ClearDownloads(ctx, ClearFailed)
	if err != nil {
		t.Fatalf("ClearDownloads(failed): %v", err)
	}
	if resFail.RemovedRecords != 1 || resFail.RemovedRuns != 1 || resFail.RemovedPending != 1 || resFail.SkippedActive != 0 {
		t.Fatalf("unexpected failed result: %+v", resFail)
	}
	pendingLeft, err := store.ListPending(ctx, "")
	if err != nil || len(pendingLeft) != 1 || pendingLeft[0].CatalogID != "p_ok" {
		t.Fatalf("expected only pending p_ok left, got %+v err=%v", pendingLeft, err)
	}

	// Scope: all — removes job_st_canc, skips active1.
	resAll, err := m.ClearDownloads(ctx, ClearAll)
	if err != nil {
		t.Fatalf("ClearDownloads(all): %v", err)
	}
	if resAll.RemovedRecords != 0 || resAll.RemovedRuns != 1 || resAll.RemovedPending != 0 || resAll.SkippedActive != 1 {
		t.Fatalf("unexpected all result: %+v", resAll)
	}
	if _, err := store.GetAlbum(ctx, "active1"); err != nil {
		t.Fatalf("active1 must remain untouched: %v", err)
	}
}

// TestClearDownloadsPublishesAfterAllDeletes verifies that ClearDownloads
// finishes deleting every matching record and run before waking overview SSE
// subscribers, so clients never observe intermediate partial-clear frames.
func TestClearDownloadsPublishesAfterAllDeletes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m := newTestManager(t)
	store := m.store
	hub := m.hub
	now := time.Now().UTC()

	for _, id := range []string{"alb1", "alb2", "alb3", "alb4"} {
		if _, err := store.AddAlbum(ctx, db.AlbumAdd{ID: id, WantedAll: true, Source: domain.SourceManual, Now: now}); err != nil {
			t.Fatal(err)
		}
		if err := store.ApplyAlbumRead(ctx, db.AlbumRead{
			Album: domain.Album{ID: id, Name: "Album " + id, ArtistName: "Artist"}, Storefront: "jp", Now: now,
			Tracks: []domain.Track{{SongID: "s_" + id, TrackNumber: 1, Name: "T1", Availability: domain.Available}},
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.CreateJob(ctx, domain.Job{
			ID: "job_" + id, Type: "album", Status: domain.JobCompleted,
			ResourceKind: domain.ResourceAlbum, ResourceID: id,
			Title: "Album " + id, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
	}

	wake, cancel := hub.SubscribeAll()
	defer cancel()

	// Drain any earlier notifications before ClearDownloads begins.
	select {
	case <-wake:
	default:
	}

	// Watch the first hub wake from ClearDownloads: by the time any subscriber
	// wakes, every album record and job must already be deleted in SQLite.
	firstWakeRemaining := make(chan int, 1)
	go func() {
		<-wake
		ids, err := store.ListRecordIDs(ctx, domain.ResourceAlbum, db.RecordFilter{})
		if err != nil {
			firstWakeRemaining <- -1
			return
		}
		firstWakeRemaining <- len(ids)
	}()

	res, err := m.ClearDownloads(ctx, ClearAll)
	if err != nil {
		t.Fatalf("ClearDownloads(all): %v", err)
	}
	if res.RemovedRecords != 4 {
		t.Fatalf("RemovedRecords = %d, want 4", res.RemovedRecords)
	}

	select {
	case rem := <-firstWakeRemaining:
		if rem != 0 {
			t.Fatalf("on first SSE wake during ClearDownloads, %d albums still existed in DB (want 0 atomic batch)", rem)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for hub wake after ClearDownloads")
	}
}

func TestClearDownloadsAllPreservesPausedIncompleteRecords(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m := newTestManager(t)
	store := m.store
	now := time.Now().UTC()
	paused := true

	// 1. Paused partial album (1/2 done) -> MUST be preserved by ClearAll.
	if _, err := store.AddAlbum(ctx, db.AlbumAdd{ID: "paused_partial", WantedAll: true, Source: domain.SourceManual, Paused: &paused, Now: now}); err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyAlbumRead(ctx, db.AlbumRead{
		Album: domain.Album{ID: "paused_partial", Name: "Paused Partial", ArtistName: "A"}, Storefront: "us", Now: now,
		Tracks: []domain.Track{
			{SongID: "pp1", TrackNumber: 1, Name: "T1", Availability: domain.Available},
			{SongID: "pp2", TrackNumber: 2, Name: "T2", Availability: domain.Available},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkFileDone(ctx, domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "paused_partial", SongID: "pp1", Slot: domain.SlotMain},
		db.FileOutcome{Path: "pp/1.m4a", Codec: "alac", Now: now}); err != nil {
		t.Fatal(err)
	}

	// 2. Paused unstarted album (0/1 done) -> MUST be preserved by ClearAll.
	if _, err := store.AddAlbum(ctx, db.AlbumAdd{ID: "paused_none", WantedAll: true, Source: domain.SourceManual, Paused: &paused, Now: now}); err != nil {
		t.Fatal(err)
	}

	// 3. Paused complete album (1/1 done) -> completed history, cleared by ClearAll.
	if _, err := store.AddAlbum(ctx, db.AlbumAdd{ID: "paused_done", WantedAll: true, Source: domain.SourceManual, Paused: &paused, Now: now}); err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyAlbumRead(ctx, db.AlbumRead{
		Album: domain.Album{ID: "paused_done", Name: "Paused Done", ArtistName: "B"}, Storefront: "us", Now: now,
		Tracks: []domain.Track{{SongID: "pd1", TrackNumber: 1, Name: "T1", Availability: domain.Available}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkFileDone(ctx, domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "paused_done", SongID: "pd1", Slot: domain.SlotMain},
		db.FileOutcome{Path: "pd/1.m4a", Codec: "alac", Now: now}); err != nil {
		t.Fatal(err)
	}

	// 4. Non-paused failed/partial album -> cleared by ClearAll.
	if _, err := store.AddAlbum(ctx, db.AlbumAdd{ID: "unpaused_partial", WantedAll: true, Source: domain.SourceManual, Now: now}); err != nil {
		t.Fatal(err)
	}

	// 5. B4 regression: Paused album with main slot done (rollup state=complete)
	// AND secondary quality slot pending -> MUST be preserved by ClearAll and
	// stay resumable.
	if _, err := store.AddAlbum(ctx, db.AlbumAdd{ID: "paused_secondary_pending", WantedAll: true, Source: domain.SourceManual, Paused: &paused, Now: now}); err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyAlbumRead(ctx, db.AlbumRead{
		Album: domain.Album{ID: "paused_secondary_pending", Name: "Paused Secondary", ArtistName: "C"}, Storefront: "us", Now: now,
		Tracks: []domain.Track{{SongID: "ps1", TrackNumber: 1, Name: "T1", Availability: domain.Available}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkFileDone(ctx, domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "paused_secondary_pending", SongID: "ps1", Slot: domain.SlotMain},
		db.FileOutcome{Path: "ps/1.m4a", Codec: "alac", Now: now}); err != nil {
		t.Fatal(err)
	}
	if err := store.RequestSlots(ctx, domain.ResourceAlbum, "paused_secondary_pending", []string{"ps1"}, "aac", now); err != nil {
		t.Fatal(err)
	}
	// Confirm rollup state is still 'complete' while secondary slot is pending.
	if rec, err := store.GetAlbum(ctx, "paused_secondary_pending"); err != nil || rec.State != domain.RecordComplete || !rec.Paused {
		t.Fatalf("paused_secondary_pending setup = (%+v, %v), want state=complete paused=true", rec, err)
	}

	res, err := m.ClearDownloads(ctx, ClearAll)
	if err != nil {
		t.Fatalf("ClearDownloads(all): %v", err)
	}
	if res.RemovedRecords != 2 {
		t.Fatalf("RemovedRecords = %d, want 2 (paused_done + unpaused_partial)", res.RemovedRecords)
	}
	for _, keep := range []string{"paused_partial", "paused_none", "paused_secondary_pending"} {
		if _, err := store.GetAlbum(ctx, keep); err != nil {
			t.Fatalf("paused incomplete record %q was unexpectedly deleted: %v", keep, err)
		}
	}
	for _, gone := range []string{"paused_done", "unpaused_partial"} {
		if _, err := store.GetAlbum(ctx, gone); !errors.Is(err, db.ErrRecordNotFound) {
			t.Fatalf("record %q should have been cleared, err=%v", gone, err)
		}
	}

	// Resuming paused_secondary_pending must queue a run for its pending secondary slot.
	if err := m.Resume(ctx, domain.ResourceAlbum, "paused_secondary_pending"); err != nil {
		t.Fatalf("Resume paused_secondary_pending: %v", err)
	}
	if active, found, err := store.ActiveRunID(ctx, domain.ResourceAlbum, "paused_secondary_pending"); err != nil || !found || active == "" {
		t.Fatalf("resumed paused_secondary_pending should queue secondary slot run: active=%q found=%v err=%v", active, found, err)
	}
}

// B4 TOCTOU regression: even if a record is paused right after ClearAll reads
// candidate IDs, the transactional guard in DeleteRecordWithOptions must refuse
// deletion with ErrRecordPausedIncomplete, and concurrent Pause + ClearAll must
// never delete a paused incomplete record.
func TestClearDownloadsAllTransactionalPauseGuard(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m := newTestManager(t)
	store := m.store
	now := time.Now().UTC()

	if _, err := store.AddAlbum(ctx, db.AlbumAdd{ID: "toctou_alb", WantedAll: true, Source: domain.SourceManual, Now: now}); err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyAlbumRead(ctx, db.AlbumRead{
		Album: domain.Album{ID: "toctou_alb", Name: "TOCTOU Album", ArtistName: "A"}, Storefront: "us", Now: now,
		Tracks: []domain.Track{{SongID: "t1", TrackNumber: 1, Name: "T1", Availability: domain.Available}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkFileDone(ctx, domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "toctou_alb", SongID: "t1", Slot: domain.SlotMain},
		db.FileOutcome{Path: "toctou/1.m4a", Codec: "alac", Now: now}); err != nil {
		t.Fatal(err)
	}
	if err := store.RequestSlots(ctx, domain.ResourceAlbum, "toctou_alb", []string{"t1"}, "aac", now); err != nil {
		t.Fatal(err)
	}
	// Pause the record after list collection; transactional delete must refuse.
	if err := store.SetPaused(ctx, domain.ResourceAlbum, "toctou_alb", true, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DeleteRecordWithOptions(ctx, domain.ResourceAlbum, "toctou_alb", now, db.DeleteRecordOptions{PreservePausedIncomplete: true}); !errors.Is(err, db.ErrRecordPausedIncomplete) {
		t.Fatalf("DeleteRecordWithOptions err = %v, want ErrRecordPausedIncomplete", err)
	}
	if _, err := store.GetAlbum(ctx, "toctou_alb"); err != nil {
		t.Fatalf("toctou_alb was deleted despite transactional guard: %v", err)
	}

	// Concurrent Pause vs ClearDownloads(ClearAll) on a secondary-slot-pending
	// record must never trigger a data race or leave a paused record deleted
	// after Pause succeeds.
	for i := range 10 {
		id := "race_alb_" + string(rune('a'+i))
		if _, err := store.AddAlbum(ctx, db.AlbumAdd{ID: id, WantedAll: true, Source: domain.SourceManual, Now: now}); err != nil {
			t.Fatal(err)
		}
		if err := store.ApplyAlbumRead(ctx, db.AlbumRead{
			Album: domain.Album{ID: id, Name: "Race " + id, ArtistName: "A"}, Storefront: "us", Now: now,
			Tracks: []domain.Track{{SongID: "s1", TrackNumber: 1, Name: "T1", Availability: domain.Available}},
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.MarkFileDone(ctx, domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: id, SongID: "s1", Slot: domain.SlotMain},
			db.FileOutcome{Path: id + "/1.m4a", Codec: "alac", Now: now}); err != nil {
			t.Fatal(err)
		}
		if err := store.RequestSlots(ctx, domain.ResourceAlbum, id, []string{"s1"}, "aac", now); err != nil {
			t.Fatal(err)
		}
		start := make(chan struct{})
		pauseErr := make(chan error, 1)
		clearErr := make(chan error, 1)
		go func() {
			<-start
			pauseErr <- m.Pause(ctx, domain.ResourceAlbum, id)
		}()
		go func() {
			<-start
			_, err := m.ClearDownloads(ctx, ClearAll)
			clearErr <- err
		}()
		close(start)
		pErr := <-pauseErr
		cErr := <-clearErr
		if cErr != nil {
			t.Fatalf("iter %d ClearDownloads(all): %v", i, cErr)
		}
		// If Pause succeeded (record existed when Pause ran), the record must NOT
		// have been deleted while paused with a pending secondary slot.
		if pErr == nil {
			if rec, err := store.GetAlbum(ctx, id); err != nil || !rec.Paused {
				t.Fatalf("iter %d Pause succeeded but record %q missing or unpaused: (%+v, %v)", i, id, rec, err)
			}
		} else if !errors.Is(pErr, db.ErrRecordNotFound) {
			t.Fatalf("iter %d Pause unexpected err: %v", i, pErr)
		}
	}
}

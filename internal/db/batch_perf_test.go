package db

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"amdl/internal/domain"
)

func TestListEligibleRecordsSemanticsAndDedup(t *testing.T) {
	t.Parallel()
	store := openStore(t)
	ctx := context.Background()
	now := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)

	// 1. Unresolved album that also has a wanted placeholder track (pending main slot):
	//    must appear exactly once, never duplicated by the UNION.
	if _, err := store.AddAlbum(ctx, AlbumAdd{
		ID: "alb-unresolved-with-slot", SongIDs: []string{"s1"}, Source: domain.SourceManual, Now: now,
	}); err != nil {
		t.Fatal(err)
	}
	// 2. Resolved album with one done track and zero due slots: must NOT appear.
	if _, err := store.AddAlbum(ctx, AlbumAdd{
		ID: "alb-done", WantedAll: true, Source: domain.SourceManual, Now: now.Add(time.Second),
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyAlbumRead(ctx, AlbumRead{
		Album: domain.Album{ID: "alb-done", Name: "Done", ReleaseTrackCount: 1},
		Tracks: []domain.Track{
			{SongID: "s-done", Name: "Done Song", TrackNumber: 1, DiscNumber: 1, SongNumber: 1},
		},
		Storefront: "us", Now: now.Add(time.Second),
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkFileDone(ctx, domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-done", SongID: "s-done", Slot: domain.SlotMain},
		FileOutcome{Path: "/music/done.m4a", Codec: "alac", Now: now.Add(time.Second)}); err != nil {
		t.Fatal(err)
	}
	// 3. Resolved album with failed slot due only in the future vs due now.
	if _, err := store.AddAlbum(ctx, AlbumAdd{
		ID: "alb-failed", WantedAll: true, Source: domain.SourceManual, Now: now.Add(2 * time.Second),
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyAlbumRead(ctx, AlbumRead{
		Album: domain.Album{ID: "alb-failed", Name: "Failed", ReleaseTrackCount: 1},
		Tracks: []domain.Track{
			{SongID: "s-fail", Name: "Fail Song", TrackNumber: 1, DiscNumber: 1, SongNumber: 1},
		},
		Storefront: "us", Now: now.Add(2 * time.Second),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.MarkFileFailed(ctx, domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-failed", SongID: "s-fail", Slot: domain.SlotMain},
		FileFailure{Error: "temp", Now: now.Add(2 * time.Second), GiveUpAfter: 5}); err != nil {
		t.Fatal(err)
	}
	// 4. Paused album: must NOT appear.
	paused := true
	if _, err := store.AddAlbum(ctx, AlbumAdd{
		ID: "alb-paused", WantedAll: true, Source: domain.SourceManual, Paused: &paused, Now: now.Add(3 * time.Second),
	}); err != nil {
		t.Fatal(err)
	}
	// 5. Unresolved playlist: must appear.
	if _, err := store.AddPlaylist(ctx, PlaylistAdd{
		ID: "pl.1", Source: domain.SourceManual, Now: now.Add(4 * time.Second),
	}); err != nil {
		t.Fatal(err)
	}

	gotNow, err := store.ListEligibleRecords(ctx, now.Add(10*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	wantNow := []RecordRef{
		{Kind: domain.ResourceAlbum, ID: "alb-unresolved-with-slot", Priority: domain.PriorityManual},
		{Kind: domain.ResourcePlaylist, ID: "pl.1", Priority: domain.PriorityManual},
	}
	if !slices.Equal(gotNow, wantNow) {
		t.Fatalf("eligible at +10s = %+v, want %+v", gotNow, wantNow)
	}

	// After 30m backoff expires, alb-failed becomes eligible too.
	gotLater, err := store.ListEligibleRecords(ctx, now.Add(31*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	wantLater := []RecordRef{
		{Kind: domain.ResourceAlbum, ID: "alb-unresolved-with-slot", Priority: domain.PriorityManual},
		{Kind: domain.ResourceAlbum, ID: "alb-failed", Priority: domain.PriorityManual},
		{Kind: domain.ResourcePlaylist, ID: "pl.1", Priority: domain.PriorityManual},
	}
	if !slices.Equal(gotLater, wantLater) {
		t.Fatalf("eligible at +31m = %+v, want %+v", gotLater, wantLater)
	}
}

func TestRollupSinglePassAndWriteFastPaths(t *testing.T) {
	t.Parallel()
	store := openStore(t)
	ctx := context.Background()
	now := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)

	if _, err := store.AddAlbum(ctx, AlbumAdd{ID: "alb-1", WantedAll: true, Source: domain.SourceManual, Now: now}); err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyAlbumRead(ctx, AlbumRead{
		Album: domain.Album{ID: "alb-1", Name: "Album", ReleaseTrackCount: 4},
		Tracks: []domain.Track{
			{SongID: "s1", Name: "One", TrackNumber: 1, DiscNumber: 1, SongNumber: 1},
			{SongID: "s2", Name: "Two", TrackNumber: 2, DiscNumber: 1, SongNumber: 2},
			{SongID: "s3", Name: "Three", TrackNumber: 3, DiscNumber: 1, SongNumber: 3},
			{SongID: "s4", Name: "Four", TrackNumber: 4, DiscNumber: 1, SongNumber: 4},
		},
		Storefront: "us", Now: now,
	}); err != nil {
		t.Fatal(err)
	}
	k := func(song, slot string) domain.FileKey {
		return domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-1", SongID: song, Slot: slot}
	}

	// s1 done + lyrics update (no rollup drift) + extra aac-lc slot failed
	if err := store.ClaimPath(ctx, k("s1", domain.SlotMain), "/m/1.m4a", "run-1", now); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkFileDone(ctx, k("s1", domain.SlotMain), FileOutcome{Codec: "alac", RunID: "run-1", Now: now}); err != nil {
		t.Fatal(err)
	}
	if err := store.SetFileLyricsState(ctx, k("s1", domain.SlotMain), domain.LyricsFetched, now); err != nil {
		t.Fatal(err)
	}
	if err := store.RequestSlots(ctx, domain.ResourceAlbum, "alb-1", []string{"s1", "s2"}, "aac-lc", now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.MarkFileFailed(ctx, k("s1", "aac-lc"), FileFailure{Error: "err", RunID: "run-1", Now: now, GiveUpAfter: 5}); err != nil {
		t.Fatal(err)
	}
	// s2 unavailable main slot (excluded from wanted)
	if err := store.MarkFileUnavailable(ctx, k("s2", domain.SlotMain), "run-1", now); err != nil {
		t.Fatal(err)
	}
	// s3 given_up
	if _, err := store.MarkFileFailed(ctx, k("s3", domain.SlotMain), FileFailure{Error: "404", RunID: "run-1", Now: now, NonRetryable: true}); err != nil {
		t.Fatal(err)
	}
	// s4 failed -> then claimed (must clear TracksFailed when transitioning failed->running!)
	if _, err := store.MarkFileFailed(ctx, k("s4", domain.SlotMain), FileFailure{Error: "temp", RunID: "run-1", Now: now, GiveUpAfter: 5}); err != nil {
		t.Fatal(err)
	}

	alb, err := store.GetAlbum(ctx, "alb-1")
	if err != nil {
		t.Fatal(err)
	}
	// s1(done + aac-lc failed), s2(excluded), s3(given_up), s4(failed) => wanted=3, done=1, failed=2, given_up=1
	if alb.TracksWanted != 3 || alb.TracksDone != 1 || alb.TracksFailed != 2 || alb.TracksGivenUp != 1 || alb.State != domain.RecordPartial {
		t.Fatalf("rollup before claim = %+v, want wanted=3 done=1 failed=2 given_up=1 partial", alb.Rollup)
	}

	// Claiming failed s4 transitions failed->running, reducing TracksFailed from 2 to 1.
	if err := store.ClaimPath(ctx, k("s4", domain.SlotMain), "/m/4.m4a", "run-2", now); err != nil {
		t.Fatal(err)
	}
	alb, err = store.GetAlbum(ctx, "alb-1")
	if err != nil {
		t.Fatal(err)
	}
	if alb.TracksFailed != 1 {
		t.Fatalf("TracksFailed after claiming failed slot = %d, want 1", alb.TracksFailed)
	}

	// ResetFiles matching 0 rows preserves ErrRecordNotFound for missing records
	// and succeeds for existing records.
	if _, err := store.ResetFiles(ctx, FileReset{Kind: domain.ResourceAlbum, ID: "no-such-album", States: []domain.AudioState{domain.AudioMissing}, Now: now}); !errors.Is(err, ErrRecordNotFound) {
		t.Fatalf("ResetFiles missing record = %v, want ErrRecordNotFound", err)
	}
	if n, err := store.ResetFiles(ctx, FileReset{Kind: domain.ResourceAlbum, ID: "alb-1", States: []domain.AudioState{domain.AudioMissing}, Now: now}); err != nil || n != 0 {
		t.Fatalf("ResetFiles 0-match = %d, %v; want 0, nil", n, err)
	}
}

func TestBatchStoreHelpers(t *testing.T) {
	t.Parallel()
	store := openStore(t)
	ctx := context.Background()
	now := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)

	job := domain.Job{ID: "job-batch", Input: "https://music.apple.com/us/album/1", Type: "album", Status: domain.JobRunning, CreatedAt: now, UpdatedAt: now}
	if err := store.CreateJob(ctx, job); err != nil {
		t.Fatal(err)
	}
	if st, err := store.GetJobStatus(ctx, job.ID); err != nil || st != domain.JobRunning {
		t.Fatalf("GetJobStatus = %q, %v; want running", st, err)
	}

	items := []domain.JobItem{
		{ID: "i1", JobID: job.ID, AdamID: "1", Index: 1, Status: domain.ItemCompleted, CreatedAt: now, UpdatedAt: now},
		{ID: "i2", JobID: job.ID, AdamID: "2", Index: 2, Status: domain.ItemQueued, CreatedAt: now, UpdatedAt: now},
		{ID: "i3", JobID: job.ID, AdamID: "3", Index: 3, Status: domain.ItemQueued, CreatedAt: now, UpdatedAt: now},
	}
	if err := store.CreateItems(ctx, items); err != nil {
		t.Fatal(err)
	}

	// Atomic item update + event insert
	items[1].Status = domain.ItemDownloading
	items[1].Progress.Download = 0.5
	ev, err := store.UpdateItemAndAddEvent(ctx, items[1], domain.Event{JobID: job.ID, ItemID: "i2", Type: domain.EventItemProgress, Phase: "downloading"})
	if err != nil || ev.ID == 0 {
		t.Fatalf("UpdateItemAndAddEvent = %+v, %v", ev, err)
	}

	// ListJobsWithCounts + ListRunningJobs match item counts
	listed, counts, total, err := store.ListJobsWithCounts(ctx, JobListFilter{})
	if err != nil || total != 1 || len(listed) != 1 || counts[domain.JobRunning] != 1 || listed[0].CompletedItems != 1 {
		t.Fatalf("ListJobsWithCounts = len=%d counts=%v total=%d completed=%d err=%v", len(listed), counts, total, listed[0].CompletedItems, err)
	}
	running, err := store.ListRunningJobs(ctx, 10)
	if err != nil || len(running) != 1 || running[0].ID != job.ID {
		t.Fatalf("ListRunningJobs = %+v, %v", running, err)
	}

	// Bulk cancel unfinished items with events
	storedEvents, err := store.CancelUnfinishedItemsWithEvents(ctx, job.ID, "Cancelled", now, []domain.Event{
		{JobID: job.ID, ItemID: "i2", Type: domain.EventItemProgress, Phase: "cancelled"},
		{JobID: job.ID, ItemID: "i3", Type: domain.EventItemProgress, Phase: "cancelled"},
	})
	if err != nil || len(storedEvents) != 2 {
		t.Fatalf("CancelUnfinishedItemsWithEvents = %d events, %v", len(storedEvents), err)
	}
	reloaded, err := store.GetJob(ctx, job.ID)
	if err != nil || reloaded.CompletedItems != 1 || reloaded.CancelledItems != 2 {
		t.Fatalf("GetJob counts after bulk cancel = completed:%d cancelled:%d err:%v", reloaded.CompletedItems, reloaded.CancelledItems, err)
	}

	if err := store.DeleteItems(ctx, []string{"i2", "i3"}); err != nil {
		t.Fatal(err)
	}
	if left, err := store.ListItems(ctx, job.ID); err != nil || len(left) != 1 || left[0].ID != "i1" {
		t.Fatalf("ListItems after DeleteItems = %+v, %v", left, err)
	}

	// Batch pending adds
	if err := store.AddPendingBatch(ctx, []domain.PendingAdd{
		{Kind: domain.PendingSong, CatalogID: "100", Source: domain.SourceManual, AddedAt: now},
		{Kind: domain.PendingSong, CatalogID: "101", Source: domain.SourceManual, AddedAt: now},
	}); err != nil {
		t.Fatal(err)
	}
	pending, err := store.ListPending(ctx, domain.PendingAddPending)
	if err != nil || len(pending) != 2 {
		t.Fatalf("ListPending after AddPendingBatch = %d, %v", len(pending), err)
	}

	// MarkFilesMissing + AddRecordChanges + ListRecordIDs
	if _, err := store.AddAlbum(ctx, AlbumAdd{ID: "alb-miss", WantedAll: true, Source: domain.SourceManual, Now: now}); err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyAlbumRead(ctx, AlbumRead{
		Album: domain.Album{ID: "alb-miss", Name: "Miss", ReleaseTrackCount: 2},
		Tracks: []domain.Track{
			{SongID: "m1", Name: "M1", TrackNumber: 1, DiscNumber: 1, SongNumber: 1},
			{SongID: "m2", Name: "M2", TrackNumber: 2, DiscNumber: 1, SongNumber: 2},
		},
		Storefront: "us", Now: now,
	}); err != nil {
		t.Fatal(err)
	}
	for _, sid := range []string{"m1", "m2"} {
		if err := store.MarkFileDone(ctx, domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-miss", SongID: sid, Slot: domain.SlotMain},
			FileOutcome{Path: "/m/" + sid + ".m4a", Codec: "alac", Now: now}); err != nil {
			t.Fatal(err)
		}
	}
	changed, err := store.MarkFilesMissing(ctx, []domain.FileKey{
		{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-miss", SongID: "m1", Slot: domain.SlotMain},
		{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-miss", SongID: "m2", Slot: domain.SlotMain},
	}, now)
	if err != nil || len(changed) != 1 || changed[0].ID != "alb-miss" {
		t.Fatalf("MarkFilesMissing = %+v, %v", changed, err)
	}
	alb, err := store.GetAlbum(ctx, "alb-miss")
	if err != nil || alb.TracksMissing != 2 || alb.TracksDone != 0 {
		t.Fatalf("album after MarkFilesMissing = %+v, %v", alb.Rollup, err)
	}
	ids, err := store.ListRecordIDs(ctx, domain.ResourceAlbum, RecordFilter{Flags: []RecordFlag{FlagMissing}})
	if err != nil || !slices.Equal(ids, []string{"alb-miss"}) {
		t.Fatalf("ListRecordIDs = %v, %v", ids, err)
	}
	evs, err := store.AddRecordChanges(ctx, changed)
	if err != nil || len(evs) != 1 || evs[0].Type != domain.EventRecordChanged {
		t.Fatalf("AddRecordChanges = %+v, %v", evs, err)
	}
}

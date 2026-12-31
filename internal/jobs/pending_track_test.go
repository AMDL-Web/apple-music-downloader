package jobs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"amdl/internal/config"
	"amdl/internal/db"
	"amdl/internal/domain"
	"amdl/internal/testwait"
)

type trackStubCatalog struct {
	songs   map[string]string
	artists map[string][]string
	err     error
}

func (c *trackStubCatalog) AccountStorefront(context.Context) (string, error) { return "us", nil }

func (c *trackStubCatalog) SongAlbumID(_ context.Context, _, songID string) (string, error) {
	if c.err != nil {
		return "", c.err
	}
	if albumID, ok := c.songs[songID]; ok {
		return albumID, nil
	}
	return "", nonRetryableErr{msg: "song not in storefront: " + songID}
}

func (c *trackStubCatalog) ArtistAlbumIDs(_ context.Context, _, artistID, _ string) ([]string, error) {
	if c.err != nil {
		return nil, c.err
	}
	if ids, ok := c.artists[artistID]; ok {
		return ids, nil
	}
	return nil, nonRetryableErr{msg: "artist not in storefront: " + artistID}
}

func waitPendingStatus(t *testing.T, m *Manager, id int64, want domain.PendingStatus) domain.PendingAddStatus {
	t.Helper()
	type snap struct {
		st  domain.PendingAddStatus
		err error
	}
	res := testwait.Until(t, 15*time.Second, fmt.Sprintf("pending %d -> %s", id, want), func() snap {
		st, err := m.GetPendingStatus(context.Background(), id)
		return snap{st: st, err: err}
	}, func(s snap) bool {
		return s.err == nil && s.st.Status == want
	})
	return res.st
}

func TestPendingTrackSameAlbumConcurrentWideningDoesNotClaimActiveJob(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	hold := make(chan struct{})
	var closeHold sync.Once
	releaseHold := func() { closeHold.Do(func() { close(hold) }) }
	planned := make(chan struct{}, 2)
	proc := &recordProcessor{
		dir:    t.TempDir(),
		tracks: []string{"101", "102"},
		outcome: func(s PlannedSlot) error {
			if s.FileKey.SongID == "101" {
				select {
				case planned <- struct{}{}:
				default:
				}
				<-hold
			}
			return nil
		},
	}
	m, _ := newRecordManager(t, proc, config.Default())
	// Do NOT wire catalog yet so we can seed pending song 102 deterministically
	// after jobA has already planned track 101 alone.
	m.Start(ctx)
	t.Cleanup(func() {
		releaseHold()
		_ = m.Shutdown(context.Background())
	})

	// 1. Submit track 101 directly on album1 and wait until jobA has ALREADY planned
	// track 101 and is actively downloading it.
	first := m.SubmitBatch(ctx, []string{"song|us|101|album1"}, nil)
	if first.Accepted != 1 || first.Results[0].Job == nil {
		t.Fatalf("first submit = %+v", first)
	}
	jobA := first.Results[0].Job.ID
	select {
	case <-planned:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for jobA to plan track 101")
	}

	// 2. While jobA is mid-download of track 101, pending song 102 (also on album1,
	// added before SongMarks knew it) resolves to album1, widens album1 (AddRecorded),
	// and MUST stay queued_for_picker without claiming jobA!
	pendingRow, err := m.AddPending(ctx, domain.PendingAdd{
		Kind: domain.PendingSong, CatalogID: "102", Source: domain.SourceManual,
	})
	if err != nil {
		t.Fatalf("AddPending(102): %v", err)
	}
	pid := pendingRow.ID
	m.SetCatalog(&trackStubCatalog{songs: map[string]string{"102": "album1"}})

	st := waitPendingStatus(t, m, pid, domain.PendingStatusQueuedForPicker)
	if len(st.JobIDs) != 0 {
		t.Fatalf("widened pending add falsely claimed active job(s): %+v", st)
	}
	if st.Resource == nil || st.Resource.Kind != domain.ResourceAlbum || st.Resource.ID != "album1" {
		t.Fatalf("resource = %+v, want album/album1", st.Resource)
	}

	// 3. Release jobA so it finishes; picker queues a brand new jobB for song 102.
	releaseHold()
	done := waitPendingStatus(t, m, pid, domain.PendingStatusJobCreated)
	if len(done.JobIDs) != 1 || done.JobIDs[0] == jobA {
		t.Fatalf("pending %d job_ids = %v, want single new job != %s", pid, done.JobIDs, jobA)
	}
}

func TestPendingTrackQueueFullWaitsForPicker(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	hold := make(chan struct{})
	started := make(chan domain.Job, 4)
	proc := &recordProcessor{
		dir:     t.TempDir(),
		tracks:  []string{"201"},
		hold:    hold,
		started: started,
	}
	m, _ := newRecordManager(t, proc, config.Default())
	m.capacity = 1
	m.SetCatalog(&trackStubCatalog{songs: map[string]string{"201": "alb_full"}})

	// Fill the 1-slot queue before starting workers so the resolver hits ErrQueueFull.
	blocker := m.SubmitBatch(ctx, []string{"album|us|alb_blocker"}, nil)
	if blocker.Accepted != 1 || blocker.Results[0].Job == nil {
		t.Fatalf("blocker submit = %+v", blocker)
	}
	blockerJob := blocker.Results[0].Job.ID

	sub := m.SubmitBatch(ctx, []string{"song|us|201"}, nil)
	pid := sub.Results[0].PendingID
	if pid <= 0 {
		t.Fatalf("expected pending_id, got %+v", sub.Results[0])
	}

	// Resolve synchronously while queue is still full -> queued_for_picker!
	m.resolvePending(ctx)
	st, err := m.GetPendingStatus(ctx, pid)
	if err != nil {
		t.Fatalf("GetPendingStatus: %v", err)
	}
	if st.Status != domain.PendingStatusQueuedForPicker || len(st.JobIDs) != 0 {
		t.Fatalf("status while queue full = %+v, want queued_for_picker with no job_ids", st)
	}

	// Start manager and release blocker; picker queues alb_full's job and attaches it!
	m.Start(ctx)
	t.Cleanup(func() { _ = m.Shutdown(context.Background()) })
	close(hold)

	created := waitPendingStatus(t, m, pid, domain.PendingStatusJobCreated)
	if len(created.JobIDs) != 1 || created.JobIDs[0] == blockerJob {
		t.Fatalf("created = %+v, want new job != %s", created, blockerJob)
	}
}

func TestPendingTrackConcurrentArtistsAndOver50JobsIsolated(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	proc := &recordProcessor{dir: t.TempDir(), tracks: []string{"1"}}
	m, _ := newRecordManager(t, proc, config.Default())
	m.capacity = 200

	// Seed 25 unrelated jobs so total jobs exceed 50 (the old list limit).
	for i := range 25 {
		resp := m.SubmitBatch(ctx, []string{fmt.Sprintf("album|us|other_%02d", i)}, nil)
		if resp.Accepted != 1 {
			t.Fatalf("seed album %d failed: %+v", i, resp)
		}
	}

	artist1Albums := make([]string, 30)
	artist2Albums := make([]string, 30)
	for i := range 30 {
		artist1Albums[i] = fmt.Sprintf("a1_alb_%02d", i)
		artist2Albums[i] = fmt.Sprintf("a2_alb_%02d", i)
	}
	m.SetCatalog(&trackStubCatalog{
		artists: map[string][]string{
			"artist1": artist1Albums,
			"artist2": artist2Albums,
		},
	})

	sub := m.SubmitBatch(ctx, []string{"artist|us|artist1", "artist|us|artist2"}, nil)
	if sub.Accepted != 2 {
		t.Fatalf("artist batch submit = %+v", sub)
	}
	pid1 := sub.Results[0].PendingID
	pid2 := sub.Results[1].PendingID
	if pid1 <= 0 || pid2 <= 0 {
		t.Fatalf("missing pending IDs: %+v", sub.Results)
	}

	m.resolvePending(ctx)

	st1, err := m.GetPendingStatus(ctx, pid1)
	if err != nil {
		t.Fatalf("GetPendingStatus(artist1): %v", err)
	}
	st2, err := m.GetPendingStatus(ctx, pid2)
	if err != nil {
		t.Fatalf("GetPendingStatus(artist2): %v", err)
	}
	if st1.Status != domain.PendingStatusJobCreated || len(st1.JobIDs) != 30 {
		t.Fatalf("artist1 status = %s, %d jobs, want job_created with 30 jobs", st1.Status, len(st1.JobIDs))
	}
	if st2.Status != domain.PendingStatusJobCreated || len(st2.JobIDs) != 30 {
		t.Fatalf("artist2 status = %s, %d jobs, want job_created with 30 jobs", st2.Status, len(st2.JobIDs))
	}
	// Verify zero overlap and exact album ownership for every single job ID.
	set1 := map[string]bool{}
	for _, jid := range st1.JobIDs {
		if set1[jid] {
			t.Fatalf("duplicate job_id %s in artist1", jid)
		}
		set1[jid] = true
		j, err := m.store.GetJob(ctx, jid)
		if err != nil || !slices.Contains(artist1Albums, j.ResourceID) {
			t.Fatalf("artist1 job %s belongs to %q (err=%v)", jid, j.ResourceID, err)
		}
	}
	for _, jid := range st2.JobIDs {
		if set1[jid] {
			t.Fatalf("artist2 job %s collided with artist1", jid)
		}
		j, err := m.store.GetJob(ctx, jid)
		if err != nil || !slices.Contains(artist2Albums, j.ResourceID) {
			t.Fatalf("artist2 job %s belongs to %q (err=%v)", jid, j.ResourceID, err)
		}
	}
}

func TestPendingTrackFailedRemovedAndAlreadyDownloaded(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	proc := &recordProcessor{dir: t.TempDir(), tracks: []string{"501"}}
	m, _ := newRecordManager(t, proc, config.Default())
	m.SetCatalog(&trackStubCatalog{songs: map[string]string{"501": "alb_done"}})

	// 1. Removed pending add -> status=removed.
	delSub := m.SubmitBatch(ctx, []string{"song|us|999"}, nil)
	delPID := delSub.Results[0].PendingID
	if err := m.DeletePending(ctx, delPID); err != nil {
		t.Fatalf("DeletePending: %v", err)
	}
	st, err := m.GetPendingStatus(ctx, delPID)
	if err != nil || st.Status != domain.PendingStatusRemoved {
		t.Fatalf("removed status = %+v (err=%v), want removed", st, err)
	}

	// 2. Non-retryable catalog failure -> status=failed.
	failSub := m.SubmitBatch(ctx, []string{"song|us|404"}, nil)
	failPID := failSub.Results[0].PendingID
	m.resolvePending(ctx)
	st, err = m.GetPendingStatus(ctx, failPID)
	if err != nil || st.Status != domain.PendingStatusFailed || st.Error == "" {
		t.Fatalf("failed status = %+v (err=%v), want failed with error", st, err)
	}

	// 3. Already-downloaded song -> status=completed, already_downloaded=true.
	now := time.Now().UTC()
	if _, err := m.store.AddAlbum(ctx, db.AlbumAdd{ID: "alb_done", WantedAll: true, Source: domain.SourceManual, Now: now}); err != nil {
		t.Fatal(err)
	}
	if err := m.store.ApplyAlbumRead(ctx, db.AlbumRead{
		Album:  domain.Album{ID: "alb_done", Name: "Done", ReleaseTrackCount: 1},
		Tracks: []domain.Track{{SongID: "501", TrackNumber: 1, SongNumber: 1, Name: "Done Track"}},
		Now:    now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := m.store.MarkFileDone(ctx, domain.FileKey{
		OwnerKind: domain.ResourceAlbum, OwnerID: "alb_done", SongID: "501", Slot: domain.SlotMain,
	}, db.FileOutcome{Path: "/tmp/done.m4a", Codec: "alac", FileSize: 100, Now: now}); err != nil {
		t.Fatal(err)
	}
	doneRow, err := m.AddPending(ctx, domain.PendingAdd{Kind: domain.PendingSong, CatalogID: "501", Source: domain.SourceManual})
	if err != nil {
		t.Fatal(err)
	}
	m.resolvePending(ctx)
	st, err = m.GetPendingStatus(ctx, doneRow.ID)
	if err != nil || st.Status != domain.PendingStatusCompleted || !st.AlreadyDownloaded || len(st.JobIDs) != 0 {
		t.Fatalf("already_downloaded status = %+v (err=%v), want completed + already_downloaded", st, err)
	}

	// 4. Unknown ID returns db.ErrPendingNotFound.
	if _, err := m.GetPendingStatus(ctx, 999999); !errors.Is(err, db.ErrPendingNotFound) {
		t.Fatalf("unknown pending id err = %v, want db.ErrPendingNotFound", err)
	}
}

func TestPendingTrackArtistStaysQueuedForPickerUntilAllAlbumsScheduled(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	proc := &recordProcessor{dir: t.TempDir(), tracks: []string{"1"}}
	m, _ := newRecordManager(t, proc, config.Default())
	m.capacity = 1
	m.SetCatalog(&trackStubCatalog{
		artists: map[string][]string{"art3": {"art3_a1", "art3_a2", "art3_a3"}},
	})

	sub := m.SubmitBatch(ctx, []string{"artist|us|art3"}, nil)
	if sub.Accepted != 1 || sub.Results[0].PendingID <= 0 {
		t.Fatalf("artist submit = %+v", sub)
	}
	pid := sub.Results[0].PendingID

	// Resolve while capacity=1 and workers not started: 1 album gets a job, 2 stay waiting.
	m.resolvePending(ctx)
	mid, err := m.GetPendingStatus(ctx, pid)
	if err != nil {
		t.Fatalf("GetPendingStatus(mid): %v", err)
	}
	if mid.Status != domain.PendingStatusQueuedForPicker || len(mid.JobIDs) != 1 {
		t.Fatalf("partial artist status = %+v, want queued_for_picker with 1 known job_id", mid)
	}

	// Start workers so picker schedules alb2 and alb3 after each finishes.
	m.Start(ctx)
	t.Cleanup(func() { _ = m.Shutdown(context.Background()) })

	final := waitPendingStatus(t, m, pid, domain.PendingStatusJobCreated)
	if len(final.JobIDs) != 3 {
		t.Fatalf("final artist status = %+v, want all 3 job_ids", final)
	}
}

func TestPendingTrackDeletedRecordReaddedWithOtherSongDoesNotBind(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	proc := &recordProcessor{dir: t.TempDir(), tracks: []string{"101", "102"}}
	m, _ := newRecordManager(t, proc, config.Default())
	m.capacity = 1
	m.SetCatalog(&trackStubCatalog{songs: map[string]string{"101": "alb_readd"}})

	// Fill capacity so song 101 enters queued_for_picker on alb_readd.
	blocker := m.SubmitBatch(ctx, []string{"album|us|alb_blk"}, nil)
	blockerJob := blocker.Results[0].Job.ID

	sub := m.SubmitBatch(ctx, []string{"song|us|101"}, nil)
	pid := sub.Results[0].PendingID
	m.resolvePending(ctx)
	st, err := m.GetPendingStatus(ctx, pid)
	if err != nil || st.Status != domain.PendingStatusQueuedForPicker {
		t.Fatalf("before delete status = %+v (err=%v), want queued_for_picker", st, err)
	}

	// Delete alb_readd -> old pending_id must transition to removed and clear its watch.
	if err := m.DeleteRecord(ctx, domain.ResourceAlbum, "alb_readd"); err != nil {
		t.Fatalf("DeleteRecord: %v", err)
	}
	st, err = m.GetPendingStatus(ctx, pid)
	if err != nil || st.Status != domain.PendingStatusRemoved {
		t.Fatalf("after DeleteRecord status = %+v (err=%v), want removed", st, err)
	}

	// Free queue capacity and add song 102 on alb_readd -> creates a new job.
	if err := m.Cancel(ctx, blockerJob); err != nil {
		t.Fatalf("Cancel blocker: %v", err)
	}
	other := m.SubmitBatch(ctx, []string{"song|us|102|alb_readd"}, nil)
	if other.Accepted != 1 || other.Results[0].Job == nil {
		t.Fatalf("re-add song 102 = %+v, want new job", other)
	}

	// Old pending_id for song 101 must STILL be removed with zero job_ids!
	st, err = m.GetPendingStatus(ctx, pid)
	if err != nil || st.Status != domain.PendingStatusRemoved || len(st.JobIDs) != 0 {
		t.Fatalf("after re-add status = %+v (err=%v), want removed with no job_ids", st, err)
	}
}

func TestPendingTrackResetCoversDoesNotBindWaitingPendingSong(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	proc := &recordProcessor{dir: t.TempDir(), tracks: []string{"101"}}
	m, _ := newRecordManager(t, proc, config.Default())
	m.capacity = 1
	m.SetCatalog(&trackStubCatalog{songs: map[string]string{"101": "alb_cov"}})

	// Fill capacity so song 101 resolves into queued_for_picker on alb_cov.
	blocker := m.SubmitBatch(ctx, []string{"album|us|alb_blk2"}, nil)
	blockerJob := blocker.Results[0].Job.ID

	sub := m.SubmitBatch(ctx, []string{"song|us|101"}, nil)
	pid := sub.Results[0].PendingID
	m.resolvePending(ctx)
	st, err := m.GetPendingStatus(ctx, pid)
	if err != nil || st.Status != domain.PendingStatusQueuedForPicker {
		t.Fatalf("initial status = %+v (err=%v), want queued_for_picker", st, err)
	}

	// Free the queue slot (without starting picker) and trigger ResetCovers on alb_cov.
	if err := m.Cancel(ctx, blockerJob); err != nil {
		t.Fatalf("Cancel blocker: %v", err)
	}
	covRes, err := m.Reset(ctx, ResetRequest{Kind: domain.ResourceAlbum, ID: "alb_cov", What: ResetCovers})
	if err != nil || covRes.Run == nil {
		t.Fatalf("ResetCovers = %+v (err=%v), want cover reset run", covRes, err)
	}

	// Pending song 101 MUST stay queued_for_picker and MUST NOT bind the covers run!
	st, err = m.GetPendingStatus(ctx, pid)
	if err != nil || st.Status != domain.PendingStatusQueuedForPicker || len(st.JobIDs) != 0 {
		t.Fatalf("status during ResetCovers = %+v (err=%v), want queued_for_picker with 0 job_ids (must not bind %s)", st, err, covRes.Run.ID)
	}
}

type blockingSongCatalog struct {
	entered chan struct{}
	release chan struct{}
	albumID string
}

func (c *blockingSongCatalog) AccountStorefront(context.Context) (string, error) { return "us", nil }
func (c *blockingSongCatalog) SongAlbumID(ctx context.Context, _, _ string) (string, error) {
	select {
	case c.entered <- struct{}{}:
	default:
	}
	select {
	case <-c.release:
		return c.albumID, nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}
func (c *blockingSongCatalog) ArtistAlbumIDs(context.Context, string, string, string) ([]string, error) {
	return nil, nil
}

func TestPendingTrackDeleteDuringBlockedCatalogReadCreatesNoJobAndStaysRemoved(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	proc := &recordProcessor{dir: t.TempDir(), tracks: []string{"777"}}
	m, _ := newRecordManager(t, proc, config.Default())

	cat := &blockingSongCatalog{
		entered: make(chan struct{}, 1),
		release: make(chan struct{}),
		albumID: "alb_ghost",
	}
	m.SetCatalog(cat)

	sub := m.SubmitBatch(ctx, []string{"song|us|777"}, nil)
	pid := sub.Results[0].PendingID

	done := make(chan struct{})
	go func() {
		defer close(done)
		m.resolvePending(ctx)
	}()

	select {
	case <-cat.entered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for SongAlbumID to be entered")
	}

	// Delete the pending add while SongAlbumID is in flight.
	if err := m.DeletePending(ctx, pid); err != nil {
		t.Fatalf("DeletePending: %v", err)
	}
	st, err := m.GetPendingStatus(ctx, pid)
	if err != nil || st.Status != domain.PendingStatusRemoved {
		t.Fatalf("status right after delete = %+v (err=%v), want removed", st, err)
	}

	// Unblock SongAlbumID and let resolvePending finish.
	close(cat.release)
	<-done

	// Status must stay removed, and neither alb_ghost nor any job may be created!
	st, err = m.GetPendingStatus(ctx, pid)
	if err != nil || st.Status != domain.PendingStatusRemoved || len(st.JobIDs) != 0 {
		t.Fatalf("status after unblocked resolve = %+v (err=%v), want removed with no job_ids", st, err)
	}
	if _, err := m.store.GetAlbum(ctx, "alb_ghost"); !errors.Is(err, db.ErrRecordNotFound) {
		t.Fatalf("alb_ghost should not exist after deleted pending add, got err=%v", err)
	}
	jobs, _, err := m.store.ListJobs(ctx, db.JobListFilter{Limit: 10})
	if err != nil || len(jobs) != 0 {
		t.Fatalf("expected 0 jobs created for deleted pending add, got %d (err=%v)", len(jobs), err)
	}
}

func TestPendingTrackHistoryEvictionDeduplicatesAndClearQueueCleansWatches(t *testing.T) {
	t.Parallel()
	// 1. Repeated terminal transitions on the same ID must NOT inflate history
	// or prematurely evict a freshly completed entry.
	tr := newPendingTracker()
	for range maxTrackedPendingHistory + 200 {
		row := domain.PendingAdd{ID: 1, Kind: domain.PendingSong, CatalogID: "s1"}
		tr.markPending(row)
		tr.markFailed(row, "transient")
	}
	fresh := domain.PendingAdd{ID: 2, Kind: domain.PendingSong, CatalogID: "s2"}
	tr.markPending(fresh)
	tr.finishResolve(fresh, pendingResolveResult{jobIDs: []string{"job_fresh"}}, false)
	if tr.history.Len() != 2 {
		t.Fatalf("history len = %d, want 2 deduplicated entries", tr.history.Len())
	}
	st, _, ok := tr.snapshot(2)
	if !ok || st.Status != domain.PendingStatusJobCreated || len(st.JobIDs) != 1 || st.JobIDs[0] != "job_fresh" {
		t.Fatalf("fresh entry 2 prematurely evicted or corrupted: ok=%v st=%+v", ok, st)
	}

	// Eviction caps total terminal entries at maxTrackedPendingHistory.
	for id := int64(10); id < int64(10+maxTrackedPendingHistory+50); id++ {
		tr.markRemoved(id)
	}
	if tr.history.Len() != maxTrackedPendingHistory || len(tr.entries) != maxTrackedPendingHistory {
		t.Fatalf("bounded eviction mismatch: history=%d entries=%d, want %d", tr.history.Len(), len(tr.entries), maxTrackedPendingHistory)
	}
	if _, _, stillThere := tr.snapshot(2); stillThere {
		t.Fatal("oldest terminal entry 2 should have been evicted once > 4096 newer entries settled")
	}

	// 2. ClearQueue clears waitingByRecord entries with zero leaks.
	ctx := context.Background()
	proc := &recordProcessor{dir: t.TempDir(), tracks: []string{"901"}}
	m, _ := newRecordManager(t, proc, config.Default())
	m.capacity = 1
	m.SetCatalog(&trackStubCatalog{songs: map[string]string{"901": "alb_cq"}})
	m.SubmitBatch(ctx, []string{"album|us|alb_cq_blk"}, nil)
	sub := m.SubmitBatch(ctx, []string{"song|us|901"}, nil)
	pid := sub.Results[0].PendingID
	m.resolvePending(ctx)

	m.pendingTrack.mu.Lock()
	beforeWatches := len(m.pendingTrack.waitingByRecord)
	m.pendingTrack.mu.Unlock()
	if beforeWatches == 0 {
		t.Fatal("expected waitingByRecord to contain alb_cq before ClearQueue")
	}

	if _, err := m.ClearQueue(ctx, ClearQueueRequest{}); err != nil {
		t.Fatalf("ClearQueue: %v", err)
	}
	m.pendingTrack.mu.Lock()
	afterWatches := len(m.pendingTrack.waitingByRecord)
	m.pendingTrack.mu.Unlock()
	if afterWatches != 0 {
		t.Fatalf("ClearQueue leaked %d waitingByRecord entries", afterWatches)
	}
	got, err := m.GetPendingStatus(ctx, pid)
	if err != nil || got.Status != domain.PendingStatusRemoved {
		t.Fatalf("after ClearQueue status = %+v (err=%v), want removed", got, err)
	}

	// 3. Repeated record deletions must not retain unbounded per-key metadata.
	for i := range 10000 {
		tr.onRecordDeleted(recordKey{kind: domain.ResourceAlbum, id: fmt.Sprintf("del_%d", i)})
	}
	if len(tr.waitingByRecord) != 0 {
		t.Fatalf("waitingByRecord grew to %d after deletions, want 0", len(tr.waitingByRecord))
	}
}

type blockingArtistCatalog struct {
	entered chan struct{}
	release chan struct{}
	albums  []string
}

func (c *blockingArtistCatalog) AccountStorefront(context.Context) (string, error) { return "us", nil }
func (c *blockingArtistCatalog) SongAlbumID(context.Context, string, string) (string, error) {
	return "", nil
}
func (c *blockingArtistCatalog) ArtistAlbumIDs(ctx context.Context, _, _, _ string) ([]string, error) {
	select {
	case c.entered <- struct{}{}:
	default:
	}
	select {
	case <-c.release:
		return c.albums, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestPendingTrackDuplicateArtistSubmitDuringResolvePreservesAllAlbums(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	albums := make([]string, 12)
	for i := range albums {
		albums[i] = fmt.Sprintf("dup_art_alb_%02d", i)
	}
	proc := &recordProcessor{dir: t.TempDir(), tracks: []string{"1"}}
	m, _ := newRecordManager(t, proc, config.Default())
	m.capacity = 2

	cat := &blockingArtistCatalog{
		entered: make(chan struct{}, 1),
		release: make(chan struct{}),
		albums:  albums,
	}
	m.SetCatalog(cat)

	// 1. First submit starts resolving artist with 12 albums (capacity=2 -> 2 queued + 10 waiting).
	first := m.SubmitBatch(ctx, []string{"artist|us|art_dup"}, nil)
	if first.Accepted != 1 || first.Results[0].PendingID <= 0 {
		t.Fatalf("first artist submit = %+v", first)
	}
	pid := first.Results[0].PendingID

	// Pre-register a watch on album 0 while status is resolving, simulating partial
	// progress during in-flight resolution when a duplicate submit arrives.
	m.pendingTrack.watchRecord(pid, recordKey{domain.ResourceAlbum, albums[0]}, "", "")

	// 2. Duplicate submit of the SAME artist while resolving reuses pid and MUST NOT wipe watches!
	dup := m.SubmitBatch(ctx, []string{"artist|us|art_dup"}, nil)
	if dup.Accepted != 1 || dup.Results[0].PendingID != pid {
		t.Fatalf("duplicate artist submit = %+v, want reused pending_id %d", dup, pid)
	}
	_, waitingAfterDup, ok := m.pendingTrack.snapshot(pid)
	if !ok || len(waitingAfterDup) != 1 {
		t.Fatalf("duplicate submit wiped in-flight watch: ok=%v waiting=%+v", ok, waitingAfterDup)
	}

	// 3. Also exercise concurrent duplicate submit right while ArtistAlbumIDs is in flight.
	done := make(chan struct{})
	go func() {
		defer close(done)
		m.resolvePending(ctx)
	}()
	select {
	case <-cat.entered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for ArtistAlbumIDs")
	}
	dup2 := m.SubmitBatch(ctx, []string{"artist|us|art_dup"}, nil)
	if dup2.Results[0].PendingID != pid {
		t.Fatalf("concurrent dup submit pending_id = %d, want %d", dup2.Results[0].PendingID, pid)
	}
	close(cat.release)
	<-done

	// Start workers so picker schedules all remaining albums to completion.
	m.Start(ctx)
	t.Cleanup(func() { _ = m.Shutdown(context.Background()) })

	final := waitPendingStatus(t, m, pid, domain.PendingStatusJobCreated)
	if len(final.JobIDs) != 12 {
		t.Fatalf("final job_ids count = %d (%v), want all 12 albums without drops", len(final.JobIDs), final.JobIDs)
	}
}

func TestPendingTrackAddActiveNotWidenedChecksPlannedSongScope(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	hold := make(chan struct{})
	var closeHold sync.Once
	releaseHold := func() { closeHold.Do(func() { close(hold) }) }
	planned := make(chan struct{}, 2)
	proc := &recordProcessor{
		dir:    t.TempDir(),
		tracks: []string{"101", "102"},
		outcome: func(s PlannedSlot) error {
			if s.FileKey.SongID == "101" {
				select {
				case planned <- struct{}{}:
				default:
				}
				<-hold
			}
			return nil
		},
	}
	m, _ := newRecordManager(t, proc, config.Default())
	cat := &blockingSongCatalog{
		entered: make(chan struct{}, 1),
		release: make(chan struct{}),
		albumID: "alb_scope",
	}
	m.SetCatalog(cat)
	m.Start(ctx)
	t.Cleanup(func() {
		releaseHold()
		select {
		case <-cat.release:
		default:
			close(cat.release)
		}
		_ = m.Shutdown(context.Background())
	})

	// 1. Submit bare song 102 first -> enters pending_adds and blocks in SongAlbumID.
	pendSub := m.SubmitBatch(ctx, []string{"song|us|102"}, nil)
	if pendSub.Accepted != 1 || pendSub.Results[0].PendingID <= 0 {
		t.Fatalf("pending song 102 submit = %+v", pendSub)
	}
	pid := pendSub.Results[0].PendingID
	select {
	case <-cat.entered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for SongAlbumID(102)")
	}

	// 2. Submit track 101 on alb_scope -> jobA starts and plans ONLY track 101.
	first := m.SubmitBatch(ctx, []string{"song|us|101|alb_scope"}, nil)
	if first.Accepted != 1 || first.Results[0].Job == nil {
		t.Fatalf("track 101 submit = %+v", first)
	}
	jobA := first.Results[0].Job.ID
	select {
	case <-planned:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for jobA to plan track 101")
	}

	// 3. Submit song 102 via album-track link -> widens alb_scope BEFORE pending 102 commits,
	// so when pending 102 commits it hits AddActive && !widened!
	direct := m.SubmitBatch(ctx, []string{"song|us|102|alb_scope"}, nil)
	if direct.Accepted != 1 {
		t.Fatalf("direct track 102 submit = %+v", direct)
	}

	// 4. Unblock SongAlbumID for pending 102 -> MUST NOT bind jobA (which only planned 101)!
	close(cat.release)
	st := waitPendingStatus(t, m, pid, domain.PendingStatusQueuedForPicker)
	if len(st.JobIDs) != 0 {
		t.Fatalf("pending 102 falsely bound jobA (which only planned 101): %+v", st)
	}

	// 5. Release jobA -> picker queues jobB for song 102 -> pending 102 binds jobB!
	releaseHold()
	done := waitPendingStatus(t, m, pid, domain.PendingStatusJobCreated)
	if len(done.JobIDs) != 1 || done.JobIDs[0] == jobA {
		t.Fatalf("pending 102 final job_ids = %v, want single new job != %s", done.JobIDs, jobA)
	}
}

func TestPendingTrackClearQueueCleansResolvedPartialAlbumOverflowWatch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Now().UTC()
	proc := &recordProcessor{dir: t.TempDir(), tracks: []string{"101", "102"}}
	m, _ := newRecordManager(t, proc, config.Default())
	m.capacity = 1

	// Seed an ALREADY-RESOLVED album with track 101 done (not returned by ListOverflowQueuedRecords).
	if _, err := m.store.AddAlbum(ctx, db.AlbumAdd{ID: "alb_partial", SongIDs: []string{"101"}, Source: domain.SourceManual, Now: now}); err != nil {
		t.Fatal(err)
	}
	if err := m.store.ApplyAlbumRead(ctx, db.AlbumRead{
		Album: domain.Album{ID: "alb_partial", Name: "Partial", ReleaseTrackCount: 2},
		Tracks: []domain.Track{
			{SongID: "101", TrackNumber: 1, SongNumber: 1, Name: "Track 101"},
			{SongID: "102", TrackNumber: 2, SongNumber: 2, Name: "Track 102"},
		},
		Now: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := m.store.MarkFileDone(ctx, domain.FileKey{
		OwnerKind: domain.ResourceAlbum, OwnerID: "alb_partial", SongID: "101", Slot: domain.SlotMain,
	}, db.FileOutcome{Path: "/tmp/t101.m4a", Codec: "alac", FileSize: 100, Now: now}); err != nil {
		t.Fatal(err)
	}

	// Fill capacity=1 so widening alb_partial via artist pending add enters queued_for_picker.
	m.SubmitBatch(ctx, []string{"album|us|alb_full_blk"}, nil)
	m.SetCatalog(&trackStubCatalog{artists: map[string][]string{"art_partial": {"alb_partial"}}})
	sub := m.SubmitBatch(ctx, []string{"artist|us|art_partial"}, nil)
	pid := sub.Results[0].PendingID
	m.resolvePending(ctx)

	st, err := m.GetPendingStatus(ctx, pid)
	if err != nil || st.Status != domain.PendingStatusQueuedForPicker {
		t.Fatalf("before ClearQueue status = %+v (err=%v), want queued_for_picker", st, err)
	}

	// ClearQueue must pause alb_partial (preserving done track 101) AND clear its watch!
	res, err := m.ClearQueue(ctx, ClearQueueRequest{})
	if err != nil {
		t.Fatalf("ClearQueue: %v", err)
	}
	if res.PausedRecords < 1 {
		t.Fatalf("ClearQueue result = %+v, want PausedRecords >= 1 for alb_partial", res)
	}
	m.pendingTrack.mu.Lock()
	leaked := len(m.pendingTrack.waitingByRecord)
	m.pendingTrack.mu.Unlock()
	if leaked != 0 {
		t.Fatalf("ClearQueue leaked %d waitingByRecord entries for resolved partial album", leaked)
	}
	after, err := m.GetPendingStatus(ctx, pid)
	if err != nil || after.Status != domain.PendingStatusFailed {
		t.Fatalf("after ClearQueue status = %+v (err=%v), want failed (record is paused)", after, err)
	}
}

func TestPendingTrackArtistSolePausedAlbumReportsFailedNotCompleted(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Now().UTC()
	proc := &recordProcessor{dir: t.TempDir(), tracks: []string{"1"}}
	m, _ := newRecordManager(t, proc, config.Default())

	// Pre-seed sole album already paused by the user.
	paused := true
	if _, err := m.store.AddAlbum(ctx, db.AlbumAdd{ID: "alb_paused_only", WantedAll: true, Paused: &paused, Source: domain.SourceManual, Now: now}); err != nil {
		t.Fatal(err)
	}

	m.SetCatalog(&trackStubCatalog{artists: map[string][]string{"art_paused": {"alb_paused_only"}}})
	sub := m.SubmitBatch(ctx, []string{"artist|us|art_paused"}, nil)
	pid := sub.Results[0].PendingID
	m.resolvePending(ctx)

	st, err := m.GetPendingStatus(ctx, pid)
	if err != nil {
		t.Fatalf("GetPendingStatus: %v", err)
	}
	if st.Status != domain.PendingStatusFailed || st.Error == "" {
		t.Fatalf("artist with sole paused album status = %+v, want failed with paused reason (not completed)", st)
	}
}

func TestPendingTrackAddPendingSerializedWithResolveCompletion(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	proc := &recordProcessor{dir: t.TempDir(), tracks: []string{"1"}}
	m, _ := newRecordManager(t, proc, config.Default())
	m.capacity = 2

	albums := make([]string, 12)
	for i := range albums {
		albums[i] = fmt.Sprintf("alb_coord_%02d", i)
	}
	m.SetCatalog(&trackStubCatalog{artists: map[string][]string{"art_coord": albums}})

	firstRow, err := m.AddPending(ctx, domain.PendingAdd{
		Kind:      domain.PendingArtist,
		CatalogID: "art_coord",
		Source:    domain.SourceManual,
	})
	if err != nil {
		t.Fatalf("first AddPending: %v", err)
	}
	res, err := m.resolveRow(ctx, &firstRow, nil)
	if err != nil {
		t.Fatalf("resolveRow: %v", err)
	}

	// Simulate resolveOne holding coordMu for CompletePending + finishResolve
	// while a duplicate AddPending races concurrently. Because AddPending wraps
	// store.AddPending + markPending under coordMu, it must wait until
	// CompletePending deletes firstRow, insert a fresh AUTOINCREMENT id, and
	// never overwrite firstRow's jobs/watches back to resolving.
	m.coordMu.Lock()
	type addRes struct {
		row domain.PendingAdd
		err error
	}
	started := make(chan struct{})
	addedCh := make(chan addRes, 1)
	go func() {
		close(started)
		r, aerr := m.AddPending(ctx, domain.PendingAdd{
			Kind:      domain.PendingArtist,
			CatalogID: "art_coord",
			Source:    domain.SourceManual,
		})
		addedCh <- addRes{row: r, err: aerr}
	}()
	<-started
	select {
	case early := <-addedCh:
		m.coordMu.Unlock()
		t.Fatalf("AddPending completed without waiting for coordMu (got id=%d, err=%v)", early.row.ID, early.err)
	case <-time.After(25 * time.Millisecond):
	}

	remaining, cerr := m.store.CompletePending(ctx, firstRow)
	if cerr != nil || remaining {
		m.coordMu.Unlock()
		t.Fatalf("CompletePending = (remaining=%v, err=%v), want (false, nil)", remaining, cerr)
	}
	m.pendingTrack.finishResolve(firstRow, res, remaining)
	m.coordMu.Unlock()

	var second addRes
	select {
	case second = <-addedCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for concurrent AddPending after coordMu release")
	}
	if second.err != nil {
		t.Fatalf("concurrent AddPending: %v", second.err)
	}
	if second.row.ID == firstRow.ID {
		t.Fatalf("concurrent AddPending reused completed pending_id %d; DB write was not serialized with CompletePending under coordMu", firstRow.ID)
	}

	// Verify firstRow retained all 2 jobs + 10 waiting watches and stayed queued_for_picker.
	checkFirst := func(label string) {
		t.Helper()
		st, gerr := m.GetPendingStatus(ctx, firstRow.ID)
		if gerr != nil {
			t.Fatalf("%s: GetPendingStatus(%d): %v", label, firstRow.ID, gerr)
		}
		if st.Status != domain.PendingStatusQueuedForPicker || len(st.JobIDs) != 2 {
			t.Fatalf("%s: status = %+v, want queued_for_picker with 2 job_ids", label, st)
		}
		m.pendingTrack.mu.Lock()
		waitCount := len(m.pendingTrack.entries[firstRow.ID].waiting)
		m.pendingTrack.mu.Unlock()
		if waitCount != 10 {
			t.Fatalf("%s: waiting watches = %d, want 10", label, waitCount)
		}
	}
	checkFirst("after concurrent AddPending")

	// Defense in depth: even a direct late markPending call for an already
	// progressed entry must never regress it to resolving or clear watches.
	m.pendingTrack.markPending(firstRow)
	checkFirst("after direct late markPending")

	// Re-arming a failed row via AddPending must still legitimately transition
	// failed -> resolving.
	failRow, err := m.AddPending(ctx, domain.PendingAdd{
		Kind:      domain.PendingArtist,
		CatalogID: "art_missing",
		Source:    domain.SourceManual,
	})
	if err != nil {
		t.Fatalf("AddPending(art_missing): %v", err)
	}
	m.resolvePending(ctx)
	failedSt, err := m.GetPendingStatus(ctx, failRow.ID)
	if err != nil || failedSt.Status != domain.PendingStatusFailed {
		t.Fatalf("before re-arm status = %+v (err=%v), want failed", failedSt, err)
	}
	rearmed, err := m.AddPending(ctx, domain.PendingAdd{
		Kind:      domain.PendingArtist,
		CatalogID: "art_missing",
		Source:    domain.SourceManual,
	})
	if err != nil || rearmed.ID != failRow.ID {
		t.Fatalf("re-arm AddPending = (%+v, %v), want same id %d", rearmed, err, failRow.ID)
	}
	rearmedSt, err := m.GetPendingStatus(ctx, failRow.ID)
	if err != nil || rearmedSt.Status != domain.PendingStatusResolving {
		t.Fatalf("after re-arm status = %+v (err=%v), want resolving", rearmedSt, err)
	}
}

func TestPendingTrackWholeAlbumActiveRunUnionNotDoubleCounted(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	hold102 := make(chan struct{})
	var closeHold sync.Once
	releaseHold := func() { closeHold.Do(func() { close(hold102) }) }
	on102Started := make(chan struct{}, 1)

	proc := &recordProcessor{
		dir:    t.TempDir(),
		tracks: []string{"101", "102", "103"},
		outcome: func(s PlannedSlot) error {
			if s.FileKey.SongID == "102" {
				select {
				case on102Started <- struct{}{}:
				default:
				}
				<-hold102
			}
			return nil
		},
	}
	m, store := newRecordManager(t, proc, config.Default())
	m.SetCatalog(&trackStubCatalog{
		artists: map[string][]string{"art_union": {"alb_union"}},
	})

	// 1. Queue jobA for ONLY tracks 101 and 102 (omitting 103) before workers start,
	// so jobA plans exactly [101, 102].
	first := m.SubmitBatch(ctx, []string{"song|us|101|alb_union", "song|us|102|alb_union"}, nil)
	if first.Accepted != 2 || first.Results[0].Job == nil {
		t.Fatalf("initial submit = %+v", first)
	}
	jobA := first.Results[0].Job.ID

	m.Start(ctx)
	t.Cleanup(func() {
		releaseHold()
		_ = m.Shutdown(context.Background())
	})

	// Wait until 102 is actively blocked inside jobA AND 101 has already become
	// AudioDone (TracksDone == 1) while jobA is still running.
	select {
	case <-on102Started:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for jobA to start track 102")
	}
	testwait.Until(t, 3*time.Second, "track 101 marked done while jobA holds 102", func() int {
		alb, err := store.GetAlbum(ctx, "alb_union")
		if err != nil {
			return -1
		}
		return alb.TracksDone
	}, func(done int) bool { return done == 1 })

	// 2. Widen alb_union directly to WantedAll (adds track 103 as wanted, NOT in jobA's plan).
	// Now TracksWanted=3, TracksDone=1, and jobA planned 2 songs (101, 102):
	// len(planned)+TracksDone = 2+1 = 3 would falsely look covered if 101 were double-counted,
	// whereas the song-ID union {101, 102} ∪ {101} = {101, 102} is missing 103!
	widen := m.SubmitBatch(ctx, []string{"album|us|alb_union"}, nil)
	if widen.Accepted != 1 {
		t.Fatalf("widen album submit = %+v", widen)
	}
	alb, err := store.GetAlbum(ctx, "alb_union")
	if err != nil || !alb.WantedAll || alb.TracksWanted != 3 || alb.TracksDone != 1 {
		t.Fatalf("album before artist pending = %+v (err=%v), want WantedAll=true TracksWanted=3 TracksDone=1", alb, err)
	}

	// 3. Submit artist pending add for alb_union (hits AddActive && !widened).
	// Must NOT bind jobA because track 103 is neither done nor in jobA's plan!
	artSub := m.SubmitBatch(ctx, []string{"artist|us|art_union"}, nil)
	if artSub.Accepted != 1 || artSub.Results[0].PendingID <= 0 {
		t.Fatalf("artist submit = %+v", artSub)
	}
	pid := artSub.Results[0].PendingID

	st := waitPendingStatus(t, m, pid, domain.PendingStatusQueuedForPicker)
	if len(st.JobIDs) != 0 {
		t.Fatalf("artist pending falsely bound jobA (double-counting done planned track 101): %+v", st)
	}

	// Also verify the positive case directly: if a plan covers [102, 103] while
	// 101 is done, the union {101, 102, 103} DOES cover all 3 wanted tracks.
	m.coordMu.Lock()
	fullCover := m.runningPlanCoversAlbumLocked(ctx, "alb_union", alb, Plan{
		Scope:   ScopeAudio,
		Planned: true,
		Slots: []PlannedSlot{
			{FileKey: domain.FileKey{SongID: "102", Slot: domain.SlotMain}},
			{FileKey: domain.FileKey{SongID: "103", Slot: domain.SlotMain}},
		},
	})
	m.coordMu.Unlock()
	if !fullCover {
		t.Fatal("runningPlanCoversAlbumLocked = false for {done:101} ∪ {planned:102,103}, want true")
	}

	// 4. Release jobA -> picker queues jobB for track 103 -> artist pending binds jobB!
	releaseHold()
	final := waitPendingStatus(t, m, pid, domain.PendingStatusJobCreated)
	if len(final.JobIDs) != 1 || final.JobIDs[0] == jobA {
		t.Fatalf("artist pending final job_ids = %v, want single new job != %s", final.JobIDs, jobA)
	}
}

type multiShelfStubCatalog struct {
	trackStubCatalog
	gotInclude string
	mvs        map[string][]string
}

func (c *multiShelfStubCatalog) ArtistAlbumIDs(_ context.Context, _, artistID, include string) ([]string, error) {
	c.gotInclude = include
	return c.artists[artistID], nil
}

func (c *multiShelfStubCatalog) ArtistMusicVideoIDs(_ context.Context, _, artistID string) ([]string, error) {
	return c.mvs[artistID], nil
}

func TestResolvePendingArtistMultiShelfWithMusicVideos(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m, store := newRecordManager(t, &recordProcessor{dir: t.TempDir(), tracks: []string{"101"}}, config.Default())
	cat := &multiShelfStubCatalog{
		trackStubCatalog: trackStubCatalog{
			artists: map[string][]string{"art_combo": {"alb_combo"}},
		},
		mvs: map[string][]string{"art_combo": {"mv_combo"}},
	}
	m.SetCatalog(cat)

	row, err := m.AddPending(ctx, domain.PendingAdd{
		Kind:      domain.PendingArtist,
		CatalogID: "art_combo",
		Include:   "albums,singles,music_videos",
		Source:    domain.SourceManual,
	})
	if err != nil {
		t.Fatalf("AddPending: %v", err)
	}
	if _, err := m.resolveRow(ctx, &row, nil); err != nil {
		t.Fatalf("resolveRow: %v", err)
	}
	if cat.gotInclude != "albums,singles" {
		t.Fatalf("ArtistAlbumIDs include = %q, want albums,singles", cat.gotInclude)
	}
	if _, err := store.GetAlbum(ctx, "alb_combo"); err != nil {
		t.Fatalf("expected album alb_combo to be added: %v", err)
	}
	if _, err := store.GetMusicVideo(ctx, "mv_combo"); err != nil {
		t.Fatalf("expected music video mv_combo to be added: %v", err)
	}
}

type rawAndMVStubCatalog struct {
	mu           sync.Mutex
	albumsByInc  map[string][]string
	mvs          []string
	gotIncludes  []string
	mvCalls      int
	blockInclude string
	blocked      chan struct{}
	release      chan struct{}
	blockedOnce  sync.Once
}

func (c *rawAndMVStubCatalog) AccountStorefront(context.Context) (string, error) { return "us", nil }

func (c *rawAndMVStubCatalog) SongAlbumID(context.Context, string, string) (string, error) {
	return "", nonRetryableErr{msg: "unused"}
}

func (c *rawAndMVStubCatalog) ArtistAlbumIDs(_ context.Context, _, _, include string) ([]string, error) {
	c.mu.Lock()
	c.gotIncludes = append(c.gotIncludes, include)
	shouldBlock := c.blockInclude != "" && include == c.blockInclude
	c.mu.Unlock()
	if shouldBlock {
		c.blockedOnce.Do(func() { close(c.blocked) })
		<-c.release
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.albumsByInc[include]), nil
}

func (c *rawAndMVStubCatalog) ArtistMusicVideoIDs(context.Context, string, string) ([]string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.mvCalls++
	return slices.Clone(c.mvs), nil
}

func TestResolvePendingArtistRawMergedWithMusicVideosBothOrders(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		first    string
		second   string
		inFlight bool
		blockOn  string
	}{
		{name: "raw-then-albums-mv-queued", first: domain.ArtistIncludeRaw, second: "albums,music_videos"},
		{name: "albums-mv-then-raw-queued", first: "albums,music_videos", second: domain.ArtistIncludeRaw},
		{name: "raw-in-flight-then-albums-mv", first: domain.ArtistIncludeRaw, second: "albums,music_videos", inFlight: true, blockOn: domain.ArtistIncludeRaw},
		{name: "albums-mv-in-flight-then-raw", first: "albums,music_videos", second: domain.ArtistIncludeRaw, inFlight: true, blockOn: domain.ArtistIncludeAlbums},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			m, store := newRecordManager(t, &recordProcessor{dir: t.TempDir(), tracks: []string{"101"}}, config.Default())
			cat := &rawAndMVStubCatalog{
				albumsByInc: map[string][]string{
					domain.ArtistIncludeAlbums: {"alb_std"},
					domain.ArtistIncludeRaw:    {"alb_std", "alb_raw_only"},
				},
				mvs:     []string{"mv_keep"},
				blocked: make(chan struct{}),
				release: make(chan struct{}),
			}
			var closeRelease sync.Once
			release := func() { closeRelease.Do(func() { close(cat.release) }) }
			t.Cleanup(func() {
				release()
				_ = m.Shutdown(context.Background())
			})

			if tc.inFlight {
				cat.blockInclude = tc.blockOn
				m.SetCatalog(cat)
				m.Start(ctx)
				r1 := m.SubmitBatchWith(ctx, []string{"artist|us|900"}, nil, SubmitOptions{ArtistInclude: tc.first})
				if r1.Accepted != 1 {
					t.Fatalf("first submit = %+v", r1)
				}
				select {
				case <-cat.blocked:
				case <-time.After(5 * time.Second):
					t.Fatalf("timed out waiting for %q resolve to start", tc.blockOn)
				}
				r2 := m.SubmitBatchWith(ctx, []string{"artist|us|900"}, nil, SubmitOptions{ArtistInclude: tc.second})
				if r2.Accepted != 1 {
					t.Fatalf("second submit = %+v", r2)
				}
				release()
			} else {
				// Queue both before starting the resolver so SQLite merges them before resolve.
				r1 := m.SubmitBatchWith(ctx, []string{"artist|us|900"}, nil, SubmitOptions{ArtistInclude: tc.first})
				r2 := m.SubmitBatchWith(ctx, []string{"artist|us|900"}, nil, SubmitOptions{ArtistInclude: tc.second})
				if r1.Accepted != 1 || r2.Accepted != 1 {
					t.Fatalf("submits = %+v / %+v", r1, r2)
				}
				rows, err := store.ListPending(ctx, domain.PendingAddPending)
				if err != nil || len(rows) != 1 || rows[0].Include != "raw,music_videos" {
					t.Fatalf("merged pending rows = %+v (err=%v), want single raw,music_videos", rows, err)
				}
				m.SetCatalog(cat)
				m.Start(ctx)
			}

			// Wait until pending table drains completely.
			testwait.Until(t, 10*time.Second, "pending drains", func() int {
				rows, err := store.ListPending(ctx, "")
				if err != nil {
					return -1
				}
				return len(rows)
			}, func(n int) bool { return n == 0 })

			if _, err := store.GetAlbum(ctx, "alb_raw_only"); err != nil {
				t.Fatalf("raw album missing after merge (%s -> %s): %v", tc.first, tc.second, err)
			}
			if _, err := store.GetMusicVideo(ctx, "mv_keep"); err != nil {
				t.Fatalf("music video dropped after merge (%s -> %s): %v", tc.first, tc.second, err)
			}
		})
	}
}

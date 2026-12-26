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
	res := testwait.Until(t, 5*time.Second, fmt.Sprintf("pending %d -> %s", id, want), func() snap {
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

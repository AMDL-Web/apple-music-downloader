package jobs

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"amdl/internal/db"
	"amdl/internal/db/dbtest"
	"amdl/internal/domain"
	"amdl/internal/events"
)

type blockingRecordCleaner struct {
	keyedProcessor
	entered chan struct{}
	release chan struct{}
	called  atomic.Int32
}

func (c *blockingRecordCleaner) CleanupRecordArtifacts(domain.ResourceKind, string) {
	c.called.Add(1)
	select {
	case c.entered <- struct{}{}:
	default:
	}
	<-c.release
}

func TestDeleteRecordCleanupDoesNotBlockInMemoryState(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := dbtest.Open(t)
	cleaner := &blockingRecordCleaner{
		entered: make(chan struct{}, 1),
		release: make(chan struct{}),
	}
	m := NewManager(store, events.NewHub(), cleaner, 2, slog.New(slog.NewTextHandler(io.Discard, nil)))
	m.SetDownloadWindow(func() int { return 4 })

	now := time.Now().UTC()
	if _, err := store.AddAlbum(ctx, db.AlbumAdd{
		ID: "alb_cleanup_block", WantedAll: true, Source: domain.SourceManual, Now: now,
	}); err != nil {
		t.Fatalf("AddAlbum: %v", err)
	}

	var deleteErr error
	deleteDone := make(chan struct{})
	go func() {
		defer close(deleteDone)
		deleteErr = m.DeleteRecord(ctx, domain.ResourceAlbum, "alb_cleanup_block")
	}()
	t.Cleanup(func() {
		select {
		case <-cleaner.release:
		default:
			close(cleaner.release)
		}
		<-deleteDone
	})

	select {
	case <-cleaner.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for CleanupRecordArtifacts to be entered")
	}

	// While DeleteRecord is blocked inside CleanupRecordArtifacts, pure
	// in-memory callers must complete immediately without blocking.
	inMemoryDone := make(chan struct{})
	go func() {
		_ = m.QueueStats()
		_ = m.FinalizeInFlight("job_nonexistent")
		m.slotFinished("job_nonexistent", nil)
		close(inMemoryDone)
	}()

	select {
	case <-inMemoryDone:
	case <-time.After(200 * time.Millisecond):
		t.Fatal("QueueStats, FinalizeInFlight, or slotFinished blocked while DeleteRecord was inside CleanupRecordArtifacts")
	}

	close(cleaner.release)
	<-deleteDone
	if deleteErr != nil {
		t.Fatalf("DeleteRecord: %v", deleteErr)
	}
	if got := cleaner.called.Load(); got != 1 {
		t.Fatalf("CleanupRecordArtifacts called %d times, want 1", got)
	}
}

type blockingRecordDetacher struct {
	keyedProcessor
	tempDir string
	entered chan struct{}
	release chan struct{}
	seq     atomic.Int64
}

func (d *blockingRecordDetacher) ownerDir(kind domain.ResourceKind, id string) string {
	return filepath.Join(d.tempDir, fmt.Sprintf("resume-%s-%s", kind, id))
}

func (d *blockingRecordDetacher) DetachRecordArtifacts(kind domain.ResourceKind, id string) func() {
	src := d.ownerDir(kind, id)
	dst := filepath.Join(d.tempDir, fmt.Sprintf("resume-trash-%d", d.seq.Add(1)))
	if err := os.Rename(src, dst); err != nil {
		return nil
	}
	return func() {
		select {
		case d.entered <- struct{}{}:
		default:
		}
		<-d.release
		_ = os.RemoveAll(dst)
	}
}

// TestDeleteRecordDetachedCleanupPreservesConcurrentReadd guards against the
// race where DeleteRecord releases coordMu before removing the deterministic
// resume directory: a concurrent re-add of the same (kind, id) must succeed
// immediately and keep its newly created resume files when the older deletion's
// lock-free os.RemoveAll runs.
func TestDeleteRecordDetachedCleanupPreservesConcurrentReadd(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := dbtest.Open(t)
	tempDir := t.TempDir()
	detacher := &blockingRecordDetacher{
		tempDir: tempDir,
		entered: make(chan struct{}, 1),
		release: make(chan struct{}),
	}
	m := NewManager(store, events.NewHub(), detacher, 2, slog.New(slog.NewTextHandler(io.Discard, nil)))

	const albumID = "alb_readd_race"
	if _, err := store.AddAlbum(ctx, db.AlbumAdd{
		ID: albumID, WantedAll: true, Source: domain.SourceManual, Now: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("AddAlbum: %v", err)
	}

	ownerDir := detacher.ownerDir(domain.ResourceAlbum, albumID)
	if err := os.MkdirAll(ownerDir, 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	oldCheckpoint := filepath.Join(ownerDir, "old-checkpoint.mp4")
	if err := os.WriteFile(oldCheckpoint, []byte("old-bytes"), 0o600); err != nil {
		t.Fatalf("WriteFile old: %v", err)
	}

	var deleteErr error
	deleteDone := make(chan struct{})
	go func() {
		defer close(deleteDone)
		deleteErr = m.DeleteRecord(ctx, domain.ResourceAlbum, albumID)
	}()
	t.Cleanup(func() {
		select {
		case <-detacher.release:
		default:
			close(detacher.release)
		}
		<-deleteDone
	})

	select {
	case <-detacher.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for detached cleanup closure to start")
	}

	// While the old deletion's os.RemoveAll is paused outside coordMu, re-add
	// the exact same (kind, id) and simulate its new run writing fresh resume
	// checkpoints at the deterministic owner path.
	readdDone := make(chan map[string]AddOutcome, 1)
	readdErrCh := make(chan error, 1)
	go func() {
		out, err := m.AddAlbums(ctx, domain.SourceManual, "us", []string{albumID})
		if err != nil {
			readdErrCh <- err
			return
		}
		readdDone <- out
	}()
	select {
	case err := <-readdErrCh:
		t.Fatalf("concurrent AddAlbums failed: %v", err)
	case out := <-readdDone:
		if out[albumID] != AddQueued {
			t.Fatalf("AddAlbums outcome = %q, want %q", out[albumID], AddQueued)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("concurrent AddAlbums blocked while detached cleanup ran outside coordMu")
	}

	if err := os.MkdirAll(ownerDir, 0o700); err != nil {
		t.Fatalf("MkdirAll new: %v", err)
	}
	newCheckpoint := filepath.Join(ownerDir, "new-checkpoint.mp4")
	if err := os.WriteFile(newCheckpoint, []byte("new-bytes"), 0o600); err != nil {
		t.Fatalf("WriteFile new: %v", err)
	}

	// Let the older deletion finish its lock-free os.RemoveAll.
	close(detacher.release)
	<-deleteDone
	if deleteErr != nil {
		t.Fatalf("DeleteRecord: %v", deleteErr)
	}

	got, err := os.ReadFile(newCheckpoint)
	if err != nil {
		t.Fatalf("new checkpoint deleted by old cleanup: %v", err)
	}
	if string(got) != "new-bytes" {
		t.Fatalf("new checkpoint content = %q, want %q", got, "new-bytes")
	}
	if _, err := os.Stat(oldCheckpoint); !os.IsNotExist(err) {
		t.Fatalf("old checkpoint still present: %v", err)
	}
	entries, err := os.ReadDir(tempDir)
	if err != nil {
		t.Fatalf("ReadDir tempDir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != filepath.Base(ownerDir) {
		t.Fatalf("tempDir entries after cleanup = %v, want only %q", entries, filepath.Base(ownerDir))
	}
}

type slowRecordCleaner struct {
	keyedProcessor
	delay time.Duration
}

func (c *slowRecordCleaner) CleanupRecordArtifacts(domain.ResourceKind, string) {
	if c.delay > 0 {
		time.Sleep(c.delay)
	}
}

// BenchmarkInMemoryStateUnderIOContention measures QueueStats and
// FinalizeInFlight latency while concurrent ClearDownloads (with simulated
// disk cleanup), AddAlbums batches, and active SQLite PublishItemProgress
// writes contend on the store and disk.
func BenchmarkInMemoryStateUnderIOContention(b *testing.B) {
	b.Run("QueueStats", func(b *testing.B) {
		runContendedInMemoryBench(b, func(m *Manager, activeJobID string) {
			_ = m.QueueStats()
		})
	})
	b.Run("FinalizeInFlight", func(b *testing.B) {
		runContendedInMemoryBench(b, func(m *Manager, activeJobID string) {
			_ = m.FinalizeInFlight(activeJobID)
		})
	})
}

func runContendedInMemoryBench(b *testing.B, fn func(m *Manager, activeJobID string)) {
	b.Helper()
	store := dbtest.Open(b)
	cleaner := &slowRecordCleaner{delay: 2 * time.Millisecond}
	m := NewManager(store, events.NewHub(), cleaner, 2, slog.New(slog.NewTextHandler(io.Discard, nil)))
	m.capacity = 10000

	baseCtx := context.Background()
	now := time.Now().UTC()

	// Seed an active job + item for continuous PublishItemProgress SQLite writes.
	activeJob := domain.Job{
		ID:        "job_bench_active",
		Input:     "station|us|bench",
		Type:      "station",
		Status:    domain.JobRunning,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := store.CreateJob(baseCtx, activeJob); err != nil {
		b.Fatalf("CreateJob: %v", err)
	}
	item := domain.JobItem{
		ID:        "item_bench_1",
		JobID:     activeJob.ID,
		AdamID:    "1001",
		Kind:      "song",
		Title:     "Bench Track",
		Status:    domain.ItemDownloading,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := store.CreateItem(baseCtx, item); err != nil {
		b.Fatalf("CreateItem: %v", err)
	}

	// Pre-seed completed album records so ClearDownloads has work immediately.
	seedCompleted := func(prefix string, count int) {
		t := time.Now().UTC()
		for i := range count {
			id := fmt.Sprintf("%s_%d", prefix, i)
			if _, err := store.AddAlbum(baseCtx, db.AlbumAdd{
				ID: id, WantedAll: true, Source: domain.SourceManual, Now: t,
			}); err != nil {
				return
			}
			if err := store.ApplyAlbumRead(baseCtx, db.AlbumRead{
				Album:      domain.Album{ID: id, Name: id, ArtistName: "Bench"},
				Storefront: "us",
				Now:        t,
				Tracks:     []domain.Track{{SongID: "s1", TrackNumber: 1, Name: "T1", Availability: domain.Available}},
			}); err != nil {
				return
			}
			_ = store.MarkFileDone(baseCtx,
				domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: id, SongID: "s1", Slot: domain.SlotMain},
				db.FileOutcome{Path: id + "/s1.m4a", Codec: "alac", Now: t},
			)
		}
	}
	seedCompleted("seed", 64)

	bgCtx, bgCancel := context.WithCancel(baseCtx)
	var wg sync.WaitGroup

	// Writer 1: active SQLite PublishItemProgress writes.
	wg.Add(1)
	go func() {
		defer wg.Done()
		localItem := item
		for i := 0; bgCtx.Err() == nil; i++ {
			localItem.Progress.Download = float64(i%100) / 100
			_ = m.PublishItemProgress(bgCtx, &localItem, func() domain.Event {
				return domain.Event{
					JobID:   activeJob.ID,
					Type:    domain.EventItemProgress,
					Message: "downloading",
				}
			})
		}
	}()

	// Writer 2: ClearDownloads loop re-seeding completed records so disk cleanup runs continuously.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for round := 0; bgCtx.Err() == nil; round++ {
			_, _ = m.ClearDownloads(bgCtx, ClearCompleted)
			if bgCtx.Err() != nil {
				return
			}
			seedCompleted(fmt.Sprintf("clr_%d", round), 32)
		}
	}()

	// Writer 3: AddAlbums batches (library sync path).
	wg.Add(1)
	go func() {
		defer wg.Done()
		for batch := 0; bgCtx.Err() == nil; batch++ {
			ids := []string{
				fmt.Sprintf("sync_%d_a", batch),
				fmt.Sprintf("sync_%d_b", batch),
				fmt.Sprintf("sync_%d_c", batch),
			}
			_, _ = m.AddAlbums(bgCtx, domain.SourceLibrarySync, "us", ids)
		}
	}()

	// Give background writers a moment to engage contention.
	time.Sleep(5 * time.Millisecond)

	const maxSamples = 65536
	samples := make([]int64, 0, min(b.N, maxSamples))
	var maxDur int64

	b.ResetTimer()
	for i := range b.N {
		start := time.Now()
		fn(m, activeJob.ID)
		dur := time.Since(start).Nanoseconds()
		if dur > maxDur {
			maxDur = dur
		}
		if len(samples) < maxSamples {
			samples = append(samples, dur)
		} else {
			samples[i%maxSamples] = dur
		}
	}
	b.StopTimer()

	bgCancel()
	wg.Wait()

	if len(samples) > 0 {
		slices.Sort(samples)
		p99Idx := int(float64(len(samples)-1) * 0.99)
		b.ReportMetric(float64(samples[p99Idx]), "p99-ns/op")
		b.ReportMetric(float64(maxDur), "max-ns/op")
	}
}

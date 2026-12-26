package jobs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"amdl/internal/db"
	"amdl/internal/db/dbtest"
	"amdl/internal/domain"
	"amdl/internal/events"
)

func chaosLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func assertNoStuckRunningSlots(t *testing.T, store *db.Store, kind domain.ResourceKind, id string) {
	t.Helper()
	files, err := store.ListFiles(context.Background(), kind, id)
	if err != nil {
		if errors.Is(err, db.ErrRecordNotFound) {
			return
		}
		t.Fatalf("ListFiles(%s/%s): %v", kind, id, err)
	}
	for _, f := range files {
		if f.AudioState == domain.AudioRunning {
			t.Fatalf("record %s/%s song %s slot %s stuck in AudioRunning", kind, id, f.SongID, f.Slot)
		}
	}
}

func assertManagerQuiescent(t *testing.T, m *Manager, store *db.Store) {
	t.Helper()
	stats := m.QueueStats()
	if stats.Active != 0 || stats.QueueDepth != 0 || stats.RecoveryBacklog != 0 {
		t.Fatalf("manager not quiescent: QueueStats=%+v", stats)
	}
	if m.HasActiveJobs() {
		t.Fatal("HasActiveJobs() = true after drain")
	}
	m.stateMu.Lock()
	cancelsLeft := len(m.cancels)
	finalizingLeft := len(m.finalizing)
	remainingLeft := len(m.remaining)
	pausedSlotsLeft := len(m.pausedSlots)
	m.stateMu.Unlock()
	if cancelsLeft != 0 || finalizingLeft != 0 || remainingLeft != 0 || pausedSlotsLeft != 0 {
		t.Fatalf("leaked in-memory job locks/maps: cancels=%d finalizing=%d remaining=%d pausedSlots=%d",
			cancelsLeft, finalizingLeft, remainingLeft, pausedSlotsLeft)
	}
	active, err := store.ListActiveJobs(context.Background(), true)
	if err != nil {
		t.Fatalf("ListActiveJobs: %v", err)
	}
	if len(active) != 0 {
		t.Fatalf("store still has %d active jobs: %+v", len(active), active)
	}
}

// midDownloadProcessor deterministically executes a 3-track album:
// track 1 completes immediately, track 2 blocks on blockTrack2 until released or
// ctx cancels (simulating a mid-download stream), and track 3 completes once
// reached. Every synchronization point uses channels (zero sleeps).
type midDownloadProcessor struct {
	keyedProcessor
	dir          string
	blockOnRun   atomic.Int32 // block track 2 on run #blockOnRun (1-indexed)
	runCount     atomic.Int32
	track2Paused chan struct{}
	release      chan struct{}
	lastCause    atomic.Value // error
	mu           sync.Mutex
	plannedRuns  [][]string
}

func (p *midDownloadProcessor) ProcessJob(ctx context.Context, job domain.Job, r Reporter) error {
	rr, ok := r.(RecordReporter)
	if !ok || job.ResourceID == "" {
		return nil
	}
	runNum := p.runCount.Add(1)
	now := time.Now().UTC()
	if err := rr.ApplyAlbumRead(ctx, db.AlbumRead{
		Album: domain.Album{
			ID:         job.ResourceID,
			Name:       "Chaos Album " + job.ResourceID,
			ArtistName: "Chaos Artist",
		},
		Storefront: "us",
		Now:        now,
		Tracks: []domain.Track{
			{SongID: "s1", TrackNumber: 1, SongNumber: 1, Name: "Track 1", Availability: domain.Available},
			{SongID: "s2", TrackNumber: 2, SongNumber: 2, Name: "Track 2", Availability: domain.Available},
			{SongID: "s3", TrackNumber: 3, SongNumber: 3, Name: "Track 3", Availability: domain.Available},
		},
	}); err != nil {
		return err
	}
	plan, err := rr.PlanRun(ctx, job)
	if err != nil {
		return err
	}
	songs := make([]string, 0, len(plan.Slots))
	for _, sl := range plan.Slots {
		songs = append(songs, sl.SongID)
	}
	p.mu.Lock()
	p.plannedRuns = append(p.plannedRuns, songs)
	p.mu.Unlock()

	for _, slot := range plan.Slots {
		if err := ctx.Err(); err != nil {
			if c := context.Cause(ctx); c != nil {
				p.lastCause.Store(c)
			}
			return err
		}
		outPath := filepath.Join(p.dir, job.ResourceID+"_"+slot.SongID+".m4a")
		if err := rr.ClaimSlot(ctx, job.ID, slot.FileKey, outPath); err != nil {
			return err
		}
		if slot.SongID == "s2" && runNum == p.blockOnRun.Load() {
			select {
			case p.track2Paused <- struct{}{}:
			default:
			}
			select {
			case <-ctx.Done():
				if c := context.Cause(ctx); c != nil {
					p.lastCause.Store(c)
				}
				return ctx.Err()
			case <-p.release:
			}
		}
		if err := os.WriteFile(outPath, []byte("audio-"+slot.SongID), 0o600); err != nil {
			return err
		}
		if err := rr.SlotDone(ctx, job.ID, slot.FileKey, db.FileOutcome{
			Path:     outPath,
			Codec:    "alac",
			FileSize: int64(len("audio-" + slot.SongID)),
			RunID:    job.ID,
			Now:      time.Now().UTC(),
		}); err != nil {
			return err
		}
	}
	return nil
}

func TestChaosMidDownloadCancelAndShutdownResume(t *testing.T) {
	t.Parallel()

	t.Run("UserCancelMidDownload", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		dir := t.TempDir()
		store := dbtest.OpenWith(t, db.Options{DownloadsDir: dir})
		proc := &midDownloadProcessor{
			dir:          dir,
			track2Paused: make(chan struct{}, 1),
			release:      make(chan struct{}),
		}
		proc.blockOnRun.Store(1)

		m := NewManager(store, events.NewHub(), proc, 2, chaosLogger())
		m.Start(ctx)
		t.Cleanup(func() {
			_ = m.Shutdown(context.Background())
		})

		resp := m.SubmitBatch(ctx, []string{"album|us|alb_cancel_mid"}, nil)
		if resp.Accepted != 1 || resp.Results[0].Job == nil {
			t.Fatalf("SubmitBatch = %+v", resp)
		}
		job1 := resp.Results[0].Job

		select {
		case <-proc.track2Paused:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for track 2 to enter mid-download barrier")
		}

		// Cancel while track 2 is claimed and mid-download.
		if err := m.Cancel(ctx, job1.ID); err != nil {
			t.Fatalf("Cancel: %v", err)
		}
		ended := waitTerminal(t, m, job1.ID)
		if ended.Status != domain.JobCancelled || ended.Error != "paused" {
			t.Fatalf("cancelled run = %+v, want status=cancelled error=paused", ended)
		}
		if cause, _ := proc.lastCause.Load().(error); !errors.Is(cause, ErrPaused) {
			t.Fatalf("processor cancel cause = %v, want ErrPaused", cause)
		}

		// Verify track 1 stayed done, track 2 & 3 returned to pending (never stuck AudioRunning).
		assertNoStuckRunningSlots(t, store, domain.ResourceAlbum, "alb_cancel_mid")
		files, err := store.ListFiles(ctx, domain.ResourceAlbum, "alb_cancel_mid")
		if err != nil {
			t.Fatal(err)
		}
		states := map[string]domain.AudioState{}
		for _, f := range files {
			states[f.SongID] = f.AudioState
		}
		if states["s1"] != domain.AudioDone || states["s2"] != domain.AudioPending || states["s3"] != domain.AudioPending {
			t.Fatalf("slot states after mid-download cancel = %+v, want s1=done s2=pending s3=pending", states)
		}
		assertManagerQuiescent(t, m, store)

		// Resume must plan ONLY tracks 2 and 3 and finish cleanly.
		proc.blockOnRun.Store(0)
		if err := m.Resume(ctx, domain.ResourceAlbum, "alb_cancel_mid"); err != nil {
			t.Fatalf("Resume: %v", err)
		}
		activeID, found, err := store.ActiveRunID(ctx, domain.ResourceAlbum, "alb_cancel_mid")
		if err != nil {
			t.Fatal(err)
		}
		if found {
			job2 := waitTerminal(t, m, activeID)
			if job2.Status != domain.JobCompleted {
				t.Fatalf("resumed job = %+v, want completed", job2)
			}
		} else {
			// May have already finished before ActiveRunID check; verify record state directly.
			alb, err := store.GetAlbum(ctx, "alb_cancel_mid")
			if err != nil || alb.Rollup.State != domain.RecordComplete {
				t.Fatalf("album after resume = (%+v, %v), want complete", alb, err)
			}
		}
		assertManagerQuiescent(t, m, store)
		proc.mu.Lock()
		defer proc.mu.Unlock()
		if len(proc.plannedRuns) != 2 || len(proc.plannedRuns[1]) != 2 || proc.plannedRuns[1][0] != "s2" || proc.plannedRuns[1][1] != "s3" {
			t.Fatalf("second run planned %v, want [s2 s3]", proc.plannedRuns)
		}
	})

	t.Run("ShutdownAndRecoverMidDownload", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		dir := t.TempDir()
		store := dbtest.OpenWith(t, db.Options{DownloadsDir: dir})
		proc1 := &midDownloadProcessor{
			dir:          dir,
			track2Paused: make(chan struct{}, 1),
			release:      make(chan struct{}),
		}
		proc1.blockOnRun.Store(1)

		m1 := NewManager(store, events.NewHub(), proc1, 2, chaosLogger())
		m1.Start(ctx)

		resp := m1.SubmitBatch(ctx, []string{"album|us|alb_shutdown_mid"}, nil)
		if resp.Accepted != 1 || resp.Results[0].Job == nil {
			t.Fatalf("SubmitBatch = %+v", resp)
		}
		jobID := resp.Results[0].Job.ID

		select {
		case <-proc1.track2Paused:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for track 2 mid-download")
		}

		// Shutdown interrupts cleanly with ErrShutdown and leaves job running for recovery.
		shutdownCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if err := m1.Shutdown(shutdownCtx); err != nil {
			t.Fatalf("Shutdown: %v", err)
		}
		if cause, _ := proc1.lastCause.Load().(error); !errors.Is(cause, ErrShutdown) {
			t.Fatalf("shutdown cause = %v, want ErrShutdown", cause)
		}
		stored, err := store.GetJob(ctx, jobID)
		if err != nil || stored.Status != domain.JobRunning {
			t.Fatalf("job after shutdown = (%+v, %v), want running", stored, err)
		}

		// New manager recovers interrupted running slots + job and finishes tracks 2 & 3.
		proc2 := &midDownloadProcessor{
			dir:          dir,
			track2Paused: make(chan struct{}, 1),
			release:      make(chan struct{}),
		}
		m2 := NewManager(store, events.NewHub(), proc2, 2, chaosLogger())
		recovered, err := m2.RecoverUnfinished(ctx)
		if err != nil || recovered != 1 {
			t.Fatalf("RecoverUnfinished = (%d, %v), want (1, nil)", recovered, err)
		}
		assertNoStuckRunningSlots(t, store, domain.ResourceAlbum, "alb_shutdown_mid")

		m2.Start(ctx)
		t.Cleanup(func() {
			_ = m2.Shutdown(context.Background())
		})
		done := waitTerminal(t, m2, jobID)
		if done.Status != domain.JobCompleted {
			t.Fatalf("recovered job = %+v, want completed", done)
		}
		alb, err := store.GetAlbum(ctx, "alb_shutdown_mid")
		if err != nil || alb.Rollup.State != domain.RecordComplete {
			t.Fatalf("album after recovery = (%+v, %v), want complete", alb, err)
		}
		assertManagerQuiescent(t, m2, store)
	})
}

// stormProcessor simulates realistic variable-outcome record and station runs
// under concurrent Pause/Resume/Retry/Clear storms without any sleeps.
type stormProcessor struct {
	keyedProcessor
	dir          string
	failFirst    atomic.Bool
	stepGate     chan struct{}
	attempts     sync.Map // string -> *atomic.Int32
	cleanRecords atomic.Int32
	cleanJobs    atomic.Int32
}

func (p *stormProcessor) CleanupRecordArtifacts(domain.ResourceKind, string) {
	p.cleanRecords.Add(1)
}

func (p *stormProcessor) CleanupJobArtifacts(domain.Job) {
	p.cleanJobs.Add(1)
}

func (p *stormProcessor) nextAttempt(key string) int32 {
	v, _ := p.attempts.LoadOrStore(key, &atomic.Int32{})
	return v.(*atomic.Int32).Add(1)
}

func (p *stormProcessor) ProcessJob(ctx context.Context, job domain.Job, r Reporter) error {
	// Wait briefly on stepGate (if non-nil and open) or cancel immediately.
	if p.stepGate != nil {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-p.stepGate:
		}
	}
	if job.ResourceID == "" {
		// Station one-off run: fail first attempt when failFirst is enabled so Retry exercises it.
		if p.failFirst.Load() && p.nextAttempt("station:"+job.Input) == 1 {
			return errors.New("injected transient station error")
		}
		return ctx.Err()
	}
	rr, ok := r.(RecordReporter)
	if !ok {
		return nil
	}
	now := time.Now().UTC()
	if err := rr.ApplyAlbumRead(ctx, db.AlbumRead{
		Album:      domain.Album{ID: job.ResourceID, Name: job.ResourceID, ArtistName: "Storm"},
		Storefront: "us",
		Now:        now,
		Tracks: []domain.Track{
			{SongID: "t1", TrackNumber: 1, SongNumber: 1, Name: "T1", Availability: domain.Available},
			{SongID: "t2", TrackNumber: 2, SongNumber: 2, Name: "T2", Availability: domain.Available},
		},
	}); err != nil {
		return err
	}
	plan, err := rr.PlanRun(ctx, job)
	if err != nil {
		return err
	}
	for _, slot := range plan.Slots {
		if err := ctx.Err(); err != nil {
			return err
		}
		outPath := filepath.Join(p.dir, job.ResourceID+"_"+slot.SongID+".m4a")
		if err := rr.ClaimSlot(ctx, job.ID, slot.FileKey, outPath); err != nil {
			return err
		}
		if p.failFirst.Load() && slot.SongID == "t2" && p.nextAttempt(job.ResourceID+":"+slot.SongID) == 1 {
			_, _ = rr.SlotFailed(ctx, job.ID, slot.FileKey, errors.New("injected transient track error"))
			continue
		}
		if err := os.WriteFile(outPath, []byte("ok"), 0o600); err != nil {
			return err
		}
		if err := rr.SlotDone(ctx, job.ID, slot.FileKey, db.FileOutcome{
			Path: outPath, Codec: "alac", FileSize: 2, RunID: job.ID, Now: time.Now().UTC(),
		}); err != nil {
			return err
		}
	}
	return nil
}

// TestChaosConcurrentPauseResumeRetryClearRaces drives concurrent Pause,
// Resume, Cancel, RetryRun, DownloadNow, ClearQueue, ClearDownloads, and
// state-observer goroutines against a multi-worker Manager under -race, then
// verifies zero stuck locks, zero AudioRunning orphans, and clean post-storm
// execution.
func TestChaosConcurrentPauseResumeRetryClearRaces(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	store := dbtest.OpenWith(t, db.Options{DownloadsDir: dir})

	gate := make(chan struct{})
	proc := &stormProcessor{dir: dir, stepGate: gate}
	proc.failFirst.Store(true)

	hub := events.NewHub()
	feed, cancelFeed := hub.SubscribeAll()
	defer cancelFeed()

	m := NewManager(store, hub, proc, 4, chaosLogger())
	m.SetDownloadWindow(func() int { return 4 })
	m.Start(ctx)
	t.Cleanup(func() {
		_ = m.Shutdown(context.Background())
	})

	albumIDs := make([]string, 8)
	urls := make([]string, 0, 12)
	for i := range albumIDs {
		albumIDs[i] = fmt.Sprintf("alb_storm_%d", i)
		urls = append(urls, "album|us|"+albumIDs[i])
	}
	for i := range 4 {
		urls = append(urls, fmt.Sprintf("station|us|st_storm_%d", i))
	}

	resp := m.SubmitBatch(ctx, urls, nil)
	if resp.Accepted != len(urls) {
		t.Fatalf("SubmitBatch accepted %d/%d: %+v", resp.Accepted, len(urls), resp)
	}
	var initialJobIDs []string
	for _, r := range resp.Results {
		if r.Job != nil {
			initialJobIDs = append(initialJobIDs, r.Job.ID)
		}
	}

	// Open the gate so workers begin processing while our chaos goroutines race.
	close(gate)

	var stormWG sync.WaitGroup
	// Goroutine 1: Pause / Resume churn on album records.
	stormWG.Add(1)
	go func() {
		defer stormWG.Done()
		for round := range 20 {
			id := albumIDs[round%len(albumIDs)]
			_ = m.Pause(ctx, domain.ResourceAlbum, id)
			_ = m.Resume(ctx, domain.ResourceAlbum, id)
		}
	}()

	// Goroutine 2: Cancel / RetryRun / DownloadNow churn on jobs.
	stormWG.Add(1)
	go func() {
		defer stormWG.Done()
		for round := range 25 {
			jid := initialJobIDs[round%len(initialJobIDs)]
			if round%3 == 0 {
				_ = m.Cancel(ctx, jid)
			}
			_, _ = m.DownloadNow(ctx, jid)
			_, _ = m.RetryRun(ctx, jid)
		}
	}()

	// Goroutine 3: ClearQueue (non-running) + ClearDownloads (completed/failed) churn.
	stormWG.Add(1)
	go func() {
		defer stormWG.Done()
		for round := range 15 {
			if round%3 == 0 {
				_, _ = m.ClearQueue(ctx, ClearQueueRequest{IncludeRunning: false})
			}
			_, _ = m.ClearDownloads(ctx, ClearFailed)
			_, _ = m.ClearDownloads(ctx, ClearCompleted)
		}
	}()

	// Goroutine 4: Re-submit albums & stations concurrently while clears happen.
	stormWG.Add(1)
	go func() {
		defer stormWG.Done()
		for round := range 15 {
			_ = m.SubmitBatch(ctx, []string{
				"album|us|" + albumIDs[round%len(albumIDs)],
				fmt.Sprintf("station|us|st_storm_%d", round%4),
			}, nil)
		}
	}()

	// Goroutine 5: Lock-free/stateMu readers hammering QueueStats, HasActiveJobs, FinalizeInFlight.
	stormWG.Add(1)
	go func() {
		defer stormWG.Done()
		for round := range 80 {
			_ = m.QueueStats()
			_ = m.HasActiveJobs()
			_ = m.FinalizeInFlight(initialJobIDs[round%len(initialJobIDs)])
		}
	}()

	stormWG.Wait()

	// Turn off transient failures, stop any remaining paused/active runs cleanly,
	// and wait for full drain.
	proc.failFirst.Store(false)
	if _, err := m.ClearQueue(ctx, ClearQueueRequest{IncludeRunning: true}); err != nil {
		t.Fatalf("final ClearQueue: %v", err)
	}
	waitQueueDrained(t, store, feed)
	assertManagerQuiescent(t, m, store)

	// Verify NO remaining record has any slot stuck in AudioRunning.
	for _, id := range albumIDs {
		assertNoStuckRunningSlots(t, store, domain.ResourceAlbum, id)
	}

	// Prove the manager is completely healthy post-storm by submitting and completing a fresh album.
	post := m.SubmitBatch(ctx, []string{"album|us|alb_post_storm"}, nil)
	if post.Accepted != 1 || post.Results[0].Job == nil {
		t.Fatalf("post-storm SubmitBatch failed: %+v", post)
	}
	done := waitTerminal(t, m, post.Results[0].Job.ID)
	if done.Status != domain.JobCompleted {
		t.Fatalf("post-storm job = %+v, want completed", done)
	}
	assertManagerQuiescent(t, m, store)
}

// faultProcessor injects deterministic disk write errors, processor panics,
// and pre-plan failures into record runs.
type faultProcessor struct {
	keyedProcessor
	dir          string
	mode         atomic.Value // "enospc", "panic", "preplan", "ok"
	claimedCh    chan struct{}
	releaseRunCh chan struct{}
}

func (p *faultProcessor) ProcessJob(ctx context.Context, job domain.Job, r Reporter) error {
	mode, _ := p.mode.Load().(string)
	if job.ResourceID == "" {
		if mode == "panic" {
			panic("injected station panic")
		}
		if p.claimedCh != nil {
			select {
			case p.claimedCh <- struct{}{}:
			default:
			}
		}
		if p.releaseRunCh != nil {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-p.releaseRunCh:
			}
		}
		return nil
	}
	rr, ok := r.(RecordReporter)
	if !ok {
		return nil
	}
	if mode == "preplan" {
		return fmt.Errorf("injected pre-plan failure: %w", syscall.EIO)
	}
	now := time.Now().UTC()
	if err := rr.ApplyAlbumRead(ctx, db.AlbumRead{
		Album:      domain.Album{ID: job.ResourceID, Name: "Fault " + job.ResourceID, ArtistName: "Fault"},
		Storefront: "us",
		Now:        now,
		Tracks: []domain.Track{
			{SongID: "s1", TrackNumber: 1, SongNumber: 1, Name: "S1", Availability: domain.Available},
			{SongID: "s2", TrackNumber: 2, SongNumber: 2, Name: "S2", Availability: domain.Available},
		},
	}); err != nil {
		return err
	}
	plan, err := rr.PlanRun(ctx, job)
	if err != nil {
		return err
	}
	for _, slot := range plan.Slots {
		if err := ctx.Err(); err != nil {
			return err
		}
		outPath := filepath.Join(p.dir, job.ResourceID+"_"+slot.SongID+".m4a")
		if err := rr.ClaimSlot(ctx, job.ID, slot.FileKey, outPath); err != nil {
			return err
		}
		switch mode {
		case "enospc":
			if slot.SongID == "s1" {
				_, _ = rr.SlotFailed(ctx, job.ID, slot.FileKey, fmt.Errorf("write %s: %w", outPath, syscall.ENOSPC))
				continue
			}
		case "panic":
			if slot.SongID == "s1" {
				panic("injected mid-slot panic after ClaimSlot")
			}
		case "block_after_s1":
			if slot.SongID == "s2" {
				if p.claimedCh != nil {
					select {
					case p.claimedCh <- struct{}{}:
					default:
					}
				}
				if p.releaseRunCh != nil {
					select {
					case <-ctx.Done():
						return ctx.Err()
					case <-p.releaseRunCh:
					}
				}
			}
		}
		if err := os.WriteFile(outPath, []byte("good-"+slot.SongID), 0o600); err != nil {
			return err
		}
		if err := rr.SlotDone(ctx, job.ID, slot.FileKey, db.FileOutcome{
			Path: outPath, Codec: "alac", FileSize: int64(len("good-" + slot.SongID)), RunID: job.ID, Now: time.Now().UTC(),
		}); err != nil {
			return err
		}
	}
	if mode == "enospc" {
		return fmt.Errorf("disk write error: %w", syscall.ENOSPC)
	}
	return nil
}

func TestChaosDiskWriteErrorAndProcessorPanicRecovery(t *testing.T) {
	t.Parallel()

	t.Run("DiskWriteErrorRecoveryLeavesDBClean", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		dir := t.TempDir()
		store := dbtest.OpenWith(t, db.Options{DownloadsDir: dir})
		proc := &faultProcessor{dir: dir}
		proc.mode.Store("enospc")

		m := NewManager(store, events.NewHub(), proc, 1, chaosLogger())
		m.Start(ctx)
		t.Cleanup(func() { _ = m.Shutdown(context.Background()) })

		resp := m.SubmitBatch(ctx, []string{"album|us|alb_enospc"}, nil)
		if resp.Accepted != 1 || resp.Results[0].Job == nil {
			t.Fatalf("SubmitBatch = %+v", resp)
		}
		failed := waitTerminal(t, m, resp.Results[0].Job.ID)
		if failed.Status != domain.JobFailed {
			t.Fatalf("status = %q, want failed", failed.Status)
		}
		assertNoStuckRunningSlots(t, store, domain.ResourceAlbum, "alb_enospc")
		assertManagerQuiescent(t, m, store)

		// Verify s1 is AudioFailed while s2 succeeded (AudioDone).
		files, err := store.ListFiles(ctx, domain.ResourceAlbum, "alb_enospc")
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]domain.AudioState{}
		for _, f := range files {
			got[f.SongID] = f.AudioState
		}
		if got["s1"] != domain.AudioFailed || got["s2"] != domain.AudioDone {
			t.Fatalf("states after ENOSPC = %+v, want s1=failed s2=done", got)
		}

		// Disk recovers -> RetryRun re-arms only s1 and completes.
		proc.mode.Store("ok")
		retryRes, err := m.RetryRun(ctx, failed.ID)
		if err != nil || retryRes.Job == nil {
			t.Fatalf("RetryRun = (%+v, %v)", retryRes, err)
		}
		done := waitTerminal(t, m, retryRes.Job.ID)
		if done.Status != domain.JobCompleted {
			t.Fatalf("retry status = %+v, want completed", done)
		}
		assertManagerQuiescent(t, m, store)
	})

	t.Run("ProcessorPanicReleasesActiveLockAndDrainsNextJob", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		dir := t.TempDir()
		store := dbtest.OpenWith(t, db.Options{DownloadsDir: dir})
		proc := &faultProcessor{dir: dir}
		proc.mode.Store("panic")

		m := NewManager(store, events.NewHub(), proc, 1, chaosLogger())
		m.Start(ctx)
		t.Cleanup(func() { _ = m.Shutdown(context.Background()) })

		resp := m.SubmitBatch(ctx, []string{"album|us|alb_panic_1"}, nil)
		if resp.Accepted != 1 || resp.Results[0].Job == nil {
			t.Fatalf("SubmitBatch = %+v", resp)
		}
		panicked := waitTerminal(t, m, resp.Results[0].Job.ID)
		if panicked.Status != domain.JobFailed {
			t.Fatalf("panicked job = %+v, want failed", panicked)
		}
		// Claimed slot s1 must have been settled out of AudioRunning!
		assertNoStuckRunningSlots(t, store, domain.ResourceAlbum, "alb_panic_1")
		assertManagerQuiescent(t, m, store)

		// Next job must immediately claim and succeed (proving worker slot & locks were released).
		proc.mode.Store("ok")
		nextResp := m.SubmitBatch(ctx, []string{"album|us|alb_after_panic"}, nil)
		if nextResp.Accepted != 1 || nextResp.Results[0].Job == nil {
			t.Fatalf("post-panic SubmitBatch = %+v", nextResp)
		}
		nextDone := waitTerminal(t, m, nextResp.Results[0].Job.ID)
		if nextDone.Status != domain.JobCompleted {
			t.Fatalf("post-panic job = %+v, want completed", nextDone)
		}

		// And retrying the panicked album must also recover cleanly.
		retryRes, err := m.RetryRun(ctx, panicked.ID)
		if err != nil || retryRes.Job == nil {
			t.Fatalf("RetryRun panicked album = (%+v, %v)", retryRes, err)
		}
		recovered := waitTerminal(t, m, retryRes.Job.ID)
		if recovered.Status != domain.JobCompleted {
			t.Fatalf("retried panicked job = %+v, want completed", recovered)
		}
		assertManagerQuiescent(t, m, store)
	})

	t.Run("PrePlanFailureBackoffAndRetry", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		dir := t.TempDir()
		store := dbtest.OpenWith(t, db.Options{DownloadsDir: dir})
		proc := &faultProcessor{dir: dir}
		proc.mode.Store("preplan")

		m := NewManager(store, events.NewHub(), proc, 1, chaosLogger())
		m.Start(ctx)
		t.Cleanup(func() { _ = m.Shutdown(context.Background()) })

		resp := m.SubmitBatch(ctx, []string{"album|us|alb_preplan"}, nil)
		if resp.Accepted != 1 || resp.Results[0].Job == nil {
			t.Fatalf("SubmitBatch = %+v", resp)
		}
		failed := waitTerminal(t, m, resp.Results[0].Job.ID)
		if failed.Status != domain.JobFailed {
			t.Fatalf("preplan job = %+v, want failed", failed)
		}
		assertManagerQuiescent(t, m, store)

		proc.mode.Store("ok")
		retryRes, err := m.RetryRun(ctx, failed.ID)
		if err != nil || retryRes.Job == nil {
			t.Fatalf("RetryRun = (%+v, %v)", retryRes, err)
		}
		done := waitTerminal(t, m, retryRes.Job.ID)
		if done.Status != domain.JobCompleted {
			t.Fatalf("retry after preplan = %+v, want completed", done)
		}
		assertManagerQuiescent(t, m, store)
	})

	t.Run("ClearQueueIncludeRunningPreservesPartialProgressAndRemovesUnstarted", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		dir := t.TempDir()
		store := dbtest.OpenWith(t, db.Options{DownloadsDir: dir})
		proc := &faultProcessor{
			dir:          dir,
			claimedCh:    make(chan struct{}, 2),
			releaseRunCh: make(chan struct{}),
		}
		proc.mode.Store("block_after_s1")

		m := NewManager(store, events.NewHub(), proc, 1, chaosLogger())
		m.Start(ctx)
		t.Cleanup(func() {
			close(proc.releaseRunCh)
			_ = m.Shutdown(context.Background())
		})

		// Submit alb_partial (starts immediately, completes s1, blocks on s2)
		// and alb_unstarted (waits in queue with 0 done tracks).
		resp := m.SubmitBatch(ctx, []string{"album|us|alb_partial", "album|us|alb_unstarted"}, nil)
		if resp.Accepted != 2 {
			t.Fatalf("SubmitBatch = %+v", resp)
		}

		select {
		case <-proc.claimedCh:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for alb_partial to reach s2 barrier")
		}

		res, err := m.ClearQueue(ctx, ClearQueueRequest{IncludeRunning: true})
		if err != nil {
			t.Fatalf("ClearQueue(IncludeRunning=true): %v", err)
		}
		if res.CancelledRuns != 2 || res.RemovedRecords != 1 || res.PausedRecords != 1 {
			t.Fatalf("ClearQueue result = %+v, want CancelledRuns=2 RemovedRecords=1 PausedRecords=1", res)
		}
		assertManagerQuiescent(t, m, store)
		assertNoStuckRunningSlots(t, store, domain.ResourceAlbum, "alb_partial")

		// alb_unstarted must be deleted; alb_partial must remain paused with s1 done.
		if _, err := store.GetAlbum(ctx, "alb_unstarted"); !errors.Is(err, db.ErrRecordNotFound) {
			t.Fatalf("alb_unstarted GetAlbum err = %v, want ErrRecordNotFound", err)
		}
		alb, err := store.GetAlbum(ctx, "alb_partial")
		if err != nil || !alb.Paused {
			t.Fatalf("alb_partial = (%+v, %v), want paused", alb, err)
		}
		hasDone, err := store.RecordHasDoneFiles(ctx, domain.ResourceAlbum, "alb_partial")
		if err != nil || !hasDone {
			t.Fatalf("alb_partial RecordHasDoneFiles = (%t, %v), want true", hasDone, err)
		}
	})
}

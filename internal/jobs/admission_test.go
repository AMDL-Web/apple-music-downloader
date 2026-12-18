package jobs

import (
	"context"
	"fmt"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"amdl/internal/config"
	"amdl/internal/db"
	"amdl/internal/db/dbtest"
	"amdl/internal/domain"
	"amdl/internal/events"
)

// The audio has settled, but a run can still wait on standalone artwork.
type slowCoverProcessor struct {
	*recordProcessor
	release chan struct{}
}

func (p slowCoverProcessor) ProcessJob(ctx context.Context, job domain.Job, r Reporter) error {
	if err := p.recordProcessor.ProcessJob(ctx, job, r); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-p.release:
		return nil
	}
}

func TestSettledRunsReleaseDemandBeforeCoverCleanup(t *testing.T) {
	t.Parallel()
	p := slowCoverProcessor{&recordProcessor{
		dir: t.TempDir(), tracks: []string{"1"}, started: make(chan domain.Job, 3),
	}, make(chan struct{})}
	m := NewManager(dbtest.Open(t), events.NewHub(), p, 2, slog.Default())
	m.SetDownloadWindow(func() int { return 1 })
	for _, id := range []string{"101", "102", "103"} {
		submitOne(t, m, "album|us|"+id)
	}
	startManager(t, m)
	defer close(p.release)
	for range 2 {
		select {
		case <-p.started:
		case <-time.After(3 * time.Second):
			t.Fatalf("cover held the download window: %+v", m.QueueStats())
		}
	}
	if stats := m.QueueStats(); stats.Active != 2 || stats.QueueDepth != 1 {
		t.Fatalf("cover cleanup must still count against the run cap: %+v", stats)
	}
}

// Each link wants a single slot, even though the album read lists every
// song. Hold the slots open so a series of short runs cannot pass this test.
func TestSingleSongRunsFillDownloadWindow(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	width := cfg.Download.MaxParallelDownloads
	entered := make(chan string, width+1)
	release := make(chan struct{})
	p := &recordProcessor{dir: t.TempDir(), outcome: func(slot PlannedSlot) error {
		entered <- slot.SongID
		<-release
		return nil
	}}
	m := NewManager(dbtest.Open(t), events.NewHub(), p, cfg.Download.MaxRunningJobs, slog.Default())
	m.SetDownloadWindow(func() int { return width })
	var links []string
	for i := range width + 1 {
		p.tracks = append(p.tracks, fmt.Sprint(100+i))
		links = append(links, fmt.Sprintf("song|us|%d|%d", 100+i, 200+i))
	}
	if resp := m.SubmitBatch(t.Context(), links, nil); resp.Accepted != len(links) {
		t.Fatalf("submit songs: %+v", resp.Results)
	}
	startManager(t, m)
	defer close(release)
	guard := time.NewTimer(15 * time.Second)
	defer guard.Stop()
	seen := make(map[string]bool)
	for len(seen) < width {
		select {
		case song := <-entered:
			seen[song] = true
		case <-guard.C:
			t.Fatalf("only %d/%d distinct songs entered: %+v", len(seen), width, m.QueueStats())
		}
	}
	if stats := m.QueueStats(); stats.Active != width || stats.QueueDepth != 1 {
		t.Fatalf("expected a full window and one waiting run: %+v", stats)
	}
}

func TestAlbumTailOpensNextRunInQueueOrder(t *testing.T) {
	t.Parallel()
	entered := make(chan PlannedSlot, 10)
	release := make(chan struct{})
	p := &recordProcessor{dir: t.TempDir(), tracks: []string{"1", "2"}, outcome: func(slot PlannedSlot) error {
		entered <- slot
		<-release
		return nil
	}}
	m := NewManager(dbtest.Open(t), events.NewHub(), p, 8, slog.Default())
	m.SetDownloadWindow(func() int { return 6 })
	for i := range 4 {
		submitOne(t, m, fmt.Sprintf("album|us|%d", 100+i))
	}
	last := submitOne(t, m, "album|us|104")
	startManager(t, m)
	defer close(release)
	next := func() PlannedSlot {
		t.Helper()
		select {
		case slot := <-entered:
			return slot
		case <-time.After(15 * time.Second):
			t.Fatalf("no slot entered: %+v", m.QueueStats())
			return PlannedSlot{}
		}
	}
	for range 3 {
		next()
	}
	// Three plans fill six slots. The remaining two runs must still be
	// queued and reorderable even though five workers are free.
	if _, err := m.Move(t.Context(), last, db.Placement{Edge: db.EdgeFirst}); err != nil {
		t.Fatal(err)
	}
	if stats := m.QueueStats(); stats.QueueDepth != 2 {
		t.Fatalf("admitted extra albums: %+v", stats)
	}
	// Finishing just one slot must wake admission, before any run ends.
	release <- struct{}{}
	a, b := next(), next()
	if a.OwnerID != "104" && b.OwnerID != "104" {
		t.Fatalf("moved album did not take the spare slot: %s, %s", a.OwnerID, b.OwnerID)
	}
}

func TestDownloadWindowCutDrainsWithoutPreemption(t *testing.T) {
	t.Parallel()
	var window atomic.Int32
	window.Store(8)
	entered := make(chan string, 6)
	gates := make(map[string]chan struct{})
	p := &recordProcessor{dir: t.TempDir(), tracks: []string{"1"}, outcome: func(slot PlannedSlot) error {
		entered <- slot.OwnerID
		<-gates[slot.OwnerID]
		return nil
	}}
	m := NewManager(dbtest.Open(t), events.NewHub(), p, 4, slog.Default())
	m.SetDownloadWindow(func() int { return int(window.Load()) })
	jobs := make(map[string]string)
	for _, id := range []string{"101", "102", "103", "104", "105", "106"} {
		gates[id] = make(chan struct{}, 1)
		defer close(gates[id])
		jobs[id] = submitOne(t, m, "album|us|"+id)
	}
	startManager(t, m)
	waitFor := func(n int) {
		t.Helper()
		for range n {
			select {
			case <-entered:
			case <-time.After(15 * time.Second):
				t.Fatalf("waiting for runs: %+v", m.QueueStats())
			}
		}
	}
	finish := func(id string) {
		t.Helper()
		gates[id] <- struct{}{}
		if job := waitTerminal(t, m, jobs[id]); job.Status != domain.JobCompleted {
			t.Fatalf("run %s ended %s: %s", id, job.Status, job.Error)
		}
	}
	waitFor(4)
	if stats := m.QueueStats(); stats.Active != 4 || stats.QueueDepth != 2 {
		t.Fatalf("worker ceiling not respected: %+v", stats)
	}
	window.Store(2)
	finish("101")
	finish("102")
	if stats := m.QueueStats(); stats.Active != 2 || stats.QueueDepth != 2 {
		t.Fatalf("cut did not drain to two: %+v", stats)
	}
	window.Store(4)
	finish("103")
	waitFor(2)
	if stats := m.QueueStats(); stats.Active != 3 || stats.QueueDepth != 0 {
		t.Fatalf("spare capacity not refilled: %+v", stats)
	}
}

func TestPausedEnrichmentSlotsOpenNextQueuedRun(t *testing.T) {
	t.Parallel()
	entered := make(chan string, 16)
	release := make(chan struct{})
	pauseReady := make(chan struct{})
	var m *Manager
	var job101 string
	p := &recordProcessor{dir: t.TempDir(), tracks: []string{"1", "2"}, outcome: func(slot PlannedSlot) error {
		entered <- slot.OwnerID
		if slot.OwnerID == "101" {
			<-pauseReady
			resume := m.PauseSlotTransfer(job101)
			defer resume()
		}
		<-release
		return nil
	}}
	// Window=6 with 2 slots/album and planLookahead=3: albums 101..103 fill both
	// producing=3 and demand=6, keeping 104 queued until 101 pauses for covers.
	m = NewManager(dbtest.Open(t), events.NewHub(), p, 6, slog.Default())
	m.SetDownloadWindow(func() int { return 6 })
	job101 = submitOne(t, m, "album|us|101")
	for _, id := range []string{"102", "103", "104"} {
		submitOne(t, m, "album|us|"+id)
	}
	startManager(t, m)
	defer close(release)

	seen := make(map[string]int)
	deadline := time.After(15 * time.Second)
	for len(seen) < 3 {
		select {
		case owner := <-entered:
			seen[owner]++
		case <-deadline:
			t.Fatalf("initial albums did not start (seen=%v, stats=%+v)", seen, m.QueueStats())
		}
	}
	if stats := m.QueueStats(); stats.QueueDepth != 1 || seen["104"] > 0 {
		t.Fatalf("expected album 104 to stay queued while 101..103 fill window: seen=%v stats=%+v", seen, stats)
	}
	close(pauseReady)
	for seen["104"] == 0 {
		select {
		case owner := <-entered:
			seen[owner]++
		case <-deadline:
			t.Fatalf("queued album 104 did not start after album 101 paused on cover enrichment (seen=%v, stats=%+v)", seen, m.QueueStats())
		}
	}
}

package media

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"amdl/internal/applemusic"
	"amdl/internal/domain"
	"amdl/internal/jobs"

	amcore "github.com/SyngUp/amcore-hiro-go"
	"github.com/SyngUp/amcore-hiro-go/ampapi"
)

type routeEventCapture struct {
	jobs.Reporter
	mu     sync.Mutex
	events []domain.Event
}

func (c *routeEventCapture) Event(_ context.Context, ev domain.Event) error {
	c.mu.Lock()
	c.events = append(c.events, ev)
	c.mu.Unlock()
	return nil
}

func TestJobRouteTrackerEmitsSameRegionCrossRegionAndSummaryWithoutSpam(t *testing.T) {
	t.Parallel()
	cap := &routeEventCapture{}
	d := &Downloader{}
	_, flush := d.attachRouteTracker(context.Background(), "job-1", cap)

	tr := &jobRouteTracker{
		jobID:              "job-1",
		reporter:           cap,
		eventCtx:           context.Background(),
		sameRegionAccounts: make(map[string]struct{}),
		peerCounts:         make(map[string]int),
	}
	// Single-account traffic -> 0 events.
	tr.observe(amcore.PlaybackRouteEvent{Op: "key", TargetRegion: "jp", AccountID: "jp1", AccountRegion: "jp", PoolSize: 2, PrimaryCount: 2})
	if len(cap.events) != 0 {
		t.Fatalf("single account should emit 0 events, got %d", len(cap.events))
	}
	// 2nd same-region account -> emits 1 same_region activation event (never repeated).
	tr.observe(amcore.PlaybackRouteEvent{Op: "key", TargetRegion: "jp", AccountID: "jp2", AccountRegion: "jp", PoolSize: 2, PrimaryCount: 2})
	tr.observe(amcore.PlaybackRouteEvent{Op: "key", TargetRegion: "jp", AccountID: "jp1", AccountRegion: "jp", PoolSize: 2, PrimaryCount: 2})
	// Cross-region spillover -> emits 1 cross_region activation event (never repeated).
	tr.observe(amcore.PlaybackRouteEvent{Op: "key", TargetRegion: "jp", AccountID: "cn1", AccountRegion: "cn", PoolSize: 3, PrimaryCount: 2, CrossRegion: true})
	tr.observe(amcore.PlaybackRouteEvent{Op: "key", TargetRegion: "jp", AccountID: "cn1", AccountRegion: "cn", PoolSize: 3, PrimaryCount: 2, CrossRegion: true})

	tr.flushSummary()
	tr.flushSummary() // idempotent
	flush()

	if len(cap.events) != 3 {
		t.Fatalf("events = %d, want 3 (same_region + cross_region + summary): %+v", len(cap.events), cap.events)
	}
	if cap.events[0].Type != domain.EventLoadBalanced || cap.events[0].Phase != "same_region" {
		t.Fatalf("event[0] = %+v", cap.events[0])
	}
	if cap.events[1].Type != domain.EventLoadBalanced || cap.events[1].Phase != "cross_region" {
		t.Fatalf("event[1] = %+v", cap.events[1])
	}
	if cap.events[2].Type != domain.EventLoadBalanced || cap.events[2].Phase != "summary" {
		t.Fatalf("event[2] = %+v", cap.events[2])
	}
	var sum map[string]any
	if err := json.Unmarshal(cap.events[2].Payload, &sum); err != nil {
		t.Fatal(err)
	}
	if sum["primary_requests"] != float64(3) || sum["cross_region_requests"] != float64(2) {
		t.Fatalf("summary payload = %+v", sum)
	}
}

type blockingCrossRegionWarmer struct {
	fakeDownloaderWrapper
	release chan struct{}
}

func (b *blockingCrossRegionWarmer) WarmCrossRegionEligibility(ctx context.Context, _ string, _ []ampapi.Song) error {
	select {
	case <-b.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestWarmCrossRegionEligibilityAsyncWaitsBeforeBulkKeyPrefetch(t *testing.T) {
	t.Parallel()
	warmer := &blockingCrossRegionWarmer{release: make(chan struct{})}
	d := &Downloader{wrapper: warmer, background: &sync.WaitGroup{}}
	songs := make([]applemusic.Song, crossRegionWarmupMinTracks)
	for i := range songs {
		songs[i] = applemusic.Song{ID: "s" + string(rune('1'+i))}
	}
	ctx := d.warmCrossRegionEligibilityAsync(context.Background(), "jp", songs)
	waited := make(chan struct{})
	go func() {
		waitCrossRegionWarmup(ctx)
		close(waited)
	}()
	select {
	case <-waited:
		t.Fatal("waitCrossRegionWarmup returned before warmup finished")
	case <-time.After(30 * time.Millisecond):
	}
	close(warmer.release)
	select {
	case <-waited:
	case <-time.After(time.Second):
		t.Fatal("waitCrossRegionWarmup did not unblock after warmup finished")
	}
	d.background.Wait()
}

func TestWaitCrossRegionWarmupHonorsTimeoutAndSmallBatchNoOp(t *testing.T) {
	t.Parallel()
	warmer := &blockingCrossRegionWarmer{release: make(chan struct{})}
	d := &Downloader{wrapper: warmer, background: &sync.WaitGroup{}}
	smallCtx := d.warmCrossRegionEligibilityAsync(context.Background(), "jp", []applemusic.Song{{ID: "s1"}})
	// Small jobs (< crossRegionWarmupMinTracks) never attach a wait barrier.
	waitCrossRegionWarmup(smallCtx)
	close(warmer.release)
	d.background.Wait()

	never := make(chan struct{})
	cappedCtx := context.WithValue(context.Background(), crossRegionWarmupKey{}, crossRegionWarmupWait{
		done:    never,
		timeout: 25 * time.Millisecond,
	})
	start := time.Now()
	waitCrossRegionWarmup(cappedCtx)
	if elapsed := time.Since(start); elapsed < 15*time.Millisecond || elapsed > 500*time.Millisecond {
		t.Fatalf("capped wait elapsed = %v, want ~25ms", elapsed)
	}
}

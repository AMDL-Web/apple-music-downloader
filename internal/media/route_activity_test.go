package media

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"amdl/internal/applemusic"
	"amdl/internal/domain"
	"amdl/internal/jobs"
	"amdl/internal/wrapper"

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
	// Cross-region balance -> emits 1 cross_region activation event (never repeated).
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

type recordingPeerWarmer struct {
	fakeDownloaderWrapper
	mu    sync.Mutex
	noted []string
	calls []string
}

func (r *recordingPeerWarmer) NoteTargetCatalog(storefront string, songs []ampapi.Song) {
	r.mu.Lock()
	r.noted = append(r.noted, storefront+":"+string(rune('0'+len(songs))))
	r.mu.Unlock()
}

func (r *recordingPeerWarmer) WarmCrossRegionPeer(_ context.Context, storefront, peerRegion string, songs []ampapi.Song) error {
	r.mu.Lock()
	r.calls = append(r.calls, storefront+"->"+peerRegion+":"+string(rune('0'+len(songs))))
	r.mu.Unlock()
	return nil
}

func TestAttachCrossRegionEAFPNotesTargetAndVerifiesOncePerPeerOnDemand(t *testing.T) {
	t.Parallel()
	warmer := &recordingPeerWarmer{}
	d := &Downloader{wrapper: warmer, background: &sync.WaitGroup{}}

	// Single-track jobs attest target catalog and attach a scope, but skip batch peer verification.
	singleCtx := d.attachCrossRegionEAFP(context.Background(), "jp", []applemusic.Song{{ID: "s1", DurationInMillis: 180000, EnhancedHLS: "https://example.org/s1.m3u8"}})
	wrapper.NotifyCrossRegionRefusal(singleCtx, amcore.CrossRegionRefusalEvent{Op: "key", AdamID: "s1", TargetRegion: "jp", AccountRegion: "cn"})
	d.background.Wait()
	warmer.mu.Lock()
	if len(warmer.noted) != 1 || warmer.noted[0] != "jp:1" {
		t.Fatalf("single-track noted = %v, want [jp:1]", warmer.noted)
	}
	if len(warmer.calls) != 0 {
		t.Fatalf("single-track peer calls = %v, want 0", warmer.calls)
	}
	warmer.mu.Unlock()

	songs := []applemusic.Song{
		{ID: "s1", DurationInMillis: 180000, EnhancedHLS: "https://example.org/s1.m3u8"},
		{ID: "s2", DurationInMillis: 180000, EnhancedHLS: "https://example.org/s2.m3u8"},
		{ID: "s3"}, // placeholder passed through so core can revoke stale target state
	}
	ctx := d.attachCrossRegionEAFP(context.Background(), "jp", songs)

	// Zero AMP peer calls before any refusal occurs.
	warmer.mu.Lock()
	if len(warmer.noted) != 2 || warmer.noted[1] != "jp:3" {
		t.Fatalf("multi-track noted = %v, want [jp:1 jp:3]", warmer.noted)
	}
	if len(warmer.calls) != 0 {
		t.Fatalf("upfront peer calls = %v, want 0", warmer.calls)
	}
	warmer.mu.Unlock()

	var wg sync.WaitGroup
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			wrapper.NotifyCrossRegionRefusal(ctx, amcore.CrossRegionRefusalEvent{
				Op:            "key",
				AdamID:        "s1",
				TargetRegion:  "jp",
				AccountRegion: "cn",
			})
		}()
	}
	wrapper.NotifyCrossRegionRefusal(ctx, amcore.CrossRegionRefusalEvent{
		Op:            "m3u8",
		AdamID:        "s2",
		TargetRegion:  "jp",
		AccountRegion: "us",
	})
	wg.Wait()
	d.background.Wait()

	warmer.mu.Lock()
	got := append([]string(nil), warmer.calls...)
	warmer.mu.Unlock()
	if len(got) != 2 {
		t.Fatalf("peer verification calls = %v, want 2 (1 cn + 1 us)", got)
	}
}

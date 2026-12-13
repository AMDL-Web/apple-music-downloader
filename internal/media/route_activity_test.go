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
	mu         sync.Mutex
	noted      []string
	notedSongs []ampapi.Song
	calls      []string
}

func (r *recordingPeerWarmer) NoteTargetCatalog(storefront string, songs []ampapi.Song) {
	r.mu.Lock()
	r.noted = append(r.noted, storefront+":"+string(rune('0'+len(songs))))
	r.notedSongs = append(r.notedSongs, songs...)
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
	singleCtx, closeSingle := d.attachCrossRegionEAFP(context.Background(), "jp", []applemusic.Song{{ID: "s1", DurationInMillis: 180000, EnhancedHLS: "https://example.org/s1.m3u8", ExtendedAssetURLsResolved: true}})
	wrapper.NotifyCrossRegionRefusal(singleCtx, amcore.CrossRegionRefusalEvent{Op: "key", AdamID: "s1", TargetRegion: "jp", AccountRegion: "cn"})
	closeSingle()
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
		{ID: "s1", DurationInMillis: 180000, EnhancedHLS: "https://example.org/s1.m3u8", ExtendedAssetURLsResolved: true},
		{ID: "s2", DurationInMillis: 180000, EnhancedHLS: "https://example.org/s2.m3u8", ExtendedAssetURLsResolved: true},
		{ID: "s3", ExtendedAssetURLsResolved: true}, // confirmed placeholder passed through so core can revoke stale state
		{ID: "s4"}, // unresolved playlist stub skipped until metadata resolution
	}
	ctx, closeBatch := d.attachCrossRegionEAFP(context.Background(), "jp", songs)

	// Zero AMP peer calls before any refusal occurs; unresolved stub s4 omitted from NoteTargetCatalog.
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
	closeBatch()
	d.background.Wait()

	warmer.mu.Lock()
	got := append([]string(nil), warmer.calls...)
	warmer.mu.Unlock()
	if len(got) != 2 {
		t.Fatalf("peer verification calls = %v, want 2 (1 cn + 1 us)", got)
	}
}

func TestAttachCrossRegionEAFPIgnoresLateRefusalAfterTeardownDuringDrain(t *testing.T) {
	t.Parallel()
	warmer := &recordingPeerWarmer{}
	bg := &sync.WaitGroup{}
	d := &Downloader{wrapper: warmer, background: bg}

	jobCtx, cancel := context.WithCancel(context.Background())
	songs := []applemusic.Song{
		{ID: "s1", DurationInMillis: 180000, EnhancedHLS: "https://example.org/s1.m3u8", ExtendedAssetURLsResolved: true},
		{ID: "s2", DurationInMillis: 180000, EnhancedHLS: "https://example.org/s2.m3u8", ExtendedAssetURLsResolved: true},
	}
	ctx, closeEAFP := d.attachCrossRegionEAFP(jobCtx, "jp", songs)

	// Simulate an existing background task finishing while shutdown drains bg.
	bg.Add(1)
	releaseTask := make(chan struct{})
	go func() {
		defer bg.Done()
		<-releaseTask
	}()

	// Job cancels and returns (running deferred teardown) before shutdown drains.
	cancel()
	closeEAFP()

	drained := make(chan struct{})
	go func() {
		bg.Wait()
		close(drained)
	}()

	// Deliver late detached refusal callbacks right as the last task exits and
	// shutdown drains bg; must never panic on WaitGroup reuse or spawn work.
	close(releaseTask)
	for range 8 {
		wrapper.NotifyCrossRegionRefusal(ctx, amcore.CrossRegionRefusalEvent{
			Op:            "m3u8",
			AdamID:        "s1",
			TargetRegion:  "jp",
			AccountRegion: "cn",
		})
	}
	<-drained

	warmer.mu.Lock()
	defer warmer.mu.Unlock()
	if len(warmer.calls) != 0 {
		t.Fatalf("late refusal after teardown triggered %v, want 0", warmer.calls)
	}
}

type playlistStubBatchCatalog struct {
	fakeDownloaderCatalog
	batch map[string]applemusic.Song
	byID  map[string]applemusic.Song
}

func (c *playlistStubBatchCatalog) SongsBatch(_ context.Context, _ string, ids []string) (map[string]applemusic.Song, error) {
	out := make(map[string]applemusic.Song, len(ids))
	for _, id := range ids {
		if s, ok := c.batch[id]; ok {
			out[id] = s
		}
	}
	return out, nil
}

func (c *playlistStubBatchCatalog) SongMetadata(_ context.Context, _ string, id string) (applemusic.Song, error) {
	return c.byID[id], nil
}

func TestPlaylistStubsAttestTargetCatalogAfterMetadataResolution(t *testing.T) {
	t.Parallel()
	warmer := &recordingPeerWarmer{}
	cat := &playlistStubBatchCatalog{
		batch: map[string]applemusic.Song{
			"p1": {ID: "p1", Name: "Track 1", DurationInMillis: 180000, EnhancedHLS: "https://example.org/p1.m3u8", ExtendedAssetURLsResolved: true},
			"p2": {ID: "p2", Name: "Track 2", DurationInMillis: 0, EnhancedHLS: "", ExtendedAssetURLsResolved: true},      // confirmed placeholder
			"p4": {ID: "p4", Name: "Track 4", DurationInMillis: 195000, EnhancedHLS: "", ExtendedAssetURLsResolved: true}, // resolved no-HLS (WebPlayback-capable)
		},
		byID: map[string]applemusic.Song{
			"p3": {ID: "p3", Name: "Track 3", DurationInMillis: 210000, EnhancedHLS: "https://example.org/p3.m3u8", ExtendedAssetURLsResolved: true},
		},
	}
	d := &Downloader{wrapper: warmer, catalog: cat, background: &sync.WaitGroup{}}

	stubs := []applemusic.Song{
		{ID: "p1", Name: "Track 1"},
		{ID: "p2", Name: "Track 2"},
		{ID: "p4", Name: "Track 4"},
		{ID: "p3", Name: "Track 3"},
	}
	_, closeEAFP := d.attachCrossRegionEAFP(context.Background(), "jp", stubs)
	defer closeEAFP()

	// Unresolved playlist stubs must not call NoteTargetCatalog up front.
	warmer.mu.Lock()
	if len(warmer.notedSongs) != 0 {
		t.Fatalf("unresolved stubs attested up front: %+v", warmer.notedSongs)
	}
	warmer.mu.Unlock()

	// Batch prefetch attests resolved playable, confirmed placeholder, and resolved no-HLS records.
	resolver := newTrackMetadataResolver(d, "jp")
	prefetched := resolver.prefetchSongs(context.Background(), stubs[:3], applemusic.TypePlaylist)
	if len(prefetched) != 3 {
		t.Fatalf("prefetchSongs = %d, want 3", len(prefetched))
	}
	// Per-track fallback also attests resolved song metadata before playback.
	got, err := resolver.song(context.Background(), stubs[3], applemusic.TypePlaylist)
	if err != nil || got.EnhancedHLS == "" {
		t.Fatalf("resolver.song(p3) = (%+v, %v)", got, err)
	}

	warmer.mu.Lock()
	seen := make(map[string]ampapi.Song, len(warmer.notedSongs))
	for _, s := range warmer.notedSongs {
		seen[s.ID] = s
	}
	peerCalls := len(warmer.calls)
	warmer.mu.Unlock()
	if seen["p1"].EnhancedHLS != "https://example.org/p1.m3u8" || seen["p3"].EnhancedHLS != "https://example.org/p3.m3u8" {
		t.Fatalf("resolved playable playlist tracks missing from NoteTargetCatalog: %+v", seen)
	}
	if s, ok := seen["p2"]; !ok || s.EnhancedHLS != "" || s.DurationInMillis != 0 || !s.ExtendedAssetURLsResolved {
		t.Fatalf("confirmed placeholder p2 = (%+v, ok=%v), want resolved dur=0 empty HLS", s, ok)
	}
	if s, ok := seen["p4"]; !ok || s.EnhancedHLS != "" || s.DurationInMillis != 195000 || !s.ExtendedAssetURLsResolved {
		t.Fatalf("resolved no-HLS p4 = (%+v, ok=%v), want resolved dur=195000 empty HLS", s, ok)
	}
	if peerCalls != 0 {
		t.Fatalf("playlist attestation triggered %d peer catalog calls, want 0", peerCalls)
	}
}

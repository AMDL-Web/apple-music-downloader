package jobs

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"amdl/internal/db"
	"amdl/internal/db/dbtest"
	"amdl/internal/domain"
	"amdl/internal/events"
	"amdl/internal/limits"
)

type prefetchBlockingProcessor struct {
	keyedProcessor
	started chan string
	release chan struct{}
}

func newPrefetchBlockingProcessor() *prefetchBlockingProcessor {
	return &prefetchBlockingProcessor{
		started: make(chan string, 16),
		release: make(chan struct{}),
	}
}

func (p *prefetchBlockingProcessor) ProcessJob(ctx context.Context, job domain.Job, reporter Reporter) error {
	select {
	case p.started <- job.ID:
	default:
	}
	select {
	case <-p.release:
	case <-ctx.Done():
		return ctx.Err()
	}
	if rr, ok := reporter.(RecordReporter); ok && job.ResourceID != "" {
		if job.ResourceKind == domain.ResourceAlbum {
			_ = rr.ApplyAlbumRead(ctx, db.AlbumRead{
				Album: domain.Album{ID: job.ResourceID, Name: job.Title, ArtistName: job.ArtistName},
				Tracks: []domain.Track{
					{AlbumID: job.ResourceID, SongID: "s1", Name: "Track 1", TrackNumber: 1, SongNumber: 1},
				},
				Storefront: "cn",
			})
		} else if job.ResourceKind == domain.ResourcePlaylist {
			_ = rr.ApplyPlaylistRead(ctx, db.PlaylistRead{
				Playlist: domain.Playlist{ID: job.ResourceID, Name: job.Title, CuratorName: job.CuratorName},
				Tracks: []domain.PlaylistTrack{
					{PlaylistID: job.ResourceID, SongID: "s1", Position: 1, Name: "Track 1"},
				},
				Storefront: "cn",
			})
		}
		if plan, err := rr.PlanRun(ctx, job); err == nil {
			for _, slot := range plan.Slots {
				_ = rr.SlotDone(ctx, job.ID, slot.FileKey, db.FileOutcome{Path: "/tmp/" + slot.SongID + ".m4a"})
			}
		}
	}
	return nil
}

type fakePrefetchCatalog struct {
	mu           sync.Mutex
	storefront   string
	meta         map[string]JobMetadata
	batchMeta    map[string]JobMetadata
	err          error
	calls        map[string]int
	batchCalls   atomic.Int32
	onFetchStart func(JobMetadataTarget)
	blockFetch   chan struct{}
	blockFetchID string
}

func (c *fakePrefetchCatalog) AccountStorefront(context.Context) (string, error) {
	if c.storefront == "" {
		return "cn", nil
	}
	return c.storefront, nil
}
func (c *fakePrefetchCatalog) SongAlbumID(context.Context, string, string) (string, error) {
	return "", errors.New("unused")
}
func (c *fakePrefetchCatalog) ArtistAlbumIDs(context.Context, string, string, string) ([]string, error) {
	return nil, errors.New("unused")
}

func (c *fakePrefetchCatalog) JobMetadata(ctx context.Context, target JobMetadataTarget) (JobMetadata, error) {
	c.mu.Lock()
	if c.calls == nil {
		c.calls = map[string]int{}
	}
	c.calls[target.Kind+":"+target.ID]++
	onStart := c.onFetchStart
	block := c.blockFetch
	blockID := c.blockFetchID
	err := c.err
	meta, ok := c.meta[target.Kind+":"+target.ID]
	c.mu.Unlock()

	if onStart != nil {
		onStart(target)
	}
	if block != nil && (blockID == "" || blockID == target.ID) {
		select {
		case <-block:
		case <-ctx.Done():
			return JobMetadata{}, ctx.Err()
		}
	}
	if err != nil {
		return JobMetadata{}, err
	}
	if !ok {
		return JobMetadata{}, errors.New("not found")
	}
	return meta, nil
}

func (c *fakePrefetchCatalog) AlbumMetadataBatch(ctx context.Context, storefront string, albumIDs []string) (map[string]JobMetadata, error) {
	c.batchCalls.Add(1)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return nil, c.err
	}
	out := make(map[string]JobMetadata, len(albumIDs))
	for _, id := range albumIDs {
		if m, ok := c.batchMeta[id]; ok {
			out[id] = m
		}
	}
	return out, nil
}

func TestPrefetchQueuedAlbumPlaylistAndStationMetadata(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := dbtest.Open(t)
	proc := newPrefetchBlockingProcessor()
	m := NewManager(store, events.NewHub(), proc, 1, slog.Default())
	cat := &fakePrefetchCatalog{
		storefront: "cn",
		meta: map[string]JobMetadata{
			"album:6839489816": {
				Storefront: "cn", Title: "Mahoutsukai no Yoru OST", ArtistName: "Hideyuki Fukasawa",
				ArtworkURL: "https://art.example/album.jpg", ArtworkColors: domain.ArtworkColors{Bg: "102030"},
			},
			"playlist:pl.123": {
				Storefront: "cn", Title: "Anime Essentials", CuratorName: "Apple Music",
				ArtworkURL: "https://art.example/pl.jpg",
			},
			"station:ra.42": {
				Storefront: "cn", Title: "J-Pop Radio", CuratorName: "Apple Music",
				ArtworkURL: "https://art.example/st.jpg",
			},
		},
	}
	m.SetCatalog(cat)
	m.Start(ctx)
	defer func() {
		close(proc.release)
		_ = m.Shutdown(ctx)
	}()

	// Occupy the single worker with an initial job.
	resp := m.SubmitBatch(ctx, []string{"station|cn|ra.blocker"}, nil)
	if resp.Accepted != 1 || resp.Results[0].Job == nil {
		t.Fatalf("blocker submit = %+v", resp)
	}
	<-proc.started

	// Queue an album, a catalog playlist and a station while the worker is busy.
	resp = m.SubmitBatch(ctx, []string{
		"album|cn|6839489816",
		"playlist|cn|pl.123",
		"station|cn|ra.42",
	}, nil)
	if resp.Accepted != 3 {
		t.Fatalf("queued submit = %+v", resp)
	}
	albumJobID := resp.Results[0].Job.ID
	playlistJobID := resp.Results[1].Job.ID
	stationJobID := resp.Results[2].Job.ID

	waitJob(t, m, albumJobID, "prefetch album metadata", func() bool {
		j, err := store.GetJob(ctx, albumJobID)
		return err == nil && j.Title == "Mahoutsukai no Yoru OST"
	})
	waitJob(t, m, playlistJobID, "prefetch playlist metadata", func() bool {
		j, err := store.GetJob(ctx, playlistJobID)
		return err == nil && j.Title == "Anime Essentials"
	})
	waitJob(t, m, stationJobID, "prefetch station metadata", func() bool {
		j, err := store.GetJob(ctx, stationJobID)
		return err == nil && j.Title == "J-Pop Radio"
	})

	// All three must still be queued, carry artwork/palette, and keep record resolved_at nil.
	aj, err := store.GetJob(ctx, albumJobID)
	if err != nil {
		t.Fatal(err)
	}
	if aj.Status != domain.JobQueued || aj.ArtistName != "Hideyuki Fukasawa" || aj.ArtworkURL != "https://art.example/album.jpg" || aj.ArtworkBgColor != "102030" {
		t.Fatalf("prefetched album job = %+v", aj)
	}
	rec, err := store.GetAlbum(ctx, "6839489816")
	if err != nil {
		t.Fatal(err)
	}
	if rec.Name != "Mahoutsukai no Yoru OST" || rec.ResolvedAt != nil {
		t.Fatalf("prefetched album record = %+v, want preview name with nil ResolvedAt", rec)
	}
	evs, err := store.ListEventsAfterLimit(ctx, albumJobID, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	foundResolved := false
	for _, ev := range evs {
		if ev.Type == domain.EventResolvedInput {
			foundResolved = true
		}
	}
	if !foundResolved {
		t.Fatalf("expected resolved_input event on prefetched queued job, got %+v", evs)
	}
}

func TestPrefetchQueuedAlbumsBatchesAndFallsBack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := dbtest.Open(t)
	proc := newPrefetchBlockingProcessor()
	m := NewManager(store, events.NewHub(), proc, 1, slog.Default())
	cat := &fakePrefetchCatalog{
		storefront: "cn",
		batchMeta: map[string]JobMetadata{
			"100": {Storefront: "cn", Title: "Album 100", ArtworkURL: "https://art.example/100.jpg"},
		},
		meta: map[string]JobMetadata{
			// Album 200 omitted from cn batch; individual JobMetadata resolves it via fallback.
			"album:200": {Storefront: "jp", Title: "Album 200", ArtworkURL: "https://art.example/200.jpg"},
		},
	}
	m.SetCatalog(cat)
	m.Start(ctx)
	defer func() {
		close(proc.release)
		_ = m.Shutdown(ctx)
	}()

	m.SubmitBatch(ctx, []string{"station|cn|ra.blocker"}, nil)
	<-proc.started

	resp := m.SubmitBatch(ctx, []string{"album|cn|100", "album|cn|200"}, nil)
	if resp.Accepted != 2 {
		t.Fatalf("submit = %+v", resp)
	}
	id1, id2 := resp.Results[0].Job.ID, resp.Results[1].Job.ID
	waitJob(t, m, id1, "batch prefetch album 100", func() bool {
		j, err := store.GetJob(ctx, id1)
		return err == nil && j.Title == "Album 100"
	})
	waitJob(t, m, id2, "fallback prefetch album 200", func() bool {
		j, err := store.GetJob(ctx, id2)
		return err == nil && j.Title == "Album 200" && j.Storefront == "jp"
	})
	if cat.batchCalls.Load() == 0 {
		t.Fatalf("expected AlbumMetadataBatch to be used for multiple queued albums")
	}
}

type previewQueueCatalog struct {
	fakeCatalog
	requests []context.Context
}

func (c *previewQueueCatalog) AlbumMetadataBatch(ctx context.Context, _ string, _ []string) (map[string]JobMetadata, error) {
	c.requests = append(c.requests, context.WithoutCancel(ctx))
	return nil, nil // also exercise the single-album fallback
}

func (c *previewQueueCatalog) JobMetadata(ctx context.Context, _ JobMetadataTarget) (JobMetadata, error) {
	c.requests = append(c.requests, context.WithoutCancel(ctx))
	return JobMetadata{}, nil
}

func TestSubmitPrefillsJobFromCachedMetadataWithoutNetwork(t *testing.T) {
	t.Parallel()
	m := newTestManager(t)
	cat := &cachedTestCatalog{
		entries: map[string]JobMetadata{
			"album:cn:alb-warm": {
				Storefront:    "cn",
				Title:         "Warm Album",
				ArtworkURL:    "https://cdn.test/warm/{w}x{h}bb.jpg",
				ArtistName:    "Warm Artist",
				ArtworkColors: domain.ArtworkColors{Bg: "102030"},
			},
			"station:us:ra.99": {
				Storefront:    "us",
				Title:         "Warm Radio",
				ArtworkURL:    "https://cdn.test/radio/{w}x{h}bb.jpg",
				CuratorName:   "Apple Music",
				ArtworkColors: domain.ArtworkColors{Bg: "302010"},
			},
		},
	}
	m.SetCatalog(cat)

	albResp := m.SubmitBatch(t.Context(), []string{"album|us|alb-warm"}, nil)
	if albResp.Accepted != 1 || albResp.Results[0].Job == nil {
		t.Fatalf("album SubmitBatch = %+v", albResp)
	}
	if got := albResp.Results[0].Job; got.Title != "Warm Album" || got.ArtworkURL != "https://cdn.test/warm/{w}x{h}bb.jpg" || got.ArtworkBgColor != "102030" {
		t.Fatalf("cached album job = %+v, want prefilled metadata", got)
	}

	stResp := m.SubmitBatch(t.Context(), []string{"station|us|ra.99"}, nil)
	if stResp.Accepted != 1 || stResp.Results[0].Job == nil {
		t.Fatalf("station SubmitBatch = %+v", stResp)
	}
	if got := stResp.Results[0].Job; got.Title != "Warm Radio" || got.ArtworkURL != "https://cdn.test/radio/{w}x{h}bb.jpg" || got.CuratorName != "Apple Music" {
		t.Fatalf("cached station job = %+v, want prefilled metadata", got)
	}
}

type cachedTestCatalog struct {
	fakeCatalog
	entries map[string]JobMetadata
}

func (c *cachedTestCatalog) CachedJobMetadata(target JobMetadataTarget) (JobMetadata, bool) {
	m, ok := c.entries[target.Kind+":"+target.Storefront+":"+target.ID]
	return m, ok
}

func TestQueuedPreviewsYieldToRunningDownloads(t *testing.T) {
	t.Parallel()
	m := newTestManager(t)
	cat := &previewQueueCatalog{}
	m.SetCatalog(cat)
	submitOne(t, m, "album|us|100")
	submitOne(t, m, "album|us|200")
	m.prefetchQueued(t.Context())
	if len(cat.requests) != 3 {
		t.Fatalf("expected a batch and two fallback reads, got %d", len(cat.requests))
	}
	synctest.Test(t, func(t *testing.T) {
		gate := limits.NewRequestGate(1, 10, 16)
		unblock, err := gate.Acquire(t.Context(), true)
		if err != nil {
			t.Fatal(err)
		}
		order := make(chan string, 5)
		queue := func(ctx context.Context, name string) {
			go func() {
				release, err := gate.Acquire(ctx, true)
				if err != nil {
					t.Error(err)
					return
				}
				order <- name
				release()
			}()
			synctest.Wait()
		}
		// The first waiter already owns the pacer while it waits for
		// concurrency. Only contenders queued behind it can be reordered.
		queue(t.Context(), "pacer")
		for _, ctx := range cat.requests {
			queue(ctx, "preview")
		}
		queue(limits.WithPriority(t.Context(), time.Now().UnixNano()), "download")
		unblock()
		synctest.Wait()
		if first, next := <-order, <-order; first != "pacer" || next != "download" {
			t.Errorf("catalog order = %s, %s; expected the pacer holder then the running job", first, next)
		}
	})
}

func TestQueueRecordRunReusesStoredRecordMetadata(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := dbtest.Open(t)
	m := newTestManager(t)
	// Seed an album record that already has display metadata.
	if _, err := store.AddAlbum(ctx, db.AlbumAdd{ID: "999", WantedAll: true, Source: domain.SourceManual}); err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyAlbumRead(ctx, db.AlbumRead{
		Album: domain.Album{
			ID: "999", Name: "Tsukihime OST", ArtistName: "Various Artists",
			Artwork: domain.Artwork{URL: "https://art.example/999.jpg", Colors: domain.ArtworkColors{Bg: "abcdef"}},
		},
		Tracks:     []domain.Track{{AlbumID: "999", SongID: "s1", Name: "Track 1", TrackNumber: 1, SongNumber: 1}},
		Storefront: "jp",
	}); err != nil {
		t.Fatal(err)
	}
	m.store = store

	res, err := m.Reset(ctx, ResetRequest{Kind: domain.ResourceAlbum, ID: "999", What: ResetAll})
	if err != nil || res.Run == nil {
		t.Fatalf("Reset = (%+v, %v)", res, err)
	}
	if res.Run.Title != "Tsukihime OST" || res.Run.ArtistName != "Various Artists" || res.Run.ArtworkURL != "https://art.example/999.jpg" || res.Run.Storefront != "jp" {
		t.Fatalf("queued reset run did not reuse stored record metadata: %+v", res.Run)
	}
}

func TestPrefetchFailureDoesNotSpinOrFailJob(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := dbtest.Open(t)
	proc := newPrefetchBlockingProcessor()
	m := NewManager(store, events.NewHub(), proc, 1, slog.Default())
	fetched := make(chan string, 4)
	cat := &fakePrefetchCatalog{
		storefront: "cn",
		err:        errors.New("temporary catalog error"),
		onFetchStart: func(target JobMetadataTarget) {
			if target.Kind == "album" {
				select {
				case fetched <- target.ID:
				default:
				}
			}
		},
	}
	m.SetCatalog(cat)
	m.Start(ctx)
	defer func() {
		close(proc.release)
		_ = m.Shutdown(ctx)
	}()

	m.SubmitBatch(ctx, []string{"station|cn|ra.blocker"}, nil)
	<-proc.started

	resp := m.SubmitBatch(ctx, []string{"album|cn|404040"}, nil)
	if resp.Accepted != 1 {
		t.Fatalf("submit = %+v", resp)
	}
	jobID := resp.Results[0].Job.ID
	expectFetch := func(id string) {
		t.Helper()
		select {
		case got := <-fetched:
			if got != id {
				t.Fatalf("next prefetch = %s, want %s", got, id)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("prefetch did not attempt album %s", id)
		}
	}
	expectFetch("404040")
	// A second queued album forces a new pass over the failed entry.
	// Observe that pass before checking the attempt count.
	m.prefetchWake.broadcast()
	if next := m.SubmitBatch(ctx, []string{"album|cn|505050"}, nil); next.Accepted != 1 {
		t.Fatalf("second submit = %+v", next)
	}
	expectFetch("505050")

	cat.mu.Lock()
	calls := cat.calls["album:404040"]
	cat.mu.Unlock()
	if calls != 1 {
		t.Fatalf("prefetch calls for failing album = %d, want 1", calls)
	}
	job, err := store.GetJob(ctx, jobID)
	if err != nil {
		t.Fatal(err)
	}
	if job.Status != domain.JobQueued || job.Error != "" {
		t.Fatalf("failing prefetch mutated job status/error: %+v", job)
	}
	rec, err := store.GetAlbum(ctx, "404040")
	if err != nil {
		t.Fatal(err)
	}
	if rec.CatalogState != domain.CatalogOK {
		t.Fatalf("failing prefetch mutated catalog_state = %q, want ok", rec.CatalogState)
	}
}

func TestPrefetchDoesNotRaceWorkerClaim(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := dbtest.Open(t)
	proc := newPrefetchBlockingProcessor()
	m := NewManager(store, events.NewHub(), proc, 1, slog.Default())

	prefetchEntered := make(chan struct{}, 2)
	unblockPrefetch := make(chan struct{})
	cat := &fakePrefetchCatalog{
		storefront: "cn",
		meta: map[string]JobMetadata{
			"album:777": {Storefront: "cn", Title: "Prefetched Title", ArtworkURL: "https://art.example/777.jpg"},
		},
		onFetchStart: func(target JobMetadataTarget) {
			if target.ID == "777" {
				prefetchEntered <- struct{}{}
			}
		},
		blockFetch:   unblockPrefetch,
		blockFetchID: "777",
	}
	m.Start(ctx)

	// Block worker with an initial station before enabling catalog prefetch,
	// then submit album 777 so prefetcher begins fetching it.
	blockerResp := m.SubmitBatch(ctx, []string{"station|cn|ra.blocker"}, nil)
	blockerID := blockerResp.Results[0].Job.ID
	<-proc.started
	m.SetCatalog(cat)

	resp := m.SubmitBatch(ctx, []string{"album|cn|777"}, nil)
	albumJobID := resp.Results[0].Job.ID

	select {
	case <-prefetchEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("prefetch never started for album 777")
	}

	// Cancel blocker so the worker claims album 777 while prefetch is still blocked mid-fetch.
	if err := m.Cancel(ctx, blockerID); err != nil {
		t.Fatal(err)
	}
	waitJob(t, m, albumJobID, "be claimed by worker", func() bool {
		j, err := store.GetJob(ctx, albumJobID)
		return err == nil && j.Status == domain.JobRunning
	})

	// Now let the stale prefetch return; it must be discarded cleanly without emitting a queued resolved_input.
	close(unblockPrefetch)
	close(proc.release)
	final := waitTerminal(t, m, albumJobID)
	if final.Status != domain.JobCompleted {
		t.Fatalf("final status = %q, want completed", final.Status)
	}
	if err := m.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	evs, err := store.ListEventsAfterLimit(ctx, albumJobID, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range evs {
		if ev.Type == domain.EventResolvedInput {
			t.Fatalf("stale prefetch unexpectedly emitted resolved_input after worker claimed job: %+v", evs)
		}
	}
}

func TestInitialJobMetadataPrefillsFromPreviewCacheAndAppleLibrary(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := dbtest.Open(t)
	m := NewManager(store, events.NewHub(), keyedProcessor{}, 1, slog.Default())

	// 1. Persisted Apple Library SQLite table prefills library album and private playlist jobs with zero network.
	if _, err := store.UpsertAppleLibraryItems(ctx, "acct-jp", "albums", []domain.AppleLibraryItem{
		{ID: "l.lib1", CatalogID: "1783644603", Name: "Sakana", ArtistName: "Band", ArtworkURL: "https://art.test/lib/{w}x{h}.jpg"},
	}, "r1", true); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertAppleLibraryItems(ctx, "acct-jp", "playlists", []domain.AppleLibraryItem{
		{ID: "p.priv9", Name: "Night Drive", ArtworkURL: "https://art.test/priv-9"},
	}, "r1", true); err != nil {
		t.Fatal(err)
	}

	resp := m.SubmitBatch(ctx, []string{"album|jp|1783644603", "playlist|jp|p.priv9"}, nil)
	if resp.Accepted != 2 || resp.Results[0].Job == nil || resp.Results[1].Job == nil {
		t.Fatalf("submit = %+v", resp)
	}
	if j := resp.Results[0].Job; j.Title != "Sakana" || j.ArtistName != "Band" || j.ArtworkURL != "https://art.test/lib/{w}x{h}.jpg" {
		t.Fatalf("library album job missing SQLite preview: %+v", j)
	}
	if j := resp.Results[1].Job; j.Title != "Night Drive" || j.ArtworkURL != "https://art.test/priv-9" {
		t.Fatalf("private playlist job missing SQLite preview: %+v", j)
	}

	// 2. In-process preview cache (populated by search/browse/lookup/recognize) prefills catalog album & station jobs.
	m.RememberPreview(JobMetadataTarget{Kind: "album", ID: "2002", Storefront: "us"}, JobMetadata{
		Title: "Search Album", ArtistName: "Artist", ArtworkURL: "https://art.test/search/{w}x{h}.jpg",
		ArtworkColors: domain.ArtworkColors{Bg: "112233", Text1: "ffffff"},
	})
	m.RememberPreview(JobMetadataTarget{Kind: "station", ID: "ra.55", Storefront: "us"}, JobMetadata{
		Title: "Chill Radio", CuratorName: "Apple Music", ArtworkURL: "https://art.test/ra55/{w}x{h}.jpg",
	})
	resp2 := m.SubmitBatch(ctx, []string{"album|us|2002", "station|us|ra.55"}, nil)
	if resp2.Accepted != 2 || resp2.Results[0].Job == nil || resp2.Results[1].Job == nil {
		t.Fatalf("submit2 = %+v", resp2)
	}
	if j := resp2.Results[0].Job; j.Title != "Search Album" || j.ArtworkURL != "https://art.test/search/{w}x{h}.jpg" || j.ArtworkBgColor != "112233" {
		t.Fatalf("search album job missing cached preview: %+v", j)
	}
	if j := resp2.Results[1].Job; j.Title != "Chill Radio" || j.CuratorName != "Apple Music" || j.ArtworkURL != "https://art.test/ra55/{w}x{h}.jpg" {
		t.Fatalf("station job missing cached preview: %+v", j)
	}

	// Verify persisted DB rows (served to GET /downloads/{id} and SSE) carry the exact metadata.
	got, err := store.GetJob(ctx, resp.Results[0].Job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Title != "Sakana" || got.ArtworkURL != "https://art.test/lib/{w}x{h}.jpg" {
		t.Fatalf("persisted job missing prefill: %+v", got)
	}
}

//go:build !js

package ui

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/testkit"
	"amdl/apps/desktop/locales"
	"amdl/internal/accounts"
	"amdl/internal/api"
	"amdl/internal/applelibrary"
	"amdl/internal/applemusic"
	"amdl/internal/client"
	"amdl/internal/config"
	"amdl/internal/db"
	"amdl/internal/db/dbtest"
	"amdl/internal/domain"
	"amdl/internal/events"
	"amdl/internal/jobs"
	"amdl/internal/wrapper"
)

func firstFrameSolidJPEG(t *testing.T, col color.RGBA, side int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, side, side))
	for y := range side {
		for x := range side {
			img.SetRGBA(x, y, col)
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	return buf.Bytes()
}

type firstFrameWrapper struct{}

func (firstFrameWrapper) Status(context.Context) (wrapper.Status, error) {
	return wrapper.Status{
		Ready:    true,
		LoggedIn: true,
		Regions:  []string{"jp"},
	}, nil
}

func (firstFrameWrapper) StartLogin(context.Context, string, string) (wrapper.LoginResult, error) {
	return wrapper.LoginResult{}, nil
}

func (firstFrameWrapper) SubmitTwoStepCode(context.Context, string, string) (wrapper.LoginResult, error) {
	return wrapper.LoginResult{}, nil
}

func (firstFrameWrapper) Logout(context.Context, string) error        { return nil }
func (firstFrameWrapper) LogoutAccount(context.Context, string) error { return nil }

type firstFrameResolvedMeta struct {
	title      string
	artist     string
	curator    string
	artworkURL string
	bgColor    string
}

type firstFrameProcessor struct {
	storefront string
	songAlbums map[string]string
	resolved   map[string]firstFrameResolvedMeta

	mu             sync.Mutex
	entered        map[string]chan struct{}
	releaseResolve chan struct{}
	releaseFinish  chan struct{}
}

func newFirstFrameProcessor(songAlbums map[string]string, resolved map[string]firstFrameResolvedMeta) *firstFrameProcessor {
	return &firstFrameProcessor{
		storefront:     "jp",
		songAlbums:     songAlbums,
		resolved:       resolved,
		entered:        map[string]chan struct{}{},
		releaseResolve: make(chan struct{}),
		releaseFinish:  make(chan struct{}),
	}
}

func (p *firstFrameProcessor) ValidateRequest(_ context.Context, raw string) (jobs.ValidationResult, error) {
	parsed, err := applemusic.ParseWithAlbumTrackMode(raw, string(applemusic.AlbumTrackModeSong))
	if err != nil {
		return jobs.ValidationResult{}, err
	}
	return jobs.ValidationResult{
		Type:       string(parsed.Type),
		Storefront: parsed.Storefront,
		ID:         parsed.ID,
	}, nil
}

func (p *firstFrameProcessor) AccountStorefront(context.Context) (string, error) {
	return p.storefront, nil
}

func (p *firstFrameProcessor) SongAlbumID(_ context.Context, _, songID string) (string, error) {
	if id, ok := p.songAlbums[songID]; ok {
		return id, nil
	}
	return "", applemusic.ErrISRCNotFound(p.storefront, songID)
}

func (p *firstFrameProcessor) ArtistAlbumIDs(context.Context, string, string, string) ([]string, error) {
	return nil, nil
}

func (p *firstFrameProcessor) waitEntered(t *testing.T, jobID string) {
	t.Helper()
	p.mu.Lock()
	ch, ok := p.entered[jobID]
	if !ok {
		ch = make(chan struct{})
		p.entered[jobID] = ch
	}
	p.mu.Unlock()
	select {
	case <-ch:
	case <-time.After(testkit.Stall):
		t.Fatalf("timed out waiting for worker to start resolving job %s", jobID)
	}
}

func (p *firstFrameProcessor) ProcessJob(ctx context.Context, job domain.Job, reporter jobs.Reporter) error {
	// Mirror media.Downloader.processRecordRun: persist initial running job
	// before entering catalog resolution.
	job.Storefront = p.storefront
	if err := reporter.SetJob(ctx, &job); err != nil {
		return err
	}
	p.mu.Lock()
	ch, ok := p.entered[job.ID]
	if !ok {
		ch = make(chan struct{})
		p.entered[job.ID] = ch
	}
	select {
	case <-ch:
	default:
		close(ch)
	}
	p.mu.Unlock()

	select {
	case <-p.releaseResolve:
	case <-ctx.Done():
		return ctx.Err()
	}

	if meta, ok := p.resolved[job.ResourceID]; ok {
		job.Title = meta.title
		job.ArtistName = meta.artist
		job.CuratorName = meta.curator
		job.ArtworkURL = meta.artworkURL
		job.ArtworkBgColor = meta.bgColor
		job.TotalItems = 1
		if rr, ok := reporter.(jobs.RecordReporter); ok {
			now := time.Now().UTC()
			switch job.ResourceKind {
			case domain.ResourceAlbum:
				_ = rr.ApplyAlbumRead(ctx, db.AlbumRead{
					Album: domain.Album{
						ID: job.ResourceID, Name: meta.title, ArtistName: meta.artist,
						Artwork: domain.Artwork{URL: meta.artworkURL, Colors: domain.ArtworkColors{Bg: meta.bgColor}},
					},
					Tracks:     []domain.Track{{SongID: "tr-1", DiscNumber: 1, TrackNumber: 1, SongNumber: 1, Name: "Track 1"}},
					Storefront: p.storefront,
					Now:        now,
				})
			case domain.ResourcePlaylist:
				_ = rr.ApplyPlaylistRead(ctx, db.PlaylistRead{
					Playlist: domain.Playlist{
						ID: job.ResourceID, Name: meta.title, CuratorName: meta.curator,
						Artwork: domain.Artwork{URL: meta.artworkURL, Colors: domain.ArtworkColors{Bg: meta.bgColor}},
					},
					Tracks:     []domain.PlaylistTrack{{Position: 1, SongID: "tr-1", Name: "Track 1"}},
					Storefront: p.storefront,
					Now:        now,
				})
			}
		}
		if err := reporter.SetJob(ctx, &job); err != nil {
			return err
		}
		msg := job.Type
		_ = reporter.Event(ctx, domain.Event{
			JobID:   job.ID,
			Type:    domain.EventResolvedInput,
			Message: msg,
			Payload: domain.MarshalEventPayload(job, map[string]any{"message": msg}),
		})
	}

	select {
	case <-p.releaseFinish:
	case <-ctx.Done():
		return ctx.Err()
	}
	return nil
}

type firstFrameCatalog struct {
	searchAlbums []applemusic.Collection
	albums       map[string]applemusic.Collection
	songs        map[string]applemusic.Song
}

func (c *firstFrameCatalog) SongMetadata(_ context.Context, _, id string) (applemusic.Song, error) {
	if s, ok := c.songs[id]; ok {
		return s, nil
	}
	return applemusic.Song{}, applemusic.ErrISRCNotFound("jp", id)
}

func (c *firstFrameCatalog) SongsByISRC(context.Context, string, string) ([]applemusic.Song, error) {
	return nil, nil
}

func (c *firstFrameCatalog) Album(_ context.Context, _, id string) (applemusic.Collection, error) {
	if col, ok := c.albums[id]; ok {
		return col, nil
	}
	return applemusic.Collection{}, applemusic.ErrISRCNotFound("jp", id)
}

func (c *firstFrameCatalog) Playlist(context.Context, string, string, string) (applemusic.Collection, error) {
	return applemusic.Collection{}, nil
}

func (c *firstFrameCatalog) Station(context.Context, string, string) (applemusic.StationInfo, error) {
	return applemusic.StationInfo{}, nil
}

func (c *firstFrameCatalog) Artist(context.Context, string, string) (applemusic.Artist, error) {
	return applemusic.Artist{}, nil
}

func (c *firstFrameCatalog) SearchSuggestions(context.Context, string, string, int) ([]string, error) {
	return nil, nil
}

func (c *firstFrameCatalog) Search(_ context.Context, _, _ string, _ []applemusic.SearchType, _, _ int, _ string) (applemusic.SearchResults, error) {
	return applemusic.SearchResults{Albums: c.searchAlbums}, nil
}

func (c *firstFrameCatalog) ArtistAlbumsPage(context.Context, string, string, int, int) (applemusic.AlbumPage, error) {
	return applemusic.AlbumPage{}, nil
}

func (c *firstFrameCatalog) ArtistDiscography(context.Context, string, string) (applemusic.ArtistDiscography, error) {
	return applemusic.ArtistDiscography{}, nil
}

type firstFrameObserver struct {
	mu           sync.Mutex
	detailDone   map[string]int
	eventsOpened map[string]int
	startedSent  map[string]bool
	listDone     atomic.Int32
}

func newFirstFrameObserver() *firstFrameObserver {
	return &firstFrameObserver{
		detailDone:   map[string]int{},
		eventsOpened: map[string]int{},
		startedSent:  map[string]bool{},
	}
}

type sseSniffWriter struct {
	http.ResponseWriter
	onWrite func([]byte)
}

func (w *sseSniffWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	if n > 0 && w.onWrite != nil {
		w.onWrite(p[:n])
	}
	return n, err
}

func (w *sseSniffWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (o *firstFrameObserver) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if r.Method == http.MethodGet && strings.HasPrefix(p, "/api/v1/downloads/") && strings.HasSuffix(p, "/events") {
			id := strings.TrimSuffix(strings.TrimPrefix(p, "/api/v1/downloads/"), "/events")
			if id != "" && !strings.Contains(id, "/") {
				o.mu.Lock()
				o.eventsOpened[id]++
				o.mu.Unlock()
				var buf bytes.Buffer
				sw := &sseSniffWriter{
					ResponseWriter: w,
					onWrite: func(chunk []byte) {
						buf.Write(chunk)
						if bytes.Contains(buf.Bytes(), []byte("job_started")) {
							o.mu.Lock()
							o.startedSent[id] = true
							o.mu.Unlock()
						}
					},
				}
				next.ServeHTTP(sw, r)
				return
			}
			next.ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(w, r)
		if r.Method == http.MethodGet && p == "/api/v1/downloads" {
			o.listDone.Add(1)
			return
		}
		if r.Method == http.MethodGet && strings.HasPrefix(p, "/api/v1/downloads/") && !strings.HasSuffix(p, "/events") {
			id := strings.TrimPrefix(p, "/api/v1/downloads/")
			if id != "" && !strings.Contains(id, "/") {
				o.mu.Lock()
				o.detailDone[id]++
				o.mu.Unlock()
			}
		}
	})
}

func (o *firstFrameObserver) hasDetail(jobID string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.detailDone[jobID] > 0
}

func (o *firstFrameObserver) hasEvents(jobID string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.eventsOpened[jobID] > 0
}

func (o *firstFrameObserver) hasStartedEventSent(jobID string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.startedSent[jobID]
}

type firstFrameHarness struct {
	t           *testing.T
	dbStore     *db.Store
	mgr         *jobs.Manager
	proc        *firstFrameProcessor
	obs         *firstFrameObserver
	apiClient   *client.Client
	a           *App
	th          *testkit.Thread
	tt          *ui.Tester
	blockSmall  chan struct{}
	unblockOnce sync.Once
	releaseOnce sync.Once
	finishOnce  sync.Once
}

func (h *firstFrameHarness) releaseResolve() {
	h.releaseOnce.Do(func() { close(h.proc.releaseResolve) })
}

func (h *firstFrameHarness) releaseFinish() {
	h.finishOnce.Do(func() { close(h.proc.releaseFinish) })
}

func (h *firstFrameHarness) unblockSmallArt() {
	h.unblockOnce.Do(func() { close(h.blockSmall) })
}

func (h *firstFrameHarness) step(dt time.Duration) {
	h.th.Drain()
	h.a.SyncStore()
	if dt > 0 {
		h.tt.Advance(dt)
	}
	h.tt.Frame()
}

type colorPredicate struct {
	name  string
	match func(color.RGBA) bool
}

var (
	wantRed = colorPredicate{
		name:  "red",
		match: func(c color.RGBA) bool { return c.R >= 180 && c.G <= 80 && c.B <= 80 },
	}
	wantGreen = colorPredicate{
		name:  "green",
		match: func(c color.RGBA) bool { return c.G >= 165 && c.R <= 85 && c.B <= 95 },
	}
	wantOrange = colorPredicate{
		name:  "orange",
		match: func(c color.RGBA) bool { return c.R >= 185 && c.G >= 95 && c.B <= 75 },
	}
	wantMagenta = colorPredicate{
		name:  "magenta",
		match: func(c color.RGBA) bool { return c.R >= 175 && c.G <= 90 && c.B >= 150 },
	}
)

func newFirstFrameHarness(
	t *testing.T,
	cat *firstFrameCatalog,
	proc *firstFrameProcessor,
	images map[string][]byte,
	blockSmallSubstr map[string]bool,
	seed func(context.Context, *db.Store),
) *firstFrameHarness {
	t.Helper()
	ctx := context.Background()
	dbStore := dbtest.Open(t)
	now := time.Now().UTC()
	if _, err := dbStore.SyncAccounts(ctx, db.AccountDiscovery{
		Seen:     []db.SeenAccount{{ID: "acct-jp", Name: "JP", Region: "jp"}},
		Complete: true,
		Now:      now,
	}); err != nil {
		t.Fatalf("SyncAccounts: %v", err)
	}
	if seed != nil {
		seed(ctx, dbStore)
	}

	cfg := config.Default()
	cfg.Catalog.DefaultStorefront = "jp"
	cfg.Download.MaxRunningJobs = 4
	cfg.Download.QualityPriority = []string{"alac", "aac"}
	cfgStore := config.NewStore(cfg)
	logger := slog.New(slog.DiscardHandler)
	hub := events.NewHub()
	mgr := jobs.NewManager(dbStore, hub, proc, 4, logger)
	mgr.SetConfig(cfgStore.Get)
	mgr.SetCatalog(proc)

	wrapSvc := firstFrameWrapper{}
	accSvc := accounts.New(dbStore, wrapSvc, nil, cfgStore.Get, logger)
	if err := accSvc.Load(ctx); err != nil {
		t.Fatalf("accounts.Load: %v", err)
	}
	appleLib := applelibrary.NewSet(cfgStore, nil, nil, dbStore, accSvc, logger)
	appleLib.Refresh(ctx)

	apiServer, err := api.New(api.Deps{
		Config:       cfgStore,
		Store:        dbStore,
		Hub:          hub,
		Manager:      mgr,
		Logger:       logger,
		Wrapper:      wrapSvc,
		Quality:      struct{ api.QualityService }{},
		LibrarySync:  struct{ api.LibrarySyncService }{},
		Accounts:     accSvc,
		AppleLibrary: appleLib,
		Catalog:      cat,
	})
	if err != nil {
		t.Fatalf("api.New: %v", err)
	}

	mgr.Start(context.Background())

	obs := newFirstFrameObserver()
	ts := httptest.NewServer(obs.wrap(apiServer.Routes()))

	blockSmall := make(chan struct{})
	artRT := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, "128x128") {
			blocked := len(blockSmallSubstr) == 0
			for sub := range blockSmallSubstr {
				if strings.Contains(r.URL.Path, sub) {
					blocked = true
					break
				}
			}
			if blocked {
				select {
				case <-blockSmall:
				case <-r.Context().Done():
					return nil, r.Context().Err()
				}
			}
		}
		for sub, body := range images {
			if strings.Contains(r.URL.Path, sub) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(bytes.NewReader(body)),
					Header:     http.Header{"Content-Type": []string{"image/jpeg"}},
				}, nil
			}
		}
		return &http.Response{
			StatusCode: http.StatusNotFound,
			Body:       io.NopCloser(bytes.NewReader(nil)),
			Header:     make(http.Header),
		}, nil
	})

	apiClient, err := client.New(ts.URL)
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}

	h := &firstFrameHarness{
		t:          t,
		dbStore:    dbStore,
		mgr:        mgr,
		proc:       proc,
		obs:        obs,
		apiClient:  apiClient,
		blockSmall: blockSmall,
	}

	// Register cleanups in reverse shutdown order (LIFO):
	// Store.Close -> EndStreams -> unblock workers -> ts.Close -> mgr.Shutdown -> dbStore.Close.
	t.Cleanup(func() {
		h.unblockSmallArt()
		h.releaseResolve()
		h.releaseFinish()
		_ = mgr.Shutdown(context.Background())
	})
	t.Cleanup(ts.Close)
	t.Cleanup(apiServer.EndStreams)

	a, th := threadAppOn(t, remoteSettings(), apiClient, artRT)
	a.Theme = "dark"
	a.PageMotion = false
	tt := ui.NewTester(a.View, 1280, 800)
	tt.SetScale(1)
	tt.SetDark(true)
	t.Cleanup(tt.Close)
	h.a = a
	h.th = th
	h.tt = tt

	// Wait for real overview SSE and initial accounts load to go live.
	th.Until(func() bool {
		tt.Frame()
		return a.Store.Conn.Phase == client.Live && a.Store.Loaded && len(a.Store.Server.Accounts) == 1
	})
	return h
}

// assertSingleNowWindow enforces the cross-window frame-by-frame invariant from
// click through POST response, real worker claim, overview SSE, GET /downloads/{id},
// per-job SSE job_started, and an explicit GET /downloads snapshot refresh —
// all BEFORE catalog resolution completes and while 128px artwork stays blocked.
func (h *firstFrameHarness) assertSingleNowWindow(wantResourceID, wantTitle string, wantCol colorPredicate, expectSmallBlocked bool) *store.Job {
	h.t.Helper()

	var job *store.Job
	checkJobMeta := func(phase string) {
		h.t.Helper()
		cur := h.a.Store.Job(job.ID)
		if cur == nil {
			h.t.Fatalf("%s: job %s disappeared from store", phase, job.ID)
		}
		if cur.Title != wantTitle {
			h.t.Fatalf("%s: job title = %q (input=%q), want %q (must never fall back to raw URL)", phase, cur.Title, cur.Input, wantTitle)
		}
		if cur.ArtworkURL == "" {
			h.t.Fatalf("%s: job artwork URL is empty before catalog resolution", phase)
		}
		if expectSmallBlocked && h.a.Art.Peek(cur.ArtworkURL, 80) != nil {
			h.t.Fatalf("%s: 128px bucket unexpectedly loaded while blocked", phase)
		}
	}

	// 1. Wait for the job to enter the desktop Store via real POST / overview SSE
	// and for the real backend worker to transition it to JobRunning (when nowCard mounts).
	h.th.Until(func() bool {
		h.tt.Frame()
		for _, j := range h.a.Store.Jobs {
			if j.ResourceID == wantResourceID {
				job = j
				checkJobMeta("job-created")
				if j.Status == domain.JobRunning {
					return true
				}
			}
		}
		return false
	})

	checkFrame := func(phase string, fullOpacity bool) {
		h.t.Helper()
		checkJobMeta(phase)
		if fullOpacity {
			card, ok := h.tt.Find(locales.SidebarDownloadingNow())
			if !ok {
				h.t.Fatalf("%s: nowCard not rendered: %q", phase, h.tt.Texts())
			}
			// Sidebar card must display the authoritative title, never a raw music.apple.com URL.
			if !h.tt.HasText(wantTitle) {
				h.t.Fatalf("%s: nowCard missing title %q in %q", phase, wantTitle, h.tt.Texts())
			}
			for _, txt := range h.tt.Texts() {
				if strings.Contains(txt, "https://music.apple.com") {
					h.t.Fatalf("%s: raw URL flashed in UI: %q", phase, txt)
				}
			}
			if img := captureFrameForPixelCheck(h.t, h.tt); img != nil {
				cx, cy := int(card.X+8+20), int(card.Y+8+20)
				px := img.RGBAAt(cx, cy)
				if !wantCol.match(px) {
					h.t.Fatalf("%s: nowCard cover pixel at (%d,%d) = %v, want %s artwork (not placeholder)", phase, cx, cy, px, wantCol.name)
				}
			}
		}
	}

	// 2. Slide open frame-by-frame (every 16ms) checking metadata invariants on
	// every single frame, and full-opacity pixels as soon as nowSlot opens.
	for elapsed := time.Duration(0); elapsed < sidebarSlide+32*time.Millisecond; elapsed += 16 * time.Millisecond {
		h.step(16 * time.Millisecond)
		checkFrame("slide-open", elapsed >= sidebarSlide)
	}

	// 3. Wait for real backend worker claim + GET /downloads/{id} + per-job SSE
	// stream subscription to ALL complete BEFORE catalog resolution finishes.
	h.proc.waitEntered(h.t, job.ID)
	deadline := time.Now().Add(testkit.Stall)
	for {
		h.step(16 * time.Millisecond)
		checkFrame("pre-resolve-running", true)
		cur := h.a.Store.Job(job.ID)
		if cur != nil && cur.Status == domain.JobRunning && h.obs.hasDetail(job.ID) && h.obs.hasEvents(job.ID) {
			break
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("timed out waiting for real backend detail+SSE sync: status=%v detail=%v events=%v",
				cur.Status, h.obs.hasDetail(job.ID), h.obs.hasEvents(job.ID))
		}
		time.Sleep(5 * time.Millisecond)
	}

	// 4. Exercise the live per-job SSE job_started event path with the real
	// persisted SQLite job payload (strictly after snapshotCursor, mirroring
	// job_started arriving over /downloads/{id}/events after GET /downloads/{id}).
	storedJob, err := h.dbStore.GetJob(context.Background(), job.ID)
	if err != nil {
		h.t.Fatalf("GetJob(%s): %v", job.ID, err)
	}
	if err := h.mgr.Event(context.Background(), domain.Event{
		JobID:   job.ID,
		Type:    domain.EventJobStarted,
		Message: "job started",
		Payload: domain.MarshalEventPayload(storedJob, map[string]any{"message": "job started"}),
	}); err != nil {
		h.t.Fatalf("emit job_started: %v", err)
	}
	deadline = time.Now().Add(testkit.Stall)
	for {
		h.step(16 * time.Millisecond)
		checkFrame("post-job-started-sse", true)
		if h.obs.hasStartedEventSent(job.ID) && len(h.a.Store.Job(job.ID).Activity) > 0 {
			for range 3 {
				h.step(16 * time.Millisecond)
				checkFrame("post-job-started-settled", true)
			}
			break
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("timed out waiting for live per-job SSE job_started delivery: sent=%v activity=%d",
				h.obs.hasStartedEventSent(job.ID), len(h.a.Store.Job(job.ID).Activity))
		}
		time.Sleep(5 * time.Millisecond)
	}

	// 5. Exercise a real GET /api/v1/downloads snapshot refresh while still unresolved
	// (mirrors SSE reconnect / full snapshot overwrite path).
	list, err := h.apiClient.Downloads(context.Background(), client.ListQuery{})
	if err != nil {
		h.t.Fatalf("real GET /api/v1/downloads snapshot: %v", err)
	}
	h.a.Store.ApplySnapshot(list)
	for range 4 {
		h.step(16 * time.Millisecond)
		checkFrame("post-snapshot-refresh", true)
	}
	return h.a.Store.Job(job.ID)
}

// TestDownloadStartShowsCachedArtworkAcrossRealBackendWindow verifies against
// a real in-memory backend (SQLite, jobs.Manager, api.Server, real HTTP +
// global/per-job SSE) that starting a download from every major UI entry point
// renders the cached cover artwork and authoritative title on frame 1 and
// preserves them across every single frame through POST response, worker claim,
// GET /downloads/{id}, per-job SSE job_started, and list snapshot refresh
// before catalog resolution finishes — even while the 128px bucket is blocked.
func TestDownloadStartShowsCachedArtworkAcrossRealBackendWindow(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	redArt := "https://cdn.test/ff-red/{w}x{h}bb.jpg"
	greenArt := "https://cdn.test/ff-green/{w}x{h}bb.jpg"
	orangeFixedArt := "https://cdn.test/ff-orange/private-cover?X-Amz-Signature=sig1"
	magentaArt := "https://cdn.test/ff-magenta/{w}x{h}bb.jpg"

	images := map[string][]byte{
		"ff-red":     firstFrameSolidJPEG(t, color.RGBA{235, 30, 30, 255}, 512),
		"ff-green":   firstFrameSolidJPEG(t, color.RGBA{30, 220, 60, 255}, 512),
		"ff-orange":  firstFrameSolidJPEG(t, color.RGBA{240, 140, 20, 255}, 512),
		"ff-magenta": firstFrameSolidJPEG(t, color.RGBA{225, 40, 200, 255}, 512),
	}

	t.Run("library_album_tile_click_and_cross_url_resolution", func(t *testing.T) {
		albURL := "https://music.apple.com/jp/album/red-lib/1783644603"
		proc := newFirstFrameProcessor(nil, map[string]firstFrameResolvedMeta{
			"1783644603": {
				title:      "Red Library Album",
				artist:     "Band",
				artworkURL: greenArt, // Different catalog artwork URL on resolution.
				bgColor:    "0000ff",
			},
		})
		h := newFirstFrameHarness(t, &firstFrameCatalog{}, proc, images, nil, func(ctx context.Context, s *db.Store) {
			if _, err := s.UpsertAppleLibraryItems(ctx, "acct-jp", "albums", []domain.AppleLibraryItem{{
				ID: "l.red1", CatalogID: "1783644603", URL: albURL,
				Name: "Red Library Album", ArtistName: "Band", ArtworkURL: redArt, TrackCount: 10,
			}}, "sync-1", true); err != nil {
				t.Fatal(err)
			}
		})

		h.a.Go(ScreenLibrary)
		h.th.Until(func() bool {
			h.tt.Frame()
			return h.tt.HasText("Red Library Album") && h.a.Art.Preview(redArt) != nil
		})
		if h.a.Art.Peek(redArt, 80) != nil {
			t.Fatal("expected 128px bucket to remain uncached before clicking download")
		}

		tileRect, ok := h.tt.Find("Red Library Album")
		if !ok {
			t.Fatalf("library tile not rendered: %q", h.tt.Texts())
		}
		h.tt.MoveTo(ui.Point{X: tileRect.X + tileRect.W/2, Y: tileRect.Y + tileRect.H/2})
		h.step(150 * time.Millisecond)
		if err := h.tt.Click(locales.TileDownloadItem("Red Library Album")); err != nil {
			t.Fatalf("click library tile download button: %v", err)
		}

		job := h.assertSingleNowWindow("1783644603", "Red Library Album", wantRed, true)

		// Now let catalog resolution complete with a DIFFERENT artwork URL (greenArt)
		// while 128px stays blocked: the cover must hold red (never flash blue
		// placeholder) until greenArt decodes after unblocking 128px.
		h.releaseResolve()
		h.th.Until(func() bool {
			h.tt.Frame()
			cur := h.a.Store.Job(job.ID)
			return cur != nil && cur.ArtworkURL == greenArt
		})
		for range 4 {
			h.step(16 * time.Millisecond)
			if img := captureFrameForPixelCheck(t, h.tt); img != nil {
				card, _ := h.tt.Find(locales.SidebarDownloadingNow())
				px := img.RGBAAt(int(card.X+8+20), int(card.Y+8+20))
				if !wantRed.match(px) {
					t.Fatalf("cross-URL switch flashed placeholder while new 128px blocked: pixel=%v, want carried red", px)
				}
			}
		}

		h.unblockSmallArt()
		h.th.Until(func() bool {
			h.tt.Frame()
			return h.a.Art.Peek(greenArt, 80) != nil
		})
		h.step(300 * time.Millisecond)
		if img := captureFrameForPixelCheck(t, h.tt); img != nil {
			card, _ := h.tt.Find(locales.SidebarDownloadingNow())
			px := img.RGBAAt(int(card.X+8+20), int(card.Y+8+20))
			if !wantGreen.match(px) {
				t.Fatalf("after new catalog artwork decoded pixel=%v, want green", px)
			}
		}
	})

	t.Run("library_private_playlist_tile_click", func(t *testing.T) {
		plURL := "https://music.apple.com/jp/playlist/p.priv1"
		proc := newFirstFrameProcessor(nil, map[string]firstFrameResolvedMeta{
			"p.priv1": {
				title:      "Night Drive Mix",
				artworkURL: orangeFixedArt,
				bgColor:    "0000ff",
			},
		})
		h := newFirstFrameHarness(t, &firstFrameCatalog{}, proc, images, nil, func(ctx context.Context, s *db.Store) {
			if _, err := s.UpsertAppleLibraryItems(ctx, "acct-jp", "playlists", []domain.AppleLibraryItem{{
				ID: "p.priv1", URL: plURL, Name: "Night Drive Mix", ArtworkURL: orangeFixedArt, TrackCount: 8,
			}}, "sync-1", true); err != nil {
				t.Fatal(err)
			}
		})

		h.a.Go(ScreenLibrary)
		h.a.Store.SetAppleKind("playlists")
		h.a.SyncStore()
		h.th.Until(func() bool {
			h.tt.Frame()
			return h.tt.HasText("Night Drive Mix") && h.a.Art.Peek(orangeFixedArt, 256) != nil
		})

		tileRect, ok := h.tt.Find("Night Drive Mix")
		if !ok {
			t.Fatalf("playlist tile not rendered: %q", h.tt.Texts())
		}
		h.tt.MoveTo(ui.Point{X: tileRect.X + tileRect.W/2, Y: tileRect.Y + tileRect.H/2})
		h.step(150 * time.Millisecond)
		if err := h.tt.Click(locales.TileDownloadItem("Night Drive Mix")); err != nil {
			t.Fatalf("click library playlist download button: %v", err)
		}

		// Fixed presigned URL shares one cache entry across sizes, so expectSmallBlocked is false.
		h.assertSingleNowWindow("p.priv1", "Night Drive Mix", wantOrange, false)
	})

	t.Run("library_song_row_click", func(t *testing.T) {
		songURL := "https://music.apple.com/jp/song/sakana-track/9001"
		albURL := "https://music.apple.com/jp/album/sakana-album/1783644604"
		proc := newFirstFrameProcessor(
			map[string]string{"9001": "1783644604"},
			map[string]firstFrameResolvedMeta{
				"1783644604": {
					title:      "Sakana Album",
					artist:     "Sakanaction",
					artworkURL: magentaArt,
					bgColor:    "0000ff",
				},
			},
		)
		// Song row thumbnails themselves use bucket 128px, so allow magentaArt
		// 128px (already decoded by the song row before the user clicks download).
		h := newFirstFrameHarness(t, &firstFrameCatalog{}, proc, images, map[string]bool{"ff-red": true}, func(ctx context.Context, s *db.Store) {
			if _, err := s.UpsertAppleLibraryItems(ctx, "acct-jp", "albums", []domain.AppleLibraryItem{{
				ID: "l.mag1", CatalogID: "1783644604", URL: albURL,
				Name: "Sakana Album", ArtistName: "Sakanaction", ArtworkURL: magentaArt, TrackCount: 10,
			}}, "sync-1", true); err != nil {
				t.Fatal(err)
			}
			if _, err := s.UpsertAppleLibraryItems(ctx, "acct-jp", "songs", []domain.AppleLibraryItem{{
				ID: "i.s1", CatalogID: "9001", URL: songURL,
				Name: "Sakana Song", ArtistName: "Sakanaction", AlbumName: "Sakana Album", ArtworkURL: magentaArt,
			}}, "sync-1", true); err != nil {
				t.Fatal(err)
			}
		})

		h.a.Go(ScreenLibrary)
		h.a.Store.SetAppleKind("songs")
		h.a.SyncStore()
		h.th.Until(func() bool {
			h.tt.Frame()
			return h.tt.HasText("Sakana Song") && h.a.Art.Peek(magentaArt, 80) != nil
		})
		if err := h.tt.Click(locales.TileDownloadItem("Sakana Song")); err != nil {
			t.Fatalf("click library song download button: %v", err)
		}

		// Song download creates an album run: must show the album's title ("Sakana Album"),
		// never the song title or raw URL, with magenta cover on frame 1.
		h.assertSingleNowWindow("1783644604", "Sakana Album", wantMagenta, false)
	})

	t.Run("search_album_card_click", func(t *testing.T) {
		albURL := "https://music.apple.com/jp/album/search-red/1783644605"
		cat := &firstFrameCatalog{
			searchAlbums: []applemusic.Collection{{
				ID:            "1783644605",
				Type:          applemusic.TypeAlbum,
				Name:          "Search Red Album",
				Artist:        "Band",
				URL:           albURL,
				ArtworkURL:    redArt,
				ArtworkColors: applemusic.ArtworkColors{BgColor: "0000ff"},
				TrackCount:    12,
			}},
		}
		proc := newFirstFrameProcessor(nil, map[string]firstFrameResolvedMeta{
			"1783644605": {title: "Search Red Album", artist: "Band", artworkURL: redArt, bgColor: "0000ff"},
		})
		h := newFirstFrameHarness(t, cat, proc, images, nil, nil)

		h.a.Go(ScreenHome)
		h.a.Store.SetOmniText("search red")
		h.a.SyncStore()
		h.th.Until(func() bool {
			h.tt.Frame()
			return h.a.Store.Search.Status == store.SearchReady && h.tt.HasText("Search Red Album") && h.a.Art.Preview(redArt) != nil
		})
		if h.a.Art.Peek(redArt, 80) != nil {
			t.Fatal("expected 128px bucket to remain uncached before clicking search download")
		}

		tileRect, ok := h.tt.Find("Search Red Album")
		if !ok {
			t.Fatalf("search album card not rendered: %q", h.tt.Texts())
		}
		h.tt.MoveTo(ui.Point{X: tileRect.X + tileRect.W/2, Y: tileRect.Y + tileRect.H/2})
		h.step(150 * time.Millisecond)
		if err := h.tt.Click(locales.TileDownloadItem("Search Red Album")); err != nil {
			t.Fatalf("click search album download button: %v", err)
		}

		h.assertSingleNowWindow("1783644605", "Search Red Album", wantRed, true)
	})

	t.Run("home_link_lookup_preview_click", func(t *testing.T) {
		albURL := "https://music.apple.com/jp/album/lookup-green/1783644610"
		cat := &firstFrameCatalog{
			albums: map[string]applemusic.Collection{
				"1783644610": {
					ID:            "1783644610",
					Type:          applemusic.TypeAlbum,
					Name:          "Lookup Green Album",
					Artist:        "Band",
					URL:           albURL,
					ArtworkURL:    greenArt,
					ArtworkColors: applemusic.ArtworkColors{BgColor: "0000ff"},
					TrackCount:    9,
				},
			},
		}
		proc := newFirstFrameProcessor(nil, map[string]firstFrameResolvedMeta{
			"1783644610": {title: "Lookup Green Album", artist: "Band", artworkURL: greenArt, bgColor: "0000ff"},
		})
		// Link preview cards themselves use bucket 128px (ArtPx 128 / 72), so
		// allow greenArt 128px while still exercising the full real-backend window.
		h := newFirstFrameHarness(t, cat, proc, images, map[string]bool{"ff-red": true}, nil)

		h.a.Go(ScreenHome)
		h.a.Store.SetOmniText(albURL)
		h.a.SyncStore()
		h.th.Until(func() bool {
			h.tt.Frame()
			return h.tt.HasText("Lookup Green Album") && h.a.Art.Preview(greenArt) != nil
		})

		cta := locales.LinkDownloadWithNoun(locales.CountAlbums(1))
		if err := h.tt.Click(cta); err != nil {
			t.Fatalf("click home link download CTA %q: %v (texts=%q)", cta, err, h.tt.Texts())
		}

		h.assertSingleNowWindow("1783644610", "Lookup Green Album", wantGreen, false)
	})

	t.Run("album_page_and_batch_stacked_covers", func(t *testing.T) {
		libURL := "https://music.apple.com/jp/album/red-lib/1783644603"
		detailURL := "https://music.apple.com/jp/album/detail-green/1783644620"
		cat := &firstFrameCatalog{
			albums: map[string]applemusic.Collection{
				"1783644620": {
					ID:            "1783644620",
					Type:          applemusic.TypeAlbum,
					Name:          "Detail Green Album",
					Artist:        "Band",
					URL:           detailURL,
					ArtworkURL:    greenArt,
					ArtworkColors: applemusic.ArtworkColors{BgColor: "0000ff"},
					TrackCount:    6,
					Tracks:        []applemusic.Song{{ID: "s-1", Name: "Opening", TrackNumber: 1, DiscNumber: 1}},
				},
			},
		}
		proc := newFirstFrameProcessor(nil, map[string]firstFrameResolvedMeta{
			"1783644603": {title: "Red Library Album", artist: "Band", artworkURL: redArt, bgColor: "0000ff"},
			"1783644620": {title: "Detail Green Album", artist: "Band", artworkURL: greenArt, bgColor: "0000ff"},
		})
		h := newFirstFrameHarness(t, cat, proc, images, nil, func(ctx context.Context, s *db.Store) {
			if _, err := s.UpsertAppleLibraryItems(ctx, "acct-jp", "albums", []domain.AppleLibraryItem{{
				ID: "l.red1", CatalogID: "1783644603", URL: libURL,
				Name: "Red Library Album", ArtistName: "Band", ArtworkURL: redArt, TrackCount: 10,
			}}, "sync-1", true); err != nil {
				t.Fatal(err)
			}
		})

		// 1. Start first album from Library tile so nowCard is running with redArt.
		h.a.Go(ScreenLibrary)
		h.th.Until(func() bool {
			h.tt.Frame()
			return h.tt.HasText("Red Library Album") && h.a.Art.Preview(redArt) != nil
		})
		tileRect, _ := h.tt.Find("Red Library Album")
		h.tt.MoveTo(ui.Point{X: tileRect.X + tileRect.W/2, Y: tileRect.Y + tileRect.H/2})
		h.step(150 * time.Millisecond)
		if err := h.tt.Click(locales.TileDownloadItem("Red Library Album")); err != nil {
			t.Fatalf("click first library album: %v", err)
		}
		h.assertSingleNowWindow("1783644603", "Red Library Album", wantRed, true)

		// 2. Open second album via real GET /api/v1/albums/{id}, decode its cover,
		// then click the Album Page download button -> sidebar switches to batchCard.
		h.a.OpenAlbum(client.SearchHit{
			ID: "1783644620", Type: "album", Name: "Detail Green Album", ArtistName: "Band",
			URL: detailURL, ArtworkURL: greenArt, ArtworkBgColor: "0000ff",
		})
		h.a.SyncStore()
		h.th.Until(func() bool {
			h.tt.Frame()
			return h.a.Store.Search.Album.Status == store.SearchReady && h.a.Art.Preview(greenArt) != nil
		})
		if h.a.Art.Peek(greenArt, 80) != nil {
			t.Fatal("expected 128px bucket of detail album to remain uncached before clicking download")
		}
		if err := h.tt.Click(locales.TileDownloadItem("Detail Green Album")); err != nil {
			t.Fatalf("click album page download button: %v", err)
		}

		// Wait for second job to arrive and complete real detail + per-job SSE sync.
		var job2 *store.Job
		h.th.Until(func() bool {
			h.tt.Frame()
			for _, j := range h.a.Store.Jobs {
				if j.ResourceID == "1783644620" {
					job2 = j
					return true
				}
			}
			return false
		})
		h.proc.waitEntered(h.t, job2.ID)
		deadline := time.Now().Add(testkit.Stall)
		for {
			h.step(16 * time.Millisecond)
			cur := h.a.Store.Job(job2.ID)
			if cur == nil || cur.Title != "Detail Green Album" || cur.ArtworkURL == "" {
				h.t.Fatalf("batch job2 lost metadata before resolution: %+v", cur)
			}
			if h.a.Art.Peek(redArt, 80) != nil || h.a.Art.Peek(greenArt, 80) != nil {
				h.t.Fatal("128px bucket unexpectedly loaded while blocked during batch test")
			}
			if img := captureFrameForPixelCheck(t, h.tt); img != nil {
				batchRect, ok := h.tt.Find(locales.SidebarDownloadingNow())
				if !ok {
					h.t.Fatalf("batchCard not rendered: %q", h.tt.Texts())
				}
				leadPx := img.RGBAAt(int(batchRect.X+8+24), int(batchRect.Y+8+16))
				secondPx := img.RGBAAt(int(batchRect.X+8+6), int(batchRect.Y+8+34))
				if !wantRed.match(leadPx) && !wantGreen.match(leadPx) {
					h.t.Fatalf("batchCard lead cover flashed placeholder: %v", leadPx)
				}
				if !wantRed.match(secondPx) && !wantGreen.match(secondPx) {
					h.t.Fatalf("batchCard second cover flashed placeholder: %v", secondPx)
				}
				if wantRed.match(leadPx) == wantRed.match(secondPx) {
					h.t.Fatalf("batchCard stacked covers showed duplicate color instead of red+green: lead=%v second=%v", leadPx, secondPx)
				}
			}
			if cur.Status == domain.JobRunning && h.obs.hasDetail(job2.ID) && h.obs.hasEvents(job2.ID) {
				break
			}
			if time.Now().After(deadline) {
				h.t.Fatalf("timed out waiting for batch job2 detail+SSE sync")
			}
			time.Sleep(5 * time.Millisecond)
		}
	})
}

//go:build !js

package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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
	"amdl/internal/librarysync"
	"amdl/internal/media"
	"amdl/internal/wrapper"
)

// massOSTCatalog generates deterministic 2-disc OST albums on demand.
type massOSTCatalog struct {
	tracksPerAlbum int
}

func (c *massOSTCatalog) makeAlbum(id string) (applemusic.Collection, bool) {
	n, err := strconv.Atoi(id)
	if err != nil || n <= 0 {
		return applemusic.Collection{}, false
	}
	title := fmt.Sprintf("Original Soundtrack Vol. %03d (2-Disc Edition)", n)
	artist := fmt.Sprintf("OST Composer %02d", n%32)
	perDisc := max(1, c.tracksPerAlbum/2)
	tracks := make([]applemusic.Song, c.tracksPerAlbum)
	for i := range c.tracksPerAlbum {
		disc := 1
		trackNo := i + 1
		if i >= perDisc {
			disc = 2
			trackNo = i - perDisc + 1
		}
		tracks[i] = applemusic.Song{
			ID:               fmt.Sprintf("ost%04dtr%03d", n, i+1),
			Name:             fmt.Sprintf("Disc %d - Cue %02d", disc, trackNo),
			ArtistName:       artist,
			AlbumID:          id,
			AlbumName:        title,
			AlbumArtist:      artist,
			TrackNumber:      trackNo,
			TrackCount:       perDisc,
			DiscNumber:       disc,
			DiscCount:        2,
			DurationInMillis: 195_000,
			ArtworkURL:       "https://example.com/{w}x{h}.jpg",
		}
	}
	return applemusic.Collection{
		ID:         id,
		Type:       applemusic.TypeAlbum,
		Name:       title,
		Artist:     artist,
		TrackCount: c.tracksPerAlbum,
		ArtworkURL: "https://example.com/{w}x{h}.jpg",
		Tracks:     tracks,
	}, true
}

func (c *massOSTCatalog) Album(_ context.Context, _, id string) (applemusic.Collection, error) {
	if alb, ok := c.makeAlbum(id); ok {
		return alb, nil
	}
	return applemusic.Collection{}, errors.New("album not found")
}

func (c *massOSTCatalog) SongMetadata(_ context.Context, _, id string) (applemusic.Song, error) {
	if strings.HasPrefix(id, "ost") && len(id) == 12 {
		albNum, err := strconv.Atoi(id[3:7])
		if err == nil {
			if alb, ok := c.makeAlbum(strconv.Itoa(albNum)); ok {
				for _, tr := range alb.Tracks {
					if tr.ID == id {
						return tr, nil
					}
				}
			}
		}
	}
	return applemusic.Song{}, errors.New("song not found")
}

func (c *massOSTCatalog) SongsByISRC(context.Context, string, string) ([]applemusic.Song, error) {
	return nil, nil
}
func (c *massOSTCatalog) Playlist(context.Context, string, string, string) (applemusic.Collection, error) {
	return applemusic.Collection{}, errors.New("not implemented")
}
func (c *massOSTCatalog) StationTracks(context.Context, string, string, string) (applemusic.Collection, error) {
	return applemusic.Collection{}, errors.New("not implemented")
}
func (c *massOSTCatalog) Station(context.Context, string, string) (applemusic.StationInfo, error) {
	return applemusic.StationInfo{}, errors.New("not implemented")
}
func (c *massOSTCatalog) ArtistAlbums(context.Context, string, string) (applemusic.ArtistAlbums, error) {
	return applemusic.ArtistAlbums{}, errors.New("not implemented")
}
func (c *massOSTCatalog) ArtistAlbumsPage(context.Context, string, string, int, int) (applemusic.AlbumPage, error) {
	return applemusic.AlbumPage{}, errors.New("not implemented")
}
func (c *massOSTCatalog) ArtistDiscography(context.Context, string, string) (applemusic.ArtistDiscography, error) {
	return applemusic.ArtistDiscography{}, errors.New("not implemented")
}
func (c *massOSTCatalog) Artist(context.Context, string, string) (applemusic.Artist, error) {
	return applemusic.Artist{}, nil
}
func (c *massOSTCatalog) SearchSuggestions(context.Context, string, string, int) ([]string, error) {
	return nil, nil
}

func (c *massOSTCatalog) Search(context.Context, string, string, []applemusic.SearchType, int, int, string) (applemusic.SearchResults, error) {
	return applemusic.SearchResults{}, nil
}
func (c *massOSTCatalog) FetchCover(context.Context, []string, string, string) ([]byte, error) {
	return nil, nil
}
func (c *massOSTCatalog) MotionArtworkViaWebToken(context.Context, string, string) (applemusic.MotionArtwork, error) {
	return applemusic.MotionArtwork{}, errors.New("no motion artwork")
}
func (c *massOSTCatalog) PlaylistMotionArtworkViaWebToken(context.Context, string, string) (applemusic.MotionArtwork, error) {
	return applemusic.MotionArtwork{}, errors.New("no motion artwork")
}

// ostSimProcessor drives the complete real SQLite WAL Group Commit + jobs.Manager +
// RecordReporter + events.Hub + api.Server HTTP/SSE pipeline for multi-disc OST
// album runs without modifying internal/media or sleeping 650ms per simulated track.
type ostSimProcessor struct {
	cat          *massOSTCatalog
	downloadsDir string
	parallelism  int
}

type itemProgressPublisher interface {
	PublishItemProgress(ctx context.Context, item *domain.JobItem, buildEvent func() domain.Event) error
}

func (p *ostSimProcessor) AccountStorefront(context.Context) (string, error) {
	return "us", nil
}

func (p *ostSimProcessor) SongAlbumID(_ context.Context, _, songID string) (string, error) {
	song, err := p.cat.SongMetadata(context.Background(), "us", songID)
	if err != nil {
		return "", err
	}
	return song.AlbumID, nil
}

func (p *ostSimProcessor) ArtistAlbumIDs(context.Context, string, string, string) ([]string, error) {
	return nil, nil
}

func (p *ostSimProcessor) ValidateRequest(_ context.Context, url string) (jobs.ValidationResult, error) {
	parsed, err := applemusic.ParseWithAlbumTrackMode(url, "album")
	if err != nil {
		return jobs.ValidationResult{}, &jobs.RequestError{Code: "invalid_url", Message: err.Error(), Cause: err}
	}
	return jobs.ValidationResult{
		Type:       string(parsed.Type),
		Storefront: parsed.Storefront,
		ID:         parsed.ID,
	}, nil
}

func (p *ostSimProcessor) ProcessJob(ctx context.Context, job domain.Job, reporter jobs.Reporter) error {
	rec, ok := reporter.(jobs.RecordReporter)
	if !ok {
		return errors.New("expected RecordReporter for album run")
	}
	pub, _ := reporter.(itemProgressPublisher)

	col, err := p.cat.Album(ctx, "us", job.ResourceID)
	if err != nil {
		return err
	}
	tracks := make([]domain.Track, len(col.Tracks))
	songByID := make(map[string]applemusic.Song, len(col.Tracks))
	for i, tr := range col.Tracks {
		songByID[tr.ID] = tr
		tracks[i] = domain.Track{
			AlbumID:      col.ID,
			SongID:       tr.ID,
			DiscNumber:   tr.DiscNumber,
			TrackNumber:  tr.TrackNumber,
			SongNumber:   i + 1,
			Name:         tr.Name,
			ArtistName:   tr.ArtistName,
			DurationMS:   tr.DurationInMillis,
			Wanted:       true,
			Availability: domain.Available,
			ListPosition: i + 1,
		}
	}
	now := time.Now().UTC()
	if err := rec.ApplyAlbumRead(ctx, db.AlbumRead{
		Album: domain.Album{
			ID:                col.ID,
			Name:              col.Name,
			ArtistName:        col.Artist,
			Artwork:           domain.Artwork{URL: col.ArtworkURL},
			ReleaseTrackCount: len(col.Tracks),
		},
		Tracks:     tracks,
		Storefront: "us",
		Now:        now,
	}); err != nil {
		return err
	}
	plan, err := rec.PlanRun(ctx, job)
	if err != nil {
		return err
	}
	items, err := rec.ListItems(ctx, job.ID)
	if err != nil {
		return err
	}
	itemByID := make(map[string]domain.JobItem, len(items))
	for _, it := range items {
		itemByID[it.ID] = it
	}

	job.Title = col.Name
	job.ArtistName = col.Artist
	job.ArtworkURL = col.ArtworkURL
	job.TotalItems = len(plan.Slots)
	if err := rec.SetJob(ctx, &job); err != nil {
		return err
	}

	sem := make(chan struct{}, max(1, p.parallelism))
	var wg sync.WaitGroup
	var firstErr error
	var errOnce sync.Once
	recordErr := func(e error) {
		if e != nil {
			errOnce.Do(func() { firstErr = e })
		}
	}

	emit := func(it *domain.JobItem, evType domain.EventType, phase string) error {
		if pub != nil {
			return pub.PublishItemProgress(ctx, it, func() domain.Event {
				raw, _ := json.Marshal(*it)
				return domain.Event{
					JobID:   job.ID,
					ItemID:  it.ID,
					Type:    evType,
					Phase:   phase,
					Payload: raw,
				}
			})
		}
		if err := rec.UpdateItem(ctx, it); err != nil {
			return err
		}
		raw, _ := json.Marshal(*it)
		return rec.Event(ctx, domain.Event{JobID: job.ID, ItemID: it.ID, Type: evType, Phase: phase, Payload: raw})
	}

	for _, slot := range plan.Slots {
		if ctx.Err() != nil {
			recordErr(ctx.Err())
			break
		}
		it, ok := itemByID[slot.ItemID]
		if !ok {
			continue
		}
		song := songByID[slot.SongID]
		wg.Add(1)
		sem <- struct{}{}
		go func(slot jobs.PlannedSlot, it domain.JobItem, song applemusic.Song) {
			defer wg.Done()
			defer func() { <-sem }()
			if ctx.Err() != nil {
				recordErr(ctx.Err())
				return
			}
			outPath := filepath.Join(p.downloadsDir, col.Artist, col.Name,
				fmt.Sprintf("%d-%02d %s.m4a", song.DiscNumber, song.TrackNumber, song.Name))
			if err := rec.ClaimSlot(ctx, job.ID, slot.FileKey, outPath); err != nil {
				recordErr(err)
				return
			}

			const fileBytes = int64(36_000_000)
			it.Codec = "alac"
			it.BitDepth = 24
			it.SampleRate = 48000
			it.Status = domain.ItemDownloading
			it.Progress = domain.ItemProgress{Resolved: true, Download: 0.5, DownloadBytes: fileBytes / 2}
			_ = emit(&it, domain.EventItemProgress, "downloading")

			it.Status = domain.ItemDecrypting
			it.Progress = domain.ItemProgress{Resolved: true, Download: 1, Decrypt: 0.6, DownloadBytes: fileBytes}
			_ = emit(&it, domain.EventItemProgress, "decrypting")

			if err := rec.SlotDone(ctx, job.ID, slot.FileKey, db.FileOutcome{
				Path:         outPath,
				Codec:        "alac",
				QualityLabel: "ALAC 24-bit/48kHz",
				BitDepth:     24,
				SampleRate:   48000,
				FileSize:     fileBytes,
				LyricsState:  domain.LyricsNone,
				RunID:        job.ID,
				Now:          time.Now().UTC(),
			}); err != nil {
				recordErr(err)
				return
			}

			it.Status = domain.ItemCompleted
			it.OutputPath = outPath
			it.FileSize = fileBytes
			it.Progress = domain.ItemProgress{
				Resolved:      true,
				Download:      1,
				Decrypt:       1,
				DownloadBytes: fileBytes,
				Remuxed:       true,
				Verified:      true,
				Tagged:        true,
				Saved:         true,
			}
			if err := emit(&it, domain.EventItemCompleted, "completed"); err != nil {
				recordErr(err)
			}
		}(slot, it, song)
	}
	wg.Wait()
	return firstErr
}

type noopWrapperService struct{}

func (noopWrapperService) Status(context.Context) (wrapper.Status, error) {
	return wrapper.Status{Regions: []string{}}, nil
}
func (noopWrapperService) StartLogin(context.Context, string, string) (wrapper.LoginResult, error) {
	return wrapper.LoginResult{}, errors.New("disabled")
}
func (noopWrapperService) SubmitTwoStepCode(context.Context, string, string) (wrapper.LoginResult, error) {
	return wrapper.LoginResult{}, errors.New("disabled")
}
func (noopWrapperService) Logout(context.Context, string) error        { return nil }
func (noopWrapperService) LogoutAccount(context.Context, string) error { return nil }

type noopQualityService struct{}

func (noopQualityService) QueryQuality(context.Context, media.QualityRequest) (media.QualityResult, error) {
	return media.QualityResult{}, nil
}

type noopLibrarySyncService struct{}

func (noopLibrarySyncService) Status(context.Context) (librarysync.Status, error) {
	return librarysync.Status{}, nil
}
func (noopLibrarySyncService) ResetAnchor(context.Context, string) (int64, error) { return 0, nil }
func (noopLibrarySyncService) Forget(string)                                      {}

func percentileDuration(sorted []time.Duration, p float64) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	idx := int(float64(len(sorted)-1) * p)
	if idx < 0 {
		idx = 0
	}
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return sorted[idx]
}

// TestMassOSTEndToEnd1920Tracks runs an end-to-end 80-album (1,920-track, 2-disc
// OST) batch download verification across the complete backend + desktop stack:
// HTTP POST /api/v1/downloads -> SQLite WAL Group Commit -> jobs.Manager ->
// api.Server HTTP/SSE -> desktop store.Store.Connect + 60fps UI frame reader.
func TestMassOSTEndToEnd1920Tracks(t *testing.T) {
	if testing.Short() {
		t.Skip("1,920-track OST end-to-end batch test; skipped with -short")
	}

	const (
		tracksPerAlbum = 24
		submitBatch    = 40
	)
	totalAlbums := 80
	if storeTestRaceEnabled && os.Getenv("AMDL_OST_FULL") == "" {
		// modernc.org/sqlite runs ~20x slower under -race; keep CI race shards
		// fast at 24 albums (576 tracks) while non-race `make test` / `make cover`
		// and `AMDL_OST_FULL=1 go test -race` run the full 80 albums (1,920 tracks).
		totalAlbums = 24
	}
	totalTracks := totalAlbums * tracksPerAlbum

	cfg := config.Default()
	cfg.Simulate = config.SimulateConfig{Enabled: true}
	cfg.Download.DownloadsDir = t.TempDir()
	cfg.Download.TempDir = t.TempDir()
	cfg.Download.MaxRunningJobs = 4
	cfg.Download.MaxParallelDownloads = 8
	cfg.Catalog.DefaultStorefront = "us"

	cfgStore := config.NewStore(cfg)
	dbStore := dbtest.OpenWith(t, db.Options{DownloadsDir: cfg.Download.DownloadsDir})
	logger := slog.New(slog.DiscardHandler)
	cat := &massOSTCatalog{tracksPerAlbum: tracksPerAlbum}
	proc := &ostSimProcessor{
		cat:          cat,
		downloadsDir: cfg.Download.DownloadsDir,
		parallelism:  cfg.Download.MaxParallelDownloads,
	}

	hub := events.NewHub()
	mgr := jobs.NewManager(dbStore, hub, proc, cfg.Download.MaxRunningJobs, logger)
	mgr.SetConfig(cfgStore.Get)
	mgr.SetCatalog(proc)
	if _, err := mgr.RecoverUnfinished(context.Background()); err != nil {
		t.Fatalf("RecoverUnfinished: %v", err)
	}

	accSvc := accounts.New(dbStore, noopWrapperService{}, nil, cfgStore.Get, logger)
	appleLib := applelibrary.NewSet(cfgStore, nil, nil, dbStore, accSvc, logger)
	apiServer, err := api.New(api.Deps{
		Config:            cfgStore,
		Store:             dbStore,
		Hub:               hub,
		Manager:           mgr,
		Logger:            logger,
		Wrapper:           noopWrapperService{},
		Quality:           noopQualityService{},
		LibrarySync:       noopLibrarySyncService{},
		Accounts:          accSvc,
		AppleLibrary:      appleLib,
		Catalog:           cat,
		AccountStorefront: proc.AccountStorefront,
	})
	if err != nil {
		t.Fatalf("api.New: %v", err)
	}
	ts := httptest.NewServer(apiServer.Routes())

	// Dedicated single-goroutine UI thread mirroring the desktop app's main loop.
	uiTasks := make(chan func(), 4096)
	uiStop := make(chan struct{})
	var uiWG sync.WaitGroup
	var (
		cbDurations    []time.Duration
		frameDurations []time.Duration
		framesCount    int
	)
	var s *Store
	post := func(fn func()) {
		select {
		case uiTasks <- fn:
		case <-uiStop:
		}
	}
	runOnUI := func(fn func()) {
		done := make(chan struct{})
		post(func() {
			defer close(done)
			fn()
		})
		<-done
	}

	s = New(post, nil)
	s.SetAfter(func(_ time.Duration, f func()) { go f() })

	var frameTickEnabled atomic.Bool
	uiWG.Add(1)
	go func() {
		defer uiWG.Done()
		frameTicker := time.NewTicker(time.Second / 60)
		defer frameTicker.Stop()
		for {
			select {
			case <-uiStop:
				return
			case fn := <-uiTasks:
				t0 := time.Now()
				fn()
				cbDurations = append(cbDurations, time.Since(t0))
			case now := <-frameTicker.C:
				if !frameTickEnabled.Load() {
					continue
				}
				t0 := time.Now()
				_ = s.Summary()
				nowJob := s.Now()
				_ = s.Finished()
				_ = s.Queued()
				_, _ = s.QueueRows(TabAll)
				if nowJob != nil && s.DetailID != nowJob.ID {
					s.OpenDetail(nowJob.ID)
				}
				if d := s.Detail(); d != nil {
					_ = d.Album()
					_ = d.Phase()
					_ = d.ShownSpeed(now)
					_ = d.RemainingAt(now)
				}
				_ = s.TakeDirty()
				frameDurations = append(frameDurations, time.Since(t0))
				framesCount++
			}
		}
	}()

	t.Cleanup(func() {
		frameTickEnabled.Store(false)
		runOnUI(func() { s.Close() })
		close(uiStop)
		uiWG.Wait()
		apiServer.EndStreams()
		ts.Close()
		shutCtx, shutCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer shutCancel()
		if err := mgr.Shutdown(shutCtx); err != nil {
			t.Errorf("mgr.Shutdown: %v", err)
		}
	})

	// Background memory sampler for peak HeapAlloc / HeapInuse.
	var peakHeapAlloc, peakHeapInuse atomic.Uint64
	memStop := make(chan struct{})
	var memWG sync.WaitGroup
	sampleMem := func() {
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		for {
			cur := peakHeapAlloc.Load()
			if ms.HeapAlloc <= cur || peakHeapAlloc.CompareAndSwap(cur, ms.HeapAlloc) {
				break
			}
		}
		for {
			cur := peakHeapInuse.Load()
			if ms.HeapInuse <= cur || peakHeapInuse.CompareAndSwap(cur, ms.HeapInuse) {
				break
			}
		}
	}
	memWG.Add(1)
	go func() {
		defer memWG.Done()
		tk := time.NewTicker(25 * time.Millisecond)
		defer tk.Stop()
		for {
			select {
			case <-memStop:
				return
			case <-tk.C:
				sampleMem()
			}
		}
	}()

	c, err := client.New(ts.URL)
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}
	runOnUI(func() { s.Connect(c) })

	waitDeadline := time.Now().Add(15 * time.Second)
	for {
		var ready bool
		runOnUI(func() {
			ready = s.Loaded && s.Conn.Phase == client.Live
		})
		if ready {
			break
		}
		if time.Now().After(waitDeadline) {
			t.Fatalf("timed out waiting for store to connect and load")
		}
		time.Sleep(10 * time.Millisecond)
	}

	frameTickEnabled.Store(true)
	startWall := time.Now()

	ctx := context.Background()
	for base := 1; base <= totalAlbums; base += submitBatch {
		end := min(base+submitBatch-1, totalAlbums)
		urls := make([]string, 0, end-base+1)
		for id := base; id <= end; id++ {
			urls = append(urls, fmt.Sprintf("https://music.apple.com/us/album/ost-vol-%03d/%d", id, id))
		}
		resp, err := c.Submit(ctx, urls, nil)
		if err != nil {
			t.Fatalf("Submit batch [%d..%d]: %v", base, end, err)
		}
		for _, r := range resp.Results {
			if !r.Taken() {
				t.Fatalf("Submit %s rejected: status=%s err=%+v", r.URL, r.Status, r.Error)
			}
		}
	}
	mgr.Start(context.Background())

	pollTicker := time.NewTicker(50 * time.Millisecond)
	defer pollTicker.Stop()
	hardDeadline := time.Now().Add(90 * time.Second)
	for {
		var storeDone, finLen, sumDone, sumTracks int
		var storeCounts domain.JobStatusCounts
		runOnUI(func() {
			storeCounts = s.Counts
			storeDone = s.Counts.Completed
			finLen = len(s.Finished())
			sum := s.Summary()
			sumDone = sum.CompletedToday
			sumTracks = sum.TracksToday
		})
		if storeCounts.Failed > 0 || storeCounts.Cancelled > 0 {
			t.Fatalf("unexpected failures/cancellations: counts=%+v", storeCounts)
		}
		if storeDone == totalAlbums && storeCounts.Running == 0 && storeCounts.Queued == 0 &&
			finLen == totalAlbums && sumDone == totalAlbums && sumTracks == totalTracks {
			break
		}
		if time.Now().After(hardDeadline) {
			dbMap, _ := dbStore.CountJobsByStatus(ctx, db.JobListFilter{})
			t.Fatalf("timed out waiting for %d OST albums (%d tracks): storeCounts=%+v fin=%d sumToday=%d sumTracks=%d dbCounts=%+v",
				totalAlbums, totalTracks, storeCounts, finLen, sumDone, sumTracks, dbMap)
		}
		<-pollTicker.C
	}

	elapsed := time.Since(startWall)
	frameTickEnabled.Store(false)
	sampleMem()
	close(memStop)
	memWG.Wait()

	dbMap, err := dbStore.CountJobsByStatus(ctx, db.JobListFilter{})
	if err != nil {
		t.Fatalf("dbStore.CountJobsByStatus: %v", err)
	}
	dbCounts := domain.JobStatusCounts{
		Queued:    dbMap[domain.JobQueued],
		Running:   dbMap[domain.JobRunning],
		Completed: dbMap[domain.JobCompleted],
		Failed:    dbMap[domain.JobFailed],
		Cancelled: dbMap[domain.JobCancelled],
		Total:     dbMap[domain.JobQueued] + dbMap[domain.JobRunning] + dbMap[domain.JobCompleted] + dbMap[domain.JobFailed] + dbMap[domain.JobCancelled],
	}
	if dbCounts.Completed != totalAlbums || dbCounts.Total != totalAlbums ||
		dbCounts.Failed != 0 || dbCounts.Running != 0 || dbCounts.Queued != 0 {
		t.Fatalf("DB counts mismatch: %+v, want Completed=Total=%d", dbCounts, totalAlbums)
	}

	var (
		finalCounts  domain.JobStatusCounts
		finalJobsLen int
		finalFinLen  int
		finalQLen    int
		finalNowNil  bool
		finalSum     Summary
		cbSnap       []time.Duration
		frameSnap    []time.Duration
		totalFrames  int
	)
	runOnUI(func() {
		s.CloseDetail()
		finalCounts = s.Counts
		finalJobsLen = len(s.Jobs)
		finalFinLen = len(s.Finished())
		finalQLen = len(s.Queued())
		finalNowNil = s.Now() == nil
		finalSum = s.Summary()
		assertDerivedCachesFresh(t, "final 1920-track OST reconciliation", s)
		cbSnap = append([]time.Duration(nil), cbDurations...)
		frameSnap = append([]time.Duration(nil), frameDurations...)
		totalFrames = framesCount
	})

	if finalCounts != dbCounts {
		t.Fatalf("Store.Counts (%+v) != DB counts (%+v)", finalCounts, dbCounts)
	}
	if finalJobsLen != totalAlbums {
		t.Fatalf("Store.Jobs len = %d, want %d (dropped SSE events)", finalJobsLen, totalAlbums)
	}
	if finalFinLen != totalAlbums {
		t.Fatalf("Store.Finished len = %d, want %d", finalFinLen, totalAlbums)
	}
	if finalQLen != 0 || !finalNowNil {
		t.Fatalf("unexpected residual active jobs: queued=%d nowNil=%v", finalQLen, finalNowNil)
	}
	if finalSum.CompletedToday != totalAlbums || finalSum.TracksToday != totalTracks ||
		finalSum.Running != 0 || finalSum.Queued != 0 || finalSum.FailedToday != 0 {
		t.Fatalf("Store.Summary mismatch: %+v (want CompletedToday=%d TracksToday=%d)", finalSum, totalAlbums, totalTracks)
	}

	slices.Sort(cbSnap)
	slices.Sort(frameSnap)
	albumsPerSec := float64(totalAlbums) / elapsed.Seconds()
	tracksPerSec := float64(totalTracks) / elapsed.Seconds()
	var summary strings.Builder
	fmt.Fprintf(&summary, "\n=== Mass OST E2E Stress Report (%d albums / %d tracks) ===\n", totalAlbums, totalTracks)
	fmt.Fprintf(&summary, "Wall clock:        %v (%.1f albums/s, %.1f tracks/s)\n", elapsed.Round(time.Millisecond), albumsPerSec, tracksPerSec)
	fmt.Fprintf(&summary, "UI callbacks (%d): P50=%v P95=%v P99=%v Max=%v\n",
		len(cbSnap),
		percentileDuration(cbSnap, 0.50),
		percentileDuration(cbSnap, 0.95),
		percentileDuration(cbSnap, 0.99),
		percentileDuration(cbSnap, 1.00),
	)
	fmt.Fprintf(&summary, "UI 60fps reads (%d): P50=%v P95=%v P99=%v Max=%v\n",
		totalFrames,
		percentileDuration(frameSnap, 0.50),
		percentileDuration(frameSnap, 0.95),
		percentileDuration(frameSnap, 0.99),
		percentileDuration(frameSnap, 1.00),
	)
	fmt.Fprintf(&summary, "Peak Heap:         HeapAlloc=%.2f MiB, HeapInuse=%.2f MiB\n",
		float64(peakHeapAlloc.Load())/(1024*1024),
		float64(peakHeapInuse.Load())/(1024*1024),
	)
	fmt.Fprintf(&summary, "Reconciliation:    DB=%d/%d Store.Counts=%d/%d Store.Jobs=%d Finished=%d Summary=%d/%d tracks (0 dropped)",
		dbCounts.Completed, dbCounts.Total, finalCounts.Completed, finalCounts.Total,
		finalJobsLen, finalFinLen, finalSum.CompletedToday, finalSum.TracksToday)
	t.Log(summary.String())
}

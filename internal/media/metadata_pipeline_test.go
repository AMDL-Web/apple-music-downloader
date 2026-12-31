package media

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"amdl/internal/applemusic"
	"amdl/internal/db"
	"amdl/internal/domain"
	"amdl/internal/jobs"
)

// pipelineFakeCatalog is a concurrency-safe batch catalog double that lets
// tests gate individual SongsBatch/AlbumsBatch waves and assert zero per-track
// SongMetadata / single-Album fallbacks.
type pipelineFakeCatalog struct {
	fakeDownloaderCatalog

	mu              sync.Mutex
	songBatchWaves  [][]string
	albumBatchWaves [][]string
	omitSongs       map[string]bool
	omitAlbums      map[string]bool
	songsBatchHook  func(ctx context.Context, waveIndex int, ids []string) error
	albumsBatchHook func(ctx context.Context, callIndex int, ids []string) error
}

func (c *pipelineFakeCatalog) SongsBatch(ctx context.Context, _ string, ids []string) (map[string]applemusic.Song, error) {
	c.mu.Lock()
	waveIndex := len(c.songBatchWaves)
	c.songBatchWaves = append(c.songBatchWaves, slices.Clone(ids))
	hook := c.songsBatchHook
	c.mu.Unlock()

	if hook != nil {
		if err := hook(ctx, waveIndex, ids); err != nil {
			return nil, err
		}
	}
	out := make(map[string]applemusic.Song, len(ids))
	for _, id := range ids {
		if c.omitSongs[id] {
			continue
		}
		if s, ok := c.songs[id]; ok {
			out[id] = s
		}
	}
	return out, nil
}

func (c *pipelineFakeCatalog) AlbumsBatch(ctx context.Context, _ string, ids []string) (map[string]applemusic.Collection, error) {
	c.mu.Lock()
	callIndex := len(c.albumBatchWaves)
	c.albumBatchWaves = append(c.albumBatchWaves, slices.Clone(ids))
	hook := c.albumsBatchHook
	c.mu.Unlock()

	if hook != nil {
		if err := hook(ctx, callIndex, ids); err != nil {
			return nil, err
		}
	}
	out := make(map[string]applemusic.Collection, len(ids))
	for _, id := range ids {
		if c.omitAlbums[id] {
			continue
		}
		if a, ok := c.albums[id]; ok {
			out[id] = a
		}
	}
	return out, nil
}

func (c *pipelineFakeCatalog) songWavesSnapshot() [][]string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([][]string, len(c.songBatchWaves))
	for i, w := range c.songBatchWaves {
		out[i] = slices.Clone(w)
	}
	return out
}

func (c *pipelineFakeCatalog) albumWavesSnapshot() [][]string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([][]string, len(c.albumBatchWaves))
	for i, w := range c.albumBatchWaves {
		out[i] = slices.Clone(w)
	}
	return out
}

// buildLargePlaylistFixture builds a multi-album playlist with trackCount
// unresolved stub tracks (matching Apple's playlist payload without
// extendedAssetUrls) plus full catalog Song and Album maps.
func buildLargePlaylistFixture(trackCount, tracksPerAlbum int) (applemusic.Collection, map[string]applemusic.Song, map[string]applemusic.Collection) {
	stubs := make([]applemusic.Song, trackCount)
	songs := make(map[string]applemusic.Song, trackCount)
	albums := make(map[string]applemusic.Collection)
	for i := range trackCount {
		songID := fmt.Sprintf("song-%03d", i)
		albumIdx := i / tracksPerAlbum
		albumID := fmt.Sprintf("album-%02d", albumIdx)
		trackNum := (i % tracksPerAlbum) + 1
		stubs[i] = applemusic.Song{
			ID:               songID,
			Name:             fmt.Sprintf("Track %03d", i),
			ArtistName:       fmt.Sprintf("Artist %02d", albumIdx),
			AlbumName:        fmt.Sprintf("Album %02d", albumIdx),
			TrackNumber:      trackNum,
			DiscNumber:       1,
			DurationInMillis: 1000,
		}
		full := stubs[i]
		full.AlbumID = albumID
		full.EnhancedHLS = "https://example.test/1.m3u8"
		full.ExtendedAssetURLsResolved = true
		songs[songID] = full

		alb := albums[albumID]
		if alb.ID == "" {
			alb = applemusic.Collection{
				ID:       albumID,
				Name:     fmt.Sprintf("Album %02d", albumIdx),
				Artist:   fmt.Sprintf("Album Artist %02d", albumIdx),
				ArtistID: fmt.Sprintf("artist-%02d", albumIdx),
			}
		}
		alb.Tracks = append(alb.Tracks, applemusic.Song{
			ID:          songID,
			Name:        full.Name,
			TrackNumber: trackNum,
			TrackCount:  tracksPerAlbum,
			DiscNumber:  1,
			DiscCount:   1,
		})
		albums[albumID] = alb
	}
	playlist := applemusic.Collection{
		ID:     "pl.large-160",
		Name:   "Large Playlist 160",
		Tracks: stubs,
	}
	return playlist, songs, albums
}

// pipelineRecordReporter is a minimal in-memory jobs.RecordReporter backed by
// recordingReporter so processRecordRun can be exercised deterministically
// without touching internal/db or internal/jobs.
type pipelineRecordReporter struct {
	*recordingReporter
	scope     jobs.RunScope
	fixedDir  string
	mu        sync.Mutex
	planItems []domain.JobItem
	doneSlots int
}

func (r *pipelineRecordReporter) ApplyAlbumRead(context.Context, db.AlbumRead) error { return nil }
func (r *pipelineRecordReporter) ApplyPlaylistRead(context.Context, db.PlaylistRead) error {
	return nil
}
func (r *pipelineRecordReporter) ApplyMusicVideoRead(context.Context, db.MusicVideoRead) error {
	return nil
}
func (r *pipelineRecordReporter) SetCatalogState(context.Context, domain.ResourceKind, string, domain.CatalogState) error {
	return nil
}
func (r *pipelineRecordReporter) RecordPin(context.Context, domain.ResourceKind, string) (string, error) {
	return "us", nil
}
func (r *pipelineRecordReporter) SetRecordPin(context.Context, domain.ResourceKind, string, string) error {
	return nil
}
func (r *pipelineRecordReporter) SetCoverStates(context.Context, domain.ResourceKind, string, domain.CoverState, domain.CoverState) error {
	return nil
}
func (r *pipelineRecordReporter) SetRecordMotionArtwork(context.Context, string, domain.MotionArtwork) error {
	return nil
}
func (r *pipelineRecordReporter) ClaimSlot(context.Context, string, domain.FileKey, string) error {
	return nil
}
func (r *pipelineRecordReporter) SlotDone(context.Context, string, domain.FileKey, db.FileOutcome) error {
	r.mu.Lock()
	r.doneSlots++
	r.mu.Unlock()
	return nil
}
func (r *pipelineRecordReporter) SlotFailed(context.Context, string, domain.FileKey, error) (domain.AudioState, error) {
	return domain.AudioFailed, nil
}
func (r *pipelineRecordReporter) SlotUnavailable(context.Context, string, domain.FileKey) error {
	return nil
}
func (r *pipelineRecordReporter) SlotLyrics(context.Context, string, domain.FileKey, domain.LyricsStatus) error {
	return nil
}

func (r *pipelineRecordReporter) PlanRun(_ context.Context, job domain.Job) (jobs.Plan, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	slots := make([]jobs.PlannedSlot, len(r.planItems))
	for i, item := range r.planItems {
		slot := jobs.PlannedSlot{
			ItemID:   item.ID,
			SongID:   item.AdamID,
			Slot:     domain.SlotMain,
			Position: i + 1,
		}
		if r.scope == jobs.ScopeLyrics {
			slot.FixedPath = filepath.Join(r.fixedDir, item.AdamID+".m4a")
		}
		slots[i] = slot
	}
	return jobs.Plan{Scope: r.scope, Slots: slots}, nil
}

func newPipelineRecordReporter(jobID string, tracks []applemusic.Song, scope jobs.RunScope, fixedDir string) *pipelineRecordReporter {
	items := make([]domain.JobItem, len(tracks))
	for i, tr := range tracks {
		items[i] = domain.JobItem{
			ID:     fmt.Sprintf("item-%03d", i),
			JobID:  jobID,
			AdamID: tr.ID,
			Status: domain.ItemQueued,
		}
	}
	rec := &recordingReporter{existing: items}
	return &pipelineRecordReporter{
		recordingReporter: rec,
		scope:             scope,
		fixedDir:          fixedDir,
		planItems:         items,
	}
}

func newPipelineDownloader(t *testing.T, cat Catalog, maxParallel int) *Downloader {
	t.Helper()
	cfg := simulateConfig(t)
	cfg.Download.MaxParallelDownloads = maxParallel
	cfg.Download.EmbedCover = false
	cfg.Download.EmbedLyrics = false
	cfg.Download.QualityPriority = []string{"alac", "aac"}
	httpClient := &http.Client{Transport: batchHLSStubTransport{}}
	return newTestDownloader(withDecryptLimit(&Downloader{cfg: cfg, catalog: cat, http: httpClient}, maxParallel))
}

func countCompletedInRange(items []domain.JobItem, start, end int) int {
	want := make(map[string]struct{}, end-start)
	for i := start; i < end; i++ {
		want[fmt.Sprintf("song-%03d", i)] = struct{}{}
	}
	n := 0
	for _, item := range items {
		if _, ok := want[item.AdamID]; ok && item.Status == domain.ItemCompleted {
			n++
		}
	}
	return n
}

// waitForReporter mirrors recordingReporter.waitFor with a generous virtual
// timeout because 64 simulated tracks with per-track synthetic pauses take >10s
// of synctest virtual time at low parallelism (while taking <100ms real time).
func waitForReporter(t *testing.T, r *recordingReporter, what string, cond func(*recordingReporter) bool) {
	t.Helper()
	timeout := time.NewTimer(2 * time.Minute)
	defer timeout.Stop()
	for {
		if cond(r) {
			return
		}
		r.mu.Lock()
		if r.wake == nil {
			r.wake = make(chan struct{})
		}
		wake := r.wake
		r.mu.Unlock()
		if cond(r) {
			return
		}
		select {
		case <-wake:
		case <-timeout.C:
			t.Fatalf("timed out waiting for %s; completed=%d", what, countCompletedInRange(r.snapshot(), 0, 160))
		}
	}
}

func TestPlaylistMetadataPipelineWave0Gated(t *testing.T) {
	t.Parallel()
	const (
		totalTracks    = 160 // 3 waves: 64 + 64 + 32
		tracksPerAlbum = 8   // 20 albums across the 3 waves
	)

	for _, entry := range []string{"process_job", "record_run"} {
		t.Run(entry, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				playlist, songs, albums := buildLargePlaylistFixture(totalTracks, tracksPerAlbum)
				calls := &callLog{}
				wave1Entered := make(chan struct{}, 1)
				releaseWave1 := make(chan struct{})
				var releaseOnce sync.Once
				unblockWave1 := func() { releaseOnce.Do(func() { close(releaseWave1) }) }
				defer unblockWave1()

				cat := &pipelineFakeCatalog{
					fakeDownloaderCatalog: fakeDownloaderCatalog{
						calls:    calls,
						playlist: playlist,
						songs:    songs,
						albums:   albums,
						songErr:  errors.New("SongMetadata must not be called when wave pipeline succeeds"),
						albumErr: errors.New("Album must not be called when AlbumsBatch succeeds"),
					},
					songsBatchHook: func(ctx context.Context, waveIndex int, _ []string) error {
						if waveIndex == 1 {
							select {
							case wave1Entered <- struct{}{}:
							default:
							}
							select {
							case <-releaseWave1:
								return nil
							case <-ctx.Done():
								return ctx.Err()
							}
						}
						return nil
					},
				}

				downloader := newPipelineDownloader(t, cat, 2)
				var (
					rec    *recordingReporter
					jobErr = make(chan error, 1)
				)
				if entry == "process_job" {
					rec = &recordingReporter{}
					job := domain.Job{
						ID:           "job-pl-160",
						Input:        "https://music.apple.com/us/playlist/large/pl.large-160",
						CanonicalKey: "playlist:us:pl.large-160",
					}
					go func() {
						jobErr <- downloader.ProcessJob(context.Background(), job, rec)
					}()
				} else {
					rep := newPipelineRecordReporter("run-pl-160", playlist.Tracks, jobs.ScopeAudio, "")
					rec = rep.recordingReporter
					job := domain.Job{
						ID:           "run-pl-160",
						Input:        "https://music.apple.com/us/playlist/large/pl.large-160",
						ResourceKind: domain.ResourcePlaylist,
						ResourceID:   playlist.ID,
						Storefront:   "us",
					}
					go func() {
						jobErr <- downloader.ProcessJob(context.Background(), job, rep)
					}()
				}

				// Wave 1 must start in the background right after Wave 0 finishes.
				<-wave1Entered

				// Prove Wave 0 tracks (0..63) start AND finish downloading
				// while Wave 1's SongsBatch is still blocked at the barrier.
				waitForReporter(t, rec, "all 64 Wave 0 tracks completed before Wave 1 unblocks", func(r *recordingReporter) bool {
					return countCompletedInRange(r.snapshot(), 0, metadataPrefetchWaveSize) == metadataPrefetchWaveSize
				})

				// While Wave 1 is still blocked (and fast workers have already
				// reached Wave 1 tracks), zero per-track SongMetadata or single
				// Album fallbacks may have fired, and Wave 2 must not have started.
				metaCalls, albumCalls := idCounts(calls)
				if len(metaCalls) != 0 || len(albumCalls) != 0 {
					t.Fatalf("worker raced ahead of Wave 1 barrier: SongMetadata=%v Album=%v", metaCalls, albumCalls)
				}
				if waves := cat.songWavesSnapshot(); len(waves) != 2 {
					t.Fatalf("song waves before Wave 1 release = %d, want 2 (Wave 0 done, Wave 1 blocked)", len(waves))
				}

				// Unblock Wave 1 and wait for the full 160-track playlist to finish.
				unblockWave1()
				if err := <-jobErr; err != nil {
					t.Fatalf("%s failed: %v", entry, err)
				}

				snap := rec.snapshot()
				if done := countCompletedInRange(snap, 0, totalTracks); done != totalTracks {
					t.Fatalf("completed tracks = %d, want %d", done, totalTracks)
				}
				songWaves := cat.songWavesSnapshot()
				gotSizes := make([]int, len(songWaves))
				for i, w := range songWaves {
					gotSizes[i] = len(w)
				}
				if !slices.Equal(gotSizes, []int{64, 64, 32}) {
					t.Fatalf("SongsBatch wave sizes = %v, want [64 64 32]", gotSizes)
				}
				if albumWaves := cat.albumWavesSnapshot(); len(albumWaves) != 3 {
					t.Fatalf("AlbumsBatch wave count = %d, want 3 (one per wave)", len(albumWaves))
				}
				metaCalls, albumCalls = idCounts(calls)
				if len(metaCalls) != 0 || len(albumCalls) != 0 {
					t.Fatalf("unexpected fallback calls: SongMetadata=%v Album=%v, want 0/0", metaCalls, albumCalls)
				}
			})
		})
	}
}

func TestPlaylistMetadataPipelineCancelDuringWave0NeverIssuesWave2(t *testing.T) {
	t.Parallel()
	const (
		totalTracks    = 160 // 3 waves: 64 + 64 + 32
		tracksPerAlbum = 8
	)

	t.Run("cancel_during_wave0_downloads_holds_wave2", func(t *testing.T) {
		t.Parallel()
		for _, entry := range []string{"process_job", "record_run"} {
			t.Run(entry, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					playlist, songs, albums := buildLargePlaylistFixture(totalTracks, tracksPerAlbum)
					calls := &callLog{}
					cat := &pipelineFakeCatalog{
						fakeDownloaderCatalog: fakeDownloaderCatalog{
							calls:    calls,
							playlist: playlist,
							songs:    songs,
							albums:   albums,
						},
					}
					// MaxParallelDownloads=1 -> trackLookaheadLimit=8 -> lookahead window=128
					// (windowAhead=64). Even when Wave 1 returns immediately, Wave 2 must
					// stay gated until worker cursor reaches Wave 1 (>= 64).
					downloader := newPipelineDownloader(t, cat, 1)
					ctx, cancel := context.WithCancel(context.Background())
					defer cancel()

					var (
						rec    *recordingReporter
						jobErr = make(chan error, 1)
					)
					if entry == "process_job" {
						rec = &recordingReporter{}
						job := domain.Job{
							ID:           "job-cancel-w0",
							Input:        "https://music.apple.com/us/playlist/large/pl.large-160",
							CanonicalKey: "playlist:us:pl.large-160",
						}
						go func() {
							jobErr <- downloader.ProcessJob(ctx, job, rec)
						}()
					} else {
						rep := newPipelineRecordReporter("run-cancel-w0", playlist.Tracks, jobs.ScopeAudio, "")
						rec = rep.recordingReporter
						job := domain.Job{
							ID:           "run-cancel-w0",
							Input:        "https://music.apple.com/us/playlist/large/pl.large-160",
							ResourceKind: domain.ResourcePlaylist,
							ResourceID:   playlist.ID,
							Storefront:   "us",
						}
						go func() {
							jobErr <- downloader.ProcessJob(ctx, job, rep)
						}()
					}

					// Wait until at least one Wave 0 track finishes, then cancel during Wave 0.
					rec.waitFor(t, "first Wave 0 track completed", func(r *recordingReporter) bool {
						return countCompletedInRange(r.snapshot(), 0, metadataPrefetchWaveSize) >= 1
					})
					cancel()

					<-jobErr

					// Wave 2 (indices 128..159) must never have been issued.
					waves := cat.songWavesSnapshot()
					if len(waves) > 2 {
						t.Fatalf("SongsBatch issued %d waves after cancel during Wave 0, want <= 2 (Wave 2 must never fire)", len(waves))
					}
					for wIdx, w := range waves {
						for _, id := range w {
							if id >= "song-128" {
								t.Fatalf("wave %d unexpectedly requested Wave 2 song %s", wIdx, id)
							}
						}
					}
					metaCalls, _ := idCounts(calls)
					if len(metaCalls) != 0 {
						t.Fatalf("unexpected SongMetadata fallback calls on cancel: %v", metaCalls)
					}
					// synctest.Test also enforces that the background prefetch goroutine
					// exited cleanly before ProcessJob returned (any leak panics the bubble).
				})
			})
		}
	})

	t.Run("cancel_during_wave0_batch_starts_no_background_waves", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			playlist, songs, albums := buildLargePlaylistFixture(totalTracks, tracksPerAlbum)
			calls := &callLog{}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			cat := &pipelineFakeCatalog{
				fakeDownloaderCatalog: fakeDownloaderCatalog{
					calls:    calls,
					playlist: playlist,
					songs:    songs,
					albums:   albums,
				},
				songsBatchHook: func(batchCtx context.Context, waveIndex int, _ []string) error {
					if waveIndex == 0 {
						cancel()
						return batchCtx.Err()
					}
					return nil
				},
			}
			downloader := newPipelineDownloader(t, cat, 2)
			downloader.logger = discardLogger()
			rec := &recordingReporter{}
			job := domain.Job{
				ID:           "job-cancel-w0-batch",
				Input:        "https://music.apple.com/us/playlist/large/pl.large-160",
				CanonicalKey: "playlist:us:pl.large-160",
			}
			_ = downloader.ProcessJob(ctx, job, rec)

			if waves := cat.songWavesSnapshot(); len(waves) != 1 {
				t.Fatalf("SongsBatch waves = %d, want 1 (Wave 1 & Wave 2 must never fire after Wave 0 cancel)", len(waves))
			}
			metaCalls, _ := idCounts(calls)
			if len(metaCalls) != 0 {
				t.Fatalf("unexpected SongMetadata calls after Wave 0 cancel: %v", metaCalls)
			}
		})
	})
}

func TestTrackMetadataResolverPipelineSmallCollectionNoBackgroundGoroutine(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		playlist, songs, albums := buildLargePlaylistFixture(metadataPrefetchWaveSize, 8)
		calls := &callLog{}
		cat := &pipelineFakeCatalog{
			fakeDownloaderCatalog: fakeDownloaderCatalog{
				calls:  calls,
				songs:  songs,
				albums: albums,
			},
		}
		d := newTestDownloader(&Downloader{cfg: simulateConfig(t), catalog: cat})
		res := newTrackMetadataResolver(d, "us")
		stop := res.startPrefetchPipeline(context.Background(), playlist.Tracks, applemusic.TypePlaylist, true, 8)
		defer stop()

		// <= 64 tracks must complete synchronously in Wave 0 with no waveWait entries.
		res.mu.Lock()
		waitCount := len(res.waveWait)
		res.mu.Unlock()
		if waitCount != 0 {
			t.Fatalf("waveWait entries = %d, want 0 for single-wave collection", waitCount)
		}
		for _, tr := range playlist.Tracks {
			got, err := res.song(context.Background(), tr, applemusic.TypePlaylist)
			if err != nil {
				t.Fatal(err)
			}
			if got.AlbumArtist == "" || got.TrackCount == 0 {
				t.Fatalf("song %s not enriched from Wave 0: %+v", tr.ID, got)
			}
		}
		if waves := cat.songWavesSnapshot(); len(waves) != 1 || len(waves[0]) != metadataPrefetchWaveSize {
			t.Fatalf("song waves = %v, want single wave of %d", waves, metadataPrefetchWaveSize)
		}
		metaCalls, albumCalls := idCounts(calls)
		if len(metaCalls) != 0 || len(albumCalls) != 0 {
			t.Fatalf("unexpected fallback calls: SongMetadata=%v Album=%v", metaCalls, albumCalls)
		}
	})
}

func TestTrackMetadataWorkingSet(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const total, workers = 2000, 16
		playlist, songs, albums := buildLargePlaylistFixture(total, 1)
		calls := &callLog{}
		cat := &pipelineFakeCatalog{fakeDownloaderCatalog: fakeDownloaderCatalog{calls: calls, songs: songs, albums: albums}}
		d := newTestDownloader(&Downloader{cfg: simulateConfig(t), catalog: cat})
		r := newTrackMetadataResolver(d, "us")
		var slots []applemusic.Song
		for _, track := range playlist.Tracks {
			// One main and one additional quality, one batch entry.
			slots = append(slots, track, track)
			r.planTrack(track.ID)
			r.planTrack(track.ID)
		}
		stop := r.startPrefetchPipeline(t.Context(), slots, applemusic.TypePlaylist, true, workers)
		defer stop()
		var peakSongs, peakAlbums int
		read := func(track applemusic.Song) {
			got, err := r.song(t.Context(), track, applemusic.TypePlaylist)
			if err != nil || got.ID != track.ID || got.AlbumArtist == "" {
				t.Fatalf("resolve %s: %+v, %v", track.ID, got, err)
			}
		}
		for i, track := range playlist.Tracks {
			read(track)
			if i%metadataPrefetchWaveSize == 0 {
				// The cursor opens a wave here. Settle both batch writes
				// before releasing anything: the high water mark.
				synctest.Wait()
			}
			r.mu.Lock()
			peakSongs = max(peakSongs, len(r.songs))
			peakAlbums = max(peakAlbums, len(r.albums))
			r.mu.Unlock()
			r.releaseTrack(track.ID)
			// Keep 15 slow consumers pinned while the last worker drains
			// all other songs. A retry is not another terminal item.
			if i >= workers-1 {
				read(track)
				r.releaseTrack(track.ID)
			}
		}
		for _, track := range playlist.Tracks[:workers-1] {
			read(track)
			read(track)
			r.releaseTrack(track.ID)
		}
		stop()
		if len(r.songs)+len(r.albums)+len(r.remaining)+len(r.albumRefs)+len(r.waveWait)+len(r.wavePos) != 0 {
			t.Fatal("working set did not drain")
		}
		const window = 2 * metadataPrefetchWaveSize
		if peakSongs > window+workers || peakAlbums > window+workers+metadataPrefetchWaveSize {
			t.Fatalf("unbounded working set: %d songs, %d albums", peakSongs, peakAlbums)
		}
		songWaves, albumWaves := cat.songWavesSnapshot(), cat.albumWavesSnapshot()
		for name, waves := range map[string][][]string{"SongsBatch": songWaves, "AlbumsBatch": albumWaves} {
			seen := map[string]bool{}
			for _, wave := range waves {
				for _, id := range wave {
					if seen[id] {
						t.Fatalf("duplicate %s ID %s", name, id)
					}
					seen[id] = true
				}
			}
			if len(waves) != (total+metadataPrefetchWaveSize-1)/metadataPrefetchWaveSize || len(seen) != total {
				t.Fatalf("%s: %d waves, %d IDs", name, len(waves), len(seen))
			}
		}
		singleSongs, singleAlbums := idCounts(calls)
		if len(singleSongs)+len(singleAlbums) != 0 {
			t.Fatalf("unexpected fallbacks: songs=%v albums=%v", singleSongs, singleAlbums)
		}
		t.Logf("%d songs, %d slots: peak songs=%d albums=%d, batch calls=%d/%d, duplicate IDs=0, single calls=0/0",
			total, len(slots), peakSongs, peakAlbums, len(songWaves), len(albumWaves))
	})
}

func TestTrackMetadataReleaseAcrossWaves(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		playlist, songs, albums := buildLargePlaylistFixture(66, 66)
		calls := &callLog{}
		unblock := make(chan struct{})
		cat := &pipelineFakeCatalog{
			fakeDownloaderCatalog: fakeDownloaderCatalog{calls: calls, songs: songs, albums: albums},
			songsBatchHook: func(ctx context.Context, wave int, _ []string) error {
				if wave == 1 {
					select {
					case <-ctx.Done():
						return ctx.Err()
					case <-unblock:
					}
				}
				return nil
			},
		}
		d := newTestDownloader(&Downloader{cfg: simulateConfig(t), catalog: cat})
		r := newTrackMetadataResolver(d, "us")
		tracks := append(playlist.Tracks, playlist.Tracks[0], playlist.Tracks[1])
		finished := make([]bool, len(tracks))
		finished[len(tracks)-1] = true
		order := r.planOneOff(tracks, finished)
		if len(order) != 67 || order[0] != 0 || order[1] != 66 || order[2] != 1 {
			t.Fatalf("unexpected repeated-track order: %v", order)
		}
		stop := r.startPrefetchPipeline(t.Context(), tracks, applemusic.TypePlaylist, true, 8)
		defer stop()
		synctest.Wait()
		for _, index := range order[:65] {
			r.releaseTrack(tracks[index].ID)
		}
		// Skip an item with its batch already in flight; the successful
		// response must not resurrect it. The last item needs the old album.
		r.releaseTrack(tracks[64].ID)
		close(unblock)
		got, err := r.song(t.Context(), tracks[65], applemusic.TypePlaylist)
		if err != nil || got.AlbumArtist == "" || len(r.songs) != 1 {
			t.Fatalf("late batch: %+v %v; songs=%d", got, err, len(r.songs))
		}
		r.releaseTrack(tracks[65].ID)
		stop()
		singleSongs, singleAlbums := idCounts(calls)
		if len(cat.albumWavesSnapshot()) != 1 || len(singleSongs)+len(singleAlbums)+len(r.albums)+len(r.songs) != 0 {
			t.Fatal("shared album re-fetched or late metadata retained")
		}
	})
}

func TestTrackMetadataResolverPipelineWaitsForWaveAlbumsAndFallsBackOnOmittedSong(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		playlist, songs, albums := buildLargePlaylistFixture(80, 8) // Wave 0: 64, Wave 1: 16
		calls := &callLog{}
		wave1AlbumEntered := make(chan struct{}, 1)
		releaseWave1Album := make(chan struct{})

		cat := &pipelineFakeCatalog{
			fakeDownloaderCatalog: fakeDownloaderCatalog{
				calls:  calls,
				songs:  songs,
				albums: albums,
			},
			omitSongs: map[string]bool{"song-065": true},
			albumsBatchHook: func(ctx context.Context, callIndex int, _ []string) error {
				if callIndex == 1 {
					select {
					case wave1AlbumEntered <- struct{}{}:
					default:
					}
					select {
					case <-releaseWave1Album:
						return nil
					case <-ctx.Done():
						return ctx.Err()
					}
				}
				return nil
			},
		}
		warmer := &recordingPeerWarmer{}
		cfg := simulateConfig(t)
		cfg.Simulate.Enabled = false // exercise concurrent noteTargetCatalogTracks under -race
		d := newTestDownloader(&Downloader{cfg: cfg, catalog: cat, wrapper: warmer})
		res := newTrackMetadataResolver(d, "us")
		stop := res.startPrefetchPipeline(context.Background(), playlist.Tracks, applemusic.TypePlaylist, true, 8)
		defer stop()

		// Wait until Wave 1 has populated r.songs and is inside AlbumsBatch.
		<-wave1AlbumEntered

		// Start workers for song-064 (in Wave 1) and song-065 (omitted from Wave 1 batch).
		got64 := make(chan applemusic.Song, 1)
		got65 := make(chan applemusic.Song, 1)
		errCh := make(chan error, 2)
		go func() {
			s, err := res.song(context.Background(), playlist.Tracks[64], applemusic.TypePlaylist)
			got64 <- s
			errCh <- err
		}()
		go func() {
			s, err := res.song(context.Background(), playlist.Tracks[65], applemusic.TypePlaylist)
			got65 <- s
			errCh <- err
		}()
		synctest.Wait()

		// Neither worker may bypass the wave barrier while Wave 1's AlbumsBatch is in flight.
		metaCalls, albumCalls := idCounts(calls)
		if len(metaCalls) != 0 || len(albumCalls) != 0 {
			t.Fatalf("worker bypassed Wave 1 album barrier: SongMetadata=%v Album=%v", metaCalls, albumCalls)
		}

		close(releaseWave1Album)
		for range 2 {
			if err := <-errCh; err != nil {
				t.Fatal(err)
			}
		}
		s64, s65 := <-got64, <-got65
		if s64.AlbumArtist == "" || s65.AlbumArtist == "" {
			t.Fatalf("Wave 1 tracks missing album enrichment: s64=%+v s65=%+v", s64, s65)
		}
		metaCalls, albumCalls = idCounts(calls)
		if len(metaCalls) != 1 || metaCalls["song-065"] != 1 {
			t.Fatalf("SongMetadata calls = %v, want only omitted song-065", metaCalls)
		}
		if len(albumCalls) != 0 {
			t.Fatalf("single Album calls = %v, want 0 (served via Wave 1 AlbumsBatch)", albumCalls)
		}
		stop()

		warmer.mu.Lock()
		notedCount := len(warmer.notedSongs)
		warmer.mu.Unlock()
		if notedCount != 80 {
			t.Fatalf("NoteTargetCatalog recorded %d songs, want 80", notedCount)
		}
	})
}

func TestRecordRunScopeLyricsPipelinesMetadata(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const totalTracks = 80 // Wave 0: 64, Wave 1: 16
		playlist, songs, albums := buildLargePlaylistFixture(totalTracks, 8)
		for i := range playlist.Tracks {
			playlist.Tracks[i].HasLyrics = false
		}
		for id, s := range songs {
			s.HasLyrics = true
			songs[id] = s
		}
		fixedDir := t.TempDir()
		calls := &callLog{}
		wave1Entered := make(chan struct{}, 1)
		releaseWave1 := make(chan struct{})
		var releaseOnce sync.Once
		unblockWave1 := func() { releaseOnce.Do(func() { close(releaseWave1) }) }
		defer unblockWave1()

		cat := &pipelineFakeCatalog{
			fakeDownloaderCatalog: fakeDownloaderCatalog{
				calls:    calls,
				playlist: playlist,
				songs:    songs,
				albums:   albums,
				songErr:  errors.New("SongMetadata must not be called in ScopeLyrics pipeline"),
			},
			songsBatchHook: func(ctx context.Context, waveIndex int, _ []string) error {
				if waveIndex == 1 {
					select {
					case wave1Entered <- struct{}{}:
					default:
					}
					select {
					case <-releaseWave1:
						return nil
					case <-ctx.Done():
						return ctx.Err()
					}
				}
				return nil
			},
		}

		cfg := simulateConfig(t)
		cfg.Download.MaxParallelDownloads = 2
		cfg.Download.EmbedLyrics = true
		cfg.Download.LyricsFiles = []string{"lrc"}
		downloader := newTestDownloader(withDecryptLimit(&Downloader{cfg: cfg, catalog: cat}, 2))
		rep := newPipelineRecordReporter("run-lyrics-80", playlist.Tracks, jobs.ScopeLyrics, fixedDir)
		job := domain.Job{
			ID:           "run-lyrics-80",
			Input:        "https://music.apple.com/us/playlist/large/pl.large-160",
			ResourceKind: domain.ResourcePlaylist,
			ResourceID:   playlist.ID,
			Storefront:   "us",
		}
		jobErr := make(chan error, 1)
		go func() {
			jobErr <- downloader.ProcessJob(context.Background(), job, rep)
		}()

		<-wave1Entered
		rep.waitFor(t, "Wave 0 lyrics completed before Wave 1 unblocks", func(r *recordingReporter) bool {
			return countCompletedInRange(r.snapshot(), 0, metadataPrefetchWaveSize) == metadataPrefetchWaveSize
		})
		unblockWave1()
		if err := <-jobErr; err != nil {
			t.Fatalf("ScopeLyrics run failed: %v", err)
		}
		if waves := cat.songWavesSnapshot(); len(waves) != 2 || len(waves[0]) != 64 || len(waves[1]) != 16 {
			t.Fatalf("ScopeLyrics song waves = %v, want [64, 16]", waves)
		}
		metaCalls, albumCalls := idCounts(calls)
		if len(metaCalls) != 0 || len(albumCalls) != 0 {
			t.Fatalf("unexpected fallback calls in ScopeLyrics: SongMetadata=%v Album=%v", metaCalls, albumCalls)
		}
	})
}

func TestPlaylistMetadataPipelineSingletonTailWavePrefetchesAlbum(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		// 65 songs from 65 distinct albums -> Wave 0 has 64 songs/albums,
		// Wave 1 has 1 song/1 album (singleton tail wave).
		const totalTracks = metadataPrefetchWaveSize + 1
		playlist, songs, albums := buildLargePlaylistFixture(totalTracks, 1)
		calls := &callLog{}
		cat := &pipelineFakeCatalog{
			fakeDownloaderCatalog: fakeDownloaderCatalog{
				calls:    calls,
				playlist: playlist,
				songs:    songs,
				albums:   albums,
				songErr:  errors.New("SongMetadata must not be called"),
				albumErr: errors.New("single Album must not be called for singleton tail wave"),
			},
		}

		downloader := newPipelineDownloader(t, cat, 2)
		rec := &recordingReporter{}
		job := domain.Job{
			ID:           "job-pl-65-distinct",
			Input:        "https://music.apple.com/us/playlist/large/pl.large-160",
			CanonicalKey: "playlist:us:pl.large-160",
		}
		if err := downloader.ProcessJob(context.Background(), job, rec); err != nil {
			t.Fatalf("ProcessJob failed: %v", err)
		}
		if done := countCompletedInRange(rec.snapshot(), 0, totalTracks); done != totalTracks {
			t.Fatalf("completed tracks = %d, want %d", done, totalTracks)
		}
		songWaves := cat.songWavesSnapshot()
		gotSongSizes := make([]int, len(songWaves))
		for i, w := range songWaves {
			gotSongSizes[i] = len(w)
		}
		if !slices.Equal(gotSongSizes, []int{64, 1}) {
			t.Fatalf("SongsBatch wave sizes = %v, want [64 1]", gotSongSizes)
		}
		albumWaves := cat.albumWavesSnapshot()
		gotAlbumSizes := make([]int, len(albumWaves))
		for i, w := range albumWaves {
			gotAlbumSizes[i] = len(w)
		}
		if !slices.Equal(gotAlbumSizes, []int{64, 1}) {
			t.Fatalf("AlbumsBatch wave sizes = %v, want [64 1]", gotAlbumSizes)
		}
		metaCalls, albumCalls := idCounts(calls)
		if len(metaCalls) != 0 || len(albumCalls) != 0 {
			t.Fatalf("unexpected fallback calls: SongMetadata=%v Album=%v, want 0/0", metaCalls, albumCalls)
		}
	})
}

func TestTrackMetadataResolverAlbumBatchCoalescesInFlightAndFallsBackOnMiss(t *testing.T) {
	t.Parallel()

	t.Run("single_album_wave0_avoids_duplicate_album_reads", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			// 66 songs: first 64 belong to album-A (single distinct album in Wave 0),
			// last 2 belong to album-A and album-B.
			const totalTracks = metadataPrefetchWaveSize + 2
			tracks := make([]applemusic.Song, totalTracks)
			songs := make(map[string]applemusic.Song, totalTracks)
			albA := applemusic.Collection{ID: "album-A", Name: "Album A", Artist: "Artist A"}
			albB := applemusic.Collection{ID: "album-B", Name: "Album B", Artist: "Artist B"}
			for i := range totalTracks {
				id := fmt.Sprintf("song-%03d", i)
				albID := "album-A"
				if i == totalTracks-1 {
					albID = "album-B"
				}
				tracks[i] = applemusic.Song{ID: id, Name: id}
				songs[id] = applemusic.Song{ID: id, Name: id, AlbumID: albID, ExtendedAssetURLsResolved: true}
				entry := applemusic.Song{ID: id, Name: id, TrackNumber: i + 1, TrackCount: totalTracks, DiscNumber: 1, DiscCount: 1}
				if albID == "album-A" {
					albA.Tracks = append(albA.Tracks, entry)
				} else {
					albB.Tracks = append(albB.Tracks, entry)
				}
			}
			calls := &callLog{}
			cat := &pipelineFakeCatalog{
				fakeDownloaderCatalog: fakeDownloaderCatalog{
					calls:    calls,
					songs:    songs,
					albums:   map[string]applemusic.Collection{"album-A": albA, "album-B": albB},
					albumErr: errors.New("single Album must not be called"),
				},
			}
			d := newTestDownloader(&Downloader{cfg: simulateConfig(t), catalog: cat})
			res := newTrackMetadataResolver(d, "us")
			stop := res.startPrefetchPipeline(context.Background(), tracks, applemusic.TypePlaylist, true, 8)
			defer stop()

			for _, tr := range tracks {
				got, err := res.song(context.Background(), tr, applemusic.TypePlaylist)
				if err != nil {
					t.Fatalf("song %s failed: %v", tr.ID, err)
				}
				if got.AlbumArtist == "" {
					t.Fatalf("song %s missing album enrichment: %+v", tr.ID, got)
				}
			}
			stop()

			albumWaves := cat.albumWavesSnapshot()
			if len(albumWaves) != 2 || !slices.Equal(albumWaves[0], []string{"album-A"}) || !slices.Equal(albumWaves[1], []string{"album-B"}) {
				t.Fatalf("AlbumsBatch waves = %v, want [[album-A] [album-B]]", albumWaves)
			}
			metaCalls, albumCalls := idCounts(calls)
			if len(metaCalls) != 0 || len(albumCalls) != 0 {
				t.Fatalf("unexpected fallback calls: SongMetadata=%v Album=%v, want 0/0", metaCalls, albumCalls)
			}
		})
	})

	t.Run("inflight_albums_batch_coalesces_waiters_and_falls_back_on_omitted", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			albA := applemusic.Collection{
				ID: "album-A", Name: "Album A", Artist: "Artist A",
				Tracks: []applemusic.Song{{ID: "s1", TrackCount: 1, DiscCount: 1}},
			}
			albB := applemusic.Collection{
				ID: "album-B", Name: "Album B", Artist: "Artist B",
				Tracks: []applemusic.Song{{ID: "s2", TrackCount: 1, DiscCount: 1}},
			}
			batchEntered := make(chan struct{}, 1)
			releaseBatch := make(chan struct{})
			calls := &callLog{}
			cat := &pipelineFakeCatalog{
				fakeDownloaderCatalog: fakeDownloaderCatalog{
					calls:  calls,
					albums: map[string]applemusic.Collection{"album-A": albA, "album-B": albB},
				},
				omitAlbums: map[string]bool{"album-B": true},
				albumsBatchHook: func(ctx context.Context, _ int, _ []string) error {
					select {
					case batchEntered <- struct{}{}:
					default:
					}
					select {
					case <-releaseBatch:
						return nil
					case <-ctx.Done():
						return ctx.Err()
					}
				},
			}
			d := newTestDownloader(&Downloader{cfg: simulateConfig(t), catalog: cat})
			res := newTrackMetadataResolver(d, "us")

			batchDone := make(chan struct{})
			go func() {
				defer close(batchDone)
				res.prefetchAlbumsBatch(context.Background(), []applemusic.Song{
					{ID: "s1", AlbumID: "album-A"},
					{ID: "s2", AlbumID: "album-B"},
				}, true)
			}()
			<-batchEntered

			gotA := make(chan applemusic.Collection, 1)
			gotB := make(chan applemusic.Collection, 1)
			errCh := make(chan error, 2)
			go func() {
				a, err := res.album(context.Background(), "album-A")
				gotA <- a
				errCh <- err
			}()
			go func() {
				b, err := res.album(context.Background(), "album-B")
				gotB <- b
				errCh <- err
			}()
			synctest.Wait()

			// While AlbumsBatch is in flight, both r.album callers must wait on the
			// registered placeholders instead of issuing duplicate Album() requests.
			_, albumCalls := idCounts(calls)
			if len(albumCalls) != 0 {
				t.Fatalf("duplicate Album calls while AlbumsBatch in flight: %v", albumCalls)
			}

			close(releaseBatch)
			<-batchDone
			for range 2 {
				if err := <-errCh; err != nil {
					t.Fatalf("r.album failed: %v", err)
				}
			}
			a, b := <-gotA, <-gotB
			if a.ID != "album-A" || a.Artist != "Artist A" {
				t.Fatalf("album-A = %+v, want coalesced batch result", a)
			}
			if b.ID != "album-B" || b.Artist != "Artist B" {
				t.Fatalf("album-B = %+v, want single-album fallback result after batch omission", b)
			}
			_, albumCalls = idCounts(calls)
			if albumCalls["album-A"] != 0 || albumCalls["album-B"] != 1 {
				t.Fatalf("single Album calls = %v, want album-A=0, album-B=1", albumCalls)
			}
		})
	})
}

func TestPlaylistMetadataPipelineBackgroundPanicPropagatesToCaller(t *testing.T) {
	t.Parallel()

	t.Run("song_and_stop_propagate_background_wave_panic", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			playlist, songs, albums := buildLargePlaylistFixture(80, 8) // Wave 0: 64, Wave 1: 16
			cat := &pipelineFakeCatalog{
				fakeDownloaderCatalog: fakeDownloaderCatalog{
					playlist: playlist,
					songs:    songs,
					albums:   albums,
				},
				songsBatchHook: func(_ context.Context, waveIndex int, _ []string) error {
					if waveIndex == 1 {
						panic("wave-1-boom")
					}
					return nil
				},
			}
			d := newTestDownloader(&Downloader{cfg: simulateConfig(t), catalog: cat})

			// Path 1: caller invokes song() for Wave 1 track on main goroutine.
			res1 := newTrackMetadataResolver(d, "us")
			stop1 := res1.startPrefetchPipeline(context.Background(), playlist.Tracks, applemusic.TypePlaylist, true, 8)
			var songRecovered any
			func() {
				defer func() { songRecovered = recover() }()
				_, _ = res1.song(context.Background(), playlist.Tracks[64], applemusic.TypePlaylist)
			}()
			if songRecovered == nil || !strings.Contains(fmt.Sprint(songRecovered), "wave-1-boom") || !strings.Contains(fmt.Sprint(songRecovered), "prefetchWave") {
				t.Fatalf("song() recovered = %v, want propagated wave-1-boom with prefetchWave stack", songRecovered)
			}
			// Draining stop1 also re-panics cleanly once and must not leak goroutines.
			var stop1Recovered any
			func() {
				defer func() { stop1Recovered = recover() }()
				stop1()
			}()
			if stop1Recovered == nil || !strings.Contains(fmt.Sprint(stop1Recovered), "wave-1-boom") {
				t.Fatalf("stop1() recovered = %v, want propagated wave-1-boom", stop1Recovered)
			}

			// Path 2: caller only invokes stop() on main goroutine (mirrors defer stopPrefetch()).
			cat2 := &pipelineFakeCatalog{
				fakeDownloaderCatalog: fakeDownloaderCatalog{
					playlist: playlist,
					songs:    songs,
					albums:   albums,
				},
				songsBatchHook: func(_ context.Context, waveIndex int, _ []string) error {
					if waveIndex == 1 {
						panic("wave-1-stop-boom")
					}
					return nil
				},
			}
			d2 := newTestDownloader(&Downloader{cfg: simulateConfig(t), catalog: cat2})
			res2 := newTrackMetadataResolver(d2, "us")
			stop2 := res2.startPrefetchPipeline(context.Background(), playlist.Tracks, applemusic.TypePlaylist, true, 8)
			// Let the background goroutine enter and panic inside Wave 1 before
			// stop2() cancels bgCtx and drains it.
			synctest.Wait()
			var stop2Recovered any
			func() {
				defer func() { stop2Recovered = recover() }()
				stop2()
			}()
			if stop2Recovered == nil || !strings.Contains(fmt.Sprint(stop2Recovered), "wave-1-stop-boom") || !strings.Contains(fmt.Sprint(stop2Recovered), "prefetchWave") {
				t.Fatalf("stop2() recovered = %v, want propagated wave-1-stop-boom with prefetchWave stack", stop2Recovered)
			}
		})
	})

	t.Run("process_job_rethrows_background_panic_for_process_recovered", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			playlist, songs, albums := buildLargePlaylistFixture(80, 8)
			cat := &pipelineFakeCatalog{
				fakeDownloaderCatalog: fakeDownloaderCatalog{
					playlist: playlist,
					songs:    songs,
					albums:   albums,
				},
				songsBatchHook: func(_ context.Context, waveIndex int, _ []string) error {
					if waveIndex == 1 {
						panic("wave-1-process-boom")
					}
					return nil
				},
			}
			downloader := newPipelineDownloader(t, cat, 2)
			downloader.logger = discardLogger()
			rec := &recordingReporter{}
			job := domain.Job{
				ID:           "job-bg-panic",
				Input:        "https://music.apple.com/us/playlist/large/pl.large-160",
				CanonicalKey: "playlist:us:pl.large-160",
			}

			var recovered any
			func() {
				defer func() { recovered = recover() }()
				_ = downloader.ProcessJob(context.Background(), job, rec)
			}()
			if recovered == nil {
				t.Fatal("ProcessJob did not propagate background prefetch panic to caller (processRecovered)")
			}
			msg := fmt.Sprint(recovered)
			if !strings.Contains(msg, "wave-1-process-boom") || !strings.Contains(msg, "prefetchWave") {
				t.Fatalf("recovered panic = %q, want wave-1-process-boom and prefetchWave stack", msg)
			}
		})
	})
}

// progressivePipelineCatalog holds back the last album of each wave. The
// regular batch path sees the same delay but cannot report partial progress.
type progressivePipelineCatalog struct {
	*pipelineFakeCatalog
	tail func(context.Context, string) error
}

func (c *progressivePipelineCatalog) AlbumsBatch(ctx context.Context, sf string, ids []string) (map[string]applemusic.Collection, error) {
	albums, err := c.pipelineFakeCatalog.AlbumsBatch(ctx, sf, ids)
	if err == nil {
		err = c.tail(ctx, ids[len(ids)-1])
	}
	return albums, err
}

func (c *progressivePipelineCatalog) AlbumsBatchReady(ctx context.Context, sf string, ids []string, ready func(string, applemusic.Collection)) error {
	albums, err := c.pipelineFakeCatalog.AlbumsBatch(ctx, sf, ids)
	if err != nil {
		return err
	}
	for i, id := range ids {
		if i == len(ids)-1 {
			if err := c.tail(ctx, id); err != nil {
				return err
			}
		}
		if album, ok := albums[id]; ok {
			ready(id, album)
		}
	}
	return nil
}

func TestPlaylistMetadataPipelineReleasesReadyAlbums(t *testing.T) {
	t.Parallel()
	for _, entry := range []string{"process_job", "record_run"} {
		t.Run(entry, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				playlist, songs, albums := buildLargePlaylistFixture(77, 1)
				calls := &callLog{}
				base := &pipelineFakeCatalog{fakeDownloaderCatalog: fakeDownloaderCatalog{
					calls: calls, playlist: playlist, songs: songs, albums: albums,
				}}
				d := newPipelineDownloader(t, base, 2)
				entered, release := make(chan string, 1), make(chan struct{})
				defer close(release)
				d.catalog = &progressivePipelineCatalog{base, func(ctx context.Context, id string) error {
					entered <- id
					select {
					case <-release:
						return nil
					case <-ctx.Done():
						return ctx.Err()
					}
				}}
				job := domain.Job{ID: "run-albums", Input: "https://music.apple.com/us/playlist/large/pl.large-160"}
				rec := &recordingReporter{}
				done := make(chan error, 1)
				if entry == "record_run" {
					job.ResourceKind, job.ResourceID, job.Storefront = domain.ResourcePlaylist, playlist.ID, "us"
					rep := newPipelineRecordReporter(job.ID, playlist.Tracks, jobs.ScopeAudio, "")
					rec = rep.recordingReporter
					go func() { done <- d.ProcessJob(t.Context(), job, rep) }()
				} else {
					job.CanonicalKey = "playlist:us:pl.large-160"
					go func() { done <- d.ProcessJob(t.Context(), job, rec) }()
				}
				for _, last := range []int{63, 76} {
					if id := <-entered; id != fmt.Sprintf("album-%02d", last) {
						t.Fatalf("unexpected tail %q", id)
					}
					waitForReporter(t, rec, "all tracks preceding the blocked album", func(r *recordingReporter) bool {
						return countCompletedInRange(r.snapshot(), 0, last) == last
					})
					if meta, alb := idCounts(calls); len(meta)+len(alb) != 0 {
						t.Fatalf("duplicate single reads: songs %v, albums %v", meta, alb)
					}
					release <- struct{}{}
				}
				if err := <-done; err != nil {
					t.Fatal(err)
				}
			})
		})
	}
}

func TestMixedAlbumStartsResolvedTrackDuringSongBatch(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		album, songs, _ := buildLargePlaylistFixture(3, 3)
		album.Tracks[0] = songs["song-000"]
		calls := &callLog{}
		release := make(chan struct{})
		cat := &pipelineFakeCatalog{
			fakeDownloaderCatalog: fakeDownloaderCatalog{calls: calls, songs: songs},
			songsBatchHook: func(_ context.Context, _ int, ids []string) error {
				if !slices.Equal(ids, []string{"song-001", "song-002"}) {
					t.Errorf("batch ids = %v", ids)
				}
				<-release
				return nil
			},
		}
		res := newTrackMetadataResolver(newPipelineDownloader(t, cat, 1), "us")
		done := make(chan struct{})
		var got [3]applemusic.Song
		go func() {
			defer close(done)
			stop := res.startPrefetchPipeline(t.Context(), album.Tracks, applemusic.TypeAlbum, false, 8)
			defer stop()
			for i, stub := range album.Tracks {
				var err error
				got[i], err = res.song(t.Context(), stub, applemusic.TypeAlbum)
				if err != nil {
					t.Error(err)
				}
			}
		}()
		synctest.Wait()
		if got[0].ID == "" || got[1].ID != "" {
			t.Errorf("expected only resolved track before batch, got %q and %q", got[0].ID, got[1].ID)
		}
		close(release)
		<-done
		if meta, _ := idCounts(calls); len(meta) != 0 || got[2].EnhancedHLS == "" {
			t.Fatalf("unresolved tracks bypassed the batch: %v, %v", meta, got[2])
		}
	})
}

func TestPlaylistProgressiveAlbumTailCleanup(t *testing.T) {
	t.Parallel()
	for _, fail := range []string{"partial", "stop", "panic"} {
		t.Run(fail, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				playlist, songs, albums := buildLargePlaylistFixture(4, 2)
				calls := &callLog{}
				base := &pipelineFakeCatalog{fakeDownloaderCatalog: fakeDownloaderCatalog{
					calls: calls, songs: songs, albums: albums,
				}}
				release := make(chan struct{})
				cat := &progressivePipelineCatalog{base, func(ctx context.Context, _ string) error {
					select {
					case <-ctx.Done():
						return ctx.Err()
					case <-release:
						if fail == "panic" {
							panic("album tail")
						}
						return errors.New("partial batch")
					}
				}}
				res := newTrackMetadataResolver(newPipelineDownloader(t, cat, 1), "us")
				stop := res.startPrefetchPipeline(t.Context(), playlist.Tracks, applemusic.TypePlaylist, true, 8)
				defer stop()
				synctest.Wait()
				res.mu.Lock()
				prefix, pending := res.albums["album-00"], res.albums["album-01"]
				res.mu.Unlock()
				if prefix == nil || pending == nil {
					t.Fatal("missing batch reservations")
				}
				select {
				case <-prefix.done:
				default:
					t.Fatal("first album not released")
				}
				if fail != "stop" {
					close(release)
					synctest.Wait()
				}
				var recovered any
				func() {
					defer func() { recovered = recover() }()
					stop()
				}()
				if fail == "panic" {
					if !strings.Contains(fmt.Sprint(recovered), "album tail") {
						t.Fatalf("panic lost: %v", recovered)
					}
				} else if recovered != nil {
					t.Fatalf("unexpected panic %v", recovered)
				}
				select {
				case <-pending.done:
				default:
					t.Fatal("pending album left blocked")
				}
				if !pending.retryOnMiss || res.albums["album-01"] != nil || res.albums["album-00"] != prefix || prefix.album.ID != "album-00" {
					t.Fatal("incomplete cleanup or lost completed prefix")
				}
				if fail == "partial" {
					for _, stub := range playlist.Tracks {
						got, err := res.song(t.Context(), stub, applemusic.TypePlaylist)
						if err != nil || got.AlbumArtist == "" {
							t.Fatalf("missing album for %s: %v", stub.ID, err)
						}
					}
					if _, got := idCounts(calls); len(got) != 1 || got["album-01"] != 1 {
						t.Fatalf("single reads: %v", got)
					}
				}
			})
		})
	}
}

func TestProgressiveAlbumPanicStopsPendingTrack(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		playlist, songs, albums := buildLargePlaylistFixture(4, 2)
		calls := &callLog{}
		base := &pipelineFakeCatalog{fakeDownloaderCatalog: fakeDownloaderCatalog{
			calls: calls, songs: songs, albums: albums,
		}}
		release := make(chan struct{})
		cat := &progressivePipelineCatalog{base, func(context.Context, string) error {
			<-release
			panic("broken album group")
		}}
		res := newTrackMetadataResolver(newPipelineDownloader(t, cat, 1), "us")
		stop := res.startPrefetchPipeline(t.Context(), playlist.Tracks, applemusic.TypePlaylist, true, 8)
		waiter := make(chan any, 1)
		go func() {
			defer func() { waiter <- recover() }()
			_, _ = res.song(t.Context(), playlist.Tracks[2], applemusic.TypePlaylist)
		}()
		synctest.Wait()
		close(release)
		p := <-waiter
		var stopped any
		func() {
			defer func() { stopped = recover() }()
			stop()
		}()
		if _, single := idCounts(calls); len(single) != 0 || !strings.Contains(fmt.Sprint(p), "broken album group") || !strings.Contains(fmt.Sprint(stopped), "broken album group") {
			t.Fatalf("waiter %v, single reads %v, stop panic %t", p, single, stopped != nil)
		}
	})
}

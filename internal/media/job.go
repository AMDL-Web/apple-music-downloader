package media

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"amdl/internal/applemusic"
	"amdl/internal/config"
	"amdl/internal/domain"
	"amdl/internal/ids"
	"amdl/internal/jobs"
	"amdl/internal/limits"
	"amdl/internal/logging"
	"amdl/internal/wrapper"

	amcore "github.com/SyngUp/amcore-hiro-go"
	"github.com/SyngUp/amcore-hiro-go/ampapi"
)

type crossRegionTargetCatalogNoter interface {
	NoteTargetCatalog(storefront string, targetSongs []ampapi.Song)
}

type crossRegionPeerWarmer interface {
	WarmCrossRegionPeer(ctx context.Context, storefront, peerRegion string, targetSongs []ampapi.Song) error
}

func isTargetCatalogAttestable(t applemusic.Song) bool {
	return t.ID != "" && !applemusic.IsLibrarySongID(t.ID) && (t.ExtendedAssetURLsResolved || strings.TrimSpace(t.EnhancedHLS) != "")
}

func tracksToAMPSongs(tracks []applemusic.Song) []ampapi.Song {
	targetSongs := make([]ampapi.Song, 0, len(tracks))
	for _, t := range tracks {
		if t.ID == "" {
			continue
		}
		targetSongs = append(targetSongs, ampapi.Song{
			ID:                        t.ID,
			ISRC:                      t.ISRC,
			ContentRating:             t.ContentRating,
			DurationInMillis:          t.DurationInMillis,
			AudioTraits:               t.AudioTraits,
			EnhancedHLS:               t.EnhancedHLS,
			ExtendedAssetURLsResolved: t.ExtendedAssetURLsResolved,
		})
	}
	return targetSongs
}

// noteTargetCatalogTracks attests authoritative target-storefront track records
// into the native engine (zero HTTP calls). Unresolved collection stubs (such
// as playlist/station entries fetched without extendedAssetUrls) are skipped so
// they neither falsely attest nor revoke playability; resolved no-HLS tracks
// (DurationInMillis > 0, empty EnhancedHLS) revoke stale HLS state without
// denying WebPlayback, while confirmed placeholders (DurationInMillis <= 0,
// empty EnhancedHLS) revoke both.
func (d *Downloader) noteTargetCatalogTracks(storefront string, tracks []applemusic.Song) {
	if d == nil || d.cfg.Simulate.Enabled || d.wrapper == nil || len(tracks) == 0 {
		return
	}
	noter, ok := d.wrapper.(crossRegionTargetCatalogNoter)
	if !ok {
		return
	}
	attestable := make([]applemusic.Song, 0, len(tracks))
	for _, t := range tracks {
		if isTargetCatalogAttestable(t) {
			attestable = append(attestable, t)
		}
	}
	if len(attestable) == 0 {
		return
	}
	noter.NoteTargetCatalog(storefront, tracksToAMPSongs(attestable))
}

// attachCrossRegionEAFP configures per-job EAFP cross-region scheduling with
// zero upfront peer catalog calls and returns a teardown function that must be
// deferred before the job returns so late detached refusal callbacks cannot
// register background work while shutdown is draining d.background:
//  1. Attests target-storefront playability for already-resolved target tracks
//     (skipping unresolved playlist/station stubs until trackMetadataResolver
//     loads authoritative song records).
//  2. Scopes peer blind-trial suspension to this job so a regional-exclusive
//     album pauses blind peer retries immediately on the first refusal without
//     affecting unrelated concurrent jobs.
//  3. On multi-track jobs, triggers at most one background peer catalog check
//     per refusing peer so mixed albums resume balancing on verified shared
//     tracks while exclusive tracks stay on primary even if the check fails.
func (d *Downloader) attachCrossRegionEAFP(ctx context.Context, storefront string, tracks []applemusic.Song) (context.Context, func()) {
	if d == nil || d.cfg.Simulate.Enabled || d.wrapper == nil || len(tracks) == 0 {
		return ctx, func() {}
	}
	targetSongs := tracksToAMPSongs(tracks)
	if len(targetSongs) == 0 {
		return ctx, func() {}
	}
	d.noteTargetCatalogTracks(storefront, tracks)
	ctx = amcore.WithCrossRegionScope(ctx)
	if len(targetSongs) <= 1 {
		return ctx, func() {}
	}
	warmer, ok := d.wrapper.(crossRegionPeerWarmer)
	if !ok {
		return ctx, func() {}
	}
	var (
		mu      sync.Mutex
		closed  bool
		checked = make(map[string]bool)
	)
	teardown := func() {
		mu.Lock()
		closed = true
		mu.Unlock()
	}
	wrapped := wrapper.WithCrossRegionRefusalObserver(ctx, func(ev amcore.CrossRegionRefusalEvent) {
		peer := strings.ToLower(strings.TrimSpace(ev.AccountRegion))
		if peer == "" {
			return
		}
		mu.Lock()
		if closed || ctx.Err() != nil || checked[peer] {
			mu.Unlock()
			return
		}
		checked[peer] = true
		bg := d.background
		if bg != nil {
			bg.Add(1)
		}
		mu.Unlock()
		run := func() {
			warmCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
			defer cancel()
			span := logging.BeginPerfSpan(ctx, d.logger, "cross_region_refusal_verify", "storefront", storefront, "peer", peer, "tracks", len(targetSongs))
			if err := warmer.WarmCrossRegionPeer(warmCtx, storefront, peer, targetSongs); err != nil && warmCtx.Err() == nil {
				span.End("err", err.Error())
				logging.FromContext(ctx, d.logger).Debug("on-demand cross-region peer check skipped",
					"storefront", storefront, "peer", peer, "tracks", len(targetSongs), "error", err)
				return
			}
			span.End()
		}
		if bg != nil {
			go func() {
				defer bg.Done()
				run()
			}()
		} else {
			go run()
		}
	})
	return wrapped, teardown
}

// ProcessJob implements jobs.Processor: a record run downloads the slots its
// record plans (processRecordRun), a one-off run every track of its input
// (processJob), under the job's effective config. A user cancel finishes
// every unfinished item as cancelled; a cancel whose cause is
// jobs.ErrShutdown leaves items and resume checkpoints for recovery.
func (d *Downloader) ProcessJob(ctx context.Context, job domain.Job, reporter jobs.Reporter) error {
	ctx = logging.WithPerfMeta(ctx, logging.PerfMeta{JobID: job.ID})
	if !job.CreatedAt.IsZero() {
		kind := "oneoff"
		if job.ResourceID != "" {
			kind = "record"
		}
		logging.RecordPerfSpan(ctx, d.logger, "job_queue_wait", job.CreatedAt, time.Now(), "detail", kind)
	}
	// Bind this job to its effective config: the live runtime snapshot with
	// the job's submission-time overrides layered on top. Read once here so
	// a concurrent runtime-config update never changes behavior mid-job.
	cfg, err := job.Overrides.ApplyValidated(d.baseConfig())
	if err != nil {
		return fmt.Errorf("invalid job overrides: %w", err)
	}
	if !cfg.Simulate.Enabled {
		// A runtime config change may point at directories that main() did
		// not create at startup.
		if err := os.MkdirAll(cfg.Download.DownloadsDir, 0o755); err != nil {
			return fmt.Errorf("create downloads dir: %w", err)
		}
		if err := os.MkdirAll(cfg.Download.TempDir, 0o755); err != nil {
			return fmt.Errorf("create temp dir: %w", err)
		}
	}
	jobDownloader := d.withConfig(cfg)
	if jobDownloader.covers == nil {
		jobDownloader.covers = newCoverCache(jobDownloader.catalog)
	}
	jobDownloader.standaloneCoverState = newStandaloneCoverState()
	if job.ResourceID != "" {
		err = jobDownloader.processRecordRun(ctx, job, reporter)
		switch {
		case ctx.Err() != nil && isShutdown(ctx):
			// Interrupted by shutdown: keep items and checkpoints for recovery.
		case ctx.Err() != nil:
			// Paused (or stopped): the items end cancelled, and any partial
			// checkpoints stay for the run that resumes it; remove the folder
			// only if it is already empty.
			jobDownloader.cancelUnfinishedItems(ctx, job.ID, reporter)
			cleanupEmptyResumeOwner(cfg.Download.TempDir, resumeOwner(job))
		default:
			// All track goroutines have exited. Remove the folder immediately
			// if empty (preserving any partial checkpoints from failed tracks
			// or sibling slots in backoff); Manager.run removes the whole
			// owner folder via CleanupRecordArtifacts once no resumable slots
			// remain on the record.
			cleanupEmptyResumeOwner(cfg.Download.TempDir, resumeOwner(job))
		}
		return err
	}
	jobDownloader.storefront = job.Storefront
	err = jobDownloader.processJob(ctx, job, reporter)
	switch {
	case ctx.Err() != nil && isShutdown(ctx):
		// Interrupted by shutdown, the job is not over: its items stay as they
		// are and its checkpoints stay for the recovered run to resume.
	case ctx.Err() != nil:
		// Cancelled by the user. Tracks that never started, and rows from an
		// earlier run the cancel arrived before, still need a terminal state.
		jobDownloader.cancelUnfinishedItems(ctx, job.ID, reporter)
		cleanupResumeOwner(cfg.Download.TempDir, job.ID)
	case err == nil:
		// Failed jobs retain their checkpoints for Retry. Completed and
		// cancelled jobs cannot be retried, so remove every codec/track
		// checkpoint owned by this job, including an earlier codec that later
		// fell back successfully.
		cleanupResumeOwner(cfg.Download.TempDir, job.ID)
	default:
		// Failed one-off runs keep partial checkpoints for Retry, but drop an
		// empty owner folder (for example when failure happened before fetch or
		// after decrypt already discarded the checkpoint).
		cleanupEmptyResumeOwner(cfg.Download.TempDir, job.ID)
	}
	return err
}

// CleanupJobArtifacts implements jobs.ArtifactCleaner for queued cancellation
// and terminal deletion, where no ProcessJob call is available to run the
// lifecycle cleanup above. A job's scratch lives under the runtime
// download.temp_dir; overrides cannot move it. A record run's checkpoints
// belong to its record (resumeOwner), so deleting the run leaves them;
// CleanupRecordArtifacts removes them with the record.
func (d *Downloader) CleanupJobArtifacts(job domain.Job) {
	if job.ResourceID != "" {
		return
	}
	cleanupResumeOwner(d.baseConfig().Download.TempDir, job.ID)
}

// CleanupRecordArtifacts implements jobs.RecordCleaner: it removes the resume
// checkpoints of a record once no resumable slots remain or when the record is
// deleted.
func (d *Downloader) CleanupRecordArtifacts(kind domain.ResourceKind, id string) {
	cleanupResumeOwner(d.baseConfig().Download.TempDir, recordResumeOwner(kind, id))
}

// DetachRecordArtifacts implements jobs.RecordArtifactDetacher: it atomically
// moves the record's deterministic resume directory to a unique trash path so
// the manager can release coordMu before running os.RemoveAll without racing a
// concurrent re-add of the same record.
func (d *Downloader) DetachRecordArtifacts(kind domain.ResourceKind, id string) func() {
	return detachResumeOwner(d.baseConfig().Download.TempDir, recordResumeOwner(kind, id))
}

// resumeOwner owns a run's resume checkpoints: the record for a record run, so
// they outlive a pause, a failed run and a restart and the record's next run
// resumes them; the run itself for a one-off run.
func resumeOwner(job domain.Job) string {
	if job.ResourceID != "" {
		return recordResumeOwner(job.ResourceKind, job.ResourceID)
	}
	return job.ID
}

func recordResumeOwner(kind domain.ResourceKind, id string) string {
	return domain.ResourceRef{Kind: kind, ID: id}.Key()
}

// parseJobInput reconstructs the submission-time parse result of a one-off
// run from its canonical key ("type:storefront:id", written by the manager
// after ValidateRequest). Re-parsing the raw input here instead would apply
// the CURRENT catalog.album_track_url_mode. Jobs without a well-formed key
// fall back to re-parsing. The split lives in jobs.ParseCanonicalKey next to
// the code that builds the key.
func parseJobInput(job domain.Job, albumTrackURLMode string) (applemusic.ParsedURL, error) {
	if key, ok := jobs.ParseKey(job.CanonicalKey); ok {
		return applemusic.ParsedURL{Raw: job.Input, Type: applemusic.URLType(key.Type), Storefront: key.Storefront, ID: key.ID}, nil
	}
	return applemusic.ParseWithAlbumTrackMode(job.Input, albumTrackURLMode)
}

// processJob runs a one-off run (a station, a library playlist the cache does
// not hold): every track of the resolved collection, each once. A file
// already at a track's path is kept and the track skipped, or replaced with
// download.overwrite_existing (handleExistingOutput).
func (d *Downloader) processJob(ctx context.Context, job domain.Job, reporter jobs.Reporter) error {
	parsed, err := parseJobInput(job, d.cfg.Catalog.AlbumTrackURLMode)
	if err != nil {
		return err
	}
	if parsed.Type == applemusic.TypeVideo {
		readSF := parsed.Storefront
		which := "the link's storefront"
		if !d.cfg.Simulate.Enabled && !d.tokens.Serves(parsed.Storefront) {
			if account, aerr := d.AccountStorefront(ctx); aerr == nil && account != "" {
				readSF = account
				which = "the account storefront"
			}
		}
		if err := d.validateStorefront(ctx, readSF, which); err != nil {
			return err
		}
		parsed.Storefront = readSF
		d.storefront = readSF
	} else {
		// The signed-in accounts may change between submission and execution, so
		// retain a defensive check even though Submit already validated this storefront.
		if err := d.validateStorefront(ctx, parsed.Storefront, "the link's storefront"); err != nil {
			return err
		}
	}
	job.Type = string(parsed.Type)
	job.Storefront = parsed.Storefront
	if err := reporter.SetJob(ctx, &job); err != nil {
		return err
	}
	if parsed.Type == applemusic.TypeStation {
		if sc, ok := d.catalog.(stationInfoCatalog); ok {
			if info, serr := sc.Station(ctx, parsed.Storefront, parsed.ID); serr == nil && info.IsLiveStream() {
				return d.processLiveStation(ctx, job, parsed, info, reporter)
			}
		}
	}

	resolveSpan := logging.BeginPerfSpan(ctx, d.logger, "collection_resolve", "detail", string(parsed.Type))
	resolved, _, err := retryValue(ctx, d.cfg.Download.MaxAttempts, retryBackoff, func(int) (resolvedCollection, error) {
		return d.resolveCollection(ctx, parsed, true)
	}, func(failure retryFailure) {
		d.emitRetryEvent(ctx, reporter, job.ID, nil, "resolve_tracks", "", failure)
	})
	resolveSpan.End()
	if err != nil {
		return err
	}
	releaseClaims, err := d.preparePlacements(ctx, &resolved)
	if err != nil {
		return err
	}
	defer releaseClaims()
	tracks := resolved.Tracks
	ctx, flushRoutes := d.attachRouteTracker(ctx, job.ID, reporter)
	defer flushRoutes()
	if !d.cfg.Simulate.Enabled && len(tracks) > 0 {
		var closeEAFP func()
		ctx, closeEAFP = d.attachCrossRegionEAFP(ctx, parsed.Storefront, tracks)
		defer closeEAFP()
	}
	collectionName := resolved.Name
	collectionID := resolved.ID
	job.TotalItems = len(tracks)
	describeJob(&job, resolved)
	if err := reporter.SetJob(ctx, &job); err != nil {
		return err
	}
	targets := d.trackTargets(parsed, resolved)
	// Start standalone covers in the background for both playlist/station and
	// library (song/album/artist) one-off runs so a slow artwork CDN never
	// delays resolving items or starting audio downloads.
	var (
		coverDone        chan struct{}
		primaryCoverDone chan struct{}
		cancelCover      context.CancelCauseFunc
		coverDetached    bool
	)
	reportCoverErr := func(coverCtx context.Context, phase string, coverErr error) {
		if coverErr == nil {
			return
		}
		eventCtx := coverCtx
		if coverCtx.Err() != nil {
			if !errors.Is(context.Cause(coverCtx), errStandaloneCoverTimeout) {
				return
			}
			var cancel context.CancelFunc
			eventCtx, cancel = context.WithTimeout(context.WithoutCancel(coverCtx), terminalWriteTimeout)
			defer cancel()
		}
		logging.FromContext(eventCtx, d.logger).Warn("standalone cover save failed; continuing",
			"phase", phase, "error", coverErr)
		_ = reporter.Event(eventCtx, domain.Event{JobID: job.ID, Type: domain.EventStandaloneCoverFailed, Phase: phase, Message: coverErr.Error()})
	}
	if (parsed.Type == applemusic.TypePlaylist || parsed.Type == applemusic.TypeStation) && len(tracks) > 0 {
		needStatic := d.cfg.Download.SavePlaylistCover
		needMotion := parsed.Type == applemusic.TypePlaylist && len(d.cfg.Download.MotionCoverFiles) > 0
		if needStatic || needMotion {
			var coverCtx context.Context
			coverCtx, cancelCover = context.WithCancelCause(context.WithoutCancel(ctx))
			defer func() {
				if !coverDetached {
					cancelCover(nil)
				}
			}()
			coverDone = make(chan struct{})
			primaryCoverDone = make(chan struct{})
			signalPrimary := sync.OnceFunc(func() { close(primaryCoverDone) })
			first := tracks[0]
			go func() {
				defer close(coverDone)
				defer signalPrimary()
				if parsed.Type == applemusic.TypePlaylist && playlistFolderNeedsAlbumArtist(d.cfg.Download.PlaylistPathFormat) && first.AlbumArtist == "" && len(first.AlbumArtists) == 0 && first.ID != "" {
					if enriched, err := newTrackMetadataResolver(d, parsed.Storefront).song(coverCtx, first, applemusic.TypePlaylist); err == nil && enriched.ID != "" {
						first = enriched
					}
				}
				folder := collectionFolderPathWithRules(d.cfg, d.activeRules, first, parsed.Type, collectionName, collectionID)
				var wg sync.WaitGroup
				if needStatic {
					wg.Add(1)
					go func() {
						defer wg.Done()
						defer signalPrimary()
						reportCoverErr(coverCtx, "playlist_cover", d.savePlaylistCover(coverCtx, resolved.ArtworkURL, folder, false))
					}()
				} else {
					signalPrimary()
				}
				if needMotion {
					wg.Add(1)
					go func() {
						defer wg.Done()
						reportCoverErr(coverCtx, "motion_cover", d.savePlaylistMotionCovers(coverCtx, parsed.Storefront, collectionID, folder, false))
					}()
				}
				wg.Wait()
			}()
		}
	} else if inLibrary(parsed.Type) && len(tracks) > 0 {
		cfg := d.cfg.Download
		if cfg.SaveAlbumCover || cfg.SaveArtistCover || len(cfg.MotionCoverFiles) > 0 {
			type libraryCoverTask struct {
				song      applemusic.Song
				albumDir  string
				artistDir string
			}
			type libraryCoverKey struct {
				albumDir  string
				artistDir string
				albumID   string
			}
			seen := make(map[libraryCoverKey]struct{})
			tasks := make([]libraryCoverTask, 0, 1)
			for i, track := range tracks {
				albumDir, artistDir := targets[i].coverDirs(d.cfg, track)
				song := track
				if targets[i].placement != nil {
					song.AlbumArtworkURL = firstNonEmpty(song.AlbumArtworkURL, targets[i].placement.Album.ArtworkURL)
				}
				key := libraryCoverKey{albumDir: albumDir, artistDir: artistDir, albumID: song.AlbumID}
				if _, dup := seen[key]; dup {
					continue
				}
				seen[key] = struct{}{}
				tasks = append(tasks, libraryCoverTask{song: song, albumDir: albumDir, artistDir: artistDir})
			}
			if len(tasks) > 0 {
				var coverCtx context.Context
				coverCtx, cancelCover = context.WithCancelCause(context.WithoutCancel(ctx))
				defer func() {
					if !coverDetached {
						cancelCover(nil)
					}
				}()
				coverDone = make(chan struct{})
				primaryCoverDone = make(chan struct{})
				signalPrimary := sync.OnceFunc(func() { close(primaryCoverDone) })
				go func() {
					defer close(coverDone)
					defer signalPrimary()
					const maxParallelLibraryCovers = 4
					var sem chan struct{}
					if len(tasks) > maxParallelLibraryCovers {
						sem = make(chan struct{}, maxParallelLibraryCovers)
					}
					var wg sync.WaitGroup
					var primaryWG sync.WaitGroup
					if cfg.SaveAlbumCover {
						primaryWG.Add(len(tasks))
						go func() {
							primaryWG.Wait()
							signalPrimary()
						}()
					} else {
						signalPrimary()
					}
					launched := 0
				coverLoop:
					for _, task := range tasks {
						if coverCtx.Err() != nil {
							break
						}
						if sem != nil {
							select {
							case sem <- struct{}{}:
							case <-coverCtx.Done():
								break coverLoop
							}
						}
						launched++
						wg.Add(1)
						go func(task libraryCoverTask) {
							defer wg.Done()
							if sem != nil {
								defer func() { <-sem }()
							}
							var onPrimary func()
							if cfg.SaveAlbumCover {
								onPrimary = primaryWG.Done
							}
							if err := d.saveStandaloneCoversWithNotify(coverCtx, task.song, parsed.Type, parsed.Storefront, task.albumDir, task.artistDir, onPrimary); err != nil {
								reportCoverErr(coverCtx, standaloneCoverErrorPhase(err), err)
							}
						}(task)
					}
					if cfg.SaveAlbumCover {
						for range len(tasks) - launched {
							primaryWG.Done()
						}
					}
					wg.Wait()
				}()
			}
		}
	}
	stopOrDetachCovers := func() {
		if coverDone == nil {
			return
		}
		if ctx.Err() != nil {
			cancelCover(ctx.Err())
			<-coverDone
			return
		}
		select {
		case <-coverDone:
			cancelCover(nil)
			return
		default:
		}
		grace := d.coverGraceTimeout(job, reporter)
		if grace > 0 && primaryCoverDone != nil {
			timer := time.NewTimer(grace)
			select {
			case <-coverDone:
				timer.Stop()
				cancelCover(nil)
				return
			case <-primaryCoverDone:
				timer.Stop()
			case <-timer.C:
			}
			select {
			case <-coverDone:
				cancelCover(nil)
				return
			default:
			}
		}
		coverDetached = true
		doneCh, cancelFn := coverDone, cancelCover
		bgTimeout := d.coverBackgroundTimeout()
		detach := func() {
			timer := time.AfterFunc(bgTimeout, func() {
				cancelFn(errStandaloneCoverTimeout)
			})
			defer timer.Stop()
			defer cancelFn(nil)
			<-doneCh
		}
		if d.background != nil {
			d.background.Go(detach)
		} else {
			go detach()
		}
	}
	// Emit after title/total_items/artwork are persisted so the overview feed
	// can push a download_upserted with the real name (not just the URL).
	message := string(parsed.Type)
	if err := reporter.Event(ctx, domain.Event{JobID: job.ID, Type: domain.EventResolvedInput, Message: message, Payload: domain.MarshalEventPayload(job, map[string]any{"message": message})}); err != nil {
		if cancelCover != nil {
			cancelCover(err)
			<-coverDone
		}
		return err
	}
	if len(tracks) == 0 {
		stopOrDetachCovers()
		return fmt.Errorf("no downloadable songs found")
	}
	stopCoverWarmup := d.prefetchEmbeddedCovers(ctx, parsed.Type, resolved)
	defer stopCoverWarmup()
	d.startMotionArtworkBackfill(ctx, job.ID, parsed, tracks, reporter)

	items, finished, err := syncJobItems(ctx, job, tracks, reporter)
	if err != nil {
		if cancelCover != nil {
			cancelCover(err)
			<-coverDone
		}
		return err
	}
	metadata := newTrackMetadataResolver(d, parsed.Storefront)
	order := metadata.planOneOff(tracks, finished)
	stopPrefetch := func() {}
	if parsed.Type != applemusic.TypeSong && len(tracks) > 1 {
		backend := d.backend()
		needed := make([]applemusic.Song, 0, len(tracks))
		for _, i := range order {
			if outPath, ok := targets[i].earlySkipPath(d.cfg, tracks[i]); ok {
				if _, exists := backend.statOutput(outPath); exists {
					continue
				}
			}
			needed = append(needed, tracks[i])
		}
		stopPrefetch = metadata.startPrefetchPipeline(
			ctx,
			needed,
			parsed.Type,
			parsed.Type == applemusic.TypePlaylist || parsed.Type == applemusic.TypeStation,
			d.trackLookaheadLimit(),
		)
	}
	defer stopPrefetch()

	if parsed.Type == applemusic.TypeAlbum && d.cfg.Download.ReplayGain == config.ReplayGainAlbum {
		d.albumRG = newAlbumReplayGainCollector()
	}
	log := logging.FromContext(ctx, d.logger)
	completion, ctx := attachJobCompletionTracker(ctx, len(order))
	runErr := runTrackTasksBounded(ctx, log, len(order), make([]bool, len(order)), d.trackLookaheadLimit(), false, func(trackCtx context.Context, pos int) error {
		defer completion.markFinished(pos)
		i := order[pos]
		trackCtx = limits.WithSubpriority(trackCtx, int64(i))
		trackCtx = completion.withTrack(trackCtx, pos)
		run := d.newTrackRun(job, items[i], tracks[i], targets[i], metadata, reporter)
		run.standaloneCoversHandled = true
		err := d.runLogged(trackCtx, run)
		if errors.As(err, new(slotUnavailableError)) {
			// Not offered / rights-restricted is an outcome, not a failure of the run.
			return nil
		}
		return err
	})
	stopPrefetch()
	if runErr == nil && ctx.Err() == nil && d.albumRG != nil {
		d.finalizeOneOffAlbumReplayGain(ctx)
	}
	stopOrDetachCovers()
	return runErr
}

// Record slots already arrive in track order. A one-off playlist can repeat
// every song again much later. Dispatch repeats together so those consumers
// cannot pin an entire playlist; retain the original item, position and
// semaphore subpriority for each occurrence.
func (r *trackMetadataResolver) planOneOff(tracks []applemusic.Song, finished []bool) []int {
	order := make([]int, 0, len(tracks))
	var repeats map[string][]int
	for i, track := range tracks {
		if finished[i] {
			continue
		}
		r.planTrack(track.ID)
		if r.remaining[track.ID] == 1 {
			order = append(order, i)
		} else {
			if repeats == nil {
				repeats = make(map[string][]int)
			}
			repeats[track.ID] = append(repeats[track.ID], i)
		}
	}
	if repeats == nil {
		return order
	}
	grouped := make([]int, 0, len(tracks))
	for _, i := range order {
		grouped = append(grouped, i)
		grouped = append(grouped, repeats[tracks[i].ID]...)
	}
	return grouped
}

// describeJob copies the resolved collection's display values onto job.
// Private playlists return a pre-signed S3 artwork URL; it is kept verbatim
// even though it will expire.
func describeJob(job *domain.Job, resolved resolvedCollection) {
	job.Title = resolved.Name
	job.ArtworkURL = resolved.ArtworkURL
	job.ArtistName = resolved.ArtistName
	job.ArtistURL = resolved.ArtistURL
	job.CuratorName = resolved.CuratorName
	job.ReleaseDate = resolved.ReleaseDate
	job.Genre = resolved.Genre
	job.ArtworkBgColor = resolved.ArtworkColors.BgColor
	job.ArtworkTextColor1 = resolved.ArtworkColors.TextColor1
	job.ArtworkTextColor2 = resolved.ArtworkColors.TextColor2
	job.ArtworkTextColor3 = resolved.ArtworkColors.TextColor3
	job.ArtworkTextColor4 = resolved.ArtworkColors.TextColor4
}

// runLogged runs one track and logs its failure.
func (d *Downloader) runLogged(ctx context.Context, run *trackRun) error {
	err := run.run(ctx)
	if err != nil && ctx.Err() == nil && !errors.As(err, new(slotUnavailableError)) {
		attrs := []any{"item_id", run.item.ID, "adam_id", run.item.AdamID, "error", err}
		if run.slot != nil {
			attrs = append(attrs, "slot", run.slot.Slot)
		}
		if body := logging.UpstreamBody(err); body != "" {
			attrs = append(attrs, "upstream_body", body)
		}
		logging.FromContext(ctx, d.logger).Error("track failed", attrs...)
	}
	return err
}

// trackTargets places each resolved track once, before any track runs. A
// song, album or artist track takes its library path and cover folders from
// its placement; a playlist or station track is numbered by its position in
// the list and expands its template per codec attempt.
func (d *Downloader) trackTargets(parsed applemusic.ParsedURL, resolved resolvedCollection) []trackTarget {
	targets := make([]trackTarget, len(resolved.Tracks))
	for i := range resolved.Tracks {
		target := trackTarget{
			storefront: parsed.Storefront, collectionType: parsed.Type, collectionName: resolved.Name,
			collectionID: resolved.ID, collectionIndex: i + 1,
			pathRules: d.activeRules,
		}
		if inLibrary(parsed.Type) && i < len(resolved.Placements) {
			placement := resolved.Placements[i]
			target.collectionIndex = placement.Number
			target.placement = &placement
			target.albumDir, target.artistDir = libraryPlacementCoverDirs(d.cfg, placement)
		}
		targets[i] = target
	}
	return targets
}

// runTrackTasks starts every unfinished track without a per-job concurrency
// cap. Global resource pools inside the track pipeline provide the actual
// bounds. Each task gets its zero-based track index as a subpriority beneath
// the job priority already on ctx, so contended capacity favors earlier tracks
// within the same job. It never returns before tasks already started have
// exited, and it stops launching new work once cancellation is observed.
//
// It returns the first task error. With cancelOnError that error also cancels
// the tasks still running, for callers whose result is worthless once one task
// failed; a download job leaves it off, because one failed track must not stop
// the rest of an album. A panicking task is logged with its stack and counts as
// that task's error.
func runTrackTasks(ctx context.Context, log *slog.Logger, total int, finished []bool, cancelOnError bool, task func(context.Context, int) error) error {
	return runTrackTasksBounded(ctx, log, total, finished, 0, cancelOnError, task)
}

func runTrackTasksBounded(ctx context.Context, log *slog.Logger, total int, finished []bool, maxConcurrent int, cancelOnError bool, task func(context.Context, int) error) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var sem chan struct{}
	if maxConcurrent > 0 && maxConcurrent < total {
		sem = make(chan struct{}, maxConcurrent)
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	var firstErr error
	record := func(err error) {
		mu.Lock()
		defer mu.Unlock()
		if firstErr == nil {
			firstErr = err
			if cancelOnError {
				cancel(err)
			}
		}
	}
	var stopped error
	for i := range total {
		if finished[i] {
			// Finished in a previous run of this job; keep the item as-is.
			continue
		}
		if err := ctx.Err(); err != nil {
			stopped = err
			break
		}
		if sem != nil {
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				stopped = ctx.Err()
			}
			if stopped != nil {
				break
			}
		}
		trackCtx := limits.WithSubpriority(ctx, int64(i))
		wg.Go(func() {
			if sem != nil {
				defer func() { <-sem }()
			}
			defer func() {
				if p := recover(); p != nil {
					log.Error("track task panicked", "index", i, "panic", p, "stack", string(debug.Stack()))
					record(fmt.Errorf("track %d panicked: %v", i, p))
				}
			}()
			if err := task(trackCtx, i); err != nil {
				record(err)
			}
		})
	}
	wg.Wait()
	mu.Lock()
	defer mu.Unlock()
	if firstErr != nil {
		return firstErr
	}
	return stopped
}

// syncJobItems reconciles the resolved track list with the item rows a
// previous run of this job may have left behind (a run recovered after a
// restart), instead of inserting duplicates. An item that already finished
// keeps its state and is flagged in the returned finished slice so the caller
// excludes it from downloading; everything else is reset to queued and
// re-processed under its original item id. Rows whose track no longer appears
// in the resolved collection (e.g. a playlist edited between runs) are removed
// so the progress counters stay consistent with total_items. Tracks never
// seen before get a fresh item row, as on a first run.
func syncJobItems(ctx context.Context, job domain.Job, tracks []applemusic.Song, reporter jobs.Reporter) ([]domain.JobItem, []bool, error) {
	previous, err := reporter.ListItems(ctx, job.ID)
	if err != nil {
		return nil, nil, err
	}
	previousByAdamID := make(map[string][]domain.JobItem, len(previous))
	for _, item := range previous {
		previousByAdamID[item.AdamID] = append(previousByAdamID[item.AdamID], item)
	}
	takePrevious := func(adamID string) (domain.JobItem, bool) {
		queued := previousByAdamID[adamID]
		if len(queued) == 0 {
			return domain.JobItem{}, false
		}
		previousByAdamID[adamID] = queued[1:]
		return queued[0], true
	}

	items := make([]domain.JobItem, len(tracks))
	finished := make([]bool, len(tracks))
	batch, hasBatch := reporter.(itemBatchReporter)
	var toCreateIdx []int
	var toCreate []domain.JobItem
	for i, track := range tracks {
		if prev, ok := takePrevious(track.ID); ok {
			indexChanged := prev.Index != i+1
			lyricsChanged := prev.HasLyrics != track.HasLyrics
			prev.Index = i + 1
			// has_lyrics is documented as set at collection resolve, so reused
			// rows take the fresh catalog value instead of exposing a stale flag
			// until the per-track metadata refresh — which finished items never
			// reach.
			prev.HasLyrics = track.HasLyrics
			if prev.Finished() {
				finished[i] = true
			} else {
				prev.ResetForRetry()
			}
			items[i] = prev
			if !finished[i] || indexChanged || lyricsChanged {
				if err := reporter.UpdateItem(ctx, &prev); err != nil {
					return nil, nil, err
				}
			}
			continue
		}
		items[i] = domain.JobItem{
			ID: ids.NewID("item"), JobID: job.ID, AdamID: track.ID, Kind: string(track.MediaKind()), Index: i + 1,
			Title: track.Name, Artist: track.ArtistName, Album: track.AlbumName, DurationMS: track.DurationInMillis,
			ArtworkURL: firstNonEmpty(track.ArtworkURL, track.AlbumArtworkURL), HasLyrics: track.HasLyrics,
			Status: domain.ItemQueued,
		}
		if hasBatch {
			toCreateIdx = append(toCreateIdx, i)
			toCreate = append(toCreate, items[i])
			continue
		}
		if err := reporter.AddItem(ctx, &items[i]); err != nil {
			return nil, nil, err
		}
	}
	if hasBatch && len(toCreate) > 0 {
		if err := batch.AddItems(ctx, toCreate); err != nil {
			return nil, nil, err
		}
		for j, idx := range toCreateIdx {
			items[idx] = toCreate[j]
		}
	}
	var staleIDs []string
	for _, leftover := range previousByAdamID {
		for _, stale := range leftover {
			if hasBatch {
				staleIDs = append(staleIDs, stale.ID)
				continue
			}
			if err := reporter.RemoveItem(ctx, stale.ID); err != nil {
				return nil, nil, err
			}
		}
	}
	if hasBatch && len(staleIDs) > 0 {
		if err := batch.RemoveItems(ctx, staleIDs); err != nil {
			return nil, nil, err
		}
	}
	return items, finished, nil
}

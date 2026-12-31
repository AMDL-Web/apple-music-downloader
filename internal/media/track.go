package media

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	amcore "github.com/SyngUp/amcore-hiro-go"
	"github.com/SyngUp/amcore-hiro-go/playback"

	"amdl/internal/applemusic"
	"amdl/internal/config"
	"amdl/internal/db"
	"amdl/internal/domain"
	"amdl/internal/jobs"
	"amdl/internal/logging"
	"amdl/internal/outputrule"
)

// trackTarget is where a track of a collection lands: the values the path
// templates expand besides the track's own metadata.
type trackTarget struct {
	storefront      string
	collectionType  applemusic.URLType
	collectionName  string
	collectionID    string
	collectionIndex int
	// placement, albumDir and artistDir place a song, album or artist track
	// in the library (libraryTrackPathFor, libraryCoverDirs). placement is nil
	// for playlist and station tracks.
	placement *libraryPlacement
	pathRules *outputrule.Pipeline
	albumDir  string
	artistDir string
	// fixedPath is the path of the file the slot completed before (a reset of
	// a done slot). It wins over the template, so a template change since
	// does not move the file. fixedPathInfo snapshots its identity at reset
	// start so cross-extension cleanup never deletes a concurrent replacement
	// written while the new format downloaded.
	fixedPath     string
	fixedPathInfo os.FileInfo
	// A missing file can change extension without authorizing replacement
	// of a file at the new path.
	fixedPathMissing bool
	// extra marks another quality of a downloaded track: unless the template
	// names {Codec} or {Quality}, it is named after mainPath, the track's
	// main file, with a quality suffix (qualitySuffixedPath).
	extra    bool
	mainPath string
	// albumTrackCount carries the authoritative album track total cached for
	// playlist and station tracks after metadata resolution.
	albumTrackCount int
	// replace authorizes this reset to replace the slot's existing file.
	replace bool
}

// outputPath is the path of the attempt with codec and its quality label.
// Every attempt expands the template again, so a template that names {Codec}
// or {Quality} gives each codec its own name. When replacing or restoring a
// missing file, keep its folder and base name and use the attempt's extension.
func (t trackTarget) outputPath(cfg config.Config, song applemusic.Song, codec, quality string) string {
	if t.fixedPath != "" {
		if (t.replace || t.fixedPathMissing) && codec != "" && !song.IsMusicVideo() && t.collectionType != applemusic.TypeVideo {
			_, wantExt := outputCodecAndExt(cfg.Download, codec)
			if curExt := filepath.Ext(t.fixedPath); curExt != "" && !strings.EqualFold(curExt, wantExt) {
				return stripAudioExt(t.fixedPath) + wantExt
			}
		}
		return t.fixedPath
	}
	if t.extra && !fileNamesQuality(pathPattern(cfg, t.collectionType)) {
		main := t.mainPath
		if main == "" {
			main = t.templatePath(cfg, song, "", "")
		}
		outCodec, ext := outputCodecAndExt(cfg.Download, codec)
		return qualitySuffixedPathWithExt(main, outCodec, quality, ext)
	}
	return t.templatePath(cfg, song, codec, quality)
}

func (t trackTarget) templatePath(cfg config.Config, song applemusic.Song, codec, quality string) string {
	if t.placement != nil {
		return libraryTrackPathFor(cfg, *t.placement, codec, quality)
	}
	return outputPathWithRulesAndAlbumCount(cfg, t.pathRules, song, t.albumTrackCount, t.collectionType, t.collectionIndex, t.collectionName, t.collectionID, codec, quality)
}

func (t trackTarget) coverDirs(cfg config.Config, song applemusic.Song) (albumDir, artistDir string) {
	if t.placement != nil {
		return t.albumDir, t.artistDir
	}
	if t.pathRules.AffectsPaths() {
		song = applyOutputToSongForPathsWithAlbumCount(t.pathRules, song, t.albumTrackCount)
	}
	return libraryCoverDirs(cfg, trackAlbum(song))
}

// trackRun carries one track through the pipeline: metadata and standalone
// covers, then each configured codec until one completes. The embedded cover
// and the lyrics are started asynchronously (and concurrently with each other)
// by the first codec attempt whose output path is free, overlapping with audio
// transfer, key prefetching, decryption and verification until
// finalizeTrackOutput joins them before writing sidecars and tags; a track
// already on disk is skipped without asking for either. It owns the item and
// every status, message and event the item publishes; the media backend does
// the I/O. A run ends with the item completed, skipped, failed or cancelled,
// except on shutdown, which leaves the item as it is for recovery.
type trackRun struct {
	d     *Downloader
	media mediaBackend
	job   domain.Job
	item  domain.JobItem
	// initial is the track as the collection resolve produced it; song is the
	// refreshed metadata the pipeline uses once resolveMetadata ran.
	initial  applemusic.Song
	song     applemusic.Song
	target   trackTarget
	metadata *trackMetadataResolver

	// base is the job's reporter; reporter is the progress gate in front of it.
	// Everything reports through the gate except publish itself. itemMu
	// serializes r.item updates between the track's main goroutine and any
	// slow-stage watchdog firing an out-of-band WaitNotice.
	itemMu   sync.Mutex
	base     jobs.Reporter
	reporter jobs.Reporter
	gate     *progressGate
	// lastStatus and lastProgress are what the last item_progress published.
	lastStatus          domain.ItemStatus
	lastProgress        domain.ItemProgress
	downloadLabel       string // pending meter message, formatted only on publication
	downloadBaseMessage string // message the pending meter may replace

	// Each codec gets one initial fetch. Only additional fetches count
	// against this track's shared retry budget.
	fetchRetriesUsed int

	output       outputLease
	mvClaimedKey string
	// slot and record are set for a slot of a record run (processRecordRun):
	// the run claims the slot's path before it downloads and reports the
	// slot's outcome (reportSlot). Both nil for a one-off run.
	slot   *jobs.PlannedSlot
	record jobs.RecordReporter
	// owner owns the resume checkpoints (resumeOwner). quality is the label
	// of the attempt that last named the output, lastOutPath that path.
	// replaceOldPath holds a superseded file path (for example an .m4a replaced
	// by .flac on Reset) to remove only after SlotDone commits the new path.
	owner          string
	quality        string
	lastOutPath    string
	replaceOldPath string
	replaceOldInfo os.FileInfo
	// lyricsOnly makes the run a lyrics refresh of the slot's file
	// (refreshLyrics) instead of a download.
	lyricsOnly bool
	// standaloneCoversHandled marks a one-off library run whose job runner
	// already launched standalone album/artist/motion covers asynchronously so
	// individual tracks do not block on processOutputLocks before stream select.
	standaloneCoversHandled bool
	// enriched is set once cover and lyrics hold what enrich fetched.
	// enrichment holds the in-flight background cover/lyrics fetch until
	// awaitEnrich applies it or stopEnrich cancels and drains it.
	enriched   bool
	enrichment *trackEnrichment
	cover      []byte
	lyrics     trackLyrics
	timings    trackTimings
}

// trackTimings records per-stage wall durations for debug performance
// telemetry emitted when a track finishes.
type trackTimings struct {
	startedAt     time.Time
	resolve       time.Duration
	selectStream  time.Duration
	selection     playback.EnhancedTimings
	enrich        time.Duration
	enrichWait    time.Duration
	cover         time.Duration
	lyrics        time.Duration
	coverBytes    int
	coverCacheHit bool
	keyWait       time.Duration
	download      time.Duration
	waitInFlight  time.Duration
	waitDownload  time.Duration
	cdnDownload   time.Duration
	decrypt       time.Duration
	decryptWork   time.Duration
	verify        time.Duration
	tag           time.Duration
	commit        time.Duration
}

func (d *Downloader) newTrackRun(job domain.Job, item domain.JobItem, initial applemusic.Song, target trackTarget, metadata *trackMetadataResolver, reporter jobs.Reporter) *trackRun {
	if target.replace && target.fixedPath != "" && target.fixedPathInfo == nil {
		target.fixedPathInfo = snapshotSupersededFile(target.fixedPath)
	}
	r := &trackRun{
		d: d, media: d.backend(), job: job, item: item, initial: initial, target: target, metadata: metadata,
		base: reporter, lastProgress: domain.ItemProgress{Download: -1, Decrypt: -1}, owner: resumeOwner(job),
	}
	r.gate = newProgressGate(reporter, progressEventInterval(d.cfg))
	r.gate.emit = r.publish
	r.reporter = r.gate
	return r
}

// run processes the track, writes its terminal state and, for a slot of a
// record run, reports the slot's outcome. A panic anywhere in the pipeline
// fails this item instead of the process.
func (r *trackRun) run(ctx context.Context) (err error) {
	if r.metadata != nil {
		defer r.metadata.releaseTrack(r.initial.ID)
	}
	ctx = logging.WithPerfMeta(ctx, logging.PerfMeta{
		JobID:  r.job.ID,
		ItemID: r.item.ID,
		AdamID: firstNonEmpty(r.item.AdamID, r.initial.ID),
	})
	ctx = withWaitNoticeSink(ctx, func(notice *domain.WaitNotice) {
		r.setWaitNotice(ctx, notice)
	})
	if r.target.placement != nil {
		ctx = withAlbumTrackCount(ctx, r.target.placement.Album.TrackCount)
	}
	r.timings.startedAt = time.Now()
	defer func() {
		r.stopEnrich()
		r.cover = nil
		r.output.release()
		r.releaseMVPathClaim()
	}()
	defer func() {
		if p := recover(); p != nil {
			logging.FromContext(ctx, r.d.logger).Error("track pipeline panicked",
				"job_id", r.job.ID, "item_id", r.item.ID, "adam_id", r.item.AdamID,
				"panic", p, "stack", string(debug.Stack()))
			err = r.finish(ctx, fmt.Errorf("track pipeline panicked: %v", p))
		}
		r.reportSlot(ctx, err)
	}()
	return r.finish(ctx, r.process(ctx))
}

// finish turns the pipeline's outcome into the item's terminal state.
// Completed and skipped items were written where they finished. A cancelled
// job's item becomes cancelled; a shutdown leaves it untouched, so recovery
// resumes it; anything else fails it.
func (r *trackRun) finish(ctx context.Context, err error) error {
	switch {
	case err == nil:
		return nil
	case ctx.Err() != nil && isShutdown(ctx):
		return err
	case ctx.Err() != nil:
		// The cancelled snapshot below carries the latest meter values, so a
		// held one need not go out first on a context that cannot write it.
		r.gate.discard()
		r.d.markCancelled(ctx, r.base, r.job.ID, &r.item)
		return err
	}
	// A held meter value goes out first, as the item's last live state, then
	// the failure.
	r.gate.flush(ctx)
	if errors.As(err, new(slotUnavailableError)) {
		r.finishUnavailable(ctx, err)
		return err
	}
	r.item.Status = domain.ItemFailed
	r.item.CodecFallback = nil
	r.item.Error = err.Error()
	if r.item.StatusMessage == "" || r.item.Attempt == 0 {
		r.item.StatusMessage = "Download failed: " + err.Error()
	}
	failAttrs := []any{
		"job_id", r.job.ID, "item_id", r.item.ID, "adam_id", r.item.AdamID,
		"title", r.item.Title, "codec", r.item.Codec, "error", err,
	}
	if body := logging.UpstreamBody(err); body != "" {
		failAttrs = append(failAttrs, "upstream_body", body)
	}
	logging.FromContext(ctx, r.d.logger).Debug("track failed", failAttrs...)
	r.d.persistTerminal(ctx, r.reporter, &r.item, func() domain.Event {
		return domain.Event{JobID: r.job.ID, ItemID: r.item.ID, Type: domain.EventItemFailed, Message: err.Error(), Payload: domain.MarshalEventPayload(r.item, map[string]any{"message": err.Error()})}
	})
	return err
}

// publish persists the item and emits it as an item_progress event. The full
// JobItem rides in the payload so a client updates from the stream alone.
func (r *trackRun) publish(ctx context.Context) {
	r.itemMu.Lock()
	r.publishLocked(ctx)
	r.itemMu.Unlock()
}

func (r *trackRun) publishLocked(ctx context.Context) {
	if r.downloadLabel != "" {
		// An explicit retry or failure message always takes precedence.
		if r.item.StatusMessage == r.downloadBaseMessage && r.item.Status == domain.ItemDownloading {
			r.item.StatusMessage = fmt.Sprintf("%s %.0f%%", r.downloadLabel, r.item.Progress.Download*100)
		}
		r.downloadLabel, r.downloadBaseMessage = "", ""
	}
	r.lastStatus = r.item.Status
	r.lastProgress = r.item.Progress
	r.gate.emitted()
	snap := r.item
	if pub, ok := r.base.(itemProgressPublisher); ok {
		_ = pub.PublishItemProgress(ctx, &snap, func() domain.Event {
			return itemProgressEvent(r.job.ID, snap)
		})
		return
	}
	_ = r.base.UpdateItem(ctx, &snap)
	_ = r.base.Event(ctx, itemProgressEvent(r.job.ID, snap))
}

func (r *trackRun) setWaitNotice(ctx context.Context, notice *domain.WaitNotice) {
	r.itemMu.Lock()
	defer r.itemMu.Unlock()
	if r.item.Finished() ||
		r.item.Status == domain.ItemFailed ||
		r.item.Status == domain.ItemCancelled ||
		r.item.Status == domain.ItemUnavailable {
		return
	}
	if notice == nil && r.item.WaitNotice == nil {
		return
	}
	if notice != nil && r.item.WaitNotice != nil &&
		notice.Code == r.item.WaitNotice.Code &&
		notice.Stage == r.item.WaitNotice.Stage &&
		notice.Detail == r.item.WaitNotice.Detail {
		return
	}
	r.item.WaitNotice = notice.Clone()
	r.publishLocked(ctx)
}

// downloadMeter keeps the exact byte count even within one rounded percent.
// A watchdog snapshot or a flush can publish it at any time. No per-chunk
// progress closure or formatted message is needed on the suppressed path.
func (r *trackRun) downloadMeter(ctx context.Context, label string) transferProgress {
	return func(done, total int64) {
		if total <= 0 {
			return
		}
		r.itemMu.Lock()
		defer r.itemMu.Unlock()
		p := &r.item.Progress
		p.Download, p.DownloadBytes = clampFrac(float64(done)/float64(total)), max(done, 0)
		if r.downloadLabel == "" {
			r.downloadLabel, r.downloadBaseMessage = label, r.item.StatusMessage
		}
		// 99.5% may have already rounded to 100% before the last byte.
		if (metersChanged(r.lastProgress, *p) || (p.Download == 1 && r.lastProgress.Download < 1)) && r.gate.allowOrHold() {
			r.publishLocked(ctx)
		}
	}
}

func (r *trackRun) stageSetter(ctx context.Context) publishStage {
	return func(status domain.ItemStatus, message string, mutate func(*domain.ItemProgress)) {
		r.itemMu.Lock()
		defer r.itemMu.Unlock()
		r.downloadLabel, r.downloadBaseMessage = "", ""
		r.item.Status = status
		r.item.StatusMessage = message
		if mutate != nil {
			mutate(&r.item.Progress)
		}
		if status != r.lastStatus || stagesChanged(r.lastProgress, r.item.Progress) {
			r.item.WaitNotice = nil
			r.publishLocked(ctx)
			return
		}
		if metersChanged(r.lastProgress, r.item.Progress) && r.gate.allowOrHold() {
			r.publishLocked(ctx)
		}
	}
}

func (r *trackRun) maxAttempts() int { return r.d.cfg.Download.MaxAttempts }

// earlySkipPath returns the track's final output path before resolveMetadata
// when it is already completely determined (a fixed path, or a non-extra
// placed library track whose template does not name {Codec} or {Quality}) and
// an existing file would be adopted rather than overwritten.
func (t trackTarget) earlySkipPath(cfg config.Config, initial applemusic.Song) (string, bool) {
	return t.earlySkipPathForCodec(cfg, initial, "")
}

func (t trackTarget) earlySkipPathForCodec(cfg config.Config, initial applemusic.Song, prefCodec string) (string, bool) {
	if t.replace || cfg.Download.OverwriteExisting {
		return "", false
	}
	if t.fixedPath != "" {
		return t.fixedPath, true
	}
	if t.placement == nil || t.extra {
		return "", false
	}
	if pathNamesQuality(pathPattern(cfg, t.collectionType)) {
		return "", false
	}
	if prefCodec == "" && len(cfg.Download.QualityPriority) > 0 {
		prefCodec = cfg.Download.QualityPriority[0]
	}
	return t.outputPath(cfg, initial, prefCodec, ""), true
}

func (r *trackRun) earlySkipPath() (string, bool) {
	if r.isMusicVideo() || applemusic.IsLibrarySongID(r.initial.ID) {
		return "", false
	}
	prefCodec := ""
	if codecs, err := r.slotCodecs(); err == nil && len(codecs) > 0 {
		prefCodec = codecs[0]
	}
	return r.target.earlySkipPathForCodec(r.d.cfg, r.initial, prefCodec)
}

// isAlreadyOnDisk reports whether this track qualifies for early skip-existing
// and already has a file at its target path. Callers use it to omit already
// downloaded tracks from batch metadata prefetches.
func (r *trackRun) isAlreadyOnDisk() bool {
	outPath, ok := r.earlySkipPath()
	if !ok {
		return false
	}
	_, exists := r.media.statOutput(outPath)
	return exists
}

func (r *trackRun) process(ctx context.Context) error {
	defer r.stopEnrich()
	if r.lyricsOnly {
		return r.refreshLyrics(ctx)
	}
	set := r.stageSetter(ctx)
	// Fast skip-existing: when the target path is known from placement (or a
	// fixed slot path) and a finished file is already on disk, adopt it before
	// fetching per-track metadata, manifests, covers or lyrics.
	if outPath, ok := r.earlySkipPath(); ok {
		if _, exists := r.media.statOutput(outPath); exists {
			r.song = r.initial
			if r.slot == nil && !r.standaloneCoversHandled {
				r.saveStandaloneCovers(ctx)
			}
			skipped, err := r.claimOutput(ctx, outPath, "")
			if err != nil {
				return err
			}
			r.output.release()
			if skipped {
				return nil
			}
		}
	}
	set(domain.ItemResolving, "resolving metadata", nil)
	resolveStart := time.Now()
	resolveSpan := logging.BeginPerfSpan(ctx, r.d.logger, "track_resolve")
	if err := r.resolveMetadata(ctx); err != nil {
		resolveSpan.End("err", err.Error())
		return err
	}
	resolveSpan.End()
	if albumTrackCountFromContext(ctx) == 0 && r.metadata != nil && r.song.AlbumID != "" {
		if count := r.metadata.albumTrackCount(r.song.AlbumID); count > 0 {
			ctx = withAlbumTrackCount(ctx, count)
			r.target.albumTrackCount = count
		}
	}
	r.timings.resolve += time.Since(resolveStart)
	if !r.d.cfg.Simulate.Enabled && isCatalogStreamingPlaceholder(r.song) {
		return slotUnavailableError{err: amcore.ErrRegionalUnavailable, rightsRestricted: true}
	}
	// Record runs (and one-off library runs orchestrated by processJob) fetch
	// standalone album/artist/motion covers in a background goroutine; calling
	// saveStandaloneCovers here would contend on processOutputLocks and stall
	// track downloads until those covers finish.
	if r.slot == nil && !r.standaloneCoversHandled && r.target.collectionType != applemusic.TypeVideo {
		r.saveStandaloneCovers(ctx)
	}
	if r.isMusicVideo() {
		return r.runMusicVideo(ctx, set)
	}
	if r.target.fixedPath != "" && !r.target.replace {
		// statOutput also reports false on access errors. Only a confirmed
		// absence lets us choose a different extension for this download.
		_, err := os.Lstat(r.target.fixedPath)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return wrapLocalStorageError(err)
		}
		r.target.fixedPathMissing = err != nil
	}
	if applemusic.IsLibrarySongID(r.song.ID) {
		return r.runUploaded(ctx, set)
	}
	codecs, err := r.slotCodecs()
	if err != nil {
		return err
	}
	return r.runCodecs(ctx, codecs, set)
}

func (r *trackRun) resolveMetadata(ctx context.Context) error {
	d, item := r.d, &r.item
	attempts := clampAttempts(r.maxAttempts())
	song, metadataAttempts, err := retryValue(ctx, r.maxAttempts(), retryBackoff, func(attempt int) (applemusic.Song, error) {
		d.setItemAttempt(ctx, r.reporter, item, "metadata", attempt, attempts, fmt.Sprintf("Fetching track metadata (%d/%d)", attempt, attempts))
		stopWatch := r.d.watchSlowStage(ctx, r.d.slowThresholds().Resolve, domain.WaitCatalogSlow, "resolve", "waiting for Apple Music catalog metadata")
		song, err := r.metadata.song(ctx, r.initial, r.target.collectionType)
		stopWatch()
		return song, err
	}, func(failure retryFailure) {
		d.setRetryFailure(ctx, r.reporter, item, "metadata", "metadata", failure)
		d.emitRetryEvent(ctx, r.reporter, r.job.ID, item, "metadata", "", failure)
	})
	if err != nil {
		return err
	}
	if metadataAttempts > 1 {
		d.emitRecoveredEvent(ctx, r.reporter, r.job.ID, item, "metadata", "", metadataAttempts)
	}
	r.song = song
	item.Title = song.Name
	item.Artist = song.ArtistName
	item.Album = song.AlbumName
	item.DurationMS = song.DurationInMillis
	item.ArtworkURL = firstNonEmpty(song.ArtworkURL, song.AlbumArtworkURL, item.ArtworkURL)
	item.HasLyrics = song.HasLyrics
	// The resolving stage is done. No event of its own: the next publish is
	// immediate and carries the flag with it.
	markResolved(&item.Progress)
	_ = r.reporter.UpdateItem(ctx, item)
	return nil
}

// saveStandaloneCovers writes the album and artist covers next to the audio.
// A failure is reported on the item and never stops the download.
func (r *trackRun) saveStandaloneCovers(ctx context.Context) {
	cfg := r.d.cfg.Download
	if !cfg.SaveAlbumCover && !cfg.SaveArtistCover && len(cfg.MotionCoverFiles) == 0 {
		return
	}
	albumDir, artistDir := r.target.coverDirs(r.d.cfg, r.song)
	err := r.d.saveStandaloneCovers(ctx, r.song, r.target.collectionType, r.target.storefront, albumDir, artistDir)
	if err == nil || ctx.Err() != nil {
		return
	}
	r.item.StatusMessage = "Standalone cover save failed; continuing download: " + err.Error()
	phase := standaloneCoverErrorPhase(err)
	logging.FromContext(ctx, r.d.logger).Warn("standalone cover save failed; continuing download",
		"item_id", r.item.ID, "adam_id", r.item.AdamID, "phase", phase, "error", err)
	_ = r.reporter.UpdateItem(ctx, &r.item)
	_ = r.reporter.Event(ctx, domain.Event{JobID: r.job.ID, ItemID: r.item.ID, Type: domain.EventStandaloneCoverFailed, Phase: phase, Message: err.Error(), Payload: domain.MarshalEventPayload(r.item, map[string]any{"message": err.Error()})})
}

// enrichAwait waits for a track's asynchronous cover and lyrics fetches and
// returns their results. A nil enrichAwait means the caller already supplied
// lyrics and cover directly on trackOutput.
type enrichAwait func(context.Context) (trackLyrics, []byte, error)

type coverResult struct {
	data     []byte
	attempts int
	failures []retryFailure
	elapsed  time.Duration
	cacheHit bool
	err      error
}

type lyricsResult struct {
	lyrics   trackLyrics
	status   domain.LyricsStatus
	attempts int
	failures []retryFailure
	elapsed  time.Duration
	err      error
}

const slowLyricsFetchThreshold = 3 * time.Second

// trackEnrichment owns the asynchronous embedded cover and lyrics fetches for
// one trackRun. It starts right after claimOutput confirms the track is not
// already on disk, fetches cover and lyrics concurrently with each other and
// with audio download / key prefetch / decrypt / verify, and joins right before
// lyrics sidecars and MP4 tags are written in finalizeTrackOutput.
//
// Background goroutines touch only immutable snapshots and write only to their
// own result fields before closing done. The track's main goroutine applies the
// outcome in awaitEnrich, keeping r.item and progressGate single-goroutine and
// race-free.
type trackEnrichment struct {
	cancel context.CancelFunc
	done   chan struct{}

	needCover  bool
	needLyrics bool
	coverDone  atomic.Bool
	lyricsDone atomic.Bool
	coverEvent atomic.Pointer[applemusic.CoverEvent]
	// onCoverEvent is set only while awaitEnrich is actively waiting so a live
	// slow-edge hedge/retry upgrades the visible WaitNotice immediately.
	eventMu      sync.Mutex
	onCoverEvent func(applemusic.CoverEvent)

	cover   coverResult
	lyrics  lyricsResult
	elapsed time.Duration
	err     error
}

func (e *trackEnrichment) recordCoverEvent(ev applemusic.CoverEvent) {
	cp := ev
	e.coverEvent.Store(&cp)
	e.eventMu.Lock()
	defer e.eventMu.Unlock()
	if e.onCoverEvent != nil {
		e.onCoverEvent(ev)
	}
}

func (e *trackEnrichment) setCoverEventListener(fn func(applemusic.CoverEvent)) {
	e.eventMu.Lock()
	e.onCoverEvent = fn
	e.eventMu.Unlock()
}

// fetchCoverAsync fetches the embedded cover without touching trackRun's
// mutable state. Exhausting its retries only drops the cover.
func fetchCoverAsync(ctx context.Context, media mediaBackend, cfg config.Config, song applemusic.Song, collectionType applemusic.URLType, maxAttempts int, onEvent func(applemusic.CoverEvent)) coverResult {
	if !cfg.Download.EmbedCover {
		return coverResult{}
	}
	urls := trackCoverURLs(song, collectionType)
	var cacheHit atomic.Bool
	obsCtx := withCoverCacheHitTracker(withCoverCacheObserver(applemusic.WithCoverProgressHook(ctx, onEvent), onEvent), &cacheHit)
	var failures []retryFailure
	embedFormat, embedSize := cfg.Download.EffectiveEmbedCoverFormat(), cfg.Download.EffectiveEmbedCoverSize()
	cover, attempts, err := retryValue(obsCtx, maxAttempts, retryBackoff, func(_ int) ([]byte, error) {
		return media.coverArt(obsCtx, urls, embedFormat, embedSize)
	}, func(failure retryFailure) {
		failures = append(failures, failure)
	})
	if err != nil {
		return coverResult{attempts: attempts, failures: failures, err: err}
	}
	return coverResult{data: cover, attempts: attempts, failures: failures, cacheHit: cacheHit.Load()}
}

// runCodecs tries each configured codec until one completes or the item is
// skipped. A cancelled job stops the chain at once instead of walking every
// remaining codec on a dead context, and a path another slot holds stops it
// too: the next codec would claim the same path. When every codec was missing
// from the track's manifest, a slot of a record run is unavailable
// (slotUnavailableError), not failed. When an earlier codec failed transiently
// and a later fallback codec was simply unavailable (non-retryable), preserve
// the retryable error so record slots retry instead of giving up immediately.
func (r *trackRun) runCodecs(ctx context.Context, codecs []string, set publishStage) error {
	var lastErr, retryableErr error
	var failedCheckpoints []string
	notOffered := true
	for i := range codecs {
		done, failedCP, err := r.runCodec(ctx, codecs, i, lastErr, set)
		if done {
			if err == nil {
				for _, key := range failedCheckpoints {
					r.media.discardCheckpoint(r.owner, key)
				}
			}
			return err
		}
		if failedCP != "" {
			failedCheckpoints = append(failedCheckpoints, failedCP)
		}
		if isLocalStorageFatalError(err) {
			return wrapLocalStorageError(err)
		}
		if ctx.Err() != nil || errors.Is(err, db.ErrPathTaken) || isAccountFatalError(err) {
			return err
		}
		if errors.Is(err, amcore.ErrRegionalUnavailable) {
			return slotUnavailableError{err: err, rightsRestricted: true}
		}
		if !errors.As(err, new(codecNotFoundError)) {
			notOffered = false
		}
		if !isNonRetryableError(err) {
			retryableErr = err
		}
		lastErr = err
	}
	if lastErr == nil {
		return fmt.Errorf("no configured codec succeeded")
	}
	if notOffered && r.slot != nil {
		return slotUnavailableError{err: lastErr}
	}
	if retryableErr != nil && isNonRetryableError(lastErr) {
		return retryableErr
	}
	return lastErr
}

// isCatalogStreamingPlaceholder reports whether a resolved Apple Music catalog
// song is a confirmed unstreamable placeholder (no playable duration and no
// enhanced HLS manifest, matching amcore's isConfirmedPlaceholderCatalog).
func isCatalogStreamingPlaceholder(song applemusic.Song) bool {
	if song.Unavailable {
		return true
	}
	if applemusic.IsLibrarySongID(song.ID) {
		return false
	}
	return song.ExtendedAssetURLsResolved && song.DurationInMillis <= 0 && strings.TrimSpace(song.EnhancedHLS) == ""
}

// finishUnavailable ends the item of a slot the track does not offer or that
// is restricted from streaming in this storefront: unavailable, not a failure.
func (r *trackRun) finishUnavailable(ctx context.Context, err error) {
	r.item.Status = domain.ItemUnavailable
	r.item.CodecFallback = nil
	r.item.OutputPath = ""
	r.item.Error = ""
	var unavail slotUnavailableError
	if errors.As(err, &unavail) && unavail.rightsRestricted {
		r.item.StatusMessage = domain.RightsUnavailableMessage
		logging.FromContext(ctx, r.d.logger).Info("track unavailable for streaming",
			"job_id", r.job.ID, "item_id", r.item.ID, "adam_id", r.item.AdamID,
			"title", r.item.Title, "reason", domain.EventPhaseRightsUnavailable, "detail", err.Error())
		r.d.persistTerminal(ctx, r.reporter, &r.item, func() domain.Event {
			return domain.Event{
				JobID:   r.job.ID,
				ItemID:  r.item.ID,
				Type:    domain.EventItemUnavailable,
				Phase:   domain.EventPhaseRightsUnavailable,
				Message: domain.RightsUnavailableMessage,
				Payload: domain.MarshalEventPayload(r.item, map[string]any{
					"message": domain.RightsUnavailableMessage,
					"reason":  domain.EventPhaseRightsUnavailable,
				}),
			}
		})
		return
	}
	r.item.StatusMessage = "Not offered for this track: " + err.Error()
	r.d.persistTerminal(ctx, r.reporter, &r.item, func() domain.Event {
		return domain.Event{JobID: r.job.ID, ItemID: r.item.ID, Type: domain.EventItemUnavailable, Message: "unavailable", Payload: domain.MarshalEventPayload(r.item, map[string]any{"message": "unavailable"})}
	})
}

// startEnrich launches the track's embedded cover and lyrics fetches in the
// background (concurrently with each other) the first time a codec attempt
// claims a free output path. Subsequent calls on retries or fallback codecs are
// no-ops while the fetch is running or already applied.
func (r *trackRun) startEnrich(ctx context.Context) {
	if r.enriched || r.enrichment != nil || ctx.Err() != nil {
		return
	}
	cfg := r.d.cfg
	song := r.song
	needCover := cfg.Download.EmbedCover
	needLyrics := !r.isMusicVideo() && (cfg.Download.EmbedLyrics || len(cfg.Download.LyricsFiles) > 0) && song.HasLyrics
	if !needCover && !needLyrics {
		r.item.LyricsStatus = skippedLyricsStatus(!r.isMusicVideo() && song.HasLyrics)
		r.enriched = true
		return
	}

	enrichCtx, cancel := context.WithCancel(ctx)
	e := &trackEnrichment{
		cancel:     cancel,
		done:       make(chan struct{}),
		needCover:  needCover,
		needLyrics: needLyrics,
	}
	if !needCover {
		e.coverDone.Store(true)
	}
	if !needLyrics {
		e.lyricsDone.Store(true)
	}
	r.enrichment = e

	collectionType := r.target.collectionType
	media := r.media
	maxAttempts := r.maxAttempts()
	log := logging.FromContext(ctx, r.d.logger)
	jobID, itemID, adamID := r.job.ID, r.item.ID, r.item.AdamID

	go func() {
		defer close(e.done)
		start := time.Now()
		runCover := func() {
			coverStart := time.Now()
			span := logging.BeginPerfSpan(enrichCtx, log, "enrich_cover")
			defer func() {
				if p := recover(); p != nil {
					log.Error("cover enrich panicked",
						"job_id", jobID, "item_id", itemID, "adam_id", adamID,
						"panic", p, "stack", string(debug.Stack()))
					e.cover.err = fmt.Errorf("cover enrich panicked: %v", p)
				}
				e.cover.elapsed = time.Since(coverStart)
				if e.cover.err != nil {
					span.End("err", e.cover.err.Error())
				} else {
					span.End("bytes", len(e.cover.data))
				}
				e.coverDone.Store(true)
			}()
			e.cover = fetchCoverAsync(enrichCtx, media, cfg, song, collectionType, maxAttempts, e.recordCoverEvent)
		}
		runLyrics := func() {
			lyricsStart := time.Now()
			span := logging.BeginPerfSpan(enrichCtx, log, "enrich_lyrics")
			defer func() {
				if p := recover(); p != nil {
					log.Error("lyrics enrich panicked",
						"job_id", jobID, "item_id", itemID, "adam_id", adamID,
						"panic", p, "stack", string(debug.Stack()))
					e.lyrics = lyricsResult{status: domain.LyricsFailed, err: fmt.Errorf("lyrics enrich panicked: %v", p)}
				}
				e.lyrics.elapsed = time.Since(lyricsStart)
				logSlowOrFailedLyrics(log, jobID, itemID, adamID, song.PlainLyricsOnly, e.lyrics.elapsed, e.lyrics.attempts, e.lyrics.status, e.lyrics.err)
				if e.lyrics.err != nil {
					span.End("err", redactLyricsError(e.lyrics.err))
				} else {
					span.End("detail", string(e.lyrics.status))
				}
				e.lyricsDone.Store(true)
			}()
			e.lyrics = fetchLyricsAsync(enrichCtx, media, cfg, song, maxAttempts)
		}

		switch {
		case needCover && needLyrics:
			var wg sync.WaitGroup
			wg.Add(1)
			go func() {
				defer wg.Done()
				runCover()
			}()
			runLyrics()
			wg.Wait()
		case needCover:
			runCover()
			e.lyrics = lyricsResult{status: skippedLyricsStatus(song.HasLyrics)}
		default:
			runLyrics()
		}

		e.elapsed = time.Since(start)
		if enrichCtx.Err() != nil {
			e.err = enrichCtx.Err()
		}
	}()
}

type transferDemandPauser interface {
	PauseSlotTransfer(runID string) func()
}

func (r *trackRun) pauseTransferDemand() func() {
	if r.slot == nil {
		return func() {}
	}
	if p, ok := r.record.(transferDemandPauser); ok {
		return p.PauseSlotTransfer(r.job.ID)
	}
	if p, ok := r.base.(transferDemandPauser); ok {
		return p.PauseSlotTransfer(r.job.ID)
	}
	return func() {}
}

// awaitEnrich joins the background cover/lyrics fetch started by startEnrich
// and applies its results to r on the track's main goroutine. Neither cover nor
// lyrics failure aborts the track, so the only error returned is cancellation.
func (r *trackRun) awaitEnrich(ctx context.Context) (trackLyrics, []byte, error) {
	return r.awaitEnrichWithPause(ctx, nil)
}

func (r *trackRun) awaitEnrichWithPause(ctx context.Context, pauseNetWait func() func()) (trackLyrics, []byte, error) {
	if r.enriched {
		return r.lyrics, r.cover, nil
	}
	if r.enrichment == nil {
		if err := ctx.Err(); err != nil {
			return trackLyrics{}, nil, err
		}
		r.startEnrich(ctx)
		if r.enriched {
			return r.lyrics, r.cover, nil
		}
	}
	e := r.enrichment
	// Fast path: cover and lyrics usually finish before download/decrypt ends.
	// Only pause disk-pressure and admission transfer demand when this track
	// actually has to block waiting on external enrichment I/O.
	select {
	case <-e.done:
	default:
		if err := r.waitForEnrich(ctx, e, pauseNetWait); err != nil {
			return trackLyrics{}, nil, err
		}
	}
	r.enrichment = nil
	e.cancel()
	if err := ctx.Err(); err != nil {
		return trackLyrics{}, nil, err
	}
	if e.err != nil {
		return trackLyrics{}, nil, e.err
	}
	r.applyEnrich(ctx, e)
	return r.lyrics, r.cover, nil
}

func (r *trackRun) waitForEnrich(ctx context.Context, e *trackEnrichment, pauseNetWait func() func()) error {
	var resumePressure func()
	if pauseNetWait != nil {
		resumePressure = pauseNetWait()
	}
	skipResume := false
	defer func() {
		if resumePressure != nil && !skipResume {
			resumePressure()
		}
	}()
	resumeDemand := r.pauseTransferDemand()
	defer resumeDemand()

	buildEnrichNotice := func(startedAt time.Time) *domain.WaitNotice {
		if !e.coverDone.Load() {
			if ev := e.coverEvent.Load(); ev != nil {
				detail := fmt.Sprintf("cover %s slow on CDN; switching edge", ev.Size)
				if ev.Kind == applemusic.CoverEventRetry {
					detail = fmt.Sprintf("cover %s timed out; retrying alternate edge", ev.Size)
				}
				return &domain.WaitNotice{
					Code:   domain.WaitCoverTimeout,
					Stage:  "enrich",
					Since:  startedAt,
					Detail: detail,
				}
			}
			return &domain.WaitNotice{
				Code:   domain.WaitCoverWait,
				Stage:  "enrich",
				Since:  startedAt,
				Detail: "waiting for album cover artwork",
			}
		}
		if !e.lyricsDone.Load() {
			return &domain.WaitNotice{
				Code:   domain.WaitLyricsWait,
				Stage:  "enrich",
				Since:  startedAt,
				Detail: "waiting for track lyrics",
			}
		}
		return nil
	}
	waitStarted := time.Now().UTC()
	var noticeActive atomic.Bool
	stopWatch := watchSlowStageFunc(ctx, r.d.slowThresholds().Enrich, func(startedAt time.Time) *domain.WaitNotice {
		n := buildEnrichNotice(startedAt)
		if n != nil {
			noticeActive.Store(true)
		}
		return n
	})
	e.setCoverEventListener(func(ev applemusic.CoverEvent) {
		if !noticeActive.Load() && time.Since(waitStarted) < r.d.slowThresholds().Enrich {
			return
		}
		if n := buildEnrichNotice(waitStarted); n != nil {
			noticeActive.Store(true)
			publishWaitNotice(ctx, n)
		}
	})
	select {
	case <-e.done:
		e.setCoverEventListener(nil)
		stopWatch()
		return nil
	case <-ctx.Done():
		e.setCoverEventListener(nil)
		stopWatch()
		e.cancel()
		<-e.done
		r.enrichment = nil
		// Avoid momentarily inflating diskPressure backlog when a batch of
		// cover-waiting tracks cancels together; releaseInFlight closes the lease.
		skipResume = true
		return ctx.Err()
	}
}

func (r *trackRun) applyEnrich(ctx context.Context, e *trackEnrichment) {
	d, item := r.d, &r.item
	r.cover = e.cover.data
	r.lyrics = e.lyrics.lyrics
	if e.lyrics.status != "" {
		item.LyricsStatus = e.lyrics.status
	}
	r.timings.enrich += e.elapsed
	r.timings.cover += e.cover.elapsed
	r.timings.lyrics += e.lyrics.elapsed
	r.timings.coverBytes = len(e.cover.data)
	r.timings.coverCacheHit = e.cover.cacheHit
	r.enriched = true

	for _, failure := range e.cover.failures {
		d.emitRetryEvent(ctx, r.reporter, r.job.ID, item, "cover", "", failure)
	}
	if e.cover.err == nil && e.cover.attempts > 1 {
		d.emitRecoveredEvent(ctx, r.reporter, r.job.ID, item, "cover", "", e.cover.attempts)
	}
	if e.cover.err != nil {
		msg := "Embedded cover skipped: " + e.cover.err.Error()
		logging.FromContext(ctx, d.logger).Warn("embedded cover fetch failed; continuing without embedded cover",
			"item_id", item.ID, "adam_id", item.AdamID, "error", e.cover.err)
		_ = r.reporter.Event(ctx, domain.Event{
			JobID:   r.job.ID,
			ItemID:  item.ID,
			Type:    domain.EventStandaloneCoverFailed,
			Phase:   "embed_cover",
			Message: msg,
			Payload: domain.MarshalEventPayload(*item, map[string]any{"message": msg}),
		})
	}
	for _, failure := range e.lyrics.failures {
		d.emitRetryEvent(ctx, r.reporter, r.job.ID, item, "lyrics", "", failure)
	}
	if e.lyrics.status == domain.LyricsFetched && e.lyrics.attempts > 1 {
		d.emitRecoveredEvent(ctx, r.reporter, r.job.ID, item, "lyrics", "", e.lyrics.attempts)
	}
	if e.lyrics.status == domain.LyricsFailed && len(e.lyrics.failures) == 0 {
		log := logging.FromContext(ctx, d.logger)
		if e.lyrics.err != nil {
			log.Warn("lyrics conversion failed; continuing without lyrics",
				"item_id", item.ID, "adam_id", item.AdamID, "error", e.lyrics.err)
		} else {
			log.Warn("lyrics fetch returned an empty document; continuing without lyrics",
				"item_id", item.ID, "adam_id", item.AdamID)
		}
	}
}

// stopEnrich cancels any in-flight background cover/lyrics fetch and waits for
// its goroutines to exit so trackRun.run never leaks work past its return.
func (r *trackRun) stopEnrich() {
	if r.enrichment == nil {
		return
	}
	r.enrichment.cancel()
	<-r.enrichment.done
	r.enrichment = nil
}

// claimOutput locks outPath, claims it for the slot of a record run (a path
// another slot holds fails the slot with path_taken before any download), and
// reports whether a file is already there and was adopted, in which case the
// item is now skipped.
func (r *trackRun) claimOutput(ctx context.Context, outPath, quality string) (bool, error) {
	if err := r.output.acquire(ctx, outPath); err != nil {
		return false, err
	}
	r.lastOutPath, r.quality = outPath, quality
	if r.slot != nil {
		if err := r.record.ClaimSlot(ctx, r.job.ID, r.slot.FileKey, outPath); err != nil {
			return false, err
		}
	}
	return r.handleExistingOutput(ctx, outPath)
}

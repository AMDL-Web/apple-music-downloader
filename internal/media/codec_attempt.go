package media

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	amcore "github.com/SyngUp/amcore-hiro-go"

	"amdl/internal/domain"
	"amdl/internal/logging"
)

// codecAttempt is one codec's state shared by its fetch and decrypt phases.
type codecAttempt struct {
	codec         string
	outPath       string
	checkpointKey string
	skipped       bool
	enhanced      selectedDownloadMedia
	// keys fetches the enhanced stream's keys across the fetch phase's
	// attempts until the codec is done.
	keys keyPrefetch
}

func (a *codecAttempt) releaseInFlight() {
	a.enhanced.release()
	a.keys.end()
}

// runCodec shares fetch retries across codecs. Decrypt has its own budget
// per codec so a decrypt failure never re-downloads bytes already fetched.
// done reports that the item reached a terminal state (completed or skipped).
// When fetch failed after starting a resumable transfer, failedCheckpoint names
// the checkpoint key left behind so runCodecs can discard it if a later
// fallback codec succeeds.
func (r *trackRun) runCodec(ctx context.Context, codecs []string, index int, lastErr error, set publishStage) (done bool, failedCheckpoint string, err error) {
	d, item := r.d, &r.item
	codec := codecs[index]
	codecName := strings.ToUpper(codec)
	maxAttempts := r.maxAttempts()
	item.Codec = codec
	// Cleared so a client reading the snapshot mid-fallback never sees the
	// previous codec's quality paired with the new codec's name; setItemQuality
	// repopulates them once the new attempt's actual quality is known.
	item.QualityLabel = ""
	item.BitDepth, item.SampleRate, item.Bitrate = 0, 0, 0
	item.ALACDamage = nil
	item.CodecFallback = nil
	// Same reasoning for the progress breakdown: the stages this codec has yet
	// to run must not still be reporting the previous codec's results.
	item.Progress.ResetForAttempt()
	var pendingFallback *domain.CodecFallback
	if index > 0 {
		reason := codecFailureReason(lastErr)
		pendingFallback = domain.NewCodecFallback(codecs[0], codec, reason)
		logging.FromContext(ctx, d.logger).Debug("track codec fallback",
			"job_id", r.job.ID, "item_id", item.ID, "adam_id", item.AdamID,
			"from_codec", codecs[index-1], "to_codec", codec, "reason", reason)
		item.StatusMessage = fmt.Sprintf("Codec %s failed; falling back to %s", strings.ToUpper(codecs[index-1]), codecName)
		_ = r.reporter.UpdateItem(ctx, item)
		_ = r.reporter.Event(ctx, domain.Event{JobID: r.job.ID, ItemID: item.ID, Type: domain.EventCodecFallback, Phase: codec, Message: item.StatusMessage, Payload: domain.MarshalEventPayload(*item, map[string]any{
			"from_codec": codecs[index-1], "to_codec": codec, "requested_codec": codecs[0],
			"reason": reason, "is_downgrade": pendingFallback.IsLossyDowngrade(),
		})})
	}

	attempt := &codecAttempt{codec: codec}
	defer attempt.releaseInFlight()
	discardFailedOutput := func() {
		if r.output.held() && attempt.outPath != "" {
			r.media.discardOutput(attempt.outPath)
		}
	}

	// Fetch phase: acquire the still-encrypted media into the configured
	// memory or disk backing.
	fetchCap := clampAttempts(maxAttempts) - r.fetchRetriesUsed
	_, fetchAttempts, fetchErr := retryValue(ctx, fetchCap, retryBackoff, func(n int) (struct{}, error) {
		return struct{}{}, r.fetch(ctx, attempt, n, fetchCap, set)
	}, func(failure retryFailure) {
		discardFailedOutput()
		if errors.Is(failure.Err, amcore.ErrRegionalUnavailable) {
			return
		}
		operation := codecName
		if isNonRetryableError(failure.Err) && !isLocalStorageFatalError(failure.Err) {
			operation = "select " + operation
		}
		d.setRetryFailure(ctx, r.reporter, item, "download", operation, failure)
		d.emitRetryEvent(ctx, r.reporter, r.job.ID, item, "download", codec, failure)
	})
	r.fetchRetriesUsed += fetchAttempts - 1
	if attempt.skipped && fetchErr == nil {
		r.output.release()
		return true, "", nil
	}
	if fetchErr != nil {
		r.output.release()
		if ctx.Err() == nil {
			if !errors.Is(fetchErr, amcore.ErrRegionalUnavailable) {
				d.reportCodecFailed(ctx, r.reporter, r.job, *item, codec, "download", fetchCap, fetchAttempts, fetchErr)
			}
			return false, attempt.checkpointKey, fetchErr
		}
		return false, "", fetchErr
	}
	if fetchAttempts > 1 {
		// Recovery serializes the item before the reporter sees the event.
		r.gate.flush(ctx)
		d.emitRecoveredEvent(ctx, r.reporter, r.job.ID, item, "download", codec, fetchAttempts)
	}

	// Decrypt phase: decrypt, remux, verify, tag and commit the bytes fetched
	// above. A retry re-runs only this phase.
	replaceOldPath := ""
	var replaceOldInfo os.FileInfo
	if r.target.replace && r.target.fixedPath != "" && filepath.Clean(r.target.fixedPath) != filepath.Clean(attempt.outPath) {
		replaceOldPath = r.target.fixedPath
		replaceOldInfo = r.target.fixedPathInfo
	}
	_, decryptAttempts, decryptErr := retryValue(ctx, maxAttempts, retryBackoff, func(n int) (struct{}, error) {
		item.ALACDamage = nil
		attempts := clampAttempts(maxAttempts)
		d.setItemAttempt(ctx, r.reporter, item, "decrypt", n, attempts, fmt.Sprintf("Decrypting %s (%d/%d)", codecName, n, attempts))
		awaitEnrich := func(waitCtx context.Context) (trackLyrics, []byte, error) {
			return r.awaitEnrichWithPause(waitCtx, attempt.enhanced.pauseNetWait)
		}
		return struct{}{}, d.downloadEnhancedCodecWithBackend(ctx, r.media, r.job, item, r.song, codec, awaitEnrich, attempt.outPath, attempt.enhanced, &attempt.keys, r.reporter, set, &r.timings)
	}, func(failure retryFailure) {
		discardFailedOutput()
		d.setRetryFailure(ctx, r.reporter, item, "decrypt", codecName, failure)
		d.emitRetryEvent(ctx, r.reporter, r.job.ID, item, "decrypt", codec, failure)
	})
	// Once the decrypt phase has returned, the encrypted checkpoint is no
	// longer useful to this run: a decrypt error may mean corrupt bytes, and a
	// fallback codec fetches its own. An interrupted job keeps it: a cancelled
	// job's checkpoints go with the job, and a shutdown's resume the download.
	// AAC-LC has no rawPath.
	if ctx.Err() == nil {
		cleanupResumableDownload(attempt.enhanced.rawPath)
	}
	attempt.releaseInFlight()
	if decryptErr != nil {
		r.output.release()
		if ctx.Err() == nil {
			d.reportCodecFailed(ctx, r.reporter, r.job, *item, codec, "decrypt", maxAttempts, decryptAttempts, decryptErr)
		}
		return false, "", decryptErr
	}
	if decryptAttempts > 1 {
		d.emitRecoveredEvent(ctx, r.reporter, r.job.ID, item, "decrypt", codec, decryptAttempts)
	}
	// When a Reset retargeted an existing file to a different container
	// extension (for example .m4a -> .flac), defer removal for record runs until
	// SlotDone commits the new path in amdl.db; remove under canonical sorted
	// output locks for standalone non-record runs.
	r.finishSupersededOutput(ctx, replaceOldPath, replaceOldInfo, attempt.outPath)

	outCodec := firstNonEmpty(item.Codec, codec)
	outCodecName := strings.ToUpper(outCodec)
	item.CodecFallback = pendingFallback
	item.QualityLabel = firstNonEmpty(item.QualityLabel, r.quality)
	r.quality = firstNonEmpty(r.quality, item.QualityLabel)
	switch {
	case index > 0:
		item.StatusMessage = fmt.Sprintf("Completed after fallback to %s", outCodecName)
	case fetchAttempts > 1 && decryptAttempts > 1:
		item.StatusMessage = fmt.Sprintf("%s completed (download took %d attempts, decrypt took %d attempts)", outCodecName, fetchAttempts, decryptAttempts)
	case fetchAttempts > 1:
		item.StatusMessage = fmt.Sprintf("%s completed (download took %d attempts)", outCodecName, fetchAttempts)
	case decryptAttempts > 1:
		item.StatusMessage = fmt.Sprintf("%s completed (decrypt took %d attempts)", outCodecName, decryptAttempts)
	default:
		item.StatusMessage = fmt.Sprintf("%s download completed", outCodecName)
	}
	d.persistTerminal(ctx, r.reporter, item, func() domain.Event {
		return domain.Event{JobID: r.job.ID, ItemID: item.ID, Type: domain.EventItemCompleted, Message: item.StatusMessage, Payload: domain.MarshalEventPayload(*item, map[string]any{
			"codec": outCodec, "download_attempts": fetchAttempts, "decrypt_attempts": decryptAttempts,
			"max_attempts": clampAttempts(maxAttempts), "fallback_from": fallbackCodec(codecs, index),
		})}
	})
	if index > 0 {
		// The one line that says the output is not what was asked for. Warn,
		// not Info: the item itself completed, so nothing else in the log
		// distinguishes a degraded track from a clean one.
		logging.FromContext(ctx, d.logger).Warn("track completed on fallback codec",
			"item_id", item.ID, "adam_id", item.AdamID, "title", item.Title,
			"codec", codec, "fallback_from", fallbackCodec(codecs, index))
	}
	if !r.timings.startedAt.IsZero() {
		totalDur := time.Since(r.timings.startedAt)
		startNS := r.timings.startedAt.UnixNano()
		logging.FromContext(ctx, d.logger).Debug("track timings",
			"job_id", r.job.ID, "item_id", item.ID, "adam_id", item.AdamID,
			"title", item.Title, "artist", item.Artist, "album", item.Album,
			"codec", codec, "bit_depth", item.BitDepth, "sample_rate", item.SampleRate, "bitrate", item.Bitrate,
			"bytes", item.FileSize,
			"start_ns", startNS, "end_ns", startNS+totalDur.Nanoseconds(),
			"total_ms", totalDur.Milliseconds(),
			"resolve_ms", r.timings.resolve.Milliseconds(),
			"select_ms", r.timings.selectStream.Milliseconds(),
			"catalog_master_ms", r.timings.selection.CatalogMaster.Milliseconds(),
			"catalog_master_hits", r.timings.selection.CatalogHits,
			"device_manifest_ms", r.timings.selection.DeviceManifest.Milliseconds(),
			"store_gate_ms", r.timings.selection.StoreWait.Milliseconds(),
			"store_request_ms", r.timings.selection.StoreRequest.Milliseconds(),
			"store_attempts", r.timings.selection.StoreAttempts,
			"store_429", r.timings.selection.Store429,
			"device_master_ms", r.timings.selection.DeviceMaster.Milliseconds(),
			"media_playlist_ms", r.timings.selection.MediaPlaylist.Milliseconds(),
			"enrich_ms", r.timings.enrich.Milliseconds(),
			"enrich_wait_ms", r.timings.enrichWait.Milliseconds(),
			"cover_ms", r.timings.cover.Milliseconds(),
			"lyrics_ms", r.timings.lyrics.Milliseconds(),
			"cover_bytes", r.timings.coverBytes,
			"cover_cache_hit", r.timings.coverCacheHit,
			"key_wait_ms", r.timings.keyWait.Milliseconds(),
			"download_ms", r.timings.download.Milliseconds(),
			"wait_inflight_ms", r.timings.waitInFlight.Milliseconds(),
			"wait_download_ms", r.timings.waitDownload.Milliseconds(),
			"cdn_download_ms", r.timings.cdnDownload.Milliseconds(),
			"decrypt_ms", r.timings.decrypt.Milliseconds(),
			"decrypt_work_ms", r.timings.decryptWork.Milliseconds(),
			"verify_ms", r.timings.verify.Milliseconds(),
			"tag_ms", r.timings.tag.Milliseconds(),
			"commit_ms", r.timings.commit.Milliseconds())
	}
	r.cover = nil
	r.output.release()
	return true, "", nil
}

// fetch is one attempt of a codec's fetch phase: pick the stream, take the
// output lock, stop if the output already exists, start asynchronous cover and
// lyrics enrichment if no earlier attempt did, then transfer.
func (r *trackRun) fetch(ctx context.Context, attempt *codecAttempt, n, attempts int, set publishStage) error {
	d, item := r.d, &r.item
	codecName := strings.ToUpper(attempt.codec)
	// Leave full recovery enabled while retries remain. On the final try (and
	// fallback probes), cap control-plane selection and Store/FPS key prefetch
	// to 0 extra retries so 429s are not amplified across codecs, while keeping
	// 1 in-place Range segment retry on the CDN media transfer.
	selectCtx, dlCtx := ctx, ctx
	if n == attempts {
		selectCtx, dlCtx = withFinalAttemptCaps(ctx)
	}
	// When the output path does not depend on codec/quality (the default
	// template on playlists/stations where early placement skip did not run)
	// and an existing file would be adopted, check disk BEFORE requesting the
	// device manifest (/m3u8) or HLS playlists.
	canAdopt := !r.target.replace && !d.cfg.Download.OverwriteExisting
	pattern := pathPattern(d.cfg, r.target.collectionType)
	pathKnown := r.target.fixedPath != "" || (!r.target.extra && !pathNamesQuality(pattern))
	if canAdopt && pathKnown {
		prePath := r.target.outputPath(d.cfg, r.song, attempt.codec, "")
		if _, exists := r.media.statOutput(prePath); exists {
			prevCodec := item.Codec
			item.Codec = ""
			skip, err := r.claimOutput(ctx, prePath, "")
			if skip || err != nil {
				attempt.outPath = prePath
				attempt.skipped = skip
				return err
			}
			r.output.release()
			item.Codec = prevCodec
		}
	}
	// A quality-specific path can resolve to an existing file or a different
	// directory. Even an explicit overwrite must check the actual directory.
	// For unresolved paths the check below claimOutput still precedes transfer.
	var preDir string
	if checker, ok := r.media.(outputDirChecker); ok && (pathKnown || (!canAdopt && !pathNamesQuality(filepath.Dir(pattern)))) {
		preDir = filepath.Dir(r.target.outputPath(d.cfg, r.song, attempt.codec, ""))
		if err := checker.checkOutputDir(preDir); err != nil {
			return err
		}
	}
	d.setItemAttempt(ctx, r.reporter, item, "download", n, attempts, fmt.Sprintf("Selecting %s (%d/%d)", codecName, n, attempts))
	selectStart := time.Now()
	selectSpan := logging.BeginPerfSpan(ctx, d.logger, "select_stream", "codec", attempt.codec)
	if n > 1 {
		d.catalogMasters.Forget(r.job.Storefront, r.song.ID, r.song.EnhancedHLS)
	}
	selected, err := d.selectEnhancedMedia(selectCtx, r.job, item, r.song, attempt.codec, r.reporter, set, &r.timings)
	r.timings.selectStream += time.Since(selectStart)
	if err != nil {
		selectSpan.End("err", err.Error())
		return err
	}
	selectSpan.End()
	quality := qualityLabel(selected.info)
	attempt.outPath = r.target.outputPath(d.cfg, r.song, attempt.codec, quality)
	if skip, err := r.claimOutput(ctx, attempt.outPath, quality); skip || err != nil {
		attempt.skipped = skip
		return err
	}
	if outDir := filepath.Dir(attempt.outPath); outDir != preDir {
		if checker, ok := r.media.(outputDirChecker); ok {
			if err := checker.checkOutputDir(outDir); err != nil {
				return err
			}
		}
	}
	r.startEnrich(ctx)
	selected.reserve = headReserveSpec{
		durationMS: r.song.DurationInMillis,
		hasLyrics:  r.song.HasLyrics,
		coverURLs:  trackCoverURLs(r.song, r.target.collectionType),
	}
	d.setItemAttempt(ctx, r.reporter, item, "download", n, attempts, fmt.Sprintf("Downloading %s (%d/%d)", codecName, n, attempts))
	attempt.checkpointKey = attempt.outPath
	dlStart := time.Now()
	selected, err = d.downloadSelectedEnhancedMediaWithBackend(dlCtx, r.media, selected, attempt.codec, r.owner, attempt.outPath, &attempt.keys, set, r.downloadMeter(ctx, codecName+" download"))
	r.timings.download += time.Since(dlStart)
	if err != nil {
		return err
	}
	attempt.enhanced = selected
	return nil
}

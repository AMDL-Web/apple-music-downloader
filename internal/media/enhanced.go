package media

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"amdl/internal/applemusic"
	"amdl/internal/domain"
	"amdl/internal/jobs"
	"amdl/internal/limits"
	"amdl/internal/logging"
	"github.com/AMDL-Web/amcore-go/ampapi"
)

// selectedDownloadMedia is one enhanced codec's chosen stream and, after the
// fetch phase, its encrypted media.
type selectedDownloadMedia struct {
	info selectedMediaInfo
	// songID is the adamId the stream's keys are fetched for.
	songID string
	// estimatedBytes is the size info's bandwidth predicts for the track.
	estimatedBytes int64
	encryptedMedia
}

func (d *Downloader) selectEnhancedMedia(ctx context.Context, job domain.Job, item *domain.JobItem, song applemusic.Song, codec string, reporter jobs.Reporter, set publishStage) (selectedDownloadMedia, error) {
	set(domain.ItemResolving, fmt.Sprintf("Selecting %s media stream", strings.ToUpper(codec)), nil)
	stopWatch := d.watchSlowStage(ctx, d.slowThresholds().Select, domain.WaitManifestSlow, "select", fmt.Sprintf("waiting for %s stream manifest", strings.ToUpper(codec)))
	info, err := d.selectEnhancedStream(ctx, job.Storefront, song, codec)
	stopWatch()
	if err != nil {
		return selectedDownloadMedia{}, err
	}
	d.setItemQuality(ctx, reporter, item, info.BitDepth, info.SampleRate, info.Bandwidth)
	_ = reporter.Event(ctx, domain.Event{JobID: job.ID, ItemID: item.ID, Type: domain.EventCodecSelected, Phase: codec, Payload: domain.MarshalEventPayload(*item, map[string]any{
		"codec_id": info.CodecID, "bit_depth": info.BitDepth, "sample_rate": info.SampleRate, "bitrate": info.Bandwidth,
		"attempt": item.Attempt, "max_attempts": item.MaxAttempts,
	})})

	return selectedDownloadMedia{info: info, songID: song.ID, estimatedBytes: estimatedMediaBytes(song.DurationInMillis, info.Bandwidth)}, nil
}

// resolvedMaster is the result of resolving a song's Enhanced HLS master
// playlist. body is populated when the web shortcut already fetched the master
// so callers do not download it a second time.
type resolvedMaster struct {
	url         string
	body        string
	cached      bool
	webShortcut bool
}

// selectEnhancedStream is the download boundary between media discovery and
// transfer. Quality inventory shares its source resolver and variant selector,
// but stops at the master playlist instead of validating a concrete media
// playlist here. It runs for real in simulate mode too.
func (d *Downloader) selectEnhancedStream(ctx context.Context, storefront string, song applemusic.Song, codec string) (selectedMediaInfo, error) {
	resolved, err := d.resolveEnhancedMaster(ctx, storefront, song, codec, false)
	if err != nil {
		return selectedMediaInfo{}, err
	}
	extract := func(r resolvedMaster) (selectedMediaInfo, error) {
		if r.body != "" {
			return extractMediaFromMaster(ctx, d.http, r.url, r.body, codec, d.cfg.Download.ALACMaxSampleRate, d.cfg.Download.ALACMaxBitDepth, d.requestGate)
		}
		return extractMedia(ctx, d.http, r.url, codec, d.cfg.Download.ALACMaxSampleRate, d.cfg.Download.ALACMaxBitDepth, d.requestGate)
	}
	info, err := extract(resolved)
	var notFound codecNotFoundError
	if err != nil && ctx.Err() == nil && !errors.As(err, &notFound) {
		// The device manifest URL is not known to have gone stale, but a
		// playlist that will not load is reason enough to ask the wrapper again.
		key := deviceManifestKey{storefront: storefront, songID: song.ID}
		d.deviceManifests.forget(key)
		if resolved.cached || resolved.webShortcut {
			// A remembered URL may lead to an asset Apple has since replaced,
			// or the web shortcut's media playlist may have failed (e.g. 404):
			// try the wrapper's current /m3u8 answer once before giving up.
			if fresh, resolveErr := d.resolveEnhancedMaster(ctx, storefront, song, codec, true); resolveErr == nil && fresh.url != resolved.url {
				info, err = extract(fresh)
			}
		}
	}
	if err != nil {
		return selectedMediaInfo{}, fmt.Errorf("select %s media: %w", codec, err)
	}
	return info, nil
}

// webALACMaxSampleRate is the highest ALAC sample rate the web player's master
// playlist is relied on to list. Above it the playlist can leave renditions out.
const webALACMaxSampleRate = 48000

// wantsDeviceManifest reports whether codec's rendition for song may be missing
// from the web player's master playlist. In the wrapper's device manifest for
// the same song the 88.2, 96 and 192 kHz ALAC renditions that the web
// playlist sometimes omits are always listed, and nothing in the web playlist
// says when it is short. Atmos and AAC renditions match in both, so only a
// hi-res-lossless track whose ALAC may exceed 48 kHz is worth a wrapper
// request: /m3u8 shares one lock with /key. A ceiling of 0 or less means no
// ceiling (selectVariant), so it may exceed 48 kHz too.
func (d *Downloader) wantsDeviceManifest(song applemusic.Song, codec string) bool {
	if !song.HiResLossless || codec != "alac" {
		return false
	}
	maxRate := d.cfg.Download.ALACMaxSampleRate
	return maxRate <= 0 || maxRate > webALACMaxSampleRate
}

// resolveEnhancedHLS chooses the master-playlist source shared by downloads
// and quality inventory. The caller decides whether to continue through a
// concrete media playlist (download) or only inspect the master variants
// (quality query). A song without a manifest wraps
// applemusic.ErrNoEnhancedHLS, which is not retryable, so the codec loop falls
// back at once instead of spending its retry budget.
//
// A track for which wantsDeviceManifest holds takes the device manifest, kept
// per (storefront, song) by deviceManifests, and keeps the catalog's enhancedHls
// only if the wrapper cannot supply one. cached reports that the returned URL
// came from that cache, so a caller whose fetch fails can drop it.
func (d *Downloader) resolveEnhancedHLS(ctx context.Context, storefront string, song applemusic.Song, codec string) (master string, cached bool, err error) {
	r, err := d.resolveEnhancedMaster(ctx, storefront, song, codec, false)
	if err != nil {
		return "", false, err
	}
	return r.url, r.cached, nil
}

func (d *Downloader) resolveEnhancedMaster(ctx context.Context, storefront string, song applemusic.Song, codec string, skipWebShortcut bool) (resolvedMaster, error) {
	master := song.EnhancedHLS
	if d.wantsDeviceManifest(song, codec) {
		key := deviceManifestKey{storefront: storefront, songID: song.ID}
		if url, ok := d.deviceManifests.get(key); ok {
			return resolvedMaster{url: url, cached: true}, nil
		}
		if !skipWebShortcut && master != "" && d.http != nil {
			if body, webErr := downloadText(ctx, d.http, master, d.requestGate); webErr == nil &&
				ampapi.EnhancedHLSSatisfiesMaxRate(body, d.cfg.Download.ALACMaxSampleRate, d.cfg.Download.ALACMaxBitDepth) {
				return resolvedMaster{url: master, body: body, webShortcut: true}, nil
			}
		}
		m3u8, err := d.wrapper.M3U8(ctx, song.ID)
		if err == nil && m3u8 == "" {
			err = errors.New("empty manifest")
		}
		if err == nil {
			d.deviceManifests.put(key, m3u8)
			return resolvedMaster{url: m3u8}, nil
		}
		if ctx.Err() != nil {
			return resolvedMaster{}, fmt.Errorf("request device m3u8: %w", err)
		}
		logging.FromContext(ctx, d.logger).Warn("device manifest unavailable; using the web manifest, which may lack hi-res renditions",
			"song_id", song.ID, "error", err)
	}
	if master == "" {
		return resolvedMaster{}, fmt.Errorf("song %s: %w", song.ID, applemusic.ErrNoEnhancedHLS)
	}
	return resolvedMaster{url: master}, nil
}

// acquirePermitSpan takes a permit from sem, calling onWait and emitting a
// debug perf span only when no permit is immediately available so uncontended
// tracks emit neither a spurious waiting transition nor a zero-ms span.
func acquirePermitSpan(ctx context.Context, logger *slog.Logger, sem *limits.Semaphore, stage string, onWait func()) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if release, ok := sem.TryAcquire(); ok {
		return release, nil
	}
	if onWait != nil {
		onWait()
	}
	span := logging.BeginPerfSpan(ctx, logger, stage)
	release, err := sem.Acquire(ctx)
	if err != nil {
		span.End("err", err.Error())
		return nil, err
	}
	span.End()
	return release, nil
}

// downloadSelectedEnhancedMedia is the enhanced codec's fetch phase: it waits
// for the in-flight and download permits and transfers the still-encrypted
// media, fetching the stream's keys in the background through keys once it
// holds the in-flight permit. The in-flight permit is returned held, in
// selected.releaseInFlight, until decryption has consumed the bytes.
func (d *Downloader) downloadSelectedEnhancedMedia(ctx context.Context, selected selectedDownloadMedia, codec, owner, outPath string, keys *keyPrefetch, set publishStage) (selectedDownloadMedia, error) {
	codecName := strings.ToUpper(codec)
	var cdnWatch *cdnActivityWatchdog
	onProgress := func(done, total int64) {
		cdnWatch.noteBytes(done)
		if total <= 0 {
			return // Content-Length unknown; the meter stays at 0
		}
		p := clampFrac(float64(done) / float64(total))
		set(domain.ItemDownloading, fmt.Sprintf("%s download %.0f%%", codecName, p*100), downloadProgress(done, p))
	}
	waitDownload := func() { set(domain.ItemWaitingDownload, "waiting for download slot", nil) }
	releaseInFlight, err := acquirePermitSpan(ctx, d.logger, d.inFlightLimit, "wait_inflight", waitDownload)
	if err != nil {
		return selectedDownloadMedia{}, err
	}
	keys.start(ctx, d, selected.songID, selected.info.Keys)
	releaseDownload, err := acquirePermitSpan(ctx, d.logger, d.downloadLimit, "wait_download", waitDownload)
	if err != nil {
		releaseInFlight()
		return selectedDownloadMedia{}, err
	}
	set(domain.ItemDownloading, fmt.Sprintf("Downloading %s encrypted media", codecName), startDownload)
	cdnWatch = d.startCDNWatchdog(ctx, codecName)
	dlSpan := logging.BeginPerfSpan(ctx, d.logger, "cdn_download", "codec", codec)
	media, err := func() (encryptedMedia, error) {
		defer cdnWatch.stop()
		defer releaseDownload()
		return d.backend().fetch(ctx, fetchRequest{
			codec: codec, uri: selected.info.MediaURI, owner: owner, outPath: outPath,
			estimatedBytes: selected.estimatedBytes,
			songID:         selected.songID, keys: selected.info.Keys, keyWait: keys,
		}, onProgress)
	}()
	if err != nil {
		dlSpan.End("err", err.Error())
		releaseInFlight()
		return selectedDownloadMedia{}, fmt.Errorf("download encrypted media: %w", err)
	}
	if media.transferredBytes > 0 {
		dlSpan.End("bytes", media.transferredBytes)
	} else {
		dlSpan.End()
	}
	media.releaseInFlight = wrapReleaseWithLive(releaseInFlight, media.live)
	selected.encryptedMedia = media
	return selected, nil
}

// keyPrefetch is one codec attempt's background fetch of its stream's keys.
// wrapper-lite answers /key one at a time, about two seconds each, so fetching
// them only after the download would line an album's tracks up behind one
// another at the decrypt stage; fetched during it, the wait overlaps the
// transfers. It belongs to the codec attempt, not to one transfer: a failed
// transfer leaves the fetch running for the retry, which needs the same keys
// and would otherwise queue again at the back. It starts only once the track
// holds an in-flight permit, so at most that many tracks prefetch at a time.
// A failure is logged and left to the decrypt phase, which asks again. It is
// used from the track's own goroutine only.
type keyPrefetch struct {
	keys []string
	stop context.CancelFunc
	// failed is set by the fetch's goroutine when the fetch fails.
	failed *atomic.Bool
	// warmed is set once prefetchKeys finishes and reports the backend warmed
	// its key cache, so decrypt does not flash waiting_decrypt unnecessarily.
	warmed *atomic.Bool
	// done is closed when the prefetch goroutine exits (warmed, failed, or canceled).
	done chan struct{}
}

var closedKeyPrefetchCh = func() chan struct{} {
	ch := make(chan struct{})
	close(ch)
	return ch
}()

// start fetches keys for songID in the background unless a fetch of the same
// keys runs or succeeded. A retry that chose a stream with other keys ends the
// old fetch; one after a failed fetch starts it again.
func (p *keyPrefetch) start(ctx context.Context, d *Downloader, songID string, keys []string) {
	if len(keys) == 0 || (p.stop != nil && slices.Equal(p.keys, keys) && !p.failed.Load()) {
		return
	}
	p.end()
	ctx, cancel := context.WithCancel(ctx)
	failed, warmed := new(atomic.Bool), new(atomic.Bool)
	done := make(chan struct{})
	p.keys, p.stop, p.failed, p.warmed, p.done = keys, cancel, failed, warmed, done
	backend, log := d.backend(), logging.FromContext(ctx, d.logger)
	go func() {
		defer close(done)
		span := logging.BeginPerfSpan(ctx, log, "prefetch_keys")
		ok, err := backend.prefetchKeys(ctx, songID, keys)
		if err != nil {
			span.End("err", err.Error())
			if ctx.Err() == nil {
				failed.Store(true)
				log.Warn("key prefetch failed; the decrypt stage asks again", "song_id", songID, "error", err)
			}
			return
		}
		span.End()
		if ok {
			warmed.Store(true)
		}
	}()
}

// snapshot returns an immutable read-only view of this prefetch for a
// background live-decrypt goroutine so it never races with keyPrefetch mutation
// on the track's main goroutine.
func (p *keyPrefetch) snapshot(keys []string) (<-chan struct{}, func() bool) {
	if len(keys) == 0 {
		return closedKeyPrefetchCh, func() bool { return true }
	}
	if p == nil || p.warmed == nil || p.done == nil || !slices.Equal(p.keys, keys) {
		return nil, nil
	}
	warmed := p.warmed
	return p.done, warmed.Load
}

// ready reports whether a background prefetch for these exact keys has already
// warmed the backend's key cache.
func (p *keyPrefetch) ready(keys []string) bool {
	return p != nil && p.warmed != nil && p.warmed.Load() && slices.Equal(p.keys, keys)
}

// end stops the fetch if it still runs. Keys already fetched stay cached.
func (p *keyPrefetch) end() {
	if p.stop != nil {
		p.stop()
		p.stop = nil
	}
}

// downloadEnhancedCodec is the enhanced codec's decrypt phase: it decrypts and
// progressively muxes the fetched media one fragment at a time in pure Go, then
// verifies, tags and commits the result (finalizeTrackOutput). The encrypted
// input is the fetch phase's checkpoint in temp_dir.
func (d *Downloader) downloadEnhancedCodec(ctx context.Context, job domain.Job, item *domain.JobItem, song applemusic.Song, codec string, awaitEnrich enrichAwait, outPath string, selected selectedDownloadMedia, keys *keyPrefetch, reporter jobs.Reporter, set publishStage, timings *trackTimings) error {
	backend := d.backend()
	if live := selected.takeLiveDecrypt(); live != nil {
		if !live.awaitStart(ctx) {
			if err := ctx.Err(); err != nil {
				return err
			}
		} else {
			decStart := time.Now()
			tailSpan := logging.BeginPerfSpan(ctx, d.logger, "decrypt_tail", "codec", codec)
			if live.isDone() {
				set(domain.ItemDecrypting, "opening decrypt session", startDecrypt)
			} else {
				if live.waitingPermit.Load() {
					set(domain.ItemWaitingDecrypt, "waiting for decrypt slot", nil)
				} else {
					set(domain.ItemDecrypting, "opening decrypt session", startDecrypt)
				}
			waitLive:
				for {
					select {
					case <-live.done:
						break waitLive
					case <-live.progressCh:
						p := live.progress()
						set(domain.ItemDecrypting, fmt.Sprintf("decrypting %.0f%%", p*100), decryptFrac(p))
					case <-ctx.Done():
						tailSpan.End("err", ctx.Err().Error())
						live.abort()
						return ctx.Err()
					}
				}
			}
			tailSpan.End()
			if timings != nil {
				timings.decrypt += time.Since(decStart)
			}
			staged, cleanupStaged, workDur, decErr := live.takeResult()
			if timings != nil {
				timings.decryptWork += workDur
			}
			if decErr == nil {
				defer cleanupStaged()
				set(domain.ItemRemuxing, "remuxing", decryptFrac(1))
				set(domain.ItemRemuxing, "remuxed", markRemuxed)
				selected.release()
				return d.finalizeTrackOutput(ctx, backend, trackOutput{
					job: job, item: item, reporter: reporter, song: song, codec: codec,
					quality:     qualityLabel(selected.info),
					awaitEnrich: awaitEnrich, staged: staged, outPath: outPath,
					labels: enhancedOutputLabels, allowALACRepair: codec == "alac",
					timings: timings,
				}, set)
			}
			cleanupStaged()
			if !errors.Is(decErr, errCheckpointReadShort) {
				return decErr
			}
		}
	}

	input, inputSize, closeInput, err := selected.open()
	if err != nil {
		return fmt.Errorf("open downloaded media: %w", err)
	}
	defer closeInput()

	staged, cleanupStaged, err := backend.stage(selected.encryptedMedia)
	if err != nil {
		return fmt.Errorf("create flatten output: %w", err)
	}
	defer cleanupStaged()

	// Wait for the keys before taking a decrypt slot, so a track counts as
	// decrypting only while it decrypts. This usually joins the fetch the
	// transfer started; once that prefetch has already warmed the cache, skip
	// both the waiting_decrypt transition and the redundant prepareKeys call.
	// A failed key is left to the session, which fetches the keys the fragments
	// use and reports what went wrong.
	if len(selected.info.Keys) > 0 && !keys.ready(selected.info.Keys) {
		set(domain.ItemWaitingDecrypt, "waiting for decryption key", nil)
		stopKeyWatch := d.watchSlowStage(ctx, d.slowThresholds().KeyWait, domain.WaitKeySlow, "key", "waiting for FairPlay decryption key from wrapper")
		keyStart := time.Now()
		keySpan := logging.BeginPerfSpan(ctx, d.logger, "prepare_keys", "codec", codec)
		_ = backend.prepareKeys(ctx, song.ID, selected.info.Keys)
		keySpan.End()
		stopKeyWatch()
		if timings != nil {
			timings.keyWait += time.Since(keyStart)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	releaseDecrypt, err := acquirePermitSpan(ctx, d.logger, d.decryptLimit, "wait_decrypt", func() {
		set(domain.ItemWaitingDecrypt, "waiting for decrypt slot", nil)
	})
	if err != nil {
		return err
	}
	set(domain.ItemDecrypting, "opening decrypt session", startDecrypt)
	stopDecWatch := d.watchSlowStage(ctx, d.slowThresholds().Decrypt, domain.WaitDecryptSlow, "decrypt", "decrypting and remuxing audio")
	decStart := time.Now()
	decSpan := logging.BeginPerfSpan(ctx, d.logger, "decrypt_mux", "codec", codec)
	err = func() error {
		defer stopDecWatch()
		defer releaseDecrypt()
		return backend.decrypt(ctx, decryptRequest{
			codec: codec, songID: song.ID, input: input, size: inputSize, staged: staged, keys: selected.info.Keys,
		}, decryptHooks{
			ready: func() { set(domain.ItemDecrypting, "decrypting", nil) },
			// The decrypt meter tracks encrypted bytes consumed; the total
			// sample count isn't known until the last fragment is read.
			progress: func(p float64) {
				set(domain.ItemDecrypting, fmt.Sprintf("decrypting %.0f%%", clampFrac(p)*100), decryptFrac(p))
			},
			// The decrypted input has reached EOF and the remuxer is now flushing the
			// progressive MP4 trailer. Publish remuxing inside that real window.
			// Decrypt is done by definition here, whether or not the meter got
			// to say so.
			afterInput: func() { set(domain.ItemRemuxing, "remuxing", decryptFrac(1)) },
			inlineChecked: func(check inlineAudioCheck) {
				c := check
				staged.inlineCheck = &c
			},
		})
	}()
	if err != nil {
		decSpan.End("err", err.Error())
	} else {
		decSpan.End()
	}
	if timings != nil {
		decDur := time.Since(decStart)
		timings.decrypt += decDur
		timings.decryptWork += decDur
	}
	if err != nil {
		return err
	}
	set(domain.ItemRemuxing, "remuxed", markRemuxed)
	selected.release()

	return d.finalizeTrackOutput(ctx, backend, trackOutput{
		job: job, item: item, reporter: reporter, song: song, codec: codec,
		quality:     qualityLabel(selected.info),
		awaitEnrich: awaitEnrich, staged: staged, outPath: outPath,
		labels: enhancedOutputLabels, allowALACRepair: codec == "alac",
		timings: timings,
	}, set)
}

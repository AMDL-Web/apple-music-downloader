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
	"amdl/internal/wrapper"
	amcore "github.com/SyngUp/amcore-hiro-go"
	amclassic "github.com/SyngUp/amcore-hiro-go/classic"
	amhls "github.com/SyngUp/amcore-hiro-go/hls"
	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
	"github.com/SyngUp/amcore-hiro-go/playback"
	"github.com/SyngUp/amcore-hiro-go/schedule"
)

// classicMediaInfo carries the verified Classic .m4p/.m4v asset metadata and
// account-derived AES-128 track keys for non-fragmented Classic downloads.
type classicMediaInfo struct {
	flavor       string
	fileSize     int64
	md5          string
	chunks       *amclassic.ChunksInfo
	audioKey     amclassic.TrackKey
	trackKeys    map[string]amclassic.TrackKey
	isVideo      bool
	qualityLabel string
	sampleRate   int
}

// selectedMediaInfo is the subset of playback.EnhancedSelection (or a Classic
// .m4p selection) that AMDL's transfer and tagging stages consume.
type selectedMediaInfo struct {
	MediaURI   string
	Keys       []string
	CodecID    string
	BitDepth   int
	SampleRate int
	Bandwidth  int
	Classic    *classicMediaInfo
}

type codecNotFoundError struct {
	Codec string
}

func (e codecNotFoundError) Error() string {
	return fmt.Sprintf("codec %s not found in manifest; amdl quality <url> lists the codecs a track has", e.Codec)
}

func (e codecNotFoundError) NonRetryable() bool {
	return true
}

// selectedDownloadMedia is one enhanced codec's chosen stream and, after the
// fetch phase, its encrypted media.
type selectedDownloadMedia struct {
	info    selectedMediaInfo
	timings *trackTimings
	// songID is the adamId the stream's keys are fetched for.
	songID string
	// estimatedBytes is the size info's bandwidth predicts for the track.
	estimatedBytes int64
	// reserve carries lightweight track hints for sizing the progressive
	// muxer's leading free-box faststart slot.
	reserve headReserveSpec
	// reclaimVideoOutput, when set for Classic video attempts, confirms the
	// final {Codec}-expanded output path after decryption reveals the video
	// codec and adopts any existing file without overwriting.
	reclaimVideoOutput func(ctx context.Context, videoCodec string) (finalPath string, skipped bool, err error)
	encryptedMedia
}

func (d *Downloader) selectEnhancedMedia(ctx context.Context, job domain.Job, item *domain.JobItem, song applemusic.Song, codec string, reporter jobs.Reporter, set publishStage, timings *trackTimings) (selectedDownloadMedia, error) {
	set(domain.ItemResolving, fmt.Sprintf("Selecting %s media stream", strings.ToUpper(codec)), nil)
	stopWatch := d.watchSlowStage(ctx, d.slowThresholds().Select, domain.WaitManifestSlow, "select", fmt.Sprintf("waiting for %s stream manifest", strings.ToUpper(codec)))
	info, err := d.selectEnhancedStreamTimed(ctx, job.Storefront, song, codec, &timings.selection)
	stopWatch()
	if err != nil {
		return selectedDownloadMedia{}, err
	}
	d.setItemQuality(ctx, reporter, item, info.BitDepth, info.SampleRate, info.Bandwidth)
	_ = reporter.Event(ctx, domain.Event{JobID: job.ID, ItemID: item.ID, Type: domain.EventCodecSelected, Phase: codec, Payload: domain.MarshalEventPayload(*item, map[string]any{
		"codec_id": info.CodecID, "bit_depth": info.BitDepth, "sample_rate": info.SampleRate, "bitrate": info.Bandwidth,
		"attempt": item.Attempt, "max_attempts": item.MaxAttempts,
	})})

	estimated := estimatedMediaBytes(song.DurationInMillis, info.Bandwidth)
	if info.Classic != nil && info.Classic.fileSize > 0 {
		estimated = info.Classic.fileSize
	}
	return selectedDownloadMedia{info: info, timings: timings, songID: song.ID, estimatedBytes: estimated}, nil
}

// Inventory and downloads share the same request gate, configured ceilings
// and account routing. An empty codec requests a master-only inventory.
func (d *Downloader) enhancedOptions(storefront string, song applemusic.Song, codec string) playback.EnhancedSelectOptions {
	opts := playback.EnhancedSelectOptions{
		SongID:        song.ID,
		Storefront:    storefront,
		Codec:         codec,
		EnhancedHLS:   song.EnhancedHLS,
		HiResLossless: song.HiResLossless,
		MaxSampleRate: d.cfg.Download.ALACMaxSampleRate,
		MaxBitDepth:   d.cfg.Download.ALACMaxBitDepth,
		FetchText: func(fetchCtx context.Context, rawURL string) (string, error) {
			return d.fetchAudioPlaylistText(fetchCtx, rawURL)
		},
	}
	if !d.cfg.Simulate.Enabled {
		opts.CatalogCache = d.catalogMasters
	}
	if d.wrapper != nil {
		opts.DeviceManifest = func(mctx context.Context) (string, error) {
			u, err := d.wrapper.M3U8(amcore.WithRegion(mctx, storefront), song.ID)
			if err != nil {
				return "", err
			}
			if strings.TrimSpace(u) == "" {
				return "", nil
			}
			if err := validateMediaURLForClientWithLoopback(u, d.audioPlaylistClient(), d.allowsLoopbackMediaURLs()); err != nil {
				return "", fmt.Errorf("device manifest URL rejected: %w", err)
			}
			return u, nil
		}
		opts.InvalidateDeviceManifest = func(ictx context.Context) {
			d.wrapper.InvalidateM3U8(amcore.WithRegion(ictx, storefront), song.ID)
		}
	}
	return opts
}

func (d *Downloader) selectEnhancedStream(ctx context.Context, storefront string, song applemusic.Song, codec string) (selectedMediaInfo, error) {
	return d.selectEnhancedStreamTimed(ctx, storefront, song, codec, nil)
}

func (d *Downloader) selectEnhancedStreamTimed(ctx context.Context, storefront string, song applemusic.Song, codec string, timings *playback.EnhancedTimings) (selectedMediaInfo, error) {
	if codec == "aac-classic" {
		if d.cfg.Simulate.Enabled {
			return selectedMediaInfo{CodecID: "classic-hq", Bandwidth: 256_000, SampleRate: 44100}, nil
		}
		return d.selectClassicAudioStream(ctx, storefront, song, codec)
	}
	opts := d.enhancedOptions(storefront, song, codec)
	opts.Timings = timings
	if d.cfg.Simulate.Enabled {
		// Simulation reads real playlists without requiring a signed-in device
		// when a catalog URL is available.
		if opts.EnhancedHLS != "" {
			opts.DeviceManifest = nil
		}
		opts.InvalidateDeviceManifest = nil
	}
	sel, err := playback.SelectEnhancedStream(ctx, opts)
	if err != nil {
		if d.cfg.Simulate.Enabled && (errors.Is(err, playback.ErrNoEnhancedHLS) || errors.Is(err, wrapper.ErrNoToken) ||
			errors.Is(err, wrapper.ErrUnavailable) || errors.Is(err, wrapper.ErrAccountNotFound)) {
			switch codec {
			case "aac":
				return selectedMediaInfo{CodecID: "mp4a.40.2", Bandwidth: 256_000, SampleRate: 44100}, nil
			case "he":
				return selectedMediaInfo{CodecID: "mp4a.40.5", Bandwidth: 64_000, SampleRate: 44100}, nil
			}
			err = playback.ErrNoEnhancedHLS
		}
		if errors.Is(err, amhls.ErrCodecNotFound) {
			return selectedMediaInfo{}, fmt.Errorf("select %s media: %w", codec, codecNotFoundError{Codec: codec})
		}
		if errors.Is(err, playback.ErrNoEnhancedHLS) {
			return selectedMediaInfo{}, fmt.Errorf("song %s: %w", song.ID, applemusic.ErrNoEnhancedHLS)
		}
		return selectedMediaInfo{}, err
	}
	if strings.TrimSpace(sel.MediaURI) != "" {
		if err := validateMediaURLForClientWithLoopback(sel.MediaURI, d.http, d.allowsLoopbackMediaURLs()); err != nil {
			return selectedMediaInfo{}, fmt.Errorf("select %s media: %w", codec, err)
		}
	}
	return selectedMediaInfo{
		MediaURI:   sel.MediaURI,
		Keys:       sel.Keys,
		CodecID:    sel.Variant.Audio,
		BitDepth:   sel.Variant.BitDepth,
		SampleRate: sel.Variant.SampleRate,
		Bandwidth:  sel.Variant.Bandwidth,
	}, nil
}

type classicDispatchResolver interface {
	ClassicDispatch(context.Context, string) (*amcore.ClassicDispatch, error)
}

func classicCodecID(asset amclassic.ClassicAsset) string {
	flavor := strings.ToLower(strings.TrimSpace(asset.Flavor))
	if flavor == "" {
		return "classic-aac"
	}
	return "classic-" + flavor
}

func (d *Downloader) selectClassicAudioStream(ctx context.Context, storefront string, song applemusic.Song, codec string) (selectedMediaInfo, error) {
	if d.wrapper == nil {
		return selectedMediaInfo{}, fmt.Errorf("select %s media: %w", codec, codecNotFoundError{Codec: codec})
	}
	resolver, ok := d.wrapper.(classicDispatchResolver)
	if !ok {
		return selectedMediaInfo{}, fmt.Errorf("select %s media: %w", codec, codecNotFoundError{Codec: codec})
	}
	disp, err := resolver.ClassicDispatch(amcore.WithRegion(ctx, storefront), song.ID)
	if err != nil {
		if errors.Is(err, amcore.ErrNoClassicAssets) {
			return selectedMediaInfo{}, fmt.Errorf("select %s media: %w", codec, codecNotFoundError{Codec: codec})
		}
		return selectedMediaInfo{}, err
	}
	if disp == nil || len(disp.Assets) == 0 {
		return selectedMediaInfo{}, fmt.Errorf("select %s media: %w", codec, codecNotFoundError{Codec: codec})
	}
	ordered, err := amclassic.OrderClassicAudioAssets(disp.Assets, 0)
	if err != nil {
		if errors.Is(err, amclassic.ErrNoAudioAssets) {
			return selectedMediaInfo{}, fmt.Errorf("select %s media: %w", codec, codecNotFoundError{Codec: codec})
		}
		return selectedMediaInfo{}, err
	}
	var lastErr error
	for _, asset := range ordered {
		if err := ctx.Err(); err != nil {
			return selectedMediaInfo{}, err
		}
		if err := validateMediaURLForClientWithLoopback(asset.URL, d.http, d.allowsLoopbackMediaURLs()); err != nil {
			lastErr = err
			continue
		}
		keys, kerr := disp.DeriveKeys(asset, false)
		if kerr != nil {
			lastErr = kerr
			continue
		}
		audioKey, hasAudio := keys["audio"]
		if !hasAudio {
			lastErr = errors.New("classic asset missing audio track key")
			continue
		}
		return selectedMediaInfo{
			MediaURI:   asset.URL,
			CodecID:    classicCodecID(asset),
			SampleRate: asset.SampleRate(),
			Bandwidth:  asset.BitRate(),
			Classic: &classicMediaInfo{
				flavor:     asset.Flavor,
				fileSize:   asset.FileSize,
				md5:        asset.MD5,
				chunks:     asset.Chunks,
				audioKey:   audioKey,
				sampleRate: asset.SampleRate(),
			},
		}, nil
	}
	if lastErr != nil {
		if errors.Is(lastErr, ErrUnsafeMediaURL) {
			return selectedMediaInfo{}, fmt.Errorf("select %s media: %w", codec, lastErr)
		}
		return selectedMediaInfo{}, fmt.Errorf("derive %s key: %w", codec, lastErr)
	}
	return selectedMediaInfo{}, fmt.Errorf("select %s media: %w", codec, codecNotFoundError{Codec: codec})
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
// holds the in-flight permit. The caller must release the result after
// the codec attempt finishes, including commit and retries.
func (d *Downloader) downloadSelectedEnhancedMedia(ctx context.Context, selected selectedDownloadMedia, codec, owner, outPath string, keys *keyPrefetch, set publishStage) (selectedDownloadMedia, error) {
	return d.downloadSelectedEnhancedMediaWithBackend(ctx, d.backend(), selected, codec, owner, outPath, keys, set, nil)
}

type controlContextKey struct{}

// withFinalAttemptCaps derives separate retry caps from ctx so schedule's
// monotonic min() clamp keeps control-plane selection and Store/FPS key
// prefetch at 0 extra retries while granting CDN segment transfers 1 retry.
func withFinalAttemptCaps(ctx context.Context) (selectCtx, dlCtx context.Context) {
	controlCtx := schedule.WithMaxRetries(ctx, 0)
	transferCtx := context.WithValue(schedule.WithMaxRetries(ctx, 1), controlContextKey{}, controlCtx)
	return controlCtx, transferCtx
}

func controlPlaneContext(ctx context.Context) context.Context {
	if c, ok := ctx.Value(controlContextKey{}).(context.Context); ok && c != nil {
		return c
	}
	return ctx
}

func (d *Downloader) downloadSelectedEnhancedMediaWithBackend(ctx context.Context, backend mediaBackend, selected selectedDownloadMedia, codec, owner, outPath string, keys *keyPrefetch, set publishStage, meter transferProgress) (selectedDownloadMedia, error) {
	codecName := strings.ToUpper(codec)
	waitDownload := func() { set(domain.ItemWaitingDownload, "waiting for download slot", nil) }
	pressure := d.diskController()
	timings := selected.timings
	if timings == nil {
		timings = &trackTimings{}
	}
	start := time.Now()
	releaseInFlight, err := acquirePermitSpan(ctx, d.logger, d.inFlightLimit, "wait_inflight", waitDownload)
	timings.waitInFlight += time.Since(start)
	if err != nil {
		return selectedDownloadMedia{}, err
	}
	keys.startWithBackend(controlPlaneContext(ctx), backend, d, selected.songID, selected.info.Keys)
	start = time.Now()
	releaseDownload, err := acquirePermitSpan(ctx, d.logger, d.downloadLimit, "wait_download", waitDownload)
	timings.waitDownload += time.Since(start)
	if err != nil {
		pressure.returnPermits(nil, releaseInFlight)
		return selectedDownloadMedia{}, err
	}
	noteTransferStarted(ctx)
	set(domain.ItemDownloading, fmt.Sprintf("Downloading %s encrypted media", codecName), startDownload)
	cdnWatch := d.startCDNWatchdog(ctx, codecName)
	onProgress := func(done, total int64) {
		cdnWatch.noteBytes(done)
		if meter != nil {
			meter(done, total)
		}
	}
	dlSpan := logging.BeginPerfSpan(ctx, d.logger, "cdn_download", "codec", codec)
	start = time.Now()
	media, err := func() (encryptedMedia, error) {
		defer cdnWatch.stop()
		return backend.fetch(ctx, fetchRequest{
			codec: codec, uri: selected.info.MediaURI, owner: owner, outPath: outPath,
			estimatedBytes: selected.estimatedBytes,
			songID:         selected.songID, keys: selected.info.Keys, keyWait: keys,
			reserve: selected.reserve, classic: selected.info.Classic,
		}, onProgress)
	}()
	timings.cdnDownload += time.Since(start)
	if err != nil {
		dlSpan.End("err", err.Error())
		if ctx.Err() == nil && selected.info.Classic != nil && d.wrapper != nil {
			d.wrapper.InvalidateM3U8(amcore.WithRegion(ctx, d.storefront), selected.songID)
		}
		pressure.returnPermits(releaseDownload, releaseInFlight)
		return selectedDownloadMedia{}, fmt.Errorf("download encrypted media: %w", err)
	}
	if pressure != nil {
		lease := pressure.downloadedTrack(max(media.size, media.transferredBytes), releaseDownload, releaseInFlight)
		media.remuxed = lease.remuxed
		media.suspendNetWait = lease.suspendNetWait
		releaseInFlight = lease.finished
	} else {
		media.remuxed = releaseInFlight
		releaseDownload()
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

// keyPrefetch is one codec attempt's background fetch of its stream's keys so
// FairPlay keys are warm before the transfer finishes and overlapped live
// decryption can start immediately. It belongs to the codec attempt, not to
// one transfer: a failed transfer leaves the fetch running for the retry. It
// starts only once the track holds an in-flight permit and runs at lower
// StoreGate priority behind decrypt-ready PrepareKeys/Key calls. A failure is
// logged and left to the decrypt phase, which asks again. Used from the
// track's own goroutine only.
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
	p.startWithBackend(ctx, d.backend(), d, songID, keys)
}

func (p *keyPrefetch) startWithBackend(ctx context.Context, backend mediaBackend, d *Downloader, songID string, keys []string) {
	if len(keys) == 0 || (p.stop != nil && slices.Equal(p.keys, keys) && !p.failed.Load()) {
		return
	}
	p.end()
	ctx, cancel := context.WithCancel(ctx)
	failed, warmed := new(atomic.Bool), new(atomic.Bool)
	done := make(chan struct{})
	p.keys, p.stop, p.failed, p.warmed, p.done = keys, cancel, failed, warmed, done
	if backend == nil {
		backend = d.backend()
	}
	log := logging.FromContext(ctx, d.logger)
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
	return d.downloadEnhancedCodecWithBackend(ctx, d.backend(), job, item, song, codec, awaitEnrich, outPath, selected, keys, reporter, set, timings)
}

func (d *Downloader) downloadEnhancedCodecWithBackend(ctx context.Context, backend mediaBackend, job domain.Job, item *domain.JobItem, song applemusic.Song, codec string, awaitEnrich enrichAwait, outPath string, selected selectedDownloadMedia, keys *keyPrefetch, reporter jobs.Reporter, set publishStage, timings *trackTimings) error {
	if backend == nil {
		backend = d.backend()
	}
	forceM4A := false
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
				if selected.remuxed != nil {
					selected.remuxed()
				}
				return d.finalizeTrackOutput(ctx, backend, trackOutput{
					job: job, item: item, reporter: reporter, song: song, codec: codec,
					quality:     qualityLabel(selected.info),
					awaitEnrich: awaitEnrich, staged: staged, outPath: outPath,
					labels: enhancedOutputLabels, allowALACRepair: codec == "alac",
					timings: timings,
				}, set)
			}
			cleanupStaged()
			if errors.Is(decErr, errOptimisticFLACNeedsM4A) {
				logging.FromContext(ctx, d.logger).Debug("damaged ALAC escape frame detected during live optimistic progressive FLAC; falling back to M4A for remote repair",
					"item_id", item.ID, "adam_id", item.AdamID)
				forceM4A = true
			} else if !errors.Is(decErr, errCheckpointReadShort) {
				return decErr
			}
		}
	}

	// Wait for the keys before taking a decrypt slot, so a track counts as
	// decrypting only while it decrypts. This usually joins the fetch the
	// transfer started; once that prefetch has already warmed the cache, skip
	// both the waiting_decrypt transition and the redundant prepareKeys call.
	// A failed key is left to the session, which fetches the keys the fragments
	// use and reports what went wrong.
	if len(selected.info.Keys) > 0 && !keys.ready(selected.info.Keys) {
		set(domain.ItemWaitingDecrypt, "waiting for decryption key", nil)
		stopKeyWatch := d.watchSlowStage(ctx, d.slowThresholds().KeyWait, domain.WaitKeySlow, "key", "waiting for FairPlay decryption key")
		keyStart := time.Now()
		keySpan := logging.BeginPerfSpan(ctx, d.logger, "prepare_keys", "codec", codec)
		func() {
			resumePressure := selected.pauseNetWait()
			defer func() {
				if ctx.Err() == nil {
					resumePressure()
				}
			}()
			_ = backend.prepareKeys(ctx, song.ID, selected.info.Keys)
		}()
		keySpan.End()
		stopKeyWatch()
		if timings != nil {
			timings.keyWait += time.Since(keyStart)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}

	var (
		staged        stagedFile
		cleanupStaged func()
	)
	defer func() {
		if cleanupStaged != nil {
			cleanupStaged()
		}
	}()

	runDecryptAttempt := func(attemptForceM4A bool) (stagedFile, func(), error) {
		input, inputSize, closeInput, err := selected.open()
		if err != nil {
			return stagedFile{}, nil, fmt.Errorf("open downloaded media: %w", err)
		}
		defer closeInput()

		stageMedia := selected.encryptedMedia
		stageMedia.forceM4A = attemptForceM4A
		curStaged, curCleanup, err := backend.stage(stageMedia)
		if err != nil {
			return stagedFile{}, nil, fmt.Errorf("create flatten output: %w", err)
		}
		transferred := false
		defer func() {
			if !transferred && curCleanup != nil {
				curCleanup()
			}
		}()
		if selected.info.Classic != nil {
			curStaged.isVideo = selected.info.Classic.isVideo
			// Only trim oversized Apple leading free boxes on small audio files.
			// Classic .m4v music videos are 100–300+ MiB, so rewriting the entire
			// mdat just to reclaim ~300 KiB of leading free padding would double
			// disk I/O during tagging for <0.2% size savings.
			if !selected.info.Classic.isVideo {
				curStaged.maxFreePadding = 24 << 10
			}
		}

		releaseDecrypt, err := acquirePermitSpan(ctx, d.logger, d.decryptLimit, "wait_decrypt", func() {
			set(domain.ItemWaitingDecrypt, "waiting for decrypt slot", nil)
		})
		if err != nil {
			return stagedFile{}, nil, err
		}
		set(domain.ItemDecrypting, "opening decrypt session", startDecrypt)
		stopDecWatch := d.watchSlowStage(ctx, d.slowThresholds().Decrypt, domain.WaitDecryptSlow, "decrypt", "decrypting and remuxing audio")
		decStart := time.Now()
		decSpan := logging.BeginPerfSpan(ctx, d.logger, "decrypt_mux", "codec", codec)
		err = func() error {
			defer stopDecWatch()
			defer releaseDecrypt()
			return backend.decrypt(ctx, decryptRequest{
				codec: codec, songID: song.ID, input: input, size: inputSize, staged: curStaged, keys: selected.info.Keys,
				reserve: selected.reserve, classic: selected.info.Classic, forceM4A: attemptForceM4A,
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
					curStaged.inlineCheck = &c
				},
				outputCodec: func(c string) {
					curStaged.codec = c
				},
				sampleRate: func(sr int) {
					curStaged.sampleRate = sr
				},
				headFaststart: func(ok bool) {
					curStaged.headFaststart = ok
				},
				loudness: func(apple *ammp4.Loudness, pcm *trackLoudness) {
					curStaged.appleLoudness = apple
					curStaged.pcmLoudness = pcm
				},
			})
		}()
		if timings != nil {
			decDur := time.Since(decStart)
			timings.decrypt += decDur
			timings.decryptWork += decDur
		}
		if err != nil {
			if !attemptForceM4A && errors.Is(err, errOptimisticFLACNeedsM4A) {
				decSpan.End("fallback", "m4a_remote_alac_repair")
			} else {
				decSpan.End("err", err.Error())
			}
			return stagedFile{}, nil, err
		}
		decSpan.End()
		transferred = true
		return curStaged, curCleanup, nil
	}

	for {
		curStaged, curCleanup, err := runDecryptAttempt(forceM4A)
		if err != nil && !forceM4A && errors.Is(err, errOptimisticFLACNeedsM4A) {
			logging.FromContext(ctx, d.logger).Debug("damaged ALAC escape frame detected during optimistic progressive FLAC; falling back to M4A for remote repair",
				"item_id", item.ID, "adam_id", item.AdamID)
			forceM4A = true
			continue
		}
		if err != nil {
			return err
		}
		staged = curStaged
		cleanupStaged = curCleanup
		break
	}
	set(domain.ItemRemuxing, "remuxed", markRemuxed)
	if selected.remuxed != nil {
		selected.remuxed()
	}

	finalCodec := codec
	if staged.isVideo && staged.codec != "" {
		finalCodec = staged.codec
	}
	if staged.isVideo && selected.reclaimVideoOutput != nil {
		reclaimedPath, skipped, rerr := selected.reclaimVideoOutput(ctx, finalCodec)
		if rerr != nil {
			return rerr
		}
		if skipped {
			return errVideoAdoptedOnReclaim
		}
		if reclaimedPath != "" {
			outPath = reclaimedPath
		}
	}

	return d.finalizeTrackOutput(ctx, backend, trackOutput{
		job: job, item: item, reporter: reporter, song: song, codec: finalCodec,
		quality:     qualityLabel(selected.info),
		awaitEnrich: awaitEnrich, staged: staged, outPath: outPath,
		labels: enhancedOutputLabels, allowALACRepair: finalCodec == "alac",
		timings: timings,
	}, set)
}

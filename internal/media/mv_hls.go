package media

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	amcore "github.com/SyngUp/amcore-hiro-go"
	"github.com/SyngUp/amcore-hiro-go/cdnhttp"
	"github.com/SyngUp/amcore-hiro-go/hls"
	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
	"github.com/SyngUp/amcore-hiro-go/subtitles"

	"amdl/internal/config"
	"amdl/internal/db"
	"amdl/internal/domain"
	"amdl/internal/drm"
	"amdl/internal/logging"
	"amdl/internal/mvstream"
)

// ErrNoDRMCredentials reports that no enabled, non-rejected PlayReady or
// Widevine device credentials are available, so callers should use the
// built-in Classic 1080p music-video path.
var ErrNoDRMCredentials = errors.New("media: no enabled PlayReady/Widevine DRM credentials")

// HLSMusicVideoResult describes the actual streams selected and muxed by
// DownloadHLSMusicVideo.
type HLSMusicVideoResult struct {
	Width        int
	Height       int
	FrameRate    float64
	VideoCodec   string
	VideoRange   string
	AudioCodec   string
	CredentialID string
	DRMKind      drm.Kind
}

type fairPlayMVKeyProvider interface {
	AcquireFairPlayMusicVideoKey(ctx context.Context, adamID, keyURI string, opts amcore.FairPlayMusicVideoKeyOptions) (*amcore.KeyMaterial, error)
}

func (d *Downloader) fairPlayProvider() (fairPlayMVKeyProvider, bool) {
	return d.fairPlayProviderFor(context.Background())
}

func (d *Downloader) fairPlayProviderFor(ctx context.Context) (fairPlayMVKeyProvider, bool) {
	live := d.liveProvider(ctx)
	if live == nil {
		return nil, false
	}
	fp, ok := live.(fairPlayMVKeyProvider)
	if !ok || !live.HasReadyAccount() {
		return nil, false
	}
	return fp, true
}

func (d *Downloader) builtInFairPlayAvailable() bool {
	_, ok := d.fairPlayProvider()
	return ok
}

func (d *Downloader) builtInFairPlayAvailableFor(ctx context.Context) bool {
	_, ok := d.fairPlayProviderFor(ctx)
	return ok
}

func fairPlayKeyAndIV(km *amcore.KeyMaterial) (key, iv []byte) {
	if km == nil || km.Key == nil {
		return nil, nil
	}
	key = km.Key.KeyBytes()
	iv = km.Key.IVBytes()
	if len(iv) == 0 && len(km.ContentIV) > 0 {
		iv = append([]byte(nil), km.ContentIV...)
	}
	return key, iv
}

// SetDRM attaches the DRM credential pool and live license provider to d.
func (d *Downloader) SetDRM(store *drm.Store, live drm.LiveProvider) {
	if d == nil {
		return
	}
	d.drmStore = store
	d.drmLive = live
}

// DownloadHLSMusicVideo resolves, downloads, decrypts, and interleaves a
// multi-DRM HLS music video into outPath (.mp4) according to cfg's MV quality,
// codec, dynamic-range, and audio policies and the user's ordered DRM pool.
//
// Scheduling order:
//  1. Rank eligible HLS video variants by cfg's quality/codec/range policy.
//  2. For each ranked variant, attempt compatible enabled credentials strictly
//     in the user's pool priority order (failing over on rejection/rate limit).
//  3. If every compatible credential fails for a variant (e.g. 4K refused),
//     step down to the next lower ranked variant.
func (d *Downloader) DownloadHLSMusicVideo(
	ctx context.Context,
	adamID string,
	outPath string,
	tags *ammp4.TrackTags,
	cfg config.DownloadConfig,
) (*HLSMusicVideoResult, error) {
	devs, caps := d.activeDRMDevices()
	allowFairPlay := d.builtInFairPlayAvailable()
	if !caps.HasEnabled && !allowFairPlay {
		return nil, ErrNoDRMCredentials
	}

	dlCatalog := &mvstream.Catalog{}
	master, ordered, err := d.mvMaster(ctx, adamID, cfg, caps, allowFairPlay, dlCatalog)
	if err != nil {
		return nil, err
	}

	var lastErr error
	for _, variant := range ordered {
		pair, err := d.mvRenditions(ctx, adamID, master, variant, devs, cfg.MusicVideoAudio, "", dlCatalog)
		if err != nil {
			if ctx.Err() != nil || isAccountFatalError(err) {
				return nil, err
			}
			lastErr = err
			continue
		}
		videoPL, videoKey, videoIV, usedDev := pair.video, pair.videoKey, pair.videoIV, pair.device
		audioRend, audioPL, audioKey, audioIV := pair.rendition, pair.audio, pair.audioKey, pair.audioIV
		tmpDir, err := os.MkdirTemp(filepath.Dir(outPath), ".amdl-mv-*")
		if err != nil {
			return nil, fmt.Errorf("media: create mv temp dir: %w", err)
		}
		defer os.RemoveAll(tmpDir)

		videoDecPath := filepath.Join(tmpDir, "video.mp4")
		audioDecPath := filepath.Join(tmpDir, "audio.mp4")
		if err := d.downloadHLSAVPair(
			ctx,
			variant.URI, videoPL, videoKey, videoIV, videoDecPath,
			audioRend.URI, audioPL, audioKey, audioIV, audioDecPath,
			nil,
		); err != nil {
			lastErr = err
			continue
		}

		var subTracks []subtitles.Track
		if cfg.MusicVideoEmbedSubtitles || len(cfg.MusicVideoSubtitleFiles) > 0 {
			subTracks = d.extractMVSubtitles(ctx, master.Playlist, variant, videoDecPath)
		}

		var coverBytes int
		if tags != nil {
			for _, pic := range tags.Pictures {
				coverBytes += len(pic.Data)
			}
		}
		muxOpts := ammp4.InterleavedMuxOptions{
			MajorBrand:  "mp42",
			HeadPadding: hlsMuxHeadPadding(coverBytes > 0, coverBytes),
		}
		if cfg.MusicVideoEmbedSubtitles && len(subTracks) > 0 {
			muxOpts.Subtitles = toMP4SubtitleInputs(subTracks)
		}
		if _, err := ammp4.MuxInterleavedMP4File(ctx, videoDecPath, audioDecPath, outPath, muxOpts); err != nil {
			return nil, fmt.Errorf("media: mux interleaved mv: %w", err)
		}
		if tags != nil {
			if err := ammp4.WriteTags(ctx, outPath, *tags, ammp4.TagWriteOptions{}); err != nil {
				return nil, fmt.Errorf("media: tag mv: %w", err)
			}
		}
		if len(cfg.MusicVideoSubtitleFiles) > 0 && len(subTracks) > 0 {
			if err := writeMVSubtitleSidecars(outPath, subTracks, cfg.MusicVideoSubtitleFiles); err != nil {
				logging.FromContext(ctx, d.logger).Warn("write MV subtitle sidecars failed", "error", err)
			}
		}

		d.recordMVDownload(ctx, adamID, usedDev.Credential, variant)
		drmKind := usedDev.Credential.Kind
		if drmKind == "" && pair.fairPlay {
			drmKind = drm.Kind("fairplay")
		}
		return &HLSMusicVideoResult{
			Width:        variant.Width,
			Height:       variant.Height,
			FrameRate:    variant.FrameRate,
			VideoCodec:   variant.Codecs,
			VideoRange:   variant.VideoRange,
			AudioCodec:   audioRend.GroupID,
			CredentialID: usedDev.Credential.ID,
			DRMKind:      drmKind,
		}, nil
	}

	if lastErr == nil {
		lastErr = errors.New("no playable HLS music video variant succeeded")
	}
	return nil, fmt.Errorf("media: hls mv %s: %w", adamID, lastErr)
}

func (d *Downloader) recordMVDownload(ctx context.Context, adamID string, cred drm.Credential, variant hls.VideoVariant) {
	if d == nil || d.drmStore == nil || cred.ID == "" {
		return
	}
	// A bookkeeping failure cannot undo an already committed file.
	err := d.drmStore.RecordDownload(cred, amcore.RegionFromContext(ctx), adamID, variant.EffectiveHeight())
	if err != nil && !errors.Is(err, drm.ErrNotFound) {
		logging.FromContext(ctx, d.logger).Warn("record MV verification", "error", err)
	}
}

func compatibleDevicesForVariant(devs []drm.LoadedDevice, v hls.VideoVariant, pl hls.EncryptedMediaPlaylist) []drm.LoadedDevice {
	out := make([]drm.LoadedDevice, 0, len(devs))
	for _, dev := range devs {
		format := dev.Credential.Kind.KeyFormat()
		can4K := dev.Credential.MaxQuality == drm.Quality2160p
		if !can4K && v.EffectiveHeight() > 1080 {
			continue
		}
		if _, ok := pl.KeyFor(format); ok && v.AllowsDRM(format, can4K) {
			out = append(out, dev)
		}
	}
	return out
}

func contentKeyCacheID(dev drm.LoadedDevice, pl hls.EncryptedMediaPlaylist) string {
	format := dev.Credential.Kind.KeyFormat()
	dk, ok := pl.KeyFor(format)
	if !ok {
		return ""
	}
	return "drm:" + dev.Credential.ID + ":" + format + ":" + strings.TrimSpace(dk.URI)
}

// acquireContentKeyCached reuses an already-unwrapped external DRM key for
// the same (keyFormat, keyURI, credentialID) during the active playback session.
func acquireContentKeyCached(
	ctx context.Context,
	live drm.LiveProvider,
	adamID string,
	pl hls.EncryptedMediaPlaylist,
	dev drm.LoadedDevice,
	cache *mvstream.KeyCache,
) ([]byte, error) {
	ck := contentKeyCacheID(dev, pl)
	if ck == "" {
		return drm.AcquireContentKey(ctx, live, adamID, pl, dev)
	}
	res, err := cache.Load(ctx, ck, func() (mvstream.CachedKey, error) {
		k, err := drm.AcquireContentKey(ctx, live, adamID, pl, dev)
		if err != nil {
			return mvstream.CachedKey{}, err
		}
		return mvstream.CachedKey{Key: k}, nil
	})
	return res.Key, err
}

func acquireFairPlayKeyCached(
	ctx context.Context,
	fp fairPlayMVKeyProvider,
	adamID, keyURI string,
	opts amcore.FairPlayMusicVideoKeyOptions,
	cache *mvstream.KeyCache,
) ([]byte, []byte, error) {
	uri := strings.TrimSpace(keyURI)
	ck := "fp:" + uri
	res, err := cache.Load(ctx, ck, func() (mvstream.CachedKey, error) {
		km, err := fp.AcquireFairPlayMusicVideoKey(ctx, adamID, uri, opts)
		if err != nil {
			return mvstream.CachedKey{}, err
		}
		k, iv := fairPlayKeyAndIV(km)
		if len(k) == 0 {
			return mvstream.CachedKey{}, errors.New("fairplay returned empty key material")
		}
		return mvstream.CachedKey{Key: k, IV: iv}, nil
	})
	return res.Key, res.IV, err
}

func acquireAudioKey(
	ctx context.Context,
	live drm.LiveProvider,
	adamID string,
	pl hls.EncryptedMediaPlaylist,
	preferred drm.LoadedDevice,
	all []drm.LoadedDevice,
	fpOpts amcore.FairPlayMusicVideoKeyOptions,
	preferFairPlay bool,
) ([]byte, []byte, error) {
	if len(pl.Keys) == 0 {
		return nil, nil, nil
	}
	keyCache := mvstream.KeyCacheFromContext(ctx)
	tryFairPlay := func() ([]byte, []byte, error) {
		fp, ok := live.(fairPlayMVKeyProvider)
		if !ok || live == nil || !live.HasReadyAccount() {
			return nil, nil, nil
		}
		fpKey, ok := pl.KeyFor(hls.FairPlayKeyFormat)
		if !ok || strings.TrimSpace(fpKey.URI) == "" {
			return nil, nil, nil
		}
		return acquireFairPlayKeyCached(ctx, fp, adamID, fpKey.URI, fpOpts, keyCache)
	}
	var lastErr error
	if preferFairPlay {
		k, iv, err := tryFairPlay()
		if err == nil && len(k) > 0 {
			return k, iv, nil
		}
		if err != nil {
			if ctx.Err() != nil || isAccountFatalError(err) {
				return nil, nil, err
			}
			lastErr = err
		}
	}
	tryOrder := make([]drm.LoadedDevice, 0, len(all)+1)
	if preferred.Credential.ID != "" {
		tryOrder = append(tryOrder, preferred)
	}
	for _, d := range all {
		if d.Credential.ID != preferred.Credential.ID {
			tryOrder = append(tryOrder, d)
		}
	}
	for _, dev := range tryOrder {
		k, err := acquireContentKeyCached(ctx, live, adamID, pl, dev, keyCache)
		if err == nil && len(k) > 0 {
			return k, nil, nil
		}
		if ctx.Err() != nil || isAccountFatalError(err) {
			return nil, nil, err
		}
		lastErr = err
	}
	if !preferFairPlay {
		k, iv, err := tryFairPlay()
		if err == nil && len(k) > 0 {
			return k, iv, nil
		}
		if err != nil {
			if ctx.Err() != nil || isAccountFatalError(err) {
				return nil, nil, err
			}
			lastErr = err
		}
	}
	if lastErr == nil {
		lastErr = errors.New("no compatible DRM credential for audio rendition")
	}
	return nil, nil, lastErr
}

// hlsSegmentPrefetch bounds concurrent active HTTP segment fetches per
// multi-segment HLS stream; hlsSegmentLookahead bounds how many prefetched
// segments may sit ahead of the in-order decrypt consumer.
const (
	hlsSegmentPrefetch    = 8
	hlsSegmentLookahead   = 12
	hlsSegmentMaxAttempts = 3
	hlsInMemMaxSegBytes   = 8 << 20
	hlsProgressStepBytes  = 256 << 10
)

// hlsMuxHeadPadding reserves enough leading free space before mdat so
// ammp4.WriteTags can commit metadata + embedded cover art in-place via
// Fast Path 1 instead of copying the entire 200 MiB–1.5 GiB video payload.
func hlsMuxHeadPadding(embedCover bool, coverBytes int) uint64 {
	const base = uint64(32 << 10)
	if !embedCover || coverBytes <= 0 {
		return base
	}
	want := uint64(coverBytes) + (64 << 10)
	const maxPad = uint64(64 << 20)
	if want > maxPad {
		return maxPad
	}
	return want
}

type hlsSingleFileSpec struct {
	url       string
	initLen   int64
	totalSize int64
}

// detectContiguousSingleFileHLS reports whether pl is backed by one URL whose
// init + segments cover a single contiguous prefix starting at byte 0 (Apple's
// standard single-file byte-range fMP4 layout) or a single whole-file segment.
// Such streams can use cdnhttp.SegmentedDownloader for parallel Range chunking,
// dual-channel tail hedging, stall timeouts, and overlapped live decryption.
func detectContiguousSingleFileHLS(playlistURL string, pl hls.EncryptedMediaPlaylist, minByteRangeTotal int64) (hlsSingleFileSpec, bool) {
	if len(pl.Segments) == 0 {
		return hlsSingleFileSpec{}, false
	}
	if pl.InitURI == "" {
		if len(pl.Segments) == 1 && (pl.Segments[0].ByteRange == nil || pl.Segments[0].ByteRange.Length <= 0) {
			return hlsSingleFileSpec{
				url: mvstream.ResourceURL(playlistURL, pl.Segments[0].URI),
			}, true
		}
		return hlsSingleFileSpec{}, false
	}
	if pl.InitRange == nil || pl.InitRange.Offset != 0 || pl.InitRange.Length <= 0 {
		return hlsSingleFileSpec{}, false
	}
	baseURL := mvstream.ResourceURL(playlistURL, pl.InitURI)
	cursor := pl.InitRange.Length
	for _, seg := range pl.Segments {
		if mvstream.ResourceURL(playlistURL, seg.URI) != baseURL {
			return hlsSingleFileSpec{}, false
		}
		if seg.ByteRange == nil || seg.ByteRange.Length <= 0 || seg.ByteRange.Offset != cursor {
			return hlsSingleFileSpec{}, false
		}
		cursor += seg.ByteRange.Length
	}
	if minByteRangeTotal > 0 && cursor < minByteRangeTotal {
		return hlsSingleFileSpec{}, false
	}
	return hlsSingleFileSpec{
		url:       baseURL,
		initLen:   pl.InitRange.Length,
		totalSize: cursor,
	}, true
}

func estimateHLSStreamBytes(pl hls.EncryptedMediaPlaylist) int64 {
	var total int64
	if pl.InitRange != nil && pl.InitRange.Length > 0 {
		total += pl.InitRange.Length
	}
	for _, seg := range pl.Segments {
		if seg.ByteRange == nil || seg.ByteRange.Length <= 0 {
			return 0
		}
		total += seg.ByteRange.Length
	}
	return total
}

func (d *Downloader) beginHLSStreamTransfer(uri string) (*http.Client, func(cdnhttp.DownloadResult, error)) {
	if d != nil && d.routes != nil && !d.cfg.Simulate.Enabled {
		return d.beginMediaTransfer(uri)
	}
	return d.hlsHTTPClient(), nil
}

func (d *Downloader) downloadHLSAVPair(
	ctx context.Context,
	videoPlaylistURL string,
	videoPL hls.EncryptedMediaPlaylist,
	videoKey, videoIV []byte,
	videoDst string,
	audioPlaylistURL string,
	audioPL hls.EncryptedMediaPlaylist,
	audioKey, audioIV []byte,
	audioDst string,
	onProgress func(frac float64, doneBytes int64),
) error {
	dlCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var videoDone, audioDone atomic.Int64
	var videoTotal, audioTotal atomic.Int64
	videoTotal.Store(estimateHLSStreamBytes(videoPL))
	audioTotal.Store(estimateHLSStreamBytes(audioPL))
	var videoSegFrac, audioSegFrac atomic.Uint64

	var reportMu sync.Mutex
	report := func() {
		if onProgress == nil {
			return
		}
		reportMu.Lock()
		defer reportMu.Unlock()
		vDone, aDone := videoDone.Load(), audioDone.Load()
		vTot, aTot := videoTotal.Load(), audioTotal.Load()
		var frac float64
		if vTot > 0 && aTot > 0 {
			frac = float64(vDone+aDone) / float64(vTot+aTot)
		} else {
			vf := float64(videoSegFrac.Load()) / 10000.0
			af := float64(audioSegFrac.Load()) / 10000.0
			frac = 0.90*vf + 0.10*af
		}
		onProgress(clampFrac(frac), vDone+aDone)
	}

	var videoErr, audioErr error
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		videoErr = d.downloadAndDecryptHLSStream(dlCtx, videoPlaylistURL, videoPL, videoKey, videoIV, videoDst, func(done, total int64, segFrac float64) {
			videoDone.Store(done)
			if total > 0 {
				videoTotal.Store(total)
			}
			videoSegFrac.Store(uint64(clampFrac(segFrac) * 10000))
			report()
		})
		if videoErr != nil {
			cancel()
		}
	}()
	go func() {
		defer wg.Done()
		audioErr = d.downloadAndDecryptHLSStream(dlCtx, audioPlaylistURL, audioPL, audioKey, audioIV, audioDst, func(done, total int64, segFrac float64) {
			audioDone.Store(done)
			if total > 0 {
				audioTotal.Store(total)
			}
			audioSegFrac.Store(uint64(clampFrac(segFrac) * 10000))
			report()
		})
		if audioErr != nil {
			cancel()
		}
	}()
	wg.Wait()
	if videoErr != nil {
		return fmt.Errorf("video track: %w", videoErr)
	}
	if audioErr != nil {
		return fmt.Errorf("audio track: %w", audioErr)
	}
	return nil
}

func (d *Downloader) downloadAndDecryptHLSStream(
	ctx context.Context,
	playlistURL string,
	pl hls.EncryptedMediaPlaylist,
	key []byte,
	contentIV []byte,
	dstPath string,
	onProgress func(doneBytes, totalBytes int64, segFrac float64),
) error {
	if spec, ok := detectContiguousSingleFileHLS(playlistURL, pl, defaultMinSegmentedBytes); ok {
		return d.downloadAndDecryptSingleFileHLS(ctx, spec, key, contentIV, dstPath, onProgress)
	}
	return d.downloadAndDecryptMultiSegmentHLS(ctx, playlistURL, pl, key, contentIV, dstPath, onProgress)
}

func decryptHLSReaderToFile(
	ctx context.Context,
	r io.Reader,
	initLen int64,
	key []byte,
	contentIV []byte,
	dstPath string,
) error {
	var initBytes []byte
	var encInfo ammp4.InitEncryption
	if initLen > 0 {
		initBytes = make([]byte, initLen)
		if _, err := io.ReadFull(r, initBytes); err != nil {
			return fmt.Errorf("read init segment: %w", err)
		}
		initSeg, _, err := ammp4.ReadInitSegment(bytes.NewReader(initBytes), 0)
		if err != nil {
			return fmt.Errorf("parse init segment: %w", err)
		}
		encInfo = ammp4.InspectInitEncryption(initSeg)
	} else {
		var initBuf bytes.Buffer
		initSeg, _, err := ammp4.ReadInitSegment(io.TeeReader(r, &initBuf), 0)
		if err != nil {
			return fmt.Errorf("parse init segment: %w", err)
		}
		encInfo = ammp4.InspectInitEncryption(initSeg)
		initBytes = initBuf.Bytes()
	}
	src := io.MultiReader(bytes.NewReader(initBytes), r)

	outFile, err := os.Create(dstPath)
	if err != nil {
		return err
	}
	bw := bufio.NewWriterSize(outFile, transferBufferBytes)
	var runErr error
	if len(key) == 0 || encInfo.Scheme == "" {
		_, runErr = io.Copy(bw, src)
	} else {
		dec, derr := ammp4.NewSampleDecrypterWithIV(encInfo, key, contentIV)
		if derr != nil {
			runErr = derr
		} else {
			keyOf := func(_ int, _ bool) (ammp4.SampleDecrypter, error) {
				return dec, nil
			}
			runErr = ammp4.DecryptStream(ctx, src, bw, keyOf, ammp4.StreamOptions{})
		}
	}
	if runErr != nil {
		_ = outFile.Close()
		return runErr
	}
	if err := bw.Flush(); err != nil {
		_ = outFile.Close()
		return err
	}
	return outFile.Close()
}

func (d *Downloader) downloadAndDecryptSingleFileHLS(
	ctx context.Context,
	spec hlsSingleFileSpec,
	key []byte,
	contentIV []byte,
	dstPath string,
	onProgress func(doneBytes, totalBytes int64, segFrac float64),
) error {
	client, finish := d.beginHLSStreamTransfer(spec.url)
	var pool *segmentPool
	if d != nil {
		pool = d.segmentPool
	}
	segCfg := defaultSegmentConfig(pool)
	if d != nil {
		segCfg.logger = logging.FromContext(ctx, d.logger)
	}
	dl := cdnhttp.NewSegmentedDownloader(segCfg.toSegmentedOptions(client, mediaStallTimeout))

	rawPath := dstPath + ".raw.part"
	metaPath := rawPath + ".meta"
	defer func() {
		_ = os.Remove(rawPath)
		_ = os.Remove(metaPath)
	}()

	var gate *bandwidthGate
	if pool != nil {
		gate = pool.controller()
	}
	var progress transferProgress
	if onProgress != nil {
		progress = func(done, total int64) {
			effTotal := total
			if spec.totalSize > 0 {
				effTotal = spec.totalSize
				if done > effTotal {
					done = effTotal
				}
			}
			var frac float64
			if effTotal > 0 {
				frac = float64(done) / float64(effTotal)
			}
			onProgress(done, effTotal, frac)
		}
	}
	var res cdnhttp.DownloadResult
	var dlErr error
	if gate != nil {
		gate.begin()
		defer func() {
			retries := res.ChunkRetries
			stalled := errors.Is(dlErr, errTransferStalled)
			if ctx.Err() != nil {
				retries = 0
				stalled = false
			}
			gate.end(retries, stalled)
		}()
		progress = gate.progress(progress)
	}

	var (
		liveMu      sync.Mutex
		liveWG      sync.WaitGroup
		liveStarted bool
		liveErr     error
		liveCancel  context.CancelFunc
		liveStream  *cdnhttp.CheckpointStream
	)
	stopLive := func(abortErr error) {
		liveMu.Lock()
		c := liveCancel
		st := liveStream
		liveMu.Unlock()
		if st != nil && abortErr != nil {
			st.Abort(abortErr)
		}
		if c != nil {
			c()
		}
		liveWG.Wait()
	}

	dlOpts := cdnhttp.DownloadOptions{
		MetaPath:   metaPath,
		OnProgress: cdnhttp.ProgressFunc(progress),
		OnStreamReady: func(stream *cdnhttp.CheckpointStream) {
			if d != nil && d.disableStreamOverlap {
				return
			}
			if total := stream.TotalBytes(); total > 0 && total < minLiveDecryptBytes {
				return
			}
			stopLive(context.Canceled)
			liveCtx, cancel := context.WithCancel(ctx)
			reader, rerr := stream.OpenReader(liveCtx, nil, nil)
			if rerr != nil {
				cancel()
				return
			}
			liveMu.Lock()
			liveStarted = true
			liveErr = nil
			liveCancel = cancel
			liveStream = stream
			liveMu.Unlock()
			liveWG.Add(1)
			go func() {
				defer liveWG.Done()
				defer cancel()
				defer reader.Close()
				var src io.Reader = reader
				if spec.totalSize > 0 {
					src = io.LimitReader(reader, spec.totalSize)
				}
				err := decryptHLSReaderToFile(liveCtx, src, spec.initLen, key, contentIV, dstPath)
				liveMu.Lock()
				liveErr = err
				liveMu.Unlock()
			}()
		},
	}

	res, dlErr = dl.DownloadToFile(ctx, spec.url, rawPath, dlOpts)
	if finish != nil {
		if ctx.Err() != nil {
			finish(res, context.Canceled)
		} else {
			finish(res, dlErr)
		}
	}
	if dlErr != nil {
		stopLive(dlErr)
		return dlErr
	}
	if liveStarted {
		liveWG.Wait()
		liveMu.Lock()
		err := liveErr
		liveMu.Unlock()
		if err != nil {
			return err
		}
		if onProgress != nil {
			tot := spec.totalSize
			if tot <= 0 {
				tot = res.Written
			}
			onProgress(tot, tot, 1)
		}
		return nil
	}

	f, err := os.Open(rawPath)
	if err != nil {
		return err
	}
	defer f.Close()
	var src io.Reader = f
	if spec.totalSize > 0 {
		src = io.LimitReader(f, spec.totalSize)
	}
	if err := decryptHLSReaderToFile(ctx, src, spec.initLen, key, contentIV, dstPath); err != nil {
		return err
	}
	if onProgress != nil {
		tot := spec.totalSize
		if tot <= 0 {
			tot = res.Written
		}
		onProgress(tot, tot, 1)
	}
	return nil
}

type hlsSegmentResult struct {
	data    []byte
	release func()
	path    string
	size    int64
	err     error
}

func isRetryableHLSSegmentErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	if errors.Is(err, errTransferStalled) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	var ne net.Error
	if errors.As(err, &ne) {
		return true
	}
	msg := err.Error()
	switch {
	case strings.Contains(msg, "HTTP 400"), strings.Contains(msg, "HTTP 401"),
		strings.Contains(msg, "HTTP 403"), strings.Contains(msg, "HTTP 404"),
		strings.Contains(msg, "HTTP 410"):
		return false
	case strings.Contains(msg, "HTTP 429"), strings.Contains(msg, "HTTP 5"),
		strings.Contains(msg, "incomplete "), strings.Contains(msg, "connection reset"),
		strings.Contains(msg, "broken pipe"):
		return true
	}
	return false
}

type stallResetWriter struct {
	w          io.Writer
	timer      *time.Timer
	timeout    time.Duration
	lastReset  time.Time
	onBytes    func(int64)
	pendingOut int64
}

func (s *stallResetWriter) Write(p []byte) (int, error) {
	n, err := s.w.Write(p)
	if n > 0 {
		if s.timer != nil && s.timeout > 0 {
			now := time.Now()
			if now.Sub(s.lastReset) >= 250*time.Millisecond {
				s.timer.Reset(s.timeout)
				s.lastReset = now
			}
		}
		if s.onBytes != nil {
			s.pendingOut += int64(n)
			if s.pendingOut >= hlsProgressStepBytes {
				s.onBytes(s.pendingOut)
				s.pendingOut = 0
			}
		}
	}
	return n, err
}

func (s *stallResetWriter) flushPending() {
	if s.onBytes != nil && s.pendingOut > 0 {
		s.onBytes(s.pendingOut)
		s.pendingOut = 0
	}
}

func streamHLSSegmentWithRetry(
	ctx context.Context,
	hc *http.Client,
	segURL string,
	br *hls.ByteRange,
	stallTimeout time.Duration,
	onBytes func(int64),
	openDst func() (io.Writer, func(commit bool) error, error),
) (int64, error) {
	var lastErr error
	for attempt := range hlsSegmentMaxAttempts {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		if attempt > 0 {
			backoff := time.Duration(attempt) * 200 * time.Millisecond
			timer := time.NewTimer(backoff)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				return 0, ctx.Err()
			}
		}
		dst, finishDst, err := openDst()
		if err != nil {
			return 0, err
		}
		baseCtx := ctx
		if attempt > 0 {
			baseCtx = cdnhttp.WithHedgeDial(ctx, "")
		}
		attemptCtx, cancelAttempt := context.WithCancelCause(baseCtx)
		var stallTimer *time.Timer
		if stallTimeout > 0 {
			stallTimer = time.AfterFunc(stallTimeout, func() {
				cancelAttempt(errTransferStalled)
			})
		}
		cw := &countingWriter{w: dst}
		sw := &stallResetWriter{
			w:         cw,
			timer:     stallTimer,
			timeout:   stallTimeout,
			lastReset: time.Now(),
			onBytes:   onBytes,
		}
		serr := mvstream.Stream(attemptCtx, hc, segURL, br, sw)
		if stallTimer != nil {
			stallTimer.Stop()
		}
		cause := context.Cause(attemptCtx)
		cancelAttempt(nil)
		if serr != nil && errors.Is(cause, errTransferStalled) && ctx.Err() == nil {
			serr = errTransferStalled
		}
		if serr == nil {
			sw.flushPending()
			if ferr := finishDst(true); ferr != nil {
				return 0, ferr
			}
			return cw.n, nil
		}
		_ = finishDst(false)
		// Roll back any reported bytes from this failed attempt.
		if onBytes != nil && cw.n > 0 {
			sw.flushPending()
			onBytes(-cw.n)
		}
		lastErr = serr
		if !isRetryableHLSSegmentErr(serr) || ctx.Err() != nil {
			return 0, serr
		}
	}
	return 0, lastErr
}

func (d *Downloader) downloadAndDecryptMultiSegmentHLS(
	ctx context.Context,
	playlistURL string,
	pl hls.EncryptedMediaPlaylist,
	key []byte,
	contentIV []byte,
	dstPath string,
	onProgress func(doneBytes, totalBytes int64, segFrac float64),
) error {
	initURL := mvstream.ResourceURL(playlistURL, pl.InitURI)
	routeURI := initURL
	if routeURI == "" && len(pl.Segments) > 0 {
		routeURI = mvstream.ResourceURL(playlistURL, pl.Segments[0].URI)
	}
	hc, finishRoute := d.beginHLSStreamTransfer(routeURI)
	var downloadedBytes atomic.Int64
	var fetchedBytes atomic.Int64
	var fetchedSegs atomic.Int64
	var maxSegFracBits atomic.Uint64
	estTotal := estimateHLSStreamBytes(pl)
	totalSegs := len(pl.Segments)
	reportProgress := func() {
		if onProgress == nil {
			return
		}
		n := downloadedBytes.Load()
		var segFrac float64
		if totalSegs > 0 {
			doneSegs := fetchedSegs.Load()
			doneBytes := fetchedBytes.Load()
			switch {
			case doneSegs >= int64(totalSegs):
				segFrac = 1
			case doneSegs > 0 && doneBytes > 0:
				avgSeg := float64(doneBytes) / float64(doneSegs)
				inFlight := max(int64(0), n-doneBytes)
				partial := min(float64(totalSegs-int(doneSegs))*0.95, float64(inFlight)/avgSeg)
				segFrac = (float64(doneSegs) + partial) / float64(totalSegs)
			case n > 0:
				// Move smoothly before the very first segment finishes on large 4K streams.
				segFrac = min(0.9, float64(n)/(8<<20)) / float64(totalSegs)
			}
		}
		segFrac = clampFrac(segFrac)
		// Keep reported fraction strictly monotonic across retries / estimate updates.
		for {
			prevBits := maxSegFracBits.Load()
			prev := math.Float64frombits(prevBits)
			if segFrac < prev {
				segFrac = prev
				break
			}
			if maxSegFracBits.CompareAndSwap(prevBits, math.Float64bits(segFrac)) {
				break
			}
		}
		onProgress(n, estTotal, segFrac)
	}
	reportBytes := func(delta int64) {
		n := downloadedBytes.Add(delta)
		if n < 0 {
			downloadedBytes.Store(0)
		}
		reportProgress()
	}
	markSegFetched := func(segBytes int64) {
		if segBytes > 0 {
			fetchedBytes.Add(segBytes)
		}
		fetchedSegs.Add(1)
		reportProgress()
	}

	var initBytes []byte
	var initErr error
	if pl.InitURI != "" {
		var initBuf bytes.Buffer
		_, initErr = streamHLSSegmentWithRetry(ctx, hc, initURL, pl.InitRange, mediaStallTimeout, nil, func() (io.Writer, func(bool) error, error) {
			initBuf.Reset()
			return &initBuf, func(bool) error { return nil }, nil
		})
		initBytes = initBuf.Bytes()
	}
	if initErr != nil {
		if finishRoute != nil {
			finishRoute(cdnhttp.DownloadResult{}, initErr)
		}
		return fmt.Errorf("fetch init segment: %w", initErr)
	}
	initSeg, _, err := ammp4.ReadInitSegment(bytes.NewReader(initBytes), 0)
	if err != nil {
		if finishRoute != nil {
			finishRoute(cdnhttp.DownloadResult{}, err)
		}
		return fmt.Errorf("parse init segment: %w", err)
	}
	encInfo := ammp4.InspectInitEncryption(initSeg)
	reportBytes(int64(len(initBytes)))

	var memBudget *cdnhttp.ByteBudget
	if d != nil && d.segmentPool != nil {
		memBudget = d.segmentPool.memBudget
	}

	fetchCtx, cancelFetch := context.WithCancel(ctx)
	defer cancelFetch()

	segDir := filepath.Dir(dstPath)
	segPrefix := filepath.Base(dstPath)

	pr, pw := io.Pipe()
	var feederWG sync.WaitGroup
	feederWG.Add(1)
	go func() {
		defer feederWG.Done()
		defer pw.Close()
		if _, werr := pw.Write(initBytes); werr != nil {
			_ = pw.CloseWithError(werr)
			return
		}
		if totalSegs <= 1 {
			for _, seg := range pl.Segments {
				segURL := mvstream.ResourceURL(playlistURL, seg.URI)
				n, serr := streamHLSSegmentWithRetry(fetchCtx, hc, segURL, seg.ByteRange, mediaStallTimeout, reportBytes, func() (io.Writer, func(bool) error, error) {
					return pw, func(bool) error { return nil }, nil
				})
				if serr != nil {
					_ = pw.CloseWithError(serr)
					return
				}
				markSegFetched(n)
			}
			return
		}

		// Decouple active HTTP concurrency (netSem) from bounded in-order
		// lookahead (lookahead) so slow pipe draining never starves network
		// fetches, while keeping peak memory/scratch usage strictly bounded.
		netSem := make(chan struct{}, hlsSegmentPrefetch)
		lookahead := make(chan struct{}, hlsSegmentLookahead)
		slots := make([]chan hlsSegmentResult, totalSegs)
		for i := range slots {
			slots[i] = make(chan hlsSegmentResult, 1)
		}

		var workerWG sync.WaitGroup
		workerWG.Add(1)
		go func() {
			defer workerWG.Done()
			for i, seg := range pl.Segments {
				select {
				case lookahead <- struct{}{}:
				case <-fetchCtx.Done():
					return
				}
				select {
				case netSem <- struct{}{}:
				case <-fetchCtx.Done():
					<-lookahead
					return
				}
				workerWG.Add(1)
				go func(idx int, s hls.Segment) {
					defer workerWG.Done()
					defer func() { <-netSem }()
					segURL := mvstream.ResourceURL(playlistURL, s.URI)

					// Fast path: keep small/medium segments (including Apple's
					// separate .m4s segments with nil ByteRange) in bounded RAM
					// up to hlsInMemMaxSegBytes, spilling to a 256 KiB buffered
					// temp file only if a segment exceeds the cap or budget.
					memReserve := int64(2 << 20)
					if s.ByteRange != nil && s.ByteRange.Length > 0 {
						if s.ByteRange.Length <= hlsInMemMaxSegBytes {
							memReserve = s.ByteRange.Length
						} else {
							memReserve = 0
						}
					}
					var memRelease func()
					if memReserve > 0 {
						if memBudget == nil {
							memRelease = func() {}
						} else if granted, ok := memBudget.TryAcquire(memReserve); ok {
							memRelease = func() { memBudget.Release(granted) }
						}
					}
					segPath := filepath.Join(segDir, fmt.Sprintf("%s.seg%05d.part", segPrefix, idx))
					if memRelease != nil {
						var (
							buf       bytes.Buffer
							spilled   bool
							spillFile *os.File
							spillBW   *bufio.Writer
						)
						n, serr := streamHLSSegmentWithRetry(fetchCtx, hc, segURL, s.ByteRange, mediaStallTimeout, reportBytes, func() (io.Writer, func(bool) error, error) {
							buf.Reset()
							spilled = false
							spillFile, spillBW = nil, nil
							sw := &spillableSegWriter{
								buf:     &buf,
								limit:   hlsInMemMaxSegBytes,
								segPath: segPath,
								onSpill: func(f *os.File, bw *bufio.Writer) {
									spilled = true
									spillFile, spillBW = f, bw
								},
							}
							return sw, func(commit bool) error {
								if !spilled {
									return nil
								}
								var flushErr error
								if commit && spillBW != nil {
									flushErr = spillBW.Flush()
								}
								var closeErr error
								if spillFile != nil {
									closeErr = spillFile.Close()
								}
								if !commit || flushErr != nil || closeErr != nil {
									_ = os.Remove(segPath)
								}
								if flushErr != nil {
									return flushErr
								}
								return closeErr
							}, nil
						})
						if serr != nil {
							memRelease()
							_ = os.Remove(segPath)
							slots[idx] <- hlsSegmentResult{err: serr}
							return
						}
						markSegFetched(n)
						if spilled {
							memRelease()
							slots[idx] <- hlsSegmentResult{path: segPath, size: n}
							return
						}
						slots[idx] <- hlsSegmentResult{data: buf.Bytes(), release: memRelease, size: n}
						return
					}

					// Spill path for huge 4K segments or tight memory budget:
					// write through a 256 KiB bufio.Writer.
					n, serr := streamHLSSegmentWithRetry(fetchCtx, hc, segURL, s.ByteRange, mediaStallTimeout, reportBytes, func() (io.Writer, func(bool) error, error) {
						f, ferr := os.Create(segPath)
						if ferr != nil {
							return nil, nil, ferr
						}
						bw := bufio.NewWriterSize(f, transferBufferBytes)
						return bw, func(commit bool) error {
							var flushErr error
							if commit {
								flushErr = bw.Flush()
							}
							closeErr := f.Close()
							if !commit || flushErr != nil || closeErr != nil {
								_ = os.Remove(segPath)
							}
							if flushErr != nil {
								return flushErr
							}
							return closeErr
						}, nil
					})
					if serr != nil {
						_ = os.Remove(segPath)
						slots[idx] <- hlsSegmentResult{err: serr}
						return
					}
					markSegFetched(n)
					slots[idx] <- hlsSegmentResult{path: segPath, size: n}
				}(i, seg)
			}
		}()

		defer func() {
			cancelFetch()
			done := make(chan struct{})
			go func() {
				workerWG.Wait()
				close(done)
			}()
			for {
				select {
				case <-done:
					for _, ch := range slots {
						select {
						case res := <-ch:
							if res.release != nil {
								res.release()
							}
							if res.path != "" {
								_ = os.Remove(res.path)
							}
						default:
						}
					}
					return
				case <-lookahead:
				}
			}
		}()

		for i := range totalSegs {
			var res hlsSegmentResult
			select {
			case res = <-slots[i]:
			case <-fetchCtx.Done():
				_ = pw.CloseWithError(fetchCtx.Err())
				return
			}
			<-lookahead
			if res.err != nil {
				_ = pw.CloseWithError(res.err)
				return
			}
			if res.release != nil {
				_, werr := pw.Write(res.data)
				res.release()
				if werr != nil {
					_ = pw.CloseWithError(werr)
					return
				}
			} else {
				f, oerr := os.Open(res.path)
				if oerr != nil {
					_ = os.Remove(res.path)
					_ = pw.CloseWithError(oerr)
					return
				}
				_, cerr := io.CopyBuffer(pw, f, make([]byte, transferBufferBytes))
				_ = f.Close()
				_ = os.Remove(res.path)
				if cerr != nil {
					_ = pw.CloseWithError(cerr)
					return
				}
			}
		}
	}()

	outFile, err := os.Create(dstPath)
	if err != nil {
		cancelFetch()
		_ = pr.Close()
		feederWG.Wait()
		if finishRoute != nil {
			finishRoute(cdnhttp.DownloadResult{}, err)
		}
		return err
	}
	bw := bufio.NewWriterSize(outFile, transferBufferBytes)

	var runErr error
	if len(key) == 0 || encInfo.Scheme == "" {
		_, runErr = io.Copy(bw, pr)
	} else {
		dec, derr := ammp4.NewSampleDecrypterWithIV(encInfo, key, contentIV)
		if derr != nil {
			runErr = derr
		} else {
			keyOf := func(_ int, _ bool) (ammp4.SampleDecrypter, error) {
				return dec, nil
			}
			runErr = ammp4.DecryptStream(ctx, pr, bw, keyOf, ammp4.StreamOptions{})
		}
	}
	cancelFetch()
	_ = pr.Close()
	feederWG.Wait()
	if runErr == nil {
		runErr = bw.Flush()
	}
	closeErr := outFile.Close()
	if runErr == nil {
		runErr = closeErr
	}
	if finishRoute != nil {
		written := downloadedBytes.Load()
		dlRes := cdnhttp.DownloadResult{Written: written, Total: written}
		if ctx.Err() != nil {
			finishRoute(dlRes, context.Canceled)
		} else {
			finishRoute(dlRes, runErr)
		}
	}
	return runErr
}

type spillableSegWriter struct {
	buf     *bytes.Buffer
	limit   int64
	segPath string
	onSpill func(*os.File, *bufio.Writer)
	bw      *bufio.Writer
}

func (w *spillableSegWriter) Write(p []byte) (int, error) {
	if w.bw != nil {
		return w.bw.Write(p)
	}
	if int64(w.buf.Len())+int64(len(p)) <= w.limit {
		return w.buf.Write(p)
	}
	f, err := os.Create(w.segPath)
	if err != nil {
		return 0, err
	}
	bw := bufio.NewWriterSize(f, transferBufferBytes)
	if w.buf.Len() > 0 {
		if _, err := bw.Write(w.buf.Bytes()); err != nil {
			_ = f.Close()
			_ = os.Remove(w.segPath)
			return 0, err
		}
		w.buf.Reset()
	}
	w.bw = bw
	if w.onSpill != nil {
		w.onSpill(f, bw)
	}
	return bw.Write(p)
}

type countingWriter struct {
	w io.Writer
	n int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

func (d *Downloader) hlsHTTPClient() *http.Client {
	if d != nil && d.http != nil {
		return d.http
	}
	if d != nil && d.drmLive != nil {
		if hc := d.drmLive.HTTPClient(); hc != nil {
			return hc
		}
	}
	return http.DefaultClient
}

func hlsVideoTierLabel(effectiveHeight int) string {
	switch {
	case effectiveHeight >= 2160:
		return "2160p"
	case effectiveHeight >= 1080:
		return "1080p"
	case effectiveHeight >= 720:
		return "720p"
	case effectiveHeight >= 480:
		return "480p"
	default:
		return "sd"
	}
}

func hlsVideoCodecLabel(codecs string) string {
	low := strings.ToLower(strings.TrimSpace(codecs))
	if strings.Contains(low, "hvc") || strings.Contains(low, "hev") || strings.Contains(low, "dvh") {
		return "hevc"
	}
	return "h264"
}

func hlsMusicVideoQualityLabel(v hls.VideoVariant, a hls.MediaRendition) string {
	tier := hlsVideoTierLabel(v.EffectiveHeight())
	var videoParts []string
	videoParts = append(videoParts, tier)
	switch {
	case v.IsDolbyVision():
		videoParts = append(videoParts, "Dolby Vision")
	case v.IsHDR():
		if strings.EqualFold(strings.TrimSpace(v.VideoRange), "HLG") {
			videoParts = append(videoParts, "HLG")
		} else {
			videoParts = append(videoParts, "HDR10")
		}
	}
	label := strings.Join(videoParts, " ")
	audioLow := strings.ToLower(strings.TrimSpace(a.GroupID + " " + a.Name))
	switch {
	case strings.Contains(audioLow, "atmos") || strings.Contains(audioLow, "ec-3") || strings.Contains(audioLow, "ec3"):
		label += " · Atmos"
	case strings.Contains(audioLow, "ac-3") || strings.Contains(audioLow, "ac3"):
		label += " · AC-3"
	}
	return label
}

func (d *Downloader) activeDRMDevices() ([]drm.LoadedDevice, drm.Capabilities) {
	if d == nil || d.drmStore == nil || d.drmLive == nil {
		return nil, drm.Capabilities{}
	}
	devs := d.drmStore.LoadEnabledDevices()
	if len(devs) == 0 {
		return nil, drm.Capabilities{}
	}
	creds := make([]drm.Credential, len(devs))
	for i, dev := range devs {
		creds[i] = dev.Credential
	}
	return devs, drm.ComputeCapabilities(creds)
}

type hlsVideoSource struct {
	master  mvstream.MasterData
	devices []drm.LoadedDevice
	catalog *mvstream.Catalog
}

func (r *trackRun) hlsVideoCandidates(ctx context.Context, set publishStage) (hlsVideoSource, []musicVideoCandidate, error) {
	d := r.d
	devs, caps := d.activeDRMDevices()
	allowFairPlay := d.builtInFairPlayAvailable()
	if !caps.HasEnabled && !allowFairPlay {
		return hlsVideoSource{}, nil, nil
	}
	set(domain.ItemResolving, "Selecting HLS music video stream", nil)
	start := time.Now()
	cat := &mvstream.Catalog{}
	master, ordered, err := d.mvMaster(amcore.WithRegion(ctx, r.target.storefront), r.song.ID, d.cfg.Download, caps, allowFairPlay, cat)
	r.timings.selectStream += time.Since(start)
	if err != nil {
		return hlsVideoSource{}, nil, err
	}
	candidates := make([]musicVideoCandidate, 0, len(ordered))
	for i := range ordered {
		v := &ordered[i]
		candidates = append(candidates, musicVideoCandidate{variant: v, qualityLabel: hlsVideoTierLabel(v.EffectiveHeight())})
	}
	return hlsVideoSource{master: master, devices: devs, catalog: cat}, candidates, nil
}

// tryHLSVariant returns handled on completion, adoption or a terminal error.
// Otherwise the caller continues with the next candidate across both sources.
func (r *trackRun) tryHLSVariant(ctx context.Context, set publishStage, source hlsVideoSource, variant hls.VideoVariant, requestedTier, prevTier string, lastErr error) (handled bool, err error) {
	d, item := r.d, &r.item
	liveCtx := amcore.WithRegion(ctx, r.target.storefront)
	tier := hlsVideoTierLabel(variant.EffectiveHeight())
	outCodec := hlsVideoCodecLabel(variant.Codecs)

	pair, err := d.mvRenditions(liveCtx, r.song.ID, source.master, variant, source.devices, d.cfg.Download.MusicVideoAudio, "", source.catalog)
	if err != nil {
		if ctx.Err() != nil || isAccountFatalError(err) {
			return true, err
		}
		return false, err
	}
	videoPL, videoKey, videoIV, usedDev := pair.video, pair.videoKey, pair.videoIV, pair.device
	audioRend, audioPL, audioKey, audioIV := pair.rendition, pair.audio, pair.audioKey, pair.audioIV
	drmLabel := string(usedDev.Credential.Kind)
	if drmLabel == "" && pair.fairPlay {
		drmLabel = "fairplay"
	}
	qualityLabel := hlsMusicVideoQualityLabel(variant, audioRend)
	item.Codec = outCodec
	item.BitDepth, item.SampleRate, item.Bitrate = 0, 0, variant.Bandwidth
	item.ALACDamage = nil
	item.CodecFallback = nil
	item.Progress.ResetForAttempt()

	pendingFallback := r.videoFallback(ctx, requestedTier, prevTier, tier, lastErr)

	d.setItemQuality(ctx, r.reporter, item, 0, 0, variant.Bandwidth)
	_ = r.reporter.Event(ctx, domain.Event{
		JobID:  r.job.ID,
		ItemID: item.ID,
		Type:   domain.EventCodecSelected,
		Phase:  tier,
		Payload: domain.MarshalEventPayload(*item, map[string]any{
			"codec_id": variant.Codecs, "bitrate": variant.Bandwidth,
			"quality": qualityLabel, "drm": drmLabel,
		}),
	})

	outPath, perr := r.resolveVideoOutputPathWithExt(ctx, outCodec, tier, ".mp4")
	if perr != nil {
		return true, perr
	}
	skipped, cerr := r.claimOutput(ctx, outPath, qualityLabel)
	if cerr != nil {
		r.output.release()
		if ctx.Err() != nil || errors.Is(cerr, db.ErrPathTaken) {
			return true, cerr
		}
		return false, cerr
	}
	if skipped {
		r.output.release()
		return true, nil
	}
	r.startEnrich(ctx)

	replaceOldPath := ""
	if r.target.replace && r.target.fixedPath != "" && filepath.Clean(r.target.fixedPath) != filepath.Clean(outPath) {
		replaceOldPath = r.target.fixedPath
	}

	releaseDL, err := d.downloadLimit.Acquire(ctx)
	if err != nil {
		r.output.release()
		return true, err
	}
	dlStart := time.Now()
	tmpBase := d.cfg.Download.TempDir
	if strings.TrimSpace(tmpBase) == "" {
		tmpBase = filepath.Dir(outPath)
	}
	if err := os.MkdirAll(tmpBase, 0o755); err != nil {
		releaseDL()
		r.output.release()
		return true, fmt.Errorf("create mv temp root: %w", err)
	}
	tmpDir, err := os.MkdirTemp(tmpBase, "amdl-mv-hls-*")
	if err != nil {
		releaseDL()
		r.output.release()
		return true, fmt.Errorf("create mv temp dir: %w", err)
	}

	videoDecPath := filepath.Join(tmpDir, "video.mp4")
	audioDecPath := filepath.Join(tmpDir, "audio.mp4")
	stagedMP4 := filepath.Join(tmpDir, "muxed.mp4")

	set(domain.ItemDownloading, fmt.Sprintf("Downloading HLS music video (%s)", qualityLabel), func(p *domain.ItemProgress) {
		markResolved(p)
		startDownload(p)
	})
	streamErr := d.downloadHLSAVPair(
		ctx,
		variant.URI, videoPL, videoKey, videoIV, videoDecPath,
		audioRend.URI, audioPL, audioKey, audioIV, audioDecPath,
		func(frac float64, doneBytes int64) {
			set(domain.ItemDownloading, fmt.Sprintf("Downloading HLS music video (%s)", qualityLabel), func(p *domain.ItemProgress) {
				p.Download = frac
				p.Decrypt = frac * 0.9
				p.DownloadBytes = doneBytes
			})
		},
	)
	r.timings.download += time.Since(dlStart)
	releaseDL()
	if streamErr != nil {
		_ = os.RemoveAll(tmpDir)
		r.output.release()
		if ctx.Err() != nil {
			return true, streamErr
		}
		return false, streamErr
	}

	// Enrichment started concurrently before download; await cover now so
	// MuxInterleavedMP4File reserves exact HeadPadding for in-place WriteTags
	// (avoiding a full 200 MiB–1.5 GiB mdat copy during tagging).
	_, cover, enrichErr := r.awaitEnrich(ctx)
	if enrichErr != nil {
		_ = os.RemoveAll(tmpDir)
		r.output.release()
		return true, enrichErr
	}

	var subTracks []subtitles.Track
	if d.cfg.Download.MusicVideoEmbedSubtitles || len(d.cfg.Download.MusicVideoSubtitleFiles) > 0 {
		subTracks = d.extractMVSubtitles(liveCtx, source.master.Playlist, variant, videoDecPath)
	}

	set(domain.ItemDecrypting, fmt.Sprintf("Muxing HLS music video (%s)", qualityLabel), func(p *domain.ItemProgress) {
		p.Download = 1
		startDecrypt(p)
	})
	muxStart := time.Now()
	muxOpts := ammp4.InterleavedMuxOptions{
		MajorBrand:  "mp42",
		HeadPadding: hlsMuxHeadPadding(d.cfg.Download.EmbedCover, len(cover)),
	}
	if d.cfg.Download.MusicVideoEmbedSubtitles && len(subTracks) > 0 {
		muxOpts.Subtitles = toMP4SubtitleInputs(subTracks)
	}
	if _, err := ammp4.MuxInterleavedMP4File(ctx, videoDecPath, audioDecPath, stagedMP4, muxOpts); err != nil {
		_ = os.RemoveAll(tmpDir)
		r.output.release()
		if ctx.Err() != nil {
			return true, err
		}
		return false, fmt.Errorf("mux interleaved mv: %w", err)
	}
	r.timings.decrypt += time.Since(muxStart)

	set(domain.ItemTagging, "Writing music video metadata", func(p *domain.ItemProgress) {
		p.Decrypt = 1
		markRemuxed(p)
	})
	tagStart := time.Now()
	staged := stagedFile{
		path:       stagedMP4,
		codec:      outCodec,
		quality:    qualityLabel,
		tagCodec:   outCodec,
		tagQuality: qualityLabel,
		isVideo:    true,
	}
	if err := r.media.tag(ctx, staged, r.song, "", cover); err != nil {
		_ = os.RemoveAll(tmpDir)
		r.output.release()
		return true, fmt.Errorf("tag hls mv: %w", err)
	}
	r.timings.tag += time.Since(tagStart)

	commitStart := time.Now()
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		_ = os.RemoveAll(tmpDir)
		r.output.release()
		return true, fmt.Errorf("create output directory: %w", err)
	}
	writtenSize, commitErr := r.media.commit(ctx, staged, outPath)
	r.timings.commit += time.Since(commitStart)
	_ = os.RemoveAll(tmpDir)
	if commitErr != nil {
		r.output.release()
		return true, fmt.Errorf("commit hls mv: %w", commitErr)
	}
	if len(d.cfg.Download.MusicVideoSubtitleFiles) > 0 && len(subTracks) > 0 {
		if err := writeMVSubtitleSidecars(outPath, subTracks, d.cfg.Download.MusicVideoSubtitleFiles); err != nil {
			logging.FromContext(ctx, d.logger).Warn("write MV subtitle sidecars failed", "error", err)
		}
	}

	if ainfo, aerr := probeMP4AudioInfo(outPath); aerr == nil && ainfo.SampleRate > 0 {
		item.SampleRate = ainfo.SampleRate
	}
	if replaceOldPath != "" {
		if r.slot != nil {
			r.replaceOldPath = replaceOldPath
		} else {
			_ = os.Remove(replaceOldPath)
			removeStagedFileParts(replaceOldPath)
		}
	}

	item.OutputPath = domain.AbsolutePath(outPath)
	item.FileSize = writtenSize
	item.Codec = outCodec
	item.CodecFallback = pendingFallback
	item.Status = domain.ItemCompleted
	item.Progress.DownloadBytes = writtenSize
	markTagged(&item.Progress)
	markSaved(&item.Progress)
	r.quality = qualityLabel
	r.lastOutPath = outPath
	if pendingFallback != nil {
		item.StatusMessage = fmt.Sprintf("Music video completed after fallback to %s (%s)", qualityLabel, strings.ToUpper(outCodec))
	} else {
		item.StatusMessage = fmt.Sprintf("Music video completed (%s, %s)", strings.ToUpper(outCodec), qualityLabel)
	}
	d.persistTerminal(ctx, r.reporter, item, func() domain.Event {
		return domain.Event{
			JobID:   r.job.ID,
			ItemID:  item.ID,
			Type:    domain.EventItemCompleted,
			Message: item.StatusMessage,
			Payload: domain.MarshalEventPayload(*item, map[string]any{
				"codec": outCodec, "quality": qualityLabel,
				"drm": drmLabel,
			}),
		}
	})
	d.recordMVDownload(liveCtx, r.song.ID, usedDev.Credential, variant)
	r.cover = nil
	r.output.release()
	return true, nil
}

func fetchHLSText(ctx context.Context, hc *http.Client, rawURL string) (string, error) {
	raw, err := mvstream.Fetch(ctx, hc, rawURL, nil)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

// selectMVVideoVariants orders eligible HLS video variants and enforces strict
// user policy constraints that upstream ranking alone only deprioritizes:
//   - "sdr" strictly excludes HDR and Dolby Vision variants.
//   - 2160p (4K) variants must use HEVC (hvc1/hev1/dvh1/dvhe).
func selectMVVideoVariants(variants []hls.VideoVariant, cfg config.DownloadConfig, caps drm.Capabilities) ([]hls.VideoVariant, error) {
	return selectMVVideoVariantsWithFairPlay(variants, cfg, caps, false)
}

func selectMVVideoVariantsWithFairPlay(variants []hls.VideoVariant, cfg config.DownloadConfig, caps drm.Capabilities, allowFairPlay bool) ([]hls.VideoVariant, error) {
	codecPolicy := hls.VideoCodecPolicy(cfg.MusicVideoCodec)
	qNorm := strings.ToLower(strings.TrimSpace(cfg.MusicVideoQuality))
	if caps.Can4K && (qNorm == "" || qNorm == "best" || qNorm == "4k" || qNorm == "2160p") {
		codecPolicy = hls.VideoCodecHEVC
	}
	ordered, err := hls.OrderMVVideoVariants(variants, hls.MVSelectOptions{
		Quality:              cfg.MusicVideoQuality,
		Codec:                codecPolicy,
		DynamicRange:         hls.VideoDynamicRange(cfg.MusicVideoDynamicRange),
		Allow4K:              caps.Can4K,
		AllowFairPlay:        allowFairPlay,
		AllowPlayReadySL2000: caps.HasPlayReady,
		AllowWidevineL3:      caps.HasWidevine,
		AllowPlayReadySL3000: caps.CanPlayReady4K,
		AllowWidevineL1:      caps.CanWidevine4K,
	})
	if err != nil {
		return nil, err
	}
	sdrOnly := strings.EqualFold(strings.TrimSpace(cfg.MusicVideoDynamicRange), string(hls.VideoRangeSDR))
	filtered := make([]hls.VideoVariant, 0, len(ordered))
	for _, v := range ordered {
		if sdrOnly && !v.IsSDR() {
			continue
		}
		if v.EffectiveHeight() >= 2160 && !v.IsHEVC() {
			continue
		}
		filtered = append(filtered, v)
	}
	if len(filtered) == 0 {
		return nil, hls.ErrNoVariants
	}
	return filtered, nil
}

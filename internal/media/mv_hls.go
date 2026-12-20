package media

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	amcore "github.com/SyngUp/amcore-hiro-go"
	"github.com/SyngUp/amcore-hiro-go/hls"
	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"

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
	if d == nil || d.drmLive == nil {
		return nil, false
	}
	fp, ok := d.drmLive.(fairPlayMVKeyProvider)
	if !ok || !d.drmLive.HasReadyAccount() {
		return nil, false
	}
	return fp, true
}

func (d *Downloader) builtInFairPlayAvailable() bool {
	_, ok := d.fairPlayProvider()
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

	hc := d.hlsHTTPClient()
	master, ordered, err := d.mvMaster(ctx, adamID, cfg, caps, allowFairPlay, nil)
	if err != nil {
		return nil, err
	}

	var lastErr error
	for _, variant := range ordered {
		pair, err := d.mvRenditions(ctx, adamID, master, variant, devs, cfg.MusicVideoAudio, "", nil)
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
		if err := downloadAndDecryptHLSStream(ctx, hc, variant.URI, videoPL, videoKey, videoIV, videoDecPath, nil); err != nil {
			lastErr = fmt.Errorf("video track: %w", err)
			continue
		}
		if err := downloadAndDecryptHLSStream(ctx, hc, audioRend.URI, audioPL, audioKey, audioIV, audioDecPath, nil); err != nil {
			lastErr = fmt.Errorf("audio track: %w", err)
			continue
		}

		muxOpts := ammp4.InterleavedMuxOptions{
			MajorBrand:  "mp42",
			HeadPadding: 32 << 10,
		}
		if _, err := ammp4.MuxInterleavedMP4File(ctx, videoDecPath, audioDecPath, outPath, muxOpts); err != nil {
			return nil, fmt.Errorf("media: mux interleaved mv: %w", err)
		}
		if tags != nil {
			if err := ammp4.WriteTags(ctx, outPath, *tags, ammp4.TagWriteOptions{}); err != nil {
				return nil, fmt.Errorf("media: tag mv: %w", err)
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

// hlsSegmentPrefetch bounds concurrent HLS segment fetches per stream so
// large 4K music videos saturate CDN edges without single-connection
// throttling while keeping peak scratch disk usage small.
const hlsSegmentPrefetch = 4

type hlsSegmentResult struct {
	path string
	size int64
	err  error
}

func downloadAndDecryptHLSStream(
	ctx context.Context,
	hc *http.Client,
	playlistURL string,
	pl hls.EncryptedMediaPlaylist,
	key []byte,
	contentIV []byte,
	dstPath string,
	onProgress func(doneSegs, totalSegs int, totalBytes int64),
) error {
	initURL := mvstream.ResourceURL(playlistURL, pl.InitURI)
	initBytes, err := mvstream.Fetch(ctx, hc, initURL, pl.InitRange)
	if err != nil {
		return fmt.Errorf("fetch init segment: %w", err)
	}
	initSeg, _, err := ammp4.ReadInitSegment(bytes.NewReader(initBytes), 0)
	if err != nil {
		return fmt.Errorf("parse init segment: %w", err)
	}
	encInfo := ammp4.InspectInitEncryption(initSeg)

	fetchCtx, cancelFetch := context.WithCancel(ctx)
	defer cancelFetch()

	segDir := filepath.Dir(dstPath)
	segPrefix := filepath.Base(dstPath)
	totalSegs := len(pl.Segments)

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
		var streamedBytes int64 = int64(len(initBytes))
		if totalSegs <= 1 {
			for i, seg := range pl.Segments {
				segURL := mvstream.ResourceURL(playlistURL, seg.URI)
				cw := &countingWriter{w: pw}
				if err := mvstream.Stream(fetchCtx, hc, segURL, seg.ByteRange, cw); err != nil {
					_ = pw.CloseWithError(err)
					return
				}
				streamedBytes += cw.n
				if onProgress != nil {
					onProgress(i+1, totalSegs, streamedBytes)
				}
			}
			return
		}

		// Bounded in-order segment prefetch to disk so memory stays flat
		// while up to hlsSegmentPrefetch segments download in parallel.
		window := make(chan struct{}, hlsSegmentPrefetch)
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
				case window <- struct{}{}:
				case <-fetchCtx.Done():
					return
				}
				workerWG.Add(1)
				go func(idx int, s hls.Segment) {
					defer workerWG.Done()
					segPath := filepath.Join(segDir, fmt.Sprintf("%s.seg%05d.part", segPrefix, idx))
					segURL := mvstream.ResourceURL(playlistURL, s.URI)
					f, ferr := os.Create(segPath)
					if ferr != nil {
						slots[idx] <- hlsSegmentResult{err: ferr}
						return
					}
					cw := &countingWriter{w: f}
					serr := mvstream.Stream(fetchCtx, hc, segURL, s.ByteRange, cw)
					cerr := f.Close()
					if serr != nil {
						_ = os.Remove(segPath)
						slots[idx] <- hlsSegmentResult{err: serr}
						return
					}
					if cerr != nil {
						_ = os.Remove(segPath)
						slots[idx] <- hlsSegmentResult{err: cerr}
						return
					}
					slots[idx] <- hlsSegmentResult{path: segPath, size: cw.n}
				}(i, seg)
			}
		}()

		defer func() {
			cancelFetch()
			// Drain window tokens so any blocked dispatcher exits promptly.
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
							if res.path != "" {
								_ = os.Remove(res.path)
							}
						default:
						}
					}
					return
				case <-window:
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
			<-window
			if res.err != nil {
				_ = pw.CloseWithError(res.err)
				return
			}
			f, oerr := os.Open(res.path)
			if oerr != nil {
				_ = os.Remove(res.path)
				_ = pw.CloseWithError(oerr)
				return
			}
			_, cerr := io.Copy(pw, f)
			_ = f.Close()
			_ = os.Remove(res.path)
			if cerr != nil {
				_ = pw.CloseWithError(cerr)
				return
			}
			streamedBytes += res.size
			if onProgress != nil {
				onProgress(i+1, totalSegs, streamedBytes)
			}
		}
	}()

	outFile, err := os.Create(dstPath)
	if err != nil {
		cancelFetch()
		_ = pr.Close()
		feederWG.Wait()
		return err
	}
	defer outFile.Close()

	var runErr error
	if len(key) == 0 || encInfo.Scheme == "" {
		_, runErr = io.Copy(outFile, pr)
	} else {
		dec, derr := ammp4.NewSampleDecrypterWithIV(encInfo, key, contentIV)
		if derr != nil {
			runErr = derr
		} else {
			keyOf := func(_ int, _ bool) (ammp4.SampleDecrypter, error) {
				return dec, nil
			}
			runErr = ammp4.DecryptStream(ctx, pr, outFile, keyOf, ammp4.StreamOptions{})
		}
	}
	cancelFetch()
	_ = pr.Close()
	feederWG.Wait()
	if runErr != nil {
		return runErr
	}
	return outFile.Sync()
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
	master, ordered, err := d.mvMaster(amcore.WithRegion(ctx, r.target.storefront), r.song.ID, d.cfg.Download, caps, allowFairPlay, nil)
	r.timings.selectStream += time.Since(start)
	if err != nil {
		return hlsVideoSource{}, nil, err
	}
	candidates := make([]musicVideoCandidate, 0, len(ordered))
	for i := range ordered {
		v := &ordered[i]
		candidates = append(candidates, musicVideoCandidate{variant: v, qualityLabel: hlsVideoTierLabel(v.EffectiveHeight())})
	}
	return hlsVideoSource{master, devs}, candidates, nil
}

// tryHLSVariant returns handled on completion, adoption or a terminal error.
// Otherwise the caller continues with the next candidate across both sources.
func (r *trackRun) tryHLSVariant(ctx context.Context, set publishStage, source hlsVideoSource, variant hls.VideoVariant, requestedTier, prevTier string, lastErr error) (handled bool, err error) {
	d, item := r.d, &r.item
	liveCtx := amcore.WithRegion(ctx, r.target.storefront)
	hc := d.hlsHTTPClient()
	tier := hlsVideoTierLabel(variant.EffectiveHeight())
	outCodec := hlsVideoCodecLabel(variant.Codecs)

	pair, err := d.mvRenditions(liveCtx, r.song.ID, source.master, variant, source.devices, d.cfg.Download.MusicVideoAudio, "", nil)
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
	var videoBytes int64
	streamErr := downloadAndDecryptHLSStream(ctx, hc, variant.URI, videoPL, videoKey, videoIV, videoDecPath, func(doneSegs, totalSegs int, totalBytes int64) {
		videoBytes = totalBytes
		frac := 0.0
		if totalSegs > 0 {
			frac = 0.90 * float64(doneSegs) / float64(totalSegs)
		}
		set(domain.ItemDownloading, fmt.Sprintf("Downloading HLS music video (%s)", qualityLabel), func(p *domain.ItemProgress) {
			p.Download = frac
			p.DownloadBytes = totalBytes
		})
	})
	if streamErr == nil {
		streamErr = downloadAndDecryptHLSStream(ctx, hc, audioRend.URI, audioPL, audioKey, audioIV, audioDecPath, func(doneSegs, totalSegs int, totalBytes int64) {
			frac := 0.90
			if totalSegs > 0 {
				frac = 0.90 + 0.10*float64(doneSegs)/float64(totalSegs)
			}
			set(domain.ItemDownloading, fmt.Sprintf("Downloading HLS music video (%s)", qualityLabel), func(p *domain.ItemProgress) {
				p.Download = frac
				p.DownloadBytes = videoBytes + totalBytes
			})
		})
	}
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

	set(domain.ItemDecrypting, fmt.Sprintf("Muxing HLS music video (%s)", qualityLabel), func(p *domain.ItemProgress) {
		p.Download = 1
		startDecrypt(p)
	})
	muxStart := time.Now()
	muxOpts := ammp4.InterleavedMuxOptions{
		MajorBrand:  "mp42",
		HeadPadding: 32 << 10,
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

	_, cover, enrichErr := r.awaitEnrich(ctx)
	if enrichErr != nil {
		_ = os.RemoveAll(tmpDir)
		r.output.release()
		return true, enrichErr
	}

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

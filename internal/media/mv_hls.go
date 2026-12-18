package media

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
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
	if d == nil || d.drmStore == nil || d.drmLive == nil {
		return nil, ErrNoDRMCredentials
	}
	devs := d.drmStore.LoadEnabledDevices()
	if len(devs) == 0 {
		return nil, ErrNoDRMCredentials
	}

	creds := make([]drm.Credential, len(devs))
	for i, dev := range devs {
		creds[i] = dev.Credential
	}
	caps := drm.ComputeCapabilities(creds)
	if !caps.HasEnabled {
		return nil, ErrNoDRMCredentials
	}

	vid, err := d.drmLive.WebPlaybackMusicVideo(ctx, adamID)
	if err != nil {
		return nil, fmt.Errorf("media: mv webPlayback %s: %w", adamID, err)
	}
	hc := d.http
	if hc == nil {
		hc = d.drmLive.HTTPClient()
	}
	if hc == nil {
		hc = http.DefaultClient
	}
	masterBody, err := fetchHLSText(ctx, hc, vid.HLSPlaylistURL)
	if err != nil {
		return nil, fmt.Errorf("media: mv master playlist: %w", err)
	}
	master, err := hls.ParseMasterPlaylist(masterBody, vid.HLSPlaylistURL)
	if err != nil {
		return nil, fmt.Errorf("media: parse mv master playlist: %w", err)
	}

	ordered, err := selectMVVideoVariants(master.Variants, cfg, caps)
	if err != nil {
		return nil, fmt.Errorf("media: select mv variant: %w", err)
	}

	var lastErr error
	for _, variant := range ordered {
		videoBody, err := fetchHLSText(ctx, hc, variant.URI)
		if err != nil {
			lastErr = err
			continue
		}
		videoPL, err := hls.ParseEncryptedMediaPlaylist(videoBody, variant.URI)
		if err != nil {
			lastErr = err
			continue
		}

		compat := compatibleDevicesForVariant(devs, variant, videoPL)
		if len(compat) == 0 {
			lastErr = fmt.Errorf("no compatible DRM credential for %dx%d %s", variant.Width, variant.Height, variant.Codecs)
			continue
		}

		var (
			videoKey []byte
			usedDev  drm.LoadedDevice
		)
		for _, dev := range compat {
			k, kerr := drm.AcquireContentKey(ctx, d.drmLive, adamID, videoPL, dev)
			if kerr == nil && len(k) > 0 {
				videoKey = k
				usedDev = dev
				break
			}
			lastErr = kerr
		}
		if len(videoKey) == 0 {
			continue
		}

		audioRend, hasAudio := hls.SelectMVAudioRendition(master, variant, hls.VideoAudioPolicy(cfg.MusicVideoAudio))
		if !hasAudio || strings.TrimSpace(audioRend.URI) == "" {
			lastErr = errors.New("media: mv master playlist has no audio rendition")
			continue
		}
		audioBody, err := fetchHLSText(ctx, hc, audioRend.URI)
		if err != nil {
			lastErr = err
			continue
		}
		audioPL, err := hls.ParseEncryptedMediaPlaylist(audioBody, audioRend.URI)
		if err != nil {
			lastErr = err
			continue
		}
		audioKey, err := acquireAudioKey(ctx, d.drmLive, adamID, audioPL, usedDev, devs)
		if err != nil {
			lastErr = err
			continue
		}

		tmpDir, err := os.MkdirTemp(filepath.Dir(outPath), ".amdl-mv-*")
		if err != nil {
			return nil, fmt.Errorf("media: create mv temp dir: %w", err)
		}
		defer os.RemoveAll(tmpDir)

		videoDecPath := filepath.Join(tmpDir, "video.mp4")
		audioDecPath := filepath.Join(tmpDir, "audio.mp4")
		if err := downloadAndDecryptHLSStream(ctx, hc, variant.URI, videoPL, videoKey, videoDecPath, nil); err != nil {
			lastErr = fmt.Errorf("video track: %w", err)
			continue
		}
		if err := downloadAndDecryptHLSStream(ctx, hc, audioRend.URI, audioPL, audioKey, audioDecPath, nil); err != nil {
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

		return &HLSMusicVideoResult{
			Width:        variant.Width,
			Height:       variant.Height,
			FrameRate:    variant.FrameRate,
			VideoCodec:   variant.Codecs,
			VideoRange:   variant.VideoRange,
			AudioCodec:   audioRend.GroupID,
			CredentialID: usedDev.Credential.ID,
			DRMKind:      usedDev.Credential.Kind,
		}, nil
	}

	if lastErr == nil {
		lastErr = errors.New("no playable HLS music video variant succeeded")
	}
	return nil, fmt.Errorf("media: hls mv %s: %w", adamID, lastErr)
}

func compatibleDevicesForVariant(devs []drm.LoadedDevice, v hls.VideoVariant, pl hls.EncryptedMediaPlaylist) []drm.LoadedDevice {
	needHW := v.RequiresHardwareDRM()
	out := make([]drm.LoadedDevice, 0, len(devs))
	for _, dev := range devs {
		switch dev.Credential.Kind {
		case drm.KindPlayReady:
			if _, ok := pl.KeyFor(hls.PlayReadyKeyFormat); !ok {
				continue
			}
			if needHW {
				if dev.Credential.MaxQuality != drm.Quality2160p {
					continue
				}
				if !v.AllowsPlayReadySL3000() && v.AllowsWidevineHardware() {
					continue
				}
			}
			out = append(out, dev)
		case drm.KindWidevine:
			if _, ok := pl.KeyFor(hls.WidevineKeyFormat); !ok {
				continue
			}
			if needHW {
				if dev.Credential.MaxQuality != drm.Quality2160p {
					continue
				}
				if !v.AllowsWidevineHardware() && v.AllowsPlayReadySL3000() {
					continue
				}
			}
			out = append(out, dev)
		}
	}
	return out
}

func acquireAudioKey(
	ctx context.Context,
	live drm.LiveProvider,
	adamID string,
	pl hls.EncryptedMediaPlaylist,
	preferred drm.LoadedDevice,
	all []drm.LoadedDevice,
) ([]byte, error) {
	if len(pl.Keys) == 0 {
		return nil, nil
	}
	tryOrder := make([]drm.LoadedDevice, 0, len(all)+1)
	tryOrder = append(tryOrder, preferred)
	for _, d := range all {
		if d.Credential.ID != preferred.Credential.ID {
			tryOrder = append(tryOrder, d)
		}
	}
	var lastErr error
	for _, dev := range tryOrder {
		k, err := drm.AcquireContentKey(ctx, live, adamID, pl, dev)
		if err == nil && len(k) > 0 {
			return k, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = errors.New("no compatible DRM credential for audio rendition")
	}
	return nil, lastErr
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
	dstPath string,
	onProgress func(doneSegs, totalSegs int, totalBytes int64),
) error {
	initURL := inheritPlaylistQuery(playlistURL, pl.InitURI)
	initBytes, err := fetchHLSResource(ctx, hc, initURL, pl.InitRange)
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
				segURL := inheritPlaylistQuery(playlistURL, seg.URI)
				cw := &countingWriter{w: pw}
				if err := streamHLSResource(fetchCtx, hc, segURL, seg.ByteRange, cw); err != nil {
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
					segURL := inheritPlaylistQuery(playlistURL, s.URI)
					f, ferr := os.Create(segPath)
					if ferr != nil {
						slots[idx] <- hlsSegmentResult{err: ferr}
						return
					}
					cw := &countingWriter{w: f}
					serr := streamHLSResource(fetchCtx, hc, segURL, s.ByteRange, cw)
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
		dec, derr := ammp4.NewSampleDecrypter(encInfo, key)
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

// tryHLSMusicVideo attempts to resolve, decrypt, interleave-mux, tag, and
// atomically commit a music video via HLS + Multi-DRM (PlayReady / Widevine)
// inside the unified trackRun pipeline.
//
// Returns (true, "", nil) when the track completed or adopted an existing file,
// (true, "", err) on a hard/terminal error (context cancel, account fatal, path
// collision), or (false, requestedTier, err) when HLS could not satisfy the
// track and the caller should gracefully fall back to built-in Classic .m4v.
func (r *trackRun) tryHLSMusicVideo(ctx context.Context, set publishStage) (handled bool, requestedTier string, fallbackErr error) {
	d, item := r.d, &r.item
	devs, caps := d.activeDRMDevices()
	if !caps.HasEnabled {
		return false, "", nil
	}

	set(domain.ItemResolving, "Selecting HLS music video stream", nil)
	selectStart := time.Now()
	liveCtx := amcore.WithRegion(ctx, r.target.storefront)
	vid, err := d.drmLive.WebPlaybackMusicVideo(liveCtx, r.song.ID)
	if err != nil {
		r.timings.selectStream += time.Since(selectStart)
		if ctx.Err() != nil || isAccountFatalError(err) {
			return true, "", err
		}
		return false, "", fmt.Errorf("mv webPlayback %s: %w", r.song.ID, err)
	}
	hc := d.hlsHTTPClient()
	masterBody, err := fetchHLSText(ctx, hc, vid.HLSPlaylistURL)
	if err != nil {
		r.timings.selectStream += time.Since(selectStart)
		if ctx.Err() != nil {
			return true, "", err
		}
		return false, "", fmt.Errorf("mv master playlist: %w", err)
	}
	master, err := hls.ParseMasterPlaylist(masterBody, vid.HLSPlaylistURL)
	if err != nil {
		r.timings.selectStream += time.Since(selectStart)
		return false, "", fmt.Errorf("parse mv master playlist: %w", err)
	}

	ordered, err := selectMVVideoVariants(master.Variants, d.cfg.Download, caps)
	r.timings.selectStream += time.Since(selectStart)
	if err != nil || len(ordered) == 0 {
		if err == nil {
			err = errors.New("no eligible HLS music video variants")
		}
		return false, "", err
	}

	requestedTier = hlsVideoTierLabel(ordered[0].EffectiveHeight())
	var lastErr error
	var prevTier string

	for i, variant := range ordered {
		if err := ctx.Err(); err != nil {
			return true, requestedTier, err
		}
		tier := hlsVideoTierLabel(variant.EffectiveHeight())
		outCodec := hlsVideoCodecLabel(variant.Codecs)

		videoBody, err := fetchHLSText(ctx, hc, variant.URI)
		if err != nil {
			if ctx.Err() != nil {
				return true, requestedTier, err
			}
			lastErr = err
			prevTier = tier
			continue
		}
		videoPL, err := hls.ParseEncryptedMediaPlaylist(videoBody, variant.URI)
		if err != nil {
			lastErr = err
			prevTier = tier
			continue
		}
		compat := compatibleDevicesForVariant(devs, variant, videoPL)
		if len(compat) == 0 {
			lastErr = fmt.Errorf("no compatible DRM credential for %dx%d %s", variant.Width, variant.Height, variant.Codecs)
			prevTier = tier
			continue
		}

		var (
			videoKey []byte
			usedDev  drm.LoadedDevice
		)
		for _, dev := range compat {
			k, kerr := drm.AcquireContentKey(liveCtx, d.drmLive, r.song.ID, videoPL, dev)
			if kerr == nil && len(k) > 0 {
				videoKey = k
				usedDev = dev
				break
			}
			if ctx.Err() != nil || isAccountFatalError(kerr) {
				return true, requestedTier, kerr
			}
			lastErr = kerr
		}
		if len(videoKey) == 0 {
			prevTier = tier
			continue
		}

		audioRend, hasAudio := hls.SelectMVAudioRendition(master, variant, hls.VideoAudioPolicy(d.cfg.Download.MusicVideoAudio))
		if !hasAudio || strings.TrimSpace(audioRend.URI) == "" {
			lastErr = errors.New("mv master playlist has no audio rendition")
			prevTier = tier
			continue
		}
		audioBody, err := fetchHLSText(ctx, hc, audioRend.URI)
		if err != nil {
			if ctx.Err() != nil {
				return true, requestedTier, err
			}
			lastErr = err
			prevTier = tier
			continue
		}
		audioPL, err := hls.ParseEncryptedMediaPlaylist(audioBody, audioRend.URI)
		if err != nil {
			lastErr = err
			prevTier = tier
			continue
		}
		audioKey, err := acquireAudioKey(liveCtx, d.drmLive, r.song.ID, audioPL, usedDev, devs)
		if err != nil {
			if ctx.Err() != nil || isAccountFatalError(err) {
				return true, requestedTier, err
			}
			lastErr = err
			prevTier = tier
			continue
		}

		qualityLabel := hlsMusicVideoQualityLabel(variant, audioRend)
		item.Codec = outCodec
		item.BitDepth, item.SampleRate, item.Bitrate = 0, 0, variant.Bandwidth
		item.ALACDamage = nil
		item.CodecFallback = nil
		item.Progress.ResetForAttempt()

		var pendingFallback *domain.CodecFallback
		if i > 0 && tier != requestedTier {
			reason := codecFailureReason(lastErr)
			pendingFallback = domain.NewCodecFallback(requestedTier, tier, reason)
			fromLabel := firstNonEmpty(prevTier, requestedTier)
			logging.FromContext(ctx, d.logger).Debug("hls music video quality fallback",
				"job_id", r.job.ID, "item_id", item.ID, "adam_id", item.AdamID,
				"from_quality", fromLabel, "to_quality", tier, "reason", reason)
			item.StatusMessage = fmt.Sprintf("Video quality %s failed; falling back to %s", fromLabel, tier)
			_ = r.reporter.UpdateItem(ctx, item)
			_ = r.reporter.Event(ctx, domain.Event{
				JobID:   r.job.ID,
				ItemID:  item.ID,
				Type:    domain.EventCodecFallback,
				Phase:   tier,
				Message: item.StatusMessage,
				Payload: domain.MarshalEventPayload(*item, map[string]any{
					"from_codec": fromLabel, "to_codec": tier, "requested_codec": requestedTier,
					"reason": reason, "is_downgrade": pendingFallback != nil && pendingFallback.IsDowngrade,
				}),
			})
		}

		d.setItemQuality(ctx, r.reporter, item, 0, 0, variant.Bandwidth)
		_ = r.reporter.Event(ctx, domain.Event{
			JobID:  r.job.ID,
			ItemID: item.ID,
			Type:   domain.EventCodecSelected,
			Phase:  tier,
			Payload: domain.MarshalEventPayload(*item, map[string]any{
				"codec_id": variant.Codecs, "bitrate": variant.Bandwidth,
				"quality": qualityLabel, "drm": string(usedDev.Credential.Kind),
			}),
		})

		outPath, perr := r.resolveVideoOutputPathWithExt(ctx, outCodec, tier, ".mp4")
		if perr != nil {
			return true, requestedTier, perr
		}
		skipped, cerr := r.claimOutput(ctx, outPath, qualityLabel)
		if cerr != nil {
			r.output.release()
			if ctx.Err() != nil || errors.Is(cerr, db.ErrPathTaken) {
				return true, requestedTier, cerr
			}
			lastErr = cerr
			prevTier = tier
			continue
		}
		if skipped {
			r.output.release()
			return true, requestedTier, nil
		}
		r.startEnrich(ctx)

		replaceOldPath := ""
		if r.target.replace && r.target.fixedPath != "" && filepath.Clean(r.target.fixedPath) != filepath.Clean(outPath) {
			replaceOldPath = r.target.fixedPath
		}

		releaseDL, err := d.downloadLimit.Acquire(ctx)
		if err != nil {
			r.output.release()
			return true, requestedTier, err
		}
		dlStart := time.Now()
		tmpBase := d.cfg.Download.TempDir
		if strings.TrimSpace(tmpBase) == "" {
			tmpBase = filepath.Dir(outPath)
		}
		if err := os.MkdirAll(tmpBase, 0o755); err != nil {
			releaseDL()
			r.output.release()
			return true, requestedTier, fmt.Errorf("create mv temp root: %w", err)
		}
		tmpDir, err := os.MkdirTemp(tmpBase, "amdl-mv-hls-*")
		if err != nil {
			releaseDL()
			r.output.release()
			return true, requestedTier, fmt.Errorf("create mv temp dir: %w", err)
		}

		videoDecPath := filepath.Join(tmpDir, "video.mp4")
		audioDecPath := filepath.Join(tmpDir, "audio.mp4")
		stagedMP4 := filepath.Join(tmpDir, "muxed.mp4")

		set(domain.ItemDownloading, fmt.Sprintf("Downloading HLS music video (%s)", qualityLabel), func(p *domain.ItemProgress) {
			markResolved(p)
			startDownload(p)
		})
		var videoBytes int64
		streamErr := downloadAndDecryptHLSStream(ctx, hc, variant.URI, videoPL, videoKey, videoDecPath, func(doneSegs, totalSegs int, totalBytes int64) {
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
			streamErr = downloadAndDecryptHLSStream(ctx, hc, audioRend.URI, audioPL, audioKey, audioDecPath, func(doneSegs, totalSegs int, totalBytes int64) {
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
				return true, requestedTier, streamErr
			}
			lastErr = streamErr
			prevTier = tier
			continue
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
				return true, requestedTier, err
			}
			lastErr = fmt.Errorf("mux interleaved mv: %w", err)
			prevTier = tier
			continue
		}
		r.timings.decrypt += time.Since(muxStart)

		_, cover, enrichErr := r.awaitEnrich(ctx)
		if enrichErr != nil {
			_ = os.RemoveAll(tmpDir)
			r.output.release()
			return true, requestedTier, enrichErr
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
			return true, requestedTier, fmt.Errorf("tag hls mv: %w", err)
		}
		r.timings.tag += time.Since(tagStart)

		commitStart := time.Now()
		if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
			_ = os.RemoveAll(tmpDir)
			r.output.release()
			return true, requestedTier, fmt.Errorf("create output directory: %w", err)
		}
		writtenSize, commitErr := r.media.commit(ctx, staged, outPath)
		r.timings.commit += time.Since(commitStart)
		_ = os.RemoveAll(tmpDir)
		if commitErr != nil {
			r.output.release()
			return true, requestedTier, fmt.Errorf("commit hls mv: %w", commitErr)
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
					"drm": string(usedDev.Credential.Kind),
				}),
			}
		})
		r.cover = nil
		r.output.release()
		return true, requestedTier, nil
	}

	if lastErr == nil {
		lastErr = errors.New("no playable HLS music video variant succeeded")
	}
	return false, requestedTier, lastErr
}

// inheritPlaylistQuery copies the signed query string (such as Apple's CDN
// accessKey) from a variant/rendition playlist URL onto a same-origin init or
// media segment URL when RFC 3986 relative resolution left it without a query.
// Cross-origin URLs are never modified so auth tokens are never leaked.
func inheritPlaylistQuery(playlistURL, resourceURL string) string {
	bu, err := url.Parse(playlistURL)
	if err != nil || bu.RawQuery == "" {
		return resourceURL
	}
	tu, err := url.Parse(resourceURL)
	if err != nil || tu.RawQuery != "" {
		return resourceURL
	}
	if strings.EqualFold(bu.Scheme, tu.Scheme) && strings.EqualFold(bu.Host, tu.Host) {
		tu.RawQuery = bu.RawQuery
		return tu.String()
	}
	return resourceURL
}

func fetchHLSText(ctx context.Context, hc *http.Client, rawURL string) (string, error) {
	raw, err := fetchHLSResource(ctx, hc, rawURL, nil)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func fetchHLSResource(ctx context.Context, hc *http.Client, rawURL string, br *hls.ByteRange) ([]byte, error) {
	var buf bytes.Buffer
	if err := streamHLSResource(ctx, hc, rawURL, br, &buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// selectMVVideoVariants orders eligible HLS video variants and enforces strict
// user policy constraints that upstream ranking alone only deprioritizes:
//   - "sdr" strictly excludes HDR and Dolby Vision variants.
//   - 2160p (4K) variants must use HEVC (hvc1/hev1/dvh1/dvhe).
func selectMVVideoVariants(variants []hls.VideoVariant, cfg config.DownloadConfig, caps drm.Capabilities) ([]hls.VideoVariant, error) {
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

func parseContentRange(raw string) (start, end int64, ok bool) {
	raw = strings.TrimSpace(raw)
	if !strings.HasPrefix(strings.ToLower(raw), "bytes ") {
		return 0, 0, false
	}
	spec := strings.TrimSpace(raw[6:])
	rangePart, _, hasSlash := strings.Cut(spec, "/")
	if !hasSlash {
		return 0, 0, false
	}
	startStr, endStr, hasDash := strings.Cut(strings.TrimSpace(rangePart), "-")
	if !hasDash {
		return 0, 0, false
	}
	s, err1 := strconv.ParseInt(strings.TrimSpace(startStr), 10, 64)
	e, err2 := strconv.ParseInt(strings.TrimSpace(endStr), 10, 64)
	if err1 != nil || err2 != nil || s < 0 || e < s {
		return 0, 0, false
	}
	return s, e, true
}

func streamHLSResource(ctx context.Context, hc *http.Client, rawURL string, br *hls.ByteRange, dst io.Writer) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	isRange := br != nil && br.Length > 0
	if isRange {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", br.Offset, br.Offset+br.Length-1))
	}
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if isRange {
		if resp.StatusCode != http.StatusPartialContent {
			return fmt.Errorf("HTTP %d for Range request %s (want 206 Partial Content)", resp.StatusCode, rawURL)
		}
		wantEnd := br.Offset + br.Length - 1
		gotStart, gotEnd, ok := parseContentRange(resp.Header.Get("Content-Range"))
		if !ok || gotStart != br.Offset || gotEnd != wantEnd {
			return fmt.Errorf("unexpected Content-Range %q fetching %s (want bytes %d-%d/*)", resp.Header.Get("Content-Range"), rawURL, br.Offset, wantEnd)
		}
		if resp.ContentLength >= 0 && resp.ContentLength != br.Length {
			return fmt.Errorf("Content-Length mismatch fetching %s: got %d, want %d", rawURL, resp.ContentLength, br.Length)
		}
		n, err := io.Copy(dst, resp.Body)
		if err != nil {
			return err
		}
		if n != br.Length {
			return fmt.Errorf("incomplete Range read fetching %s: got %d of %d bytes", rawURL, n, br.Length)
		}
		return nil
	}

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d fetching %s", resp.StatusCode, rawURL)
	}
	n, err := io.Copy(dst, resp.Body)
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("empty response (0 bytes) fetching %s", rawURL)
	}
	if resp.ContentLength >= 0 && n != resp.ContentLength {
		return fmt.Errorf("incomplete read fetching %s: got %d of %d bytes", rawURL, n, resp.ContentLength)
	}
	return nil
}

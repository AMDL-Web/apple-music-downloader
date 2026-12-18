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

	"github.com/SyngUp/amcore-hiro-go/hls"
	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"

	"amdl/internal/config"
	"amdl/internal/drm"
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

	codecPolicy := hls.VideoCodecPolicy(cfg.MusicVideoCodec)
	qNorm := strings.ToLower(strings.TrimSpace(cfg.MusicVideoQuality))
	if caps.Can4K && (qNorm == "" || qNorm == "best" || qNorm == "4k" || qNorm == "2160p") {
		codecPolicy = hls.VideoCodecHEVC
	}
	ordered, err := hls.OrderMVVideoVariants(master.Variants, hls.MVSelectOptions{
		Quality:              cfg.MusicVideoQuality,
		Codec:                codecPolicy,
		DynamicRange:         hls.VideoDynamicRange(cfg.MusicVideoDynamicRange),
		Allow4K:              caps.Can4K,
		AllowPlayReadySL3000: caps.CanPlayReady4K,
		AllowWidevineL1:      caps.CanWidevine4K,
	})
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
		if err := downloadAndDecryptHLSStream(ctx, hc, videoPL, videoKey, videoDecPath); err != nil {
			lastErr = fmt.Errorf("video track: %w", err)
			continue
		}
		if err := downloadAndDecryptHLSStream(ctx, hc, audioPL, audioKey, audioDecPath); err != nil {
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

func downloadAndDecryptHLSStream(
	ctx context.Context,
	hc *http.Client,
	pl hls.EncryptedMediaPlaylist,
	key []byte,
	dstPath string,
) error {
	initBytes, err := fetchHLSResource(ctx, hc, pl.InitURI, pl.InitRange)
	if err != nil {
		return fmt.Errorf("fetch init segment: %w", err)
	}
	initSeg, _, err := ammp4.ReadInitSegment(bytes.NewReader(initBytes), 0)
	if err != nil {
		return fmt.Errorf("parse init segment: %w", err)
	}
	encInfo := ammp4.InspectInitEncryption(initSeg)

	pr, pw := io.Pipe()
	go func() {
		defer pw.Close()
		if _, werr := pw.Write(initBytes); werr != nil {
			_ = pw.CloseWithError(werr)
			return
		}
		for _, seg := range pl.Segments {
			if err := streamHLSResource(ctx, hc, seg.URI, seg.ByteRange, pw); err != nil {
				_ = pw.CloseWithError(err)
				return
			}
		}
	}()

	outFile, err := os.Create(dstPath)
	if err != nil {
		_ = pr.Close()
		return err
	}
	defer outFile.Close()

	if len(key) == 0 || encInfo.Scheme == "" {
		_, err = io.Copy(outFile, pr)
		return err
	}
	dec, err := ammp4.NewSampleDecrypter(encInfo, key)
	if err != nil {
		_ = pr.Close()
		return err
	}
	keyOf := func(_ int, _ bool) (ammp4.SampleDecrypter, error) {
		return dec, nil
	}
	if err := ammp4.DecryptStream(ctx, pr, outFile, keyOf, ammp4.StreamOptions{}); err != nil {
		_ = pr.Close()
		return err
	}
	return outFile.Sync()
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

func streamHLSResource(ctx context.Context, hc *http.Client, rawURL string, br *hls.ByteRange, dst io.Writer) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	if br != nil && br.Length > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", br.Offset, br.Offset+br.Length-1))
	}
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		return fmt.Errorf("HTTP %d fetching %s", resp.StatusCode, rawURL)
	}
	_, err = io.Copy(dst, resp.Body)
	return err
}

package media

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	amcore "github.com/SyngUp/amcore-hiro-go"
	"github.com/SyngUp/amcore-hiro-go/hls"

	"amdl/internal/config"
	"amdl/internal/drm"
	"amdl/internal/mvstream"
)

func (d *Downloader) mvMaster(ctx context.Context, id string, cfg config.DownloadConfig, caps drm.Capabilities, allowFairPlay bool, catalog *mvstream.Catalog) (mvstream.MasterData, []hls.VideoVariant, error) {
	if catalog == nil {
		catalog = &mvstream.Catalog{}
	}
	master, err := catalog.Master.Load(ctx, id, func() (mvstream.MasterData, error) {
		vid, err := d.drmLive.WebPlaybackMusicVideo(ctx, id)
		if err != nil {
			return mvstream.MasterData{}, fmt.Errorf("mv webPlayback %s: %w", id, err)
		}
		body, err := fetchHLSText(ctx, d.hlsHTTPClient(), vid.HLSPlaylistURL)
		if err != nil {
			return mvstream.MasterData{}, fmt.Errorf("mv master playlist: %w", err)
		}
		pl, err := hls.ParseMasterPlaylist(body, vid.HLSPlaylistURL)
		if err != nil {
			return mvstream.MasterData{}, fmt.Errorf("parse mv master playlist: %w", err)
		}
		return mvstream.MasterData{
			Playlist:     pl,
			KeyServerURL: vid.KeyServerURL,
			KeyCertURL:   vid.KeyCertURL,
		}, nil
	})
	if err != nil {
		return mvstream.MasterData{}, nil, err
	}
	ordered, err := selectMVVideoVariantsWithFairPlay(master.Playlist.Variants, cfg, caps, allowFairPlay)
	return master, ordered, err
}

type mvPair struct {
	video, audio       hls.EncryptedMediaPlaylist
	videoKey, audioKey []byte
	videoIV, audioIV   []byte
	device             drm.LoadedDevice
	fairPlay           bool
	rendition          hls.MediaRendition
}

// mvRenditions is shared with downloads. A failed variant must not leave a
// video key or device selection behind for the next candidate.
func (d *Downloader) mvRenditions(ctx context.Context, id string, master mvstream.MasterData, v hls.VideoVariant, devices []drm.LoadedDevice, audio string, catalog *mvstream.Catalog) (mvPair, error) {
	fetch := func(uri string) (hls.EncryptedMediaPlaylist, error) {
		body, err := fetchHLSText(ctx, d.hlsHTTPClient(), uri)
		if err != nil {
			return hls.EncryptedMediaPlaylist{}, err
		}
		return hls.ParseEncryptedMediaPlaylist(body, uri)
	}
	r, ok := hls.SelectMVAudioRendition(master.Playlist, v, hls.VideoAudioPolicy(audio))
	if !ok || r.URI == "" {
		return mvPair{}, errors.New("mv master playlist has no audio rendition")
	}
	var p mvPair
	p.rendition = r
	// Only interactive playback overlaps the two small playlist requests.
	// Do not speculate on segments or dispatch extra license requests.
	var audioErr error
	var done chan struct{}
	if catalog != nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		done = make(chan struct{})
		go func() {
			defer close(done)
			p.audio, audioErr = catalog.Audio.Load(ctx, r.URI, func() (hls.EncryptedMediaPlaylist, error) { return fetch(r.URI) })
		}()
		defer func() { cancel(); <-done }()
	}
	var err error
	p.video, err = fetch(v.URI)
	if err != nil {
		return mvPair{}, err
	}
	for _, dev := range compatibleDevicesForVariant(devices, v, p.video) {
		p.videoKey, err = drm.AcquireContentKey(ctx, d.drmLive, id, p.video, dev)
		if err == nil && len(p.videoKey) > 0 {
			p.device = dev
			break
		}
		if ctx.Err() != nil || isAccountFatalError(err) {
			return mvPair{}, err
		}
		if d.drmStore != nil {
			d.drmStore.RecheckAfterRefusal(dev.Credential, err)
		}
	}
	fpOpts := amcore.FairPlayMusicVideoKeyOptions{
		KeyServerURL: master.KeyServerURL,
		KeyCertURL:   master.KeyCertURL,
	}
	var videoFPKeyURI string
	if len(p.videoKey) == 0 {
		if fp, ok := d.fairPlayProvider(); ok && v.AllowsDRM(hls.FairPlayKeyFormat, false) {
			if fpKey, hasFP := p.video.KeyFor(hls.FairPlayKeyFormat); hasFP && strings.TrimSpace(fpKey.URI) != "" {
				km, fpErr := fp.AcquireFairPlayMusicVideoKey(ctx, id, fpKey.URI, fpOpts)
				if fpErr == nil {
					k, iv := fairPlayKeyAndIV(km)
					if len(k) > 0 {
						p.videoKey, p.videoIV = k, iv
						p.fairPlay = true
						videoFPKeyURI = strings.TrimSpace(fpKey.URI)
						err = nil
					} else {
						err = errors.New("fairplay returned empty video key material")
					}
				} else {
					if ctx.Err() != nil || isAccountFatalError(fpErr) {
						return mvPair{}, fpErr
					}
					err = fpErr
				}
			}
		}
	}
	if err != nil {
		return mvPair{}, err
	}
	if len(p.videoKey) == 0 {
		return mvPair{}, fmt.Errorf("no compatible DRM credential for %dx%d %s", v.Width, v.Height, v.Codecs)
	}
	if done != nil {
		<-done
	} else {
		p.audio, audioErr = fetch(r.URI)
	}
	if audioErr != nil {
		return mvPair{}, audioErr
	}
	if p.fairPlay && videoFPKeyURI != "" {
		if afp, ok := p.audio.KeyFor(hls.FairPlayKeyFormat); ok && strings.TrimSpace(afp.URI) == videoFPKeyURI {
			p.audioKey, p.audioIV = p.videoKey, p.videoIV
			return p, nil
		}
	}
	p.audioKey, p.audioIV, err = acquireAudioKey(ctx, d.drmLive, id, p.audio, p.device, devices, fpOpts, p.fairPlay)
	return p, err
}

// CODECS on the chosen video can refer to a different audio group. Only
// advertise the audio codec from a variant carrying the selected group.
func mvCodecs(master *hls.MasterPlaylist, v hls.VideoVariant, audioGroup string) (video, audio string) {
	for tok := range strings.SplitSeq(v.Codecs, ",") {
		tok = strings.TrimSpace(tok)
		c := hls.VideoVariant{Codecs: tok}
		if c.IsAVC() || c.IsHEVC() {
			video = tok
			break
		}
	}
	for _, candidate := range master.Variants {
		if candidate.Audio != audioGroup {
			continue
		}
		for tok := range strings.SplitSeq(candidate.Codecs, ",") {
			tok = strings.TrimSpace(tok)
			family, _, _ := strings.Cut(tok, ".")
			switch family {
			case "mp4a", "ec-3", "ac-3", "alac", "flac":
				return video, tok
			}
		}
	}
	return video, ""
}

// ResolveHLSVideo resolves manifests only. Native and Wasm clients open
// initialization and media segments directly, on demand.
func (d *Downloader) ResolveHLSVideo(ctx context.Context, req mvstream.Request, cfg config.DownloadConfig) (mvstream.Result, error) {
	var caps drm.Capabilities
	if d != nil && d.drmStore != nil && d.drmLive != nil {
		caps = d.drmStore.Snapshot().Capabilities
	}
	allowFairPlay := d.builtInFairPlayAvailable()
	if !caps.HasEnabled && !allowFairPlay {
		return mvstream.Result{QualityLimit: cfg.MusicVideoQuality}, ErrNoDRMCredentials
	}
	if req.AACOnly {
		cfg.MusicVideoAudio = config.MusicVideoAudioAAC
	}
	catalog := mvstream.CatalogFromContext(ctx)
	master, ordered, err := d.mvMaster(ctx, req.VideoID, cfg, caps, allowFairPlay, catalog)
	if err != nil {
		return mvstream.Result{QualityLimit: cfg.MusicVideoQuality}, err
	}
	var available []string
	var candidates []hls.VideoVariant
	seen := make(map[string]bool)
	for _, v := range ordered {
		if req.AVCOnly && !v.IsAVC() {
			continue
		}
		tier := playbackTier(v)
		if !slices.Contains(available, tier) {
			available = append(available, tier)
		}
		// The same video URI is often repeated for several audio groups.
		if !seen[v.URI] && (req.Quality == "best" || req.Quality == tier) {
			candidates = append(candidates, v)
			seen[v.URI] = true
		}
	}
	if req.DiscoverOnly && len(available) > 0 {
		return mvstream.Result{Protocol: "hls", Available: available}, nil
	}
	if len(candidates) == 0 {
		return mvstream.Result{Available: available, QualityLimit: cfg.MusicVideoQuality}, hls.ErrNoVariants
	}
	var devs []drm.LoadedDevice
	if d.drmStore != nil {
		devs = d.drmStore.LoadEnabledDevices()
	}
	var lastErr error = hls.ErrNoVariants
	for _, v := range candidates {
		if err := ctx.Err(); err != nil {
			return mvstream.Result{}, err
		}
		p, err := d.mvRenditions(ctx, req.VideoID, master, v, devs, cfg.MusicVideoAudio, catalog)
		if err != nil {
			if ctx.Err() != nil || isAccountFatalError(err) {
				return mvstream.Result{}, err
			}
			lastErr = err
			continue
		}
		vc, ac := mvCodecs(master.Playlist, v, p.rendition.GroupID)
		if req.AACOnly && !strings.HasPrefix(ac, "mp4a") {
			continue
		}
		video, err := mvstream.NewTrackWithIV(v.URI, vc, p.video, p.videoKey, p.videoIV)
		if err != nil {
			lastErr = err
			continue
		}
		audio, err := mvstream.NewTrackWithIV(p.rendition.URI, ac, p.audio, p.audioKey, p.audioIV)
		if err != nil {
			lastErr = err
			continue
		}
		return mvstream.Result{
			Protocol: "hls", Quality: playbackTier(v), Codec: hlsVideoCodecLabel(vc), QualityLimit: cfg.MusicVideoQuality,
			DurationMS: mvstream.TrackDuration(video).Milliseconds(), Available: available,
			HLS: &mvstream.Plan{Video: video, Audio: audio, Bandwidth: v.Bandwidth},
		}, nil
	}
	return mvstream.Result{Available: available, QualityLimit: cfg.MusicVideoQuality}, lastErr
}

func playbackTier(v hls.VideoVariant) string {
	return hlsVideoTierLabel(max(480, v.EffectiveHeight()))
}

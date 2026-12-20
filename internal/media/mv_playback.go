package media

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/SyngUp/amcore-hiro-go/hls"

	"amdl/internal/config"
	"amdl/internal/drm"
	"amdl/internal/mvstream"
)

func (d *Downloader) mvMaster(ctx context.Context, id string, cfg config.DownloadConfig, caps drm.Capabilities, catalog *mvstream.Catalog) (*hls.MasterPlaylist, []hls.VideoVariant, error) {
	if catalog == nil {
		catalog = &mvstream.Catalog{}
	}
	master, err := catalog.Master.Load(ctx, id, func() (*hls.MasterPlaylist, error) {
		vid, err := d.drmLive.WebPlaybackMusicVideo(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("mv webPlayback %s: %w", id, err)
		}
		body, err := fetchHLSText(ctx, d.hlsHTTPClient(), vid.HLSPlaylistURL)
		if err != nil {
			return nil, fmt.Errorf("mv master playlist: %w", err)
		}
		master, err := hls.ParseMasterPlaylist(body, vid.HLSPlaylistURL)
		if err != nil {
			return nil, fmt.Errorf("parse mv master playlist: %w", err)
		}
		return master, nil
	})
	if err != nil {
		return nil, nil, err
	}
	ordered, err := selectMVVideoVariants(master.Variants, cfg, caps)
	return master, ordered, err
}

type mvPair struct {
	video, audio       hls.EncryptedMediaPlaylist
	videoKey, audioKey []byte
	device             drm.LoadedDevice
	rendition          hls.MediaRendition
}

// mvRenditions is shared with downloads. A failed variant must not leave a
// video key or device selection behind for the next candidate.
func (d *Downloader) mvRenditions(ctx context.Context, id string, master *hls.MasterPlaylist, v hls.VideoVariant, devices []drm.LoadedDevice, audio string, catalog *mvstream.Catalog) (mvPair, error) {
	fetch := func(uri string) (hls.EncryptedMediaPlaylist, error) {
		body, err := fetchHLSText(ctx, d.hlsHTTPClient(), uri)
		if err != nil {
			return hls.EncryptedMediaPlaylist{}, err
		}
		return hls.ParseEncryptedMediaPlaylist(body, uri)
	}
	r, ok := hls.SelectMVAudioRendition(master, v, hls.VideoAudioPolicy(audio))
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
		d.drmStore.RecheckAfterRefusal(dev.Credential, err)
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
	p.audioKey, err = acquireAudioKey(ctx, d.drmLive, id, p.audio, p.device, devices)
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
	if !caps.HasEnabled {
		return mvstream.Result{QualityLimit: cfg.MusicVideoQuality}, ErrNoDRMCredentials
	}
	if req.AACOnly {
		cfg.MusicVideoAudio = config.MusicVideoAudioAAC
	}
	catalog := mvstream.CatalogFromContext(ctx)
	master, ordered, err := d.mvMaster(ctx, req.VideoID, cfg, caps, catalog)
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
	devs := d.drmStore.LoadEnabledDevices()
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
		vc, ac := mvCodecs(master, v, p.rendition.GroupID)
		if req.AACOnly && !strings.HasPrefix(ac, "mp4a") {
			continue
		}
		video, err := mvstream.NewTrack(v.URI, vc, p.video, p.videoKey)
		if err != nil {
			lastErr = err
			continue
		}
		audio, err := mvstream.NewTrack(p.rendition.URI, ac, p.audio, p.audioKey)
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

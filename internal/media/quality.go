package media

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"amdl/internal/applemusic"
	"amdl/internal/logging"
	"amdl/internal/wrapper"
	amcore "github.com/SyngUp/amcore-hiro-go"
	amclassic "github.com/SyngUp/amcore-hiro-go/classic"
	"github.com/SyngUp/amcore-hiro-go/hls"
	"github.com/SyngUp/amcore-hiro-go/playback"
)

// QualityRequest asks which qualities the tracks behind URL are offered in.
type QualityRequest struct {
	URL string `json:"url"`
}

// QualitySong identifies one track of a quality query.
type QualitySong struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Artist    string `json:"artist"`
	Album     string `json:"album"`
	HasLyrics bool   `json:"has_lyrics"`
}

// QualityOption is one codec of a track and whether it is offered.
type QualityOption struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	Available   bool   `json:"available"`
	Codec       string `json:"codec,omitempty"`
	CodecID     string `json:"codec_id,omitempty"`
	Channels    int    `json:"channels,omitempty"`
	BitDepth    int    `json:"bit_depth,omitempty"`
	SampleRate  int    `json:"sample_rate,omitempty"`
	Bitrate     int    `json:"bitrate,omitempty"`
	Resolution  string `json:"resolution,omitempty"`
	FileSize    int64  `json:"file_size,omitempty"`
	Description string `json:"description,omitempty"`
}

// QualityResult answers a QualityRequest, one QualityTrack per track.
type QualityResult struct {
	Input      string         `json:"input"`
	Storefront string         `json:"storefront"`
	Type       string         `json:"type"`
	AdamID     string         `json:"adam_id"`
	Tracks     []QualityTrack `json:"tracks"`
}

// QualityTrack lists one track's quality options.
type QualityTrack struct {
	Song      QualitySong     `json:"song"`
	Qualities []QualityOption `json:"qualities"`
}

// QualityService answers quality queries from HLS and Classic assets, without
// downloading media.
type QualityService struct {
	downloader *Downloader
}

// NewQualityService answers quality queries with downloader's catalog,
// wrapper and request gate.
func NewQualityService(downloader *Downloader) *QualityService {
	return &QualityService{downloader: downloader}
}

// QueryQuality resolves req.URL into tracks and reports every enhanced codec
// each one is offered in. One track's failure fails the query.
func (s *QualityService) QueryQuality(ctx context.Context, req QualityRequest) (QualityResult, error) {
	if s.downloader == nil {
		return QualityResult{}, fmt.Errorf("quality downloader is not configured")
	}
	downloader := s.downloader.withConfig(s.downloader.baseConfig())
	validated, err := downloader.validateRequest(ctx, strings.TrimSpace(req.URL))
	if err != nil {
		return QualityResult{}, err
	}
	parsed := applemusic.ParsedURL{
		Raw: req.URL, Storefront: validated.Storefront, Type: applemusic.URLType(validated.Type), ID: validated.ID,
	}
	if parsed.Type == applemusic.TypeVideo {
		return downloader.queryMusicVideoQuality(ctx, parsed)
	}
	resolved, _, err := retryValue(ctx, downloader.cfg.Download.MaxAttempts, retryBackoff, func(int) (resolvedCollection, error) {
		return downloader.resolveCollection(ctx, parsed, false)
	}, nil)
	if err != nil {
		return QualityResult{}, err
	}
	if len(resolved.Tracks) == 0 {
		return QualityResult{}, fmt.Errorf("no downloadable songs found")
	}

	tracks, err := downloader.queryTrackQualities(ctx, parsed, resolved.Tracks)
	if err != nil {
		return QualityResult{}, err
	}
	return QualityResult{
		Input: req.URL, Storefront: parsed.Storefront, Type: string(parsed.Type), AdamID: parsed.ID, Tracks: tracks,
	}, nil
}

// queryTrackQualities probes every track concurrently. The response fails as a
// whole on one track's error, so the first error cancels the probes still
// running instead of letting each spend its retry budget for nothing.
func (d *Downloader) queryTrackQualities(ctx context.Context, parsed applemusic.ParsedURL, songs []applemusic.Song) ([]QualityTrack, error) {
	tracks := make([]QualityTrack, len(songs))
	metadata := newTrackMetadataResolver(d, parsed.Storefront)
	if parsed.Type != applemusic.TypeSong && len(songs) > 1 {
		metadata.prefetchSongs(ctx, songs, parsed.Type)
	}
	finished := make([]bool, len(songs))
	err := runTrackTasks(ctx, logging.FromContext(ctx, d.logger), len(songs), finished, true, func(trackCtx context.Context, i int) error {
		song, _, err := retryValue(trackCtx, d.cfg.Download.MaxAttempts, retryBackoff, func(int) (applemusic.Song, error) {
			return metadata.song(trackCtx, songs[i], parsed.Type)
		}, nil)
		if err != nil {
			return fmt.Errorf("resolve metadata for song %s: %w", songs[i].ID, err)
		}
		var qualities []QualityOption
		if song.IsMusicVideo() {
			qualities, err = d.queryMusicVideoOptions(trackCtx, parsed.Storefront, &song)
		} else {
			qualities, err = d.querySongQualities(trackCtx, parsed.Storefront, song)
		}
		if err != nil {
			return fmt.Errorf("query quality for song %s: %w", song.ID, err)
		}
		tracks[i] = QualityTrack{Song: qualitySong(song), Qualities: qualities}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return tracks, nil
}

// Share I/O across sequential SDK selections for one track, not across
// attempts: a retry must re-resolve even a previously failed master URL.
func cachedProbeOptions(ctx context.Context, opts playback.EnhancedSelectOptions) playback.EnhancedSelectOptions {
	if device := opts.DeviceManifest; device != nil {
		once := sync.OnceValues(func() (string, error) { return device(ctx) })
		opts.DeviceManifest = func(context.Context) (string, error) { return once() }
	}
	fetch := opts.FetchText
	masters := make(map[string]func() (string, error), 2)
	opts.FetchText = func(ctx context.Context, url string) (string, error) {
		if masters[url] == nil {
			masters[url] = sync.OnceValues(func() (string, error) { return fetch(ctx, url) })
		}
		return masters[url]()
	}
	return opts
}

func probeVariants(ctx context.Context, opts playback.EnhancedSelectOptions) (map[string]hls.AudioVariant, error) {
	opts = cachedProbeOptions(ctx, opts)
	set, err := playback.ResolveEnhancedVariants(ctx, opts)
	if errors.Is(err, playback.ErrNoEnhancedHLS) {
		return nil, nil // Still probe Classic.
	}
	if err != nil {
		return nil, err
	}
	found := make(map[string]hls.AudioVariant)
	limits := hls.SelectOptions{MaxSampleRate: opts.MaxSampleRate, MaxBitDepth: opts.MaxBitDepth, MaxBitRate: opts.MaxBitRate}
	for _, spec := range qualitySpecs {
		if spec.id == "aac-classic" {
			continue
		}
		selected, err := probeVariant(ctx, opts, set, spec.id, limits)
		if errors.Is(err, hls.ErrCodecNotFound) || errors.Is(err, playback.ErrNoEnhancedHLS) {
			continue
		}
		if err != nil {
			return nil, err
		}
		found[spec.id] = selected
	}
	return found, nil
}

func probeVariant(ctx context.Context, opts playback.EnhancedSelectOptions, set *playback.EnhancedVariants, codec string, limits hls.SelectOptions) (hls.AudioVariant, error) {
	v, err := hls.SelectAudioVariant(set.Variants, codec, limits)
	if set.Source == "webplayback" {
		// Legacy HE can succeed after a catalog failure. Resolve AAC against
		// the cached native sources so that failure still reaches retryValue.
		if codec == hls.CodecHE {
			return v, err
		}
		if codec != hls.CodecAAC || opts.EnhancedHLS == "" {
			return hls.AudioVariant{}, hls.ErrCodecNotFound
		}
	} else if codec != hls.CodecAAC && codec != hls.CodecHE {
		return v, err
	}
	// A device inventory chosen for Hi-Res ALAC is not necessarily the
	// preferred AAC source. Ask the download resolver for that codec, or
	// for a missing AAC/HE rendition, without fetching media playlists.
	if err == nil && (set.Source == "catalog" || opts.EnhancedHLS == "") {
		return v, nil
	}
	opts.Codec = codec
	if codec == hls.CodecAAC {
		opts.WebPlaybackFallback = nil
	}
	source, err := playback.ResolveEnhancedVariants(ctx, opts)
	if err != nil {
		return hls.AudioVariant{}, err
	}
	return hls.SelectAudioVariant(source.Variants, codec, limits)
}

func (d *Downloader) querySongQualities(ctx context.Context, storefront string, song applemusic.Song) ([]QualityOption, error) {
	opts := d.enhancedOptions(storefront, song, "")
	variants, _, err := retryValue(ctx, d.cfg.Download.MaxAttempts, retryBackoff, func(int) (map[string]hls.AudioVariant, error) {
		return probeVariants(ctx, opts)
	}, nil)
	if err != nil {
		return nil, err
	}
	qualities := make([]QualityOption, 0, len(qualitySpecs))
	for _, spec := range qualitySpecs {
		option := QualityOption{ID: spec.id, Label: spec.label, Codec: spec.codec}
		if spec.id == "aac-classic" {
			classicOpt, cerr := d.probeClassicQuality(ctx, storefront, song, option, spec.channels)
			if cerr != nil {
				return nil, cerr
			}
			qualities = append(qualities, classicOpt)
			continue
		}
		selected, ok := variants[spec.id]
		if !ok {
			qualities = append(qualities, option)
			continue
		}
		option.Available = true
		option.CodecID = selected.Audio
		option.Channels = spec.channels
		option.BitDepth = selected.BitDepth
		option.SampleRate = selected.SampleRate
		option.Bitrate = selected.Bandwidth
		option.Description = qualityDescription(option)
		qualities = append(qualities, option)
	}
	return qualities, nil
}

func (d *Downloader) probeClassicQuality(ctx context.Context, storefront string, song applemusic.Song, option QualityOption, channels int) (QualityOption, error) {
	if d.wrapper == nil || d.cfg.Simulate.Enabled {
		return option, nil
	}
	resolver, ok := d.wrapper.(classicDispatchResolver)
	if !ok {
		return option, nil
	}
	disp, err := resolver.ClassicDispatch(amcore.WithRegion(ctx, storefront), song.ID)
	if err != nil {
		if ctx.Err() != nil {
			return option, ctx.Err()
		}
		if !errors.Is(err, amcore.ErrNoClassicAssets) &&
			!errors.Is(err, amcore.ErrRegionalUnavailable) &&
			!errors.Is(err, wrapper.ErrNoToken) &&
			!errors.Is(err, wrapper.ErrUnavailable) &&
			!errors.Is(err, wrapper.ErrAccountNotFound) {
			logging.FromContext(ctx, d.logger).Debug("quality probe classic dispatch unavailable", "song_id", song.ID, "error", err)
		}
		return option, nil
	}
	if disp == nil || len(disp.Assets) == 0 {
		return option, nil
	}
	ordered, err := amclassic.OrderClassicAudioAssets(disp.Assets, 0)
	if err != nil || len(ordered) == 0 {
		return option, nil
	}
	best := ordered[0]
	option.Available = true
	option.CodecID = classicCodecID(best)
	option.Channels = channels
	option.SampleRate = best.SampleRate()
	option.Bitrate = best.BitRate()
	option.Description = qualityDescription(option)
	return option, nil
}

func qualitySong(song applemusic.Song) QualitySong {
	return QualitySong{ID: song.ID, Name: song.Name, Artist: song.ArtistName, Album: song.AlbumName, HasLyrics: song.HasLyrics}
}

type qualitySpec struct {
	id       string
	label    string
	codec    string
	channels int
}

var qualitySpecs = []qualitySpec{
	{id: "aac", label: "AAC", codec: "AAC", channels: 2},
	{id: "aac-classic", label: "AAC Classic", codec: "AAC", channels: 2},
	{id: "he", label: "HE-AAC", codec: "HE-AAC", channels: 2},
	{id: "xhe", label: "xHE-AAC", codec: "xHE-AAC", channels: 2},
	{id: "aac-binaural", label: "AAC Binaural", codec: "AAC", channels: 2},
	{id: "aac-downmix", label: "AAC Downmix", codec: "AAC", channels: 2},
	{id: "he-binaural", label: "HE-AAC Binaural", codec: "HE-AAC", channels: 2},
	{id: "he-downmix", label: "HE-AAC Downmix", codec: "HE-AAC", channels: 2},
	{id: "alac", label: "Lossless", codec: "ALAC", channels: 2},
	{id: "ec3", label: "Dolby Atmos", codec: "E-AC-3", channels: 16},
	{id: "ac3", label: "Dolby Audio", codec: "AC-3", channels: 6},
}

func qualityDescription(option QualityOption) string {
	parts := []string{option.Codec}
	if option.Channels > 0 {
		parts = append(parts, fmt.Sprintf("%d Channel", option.Channels))
	}
	if option.BitDepth > 0 && option.SampleRate > 0 {
		parts = append(parts, fmt.Sprintf("%d-bit/%d kHz", option.BitDepth, option.SampleRate/1000))
	} else if option.Bitrate > 0 {
		parts = append(parts, fmt.Sprintf("%d kbps", option.Bitrate/1000))
	}
	return strings.Join(parts, " | ")
}

type musicVideoQualitySpec struct {
	id    string
	label string
}

var musicVideoQualitySpecs = []musicVideoQualitySpec{
	{id: "1080p", label: "1080p HD"},
	{id: "720p", label: "720p HD"},
	{id: "480p", label: "480p SD"},
	{id: "sd", label: "SD"},
}

func (d *Downloader) queryMusicVideoQuality(ctx context.Context, parsed applemusic.ParsedURL) (QualityResult, error) {
	storefront := parsed.Storefront
	if !d.cfg.Simulate.Enabled && !d.tokens.Serves(storefront) {
		if account, err := d.AccountStorefront(ctx); err == nil && account != "" {
			storefront = account
		}
	}

	song := applemusic.Song{ID: parsed.ID, Kind: applemusic.TypeVideo, Name: parsed.ID}
	if mc, ok := d.catalog.(musicVideoCatalog); ok {
		mv, _, err := retryValue(ctx, d.cfg.Download.MaxAttempts, retryBackoff, func(int) (applemusic.Song, error) {
			return mc.MusicVideo(ctx, storefront, parsed.ID)
		}, nil)
		if err != nil {
			return QualityResult{}, fmt.Errorf("resolve metadata for music video %s: %w", parsed.ID, err)
		}
		mv.Kind = applemusic.TypeVideo
		song = mv
	}

	options, err := d.queryMusicVideoOptions(ctx, storefront, &song)
	if err != nil {
		return QualityResult{}, err
	}

	return QualityResult{
		Input:      parsed.Raw,
		Storefront: storefront,
		Type:       string(parsed.Type),
		AdamID:     parsed.ID,
		Tracks: []QualityTrack{{
			Song:      qualitySong(song),
			Qualities: options,
		}},
	}, nil
}

func (d *Downloader) queryMusicVideoOptions(ctx context.Context, storefront string, song *applemusic.Song) ([]QualityOption, error) {
	type describedAsset struct {
		asset amclassic.ClassicAsset
		desc  amclassic.AssetDescription
	}
	byTier := make(map[string]describedAsset, len(musicVideoQualitySpecs))
	if resolver, ok := d.wrapper.(classicDispatchResolver); ok && d.wrapper != nil {
		disp, _, err := retryValue(ctx, d.cfg.Download.MaxAttempts, retryBackoff, func(int) (*amcore.ClassicDispatch, error) {
			return resolver.ClassicDispatch(amcore.WithRegion(ctx, storefront), song.ID)
		}, nil)
		if err != nil && !errors.Is(err, amcore.ErrNoClassicAssets) && !errors.Is(err, wrapper.ErrUnavailable) && !errors.Is(err, wrapper.ErrNoToken) {
			return nil, fmt.Errorf("dispatch music video %s: %w", song.ID, err)
		}
		if disp != nil {
			for _, asset := range disp.Assets {
				if !asset.IsVideo() || strings.TrimSpace(asset.URL) == "" || len(asset.Sinfs) == 0 {
					continue
				}
				desc := amclassic.DescribeClassicAsset(asset)
				tier := desc.QualityTier
				if tier == "" {
					tier = musicVideoQualityLabel(asset.Flavor)
				}
				if prev, exists := byTier[tier]; !exists || desc.FileSize > prev.desc.FileSize {
					byTier[tier] = describedAsset{asset: asset, desc: desc}
				}
				*song = enrichMusicVideoFromAsset(*song, disp.Title, asset)
			}
		}
	}

	options := make([]QualityOption, 0, len(musicVideoQualitySpecs))
	for _, spec := range musicVideoQualitySpecs {
		opt := QualityOption{
			ID:    spec.id,
			Label: spec.label,
		}
		if entry, ok := byTier[spec.id]; ok {
			desc := entry.desc
			opt.Available = true
			opt.CodecID = classicCodecID(entry.asset)
			opt.Resolution = desc.Resolution
			opt.FileSize = desc.FileSize
			opt.SampleRate = entry.asset.SampleRate()
			opt.Bitrate = entry.asset.BitRate()
			var parts []string
			if opt.Resolution != "" {
				parts = append(parts, opt.Resolution)
			}
			if opt.Bitrate > 0 {
				parts = append(parts, fmt.Sprintf("%d kbps", opt.Bitrate/1000))
			}
			if desc.FileSize > 0 {
				parts = append(parts, fmt.Sprintf("%.1f MB", float64(desc.FileSize)/(1024*1024)))
			}
			opt.Description = strings.Join(parts, " | ")
		}
		options = append(options, opt)
	}
	return options, nil
}

package media

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"amdl/internal/applemusic"
	"amdl/internal/logging"
	amcore "github.com/SyngUp/amcore-hiro-go"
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

// QualityService answers quality queries from the master playlists, without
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
		qualities, err := d.querySongQualities(trackCtx, parsed.Storefront, song)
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

func (d *Downloader) querySongQualities(ctx context.Context, storefront string, song applemusic.Song) ([]QualityOption, error) {
	variants, _, err := retryValue(ctx, d.cfg.Download.MaxAttempts, retryBackoff, func(int) ([]variant, error) {
		return d.resolveQualityMasterVariants(ctx, storefront, song)
	}, nil)
	if errors.Is(err, applemusic.ErrNoEnhancedHLS) {
		// amp-api lists no Enhanced HLS master for this song: it is offered in
		// none of the enhanced codecs, not a failed query.
		variants, err = nil, nil
	}
	if err != nil {
		return nil, err
	}

	qualities := make([]QualityOption, 0, len(qualitySpecs))
	// The endpoint reports every supported enhanced codec, not only the
	// configured download fallback subset. It inventories the one fetched
	// master playlist with the same selector downloads use, but intentionally
	// stops before fetching any concrete media playlist.
	for _, spec := range qualitySpecs {
		option := QualityOption{ID: spec.id, Label: spec.label, Codec: spec.codec}
		selected, err := selectVariant(variants, spec.id, d.cfg.Download.ALACMaxSampleRate, d.cfg.Download.ALACMaxBitDepth)
		if err != nil {
			var notFound codecNotFoundError
			if errors.As(err, &notFound) {
				qualities = append(qualities, option)
				continue
			}
			return nil, err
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

// resolveQualityMasterVariants fetches the master playlist variants for quality
// inventory, using catalog extendedAssetUrls.enhancedHls directly whenever the
// track does not require a native device manifest (or when enhancedHls already
// satisfies the configured ALAC Hi-Res ceiling) to avoid unnecessary Store
// subPlaybackDispatch traffic during album/playlist quality queries.
func (d *Downloader) resolveQualityMasterVariants(ctx context.Context, storefront string, song applemusic.Song) ([]variant, error) {
	webURL := strings.TrimSpace(song.EnhancedHLS)
	var (
		webVariants []variant
		webErr      error
	)
	if webURL != "" {
		webVariants, webErr = fetchMasterVariants(ctx, d.http, webURL, d.requestGate)
		if !d.wantsDeviceManifest(song, "alac") {
			if webErr == nil {
				return webVariants, nil
			}
			if ctx.Err() != nil || d.wrapper == nil {
				return nil, webErr
			}
		} else if webErr == nil {
			maxRate := d.cfg.Download.ALACMaxSampleRate
			maxBits := d.cfg.Download.ALACMaxBitDepth
			if selected, selErr := selectVariant(webVariants, "alac", maxRate, maxBits); selErr == nil && alacSatisfiesCeiling(selected, maxRate, maxBits) {
				return webVariants, nil
			}
		} else if ctx.Err() != nil {
			return nil, webErr
		}
	}
	masterURL, err := d.resolveEnhancedMaster(ctx, storefront, song)
	if err != nil {
		if errors.Is(err, applemusic.ErrNoEnhancedHLS) {
			if webURL != "" && webErr == nil {
				return webVariants, nil
			}
			if ctx.Err() == nil {
				if wp, ok := d.wrapper.(webPlaybackVariantResolver); ok {
					wpVariants, wpErr := wp.WebPlaybackVariants(amcore.WithAccount(ctx, storefront), song.ID)
					if wpErr != nil {
						return nil, fmt.Errorf("request webPlayback variants: %w", wpErr)
					}
					if len(wpVariants) > 0 {
						out := make([]variant, len(wpVariants))
						for i, v := range wpVariants {
							out[i] = variant{
								URI:        v.URI,
								Audio:      v.Audio,
								Codecs:     v.Codecs,
								Bandwidth:  v.Bandwidth,
								BitDepth:   v.BitDepth,
								SampleRate: v.SampleRate,
							}
						}
						return out, nil
					}
				}
			}
			if webURL != "" && webErr != nil {
				return nil, webErr
			}
		}
		return nil, err
	}
	if masterURL == webURL && webURL != "" {
		if webErr == nil {
			return webVariants, nil
		}
		return nil, webErr
	}
	variants, err := fetchMasterVariants(ctx, d.http, masterURL, d.requestGate)
	if err != nil && d.wrapper != nil {
		// Evict a potentially stale master URL so the next attempt asks afresh.
		d.wrapper.InvalidateM3U8(amcore.WithAccount(ctx, storefront), song.ID)
	}
	return variants, err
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

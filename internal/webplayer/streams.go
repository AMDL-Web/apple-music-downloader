package webplayer

import (
	"context"
	"net/http"

	"github.com/SyngUp/amcore-hiro-go/hls"
	"github.com/SyngUp/amcore-hiro-go/playback"
)

// InventoryPlayableVariants extracts the concrete playable online streams from
// an HLS master playlist's audio variants. Standalone multichannel codecs
// (EC-3 / AC-3) and unsupported codecs (xHE-AAC) are intentionally excluded.
func InventoryPlayableVariants(variants []hls.AudioVariant) []StreamOption {
	if len(variants) == 0 {
		return nil
	}
	var out []StreamOption
	add := func(slot, quality, fallbackCodec string, v hls.AudioVariant) {
		codec := canonicalCodecLabel(v.Codecs, fallbackCodec)
		bitRate := v.BitRate()
		out = append(out, StreamOption{
			Slot:       slot,
			Codec:      codec,
			BitDepth:   v.BitDepth,
			SampleRate: v.SampleRate,
			BitRate:    bitRate,
			Quality:    quality,
			AudioGroup: v.Audio,
		})
	}
	if v, err := hls.SelectAudioVariant(variants, hls.CodecALAC, hls.SelectOptions{
		MaxSampleRate: hiResMaxRate,
		MaxBitDepth:   hiResMaxBits,
	}); err == nil && v.SampleRate > losslessMaxRate {
		add("hires", "hires", "alac", v)
	}
	if v, err := hls.SelectAudioVariant(variants, hls.CodecALAC, hls.SelectOptions{
		MaxSampleRate: losslessMaxRate,
		MaxBitDepth:   hiResMaxBits,
	}); err == nil {
		add("lossless", "lossless", "alac", v)
	}
	if v, err := hls.SelectAudioVariant(variants, hls.CodecAACBinaural, hls.SelectOptions{}); err == nil {
		add("atmos-binaural", "atmos-binaural", "aac", v)
	}
	if v, err := hls.SelectAudioVariant(variants, hls.CodecAACDownmix, hls.SelectOptions{}); err == nil {
		add("atmos-downmix", "atmos-downmix", "aac", v)
	}
	if v, err := hls.SelectAudioVariant(variants, hls.CodecAAC, hls.SelectOptions{}); err == nil {
		if br := v.BitRate(); br == 0 || br > 64000 {
			add("high", "high", "aac", v)
		}
	}
	if v, err := hls.SelectAudioVariant(variants, hls.CodecHE, hls.SelectOptions{}); err == nil {
		add("efficient", "efficient", "aac", v)
	}
	return out
}

// Streams returns the concrete playable online audio streams advertised by
// Apple Music for songID without fetching media playlists or FairPlay keys.
func (s *Service) Streams(ctx context.Context, songID string) ([]StreamOption, error) {
	songID = normalizeSongID(songID)
	if songID == "" {
		return nil, ErrInvalidSongID
	}
	owner, err := s.selectAccount()
	if err != nil {
		return nil, &ResolveError{Category: "account", Status: http.StatusServiceUnavailable, Err: err}
	}
	if owner == nil {
		return nil, &ResolveError{Category: "account", Status: http.StatusForbidden}
	}

	var hints playback.AudioHints
	var hasHints bool
	if s.cfg.Hints != nil {
		hints, hasHints = s.cfg.Hints.Lookup(owner.scope.Storefront, songID)
	}
	enhancedHLS := ""
	hiRes := true
	if hasHints {
		if hints.MasterKnown {
			enhancedHLS = hints.MasterURL
		}
		if hints.TraitsKnown {
			hiRes = hasTrait(hints.Traits, "hi-res-lossless")
		}
	}

	set, err := playback.ResolveEnhancedVariants(ctx, playback.EnhancedSelectOptions{
		SongID:        songID,
		Codec:         "",
		EnhancedHLS:   enhancedHLS,
		HiResLossless: hiRes,
		HTTPClient:    owner.httpClient,
		DeviceManifest: func(callCtx context.Context) (string, error) {
			return owner.account.M3U8(callCtx, songID)
		},
		InvalidateDeviceManifest: func(callCtx context.Context) {
			owner.account.InvalidateM3U8(callCtx, songID)
		},
		WebPlaybackFallback: func(callCtx context.Context) ([]hls.AudioVariant, error) {
			return owner.account.WebPlaybackVariants(callCtx, songID)
		},
	})
	if err != nil {
		return nil, classifyOnlineError(err)
	}
	return InventoryPlayableVariants(set.Variants), nil
}

package webplayer

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"slices"
	"strings"

	amcore "github.com/SyngUp/amcore-hiro-go"
	"github.com/SyngUp/amcore-hiro-go/ampapi"
	amclassic "github.com/SyngUp/amcore-hiro-go/classic"
)

func normalizeVideoQuality(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "best", "highest", "auto":
		return "best"
	case "1080p", "1080", "fhd":
		return "1080p"
	case "720p", "720", "hdmv", "hd":
		return "720p"
	case "480p", "480", "sd", "sdmv":
		return "480p"
	default:
		return "best"
	}
}

func classicVideoQualityTier(flavor string) string {
	switch strings.ToLower(strings.TrimSpace(flavor)) {
	case "1080p":
		return "1080p"
	case "hdmv", "720p":
		return "720p"
	case "480p", "sdmv", "sd":
		return "480p"
	default:
		return strings.ToLower(strings.TrimSpace(flavor))
	}
}

func (s *Service) dispatchClassicVideo(ctx context.Context, videoID string) (*amcore.ClassicDispatch, error) {
	if s.cfg.ClassicDispatch != nil {
		return s.cfg.ClassicDispatch(ctx, videoID)
	}
	if s.cfg.Pool == nil {
		return nil, &ResolveError{Category: "account", Status: http.StatusForbidden}
	}
	return s.cfg.Pool.ClassicDispatch(ctx, videoID)
}

func (s *Service) resolveVideoPreview(ctx context.Context, storefront, videoID string) (string, error) {
	if s.cfg.MusicVideoPreview == nil {
		return "", nil
	}
	u, err := s.cfg.MusicVideoPreview(ctx, storefront, videoID)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(u), nil
}

// ResolveVideo resolves a catalog music video into a direct Apple CDN Classic
// stream (URL + file size + per-track FairPlay Classic AES-128-CBC keys) or an
// official cleartext preview URL. It never relays or serves video bytes.
func (s *Service) ResolveVideo(ctx context.Context, req VideoResolveRequest) (VideoResolveResult, error) {
	videoID := normalizeSongID(req.VideoID)
	if !ampapi.IsCatalogID(videoID) {
		return VideoResolveResult{}, ErrInvalidSongID
	}
	storefront := strings.ToLower(strings.TrimSpace(req.Storefront))
	quality := normalizeVideoQuality(req.Quality)

	tryPreview := func() (VideoResolveResult, bool) {
		previewURL, err := s.resolveVideoPreview(ctx, storefront, videoID)
		if err != nil || previewURL == "" {
			return VideoResolveResult{}, false
		}
		return VideoResolveResult{
			Protocol:   "preview",
			Quality:    "preview",
			MediaURL:   previewURL,
			PreviewURL: previewURL,
		}, true
	}

	if req.Preview {
		previewURL, err := s.resolveVideoPreview(ctx, storefront, videoID)
		if err != nil {
			return VideoResolveResult{}, classifyOnlineError(err)
		}
		if previewURL == "" {
			return VideoResolveResult{}, &ResolveError{Category: "unavailable", Status: http.StatusNotAcceptable}
		}
		return VideoResolveResult{
			Protocol:   "preview",
			Quality:    "preview",
			MediaURL:   previewURL,
			PreviewURL: previewURL,
		}, nil
	}

	dispatchCtx := ctx
	if storefront != "" {
		dispatchCtx = amcore.WithRegion(ctx, storefront)
	}

	disp, err := s.dispatchClassicVideo(dispatchCtx, videoID)
	if err != nil {
		classified := classifyOnlineError(err)
		if errors.Is(err, amcore.ErrNoClassicAssets) {
			classified = &ResolveError{Category: "quality", Status: http.StatusNotAcceptable, Err: err}
		}
		// Only fall back to preview on explicit account/asset unavailability,
		// never masking transient network or rate-limit errors.
		if quality == "best" {
			cat := Category(classified)
			if cat == "account" || cat == "quality" || cat == "unavailable" {
				if res, ok := tryPreview(); ok {
					return res, nil
				}
			}
		}
		return VideoResolveResult{}, classified
	}
	if disp == nil || len(disp.Assets) == 0 {
		if quality == "best" {
			if res, ok := tryPreview(); ok {
				return res, nil
			}
		}
		return VideoResolveResult{}, &ResolveError{Category: "quality", Status: http.StatusNotAcceptable, Err: amcore.ErrNoClassicAssets}
	}

	var videos []amclassic.ClassicAsset
	for _, a := range disp.Assets {
		if a.IsVideo() && strings.TrimSpace(a.URL) != "" && len(a.Sinfs) > 0 {
			videos = append(videos, a)
		}
	}
	if len(videos) == 0 {
		if quality == "best" {
			if res, ok := tryPreview(); ok {
				return res, nil
			}
		}
		return VideoResolveResult{}, &ResolveError{Category: "quality", Status: http.StatusNotAcceptable, Err: amcore.ErrNoClassicAssets}
	}

	ordered, err := amclassic.OrderClassicAssets(videos, quality, true)
	if err != nil || len(ordered) == 0 {
		return VideoResolveResult{}, &ResolveError{Category: "quality", Status: http.StatusNotAcceptable, Err: err}
	}

	// Build available quality list in canonical high-to-low order.
	bestOrder, _ := amclassic.OrderClassicAssets(videos, "best", true)
	available := make([]string, 0, len(bestOrder))
	for _, a := range bestOrder {
		tier := classicVideoQualityTier(a.Flavor)
		if tier != "" && !slices.Contains(available, tier) {
			available = append(available, tier)
		}
	}

	var (
		chosen    amclassic.ClassicAsset
		trackKeys map[string]amclassic.TrackKey
		lastErr   error
	)
	for _, cand := range ordered {
		tk, kerr := disp.DeriveKeys(cand, true)
		if kerr != nil {
			lastErr = kerr
			continue
		}
		if _, hasVideo := tk["video"]; !hasVideo {
			lastErr = errors.New("classic video asset missing video track key")
			continue
		}
		chosen = cand
		trackKeys = tk
		break
	}
	if len(trackKeys) == 0 {
		return VideoResolveResult{}, classifyOnlineError(lastErr)
	}

	keys := make([]VideoTrackKey, 0, len(trackKeys))
	for _, name := range []string{"video", "audio", "subtitle"} {
		tk, ok := trackKeys[name]
		if !ok || len(tk.Key) == 0 || len(tk.IV) == 0 {
			continue
		}
		keys = append(keys, VideoTrackKey{
			Track: name,
			Key:   base64.StdEncoding.EncodeToString(tk.Key),
			IV:    base64.StdEncoding.EncodeToString(tk.IV),
		})
	}

	return VideoResolveResult{
		Protocol:   "classic",
		Flavor:     chosen.Flavor,
		Quality:    classicVideoQualityTier(chosen.Flavor),
		Codec:      "h264",
		DurationMS: int64(chosen.DurationMS()),
		MediaURL:   chosen.URL,
		FileSize:   chosen.FileSize,
		Keys:       keys,
		Available:  available,
	}, nil
}

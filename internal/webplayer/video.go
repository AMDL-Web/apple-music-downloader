package webplayer

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	amcore "github.com/SyngUp/amcore-hiro-go"
	"github.com/SyngUp/amcore-hiro-go/ampapi"
	amclassic "github.com/SyngUp/amcore-hiro-go/classic"

	"amdl/internal/mvstream"
	"amdl/internal/playerrpc"
)

type VideoResolveRequest = playerrpc.VideoResolveRequest
type VideoResolveResult = playerrpc.VideoResolveResult
type VideoTrackKey = playerrpc.VideoClassicKey

// One current title, with a hard (not sliding) deadline for CDN URLs.
// Reapply current device capabilities and user policy on every selection.
type videoCatalog struct {
	mu                     sync.Mutex
	video, region, account string
	expires                time.Time
	current                *mvstream.Catalog
	keys                   *mvstream.KeyCache
}

func (c *videoCatalog) clear() {
	c.mu.Lock()
	c.current = nil
	c.keys = nil
	c.mu.Unlock()
}

func (c *videoCatalog) get(video, region, account string, now time.Time) (*mvstream.Catalog, *mvstream.KeyCache) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.current == nil || c.video != video || c.region != region || c.account != account || !now.Before(c.expires) {
		c.video, c.region, c.account = video, region, account
		c.expires = now.Add(2 * time.Minute)
		c.current = &mvstream.Catalog{}
		c.keys = &mvstream.KeyCache{}
	}
	return c.current, c.keys
}

func normalizeVideoQuality(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "best", "highest", "auto":
		return "best"
	case "2160p", "2160", "4k":
		return "2160p"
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

// ResolveVideo prefers enhanced HLS for capable clients, then Classic.
// A specific 4K request can never be satisfied by a Classic asset.
func (s *Service) ResolveVideo(ctx context.Context, req VideoResolveRequest) (VideoResolveResult, error) {
	videoID := normalizeSongID(req.VideoID)
	if !ampapi.IsCatalogID(videoID) {
		return VideoResolveResult{}, ErrInvalidSongID
	}
	storefront := strings.ToLower(strings.TrimSpace(req.Storefront))
	quality := normalizeVideoQuality(req.Quality)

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
		dispatchCtx = amcore.WithRegion(dispatchCtx, storefront)
	}
	account := strings.TrimSpace(req.Account)
	if s.cfg.Pool != nil {
		if resolved, _ := s.cfg.Pool.LocalPlaybackAccountFor(account, storefront); resolved != "" {
			account = resolved
		}
	}
	if account != "" {
		dispatchCtx = amcore.WithAccount(dispatchCtx, account)
	}

	streamID := strings.TrimSpace(req.StreamID)
	wantClassicFlavor, explicitClassic := strings.CutPrefix(streamID, "classic:")
	explicitHLS := strings.HasPrefix(streamID, "hls:")

	var enhanced VideoResolveResult
	if !explicitClassic && req.Enhanced && s.cfg.EnhancedVideo != nil {
		req.VideoID, req.Account, req.Storefront, req.Quality, req.StreamID = videoID, account, storefront, quality, streamID
		cat, keys := s.video.get(videoID, storefront, account, time.Now())
		hlsCtx := mvstream.WithKeyCache(mvstream.WithCatalog(dispatchCtx, cat), keys)
		res, err := s.cfg.EnhancedVideo(hlsCtx, req)
		enhanced = res
		if ctx.Err() != nil {
			return VideoResolveResult{}, ctx.Err()
		}
		// A sparse HLS ladder is still authoritative for normal playback.
		// During explicit menu discovery (DiscoverOnly), also surface raw
		// Classic assets when available so debugging lists every stream.
		if err == nil {
			if req.DiscoverOnly && (s.cfg.ClassicDispatch != nil || s.cfg.Pool != nil) {
				if cRes, cerr := s.resolveClassicVideo(dispatchCtx, storefront, videoID, "best", "", "", true); cerr == nil && len(cRes.Streams) > 0 {
					res.Streams = append(res.Streams, cRes.Streams...)
				}
			}
			return res, nil
		}
		classified := classifyOnlineError(err)
		switch Category(classified) {
		case "rateLimited", "account":
			return VideoResolveResult{}, classified
		case "network":
			if quality == "2160p" || explicitHLS {
				return VideoResolveResult{}, classified
			}
		}
		if quality == "2160p" || explicitHLS {
			return VideoResolveResult{}, &ResolveError{Category: "quality", Status: http.StatusNotAcceptable, Err: err}
		}
	}
	if !explicitClassic && quality == "2160p" {
		return VideoResolveResult{}, &ResolveError{Category: "quality", Status: http.StatusNotAcceptable}
	}

	res, err := s.resolveClassicVideo(dispatchCtx, storefront, videoID, quality, enhanced.QualityLimit, wantClassicFlavor, req.DiscoverOnly)
	if err == nil && res.Protocol == "classic" {
		if len(enhanced.Available) > 0 {
			// Preserve already discovered HLS choices after explicit fallback.
			var tiers []string
			for _, tier := range videoTiers {
				if slices.Contains(enhanced.Available, tier) || slices.Contains(res.Available, tier) {
					tiers = append(tiers, tier)
				}
			}
			res.Available = tiers
		}
		if len(enhanced.Streams) > 0 {
			res.Streams = append(append([]playerrpc.VideoStreamOption(nil), enhanced.Streams...), res.Streams...)
		}
	}
	return res, err
}

var videoTiers = []string{"2160p", "1080p", "720p", "480p"}

func classicStreamOptions(assets []amclassic.ClassicAsset) []playerrpc.VideoStreamOption {
	out := make([]playerrpc.VideoStreamOption, 0, len(assets))
	seen := make(map[string]bool)
	for _, a := range assets {
		flavor := strings.TrimSpace(a.Flavor)
		key := strings.ToLower(flavor)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		tier := classicVideoQualityTier(flavor)
		parts := []string{"Classic", flavor}
		if tier != "" && !strings.EqualFold(tier, flavor) {
			parts = append(parts, tier)
		}
		parts = append(parts, "avc1")
		if bps := a.BitRate(); bps >= 1_000_000 {
			parts = append(parts, fmt.Sprintf("%.1fM", float64(bps)/1_000_000))
		} else if bps >= 1_000 {
			parts = append(parts, fmt.Sprintf("%dk", bps/1_000))
		}
		out = append(out, playerrpc.VideoStreamOption{
			ID:         "classic:" + key,
			Protocol:   "classic",
			Label:      strings.Join(parts, " · "),
			Quality:    tier,
			VideoCodec: "avc1",
			Bandwidth:  a.BitRate(),
			DRM:        "classic",
		})
	}
	return out
}

func (s *Service) resolveClassicVideo(ctx context.Context, storefront, videoID, quality, limit, wantFlavor string, discoverOnly bool) (VideoResolveResult, error) {
	tryPreview := func() (VideoResolveResult, bool) {
		if discoverOnly {
			return VideoResolveResult{}, false
		}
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

	disp, err := s.dispatchClassicVideo(ctx, videoID)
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
	capRank := slices.Index(videoTiers, normalizeVideoQuality(limit))
	for _, a := range disp.Assets {
		if wantFlavor == "" && !discoverOnly && capRank > 0 && slices.Index(videoTiers, classicVideoQualityTier(a.Flavor)) < capRank {
			continue
		}
		if a.IsVideo() && strings.TrimSpace(a.URL) != "" && len(a.Sinfs) > 0 {
			videos = append(videos, a)
		}
	}
	if len(videos) == 0 {
		if quality == "best" && wantFlavor == "" {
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

	// Build available quality list and raw Classic stream options in canonical high-to-low order.
	bestOrder, _ := amclassic.OrderClassicAssets(videos, "best", true)
	available := make([]string, 0, len(bestOrder))
	for _, a := range bestOrder {
		tier := classicVideoQualityTier(a.Flavor)
		if tier != "" && !slices.Contains(available, tier) {
			available = append(available, tier)
		}
	}
	streams := classicStreamOptions(bestOrder)

	if discoverOnly {
		return VideoResolveResult{Protocol: "classic", Available: available, Streams: streams}, nil
	}
	if wantFlavor != "" {
		ordered = slices.DeleteFunc(bestOrder, func(a amclassic.ClassicAsset) bool {
			return !strings.EqualFold(strings.TrimSpace(a.Flavor), wantFlavor)
		})
		if len(ordered) == 0 {
			return VideoResolveResult{}, &ResolveError{Category: "quality", Status: http.StatusNotAcceptable}
		}
	} else if quality != "best" {
		ordered = slices.DeleteFunc(ordered, func(a amclassic.ClassicAsset) bool { return classicVideoQualityTier(a.Flavor) != quality })
		if len(ordered) == 0 {
			return VideoResolveResult{}, &ResolveError{Category: "quality", Status: http.StatusNotAcceptable}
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
		StreamID:   "classic:" + strings.ToLower(strings.TrimSpace(chosen.Flavor)),
		Codec:      "h264",
		DurationMS: int64(chosen.DurationMS()),
		MediaURL:   chosen.URL,
		FileSize:   chosen.FileSize,
		Keys:       keys,
		Available:  available,
		Streams:    streams,
	}, nil
}

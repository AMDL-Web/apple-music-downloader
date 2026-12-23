package webplayer

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptrace"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	amcore "github.com/SyngUp/amcore-hiro-go"
	"github.com/SyngUp/amcore-hiro-go/ampapi"
	amclassic "github.com/SyngUp/amcore-hiro-go/classic"
	"github.com/SyngUp/amcore-hiro-go/playback"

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

func (c *videoCatalog) get(video, region, account string, now time.Time, refresh bool) (*mvstream.Catalog, *mvstream.KeyCache) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if refresh || c.current == nil || c.video != video || c.region != region || c.account != account || !now.Before(c.expires) {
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

func (s *Service) dispatchClassicVideo(ctx context.Context, owner *playbackOwner, videoID string) (*amcore.ClassicDispatch, error) {
	if s.cfg.ClassicDispatch != nil {
		return s.cfg.ClassicDispatch(ctx, videoID)
	}
	if owner == nil || owner.binding == nil {
		return nil, &ResolveError{Category: "account", Status: http.StatusForbidden}
	}
	return owner.binding.ClassicDispatch(ctx, videoID)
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
	streamID := strings.TrimSpace(req.StreamID)
	wantClassicFlavor, explicitClassic := strings.CutPrefix(streamID, "classic:")
	explicitHLS := strings.HasPrefix(streamID, "hls:")
	started := time.Now()

	var peerIP atomic.Pointer[string]
	tracedCtx := httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GotConn: func(info httptrace.GotConnInfo) {
			if info.Conn != nil && info.Conn.RemoteAddr() != nil {
				host, _, err := net.SplitHostPort(info.Conn.RemoteAddr().String())
				if err == nil && host != "" {
					peerIP.Store(&host)
				}
			}
		},
	})
	lastPeerIP := func() string {
		if p := peerIP.Load(); p != nil {
			return *p
		}
		return ""
	}
	logResolved := func(res VideoResolveResult) {
		if s.cfg.Logger == nil {
			return
		}
		s.cfg.Logger.Debug("player video resolve",
			"video_id", videoID,
			"protocol", res.Protocol,
			"quality", res.Quality,
			"requested_quality", quality,
			"stream_id", res.StreamID,
			"audio_group", res.AudioGroup,
			"codec", res.Codec,
			"duration_ms", time.Since(started).Milliseconds(),
			"peer_ip", lastPeerIP(),
			"enhanced", req.Enhanced,
			"discover_only", req.DiscoverOnly,
			"refresh", req.Refresh,
		)
	}
	logFailed := func(stage string, err error) {
		if s.cfg.Logger == nil || ctx.Err() != nil {
			return
		}
		s.cfg.Logger.Debug("player video resolve failed",
			"video_id", videoID,
			"stage", stage,
			"requested_quality", quality,
			"stream_id", streamID,
			"duration_ms", time.Since(started).Milliseconds(),
			"category", Category(err),
			"status", StatusCode(err),
			"peer_ip", lastPeerIP(),
			"enhanced", req.Enhanced,
			"discover_only", req.DiscoverOnly,
			"refresh", req.Refresh,
			"error", playback.RedactURLs(err),
		)
	}

	if req.Preview {
		previewURL, err := s.resolveVideoPreview(tracedCtx, storefront, videoID)
		if err != nil {
			classified := classifyOnlineError(err)
			logFailed("preview", classified)
			return VideoResolveResult{}, classified
		}
		if previewURL == "" {
			err := &ResolveError{Category: "unavailable", Status: http.StatusNotAcceptable}
			logFailed("preview", err)
			return VideoResolveResult{}, err
		}
		res := VideoResolveResult{
			Protocol:   "preview",
			Quality:    "preview",
			MediaURL:   previewURL,
			PreviewURL: previewURL,
		}
		logResolved(res)
		return res, nil
	}

	dispatchCtx := tracedCtx
	account := strings.TrimSpace(req.Account)
	var owner *playbackOwner
	if s.cfg.Pool != nil {
		selectedOwner, boundSF, err := s.selectVideoAccount(tracedCtx, req.Account, storefront)
		if err != nil {
			classified := &ResolveError{Category: "account", Status: http.StatusServiceUnavailable, Err: err}
			logFailed("account", classified)
			return VideoResolveResult{}, classified
		}
		if selectedOwner == nil {
			if quality == "best" && !explicitHLS && !explicitClassic && !req.DiscoverOnly {
				if previewURL, perr := s.resolveVideoPreview(tracedCtx, storefront, videoID); perr == nil && previewURL != "" {
					res := VideoResolveResult{
						Protocol:       "preview",
						Quality:        "preview",
						FallbackReason: "account",
						MediaURL:       previewURL,
						PreviewURL:     previewURL,
					}
					logResolved(res)
					return res, nil
				}
			}
			classified := &ResolveError{Category: "account", Status: http.StatusForbidden}
			logFailed("account", classified)
			return VideoResolveResult{}, classified
		}
		owner = selectedOwner
		boundCtx, cancel := context.WithCancel(tracedCtx)
		defer cancel()
		defer context.AfterFunc(owner.ctx, cancel)()
		dispatchCtx = boundCtx
		account = owner.binding.Scope().AccountID
		if storefront == "" {
			storefront = boundSF
		}
		if req.Refresh {
			owner.binding.InvalidateM3U8(dispatchCtx, videoID)
			owner.binding.InvalidateWebPlaybackMusicVideo(dispatchCtx, videoID)
		}
	}
	if storefront != "" {
		dispatchCtx = amcore.WithRegion(dispatchCtx, storefront)
	}
	if account != "" && (owner == nil || owner.binding == nil || !owner.binding.IsRemote()) {
		dispatchCtx = amcore.WithAccount(dispatchCtx, account)
	}

	var enhanced VideoResolveResult
	if !explicitClassic && req.Enhanced && s.cfg.EnhancedVideo != nil {
		req.VideoID, req.Account, req.Storefront, req.Quality, req.StreamID = videoID, account, storefront, quality, streamID
		cat, keys := s.video.get(videoID, storefront, account, time.Now(), req.Refresh)
		hlsCtx := mvstream.WithKeyCache(mvstream.WithCatalog(dispatchCtx, cat), keys)
		if owner != nil {
			hlsCtx = mvstream.WithHTTPClient(hlsCtx, owner.httpClient)
			hlsCtx = mvstream.WithLiveProvider(hlsCtx, owner.binding)
		}
		res, err := s.cfg.EnhancedVideo(hlsCtx, req)
		enhanced = res
		if ctx.Err() != nil {
			return VideoResolveResult{}, ctx.Err()
		}
		// A sparse HLS ladder is still authoritative for normal playback.
		// During explicit menu discovery (DiscoverOnly), also surface raw
		// Classic assets when available so debugging lists every stream.
		if err == nil {
			if req.DiscoverOnly && (s.cfg.ClassicDispatch != nil || owner != nil) {
				if cRes, cerr := s.resolveClassicVideo(dispatchCtx, owner, storefront, videoID, "best", "", "", true); cerr == nil && len(cRes.Streams) > 0 {
					res.Streams = append(res.Streams, cRes.Streams...)
				}
			}
			logResolved(res)
			return res, nil
		}
		classified := classifyOnlineError(err)
		switch Category(classified) {
		case "rateLimited", "account":
			logFailed("enhanced", classified)
			return VideoResolveResult{}, classified
		case "network":
			if quality == "2160p" || explicitHLS {
				logFailed("enhanced", classified)
				return VideoResolveResult{}, classified
			}
		}
		if quality == "2160p" || explicitHLS {
			qErr := &ResolveError{Category: "quality", Status: http.StatusNotAcceptable, Err: err}
			logFailed("enhanced", qErr)
			return VideoResolveResult{}, qErr
		}
	}
	if !explicitClassic && quality == "2160p" {
		qErr := &ResolveError{Category: "quality", Status: http.StatusNotAcceptable}
		logFailed("quality", qErr)
		return VideoResolveResult{}, qErr
	}

	res, err := s.resolveClassicVideo(dispatchCtx, owner, storefront, videoID, quality, enhanced.QualityLimit, wantClassicFlavor, req.DiscoverOnly)
	if err != nil {
		logFailed("classic", err)
		return VideoResolveResult{}, err
	}
	if res.Protocol == "classic" {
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
	logResolved(res)
	return res, nil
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

func (s *Service) resolveClassicVideo(ctx context.Context, owner *playbackOwner, storefront, videoID, quality, limit, wantFlavor string, discoverOnly bool) (VideoResolveResult, error) {
	lacksVideoCapability := owner != nil && owner.binding != nil && !owner.binding.SupportsMV() && !owner.binding.CanClassic(ctx)
	tryPreview := func(reason string) (VideoResolveResult, bool) {
		if discoverOnly {
			return VideoResolveResult{}, false
		}
		previewURL, err := s.resolveVideoPreview(ctx, storefront, videoID)
		if err != nil || previewURL == "" {
			return VideoResolveResult{}, false
		}
		return VideoResolveResult{
			Protocol:       "preview",
			Quality:        "preview",
			FallbackReason: reason,
			MediaURL:       previewURL,
			PreviewURL:     previewURL,
		}, true
	}

	disp, err := s.dispatchClassicVideo(ctx, owner, videoID)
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
				reason := "unavailable"
				if cat == "account" || lacksVideoCapability {
					reason = "account"
				}
				if res, ok := tryPreview(reason); ok {
					return res, nil
				}
			}
		}
		return VideoResolveResult{}, classified
	}
	if disp == nil || len(disp.Assets) == 0 {
		if quality == "best" {
			reason := "unavailable"
			if lacksVideoCapability || (owner == nil && s.cfg.ClassicDispatch == nil) {
				reason = "account"
			}
			if res, ok := tryPreview(reason); ok {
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
		if a.IsVideo() && strings.TrimSpace(a.URL) != "" && a.HasKeyMaterial() {
			videos = append(videos, a)
		}
	}
	if len(videos) == 0 {
		if quality == "best" && wantFlavor == "" {
			if res, ok := tryPreview("unavailable"); ok {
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

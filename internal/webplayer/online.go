package webplayer

import (
	"context"
	"encoding/base64"
	"errors"
	"math"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	amcore "github.com/SyngUp/amcore-hiro-go"
	"github.com/SyngUp/amcore-hiro-go/cdnhttp"
	"github.com/SyngUp/amcore-hiro-go/fairplay"
	"github.com/SyngUp/amcore-hiro-go/hls"
	"github.com/SyngUp/amcore-hiro-go/playback"

	"amdl/internal/browsernet"
)

const (
	losslessMaxRate = 48000
	hiResMaxRate    = 192000
	hiResMaxBits    = 24
)

type onlineSource struct {
	sync.Mutex
	owner *playbackOwner
	retry *time.Timer
}

type playbackOwner struct {
	ctx        context.Context
	cancel     context.CancelFunc
	scope      playback.Scope
	account    *amcore.PlaybackAccount
	edge       *cdnhttp.EdgeTransport
	httpClient *http.Client
}

func (s *onlineSource) close() {
	s.Lock()
	defer s.Unlock()
	s.revokeLocked()
}

func (s *onlineSource) revokeLocked() {
	if s.retry != nil {
		s.retry.Stop()
		s.retry = nil
	}
	if old := s.owner; old != nil {
		s.owner = nil
		old.cancel()
		if old.edge != nil {
			old.edge.CloseIdleConnections()
		}
	}
}

func (s *Service) recheckAccount() {
	s.video.clear()
	s.online.Lock()
	defer s.online.Unlock()
	if s.online.owner != nil {
		s.selectionLocked()
	}
}

func (s *Service) selectionLocked() string {
	if s.cfg.Pool == nil {
		return ""
	}
	o := &s.online
	id, retry := s.cfg.Pool.LocalPlaybackAccount()
	if a := o.owner; a != nil && (a.ctx.Err() != nil || a.scope.AccountID != id) {
		o.revokeLocked()
	}
	if o.retry != nil {
		o.retry.Stop()
		o.retry = nil
	}
	if !retry.IsZero() && o.owner != nil {
		o.retry = time.AfterFunc(time.Until(retry), s.recheckAccount)
	}
	return id
}

func (s *Service) selectAccount() (*playbackOwner, error) {
	if s.cfg.Pool == nil {
		return nil, nil
	}
	o := &s.online
	o.Lock()
	defer o.Unlock()
	if err := s.ctx.Err(); err != nil {
		return nil, err
	}
	id := s.selectionLocked()
	if o.owner != nil || id == "" {
		return o.owner, nil
	}
	mgr := s.cfg.Pool.Manager()
	if mgr == nil {
		return nil, nil
	}
	account, err := mgr.BindPlayback(id)
	if err != nil {
		return nil, err
	}
	info, err := account.Info()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(account.Lifetime())
	var edge *cdnhttp.EdgeTransport
	hc := &http.Client{Timeout: 30 * time.Second}
	if ct := browsernet.ControlTransport(8); ct != nil {
		hc.Transport = ct
	} else if s.cfg.NewPlaybackTransport != nil {
		edge = s.cfg.NewPlaybackTransport()
		hc.Transport = edge
	}
	o.owner = &playbackOwner{
		ctx:        ctx,
		cancel:     cancel,
		account:    account,
		edge:       edge,
		httpClient: hc,
		scope:      playback.Scope{AccountID: id, Storefront: info.Region},
	}
	context.AfterFunc(ctx, s.recheckAccount)
	s.selectionLocked()
	if o.owner == nil {
		return nil, errors.New("webplayer: playback account changed")
	}
	return o.owner, nil
}

type qualityCandidate struct {
	quality string
	codec   string
	maxRate int
	maxBits int
}

func hasTrait(traits []string, target string) bool {
	return slices.Contains(traits, target)
}

func qualityCandidates(level, atmos, policy string, hints playback.AudioHints, hasHints bool) ([]qualityCandidate, string) {
	wanted := level
	traitsKnown := hasHints && hints.TraitsKnown
	hasAtmos := hasTrait(hints.Traits, "atmos")
	hasLossless := hasTrait(hints.Traits, "lossless") || hasTrait(hints.Traits, "hi-res-lossless")
	var out []qualityCandidate
	if atmos != "" {
		if atmos == "headphones" {
			wanted = "atmos-binaural"
			if !traitsKnown || hasAtmos || policy == "strict" {
				out = append(out, qualityCandidate{quality: "atmos-binaural", codec: "aac-binaural"})
			}
		} else {
			wanted = "atmos-downmix"
			if !traitsKnown || hasAtmos || policy == "strict" {
				out = append(out, qualityCandidate{quality: "atmos-downmix", codec: "aac-downmix"})
			}
		}
	}
	switch level {
	case "hires", "lossless":
		if !traitsKnown || hasLossless || policy == "strict" {
			maxRate := losslessMaxRate
			if level == "hires" {
				maxRate = hiResMaxRate
			}
			out = append(out, qualityCandidate{
				quality: level,
				codec:   "alac",
				maxRate: maxRate,
				maxBits: hiResMaxBits,
			})
		}
		out = append(out,
			qualityCandidate{quality: "high", codec: "aac"},
			qualityCandidate{quality: "efficient", codec: "he"},
		)
	case "efficient":
		out = append(out,
			qualityCandidate{quality: "efficient", codec: "he"},
			qualityCandidate{quality: "high", codec: "aac"},
		)
	default:
		out = append(out,
			qualityCandidate{quality: "high", codec: "aac"},
			qualityCandidate{quality: "efficient", codec: "he"},
		)
	}
	if policy == "strict" && len(out) > 1 {
		out = out[:1]
	} else if policy == "stable" && (atmos != "" || level == "lossless" || level == "hires") {
		slices.SortStableFunc(out, func(a, b qualityCandidate) int {
			rank := func(c qualityCandidate) int {
				switch c.quality {
				case "high":
					return 0
				case "efficient":
					return 1
				default:
					return 2
				}
			}
			return rank(a) - rank(b)
		})
	}
	return out, wanted
}

func exactSlotCandidate(raw string) (qualityCandidate, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "hires":
		return qualityCandidate{quality: "hires", codec: "alac", maxRate: hiResMaxRate, maxBits: hiResMaxBits}, true
	case "lossless":
		return qualityCandidate{quality: "lossless", codec: "alac", maxRate: losslessMaxRate, maxBits: hiResMaxBits}, true
	case "atmos-binaural":
		return qualityCandidate{quality: "atmos-binaural", codec: "aac-binaural"}, true
	case "atmos-downmix":
		return qualityCandidate{quality: "atmos-downmix", codec: "aac-downmix"}, true
	case "high":
		return qualityCandidate{quality: "high", codec: "aac"}, true
	case "efficient":
		return qualityCandidate{quality: "efficient", codec: "he"}, true
	default:
		return qualityCandidate{}, false
	}
}

func (s *Service) resolveOnline(ctx context.Context, owner *playbackOwner, songID string, req ResolveRequest) (ResolveResult, error) {
	level := normalizeLevel(req.Level)
	atmos := normalizeAtmos(req.Atmos)
	policy := normalizePolicyMode(req.Policy)
	explicitSlot := strings.TrimSpace(req.Slot) != ""

	var hints playback.AudioHints
	var hasHints bool
	if s.cfg.Hints != nil {
		hints, hasHints = s.cfg.Hints.Lookup(owner.scope.Storefront, songID)
	}
	if req.Refresh {
		owner.account.InvalidateM3U8(ctx, songID)
	}

	var candidates []qualityCandidate
	var wanted string
	if explicitSlot {
		c, ok := exactSlotCandidate(req.Slot)
		if !ok {
			return ResolveResult{}, &ResolveError{Category: "quality", Status: http.StatusNotAcceptable, Err: playback.ErrQualityUnavailable}
		}
		candidates = []qualityCandidate{c}
		wanted = c.quality
		policy = "strict"
	} else {
		candidates, wanted = qualityCandidates(level, atmos, policy, hints, hasHints)
	}
	var (
		chosen    *playback.EnhancedSelection
		chosenC   qualityCandidate
		lastErr   error
		sawNotFnd bool
	)
	for _, c := range candidates {
		if ctx.Err() != nil {
			return ResolveResult{}, ctx.Err()
		}
		enhancedHLS := ""
		hiRes := false
		if explicitSlot {
			if hasHints && hints.MasterKnown {
				enhancedHLS = hints.MasterURL
			}
			hiRes = c.quality == "hires"
		} else if policy != "strict" && hasHints {
			if hints.MasterKnown {
				enhancedHLS = hints.MasterURL
			}
			hiRes = hasTrait(hints.Traits, "hi-res-lossless") || !hints.TraitsKnown
		}
		sel, err := playback.SelectEnhancedStream(ctx, playback.EnhancedSelectOptions{
			SongID:        songID,
			Codec:         c.codec,
			EnhancedHLS:   enhancedHLS,
			HiResLossless: hiRes && c.quality == "hires",
			MaxSampleRate: c.maxRate,
			MaxBitDepth:   c.maxBits,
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
			if isCandidateMissingErr(err) {
				sawNotFnd = true
				lastErr = err
				continue
			}
			return ResolveResult{}, classifyOnlineError(err)
		}
		if policy == "strict" && c.quality == "hires" && sel.Variant.SampleRate <= losslessMaxRate {
			sawNotFnd = true
			lastErr = playback.ErrQualityUnavailable
			continue
		}
		chosen = sel
		chosenC = c
		break
	}
	if chosen == nil {
		if sawNotFnd {
			return ResolveResult{}, &ResolveError{Category: "quality", Status: http.StatusNotAcceptable, Err: lastErr}
		}
		return ResolveResult{}, classifyOnlineError(lastErr)
	}

	// Acquire FairPlay AES-128 content keys in parallel for the selected stream.
	keyURIs := chosen.Keys
	if len(keyURIs) == 0 {
		keyURIs = chosen.Media.Keys
	}
	keys, err := fetchFairPlayKeys(ctx, owner.account, songID, keyURIs, req.Refresh)
	if err != nil {
		return ResolveResult{}, classifyOnlineError(err)
	}

	mediaURL := chosen.Media.MediaURI
	var initRange *ByteRange
	if chosen.Media.MapRange != nil && chosen.Media.MapRange.Length > 0 {
		initRange = &ByteRange{
			Offset: chosen.Media.MapRange.Offset,
			Length: chosen.Media.MapRange.Length,
		}
	} else if chosen.Media.HeadLen > 0 {
		initRange = &ByteRange{Offset: 0, Length: int64(chosen.Media.HeadLen)}
	}

	segs := make([]Segment, 0, len(chosen.Media.Segments))
	for _, seg := range chosen.Media.Segments {
		item := Segment{
			DurationMS: int64(math.Round(seg.Duration * 1000)),
			KeyURI:     seg.KeyURI,
		}
		if seg.URI != "" && seg.URI != mediaURL {
			item.URI = seg.URI
		}
		if seg.ByteRange != nil {
			item.Offset = seg.ByteRange.Offset
			item.Length = seg.ByteRange.Length
		}
		segs = append(segs, item)
	}

	codecLabel := canonicalCodecLabel(chosen.Variant.Codecs, chosenC.codec)
	actualQuality := actualQualityLabel(chosenC.quality, codecLabel, chosen.Variant.SampleRate)
	fallbackReason := ""
	if actualQuality != wanted {
		if policy == "stable" {
			fallbackReason = string(playback.FallbackStability)
		} else {
			fallbackReason = string(playback.FallbackUnavailable)
		}
	}
	bitRate := chosen.Variant.Bandwidth
	if br := hls.GroupBitRate(chosen.Variant.Audio); br > 0 {
		bitRate = br
	}

	return ResolveResult{
		ContentType:      "audio/mp4",
		Codec:            codecLabel,
		BitDepth:         chosen.Variant.BitDepth,
		SampleRate:       chosen.Variant.SampleRate,
		BitRate:          bitRate,
		DurationMS:       int64(math.Round(chosen.Media.Duration * 1000)),
		Quality:          actualQuality,
		RequestedQuality: wanted,
		FallbackReason:   fallbackReason,
		MediaURL:         mediaURL,
		InitRange:        initRange,
		Segments:         segs,
		Keys:             keys,
	}, nil
}

func fetchFairPlayKeys(ctx context.Context, account *amcore.PlaybackAccount, songID string, uris []string, refresh bool) ([]KeyMaterial, error) {
	if len(uris) == 0 {
		return nil, nil
	}
	out := make([]KeyMaterial, len(uris))
	errs := make([]error, len(uris))
	var wg sync.WaitGroup
	for i, uri := range uris {
		wg.Add(1)
		go func(idx int, keyURI string) {
			defer wg.Done()
			if refresh {
				account.InvalidateKey(keyURI)
			}
			k, err := fetchSingleKey(ctx, account, songID, keyURI)
			if err != nil {
				errs[idx] = err
				return
			}
			out[idx] = KeyMaterial{
				URI: keyURI,
				Key: base64.StdEncoding.EncodeToString(k.KeyBytes()),
				IV:  base64.StdEncoding.EncodeToString(k.IVBytes()),
			}
		}(i, uri)
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

func fetchSingleKey(ctx context.Context, account *amcore.PlaybackAccount, songID, keyURI string) (*fairplay.Key, error) {
	reqAdam := songID
	if keyURI == hls.PrefetchKey {
		reqAdam = amcore.PrefetchAdamID
	}
	k, err := account.Key(ctx, reqAdam, keyURI)
	if err == nil || reqAdam != amcore.PrefetchAdamID || ctx.Err() != nil {
		return k, err
	}
	return account.Key(ctx, songID, keyURI)
}

func isCandidateMissingErr(err error) bool {
	if err == nil {
		return false
	}
	var notFound *hls.CodecNotFoundError
	return errors.As(err, &notFound) ||
		errors.Is(err, playback.ErrQualityUnavailable) ||
		errors.Is(err, playback.ErrNoEnhancedHLS)
}

func canonicalCodecLabel(variantCodec, fallback string) string {
	c := strings.ToLower(strings.TrimSpace(variantCodec))
	if c == "" {
		c = strings.ToLower(strings.TrimSpace(fallback))
	}
	switch {
	case strings.Contains(c, "alac"):
		return "alac"
	case strings.Contains(c, "ec-3") || c == "ec3":
		return "ec3"
	case strings.Contains(c, "ac-3") || c == "ac3":
		return "ac3"
	default:
		return "aac"
	}
}

func actualQualityLabel(candidateQuality, codec string, sampleRate int) string {
	if codec == "alac" {
		if sampleRate > losslessMaxRate {
			return "hires"
		}
		return "lossless"
	}
	return candidateQuality
}

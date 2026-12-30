package webplayer

import (
	"context"
	"encoding/base64"
	"errors"
	"math"
	"net"
	"net/http"
	"net/http/httptrace"
	"sync"
	"sync/atomic"
	"time"

	amcore "github.com/SyngUp/amcore-hiro-go"
	"github.com/SyngUp/amcore-hiro-go/ampapi"
	"github.com/SyngUp/amcore-hiro-go/cdnhttp"
	"github.com/SyngUp/amcore-hiro-go/fairplay"
	"github.com/SyngUp/amcore-hiro-go/hls"
	"github.com/SyngUp/amcore-hiro-go/playback"
	"github.com/SyngUp/amcore-hiro-go/schedule"

	"amdl/internal/browsernet"
	"amdl/internal/media"
	"amdl/internal/playerrpc"
	"amdl/internal/wrapper"
)

type onlineSource struct {
	sync.Mutex
	owners map[string]*playbackOwner
}

type playbackOwner struct {
	ctx        context.Context
	cancel     context.CancelFunc
	binding    *wrapper.PlaybackBinding
	edge       *cdnhttp.EdgeTransport
	httpClient *http.Client
}

func (s *onlineSource) close() {
	s.Lock()
	defer s.Unlock()
	for id := range s.owners {
		s.revokeOwnerLocked(id)
	}
}

func (s *onlineSource) revokeOwnerLocked(id string) {
	old := s.owners[id]
	if old == nil {
		return
	}
	delete(s.owners, id)
	old.cancel()
	if old.edge != nil {
		old.edge.CloseIdleConnections()
	}
}

func (s *Service) recheckAccount() {
	s.video.clear()
	if s.cfg.Pool == nil {
		return
	}
	o := &s.online
	o.Lock()
	defer o.Unlock()
	for id, owner := range o.owners {
		if owner.ctx.Err() != nil {
			o.revokeOwnerLocked(id)
			continue
		}
		var sel wrapper.PlaybackSelection
		if owner.binding.IsRemote() {
			sel = s.cfg.Pool.SelectPlayback("", owner.binding.Scope().Storefront)
			if !owner.binding.Matches(sel) {
				sel = s.cfg.Pool.SelectVideoPlayback("", owner.binding.Scope().Storefront)
			}
		} else {
			sel = s.cfg.Pool.SelectPlayback(id, "")
		}
		if !owner.binding.Matches(sel) {
			o.revokeOwnerLocked(id)
		}
	}
}

func (s *Service) newOwnerHTTPClient() (*cdnhttp.EdgeTransport, *http.Client) {
	var edge *cdnhttp.EdgeTransport
	hc := &http.Client{Timeout: 30 * time.Second}
	if pt := browsernet.PlaylistRoundTripper(8); pt != nil {
		hc.Transport = pt
		hc.CheckRedirect = media.CheckPlaybackRedirect(true)
	} else if s.cfg.NewPlaybackTransport != nil {
		edge = s.cfg.NewPlaybackTransport()
		if edge != nil {
			hc.Transport = edge
			hc.CheckRedirect = media.CheckPlaybackRedirect(true)
		} else {
			hc = media.NewDefaultPlaybackHTTPClient(30 * time.Second)
		}
	} else {
		hc.CheckRedirect = media.CheckPlaybackRedirect(false)
	}
	return edge, hc
}

func (s *Service) selectAccount(ctx context.Context, account, storefront string) (*playbackOwner, string, error) {
	return s.selectAccountFor(ctx, account, storefront, false)
}

func (s *Service) selectVideoAccount(ctx context.Context, account, storefront string) (*playbackOwner, string, error) {
	return s.selectAccountFor(ctx, account, storefront, true)
}

func (s *Service) selectAccountFor(ctx context.Context, account, storefront string, video bool) (*playbackOwner, string, error) {
	if s.cfg.Pool == nil {
		return nil, "", nil
	}
	s.cfg.Pool.PreparePlayback(ctx, account, storefront)

	o := &s.online
	o.Lock()
	defer o.Unlock()
	if err := s.ctx.Err(); err != nil {
		return nil, "", err
	}
	pick := s.cfg.Pool.SelectPlayback
	if video {
		pick = s.cfg.Pool.SelectVideoPlayback
	}
	sel := pick(account, storefront)
	if !sel.Valid() {
		return nil, "", nil
	}
	if owner := o.owners[sel.AccountID]; owner != nil {
		if owner.ctx.Err() == nil && owner.binding.Matches(sel) {
			return owner, sel.Storefront, nil
		}
		o.revokeOwnerLocked(sel.AccountID)
	}
	bound, err := s.cfg.Pool.BindSelection(sel)
	if err != nil || bound == nil {
		return nil, "", err
	}
	ownerCtx, cancel := context.WithCancel(bound.Lifetime())
	edge, hc := s.newOwnerHTTPClient()
	owner := &playbackOwner{
		ctx:        ownerCtx,
		cancel:     cancel,
		binding:    bound,
		edge:       edge,
		httpClient: hc,
	}
	if o.owners == nil {
		o.owners = map[string]*playbackOwner{}
	}
	o.owners[sel.AccountID] = owner
	context.AfterFunc(ownerCtx, s.recheckAccount)
	if cur := pick(account, storefront); !bound.Matches(cur) || owner.ctx.Err() != nil {
		o.revokeOwnerLocked(sel.AccountID)
		return nil, "", errors.New("webplayer: playback account changed")
	}
	return owner, sel.Storefront, nil
}

func (s *Service) audioHints(storefront, songID string) playback.AudioHints {
	if s.cfg.Hints == nil {
		return playback.AudioHints{}
	}
	hints, _ := s.cfg.Hints.Lookup(storefront, songID)
	return hints
}

func streamRequest(req playerrpc.ResolveRequest) playback.StreamRequest {
	return playback.StreamRequest{
		Level: req.Level, Atmos: req.Atmos, Mode: normalizePolicyMode(req.Policy), Slot: req.Slot,
	}
}

func (s *Service) resolveUploadOnline(ctx context.Context, owner *playbackOwner, songID string, req playerrpc.ResolveRequest) (playerrpc.ResolveResult, error) {
	sr := streamRequest(req)
	info, err := owner.binding.UploadAsset(ctx, songID)
	if err != nil {
		return playerrpc.ResolveResult{}, classifyOnlineError(err)
	}
	bitRate := info.BitRate
	if bitRate <= 0 {
		bitRate = 256000
	}
	ct := "audio/mp4"
	codec := "aac"
	switch info.FileExtension {
	case "flac":
		ct, codec = "audio/flac", "flac"
	case "mp3":
		ct, codec = "audio/mpeg", "mp3"
	}
	policy := playback.QualityPolicy{Mode: sr.Mode}
	if sr.Mode == playback.Strict && (sr.Slot != "" && sr.Slot != "high" || sr.Atmos != playback.AtmosOff) {
		return playerrpc.ResolveResult{}, &ResolveError{Category: "quality", Status: http.StatusNotAcceptable, Err: playback.ErrQualityUnavailable}
	}
	fixed, perr := policy.FixedAAC(sr.Level, bitRate)
	if perr != nil {
		return playerrpc.ResolveResult{}, &ResolveError{Category: "quality", Status: http.StatusNotAcceptable, Err: perr}
	}
	return playerrpc.ResolveResult{
		ContentType:      ct,
		Codec:            codec,
		SampleRate:       info.SampleRate,
		BitRate:          bitRate,
		DurationMS:       int64(info.DurationMS),
		Quality:          fixed.ActualQuality,
		RequestedQuality: fixed.RequestedQuality,
		FallbackReason:   string(fixed.FallbackReason),
		MediaURL:         info.URL,
		Direct:           true,
	}, nil
}

func (s *Service) resolveOnline(ctx context.Context, owner *playbackOwner, storefront, songID string, req playerrpc.ResolveRequest) (playerrpc.ResolveResult, error) {
	if req.Ahead {
		ctx = schedule.WithPrefetch(ctx)
	}
	if ampapi.IsLibrarySongID(songID) {
		return s.resolveUploadOnline(ctx, owner, songID, req)
	}
	hints := s.audioHints(storefront, songID)
	if req.Refresh {
		owner.binding.InvalidateM3U8(ctx, songID)
	}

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

	quality := streamRequest(req)
	selectStart := time.Now()
	chosen, selection, err := quality.Select(tracedCtx, hints, owner.binding.StreamOptions(songID, owner.httpClient))
	selectMS := time.Since(selectStart).Milliseconds()
	if err != nil {
		classified := classifyOnlineError(err)
		if s.cfg.Logger != nil && ctx.Err() == nil {
			s.cfg.Logger.Debug("player resolve failed",
				"stage", "select",
				"select_ms", selectMS,
				"category", Category(classified),
				"status", StatusCode(classified),
				"peer_ip", lastPeerIP(),
				"ahead", req.Ahead,
				"refresh", req.Refresh,
				"error", playback.RedactURLs(err),
			)
		}
		return playerrpc.ResolveResult{}, classified
	}

	// Acquire FairPlay AES-128 content keys in parallel for the selected stream.
	keyURIs := chosen.Keys
	if len(keyURIs) == 0 {
		keyURIs = chosen.Media.Keys
	}
	keyStart := time.Now()
	keys, err := fetchFairPlayKeys(ctx, owner.binding, songID, keyURIs, req.Refresh)
	keyMS := time.Since(keyStart).Milliseconds()
	if err != nil {
		classified := classifyOnlineError(err)
		if s.cfg.Logger != nil && ctx.Err() == nil {
			s.cfg.Logger.Debug("player resolve failed",
				"stage", "keys",
				"select_ms", selectMS,
				"key_ms", keyMS,
				"keys", len(keyURIs),
				"category", Category(classified),
				"status", StatusCode(classified),
				"peer_ip", lastPeerIP(),
				"ahead", req.Ahead,
				"refresh", req.Refresh,
				"error", playback.RedactURLs(err),
			)
		}
		return playerrpc.ResolveResult{}, classified
	}

	if s.cfg.Logger != nil {
		s.cfg.Logger.Debug("player resolve",
			"select_ms", selectMS,
			"key_ms", keyMS,
			"keys", len(keys),
			"segments", len(chosen.Media.Segments),
			"quality", selection.ActualQuality,
			"requested_quality", selection.RequestedQuality,
			"fallback", string(selection.FallbackReason),
			"codec", selection.Codec,
			"sample_rate", selection.SampleRate,
			"bit_depth", selection.BitDepth,
			"bitrate", selection.BitRate,
			"peer_ip", lastPeerIP(),
			"ahead", req.Ahead,
			"refresh", req.Refresh,
		)
	}

	mediaURL := chosen.Media.MediaURI
	var initRange *playerrpc.ByteRange
	if chosen.Media.MapRange != nil && chosen.Media.MapRange.Length > 0 {
		initRange = &playerrpc.ByteRange{
			Offset: chosen.Media.MapRange.Offset,
			Length: chosen.Media.MapRange.Length,
		}
	} else if chosen.Media.HeadLen > 0 {
		initRange = &playerrpc.ByteRange{Offset: 0, Length: int64(chosen.Media.HeadLen)}
	}

	segs := make([]playerrpc.Segment, 0, len(chosen.Media.Segments))
	for _, seg := range chosen.Media.Segments {
		item := playerrpc.Segment{
			DurationMS:      int64(math.Round(seg.Duration * 1000)),
			DurationSeconds: seg.Duration,
			KeyURI:          seg.KeyURI,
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

	return playerrpc.ResolveResult{
		ContentType:      "audio/mp4",
		Codec:            selection.Codec,
		BitDepth:         selection.BitDepth,
		SampleRate:       selection.SampleRate,
		BitRate:          selection.BitRate,
		DurationMS:       int64(math.Round(chosen.Media.Duration * 1000)),
		DurationSeconds:  chosen.Media.Duration,
		Quality:          selection.ActualQuality,
		RequestedQuality: selection.RequestedQuality,
		FallbackReason:   string(selection.FallbackReason),
		MediaURL:         mediaURL,
		InitRange:        initRange,
		Segments:         segs,
		Keys:             keys,
	}, nil
}

func fetchFairPlayKeys(ctx context.Context, binding *wrapper.PlaybackBinding, songID string, uris []string, refresh bool) ([]playerrpc.KeyMaterial, error) {
	if len(uris) == 0 {
		return nil, nil
	}
	out := make([]playerrpc.KeyMaterial, len(uris))
	errs := make([]error, len(uris))
	var wg sync.WaitGroup
	for i, uri := range uris {
		wg.Add(1)
		go func(idx int, keyURI string) {
			defer wg.Done()
			if refresh {
				binding.InvalidateKey(keyURI)
			}
			k, err := fetchSingleKey(ctx, binding, songID, keyURI)
			if err != nil {
				errs[idx] = err
				return
			}
			out[idx] = playerrpc.KeyMaterial{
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

type fairPlayKeyProvider interface {
	Key(ctx context.Context, songID, keyURI string) (*fairplay.Key, error)
}

func isUpstreamCooldownError(err error) bool {
	if err == nil {
		return false
	}
	var reqErr ampapi.RequestError
	if errors.As(err, &reqErr) && (reqErr.StatusCode == http.StatusTooManyRequests || reqErr.RetryAfter > 0) {
		return true
	}
	var delayed interface{ RetryDelay() time.Duration }
	if errors.As(err, &delayed) && delayed.RetryDelay() > 0 {
		return true
	}
	var limited interface{ RateLimited() bool }
	if errors.As(err, &limited) && limited.RateLimited() {
		return true
	}
	return false
}

func fetchSingleKey(ctx context.Context, binding fairPlayKeyProvider, songID, keyURI string) (*fairplay.Key, error) {
	reqAdam := songID
	if keyURI == hls.PrefetchKey {
		reqAdam = amcore.PrefetchAdamID
	}
	k, err := binding.Key(ctx, reqAdam, keyURI)
	if err == nil || reqAdam != amcore.PrefetchAdamID || ctx.Err() != nil {
		return k, err
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) ||
		isUpstreamCooldownError(err) || schedule.EffectiveMaxRetries(ctx, 1) <= 0 {
		return k, err
	}
	return binding.Key(ctx, songID, keyURI)
}

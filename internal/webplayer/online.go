package webplayer

import (
	"context"
	"encoding/base64"
	"errors"
	"math"
	"net/http"
	"sync"
	"time"

	amcore "github.com/SyngUp/amcore-hiro-go"
	"github.com/SyngUp/amcore-hiro-go/cdnhttp"
	"github.com/SyngUp/amcore-hiro-go/fairplay"
	"github.com/SyngUp/amcore-hiro-go/hls"
	"github.com/SyngUp/amcore-hiro-go/playback"

	"amdl/internal/browsernet"
	"amdl/internal/playerrpc"
)

type onlineSource struct {
	sync.Mutex
	owners map[string]*playbackOwner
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
	if s.cfg.Pool == nil {
		return
	}
	o := &s.online
	o.Lock()
	defer o.Unlock()
	for id, owner := range o.owners {
		got, _ := s.cfg.Pool.LocalPlaybackAccountFor(id, "")
		if owner.ctx.Err() != nil || got != id {
			o.revokeOwnerLocked(id)
		}
	}
}

func (s *Service) selectAccount(account, storefront string) (*playbackOwner, error) {
	if s.cfg.Pool == nil {
		return nil, nil
	}
	o := &s.online
	o.Lock()
	defer o.Unlock()
	if err := s.ctx.Err(); err != nil {
		return nil, err
	}
	id, _ := s.cfg.Pool.LocalPlaybackAccountFor(account, storefront)
	if id == "" {
		return nil, nil
	}
	if owner := o.owners[id]; owner != nil {
		if owner.ctx.Err() == nil {
			return owner, nil
		}
		o.revokeOwnerLocked(id)
	}
	mgr := s.cfg.Pool.Manager()
	if mgr == nil {
		return nil, nil
	}
	bound, err := mgr.BindPlayback(id)
	if err != nil {
		return nil, err
	}
	info, err := bound.Info()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(bound.Lifetime())
	var edge *cdnhttp.EdgeTransport
	hc := &http.Client{Timeout: 30 * time.Second}
	if ct := browsernet.ControlTransport(8); ct != nil {
		hc.Transport = ct
	} else if s.cfg.NewPlaybackTransport != nil {
		edge = s.cfg.NewPlaybackTransport()
		hc.Transport = edge
	}
	owner := &playbackOwner{
		ctx:        ctx,
		cancel:     cancel,
		account:    bound,
		edge:       edge,
		httpClient: hc,
		scope:      playback.Scope{AccountID: id, Storefront: info.Region},
	}
	if o.owners == nil {
		o.owners = map[string]*playbackOwner{}
	}
	o.owners[id] = owner
	context.AfterFunc(ctx, s.recheckAccount)
	if got, _ := s.cfg.Pool.LocalPlaybackAccountFor(id, ""); got != id || owner.ctx.Err() != nil {
		o.revokeOwnerLocked(id)
		return nil, errors.New("webplayer: playback account changed")
	}
	return owner, nil
}

func (owner *playbackOwner) streamOptions(songID string) playback.EnhancedSelectOptions {
	return playback.EnhancedSelectOptions{
		SongID:     songID,
		HTTPClient: owner.httpClient,
		DeviceManifest: func(callCtx context.Context) (string, error) {
			return owner.account.M3U8(callCtx, songID)
		},
		InvalidateDeviceManifest: func(callCtx context.Context) {
			owner.account.InvalidateM3U8(callCtx, songID)
		},
		WebPlaybackFallback: func(callCtx context.Context) ([]hls.AudioVariant, error) {
			return owner.account.WebPlaybackVariants(callCtx, songID)
		},
	}
}

func (s *Service) audioHints(owner *playbackOwner, songID string) playback.AudioHints {
	if s.cfg.Hints == nil {
		return playback.AudioHints{}
	}
	hints, _ := s.cfg.Hints.Lookup(owner.scope.Storefront, songID)
	return hints
}

func streamRequest(req playerrpc.ResolveRequest) playback.StreamRequest {
	return playback.StreamRequest{
		Level: req.Level, Atmos: req.Atmos, Mode: normalizePolicyMode(req.Policy), Slot: req.Slot,
	}
}

func (s *Service) resolveOnline(ctx context.Context, owner *playbackOwner, songID string, req playerrpc.ResolveRequest) (playerrpc.ResolveResult, error) {
	hints := s.audioHints(owner, songID)
	if req.Refresh {
		owner.account.InvalidateM3U8(ctx, songID)
	}

	quality := streamRequest(req)
	chosen, selection, err := quality.Select(ctx, hints, owner.streamOptions(songID))
	if err != nil {
		return playerrpc.ResolveResult{}, classifyOnlineError(err)
	}

	// Acquire FairPlay AES-128 content keys in parallel for the selected stream.
	keyURIs := chosen.Keys
	if len(keyURIs) == 0 {
		keyURIs = chosen.Media.Keys
	}
	keys, err := fetchFairPlayKeys(ctx, owner.account, songID, keyURIs, req.Refresh)
	if err != nil {
		return playerrpc.ResolveResult{}, classifyOnlineError(err)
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
		Quality:          selection.ActualQuality,
		RequestedQuality: selection.RequestedQuality,
		FallbackReason:   string(selection.FallbackReason),
		MediaURL:         mediaURL,
		InitRange:        initRange,
		Segments:         segs,
		Keys:             keys,
	}, nil
}

func fetchFairPlayKeys(ctx context.Context, account *amcore.PlaybackAccount, songID string, uris []string, refresh bool) ([]playerrpc.KeyMaterial, error) {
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
				account.InvalidateKey(keyURI)
			}
			k, err := fetchSingleKey(ctx, account, songID, keyURI)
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

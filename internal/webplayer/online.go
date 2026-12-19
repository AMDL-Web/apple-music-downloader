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

func (s *Service) resolveOnline(ctx context.Context, owner *playbackOwner, songID string, req playerrpc.ResolveRequest) (playerrpc.ResolveResult, error) {
	hints := s.audioHints(owner, songID)
	if req.Refresh {
		owner.account.InvalidateM3U8(ctx, songID)
	}

	quality := playback.StereoRequest{
		Level: req.Level, Atmos: req.Atmos, Mode: normalizePolicyMode(req.Policy), Slot: req.Slot,
	}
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

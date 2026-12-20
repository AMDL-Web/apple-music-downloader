package listening

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/SyngUp/amcore-hiro-go/cdnhttp/stream"
	"github.com/SyngUp/amcore-hiro-go/fairplay"
	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
	"github.com/SyngUp/amcore-hiro-go/playback"

	"amdl/apps/desktop/internal/playerstate"
	"amdl/internal/browsernet"
	"amdl/internal/client"
	"amdl/internal/playerrpc"
)

type remoteBinding struct {
	player     playerrpc.Service
	scope      string
	ctx        context.Context
	users      sync.WaitGroup
	directHTTP *http.Client
}

// AttachRemote binds the native or browser player to the same RPC service.
// Only control requests go through that service; media is fetched directly.
func (l *Library) AttachRemote(c *client.Client) func() {
	ctx, cancel := context.WithCancel(context.Background())
	rb := &remoteBinding{
		player:     c.Player(),
		scope:      "remote:" + strings.TrimRight(c.Base(), "/") + "/",
		ctx:        ctx,
		directHTTP: &http.Client{Transport: browsernet.DirectMediaTransport()},
	}
	l.mu.Lock()
	l.localLibrary = localLibrary{}
	l.remote = rb
	l.mu.Unlock()
	return func() {
		l.mu.Lock()
		if l.remote == rb {
			l.remote = nil
			l.stopHistoryLocked()
		}
		l.mu.Unlock()
		cancel()
		rb.users.Wait()
	}
}

func (l *Library) acquireRemote() *remoteBinding {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.remote != nil {
		l.remote.users.Add(1)
	}
	return l.remote
}

// A catalog request ends on either caller cancellation or backend detach.
// Release the acquired binding after the request stops using it.
func (rb *remoteBinding) catalogRequest(parent context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancel(parent)
	stop := context.AfterFunc(rb.ctx, cancel)
	return ctx, func() {
		stop()
		cancel()
		rb.users.Done()
	}
}

func (l *Library) recordRemoteActivity(rb *remoteBinding, e playerstate.Activity) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.remote == rb {
		l.recordLocked(rb, rb.ctx, &rb.users, e)
	}
}

func (rb *remoteBinding) forward(ctx context.Context, _ *Library, events <-chan playerstate.Activity) {
	ForwardRemoteHistory(ctx, events, rb.player)
}

func (p *remoteBinding) resolve(ctx context.Context, target playbackTarget, r playback.Request, refresh bool) (*playback.Stream, error) {
	level, atmos := playback.SplitAsk(r.Quality)
	req := playerrpc.ResolveRequest{
		SongID: r.ID, Account: target.account, Storefront: target.storefront,
		Level: level, Atmos: atmos, Policy: string(r.Policy.Mode), Ahead: r.Ahead, Refresh: refresh,
	}
	if r.Policy.Mode == playback.Strict && playerstate.IsPlayableOnlineSlot(r.Quality) {
		req.Slot = r.Quality
	}
	res, err := p.player.Resolve(ctx, req)
	if err != nil {
		var apiErr *client.APIError
		if errors.As(err, &apiErr) {
			switch apiErr.Status {
			case http.StatusNotAcceptable:
				return nil, playback.ErrQualityUnavailable
			case http.StatusForbidden:
				return nil, errNoAccount
			}
		}
		return nil, err
	}

	// Reuse the Sound Check probe as the init range for indexed playback.
	var loudness *ammp4.Loudness
	var media stream.IndexedMedia
	if res.MediaURL != "" {
		media = p.probeDirectMedia(ctx, res)
		if l, ok := ammp4.ReadLoudness(media.Init.Data); ok {
			loudness = &l
		}
	}

	meta := playback.Stream{
		Type:             "m4a",
		Codec:            res.Codec,
		SampleRate:       res.SampleRate,
		BitDepth:         res.BitDepth,
		BitRate:          res.BitRate,
		Duration:         time.Duration(res.DurationMS) * time.Millisecond,
		Atmos:            playerstate.IsAtmos(res.Quality),
		Quality:          res.Quality,
		RequestedQuality: res.RequestedQuality,
		FallbackReason:   playback.FallbackReason(res.FallbackReason),
		Loudness:         loudness,
	}
	media.Transform = func(ctx context.Context, w io.Writer, body io.Reader) error {
		return p.writeAudio(ctx, w, body, req, res)
	}
	if open := media.OpenStream(); open != nil {
		meta.Open = open
		return &meta, nil
	}
	meta.Open = func(ctx context.Context, _ http.Header) (*http.Response, error) {
		ctx, cancel := context.WithCancel(ctx)
		pr, pw := io.Pipe()
		stop := context.AfterFunc(ctx, func() { _ = pw.CloseWithError(ctx.Err()) })
		go func() {
			defer cancel()
			defer stop()
			body, closeBody, err := p.openDirectEncryptedReader(ctx, res)
			if err == nil {
				defer closeBody()
				err = media.Transform(ctx, pw, body)
			}
			_ = pw.CloseWithError(err)
		}()
		return &http.Response{StatusCode: http.StatusOK, Body: &streamReader{pr, cancel}, ContentLength: -1}, nil
	}
	return &meta, nil
}

type streamReader struct {
	*io.PipeReader
	cancel context.CancelFunc
}

func (r *streamReader) Close() error { r.cancel(); return r.PipeReader.Close() }

func (p *remoteBinding) probeDirectMedia(ctx context.Context, res playerrpc.ResolveResult) stream.IndexedMedia {
	probeCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	end := int64(65535)
	if res.InitRange != nil && res.InitRange.Length > 0 {
		end = res.InitRange.Offset + res.InitRange.Length - 1
	}
	start := int64(0)
	if res.InitRange != nil && res.InitRange.Offset > 0 {
		start = res.InitRange.Offset
	}
	rng := fmt.Sprintf("bytes=%d-%d", start, end)
	resp, err := p.openUpstream(probeCtx, res.MediaURL, rng)
	if err != nil {
		return stream.IndexedMedia{}
	}
	defer resp.Body.Close()
	head, err := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	if err != nil || len(head) == 0 {
		return stream.IndexedMedia{}
	}
	media := stream.IndexedMedia{Init: stream.Prefix{Data: head}}
	prefix := stream.ResponsePrefix(resp, head)
	if prefix == nil || start != 0 || res.InitRange == nil || int64(len(head)) != res.InitRange.Length {
		return media
	}
	media.URL, media.Client, media.Init = res.MediaURL, p.directHTTP, *prefix
	for _, seg := range res.Segments {
		if seg.URI != "" && seg.URI != res.MediaURL {
			return stream.IndexedMedia{Init: *prefix}
		}
		duration := seg.DurationSeconds
		if duration == 0 {
			duration = float64(seg.DurationMS) / 1000
		}
		media.Segments = append(media.Segments, stream.MediaSegment{Offset: seg.Offset, Length: seg.Length, Duration: duration})
	}
	return media
}

func (p *remoteBinding) openUpstream(ctx context.Context, targetURL, rangeHeader string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, err
	}
	if rangeHeader != "" {
		req.Header.Set("Range", rangeHeader)
	}
	resp, err := p.directHTTP.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("upstream http %d", resp.StatusCode)
	}
	return resp, nil
}

func (p *remoteBinding) writeAudio(ctx context.Context, w io.Writer, body io.Reader, req playerrpc.ResolveRequest, res playerrpc.ResolveResult) error {
	var keyMu sync.Mutex
	keyMaterials := append([]playerrpc.KeyMaterial(nil), res.Keys...)
	keyOf := func(desc int, fresh bool) (ammp4.SampleDecrypter, error) {
		if fresh {
			renew := req
			renew.Refresh, renew.Ahead = true, false
			refreshed, rerr := p.player.Resolve(ctx, renew)
			if rerr != nil {
				return nil, rerr
			}
			keyMu.Lock()
			keyMaterials = refreshed.Keys
			keyMu.Unlock()
		}
		keyMu.Lock()
		kms := keyMaterials
		keyMu.Unlock()
		if len(kms) == 0 {
			return nil, errors.New("no FairPlay key available")
		}
		idx := desc - 1
		if idx < 0 || idx >= len(kms) {
			idx = 0
		}
		km := kms[idx]
		rawKey, err := base64.StdEncoding.DecodeString(km.Key)
		if err != nil {
			return nil, err
		}
		rawIV, err := base64.StdEncoding.DecodeString(km.IV)
		if err != nil {
			return nil, err
		}
		fpKey, err := fairplay.NewKey(rawKey, rawIV)
		if err != nil {
			return nil, err
		}
		return ammp4.NewFairPlayDecrypter(fpKey)
	}

	return ammp4.DecryptStream(ctx, body, w, keyOf, ammp4.StreamOptions{
		Mode:            ammp4.OutputRefragment,
		OnFlush:         func() {}, // publish each fragment to the pipe immediately
		DurationSeconds: float64(res.DurationMS) / 1000.0,
		Check:           ammp4.PlausibilityChecker(res.Codec),
		ALACRepair:      ammp4.ALACRepairConceal,
	})
}

func (p *remoteBinding) openDirectEncryptedReader(ctx context.Context, res playerrpc.ResolveResult) (io.Reader, func(), error) {
	// Even without an index, share the native range scheduler and its
	// plain-GET fallback when CORS hides the Content-Range header.
	singleFile := res.MediaURL != ""
	if singleFile {
		for _, seg := range res.Segments {
			if seg.URI != "" && seg.URI != res.MediaURL {
				singleFile = false
				break
			}
		}
	}
	if singleFile {
		body, _, err := stream.Open(ctx, p.directHTTP, res.MediaURL, "", nil)
		if err != nil {
			return nil, func() {}, err
		}
		return body, func() { _ = body.Close() }, nil
	}

	// Multi-URI HLS playlist: concatenate init + each segment sequentially.
	pr, pw := io.Pipe()
	go func() {
		defer pw.Close()
		fetchPart := func(u, rng string) error {
			resp, err := p.openUpstream(ctx, u, rng)
			if err != nil {
				return err
			}
			defer resp.Body.Close()
			_, err = io.Copy(pw, resp.Body)
			return err
		}
		if res.MediaURL != "" {
			rng := ""
			if res.InitRange != nil && res.InitRange.Length > 0 {
				rng = fmt.Sprintf("bytes=%d-%d", res.InitRange.Offset, res.InitRange.Offset+res.InitRange.Length-1)
			}
			if err := fetchPart(res.MediaURL, rng); err != nil {
				_ = pw.CloseWithError(err)
				return
			}
		}
		for _, seg := range res.Segments {
			u := seg.URI
			if u == "" {
				u = res.MediaURL
			}
			rng := ""
			if seg.Length > 0 {
				rng = fmt.Sprintf("bytes=%d-%d", seg.Offset, seg.Offset+seg.Length-1)
			}
			if err := fetchPart(u, rng); err != nil {
				_ = pw.CloseWithError(err)
				return
			}
		}
	}()
	return pr, func() { _ = pr.Close() }, nil
}

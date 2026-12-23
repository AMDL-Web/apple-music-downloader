package listening

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/SyngUp/amcore-hiro-go/cdnhttp/stream"
	"github.com/SyngUp/amcore-hiro-go/fairplay"
	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
	"github.com/SyngUp/amcore-hiro-go/playback"

	"amdl/apps/desktop/internal/playerstate"
	"amdl/internal/browsernet"
	"amdl/internal/browserturn"
	"amdl/internal/client"
	"amdl/internal/playerrpc"
)

type remoteBinding struct {
	player     playerrpc.Service
	scope      string
	ctx        context.Context
	users      sync.WaitGroup
	directHTTP *http.Client
	log        *slog.Logger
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
		log:        l.Log,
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
	resolveStart := time.Now()
	res, err := p.player.Resolve(ctx, req)
	resolveMS := time.Since(resolveStart).Milliseconds()
	if err != nil {
		var apiErr *client.APIError
		if errors.As(err, &apiErr) {
			switch apiErr.Status {
			case http.StatusNotAcceptable:
				return nil, playback.ErrQualityUnavailable
			case http.StatusForbidden:
				return nil, errNoAccount
			case http.StatusGatewayTimeout:
				return nil, fmt.Errorf("%w: %w", context.DeadlineExceeded, apiErr)
			case http.StatusRequestTimeout, http.StatusTooManyRequests:
				return nil, playback.HTTPFailure(&http.Response{StatusCode: apiErr.Status})
			default:
				if apiErr.Status >= 500 && apiErr.Status < 600 && apiErr.Code != "authentication_failed" {
					return nil, playback.HTTPFailure(&http.Response{StatusCode: apiErr.Status})
				}
			}
		}
		return nil, err
	}

	// Reuse the Sound Check probe as the init range for indexed playback.
	var loudness *ammp4.Loudness
	var media stream.IndexedMedia
	var probeMeta probeDiag
	var probeMS int64
	if res.MediaURL != "" {
		probeStart := time.Now()
		media, probeMeta = p.probeDirectMediaWithDiag(ctx, res)
		probeMS = time.Since(probeStart).Milliseconds()
		if l, ok := ammp4.ReadLoudness(media.Init.Data); ok {
			loudness = &l
		}
	}

	durationSec := resolveDurationSeconds(res)
	meta := playback.Stream{
		Type:             "m4a",
		Codec:            res.Codec,
		SampleRate:       res.SampleRate,
		BitDepth:         res.BitDepth,
		BitRate:          res.BitRate,
		Duration:         time.Duration(durationSec * float64(time.Second)),
		Atmos:            playerstate.IsAtmos(res.Quality),
		Quality:          res.Quality,
		RequestedQuality: res.RequestedQuality,
		FallbackReason:   playback.FallbackReason(res.FallbackReason),
		Loudness:         loudness,
	}
	if res.Direct && res.MediaURL != "" {
		if len(media.Init.Data) >= 4 && string(media.Init.Data[:4]) == "fLaC" {
			meta.Type = "flac"
			meta.Codec = "flac"
		} else if isMP3Bytes(media.Init.Data) {
			meta.Type = "mp3"
			meta.Codec = "mp3"
		}
		if media.Init.Total > 0 {
			meta.Size = media.Init.Total
		}
		targetURL := res.MediaURL
		meta.Open = func(ctx context.Context, h http.Header) (*http.Response, error) {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
			if err != nil {
				return nil, err
			}
			// Apple's blobstore CORS headers allow origin * but omit Content-Range
			// from Access-Control-Expose-Headers, so browser Wasm fetches use a
			// plain GET 200 instead of 206 Range requests.
			if runtime.GOOS != "js" {
				if rng := h.Get("Range"); rng != "" {
					req.Header.Set("Range", rng)
				}
			}
			return p.directHTTP.Do(req)
		}
		return &meta, nil
	}
	media.Transform = func(ctx context.Context, w io.Writer, body io.Reader) error {
		return p.writeAudio(ctx, w, body, req, res)
	}
	open := media.OpenStream()
	if p.log != nil {
		p.log.Debug("player resolve",
			"mode", "remote",
			"resolve_ms", resolveMS,
			"probe_ms", probeMS,
			"probe_status", probeMeta.status,
			"indexed", open != nil,
			"quality", sanitizeEnum(res.Quality),
			"requested_quality", sanitizeEnum(res.RequestedQuality),
			"fallback", sanitizeEnum(res.FallbackReason),
			"codec", sanitizeEnum(res.Codec),
			"sample_rate", res.SampleRate,
			"bit_depth", res.BitDepth,
			"bitrate", res.BitRate,
			"total_bytes", media.Init.Total,
			"segments", len(res.Segments),
			"cdn_server", probeMeta.cdnServer,
			"cache", probeMeta.cache,
			"ahead", r.Ahead,
			"refresh", refresh,
		)
	}
	if open != nil {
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

func resolveDurationSeconds(res playerrpc.ResolveResult) float64 {
	if res.DurationSeconds > 0 {
		return res.DurationSeconds
	}
	if len(res.Segments) > 0 {
		var total float64
		allHaveSec := true
		for _, seg := range res.Segments {
			if seg.DurationSeconds <= 0 {
				allHaveSec = false
				break
			}
			total += seg.DurationSeconds
		}
		if allHaveSec && total > 0 {
			return total
		}
	}
	return float64(res.DurationMS) / 1000.0
}

type streamReader struct {
	*io.PipeReader
	cancel context.CancelFunc
}

func (r *streamReader) Close() error { r.cancel(); return r.PipeReader.Close() }

type probeDiag struct {
	status    int
	cdnServer string
	cache     string
}

func sanitizeCDNToken(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if len(raw) > 32 {
		raw = raw[:32]
	}
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			continue
		}
		return ""
	}
	return raw
}

func sanitizeCacheStatus(raw string) string {
	upper := strings.ToUpper(strings.TrimSpace(raw))
	switch {
	case strings.HasPrefix(upper, "HIT"):
		return "hit"
	case strings.HasPrefix(upper, "MISS"):
		return "miss"
	default:
		return ""
	}
}

func sanitizeEnum(raw string) string {
	raw = strings.ToLower(strings.TrimSpace(raw))
	if raw == "" || len(raw) > 24 {
		return ""
	}
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			continue
		}
		return "other"
	}
	return raw
}

func (p *remoteBinding) probeDirectMedia(ctx context.Context, res playerrpc.ResolveResult) stream.IndexedMedia {
	media, _ := p.probeDirectMediaWithDiag(ctx, res)
	return media
}

func (p *remoteBinding) probeDirectMediaWithDiag(ctx context.Context, res playerrpc.ResolveResult) (stream.IndexedMedia, probeDiag) {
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
		return stream.IndexedMedia{}, probeDiag{}
	}
	defer resp.Body.Close()
	diag := probeDiag{
		status:    resp.StatusCode,
		cdnServer: sanitizeCDNToken(resp.Header.Get("CDN-Server")),
		cache:     sanitizeCacheStatus(resp.Header.Get("X-Cache")),
	}
	head, err := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	if err != nil || len(head) == 0 {
		return stream.IndexedMedia{}, diag
	}
	media := stream.IndexedMedia{Init: stream.Prefix{Data: head}}
	prefix := stream.ResponsePrefix(resp, head)
	if prefix == nil || start != 0 || res.InitRange == nil || int64(len(head)) != res.InitRange.Length {
		return media, diag
	}
	media.URL, media.Client, media.Init = res.MediaURL, p.directHTTP, *prefix
	for _, seg := range res.Segments {
		if seg.URI != "" && seg.URI != res.MediaURL {
			return stream.IndexedMedia{Init: *prefix}, diag
		}
		duration := seg.DurationSeconds
		if duration == 0 {
			duration = float64(seg.DurationMS) / 1000
		}
		media.Segments = append(media.Segments, stream.MediaSegment{Offset: seg.Offset, Length: seg.Length, Duration: duration})
	}
	return media, diag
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

const browserDecryptYieldBudget = 2500 * time.Microsecond

type turnYielder struct {
	ctx    context.Context
	budget time.Duration
	yield  func(context.Context)
	mu     sync.Mutex
	last   time.Time
}

func newTurnYielder(ctx context.Context, budget time.Duration, yield func(context.Context)) *turnYielder {
	return &turnYielder{
		ctx:    ctx,
		budget: budget,
		yield:  yield,
		last:   time.Now(),
	}
}

func (y *turnYielder) maybeYield() {
	if y == nil || y.yield == nil || y.budget <= 0 {
		return
	}
	now := time.Now()
	y.mu.Lock()
	if now.Sub(y.last) < y.budget {
		y.mu.Unlock()
		return
	}
	y.last = now
	y.mu.Unlock()
	y.yield(y.ctx)
	y.mu.Lock()
	if after := time.Now(); after.After(y.last) {
		y.last = after
	}
	y.mu.Unlock()
}

type yieldingDecrypter struct {
	inner   ammp4.SampleDecrypter
	yielder *turnYielder
}

func (d yieldingDecrypter) DecryptSample(sample []byte, enc ammp4.SampleEncryption) error {
	err := d.inner.DecryptSample(sample, enc)
	if err == nil {
		d.yielder.maybeYield()
	}
	return err
}

func (p *remoteBinding) writeAudio(ctx context.Context, w io.Writer, body io.Reader, req playerrpc.ResolveRequest, res playerrpc.ResolveResult) error {
	var yielder *turnYielder
	if runtime.GOOS == "js" {
		yielder = newTurnYielder(ctx, browserDecryptYieldBudget, browserturn.Yield)
	}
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
		dec, err := ammp4.NewFairPlayDecrypter(fpKey)
		if err != nil {
			return nil, err
		}
		if yielder != nil {
			return yieldingDecrypter{inner: dec, yielder: yielder}, nil
		}
		return dec, nil
	}

	started := time.Now()
	cr := &countingReader{r: body}
	var flushes int
	var initMS, firstFragMS int64
	err := ammp4.DecryptStream(ctx, cr, w, keyOf, ammp4.StreamOptions{
		Mode: ammp4.OutputRefragment,
		OnFlush: func() {
			flushes++
			elapsed := time.Since(started).Milliseconds()
			if flushes == 1 {
				initMS = elapsed
			} else if flushes == 2 {
				firstFragMS = elapsed
				if p.log != nil {
					p.log.Debug("player media ready",
						"init_ms", initMS,
						"first_fragment_ms", firstFragMS,
						"bytes", cr.bytes.Load(),
						"codec", sanitizeEnum(res.Codec),
						"sample_rate", res.SampleRate,
						"bit_depth", res.BitDepth,
					)
				}
			}
			if yielder != nil {
				yielder.maybeYield()
			}
		},
		DurationSeconds: resolveDurationSeconds(res),
		Check:           ammp4.PlausibilityChecker(res.Codec),
		ALACRepair:      ammp4.ALACRepairConceal,
	})
	if p.log != nil {
		elapsed := time.Since(started)
		totalBytes := cr.bytes.Load()
		var kbps int64
		if ms := elapsed.Milliseconds(); ms > 0 && totalBytes > 0 {
			kbps = (totalBytes * 8) / ms
		}
		if err != nil && ctx.Err() == nil {
			p.log.Warn("player media failed",
				"bytes", totalBytes,
				"duration_ms", elapsed.Milliseconds(),
				"kbps", kbps,
				"first_fragment_ms", firstFragMS,
				"reason", mediaErrorClass(err),
			)
		} else if elapsed >= 3*time.Second && totalBytes > 0 {
			p.log.Debug("player media summary",
				"bytes", totalBytes,
				"duration_ms", elapsed.Milliseconds(),
				"kbps", kbps,
				"first_fragment_ms", firstFragMS,
				"canceled", ctx.Err() != nil,
			)
		}
	}
	return err
}

type countingReader struct {
	r     io.Reader
	bytes atomic.Int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if n > 0 {
		c.bytes.Add(int64(n))
	}
	return n, err
}

func mediaErrorClass(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "eof"
	case errors.Is(err, ammp4.ErrPlausibilityFailed):
		return "plausibility"
	default:
		if d := playback.Diagnose(err); d.Code != "" {
			return sanitizeEnum(d.Code)
		}
		return "other"
	}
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

func isMP3Bytes(b []byte) bool {
	if len(b) >= 3 && b[0] == 'I' && b[1] == 'D' && b[2] == '3' {
		return true
	}
	if len(b) < 4 {
		return false
	}
	return b[0] == 0xFF && (b[1]&0xE0) == 0xE0 &&
		((b[1]>>3)&0x03) != 0x01 &&
		((b[1]>>1)&0x03) == 0x01 &&
		((b[2]>>4)&0x0F) != 0x0F &&
		((b[2]>>2)&0x03) != 0x03
}

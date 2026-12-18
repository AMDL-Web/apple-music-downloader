//go:build js

package app

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"syscall/js"
	"time"

	amclassic "github.com/SyngUp/amcore-hiro-go/classic"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/video"

	"amdl/apps/desktop/internal/listening"
	"amdl/internal/browsernet"
	"amdl/internal/client"
	"amdl/internal/mvstream"
)

const (
	webMSEAheadTargetSec = 16.0 // keep ~4 GOP segments buffered ahead
	webMSEBehindKeepSec  = 30.0 // evict buffered segments older than 30s behind playhead
)

type browserRangeSource struct {
	client *http.Client
	url    string
}

func (b browserRangeSource) ReadRange(ctx context.Context, offset, length int64) ([]byte, error) {
	if length <= 0 {
		return nil, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, b.url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", offset, offset+length-1))
	resp, err := b.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent && resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("classic video CDN http %d", resp.StatusCode)
	}
	if resp.StatusCode == http.StatusOK && offset > 0 {
		return nil, errors.New("classic video CDN ignored Range header")
	}
	return io.ReadAll(io.LimitReader(resp.Body, length))
}

type webVideoPlayer struct {
	startup    *mvstream.Startup
	seq        uint64
	ctx        context.Context
	cancel     context.CancelFunc
	track      listening.Track
	resolved   client.PlayerVideoResolveResponse
	quality    string
	vp         *ui.VideoPlayer
	mse        *webMSEController // nil when playing cleartext preview URL
	pendingPos time.Duration
	seekDone   bool
	endedSent  bool
}

func (w *webVideoPlayer) close() {
	if w == nil {
		return
	}
	if w.cancel != nil {
		w.cancel()
	}
	if w.mse != nil {
		w.mse.close()
		w.mse = nil
	}
	if w.vp != nil {
		w.vp.Close()
		w.vp = nil
	}
}

// Both Classic and enhanced HLS feed the same bounded MSE pump.
type videoSegments interface {
	SegmentIndexForTime(time.Duration) int
	SegmentCount() int
	SegmentInfo(int) (amclassic.FMP4SegmentInfo, bool)
	ReadSegmentPair(context.Context, int, uint32) ([]byte, []byte, error)
	VideoMIMEType() string
	AudioMIMEType() string
	VideoInit() []byte
	AudioInit() []byte
	HasAudio() bool
	Duration() time.Duration
}

type webMSEController struct {
	ctx         context.Context
	cancel      context.CancelFunc
	seg         videoSegments
	ms          js.Value
	objURL      string
	videoSB     js.Value
	audioSB     js.Value
	openCh      chan struct{}
	openOnce    sync.Once
	openFn      js.Func
	hasOpenFn   bool
	pumpWake    chan struct{}
	mu          sync.Mutex
	closed      bool
	nextIdx     int
	seqNum      uint32
	eosCalled   bool
	seekGen     uint64
	seekReq     *mseSeekRequest
	fetchCancel context.CancelFunc
	posSec      float64
	onInitReady func()
	onError     func(error)
}

type mseSeekRequest struct {
	gen    uint64
	target time.Duration
}

func jsTry(fn func()) (err error) {
	defer func() {
		if r := recover(); r != nil {
			if e, ok := r.(error); ok {
				err = e
			} else {
				err = fmt.Errorf("js error: %v", r)
			}
		}
	}()
	fn()
	return nil
}

func supportsBrowserMSE(videoMIME, audioMIME string) bool {
	msCtor := js.Global().Get("MediaSource")
	if msCtor.IsUndefined() || msCtor.IsNull() {
		return false
	}
	if videoMIME == "" {
		return false
	}
	var supported bool
	if err := jsTry(func() {
		if !msCtor.Call("isTypeSupported", videoMIME).Bool() {
			return
		}
		if audioMIME != "" && !msCtor.Call("isTypeSupported", audioMIME).Bool() {
			return
		}
		supported = true
	}); err != nil {
		return false
	}
	return supported
}

func newWebMSEController(parent context.Context, seg videoSegments, startPos time.Duration, onInitReady func(), onError func(error)) (*webMSEController, string, error) {
	msCtor := js.Global().Get("MediaSource")
	if msCtor.IsUndefined() || msCtor.IsNull() {
		return nil, "", errors.New("MediaSource unavailable")
	}
	var (
		ms     js.Value
		objURL string
	)
	if err := jsTry(func() {
		ms = msCtor.New()
		objURL = js.Global().Get("URL").Call("createObjectURL", ms).String()
	}); err != nil {
		return nil, "", fmt.Errorf("create MediaSource: %w", err)
	}
	ctx, cancel := context.WithCancel(parent)
	c := &webMSEController{
		ctx:         ctx,
		cancel:      cancel,
		seg:         seg,
		ms:          ms,
		objURL:      objURL,
		openCh:      make(chan struct{}),
		pumpWake:    make(chan struct{}, 1),
		nextIdx:     seg.SegmentIndexForTime(startPos),
		seqNum:      1,
		posSec:      startPos.Seconds(),
		onInitReady: onInitReady,
		onError:     onError,
	}
	c.openFn = js.FuncOf(func(js.Value, []js.Value) any {
		c.openOnce.Do(func() { close(c.openCh) })
		return nil
	})
	c.hasOpenFn = true
	if err := jsTry(func() {
		ms.Call("addEventListener", "sourceopen", c.openFn)
	}); err != nil {
		c.close()
		return nil, "", fmt.Errorf("listen sourceopen: %w", err)
	}

	go c.run()
	return c, objURL, nil
}

func (c *webMSEController) close() {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	objURL := c.objURL
	c.objURL = ""
	hasOpenFn := c.hasOpenFn
	c.hasOpenFn = false
	c.mu.Unlock()

	c.cancel()
	c.wake()
	if hasOpenFn {
		_ = jsTry(func() {
			if !c.ms.IsUndefined() && !c.ms.IsNull() {
				c.ms.Call("removeEventListener", "sourceopen", c.openFn)
			}
		})
		c.openFn.Release()
	}
	if objURL != "" {
		_ = jsTry(func() {
			js.Global().Get("URL").Call("revokeObjectURL", objURL)
		})
	}
}

func (c *webMSEController) wake() {
	select {
	case c.pumpWake <- struct{}{}:
	default:
	}
}

func (c *webMSEController) updatePosition(pos time.Duration) {
	c.mu.Lock()
	c.posSec = pos.Seconds()
	c.mu.Unlock()
	c.wake()
}

func (c *webMSEController) seek(target time.Duration) {
	c.mu.Lock()
	if c.fetchCancel != nil {
		c.fetchCancel()
	}
	c.seekGen++
	c.seekReq = &mseSeekRequest{gen: c.seekGen, target: target}
	c.posSec = target.Seconds()
	c.mu.Unlock()
	c.wake()
}

func (c *webMSEController) run() {
	defer func() {
		if r := recover(); r != nil && c.ctx.Err() == nil && c.onError != nil {
			if err, ok := r.(error); ok {
				c.onError(err)
			} else {
				c.onError(fmt.Errorf("MSE runtime panic: %v", r))
			}
		}
	}()

	select {
	case <-c.ctx.Done():
		return
	case <-c.openCh:
	}
	if err := c.initSourceBuffers(); err != nil {
		if c.ctx.Err() == nil && c.onError != nil {
			c.onError(err)
		}
		return
	}
	if c.ctx.Err() == nil && c.onInitReady != nil {
		c.onInitReady()
	}

	for {
		if c.ctx.Err() != nil {
			return
		}
		c.mu.Lock()
		req := c.seekReq
		c.seekReq = nil
		curPos := c.posSec
		nextIdx := c.nextIdx
		eos := c.eosCalled
		c.mu.Unlock()

		if req != nil {
			targetIdx := c.seg.SegmentIndexForTime(req.target)
			if !c.isTimeBuffered(req.target.Seconds()) {
				c.clearBuffers()
				c.mu.Lock()
				c.nextIdx = targetIdx
				c.eosCalled = false
				nextIdx = targetIdx
				eos = false
				c.mu.Unlock()
			}
		}

		if eos {
			select {
			case <-c.ctx.Done():
				return
			case <-c.pumpWake:
			}
			continue
		}

		if nextIdx >= c.seg.SegmentCount() {
			var eosErr error
			for attempt := range 3 {
				if eosErr = c.endOfStream(); eosErr == nil {
					break
				}
				if c.ctx.Err() != nil {
					return
				}
				if attempt < 2 {
					select {
					case <-c.ctx.Done():
						return
					case <-time.After(100 * time.Millisecond):
					}
				}
			}
			if eosErr != nil {
				if c.ctx.Err() == nil && c.onError != nil {
					c.onError(eosErr)
				}
				return
			}
			c.mu.Lock()
			c.eosCalled = true
			c.mu.Unlock()
			continue
		}

		info, ok := c.seg.SegmentInfo(nextIdx)
		if !ok {
			continue
		}
		if info.Start.Seconds() > curPos+webMSEAheadTargetSec {
			select {
			case <-c.ctx.Done():
				return
			case <-c.pumpWake:
			}
			continue
		}

		c.evictOld(curPos)

		c.mu.Lock()
		if c.seekReq != nil {
			c.mu.Unlock()
			continue
		}
		gen := c.seekGen
		seq := c.seqNum
		c.seqNum++
		fetchCtx, cancel := context.WithCancel(c.ctx)
		c.fetchCancel = cancel
		c.mu.Unlock()

		vFrag, aFrag, err := c.seg.ReadSegmentPair(fetchCtx, nextIdx, seq)
		cancel()
		c.mu.Lock()
		c.fetchCancel = nil
		stale := c.seekGen != gen || c.closed
		c.mu.Unlock()
		if stale {
			continue
		}
		if err != nil {
			if c.ctx.Err() != nil {
				return
			}
			if c.onError != nil {
				c.onError(err)
			}
			return
		}

		if len(vFrag) > 0 {
			if err := appendBufferWait(c.ctx, c.videoSB, vFrag); err != nil {
				if c.ctx.Err() != nil {
					return
				}
				if c.onError != nil {
					c.onError(err)
				}
				return
			}
		}
		if len(aFrag) > 0 && !c.audioSB.IsUndefined() && !c.audioSB.IsNull() {
			if err := appendBufferWait(c.ctx, c.audioSB, aFrag); err != nil {
				if c.ctx.Err() != nil {
					return
				}
				if c.onError != nil {
					c.onError(err)
				}
				return
			}
		}

		c.mu.Lock()
		if c.seekGen == gen {
			c.nextIdx = nextIdx + 1
		}
		c.mu.Unlock()

		// Yield a tick to the browser event loop so UI painting stays smooth
		// when consecutive segments are served from cache.
		select {
		case <-c.ctx.Done():
			return
		case <-time.After(time.Millisecond):
		}
	}
}

func (c *webMSEController) initSourceBuffers() error {
	if c.ctx.Err() != nil {
		return c.ctx.Err()
	}
	// Create all SourceBuffers BEFORE appending any initialization segment.
	// In Chromium MSE, appending the first init segment locks the MediaSource
	// track topology and causes subsequent addSourceBuffer calls to throw
	// QuotaExceededError.
	if err := jsTry(func() {
		c.videoSB = c.ms.Call("addSourceBuffer", c.seg.VideoMIMEType())
		if c.seg.HasAudio() {
			c.audioSB = c.ms.Call("addSourceBuffer", c.seg.AudioMIMEType())
		}
	}); err != nil {
		return fmt.Errorf("addSourceBuffer: %w", err)
	}
	if err := appendBufferWait(c.ctx, c.videoSB, c.seg.VideoInit()); err != nil {
		return fmt.Errorf("append video init: %w", err)
	}
	if c.seg.HasAudio() {
		if err := appendBufferWait(c.ctx, c.audioSB, c.seg.AudioInit()); err != nil {
			return fmt.Errorf("append audio init: %w", err)
		}
	}
	if hls, ok := c.seg.(*mvstream.Reader); ok {
		if err := c.alignHLSOrigin(hls); err != nil {
			return fmt.Errorf("align HLS presentation: %w", err)
		}
	}
	if d := c.seg.Duration().Seconds(); d > 0 {
		_ = jsTry(func() {
			if c.ms.Get("readyState").String() == "open" {
				c.ms.Set("duration", d)
			}
		})
	}
	return nil
}

// Some Apple VODs have nonzero initial presentation timestamps. MSE keeps
// them verbatim, leaving currentTime=0 permanently unbuffered. Measure the
// browser's post-edit-list origin on the small audio fragment, even for a
// mid-track quality switch. Shift both timelines by the same amount.
func (c *webMSEController) alignHLSOrigin(hls *mvstream.Reader) error {
	first, err := hls.PrimeAudio(c.ctx)
	if err != nil {
		return err
	}
	if err := appendBufferWait(c.ctx, c.audioSB, first); err != nil {
		return err
	}
	var start, end float64
	if err := jsTry(func() {
		br := c.audioSB.Get("buffered")
		start = br.Call("start", 0).Float()
		end = br.Call("end", br.Get("length").Int()-1).Float()
	}); err != nil {
		return err
	}
	if err := removeRangeWait(c.ctx, c.audioSB, 0, end); err != nil {
		return err
	}
	return jsTry(func() {
		c.audioSB.Set("timestampOffset", -start)
		c.videoSB.Set("timestampOffset", -start)
	})
}

func (c *webMSEController) isTimeBuffered(sec float64) bool {
	return bufferContains(c.videoSB, sec) && (!c.seg.HasAudio() || bufferContains(c.audioSB, sec))
}

func bufferContains(sb js.Value, sec float64) bool {
	if sb.IsUndefined() || sb.IsNull() {
		return false
	}
	var buffered bool
	_ = jsTry(func() {
		br := sb.Get("buffered")
		if br.IsUndefined() || br.IsNull() {
			return
		}
		n := br.Get("length").Int()
		for i := 0; i < n; i++ {
			if sec >= br.Call("start", i).Float()-0.1 && sec <= br.Call("end", i).Float()-0.25 {
				buffered = true
				return
			}
		}
	})
	return buffered
}

func (c *webMSEController) clearBuffers() {
	clearOne := func(sb js.Value) {
		if sb.IsUndefined() || sb.IsNull() {
			return
		}
		var (
			start, end float64
			hasRange   bool
		)
		_ = jsTry(func() {
			state := c.ms.Get("readyState").String()
			if state != "open" && state != "ended" {
				return
			}
			if state == "open" && sb.Get("updating").Bool() {
				sb.Call("abort")
			}
			br := sb.Get("buffered")
			if br.IsUndefined() || br.IsNull() || br.Get("length").Int() == 0 {
				return
			}
			start = br.Call("start", 0).Float()
			end = br.Call("end", br.Get("length").Int()-1).Float()
			hasRange = end > start
		})
		if hasRange {
			_ = removeRangeWait(c.ctx, sb, start, end)
		}
	}
	clearOne(c.videoSB)
	clearOne(c.audioSB)
}

func (c *webMSEController) evictOld(curPos float64) {
	cutoff := curPos - webMSEBehindKeepSec
	if cutoff <= 1 {
		return
	}
	evictOne := func(sb js.Value) {
		if sb.IsUndefined() || sb.IsNull() {
			return
		}
		var (
			start    float64
			hasRange bool
		)
		_ = jsTry(func() {
			state := c.ms.Get("readyState").String()
			if state != "open" && state != "ended" {
				return
			}
			br := sb.Get("buffered")
			if br.IsUndefined() || br.IsNull() || br.Get("length").Int() == 0 {
				return
			}
			start = br.Call("start", 0).Float()
			hasRange = cutoff > start+1
		})
		if hasRange {
			_ = removeRangeWait(c.ctx, sb, start, cutoff)
		}
	}
	evictOne(c.videoSB)
	evictOne(c.audioSB)
}

func (c *webMSEController) endOfStream() error {
	if c.ms.IsUndefined() || c.ms.IsNull() {
		return nil
	}
	if !c.videoSB.IsUndefined() && !c.videoSB.IsNull() {
		if err := waitSourceBufferIdle(c.ctx, c.videoSB); err != nil {
			return err
		}
	}
	if !c.audioSB.IsUndefined() && !c.audioSB.IsNull() {
		if err := waitSourceBufferIdle(c.ctx, c.audioSB); err != nil {
			return err
		}
	}
	return jsTry(func() {
		if c.ms.Get("readyState").String() == "open" {
			c.ms.Call("endOfStream")
		}
	})
}

func waitSourceBufferIdle(ctx context.Context, sb js.Value) error {
	var updating bool
	if err := jsTry(func() { updating = sb.Get("updating").Bool() }); err != nil {
		return err
	}
	if !updating {
		return nil
	}
	done := make(chan struct{}, 1)
	var fn js.Func
	fn = js.FuncOf(func(js.Value, []js.Value) any {
		select {
		case done <- struct{}{}:
		default:
		}
		return nil
	})
	if err := jsTry(func() { sb.Call("addEventListener", "updateend", fn) }); err != nil {
		fn.Release()
		return err
	}
	defer func() {
		_ = jsTry(func() { sb.Call("removeEventListener", "updateend", fn) })
		fn.Release()
	}()
	if err := jsTry(func() { updating = sb.Get("updating").Bool() }); err != nil {
		return err
	}
	if !updating {
		return nil
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-done:
		return nil
	}
}

func appendBufferWait(ctx context.Context, sb js.Value, data []byte) error {
	if len(data) == 0 {
		return nil
	}
	if err := waitSourceBufferIdle(ctx, sb); err != nil {
		return err
	}
	done := make(chan error, 1)
	var onEnd, onErr js.Func
	onEnd = js.FuncOf(func(js.Value, []js.Value) any {
		select {
		case done <- nil:
		default:
		}
		return nil
	})
	onErr = js.FuncOf(func(js.Value, []js.Value) any {
		select {
		case done <- errors.New("SourceBuffer appendBuffer error"):
		default:
		}
		return nil
	})
	var endAdded, errAdded bool
	if err := jsTry(func() {
		sb.Call("addEventListener", "updateend", onEnd)
		endAdded = true
		sb.Call("addEventListener", "error", onErr)
		errAdded = true
	}); err != nil {
		if endAdded {
			_ = jsTry(func() { sb.Call("removeEventListener", "updateend", onEnd) })
		}
		if errAdded {
			_ = jsTry(func() { sb.Call("removeEventListener", "error", onErr) })
		}
		onEnd.Release()
		onErr.Release()
		return err
	}
	defer func() {
		if endAdded {
			_ = jsTry(func() { sb.Call("removeEventListener", "updateend", onEnd) })
		}
		if errAdded {
			_ = jsTry(func() { sb.Call("removeEventListener", "error", onErr) })
		}
		onEnd.Release()
		onErr.Release()
	}()

	if err := jsTry(func() {
		arr := js.Global().Get("Uint8Array").New(len(data))
		js.CopyBytesToJS(arr, data)
		sb.Call("appendBuffer", arr)
	}); err != nil {
		return err
	}

	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-done:
		return err
	}
}

func removeRangeWait(ctx context.Context, sb js.Value, start, end float64) error {
	if end <= start {
		return nil
	}
	if err := waitSourceBufferIdle(ctx, sb); err != nil {
		return err
	}
	done := make(chan struct{}, 1)
	var onEnd js.Func
	onEnd = js.FuncOf(func(js.Value, []js.Value) any {
		select {
		case done <- struct{}{}:
		default:
		}
		return nil
	})
	if err := jsTry(func() { sb.Call("addEventListener", "updateend", onEnd) }); err != nil {
		onEnd.Release()
		return err
	}
	defer func() {
		_ = jsTry(func() { sb.Call("removeEventListener", "updateend", onEnd) })
		onEnd.Release()
	}()
	if err := jsTry(func() { sb.Call("remove", start, end) }); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-done:
		return nil
	}
}

func (a *App) closeWebVideo(s *webSession) {
	if s != nil && s.video != nil {
		s.video.close()
		s.video = nil
	}
	if a.view != nil && a.view.Player != nil {
		a.view.Player.Video.Set(nil)
		a.view.Player.NextVideo.Set(nil)
		a.view.Player.VideoSwitching.Set(false)
		a.view.Player.VideoSwitchFailed.Set(false)
		a.view.Player.VideoQuality.Set("")
		a.view.Player.VideoQualities.Set(nil)
	}
}

func (a *App) startWebVideoTrack(s *webSession, track listening.Track, quality string, resumePos time.Duration, autoplay bool) {
	a.startWebVideoSource(s, track, quality, resumePos, autoplay, true)
}

func (a *App) startWebVideoSource(s *webSession, track listening.Track, quality string, resumePos time.Duration, autoplay, enhanced bool) {
	sameTrack := s.video != nil && s.video.track.ID == track.ID && quality != ""
	var prevQuality string
	var prevVideo *webVideoPlayer
	if sameTrack {
		if s.trackCancel != nil {
			s.trackCancel()
			s.trackCancel = nil
		}
		prevVideo = s.video
		if a.view != nil && a.view.Player != nil {
			prevQuality = prevVideo.resolved.Quality
			a.view.Player.VideoQuality.Set(quality)
			a.view.Player.VideoSwitching.Set(true)
			a.view.Player.VideoSwitchFailed.Set(false)
		}
	} else {
		a.closeWebVideo(s)
	}
	c := a.store.Client()
	if c == nil {
		s.loading = false
		s.failure = "play"
		a.pushWebPlayerStatus(false)
		return
	}

	s.trackSeq++
	seq := s.trackSeq
	vctx, vcancel := context.WithCancel(s.ctx)
	s.trackCancel = vcancel
	if !sameTrack {
		s.loading = true
		s.playing = false
	}
	s.ended = false
	s.failure = ""
	s.wantPlaying = autoplay
	a.pushWebPlayerStatus(false)

	restoreOnSwitchFailure := func(category string) {
		if s.trackCancel != nil {
			s.trackCancel()
		}
		s.trackCancel = nil
		if sameTrack && prevVideo != nil && s.video == prevVideo {
			prevVideo.seq = seq
			a.view.Player.VideoSwitching.Set(false)
			a.view.Player.VideoSwitchFailed.Set(true)
			if prevQuality != "" && a.view != nil && a.view.Player != nil {
				a.view.Player.VideoQuality.Set(prevQuality)
			}
			s.loading = false
			if prevVideo.vp != nil && s.wantPlaying {
				prevVideo.vp.Play()
			}
			a.pollWebVideo(s)
			return
		}
		s.loading = false
		s.playing = false
		s.failure = category
		a.pushWebPlayerStatus(false)
	}

	startup := &mvstream.Startup{}
	if sameTrack && prevVideo.startup != nil {
		startup = prevVideo.startup
	}
	go func() {
		req := client.PlayerVideoResolveRequest{
			VideoID: track.ID, Storefront: track.Storefront, Quality: quality,
			Enhanced: enhanced && supportsBrowserMSE(`video/mp4; codecs="avc1.640028"`, `audio/mp4; codecs="mp4a.40.2"`),
		}
		if req.Enhanced {
			req.AVCOnly = !supportsBrowserMSE(`video/mp4; codecs="hvc1.1.6.L120.B0"`, "")
			req.AACOnly = !supportsBrowserMSE(`video/mp4; codecs="avc1.640028"`, `audio/mp4; codecs="ec-3"`)
		}
		res, err := c.ResolvePlayerVideo(vctx, req)
		var seg videoSegments
		if err == nil && res.Protocol == "hls" {
			hc := &http.Client{Transport: browsernet.MediaRoundTripper()}
			var reader *mvstream.Reader
			reader, err = mvstream.OpenWithStartup(vctx, hc, res.HLS, startup)
			if err == nil && supportsBrowserMSE(reader.VideoMIMEType(), reader.AudioMIMEType()) {
				seg = reader
			} else if vctx.Err() == nil && quality != "2160p" {
				// An exact profile may be unsupported despite the family
				// probe. Never give the element an encrypted playlist URL.
				req.Enhanced, req.AVCOnly, req.AACOnly = false, false, false
				res, err = c.ResolvePlayerVideo(vctx, req)
			} else if err == nil {
				err = errors.New("unsupported video profile")
			}
		}
		if err != nil {
			if errors.Is(err, context.Canceled) {
				return
			}
			a.postNoSync(func() {
				if a.player.session != s || s.trackSeq != seq || a.quitting {
					return
				}
				restoreOnSwitchFailure(webPlayerFailureCategory(err))
			})
			return
		}

		// For Classic streams, prepare the fMP4 segmenter and verify browser MSE support.
		if res.Protocol == "classic" {
			keys := make(map[string]amclassic.TrackKey, len(res.Keys))
			for _, k := range res.Keys {
				rk, kerr := base64.StdEncoding.DecodeString(k.Key)
				riv, ierr := base64.StdEncoding.DecodeString(k.IV)
				if kerr != nil || ierr != nil {
					err = errors.New("invalid classic video key material")
					break
				}
				keys[k.Track] = amclassic.TrackKey{Key: rk, IV: riv}
			}
			if err == nil {
				hc := &http.Client{Transport: browsernet.MediaRoundTripper()}
				seg, err = amclassic.OpenFMP4Segmenter(vctx, browserRangeSource{client: hc, url: res.MediaURL}, res.FileSize, keys, amclassic.FMP4Options{})
			}
			if err != nil {
				if errors.Is(err, context.Canceled) {
					return
				}
				a.postNoSync(func() {
					if a.player.session != s || s.trackSeq != seq || a.quitting {
						return
					}
					restoreOnSwitchFailure("play")
				})
				return
			}
		}

		// If the browser lacks standard MediaSource (e.g. iOS Safari), fall back
		// to the official cleartext preview URL; never hand an encrypted Classic
		// URL directly to the browser video element.
		useMSE := seg != nil && supportsBrowserMSE(seg.VideoMIMEType(), seg.AudioMIMEType())
		if res.Protocol != "preview" && !useMSE {
			if sameTrack {
				a.postNoSync(func() {
					if a.player.session == s && s.trackSeq == seq && !a.quitting {
						restoreOnSwitchFailure("quality")
					}
				})
				return
			}
			pres, perr := c.ResolvePlayerVideo(vctx, client.PlayerVideoResolveRequest{
				VideoID:    track.ID,
				Storefront: track.Storefront,
				Preview:    true,
			})
			if perr != nil || pres.MediaURL == "" {
				if errors.Is(perr, context.Canceled) {
					return
				}
				a.postNoSync(func() {
					if a.player.session != s || s.trackSeq != seq || a.quitting {
						return
					}
					restoreOnSwitchFailure("quality")
				})
				return
			}
			res = pres
			seg = nil
		}

		a.postNoSync(func() {
			if a.player.session != s || s.trackSeq != seq || a.quitting {
				vcancel()
				return
			}
			targetPos := resumePos
			if sameTrack && prevVideo != nil && prevVideo.vp != nil && (prevVideo.pendingPos == 0 || prevVideo.seekDone) {
				targetPos = prevVideo.vp.Position()
			}
			wvp := &webVideoPlayer{
				startup:    startup,
				seq:        seq,
				ctx:        vctx,
				cancel:     vcancel,
				track:      track,
				resolved:   res,
				quality:    quality,
				pendingPos: targetPos,
			}

			failed := func() {
				if wvp.resolved.Protocol == "hls" && quality != "2160p" {
					if !sameTrack {
						vcancel()
					}
					a.startWebVideoSource(s, track, quality, targetPos, s.wantPlaying, false)
					return
				}
				restoreOnSwitchFailure("play")
			}
			var openURL string
			if useMSE && seg != nil {
				onInitReady := func() {
					a.postNoSync(func() {
						if a.player.session != s || s.trackSeq != wvp.seq || vctx.Err() != nil || a.quitting || wvp.vp == nil {
							return
						}
						if wvp.pendingPos > 0 && !wvp.seekDone {
							wvp.seekDone = true
							wvp.vp.Seek(wvp.pendingPos)
						}
					})
				}
				ctrl, objURL, merr := newWebMSEController(vctx, seg, targetPos, onInitReady, func(err error) {
					a.postNoSync(func() {
						if a.player.session != s || vctx.Err() != nil || wvp.seq != s.trackSeq || a.quitting {
							return
						}
						if s.video != wvp {
							failed()
							return
						}
						if a.retryWebClassic(s, wvp) {
							return
						}
						s.loading = false
						s.playing = false
						s.failure = "play"
						a.pushWebPlayerStatus(false)
					})
				})
				if merr != nil {
					failed()
					return
				}
				wvp.mse = ctrl
				openURL = objURL
			} else {
				openURL = res.MediaURL
			}

			vp, oerr := video.OpenURL(openURL)
			if oerr != nil {
				wvp.close()
				failed()
				return
			}
			wvp.vp = vp
			if sameTrack {
				a.stageWebVideo(s, prevVideo, wvp, failed)
				return
			}
			a.publishWebVideo(s, wvp)
		})
	}()
}

// Keep the audible element alive until the replacement has actually
// decoded at the current clock. Only the UI goroutine touches either player.
func (a *App) stageWebVideo(s *webSession, old, next *webVideoPlayer, failed func()) {
	p := a.view.Player
	vp := next.vp
	vp.SetVolume(0)
	p.NextVideo.Set(vp)
	s.trackCancel = func() { p.NextVideo.Set(nil); next.close() }
	deadline := time.Now().Add(30 * time.Second)
	var h videoHandoff
	var poll func()
	poll = func() {
		if next.ctx.Err() != nil || a.player.session != s || s.trackSeq != next.seq || s.video != old || a.quitting {
			return
		}
		now := time.Now()
		if vp.Err() != nil || vp.Ended() || now.After(deadline) {
			failed()
			return
		}
		pos := old.vp.Position()
		if old.mse != nil {
			old.mse.updatePosition(pos)
		}
		if vp.Ready() && !vp.Buffering() && (next.pendingPos == 0 || next.seekDone) {
			seek, hold, ready := h.align(now, pos, vp.Position(), s.wantPlaying && old.vp.Playing() && !old.vp.Buffering())
			if ready {
				if !s.wantPlaying {
					vp.Pause()
					vp.Seek(pos)
				}
				a.publishWebVideo(s, next)
				return
			}
			if seek >= 0 {
				if next.mse != nil {
					next.mse.seek(seek)
				}
				vp.Seek(seek)
			}
			if hold && vp.Playing() {
				vp.Pause()
			} else if !hold && !vp.Playing() {
				vp.Play()
			}
		}
		time.AfterFunc(20*time.Millisecond, func() { a.postNoSync(poll) })
	}
	poll()
}

func (a *App) publishWebVideo(s *webSession, w *webVideoPlayer) {
	old := s.video
	s.video = w
	s.trackCancel = nil
	if old != nil {
		old.vp.SetVolume(0)
	}
	vol := a.playerVolume()
	w.vp.SetVolume(vol)
	w.vp.SetMuted(vol <= 0)
	if !s.wantPlaying {
		w.vp.Pause()
	}
	p := a.view.Player
	p.Video.Set(w.vp)
	p.VideoQuality.Set(w.resolved.Quality)
	p.VideoQualities.Set(w.resolved.Available)
	p.NextVideo.Set(nil)
	p.VideoSwitching.Set(false)
	old.close()
	a.pollWebVideo(s)
}

// isTypeSupported is advisory. A decoder or a CDN fetch can still fail
// asynchronously after the MediaSource has been attached.
func (a *App) retryWebClassic(s *webSession, w *webVideoPlayer) bool {
	if w.resolved.Protocol != "hls" || w.quality == "2160p" {
		return false
	}
	pos := w.pendingPos
	if w.vp != nil && (pos == 0 || w.seekDone) {
		pos = w.vp.Position()
	}
	a.closeWebVideo(s)
	a.startWebVideoSource(s, w.track, w.quality, pos, s.wantPlaying, false)
	return true
}

func (a *App) pollWebVideo(s *webSession) {
	if s == nil || s.video == nil || s.video.vp == nil || s.video.seq != s.trackSeq {
		return
	}
	wvp := s.video
	vp := wvp.vp
	if err := vp.Err(); err != nil && s.failure == "" {
		if a.retryWebClassic(s, wvp) {
			return
		}
		s.failure = "play"
		s.loading = false
		s.playing = false
	}
	if wvp.pendingPos > 0 && !wvp.seekDone && (vp.Ready() || vp.Duration() > 0) {
		wvp.seekDone = true
		vp.Seek(wvp.pendingPos)
	}
	if wvp.mse != nil && (wvp.pendingPos == 0 || wvp.seekDone) {
		wvp.mse.updatePosition(vp.Position())
	}
	if vp.Ended() && !wvp.endedSent && s.failure == "" {
		wvp.endedSent = true
		nextDisplay := s.order.AutoNext(s.displayIndex)
		if nextDisplay < 0 {
			s.playing = false
			s.loading = false
			s.ended = true
			a.pushWebPlayerStatus(false)
			return
		}
		if nextDisplay == s.displayIndex {
			wvp.endedSent = false
			s.ended = false
			a.seekWebVideo(s, 0)
			if s.wantPlaying {
				vp.Play()
			}
			return
		}
		a.startTrack(s, nextDisplay, true, false)
		return
	}
	if s.failure == "" {
		s.loading = !vp.Ready() || vp.Buffering()
		s.playing = vp.IsPlaying() && !vp.Ended()
		s.ended = vp.Ended()
	}
	a.pushWebPlayerStatus(false)
}

func (a *App) seekWebVideo(s *webSession, sec float64) {
	if s == nil || s.video == nil || s.video.vp == nil {
		return
	}
	if sec < 0 {
		sec = 0
	}
	target := time.Duration(sec * float64(time.Second))
	s.video.endedSent = false
	if s.video.mse != nil {
		s.video.mse.seek(target)
	}
	s.video.vp.Seek(target)
	a.pushWebPlayerStatus(false)
}

func (a *App) switchVideoQuality(quality string) {
	s := a.player.session
	if s == nil || s.video == nil || quality == "" {
		return
	}
	if s.video.resolved.Quality == quality {
		if s.trackCancel != nil {
			s.trackCancel()
			s.trackCancel = nil
			s.trackSeq++
			s.video.seq = s.trackSeq
			a.view.Player.VideoQuality.Set(quality)
			a.view.Player.VideoSwitching.Set(false)
		}
		return
	}
	pos := s.video.pendingPos
	if s.video.vp != nil && (s.video.pendingPos == 0 || s.video.seekDone) {
		pos = s.video.vp.Position()
	}
	a.startWebVideoTrack(s, s.video.track, quality, pos, s.wantPlaying)
}

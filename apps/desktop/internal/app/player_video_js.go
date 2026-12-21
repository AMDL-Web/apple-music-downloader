//go:build js

package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"syscall/js"
	"time"

	amclassic "github.com/SyngUp/amcore-hiro-go/classic"
	"github.com/SyngUp/amcore-hiro-go/subtitles"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/video"

	"amdl/apps/desktop/internal/listening"
	"amdl/apps/desktop/internal/playerstate"
	"amdl/internal/browsernet"
	"amdl/internal/mvstream"
)

type videoHost struct {
	webVideo         *webVideoPlayer
	videoCancel      context.CancelFunc
	videoSeq         uint64
	videoWantPlaying bool
	videoLoading     bool
	videoPlaying     bool
	videoEnded       bool
	videoFailure     string
	videoTickStop    chan struct{}
}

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
	startup      *mvstream.Startup
	seq          uint64
	ctx          context.Context
	cancel       context.CancelFunc
	track        listening.Track
	displayIndex int
	resolved     listening.ResolvedVideo
	quality      string
	audioGroup   string
	vp           *ui.VideoPlayer
	mse          *webMSEController // nil when playing cleartext preview URL
	pendingPos   time.Duration
	seekDone     bool
	endedSent    bool
	subs         videoSubtitleSession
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
	ctx           context.Context
	cancel        context.CancelFunc
	seg           videoSegments
	ms            js.Value
	objURL        string
	videoSB       js.Value
	audioSB       js.Value
	openCh        chan struct{}
	openOnce      sync.Once
	openFn        js.Func
	hasOpenFn     bool
	pumpWake      chan struct{}
	mu            sync.Mutex
	closed        bool
	nextIdx       int
	seqNum        uint32
	eosCalled     bool
	seekGen       uint64
	seekReq       *mseSeekRequest
	fetchCancel   context.CancelFunc
	posSec        float64
	cc            mvstream.CC1Collector
	lastOriginSet bool
	lastOrigin    time.Duration
	onCaptions    func([]subtitles.Cue)
	onMediaOrigin func(time.Duration)
	onInitReady   func()
	onError       func(error)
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

func newWebMSEController(parent context.Context, seg videoSegments, startPos time.Duration, onInitReady func(), onCaptions func([]subtitles.Cue), onMediaOrigin func(time.Duration), onError func(error)) (*webMSEController, string, error) {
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
		ctx:           ctx,
		cancel:        cancel,
		seg:           seg,
		ms:            ms,
		objURL:        objURL,
		openCh:        make(chan struct{}),
		pumpWake:      make(chan struct{}, 1),
		nextIdx:       seg.SegmentIndexForTime(startPos),
		seqNum:        1,
		posSec:        startPos.Seconds(),
		onCaptions:    onCaptions,
		onMediaOrigin: onMediaOrigin,
		onInitReady:   onInitReady,
		onError:       onError,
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
			if c.onCaptions != nil || c.onMediaOrigin != nil {
				if reader, ok := c.seg.(*mvstream.Reader); ok {
					if vSegIdx, vSegStart, ok := reader.VideoSegmentAtTimeline(nextIdx); ok {
						var cues []subtitles.Cue
						if fragOrigin, hasOrigin := reader.Video.SegmentOrigin(vFrag); hasOrigin {
							cues = c.cc.ObserveOriginWithDuration(vSegIdx, vSegStart, reader.VideoSegmentDuration(vSegIdx), fragOrigin)
							if c.onMediaOrigin != nil {
								if origin, has := c.cc.Origin(); has && (!c.lastOriginSet || origin != c.lastOrigin) {
									c.lastOriginSet = true
									c.lastOrigin = origin
									c.onMediaOrigin(origin)
								}
							}
						}
						if c.onCaptions != nil {
							if pkts, cerr := reader.Video.ExtractCC1(vFrag); cerr == nil && len(pkts) > 0 {
								cues = c.cc.Add(vSegIdx, pkts)
							}
							if len(cues) > 0 {
								c.onCaptions(cues)
							}
						}
					}
				}
			}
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

func (a *App) hasActiveVideoSession() bool {
	return a.player.webVideo != nil || a.player.videoCancel != nil
}

func (a *App) toggleVideoWindow() {}

func (a *App) videoCapabilities() listening.VideoCapabilities {
	enhanced := supportsBrowserMSE(`video/mp4; codecs="avc1.640028"`, `audio/mp4; codecs="mp4a.40.2"`)
	if !enhanced {
		return listening.VideoCapabilities{}
	}
	return listening.VideoCapabilities{
		Enhanced: true,
		AVCOnly:  !supportsBrowserMSE(`video/mp4; codecs="hvc1.1.6.L120.B0"`, ""),
		AACOnly:  !supportsBrowserMSE(`video/mp4; codecs="avc1.640028"`, `audio/mp4; codecs="ec-3"`),
	}
}

func (a *App) activeVideoForChoices() (activeVideoChoices, bool) {
	wvp := a.player.webVideo
	if wvp == nil {
		return activeVideoChoices{}, false
	}
	return activeVideoChoices{
		ctx:         wvp.ctx,
		track:       wvp.track,
		resolved:    wvp.resolved,
		stillActive: func() bool { return a.player.webVideo == wvp },
	}, true
}

func (a *App) activeVideoForSubtitles() (activeVideoSubtitles, bool) {
	wvp := a.player.webVideo
	if wvp == nil {
		return activeVideoSubtitles{}, false
	}
	hc := wvp.resolved.HTTPClient
	if hc == nil {
		hc = &http.Client{Transport: browsernet.MediaRoundTripper()}
	}
	return activeVideoSubtitles{
		ctx:         wvp.ctx,
		subs:        &wvp.subs,
		httpClient:  hc,
		stillActive: func() bool { return a.player.webVideo == wvp },
	}, true
}

func (a *App) stopWebVideoTicker() {
	if a.player.videoTickStop != nil {
		close(a.player.videoTickStop)
		a.player.videoTickStop = nil
	}
}

func (a *App) startWebVideoTicker(seq uint64) {
	a.stopWebVideoTicker()
	stop := make(chan struct{})
	a.player.videoTickStop = stop
	go func() {
		tk := time.NewTicker(videoSubtitleTick)
		defer tk.Stop()
		var subTick uint8
		for {
			select {
			case <-stop:
				return
			case <-tk.C:
				a.postNoSync(func() {
					if a.player.videoTickStop != stop || a.quitting {
						return
					}
					if a.player.videoSeq == seq && a.player.webVideo != nil {
						subsActive := a.view != nil && a.view.Player != nil && a.view.Player.VideoSubtitleID.Peek() != ""
						if !videoTickShouldPoll(subsActive, &subTick) {
							return
						}
						a.pollWebVideo(a.player.mixed)
					}
				})
			}
		}
	}()
}

func (a *App) stopVideoSessionOnly() {
	a.stopWebVideoTicker()
	if a.player.videoCancel != nil {
		a.player.videoCancel()
		a.player.videoCancel = nil
	}
	a.player.videoSeq++
	if a.player.webVideo != nil {
		a.player.webVideo.close()
		a.player.webVideo = nil
	}
	a.player.videoLoading = false
	a.player.videoPlaying = false
	a.player.videoEnded = false
	a.player.videoFailure = ""
	if a.view != nil && a.view.Player != nil {
		a.view.Player.Video.Set(nil)
		a.view.Player.NextVideo.Set(nil)
		a.view.Player.VideoSwitching.Set(false)
		a.view.Player.VideoSwitchFailed.Set(false)
		a.view.Player.VideoQuality.Set("")
		a.view.Player.VideoFallbackReason.Set("")
		a.view.Player.VideoQualities.Set(nil)
		a.view.Player.VideoStreamID.Set("")
		a.view.Player.VideoStreams.Set(nil)
		a.view.Player.VideoAudioGroup.Set("")
		a.view.Player.VideoAudioTracks.Set(nil)
		a.view.Player.VideoSubtitles.Set(nil)
		a.view.Player.VideoSubtitleID.Set("")
		a.view.Player.VideoSubtitleCues.Set(nil)
		a.view.Player.VideoChoicesLoading.Set(false)
	}
}

func (a *App) pushWebVideoStatus(mq *mixedQueue) {
	wvp := a.player.webVideo
	var track listening.Track
	displayIndex := 0
	if wvp != nil {
		track = wvp.track
		displayIndex = wvp.displayIndex
	} else if mq != nil {
		if cur, ok := mq.current(); ok {
			track = cur
		}
		displayIndex = mq.displayIndex
	}
	st := listening.Status{
		ID:       track.ID,
		Index:    displayIndex,
		Volume:   a.playerVolume(),
		Loading:  a.player.videoLoading,
		Playing:  a.player.videoPlaying,
		Ended:    a.player.videoEnded,
		Failure:  a.player.videoFailure,
		Duration: track.Duration,
	}
	if wvp != nil {
		st.Codec = wvp.resolved.Codec
		st.Signal = playerstate.Signal{Quality: wvp.resolved.Quality}
		if wvp.resolved.Duration > 0 {
			st.Duration = wvp.resolved.Duration
		}
		if wvp.vp != nil && a.player.videoFailure == "" {
			if d := wvp.vp.Duration(); d > 0 {
				st.Duration = d
			}
			st.Position = wvp.vp.Position()
			if wvp.pendingPos > 0 && !wvp.seekDone && st.Position == 0 {
				st.Position = wvp.pendingPos
			}
		} else if a.player.videoFailure == "" {
			st.Position = wvp.pendingPos
		}
	}
	if mq != nil {
		st.Shuffle = mq.order.Shuffle
		st.Repeat = mq.order.Repeat
	}
	a.pushMixedStatus(mq, st)
}

func (a *App) syncVideoMixedOrder(mq *mixedQueue) bool {
	if !a.hasActiveVideoSession() {
		return false
	}
	if a.player.webVideo != nil {
		a.player.webVideo.displayIndex = mq.displayIndex
	}
	a.pushWebVideoStatus(mq)
	return true
}

func (a *App) handleVideoCommand(mq *mixedQueue, action string, value float64) bool {
	wvp := a.player.webVideo
	if wvp == nil && a.player.videoCancel == nil {
		return false
	}
	switch action {
	case "volume":
		a.setPlayerVolume(value)
		a.scheduleBrowserPlayerPrefsSave()
		a.scheduleVolumeStateSave()
		vol := a.playerVolume()
		if wvp != nil && wvp.vp != nil {
			wvp.vp.SetVolume(vol)
			wvp.vp.SetMuted(vol <= 0)
		}
		a.pushWebVideoStatus(mq)
		return true
	case "pause":
		a.player.videoWantPlaying = false
		if wvp != nil && wvp.vp != nil {
			wvp.vp.Pause()
		}
		a.player.videoPlaying = false
		a.pushWebVideoStatus(mq)
		return true
	case "resume":
		a.player.videoWantPlaying = true
		if wvp != nil {
			wvp.endedSent = false
			if wvp.vp != nil {
				wvp.vp.Play()
			}
		}
		a.pushWebVideoStatus(mq)
		return true
	case "seek":
		a.seekWebVideo(mq, value)
		return true
	case "previous":
		if wvp != nil && wvp.vp != nil && wvp.vp.Position() > 3*time.Second {
			a.seekWebVideo(mq, 0)
			return true
		}
		if mq != nil {
			if prevIdx := mq.order.Step(mq.displayIndex, -1); prevIdx >= 0 {
				a.startMixedDisplayIndex(mq, prevIdx, "", 0)
			} else if wvp != nil && wvp.vp != nil {
				a.seekWebVideo(mq, 0)
			}
			return true
		}
		return false
	}
	return false
}

func (a *App) startVideoTrack(mq *mixedQueue, track listening.Track, displayIndex int, quality string, resumePos time.Duration, autoplay bool) {
	var audioGroup string
	if quality != "" && a.player.webVideo != nil && a.player.webVideo.track.ID == track.ID {
		audioGroup = a.player.webVideo.resolved.AudioGroup
	}
	a.startWebVideoSourceWithAudio(mq, track, displayIndex, quality, audioGroup, resumePos, autoplay, true)
}

func (a *App) startWebVideoSource(mq *mixedQueue, track listening.Track, displayIndex int, quality string, resumePos time.Duration, autoplay, enhanced bool) {
	a.startWebVideoSourceWithAudio(mq, track, displayIndex, quality, "", resumePos, autoplay, enhanced)
}

func (a *App) startWebVideoSourceWithAudio(mq *mixedQueue, track listening.Track, displayIndex int, quality, audioGroup string, resumePos time.Duration, autoplay, enhanced bool) {
	reqQuality, reqStreamID := splitVideoTarget(quality)
	reqAudioGroup := strings.TrimSpace(audioGroup)
	sameTrack := a.player.webVideo != nil && a.player.webVideo.track.ID == track.ID && (quality != "" || reqAudioGroup != "")
	var prevQuality, prevStreamID, prevAudioGroup string
	var prevVideo *webVideoPlayer
	if sameTrack {
		if a.player.videoCancel != nil {
			a.player.videoCancel()
			a.player.videoCancel = nil
		}
		prevVideo = a.player.webVideo
		if a.view != nil && a.view.Player != nil {
			prevQuality = prevVideo.resolved.Quality
			prevStreamID = prevVideo.resolved.StreamID
			prevAudioGroup = prevVideo.resolved.AudioGroup
			if reqQuality != "" {
				a.view.Player.VideoQuality.Set(reqQuality)
			}
			if reqStreamID != "" {
				a.view.Player.VideoStreamID.Set(reqStreamID)
			}
			if reqAudioGroup != "" {
				a.view.Player.VideoAudioGroup.Set(reqAudioGroup)
			}
			a.view.Player.VideoSwitching.Set(true)
			a.view.Player.VideoSwitchFailed.Set(false)
		}
	} else {
		a.stopVideoSessionOnly()
	}
	lib := a.player.library
	if lib == nil {
		a.player.videoLoading = false
		a.player.videoFailure = "play"
		a.pushWebVideoStatus(mq)
		return
	}

	a.player.videoSeq++
	seq := a.player.videoSeq
	vctx, vcancel := context.WithCancel(context.Background())
	a.player.videoCancel = vcancel
	if !sameTrack {
		a.player.videoLoading = true
		a.player.videoPlaying = false
	}
	a.player.videoEnded = false
	a.player.videoFailure = ""
	a.player.videoWantPlaying = autoplay
	a.pushWebVideoStatus(mq)

	restoreOnSwitchFailure := func(category string) {
		if a.player.videoCancel != nil {
			a.player.videoCancel()
		}
		a.player.videoCancel = nil
		if sameTrack && prevVideo != nil && a.player.webVideo == prevVideo {
			prevVideo.seq = seq
			if a.view != nil && a.view.Player != nil {
				a.view.Player.VideoSwitching.Set(false)
				a.view.Player.VideoSwitchFailed.Set(true)
				if prevQuality != "" {
					a.view.Player.VideoQuality.Set(prevQuality)
				}
				a.view.Player.VideoStreamID.Set(prevStreamID)
				a.view.Player.VideoAudioGroup.Set(prevAudioGroup)
			}
			a.player.videoLoading = false
			if prevVideo.vp != nil && a.player.videoWantPlaying {
				prevVideo.vp.Play()
			}
			a.startWebVideoTicker(prevVideo.seq)
			a.pollWebVideo(mq)
			return
		}
		a.player.videoLoading = false
		a.player.videoPlaying = false
		a.player.videoFailure = category
		a.pushWebVideoStatus(mq)
	}

	startup := &mvstream.Startup{}
	if sameTrack && prevVideo.startup != nil {
		startup = prevVideo.startup
	}
	caps := a.videoCapabilities()
	go func() {
		req := mvstream.Request{
			VideoID:    track.ID,
			Account:    track.Account,
			Storefront: track.Storefront,
			Quality:    reqQuality,
			StreamID:   reqStreamID,
			AudioGroup: reqAudioGroup,
			Enhanced:   enhanced && caps.Enhanced,
		}
		if req.Enhanced {
			req.AVCOnly = caps.AVCOnly
			req.AACOnly = caps.AACOnly
		}
		res, err := lib.ResolveVideo(vctx, req)
		hc := res.HTTPClient
		if hc == nil {
			hc = &http.Client{Transport: browsernet.MediaRoundTripper()}
		}
		var seg videoSegments
		if err == nil && res.Protocol == "hls" {
			var reader *mvstream.Reader
			reader, err = mvstream.OpenWithStartup(vctx, hc, res.HLS, startup)
			if err == nil && supportsBrowserMSE(reader.VideoMIMEType(), reader.AudioMIMEType()) {
				seg = reader
			} else if vctx.Err() == nil && reqQuality != "2160p" && reqStreamID == "" {
				// An exact profile may be unsupported despite the family
				// probe. Never give the element an encrypted playlist URL.
				req.Enhanced, req.AVCOnly, req.AACOnly, req.AudioGroup = false, false, false, ""
				res, err = lib.ResolveVideo(vctx, req)
				if res.HTTPClient != nil {
					hc = res.HTTPClient
				}
			} else if err == nil {
				err = errors.New("unsupported video profile")
			}
		}
		if err != nil {
			if errors.Is(err, context.Canceled) {
				return
			}
			a.postNoSync(func() {
				if a.player.mixed != mq || a.player.videoSeq != seq || a.quitting {
					return
				}
				restoreOnSwitchFailure(listening.ClassifyVideoError(err))
			})
			return
		}

		// For Classic streams, prepare the fMP4 segmenter and verify browser MSE support.
		if res.Protocol == "classic" {
			seg, err = amclassic.OpenFMP4Segmenter(vctx, browserRangeSource{client: hc, url: res.MediaURL}, res.FileSize, res.Keys, amclassic.FMP4Options{})
			if err != nil {
				if errors.Is(err, context.Canceled) {
					return
				}
				a.postNoSync(func() {
					if a.player.mixed != mq || a.player.videoSeq != seq || a.quitting {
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
					if a.player.mixed == mq && a.player.videoSeq == seq && !a.quitting {
						restoreOnSwitchFailure("quality")
					}
				})
				return
			}
			pres, perr := lib.ResolveVideo(vctx, mvstream.Request{
				VideoID:    track.ID,
				Account:    track.Account,
				Storefront: track.Storefront,
				Preview:    true,
			})
			if perr != nil || pres.MediaURL == "" {
				if errors.Is(perr, context.Canceled) {
					return
				}
				a.postNoSync(func() {
					if a.player.mixed != mq || a.player.videoSeq != seq || a.quitting {
						return
					}
					restoreOnSwitchFailure("quality")
				})
				return
			}
			pres.FallbackReason = "browser"
			res = pres
			seg = nil
		}

		a.postNoSync(func() {
			if a.player.mixed != mq || a.player.videoSeq != seq || a.quitting {
				vcancel()
				return
			}
			targetPos := resumePos
			if sameTrack && prevVideo != nil && prevVideo.vp != nil && (prevVideo.pendingPos == 0 || prevVideo.seekDone) {
				targetPos = prevVideo.vp.Position()
			}
			wvp := &webVideoPlayer{
				startup:      startup,
				seq:          seq,
				ctx:          vctx,
				cancel:       vcancel,
				track:        track,
				displayIndex: displayIndex,
				resolved:     res,
				quality:      quality,
				audioGroup:   reqAudioGroup,
				pendingPos:   targetPos,
			}

			failed := func() {
				if wvp.resolved.Protocol == "hls" && reqQuality != "2160p" && reqStreamID == "" {
					if !sameTrack {
						vcancel()
					}
					a.startWebVideoSourceWithAudio(mq, track, displayIndex, quality, "", targetPos, a.player.videoWantPlaying, false)
					return
				}
				restoreOnSwitchFailure("play")
			}
			var openURL string
			if useMSE && seg != nil {
				onInitReady := func() {
					a.postNoSync(func() {
						if a.player.mixed != mq || a.player.videoSeq != wvp.seq || vctx.Err() != nil || a.quitting || wvp.vp == nil {
							return
						}
						if wvp.pendingPos > 0 && !wvp.seekDone {
							wvp.seekDone = true
							wvp.vp.Seek(wvp.pendingPos)
						}
					})
				}
				onCaptions := func(cues []subtitles.Cue) {
					a.postNoSync(func() {
						if a.quitting {
							return
						}
						activeID := ""
						if a.player.webVideo == wvp && a.view != nil && a.view.Player != nil {
							activeID = a.view.Player.VideoSubtitleID.Peek()
						}
						if updated, apply := wvp.subs.onLiveCaptions(cues, activeID); apply {
							a.view.Player.VideoSubtitleCues.Set(updated)
						}
					})
				}
				onMediaOrigin := func(origin time.Duration) {
					a.postNoSync(func() {
						if a.quitting {
							return
						}
						activeID := ""
						if a.player.webVideo == wvp && a.view != nil && a.view.Player != nil {
							activeID = a.view.Player.VideoSubtitleID.Peek()
						}
						if cues, apply := wvp.subs.onMediaOrigin(origin, activeID); apply {
							a.view.Player.VideoSubtitleCues.Set(cues)
						}
					})
				}
				ctrl, objURL, merr := newWebMSEController(vctx, seg, targetPos, onInitReady, onCaptions, onMediaOrigin, func(err error) {
					a.postNoSync(func() {
						if a.player.mixed != mq || vctx.Err() != nil || wvp.seq != a.player.videoSeq || a.quitting {
							return
						}
						if a.player.webVideo != wvp {
							failed()
							return
						}
						if a.retryWebClassic(mq, wvp) {
							return
						}
						a.player.videoLoading = false
						a.player.videoPlaying = false
						a.player.videoFailure = "play"
						a.pushWebVideoStatus(mq)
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
				a.stageWebVideo(mq, prevVideo, wvp, failed)
				return
			}
			a.publishWebVideo(mq, wvp)
		})
	}()
}

// Keep the audible element alive until the replacement has actually
// decoded at the current clock. Only the UI goroutine touches either player.
func (a *App) stageWebVideo(mq *mixedQueue, old, next *webVideoPlayer, failed func()) {
	p := a.view.Player
	vp := next.vp
	vp.SetVolume(0)
	p.NextVideo.Set(vp)
	a.player.videoCancel = func() { p.NextVideo.Set(nil); next.close() }
	deadline := time.Now().Add(30 * time.Second)
	var h videoHandoff
	var poll func()
	poll = func() {
		if next.ctx.Err() != nil || a.player.mixed != mq || a.player.videoSeq != next.seq || a.player.webVideo != old || a.quitting {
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
			seek, hold, ready := h.align(now, pos, vp.Position(), a.player.videoWantPlaying && old.vp.Playing() && !old.vp.Buffering())
			if ready {
				if !a.player.videoWantPlaying {
					vp.Pause()
					vp.Seek(pos)
				}
				a.publishWebVideo(mq, next)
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

func (a *App) publishWebVideo(mq *mixedQueue, w *webVideoPlayer) {
	old := a.player.webVideo
	a.player.webVideo = w
	a.player.videoCancel = nil
	if old != nil {
		old.vp.SetVolume(0)
	}
	vol := a.playerVolume()
	w.vp.SetVolume(vol)
	w.vp.SetMuted(vol <= 0)
	if !a.player.videoWantPlaying {
		w.vp.Pause()
	}
	p := a.view.Player
	p.Video.Set(w.vp)
	p.VideoQuality.Set(w.resolved.Quality)
	p.VideoFallbackReason.Set(w.resolved.FallbackReason)
	p.VideoStreamID.Set(w.resolved.StreamID)
	p.VideoAudioGroup.Set(w.resolved.AudioGroup)
	if len(w.resolved.Available) > 0 {
		p.VideoQualities.Set(w.resolved.Available)
	}
	if len(w.resolved.Streams) > 0 {
		p.VideoStreams.Set(mergeVideoStreams(p.VideoStreams.Peek(), w.resolved.Streams))
	}
	if len(w.resolved.AudioTracks) > 0 {
		p.VideoAudioTracks.Set(w.resolved.AudioTracks)
	}
	a.applyPublishedVideoSubtitles(&w.subs, w.resolved.Subtitles)
	p.VideoChoicesLoading.Set(false)
	p.NextVideo.Set(nil)
	p.VideoSwitching.Set(false)
	old.close()
	a.startWebVideoTicker(w.seq)
	a.pollWebVideo(mq)
}

// isTypeSupported is advisory. A decoder or a CDN fetch can still fail
// asynchronously after the MediaSource has been attached.
func (a *App) retryWebClassic(mq *mixedQueue, w *webVideoPlayer) bool {
	reqQuality, reqStreamID := splitVideoTarget(w.quality)
	if w.resolved.Protocol != "hls" || reqQuality == "2160p" || reqStreamID != "" {
		return false
	}
	pos := w.pendingPos
	if w.vp != nil && (pos == 0 || w.seekDone) {
		pos = w.vp.Position()
	}
	a.stopVideoSessionOnly()
	a.startWebVideoSourceWithAudio(mq, w.track, w.displayIndex, w.quality, "", pos, a.player.videoWantPlaying, false)
	return true
}

func (a *App) pollWebVideo(mq *mixedQueue) {
	wvp := a.player.webVideo
	if wvp == nil || wvp.vp == nil || wvp.seq != a.player.videoSeq {
		return
	}
	vp := wvp.vp
	if err := vp.Err(); err != nil && a.player.videoFailure == "" {
		if a.retryWebClassic(mq, wvp) {
			return
		}
		a.player.videoFailure = "play"
		a.player.videoLoading = false
		a.player.videoPlaying = false
	}
	if wvp.pendingPos > 0 && !wvp.seekDone && (vp.Ready() || vp.Duration() > 0) {
		wvp.seekDone = true
		vp.Seek(wvp.pendingPos)
	}
	if wvp.mse != nil && (wvp.pendingPos == 0 || wvp.seekDone) {
		wvp.mse.updatePosition(vp.Position())
	}
	if vp.Ended() && !wvp.endedSent && a.player.videoFailure == "" {
		wvp.endedSent = true
		if mq != nil && mq.order.Repeat == 1 {
			wvp.endedSent = false
			a.player.videoEnded = false
			a.seekWebVideo(mq, 0)
			if a.player.videoWantPlaying {
				vp.Play()
			}
			return
		}
		nextDisplay := -1
		if mq != nil {
			nextDisplay = mq.order.AutoNext(mq.displayIndex)
		}
		if nextDisplay < 0 {
			a.player.videoPlaying = false
			a.player.videoLoading = false
			a.player.videoEnded = true
			a.pushWebVideoStatus(mq)
			return
		}
		a.startMixedDisplayIndex(mq, nextDisplay, "", 0)
		return
	}
	if a.player.videoFailure == "" {
		a.player.videoLoading = !vp.Ready() || vp.Buffering()
		a.player.videoPlaying = vp.IsPlaying() && !vp.Ended()
		a.player.videoEnded = vp.Ended()
	}
	a.pushWebVideoStatus(mq)
}

func (a *App) seekWebVideo(mq *mixedQueue, sec float64) {
	wvp := a.player.webVideo
	if wvp == nil || wvp.vp == nil {
		return
	}
	if sec < 0 {
		sec = 0
	}
	target := time.Duration(sec * float64(time.Second))
	wvp.endedSent = false
	if wvp.mse != nil {
		wvp.mse.seek(target)
	}
	wvp.vp.Seek(target)
	a.pushWebVideoStatus(mq)
	a.syncPlayerSeekSnapshot(target.Seconds())
}

func (a *App) cancelWebVideoSwitch(mq *mixedQueue, wvp *webVideoPlayer) {
	if a.player.videoCancel == nil {
		return
	}
	a.player.videoCancel()
	a.player.videoCancel = nil
	a.player.videoSeq++
	wvp.seq = a.player.videoSeq
	if a.view != nil && a.view.Player != nil {
		a.view.Player.VideoQuality.Set(wvp.resolved.Quality)
		a.view.Player.VideoFallbackReason.Set(wvp.resolved.FallbackReason)
		a.view.Player.VideoStreamID.Set(wvp.resolved.StreamID)
		a.view.Player.VideoAudioGroup.Set(wvp.resolved.AudioGroup)
		a.view.Player.VideoSwitching.Set(false)
	}
	a.startWebVideoTicker(wvp.seq)
	a.pollWebVideo(mq)
}

func (a *App) switchVideoQuality(quality string) {
	wvp := a.player.webVideo
	mq := a.player.mixed
	if wvp == nil || mq == nil || quality == "" {
		return
	}
	reqQuality, reqStreamID := splitVideoTarget(quality)
	same := (reqStreamID != "" && wvp.resolved.StreamID == reqStreamID) ||
		(reqStreamID == "" && wvp.resolved.Quality == reqQuality)
	if same {
		a.cancelWebVideoSwitch(mq, wvp)
		return
	}
	pos := wvp.pendingPos
	if wvp.vp != nil && (wvp.pendingPos == 0 || wvp.seekDone) {
		pos = wvp.vp.Position()
	}
	a.startVideoTrack(mq, wvp.track, wvp.displayIndex, quality, pos, a.player.videoWantPlaying)
}

func (a *App) switchVideoAudio(audioGroup string) {
	wvp := a.player.webVideo
	mq := a.player.mixed
	ag := strings.TrimSpace(audioGroup)
	if wvp == nil || mq == nil || ag == "" || wvp.resolved.Protocol != "hls" {
		return
	}
	if strings.EqualFold(wvp.resolved.AudioGroup, ag) {
		a.cancelWebVideoSwitch(mq, wvp)
		return
	}
	target := wvp.resolved.StreamID
	if target == "" {
		target = wvp.resolved.Quality
	}
	pos := wvp.pendingPos
	if wvp.vp != nil && (wvp.pendingPos == 0 || wvp.seekDone) {
		pos = wvp.vp.Position()
	}
	a.startWebVideoSourceWithAudio(mq, wvp.track, wvp.displayIndex, target, ag, pos, a.player.videoWantPlaying, true)
}

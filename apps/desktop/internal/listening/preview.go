package listening

import (
	"bytes"
	"container/list"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/SyngUp/amcore-hiro-go/player/audio"
	_ "github.com/egoist/mygo/audio/aac"
	mygomp4 "github.com/egoist/mygo/audio/mp4"
)

const (
	defaultPreviewCacheBytes = 10 << 20 // 10 MiB compressed .m4a LRU cap
	previewMaxEntryBytes     = 4 << 20  // 30s 256kbps AAC preview is ~1 MiB
	defaultPreviewMaxVolume  = 0.50
	defaultPreviewFadeDur    = 500 * time.Millisecond
	defaultPreviewFadeTick   = 16 * time.Millisecond
	previewFetchTimeout      = 20 * time.Second
	previewPrefetchParallel  = 2
)

// PreviewCandidate is an audio preview option for a Highlight Reel slide.
type PreviewCandidate struct {
	TrackID string
	URL     string
}

// SlidePreviewRequest describes a Highlight Reel slide's candidate preview
// tracks in priority order. Leave Candidates empty for silent slides (Cover,
// Share).
type SlidePreviewRequest struct {
	SlideKey   string
	Candidates []PreviewCandidate
}

// AssignedSlidePreview is the deduplicated preview track selected for a slide.
type AssignedSlidePreview struct {
	SlideKey string
	TrackID  string
	URL      string
}

// AssignSlidePreviews implements Apple Replay's greedy slide track
// deduplicator (IPe/ko): each slide receives the first playable candidate
// whose track has not yet been assigned to an earlier slide, falling back to
// its first playable candidate if all candidates were already used.
func AssignSlidePreviews(slides []SlidePreviewRequest) []AssignedSlidePreview {
	out := make([]AssignedSlidePreview, len(slides))
	used := make(map[string]struct{}, len(slides))
	for i, slide := range slides {
		out[i].SlideKey = slide.SlideKey
		var fallback *PreviewCandidate
		for j := range slide.Candidates {
			cand := &slide.Candidates[j]
			u := strings.TrimSpace(cand.URL)
			if u == "" {
				continue
			}
			if fallback == nil {
				fallback = cand
			}
			key := strings.TrimSpace(cand.TrackID)
			if key == "" {
				key = u
			}
			if _, taken := used[key]; taken {
				continue
			}
			used[key] = struct{}{}
			out[i].TrackID = strings.TrimSpace(cand.TrackID)
			out[i].URL = u
			fallback = nil
			break
		}
		if fallback != nil {
			out[i].TrackID = strings.TrimSpace(fallback.TrackID)
			out[i].URL = strings.TrimSpace(fallback.URL)
		}
	}
	return out
}

// PreviewDeckOptions configures a Replay Highlight Reel preview deck.
type PreviewDeckOptions struct {
	Transport   http.RoundTripper
	CacheBytes  int64         // bounded compressed-byte LRU cap; defaults to 10 MiB
	MaxVolume   float64       // linear volume cap; defaults to 0.50
	FadeDur     time.Duration // crossfade ramp duration; defaults to 500ms
	FadeTick    time.Duration // fade ticker interval; defaults to 16ms
	OnExclusive func()        // invoked if audio.ErrExclusive blocks preview start

	// newVoice overrides AAC/MP4 decoding + audio.NewPlayer in unit tests.
	newVoice func(compressed []byte) (previewVoice, error)
}

type previewVoice interface {
	Start(fadeIn time.Duration) error
	Pause()
	Close()
	SetLoop(loop bool)
	SetVolume(v float64)
	Volume() float64
	Playing() bool
}

type audioPreviewVoice struct {
	p *audio.Player
}

func (v audioPreviewVoice) Start(fadeIn time.Duration) error { return v.p.Start(fadeIn) }
func (v audioPreviewVoice) Pause()                           { v.p.Pause() }
func (v audioPreviewVoice) Close()                           { v.p.Close() }
func (v audioPreviewVoice) SetLoop(loop bool)                { v.p.SetLoop(loop) }
func (v audioPreviewVoice) SetVolume(vol float64)            { v.p.SetVolume(vol) }
func (v audioPreviewVoice) Volume() float64                  { return v.p.Volume() }
func (v audioPreviewVoice) Playing() bool                    { return v.p.Playing() }

func decodePreviewVoice(compressed []byte) (previewVoice, error) {
	dec, err := mygomp4.NewDecoder(bytes.NewReader(compressed))
	if err != nil {
		return nil, err
	}
	return audioPreviewVoice{p: audio.NewPlayer(dec)}, nil
}

type previewSlot struct {
	url   string
	voice previewVoice
	vol   float64
}

type previewInflight struct {
	done    chan struct{}
	cancel  context.CancelFunc
	waiters int
	data    []byte
	err     error
}

// PreviewDeck plays 30-second unencrypted AAC (.m4a) previews for Replay
// Highlight Reel slides with 500ms linear crossfades, bounded compressed-byte
// LRU caching, exclusive-output safety, and background pause/resume.
type PreviewDeck struct {
	ctx         context.Context
	cancel      context.CancelFunc
	client      *http.Client
	maxVolume   float64
	fadeDur     time.Duration
	fadeTick    time.Duration
	onExclusive func()
	waitOut     func(context.Context) error
	newVoice    func([]byte) (previewVoice, error)
	prefetchSem chan struct{}

	mu               sync.Mutex
	closed           bool
	muted            bool
	bgPaused         bool
	exclusiveBlocked bool
	stopped          bool
	currentURL       string
	playSeq          uint64
	playCancel       context.CancelFunc
	active           *previewSlot
	outgoing         []*previewSlot
	fading           bool
	cache            *previewLRU
	inflight         map[string]*previewInflight

	wg sync.WaitGroup
}

// NewPreviewDeck creates a Highlight Reel preview deck ready for playback and
// stage-2 prefetching.
func NewPreviewDeck(opts PreviewDeckOptions) *PreviewDeck {
	rt := opts.Transport
	if rt == nil {
		rt = defaultPreviewTransport()
	}
	cacheBytes := opts.CacheBytes
	if cacheBytes <= 0 {
		cacheBytes = defaultPreviewCacheBytes
	}
	maxVol := opts.MaxVolume
	if maxVol <= 0 || maxVol > 1 {
		maxVol = defaultPreviewMaxVolume
	}
	fadeDur := opts.FadeDur
	if fadeDur <= 0 {
		fadeDur = defaultPreviewFadeDur
	}
	fadeTick := opts.FadeTick
	if fadeTick <= 0 {
		fadeTick = defaultPreviewFadeTick
	}
	voiceFn := opts.newVoice
	var waitFn func(context.Context) error
	if voiceFn == nil {
		voiceFn = decodePreviewVoice
		waitFn = waitOutput
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &PreviewDeck{
		ctx:         ctx,
		cancel:      cancel,
		client:      &http.Client{Transport: rt},
		maxVolume:   maxVol,
		fadeDur:     fadeDur,
		fadeTick:    fadeTick,
		onExclusive: opts.OnExclusive,
		waitOut:     waitFn,
		newVoice:    voiceFn,
		prefetchSem: make(chan struct{}, previewPrefetchParallel),
		cache:       newPreviewLRU(cacheBytes),
		inflight:    make(map[string]*previewInflight),
	}
}

// PlayURL crossfades the deck to url (or fades out when url is empty).
// Fetching and decoding run off the caller's goroutine; rapid calls cancel any
// superseded fetch and smoothly reverse in-progress fades without pops.
func (d *PreviewDeck) PlayURL(ctx context.Context, rawURL string) {
	u := strings.TrimSpace(rawURL)
	if u == "" {
		d.StopFade()
		return
	}
	if ctx == nil {
		ctx = d.ctx
	}

	var closeVoices []previewVoice
	var fireExclusive bool

	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return
	}
	d.currentURL = u
	d.stopped = false
	d.playSeq++
	seq := d.playSeq
	if d.playCancel != nil {
		d.playCancel()
		d.playCancel = nil
	}

	// If muted, background-paused, or blocked by exclusive mode, retire any
	// sounding voices without starting a new voice or retrying overlap.
	if d.muted || d.bgPaused || d.exclusiveBlocked {
		if d.active != nil && d.active.url != u {
			closeVoices = append(closeVoices, d.active.voice)
			d.active = nil
		}
		closeVoices = append(closeVoices, d.drainOutgoingLocked()...)
		d.mu.Unlock()
		retirePreviewVoices(closeVoices)
		return
	}

	// Same URL already active: keep playing and ramp smoothly back to maxVolume.
	if d.active != nil && d.active.url == u {
		if !d.active.voice.Playing() {
			if err := d.active.voice.Start(0); err != nil {
				if errors.Is(err, audio.ErrExclusive) {
					closeVoices = append(closeVoices, d.markExclusiveLocked()...)
					fireExclusive = true
				}
			}
		}
		if !fireExclusive {
			d.ensureFadeLoopLocked()
		}
		d.mu.Unlock()
		retirePreviewVoices(closeVoices)
		if fireExclusive && d.onExclusive != nil {
			d.onExclusive()
		}
		return
	}

	// Rapid scrub back to an outgoing voice still fading down: promote it back
	// to active from its current volume (zero pop, zero re-decode).
	for i, out := range d.outgoing {
		if out.url == u {
			if d.active != nil {
				d.outgoing[i] = d.active
			} else {
				d.outgoing = append(d.outgoing[:i], d.outgoing[i+1:]...)
			}
			d.active = out
			if !d.active.voice.Playing() {
				if err := d.active.voice.Start(0); err != nil {
					if errors.Is(err, audio.ErrExclusive) {
						closeVoices = append(closeVoices, d.markExclusiveLocked()...)
						fireExclusive = true
					}
				}
			}
			if !fireExclusive {
				d.ensureFadeLoopLocked()
			}
			d.mu.Unlock()
			retirePreviewVoices(closeVoices)
			if fireExclusive && d.onExclusive != nil {
				d.onExclusive()
			}
			return
		}
	}

	// Fade out the previous active voice while the new track loads.
	if d.active != nil {
		d.outgoing = append(d.outgoing, d.active)
		d.active = nil
		d.ensureFadeLoopLocked()
	}

	reqCtx, reqCancel := context.WithCancel(d.ctx)
	stopParent := context.AfterFunc(ctx, reqCancel)
	d.playCancel = func() {
		stopParent()
		reqCancel()
	}
	d.wg.Add(1)
	d.mu.Unlock()

	go func() {
		defer d.wg.Done()
		defer func() {
			stopParent()
			reqCancel()
		}()
		d.loadAndStart(reqCtx, u, seq)
	}()
}

func (d *PreviewDeck) loadAndStart(ctx context.Context, u string, seq uint64) {
	compressed, err := d.fetchBytes(ctx, u)
	if err != nil {
		return
	}
	// Check whether we were already superseded before decoding.
	d.mu.Lock()
	stale := d.closed || d.playSeq != seq || d.muted || d.bgPaused || d.stopped || d.exclusiveBlocked
	d.mu.Unlock()
	if stale {
		return
	}
	if d.waitOut != nil {
		if err := d.waitOut(ctx); err != nil {
			return
		}
	}

	voice, err := d.newVoice(compressed)
	if err != nil {
		return
	}
	voice.SetLoop(true)
	voice.SetVolume(0)

	var closeVoices []previewVoice
	var fireExclusive bool

	d.mu.Lock()
	if d.closed || d.playSeq != seq || d.muted || d.bgPaused || d.stopped || d.exclusiveBlocked {
		d.mu.Unlock()
		voice.Close()
		return
	}
	if err := voice.Start(0); err != nil {
		closeVoices = append(closeVoices, voice)
		if errors.Is(err, audio.ErrExclusive) {
			closeVoices = append(closeVoices, d.markExclusiveLocked()...)
			fireExclusive = true
		}
		d.mu.Unlock()
		retirePreviewVoices(closeVoices)
		if fireExclusive && d.onExclusive != nil {
			d.onExclusive()
		}
		return
	}
	if d.active != nil {
		d.outgoing = append(d.outgoing, d.active)
	}
	d.active = &previewSlot{url: u, voice: voice, vol: 0}
	d.ensureFadeLoopLocked()
	d.mu.Unlock()
}

// StopFade clears the active slide URL and linearly fades out any audible
// voice to zero before pausing and closing it.
func (d *PreviewDeck) StopFade() {
	var closeVoices []previewVoice

	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return
	}
	d.stopped = true
	d.currentURL = ""
	d.playSeq++
	if d.playCancel != nil {
		d.playCancel()
		d.playCancel = nil
	}
	if d.active != nil {
		if d.muted || d.bgPaused || d.active.vol <= 0 {
			closeVoices = append(closeVoices, d.active.voice)
		} else {
			d.outgoing = append(d.outgoing, d.active)
			d.ensureFadeLoopLocked()
		}
		d.active = nil
	}
	if d.muted || d.bgPaused {
		closeVoices = append(closeVoices, d.drainOutgoingLocked()...)
	}
	d.mu.Unlock()

	retirePreviewVoices(closeVoices)
}

// SetMuted mutes or unmutes the preview deck. Muting immediately zeroes volume
// and pauses playback; unmuting resumes (or loads) the current slide URL and
// fades in smoothly.
func (d *PreviewDeck) SetMuted(muted bool) {
	var closeVoices []previewVoice
	var fireExclusive bool
	var startURL string
	var startSeq uint64

	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return
	}
	if d.muted == muted {
		d.mu.Unlock()
		return
	}
	d.muted = muted
	if muted {
		if d.playCancel != nil {
			d.playCancel()
			d.playCancel = nil
		}
		d.playSeq++
		if d.active != nil {
			d.active.vol = 0
			d.active.voice.SetVolume(0)
			d.active.voice.Pause()
		}
		closeVoices = append(closeVoices, d.drainOutgoingLocked()...)
		d.mu.Unlock()
		retirePreviewVoices(closeVoices)
		return
	}

	// Explicit unmute clears a prior exclusive-mode block so the user can retry
	// after disabling exclusive output; if exclusive output is still active,
	// Start(0) immediately re-blocks without overlapping voices.
	d.exclusiveBlocked = false
	if d.bgPaused || d.stopped || d.currentURL == "" {
		d.mu.Unlock()
		return
	}
	if d.active != nil && d.active.url == d.currentURL {
		d.active.vol = 0
		d.active.voice.SetVolume(0)
		if err := d.active.voice.Start(0); err != nil {
			if errors.Is(err, audio.ErrExclusive) {
				closeVoices = append(closeVoices, d.markExclusiveLocked()...)
				fireExclusive = true
			}
		} else {
			d.ensureFadeLoopLocked()
		}
		d.mu.Unlock()
		retirePreviewVoices(closeVoices)
		if fireExclusive && d.onExclusive != nil {
			d.onExclusive()
		}
		return
	}

	if d.active != nil {
		closeVoices = append(closeVoices, d.active.voice)
		d.active = nil
	}
	startURL = d.currentURL
	d.playSeq++
	startSeq = d.playSeq
	reqCtx, reqCancel := context.WithCancel(d.ctx)
	d.playCancel = reqCancel
	d.wg.Add(1)
	d.mu.Unlock()

	retirePreviewVoices(closeVoices)
	go func() {
		defer d.wg.Done()
		defer reqCancel()
		d.loadAndStart(reqCtx, startURL, startSeq)
	}()
}

// Muted reports whether the preview deck is muted.
func (d *PreviewDeck) Muted() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.muted
}

// SetBackgroundPaused pauses preview playback when the window is hidden and
// resumes fading in the active slide when visible again.
func (d *PreviewDeck) SetBackgroundPaused(paused bool) {
	var closeVoices []previewVoice
	var fireExclusive bool
	var startURL string
	var startSeq uint64

	d.mu.Lock()
	if d.closed || d.bgPaused == paused {
		d.mu.Unlock()
		return
	}
	d.bgPaused = paused
	if paused {
		if d.playCancel != nil {
			d.playCancel()
			d.playCancel = nil
		}
		d.playSeq++
		if d.active != nil {
			d.active.vol = 0
			d.active.voice.SetVolume(0)
			d.active.voice.Pause()
		}
		closeVoices = append(closeVoices, d.drainOutgoingLocked()...)
		d.mu.Unlock()
		retirePreviewVoices(closeVoices)
		return
	}

	if d.muted || d.exclusiveBlocked || d.stopped || d.currentURL == "" {
		d.mu.Unlock()
		return
	}
	if d.active != nil && d.active.url == d.currentURL {
		d.active.vol = 0
		d.active.voice.SetVolume(0)
		if err := d.active.voice.Start(0); err != nil {
			if errors.Is(err, audio.ErrExclusive) {
				closeVoices = append(closeVoices, d.markExclusiveLocked()...)
				fireExclusive = true
			}
		} else {
			d.ensureFadeLoopLocked()
		}
		d.mu.Unlock()
		retirePreviewVoices(closeVoices)
		if fireExclusive && d.onExclusive != nil {
			d.onExclusive()
		}
		return
	}

	startURL = d.currentURL
	d.playSeq++
	startSeq = d.playSeq
	reqCtx, reqCancel := context.WithCancel(d.ctx)
	d.playCancel = reqCancel
	d.wg.Add(1)
	d.mu.Unlock()

	go func() {
		defer d.wg.Done()
		defer reqCancel()
		d.loadAndStart(reqCtx, startURL, startSeq)
	}()
}

// BackgroundPaused reports whether preview playback is paused due to window
// visibility.
func (d *PreviewDeck) BackgroundPaused() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.bgPaused
}

// ExclusiveBlocked reports whether audio.ErrExclusive blocked preview start.
func (d *PreviewDeck) ExclusiveBlocked() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.exclusiveBlocked
}

// Prefetch downloads compressed .m4a preview bytes into the bounded LRU cache
// using at most 2 concurrent HTTP requests and never decodes PCM.
func (d *PreviewDeck) Prefetch(urls []string) {
	seen := make(map[string]struct{}, len(urls))
	unique := make([]string, 0, len(urls))
	for _, raw := range urls {
		u := strings.TrimSpace(raw)
		if u == "" {
			continue
		}
		if _, dup := seen[u]; dup {
			continue
		}
		seen[u] = struct{}{}
		unique = append(unique, u)
	}
	if len(unique) == 0 {
		return
	}

	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return
	}
	var toFetch []string
	for _, u := range unique {
		if d.cache.contains(u) {
			continue
		}
		if _, busy := d.inflight[u]; busy {
			continue
		}
		toFetch = append(toFetch, u)
	}
	if len(toFetch) == 0 {
		d.mu.Unlock()
		return
	}
	d.wg.Add(len(toFetch))
	d.mu.Unlock()

	for _, u := range toFetch {
		target := u
		go func() {
			defer d.wg.Done()
			select {
			case d.prefetchSem <- struct{}{}:
				defer func() { <-d.prefetchSem }()
			case <-d.ctx.Done():
				return
			}
			_, _ = d.fetchBytes(d.ctx, target)
		}()
	}
}

// Close cancels all in-flight fetches and prefetches, stops the crossfade
// ticker, and pauses and closes all voices.
func (d *PreviewDeck) Close() {
	var closeVoices []previewVoice

	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return
	}
	d.closed = true
	d.stopped = true
	if d.playCancel != nil {
		d.playCancel()
		d.playCancel = nil
	}
	if d.active != nil {
		closeVoices = append(closeVoices, d.active.voice)
		d.active = nil
	}
	closeVoices = append(closeVoices, d.drainOutgoingLocked()...)
	d.mu.Unlock()

	d.cancel()
	retirePreviewVoices(closeVoices)
	d.wg.Wait()
}

func (d *PreviewDeck) markExclusiveLocked() []previewVoice {
	d.exclusiveBlocked = true
	d.muted = true
	var retired []previewVoice
	if d.active != nil {
		retired = append(retired, d.active.voice)
		d.active = nil
	}
	retired = append(retired, d.drainOutgoingLocked()...)
	return retired
}

func (d *PreviewDeck) drainOutgoingLocked() []previewVoice {
	if len(d.outgoing) == 0 {
		return nil
	}
	retired := make([]previewVoice, len(d.outgoing))
	for i, s := range d.outgoing {
		retired[i] = s.voice
	}
	d.outgoing = nil
	return retired
}

func retirePreviewVoices(voices []previewVoice) {
	for _, v := range voices {
		if v == nil {
			continue
		}
		v.SetVolume(0)
		v.Pause()
		v.Close()
	}
}

func (d *PreviewDeck) ensureFadeLoopLocked() {
	if d.fading || d.closed {
		return
	}
	d.fading = true
	d.wg.Add(1)
	go d.runFadeLoop()
}

func (d *PreviewDeck) runFadeLoop() {
	defer d.wg.Done()
	ticker := time.NewTicker(d.fadeTick)
	defer ticker.Stop()
	last := time.Now()

	for {
		select {
		case <-d.ctx.Done():
			d.mu.Lock()
			d.fading = false
			d.mu.Unlock()
			return
		case now := <-ticker.C:
			dt := now.Sub(last).Seconds()
			last = now
			if dt <= 0 {
				continue
			}
			step := (d.maxVolume / d.fadeDur.Seconds()) * dt
			var retired []previewVoice
			done := false

			d.mu.Lock()
			if d.closed {
				d.fading = false
				d.mu.Unlock()
				return
			}
			needsMore := false
			if d.active != nil && !d.muted && !d.bgPaused && !d.stopped && !d.exclusiveBlocked {
				if d.active.vol < d.maxVolume {
					d.active.vol = min(d.maxVolume, d.active.vol+step)
					d.active.voice.SetVolume(d.active.vol)
					if d.active.vol < d.maxVolume {
						needsMore = true
					}
				}
			}
			kept := d.outgoing[:0]
			for _, out := range d.outgoing {
				out.vol = max(0, out.vol-step)
				out.voice.SetVolume(out.vol)
				if out.vol <= 0 {
					retired = append(retired, out.voice)
				} else {
					kept = append(kept, out)
					needsMore = true
				}
			}
			d.outgoing = kept
			if !needsMore {
				d.fading = false
				done = true
			}
			d.mu.Unlock()

			retirePreviewVoices(retired)
			if done {
				return
			}
		}
	}
}

func (d *PreviewDeck) fetchBytes(ctx context.Context, u string) ([]byte, error) {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return nil, context.Canceled
	}
	if data, ok := d.cache.get(u); ok {
		d.mu.Unlock()
		return data, nil
	}
	inf, exists := d.inflight[u]
	if !exists {
		fetchCtx, fetchCancel := context.WithTimeout(d.ctx, previewFetchTimeout)
		inf = &previewInflight{
			done:    make(chan struct{}),
			cancel:  fetchCancel,
			waiters: 1,
		}
		d.inflight[u] = inf
		d.wg.Add(1)
		go d.doHTTPFetch(fetchCtx, u, inf)
	} else {
		inf.waiters++
	}
	d.mu.Unlock()

	select {
	case <-inf.done:
		d.mu.Lock()
		inf.waiters--
		d.mu.Unlock()
		return inf.data, inf.err
	case <-ctx.Done():
		d.mu.Lock()
		inf.waiters--
		if inf.waiters <= 0 {
			inf.cancel()
		}
		d.mu.Unlock()
		return nil, ctx.Err()
	}
}

func (d *PreviewDeck) doHTTPFetch(ctx context.Context, u string, inf *previewInflight) {
	defer d.wg.Done()
	defer inf.cancel()

	data, err := d.downloadCompressed(ctx, u)

	d.mu.Lock()
	if err == nil && !d.closed {
		d.cache.put(u, data)
	}
	inf.data = data
	inf.err = err
	delete(d.inflight, u)
	close(inf.done)
	d.mu.Unlock()
}

func (d *PreviewDeck) downloadCompressed(ctx context.Context, u string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := d.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("preview: http %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, previewMaxEntryBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > previewMaxEntryBytes {
		return nil, errors.New("preview: response exceeds size limit")
	}
	if len(body) == 0 {
		return nil, errors.New("preview: empty response")
	}
	return body, nil
}

// previewLRU is a byte-bounded LRU cache for compressed .m4a preview blobs.
type previewLRU struct {
	maxBytes int64
	curBytes int64
	ll       *list.List
	items    map[string]*list.Element
}

type previewLRUEntry struct {
	url  string
	data []byte
}

func newPreviewLRU(maxBytes int64) *previewLRU {
	return &previewLRU{
		maxBytes: maxBytes,
		ll:       list.New(),
		items:    make(map[string]*list.Element),
	}
}

func (c *previewLRU) contains(u string) bool {
	_, ok := c.items[u]
	return ok
}

func (c *previewLRU) get(u string) ([]byte, bool) {
	el, ok := c.items[u]
	if !ok {
		return nil, false
	}
	c.ll.MoveToFront(el)
	return el.Value.(*previewLRUEntry).data, true
}

func (c *previewLRU) put(u string, data []byte) {
	size := int64(len(data))
	if size == 0 || size > c.maxBytes {
		return
	}
	if el, ok := c.items[u]; ok {
		ent := el.Value.(*previewLRUEntry)
		c.curBytes -= int64(len(ent.data))
		ent.data = data
		c.curBytes += size
		c.ll.MoveToFront(el)
	} else {
		el = c.ll.PushFront(&previewLRUEntry{url: u, data: data})
		c.items[u] = el
		c.curBytes += size
	}
	for c.curBytes > c.maxBytes {
		back := c.ll.Back()
		if back == nil {
			break
		}
		ent := c.ll.Remove(back).(*previewLRUEntry)
		delete(c.items, ent.url)
		c.curBytes -= int64(len(ent.data))
	}
}

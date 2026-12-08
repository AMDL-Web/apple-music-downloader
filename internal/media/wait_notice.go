package media

import (
	"context"
	"sync"
	"time"

	"amdl/internal/domain"
)

// slowStageThresholds defines the "sensitive" (0.7x) slow-step notice
// thresholds anchored well above measured P95 stage durations so normal
// downloads emit zero extra events while unexpected stalls surface immediately.
type slowStageThresholds struct {
	Resolve  time.Duration // catalog metadata lookup (measured P95 0.38s)
	Select   time.Duration // /m3u8 + HLS playlist selection (P95 0.63s, cold 2.1s)
	KeyWait  time.Duration // exposed FairPlay /key wait (P95 1.4s)
	CDNTTFB  time.Duration // CDN time-to-first-byte (normal <0.2s)
	CDNStall time.Duration // CDN mid-transfer no-progress gap
	Enrich   time.Duration // exposed awaitEnrich wait for cover/lyrics (normal 0.0ms)
	Decrypt  time.Duration // decrypt/remux/verify (weak CPU DS923+ 0.42s)
	Disk     time.Duration // tag + cross-FS commit copy (HDD 2-4s)
}

var defaultSlowThresholds = slowStageThresholds{
	Resolve:  3500 * time.Millisecond,
	Select:   4 * time.Second,
	KeyWait:  3500 * time.Millisecond,
	CDNTTFB:  3500 * time.Millisecond,
	CDNStall: 5 * time.Second,
	Enrich:   1500 * time.Millisecond,
	Decrypt:  5 * time.Second,
	Disk:     5 * time.Second,
}

func (p slowStageThresholds) resolved() slowStageThresholds {
	out := p
	if out.Resolve <= 0 {
		out.Resolve = defaultSlowThresholds.Resolve
	}
	if out.Select <= 0 {
		out.Select = defaultSlowThresholds.Select
	}
	if out.KeyWait <= 0 {
		out.KeyWait = defaultSlowThresholds.KeyWait
	}
	if out.CDNTTFB <= 0 {
		out.CDNTTFB = defaultSlowThresholds.CDNTTFB
	}
	if out.CDNStall <= 0 {
		out.CDNStall = defaultSlowThresholds.CDNStall
	}
	if out.Enrich <= 0 {
		out.Enrich = defaultSlowThresholds.Enrich
	}
	if out.Decrypt <= 0 {
		out.Decrypt = defaultSlowThresholds.Decrypt
	}
	if out.Disk <= 0 {
		out.Disk = defaultSlowThresholds.Disk
	}
	return out
}

func (d *Downloader) slowThresholds() slowStageThresholds {
	if d == nil {
		return defaultSlowThresholds
	}
	return d.slowStage.resolved()
}

type waitNoticeSink func(notice *domain.WaitNotice)
type waitNoticeContextKey struct{}

func withWaitNoticeSink(ctx context.Context, sink waitNoticeSink) context.Context {
	if sink == nil {
		return ctx
	}
	return context.WithValue(ctx, waitNoticeContextKey{}, sink)
}

func publishWaitNotice(ctx context.Context, notice *domain.WaitNotice) {
	if ctx == nil {
		return
	}
	if sink, ok := ctx.Value(waitNoticeContextKey{}).(waitNoticeSink); ok && sink != nil {
		sink(notice)
	}
}

// watchSlowStage starts a one-shot timer for a single stage. If the stage does
// not finish before after, it publishes a WaitNotice through ctx's sink. The
// returned stop function cancels the timer, waits for any in-flight callback
// to return, and clears the notice if it fired.
func (d *Downloader) watchSlowStage(ctx context.Context, after time.Duration, code domain.WaitCode, stage, detail string) func() {
	return watchSlowStageFunc(ctx, after, func(startedAt time.Time) *domain.WaitNotice {
		return &domain.WaitNotice{
			Code:   code,
			Stage:  stage,
			Since:  startedAt,
			Detail: detail,
		}
	})
}

func watchSlowStageFunc(ctx context.Context, after time.Duration, build func(startedAt time.Time) *domain.WaitNotice) func() {
	if after <= 0 || ctx == nil {
		return func() {}
	}
	sink, ok := ctx.Value(waitNoticeContextKey{}).(waitNoticeSink)
	if !ok || sink == nil {
		return func() {}
	}
	startedAt := time.Now().UTC()
	var (
		mu      sync.Mutex
		stopped bool
		fired   bool
		timer   *time.Timer
	)
	timer = time.AfterFunc(after, func() {
		mu.Lock()
		if stopped || ctx.Err() != nil {
			mu.Unlock()
			return
		}
		notice := build(startedAt)
		if notice != nil {
			fired = true
			sink(notice)
		}
		mu.Unlock()
	})
	return func() {
		mu.Lock()
		stopped = true
		timer.Stop()
		wasFired := fired
		mu.Unlock()
		if wasFired {
			sink(nil)
		}
	}
}

// cdnActivityWatchdog tracks both time-to-first-byte (WaitCDNSlow) and
// mid-transfer stalls (WaitCDNStalled) during an encrypted audio download.
// Any byte progress immediately clears an active notice and slides the stall
// timer forward.
type cdnActivityWatchdog struct {
	ctx        context.Context
	sink       waitNoticeSink
	stallAfter time.Duration

	mu          sync.Mutex
	stopped     bool
	gotBytes    bool
	noticeShown bool
	lastBytes   int64
	lastActive  time.Time
	lastReset   time.Time
	timer       *time.Timer
}

func (d *Downloader) startCDNWatchdog(ctx context.Context, codec string) *cdnActivityWatchdog {
	if ctx == nil {
		return nil
	}
	sink, ok := ctx.Value(waitNoticeContextKey{}).(waitNoticeSink)
	if !ok || sink == nil {
		return nil
	}
	th := d.slowThresholds()
	now := time.Now().UTC()
	w := &cdnActivityWatchdog{
		ctx:        ctx,
		sink:       sink,
		stallAfter: th.CDNStall,
		lastActive: now,
		lastReset:  now,
	}
	w.timer = time.AfterFunc(th.CDNTTFB, func() {
		w.fire(codec)
	})
	return w
}

func (w *cdnActivityWatchdog) fire(codec string) {
	if w == nil {
		return
	}
	w.mu.Lock()
	if w.stopped || w.ctx.Err() != nil {
		w.mu.Unlock()
		return
	}
	code := domain.WaitCDNSlow
	detail := "waiting for CDN first byte"
	if w.gotBytes {
		code = domain.WaitCDNStalled
		detail = "CDN transfer stalled; waiting for data"
	}
	if codec != "" {
		detail = codec + ": " + detail
	}
	w.noticeShown = true
	since := w.lastActive
	w.sink(&domain.WaitNotice{
		Code:   code,
		Stage:  "download",
		Since:  since,
		Detail: detail,
	})
	w.mu.Unlock()
}

func (w *cdnActivityWatchdog) noteBytes(done int64) {
	if w == nil || done <= 0 {
		return
	}
	w.mu.Lock()
	if w.stopped || done <= w.lastBytes {
		w.mu.Unlock()
		return
	}
	now := time.Now().UTC()
	w.lastBytes = done
	w.lastActive = now
	first := !w.gotBytes
	w.gotBytes = true
	clearNotice := w.noticeShown
	if clearNotice {
		w.noticeShown = false
	}
	resetInterval := min(w.stallAfter/4, 500*time.Millisecond)
	if first || clearNotice || now.Sub(w.lastReset) >= resetInterval {
		w.timer.Reset(w.stallAfter)
		w.lastReset = now
	}
	if clearNotice {
		w.sink(nil)
	}
	w.mu.Unlock()
}

func (w *cdnActivityWatchdog) stop() {
	if w == nil {
		return
	}
	w.mu.Lock()
	w.stopped = true
	if w.timer != nil {
		w.timer.Stop()
	}
	wasShown := w.noticeShown
	w.noticeShown = false
	w.mu.Unlock()
	if wasShown {
		w.sink(nil)
	}
}

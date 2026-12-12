package ui

import (
	"bytes"
	"image"
	"image/png"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

func cloneRGBA(src *image.RGBA) *image.RGBA {
	if src == nil {
		return nil
	}
	dst := image.NewRGBA(src.Bounds())
	copy(dst.Pix, src.Pix)
	return dst
}

func TestMotionTuneGlobalSpeedScaling(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	tune := motionTune{Slow: 0.25}
	anim := ui.Animation{
		Duration: 140 * time.Millisecond,
		Delay:    55 * time.Millisecond,
		Spring:   ui.SpringOptions{Duration: 300 * time.Millisecond, Bounce: 0.05},
	}
	got := tune.slowed(anim)
	if got.Duration != 560*time.Millisecond {
		t.Fatalf("slowed Duration = %v, want 560ms", got.Duration)
	}
	if got.Delay != 220*time.Millisecond {
		t.Fatalf("slowed Delay = %v, want 220ms", got.Delay)
	}
	if got.Spring.Duration != 1200*time.Millisecond {
		t.Fatalf("slowed Spring.Duration = %v, want 1200ms", got.Spring.Duration)
	}

	tr := ui.Transition{
		Animation:    anim,
		ExitDuration: 140 * time.Millisecond,
		ExitDelay:    -1, // negative sentinel must remain negative
	}
	gotTr := tune.slowedTransition(tr)
	if gotTr.ExitDuration != 560*time.Millisecond {
		t.Fatalf("slowed ExitDuration = %v, want 560ms", gotTr.ExitDuration)
	}
	if gotTr.ExitDelay != -1 {
		t.Fatalf("slowed ExitDelay = %v, want -1 sentinel preserved", gotTr.ExitDelay)
	}

	// Verify 0.25x scales live switchSlide duration from 140ms to 560ms.
	a, tt, _, _ := searchMotionFixture(t)
	a.tune.Slow = 0.25
	a.Sync()
	tt.Frame()

	var slide switchSlide
	slide.ctx = a.uiCtx()
	a.startSwitchSlide(&slide, 1, "Test slide")
	tt.Advance(200 * time.Millisecond)
	tt.Frame()
	if active, _, _ := slide.eval(true); !active {
		t.Fatalf("switchSlide settled too early at 200ms under 0.25x (expected active until 560ms)")
	}
	tt.Advance(400 * time.Millisecond)
	tt.Frame()
	if active, _, _ := slide.eval(true); active {
		t.Fatalf("switchSlide still active at 600ms under 0.25x (expected settled at 560ms)")
	}
}

func TestMotionDebuggerExactBoundedCaptureAndScrub(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	a, tt, _, _ := searchMotionFixture(t)
	// Keep NextOffset > 0 on Albums so shimmering skeleton cards run an
	// indefinite ui.Loop while focused — the debugger must still seal at the
	// exact transition end and never stretch the timeline.
	a.Store.Search.Result.Albums.NextOffset = 20
	a.CaptureFrame = func() (*image.RGBA, error) {
		return cloneRGBA(tt.Image()), nil
	}
	a.Sync()
	tt.Frame()

	// Open Ctrl+Option+M debugger: compact view by default, Advanced collapsed.
	a.SetTuneOpen(true)
	tt.Frame()
	if !tt.HasText("Speed") || !tt.HasText("Advanced") {
		t.Fatalf("motion debugger missing default Speed/Advanced controls")
	}
	if tt.HasText("Bounce") || tt.HasText("Text from") {
		t.Fatalf("album-only advanced sliders should be collapsed by default")
	}
	overviewBefore := cloneRGBA(tt.Image())

	// Trigger Overview -> Albums and advance well past the 420ms transition
	// while skeletons shimmer continuously.
	a.focusGroup("albums")
	if !a.tune.rec.recording {
		t.Fatalf("expected motion recorder to start on Overview -> Albums")
	}
	if len(a.tune.rec.frames) != 1 || a.tune.rec.frames[0].at != 0 {
		t.Fatalf("expected frame 0 captured at 0ms before mutation, got %d frames", len(a.tune.rec.frames))
	}

	for i := 0; i < 120; i++ { // 120 * 16ms = 1920ms total wall time
		tt.Frame()
	}

	r := &a.tune.rec
	if r.recording {
		t.Fatalf("recorder failed to seal after Overview -> Albums finished")
	}
	if r.duration != 420*time.Millisecond {
		t.Fatalf("recorded duration = %v, want exact 420ms (must not stretch with skeleton pulse)", r.duration)
	}
	if len(r.frames) < 10 {
		t.Fatalf("expected >= 10 captured frames across 420ms, got %d", len(r.frames))
	}
	if last := r.frames[len(r.frames)-1].at; last != 420*time.Millisecond {
		t.Fatalf("last frame timestamp = %v, want 420ms", last)
	}
	if r.viewing {
		t.Fatalf("sealing a recording must keep the UI live until the user scrubs or plays")
	}

	// Scrub to start (0ms) -> enters frozen playback overlay showing Frame 0;
	// verify stepping, playback, and returning to Live.
	albumsSettled := cloneRGBA(tt.Image())
	row1Rect := ui.Rect{X: 260, Y: 120, W: 700, H: 210}
	if diff := rectMeanAbsDiff(overviewBefore, albumsSettled, row1Rect); diff < 3 {
		t.Fatalf("expected visible diff between Overview and settled Albums, got %.2f", diff)
	}

	a.scrubMotionToFrac(0)
	tt.Frame()
	if !r.viewing || r.cursor != 0 || r.currentAt() != 0 {
		t.Fatalf("scrub(0): viewing=%v cursor=%d at=%v, want viewing=true cursor=0 at=0ms", r.viewing, r.cursor, r.currentAt())
	}
	scrub0Img := cloneRGBA(tt.Image())
	if diff := rectMeanAbsDiff(scrub0Img, overviewBefore, row1Rect); diff > 2 {
		t.Fatalf("scrub(0) overlay should render Frame 0 (Overview), diff=%.2f", diff)
	}

	a.stepMotionFrame(1)
	if r.cursor != 1 || r.currentAt() <= 0 {
		t.Fatalf("step(+1): cursor=%d at=%v, want cursor=1 at>0", r.cursor, r.currentAt())
	}
	a.stepMotionFrame(-1)
	if r.cursor != 0 {
		t.Fatalf("step(-1): cursor=%d, want 0", r.cursor)
	}

	a.toggleMotionPlay()
	if !r.playing {
		t.Fatalf("expected playing=true after toggleMotionPlay")
	}
	for i := 0; i < 40; i++ { // 40 * 16ms = 640ms > 420ms
		tt.Frame()
	}
	if r.playing {
		t.Fatalf("expected playback to stop cleanly at end of 420ms clip")
	}
	if r.cursor != len(r.frames)-1 {
		t.Fatalf("playback ended at cursor %d, want last frame %d", r.cursor, len(r.frames)-1)
	}

	// Return to Live by actually clicking the "Live" button while viewing=true:
	// proves the debugger card stays strictly ABOVE motion-playback-backdrop
	// and receives pointer events instead of being covered by the frozen frame.
	if err := tt.Click("Live"); err != nil {
		t.Fatalf("clicking Live button while viewing failed (backdrop must not cover debugger card): %v", err)
	}
	tt.Frame()
	if r.viewing {
		t.Fatalf("clicking Live button while viewing must exit viewing mode")
	}
	liveImg := cloneRGBA(tt.Image())
	if diff := rectMeanAbsDiff(liveImg, albumsSettled, row1Rect); diff > 2 {
		t.Fatalf("returning to Live should restore settled Albums view, diff=%.2f", diff)
	}

	// Subtab -> Subtab (Albums -> Songs) captures an exact 360ms clip.
	a.focusGroup("songs")
	for i := 0; i < 30; i++ { // 30 * 16ms = 480ms > 360ms
		tt.Frame()
	}
	if r.recording || r.duration != 360*time.Millisecond {
		t.Fatalf("Albums -> Songs clip: recording=%v duration=%v, want false & 360ms", r.recording, r.duration)
	}

	// Slow-mo (0.25x) capture records across 4x wall time (~1680ms) while
	// keeping virtual timeline aligned to 0..420ms and bounded in frame count.
	a.tune.Slow = 0.25
	a.Sync()
	tt.Frame()
	a.focusGroup("")
	for i := 0; i < 40; i++ { // 40 * 16ms = 640ms wall = 160ms virtual: must still be recording!
		tt.Frame()
	}
	if !r.recording {
		t.Fatalf("expected 0.25x slow-mo capture to still be recording at 640ms wall time (label=%q slow=%v dur=%v exp=%v frames=%d)", r.label, r.slow, r.duration, r.expectedDur, len(r.frames))
	}
	for i := 0; i < 90; i++ { // +1440ms wall -> total 2080ms wall > 1680ms
		tt.Frame()
	}
	if r.recording {
		t.Fatalf("expected 0.25x capture to seal by 2080ms wall time")
	}
	if r.duration != 420*time.Millisecond {
		t.Fatalf("0.25x virtual duration = %v, want 420ms", r.duration)
	}
	if len(r.frames) > motionRecMaxFrames+2 {
		t.Fatalf("0.25x frame count %d exceeded bounded cap %d", len(r.frames), motionRecMaxFrames+2)
	}

	// Minimizing collapses the card into a compact bottom-right pill and
	// re-expanding brings back the full controls.
	a.SetTuneMinimized(true)
	tt.Frame()
	if tt.HasText("Speed") || !tt.HasText("Motion · 0.25×") {
		t.Fatalf("minimized debugger should show compact pill 'Motion · 0.25×' without Speed row")
	}
	a.SetTuneMinimized(false)
	tt.Frame()
	if !tt.HasText("Speed") || !tt.HasText("Advanced") {
		t.Fatalf("expanding minimized debugger should restore Speed and Advanced controls")
	}

	// Closing Ctrl+Option+M releases frames and restores clean idle state.
	a.SetTuneOpen(false)
	tt.Frame()
	if len(r.frames) != 0 || r.viewing || r.recording {
		t.Fatalf("closing debugger must clear frames and exit viewing/recording")
	}
}

func tinyTestPNG(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 4, 4))); err != nil {
		t.Fatalf("encode test PNG: %v", err)
	}
	return buf.Bytes()
}

// TestMotionRecorderDefersNativeCaptureAndBlocksReentry reproduces the macOS
// stack-overflow crash where native Window.CapturePage -> windowHost.capture
// flushes a dirty frame by re-entering engine.frame -> stepMotionRecord.
func TestMotionRecorderDefersNativeCaptureAndBlocksReentry(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	a, tt, _, _ := searchMotionFixture(t)
	rawPNG := tinyTestPNG(t)

	var (
		depth    int
		maxDepth int
		captures int
	)
	a.CaptureFrame = nil
	a.Capture = func() ([]byte, error) {
		depth++
		captures++
		if depth > maxDepth {
			maxDepth = depth
		}
		defer func() { depth-- }()
		if depth > 1 {
			t.Errorf("re-entrant Capture detected (depth=%d)", depth)
			return nil, nil
		}
		// Simulate mygo's (*windowHost).capture() flushing a dirty frame
		// synchronously on the main thread during CapturePage().
		if c := a.uiCtx(); c != nil {
			a.stepMotionRecord(ui.Frame{Now: c.Now()})
		}
		return rawPNG, nil
	}
	a.Sync()
	tt.Frame()

	a.SetTuneOpen(true)
	tt.Frame()

	// 1) Normal fixed-duration recording + mid-flight re-entrancy simulation.
	a.beginMotionCapture("Overview -> Albums", 120*time.Millisecond)
	for i := 0; i < 12; i++ {
		tt.Frame()
	}
	r := &a.tune.rec
	if r.isRecording() {
		t.Fatalf("expected fixed-duration native capture to seal, recording=%v finalizing=%v", r.recording, r.finalizing)
	}
	if len(r.frames) < 3 {
		t.Fatalf("expected >= 3 frames captured via Context.Post, got %d", len(r.frames))
	}

	// 2) Dynamic-duration finishMotionCapture() path (previously crashed at
	// flight_tune.go:411 because finishMotionCapture dirtied revTune right
	// before stepMotionRecord called CapturePage).
	a.beginMotionCapture("Album open", 600*time.Millisecond)
	tt.Frame()
	tt.Frame()
	a.finishMotionCapture()
	for i := 0; i < 4; i++ {
		tt.Frame()
	}
	if r.isRecording() {
		t.Fatalf("expected finishMotionCapture to seal cleanly, recording=%v finalizing=%v", r.recording, r.finalizing)
	}

	// 3) Starting a new transition while an earlier one is still recording
	// must stop the earlier capture first without re-entering Capture.
	a.beginMotionCapture("First", 500*time.Millisecond)
	tt.Frame()
	a.beginMotionCapture("Second", 500*time.Millisecond)
	tt.Frame()

	// 4) Scrubbing mid-recording cancels pending posted captures cleanly.
	framesBeforeScrub := len(r.frames)
	a.scrubMotionToFrac(0.5)
	tt.Frame()
	if r.isRecording() || !r.viewing {
		t.Fatalf("scrub mid-recording: isRecording=%v viewing=%v, want false & true", r.isRecording(), r.viewing)
	}
	if len(r.frames) != framesBeforeScrub {
		t.Fatalf("stale posted capture mutated frames after scrub: got %d, want %d", len(r.frames), framesBeforeScrub)
	}

	if captures == 0 {
		t.Fatalf("expected Capture callback to be exercised")
	}
	if maxDepth != 1 {
		t.Fatalf("max Capture depth = %d, want 1", maxDepth)
	}
}

func TestMotionRecFrameLimitBoundsRetinaMemory(t *testing.T) {
	t.Parallel()

	// 2x Retina 1280x800 (2560x1600) must stay bounded in memory while keeping
	// enough frames for smooth 60fps scrubbing of standard transitions.
	retina := motionRecFrameLimit(2560, 1600)
	if retina < motionRecMinFrames || retina > motionRecMaxFrames {
		t.Fatalf("retina frame limit = %d, want in [%d, %d]", retina, motionRecMinFrames, motionRecMaxFrames)
	}
	if bytes := int64(retina) * 2560 * 1600 * 4; bytes > motionRecMaxBytes {
		t.Fatalf("retina pixel budget = %d bytes, exceeds %d", bytes, motionRecMaxBytes)
	}

	// Standard 1x 1280x800 gets the full ceiling.
	if got := motionRecFrameLimit(1280, 800); got != motionRecMaxFrames {
		t.Fatalf("1x 1280x800 frame limit = %d, want %d", got, motionRecMaxFrames)
	}

	// Ultra-wide 5K falls back safely to the minimum floor.
	if got := motionRecFrameLimit(5120, 2880); got != motionRecMinFrames {
		t.Fatalf("5K frame limit = %d, want floor %d", got, motionRecMinFrames)
	}
}

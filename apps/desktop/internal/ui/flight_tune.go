package ui

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const (
	motionRecMinFrames = 24
	motionRecMaxFrames = 96
	motionRecMaxBytes  = 448 << 20 // keep full-Retina captures bounded in RAM/WASM
	tunePanelWidth     = 320
	tuneScrubTrackW    = tunePanelWidth - 24
)

func motionRecFrameLimit(w, h int) int {
	if w <= 0 || h <= 0 {
		return motionRecMaxFrames
	}
	frameBytes := int64(w) * int64(h) * 4
	if frameBytes <= 0 {
		return motionRecMaxFrames
	}
	return max(motionRecMinFrames, min(int(motionRecMaxBytes/frameBytes), motionRecMaxFrames))
}

var icTunePlay = icon(`<path d="M5.5 3.8 12.2 8 5.5 12.2z"/>`)

type motionCapturedFrame struct {
	at  time.Duration  // virtual (1x) animation timestamp in 0..duration
	img ui.ImageSource // decoded/raw frame bitmap
}

// motionRecorder captures exact animation-bounded frame clips whenever the
// Ctrl+Option+M panel is open, stopping cleanly as soon as the active
// transition finishes so ambient loops (such as skeleton shimmer) never extend
// the timeline.
type motionRecorder struct {
	label    string
	frames   []motionCapturedFrame
	duration time.Duration

	recording     bool
	finishing     bool
	finalizing    bool
	capturing     bool
	captureQueued bool
	gen           uint64
	maxFrames     int
	startAt       time.Time
	slow          float32
	expectedDur   time.Duration
	minWallGap    time.Duration
	lastCapWall   time.Time
	pendingAt     time.Duration
	recLoop       *ui.FrameLoop

	viewing    bool
	playing    bool
	cursor     int
	playPos    time.Duration
	playLastAt time.Time
	playLoop   *ui.FrameLoop
}

func (r *motionRecorder) isRecording() bool {
	return r.recording || r.finalizing
}

func (r *motionRecorder) stopRecording() {
	r.gen++
	r.recording = false
	r.finishing = false
	r.finalizing = false
	r.captureQueued = false
	if r.recLoop != nil {
		r.recLoop.Stop()
	}
}

func (r *motionRecorder) stopPlayback(exitViewing bool) {
	r.playing = false
	if r.playLoop != nil {
		r.playLoop.Stop()
	}
	if exitViewing {
		r.viewing = false
	}
}

func (r *motionRecorder) clear() {
	r.stopRecording()
	r.stopPlayback(true)
	r.label = ""
	r.frames = nil
	r.duration = 0
	r.cursor = 0
	r.playPos = 0
}

func (r *motionRecorder) currentBitmap() ui.ImageSource {
	if !r.viewing || len(r.frames) == 0 {
		return nil
	}
	idx := max(0, min(r.cursor, len(r.frames)-1))
	return r.frames[idx].img
}

func (r *motionRecorder) currentAt() time.Duration {
	if len(r.frames) == 0 {
		return 0
	}
	idx := max(0, min(r.cursor, len(r.frames)-1))
	return r.frames[idx].at
}

func (r *motionRecorder) frac() float32 {
	if r.isRecording() {
		if r.expectedDur <= 0 {
			return 0
		}
		return unit(float32(r.pendingAt) / float32(r.expectedDur))
	}
	if len(r.frames) == 0 || r.duration <= 0 {
		return 0
	}
	if !r.viewing {
		return 1
	}
	return unit(float32(r.currentAt()) / float32(r.duration))
}

var ctxTunes sync.Map // map[*ui.Context]*motionTune

func bindContextTune(c *ui.Context, t *motionTune) {
	if c == nil || t == nil {
		return
	}
	ctxTunes.Store(c, t)
	ui.OnCleanup(func() {
		ctxTunes.Delete(c)
	})
}

func ctxSlowed(c *ui.Context, anim ui.Animation) ui.Animation {
	if c == nil {
		return anim
	}
	if v, ok := ctxTunes.Load(c); ok {
		if t, ok := v.(*motionTune); ok {
			return t.slowed(anim)
		}
	}
	return anim
}

// motionTune holds global motion debugging settings (Ctrl+Option+M) as well as
// the album page grow-flight parameters persisted in motion-tune.json beside
// the app's settings. Slow scales every transition's Duration, Delay, and
// Spring.Duration across the app; rec captures exact animation-bounded clips
// for scrubbing and single-frame stepping while the panel is open.
type motionTune struct {
	In, Out, Bounce, Blur, Dim, Text float32
	Slow                             float32 `json:"-"`
	Scrub                            float32 `json:"-"`
	scrubbing, open, loaded, dirty   bool
	minimized                        bool
	advanced                         bool
	// replay is set while the page goes out to come in again (tuneReplay).
	replay bool
	// film is the film running (tuneFilm), if any.
	film *tuneFilmRun
	rec  motionRecorder
}

// tuneFilmRun is a film: the folder it writes to, the Slow it puts back,
// and whether it is written.
type tuneFilmRun struct {
	dir  string
	slow float32
	done atomic.Bool
}

// tuneDefaults are the values the maintainer chose in the app.
var tuneDefaults = motionTune{In: 300, Out: 380, Bounce: 0.05, Blur: 8, Dim: 0.38, Text: 0.47, Slow: 1}

func tunePath() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "AMDL", "motion-tune.json")
}

// load reads the kept tune once, over the defaults.
func (t *motionTune) load() {
	if t.loaded {
		return
	}
	rec := t.rec
	open := t.open
	*t = tuneDefaults
	t.rec = rec
	t.open = open
	t.loaded = true
	if p := tunePath(); p != "" {
		if b, err := os.ReadFile(p); err == nil {
			// A file that does not parse leaves the defaults.
			_ = json.Unmarshal(b, t)
		}
	}
	t.Slow, t.Text = 1, max(0, min(t.Text, 1))
}

// save keeps the tune once the panel's controls are let go.
func (t *motionTune) save() {
	p := tunePath()
	if !t.dirty || p == "" {
		return
	}
	t.dirty = false
	b, err := json.MarshalIndent(t, "", "  ")
	if err != nil {
		return
	}
	// The tune is a convenience: one not kept starts from the defaults.
	_ = os.MkdirAll(filepath.Dir(p), 0o755)
	_ = os.WriteFile(p, b, 0o644)
}

// spring is the growing page's spring, coming in or going out.
func (t *motionTune) spring(in bool) ui.Animation {
	ms := t.Out
	if in {
		ms = t.In
	}
	return ui.Animation{Spring: ui.SpringOptions{
		Duration: time.Duration(ms / t.slow() * float32(time.Millisecond)),
		Bounce:   float64(t.Bounce),
	}}
}

func (t *motionTune) slow() float32 {
	if t.Slow <= 0 {
		return 1
	}
	return max(t.Slow, 0.01)
}

// scaleDuration scales a positive duration by 1 / Slow.
func (t *motionTune) scaleDuration(d time.Duration) time.Duration {
	if d <= 0 {
		return d
	}
	s := t.slow()
	if s == 1 {
		return d
	}
	return time.Duration(float64(d) / float64(s))
}

// slowed scales all timing fields (Duration, Delay, Spring.Duration) of a by
// 1 / Slow.
func (t *motionTune) slowed(a ui.Animation) ui.Animation {
	s := t.slow()
	if s == 1 {
		return a
	}
	a.Duration = t.scaleDuration(a.Duration)
	a.Delay = t.scaleDuration(a.Delay)
	a.Spring.Duration = t.scaleDuration(a.Spring.Duration)
	return a
}

// slowedTransition scales a Transition's forward and exit timings by 1 / Slow.
func (t *motionTune) slowedTransition(tr ui.Transition) ui.Transition {
	s := t.slow()
	if s == 1 {
		return tr
	}
	tr.Animation = t.slowed(tr.Animation)
	if tr.ExitDuration > 0 {
		tr.ExitDuration = t.scaleDuration(tr.ExitDuration)
	}
	if tr.ExitDelay > 0 {
		tr.ExitDelay = t.scaleDuration(tr.ExitDelay)
	}
	return tr
}

// SetTuneOpen opens or closes the motion debugger panel (Ctrl+Option+M).
func (a *App) SetTuneOpen(open bool) {
	a.ensureSignals()
	a.tune.load()
	if !open {
		a.tune.rec.clear()
		a.tune.minimized = false
	} else {
		a.tune.minimized = false
	}
	a.tune.open = open
	a.Sync()
}

// SetTuneMinimized collapses or expands the open motion debugger between its
// compact bottom-right pill and full control card.
func (a *App) SetTuneMinimized(minimized bool) {
	a.ensureSignals()
	if a.tune.minimized == minimized {
		return
	}
	if minimized {
		a.exitMotionPlayback()
	}
	a.tune.minimized = minimized
	a.bumpTune()
}

func (a *App) bumpTune() {
	if a.sig.ready && a.sig.revTune != nil {
		bumpSignal(a.sig.revTune)
	}
}

func (a *App) hasCapture() bool {
	return a.CaptureFrame != nil || a.Capture != nil
}

func (a *App) captureMotionBitmap() ui.ImageSource {
	r := &a.tune.rec
	if r.capturing {
		return nil
	}
	r.capturing = true
	defer func() { r.capturing = false }()
	if a.CaptureFrame != nil {
		img, err := a.CaptureFrame()
		if err == nil && img != nil {
			return ui.NewBitmap(img)
		}
	}
	if a.Capture != nil {
		pngBytes, err := a.Capture()
		if err == nil && len(pngBytes) > 0 {
			if bm, err := ui.DecodeBitmap(pngBytes); err == nil && bm != nil {
				return bm
			}
		}
	}
	return nil
}

// beginMotionCapture starts an exact animation-bounded frame capture right
// before a UI transition mutates state, grabbing frame 0 immediately and
// sampling real frames until virtualDur elapses or finishMotionCapture is
// called. It is a no-op when the Ctrl+Option+M panel is closed.
func (a *App) beginMotionCapture(label string, virtualDur time.Duration) {
	if !a.PageMotion || !a.tune.open || !a.hasCapture() || virtualDur <= 0 {
		return
	}
	c := a.uiCtx()
	if c == nil || c.Preferences().ReduceMotion {
		return
	}
	r := &a.tune.rec
	// Stop any active recording before capturing frame 0 so a native
	// CapturePage call that flushes dirty state cannot re-enter stepMotionRecord.
	r.stopRecording()
	r.stopPlayback(true)
	r.frames = r.frames[:0]
	r.cursor = 0
	r.playPos = 0
	r.maxFrames = motionRecMaxFrames

	if img0 := a.captureMotionBitmap(); img0 != nil {
		r.frames = append(r.frames, motionCapturedFrame{at: 0, img: img0})
		w, h := ui.ImageSize(img0)
		r.maxFrames = motionRecFrameLimit(int(w), int(h))
	}
	slow := a.tune.slow()
	wallDur := a.tune.scaleDuration(virtualDur)
	minGap := max(15*time.Millisecond, wallDur/time.Duration(r.maxFrames))

	r.label = label
	r.recording = true
	r.finishing = false
	r.finalizing = false
	r.captureQueued = false
	r.startAt = c.Now()
	r.slow = slow
	r.expectedDur = virtualDur
	r.duration = virtualDur
	r.minWallGap = minGap
	r.lastCapWall = r.startAt
	r.pendingAt = 0
	if r.recLoop != nil {
		r.recLoop.Start()
	}
	a.bumpTune()
}

// finishMotionCapture seals an in-progress dynamic-duration capture (such as
// album or artist flights) on the exact frame the flight settles.
func (a *App) finishMotionCapture() {
	r := &a.tune.rec
	if !r.recording || r.finishing {
		return
	}
	virt := r.expectedDur
	if c := a.uiCtx(); c != nil && !r.startAt.IsZero() {
		if w := c.Now().Sub(r.startAt); w > 0 {
			virt = time.Duration(float64(w) * float64(r.slow))
		}
	}
	if virt < 16*time.Millisecond {
		virt = 16 * time.Millisecond
	}
	if virt < r.expectedDur {
		r.expectedDur = virt
	}
	r.pendingAt = r.expectedDur
	r.finishing = true
	a.bumpTune()
}

func (a *App) sealMotionRecording() {
	r := &a.tune.rec
	r.finalizing = false
	if len(r.frames) > 0 {
		r.duration = max(r.frames[len(r.frames)-1].at, 1*time.Millisecond)
		r.cursor = len(r.frames) - 1
		r.playPos = r.frames[r.cursor].at
	} else {
		r.duration = 0
		r.cursor = 0
		r.playPos = 0
	}
	a.bumpTune()
}

// postMotionCapture schedules a frame read on the main thread AFTER the
// current engine.frame finishes layout, paint, and present. Native
// Window.CapturePage re-enters engine.frame when dirty, so calling it
// synchronously inside ui.OnFrame causes unbounded recursion and a stack
// overflow; posting runs once e.inFrame and e.dirty are clear.
func (a *App) postMotionCapture(c *ui.Context, gen uint64, at time.Duration, seal bool) {
	r := &a.tune.rec
	if c == nil {
		if seal && r.gen == gen {
			a.sealMotionRecording()
		}
		return
	}
	if !seal {
		r.captureQueued = true
	}
	c.Post(func() {
		if !seal {
			r.captureQueued = false
		}
		if r.gen != gen {
			return
		}
		if img := a.captureMotionBitmap(); img != nil {
			if len(r.frames) == 0 {
				w, h := ui.ImageSize(img)
				r.maxFrames = motionRecFrameLimit(int(w), int(h))
			}
			limit := r.maxFrames
			if limit <= 0 {
				limit = motionRecMaxFrames
			}
			if seal && len(r.frames) > 0 && r.frames[len(r.frames)-1].at == at {
				r.frames[len(r.frames)-1].img = img
			} else if len(r.frames) < limit || seal {
				r.frames = append(r.frames, motionCapturedFrame{at: at, img: img})
			}
		}
		if seal {
			a.sealMotionRecording()
		}
	})
}

// stepMotionRecord runs inside ui.OnFrame (before layout & paint of f.Now).
// Each sampled tick schedules a post-frame capture via Context.Post so the
// newly painted frame for f.Now is read once engine.frame has completed.
func (a *App) stepMotionRecord(f ui.Frame) bool {
	r := &a.tune.rec
	if !r.recording {
		return false
	}
	if r.capturing {
		return true
	}
	c := a.uiCtx()
	if r.finishing {
		finalAt := r.expectedDur
		r.recording = false
		r.finishing = false
		r.finalizing = true
		r.pendingAt = finalAt
		a.postMotionCapture(c, r.gen, finalAt, true)
		a.bumpTune()
		return false
	}

	wallElapsed := f.Now.Sub(r.startAt)
	if wallElapsed < 0 {
		wallElapsed = 0
	}
	virtElapsed := time.Duration(float64(wallElapsed) * float64(r.slow))
	if virtElapsed >= r.expectedDur {
		finalAt := r.expectedDur
		r.recording = false
		r.finishing = false
		r.finalizing = true
		r.pendingAt = finalAt
		a.postMotionCapture(c, r.gen, finalAt, true)
		a.bumpTune()
		return false
	}

	limit := r.maxFrames
	if limit <= 0 {
		limit = motionRecMaxFrames
	}
	if !r.captureQueued && f.Now.Sub(r.lastCapWall) >= r.minWallGap && len(r.frames) < limit-1 {
		r.lastCapWall = f.Now
		a.postMotionCapture(c, r.gen, virtElapsed, false)
	}

	r.pendingAt = virtElapsed
	a.bumpTune()
	return true
}

func (a *App) scrubMotionToFrac(frac float32) {
	r := &a.tune.rec
	if len(r.frames) == 0 {
		return
	}
	if r.isRecording() {
		r.stopRecording()
		if len(r.frames) > 0 {
			r.duration = max(r.frames[len(r.frames)-1].at, 1*time.Millisecond)
		}
	}
	r.stopPlayback(false)
	f := unit(frac)
	best := 0
	switch {
	case f <= 0:
		best = 0
	case f >= 1:
		best = len(r.frames) - 1
	default:
		target := time.Duration(float64(r.duration) * float64(f))
		bestDist := absDuration(r.frames[0].at - target)
		for i := 1; i < len(r.frames); i++ {
			if d := absDuration(r.frames[i].at - target); d < bestDist {
				best = i
				bestDist = d
			}
		}
	}
	r.cursor = best
	r.playPos = r.frames[best].at
	r.viewing = true
	a.bumpTune()
}

func (a *App) stepMotionFrame(delta int) {
	r := &a.tune.rec
	if len(r.frames) == 0 {
		return
	}
	if r.isRecording() {
		r.stopRecording()
		r.duration = max(r.frames[len(r.frames)-1].at, 1*time.Millisecond)
	}
	r.stopPlayback(false)
	if !r.viewing {
		if delta < 0 {
			r.cursor = max(0, len(r.frames)-1+delta)
		} else {
			r.cursor = 0
		}
		r.viewing = true
	} else {
		r.cursor = max(0, min(r.cursor+delta, len(r.frames)-1))
	}
	r.playPos = r.frames[r.cursor].at
	a.bumpTune()
}

func (a *App) toggleMotionPlay() {
	r := &a.tune.rec
	if len(r.frames) < 2 {
		return
	}
	if r.isRecording() {
		r.stopRecording()
		r.duration = max(r.frames[len(r.frames)-1].at, 1*time.Millisecond)
	}
	if r.playing {
		r.stopPlayback(false)
		a.bumpTune()
		return
	}
	if !r.viewing || r.cursor >= len(r.frames)-1 {
		r.cursor = 0
		r.playPos = 0
	} else {
		r.playPos = r.frames[r.cursor].at
	}
	r.viewing = true
	r.playing = true
	if c := a.uiCtx(); c != nil {
		r.playLastAt = c.Now()
	} else {
		r.playLastAt = time.Time{}
	}
	if r.playLoop != nil {
		r.playLoop.Start()
	}
	a.bumpTune()
}

func (a *App) stepMotionPlayback(f ui.Frame) bool {
	r := &a.tune.rec
	if !r.playing || len(r.frames) == 0 {
		return false
	}
	if r.playLastAt.IsZero() {
		r.playLastAt = f.Now
		return true
	}
	dt := f.Now.Sub(r.playLastAt)
	r.playLastAt = f.Now
	if dt < 0 {
		dt = 0
	}
	if dt > 100*time.Millisecond {
		dt = 100 * time.Millisecond
	}
	r.playPos += time.Duration(float64(dt) * float64(a.tune.slow()))
	if r.playPos >= r.duration {
		r.playPos = r.duration
		r.cursor = len(r.frames) - 1
		r.playing = false
		a.bumpTune()
		return false
	}
	idx := 0
	for i := 1; i < len(r.frames); i++ {
		if r.frames[i].at <= r.playPos {
			idx = i
		} else {
			break
		}
	}
	if idx != r.cursor {
		r.cursor = idx
		a.bumpTune()
	}
	return true
}

func (a *App) exitMotionPlayback() {
	r := &a.tune.rec
	if !r.viewing && !r.playing {
		return
	}
	r.stopPlayback(true)
	a.bumpTune()
}

func absDuration(d time.Duration) time.Duration {
	if d < 0 {
		return -d
	}
	return d
}

// tuneFilm replays the page at a tenth of its speed and writes the window
// as it shows, frame after frame, as PNGs in a folder of its own beside
// motion-tune.json, for a look at what the screen showed rather than at a
// headless render.
func (a *App) tuneFilm() {
	t := &a.tune
	p := tunePath()
	if a.Capture == nil || a.Screen != ScreenAlbum || t.film != nil || p == "" {
		return
	}
	dir := filepath.Join(filepath.Dir(p), "film", time.Now().Format("150405"))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	run := &tuneFilmRun{dir: dir, slow: t.Slow}
	t.film, t.Slow = run, 0.1
	capture := a.Capture
	a.tuneReplay()
	go func() {
		// Out and in again at a tenth of the speed, with room on both sides.
		end := time.Now().Add(9 * time.Second)
		for i := 0; time.Now().Before(end); i++ {
			png, err := capture()
			if err != nil {
				break
			}
			// A frame not written leaves a gap in the film, nothing more.
			_ = os.WriteFile(filepath.Join(dir, fmt.Sprintf("f%04d.png", i)), png, 0o644)
		}
		run.done.Store(true)
	}()
}

// tuneFilmed puts Slow back once a film is written.
func (t *motionTune) tuneFilmed() {
	if t.film != nil && t.film.done.Load() {
		t.Slow, t.film = t.film.slow, nil
	}
}

// tuneReplay sends the page out, and in again once it is out.
func (a *App) tuneReplay() {
	if a.Screen == ScreenAlbum {
		a.tune.replay = true
		a.Back()
	}
}

// tunePanel is the universal motion debugger overlay (Ctrl+Option+M), mounted
// in the window's bottom right corner above an optional frozen-frame playback
// layer.
func (a *App) tunePanel() {
	a.ensureSignals()
	t := &a.tune
	ui.Show(a.sig.tuneOpen, func() {
		t.load()
		r := &t.rec

		recLoop := ui.OnFrame(a.stepMotionRecord)
		if !r.recording {
			recLoop.Stop()
		}
		r.recLoop = recLoop

		playLoop := ui.OnFrame(a.stepMotionPlayback)
		if !r.playing {
			playLoop.Stop()
		}
		r.playLoop = playLoop

		ui.OnCleanup(func() {
			recLoop.Stop()
			playLoop.Stop()
			if r.recLoop == recLoop {
				r.recLoop = nil
			}
			if r.playLoop == playLoop {
				r.playLoop = nil
			}
			r.clear()
		})

		// Escape leaves frozen frame playback back to live interaction.
		ui.Show(func() bool {
			_ = a.sig.revTune.Get()
			return r.viewing
		}, func() {
			ui.Shortcut(0, ui.KeyEscape, a.exitMotionPlayback)
		})

		// Keep playback backdrop and debugger controls inside ONE ui.Overlay so
		// the backdrop (child 1) ALWAYS stays strictly underneath the controls
		// (child 2) even when r.viewing toggles on after mount.
		ui.Overlay(func() {
			ui.Show(func() bool {
				_ = a.sig.revTune.Get()
				return r.viewing && r.currentBitmap() != nil
			}, func() {
				ui.Box().Key("motion-playback-backdrop").Style(
					style.Position(style.Absolute),
					style.Top(0), style.Left(0), style.Right(0), style.Bottom(0),
					style.Background(adaptiveInk.Ground),
				).Children(func() {
					ui.Image(func() ui.ImageSource {
						_ = a.sig.revTune.Get()
						return r.currentBitmap()
					}).Fit(ui.FillBox).Style(
						style.Position(style.Absolute),
						style.Top(0), style.Left(0), style.Right(0), style.Bottom(0),
						style.Width(style.Fill), style.Height(style.Fill),
					)
				})
			})

			ui.DynamicOn(func() bool {
				_ = a.sig.revTune.Get()
				return t.minimized
			}, func(min bool) {
				if min {
					pill := ui.ButtonBase().Key("motion-debugger-pill").Label("Expand motion debugger").Style(
						style.Attach(style.AnchorBottomRight, style.AnchorBottomRight),
						style.Right(16), style.Bottom(16), style.Height(30),
						style.Padding(0, 12), style.Gap(7), style.Radius(radiusFull),
						style.Align(style.Center), style.Cursor(style.CursorPointer),
						style.Background(adaptiveInk.Raise), style.BorderWidth(1), style.BorderColor(adaptiveInk.Line2),
						style.Hover(style.Background(adaptiveInk.Wash)),
						style.Shadow(style.BoxShadow{X: 0, Y: 8, Blur: 22, Spread: 0, Color: style.RGBA(0, 0, 0, 0.3)}),
					)
					pill.Children(func() {
						ui.Box().Style(
							style.Width(7), style.Height(7), style.Radius(4),
							style.Background(func() style.Color {
								_ = a.sig.revTune.Get()
								if r.isRecording() {
									return adaptiveInk.Bad
								}
								return adaptiveInk.OK
							}),
						)
						ui.Text(func() string {
							_ = a.sig.revTune.Get()
							return fmt.Sprintf("Motion · %g×", t.slow())
						}).Style(
							style.Font(MonoFont), style.FontSize(11.5), style.FontWeight(600),
							style.FontFeatures("tnum"), style.SingleLine(true),
							style.TextColor(adaptiveInk.Fg),
						)
					})
					pill.OnClick(func() {
						a.SetTuneMinimized(false)
					})
					return
				}

				ui.Column().Key("motion-debugger").Style(
					style.Attach(style.AnchorBottomRight, style.AnchorBottomRight),
					style.Right(16), style.Bottom(16), style.Width(tunePanelWidth),
					style.Padding(12), style.Gap(10), style.Radius(radiusCard),
					style.Background(adaptiveInk.Raise), style.BorderWidth(1), style.BorderColor(adaptiveInk.Line2),
					style.Shadow(style.BoxShadow{X: 0, Y: 12, Blur: 32, Spread: 0, Color: style.RGBA(0, 0, 0, 0.34)}),
				).Children(func() {
					// Header: status indicator, clip title, Live button, Minimize, Close.
					ui.Row().Style(style.Width(style.Fill), style.Gap(6), style.Align(style.Center)).Children(func() {
						ui.Box().Style(
							style.Width(7), style.Height(7), style.Radius(4),
							style.Background(func() style.Color {
								_ = a.sig.revTune.Get()
								switch {
								case r.isRecording():
									return adaptiveInk.Bad
								case r.viewing:
									return adaptiveInk.Accent
								default:
									return adaptiveInk.OK
								}
							}),
						)
						ui.Text(func() string {
							_ = a.sig.revTune.Get()
							if r.label != "" {
								return r.label
							}
							return "Motion"
						}).Style(
							style.Grow(1), style.Shrink(1), style.MinWidth(0),
							style.FontSize(12), style.FontWeight(600),
							style.SingleLine(true), style.Ellipsis("…"),
							style.TextColor(adaptiveInk.Fg),
						)
						ui.Dynamic(func() {
							_ = a.sig.revTune.Get()
							kind := buttonGhost
							if r.viewing {
								kind = buttonPrimary
							}
							btn := button(kind, "Live", nil).Key("motion-live").Style(
								style.Height(22), style.Padding(0, 9), style.Radius(radiusFull),
							)
							if !r.viewing {
								btn.Disabled(true).DimDisabled(false).Style(style.TextColor(adaptiveInk.Muted))
							}
							btn.OnClick(a.exitMotionPlayback)
						})
						button(buttonGhost, "", icMinus).Key("motion-minimize").Label("Minimize motion debugger").Style(
							style.Width(24), style.Height(24), style.Padding(0), style.Justify(style.Center),
						).OnClick(func() {
							a.SetTuneMinimized(true)
						})
						button(buttonGhost, "", icCross).Key("motion-close").Label("Close motion debugger").Style(
							style.Width(24), style.Height(24), style.Padding(0), style.Justify(style.Center),
						).OnClick(func() {
							a.SetTuneOpen(false)
						})
					})

					// Global playback speed pills (1x / 0.5x / 0.25x / 0.1x).
					ui.Row().Style(style.Width(style.Fill), style.Gap(8), style.Align(style.Center)).Children(func() {
						ui.Text("Speed").Style(style.FontSize(11.5), style.TextColor(adaptiveInk.Muted), style.Width(42))
						ui.Row().Style(
							style.Grow(1), style.Gap(3), style.Padding(2),
							style.Radius(radiusFull), style.Background(adaptiveInk.Wash),
						).Children(func() {
							ui.Dynamic(func() {
								_ = a.sig.revTune.Get()
								for _, speed := range []float32{1, 0.5, 0.25, 0.1} {
									sp := speed
									active := t.slow() == sp
									btn := ui.ButtonBase().Key(fmt.Sprintf("speed-%g", sp)).Style(
										style.Grow(1), style.Height(22), style.Radius(radiusFull),
										style.Align(style.Center), style.Justify(style.Center),
										style.Cursor(style.CursorPointer),
										style.When(active, style.Background(adaptiveInk.Pill)),
										style.When(!active, style.Hover(style.Background(adaptiveInk.Track))),
									)
									ink := adaptiveInk.Muted
									if active {
										ink = adaptiveInk.PillInk
									}
									btn.Children(func() {
										ui.Text(fmt.Sprintf("%g×", sp)).Style(
											style.Font(MonoFont), style.FontSize(11), style.FontWeight(600),
											style.FontFeatures("tnum"), style.SingleLine(true),
											style.TextColor(ink),
										)
									})
									btn.OnClick(func() {
										t.Slow = sp
										a.Sync()
									})
								}
							})
						})
					})

					// Exact animation-bounded scrubber & frame transport.
					ui.Column().Style(style.Width(style.Fill), style.Gap(6)).Children(func() {
						a.motionScrubTrack()
						ui.Row().Style(style.Width(style.Fill), style.Gap(4), style.Align(style.Center)).Children(func() {
							ui.Dynamic(func() {
								_ = a.sig.revTune.Get()
								hasFrames := len(r.frames) > 0
								canPlay := len(r.frames) > 1
								playIcon := icTunePlay
								playLabel := "Play captured motion"
								if r.playing {
									playIcon = icPause
									playLabel = "Pause playback"
								}
								buttonOff(buttonGhost, "", playIcon, !canPlay).Key("motion-play").Label(playLabel).
									Style(style.Width(26), style.Height(24), style.Padding(0), style.Justify(style.Center)).
									OnClick(a.toggleMotionPlay)
								buttonOff(buttonGhost, "", icBack, !hasFrames).Key("motion-prev").Label("Previous frame").
									Style(style.Width(26), style.Height(24), style.Padding(0), style.Justify(style.Center)).
									OnClick(func() { a.stepMotionFrame(-1) })
								buttonOff(buttonGhost, "", icForward, !hasFrames).Key("motion-next").Label("Next frame").
									Style(style.Width(26), style.Height(24), style.Padding(0), style.Justify(style.Center)).
									OnClick(func() { a.stepMotionFrame(1) })
							})
							ui.Spacer()
							ui.Text(func() string {
								_ = a.sig.revTune.Get()
								switch {
								case r.isRecording():
									return fmt.Sprintf("REC %.0f / %.0f ms", msFloat(r.pendingAt), msFloat(r.expectedDur))
								case len(r.frames) > 0:
									return fmt.Sprintf("%.0f / %.0f ms · %d/%d",
										msFloat(r.currentAt()), msFloat(r.duration), r.cursor+1, len(r.frames))
								case !a.hasCapture():
									return "Speed only"
								default:
									return "Trigger any transition"
								}
							}).Style(
								style.Font(MonoFont), style.FontSize(11), style.FontWeight(500),
								style.FontFeatures("tnum"), style.SingleLine(true),
								style.TextColor(adaptiveInk.Muted),
							)
						})
					})

					// Hairline divider + default-collapsed Advanced album-flight drawer.
					ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(adaptiveInk.Line))
					ui.Row().Style(style.Width(style.Fill), style.Align(style.Center)).Children(func() {
						ui.Dynamic(func() {
							_ = a.sig.revTune.Get()
							ic := icChevron
							if t.advanced {
								ic = icChevronUp
							}
							btn := ui.ButtonBase().Key("motion-advanced-toggle").Style(
								style.Width(style.Fill), style.Height(22), style.Padding(0, 4),
								style.Gap(6), style.Align(style.Center), style.Radius(radiusControl),
								style.Cursor(style.CursorPointer),
								style.Hover(style.Background(adaptiveInk.Wash)),
							)
							btn.Children(func() {
								ui.Text("Advanced").Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(adaptiveInk.Muted))
								ui.Spacer()
								ui.Icon(ic).Style(style.FontSize(12), style.TextColor(adaptiveInk.Muted))
							})
							btn.OnClick(func() {
								t.advanced = !t.advanced
								a.bumpTune()
							})
						})
					})

					ui.Show(func() bool {
						_ = a.sig.revTune.Get()
						return t.advanced
					}, func() {
						a.tuneAdvancedDrawer()
					})
				})
			})
		})
	})
}

func msFloat(d time.Duration) float64 {
	return float64(d) / float64(time.Millisecond)
}

func (a *App) motionScrubTrack() {
	r := &a.tune.rec
	const (
		w     = float32(tuneScrubTrackW)
		thumb = float32(12)
		pad   = thumb / 2
		span  = w - thumb
	)
	track := ui.Box().Key("motion-scrubber").Style(
		style.Width(w), style.Height(20),
		style.Cursor(style.CursorPointer),
	)
	dragging := false
	setAt := func(x float32) {
		a.scrubMotionToFrac((x - pad) / span)
	}
	track.OnPointer(func(ev ui.PointerEvent) {
		if len(r.frames) == 0 {
			return
		}
		switch ev.Kind {
		case ui.PointerPress:
			if ev.Button == 0 {
				dragging = true
				setAt(ev.X)
			}
		case ui.PointerMove:
			if dragging {
				setAt(ev.X)
			}
		case ui.PointerRelease, ui.PointerCancel:
			dragging = false
		}
	})
	frac := func() float32 {
		_ = a.sig.revTune.Get()
		return r.frac()
	}
	hasData := func() bool {
		_ = a.sig.revTune.Get()
		return r.isRecording() || len(r.frames) > 0
	}
	track.Children(func() {
		ui.Box().Style(
			style.Position(style.Absolute), style.Left(pad), style.Right(pad),
			style.Top(8), style.Height(4), style.Radius(2),
			style.Background(adaptiveInk.Track),
		)
		ui.Box().Style(
			style.Position(style.Absolute), style.Left(pad),
			style.Top(8), style.Height(4), style.Radius(2),
			style.Width(func() style.Length { return style.Px(frac() * span) }),
			style.Background(func() style.Color {
				_ = a.sig.revTune.Get()
				if r.isRecording() {
					return adaptiveInk.Bad
				}
				return adaptiveInk.Accent
			}),
		)
		ui.Show(hasData, func() {
			ui.Box().Style(
				style.Position(style.Absolute),
				style.Left(func() style.Length { return style.Offset(frac() * span) }),
				style.Top(4), style.Width(thumb), style.Height(thumb),
				style.Radius(pad), style.Background(adaptiveInk.Fg),
				style.Shadow(style.BoxShadow{Y: 1, Blur: 3, Color: style.RGBA(0, 0, 0, 0.35)}),
			)
		})
	})
}

func (a *App) tuneAdvancedDrawer() {
	t := &a.tune
	ui.Column().Key("motion-advanced").Style(style.Width(style.Fill), style.Gap(8)).Children(func() {
		ms := func(v float32) string { return fmt.Sprintf("%.0f ms", v) }
		f2 := func(v float32) string { return fmt.Sprintf("%.2f", v) }
		a.tuneSlider("In", &t.In, 150, 900, 10, ms)
		a.tuneSlider("Out", &t.Out, 150, 900, 10, ms)
		a.tuneSlider("Bounce", &t.Bounce, -0.3, 0.4, 0.01, f2)
		a.tuneSlider("Blur", &t.Blur, 0, 24, 0.5, func(v float32) string { return fmt.Sprintf("%.1f", v) })
		a.tuneSlider("Dim", &t.Dim, 0, 0.5, 0.01, f2)
		a.tuneSlider("Text from", &t.Text, 0.2, 0.95, 0.01, f2)
		ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
			ui.Dynamic(func() {
				_ = a.sig.revTune.Get()
				kind := buttonGhost
				if t.scrubbing {
					kind = buttonPlain
				}
				button(kind, "Scrub", nil).Key("scrub").Style(style.Height(24), style.Padding(0, 8, 0, 8)).OnClick(func() {
					t.scrubbing = !t.scrubbing
					t.Scrub = unit(a.fly.q)
					a.Sync()
				})
				button(buttonGhost, "Replay", nil).Key("replay").Style(style.Height(24), style.Padding(0, 8, 0, 8)).OnClick(func() {
					t.scrubbing = false
					a.tuneReplay()
				})
				if a.Capture != nil {
					word := "Film"
					if t.film != nil {
						word = "Filming…"
					}
					button(buttonGhost, word, nil).Key("film").Style(style.Height(24), style.Padding(0, 8, 0, 8)).OnClick(func() {
						a.tuneFilm()
					})
				}
				button(buttonGhost, "Defaults", nil).Key("defaults").Style(style.Height(24), style.Padding(0, 8, 0, 8)).OnClick(func() {
					slow, film, adv, rec := t.Slow, t.film, t.advanced, t.rec
					*t = tuneDefaults
					t.Slow, t.loaded, t.open, t.dirty, t.film, t.advanced, t.rec = slow, true, true, true, film, adv, rec
					t.save()
					a.Sync()
				})
			})
		})
		ui.Show(func() bool {
			_ = a.sig.revTune.Get()
			return t.scrubbing
		}, func() {
			a.tuneSlider("q", &t.Scrub, 0, 1, 0.001, f2)
		})
	})
}

// tuneSlider is a row of the advanced drawer: name, a track to press and drag
// along, and v's value as format writes it.
func (a *App) tuneSlider(name string, v *float32, lo, hi, step float32, format func(float32) string) {
	const w = 150
	ui.Row().Key(name).Style(style.Gap(8), style.Align(style.Center)).Children(func() {
		ui.Text(name).Style(style.FontSize(11.5), style.TextColor(adaptiveInk.Muted), style.Width(64))
		track := ui.Box().Style(style.Width(w), style.Height(20), style.Cursor(style.CursorPointer))
		dragging := false
		setAt := func(x float32) {
			n := lo + (hi-lo)*unit(x/w)
			if step > 0 {
				n = lo + step*float32(int((n-lo)/step+0.5))
			}
			if n != *v {
				*v, a.tune.dirty = n, true
				a.Sync()
			}
		}
		track.OnPointer(func(ev ui.PointerEvent) {
			switch ev.Kind {
			case ui.PointerPress:
				if ev.Button == 0 {
					dragging = true
					setAt(ev.X)
				}
			case ui.PointerMove:
				if dragging {
					setAt(ev.X)
				}
			case ui.PointerRelease, ui.PointerCancel:
				if dragging {
					dragging = false
					a.tune.save()
				}
			}
		})
		frac := func() float32 {
			_ = a.sig.revTune.Get()
			_ = a.sig.fly.Get()
			return unit((*v - lo) / (hi - lo))
		}
		track.Children(func() {
			ui.Box().Style(style.Position(style.Absolute), style.Left(0), style.Right(0), style.Top(8), style.Height(4), style.Radius(2), style.Background(adaptiveInk.Track))
			ui.Box().Style(
				style.Position(style.Absolute), style.Left(0), style.Top(8), style.Height(4),
				style.Width(func() style.Length { return style.Px(frac() * w) }),
				style.Radius(2), style.Background(adaptiveInk.Accent),
			)
			ui.Box().Style(
				style.Position(style.Absolute),
				style.Left(func() style.Length { return style.Offset(frac()*w - 7) }),
				style.Top(3), style.Width(14), style.Height(14),
				style.Radius(7), style.Background(adaptiveInk.Fg),
			)
		})
		ui.Text(func() string {
			_ = a.sig.revTune.Get()
			_ = a.sig.fly.Get()
			return format(*v)
		}).Style(style.Font(MonoFont), style.FontSize(11), style.FontWeight(500), style.FontFeatures("tnum"), style.SingleLine(true), style.TextColor(adaptiveInk.Fg))
	})
}

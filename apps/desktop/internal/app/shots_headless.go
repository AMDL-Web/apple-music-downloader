package app

import (
	"cmp"
	"errors"
	"fmt"
	"image"
	"math"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	appui "amdl/apps/desktop/internal/ui"
	"amdl/apps/desktop/locales"
)

const (
	defaultShotWidth  = 1280
	defaultShotHeight = 800
	defaultShotScale  = 2
	minHeadedWidth    = 820
	minHeadedHeight   = 560
	minShotWidth      = 320
	minShotHeight     = 240
	maxShotDim        = 8192
	minShotScale      = 0.25
	maxShotScale      = 4
)

// parseShotSize parses a WxH string in DIPs, defaulting empty input to 1280x800.
func parseShotSize(s string) (int, int, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return defaultShotWidth, defaultShotHeight, nil
	}
	normalized := strings.NewReplacer("X", "x", "×", "x").Replace(s)
	parts := strings.Split(normalized, "x")
	if len(parts) != 2 {
		return 0, 0, fmt.Errorf("invalid -size %q: want WxH (for example 1280x800)", s)
	}
	w, errW := strconv.Atoi(strings.TrimSpace(parts[0]))
	h, errH := strconv.Atoi(strings.TrimSpace(parts[1]))
	if errW != nil || errH != nil || w < minShotWidth || h < minShotHeight || w > maxShotDim || h > maxShotDim {
		return 0, 0, fmt.Errorf("invalid -size %q: width must be %d..%d and height %d..%d", s, minShotWidth, maxShotDim, minShotHeight, maxShotDim)
	}
	return w, h, nil
}

// parseShotScale validates a render scale factor, defaulting unset 0 to 2.
// When explicit is true, 0 is rejected rather than defaulted.
func parseShotScale(v float64, explicit bool) (float32, error) {
	if !explicit && v == 0 {
		return defaultShotScale, nil
	}
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, fmt.Errorf("invalid -scale %v: must be in [%g, %d]", v, minShotScale, maxShotScale)
	}
	f := float32(v)
	if f < minShotScale || f > maxShotScale {
		return 0, fmt.Errorf("invalid -scale %v: must be in [%g, %d]", v, minShotScale, maxShotScale)
	}
	return f, nil
}

// headlessLoop owns the single UI goroutine and ui.Tester for -headless -shots,
// driving real backend/store/artwork callbacks without opening any OS window.
type headlessTask struct {
	fn   func()
	sync bool
	post func()
}

type headlessLoop struct {
	w, h     int
	scale    float32
	dark     bool
	tt       *ui.Tester
	dirty    bool
	lastWall time.Time

	queue    chan headlessTask
	stop     chan struct{}
	done     chan struct{}
	stopOnce sync.Once
}

func newHeadlessLoop(w, h int, scale float32) *headlessLoop {
	return &headlessLoop{
		w:     w,
		h:     h,
		scale: scale,
		queue: make(chan headlessTask, 4096),
		stop:  make(chan struct{}),
		done:  make(chan struct{}),
	}
}

func (h *headlessLoop) tryPost(fn func()) bool {
	select {
	case h.queue <- headlessTask{fn: fn, sync: true}:
		return true
	case <-h.done:
		return false
	}
}

func (h *headlessLoop) tryPostNoSync(fn func()) bool {
	select {
	case h.queue <- headlessTask{fn: fn, sync: false}:
		return true
	case <-h.done:
		return false
	}
}

func (h *headlessLoop) tryPostWith(fn, post func()) bool {
	select {
	case h.queue <- headlessTask{fn: fn, post: post}:
		return true
	case <-h.done:
		return false
	}
}

// do runs fn on the headless UI goroutine and waits for it to finish.
func (h *headlessLoop) do(fn func()) bool {
	done := make(chan struct{})
	wrapped := func() {
		defer close(done)
		fn()
	}
	select {
	case h.queue <- headlessTask{fn: wrapped, sync: true}:
	case <-h.done:
		return false
	}
	select {
	case <-done:
		return true
	case <-h.done:
		return false
	}
}

func (h *headlessLoop) requestStop() {
	h.stopOnce.Do(func() { close(h.stop) })
}

// withFastShaders temporarily disables CPU-heavy MyGo shaders (backdrop glow
// and scroll edge fades) during discarded intermediate headless frames while
// keeping production captures faithful.
func (a *App) withFastShaders(fn func()) {
	prevFlat, prevFades := a.view.FlatBackdrop, a.view.EdgeFades
	a.view.FlatBackdrop, a.view.EdgeFades = true, false
	a.view.Sync()
	defer func() {
		a.view.FlatBackdrop, a.view.EdgeFades = prevFlat, prevFades
		a.view.Sync()
	}()
	fn()
}

func (h *headlessLoop) syncDark(dark bool) {
	if h.dark != dark {
		h.dark = dark
		h.tt.SetDark(dark)
		h.dirty = false
	}
}

// advanceWall moves ui.Tester's virtual clock forward by real wall time elapsed
// since the previous step so backend timestamps (download speeds, relative
// ages) and UI animations stay aligned with the live backend.
func (h *headlessLoop) advanceWall() time.Duration {
	now := time.Now()
	if h.lastWall.IsZero() {
		h.lastWall = now
		return 0
	}
	elapsed := now.Sub(h.lastWall)
	h.lastWall = now
	if elapsed <= 0 {
		return 0
	}
	h.tt.Advance(elapsed)
	return elapsed
}

func (h *headlessLoop) render(a *App, fast bool) {
	doRender := func() {
		dark := a.headlessDark()
		if h.dark != dark {
			// SetDark renders a frame itself.
			h.dark = dark
			h.tt.SetDark(dark)
		} else {
			h.tt.Frame()
		}
		h.dirty = false
	}
	if fast {
		a.withFastShaders(doRender)
		return
	}
	doRender()
}

func (h *headlessLoop) run(a *App, onStart func()) {
	a.withFastShaders(func() {
		h.tt = ui.NewTester(a.view.View, float32(h.w), float32(h.h))
		h.tt.SetLocale(locales.Current())
		h.tt.SetScale(h.scale)
		h.dark = a.headlessDark()
		h.tt.SetDark(h.dark)
		h.lastWall = time.Now()
	})
	if onStart != nil {
		onStart()
	}

	// Coalesce background store/artwork posts into fast flat frames so View
	// kicks off lazy fetches (artwork, followed jobs) without running the
	// CPU-interpreted backdrop shader for discarded intermediate frames.
	const coalesceInterval = 500 * time.Millisecond
	ticker := time.NewTicker(coalesceInterval)
	defer ticker.Stop()

	runTask := func(item headlessTask) {
		item.fn()
		if item.post != nil {
			item.post()
		} else if item.sync {
			a.view.Sync()
		}
		h.dirty = true
	}

	drain := func() {
		for {
			select {
			case item := <-h.queue:
				runTask(item)
			default:
				return
			}
		}
	}

	for {
		select {
		case <-h.stop:
			close(h.done)
			return
		case item := <-h.queue:
			runTask(item)
			drain()
		case <-ticker.C:
			drain()
			if h.dirty {
				a.withFastShaders(func() {
					h.advanceWall()
					h.render(a, false)
				})
			}
		}
	}
}

func (a *App) runHeadless() error {
	a.headless = newHeadlessLoop(a.shotW, a.shotH, a.shotScale)
	if err := a.initView(); err != nil {
		return err
	}
	if a.opts.fastShaders {
		a.view.FlatBackdrop, a.view.EdgeFades = true, false
	}
	var shotErr error
	shotDone := make(chan struct{})
	a.headless.run(a, func() {
		a.connect()
		if a.updater != nil {
			a.updater.Start()
		}
		go func() {
			defer close(shotDone)
			shotErr = a.captureScreens(a.opts.Shots)
		}()
	})
	<-shotDone
	a.quit()
	return shotErr
}

// headlessDark maps the view's effective appearance to ui.Tester.SetDark.
func (a *App) headlessDark() bool {
	switch appearanceOf(a.view) {
	case mygo.ThemeLight:
		return false
	case mygo.ThemeDark:
		return true
	default:
		return true
	}
}

// runShotSetup applies setup on the UI thread; in headless mode it also draws
// an immediate fast frame so lazy artwork/search fetches and color transitions
// start at the beginning of the settle window.
func (a *App) runShotSetup(setup func()) {
	if a.headless == nil {
		a.post(setup)
		return
	}
	a.headless.do(func() {
		setup()
		a.view.Sync()
		a.withFastShaders(func() {
			a.headless.advanceWall()
			a.headless.render(a, false)
		})
	})
}

func (a *App) setShotSize(w, h int) {
	if a.headless != nil {
		changed := a.headless.w != w || a.headless.h != h
		a.headless.w, a.headless.h = w, h
		if a.headless.tt != nil && changed {
			a.withFastShaders(func() {
				a.headless.tt.Resize(float32(w), float32(h))
			})
			a.headless.dirty = true
		}
		return
	}
	a.win.SetContentSize(w, h)
}

func (a *App) captureMain(path string) error {
	if a.headless == nil {
		img, err := a.win.CapturePage()
		if err != nil {
			return err
		}
		return os.WriteFile(path, img, 0o644)
	}
	var img *image.RGBA
	ok := a.headless.do(func() {
		// Advance by real wall time elapsed (plus enough to finish short
		// AnimateColor/AnimateTo eases when settle was very short) while
		// CPU-heavy shaders are bypassed, then render the final frame with
		// full backdrop and edge-fade shaders.
		a.withFastShaders(func() {
			elapsed := a.headless.advanceWall()
			a.headless.syncDark(a.headlessDark())
			a.headless.tt.Frame()
			if elapsed < time.Second {
				a.headless.tt.Advance(time.Second - elapsed)
			}
		})
		a.headless.render(a, false)
		img = cloneRGBA(a.headless.tt.Image())
	})
	if !ok {
		return errors.New("headless loop stopped before capture")
	}
	return writePNG(path, img)
}

func (a *App) capturePanelHeadless(path string, settle time.Duration) error {
	var pt *ui.Tester
	// First pass lays out the panel, triggers lazy cover fetches via a.Art,
	// and measures the fitted height via FitPanel.
	ok := a.headless.do(func() {
		a.view.PanelOpened()
		pt = ui.NewTester(a.view.Panel, appui.PanelWidth, float32(cmp.Or(a.panelH, 460)))
		pt.SetLocale(locales.Current())
		pt.SetScale(a.shotScale)
		pt.SetDark(a.headlessDark())
		pt.Frame()
		if a.panelH > 0 {
			pt.Resize(appui.PanelWidth, float32(a.panelH))
		}
	})
	if !ok {
		return errors.New("headless loop stopped before panel layout")
	}
	if settle > 0 {
		time.Sleep(settle)
	}
	var img *image.RGBA
	ok = a.headless.do(func() {
		pt.SetDark(a.headlessDark())
		if a.panelH > 0 {
			pt.Resize(appui.PanelWidth, float32(a.panelH))
		}
		pt.Advance(max(settle, time.Second))
		pt.Frame()
		img = cloneRGBA(pt.Image())
		a.view.PanelClosed()
	})
	if !ok {
		return errors.New("headless loop stopped before panel capture")
	}
	return writePNG(path, img)
}

func (a *App) quitShots() {
	if a.headless != nil {
		a.headless.requestStop()
		return
	}
	mygo.App.Quit()
}

func cloneRGBA(src *image.RGBA) *image.RGBA {
	if src == nil {
		return nil
	}
	dst := image.NewRGBA(src.Rect)
	copy(dst.Pix, src.Pix)
	return dst
}

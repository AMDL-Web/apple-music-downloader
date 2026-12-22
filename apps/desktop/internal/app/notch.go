//go:build !js

package app

import (
	"runtime"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/mode"
	appui "amdl/apps/desktop/internal/ui"
	"amdl/apps/desktop/locales"
)

const (
	notchPauseGrace   = 15 * time.Second
	notchCompactDelay = 900 * time.Millisecond
)

// cursorPoint returns the pointer's current screen coordinates; tests swap it.
var cursorPoint = func() mygo.Point { return mygo.Screen.CursorScreenPoint() }

// notchNow returns the current time for pause-grace logic; tests swap it.
var notchNow = time.Now

// notchOS defaults to runtime.GOOS; tests swap it to exercise macOS-only
// greeting logic on Linux CI.
var notchOS = runtime.GOOS

// notchHost manages the macOS top-edge notch panel window, pointer dwell
// detection, frame compaction, activity wings pause-grace, first-use greeting,
// and lazy audio spectrum gating.
type notchHost struct {
	a     *App
	state *appui.NotchState
	win   *mygo.Window

	winW, winH float32
	screenX    float32
	screenY    float32

	pausedAt     time.Time
	pauseTimer   *time.Timer
	compactTimer *time.Timer
	byeTimer     *time.Timer
	pollTimer    *time.Timer
	moveTimer    *time.Timer
	enteredAt    time.Time
	lastInside   time.Time
	lastMovePoll time.Time

	passing bool // clicks pass through outside the rendered notch silhouette
	watched bool // global/local pointer monitor is installed
	active  bool // app is active, when global moves over menu bar go unseen
	polling bool // a scheduled poll is in flight
	closed  bool

	unwatch         func()
	offDisplay      func()
	offBecomeActive func()
	offResignActive func()
}

func newNotchHost(a *App) *notchHost {
	st := &appui.NotchState{
		ShowVirtual: a.settings.NotchVirtual,
	}
	st.Ensure()
	n := &notchHost{
		a:     a,
		state: st,
	}
	st.WindowVisible = func() bool { return n.win != nil && n.win.IsVisible() }
	st.OnKeep = n.keep
	st.OnOpenMain = func(expand bool) {
		if expand && a.view != nil && a.view.Player != nil {
			a.view.Player.Expand()
		}
		a.ShowWindow()
	}
	n.measure()
	n.winW, n.winH = st.CompactFrameSize()
	n.place()
	n.win = mygo.NewWindow(mygo.WindowOptions{
		Title: locales.PlayerNotchMiniTitle(),
		Panel: true,
		// ShowInactive alone still lets a click take the keyboard before
		// the main window returns from a different Space.
		DisableFocus:  true,
		Hidden:        true,
		Frameless:     true,
		Transparent:   true,
		DisableShadow: true,
		DisableResize: true,
		X:             int(n.screenX),
		Y:             int(n.screenY),
		Width:         int(n.winW),
		Height:        int(n.winH),
		Content:       ui.View(func() { a.view.NotchView(st) }),
	})
	// Keep the panel alive until the app quits.
	n.win.OnClose(func(e *mygo.CloseEvent) {
		if !a.quitting && !n.closed {
			e.PreventDefault()
		}
	})
	raiseAboveMenuBar(n.win.NativeHandle())
	n.win.SetIgnoreMouseEvents(true)
	n.passing = true
	if a.settings.NotchPlayer {
		n.win.ShowInactive()
		pinToTop(n.win.NativeHandle(), float64(n.winW), float64(n.winH))
	}
	n.offDisplay = mygo.Screen.OnDisplaysChanged(func() {
		if n.closed {
			return
		}
		n.measure()
		if n.state.Open || n.state.Hello {
			n.winW, n.winH = appui.NotchFullW, appui.NotchFullH
		} else {
			n.winW, n.winH = n.state.CompactFrameSize()
		}
		n.place()
		pinToTop(n.win.NativeHandle(), float64(n.winW), float64(n.winH))
	})
	n.active = true
	n.offBecomeActive = mygo.App.OnDidBecomeActive(func() {
		if n.closed {
			return
		}
		n.active = true
		n.poll()
	})
	n.offResignActive = mygo.App.OnDidResignActive(func() {
		n.active = false
	})
	n.watch()
	n.poll()
	n.syncSpectrum()
	return n
}

func (n *notchHost) hasTrack() bool {
	if n == nil || n.a == nil || n.a.view == nil || n.a.view.Player == nil {
		return false
	}
	p := n.a.view.Player
	return p.Current().ID != "" || p.State.Peek().Loading
}

func (n *notchHost) isPlaying() bool {
	if n == nil || n.a == nil || n.a.view == nil || n.a.view.Player == nil {
		return false
	}
	st := n.a.view.Player.State.Peek()
	return st.Playing && st.Failure == ""
}

func (n *notchHost) measure() {
	n.state.W0, n.state.H0, n.state.Real = 200, 32, false
	if w, h, ok := notchSize(); ok {
		n.state.W0, n.state.H0, n.state.Real = float32(w), float32(h), true
	} else if h := menuBarHeight(); h > 0 {
		n.state.H0 = float32(h)
	}
	n.state.Bump()
	n.syncSpectrum()
}

func (n *notchHost) place() {
	d := mygo.Screen.PrimaryDisplay()
	n.screenX = float32(d.Bounds.X) + (float32(d.Bounds.Width)-n.winW)/2
	n.screenY = float32(d.Bounds.Y)
}

func (n *notchHost) resizeWindow(w, h float32) {
	if n.winW == w && n.winH == h {
		return
	}
	n.winW, n.winH = w, h
	if n.win == nil {
		return
	}
	n.place()
	pinToTop(n.win.NativeHandle(), float64(n.winW), float64(n.winH))
}

func (n *notchHost) ensureFullFrame() {
	n.stopCompactTimer()
	n.resizeWindow(appui.NotchFullW, appui.NotchFullH)
}

func (n *notchHost) scheduleCompactFrame() {
	n.stopCompactTimer()
	if n.win == nil || n.state.Open || n.state.Hello || n.closed {
		return
	}
	cw, ch := n.state.CompactFrameSize()
	if n.winW == cw && n.winH == ch {
		return
	}
	var timer *time.Timer
	timer = time.AfterFunc(notchCompactDelay, func() {
		mygo.RunOnMain(func() {
			if n.closed || n.compactTimer != timer {
				return
			}
			n.compactTimer = nil
			if n.state.Open || n.state.Hello || n.win == nil || !n.win.IsVisible() {
				return
			}
			cw, ch := n.state.CompactFrameSize()
			n.resizeWindow(cw, ch)
		})
	})
	n.compactTimer = timer
}

func (n *notchHost) stopCompactTimer() {
	if n.compactTimer != nil {
		n.compactTimer.Stop()
		n.compactTimer = nil
	}
}

func (n *notchHost) stopPauseTimer() {
	if n.pauseTimer != nil {
		n.pauseTimer.Stop()
		n.pauseTimer = nil
	}
}

func (n *notchHost) stopByeTimer() {
	if n.byeTimer != nil {
		n.byeTimer.Stop()
		n.byeTimer = nil
	}
}

func (n *notchHost) stopPollTimer() {
	if n.pollTimer != nil {
		n.pollTimer.Stop()
		n.pollTimer = nil
	}
	n.polling = false
}

func (n *notchHost) stopMoveTimer() {
	if n.moveTimer != nil {
		n.moveTimer.Stop()
		n.moveTimer = nil
	}
}

func (n *notchHost) watch() {
	on := !n.closed && (n.a.settings.NotchPlayer || n.state.Hello)
	switch {
	case on && n.unwatch == nil:
		n.unwatch, n.watched = watchPointer(n.onPointerMove)
	case !on && n.unwatch != nil:
		n.unwatch()
		n.unwatch, n.watched = nil, false
	}
}

// onPointerMove throttles background global mouse-move callbacks while the
// notch is closed and passing clicks through so high-polling mice do not wake
// the main thread hundreds of times per second. A trailing timer ensures the
// final resting pointer position is never dropped when motion stops mid-window.
func (n *notchHost) onPointerMove() {
	if n.closed {
		return
	}
	if !n.state.Open && n.passing && !n.state.Hello {
		now := notchNow()
		if rem := 40*time.Millisecond - now.Sub(n.lastMovePoll); rem > 0 {
			if n.moveTimer == nil {
				var timer *time.Timer
				timer = time.AfterFunc(rem, func() {
					mygo.RunOnMain(func() {
						if n.closed || n.moveTimer != timer {
							return
						}
						n.moveTimer = nil
						n.lastMovePoll = notchNow()
						n.poll()
					})
				})
				n.moveTimer = timer
			}
			return
		}
		n.stopMoveTimer()
		n.lastMovePoll = now
	}
	n.poll()
}

func (n *notchHost) applySettings(s mode.Settings) {
	if n == nil || n.closed {
		return
	}
	n.state.ShowVirtual = s.NotchVirtual
	n.setEnabled(s.NotchPlayer)
	n.syncActivity()
	n.state.Bump()
	n.syncSpectrum()
	n.a.syncArtLifecycle()
}

func (n *notchHost) setEnabled(on bool) {
	if n.win == nil {
		return
	}
	if on == n.win.IsVisible() {
		if on && !n.state.Open && !n.state.Hello {
			n.scheduleCompactFrame()
		}
		n.state.Bump()
		n.watch()
		return
	}
	if on {
		n.stopCompactTimer()
		if n.state.Open || n.state.Hello {
			n.winW, n.winH = appui.NotchFullW, appui.NotchFullH
		} else {
			n.winW, n.winH = n.state.CompactFrameSize()
		}
		n.place()
		n.win.ShowInactive()
		pinToTop(n.win.NativeHandle(), float64(n.winW), float64(n.winH))
		n.watch()
		n.poll()
		n.state.Bump()
		n.syncSpectrum()
		n.a.syncArtLifecycle()
		return
	}
	n.state.Open, n.state.Hello, n.state.Activity = false, false, false
	n.pausedAt = time.Time{}
	n.stopPauseTimer()
	n.stopCompactTimer()
	n.stopByeTimer()
	n.stopPollTimer()
	n.stopMoveTimer()
	n.passing = true
	n.win.SetIgnoreMouseEvents(true)
	n.win.Hide()
	n.watch()
	n.state.Bump()
	n.syncSpectrum()
	n.a.syncArtLifecycle()
}

// greet shows the notch once, as the first song plays on macOS, to a listener
// who never turned it on: it drops beneath the housing with a one-click Turn On
// pill and tucks itself away again if ignored.
func (n *notchHost) greet() {
	if n == nil || n.closed {
		return
	}
	s := n.a.settings
	if notchOS != "darwin" || s.NotchPlayer || s.NotchGreeted || n.a.demo != nil || n.a.opts.Shots != "" || n.a.opts.Preview != "" {
		return
	}
	s.NotchGreeted = true
	n.a.ApplySettings(s)
	n.state.Hello = true
	n.ensureFullFrame()
	n.state.Bump()
	if n.win == nil {
		return
	}
	n.win.ShowInactive()
	pinToTop(n.win.NativeHandle(), float64(n.winW), float64(n.winH))
	n.watch()
	n.poll()
	n.syncSpectrum()
	n.a.syncArtLifecycle()
	n.byeSoon(7 * time.Second)
}

func (n *notchHost) byeSoon(d time.Duration) {
	n.stopByeTimer()
	var timer *time.Timer
	timer = time.AfterFunc(d, func() {
		mygo.RunOnMain(func() {
			if n.closed || n.byeTimer != timer {
				return
			}
			n.byeTimer = nil
			switch {
			case !n.state.Hello:
			case n.state.Open || !n.passing:
				n.byeSoon(2 * time.Second)
			default:
				n.bye()
			}
		})
	})
	n.byeTimer = timer
}

func (n *notchHost) bye() {
	n.state.Hello = false
	n.state.Bump()
	if n.a.settings.NotchPlayer {
		if !n.state.Open {
			n.scheduleCompactFrame()
		}
		return
	}
	n.state.Open = false
	n.passing = true
	if n.win != nil {
		n.win.SetIgnoreMouseEvents(true)
	}
	n.stopByeTimer()
	var timer *time.Timer
	timer = time.AfterFunc(time.Second, func() {
		mygo.RunOnMain(func() {
			if n.closed || n.byeTimer != timer {
				return
			}
			n.byeTimer = nil
			if !n.state.Hello && !n.a.settings.NotchPlayer && n.win != nil {
				n.win.Hide()
				n.watch()
				n.syncSpectrum()
				n.a.syncArtLifecycle()
			}
		})
	})
	n.byeTimer = timer
}

// keep turns the notch player on permanently from its first-use greeting.
func (n *notchHost) keep() {
	if n == nil || n.closed {
		return
	}
	n.state.Hello = false
	n.stopByeTimer()
	next := n.a.settings
	next.NotchPlayer = true
	next.NotchGreeted = true
	n.a.ApplySettings(next)
	if n.a.view != nil {
		n.a.view.Sync()
	}
	n.setEnabled(true)
	if !n.state.Open {
		n.scheduleCompactFrame()
	}
}

// syncActivity keeps the cover + level wings visible while music plays and for
// notchPauseGrace after pausing, then tucks them back into the housing so they
// stop covering menu bar icons.
func (n *notchHost) syncActivity() {
	if n == nil || n.closed {
		return
	}
	s := n.a.settings
	n.state.ShowVirtual = s.NotchVirtual
	if !n.hasTrack() || !s.NotchPlayer || !s.NotchActivity || (!n.state.Real && !s.NotchVirtual) {
		n.state.Activity = false
		n.pausedAt = time.Time{}
		n.stopPauseTimer()
		return
	}
	if n.isPlaying() {
		n.state.Activity = true
		n.pausedAt = time.Time{}
		n.stopPauseTimer()
		return
	}
	if !n.state.Activity {
		n.pausedAt = time.Time{}
		n.stopPauseTimer()
		return
	}
	now := notchNow()
	if n.pausedAt.IsZero() {
		n.pausedAt = now
		n.startPauseTimer(notchPauseGrace)
		return
	}
	if rem := notchPauseGrace - now.Sub(n.pausedAt); rem > 0 {
		if n.pauseTimer == nil {
			n.startPauseTimer(rem)
		}
		return
	}
	n.state.Activity = false
	n.pausedAt = time.Time{}
	n.stopPauseTimer()
}

func (n *notchHost) startPauseTimer(d time.Duration) {
	n.stopPauseTimer()
	if n.win == nil || n.closed {
		return
	}
	var timer *time.Timer
	timer = time.AfterFunc(d, func() {
		mygo.RunOnMain(func() {
			if n.closed || n.pauseTimer != timer {
				return
			}
			n.pauseTimer = nil
			n.syncActivity()
			n.state.Bump()
			n.syncSpectrum()
			n.a.syncArtLifecycle()
			if n.win != nil {
				n.poll()
			}
		})
	})
	n.pauseTimer = timer
}

func (n *notchHost) target() (w, h float32) {
	n.syncActivity()
	return n.state.TargetSize(n.hasTrack())
}

func (n *notchHost) poll() {
	if n == nil || n.closed || (!n.a.settings.NotchPlayer && !n.state.Hello) {
		return
	}
	pt := cursorPoint()
	w, h := n.target()
	x := n.screenX + (n.winW-w)/2
	px, py := float32(pt.X), float32(pt.Y)
	slack := float32(6)
	inside := px >= x-slack && px <= x+w+slack && py >= n.screenY-slack && py <= n.screenY+h+slack
	if !n.state.Real && !n.a.settings.NotchVirtual && !n.state.Open && !n.state.Hello {
		// Without a physical notch, resting the pointer against the top center
		// edge of the primary display opens the player without covering the
		// menu bar at rest (and without triggering from a monitor stacked above).
		cx := n.screenX + n.winW/2
		inside = px >= cx-n.state.W0/2 && px <= cx+n.state.W0/2 && py >= n.screenY-1 && py <= n.screenY+1
	}
	now := notchNow()
	changed := false
	if inside {
		if n.lastInside.IsZero() || now.Sub(n.lastInside) > 100*time.Millisecond {
			n.enteredAt = now
		}
		n.lastInside = now
		// A pointer passing across the menu bar does not open it; one that
		// rests here for 300ms does. While greeting, stay on the Turn On pill.
		if !n.state.Open && !n.state.Hello && now.Sub(n.enteredAt) >= 300*time.Millisecond {
			n.state.Open, changed = true, true
		}
	} else if n.state.Open && now.Sub(n.lastInside) > 300*time.Millisecond {
		n.state.Open, changed = false, true
	}
	pass := !inside
	if n.win == nil {
		n.passing = pass
		return
	}
	if pass != n.passing {
		n.passing = pass
		n.win.SetIgnoreMouseEvents(pass)
	}
	if changed {
		if n.state.Open {
			n.ensureFullFrame()
		} else if !n.state.Hello {
			n.scheduleCompactFrame()
		}
		n.state.Bump()
		n.syncSpectrum()
		n.a.syncArtLifecycle()
	}
	n.pollAgain(inside)
}

func (n *notchHost) pollAgain(inside bool) {
	var d time.Duration
	switch {
	case inside || n.state.Open:
		d = 33 * time.Millisecond
	case n.active || !n.watched:
		d = 100 * time.Millisecond
	}
	if d == 0 || n.polling || n.closed {
		return
	}
	n.polling = true
	var timer *time.Timer
	timer = time.AfterFunc(d, func() {
		mygo.RunOnMain(func() {
			if n.closed || n.pollTimer != timer {
				return
			}
			n.pollTimer = nil
			n.polling = false
			n.poll()
		})
	})
	n.pollTimer = timer
}

func (n *notchHost) syncPlayback() {
	if n == nil || n.closed {
		return
	}
	n.syncActivity()
	n.state.Bump()
	if n.a.view != nil && n.a.view.Player != nil {
		st := n.a.view.Player.State.Peek()
		if st.Playing && !st.Loading && st.Failure == "" {
			n.greet()
		}
	}
	n.syncSpectrum()
	n.a.syncArtLifecycle()
}

func (n *notchHost) needsSpectrum() bool {
	if n == nil || n.closed || n.win == nil || !n.win.IsVisible() {
		return false
	}
	return n.state.Open || n.state.Hello || (n.state.Activity && (n.state.Real || n.a.settings.NotchVirtual))
}

func (n *notchHost) syncSpectrum() {
	if n == nil || n.a == nil || n.a.view == nil || n.a.view.Player == nil {
		return
	}
	if spec := n.a.view.Player.State.Peek().Spectrum; spec != nil && spec.SetActive != nil {
		spec.SetActive(n.needsSpectrum())
	}
}

func (n *notchHost) needsArtwork() bool {
	if n == nil || n.closed || n.win == nil || !n.win.IsVisible() {
		return false
	}
	return n.state.Open || n.state.Hello || (n.state.Activity && (n.state.Real || n.a.settings.NotchVirtual))
}

func (n *notchHost) close() {
	if n == nil || n.closed {
		return
	}
	n.closed = true
	n.stopPauseTimer()
	n.stopCompactTimer()
	n.stopByeTimer()
	n.stopPollTimer()
	n.stopMoveTimer()
	if n.unwatch != nil {
		n.unwatch()
		n.unwatch, n.watched = nil, false
	}
	if n.offDisplay != nil {
		n.offDisplay()
		n.offDisplay = nil
	}
	if n.offBecomeActive != nil {
		n.offBecomeActive()
		n.offBecomeActive = nil
	}
	if n.offResignActive != nil {
		n.offResignActive()
		n.offResignActive = nil
	}
	if n.win != nil {
		n.win.Close()
		n.win = nil
	}
}

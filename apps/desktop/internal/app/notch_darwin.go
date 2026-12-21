//go:build darwin

package app

import "github.com/ebitengine/purego/objc"

type nsPoint struct{ X, Y float64 }
type nsSize struct{ W, H float64 }
type nsRect struct {
	Origin nsPoint
	Size   nsSize
}
type nsEdgeInsets struct{ Top, Left, Bottom, Right float64 }

// notchSize returns the size of the camera housing of the display with the
// menu bar in points, or false if it has none.
func notchSize() (w, h float64, ok bool) {
	s := menuBarScreen()
	if s == 0 || !objc.Send[bool](s, objc.RegisterName("respondsToSelector:"), objc.RegisterName("safeAreaInsets")) {
		return 0, 0, false
	}
	insets := objc.Send[nsEdgeInsets](s, objc.RegisterName("safeAreaInsets"))
	if insets.Top <= 0 {
		return 0, 0, false
	}
	frame := objc.Send[nsRect](s, objc.RegisterName("frame"))
	left := objc.Send[nsRect](s, objc.RegisterName("auxiliaryTopLeftArea"))
	right := objc.Send[nsRect](s, objc.RegisterName("auxiliaryTopRightArea"))
	return frame.Size.W - left.Size.W - right.Size.W, insets.Top, true
}

// menuBarHeight returns the height of the menu bar of the display with it.
func menuBarHeight() float64 {
	s := menuBarScreen()
	if s == 0 {
		return 0
	}
	f := objc.Send[nsRect](s, objc.RegisterName("frame"))
	v := objc.Send[nsRect](s, objc.RegisterName("visibleFrame"))
	return f.Origin.Y + f.Size.H - (v.Origin.Y + v.Size.H)
}

// raiseAboveMenuBar puts a window above the menu bar, where the notch is,
// on every Space and over apps in full screen.
func raiseAboveMenuBar(handle uintptr) {
	win := objc.ID(handle)
	// MyGo makes every window titled, its title bar hidden, and AppKit
	// keeps titled windows below the menu bar: make this one borderless,
	// keeping its panel's style, which never activates the app.
	const nonactivatingPanel, fullSizeContentView = 1 << 7, 1 << 15
	win.Send(objc.RegisterName("setStyleMask:"), uint(nonactivatingPanel|fullSizeContentView))
	const mainMenuLevel = 24 // NSMainMenuWindowLevel
	win.Send(objc.RegisterName("setLevel:"), mainMenuLevel+3)
	// Joins all Spaces, stays as Spaces switch, full-screen auxiliary,
	// out of the window cycle. MyGo already attaches an activeAlways
	// NSTrackingArea on Panel surfaces and releases it on destroy.
	win.Send(objc.RegisterName("setCollectionBehavior:"), uint(1|1<<4|1<<8|1<<6))
}

// pinToTop moves a window of w×h points to the top middle of the display
// with the menu bar, over the menu bar, where AppKit would
// not otherwise let a window go.
func pinToTop(handle uintptr, w, h float64) {
	screen := menuBarScreen()
	if screen == 0 {
		return
	}
	f := objc.Send[nsRect](screen, objc.RegisterName("frame"))
	r := nsRect{nsPoint{f.Origin.X + (f.Size.W-w)/2, f.Origin.Y + f.Size.H - h}, nsSize{w, h}}
	objc.ID(handle).Send(objc.RegisterName("setFrame:display:"), r, true)
}

// menuBarScreen returns the screen with the menu bar: the first.
func menuBarScreen() objc.ID {
	screens := objc.ID(objc.GetClass("NSScreen")).Send(objc.RegisterName("screens"))
	if objc.Send[uint](screens, objc.RegisterName("count")) == 0 {
		return 0
	}
	return screens.Send(objc.RegisterName("objectAtIndex:"), uint(0))
}

// watchPointer calls fn on the main thread as the pointer moves, over this
// app's windows or another's, until stop is called.
func watchPointer(fn func()) (stop func(), ok bool) {
	// mouse moved, and left, right and other mouse dragged
	const mask = uint64(1<<5 | 1<<6 | 1<<7 | 1<<27)
	events := objc.ID(objc.GetClass("NSEvent"))
	global := objc.NewBlock(func(_ objc.Block, _ objc.ID) { fn() })
	local := objc.NewBlock(func(_ objc.Block, ev objc.ID) objc.ID { fn(); return ev })
	g := events.Send(objc.RegisterName("addGlobalMonitorForEventsMatchingMask:handler:"), mask, global)
	l := events.Send(objc.RegisterName("addLocalMonitorForEventsMatchingMask:handler:"), mask, local)
	g.Send(objc.RegisterName("retain"))
	l.Send(objc.RegisterName("retain"))
	return func() {
		for _, m := range []objc.ID{g, l} {
			if m != 0 {
				events.Send(objc.RegisterName("removeMonitor:"), m)
				m.Send(objc.RegisterName("release"))
			}
		}
		global.Release()
		local.Release()
	}, g != 0 && l != 0
}

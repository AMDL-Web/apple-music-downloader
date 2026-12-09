package ui

import (
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/locales"
)

// screenLayer is a screen's layer over the main column, by which it keeps
// its identity whichever screen is built beside it.
type screenLayer Screen

// screens builds the screen shown, and while the album page moves, the
// page over the screen it came from.
func (a *App) screens(k *Tokens, page func() float32) {
	f := &a.fly
	layer := func(s Screen) ui.Element {
		return ui.Column().Key(screenLayer(s)).Style(style.Position(style.Absolute), style.Top(0), style.Left(0), style.Right(0), style.Bottom(0))
	}

	underScreen := func() Screen {
		_ = a.sig.fly.Get()
		sc := a.sig.screen.Get()
		if sc == ScreenAlbum {
			return f.under
		}
		return sc
	}
	showUnder := func() bool {
		_ = a.sig.fly.Get()
		sc := a.sig.screen.Get()
		u := underScreen()
		return u != ScreenAlbum && (sc != ScreenAlbum || f.moving)
	}

	ui.Show(showUnder, func() {
		ui.DynamicOn(underScreen, func(u Screen) {
			l := layer(u)
			l.Style(ui.LiveOpacity(func() float32 {
				_ = a.sig.fly.Get()
				if f.moving && !f.growing() {
					if op := f.underShown(); op < 1 {
						return op
					}
				}
				return 1
			}))
			l.Blur(func() float64 {
				_ = a.sig.fly.Get()
				if f.moving && !f.growing() && !f.out && !f.still && !f.grow {
					if op := f.underShown(); op > 0 && op < 1 {
						return float64(flightBlur * (1 - op))
					}
				}
				return 0
			})
			l.Children(func() { a.screen(k, u, page) })
		})
	})

	// A page that grows is built over the whole column (growSurface).
	ui.Show(func() bool {
		_ = a.sig.fly.Get()
		sc := a.sig.screen.Get()
		return (sc == ScreenAlbum || f.moving) && !f.grow
	}, func() {
		l := layer(ScreenAlbum)
		l.Style(style.Invisible(func() bool {
			_ = a.sig.fly.Get()
			return !f.ready
		}))
		l.Children(func() { a.albumScreen(k, ui.Untrack(page)) })
	})

	ui.Show(func() bool {
		_ = a.sig.fly.Get()
		return f.moving && !f.grow
	}, func() {
		a.flightGuard()
	})
}

// flightGuard keeps the pointer from both screens while the page moves;
// Back and Escape still turn it round, and so does a click, while it goes
// out, where its cover lands: the screen under it shows that cover's place
// before it takes the pointer again. A page that grows is above the
// screens, so its guard is built over it (growSurface's caller).
func (a *App) flightGuard() {
	f := &a.fly
	guard := ui.Box().Key("guard").Style(style.Position(style.Absolute), style.Top(0), style.Left(0), style.Right(0), style.Bottom(0))
	guard.Children(func() {
		ui.Show(func() bool {
			_ = a.sig.fly.Get()
			return a.sig.screen.Get() != ScreenAlbum && f.src[partCover].ok
		}, func() {
			again := ui.ButtonBase().Key("reopen").Label(locales.ActionOpenAgain()).Style(
				style.Position(style.Absolute),
				style.Left(func() style.Length {
					_ = a.sig.fly.Get()
					return style.Offset(f.src[partCover].box.X - guard.LayoutBounds().X)
				}),
				style.Top(func() style.Length {
					_ = a.sig.fly.Get()
					return style.Offset(f.src[partCover].box.Y - guard.LayoutBounds().Y)
				}),
				style.Width(func() style.Length {
					_ = a.sig.fly.Get()
					return style.Px(f.src[partCover].box.W)
				}),
				style.Height(func() style.Length {
					_ = a.sig.fly.Get()
					return style.Px(f.src[partCover].box.H)
				}),
				style.Cursor(style.CursorPointer),
			)
			again.OnClick(func() {
				a.reopen()
			})
		})
	})
}

// reopen turns the album page going out back in, from where it is: its
// download is still open until it is gone.
func (a *App) reopen() {
	a.fly.closeDetail = false
	a.push(ScreenAlbum)
}

// screen builds s.
func (a *App) screen(k *Tokens, s Screen, page func() float32) {
	switch s {
	case ScreenSettings:
		a.settings(k)
	case ScreenAlbum:
		a.albumScreen(k, ui.Untrack(page))
	case ScreenQueue:
		a.queueScreen(k, a.compact)
	case ScreenLibrary:
		a.libraryScreen(k, a.compact)
	default:
		a.home(k, page)
	}
}

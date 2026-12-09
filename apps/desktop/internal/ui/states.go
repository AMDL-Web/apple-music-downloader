package ui

import (
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/format"
)

// skeleton is a shimmering placeholder bar.
func skeleton(k *Ink, w, h float32) ui.Element {
	widthAttr := style.Width(style.Fill)
	if w > 0 {
		widthAttr = style.Width(w)
	}
	pulse := ui.Loop(1400*time.Millisecond, ui.Bounce(ui.EaseInOut))
	return ui.Box().Style(
		widthAttr, style.Height(h), style.Radius(radiusInner), style.Background(k.Track),
		ui.LiveOpacity(func() float32 { return 0.55 + 0.45*pulse.Get() }),
	)
}

// loadingState holds the queue's place while the first list loads: rows
// keep their height so nothing jumps when covers and titles arrive.
func (a *App) loadingState(k *Ink) {
	ui.DynamicOn(func() string {
		_ = a.sig.appRuntime.Get()
		return a.Act.StartErr()
	}, func(startErr string) {
		if startErr != "" {
			a.startFailed(k)
			return
		}
		ui.Column().Style(style.Grow(1)).Children(func() {
			ui.Row().Style(style.Padding(18, 28), style.Gap(18), style.Align(style.Center)).Children(func() {
				skeleton(k, 120, 120).Style(style.Radius(radiusCover))
				ui.Column().Style(style.Grow(1), style.Gap(10)).Children(func() {
					skeleton(k, 140, 10)
					skeleton(k, 360, 22)
					skeleton(k, 0, 8)
				})
			})
			ui.Row().Style(style.Padding(14, 18, 10, 18), style.Gap(10), style.Align(style.Center)).Children(func() {
				display(locales.NavQueue(), 22)
				ui.DynamicOn(func() bool {
					_ = a.sig.appRuntime.Get()
					return a.Act.Starting()
				}, func(starting bool) {
					text := locales.SidebarConnecting()
					if starting {
						text = locales.StateStartingBackend()
					}
					pill(k, pillWait, nil, text)
				})
			})
			for i := 0; i < 5; i++ {
				ui.Row().Key(i).Style(style.Padding(10, 18), style.Gap(14), style.Align(style.Center), style.BorderColor(k.Line), style.BorderWidth(1, 0, 0, 0)).Children(func() {
					skeleton(k, 44, 44)
					ui.Column().Style(style.Grow(1), style.Gap(7)).Children(func() {
						skeleton(k, float32(120+i*37%140), 10)
						skeleton(k, 0, 5)
					})
				})
			}
		})
	})
}

// offlineBanner says the backend stopped answering, when it is tried next,
// and how old the list below it is.
func (a *App) offlineBanner(k *Ink) {
	c := ui.Current()
	s := a.Store
	where := hostOf(a.Settings.RemoteURL)
	heading := locales.StateCantReachServer()
	if a.Settings.Mode == mode.Standalone {
		heading, where = locales.StateCantReachBackend(), locales.StateThisComputerLower()
	}
	tick := ui.NewSignal(uint64(0))
	var cancel func()
	ui.OnCleanup(func() {
		if cancel != nil {
			cancel()
		}
	})
	ui.Effect(func() {
		_ = a.sig.revConn.Get()
		_ = tick.Get()
		if cancel != nil {
			cancel()
			cancel = nil
		}
		if wait := s.Conn.RetryAt.Sub(c.Now()); wait > 0 {
			cancel = c.After(time.Second, func() { tick.Set(tick.Peek() + 1) })
		}
	})
	ui.Box().Key("offline-banner-wrap").Style(
		style.Padding(10, 18, 0, 18),
		a.revealMotion(),
	).Children(func() {
		ui.Column().Style(style.Padding(padCard), style.Gap(8), style.Radius(radiusCard), style.Background(k.BadSoft)).Children(func() {
			ui.Text(heading).Style(style.FontWeight(600), style.TextColor(k.Bad))
			ui.Text(func() string {
				_ = a.sig.revConn.Get()
				_ = tick.Get()
				msg := locales.StateNoAnswerFrom(where)
				if wait := s.Conn.RetryAt.Sub(c.Now()); wait > 0 {
					msg += " " + locales.StateTryingAgainIn(int(wait.Seconds()+0.99))
				}
				if !s.LastLive.IsZero() {
					msg += " " + locales.StateListFromTime(format.Clock(s.LastLive))
				}
				return msg
			}).Style(style.FontSize(12.5))
			ui.Row().Style(style.Gap(8)).Children(func() {
				button(k, buttonPlain, locales.StateChangeServer(), nil).OnClick(func() {
					a.GoSettings("connection")
				})
			})
		})
	})
}

// startFailed explains why the standalone backend did not start.
func (a *App) startFailed(k *Ink) {
	ui.Column().Style(style.Margin(18), style.Padding(padCard), style.Gap(8), style.Radius(radiusCard), style.Background(k.BadSoft)).Children(func() {
		ui.Text(locales.StateBackendDidNotStart()).Style(style.FontWeight(600), style.TextColor(k.Bad))
		ui.Text(a.Act.StartErr()).Style(style.FontSize(12.5), style.Font(MonoFont))
		button(k, buttonPlain, locales.ActionCheckSetup(), nil).Style(style.AlignSelf(style.Start)).OnClick(func() {
			a.OpenSetup(a.Settings.Mode)
		})
	})
}

// narrowTab reports whether the queue shows only finished or only failed
// jobs, where an empty list says nothing about what downloads.
func (a *App) narrowTab() bool {
	t := store.Tab(a.Tab)
	if a.sig.ready && a.sig.tab != nil {
		t = store.Tab(a.sig.tab.Get())
	}
	return t == store.TabDone || t == store.TabFailed
}

// emptyQueue is the first launch, or a tab with nothing in it. quiet leaves
// out the drawing, under a hero that already holds the eye.
func (a *App) emptyQueue(k *Ink, quiet bool) {
	if quiet {
		ui.Column().Style(style.Grow(1), style.Align(style.Center), style.Justify(style.Center), style.Gap(6), style.Padding(24)).Children(func() {
			ui.Text(func() string {
				_ = a.sig.tab.Get()
				if a.narrowTab() {
					return locales.LibraryNothingHere()
				}
				return locales.StateNothingDownloading()
			}).Style(style.FontSize(15), style.FontWeight(650))
		})
		return
	}
	ui.Column().Style(style.Grow(1), style.Align(style.Center), style.Justify(style.Center), style.Gap(14), style.Padding(24)).Children(func() {
		stack := ui.Box().Style(style.Width(150), style.Height(110))
		stack.Children(func() {
			tops := []float32{18, 6, 18}
			rots := []float32{-8, 0, 8}
			for i, x := range []float32{0, 32, 64} {
				attrs := []style.Attr{
					style.Width(86), style.Height(86), style.Radius(radiusControl),
					style.Position(style.Absolute), style.Left(x), style.Top(tops[i]),
					style.Rotate(rots[i]),
				}
				if i == 2 {
					attrs = append(attrs, ui.GradientFill(ui.LinearGradient{From: style.Hex("#7d93bd"), To: style.Hex("#05104b"), Angle: 160}))
				} else {
					attrs = append(attrs, style.BorderWidth(1.5), style.BorderColor(k.Line2), style.BorderStyle(style.Dashed))
				}
				ui.Box().Key(i).Style(attrs...)
			}
		})
		ui.Show(func() bool {
			_ = a.sig.tab.Get()
			return a.narrowTab()
		}, func() {
			display(locales.LibraryNothingHere(), 24)
		}, func() {
			display(locales.StateNothingDownloading(), 24)
			button(k, buttonPrimary, locales.StateNewDownload(), nil).Style(style.Height(36), style.Padding(0, 16, 0, 16)).OnClick(func() {
				a.FocusField()
			})
		})
	})
}

// unreachable stands in for a screen that reads the backend and has read
// nothing yet, when the backend did not start or does not answer. It
// reports whether it showed anything.
func (a *App) unreachable(k *Ink) bool {
	s := a.Store
	switch {
	case a.Act.StartErr() != "":
		a.startFailed(k)
	case s.Client() == nil:
		ui.Column().Style(style.Grow(1), style.Align(style.Center), style.Justify(style.Center), style.Gap(12)).Children(func() {
			text := locales.SidebarNotConnected()
			if a.Act.Starting() {
				text = locales.StateStartingBackend()
			}
			pill(k, pillWait, nil, text)
			if a.Settings.Mode == "" {
				button(k, buttonPrimary, locales.StateSetUpAMDL(), nil).OnClick(func() {
					a.OpenSetup("")
				})
			}
		})
	case s.Conn.Phase == client.Offline:
		a.offlineBanner(k)
	default:
		return false
	}
	return true
}

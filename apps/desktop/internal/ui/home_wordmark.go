package ui

import (
	"math"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/brand"
	"amdl/apps/desktop/internal/ui/uikit"
	"amdl/apps/desktop/locales"
)

const (
	homeLogoCloseSize   = float32(26)
	homeLogoSwitchDur   = 190 * time.Millisecond
	homeLogoSwitchAlpha = 140 * time.Millisecond
	homeLogoFadeDur     = 180 * time.Millisecond
	homeLogoCloseDur    = 140 * time.Millisecond
)

type homeLogoLayout struct {
	w, h, bottom float32
}

// Calibrate the shared canvas to style 6 so cycling styles never moves the
// hit targets. Its visible artwork spans 817 px with 38 transparent rows below.
func homeLogoRect(fieldW, liftH float32, phone bool) homeLogoLayout {
	const topClearance = 8
	if phone {
		// Keep the phone's wider mark and tighter vertical budget.
		const bottom = 12
		maxW, maxH := fieldW*0.82, liftH-topClearance-bottom
		if maxW < 140 || maxH < 44 {
			return homeLogoLayout{}
		}
		scale := min(1, maxW/433, maxH/131)
		return homeLogoLayout{
			w:      float32(math.Round(float64(433 * scale))),
			h:      float32(math.Round(float64(131 * scale))),
			bottom: bottom,
		}
	}

	const inkWidth, bottomPad = 817, 38
	const gap = 32 - homeTop
	// Keep the artwork at its original size as the search field widens.
	visibleW := min(fieldW*0.47, 338)
	scale := min(visibleW/inkWidth, (liftH-topClearance-gap)/(brand.WordmarkHeight-bottomPad))
	if brand.WordmarkHeight*scale < 44 {
		return homeLogoLayout{}
	}
	// Round height up so Contain never narrows the artwork to fit a
	// rounded-down canvas on compact windows.
	w := math.Round(float64(brand.WordmarkWidth * scale))
	return homeLogoLayout{
		w:      float32(w),
		h:      float32(math.Ceil(w * brand.WordmarkHeight / brand.WordmarkWidth)),
		bottom: float32(math.Round(float64(gap - bottomPad*scale))),
	}
}

// homeLogoStyle returns the active normalized AMDL!!!!! wordmark style (1..6),
// defaulting to brand.DefaultWordmark (6) when unset.
func (a *App) homeLogoStyle() int {
	return brand.NormalizeWordmarkStyle(a.sig.appRuntime.Get().Settings.HomeLogoStyle)
}

// homeLogoVisible reports whether the homepage AMDL!!!!! wordmark is enabled.
func (a *App) homeLogoVisible() bool {
	return !a.sig.appRuntime.Get().Settings.HideHomeLogo
}

// CycleHomeLogo advances the homepage wordmark to the next style (1..6) and
// persists the choice without disturbing unrelated Settings form drafts.
func (a *App) CycleHomeLogo() {
	next := a.Settings
	next.HomeLogoStyle = brand.NextWordmarkStyle(next.HomeLogoStyle)
	a.Settings = next
	a.set.Draft.HomeLogoStyle = next.HomeLogoStyle
	if a.Act != nil {
		a.Act.ApplySettings(next)
	}
	a.Sync()
}

// SetHomeLogoVisible enables or hides the homepage wordmark and persists the
// setting immediately.
func (a *App) SetHomeLogoVisible(visible bool) {
	hide := !visible
	if a.Settings.HideHomeLogo == hide {
		return
	}
	next := a.Settings
	next.HideHomeLogo = hide
	a.Settings = next
	a.set.Draft.HideHomeLogo = hide
	if a.Act != nil {
		a.Act.ApplySettings(next)
	}
	a.Sync()
}

// homeWordmark renders the interactive AMDL!!!!! wordmark inside Home's idle
// lift region right above the search pill. Clicking cycles all 6 styles with a
// subtle scale pulse; hovering reveals a top-right × button to hide it.
func (a *App) homeWordmark(fieldWidth, centerLift func() float32, liftProg *ui.Animated) {
	c := ui.Current()

	initVis := float32(0)
	if ui.Untrack(a.homeLogoVisible) {
		initVis = 1
	}
	visProg := ui.NewAnimated(initVis, ui.Animation{Duration: homeLogoFadeDur, Ease: ui.EaseOut})
	switchScale := ui.NewAnimated(float32(1), ui.Animation{Duration: homeLogoSwitchDur, Ease: ui.EaseOut})
	switchAlpha := ui.NewAnimated(float32(1), ui.Animation{Duration: homeLogoSwitchAlpha, Ease: ui.EaseOut})

	hovered := ui.NewSignal(false)
	closeFocused := ui.NewSignal(false)
	closeVis := ui.NewAnimated(float32(0), ui.Animation{Duration: homeLogoCloseDur, Ease: ui.EaseOut})

	canMotion := func() bool {
		return a.PageMotion && !c.Preferences().ReduceMotion
	}

	ui.Watch(a.homeLogoVisible, func(visible, _ bool) {
		target := float32(0)
		if visible {
			target = 1
		} else {
			hovered.Set(false)
			closeFocused.Set(false)
		}
		if canMotion() {
			visProg.Animate(target, a.tune.slowed(ui.Animation{Duration: homeLogoFadeDur, Ease: ui.EaseOut}))
			return
		}
		visProg.Jump(target)
	})

	ui.Watch(func() bool {
		return a.homeLogoVisible() && (hovered.Get() || closeFocused.Get()) && liftProg.Get() > 0.85
	}, func(showClose, _ bool) {
		target := float32(0)
		if showClose {
			target = 1
		}
		if canMotion() {
			closeVis.Animate(target, a.tune.slowed(ui.Animation{Duration: homeLogoCloseDur, Ease: ui.EaseOut}))
			return
		}
		closeVis.Jump(target)
	})

	dockFade := func() float32 {
		p := liftProg.Get()
		if p <= 0.32 {
			return 0
		}
		return min(1, (p-0.32)/0.68)
	}

	layout := func() homeLogoLayout {
		return homeLogoRect(fieldWidth(), centerLift(), a.isPhone())
	}
	shown := func() bool {
		if dockFade() <= 0.005 {
			return false
		}
		if !a.homeLogoVisible() && visProg.Get() <= 0.005 {
			return false
		}
		return layout().w > 0
	}

	ui.Show(shown, func() {
		// Positioned above the search pill inside lift so toggling visibility
		// leaves the search field anchored with 0px vertical shift.
		wrap := ui.Box().Key("home-wordmark").Group().OnHover(func(in bool) {
			hovered.Set(in)
		}).Style(
			style.Position(style.Absolute),
			style.Left(func() style.Length {
				return style.Px(float32(math.Round(float64((fieldWidth() - layout().w) / 2))))
			}),
			style.Bottom(func() style.Length { return style.Px(layout().bottom) }),
			style.Width(func() style.Length { return style.Px(layout().w) }),
			style.Height(func() style.Length { return style.Px(layout().h) }),
			style.Opacity(func() float32 {
				return visProg.Get() * dockFade()
			}),
			style.Pose(func() style.Transform {
				vp := visProg.Get()
				df := dockFade()
				sc := (0.97 + 0.03*vp) * (0.975 + 0.025*df)
				return style.Transform{Scale: sc}
			}),
		)

		wrap.Children(func() {
			// Primary click target: cycles through all 6 wordmark styles with a
			// whisper-subtle bounded scale pulse.
			ui.ButtonBase().Key("home-wordmark-btn").Label(locales.HomeLogoSwitch).OnClick(func() {
				if !a.homeLogoVisible() {
					return
				}
				a.CycleHomeLogo()
				if canMotion() {
					a.beginMotionCapture("Home logo switch", homeLogoSwitchDur+40*time.Millisecond)
					switchScale.Jump(0.978)
					switchScale.Animate(1, a.tune.slowed(ui.Animation{Duration: homeLogoSwitchDur, Ease: ui.EaseOut}))
					switchAlpha.Jump(0.86)
					switchAlpha.Animate(1, a.tune.slowed(ui.Animation{Duration: homeLogoSwitchAlpha, Ease: ui.EaseOut}))
				}
			}).Style(
				style.Width(style.Fill),
				style.Height(style.Fill),
				style.Radius(radiusCard),
				uikit.StPointerCursor,
				style.Hover(style.Scale(1.008)),
				style.Pressed(style.Scale(0.99)),
				ui.Animate(&ui.Transition{
					Animation: uikit.CtxSlowed(c, ui.Animation{Duration: 130 * time.Millisecond, Ease: ui.EaseOut}),
					Pose:      true,
				}),
			).Children(func() {
				art := ui.Box().Key("home-wordmark-art").Style(
					style.Width(style.Fill),
					style.Height(style.Fill),
					style.Opacity(switchAlpha.Get),
					style.Pose(func() style.Transform {
						return style.Transform{Scale: switchScale.Get()}
					}),
				).Draw(func(p *ui.Painter, r ui.Rect) {
					st := brand.NormalizeWordmarkStyle(a.sig.appRuntime.Peek().Settings.HomeLogoStyle)
					if src := brand.WordmarkImage(st, p.Theme().Dark); src != nil {
						p.Image(src, r, ui.Contain)
					}
				})
				ui.Effect(func() {
					_ = a.homeLogoStyle()
					art.Repaint()
				})
			})

			// Hover-revealed top-right bare × button (no circular backdrop; keeps
			// a generous 26×26 pointer target with semantic 90° hover turn).
			ui.ButtonBase().Key("home-wordmark-close").Group().
				Label(locales.HomeLogoHide).
				Tooltip(locales.HomeLogoHide).
				OnFocus(func(on bool) { closeFocused.Set(on) }).
				OnClick(func() {
					if !a.homeLogoVisible() {
						return
					}
					a.SetHomeLogoVisible(false)
				}).Style(
				style.Position(style.Absolute),
				style.Top(0),
				style.Right(2),
				style.ZIndex(2),
				style.Width(homeLogoCloseSize),
				style.Height(homeLogoCloseSize),
				style.Radius(radiusFull),
				style.Align(style.Center),
				style.Justify(style.Center),
				uikit.StPointerCursor,
				style.Pressed(style.Opacity(0.6)),
				style.Opacity(func() float32 {
					return closeVis.Get() * visProg.Get() * dockFade()
				}),
				style.Pose(func() style.Transform {
					cv := closeVis.Get()
					return style.Transform{Scale: 0.92 + 0.08*cv}
				}),
			).Children(func() {
				ui.Icon(icCross).Style(
					style.FontSize(13),
					style.TextColor(adaptiveInk.Muted),
					style.GroupHover(style.TextColor(adaptiveInk.Fg), style.Rotate(90), style.Scale(1.08)),
					ui.Animate(&ui.Transition{
						Animation: uikit.CtxSlowed(c, ui.Animation{Duration: 220 * time.Millisecond, Ease: ui.EaseOut}),
						Pose:      true,
						Colors:    true,
					}),
				)
			})
		})
	})
}

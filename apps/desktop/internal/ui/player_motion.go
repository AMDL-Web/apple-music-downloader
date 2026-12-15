//go:build !js

package ui

import (
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/widgets"
	"amdl/apps/desktop/locales"
)

var deckEase = ui.CubicBezier(.31, .2, .17, 1)

// Keep the modal alive on the return trip. The album and its scroll position
// stay mounted underneath. Reversals pick up the current presentation value.
func (a *App) playerOverlay() {
	p := a.Player
	if p == nil {
		return
	}
	c := ui.Current()
	ui.Show(func() bool { return p.active() && a.sig.screen.Get() != ScreenSetup }, func() {
		ui.Shortcut(0, ui.KeySpace, p.space)
		travel := ui.NewAnimated(0, ui.Animation{})
		ui.Watch(p.expanded.Get, func(open, _ bool) {
			target, dur, label := float32(0), 390*time.Millisecond, "Player collapse"
			if open {
				target, dur, label = 1, 460*time.Millisecond, "Player expand"
			}
			if !a.PageMotion || c.Preferences().ReduceMotion || a.NoMotion {
				travel.Jump(target)
				return
			}
			a.beginMotionCapture(label, dur)
			travel.Animate(target, a.tune.slowed(ui.Animation{Duration: dur, Ease: deckEase}))
		})
		if p.expanded.Peek() {
			travel.Jump(1)
		}
		ui.Show(func() bool { return p.expanded.Get() || travel.Get() > 0 }, func() {
			ui.OnCleanup(func() { p.present.Set(false) })
			ui.Overlay(func() { a.nowPlaying(travel) })
		})
	})
}

func deckPart(el ui.Element, progress *ui.Animated, start, rise float32) ui.Element {
	shown := func() float32 { return unit((progress.Get() - start) / (1 - start)) }
	return el.Style(s.Opacity(shown), s.Y(func() float32 { return (1 - shown()) * rise })).
		Blur(func() float64 { return float64((1 - shown()) * 4) })
}

func (a *App) miniCover(size float32) {
	p := a.Player
	box := ui.Box().Key("player-origin").Style(s.Width(size), s.Height(size), s.NoShrink(true), s.When(p.present.Get, s.Opacity(0)))
	p.origin = box
	ui.OnCleanup(func() {
		if p.origin == box {
			p.origin = ui.Element{}
		}
	})
	box.Children(func() {
		ui.DynamicOn(func() string { return p.Current().Cover }, func(string) { a.playerCover(p.current.Peek(), size) })
	})
}

func (a *App) deckCover(width func() float32, progress *ui.Animated) {
	p := a.Player
	scale := ui.AnimateTo(func() float32 {
		if p.Playing() {
			return 1
		}
		return .84
	}, a.tune.slowed(ui.Animation{Duration: 380 * time.Millisecond, Ease: deckEase}))
	place := func(slot ui.Element) widgets.Placement {
		k := progress.Get()
		size := width()
		z := scale.Get()
		r := widgets.Placement{X: size * (1 - z) / 2, Y: size * (1 - z) / 2, Scale: z, Radius: 14}
		if k >= 1 || !p.origin.Valid() {
			return r
		}
		from, to := p.origin.Bounds(), slot.LayoutBounds()
		// LayoutBounds is empty until the new slot has been laid out.
		// Keep the original mini cover for that frame.
		if k == 0 || slot.Size().Get().Width == 0 || to.W <= 0 {
			return widgets.Placement{}
		}
		if from.W <= 0 {
			return r
		}
		r.X = lerp(from.X-to.X, r.X, k)
		r.Y = lerp(from.Y-to.Y, r.Y, k)
		r.Scale = lerp(from.W/size, z, k)
		r.Radius = lerp(from.W/8, r.Radius, k)
		return r
	}
	slot := widgets.ShowCover(func() widgets.Cover {
		t := p.Current()
		size := width()
		return widgets.Cover{ArtTemplate: t.Cover, ArtPx: int(size * 2), Image: a.peekArt(t.Cover, 76), ArtKey: artKey, HoldArt: a.holdArt,
			Placeholder: deckMuted.Alpha(.1), Color: 1, Size: size, Radius: 14, Shadow: .6 * progress.Get(), Place: place}
	}).Key("player-artwork").Label(locales.AlbumArtworkLabel())
	ready := slot.Size()
	ui.Watch(func() bool { return ready.Get().Width > 0 && progress.Get() > 0 }, func(visible, _ bool) { p.present.Set(visible) })
}

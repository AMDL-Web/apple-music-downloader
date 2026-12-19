package ui

import (
	"fmt"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/listening"
	"amdl/apps/desktop/locales"
	"amdl/internal/format"
)

func (p *Playback) volumeIcon() *ui.SVG {
	if p.State.Get().Volume == 0 {
		return icMuted
	}
	return icVolume
}

func (p *Playback) volumePopover(card ui.Element) {
	open := ui.NewSignal(false)
	b := ui.ButtonBase().Key("player-speaker").Label(locales.PlayerVolume()).
		Style(stMoreBtn, s.When(open.Get, s.Background(adaptiveInk.Track))).OnClick(func() { open.Set(!open.Peek()) })
	b.Children(func() {
		ui.Icon(p.volumeIcon).Style(s.FontSize(15), s.TextColor(adaptiveInk.Muted))
	})
	ui.Watch(p.expanded.Get, func(expanded, _ bool) {
		if expanded {
			open.Set(false)
		}
	})
	ui.PopoverBase(card, open, func(panel ui.Element) {
		panel.Style(s.Padding(7, 6), s.Background(adaptiveInk.Wash), s.Radius(radiusControl))
		p.volumeRow(false)
	}, ui.Placement{Side: ui.SideTop, Offset: 6, MatchWidth: true})
}

func (p *Playback) volumeRow(full bool) (mute, volume ui.Element) {
	ui.Row().Style(s.Width(s.Fill), s.Gap(6), s.Align(s.Center)).Children(func() {
		label := func() string {
			if p.State.Get().Volume == 0 {
				return locales.PlayerUnmute()
			}
			return locales.PlayerMute()
		}
		color, control := adaptiveInk.Muted, volumeSlider
		if full {
			color, control = deckWhite, deckVolume
		}
		mute = transportButton("mute", 28, func() {
			if v := p.State.Peek().Volume; v > 0 {
				p.beforeMute = v
				p.Send("volume", 0)
			} else {
				v = p.beforeMute
				if v == 0 {
					v = listening.DefaultVolume
				}
				p.Send("volume", v)
			}
		}).Label(label).Style(
			s.Hover(s.Background(color.Alpha(.1))), s.Pressed(s.Scale(.87), s.Background(color.Alpha(.17))), ui.Animate(deckTouch),
		).Children(func() {
			ui.Icon(p.volumeIcon).Style(s.FontSize(17), s.TextColor(color))
		})
		volume, _, _ = p.playerSlider(control)
	})
	return mute, volume
}

type playerSliderKind int

const (
	volumeSlider playerSliderKind = iota
	deckVolume
	miniTimeline
	fullTimeline
)

// Use a real slider for keyboard and accessibility. The decoder reports
// position four times a second, but while scrubbing the pointer alone owns
// the thumb. Apply volume live. Commit a seek only on release, and never
// seek a song that started mid-drag.
func (p *Playback) playerSlider(kind playerSliderKind) (ui.Element, func() string, func() string) {
	seek := kind == fullTimeline || kind == miniTimeline
	key, label := "volume", locales.PlayerVolume()
	if seek {
		key, label = "seek", locales.PlayerSeek()
	}
	limit := ui.NewMemo(func() float64 {
		if seek {
			return p.State.Get().Duration.Seconds()
		}
		return 100
	}).Get
	read := func() float64 {
		st := p.State.Get()
		if seek {
			return st.Position.Seconds()
		}
		return st.Volume * 100
	}
	at := ui.NewSignal(ui.Untrack(read))
	var dragging bool
	var song string
	var index int
	update := func() {
		v := at.Peek()
		if seek {
			if p.State.Peek().Duration > 0 {
				p.Send("seek", v)
			}
		} else {
			p.Send("volume", v/100)
		}
	}
	display := func() string {
		if seek {
			return format.Duration(time.Duration(at.Get() * float64(time.Second)).Truncate(time.Second))
		}
		return fmt.Sprintf("%.0f%%", at.Get())
	}
	remaining := func() string {
		if limit() <= 0 {
			return "–:––"
		}
		return "−" + format.Duration(time.Duration(max(0, limit()-at.Get())*float64(time.Second)).Round(time.Second))
	}
	var opts ui.SliderOptions
	if !seek {
		opts.Step = 1
	}
	// SliderBase maps pointer positions inside the padding. Keep that range
	// identical to the painted rail, edge to edge under the artwork.
	inset := float32(5)
	if kind == fullTimeline {
		inset = 0
	}
	track := ui.SliderBase(at, 0, limit, opts).Key("player-"+key).Label(label).Value(display).
		Style(s.Grow(1), s.MinWidth(0), s.Height(20), s.Padding(0, inset), s.Cursor(s.CursorPointer)).
		Disabled(func() bool { return limit() <= 0 })
	hover, down := ui.NewSignal(false), ui.NewSignal(false)
	track.OnHover(hover.Set)
	touch := ui.AnimateTo(func() float32 {
		if down.Get() || hover.Get() {
			return 1
		}
		return 0
	}, ui.Animation{Duration: 135 * time.Millisecond, Ease: ui.EaseOut})
	track.OnPointer(func(e ui.PointerEvent) {
		switch e.Kind {
		case ui.PointerPress:
			if e.Button == 0 {
				st := p.State.Peek()
				song, index = st.ID, st.Index
				dragging = true
				down.Set(true)
			}
		case ui.PointerRelease, ui.PointerCancel:
			if !dragging {
				return
			}
			st := p.State.Peek()
			if seek {
				if e.Kind == ui.PointerRelease && song == st.ID && index == st.Index {
					update()
				} else {
					at.Set(read())
				}
			}
			dragging = false
			down.Set(false)
		}
	})
	track.OnChange(func() {
		if !seek || !dragging {
			update()
		}
	})
	ui.Watch(read, func(now, _ float64) {
		if !dragging {
			at.Set(now)
		}
	})
	track.Draw(func(paint *ui.Painter, r ui.Rect) {
		k := touch.Peek()
		if track.FocusVisible() {
			k = 1
		}
		h, ink, unfilled := float32(4), adaptiveInk.Fg, adaptiveInk.Fg.Alpha(.18)
		switch kind {
		case miniTimeline:
			h, ink = 2.5, adaptiveInk.Accent
		case fullTimeline:
			h, ink, unfilled = 5.5, deckWhite.Alpha(.82+.18*k), deckWhite.Alpha(.24)
		case deckVolume:
			ink, unfilled = deckWhite.Alpha(.9), deckWhite.Alpha(.28)
		}
		h += 3 * k
		bar := ui.Rect{X: r.X + inset, Y: r.Y + (r.H-h)/2, W: max(0, r.W-2*inset), H: h}
		paint.Fill(bar, unfilled, h/2)
		if maxV := limit(); maxV > 0 {
			bar.W *= unit(float32(at.Peek() / maxV))
			paint.Fill(bar, ink, h/2)
			if k > 0 {
				thumb := h + 5*k
				paint.Fill(ui.Rect{X: bar.X + bar.W - thumb/2, Y: r.Y + (r.H-thumb)/2, W: thumb, H: thumb}, ink, thumb/2)
			}
		}
	})
	ui.Effect(func() { _ = at.Get(); _ = limit(); _ = touch.Get(); track.Repaint() })
	return track, display, remaining
}

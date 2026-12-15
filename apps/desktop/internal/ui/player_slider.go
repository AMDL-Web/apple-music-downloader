//go:build !js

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
	b := ui.ButtonBase().Key("player-speaker").Label(locales.PlayerVolume()).Tooltip(locales.PlayerVolume()).
		Style(stMoreBtn, s.When(open.Get, s.Background(adaptiveInk.Track))).OnClick(func() { open.Set(!open.Peek()) })
	b.Children(func() {
		ui.Icon(p.volumeIcon).Style(s.FontSize(15), s.TextColor(adaptiveInk.Muted))
	})
	ui.Watch(p.expanded.Get, func(expanded, _ bool) {
		if expanded {
			open.Set(false)
		}
	})
	ui.Popover(card, open, func(panel ui.Element) {
		panel.Style(s.Padding(8), s.Background(adaptiveInk.Raise), s.BorderColor(adaptiveInk.Line), s.Radius(radiusControl))
		p.volumeRow()
	}, ui.Placement{Side: ui.SideTop, Offset: 6, MatchWidth: true})
}

func (p *Playback) volumeRow() {
	ui.Row().Style(s.Width(s.Fill), s.Gap(6), s.Align(s.Center)).Children(func() {
		label := func() string {
			if p.State.Get().Volume == 0 {
				return locales.PlayerUnmute()
			}
			return locales.PlayerMute()
		}
		ui.ButtonBase().Key("player-mute").Label(label).Tooltip(label).Style(stMoreBtn).OnClick(func() {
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
		}).Children(func() {
			ui.Icon(p.volumeIcon).Style(s.FontSize(17), s.TextColor(adaptiveInk.Muted))
		})
		p.playerSlider(volumeSlider)
	})
}

type playerSliderKind int

const (
	volumeSlider playerSliderKind = iota
	miniTimeline
	fullTimeline
)

// Use a real slider for keyboard and accessibility. The decoder reports
// position four times a second, but while scrubbing the pointer alone owns
// the thumb. Commit only once, and never seek a song that started mid-drag.
func (p *Playback) playerSlider(kind playerSliderKind) func() string {
	seek := kind != volumeSlider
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
	track := ui.SliderBase(at, 0, limit).Key("player-"+key).Label(label).Value(display).Tooltip(display).
		Style(s.Grow(1), s.MinWidth(0), s.Height(20), s.Padding(0, 5), s.Cursor(s.CursorPointer)).
		Disabled(func() bool { return limit() <= 0 })
	track.OnPointer(func(e ui.PointerEvent) {
		switch e.Kind {
		case ui.PointerPress:
			if e.Button == 0 {
				st := p.State.Peek()
				song, index = st.ID, st.Index
				dragging = true
			}
		case ui.PointerRelease, ui.PointerCancel:
			if !dragging {
				return
			}
			st := p.State.Peek()
			if e.Kind == ui.PointerRelease && (!seek || song == st.ID && index == st.Index) {
				update()
			} else {
				at.Set(read())
			}
			dragging = false
		}
	})
	track.OnChange(func() {
		if !dragging {
			update()
		}
	})
	ui.Watch(read, func(now, _ float64) {
		if !dragging {
			at.Set(now)
		}
	})
	track.Draw(func(paint *ui.Painter, r ui.Rect) {
		h := float32(4)
		ink := adaptiveInk.Fg
		if kind == miniTimeline {
			h = 2.5
			ink = adaptiveInk.Accent
		}
		active := paint.Hovered() || paint.Pressed() || track.FocusVisible()
		bar := ui.Rect{X: r.X + 5, Y: r.Y + (r.H-h)/2, W: max(0, r.W-10), H: h}
		paint.Fill(bar, adaptiveInk.Fg.Alpha(.15), h/2)
		if maxV := limit(); maxV > 0 {
			bar.W *= float32(min(1, max(0, at.Peek()/maxV)))
			paint.Fill(bar, ink, h/2)
			if active {
				paint.Fill(ui.Rect{X: bar.X + bar.W - 5, Y: r.Y + r.H/2 - 5, W: 10, H: 10}, ink, 5)
			}
		}
	})
	ui.Effect(func() { _ = at.Get(); _ = limit(); track.Repaint() })
	return display
}

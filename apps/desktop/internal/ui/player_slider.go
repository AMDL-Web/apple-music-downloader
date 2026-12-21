package ui

import (
	"fmt"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/listening"
	"amdl/apps/desktop/internal/playerstate"
	"amdl/apps/desktop/locales"
	"amdl/internal/format"
)

func (p *Playback) volumeIcon(size float32) {
	ui.Box().Style(s.Width(size), s.Height(size)).Children(func() {
		layer := s.Of(s.Position(s.Absolute), s.Left(0), s.Top(0), s.FontSize(size))
		ui.Icon(icSpeaker).Style(layer)
		ui.Show(func() bool { return p.status.Get().Volume == 0 }, func() {
			ui.Icon(icMuteMark).Style(layer, glyphHover(160*time.Millisecond, s.X(1)))
		}, func() {
			ui.Icon(icWaveNear).Style(layer, glyphHover(145*time.Millisecond, s.X(.75)))
			ui.Icon(icWaveFar).Style(layer, glyphHover(190*time.Millisecond, s.X(1.75)))
		})
	})
}

func (p *Playback) volumeRow(full bool) (mute, volume ui.Element) {
	ui.Row().Style(s.Width(s.Fill), s.Gap(6), s.Align(s.Center)).Children(func() {
		label := func() string {
			if p.status.Get().Volume == 0 {
				return locales.PlayerUnmute()
			}
			return locales.PlayerMute()
		}
		color, control := adaptiveInk.Muted, volumeSlider
		muteSize := float32(28)
		if full {
			color, control = deckWhite, deckVolume
			if ui.Current().Size().Peek().Width < 700 {
				muteSize = 36
			}
		}
		mute = transportKey("mute", muteSize, func() {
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
		}).Label(label).Style(s.TextColor(color)).Children(func() { p.volumeIcon(17) })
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
			return p.status.Get().Duration.Seconds()
		}
		return 100
	}).Get
	read := func() float64 {
		if seek {
			return p.State.Get().Position.Seconds()
		}
		return p.status.Get().Volume * 100
	}
	at := ui.NewSignal(ui.Untrack(read))
	var dragging bool
	type selection struct {
		song   string
		index  int
		id     uint64
		target *playerstate.SeekTarget
	}
	current := func() selection {
		st := p.State.Peek()
		return selection{st.ID, st.Index, st.SelectionID, st.SeekTarget}
	}
	var drag selection
	cancel := func() {
		if drag.target != nil {
			drag.target.Prepare(-1)
		}
		drag = selection{}
	}
	if seek {
		ui.OnCleanup(cancel)
	}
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
	winSize := ui.Current().Size()
	hitHeight := func() s.Length {
		if winSize.Get().Width < 700 {
			return s.Px(40)
		}
		if kind == fullTimeline || kind == deckVolume {
			return s.Px(36)
		}
		return s.Px(20)
	}
	track := ui.SliderBase(at, 0, limit, opts).Key("player-"+key).Label(label).Value(display).
		Style(s.Grow(1), s.MinWidth(0), s.Height(hitHeight), s.Padding(0, inset), s.Cursor(s.CursorPointer)).
		Disabled(func() bool { return limit() <= 0 })
	hover, down := ui.NewSignal(false), ui.NewSignal(false)
	track.OnHover(hover.Set)
	touch := ui.AnimateTo(func() float32 {
		if down.Get() {
			return 2
		}
		if hover.Get() {
			return 1
		}
		return 0
	}, ctxSlowed(ui.Current(), ui.Animation{Duration: 145 * time.Millisecond, Ease: ui.EaseOut}))
	track.OnPointer(func(e ui.PointerEvent) {
		switch e.Kind {
		case ui.PointerPress:
			if e.Button == 0 {
				if seek {
					drag = current()
				}
				dragging = true
				down.Set(true)
			}
		case ui.PointerRelease, ui.PointerCancel:
			if !dragging {
				return
			}
			st := p.State.Peek()
			if seek {
				if e.Kind == ui.PointerRelease && drag == current() && st.Duration > 0 {
					drag = selection{}
					update()
				} else {
					cancel()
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
		} else if drag.target != nil && drag == current() {
			drag.target.Prepare(time.Duration(at.Peek() * float64(time.Second)))
		}
	})
	ui.WatchFunc(read, func(now, _ float64) {
		if !dragging {
			at.Set(now)
		} else if seek && drag != current() {
			cancel()
		}
	}, nil)
	track.Draw(func(paint *ui.Painter, r ui.Rect) {
		k := touch.Peek()
		if track.FocusVisible() {
			k = max(k, 1)
		}
		h, ink, unfilled := float32(4), adaptiveInk.Fg, adaptiveInk.Fg.Alpha(.18+.04*k)
		switch kind {
		case miniTimeline:
			h, ink = 3, adaptiveInk.Accent
		case fullTimeline, deckVolume:
			if kind == fullTimeline {
				h = 6
			}
			ink, unfilled = deckWhite.Alpha(.9+.1*min(1, k)), deckWhite.Alpha(.26+.04*k)
		}
		// Grow a single capsule around the centerline. Clip the played part
		// at the exact pointer position, even within either rounded end.
		h += 2 * k
		r.X += inset
		r.W = max(0, r.W-2*inset)
		if r.W < h {
			return
		}
		// Fill snaps both edges to pixels, which makes a two-DIP height
		// change jump. A round stroke keeps fractional coverage as it grows.
		var rail ui.Path
		y := r.Center().Y
		rail.MoveTo(r.X+h/2, y).LineTo(r.X+r.W-h/2, y)
		paint.StrokePath(&rail, h, unfilled)
		if maxV := limit(); maxV > 0 {
			played := r
			played.W *= unit(float32(at.Peek() / maxV))
			paint.Clip(played, 0, func() { paint.StrokePath(&rail, h, ink) })
		}
	})
	ui.Effect(func() { _ = at.Get(); _ = limit(); _ = touch.Get(); track.Repaint() })
	return track, display, remaining
}

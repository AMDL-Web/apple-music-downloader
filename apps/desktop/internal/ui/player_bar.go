//go:build !js

package ui

import (
	"fmt"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/listening"
	"amdl/apps/desktop/internal/widgets"
	"amdl/apps/desktop/locales"
	"amdl/internal/format"
)

var (
	icPlayerPlay  = icon(`<path fill="currentColor" d="M4.5 2.8 13 8l-8.5 5.2z"/>`)
	icPlayerPause = icon(`<path stroke-width="3" d="M5 3.5v9m6-9v9"/>`)
	icPlayerNext  = icon(`<path fill="currentColor" d="M3 3.5 10 8l-7 4.5z"/><path d="M12.5 3.5v9"/>`)
	icPlayerPrev  = icon(`<path fill="currentColor" d="M13 3.5 6 8l7 4.5z"/><path d="M3.5 3.5v9"/>`)
	icShuffle     = icon(`<path d="M2 4h1.5c3 0 5 8 8 8H14m-2-2 2 2-2 2M2 12h1.5c1 0 1.7-.8 2.5-2m4-4c.8-1.3 1.5-2 2-2h2m-2-2 2 2-2 2"/>`)
	icRepeat      = icon(`<path d="M2 8V6a2 2 0 0 1 2-2h9m-2-2 2 2-2 2M14 8v2a2 2 0 0 1-2 2H3m2-2-2 2 2 2"/>`)
	icVolume      = icon(`<path d="M2 6h2l4-3v10l-4-3H2zM11 6q1.5 2 0 4m2-6q3 4 0 8"/>`)
	icLyrics      = icon(`<path d="M2 3h12v9H8l-3 2v-2H2zM5 6h6M5 9h4"/>`)
)

func (a *App) playerExpanded() bool { return a.Player != nil && a.Player.expanded.Get() }

func (a *App) playerCover(t listening.Track, size float32) {
	widgets.Cover{ArtTemplate: t.Cover, ArtPx: int(size * 2), HoldArt: a.holdArt, ArtKey: artKey,
		Placeholder: adaptiveInk.Track, Size: size, Radius: min(size/8, 14), Color: 1, Border: lightCoverBorder()}.Show()
}

func playerButton(key, label string, glyph *ui.SVG, selected func() bool, click func()) ui.Element {
	b := ui.ButtonBase().Key("player-" + key).Label(label).Tooltip(label).Style(stMoreBtn).OnClick(click)
	b.Children(func() {
		i := ui.Icon(glyph).Style(s.FontSize(16), s.TextColor(adaptiveInk.Muted))
		if selected != nil {
			i.Style(s.When(selected, s.TextColor(adaptiveInk.Accent)))
		}
	})
	return b
}

const playerHeight = 80

func (a *App) playerBar() {
	p := a.Player
	if p == nil {
		return
	}
	ui.Show(func() bool { return p.Current().ID != "" && a.sig.screen.Get() != ScreenSetup }, func() {
		ui.Show(p.expanded.Get, a.nowPlaying, a.compactPlayer)
	})
}

func (a *App) compactPlayer() {
	p := a.Player
	ui.Row().Key("player-bar").Style(s.Height(playerHeight), s.Width(s.Fill), s.NoShrink(true),
		s.Padding(0, 18), s.Gap(18), s.Align(s.Center), s.Background(adaptiveInk.Raise),
		s.BorderWidth(1, 0, 0, 0), s.BorderColor(adaptiveInk.Line)).Children(func() {
		ui.ButtonBase().Key("player-expand").Label(locales.PlayerNow()).Style(s.Grow(1), s.Basis(0), s.MinWidth(0), s.Gap(12),
			s.Align(s.Center), s.Justify(s.Start), s.Cursor(s.CursorPointer)).OnClick(func() {
			p.expanded.Set(!p.expanded.Peek())
		}).Children(func() {
			ui.DynamicOn(p.Current, func(t listening.Track) { a.playerCover(t, 50) })
			ui.Column().Style(s.MinWidth(0), s.Shrink(1), s.Gap(4)).Children(func() {
				ui.Text(func() string { return p.Current().Title }).Style(s.FontSize(14), s.FontWeight(650), s.SingleLine(true), s.Ellipsis("…"))
				ui.Text(p.artistOrError).Style(s.FontSize(12), s.SingleLine(true), s.Ellipsis("…"), s.TextColor(adaptiveInk.Muted),
					s.When(func() bool { return p.State.Get().Failure != "" }, s.TextColor(adaptiveInk.Bad)))
			})
		})
		ui.Column().Style(s.Grow(1.5), s.Basis(0), s.MinWidth(248), s.Gap(1), s.Align(s.Center)).Children(func() {
			p.transport(false)
			ui.Row().Style(s.Width(s.Fill), s.Gap(10), s.Align(s.Center)).Children(func() {
				monoFn(func() string { return format.Duration(p.State.Get().Position.Truncate(time.Second)) }, 11).Style(s.Width(48), s.TextAlign(s.End), s.TextColor(adaptiveInk.Muted))
				p.timeline()
				monoFn(p.durationText, 11).Style(s.Width(48), s.TextColor(adaptiveInk.Muted))
			})
		})
		ui.Row().Style(s.Grow(1), s.Basis(0), s.Gap(6), s.Align(s.Center), s.Justify(s.End)).Children(func() {
			ui.Icon(icVolume).Style(s.FontSize(16), s.TextColor(adaptiveInk.Muted))
			ui.Row().Style(s.Width(82), s.MarginEnd(8)).Children(func() {
				playerSlider("volume", locales.PlayerVolume(), func() float64 { return p.State.Get().Volume }, func(v float64) { p.Send("volume", v) })
			})
			open := func(queue bool) {
				p.expanded.Set(!p.expanded.Peek() || p.queueVisible.Peek() != queue)
				p.queueVisible.Set(queue)
			}
			playerButton("lyrics", locales.PlayerLyrics(), icLyrics, func() bool { return p.expanded.Get() && !p.queueVisible.Get() }, func() { open(false) })
			playerButton("queue", locales.PlayerQueue(), icQueue, func() bool { return p.expanded.Get() && p.queueVisible.Get() }, func() { open(true) })
			playerButton("stop", locales.PlayerStop(), icCross, nil, func() { p.Send("stop", 0) })
		})
	})
}

func (p *Playback) artistOrError() string {
	switch p.State.Get().Failure {
	case "account":
		return locales.PlayerAccount()
	case "version", "component":
		return locales.PlayerReinstall()
	case "":
		return p.Current().Artist
	default:
		return locales.PlayerFailed()
	}
}

func (p *Playback) durationText() string {
	if p.State.Get().Duration == 0 {
		return "–:––"
	}
	return format.Duration(p.State.Get().Duration)
}

func (p *Playback) timeline() {
	playerSlider("seek", locales.PlayerSeek(), func() float64 {
		st := p.State.Get()
		if st.Duration <= 0 {
			return 0
		}
		return float64(st.Position) / float64(st.Duration)
	}, func(v float64) {
		if d := p.State.Peek().Duration; d > 0 {
			p.Send("seek", v*d.Seconds())
		}
	})
}

func (p *Playback) transport(large bool) {
	size, gap, scale := float32(34), float32(10), float32(1)
	if large {
		size, gap, scale = 52, 24, 1.35
		if ui.Current().Size().Peek().Width < 1040 {
			size, gap, scale = 42, 13, 1.15
		}
	}
	ui.Row().Style(s.Align(s.Center), s.Justify(s.Center), s.Gap(gap), s.Height(size+2)).Children(func() {
		playerButton("shuffle", locales.PlayerShuffle(), icShuffle, func() bool { return p.State.Get().Shuffle }, func() {
			p.Send("shuffle", onValue(!p.State.Peek().Shuffle))
		}).Style(s.Scale(scale))
		playerButton("previous", locales.PlayerPrevious(), icPlayerPrev, nil, p.Previous).Style(s.Scale(scale))
		label := func() string {
			if p.playing.Get() {
				return locales.PlayerPause()
			}
			return locales.PlayerPlay()
		}
		ui.ButtonBase().Key("player-toggle").Label(label).Tooltip(label).Style(
			s.Width(size), s.Height(size), s.Radius(size/2), s.Align(s.Center), s.Justify(s.Center),
			s.Cursor(s.CursorPointer), s.Background(adaptiveInk.Fg), s.Hover(s.Opacity(0.83)),
		).OnClick(p.toggle).Children(func() {
			ui.Show(func() bool { return p.State.Get().Loading }, func() {
				ui.Text("···").Style(s.FontSize(18), s.FontWeight(700), s.TextColor(adaptiveInk.Raise))
			}, func() {
				ui.Icon(func() *ui.SVG {
					if p.playing.Get() {
						return icPlayerPause
					}
					return icPlayerPlay
				}).Style(s.FontSize(size/2), s.TextColor(adaptiveInk.Raise))
			})
		})
		end := func() bool { return !p.HasNext() }
		playerButton("next", locales.PlayerNext(), icPlayerNext, nil, func() { p.Send("next", 0) }).Disabled(end).Style(s.Scale(scale), s.When(end, s.Opacity(0.32)))
		ui.DynamicOn(func() bool { return p.State.Get().Repeat == 1 }, func(one bool) {
			glyph, label := icRepeat, locales.PlayerRepeat()
			if one {
				glyph, label = icRepeatOne, locales.PlayerRepeatOne()
			}
			playerButton("repeat", label, glyph, func() bool { return p.State.Get().Repeat != 0 }, func() {
				p.Send("repeat", float64((p.State.Peek().Repeat+2)%3))
			}).Style(s.Scale(scale))
		})
	})
}

var icRepeatOne = icon(`<path d="M2 8V6a2 2 0 0 1 2-2h9m-2-2 2 2-2 2M14 8v2a2 2 0 0 1-2 2H3m2-2-2 2 2 2M7 7l1-1v4"/>`)

// Keep the drag preview under the pointer despite intervening engine ticks;
// seek only once on release, never on pointer cancellation.
func playerSlider(key, label string, value func() float64, commit func(float64)) {
	track := ui.Box().Key("player-"+key).Label(label).Style(s.Grow(1), s.MinWidth(0), s.Height(20), s.Cursor(s.CursorPointer))
	w := track.Size()
	drag := ui.NewSignal(float32(-1))
	span := func() float32 { return max(1, w.Get().Width-10) }
	at := func(x float32) float32 { return min(1, max(0, (x-5)/span())) }
	x := func() s.Length {
		v := drag.Get()
		if v < 0 {
			v = float32(min(1, max(0, value())))
		}
		return s.Px(v * span())
	}
	track.OnPointer(func(e ui.PointerEvent) {
		switch e.Kind {
		case ui.PointerPress:
			if e.Button == 0 {
				drag.Set(at(e.X))
			}
		case ui.PointerMove:
			if drag.Peek() >= 0 {
				drag.Set(at(e.X))
			}
		case ui.PointerCancel:
			drag.Set(-1)
		case ui.PointerRelease:
			if drag.Peek() >= 0 {
				commit(float64(at(e.X)))
				drag.Set(-1)
			}
		}
	})
	track.Children(func() {
		ui.Box().Style(s.Position(s.Absolute), s.Top(8), s.Left(5), s.Right(5), s.Height(4), s.Radius(2), s.Background(adaptiveInk.Track))
		ui.Box().Style(s.Position(s.Absolute), s.Top(8), s.Left(5), s.Width(x), s.Height(4), s.Radius(2), s.Background(adaptiveInk.Fg))
		ui.Box().Style(s.Position(s.Absolute), s.Top(5), s.Left(x), s.Width(10), s.Height(10), s.Radius(5), s.Background(adaptiveInk.Fg))
	})
}

func (a *App) nowPlaying() {
	p := a.Player
	c := ui.Current()
	collapse := func() { p.expanded.Set(false) }
	ui.Shortcut(0, ui.KeyEscape, collapse)
	ui.Column().Key("now-playing").Style(s.Position(s.Absolute), s.Top(0), s.Left(0), s.Right(0), s.Bottom(0), s.Background(adaptiveInk.Ground)).Children(func() {
		ui.DynamicOn(func() string { return p.Current().Background }, func(bg string) {
			if bg == "" {
				return
			}
			color := s.Hex(bg)
			ui.Box().Style(s.Position(s.Absolute), s.Top(0), s.Left(0), s.Right(0), s.Bottom(0)).PassThrough(true).Draw(func(p *ui.Painter, r ui.Rect) {
				p.FillRadialGradient(r, ui.RadialGradient{Center: ui.Point{X: .26, Y: .34}, Radius: r.W * .70, Stops: []ui.GradientStop{
					{At: 0, Color: color.Alpha(.26)}, {At: .52, Color: color.Alpha(.075)}, {At: 1, Color: color.Alpha(0)},
				}}, 0)
			})
		})
		bar := c.TitleBar()
		ui.Row().Style(s.Height(func() s.Length { return s.Px(max(58, bar.Get().Height)) }),
			s.PaddingStart(func() float32 { return max(26, bar.Get().Left+captionGap) }),
			s.PaddingEnd(func() float32 { return max(26, bar.Get().Right+captionGap) }),
			s.Align(s.Center), s.Gap(10)).DragWindow().Children(func() {
			playerButton("collapse", locales.PlayerNow(), icChevron, nil, collapse)
			label(locales.PlayerNow())
			ui.Spacer()
			playerButton("lyrics", locales.PlayerLyrics(), icLyrics, func() bool { return !p.queueVisible.Get() }, func() { p.queueVisible.Set(false) })
			playerButton("queue", locales.PlayerQueue(), icQueue, p.queueVisible.Get, func() { p.queueVisible.Set(true) })
			playerButton("stop", locales.PlayerStop(), icCross, nil, func() { p.Send("stop", 0) })
		})
		margin := func() float32 { w := c.Size().Get().Width; return max(w*.082, (w-1510)/2) }
		width := func() float32 { sz := c.Size().Get(); return max(208, min(580, sz.Width*.32, sz.Height-322)) }
		ui.Row().Style(s.Grow(1), s.Basis(0), s.MinHeight(0), s.Gap(func() float32 { return min(c.Size().Get().Width*.072, 144) }), s.PaddingStart(margin), s.PaddingEnd(margin), s.PaddingBottom(32), s.Align(s.Stretch)).Children(func() {
			ui.Column().Style(s.Width(width), s.Align(s.Center), s.Justify(s.Center), s.MinWidth(0)).Children(func() { a.playingDeck(width) })
			ui.Column().Style(s.Grow(1), s.Basis(0), s.MinWidth(0), s.Justify(s.Center)).Children(func() {
				ui.Show(p.queueVisible.Get, a.playerQueue, a.syncedLyrics)
			})
		})
	})
}

func (a *App) playingDeck(width func() float32) {
	p := a.Player
	ui.DynamicOn(func() int { return int(width()) }, func(n int) {
		size := float32(n)
		ui.Box().Style(s.Width(size), s.Height(size), s.Radius(14), s.Shadow(s.BoxShadow{Y: size * .04, Blur: size * .12, Spread: -8, Color: s.RGBA(0, 0, 0, .24)})).Children(func() {
			ui.DynamicOn(p.Current, func(t listening.Track) { a.playerCover(t, size) })
		})
	})
	ui.Column().Style(s.Width(s.Fill), s.MarginTop(func() float32 { return width() * .05 }), s.Gap(4)).Children(func() {
		ui.Text(func() string { return p.Current().Title }).Style(s.FontSize(func() float32 { return max(18, min(29, width()*.058)) }), s.FontWeight(700), s.SingleLine(true), s.Ellipsis("…"))
		ui.Text(p.artistOrError).Style(s.FontSize(func() float32 { return max(14, min(20, width()*.04)) }), s.TextColor(adaptiveInk.Muted), s.SingleLine(true), s.Ellipsis("…"), s.When(func() bool { return p.State.Get().Failure != "" }, s.TextColor(adaptiveInk.Bad)))
	})
	ui.Row().Style(s.Width(s.Fill), s.MarginTop(13)).Children(p.timeline)
	ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Height(18)).Children(func() {
		monoFn(func() string { return format.Duration(p.State.Get().Position.Truncate(time.Second)) }, 12).Style(s.Width(50), s.TextColor(adaptiveInk.Muted))
		ui.Spacer()
		metaTextFn(func() string {
			st := p.State.Get()
			if st.Codec == "" {
				return ""
			}
			from := locales.PlayerOnline()
			if st.Local {
				from = locales.PlayerLocal()
			}
			return from + " · " + strings.ToUpper(st.Codec)
		}, 12).Style(s.TextColor(adaptiveInk.Muted))
		ui.Spacer()
		monoFn(p.durationText, 12).Style(s.Width(50), s.TextAlign(s.End), s.TextColor(adaptiveInk.Muted))
	})
	ui.Box().Style(s.Margin(15, 0)).Children(func() {
		ui.DynamicOn(func() bool { return ui.Current().Size().Get().Width < 1040 }, func(bool) { p.transport(true) })
	})
	ui.Row().Style(s.Width(s.Fill), s.Gap(12), s.Align(s.Center)).Children(func() {
		ui.Icon(icVolume).Style(s.FontSize(17), s.TextColor(adaptiveInk.Muted))
		playerSlider("volume", locales.PlayerVolume(), func() float64 { return p.State.Get().Volume }, func(v float64) { p.Send("volume", v) })
	})
}

func (a *App) playerQueue() {
	p := a.Player
	c := ui.Current()
	ui.DynamicOn(func() bool { return c.Size().Get().Height >= 760 }, func(large bool) {
		font, cover, pitch := float32(14), float32(40), float32(56)
		if large {
			font, cover, pitch = 18, 58, 82
		}
		ui.Column().Style(s.Grow(1), s.MinHeight(0), s.PaddingTop(func() float32 { return max(0, (c.Size().Get().Height-900)*.36) }), s.Gap(16)).Children(func() {
			ui.Text(locales.PlayerQueue()).Style(s.FontSize(font*1.46), s.FontWeight(700), s.MarginStart(12))
			a.upcomingTracks(p, font, cover, pitch)
		})
	})
}

func (a *App) upcomingTracks(p *Playback, font, cover, pitch float32) {
	type entry struct {
		Index int
		Track listening.Track
	}
	list := ui.NewMemoFunc(func() []entry {
		q := p.order.Get()
		items := make([]entry, len(q))
		for i, t := range q {
			items[i] = entry{i, t}
		}
		return items
	}, nil)
	index := ui.NewMemo(func() int { return p.State.Get().Index })
	rows := ui.List(list, func(e entry) entry { return e }, func(e entry, _ ui.ListRow) {
		active := func() bool { return e.Index == index.Get() }
		b := ui.ButtonBase().Key(fmt.Sprint("up-next-", e.Index)).Label(e.Track.Title).Style(s.Height(pitch), s.Width(s.Fill), s.Gap(14), s.Padding(0, 12),
			s.Justify(s.Start), s.Align(s.Center), s.Radius(radiusControl), s.Hover(s.Background(adaptiveInk.Raise2)), s.Cursor(s.CursorPointer),
			s.When(active, s.Background(adaptiveInk.AccentSoft)))
		b.OnClick(func() {
			if active() {
				p.toggle()
			} else {
				p.playFrom(e.Index)
			}
		})
		b.Children(func() {
			a.playerCover(e.Track, cover)
			ui.Column().Style(s.Shrink(1), s.MinWidth(0), s.Gap(3)).Children(func() {
				ui.Text(e.Track.Title).Style(s.FontSize(font), s.FontWeight(600), s.SingleLine(true), s.Ellipsis("…"), s.When(active, s.TextColor(adaptiveInk.Accent)))
				ui.Text(e.Track.Artist).Style(s.FontSize(font*.84), s.SingleLine(true), s.Ellipsis("…"), s.TextColor(adaptiveInk.Muted))
			})
			ui.Spacer()
			ui.Show(active, func() {
				ui.Icon(func() *ui.SVG {
					if p.playing.Get() {
						return icPlayerPause
					}
					return icPlayerPlay
				}).Style(s.FontSize(font), s.TextColor(adaptiveInk.Accent), s.MarginEnd(8))
			})
		})
	}).EstimatedRowHeight(pitch).Style(s.Grow(1), s.MinHeight(0))
	ui.Watch(index.Get, func(i, _ int) { rows.ScrollTo(i, s.Center) })
}

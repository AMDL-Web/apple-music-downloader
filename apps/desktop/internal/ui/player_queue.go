package ui

import (
	"fmt"
	"strconv"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/listening"
	"amdl/apps/desktop/locales"
	"amdl/internal/format"
)

type queueEntry struct {
	index int
	track listening.Track
}

// Both views address occurrences, not catalog IDs: a song can be queued twice.
func (p *Playback) queueRows(pitch float32, index func() int, draw func(ui.Element, queueEntry, func() bool)) ui.Element {
	list := ui.NewMemoFunc(func() []queueEntry {
		q := p.order.Get()
		items := make([]queueEntry, len(q))
		for i, t := range q {
			items[i] = queueEntry{i, t}
		}
		return items
	}, nil)
	rows := ui.List(list, func(e queueEntry) queueEntry { return e }, func(e queueEntry, _ ui.ListRow) {
		active := func() bool { return e.index == index() }
		b := ui.ButtonBase().Key(fmt.Sprint("up-next-", e.index)).Label(e.track.Title).Group().Style(
			s.Height(pitch), s.Width(s.Fill), s.Justify(s.Start), s.Align(s.Center),
			s.Cursor(s.CursorPointer), s.Pressed(s.Opacity(.7)))
		b.OnClick(func() {
			if active() {
				p.toggle()
			} else {
				p.playFrom(e.index)
			}
		})
		draw(b, e, active)
	}).EstimatedRowHeight(pitch)
	prepareAppleRows(rows)
	ui.Watch(index, func(i, _ int) { rows.ScrollTo(i, s.Center) })
	return rows.Style(s.Grow(1), s.MinHeight(0)).Element
}

func (a *App) miniQueue() {
	p := a.Player
	// Centering the current song needs an odd number of rows to avoid
	// clipping half a title at both ends.
	const pitch, visible, inset = 32, 5, 6
	// Use an opaque surface: on short windows the list covers navigation.
	ui.Column().Key("player-mini-queue").Label(locales.PlayerQueue()).Style(
		s.Padding(inset-1), s.Radius(radiusControl), s.Background(adaptiveInk.Raise),
		s.BorderWidth(1), s.BorderColor(adaptiveInk.Line), s.MinHeight(0), s.Shrink(1),
		s.Shadow(s.BoxShadow{Y: 4, Blur: 14, Color: s.RGBA(0, 0, 0, .16)}),
		s.Height(func() s.Length { return s.Px(2*inset + pitch*float32(min(visible, len(p.order.Get())))) }),
	).Children(func() {
		index := ui.NewMemo(func() int { return p.State.Get().Index })
		numberWidth := ui.NewMemo(func() s.Length {
			return s.Px(7 * float32(max(2, len(strconv.Itoa(len(p.order.Get()))))))
		})
		rows := p.queueRows(pitch, index.Get, func(b ui.Element, e queueEntry, active func() bool) {
			title := e.track.Title
			if e.track.Artist != "" {
				title += " — " + e.track.Artist
			}
			b.Tooltip(title).Style(s.Padding(0, 7), s.Gap(6), s.Radius(radiusInner),
				s.When(active, s.Background(adaptiveInk.AccentSoft))).Children(func() {
				ink := s.Of(s.GroupHover(s.TextColor(adaptiveInk.Accent)), s.When(active, s.TextColor(adaptiveInk.Accent)))
				mono(strconv.Itoa(e.index+1), 11).Style(s.Width(numberWidth.Get), s.TextAlign(s.Center), s.NoShrink(true), s.TextColor(adaptiveInk.Muted), ink)
				ui.Text(e.track.Title).Style(s.Grow(1), s.Basis(0), s.MinWidth(0), s.SingleLine(true), s.Ellipsis("…"),
					s.FontSize(12), s.FontWeight(550), s.TextColor(adaptiveInk.Fg), ink)
				if e.track.Duration > 0 {
					mono(format.Duration(e.track.Duration), 10.5).Style(s.NoShrink(true), s.TextColor(adaptiveInk.Muted), ink)
				}
			})
		})
		st := ui.NewScrollState()
		a.fadeEdges(rows.TrackScroll(st), st)
	})
}

// An album needs one cover and one artist credit. Mixed queues keep these
// per track.
type playbackQueueLayout struct {
	album                     string
	artwork, artists, compact bool
}

func (a *App) playerQueue() {
	p := a.Player
	c := ui.Current()
	index := ui.NewMemo(func() int { return p.State.Get().Index })
	ui.DynamicOn(func() playbackQueueLayout {
		r := playbackQueueLayout{compact: c.Size().Get().Height < 720}
		q := p.order.Get()
		for i, t := range q {
			if i == 0 {
				r.album = t.Album
			}
			if t.Album != q[0].Album || t.Cover != q[0].Cover {
				r.album, r.artwork = "", true
			}
			r.artists = r.artists || t.Artist != q[0].Artist
		}
		return r
	}, func(layout playbackQueueLayout) {
		font, pitch := float32(17), float32(56)
		if layout.compact {
			font, pitch = 14, 43
		}
		if layout.artwork || layout.artists {
			pitch += 12
		}
		ui.Column().Style(s.Height(func() s.Length { return s.Px(54 + pitch*float32(len(p.order.Get()))) }),
			s.MinHeight(0), s.Shrink(1), s.Gap(12)).Children(func() {
			ui.Row().Style(s.Height(42), s.Gap(12), s.Align(s.Center), s.Padding(0, 16)).Children(func() {
				ui.Text(func() string {
					if layout.album != "" {
						return layout.album
					}
					return locales.CountSongs(len(p.order.Get()))
				}).Style(s.Grow(1), s.Basis(0), s.MinWidth(0), s.FontSize(font*1.35), s.FontWeight(700), s.SingleLine(true), s.Ellipsis("…"))
				monoFn(func() string { return fmt.Sprintf("%d / %d", index.Get()+1, len(p.order.Get())) }, font*.8).Style(s.TextColor(deckMuted))
			})
			p.queueRows(pitch, index.Get, func(b ui.Element, e queueEntry, active func() bool) {
				// Only the current occurrence gets a backdrop. Hover lifts the ink
				// without suggesting a second selection or replacing the number.
				ink := func(rest s.Color) s.Attr {
					return s.Of(s.TextColor(rest), s.GroupHover(s.TextColor(deckWhite)), s.When(active, s.TextColor(deckWhite)))
				}
				b.Style(s.Gap(12), s.Padding(0, 16), s.Radius(14),
					s.When(active, s.Background(deckWash)))
				b.Children(func() {
					ui.Box().Style(s.Width(26), s.NoShrink(true), s.Align(s.Center), s.Justify(s.Center)).Children(func() {
						mono(strconv.Itoa(e.index+1), font*.8).Style(ink(deckMuted))
					})
					if layout.artwork {
						a.playerCover(e.track, pitch-14)
					}
					ui.Column().Style(s.Grow(1), s.Basis(0), s.MinWidth(0), s.Gap(3)).Children(func() {
						ui.Text(e.track.Title).Style(s.FontSize(font), s.FontWeight(600), s.SingleLine(true), s.Ellipsis("…"), ink(deckWhite.Alpha(.86)))
						if layout.artists {
							ui.Text(e.track.Artist).Style(s.FontSize(font*.84), s.SingleLine(true), s.Ellipsis("…"), s.TextColor(deckMuted))
						}
					})
					if e.track.Duration > 0 {
						mono(format.Duration(e.track.Duration), font*.8).Style(ink(deckMuted))
					}
				})
			})
		})
	})
}

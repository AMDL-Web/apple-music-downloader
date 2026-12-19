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

// An album needs one cover and one artist credit. Mixed queues keep these
// per track. Keep the occurrence index, including repeated catalog IDs.
type playbackQueueLayout struct {
	album                     string
	artwork, artists, compact bool
}

func (a *App) playerQueue() {
	p := a.Player
	c := ui.Current()
	type entry struct {
		index int
		track listening.Track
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
		ui.Column().Style(s.Height(func() s.Length { return s.Px(54 + pitch*float32(len(list.Get()))) }),
			s.MinHeight(0), s.Shrink(1), s.Gap(12)).Children(func() {
			ui.Row().Style(s.Height(42), s.Gap(12), s.Align(s.Center), s.Padding(0, 16)).Children(func() {
				ui.Text(func() string {
					if layout.album != "" {
						return layout.album
					}
					return locales.CountSongs(len(list.Get()))
				}).Style(s.Grow(1), s.Basis(0), s.MinWidth(0), s.FontSize(font*1.35), s.FontWeight(700), s.SingleLine(true), s.Ellipsis("…"))
				monoFn(func() string { return fmt.Sprintf("%d / %d", index.Get()+1, len(list.Get())) }, font*.8).Style(s.TextColor(deckMuted))
			})
			rows := ui.List(list, func(e entry) entry { return e }, func(e entry, _ ui.ListRow) {
				active := func() bool { return e.index == index.Get() }
				// Only the current occurrence gets a backdrop. Hover lifts the ink
				// without suggesting a second selection or replacing the number.
				ink := func(rest s.Color) s.Attr {
					return s.Of(s.TextColor(rest), s.GroupHover(s.TextColor(deckWhite)), s.When(active, s.TextColor(deckWhite)))
				}
				b := ui.ButtonBase().Key(fmt.Sprint("up-next-", e.index)).Label(e.track.Title).Group().Style(
					s.Height(pitch), s.Width(s.Fill), s.Gap(12), s.Padding(0, 16), s.Justify(s.Start), s.Align(s.Center),
					s.Radius(14), s.Cursor(s.CursorPointer), s.Pressed(s.Opacity(.7)),
					s.When(active, s.Background(deckWash)))
				b.OnClick(func() {
					if active() {
						p.toggle()
					} else {
						p.playFrom(e.index)
					}
				})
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
			}).EstimatedRowHeight(pitch)
			prepareAppleRows(rows)
			rows.Style(s.Grow(1), s.MinHeight(0))
			ui.Watch(index.Get, func(i, _ int) { rows.ScrollTo(i, s.Center) })
		})
	})
}

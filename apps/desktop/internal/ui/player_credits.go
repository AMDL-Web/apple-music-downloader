//go:build !js

package ui

import (
	"context"

	"github.com/SyngUp/amcore-hiro-go/ampapi"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/listening"
	"amdl/internal/client"
)

// Only the expanded deck resolves missing IDs. The watch owns its read, so
// a slow response after skipping cannot attach links to the wrong song.
func (a *App) playerCredits(line s.Attr) {
	p := a.Player
	track := ui.NewSignal(p.Current())
	ui.Watch(p.Current, func(t, _ listening.Track) {
		track.Set(t)
		resolve := p.SongCredits
		if resolve == nil || t.Storefront == "" || !ampapi.IsCatalogID(t.ID) ||
			t.Artist != "" && t.Album != "" && ampapi.IsCatalogID(t.ArtistID) && ampapi.IsCatalogID(t.AlbumID) {
			return
		}
		read := ui.NewAsync[struct{}](nil, func(ctx context.Context, _ struct{}) (listening.Track, error) {
			return resolve(ctx, t), nil
		})
		ui.Watch(read.Get, func(got, _ listening.Track) {
			if got.ID == t.ID && got.Storefront == t.Storefront {
				track.Set(got)
			}
		})
	})
	ui.Row().Style(s.Width(s.Fill), s.Align(s.Center)).Children(func() {
		ui.DynamicOn(func() listening.Track {
			if p.failed() {
				return listening.Track{}
			}
			return track.Get()
		}, func(t listening.Track) {
			if t.ID == "" {
				ui.Text(p.artistOrError).Style(line, s.TextColor(s.Hex("#ffe2d9")))
				return
			}
			both := t.Artist != "" && t.Album != ""
			link := func(key, name, id string, open func()) {
				if name == "" {
					return
				}
				size := s.Of(s.MinWidth(0), s.Shrink(1))
				if key == "artist" && both {
					size = s.Of(s.MinWidth(0), s.NoShrink(true), s.MaxWidth(s.Percent(58)))
				}
				if !ampapi.IsCatalogID(id) {
					ui.Text(name).Style(line, size, s.TextColor(deckMuted))
					return
				}
				b := ui.ButtonBase().Key("player-"+key).Role(ui.RoleLink).Label(name).Group().
					Style(size, s.Cursor(s.CursorPointer)).OnClick(func() {
					p.expanded.Set(false)
					open()
				})
				b.Children(func() {
					ui.Text(name).Style(line, s.Shrink(1), s.MinWidth(0), s.TextColor(deckMuted),
						s.GroupHover(s.TextColor(deckWhite), s.Underline(true)), s.GroupFocusWithin(s.Underline(true)))
				})
			}
			link("artist", t.Artist, t.ArtistID, func() {
				a.openArtistDirect(client.SearchHit{Type: "artist", ID: t.ArtistID, Name: t.Artist}, t.Storefront)
			})
			if both {
				ui.Text("—").Style(line, s.Margin(0, 5), s.TextColor(deckMuted), s.NoShrink(true))
			}
			link("album", t.Album, t.AlbumID, func() {
				h := client.SearchHit{Type: "album", ID: t.AlbumID, Name: t.Album, ArtistName: t.Artist, ArtworkURL: t.Cover, ArtworkBgColor: t.Background}
				if t.Storefront != "" {
					h.URL = "https://music.apple.com/" + t.Storefront + "/album/" + h.ID
				}
				a.OpenAlbum(h)
			})
		})
	})
}

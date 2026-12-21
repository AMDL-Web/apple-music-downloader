package ui

import (
	"time"

	"github.com/SyngUp/amcore-hiro-go/ampapi"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/listening"
	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/domain"
)

// Library buttons start playback, never control the current session. Only
// keyboard focus should keep them visible once the pointer leaves on desktop;
// touch screens keep them subtly visible so playback stays discoverable.
func libraryPlayButton(label string, touch bool) ui.Element {
	if touch {
		return ui.ButtonBase().Key("library-play").Label(label).Style(
			s.Position(s.Absolute), s.Align(s.Center), s.Justify(s.Center), s.Cursor(s.CursorPointer),
			s.Opacity(0.88),
		)
	}
	return ui.ButtonBase().Key("library-play").Label(label).Style(
		s.Position(s.Absolute), s.Align(s.Center), s.Justify(s.Center), s.Cursor(s.CursorPointer),
		s.Opacity(0), s.GroupHover(s.Opacity(1)), s.FocusVisible(s.Opacity(1)),
		ui.Animate(&ui.Transition{Animation: ctxSlowed(ui.Current(), ui.Animation{Duration: 120 * time.Millisecond, Ease: ui.EaseOut}), Opacity: true}),
	)
}

func (a *App) appleSongPlay(item func() domain.AppleLibraryItem) {
	if a.Player == nil {
		return
	}
	ui.DynamicOn(item, func(it domain.AppleLibraryItem) {
		h := client.SearchHit{
			Type: "song", ID: it.CatalogID, Name: it.Name, URL: it.URL, Resource: it.Resource,
			ArtistName: it.ArtistName, AlbumName: it.AlbumName, ArtworkURL: it.ArtworkURL, DurationMS: it.DurationMS,
		}
		ui.Show(func() bool { return a.canPlaySong(h) }, func() {
			libraryPlayButton(locales.PlayerPlay(), a.isTouch()).Description(h.Name).OnClick(func() { a.playSong(h, a.appleLibraryAccount()) }).
				Style(s.Left(0), s.Top(0), s.Width(s.Fill), s.Height(s.Fill), s.Radius(radiusInner),
					s.Background(s.RGBA(0, 0, 0, .35))).Children(func() {
				ui.Icon(icPlayerPlay).Style(s.FontSize(17), s.TextColor(deckWhite))
			})
		})
	})
}

func (a *App) appleTilePlay(kind string, item func() domain.AppleLibraryItem) {
	p := a.Player
	if p == nil {
		return
	}
	ui.Show(func() bool {
		it := item()
		if kind == "music-videos" {
			return p.CanPlayVideo() && ampapi.IsCatalogID(it.CatalogID)
		}
		if !p.Enabled() {
			return false
		}
		return kind == "albums" && ampapi.IsCatalogID(it.CatalogID) || kind == "playlists" && it.ID != ""
	}, func() {
		label := locales.PlayerPlayAll()
		if kind == "music-videos" {
			label = locales.PlayerPlay()
		}
		b := libraryPlayButton(label, a.isTouch()).Description(func() string {
			name, _ := appleTileMeta(kind, item())
			return name
		}).
			Style(s.Left(8), s.Bottom(8), s.Width(tileControlSize), s.Height(tileControlSize), s.Radius(radiusFull))
		b.OnClick(func() {
			it := item()
			if kind == "music-videos" {
				if p.CanPlayVideo() {
					if h, ok := a.appleHit(kind, it); ok {
						a.playVideoHit(h)
					}
				}
				return
			}
			if p.Enabled() {
				a.playApplePage(a.applePage(kind, it))
			}
		})
		markLook{glass: true, interactive: true}.style(b)
		b.Children(func() {
			ui.Icon(icPlayerPlay).Style(s.FontSize(16), s.TextColor(adaptiveInk.Fg))
		})
	})
}

func (p *Playback) cancelPage() {
	p.resumePage = nil
	p.cancelRead()
}

func (p *Playback) cancelRead() {
	if p.cancelPlayRead != nil {
		p.cancelPlayRead()
		p.cancelPlayRead = nil
	}
}

func (a *App) playApplePage(h client.SearchHit, from store.PageSource) {
	p := a.Player
	st := p.State.Peek()
	// Interrupt the old output and unlock browser audio on the gesture
	// stack. The collection is display-only: never pass its ID as a song.
	if p.PreparePage != nil {
		volume, err := p.PreparePage()
		if err != nil {
			p.Clear()
			a.Store.PlaybackError(err.Error())
			a.SyncStore()
			return
		}
		st.Volume = volume
	}
	preview := listening.Track{Title: hitName(h), Artist: h.ArtistName, Cover: h.ArtworkURL, Background: h.ArtworkBgColor, Account: from.Account}
	p.SwitchingStream.Set("")
	p.Begin([]listening.Track{preview}, listening.Start{Volume: st.Volume, Repeat: st.Repeat, Shuffle: st.Shuffle})
	account := a.Store.Library.AppleAccount
	p.resumePage = func() {
		if p.Enabled() && account == a.Store.Library.AppleAccount {
			a.playApplePage(h, from)
		} else {
			p.Clear()
		}
	}
	p.cancelPlayRead = a.Store.ReadPlaybackPage(h, from, func(page *store.AlbumPage, err error) {
		if !p.Enabled() || account != a.Store.Library.AppleAccount {
			p.Clear()
			return
		}
		if err != nil {
			p.Clear()
			a.Store.PlaybackError(err.Error())
			return
		}
		// The open detail job can belong to a different collection. Start at
		// the first playable entry after filtering, not necessarily track 1.
		q, _ := a.pageQueue(page, 0, nil)
		if len(q) == 0 {
			p.Clear()
			a.Store.PlaybackError(locales.PlayerNoPlayableSongs())
			return
		}
		p.playAll(q, 0)
	})
	if p.cancelPlayRead == nil {
		p.Clear()
		a.SyncStore()
	}
}

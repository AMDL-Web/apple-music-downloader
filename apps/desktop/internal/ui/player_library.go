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

func (a *App) appleSongPlay(item func() domain.AppleLibraryItem) {
	if a.Player == nil {
		return
	}
	ui.DynamicOn(item, func(it domain.AppleLibraryItem) {
		a.playerSong(client.SearchHit{
			Type: "song", ID: it.CatalogID, Name: it.Name, URL: it.URL, Resource: it.Resource,
			ArtistName: it.ArtistName, AlbumName: it.AlbumName, ArtworkURL: it.ArtworkURL, DurationMS: it.DurationMS,
		}, nil, s.Of(s.Left(0), s.Top(0), s.Width(s.Fill), s.Height(s.Fill), s.Radius(radiusInner),
			s.Background(s.RGBA(0, 0, 0, .35))))
	})
}

func (a *App) appleTilePlay(kind string, item func() domain.AppleLibraryItem) {
	p := a.Player
	if p == nil {
		return
	}
	ui.Show(func() bool {
		if !p.Enabled() {
			return false
		}
		it := item()
		return kind == "albums" && ampapi.IsCatalogID(it.CatalogID) || kind == "playlists" && it.ID != ""
	}, func() {
		origin := ui.NewMemo(func() listening.Origin {
			h, from := a.applePage(kind, item())
			return albumPageOrigin(&store.AlbumPage{ID: h.ID, Hit: h, From: from})
		})
		pending := func() bool { return p.pendingPlay.Get() == origin.Get() }
		current := func() bool { return p.Current().Origin == origin.Get() }
		playing := func() bool { return current() && p.Playing() }
		b := ui.ButtonBase().Key("library-play").Label(func() string {
			switch {
			case pending():
				return locales.ActionCancel()
			case playing():
				return locales.PlayerPause()
			case current():
				return locales.PlayerPlay()
			}
			return locales.PlayerPlayAll()
		}).Description(func() string { return item().Name }).Style(
			s.Position(s.Absolute), s.Left(8), s.Bottom(8), s.Width(tileControlSize), s.Height(tileControlSize),
			s.Radius(radiusFull), s.Align(s.Center), s.Justify(s.Center), s.Cursor(s.CursorPointer),
			s.Opacity(0), s.GroupHover(s.Opacity(1)), s.GroupFocusWithin(s.Opacity(1)),
			s.When(func() bool { return pending() || current() }, s.Opacity(1)),
			ui.Animate(&ui.Transition{Animation: ctxSlowed(ui.Current(), ui.Animation{Duration: 120 * time.Millisecond, Ease: ui.EaseOut}), Opacity: true}),
		)
		markLook{glass: true, interactive: true}.style(b)
		b.OnClick(func() {
			switch {
			case !p.Enabled():
				return
			case pending():
				p.CancelPendingPlay()
			case current():
				p.toggle()
			default:
				h, from := a.applePage(kind, item())
				a.playApplePage(h, from)
			}
		})
		b.Children(func() {
			ui.Show(pending, func() {
				ui.Spinner().Style(s.FontSize(15), s.TextColor(adaptiveInk.Fg))
			}, func() {
				ui.Icon(func() *ui.SVG {
					if playing() {
						return icPlayerPause
					}
					return icPlayerPlay
				}).Style(s.FontSize(16), s.TextColor(adaptiveInk.Fg))
			})
		})
	})
}

// CancelPendingPlay prevents a late track list from overriding a newer
// selection, a transport command or a disconnected player.
func (p *Playback) CancelPendingPlay() {
	if p.cancelPlayRead != nil {
		p.cancelPlayRead()
		p.cancelPlayRead = nil
		p.pendingPlay.Set(listening.Origin{})
	}
}

func (a *App) playApplePage(h client.SearchHit, from store.PageSource) {
	p := a.Player
	p.CancelPendingPlay()
	// Browsers need the audio unlock on the gesture stack, before the read.
	if p.Unlock != nil {
		if err := p.Unlock(); err != nil {
			a.Store.PlaybackError(err.Error())
			a.SyncStore()
			return
		}
	}
	account := a.Store.Library.AppleAccount
	p.cancelPlayRead = a.Store.ReadPlaybackPage(h, from, func(page *store.AlbumPage, err error) {
		p.CancelPendingPlay()
		if !p.Enabled() || account != a.Store.Library.AppleAccount {
			return
		}
		if err != nil {
			a.Store.PlaybackError(err.Error())
			return
		}
		// The open detail job can belong to a different collection. Start at
		// the first playable entry after filtering, not necessarily track 1.
		q, _ := a.pageQueue(page, 0, nil)
		if len(q) == 0 {
			a.Store.PlaybackError(locales.PlayerNoPlayableSongs())
			return
		}
		p.playAll(q, 0)
	})
	if p.cancelPlayRead != nil {
		p.pendingPlay.Set(albumPageOrigin(&store.AlbumPage{ID: h.ID, Hit: h, From: from}))
	} else {
		a.SyncStore()
	}
}

package ui

import (
	"math"
	"slices"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/ui/orderlist"
	"amdl/apps/desktop/internal/widgets"
	"amdl/apps/desktop/locales"
	"amdl/internal/domain"
)

const (
	pinRow   = 32
	pinStep  = pinRow + 2
	pinCover = 22
	pinHead  = 28
)

// pinKey is the pin a sidebar row drags (mode.PinnedPlaylist.Key).
type pinKey string

// pinsState is the sidebar's pinned playlists, decoded from the settings,
// and the one being dragged.
type pinsState struct {
	raw  string
	list []mode.PinnedPlaylist
	// drag is the row being dragged, order the rows as they would drop, and
	// grabY where in the row the pointer took it.
	drag  string
	order []string
	grabY float32
}

// pinned lists every saved pin in order; callers must not change it.
func (a *App) pinned() []mode.PinnedPlaylist {
	if raw := a.Settings.PinnedPlaylists; raw != a.pins.raw {
		a.pins.raw, a.pins.list = raw, mode.DecodePins(raw)
	}
	return a.pins.list
}

// shownPins are the pins of the accounts whose library is on.
func (a *App) shownPins() []mode.PinnedPlaylist {
	_ = a.sig.revPins.Get()
	_ = a.sig.revServer.Get()
	if !a.Store.AppleLibraryOn() {
		return nil
	}
	var out []mode.PinnedPlaylist
	for _, p := range a.pinned() {
		if p.Account != "" && a.Store.AccountsConfirmed() {
			on := false
			for _, acct := range a.Store.Server.Accounts {
				on = on || acct.ID == p.Account && acct.Enabled && acct.AppleLibrary
			}
			if !on {
				continue
			}
		}
		out = append(out, p)
	}
	return out
}

func (a *App) savePins(pins []mode.PinnedPlaylist) {
	next := a.Settings
	next.PinnedPlaylists = mode.EncodePins(pins)
	a.applyPinSettings(next)
}

func (a *App) applyPinSettings(next mode.Settings) {
	a.Settings = next
	a.set.Draft.PinnedPlaylists, a.set.Draft.PinsCollapsed = next.PinnedPlaylists, next.PinsCollapsed
	a.Act.ApplySettings(next)
	bumpSignal(a.sig.revPins)
}

func pinOf(account string, it domain.AppleLibraryItem) mode.PinnedPlaylist {
	return mode.PinnedPlaylist{Account: account, ID: it.ID, CatalogID: it.CatalogID, URL: it.URL, Name: it.Name,
		ArtistName: it.ArtistName, ArtworkURL: it.ArtworkURL, TrackCount: it.TrackCount, Version: it.VersionHash}
}

func pinIndex(pins []mode.PinnedPlaylist, key string) int {
	return slices.IndexFunc(pins, func(p mode.PinnedPlaylist) bool { return p.Key() == key })
}

func (a *App) playlistPinned(id string) bool {
	_ = a.sig.revPins.Get()
	return pinIndex(a.pinned(), mode.PinnedPlaylist{Account: a.appleLibraryAccount(), ID: id}.Key()) >= 0
}

// togglePin pins a playlist after the others, or unpins it.
func (a *App) togglePin(it domain.AppleLibraryItem) {
	pin := pinOf(a.appleLibraryAccount(), it)
	if pinIndex(a.pinned(), pin.Key()) >= 0 {
		a.unpin(pin.Key())
		return
	}
	a.savePins(append(slices.Clone(a.pinned()), pin))
}

func (a *App) unpin(key string) {
	a.savePins(slices.DeleteFunc(slices.Clone(a.pinned()), func(p mode.PinnedPlaylist) bool { return p.Key() == key }))
}

// orderPins saves the shown pins in the order of keys. Pins of accounts that
// are off keep their places.
func (a *App) orderPins(keys []string) {
	pins := slices.Clone(a.pinned())
	next := 0
	for i, p := range pins {
		if !slices.Contains(keys, p.Key()) {
			continue
		}
		pins[i] = a.pinned()[pinIndex(a.pinned(), keys[next])]
		next++
	}
	if !slices.Equal(pins, a.pinned()) {
		a.savePins(pins)
	}
}

// refreshPins follows renames and new covers once the library is read.
func (a *App) refreshPins() {
	l := &a.Store.Library
	if l.Apple.Kind != "playlists" || len(a.pinned()) == 0 {
		return
	}
	account := a.appleLibraryAccount()
	pins := slices.Clone(a.pinned())
	for _, it := range l.Apple.Items {
		pin := pinOf(account, it)
		if i := pinIndex(pins, pin.Key()); i >= 0 {
			pins[i] = pin
		}
	}
	if !slices.Equal(pins, a.pinned()) {
		a.savePins(pins)
	}
}

func (a *App) openPin(p mode.PinnedPlaylist) {
	it := domain.AppleLibraryItem{Kind: "playlists", ID: p.ID, CatalogID: p.CatalogID, URL: p.URL, Name: p.Name,
		ArtistName: p.ArtistName, ArtworkURL: p.ArtworkURL, TrackCount: p.TrackCount, VersionHash: p.Version}
	h, from := a.applePage("playlists", it)
	from.Account = p.Account
	a.openAlbumFrom(h, from)
	a.Sync()
}

// openPinKey is the pin whose page is open, or "".
func (a *App) openPinKey() string {
	_ = a.sig.screen.Get()
	_ = a.sig.revAlbum.Get()
	_ = a.sig.revPins.Get()
	from := a.Store.Search.Album.From
	if a.Screen != ScreenAlbum || from.Playlist == "" {
		return ""
	}
	key := mode.PinnedPlaylist{Account: from.Account, ID: from.Playlist}.Key()
	if pinIndex(a.pinned(), key) < 0 {
		return ""
	}
	return key
}

// pinKeys is the order the rows show: as it would drop while one is dragged.
func (a *App) pinKeys() []string {
	pins := a.shownPins()
	keys := make([]string, len(pins))
	for i, p := range pins {
		keys[i] = p.Key()
	}
	if a.pins.drag != "" && len(a.pins.order) == len(keys) {
		return a.pins.order
	}
	return keys
}

// placePin moves key to the row holding y, the middle of the dragged copy.
func placePin(order []string, key string, y float32) []string {
	rest := slices.DeleteFunc(slices.Clone(order), func(k string) bool { return k == key })
	at := int(math.Floor(float64(y / pinStep)))
	return slices.Insert(rest, max(0, min(at, len(rest))), key)
}

// tilePin is the pin in the top-right corner of a playlist's cover: shown
// under the pointer, and always once pinned.
func (a *App) tilePin(curItem func() domain.AppleLibraryItem, hover func() bool) {
	id := ui.Untrack(curItem).ID
	ui.DynamicOn(func() bool { return a.playlistPinned(id) }, func(on bool) {
		label, look := locales.PlaylistPin(), markLook{glass: true, interactive: true, fg: adaptiveInk.Fg, ic: icPin}
		if on {
			label, look = locales.PlaylistUnpin(), markLook{bg: adaptiveInk.Accent, fg: adaptiveInk.AccentInk, ic: icPin}
		}
		b := ui.ButtonBase().Key("pin").Label(label).Tooltip(label).
			Description(func() string { return curItem().Name }).
			Style(
				style.Width(tileControlSize), style.Height(tileControlSize),
				style.Radius(radiusFull), style.Align(style.Center), style.Justify(style.Center),
				style.Position(style.Absolute), style.Right(8), style.Top(8), style.Cursor(style.CursorPointer),
			)
		b.OnClick(func() { a.togglePin(ui.Untrack(curItem)) })
		look.style(b)
		if !on {
			shown := ui.AnimateTo(func() float32 {
				if hover() {
					return 1
				}
				if a.isTouch() {
					return 0.88
				}
				return 0
			}, ui.Animation{Duration: 120 * time.Millisecond, Ease: ui.EaseOut})
			b.Style(ui.LiveOpacity(shown)).Hidden(func() bool { return !a.isTouch() && shown.Get() < 0.01 })
		}
		look.fill(b)
	})
}

// sidebarPins is the sidebar's group of pinned playlists, which folds under
// its heading. It scrolls where the window is too short for all of them.
func (a *App) sidebarPins() {
	ui.Watch(func() uint64 { return a.sig.revLibrary.Get() }, func(_, _ uint64) { a.refreshPins() })
	ui.Show(func() bool { return len(a.shownPins()) > 0 }, func() {
		folded := func() bool {
			_ = a.sig.revPins.Get()
			return a.Settings.PinsCollapsed
		}
		ui.Column().Key("pins").Style(
			// Room for the focus rings of the rows, which run edge to edge.
			style.Margin(8-dialogFocusRingBleed, -dialogFocusRingBleed, 0, -dialogFocusRingBleed),
			style.Padding(dialogFocusRingBleed, dialogFocusRingBleed, 0, dialogFocusRingBleed),
			style.MinHeight(0), style.Shrink(1), style.Overflow(style.Clip), a.revealMotion(),
		).Children(func() {
			head := ui.ButtonBase().Key("pins-head").Label(locales.SidebarPlaylists()).Expanded(func() bool { return !folded() }).Style(
				style.Height(pinHead), style.Padding(0, 10, 0, 6), style.Gap(6), style.NoShrink(true),
				style.Radius(radiusControl), style.Align(style.Center), style.Justify(style.Start),
				style.Cursor(style.CursorPointer),
				style.Hover(style.Background(adaptiveInk.Wash)),
				style.Pressed(style.Background(adaptiveInk.TrackPressed)),
			)
			head.OnClick(func() {
				next := a.Settings
				next.PinsCollapsed = !next.PinsCollapsed
				a.applyPinSettings(next)
			})
			head.Children(func() {
				ui.Icon(icChevron).Style(style.FontSize(12), style.TextColor(adaptiveInk.Muted), style.Dynamic(func() style.Attr {
					if folded() {
						return style.Rotate(-90)
					}
					return style.Rotate(0)
				}))
				ui.Icon(icPin).Style(style.FontSize(13), style.TextColor(adaptiveInk.Muted))
				ui.Text(locales.SidebarPlaylists()).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(adaptiveInk.Muted), style.SingleLine(true))
			})
			ui.Show(func() bool { return !folded() }, func() {
				dialogScroll("pins-scroll",
					style.Shrink(1), style.MinHeight(0), a.revealMotion(),
				).Children(a.pinRows)
			})
		})
	})
}

func (a *App) pinRows() {
	c := ui.Current()
	box := ui.Box().Key("pins-list").FocusGroup(ui.Vertical).Style(
		style.Width(style.Fill), style.NoShrink(true),
		style.Height(func() style.Length { return style.Px(float32(len(a.shownPins())) * pinStep) }),
	)
	place := func(key pinKey, at ui.Point) {
		order := placePin(a.pins.order, string(key), at.Y-box.Bounds().Y-a.pins.grabY+pinRow/2)
		if !slices.Equal(order, a.pins.order) {
			a.pins.order = order
			bumpSignal(a.sig.revPins)
		}
	}
	box.OnDragMove(func(key pinKey, at ui.Point) {
		if a.pins.drag == string(key) {
			place(key, at)
		}
	})
	// The drag ends (OnDragging) before the drop, which keeps its order.
	box.OnDrop(func(key pinKey, at ui.Point) {
		if !slices.Contains(a.pins.order, string(key)) {
			return
		}
		place(key, at)
		a.orderPins(a.pins.order)
	})
	box.Children(func() {
		ui.For(func() []mode.PinnedPlaylist {
			// Rows mount in a fixed order and only move, so a drag that
			// passes them keeps its own row.
			pins := slices.Clone(a.shownPins())
			slices.SortFunc(pins, func(x, y mode.PinnedPlaylist) int {
				if x.Key() < y.Key() {
					return -1
				}
				return 1
			})
			return pins
		}, mode.PinnedPlaylist.Key, func(p mode.PinnedPlaylist) { a.pinItem(c, p) })
	})
}

func (a *App) pinItem(c *ui.Context, first mode.PinnedPlaylist) {
	key := first.Key()
	last := first
	pin := func() mode.PinnedPlaylist {
		_ = a.sig.revPins.Get()
		if i := pinIndex(a.pinned(), key); i >= 0 {
			last = a.pinned()[i]
		}
		return last
	}
	isOn := func() bool { return a.openPinKey() == key }
	dragged := func() bool {
		_ = a.sig.revPins.Get()
		return a.pins.drag == key
	}
	row := ui.Box().Key("pin:"+key).Group().Style(
		style.Position(style.Absolute), style.Left(0), style.Right(0), style.Height(pinRow),
		style.Top(func() style.Length {
			return style.Px(float32(max(0, slices.Index(a.pinKeys(), key))) * pinStep)
		}),
		style.Radius(radiusControl),
		style.When(func() bool { return isOn() || dragged() }, style.Background(adaptiveInk.Track)),
		style.When(func() bool { return !isOn() && !dragged() }, style.Hover(style.Background(adaptiveInk.Wash))),
		ui.Animate(orderlist.OrderSlide),
	)
	row.Children(func() {
		open := ui.ButtonBase().Key("open").Label(func() string { return pin().Name }).Description(orderlist.MoveHint()).Style(
			style.Width(style.Fill), style.Height(style.Fill), style.Padding(0, 30, 0, 22), style.Gap(8),
			style.Radius(radiusControl), style.Align(style.Center), style.Justify(style.Start),
			style.Cursor(style.CursorPointer),
		).Drag(pinKey(key)).DragStartDistance(6).DragLook(
			style.Opacity(1), style.Background(adaptiveInk.Raise2),
			style.Shadow(style.BoxShadow{Y: 6, Blur: 18, Color: style.RGBA(0, 0, 0, 0.3)}),
		)
		open.OnClick(func() { a.openPin(ui.Untrack(pin)) })
		open.OnPointer(func(ev ui.PointerEvent) {
			if ev.Kind == ui.PointerPress {
				a.pins.grabY = ev.Y
			}
		})
		open.OnDragging(func(on bool) {
			if on {
				a.pins.order = ui.Untrack(a.pinKeys)
				a.pins.drag = key
			} else {
				a.pins.drag = ""
			}
			bumpSignal(a.sig.revPins)
		})
		for _, move := range []struct {
			key ui.Key
			by  int
		}{{ui.KeyUp, -1}, {ui.KeyDown, 1}} {
			open.OnShortcut(ui.Alt, move.key, func() {
				keys := slices.Clone(ui.Untrack(a.pinKeys))
				i := slices.Index(keys, key)
				if j := i + move.by; i >= 0 && j >= 0 && j < len(keys) {
					keys[i], keys[j] = keys[j], keys[i]
					a.orderPins(keys)
				}
			})
		}
		open.Children(func() {
			widgets.Cover{
				HoldArt:         a.holdArt,
				ArtKey:          artKey,
				UpdateArtSource: a.updateArtSource,
				EntityKey:       "playlists:" + first.ID,
				Placeholder:     adaptiveInk.Track,
				Size:            pinCover,
				Radius:          radiusInner,
				Color:           1,
			}.ShowArtwork(func() (string, int) { return pin().ArtworkURL, a.tileArtPixels(c, pinCover) })
			ui.Text(func() string { return pin().Name }).Style(
				style.FontSize(13), style.TextColor(adaptiveInk.Fg), style.Grow(1), style.Shrink(1), style.MinWidth(0),
				style.SingleLine(true), style.Ellipsis("…"),
				style.When(isOn, style.FontWeight(600)),
			)
		})
		off := ui.ButtonBase().Key("unpin").Label(locales.PlaylistUnpin()).Tooltip(locales.PlaylistUnpin()).
			Description(func() string { return pin().Name }).
			Style(
				style.Position(style.Absolute), style.Right(5), style.Top((pinRow-22)/2), style.Width(22), style.Height(22),
				style.Radius(radiusInner), style.Align(style.Center), style.Justify(style.Center),
				style.Cursor(style.CursorPointer), style.Hover(style.Background(adaptiveInk.TrackPressed)),
				style.Opacity(0), style.GroupHover(style.Opacity(1)), style.FocusVisible(style.Opacity(1)),
				style.When(a.isTouch, style.Opacity(.82)),
			)
		off.Hidden(dragged).OnClick(func() { a.unpin(key) })
		off.Children(func() {
			ui.Icon(icUnpin).Style(style.FontSize(13), style.TextColor(adaptiveInk.Muted))
		})
	})
}

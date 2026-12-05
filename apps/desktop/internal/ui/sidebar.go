package ui

import (
	"fmt"
	"slices"
	"strings"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/updater"
	"amdl/apps/desktop/internal/widgets"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/format"
)

// sidebar is the window's left column (Pulse, MyGo 云音乐): the traffic
// lights and the sidebar button over its top, the sections with bare
// icons and live readings, and at its foot the job downloading now over
// the connection, which opens Settings. It is w wide as it slides open or closed; its content keeps its
// width meanwhile, clipped, so nothing in it reflows.
//
// Where the window shows its material (vib), the sidebar paints no ground
// of its own, as MyGo 云音乐's: the system's sidebar material, which
// follows the appearance and blurs the desktop behind the window, is the
// ground, and what sits on it fills with neutral washes (Wash, Track)
// that darken or lighten it rather than cover it. Secondary text is Muted,
// not Faint, to read over the material's darkest and lightest.
func (a *App) sidebar(c *ui.Context, k *Tokens, vib bool, w float32) {
	if w < 0.5 {
		return
	}
	ui.Column(c.Key("sidebar")).Width(w).Clip().Children(func() {
		col := ui.Column(c).Width(sidebarWidth).Grow(1).Padding(0, 10, 12, 10).Gap(14).BorderWidth(0, 1, 0, 0).BorderColor(k.Line)
		if !vib || a.Opaque {
			col.Background(k.Ground.Mix(k.Raise, 0.55))
		}
		col.Children(func() {
			// The band of the traffic lights and the sidebar button
			// (sidebarToggle), which drags the window.
			ui.Box(c).Height(controlsBand(c.TitleBar())).Margin(0, -10, -6, -10).DragWindow()
			ui.Column(c).Gap(2).Children(func() {
				a.navItem(c, k, ScreenHome, icHome, "home", locales.NavHome(), "")
				a.navItem(c, k, ScreenQueue, icQueue, "queue", locales.NavQueue(), countText(a.Store.Count(store.TabActive)))
				if a.Store.AppleLibraryOn() {
					a.navItem(c, k, ScreenLibrary, icShelf, "library", locales.NavLibrary(), "")
				}
				a.navItem(c, k, ScreenSettings, icSettings, "settings", locales.NavSettings(), "")
			})
			ui.Spacer(c)
			ui.Column(c).Children(func() {
				a.nowSlot(c, k)
				a.updateSlot(c, k)
				a.serverCard(c, k)
			})
		})
	})
}

// sidebarMods with S open and close the sidebar where no View menu holds
// the key: Ctrl+Shift+S. On macOS the menu's Control-Command-S does.
var sidebarMods = ui.Ctrl | ui.Shift

// controlsBand is the height of the band the window controls sit in, and
// the sidebar button beside them: the title bar's band, or the content
// title bar's height where the controls hide (full screen) or draw none.
func controlsBand(bar ui.TitleBar) float32 {
	if bar.Height > 0 {
		return bar.Height
	}
	return 52
}

// toggleRight is where the sidebar button ends, from the window's left:
// beside the traffic lights, or in from the edge where there are none.
func toggleRight(bar ui.TitleBar) float32 {
	return toggleLeft(bar) + toggleSize
}

func toggleLeft(bar ui.TitleBar) float32 {
	if bar.Left > 0 {
		return bar.Left + 4
	}
	return 12
}

// toggleSize is the sidebar button's side.
const toggleSize = 28

// sidebarToggle is the sidebar button. It floats over the window's top-left
// corner beside the traffic lights, so it stays put while the sidebar
// opens and closes under it, as the system apps' does.
func (a *App) sidebarToggle(c *ui.Context, k *Tokens) {
	bar := c.TitleBar()
	label := locales.SidebarHide()
	if !a.SidebarShown() {
		label = locales.SidebarShow()
	}
	top := (controlsBand(bar) - toggleSize) / 2
	b := ui.ButtonBase(c.Key("sidebar-toggle")).Size(toggleSize, toggleSize).Radius(radiusControl).Center().
		Absolute().Left(toggleLeft(bar)).Top(top).Label(label).Tooltip(label)
	switch {
	case b.Pressed():
		b.Background(k.Track.Mix(k.Fg, 0.08))
	case b.Hovered():
		b.Background(k.Track)
	}
	if b.Clicked() {
		a.ToggleSidebar()
	}
	// With the sidebar closed its button carries the connection's dot,
	// while the connection is not live.
	st := a.serverState(k)
	trouble := !a.SidebarShown() && st.tone != toneOK
	if trouble {
		b.Tooltip(st.host + ": " + st.word)
	}
	b.Cursor(ui.CursorPointer).Children(func() {
		ui.Icon(c, icSidebar).FontSize(18).TextColor(k.Muted)
		if trouble {
			ui.Box(c).Size(7, 7).Radius(radiusFull).Background(st.fg).Border(1.5, k.Ground).Absolute().Top(3).Right(2)
		}
	})
}

// followWidth keeps the window's width, and lets the sidebar close by
// itself as the window narrows past sidebarFits: an opening the user asked
// for in a narrow window lasts until the window is wide again.
func (a *App) followWidth(w float32) {
	a.winW = w
	if w >= sidebarFits {
		a.openNarrow = false
	}
}

// SidebarShown reports whether the sidebar is open: as the user last left
// it, unless the window is too narrow for it and the user has not opened it
// there.
func (a *App) SidebarShown() bool {
	if a.Settings.HideSidebar {
		return false
	}
	return a.winW >= sidebarFits || a.openNarrow
}

// ToggleSidebar opens or closes the sidebar, and keeps the choice for the
// next launch.
func (a *App) ToggleSidebar() {
	if a.SidebarShown() {
		a.Settings.HideSidebar, a.openNarrow = true, false
	} else {
		a.Settings.HideSidebar = false
		a.openNarrow = a.winW < sidebarFits
	}
	a.Act.ApplySettings(a.Settings)
}

func countText(n int) string {
	if n == 0 {
		return ""
	}
	return fmt.Sprint(n)
}

// navItem is a section of the sidebar: its icon bare, as Settings' own
// navigation draws them, and its reading.
func (a *App) navItem(c *ui.Context, k *Tokens, s Screen, ic *ui.SVG, key, name, reading string) {
	on := a.navScreen() == s
	item := ui.ButtonBase(c.Key(key)).Height(30).PaddingX(10).Gap(10).Radius(radiusControl).AlignItems(ui.Center).Justify(ui.Start).Label(name)
	// Under the pointer a row takes the faint wash, selected the stronger
	// one, so the two never look alike.
	rest, hover := ui.Transparent, k.Wash
	if on {
		rest, hover = k.Track, k.Track
	}
	paintSideFill(item, k, rest, hover)
	if item.Clicked() {
		a.Go(s)
	}
	item.Cursor(ui.CursorPointer).Children(func() {
		col := k.Muted
		if on {
			col = k.Fg
		}
		ui.Box(c).Size(22, 22).Center().Children(func() {
			ui.Icon(c, ic).FontSize(14).TextColor(col)
		})
		ui.Text(c, name).FontSize(13).TextColor(k.Fg).Grow(1).SingleLine()
		if reading != "" {
			mono(c, reading, 11).FontWeight(500).TextColor(k.Muted)
		}
	})
}

// connTone is how the connection stands.
type connTone int

const (
	toneOK connTone = iota
	toneWait
	toneBad
)

// serverStatus is what the sidebar's connection card shows: where
// downloads run, whether that place answers, and whether an account must
// log in again; the rest of the accounts' state is left to Settings.
type serverStatus struct {
	icon       *ui.SVG
	host, word string
	tone       connTone
	fg, soft   ui.Color
}

func (a *App) serverState(k *Tokens) serverStatus {
	st := serverStatus{icon: icServer, word: locales.SidebarLive(), tone: toneOK}
	switch a.Settings.Mode {
	case mode.Remote:
		st.host = hostOf(a.Settings.RemoteURL)
	case mode.Standalone:
		st.icon, st.host = icLaptop, locales.SidebarThisComputer()
		if a.Act.Shared() != "" {
			st.word = locales.SidebarShared()
		}
	default:
		st.host, st.word, st.tone = locales.SidebarNotConnected(), locales.SidebarSetUp(), toneBad
	}
	switch {
	case st.tone == toneBad:
	case a.Act.StartErr() != "":
		st.word, st.tone = locales.SidebarDidNotStart(), toneBad
	case a.Act.Starting():
		st.word, st.tone = locales.SidebarStarting(), toneWait
	case a.Store.Conn.Phase == client.Offline:
		st.word, st.tone = locales.SidebarOffline(), toneBad
	case a.Store.Conn.Phase == client.Connecting:
		st.word, st.tone = locales.SidebarConnecting(), toneWait
	case slices.ContainsFunc(a.Store.Server.Accounts, func(acc client.Account) bool { return acc.NeedsLogin }):
		st.word, st.tone = locales.SidebarAccountNeedsLogin(), toneWait
	case a.Store.Server.Health != nil && a.Store.Server.Health.Status != "ok":
		st.word, st.tone = locales.SidebarCheck(), toneWait
	}
	st.fg, st.soft = k.OK, k.OKSoft
	switch st.tone {
	case toneWait:
		st.fg, st.soft = k.Warn, k.WarnSoft
	case toneBad:
		st.fg, st.soft = k.Bad, k.BadSoft
	}
	return st
}

// updateSlot shows a compact card above the connection card when an
// unskipped desktop update is available or installed and waiting for a
// restart. Clicking opens Settings → Updates.
func (a *App) updateSlot(c *ui.Context, k *Tokens) {
	u := a.Updater
	if u == nil || !u.HasPrompt() {
		return
	}
	title, sub := locales.SidebarUpdateAvailable(), ""
	if u.State == updater.PhaseReadyToRestart {
		title = locales.SidebarUpdateReady()
		sub = locales.SidebarRestartForVersion(u.Installed)
	} else if u.Available != nil {
		sub = "v" + u.Available.Version
	}
	card := ui.ButtonBase(c.Key("update-prompt")).Margin(0, 0, 8, 0).Padding(9, 10).Gap(10).Radius(radiusControl).
		AlignItems(ui.Center).Justify(ui.Start).Label(title)
	paintSideFill(card, k, k.AccentSoft, k.Track)
	if card.Clicked() {
		a.GoSettings("updates")
	}
	card.Cursor(ui.CursorPointer).Children(func() {
		ui.Box(c).Size(30, 30).Radius(radiusInner).Background(k.Accent).Center().Children(func() {
			ui.Icon(c, icDown).FontSize(15).TextColor(k.AccentInk)
		})
		ui.Column(c).Grow(1).Shrink(1).MinWidth(0).Gap(2).Children(func() {
			ui.Text(c, title).FontSize(12.5).FontWeight(600).SingleLine().Ellipsis("…")
			if sub != "" {
				metaText(c, sub, 10.5).TextColor(k.Accent).SingleLine().Ellipsis("…")
			}
		})
	})
}

// serverCard says where downloads run and whether that place answers; it
// opens Settings at the connection, and shows selected while Settings is
// up, as the sidebar's way there.
func (a *App) serverCard(c *ui.Context, k *Tokens) {
	st := a.serverState(k)
	card := ui.ButtonBase(c.Key("server")).Padding(9, 10).Gap(10).Radius(radiusControl).AlignItems(ui.Center).Justify(ui.Start).
		Label(locales.SidebarConnectionSettings())
	paintSideFill(card, k, k.Wash, k.Track)
	if card.Clicked() {
		a.GoSettings("connection")
	}
	card.Cursor(ui.CursorPointer).Children(func() {
		ui.Box(c).Size(30, 30).Radius(radiusInner).Background(st.soft).Center().Children(func() {
			ui.Icon(c, st.icon).FontSize(15).TextColor(st.fg)
		})
		ui.Column(c).Grow(1).Shrink(1).MinWidth(0).Gap(2).Children(func() {
			ui.Text(c, st.host).FontSize(12.5).FontWeight(600).SingleLine().Ellipsis("…")
			word := k.Muted
			if st.tone != toneOK {
				word = st.fg
			}
			metaText(c, st.word, 10.5).TextColor(word).SingleLine()
		})
	})
}

func hostOf(u string) string {
	u = strings.TrimSpace(u)
	if i := strings.Index(u, "://"); i >= 0 {
		u = u[i+3:]
	}
	return strings.TrimSuffix(u, "/")
}

// nowHeight is the height of the card of the job downloading now, and
// nowGap the room between it and the connection card under it: its slot
// opens and closes over both, upward into the empty room under the
// sections, so neither the sections nor the connection card move.
const nowHeight, nowGap = 56, 8

// nowSlot holds the small card of the job downloading now, at the
// sidebar's foot (MyGo 云音乐's now-playing card). It opens as a download
// starts and closes after the last one, showing the job it last showed
// while it closes.
func (a *App) nowSlot(c *ui.Context, k *Tokens) {
	j := a.Store.Now()
	if j != nil {
		a.nowShown = j
	}
	open := float32(0)
	if j != nil {
		open = 1
	}
	slot := ui.Column(c.Key("now-slot")).Clip()
	shown := slot.AnimateWith("open", open, sidebarSlide, ui.EaseOut)
	if shown < 0.01 {
		slot.Height((nowHeight + nowGap) * shown)
		if j == nil {
			a.nowShown = nil
		}
		return
	}
	if a.nowShown == nil {
		slot.Height(0)
		return
	}
	slot.Height((nowHeight + nowGap) * shown)
	slot.Opacity(shown).Children(func() { a.nowCard(c, k, a.nowShown) })
}

func (a *App) nowCard(c *ui.Context, k *Tokens, j *store.Job) {
	pal := jobPalette(j, false)
	accent := AccentFor(pal, k)
	card := ui.ButtonBase(c.Key("now")).Height(nowHeight).Padding(8).Gap(10).Radius(radiusControl).AlignItems(ui.Center).Justify(ui.Start).Label(locales.SidebarDownloadingNow())
	paintSideFill(card, k, k.Wash, k.Track)
	a.flySourceCard(card, "now:"+j.ID, radiusControl)
	if card.Clicked() {
		a.openingFrom("now:" + j.ID)
		a.OpenJob(j.ID)
	}
	card.Cursor(ui.CursorPointer).Children(func() {
		cover := widgets.Cover{Image: a.Art.Get(j.ArtworkURL, 80), Placeholder: pal.Bg, Size: 40, Radius: radiusInner, Color: 1}.Show(c)
		a.flySourceCoverShown(cover, "now:"+j.ID, radiusInner)
		ui.Column(c).Grow(1).Shrink(1).MinWidth(0).Gap(2).Children(func() {
			ui.Text(c, j.Name()).FontSize(12).FontWeight(600).Ellipsis("…").SingleLine()
			line := locales.SidebarTracksProgress(j.Done(), j.TotalItems)
			if sp := j.ShownSpeed(c.Now()); sp > 0 {
				line += " · " + format.Rate(sp)
			}
			metaText(c, line, 10.5).TextColor(k.Muted).Margin(0, 0, 4, 0)
			al, resolving := a.jobAlbum(j)
			widgets.AlbumBar{Album: al, Completed: k.OK, Skipped: k.Skip, Failed: k.Bad, Cancelled: k.Muted, Working: accent,
				Live: k.Fg.Alpha(0.32), Track: k.Track, Resolving: resolving, Still: a.scrolling(c), Height: 3}.Show(c, "now-bar")
		})
	})
}

// paintSideFill paints a sidebar row or card's resting, hover, and pressed
// fills in a Draw callback so pointer movement across sidebar items takes
// MyGo's paint-only fast path without rebuilding the whole view.
func paintSideFill(b ui.Element, k *Tokens, rest, hover ui.Color) {
	paintHoverBg(b, rest, hover, k.Track.Mix(k.Fg, 0.08), radiusControl)
}

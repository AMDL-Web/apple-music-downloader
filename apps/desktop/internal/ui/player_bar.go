//go:build !js

package ui

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/listening"
	"amdl/apps/desktop/internal/widgets"
	"amdl/apps/desktop/locales"
)

var (
	icPlayerPlay  = fluent("M4.25 3.64c0-1.17 1.27-1.9 2.28-1.31l10.8 6.36c1 .59 1 2.03 0 2.62l-10.8 6.36c-1.01.59-2.28-.14-2.28-1.31Z")
	icPlayerPause = icon(`<g fill="currentColor" stroke="none"><rect x="3" y="2" width="3.7" height="12" rx="1.1"/><rect x="9.3" y="2" width="3.7" height="12" rx="1.1"/></g>`)
	icPlayerNext  = fluent("M1 5.18q0-1.85 1.55-.92L10 8.95V5.18q0-1.85 1.55-.92l7.56 4.83q1.35.91 0 1.82l-7.56 4.83Q10 16.67 10 14.82v-3.77l-7.45 4.69Q1 16.67 1 14.82Z")
	icPlayerPrev  = fluent("M19 5.18q0-1.85-1.55-.92L10 8.95V5.18q0-1.85-1.55-.92L.89 9.09q-1.35.91 0 1.82l7.56 4.83Q10 16.67 10 14.82v-3.77l7.45 4.69Q19 16.67 19 14.82Z")
	icShuffle     = icon(`<path d="M2 4h1.5c3 0 5 8 8 8H14m-2-2 2 2-2 2M2 12h1.5c1 0 1.7-.8 2.5-2m4-4c.8-1.3 1.5-2 2-2h2m-2-2 2 2-2 2"/>`)
	icRepeat      = icon(`<path d="M2 8V6a2 2 0 0 1 2-2h9m-2-2 2 2-2 2M14 8v2a2 2 0 0 1-2 2H3m2-2-2 2 2 2"/>`)
	icVolume      = icon(`<path d="M2 6h2l4-3v10l-4-3H2zM11 6q1.5 2 0 4m2-6q3 4 0 8"/>`)
	icPlayerStop  = icon(`<rect x="3.5" y="3.5" width="9" height="9" rx="1.5" fill="currentColor"/>`)
	icMuted       = icon(`<path d="M2 6h2l4-3v10l-4-3H2zM11 6l3 4m0-4-3 4"/>`)
)

func (a *App) playerExpanded() bool {
	return a.Player != nil && (a.Player.expanded.Get() || a.Player.present.Get())
}

func (a *App) playerCover(t listening.Track, size float32) {
	widgets.Cover{ArtTemplate: t.Cover, ArtPx: max(76, int(size*2)), HoldArt: a.holdArt, ArtKey: artKey,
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

// The mini player also handles Space within its own subtree: otherwise
// a focused Next or Previous button would consume the window shortcut.
func (p *Playback) space() {
	if !ui.Current().ShortcutRepeated() {
		p.toggle()
	}
}

func (p *Playback) active() bool { return p.Current().ID != "" }

func (p *Playback) expand(tab int) {
	p.tab.Set(tab)
	p.expanded.Set(true)
}

// The player grows up into the spacer. A download already in progress
// and the connection card below it keep their hit targets.
func (a *App) playerSlot() {
	p := a.Player
	if p == nil {
		return
	}
	ui.Show(p.active, func() {
		ui.Column().Key("player-mini").OnShortcut(0, ui.KeySpace, p.space).Style(s.Padding(0, 0, 8, 0), a.fadePresence()).Children(func() {
			card := ui.Column().Style(s.Padding(8, 6, 6, 6), s.Radius(radiusControl), s.Background(adaptiveInk.Wash))
			card.Children(func() {
				ui.Row().Style(s.Align(s.Center), s.PaddingStart(3), s.Gap(2)).Group().Children(func() {
					a.playerIdentity(38)
					playerButton("stop", locales.PlayerStop(), icCross, nil, func() { p.Send("stop", 0) }).
						Style(s.Opacity(0), s.GroupHover(s.Opacity(1)), s.GroupFocusWithin(s.Opacity(1)))
				})
				ui.Row().Style(s.Width(s.Fill)).Children(func() { p.playerSlider(miniTimeline) })
				ui.Row().Style(s.Align(s.Center), s.Justify(s.SpaceBetween), s.Width(s.Fill)).Children(func() {
					p.volumePopover(card)
					p.transport(false, 6)
					playerButton("queue", locales.PlayerQueue(), icQueue, nil, func() { p.expand(1) })
				})
			})
		})
	})
}

// With the sidebar closed, use only the flexible space between Back and
// the page actions. A floating bar would cover the last row of the page.
func (a *App) playerTitleSlot(sidebar, page func() bool) {
	p := a.Player
	if p == nil {
		return
	}
	ui.Show(func() bool { return p.active() && !sidebar() && page() }, func() {
		ui.Row().Key("player-title").OnShortcut(0, ui.KeySpace, p.space).Style(a.fadePresence(), s.Width(296), s.Shrink(1), s.MinWidth(0), s.Gap(8), s.Align(s.Center)).Children(func() {
			a.playerIdentity(32)
			p.transport(false, 2)
		})
	})
}

func (a *App) playerIdentity(size float32) {
	p := a.Player
	ui.ButtonBase().Key("player-expand").Label(locales.PlayerNow()).Tooltip(func() string {
		return p.Current().Title + " · " + p.artistOrError()
	}).Style(s.Grow(1), s.Basis(0), s.MinWidth(0), s.Gap(10), s.Align(s.Center), s.Justify(s.Start), s.Cursor(s.CursorPointer),
		s.Radius(radiusControl), s.Hover(s.Opacity(.8))).OnClick(func() { p.expand(0) }).Children(func() {
		a.miniCover(size)
		ui.Column().Style(s.Grow(1), s.Basis(0), s.MinWidth(0)).Children(func() {
			ui.Text(func() string { return p.Current().Title }).Style(s.Height(20), s.FontSize(13), s.FontWeight(600), s.LineHeight(1.5), s.SingleLine(true), s.Ellipsis("…"))
			ui.Text(p.artistOrError).Style(s.Height(18), s.FontSize(11.5), s.LineHeight(1.5), s.SingleLine(true), s.Ellipsis("…"), s.TextColor(adaptiveInk.Muted),
				s.When(p.failed, s.TextColor(adaptiveInk.Bad)))
		})
	})
}

func (p *Playback) failed() bool { return p.State.Get().Failure != "" }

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

func (p *Playback) playIcon() *ui.SVG {
	if p.playing.Get() {
		return icPlayerPause
	}
	return icPlayerPlay
}

//go:build !js

package ui

import (
	"strings"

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
	icPlayerStop  = icon(`<rect x="3.5" y="3.5" width="9" height="9" rx="1.5" fill="currentColor"/>`)
	icMuted       = icon(`<path d="M2 6h2l4-3v10l-4-3H2zM11 6l3 4m0-4-3 4"/>`)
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

// Now Playing has a separate input layer. Keep the browser (including the
// button that opened it) mounted so Escape restores focus and scroll position.
func (a *App) playerOverlay() {
	p := a.Player
	if p == nil {
		return
	}
	ui.Show(func() bool { return p.active() && a.sig.screen.Get() != ScreenSetup }, func() {
		ui.Shortcut(0, ui.KeySpace, p.space)
		ui.Show(p.expanded.Get, func() { ui.Overlay(a.nowPlaying) })
	})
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
					p.transport(30, 6)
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
			p.transport(30, 2)
		})
	})
}

func (a *App) playerIdentity(size float32) {
	p := a.Player
	ui.ButtonBase().Key("player-expand").Label(locales.PlayerNow()).Tooltip(func() string {
		return p.Current().Title + " · " + p.artistOrError()
	}).Style(s.Grow(1), s.Basis(0), s.MinWidth(0), s.Gap(10), s.Align(s.Center), s.Justify(s.Start), s.Cursor(s.CursorPointer),
		s.Radius(radiusControl), s.Hover(s.Opacity(.8))).OnClick(func() { p.expand(0) }).Children(func() {
		a.currentCover(size)
		ui.Column().Style(s.Grow(1), s.Basis(0), s.MinWidth(0)).Children(func() {
			ui.Text(func() string { return p.Current().Title }).Style(s.Height(20), s.FontSize(13), s.FontWeight(600), s.LineHeight(1.5), s.SingleLine(true), s.Ellipsis("…"))
			ui.Text(p.artistOrError).Style(s.Height(18), s.FontSize(11.5), s.LineHeight(1.5), s.SingleLine(true), s.Ellipsis("…"), s.TextColor(adaptiveInk.Muted),
				s.When(p.failed, s.TextColor(adaptiveInk.Bad)))
		})
	})
}

func (a *App) currentCover(size float32) {
	p := a.Player
	ui.DynamicOn(func() string { return p.Current().Cover }, func(string) {
		a.playerCover(p.current.Peek(), size)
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

func (p *Playback) durationText() string {
	if p.State.Get().Duration == 0 {
		return "–:––"
	}
	return format.Duration(p.State.Get().Duration)
}

func (p *Playback) playIcon() *ui.SVG {
	if p.playing.Get() {
		return icPlayerPause
	}
	return icPlayerPlay
}

func (p *Playback) transport(size, gap float32) {
	large := size > 32
	edge, icon := float32(28), float32(17)
	if large {
		edge, icon = size*.82, size*.45
	}
	ui.Row().Style(s.Align(s.Center), s.Justify(s.Center), s.Gap(gap), s.NoShrink(true)).Children(func() {
		if large {
			playerButton("shuffle", locales.PlayerShuffle(), icShuffle, func() bool { return p.State.Get().Shuffle }, func() {
				p.Send("shuffle", onValue(!p.State.Peek().Shuffle))
			}).Style(s.Scale(edge / 28))
		}
		step := func(key, name string, glyph *ui.SVG, click func()) ui.Element {
			btn := ui.ButtonBase().Key("player-"+key).Style(stMoreBtn, s.Width(edge), s.Height(edge)).Label(name).Tooltip(name).OnClick(click)
			btn.Children(func() { ui.Icon(glyph).Style(s.FontSize(icon), s.TextColor(adaptiveInk.Fg)) })
			return btn
		}
		step("previous", locales.PlayerPrevious(), icPlayerPrev, p.Previous)
		label := func() string {
			if p.playing.Get() {
				return locales.PlayerPause()
			}
			return locales.PlayerPlay()
		}
		toggle := ui.ButtonBase().Key("player-toggle").Label(label).Tooltip(label).KeyShortcuts(0, ui.KeySpace).
			Style(s.Width(size), s.Height(size), s.Radius(size/2), s.Align(s.Center), s.Justify(s.Center),
				s.Cursor(s.CursorPointer), s.Hover(s.Opacity(.78))).OnClick(p.toggle)
		ink := adaptiveInk.Fg
		playSize := float32(20)
		if large {
			toggle.Style(s.Background(adaptiveInk.Fg))
			ink = adaptiveInk.Ground
			playSize = size / 2
		}
		toggle.Children(func() {
			ui.Show(func() bool { return p.State.Get().Loading && p.playing.Get() }, func() {
				ui.Spinner().Style(s.FontSize(playSize), s.TextColor(ink))
			}, func() {
				ui.Icon(p.playIcon).Style(s.FontSize(playSize), s.TextColor(ink))
			})
		})
		end := func() bool { return !p.HasNext() }
		step("next", locales.PlayerNext(), icPlayerNext, func() { p.Send("next", 0) }).Disabled(end).Style(s.When(end, s.Opacity(.3)))
		if large {
			ui.DynamicOn(func() bool { return p.State.Get().Repeat == 1 }, func(one bool) {
				glyph, label := icRepeat, locales.PlayerRepeat()
				if one {
					glyph, label = icRepeatOne, locales.PlayerRepeatOne()
				}
				playerButton("repeat", label, glyph, func() bool { return p.State.Get().Repeat != 0 }, func() {
					p.Send("repeat", float64((p.State.Peek().Repeat+2)%3))
				}).Style(s.Scale(edge / 28))
			})
		}
	})
}

var icRepeatOne = icon(`<path d="M2 8V6a2 2 0 0 1 2-2h9m-2-2 2 2-2 2M14 8v2a2 2 0 0 1-2 2H3m2-2-2 2 2 2M7 7l1-1v4"/>`)

func (a *App) nowPlaying() {
	p := a.Player
	c := ui.Current()
	collapse := func() { p.expanded.Set(false) }
	ui.Column().Key("now-playing").Modal().Role(ui.RoleDialog).Label(locales.PlayerNow()).
		OverlayShortcut(0, ui.KeyEscape, collapse).
		OverlayShortcut(0, ui.KeySpace, p.space).
		Style(s.Position(s.Absolute), s.Top(0), s.Left(0), s.Right(0), s.Bottom(0), s.Background(adaptiveInk.Ground)).Children(func() {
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
		header := func() float32 { return max(58, bar.Get().Height) }
		ui.Row().Style(s.Height(func() s.Length { return s.Px(header()) }),
			s.PaddingStart(func() float32 { return max(26, bar.Get().Left+captionGap) }),
			s.PaddingEnd(func() float32 { return max(26, bar.Get().Right+captionGap) }),
			s.Align(s.Center), s.Gap(10)).DragWindow().Children(func() {
			button(buttonGhost, locales.PlayerCollapse(), icChevron).Key("player-collapse").KeyShortcuts(0, ui.KeyEscape).OnClick(collapse)
			ui.Spacer()
			segmented("player-view", p.tab, []string{locales.PlayerLyrics(), locales.PlayerQueue()}, nil)
			playerButton("stop", locales.PlayerStop(), icPlayerStop, nil, func() { p.Send("stop", 0) })
		})
		const bottom = 32
		margin := func() float32 { w := c.Size().Get().Width; return max(w*.082, (w-1510)/2) }
		width := func() float32 {
			sz := c.Size().Get()
			// Reserve 180 DIP for controls and spacing. Alongside the cover,
			// its top margin and the two scaled text lines need up to 22% more.
			fit := (sz.Height - header() - bottom - 180) / 1.22
			return max(208, min(580, sz.Width*.32, fit))
		}
		ui.Row().Style(s.Grow(1), s.Basis(0), s.MinHeight(0), s.Gap(func() float32 { return min(c.Size().Get().Width*.072, 144) }), s.PaddingStart(margin), s.PaddingEnd(margin), s.PaddingBottom(bottom), s.Align(s.Stretch)).Children(func() {
			ui.Column().Style(s.Width(width), s.Align(s.Center), s.Justify(s.Center), s.MinWidth(0)).Children(func() { a.playingDeck(width) })
			ui.Column().Style(s.Grow(1), s.Basis(0), s.MinWidth(0), s.Justify(s.Center)).Children(func() {
				ui.Show(func() bool { return p.tab.Get() == 1 }, a.playerQueue, a.syncedLyrics)
			})
		})
	})
}

func (a *App) playingDeck(width func() float32) {
	p := a.Player
	ui.DynamicOn(func() int { return int(width()) }, func(n int) {
		size := float32(n)
		ui.Box().Style(s.Width(size), s.Height(size), s.Radius(14), s.Shadow(s.BoxShadow{Y: size * .04, Blur: size * .12, Spread: -8, Color: s.RGBA(0, 0, 0, .24)})).Children(func() {
			a.currentCover(size)
		})
	})
	// Fallback fonts have different natural line metrics. Keep both slots
	// stable so switching scripts never moves the timeline under the pointer.
	titleSize := func() float32 { return max(18, min(29, width()*.058)) }
	artistSize := func() float32 { return max(14, min(20, width()*.04)) }
	line := func(size func() float32) s.Attr {
		return s.Of(s.FontSize(size), s.Height(func() s.Length { return s.Px(size() * 1.55) }),
			s.LineHeight(1.5), s.SingleLine(true), s.Ellipsis("…"))
	}
	ui.Column().Style(s.Width(s.Fill), s.MarginTop(func() float32 { return width() * .05 }), s.Gap(4)).Children(func() {
		ui.Text(func() string { return p.Current().Title }).Style(line(titleSize), s.FontWeight(700))
		ui.Text(p.artistOrError).Style(line(artistSize), s.TextColor(adaptiveInk.Muted), s.When(p.failed, s.TextColor(adaptiveInk.Bad)))
	})
	var elapsed func() string
	ui.Row().Style(s.Width(s.Fill), s.MarginTop(13)).Children(func() { elapsed = p.playerSlider(fullTimeline) })
	ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Height(18)).Children(func() {
		monoFn(elapsed, 12).Style(s.Width(50), s.TextColor(adaptiveInk.Muted))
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
		ui.DynamicOn(func() bool { return ui.Current().Size().Get().Width < 1040 }, func(narrow bool) {
			if narrow {
				p.transport(42, 9)
			} else {
				p.transport(52, 17)
			}
		})
	})
	p.volumeRow()
}

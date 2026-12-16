//go:build !js

package ui

import (
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/locales"
)

var (
	deckWhite   = s.RGB(255, 255, 255)
	deckMuted   = deckWhite.Alpha(.76)
	deckWash    = deckWhite.Alpha(.12)
	deckTouch   = &ui.Transition{Animation: ui.Animation{Duration: 140 * time.Millisecond, Ease: ui.EaseOut}, Colors: true, Pose: true}
	icRepeatOne = icon(`<path d="M2 8V6a2 2 0 0 1 2-2h9m-2-2 2 2-2 2M14 8v2a2 2 0 0 1-2 2H3m2-2-2 2 2 2M7 7l1-1v4"/>`)
	icWords     = icon(`<path d="M4 2.5h8q2 0 2 2V10q0 2-2 2H7l-3.5 2v-2Q2 12 2 10V4.5q0-2 2-2Z"/><path stroke-width="1.8" d="M6.25 6 5.5 8.2M10.5 6l-.75 2.2"/>`)
	icWave      = icon(`<path stroke-width="1.3" d="M1 7v2m2.4-4v6m2.3-8v10M8 6v4m2.3-7v10m2.3-8v6M15 7v2"/>`)
)

const playerPaneStart = .5

type playerPane uint8

const (
	lyricsPane playerPane = iota
	queuePane
	closedPane
)

func (p *Playback) togglePane(next playerPane) {
	if p.pane.Peek() == next {
		next = closedPane
	}
	p.pane.Set(next)
}

// The one-DIP stroke counts towards the three-DIP inset on every edge.
const deckButton = 32
const deckCapsule = deckButton + 6

func glassRow() ui.Element {
	return ui.Row().Style(s.Align(s.Center), s.Height(deckCapsule), s.Radius(deckCapsule/2), s.Padding(2),
		s.Background(deckWash), s.BorderWidth(1), s.BorderColor(deckWhite.Alpha(.14)))
}

func transportKey(key string, size float32, ink s.Color, click func()) ui.Element {
	return ui.ButtonBase().Key("player-"+key).OnClick(click).Style(
		s.Width(size), s.Height(size), s.NoShrink(true), s.Radius(size/2), s.Justify(s.Center), s.Align(s.Center),
		s.Cursor(s.CursorPointer), s.Hover(s.Background(ink.Alpha(.1))), s.Pressed(s.Scale(.87), s.Background(ink.Alpha(.17))), ui.Animate(deckTouch))
}

func deckTool(key, label string, ic *ui.SVG, selected func() bool, click func()) ui.Element {
	b := transportKey(key, deckButton, deckWhite, click).Label(label)
	if selected != nil {
		b.Checked(selected).Style(s.When(selected, s.Background(deckWhite.Alpha(.93))))
	}
	b.Children(func() {
		glyph := ui.Icon(ic).Style(s.FontSize(18), s.TextColor(deckWhite))
		if selected != nil {
			glyph.Style(s.When(selected, s.TextColor(s.Hex("#222636"))))
		}
	})
	return b
}

func (p *Playback) transport(large bool, gap float32) {
	edge, center, skip, main := float32(28), float32(30), float32(17), float32(20)
	ink := adaptiveInk.Fg
	row := ui.Row().Style(s.Justify(s.Center), s.Align(s.Center), s.NoShrink(true), s.Gap(gap))
	if large {
		edge, center, skip, main = 46, 58, 30, 37
		ink = deckWhite
		row.Style(s.Width(s.Fill), s.Justify(s.SpaceBetween))
	}
	key := func(k, label string, ic *ui.SVG, press func()) ui.Element {
		b := transportKey(k, edge, ink, press).Label(label)
		b.Children(func() { ui.Icon(ic).Style(s.FontSize(skip), s.TextColor(ink)) })
		return b
	}
	mode := func(k, label string, ic *ui.SVG, on func() bool, press func()) {
		b := transportKey(k, 36, ink, press).Label(label).Checked(on)
		b.Style(s.Radius(11), s.When(on, s.Background(deckWhite.Alpha(.24))))
		b.Children(func() {
			ui.Icon(ic).Style(s.FontSize(18), s.TextColor(deckMuted), s.When(on, s.TextColor(deckWhite)))
		})
	}
	row.Children(func() {
		if large {
			mode("shuffle", locales.PlayerShuffle(), icShuffle, func() bool { return p.State.Get().Shuffle }, func() { p.Send("shuffle", onValue(!p.State.Peek().Shuffle)) })
		}
		key("previous", locales.PlayerPrevious(), icPlayerPrev, p.Previous)
		label := func() string {
			if p.Playing() {
				return locales.PlayerPause()
			}
			return locales.PlayerPlay()
		}
		b := transportKey("toggle", center, ink, p.toggle).Label(label).KeyShortcuts(0, ui.KeySpace)
		b.Children(func() {
			ui.Show(func() bool { return p.State.Get().Loading && p.Playing() }, func() { ui.Spinner().Style(s.FontSize(main*.82), s.TextColor(ink)) }, func() {
				ui.Icon(p.playIcon).Style(s.FontSize(main), s.TextColor(ink))
			})
		})
		end := func() bool { return !p.HasNext() }
		key("next", locales.PlayerNext(), icPlayerNext, func() { p.Send("next", 0) }).Disabled(end).Style(s.When(end, s.Opacity(.32)))
		if large {
			ui.DynamicOn(func() bool { return p.State.Get().Repeat == 1 }, func(one bool) {
				ic, label := icRepeat, locales.PlayerRepeat()
				if one {
					ic, label = icRepeatOne, locales.PlayerRepeatOne()
				}
				mode("repeat", label, ic, func() bool { return p.State.Get().Repeat != 0 }, func() { p.Send("repeat", float64((p.State.Peek().Repeat+2)%3)) })
			})
		}
	})
}

func (a *App) nowPlaying(travel *ui.Animated) {
	p := a.Player
	c := ui.Current()
	bar := c.TitleBar()
	header := func() float32 { return max(60, bar.Get().Height) }
	collapse := func() { p.expanded.Set(false) }
	root := ui.Column().Key("now-playing").Modal().Role(ui.RoleDialog).Label(locales.PlayerNow()).
		OverlayShortcut(0, ui.KeyEscape, collapse).OverlayShortcut(0, ui.KeySpace, p.space).
		Style(s.Position(s.Absolute), s.Top(0), s.Left(0), s.Right(0), s.Bottom(0), s.TextColor(deckWhite))
	root.Children(func() {
		// Paint behind the controls, using the cover's layout from this frame.
		light := ui.Box().Key("player-light")
		var artwork func() ui.Rect
		var back, mute, volume, lyrics, queue ui.Element
		head := ui.Row().Style(s.Height(func() s.Length { return s.Px(header()) }),
			s.PaddingStart(func() float32 { return max(20, bar.Get().Left+captionGap) }),
			s.PaddingEnd(func() float32 { return max(20, bar.Get().Right+captionGap) }),
			s.Align(s.Center)).DragWindow()
		deckPart(head, travel, .48, -10).Children(func() {
			glassRow().Children(func() {
				back = deckTool("collapse", locales.PlayerCollapse(), icChevron, nil, collapse).KeyShortcuts(0, ui.KeyEscape)
			})
			ui.Spacer()
			glassRow().Style(s.Width(174), s.Padding(0, 10, 0, 4)).Children(func() { mute, volume = p.volumeRow(true) })
		})
		const bottom = 60
		margin := func() float32 { w := c.Size().Get().Width; return max(w*.086, (w-1460)/2) }
		width := func() float32 {
			sz := c.Size().Get()
			return max(240, min(550, sz.Width*.32, (sz.Height-header()-bottom-115)/1.18))
		}
		cover := func() float32 { return min(width()*.94, c.Size().Get().Height-header()-bottom-199) }
		// Keep the pane at full width until it is gone. Rewrapping lyrics
		// on every frame would change their position under the fading text.
		// Move the actual cover slot so collapsing from solo mode still
		// starts from the correct window coordinates.
		fraction := func() float32 {
			if p.pane.Get() == closedPane {
				return 0
			}
			return 1
		}
		split := fraction
		if a.PageMotion && !a.NoMotion {
			split = ui.AnimateTo(fraction, a.tune.slowed(ui.Animation{Duration: 420 * time.Millisecond, Ease: deckEase})).Get
		}
		// Slide both columns together. A stationary panel would draw its
		// last lines on top of the cover as the cover crosses the gutter.
		shift := func() float32 {
			center := (c.Size().Get().Width - width()) / 2
			return (center - margin()) * (1 - split())
		}
		left := func() s.Length { return s.Px(margin() + shift()) }
		right := func() s.Length {
			return s.Px(margin() + width() + min(c.Size().Get().Width*.083, 142))
		}
		ui.Box().Style(s.Grow(1), s.Basis(0), s.MinHeight(0), s.Width(s.Fill)).Children(func() {
			ui.Column().Style(s.Position(s.Absolute), s.Left(left), s.Top(0), s.Bottom(0), s.Width(width), s.Align(s.Center), s.Justify(s.Center)).Children(func() {
				artwork = a.deckCover(cover, travel)
				el := ui.Column().Style(s.Width(s.Fill), s.MarginTop(func() float32 { return min(32, width()*.07) }))
				deckPart(el, travel, .78, 26).Children(func() { p.playingDeck(width) })
			})
			// Retain the outgoing pane through the slide, then unmount it.
			shown := ui.NewSignal(p.pane.Peek())
			ui.Watch(p.pane.Get, func(next, _ playerPane) {
				if next != closedPane {
					shown.Set(next)
				}
			})
			ui.Show(func() bool { return split() > 0 }, func() {
				// Keep travel off the animated content. Otherwise fadePresence
				// retargets every frame and the pane lingers behind the cover.
				flight := func() float32 { return unit((travel.Get() - playerPaneStart) / (1 - playerPaneStart)) }
				pane := ui.Column().Style(s.Position(s.Absolute), s.Left(right), s.Right(func() s.Length { return s.Px(margin()) }), s.Top(0), s.Bottom(0),
					ui.LivePose(func() s.Transform { return s.Transform{X: shift(), Y: (1 - flight()) * 24} }),
					ui.LiveOpacity(func() float32 { return smoothstep(.3, 1, split()) * flight() }))
				pane.Children(func() {
					ui.DynamicOn(shown.Get, func(selected playerPane) {
						content := ui.Column().Style(s.Position(s.Absolute), s.Left(0), s.Right(0), s.Top(0), s.Bottom(0), s.Justify(s.Center), a.fadePresence())
						content.Children(func() {
							if selected == queuePane {
								a.playerQueue()
							} else {
								a.syncedLyrics(travel)
							}
						})
					})
				})
			})
		})
		a.playerBackdrop(light, travel, split, artwork)
		foot := ui.Row().Style(s.Height(bottom), s.PaddingEnd(20), s.Align(s.Center), s.Justify(s.End))
		deckPart(foot, travel, .6, 10).Children(func() {
			glassRow().Style(s.Gap(2)).Children(func() {
				lyrics = deckTool("lyrics", locales.PlayerLyrics(), icWords, func() bool { return p.pane.Get() == lyricsPane }, func() { p.togglePane(lyricsPane) })
				queue = deckTool("queue", locales.PlayerQueue(), icQueue, func() bool { return p.pane.Get() == queuePane }, func() { p.togglePane(queuePane) })
			})
		})
		fade := a.deckEdgeFade(root, back, mute, volume, lyrics, queue)
		head.Style(fade)
		foot.Style(fade)
	})
}

func (p *Playback) playingDeck(width func() float32) {
	titleSize := func() float32 { return max(18, min(28, width()*.057)) }
	artistSize := func() float32 { return max(14, min(20, width()*.041)) }
	line := func(size func() float32) s.Attr {
		return s.Of(s.FontSize(size), s.Height(func() s.Length { return s.Px(size() * 1.55) }), s.LineHeight(1.5), s.SingleLine(true), s.Ellipsis("…"))
	}
	credit := func() string {
		if p.failed() {
			return p.artistOrError()
		}
		t := p.Current()
		if t.Album == "" || t.Artist == "" || t.Album == t.Title {
			return firstNonEmptyStr(t.Artist, t.Album)
		}
		return t.Artist + " — " + t.Album
	}
	title := func() string { return p.Current().Title }
	ui.Text(title).Style(line(titleSize), s.FontWeight(700), s.TextColor(deckWhite))
	ui.Text(credit).Style(line(artistSize), s.TextColor(deckMuted), s.When(p.failed, s.TextColor(s.Hex("#ffe2d9"))))
	var elapsed, remaining func() string
	ui.Row().Style(s.Width(s.Fill), s.MarginTop(12)).Children(func() { _, elapsed, remaining = p.playerSlider(fullTimeline) })
	ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Height(18)).Children(func() {
		monoFn(elapsed, 12).Style(s.Width(58), s.TextColor(deckMuted))
		ui.Spacer()
		ui.Show(func() bool { return p.State.Get().Codec != "" }, func() {
			ui.Row().Style(s.Gap(5), s.Align(s.Center)).Children(func() {
				ui.Icon(icWave).Style(s.FontSize(15), s.TextColor(deckMuted))
				metaTextFn(func() string {
					st := p.State.Get()
					from := locales.PlayerOnline()
					if st.Local {
						from = locales.PlayerLocal()
					}
					return from + " · " + strings.ToUpper(st.Codec)
				}, 12).Style(s.TextColor(deckMuted))
			})
		})
		ui.Spacer()
		monoFn(remaining, 12).Style(s.Width(58), s.TextAlign(s.End), s.TextColor(deckMuted))
	})
	ui.Box().Style(s.MarginTop(12), s.Width(s.Fill)).Children(func() { p.transport(true, 0) })
}

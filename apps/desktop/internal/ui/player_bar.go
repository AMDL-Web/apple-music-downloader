package ui

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/listening"
	"amdl/apps/desktop/internal/widgets"
	"amdl/apps/desktop/locales"
)

// The resting pair has the same 0.46 em spacing as the animated arrows.
// One nonzero fill keeps their overlapping tips at the same opacity.
const skipRightPath = " 5.18q0-1.85 1.55-.92l7.56 4.83q1.35.91 0 1.82l-7.56 4.83q-1.55.93-1.55-.92Z"

var (
	icPlayerPlay  = fluent("M4.25 3.64c0-1.17 1.27-1.9 2.28-1.31l10.8 6.36c1 .59 1 2.03 0 2.62l-10.8 6.36c-1.01.59-2.28-.14-2.28-1.31Z")
	icPlayerPause = icon(`<g fill="currentColor" stroke="none"><rect x="3" y="2" width="3.7" height="12" rx="1.1"/><rect x="9.3" y="2" width="3.7" height="12" rx="1.1"/></g>`)
	icSkipRight   = fluent("M5.4" + skipRightPath)
	icNext        = fluent("M.8" + skipRightPath + "M10" + skipRightPath)
	icSkipLeft    = fluent("M14.6 5.18q0-1.85-1.55-.92L5.49 9.09q-1.35.91 0 1.82l7.56 4.83q1.55.93 1.55-.92Z")
	icShuffleDown = icon(`<path d="M2 4h1.5c3 0 5 8 8 8H14m-2-2 2 2-2 2"/>`)
	icShuffleUp   = icon(`<path d="M2 12h1.5c1 0 1.7-.8 2.5-2m4-4c.8-1.3 1.5-2 2-2h2m-2-2 2 2-2 2"/>`)
	icSpeaker     = icon(`<path d="M2 6h2l4-3v10l-4-3H2z"/>`)
	icWaveNear    = icon(`<path d="M11 6q1.5 2 0 4"/>`)
	icWaveFar     = icon(`<path d="M13 4q3 4 0 8"/>`)
	icMuteMark    = icon(`<path d="M11 6l3 4m0-4-3 4"/>`)
)

func (a *App) playerExpanded() bool {
	return a.Player != nil && (a.Player.expanded.Get() || a.Player.present.Get())
}

func (a *App) playerCover(t listening.Track, size float32) {
	widgets.Cover{ArtTemplate: t.Cover, ArtPx: max(76, int(size*2)), Image: a.Art.Preview(t.Cover), HoldArt: a.holdArt, ArtKey: artKey,
		Placeholder: adaptiveInk.Track, Size: size, Radius: min(size/8, 14), Color: 1, Border: lightCoverBorder()}.Show()
}

const (
	miniButtonSize  = 28
	miniTitleHeight = 20
)

func playerButton(key, label string, glyph *ui.SVG, click func()) ui.Element {
	b := transportKey(key, miniButtonSize, click).Label(label).Style(s.TextColor(adaptiveInk.Muted))
	b.Children(func() {
		ui.Icon(glyph).Style(s.FontSize(16), playerToolHover(glyph))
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

func (p *Playback) active() bool { return p.Current().ID != "" || p.status.Get().Loading }

func miniCard() ui.Element {
	return ui.Column().Style(s.Radius(radiusControl), s.Background(adaptiveInk.Wash))
}

// The player grows up into the spacer. A download already in progress
// and the connection card below it keep their hit targets.
func (a *App) playerSlot(gap ui.Element) {
	p := a.Player
	if p == nil {
		return
	}
	ui.Show(p.active, func() {
		ui.Column().Key("player-mini").OnShortcut(0, ui.KeySpace, p.space).Style(s.Padding(0, 0, 8, 0), a.fadePresence()).Children(func() {
			card := miniCard().Style(s.Padding(8, 6, 6, 6))
			card.Children(func() {
				ui.Show(func() bool { return p.Current().IsVideo }, func() {
					mini := ui.ButtonBase().Key("player-mini-video").Label(locales.PlayerNow()).OnClick(func() {
						p.expanded.Set(true)
					}).Style(
						s.Width(s.Fill), s.AspectRatio(p.videoAspect), s.MaxHeight(220), s.MarginBottom(6),
						s.Radius(radiusControl-2), s.Overflow(s.Clip),
						s.Background(func() s.Color {
							if p.VideoFloating.Get() {
								return s.Hex("#0B0D12")
							}
							return adaptiveInk.Wash
						}), s.BorderWidth(1), s.BorderColor(lightCoverBorder()),
						s.Cursor(s.CursorPointer),
						s.Align(s.Center), s.Justify(s.Center),
						s.When(p.present.Get, s.Opacity(0)),
					)
					p.videoOrigin = mini
					ui.OnCleanup(func() {
						if p.videoOrigin == mini {
							p.videoOrigin = ui.Element{}
						}
					})
					mini.Children(func() {
						ui.Show(func() bool { return !p.present.Get() && !p.VideoFloating.Get() }, func() {
							ui.DynamicOn(p.mainVideo, func(vp *ui.VideoPlayer) {
								if vp != nil {
									ui.Video(vp).Fit(ui.Cover).Style(s.Width(s.Fill), s.Height(s.Fill))
								} else {
									ui.Show(func() bool { return p.status.Get().Loading && p.status.Get().Failure == "" }, func() {
										ui.Spinner().Style(s.FontSize(18), s.TextColor(adaptiveInk.Muted))
									})
								}
							})
						})
					})
				})
				ui.Row().Style(s.Align(s.Start), s.PaddingStart(3), s.Gap(2)).Group().Children(func() {
					a.playerIdentity(38, true)
					// Center the full close target on the title line, above Queue.
					playerButton("stop", locales.PlayerStop(), icCross, func() { p.Send("stop", 0) }).
						Style(s.MarginTop((miniTitleHeight-miniButtonSize)/2), s.Opacity(0), s.GroupHover(s.Opacity(1)), s.FocusVisible(s.Opacity(1)))
				})
				ui.Row().Style(s.Width(s.Fill)).Children(func() { p.playerSlider(miniTimeline) })
				ui.Row().Style(s.Align(s.Center), s.Justify(s.SpaceBetween), s.Width(s.Fill)).Children(func() {
					a.miniControls(card, gap)
				})
			})
		})
	})
}

// Both tools share one layer anchored to the card so switching tools doesn't
// dismiss the first click or change the expanded player's selected pane.
func (a *App) miniControls(card, gap ui.Element) {
	p := a.Player
	open, queue := ui.NewSignal(false), ui.NewSignal(false)
	toggle := func(showQueue bool) func() {
		return func() {
			if open.Peek() && queue.Peek() == showQueue {
				open.Set(false)
				return
			}
			queue.Set(showQueue)
			open.Set(true)
		}
	}
	transportKey("speaker", miniButtonSize, toggle(false)).Label(locales.PlayerVolume()).
		Style(s.TextColor(adaptiveInk.Muted), s.When(func() bool { return open.Get() && !queue.Get() }, s.TextColor(adaptiveInk.Accent))).
		Children(func() { p.volumeIcon(16) })
	p.transport(false, 6)
	playerButton("queue", locales.PlayerQueue(), icQueue, toggle(true)).
		Style(s.When(func() bool { return open.Get() && queue.Get() }, s.TextColor(adaptiveInk.Accent)))
	ui.Watch(p.expanded.Get, func(expanded, _ bool) {
		if expanded {
			open.Set(false)
		}
	})
	const offset, volumePad = 6, 7
	space := gap.Size()
	ui.PopoverBase(card, open, func(panel ui.Element) {
		// Only back the wash with solid sidebar paint when the tool would
		// otherwise show navigation text through it on a short window.
		ctx := ui.Current()
		panel.Style(s.Radius(radiusControl), s.Background(func() s.Color {
			height := float32(miniButtonSize + 2*volumePad)
			if queue.Get() {
				height = p.miniQueueHeight()
			}
			if space.Get().Height >= height+offset {
				return s.Transparent
			}
			bg := ctx.Theme().Resolve(adaptiveInk.SidebarBg)
			bg.A = 255
			return bg
		}))
		ui.Show(queue.Get, a.miniQueue, func() {
			miniCard().Style(s.Padding(volumePad, 6)).Children(func() {
				p.volumeRow(false)
			})
		})
	}, ui.Placement{Side: ui.SideTop, Offset: offset, MatchWidth: true})
}

const (
	titlePlayerMaxW   = float32(296)
	titlePlayerHeight = float32(38)
	titlePlayerGap    = float32(10)
)

// titleAlbumChromeVisible reports whether the album title-bar controls (Back
// and page actions) are still visible and need clearance from the centered
// title-bar mini player.
func (a *App) titleAlbumChromeVisible() bool {
	_ = a.sig.fly.Get()
	if a.sig.screen.Get() == ScreenAlbum {
		return true
	}
	f := &a.fly
	if !f.moving {
		return false
	}
	if f.growing() {
		return a.lateShown() > 0
	}
	return f.q > f.partsFrom()
}

// With the sidebar closed, anchor the mini player to the window's top strip
// (sibling of sidebarToggle, outside growSurface) centered in the window so
// entering or leaving Album pages never jumps it sideways, and only yielding
// smoothly when narrow windows would otherwise collide with Back or actions.
func (a *App) playerTitleSlot(sidebar func() bool, tc *titleClearance) {
	p := a.Player
	if p == nil {
		return
	}
	c := ui.Current()
	bar := c.TitleBar()
	winSize := c.Size()

	type slotTarget struct {
		winW float32
		x, w float32
	}
	target := ui.NewMemo(func() slotTarget {
		winW := winSize.Get().Width
		if winW <= 0 {
			return slotTarget{}
		}
		tb := bar.Get()
		left := toggleRight(tb) + titlePlayerGap
		rightPad := float32(18)
		if tb.Right > 0 {
			rightPad = tb.Right + captionGap
		}
		right := max(left, winW-rightPad)
		if tc != nil && a.titleAlbumChromeVisible() {
			if lw := tc.leftW.Get(); lw > 0 {
				left += lw + titlePlayerGap
			}
			if rw := tc.rightW.Get(); rw > 0 {
				right = max(left, right-rw-titlePlayerGap)
			}
		}
		avail := max(0, right-left)
		w := min(titlePlayerMaxW, avail)
		x := (winW - w) / 2
		if x < left {
			x = left
		}
		if x+w > right {
			x = max(left, right-w)
		}
		return slotTarget{winW: winW, x: x, w: w}
	})

	ui.Box().Key("player-title-band").Style(
		s.Position(s.Absolute),
		s.Top(0), s.Left(0), s.Right(0),
		s.Height(func() s.Length { return s.Px(max(52, bar.Get().Height)) }),
	).PassThrough(true).Children(func() {
		ui.Show(func() bool { return p.active() && !sidebar() }, func() {
			init := ui.Untrack(target.Get)
			animX := ui.NewAnimated(init.x, ui.Animation{})
			animW := ui.NewAnimated(init.w, ui.Animation{})
			ui.Watch(target.Get, func(next, prev slotTarget) {
				if next.winW <= 0 {
					return
				}
				if prev.winW <= 0 || prev.winW != next.winW || !a.PageMotion || a.NoMotion || c.Preferences().ReduceMotion {
					animX.Jump(next.x)
					animW.Jump(next.w)
					return
				}
				if next.x == prev.x && next.w == prev.w {
					return
				}
				anim := a.tune.slowed(ui.Animation{Duration: revealOutDuration, Ease: revealEase})
				animX.Animate(next.x, anim)
				animW.Animate(next.w, anim)
			})
			ui.Row().Key("player-title").OnShortcut(0, ui.KeySpace, p.space).Style(
				s.Position(s.Absolute),
				s.Top(func() s.Length { return s.Px((max(52, bar.Get().Height) - titlePlayerHeight) / 2) }),
				s.Left(func() s.Length { return s.Px(snapAnimatedHeight(c, animX.Get(), target.Get().x)) }),
				s.Width(func() s.Length { return s.Px(snapAnimatedHeight(c, animW.Get(), target.Get().w)) }),
				s.Height(titlePlayerHeight),
				s.Overflow(s.Clip),
				s.Gap(8), s.Align(s.Center),
				a.playerTitleFade(),
			).Children(func() {
				a.playerIdentity(32, false)
				p.transport(false, 2)
			})
		})
	})
}

func (a *App) playerIdentity(size float32, hideCoverForVideo bool) {
	p := a.Player
	ui.ButtonBase().Key("player-expand").Label(locales.PlayerNow()).Description(func() string {
		return p.Current().Title + " · " + p.artistOrError()
	}).Style(s.Grow(1), s.Basis(0), s.MinWidth(0), s.Gap(10), s.Align(s.Center), s.Justify(s.Start), s.Cursor(s.CursorPointer),
		s.Radius(radiusControl), s.Hover(s.Opacity(.8))).OnClick(func() { p.expanded.Set(true) }).Children(func() {
		ui.Show(func() bool { return !hideCoverForVideo || !p.Current().IsVideo }, func() {
			a.miniCover(size)
		})
		ui.Column().Style(s.Grow(1), s.Basis(0), s.MinWidth(0)).Children(func() {
			ui.Text(func() string { return p.Current().Title }).Style(s.Height(miniTitleHeight), s.FontSize(13), s.FontWeight(600), s.LineHeight(1.5), s.SingleLine(true), s.Ellipsis("…"))
			ui.Text(p.artistOrError).Style(s.Height(18), s.FontSize(11.5), s.LineHeight(1.5), s.SingleLine(true), s.Ellipsis("…"), s.TextColor(adaptiveInk.Muted),
				s.When(p.slow, s.TextColor(adaptiveInk.Warn)),
				s.When(p.failed, s.TextColor(adaptiveInk.Bad)))
		})
	})
}

func (p *Playback) failed() bool { return p.status.Get().Failure != "" }

func (p *Playback) artistOrError() string {
	switch p.status.Get().Failure {
	case "quality":
		return locales.PlayerUnavailable()
	case "account":
		return locales.PlayerAccount()
	case "":
		if p.slow() {
			return locales.PlayerSlowConnection()
		}
		return p.Current().Artist
	default:
		return locales.PlayerFailed()
	}
}

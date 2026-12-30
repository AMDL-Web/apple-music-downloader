package ui

import (
	"fmt"
	"strconv"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/ui/textmorph"
	uitheme "amdl/apps/desktop/internal/ui/theme"
	"amdl/apps/desktop/internal/ui/uikit"
	"amdl/apps/desktop/locales"
)

func replayFrostedCircle(key, label string, size float32, onClick func(), disabled func() bool, body func()) ui.Element {
	b := ui.ButtonBase().Key(key).Label(label).Tooltip(label).Style(
		s.Width(size), s.Height(size), s.Radius(radiusFull),
		s.Align(s.Center), s.Justify(s.Center),
		s.Background(replayWhite.Alpha(0.12)),
		s.BorderWidth(1), s.BorderColor(replayWhite.Alpha(0.20)),
		s.Hover(s.Background(replayWhite.Alpha(0.22))),
		s.Pressed(s.Background(replayWhite.Alpha(0.28))),
		s.Disabled(s.Opacity(0.32)),
		uikit.StPointerCursor,
	).OnClick(onClick)
	if disabled != nil {
		b.Disabled(disabled)
	}
	b.Children(body)
	return b
}

func replayFrostedPill(key, label string, ic *ui.SVG, onClick func(), rooms ...string) ui.Element {
	b := ui.ButtonBase().Key(key).Label(label).Style(
		s.Height(replayBottomBarHeight), s.Padding(0, 16), s.Gap(7), s.Radius(radiusFull),
		s.Align(s.Center), s.Justify(s.Center),
		s.Background(replayWhite.Alpha(0.12)),
		s.BorderWidth(1), s.BorderColor(replayWhite.Alpha(0.20)),
		s.Hover(s.Background(replayWhite.Alpha(0.22))),
		s.Pressed(s.Background(replayWhite.Alpha(0.28))),
		uikit.StPointerCursor,
	).OnClick(onClick)
	b.Children(func() {
		if ic != nil {
			ui.Icon(ic).Style(s.FontSize(14), s.TextColor(replayWhite), s.NoShrink(true))
		}
		font := s.Of(s.FontSize(13), s.FontWeight(600), s.SingleLine(true))
		text := ui.Text(label).Style(font, s.TextColor(replayWhite))
		if len(rooms) > 0 {
			c := ui.Current()
			text.Style(s.TextAlign(s.Center), s.MinWidth(func() float32 {
				_ = c.Locale()
				w := c.ShapeText(label, font, 0).Width
				for _, room := range rooms {
					w = max(w, c.ShapeText(room, font, 0).Width)
				}
				return w
			}))
		}
	})
	return b
}

func (a *App) replayHighlightsBottomBar() {
	isMusical := func(sl replayHighlightSlide) bool { return !sl.Silent }
	isInner := func(sl replayHighlightSlide) bool { return sl.Kind != slideCover && sl.Kind != slideOutro }

	ui.Row().Key("replay-highlights-bottom-bar").Style(
		s.Width(s.Fill),
		s.Height(replayBottomBarHeight),
		s.Align(s.Center),
		s.Justify(s.SpaceBetween),
		s.Gap(12),
	).Children(func() {
		// Keep the audio controls on the left, even if an exclusive
		// playback notice is displayed next to them.
		ui.Row().Style(s.Align(s.Center), s.Gap(10), s.Shrink(1), s.MinWidth(0)).Children(func() {
			ui.Show(func() bool {
				mounted, _ := a.replayControlPresence(isMusical)
				return mounted
			}, func() {
				ui.Row().Style(
					s.Align(s.Center), s.Gap(10), s.Shrink(1), s.MinWidth(0),
					ui.LiveOpacity(func() float32 {
						_, op := a.replayControlPresence(isMusical)
						return op
					}),
				).Children(func() {
					muteLabel := func() string {
						a.watchReplayRevs()
						if a.replay.highlightsMuted {
							return locales.ReplayReelUnmute()
						}
						return locales.ReplayReelMute()
					}
					b := ui.ButtonBase().Key("replay-highlights-mute").Label(muteLabel).Tooltip(muteLabel).Style(
						s.Width(40), s.Height(40), s.Radius(radiusFull), s.NoShrink(true),
						s.Align(s.Center), s.Justify(s.Center),
						s.Background(replayWhite.Alpha(0.12)),
						s.BorderWidth(1), s.BorderColor(replayWhite.Alpha(0.20)),
						s.Hover(s.Background(replayWhite.Alpha(0.22))),
						s.Pressed(s.Background(replayWhite.Alpha(0.28))),
						uikit.StPointerCursor,
					).OnClick(func() {
						_, sls, idx := a.activeHighlightSlide()
						if idx >= 0 && idx < len(sls) && !sls[idx].Silent {
							a.toggleReplayHighlightsMute()
						}
					})
					b.Children(func() {
						ui.Box().Style(s.Width(17), s.Height(17)).Children(func() {
							layer := s.Of(s.Position(s.Absolute), s.Left(0), s.Top(0), s.FontSize(17), s.TextColor(replayWhite))
							ui.Icon(uitheme.IcSpeaker).Style(layer)
							ui.Show(func() bool {
								a.watchReplayRevs()
								return a.replay.highlightsMuted
							}, func() {
								ui.Icon(uitheme.IcMuteMark).Style(layer)
							}, func() {
								ui.Icon(uitheme.IcWaveNear).Style(layer)
								ui.Icon(uitheme.IcWaveFar).Style(layer)
							})
						})
					})

					ui.Show(func() bool {
						a.watchReplayRevs()
						return a.replay.highlightsExcl
					}, func() {
						ui.Box().Key("replay-highlights-excl-notice").Style(
							s.Shrink(1), s.MinWidth(0),
							s.Radius(radiusFull),
							s.Background(s.RGBA(18, 20, 28, 0.78)),
							s.BorderWidth(1), s.BorderColor(replayWhite.Alpha(0.16)),
						).Children(func() {
							ui.Row().Style(s.Height(34), s.Padding(0, 12), s.Gap(7), s.Align(s.Center)).Children(func() {
								ui.Box().Style(s.Width(6), s.Height(6), s.Radius(radiusFull), s.NoShrink(true), s.Background(s.Hex("#f3b75e")))
								ui.Text(locales.ReplayPreviewExclusiveNotice).Style(
									s.FontSize(12), s.FontWeight(500), s.TextColor(replayWhite.Alpha(0.92)),
									s.SingleLine(true), s.Ellipsis("…"), s.Shrink(1), s.MinWidth(0),
								)
							})
						})
					})
				})
			})
		})

		// Each control keeps its own lifetime. Share stays fixed at the
		// trailing edge when full playback is unavailable on the next page.
		ui.Row().Style(s.Align(s.Center), s.Gap(10), s.NoShrink(true)).Children(func() {
			action := func(match func(replayHighlightSlide) bool, key, label string, icon *ui.SVG, run func(replayHighlightSlide)) {
				ui.Show(func() bool {
					mounted, _ := a.replayControlPresence(match)
					return mounted
				}, func() {
					leaving := func() bool {
						_, sls, i := a.activeHighlightSlide()
						return !a.replay.highlightsOpen || len(sls) == 0 || !match(sls[i])
					}
					replayFrostedPill(key, label, icon, func() {
						_, sls, i := a.activeHighlightSlide()
						if len(sls) > 0 && match(sls[i]) {
							run(sls[i])
						}
					}).IgnoreInput(leaving).AccessHidden(leaving).Style(ui.LiveOpacity(func() float32 {
						_, opacity := a.replayControlPresence(match)
						return opacity
					}))
				})
			}
			action(func(sl replayHighlightSlide) bool {
				return isInner(sl) && isMusical(sl) && a.canPlayReplayTrack(sl.Track)
			}, "replay-highlights-play-full", locales.ReplayActionPlayFull(), icPlayerPlay, func(sl replayHighlightSlide) {
				p, _, _ := a.activeHighlightSlide()
				a.playReplayFullTrack(p, sl.Track)
			})
			action(isInner, "replay-highlights-share", locales.ReplayShare(), icUpload, func(sl replayHighlightSlide) {
				p, _, _ := a.activeHighlightSlide()
				a.requestReplayHighlightShare(p, sl)
			})
		})
	})
}

func (a *App) renderReplayHighlightLoading(periodID string) {
	ui.Column().Style(
		s.Width(s.Fill), s.Height(s.Fill), s.Padding(32),
		s.Align(s.Center), s.Justify(s.Center), s.Gap(12),
	).Children(func() {
		ui.Spinner().Style(s.FontSize(24), s.TextColor(replayWhite))
		year := parseReplayPeriodYear(periodID)
		title := locales.ReplayTitle()
		if year > 0 {
			title = fmt.Sprintf("%s %d", title, year)
		}
		ui.Text(title).Style(displayStyleFor(title, 24), s.TextColor(replayWhite))
	})
}

// The hit areas never change height. Only the illuminated marker moves;
// the next/previous buttons and the counter keep the same screen positions.
func (a *App) replayHighlightsFloatingChrome(winSize ui.Reader[ui.Size]) {
	ui.Row().Style(s.Position(s.Absolute), s.Top(24), s.Right(28), s.Align(s.Center)).Children(func() {
		replayFrostedCircle("replay-highlights-close", locales.ActionClose(), 40, func() { a.closeReplayHighlights(true) }, nil, func() { ui.Icon(icCross).Style(s.FontSize(15), s.TextColor(replayWhite)) })
	})
	ui.Row().Style(s.Position(s.Absolute), s.Top(24), s.Left(28), s.Height(40), s.Align(s.Center), s.Gap(9)).Children(func() {
		ui.Icon(icReplay).Style(s.FontSize(16), s.TextColor(replayWhite.Alpha(.82)))
		ui.Text(func() string {
			_, slides, i := a.activeHighlightSlide()
			if len(slides) == 0 {
				return locales.ReplayTitle()
			}
			return fmt.Sprintf("%02d   /   %02d", i+1, len(slides))
		}).Style(s.FontWeight(650), s.FontSize(14), s.FontFeatures("tnum"), s.TextColor(replayWhite.Alpha(.8)), s.SingleLine(true))
	})
	ui.Column().Key("replay-highlights-nav").Style(s.Position(s.Absolute), s.Right(28), s.Top(72), s.Bottom(72), s.Width(40),
		s.Align(s.Center), s.Justify(s.Center), s.Gap(12)).Children(func() {
		replayFrostedCircle("replay-highlights-prev", locales.ReplayReelPrevSlide(), 36, func() {
			a.stepReplayHighlightSlide(-1)
		}, func() bool { _, _, idx := a.activeHighlightSlide(); return idx <= 0 }, func() {
			ui.Icon(icChevron).Style(s.Rotate(180), s.FontSize(14), s.TextColor(replayWhite))
		})
		ui.DynamicOn(func() int { _, sls, _ := a.activeHighlightSlide(); return len(sls) }, func(count int) {
			if count == 0 {
				return
			}
			height := func() float32 { return min(26, max(12, (winSize.Get().Height-256)/float32(count))) }
			ui.Column().Style(s.Align(s.Center), s.NoShrink(true)).Children(func() {
				for i := 0; i < count; i++ {
					ui.ButtonBase().Key("replay-dot-"+strconv.Itoa(i)).Label(fmt.Sprintf("%d / %d", i+1, count)).Style(
						s.Width(36), s.Height(func() s.Length { return s.Px(height()) }), s.Align(s.Center), s.Justify(s.Center), uikit.StPointerCursor,
					).OnClick(func() {
						_, sls, _ := a.activeHighlightSlide()
						if !a.replay.shareOpen && a.replay.highlightsOpen {
							a.goToReplayHighlightSlide(sls, i)
						}
					}).Children(func() {
						ui.Box().Style(s.Width(6), s.Height(6), s.Radius(radiusFull), s.Background(replayWhite.Alpha(.36)))
					})
				}
				// Keep a constant marker length, including for jumps to distant chapters.
				ui.Box().PassThrough(true).Style(s.Position(s.Absolute), s.Top(0), s.Left(15), s.Width(6),
					s.Height(func() s.Length { return s.Px(height() * .72) }), s.Radius(radiusFull), s.Background(replayWhite),
					ui.LivePose(func() s.Transform {
						_, _, i := a.activeHighlightSlide()
						t := textmorph.Smoothstep(.04, .84, a.replay.slideAnim.Get())
						pos := textmorph.Lerp(float32(a.replay.slideFrom), float32(i), t)
						return s.Transform{Y: height() * (pos + .14)}
					}))
			})
		})
		replayFrostedCircle("replay-highlights-next", locales.ReplayReelNextSlide(), 36, func() {
			a.stepReplayHighlightSlide(1)
		}, func() bool { _, sls, i := a.activeHighlightSlide(); return i >= len(sls)-1 }, func() { ui.Icon(icChevron).Style(s.FontSize(14), s.TextColor(replayWhite)) })
	})
}

package ui

import (
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/locales"
)

var icPiP = icon(`<rect x="1.8" y="3" width="12.4" height="10" rx="1.6"/><rect x="7.8" y="7.4" width="5.2" height="4.2" rx="0.8" fill="currentColor" stroke="none"/>`)

func videoQualityBadgeLabel(q string) string {
	switch strings.ToLower(strings.TrimSpace(q)) {
	case "1080p":
		return "1080p"
	case "720p", "hdmv":
		return "720p"
	case "480p":
		return "480p"
	case "sd", "sdmv":
		return "SD"
	case "local":
		return locales.PlayerLocal()
	case "preview":
		return locales.PlayerPreview()
	default:
		if q != "" {
			return strings.ToUpper(q)
		}
		return "MV"
	}
}

func (a *App) videoDeckContent(root ui.Element, travel *ui.Animated, header func() float32, collapse func()) {
	p := a.Player
	c := ui.Current()
	bar := c.TitleBar()
	qualityOpen := ui.NewSignal(false)

	var back, mute, volume, pipBtn, qualityBtn, queueBtn ui.Element

	// Dark cinema backdrop softly tinted from the MV artwork.
	ui.Box().Key("player-video-bg").Style(
		s.Position(s.Absolute), s.Top(0), s.Left(0), s.Right(0), s.Bottom(0),
		s.Background(s.Hex("#08090D")),
	)

	// Right-side queue drawer reveal (only queuePane applies to MVs).
	queueOpen := func() bool { return p.pane.Get() == queuePane }
	split := a.deckReveal(queueOpen, 360*time.Millisecond, ui.CubicBezier(.32, 0, .28, 1))

	// Main video stage + optional right queue drawer.
	ui.Box().Key("player-video-body").Style(
		s.Position(s.Absolute), s.Top(0), s.Left(0), s.Right(0), s.Bottom(0),
	).Children(func() {
		drawerW := func() float32 {
			w := c.Size().Get().Width
			return min(360, max(280, w*0.28))
		}
		stageRight := func() s.Length { return s.Px(drawerW() * split()) }

		// Full-bleed video canvas preserving original aspect ratio (never cropped).
		ui.ButtonBase().Key("player-video-surface").Label(func() string {
			if p.Playing() {
				return locales.PlayerPause()
			}
			return locales.PlayerPlay()
		}).OnClick(func() {
			qualityOpen.Set(false)
			p.toggle()
		}).Style(
			s.Position(s.Absolute), s.Top(0), s.Left(0), s.Right(stageRight), s.Bottom(0),
			s.Align(s.Center), s.Justify(s.Center), s.Cursor(s.CursorPointer),
			s.Overflow(s.Clip),
		).Children(func() {
			ui.DynamicOn(func() *ui.VideoPlayer { return p.Video.Get() }, func(vp *ui.VideoPlayer) {
				if vp != nil {
					ui.Video(vp).Fit(ui.Contain).Style(s.Width(s.Fill), s.Height(s.Fill))
				}
			})
			// Loading/buffering overlay until the first frame is ready.
			ui.Show(func() bool {
				vp := p.Video.Get()
				st := p.State.Get()
				return st.Failure == "" && (vp == nil || !vp.Ready() || st.Loading)
			}, func() {
				ui.Box().Style(
					s.Position(s.Absolute), s.Top(0), s.Left(0), s.Right(0), s.Bottom(0),
					s.Align(s.Center), s.Justify(s.Center),
				).PassThrough(true).Children(func() {
					ui.Box().Style(
						s.Width(56), s.Height(56), s.Radius(28),
						s.Background(s.Hex("#08090D").Alpha(0.68)),
						s.Align(s.Center), s.Justify(s.Center),
					).Children(func() {
						ui.Spinner().Style(s.FontSize(26), s.TextColor(deckWhite))
					})
				})
			})
		})

		// Sliding right queue drawer when toggled open.
		ui.Show(func() bool { return split() > 0.005 }, func() {
			ui.Column().Key("player-video-queue").Style(
				s.Position(s.Absolute), s.Top(func() s.Length { return s.Px(header() + 8) }),
				s.Right(0), s.Bottom(132),
				s.Width(func() s.Length { return s.Px(drawerW()) }),
				s.Padding(0, 20, 0, 12),
				ui.LivePose(func() s.Transform { return s.Transform{X: (1 - split()) * drawerW()} }),
				ui.LiveOpacity(func() float32 { return smoothstep(0.15, 1, split()) }),
			).Children(a.playerQueue)
		})
	})

	// Floating top glass bar (collapse, quality badge/menu, PiP, volume).
	head := ui.Row().Key("player-video-head").Style(
		s.Position(s.Absolute), s.Top(0), s.Left(0), s.Right(0),
		s.Height(func() s.Length { return s.Px(header()) }),
		s.PaddingStart(func() float32 { return max(20, bar.Get().Left+captionGap) }),
		s.PaddingEnd(func() float32 { return max(20, bar.Get().Right+captionGap) }),
		s.Align(s.Center), s.Gap(8),
	).DragWindow()
	deckPart(head, travel, .48, -10).Children(func() {
		glassRow().Children(func() {
			back = deckTool("collapse", locales.PlayerCollapse(), icChevron, nil, collapse).KeyShortcuts(0, ui.KeyEscape)
		})
		ui.Spacer()

		// Video quality pill / selector.
		ui.Show(func() bool {
			return p.VideoQuality.Get() != "" || len(p.VideoQualities.Get()) > 0
		}, func() {
			glassRow().Style(s.Padding(0, 4, 0, 4)).Children(func() {
				qualityBtn = ui.ButtonBase().Key("player-video-quality").Label(locales.PlayerVideoQuality()).OnClick(func() {
					tiers := p.VideoQualities.Peek()
					if len(tiers) <= 1 {
						return
					}
					qualityOpen.Set(!qualityOpen.Peek())
				}).Style(
					s.Height(deckButton), s.Padding(0, 10, 0, 10), s.Radius(deckButton/2),
					s.Align(s.Center), s.Justify(s.Center), s.Cursor(s.CursorPointer),
					s.Hover(s.Background(deckWash)), ui.Animate(deckTouch),
				).Children(func() {
					ui.Text(func() string {
						return videoQualityBadgeLabel(p.VideoQuality.Get())
					}).Style(s.FontSize(12), s.FontWeight(600), s.TextColor(deckWhite), s.SingleLine(true))
				})
			})
		})

		// Picture-in-Picture button when native video player is ready.
		ui.Show(func() bool { return p.Video.Get() != nil }, func() {
			glassRow().Children(func() {
				pipActive := func() bool {
					vp := p.Video.Get()
					return vp != nil && vp.IsPictureInPictureActive().Get()
				}
				pipBtn = deckTool("pip", locales.PlayerPiP(), icPiP, pipActive, func() {
					if vp := p.Video.Peek(); vp != nil {
						vp.TogglePictureInPicture()
					}
				})
			})
		})

		glassRow().Style(s.Width(174), s.Padding(0, 10, 0, 4)).Children(func() {
			mute, volume = p.volumeRow(true)
		})
	})

	// Inline quality tier popover anchored under top-right controls.
	ui.Show(func() bool { return qualityOpen.Get() && len(p.VideoQualities.Get()) > 1 }, func() {
		ui.Column().Key("player-video-quality-menu").Style(
			s.Position(s.Absolute),
			s.Top(func() s.Length { return s.Px(header() + 4) }),
			s.Right(216),
			s.Padding(6), s.Gap(2), s.Radius(12),
			s.Background(s.Hex("#141720").Alpha(0.94)),
			s.BorderWidth(1), s.BorderColor(deckWhite.Alpha(0.14)),
		).Children(func() {
			ui.DynamicOn(func() string { return strings.Join(p.VideoQualities.Get(), ",") }, func(joined string) {
				if joined == "" {
					return
				}
				for _, tier := range strings.Split(joined, ",") {
					t := tier
					selected := func() bool { return strings.EqualFold(p.VideoQuality.Get(), t) }
					ui.ButtonBase().Key("video-tier-"+t).Label(videoQualityBadgeLabel(t)).OnClick(func() {
						qualityOpen.Set(false)
						if p.SwitchVideoQuality != nil && !selected() {
							p.SwitchVideoQuality(t)
						}
					}).Style(
						s.Height(30), s.Padding(0, 12, 0, 12), s.Radius(8),
						s.Align(s.Center), s.Justify(s.Start), s.Cursor(s.CursorPointer),
						s.Hover(s.Background(deckWash)),
						s.When(selected, s.Background(deckWhite.Alpha(0.18))),
					).Children(func() {
						ui.Text(videoQualityBadgeLabel(t)).Style(
							s.FontSize(12.5), s.FontWeight(600), s.TextColor(deckWhite), s.SingleLine(true),
						)
					})
				}
			})
		})
	})

	// Floating bottom transport deck.
	foot := ui.Column().Key("player-video-foot").Style(
		s.Position(s.Absolute), s.Left(0), s.Right(0), s.Bottom(0),
		s.Padding(18, 28, 20, 28), s.Gap(8),
		s.Background(s.Hex("#08090D").Alpha(0.74)),
	)
	deckPart(foot, travel, .6, 12).Children(func() {
		// Title + Artist on left, Queue button on right.
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(12)).Children(func() {
			ui.Column().Style(s.Grow(1), s.Basis(0), s.MinWidth(0)).Children(func() {
				ui.Text(func() string { return p.Current().Title }).Style(
					s.FontSize(17), s.FontWeight(700), s.Height(24), s.LineHeight(1.4),
					s.SingleLine(true), s.Ellipsis("…"), s.TextColor(deckWhite),
				)
				a.playerCredits(s.Of(s.FontSize(13), s.Height(20), s.LineHeight(1.4), s.SingleLine(true), s.Ellipsis("…")))
			})
			glassRow().Style(s.Gap(2)).Children(func() {
				queueBtn = deckTool("queue", locales.PlayerQueue(), icQueue, queueOpen, func() { p.togglePane(queuePane) })
			})
		})

		// Full-width seek slider + elapsed/remaining timestamps.
		var elapsed, remaining func() string
		ui.Row().Style(s.Width(s.Fill)).Children(func() { _, elapsed, remaining = p.playerSlider(fullTimeline) })
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Height(18)).Children(func() {
			clock := s.Of(s.Grow(1), s.Basis(0), s.MinWidth(0), s.SingleLine(true), s.TextColor(deckMuted))
			monoFn(elapsed, 12).Style(clock)
			monoFn(remaining, 12).Style(clock, s.TextAlign(s.End))
		})

		// Centered transport controls.
		ui.Row().Style(s.Width(s.Fill), s.Justify(s.Center)).Children(func() {
			ui.Box().Style(s.Width(320)).Children(func() { p.transport(true, 0) })
		})
	})

	// Auto-fade top/bottom chrome while watching video (stay visible when loading, paused, hovered, or menu open).
	keepChrome := func() bool {
		return qualityOpen.Get() || queueOpen() || !p.Playing() || p.State.Get().Loading
	}
	fade := a.deckEdgeFade(root, keepChrome, back, mute, volume, pipBtn, qualityBtn, queueBtn)
	head.Style(fade)
	foot.Style(fade)
}

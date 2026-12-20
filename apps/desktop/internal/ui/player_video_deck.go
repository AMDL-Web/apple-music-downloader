package ui

import (
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/locales"
	"amdl/internal/playerrpc"
)

var (
	icPiP            = icon(`<rect x="1.8" y="3" width="12.4" height="10" rx="1.6"/><rect x="7.8" y="7.4" width="5.2" height="4.2" rx="0.8" fill="currentColor" stroke="none"/>`)
	icFullscreen     = icon(`<path d="M2.5 6V3.5a1 1 0 0 1 1-1H6M10 2.5h2.5a1 1 0 0 1 1 1V6M13.5 10v2.5a1 1 0 0 1-1 1H10M6 13.5H3.5a1 1 0 0 1-1-1V10"/>`)
	icFullscreenExit = icon(`<path d="M6 2.5V5a1 1 0 0 1-1 1H2.5M10 2.5V5a1 1 0 0 0 1 1h2.5M13.5 10H11a1 1 0 0 0-1 1v2.5M2.5 10H5a1 1 0 0 1 1 1v2.5"/>`)
)

func videoQualityBadgeLabel(q string) string {
	switch strings.ToLower(strings.TrimSpace(q)) {
	case "1080p":
		return "1080p"
	case "720p", "hdmv":
		return "720p"
	case "480p", "sd", "sdmv":
		return "480p"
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

func videoStreamTriggerLabel(quality, streamID string, streams []playerrpc.VideoStreamOption) (string, bool) {
	if streamID != "" {
		for _, opt := range streams {
			if opt.ID == streamID {
				q := strings.ToLower(strings.TrimSpace(opt.Quality))
				gold := q == "2160p" || q == "4k"
				switch opt.Protocol {
				case "local":
					return locales.PlayerLocal(), false
				case "classic":
					if opt.Quality != "" {
						return "Classic " + videoQualityBadgeLabel(opt.Quality), false
					}
					return "Classic", false
				case "hls":
					if opt.Height > 0 {
						return "HLS " + videoQualityBadgeLabel(opt.Quality), gold
					}
					return "HLS", gold
				}
			}
		}
	}
	q := strings.ToLower(strings.TrimSpace(quality))
	return videoQualityBadgeLabel(quality), q == "2160p" || q == "4k"
}

func videoStreamsKey(streams []playerrpc.VideoStreamOption) string {
	if len(streams) == 0 {
		return ""
	}
	var b strings.Builder
	for i, opt := range streams {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(opt.ID)
		b.WriteByte('\t')
		b.WriteString(opt.Label)
	}
	return b.String()
}

func (p *Playback) videoAspect() float32 {
	if vp := p.Video.Get(); vp != nil {
		if w, h := vp.Size(); w > 0 && h > 0 {
			return float32(w) / float32(h)
		}
	}
	return 16.0 / 9
}

func (p *Playback) FloatingVideo() {
	ui.Shortcut(0, ui.KeySpace, p.space)
	ui.Shortcut(0, ui.KeyEscape, p.ToggleVideoWindow)
	root := ui.Box().Style(s.Width(s.Fill), s.Height(s.Fill), s.Align(s.Center), s.Justify(s.Center)).Group()
	root.Children(func() {
		ui.Box().DragWindow().Style(s.Position(s.Absolute), s.Left(0), s.Right(0), s.Top(0), s.Bottom(0)).Children(func() {
			ui.DynamicOn(p.Video.Get, func(vp *ui.VideoPlayer) {
				if vp != nil {
					ui.Video(vp).Fit(ui.Contain).Style(s.Width(s.Fill), s.Height(s.Fill)).PassThrough(true)
				}
			})
		})
		// Keep contrast over bright frames even when the pointer moves from
		// the drag surface onto the button. The cinema tools use a pale wash.
		control := func(b ui.Element) ui.Element {
			return b.Style(s.Background(s.Hex("#10121A").Alpha(.8)), s.Opacity(0),
				s.GroupHover(s.Opacity(1)), s.GroupFocusWithin(s.Opacity(1)),
				s.Hover(s.Opacity(1), s.Background(s.Hex("#282B35").Alpha(.95))),
				s.Pressed(s.Opacity(1), s.Scale(.94)), s.Cursor(s.CursorPointer),
				s.Align(s.Center), s.Justify(s.Center), ui.Animate(deckTouch))
		}
		closeBtn := control(ui.ButtonBase().Key("player-floating-close").Label(locales.ActionClose()).OnClick(p.ToggleVideoWindow)).Group()
		closeBtn.Style(s.Position(s.Absolute), s.Top(6), s.Left(6), s.Width(36), s.Height(36), s.Radius(18)).
			Children(func() { ui.Icon(icCross).Style(s.FontSize(18), s.TextColor(deckWhite), playerToolHover(icCross)) })
		play := ui.ButtonBase().Label(func() string {
			if p.Playing() {
				return locales.PlayerPause()
			}
			return locales.PlayerPlay()
		}).OnClick(p.toggle).Group().Style(s.Width(42), s.Height(42), s.Radius(21))
		control(play)
		play.Children(func() { p.transportIcon(20, deckWhite) })
	})
}

func (a *App) videoDeckContent(root ui.Element, travel *ui.Animated, header func() float32, collapse func()) {
	p := a.Player
	c := ui.Current()
	bar := c.TitleBar()
	qualityOpen := ui.NewSignal(false)
	videoOwnedFS := ui.NewSignal(false)
	var lastFSToggle time.Time

	toggleFullscreen := func() {
		if p.ToggleFullscreen == nil {
			return
		}
		now := c.Now()
		if !lastFSToggle.IsZero() && now.Sub(lastFSToggle) < 250*time.Millisecond {
			return
		}
		lastFSToggle = now
		entering := p.Fullscreen == nil || !p.Fullscreen.Peek()
		videoOwnedFS.Set(entering)
		p.ToggleFullscreen()
	}
	exitOrCollapse := func() {
		if videoOwnedFS.Peek() && p.Fullscreen != nil && p.Fullscreen.Peek() && p.ToggleFullscreen != nil {
			videoOwnedFS.Set(false)
			p.ToggleFullscreen()
			return
		}
		collapse()
	}
	root.OverlayShortcut(0, ui.KeyF, toggleFullscreen).OverlayShortcut(0, ui.KeyEscape, exitOrCollapse)

	var back, capsule, mute, volume, sliderEl, queueBtn, pipBtn, fsBtn ui.Element

	// Pure dark cinema canvas behind the video frame.
	ui.Box().Key("player-video-bg").Style(
		s.Position(s.Absolute), s.Top(0), s.Left(0), s.Right(0), s.Bottom(0),
		s.Background(s.Hex("#08090D")),
		ui.LiveOpacity(func() float32 { return unit(travel.Get() / deckOpaqueAt) }),
	)

	// Right-side queue drawer reveal (only queuePane applies to MVs).
	queueOpen := func() bool { return p.pane.Get() == queuePane }
	split := a.deckReveal(queueOpen, 360*time.Millisecond, ui.CubicBezier(.32, 0, .28, 1))
	drawerW := func() float32 {
		w := c.Size().Get().Width
		return min(360, max(280, w*0.28))
	}
	stageW := func() float32 {
		return max(320, c.Size().Get().Width-drawerW()*split())
	}
	stageRight := func() s.Length { return s.Px(drawerW() * split()) }
	// Move one live surface all the way back to its slot. With the sidebar
	// hidden, use the title player's cover or fade into the page instead.
	ui.Watch(func() bool { return travel.Get() > 0 }, func(on, _ bool) { p.present.Set(on) })
	ui.OnCleanup(func() { p.present.Set(false) })
	origin := func() ui.Rect {
		if p.videoOrigin.Valid() {
			return p.videoOrigin.Bounds()
		}
		if p.origin.Valid() {
			return p.origin.Bounds()
		}
		return ui.Rect{}
	}
	stage := func() ui.Rect {
		size := c.Size().Get()
		to := ui.Rect{W: size.Width - drawerW()*split(), H: size.Height}
		k := travel.Get()
		if k >= 1 {
			return to
		}
		from := origin()
		if from.W <= 0 || from.H <= 0 {
			return to
		}
		return ui.Rect{X: from.X * (1 - k), Y: from.Y * (1 - k), W: lerp(from.W, to.W, k), H: lerp(from.H, to.H, k)}
	}
	capsuleWidth := func() float32 {
		w := stageW()
		return min(680, max(320, w-24))
	}
	sideZoneWidth := func() float32 {
		cw := capsuleWidth()
		if cw < 520 {
			return 116
		}
		if cw < 600 {
			return 146
		}
		return 172
	}

	// Main video stage + optional right queue drawer.
	ui.Box().Key("player-video-body").Style(
		s.Position(s.Absolute), s.Top(0), s.Left(0), s.Right(0), s.Bottom(0),
	).Children(func() {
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
			s.Position(s.Absolute),
			s.Left(func() s.Length { return s.Px(stage().X) }), s.Top(func() s.Length { return s.Px(stage().Y) }),
			s.Width(func() s.Length { return s.Px(stage().W) }), s.Height(func() s.Length { return s.Px(stage().H) }),
			s.Radius(func() float32 { return (radiusControl - 2) * (1 - travel.Get()) }),
			ui.LiveOpacity(func() float32 {
				k := travel.Get()
				if k == 0 || !p.videoOrigin.Valid() {
					return unit(k / deckOpaqueAt)
				}
				return 1
			}),
			s.Align(s.Center), s.Justify(s.Center), s.Cursor(s.CursorPointer),
			s.Overflow(s.Clip),
		).Children(func() {
			ui.DynamicOn(p.mainVideo, func(vp *ui.VideoPlayer) {
				if vp != nil {
					ui.Video(vp).Fit(ui.Contain).Style(s.Width(s.Fill), s.Height(s.Fill))
				}
			})
			// Loading/buffering overlay until the first frame is ready.
			ui.Show(func() bool {
				vp := p.Video.Get()
				st := p.State.Get()
				return !p.VideoFloating.Get() && st.Failure == "" && (vp == nil || !vp.Ready() || st.Loading)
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
				s.Right(0), s.Bottom(24),
				s.Width(func() s.Length { return s.Px(drawerW()) }),
				s.Padding(0, 20, 0, 12),
				ui.LivePose(func() s.Transform { return s.Transform{X: (1 - split()) * drawerW()} }),
				ui.LiveOpacity(func() float32 { return smoothstep(0.15, 1, split()) * travel.Get() }),
			).Children(a.playerQueue)
		})
	})

	// Top-left floating bar: collapse button + frosted title/artist capsule.
	head := ui.Row().Key("player-video-head").Style(
		s.Position(s.Absolute), s.Top(0), s.Left(0), s.Right(0),
		s.Height(func() s.Length { return s.Px(header()) }),
		s.PaddingStart(func() float32 { return max(20, bar.Get().Left+captionGap) }),
		s.PaddingEnd(func() float32 { return max(20, bar.Get().Right+captionGap) }),
		s.Align(s.Center), s.Gap(10),
	).DragWindow()
	deckPart(head, travel, .48, -10).Children(func() {
		glassRow().Style(
			s.Background(s.Hex("#10121A").Alpha(0.72)),
			s.Shadow(s.BoxShadow{X: 0, Y: 6, Blur: 18, Spread: -4, Color: s.RGBA(0, 0, 0, 0.42)}),
		).Children(func() {
			back = deckTool("collapse", locales.PlayerCollapse(), icChevron, nil, exitOrCollapse)
		})

		// Title & artist pill anchored cleanly in the top-left corner.
		ui.Row().Key("player-video-title-pill").Style(
			s.Height(deckCapsule), s.Radius(deckCapsule/2), s.Padding(0, 14, 0, 14),
			s.Align(s.Center), s.Gap(6), s.Overflow(s.Clip),
			s.MaxWidth(func() s.Length { return s.Px(min(540, max(180, c.Size().Get().Width-160))) }),
			s.Background(s.Hex("#10121A").Alpha(0.72)),
			s.BorderWidth(1), s.BorderColor(deckWhite.Alpha(0.14)),
			s.Shadow(s.BoxShadow{X: 0, Y: 6, Blur: 18, Spread: -4, Color: s.RGBA(0, 0, 0, 0.42)}),
		).Children(func() {
			ui.Text(func() string { return p.Current().Title }).Style(
				s.FontSize(13.5), s.FontWeight(600), s.TextColor(deckWhite),
				s.SingleLine(true), s.Ellipsis("…"), s.Shrink(1), s.MinWidth(0),
			)
			ui.Show(func() bool { return p.Current().Artist != "" && !p.failed() }, func() {
				ui.Text("·").Style(s.FontSize(12.5), s.TextColor(deckWhite.Alpha(0.45)), s.NoShrink(true))
				ui.Text(func() string { return p.Current().Artist }).Style(
					s.FontSize(12.5), s.TextColor(deckMuted),
					s.SingleLine(true), s.Ellipsis("…"), s.MaxWidth(s.Percent(42)), s.MinWidth(0),
				)
			})
			ui.Show(func() bool { return p.failed() }, func() {
				ui.Text("·").Style(s.FontSize(12.5), s.TextColor(deckWhite.Alpha(0.45)), s.NoShrink(true))
				ui.Text(p.artistOrError).Style(
					s.FontSize(12.5), s.TextColor(s.Hex("#ffe2d9")),
					s.SingleLine(true), s.Ellipsis("…"), s.MinWidth(0),
				)
			})
		})
	})

	// Floating bottom glass capsule (centered over the video stage, never a full-width slab).
	foot := ui.Row().Key("player-video-foot").Style(
		s.Position(s.Absolute), s.Left(0), s.Right(stageRight), s.Bottom(22),
		s.Justify(s.Center), s.Align(s.End),
	).PassThrough(true)
	deckPart(foot, travel, .6, 14).Children(func() {
		capsule = ui.Column().Key("player-video-capsule").Style(
			s.Width(func() s.Length { return s.Px(capsuleWidth()) }),
			s.Padding(10, 18, 10, 18), s.Gap(6), s.Radius(22),
			s.Background(s.Hex("#10121A").Alpha(0.80)),
			s.BorderWidth(1), s.BorderColor(deckWhite.Alpha(0.14)),
			s.Shadow(s.BoxShadow{X: 0, Y: 14, Blur: 36, Spread: -6, Color: s.RGBA(0, 0, 0, 0.52)}),
		).Children(func() {
			// Row 1: elapsed timestamp + sleek scrub bar + remaining timestamp.
			var elapsed, remaining func() string
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(10), s.Height(20)).Children(func() {
				// Placeholder box for elapsed text resolved right below after slider creation.
				var leftClock, rightClock ui.Element
				leftClock = ui.Box().Style(s.Width(42), s.NoShrink(true))
				ui.Box().Style(s.Grow(1), s.Basis(0), s.MinWidth(0)).Children(func() {
					sliderEl, elapsed, remaining = p.playerSlider(fullTimeline)
				})
				rightClock = ui.Box().Style(s.Width(46), s.NoShrink(true))
				leftClock.Children(func() {
					monoFn(elapsed, 11.5).Style(s.Width(s.Fill), s.SingleLine(true), s.TextColor(deckMuted))
				})
				rightClock.Children(func() {
					monoFn(remaining, 11.5).Style(s.Width(s.Fill), s.SingleLine(true), s.TextAlign(s.End), s.TextColor(deckMuted))
				})
			})

			// Row 2: symmetric 3-zone controls so Play/Pause sits dead-center.
			ui.Row().Style(s.Width(s.Fill), s.Height(38), s.Align(s.Center), s.Gap(8)).Children(func() {
				// Left zone: volume mute + slider.
				ui.Row().Style(s.Width(func() s.Length { return s.Px(sideZoneWidth()) }), s.NoShrink(true), s.Align(s.Center)).Children(func() {
					mute, volume = p.volumeRow(true)
				})

				// Center zone: compact transport controls.
				ui.Row().Style(s.Grow(1), s.Basis(0), s.Align(s.Center), s.Justify(s.Center), s.Gap(4)).Children(func() {
					p.videoCapsuleTransport()
				})

				// Right zone: quality pill, queue, PiP, fullscreen.
				ui.Row().Style(s.Width(func() s.Length { return s.Px(sideZoneWidth()) }), s.NoShrink(true), s.Align(s.Center), s.Justify(s.End), s.Gap(2)).Children(func() {
					ui.Show(func() bool {
						return p.VideoQuality.Get() != "" || p.VideoStreamID.Get() != "" || len(p.VideoStreams.Get()) > 0 || len(p.VideoQualities.Get()) > 0
					}, func() {
						type qualityTag struct {
							label string
							gold  bool
						}
						ui.ButtonBase().Key("player-video-quality").Label(locales.PlayerVideoQuality()).OnClick(func() {
							p.VideoSwitchFailed.Set(false)
							if !qualityOpen.Peek() && p.LoadVideoChoices != nil {
								p.LoadVideoChoices()
							}
							qualityOpen.Set(!qualityOpen.Peek())
						}).Style(
							s.MinWidth(44), s.Height(26), s.Padding(0, 6, 0, 6), s.Radius(8),
							s.Align(s.Center), s.Justify(s.Center), s.Cursor(s.CursorPointer),
							s.Hover(s.Background(deckWhite.Alpha(0.10))),
							s.When(qualityOpen.Get, s.Background(deckWhite.Alpha(0.16))),
							s.Pressed(s.Scale(.97)),
							ui.Animate(deckTouch),
						).Children(func() {
							ui.DynamicOn(func() qualityTag {
								lbl, gold := videoStreamTriggerLabel(p.VideoQuality.Get(), p.VideoStreamID.Get(), p.VideoStreams.Get())
								return qualityTag{label: lbl, gold: gold}
							}, func(qt qualityTag) {
								ui.Box().Style(s.When(p.VideoSwitching.Get, s.Opacity(.48))).Children(func() {
									if !qt.gold {
										tagText(qt.label, deckMuted)
										return
									}
									tagText(qt.label, s.Hex("#efc579"))
									tagText(qt.label, s.Hex("#fff4d1")).AccessHidden(true).PassThrough(true).
										Style(s.Position(s.Absolute), s.Left(0), s.Top(0)).
										Mask(ui.Mask{Image: ui.LinearGradient{Angle: 90, Stops: []ui.GradientStop{
											{At: 0, Color: s.Transparent}, {At: .55, Color: deckWhite}, {At: 1, Color: s.Transparent},
										}}})
								})
							})
						})
					})

					queueBtn = deckTool("queue", locales.PlayerQueue(), icQueue, queueOpen, func() {
						qualityOpen.Set(false)
						p.togglePane(queuePane)
					})

					if p.ToggleVideoWindow != nil {
						pipDisabled := func() bool {
							vp := p.Video.Get()
							return vp == nil || !vp.Ready()
						}
						pipBtn = deckTool("pip", locales.PlayerPiP(), icPiP, p.VideoFloating.Get, func() {
							qualityOpen.Set(false)
							p.ToggleVideoWindow()
						}).Disabled(pipDisabled).Style(s.When(pipDisabled, s.Opacity(.35)))
					}

					fsActive := func() bool { return p.Fullscreen != nil && p.Fullscreen.Get() }
					fsLabel := func() string {
						if fsActive() {
							return locales.PlayerExitFullscreen()
						}
						return locales.PlayerFullscreen()
					}
					fsBtn = transportTarget(ui.ButtonBase().Key("player-fullscreen").Label(fsLabel).Checked(fsActive).OnClick(toggleFullscreen), deckButton)
					fsBtn.Children(func() {
						ui.Icon(func() *ui.SVG {
							if fsActive() {
								return icFullscreenExit
							}
							return icFullscreen
						}).Style(s.FontSize(17), s.TextColor(deckWhite), transportHover())
					})
				})
			})
		})
	})

	// Upward stream/quality popover anchored above the floating capsule's button.
	ui.Show(func() bool {
		return qualityOpen.Get() && (len(p.VideoStreams.Get()) > 0 || len(p.VideoQualities.Get()) > 0)
	}, func() {
		hasRaw := func() bool { return len(p.VideoStreams.Get()) > 0 }
		ui.Column().Key("player-video-quality-menu").Style(
			s.Position(s.Absolute),
			s.Bottom(112),
			s.Right(func() s.Length {
				dw := drawerW() * split()
				stageW := c.Size().Get().Width - dw
				capW := capsuleWidth()
				if hasRaw() {
					return s.Px(dw + max(24, (stageW-capW)/2) + 24)
				}
				return s.Px(dw + max(24, (stageW-capW)/2) + 114)
			}),
			s.MinWidth(func() s.Length {
				if hasRaw() {
					return s.Px(380)
				}
				return s.Px(114)
			}),
			s.MaxWidth(640),
			s.MaxHeight(360),
			s.Padding(6), s.Gap(2), s.Radius(12),
			s.Background(s.Hex("#141720").Alpha(0.95)),
			s.BorderWidth(1), s.BorderColor(deckWhite.Alpha(0.14)),
			s.Shadow(s.BoxShadow{X: 0, Y: 10, Blur: 28, Spread: -4, Color: s.RGBA(0, 0, 0, 0.52)}),
		).Children(func() {
			ui.Show(hasRaw, func() {
				ui.ScrollView().Style(s.Width(s.Fill), s.MaxHeight(320)).Children(func() {
					ui.Column().Style(s.Width(s.Fill), s.Gap(2)).Children(func() {
						ui.DynamicOn(func() string { return videoStreamsKey(p.VideoStreams.Get()) }, func(sig string) {
							if sig == "" {
								return
							}
							streams := p.VideoStreams.Peek()
							for _, opt := range streams {
								item := opt
								selected := func() bool {
									cur := p.VideoStreamID.Get()
									if cur != "" {
										return cur == item.ID
									}
									return strings.EqualFold(p.VideoQuality.Get(), item.Quality)
								}
								ui.ButtonBase().Key("video-stream-"+item.ID).Label(item.Label).OnClick(func() {
									qualityOpen.Set(false)
									if p.SwitchVideoQuality != nil && (!selected() || p.VideoSwitching.Peek()) {
										p.SwitchVideoQuality(item.ID)
									}
								}).Style(
									s.Width(s.Fill), s.Height(28), s.Padding(0, 10, 0, 10), s.Radius(7),
									s.Align(s.Center), s.Justify(s.Start), s.Cursor(s.CursorPointer),
									s.Hover(s.Background(deckWash)),
									s.When(selected, s.Background(deckWhite.Alpha(0.18))),
								).Children(func() {
									ui.Text(item.Label).TooltipTruncated().Style(
										s.Font(MonoFont), s.FontSize(11.5), s.FontFeatures("tnum"),
										s.TextColor(deckWhite), s.SingleLine(true), s.Ellipsis("…"),
										s.Grow(1), s.Shrink(1), s.MinWidth(0),
									)
								})
							}
						})
					})
				})
				ui.Show(p.VideoChoicesLoading.Get, func() {
					ui.Row().Style(s.Height(26), s.Align(s.Center), s.Padding(0, 10), s.Gap(6)).Children(func() {
						ui.Text(locales.PlayerOnline()).Style(s.FontSize(11.5), s.TextColor(deckMuted))
						ui.Spinner().Style(s.FontSize(11.5), s.TextColor(deckMuted))
					})
				})
			}, func() {
				ui.DynamicOn(func() string { return strings.Join(p.VideoQualities.Get(), ",") }, func(joined string) {
					if joined == "" {
						return
					}
					tiers := strings.Split(joined, ",")
					for i, tier := range tiers {
						if i == 1 && tiers[0] == "local" {
							ui.Text(locales.PlayerOnline()).Style(s.Padding(4, 12), s.FontSize(11), s.TextColor(deckMuted))
						}
						t := tier
						selected := func() bool { return strings.EqualFold(p.VideoQuality.Get(), t) }
						ui.ButtonBase().Key("video-tier-"+t).Label(videoQualityBadgeLabel(t)).OnClick(func() {
							qualityOpen.Set(false)
							if p.SwitchVideoQuality != nil && (!selected() || p.VideoSwitching.Peek()) {
								p.SwitchVideoQuality(t)
							}
						}).Style(
							s.Width(s.Fill), s.Height(30), s.Padding(0, 12, 0, 12), s.Radius(8),
							s.Align(s.Center), s.Justify(s.Start), s.Cursor(s.CursorPointer),
							s.Hover(s.Background(deckWash)),
							s.When(selected, s.Background(deckWhite.Alpha(0.18))),
						).Children(func() {
							ui.Text(videoQualityBadgeLabel(t)).Style(
								s.FontSize(12.5), s.FontWeight(600), s.TextColor(deckWhite), s.SingleLine(true),
							)
						})
					}
					if joined == "local" {
						ui.Row().Style(s.Height(30), s.Align(s.Center), s.Padding(0, 12), s.Gap(6)).Children(func() {
							ui.Show(p.VideoChoicesLoading.Get, func() {
								ui.Text(locales.PlayerOnline()).Style(s.FontSize(12), s.TextColor(deckMuted))
								ui.Spinner().Style(s.FontSize(12), s.TextColor(deckMuted))
							}, func() {
								ui.Text(locales.PlayerVideoUnavailable()).Style(s.FontSize(12), s.TextColor(deckMuted))
							})
						})
					}
				})
			})
		})
	})

	ui.Show(p.VideoSwitchFailed.Get, func() {
		ui.OnCleanup(c.After(3*time.Second, func() { p.VideoSwitchFailed.Set(false) }))
		ui.Row().Style(s.Position(s.Absolute), s.Left(0), s.Right(stageRight), s.Bottom(116), s.Justify(s.Center)).PassThrough(true).Children(func() {
			ui.Text(locales.PlayerVideoUnavailable()).Style(s.Padding(6, 12), s.FontSize(12), s.TextColor(deckWhite),
				s.Background(s.Hex("#10121A").Alpha(.85)), s.Radius(12))
		})
	})

	// Auto-fade top-left header and bottom floating capsule while playing.
	keepChrome := func() bool {
		return qualityOpen.Get() || queueOpen() || p.VideoSwitching.Get() || !p.Playing() || p.State.Get().Loading
	}
	controls := []ui.Element{back, capsule, mute, volume, sliderEl, queueBtn, fsBtn}
	if pipBtn.Valid() {
		controls = append(controls, pipBtn)
	}
	fade := a.deckEdgeFade(root, keepChrome, controls...)
	head.Style(fade)
	foot.Style(fade)
}

func (p *Playback) videoCapsuleTransport() {
	p.shuffleKey()
	p.skipKey("previous", locales.PlayerPrevious(), 34, 19, deckWhite, -1, p.Previous)
	playLabel := func() string {
		if p.Playing() {
			return locales.PlayerPause()
		}
		return locales.PlayerPlay()
	}
	playBtn := transportKey("toggle", 40, p.toggle).Label(playLabel).KeyShortcuts(0, ui.KeySpace)
	playBtn.Children(func() {
		p.transportIcon(22, deckWhite)
	})
	p.skipKey("next", locales.PlayerNext(), 34, 19, deckWhite, 1, func() { p.Send("next", 0) })
	p.repeatKey()
}

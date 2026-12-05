package ui

import (
	"fmt"
	"math"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/player"
	"amdl/apps/desktop/internal/widgets"
	"amdl/apps/desktop/locales"
)

// nowPlayingLayer renders the fullscreen Now Playing overlay (cover + transport
// + synced lyrics + Up Next queue) over the entire main window when open.
func (a *App) nowPlayingLayer(c *ui.Context, k *Tokens) {
	if !a.PlaybackOn() {
		a.pb.nowPlaying = false
		return
	}
	pl := a.Player
	tr := pl.Current()
	open := a.pb.nowPlaying && tr != nil
	target := float32(0)
	if open {
		target = 1
	}
	layer := ui.Box(c.Key("now-playing-layer")).Absolute().Top(0).Left(0).Right(0).Bottom(0)
	var t float32
	if !a.PageMotion || c.Preferences().ReduceMotion {
		t = target
	} else {
		t = layer.AnimateTo("open", target, ui.Animation{Duration: 220 * time.Millisecond, Ease: ui.EaseOut})
	}
	a.pb.npT = t
	if t <= 0.005 && !open {
		layer.Invisible()
		a.pb.queueAt = -1
		return
	}
	if !open {
		layer.PassThrough()
	}
	w, h := c.Size()
	if t < 1 {
		layer.Opacity(t).Translate(0, (1-t)*28)
	}
	layer.Children(func() {
		a.nowPlayingView(c, k, tr, w, h)
	})
}

func (a *App) nowPlayingView(c *ui.Context, k *Tokens, tr *player.Track, w, h float32) {
	pl := a.Player
	a.tickPlayback(c)
	white := ui.RGB(255, 255, 255)
	bg := ui.Hex("#0c0d14")
	var tint ui.Color
	if tr.ArtworkBg != "" {
		tint = ui.Hex(tr.ArtworkBg)
	}

	root := ui.Box(c.Key("now-playing-root")).Absolute().Top(0).Left(0).Right(0).Bottom(0).Background(bg).TextColor(white)
	root.Children(func() {
		// Ambient artwork-tinted gradient backdrop.
		if tint.A > 0 {
			b := widgets.Backdrop{
				Ground:   bg,
				Light:    tint.Mix(bg, 0.35),
				Deep:     tint.Mix(ui.Hex("#06070d"), 0.55),
				Strength: 0.65,
				Height:   h,
				Flat:     a.FlatBackdrop,
			}
			b.Show(c)
		}

		// Top chrome bar: window drag strip, close chevron, pane switcher, lyrics subtitle picker.
		barH := max(52, c.TitleBar().Height)
		padX := max(36, (w-1160)/2)
		ui.Column(c).Absolute().Top(0).Left(0).Right(0).Bottom(0).Children(func() {
			ui.Row(c).Height(barH).PaddingX(padX).Gap(12).AlignItems(ui.Center).DragWindow().Children(func() {
				// Close button at left (inset past macOS traffic lights when needed).
				leftOff := float32(0)
				if bar := c.TitleBar(); bar.Left > padX {
					leftOff = bar.Left - padX + 10
				}
				if leftOff > 0 {
					ui.Box(c).Width(leftOff)
				}
				closeBtn := ui.ButtonBase(c.Key("np-close")).Size(32, 32).Radius(radiusFull).Center().
					Label(locales.PlaybackCloseNowPlaying()).Tooltip(locales.PlaybackCloseNowPlaying()).Cursor(ui.CursorPointer)
				if closeBtn.Hovered() {
					closeBtn.Background(ui.RGBA(255, 255, 255, 0.12))
				}
				if closeBtn.Clicked() {
					a.CloseNowPlaying()
				}
				closeBtn.Children(func() { ui.Icon(c, icChevron).FontSize(18).TextColor(white.Alpha(0.82)) })

				ui.Spacer(c)

				// Pane tabs: Lyrics / Up Next.
				ui.Row(c).Padding(3).Gap(4).Radius(radiusFull).Background(ui.RGBA(255, 255, 255, 0.08)).AlignItems(ui.Center).Children(func() {
					a.npTabPill(c, npPaneLyrics, locales.PlaybackTabLyrics())
					a.npTabPill(c, npPaneUpNext, locales.PlaybackTabUpNext())
				})

				ui.Spacer(c)

				// Right action: lyrics subtitle toggle or Clear Up Next.
				if a.pb.npPane == npPaneLyrics {
					a.npLyricsExtraToggle(c)
				} else {
					order, at := pl.PlayOrder()
					hasUpcoming := at >= 0 && at+1 < len(order)
					clr := ui.ButtonBase(c.Key("np-clear-next")).Height(28).PaddingX(12).Radius(radiusFull).Center().
						Label(locales.PlaybackClearUpNext()).Disabled(!hasUpcoming)
					if hasUpcoming {
						clr.Cursor(ui.CursorPointer)
						if clr.Hovered() {
							clr.Background(ui.RGBA(255, 255, 255, 0.14))
						} else {
							clr.Background(ui.RGBA(255, 255, 255, 0.08))
						}
					} else {
						clr.Opacity(0.35)
					}
					if clr.Clicked() && hasUpcoming {
						pl.ClearNext()
					}
					clr.Children(func() {
						ui.Text(c, locales.PlaybackClearUpNext()).FontSize(12).FontWeight(600).TextColor(white.Alpha(0.85))
					})
				}
			})

			// Body: left hero cover & controls, right lyrics / queue pane.
			compact := w < 860
			coverSide := float32(math.Min(float64(w)*0.32, 360))
			coverSide = min(coverSide, max(200, h-350))
			if compact {
				coverSide = min(240, max(160, h-330))
			}
			leftW := max(coverSide, 260)
			gap := float32(56)
			if compact {
				gap = 28
			}

			ui.Row(c).Grow(1).MinHeight(0).Padding(16, padX, 36, padX).Gap(gap).AlignItems(ui.Stretch).Children(func() {
				// Left column: artwork, metadata, scrubber, transport, volume.
				ui.Column(c).Width(leftW).Shrink(0).Justify(ui.Center).Gap(0).Children(func() {
					ph := ui.Hex("#1a1c26")
					if tint.A > 0 {
						ph = tint
					}
					ui.Box(c).AlignSelf(ui.Center).Children(func() {
						widgets.Cover{
							Image:       a.Art.Get(tr.ArtworkURL, 600),
							Placeholder: ph,
							Size:        coverSide,
							Radius:      radiusCover,
							Color:       1,
							Shadow:      1,
						}.Show(c)
					})

					ui.Column(c).Margin(24, 0, 14, 0).Gap(4).Children(func() {
						ui.Text(c, tr.Name).FontSize(20).FontWeight(700).TextColor(white).MaxLines(2).Ellipsis("…")
						sub := tr.Artist
						if tr.Album != "" && tr.Album != tr.Name {
							if sub != "" {
								sub += " — " + tr.Album
							} else {
								sub = tr.Album
							}
						}
						ui.Text(c, sub).FontSize(14).TextColor(white.Alpha(0.65)).SingleLine().Ellipsis("…")
						if st := pl.Stream(); st != nil {
							ui.Row(c).Margin(6, 0, 0, 0).Gap(8).AlignItems(ui.Center).Children(func() {
								a.streamSourcePill(c, k, st, true)
								if spec := streamSpecTooltip(st); spec != "" {
									metaText(c, spec, 11).TextColor(white.Alpha(0.5)).SingleLine().Ellipsis("…").Shrink(1)
								}
							})
						} else if pl.Err() != "" {
							ui.Text(c, pl.Err()).FontSize(12).TextColor(k.Bad).Margin(4, 0, 0, 0).MaxLines(2)
						}
					})

					a.playbackScrubber(c.Key("np-scrub"), &a.pb.npScrub, ui.RGBA(255, 255, 255, 0.18), white.Alpha(0.75), white, 5, 8, 22)
					ui.Row(c).Height(18).Margin(2, 0, 12, 0).AlignItems(ui.Center).Children(func() {
						at := a.pb.npScrub.at(pl)
						mono(c, formatClock(at), 11).TextColor(white.Alpha(0.58))
						ui.Spacer(c)
						rightStatus := "-" + formatClock(pl.Duration()-at)
						if pl.Loading() {
							rightStatus = locales.PlaybackBuffering()
						}
						mono(c, rightStatus, 11).TextColor(white.Alpha(0.58))
					})

					a.transportControls(c, k, true)

					// Horizontal volume control.
					ui.Row(c).Margin(16, 0, 0, 0).Gap(10).AlignItems(ui.Center).Children(func() {
						vol := pl.Volume()
						mute := ui.ButtonBase(c.Key("np-mute")).Size(26, 26).Radius(radiusFull).Center().
							Label(locales.PlaybackMute()).Cursor(ui.CursorPointer)
						if mute.Clicked() {
							if vol > 0.001 {
								a.pb.mutedFrom = vol
								pl.SetVolume(0)
							} else {
								pl.SetVolume(max(a.pb.mutedFrom, 0.5))
							}
						}
						mute.Children(func() { ui.Icon(c, volumeGlyph(vol)).FontSize(15).TextColor(white.Alpha(0.68)) })

						v := vol
						vs := ui.SliderBase(c.Key("np-vol"), &v, 0, 1).Grow(1).Height(20).FocusRing(false).Label(locales.PlaybackVolume()).Cursor(ui.CursorPointer)
						if vs.Changed() {
							pl.SetVolume(v)
						}
						vs.HandleInput(func(ev ui.InputEvent) bool { return a.scrollVolume(ev) })
						vf := float32(v)
						vs.Draw(func(p *ui.Painter, r ui.Rect) {
							const barH = float32(4)
							bar := ui.Rect{X: r.X, Y: r.Y + (r.H-barH)/2, W: r.W, H: barH}
							p.Fill(bar, ui.RGBA(255, 255, 255, 0.18), barH/2)
							p.Fill(ui.Rect{X: bar.X, Y: bar.Y, W: bar.W * vf, H: barH}, white.Alpha(0.8), barH/2)
						})

						mono(c, fmt.Sprintf("%d%%", int(vol*100+0.5)), 10.5).TextColor(white.Alpha(0.5)).Width(34).TextAlign(ui.End)
					})
				})

				// Right column: Lyrics or Up Next.
				ui.Column(c.Key("np-pane")).Grow(1).Shrink(1).MinWidth(0).MinHeight(0).Children(func() {
					if a.pb.npPane == npPaneUpNext {
						a.npUpNextPane(c, k)
					} else {
						a.npLyricsPane(c, tr)
					}
				})
			})
		})
	})
}

func (a *App) npTabPill(c *ui.Context, pane int, text string) {
	white := ui.RGB(255, 255, 255)
	active := a.pb.npPane == pane
	b := ui.ButtonBase(c.Key(fmt.Sprintf("np-tab-%d", pane))).Height(28).PaddingX(14).Radius(radiusFull).Center().
		Label(text).Cursor(ui.CursorPointer)
	fg := white.Alpha(0.6)
	if active {
		b.Background(ui.RGBA(255, 255, 255, 0.16))
		fg = white
	} else if b.Hovered() {
		b.Background(ui.RGBA(255, 255, 255, 0.07))
	}
	if b.Clicked() {
		a.pb.npPane = pane
	}
	b.Children(func() { ui.Text(c, text).FontSize(12.5).FontWeight(600).TextColor(fg) })
}

func (a *App) npLyricsExtraToggle(c *ui.Context) {
	white := ui.RGB(255, 255, 255)
	cur := a.Settings.PlaybackLyricsExtra
	if cur != "off" && cur != "pronunciation" {
		cur = "translation"
	}
	lbl := locales.PlaybackLyricsExtraTranslation()
	next := "pronunciation"
	switch cur {
	case "pronunciation":
		lbl = locales.PlaybackLyricsExtraPronunciation()
		next = "off"
	case "off":
		lbl = locales.PlaybackLyricsExtraOff()
		next = "translation"
	}
	b := ui.ButtonBase(c.Key("np-lyrics-extra")).Height(28).PaddingX(12).Radius(radiusFull).Center().
		Label(locales.PlaybackLyricsExtraTitle()).Tooltip(locales.PlaybackLyricsExtraHelp()).Cursor(ui.CursorPointer)
	if b.Hovered() {
		b.Background(ui.RGBA(255, 255, 255, 0.14))
	} else {
		b.Background(ui.RGBA(255, 255, 255, 0.08))
	}
	if b.Clicked() {
		s := a.Settings
		s.PlaybackLyricsExtra = next
		a.Act.ApplySettings(s)
	}
	b.Children(func() {
		ui.Text(c, locales.PlaybackLyricsExtraTitle()+": "+lbl).FontSize(12).FontWeight(500).TextColor(white.Alpha(0.82))
	})
}

func (a *App) npLyricsPane(c *ui.Context, tr *player.Track) {
	white := ui.RGB(255, 255, 255)
	pl := a.Player
	lines, synced, loaded := pl.Lyrics()
	if tr.ID != a.pb.lyricTrack {
		a.pb.lyricTrack = tr.ID
		a.pb.lyricActive = -1
		a.pb.lyricsScroll.Y = 0
	}
	if !loaded {
		ui.Column(c).Fill().Center().Gap(8).Children(func() {
			ui.Text(c, locales.PlaybackLyricsLoading()).FontSize(14).TextColor(white.Alpha(0.55))
		})
		return
	}
	if len(lines) == 0 {
		ui.Column(c).Fill().Center().Gap(8).Children(func() {
			ui.Icon(c, icLyrics).FontSize(26).TextColor(white.Alpha(0.28))
			ui.Text(c, locales.PlaybackLyricsEmpty()).FontSize(14).TextColor(white.Alpha(0.55))
		})
		return
	}

	pos := pl.Position()
	activeIdx := -1
	if synced {
		activeIdx = player.ActiveLyricIndex(lines, pos)
		if pl.Playing() {
			c.After(120 * time.Millisecond)
		}
	}
	extraMode := a.Settings.PlaybackLyricsExtra
	if extraMode != "off" && extraMode != "pronunciation" {
		extraMode = "translation"
	}

	scroll := ui.Scroll(c.Key("np-lyrics-scroll")).Grow(1).MinHeight(0).TrackScroll(&a.pb.lyricsScroll)
	scroll.Children(func() {
		ui.Column(c).FillWidth().Padding(24, 16, 120, 8).Gap(18).Children(func() {
			for i, ln := range lines {
				isActive := synced && i == activeIdx
				isPast := synced && activeIdx >= 0 && i < activeIdx
				fg := white.Alpha(0.38)
				if !synced {
					fg = white.Alpha(0.82)
				} else if isActive {
					fg = white
				} else if isPast {
					fg = white.Alpha(0.26)
				}

				row := ui.ButtonBase(c.Key(i)).FillWidth().Padding(8, 12).Radius(radiusControl).
					AlignItems(ui.Start).Justify(ui.Start).FocusRing(false).Label(ln.Text)
				row.Column()
				if synced {
					row.Cursor(ui.CursorPointer)
					if row.Hovered() {
						row.Background(ui.RGBA(255, 255, 255, 0.07))
					}
					if row.Clicked() {
						pl.Seek(time.Duration(ln.AtMS) * time.Millisecond)
					}
				}
				if isActive && a.pb.lyricActive != activeIdx {
					a.pb.lyricActive = activeIdx
					row.ScrollIntoView()
				}

				size := float32(21)
				weight := 600
				if isActive {
					size = 24
					weight = 700
				}
				row.Children(func() {
					ui.Text(c, ln.Text).FontSize(size).FontWeight(weight).LineHeight(1.28).TextColor(fg)
					var sub string
					switch extraMode {
					case "translation":
						sub = ln.Translation
					case "pronunciation":
						sub = ln.Pronunciation
					}
					if sub != "" {
						subAlpha := float32(0.34)
						if isActive {
							subAlpha = 0.72
						}
						ui.Text(c, sub).FontSize(14).FontWeight(500).LineHeight(1.35).TextColor(white.Alpha(subAlpha)).Margin(4, 0, 0, 0)
					}
				})
			}
		})
	})
}

func (a *App) npUpNextPane(c *ui.Context, k *Tokens) {
	white := ui.RGB(255, 255, 255)
	pl := a.Player
	order, at := pl.PlayOrder()
	tracks := pl.Queue()
	if len(order) == 0 {
		ui.Column(c).Fill().Center().Gap(8).Children(func() {
			ui.Icon(c, icUpNext).FontSize(26).TextColor(white.Alpha(0.28))
			ui.Text(c, locales.PlaybackUpNextEmpty()).FontSize(14).TextColor(white.Alpha(0.55))
		})
		return
	}
	if at >= 0 && at != a.pb.queueAt {
		if a.pb.queueAt < 0 {
			a.pb.queueList.ScrollTo(at, ui.Start)
		} else {
			a.pb.queueList.ScrollIntoView(at)
		}
		a.pb.queueAt = at
	}

	ui.List(c.Key("np-queue-list"), &a.pb.queueList, len(order), func(r int) {
		idx := order[r]
		if idx < 0 || idx >= len(tracks) {
			return
		}
		tr := tracks[idx]
		playing := r == at
		upcoming := r > at
		row := ui.Row(c.Key(idx)).Height(56).PaddingX(10).Gap(12).Radius(radiusControl).AlignItems(ui.Center)
		if playing {
			row.Background(ui.RGBA(255, 255, 255, 0.14))
		} else if row.Hovered() {
			row.Background(ui.RGBA(255, 255, 255, 0.08))
		}
		if upcoming {
			row.ContextMenu(func(m *ui.Menu) {
				if m.Item(locales.PlaybackRemoveFromQueue()).Chosen() {
					pl.Remove(idx)
				}
			})
		}
		row.Children(func() {
			btn := ui.ButtonBase(c.Key("jump")).Grow(1).Shrink(1).MinWidth(0).Gap(12).AlignItems(ui.Center).Justify(ui.Start).
				Label(tr.Name).Cursor(ui.CursorPointer)
			if btn.Clicked() && !playing {
				pl.Jump(idx)
			}
			btn.Children(func() {
				ph := ui.Hex("#1a1c26")
				if tr.ArtworkBg != "" {
					ph = ui.Hex(tr.ArtworkBg)
				}
				widgets.Cover{Image: a.Art.Get(tr.ArtworkURL, 96), Placeholder: ph, Size: 40, Radius: radiusInner, Color: 1}.Show(c)
				ui.Column(c).Grow(1).Shrink(1).MinWidth(0).Gap(2).Children(func() {
					titleCol := white.Alpha(0.9)
					if playing {
						titleCol = white
					}
					ui.Text(c, tr.Name).FontSize(13.5).FontWeight(600).TextColor(titleCol).SingleLine().Ellipsis("…")
					ui.Text(c, tr.Artist).FontSize(12).TextColor(white.Alpha(0.55)).SingleLine().Ellipsis("…")
				})
			})
			if tr.DurationMS > 0 {
				mono(c, formatClock(tr.Length()), 11.5).TextColor(white.Alpha(0.45))
			}
			if upcoming {
				rm := ui.ButtonBase(c.Key("rm")).Size(26, 26).Radius(radiusFull).Center().
					Label(locales.PlaybackRemoveFromQueue()).Tooltip(locales.PlaybackRemoveFromQueue()).Cursor(ui.CursorPointer)
				if rm.Hovered() {
					rm.Background(ui.RGBA(255, 255, 255, 0.14))
				}
				if rm.Clicked() {
					pl.Remove(idx)
				}
				rm.Children(func() { ui.Icon(c, icCross).FontSize(12).TextColor(white.Alpha(0.65)) })
			}
		})
	}).Grow(1).Padding(8, 0, 40, 0).Gap(2)
}

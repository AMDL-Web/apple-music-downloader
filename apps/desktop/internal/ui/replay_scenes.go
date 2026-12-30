package ui

import (
	"cmp"
	"fmt"
	"strconv"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/ui/textmorph"
	"amdl/apps/desktop/internal/ui/uikit"
	"amdl/apps/desktop/internal/widgets"
	"amdl/apps/desktop/locales"
)

func (c replayScene) render() {
	sl, l := c.slide, c.layout
	switch sl.Kind {
	case slideCover:
		x, y, w := l.w*.25, l.h*.478, l.w*.354
		if !l.wide {
			x, y, w = l.w*.47, l.h*.664, l.w*.79
		}
		if len(sl.CoverArtworks) == 0 {
			x, y, w = l.w*.475, l.h*.49, l.w*.74
		}
		c.stack(x, y, w, 6, func() {
			c.line(locales.ReplayReelCoverKicker(), 24, .88, .03, true)
			c.heading(sl.YearLabel, 170, w, .01, true)
		})
		c.stack(l.w*.48, l.h*.852, l.w*.8, 0, func() {
			c.beat(.125, func() {
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.Center)).Children(func() {
					ui.ButtonBase().Label(locales.ReplayReelCoverHint()).Style(s.Height(44), s.Gap(9), s.Align(s.Center), s.Padding(0, 16), s.Radius(radiusFull),
						uikit.StPointerCursor, s.Hover(s.Background(replayWhite.Alpha(.10)))).OnClick(func() { c.app.stepReplayHighlightSlide(1) }).Children(func() {
						ui.Icon(icChevron).Style(s.FontSize(15), s.TextColor(replayWhite))
						ui.Text(locales.ReplayReelCoverHint()).Style(s.FontSize(c.font(16)), s.FontWeight(550), s.TextColor(replayWhite.Alpha(.85)), s.SingleLine(true))
					})
				})
			})
		})
	case slideIntro:
		w := l.w * .80
		y := l.h * .56
		if sl.PrimaryArtwork == "" {
			y = l.h * .485
		}
		c.stack(l.w*.48, y, w, 12, func() {
			c.line(locales.ReplayReelIntroTitle(), 24, .88, 0, true)
			c.beat(.04, func() {
				value := formatCommaInt(sl.TotalMinutes)
				size := c.font(159)
				available := w - c.font(90)
				if advance := ui.Current().ShapeText(value, displayStyleFor(value, size), 0).Width; advance > available {
					size *= available / advance
				}
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Baseline), s.Justify(s.Center), s.Gap(16*l.unit)).Children(func() {
					ui.Text(value).Style(displayStyleFor(value, size), s.SingleLine(true), s.TextColor(replayWhite))
					ui.Text(locales.ReplayUnitMin()).Style(s.FontSize(c.font(36)), s.FontWeight(650), s.SingleLine(true), s.TextColor(replayWhite.Alpha(.9)))
				})
			})
			if sl.DailyMinutes > 0 {
				c.line(locales.ReplayReelDaily(replayFormatMinutes(sl.DailyMinutes)), 24, .88, .12, true)
			}
		})
	case slideTopArtist, slideTopListener, slideTopSong, slideTopAlbum:
		c.feature()
	case slideMonthlyArtists:
		c.months()
	case slideMilestones:
		c.milestones()
	case slideStreakGenres:
		c.streak()
	case slideOutro:
		c.finale()
	}
}

func (c replayScene) font(base float32) float32 { return max(float32(12), c.layout.unit*base) }

func (c replayScene) stack(x, y, w, gap float32, body func()) {
	// A viewport-tall flex container centers the stack at its focal point.
	// Text retains its natural height as the locale or measured title changes.
	height := c.layout.h
	ui.Column().Style(s.Position(s.Absolute), s.Left(x-w/2), s.Top(y-height/2), s.Width(w), s.Height(height),
		s.Justify(s.Center), s.Align(s.Center), s.Gap(gap*c.layout.unit)).Children(body)
}

func (c replayScene) heading(value string, size, width, delay float32, center bool) {
	if value == "" {
		return
	}
	size = c.font(size)
	// Measure against the same shaping system and display style we paint.
	// A long name is balanced over two lines before it can truncate.
	measure := func(size float32) float32 {
		return ui.Current().ShapeText(value, displayStyleFor(value, size), 0).Width
	}
	if advance := measure(size); advance > width {
		size = max(min(size, c.font(40)), size*(width-2)/advance)
	}
	title := textmorph.TitleBreakWith(ui.Current(), value, size, width-2)
	c.beat(delay, func() {
		t := ui.Text(title).Style(displayStyleFor(title, size), s.TextColor(replayWhite),
			s.Width(s.Fill), s.MaxLines(2), s.Ellipsis("…"))
		if center {
			t.Style(s.TextAlign(s.Center))
		}
	})
}
func (c replayScene) line(label string, base, alpha, delay float32, center bool) {
	if label == "" {
		return
	}
	c.beat(delay, func() {
		t := ui.Text(label).Style(s.Width(s.Fill), s.FontSize(c.font(base)), s.FontWeight(550),
			s.SingleLine(true), s.Ellipsis("…"), s.TextColor(replayWhite.Alpha(alpha)))
		if center {
			t.Style(s.TextAlign(s.Center))
		}
	})
}

func (c replayScene) feature() {
	sl, l := c.slide, c.layout
	x, y, w := l.w*.705, l.h*.50, l.w*.38
	if sl.Kind == slideTopListener || sl.Kind == slideTopSong {
		x, w = l.w*.27, l.w*.385
	}
	center := !l.wide || sl.PrimaryArtwork == ""
	if center {
		x, y, w = l.w*.465, l.h*.668, l.w*.78
	}
	if sl.PrimaryArtwork == "" {
		y = l.h * .5
	}
	var heading, stat, context, tail string
	switch sl.Kind {
	case slideTopArtist:
		heading = locales.ReplayReelTopArtistTitle()
		if sl.Minutes > 0 {
			stat = replayFormatMinutes(sl.Minutes)
		}
		if sl.MinuteLead > 0 {
			context = locales.ReplayReelArtistLead(sl.RunnerUp, replayFormatMinutes(sl.MinuteLead))
		}
		var facts []string
		if sl.FirstYear > 0 {
			facts = append(facts, locales.ReplayInsightFirstHeard(strconv.Itoa(sl.FirstYear)))
		}
		if sl.TopArtistBadge != "" {
			facts = append(facts, sl.TopArtistBadge)
		}
		tail = strings.Join(facts, "   ·   ")
	case slideTopSong:
		heading = locales.ReplayReelTopSongTitle()
		if sl.PlayCount > 0 {
			stat = replayFormatPlays(sl.PlayCount)
		}
		context = sl.SecondaryName
		if name := replayFullMonth(sl.PeakMonth); name != "" {
			tail = locales.ReplayInsightPeakMonth(name)
		}
	case slideTopAlbum:
		heading = locales.ReplayReelTopAlbumTitle()
		if sl.Minutes > 0 {
			stat = replayFormatMinutes(sl.Minutes)
		}
		context = sl.SecondaryName
		if sl.LoopSongName != "" {
			tail = locales.ReplayAlbumOnLoop(sl.LoopSongName)
		}
	case slideTopListener:
		heading = sl.PrimaryName
		context = sl.ListenerHist
		if sl.Minutes > 0 {
			stat = replayFormatMinutes(sl.Minutes)
		}
	}
	c.stack(x, y, w, 12, func() {
		c.line(heading, 20, .8, 0, center)
		if sl.Kind == slideTopListener {
			c.heading(sl.ListenerTier, 78, w, .03, center)
		} else {
			c.heading(sl.PrimaryName, 93, w, .035, center)
		}
		if sl.Kind == slideTopSong || sl.Kind == slideTopAlbum {
			c.line(context, 24, .87, .07, center)
		}
		c.line(stat, 36, 1, .092, center)
		if sl.Kind == slideTopArtist || sl.Kind == slideTopListener {
			c.line(context, 19, .87, .113, center)
		}
		c.line(tail, 17, .73, .138, center)
		if sl.Kind == slideTopListener && len(sl.OtherListeners) > 0 {
			c.beat(.13, func() {
				ui.Row().Style(s.Width(s.Fill), s.Gap(14), s.Padding(14, 0, 0, 0), s.Align(s.Center)).Children(func() {
					for i, other := range sl.OtherListeners[:min(2, len(sl.OtherListeners))] {
						ui.Row().Key(i).Style(s.Gap(10), s.MinWidth(0), s.Shrink(1), s.Align(s.Center)).Children(func() {
							if other.ArtworkURL != "" {
								c.thumbnail(other.ArtworkURL, 42*l.unit, 128, true)
							}
							ui.Column().Style(s.Gap(3), s.Shrink(1), s.MinWidth(0)).Children(func() {
								ui.Text(other.Title).Style(s.FontSize(c.font(15)), s.FontWeight(600), s.TextColor(replayWhite), s.SingleLine(true), s.Ellipsis("…"))
								ui.Text(other.Detail).Style(s.FontSize(c.font(13)), s.FontWeight(550), s.TextColor(replayGoldText), s.SingleLine(true))
							})
						})
					}
				})
			})
		}
	})
}

func (c replayScene) thumbnail(url string, size float32, px int, round bool) {
	radius := float32(0)
	if round {
		radius = size / 2
	}
	a := c.app
	widgets.Cover{
		Image: a.peekArtOrPreview(url, px), ArtTemplate: url, ArtPx: px, HoldArt: a.holdArt, ArtKey: artKey, UpdateArtSource: a.updateArtSource,
		Placeholder: s.Transparent, Size: size, Color: 1, Radius: radius,
	}.Show()
}

func (c replayScene) months() {
	sl, l := c.slide, c.layout
	items := sl.MonthlyArtists
	if len(items) == 0 {
		return
	}
	r := &c.app.replay
	chosen := func() int { return sl.monthIndex(r.monthFocus.Get()) }
	shown := func() int {
		if r.monthMix.Get() < .42 {
			return sl.monthIndex(r.monthFrom)
		}
		return chosen()
	}
	selectMonth := func(i int) {
		if r.shareOpen || !r.highlightsOpen || r.chapter != slideMonthlyArtists || i == chosen() {
			return
		}
		from := shown()
		r.monthFrom = items[from].Month
		r.monthFocus.Set(items[i].Month)
		if from == i || items[from].sameArtist(items[i]) || c.app.replayReduceMotion() {
			r.monthMix.Jump(1)
			return
		}
		r.monthMix.Jump(0)
		c.app.replayAnimateDistance(r.monthMix, 1, replayMonthDur)
	}
	x, y, w := l.w*.649, l.h*.397, l.w*.426
	if !l.wide {
		x, y, w = l.w*.465, l.h*.454, l.w*.79
	}
	// Keep the connector, empty slots and fallback portrait on the same
	// clock as the real portraits, even when dismissing the whole reel.
	reveal := func(delay float32) s.Attr {
		return ui.LiveOpacity(func() float32 {
			phase, _ := c.app.replayPhase(sl)
			return textmorph.Smoothstep(.38+delay, .70+delay, phase) * textmorph.Smoothstep(.45, .9, r.stage.Get())
		})
	}
	// Reserve the portrait column even for a result without an image;
	// its monogram keeps the title from moving when the user switches.
	ui.Show(func() bool { return items[shown()].ArtworkURL == "" }, func() {
		avatar := l.monthPortrait()
		ui.Box().Style(s.Position(s.Absolute), s.Left(avatar.x-avatar.size/2), s.Top(avatar.y-avatar.size/2), s.Width(avatar.size), s.Height(avatar.size), s.Radius(radiusFull), s.Align(s.Center), s.Justify(s.Center), s.Background(replayWhite.Alpha(.1)),
			reveal(.09)).Children(func() {
			ui.Text(func() string { return replayMonogram(items[shown()].ArtistName) }).Style(s.FontSize(avatar.size*.32), s.TextColor(replayWhite))
		})
	})
	c.stack(x, y, w, 12, func() {
		c.line(sl.YearLabel+"   ·   "+locales.ReplayReelMonthlyArtistsTitle(), 20, .8, 0, true)
		ui.Column().Style(s.Width(s.Fill), s.Gap(12*l.unit), ui.LiveOpacity(func() float32 {
			t := r.monthMix.Get()
			return 1 - textmorph.Smoothstep(0, .42, t) + textmorph.Smoothstep(.42, 1, t)
		})).Children(func() {
			ui.DynamicOn(shown, func(i int) {
				item := items[i]
				var months []string
				for _, other := range items {
					if item.sameArtist(other) {
						months = append(months, replayShortMonth(other.Month))
					}
				}
				sep := ", "
				if locales.IsCJK(locales.Current()) {
					sep = "、"
				}
				c.heading(item.ArtistName, 72, w, .04, true)
				c.line(locales.ReplayReelMonthWins(strings.Join(months, sep)), 20, .9, .08, true)
			})
		})
	})
	// Keep missing months empty, in calendar order. Month positions don't
	// shift when the abridged response fills a gap in the year view.
	cols := 12
	totalWidth := min(l.w*.835, l.unit*1090)
	if !l.wide {
		cols = 6
		totalWidth = l.w * .775
	}
	cell := totalWidth / float32(cols)
	size := min(62*l.unit, cell*.712)
	cy := l.h * .72
	if !l.wide {
		cy = l.h * .692
	}
	rowHeight := size + 46*l.unit
	nrows := 12 / cols
	c.stack(l.w*.48, cy, totalWidth, 5, func() {
		for row := 0; row < nrows; row++ {
			ui.Row().Key(row).Style(s.Width(s.Fill), s.Height(rowHeight), s.Align(s.Start)).Children(func() {
				ui.Box().Style(s.Position(s.Absolute), s.Left(cell/2), s.Right(cell/2), s.Top(size/2+4), s.Height(1), s.Background(replayWhite.Alpha(.22)), reveal(.12))
				for col := 0; col < cols; col++ {
					month := row*cols + col + 1
					i := -1
					for j, m := range items {
						if m.Month == month {
							i = j
							break
						}
					}
					name := replayShortMonth(month)
					enter := reveal(float32(month-1) * .025)
					if i < 0 {
						ui.Column().Key(month).Style(s.Width(cell), s.Align(s.Center), s.Gap(10*l.unit), s.Padding(4, 0), enter).Children(func() {
							ui.Box().Style(s.Width(size), s.Height(size), s.Align(s.Center), s.Justify(s.Center)).Children(func() {
								ui.Box().Style(s.Width(7), s.Height(7), s.Radius(radiusFull), s.Background(replayWhite.Alpha(.28)))
							})
							ui.Text(name).Style(s.FontSize(c.font(15)), s.TextColor(replayWhite.Alpha(.42)))
						})
						continue
					}
					item := items[i]
					label := name + " · " + item.ArtistName
					active := func() bool {
						pick := items[chosen()]
						return pick.sameArtist(item)
					}
					ui.ButtonBase().Key(month).Label(label).Tooltip(label).Style(s.Width(cell), s.Direction(s.Vertical), s.Align(s.Center),
						s.Gap(10*l.unit), s.Padding(4, 0), uikit.StPointerCursor, s.Hover(s.Opacity(.84)), s.Pressed(s.Opacity(.72)),
						enter).OnClick(func() { selectMonth(i) }).Children(func() {
						ui.Box().Style(s.Width(size), s.Height(size), s.Align(s.Center), s.Justify(s.Center),
							s.Radius(radiusFull), s.Background(func() s.Color {
								if chosen() == i {
									return replayWhite
								}
								if active() {
									return replayWhite.Alpha(.60)
								}
								return s.Transparent
							})).Children(func() {
							if item.ArtworkURL != "" {
								c.thumbnail(item.ArtworkURL, size-6, 128, true)
							} else {
								ui.Box().Style(s.Width(size-6), s.Height(size-6), s.Radius(radiusFull), s.Background(s.Hex("#3a365c")), s.Align(s.Center), s.Justify(s.Center)).Children(func() {
									ui.Text(replayMonogram(item.ArtistName)).Style(s.FontSize(c.font(16)), s.TextColor(replayWhite))
								})
							}
						})
						ui.Text(name).Style(s.FontSize(c.font(15)), s.FontWeight(600), s.SingleLine(true), s.TextColor(func() s.Color {
							if active() {
								return replayWhite
							}
							return replayWhite.Alpha(.65)
						}))
					})
				}
			})
		}
	})
}

func (c replayScene) milestones() {
	sl, l := c.slide, c.layout
	title := locales.ReplayReelMilestonesTitle()
	if sl.AchievedCount > 0 && sl.MilestoneTotal <= 0 {
		title = locales.ReplayReelMilestonesSub(sl.AchievedCount)
	}
	width := l.w * .80
	c.stack(l.w*.48, l.h*.25, width, 4, func() {
		c.heading(title, 54, width, .015, true)
	})
	c.stack(l.w*.48, l.h*.535, width, 0, func() {
		ui.Row().Style(s.Width(s.Fill), s.Justify(s.Center), s.Align(s.Start)).Children(func() {
			itemWidth := width / float32(max(3, len(sl.Milestones)))
			for i, m := range sl.Milestones {
				size := min(178*l.unit, itemWidth*.72)
				ui.Column().Key(i).Style(s.Width(itemWidth), s.Gap(l.unit*10), s.Align(s.Center)).Children(func() {
					c.beat(.056*float32(i), func() {
						ui.Row().Style(s.Width(s.Fill), s.Justify(s.Center)).Children(func() {
							if url := replayBadgeURL(m); url != "" {
								// Apple's badges are circular, but some sources include
								// an opaque square matte beyond the rim.
								ui.Box().Style(s.Width(size), s.Height(size), s.Radius(size/2), s.Overflow(s.Clip), s.Justify(s.Center), s.Align(s.Center)).Children(func() {
									rim := size * .068
									ui.Box().Style(s.Position(s.Absolute), s.Left(-rim), s.Top(-rim)).Children(func() { c.thumbnail(url, size+2*rim, 384, true) })
								})
							} else {
								ui.Box().Style(s.Width(size), s.Height(size), s.Justify(s.Center), s.Align(s.Center)).Children(func() {
									ui.Icon(icReplay).Style(s.FontSize(size*.5), s.TextColor(replayGoldText))
								})
							}
						})
					})
					c.heading(replayHighlightMilestoneTitle(m), 29, itemWidth-8, .035+.04*float32(i), true)
					if m.DateReached != "" {
						c.line(locales.ReplayMilestoneReached(m.DateReached), 16, .8, .067+.04*float32(i), true)
					}
				})
			}
		})
	})
	if sl.MilestoneTotal > 0 && sl.AchievedCount > 0 {
		c.stack(l.w*.48, l.h*.805, width, 10, func() {
			c.beat(.1, func() {
				ui.Row().Style(s.Width(s.Fill), s.Justify(s.Center)).Children(func() {
					ui.Box().Style(s.Width(230*l.unit), s.Height(5*l.unit), s.Radius(radiusFull), s.Background(replayWhite.Alpha(.19))).Children(func() {
						ui.Box().Style(s.Height(s.Fill), s.Width(s.Percent(100*float32(sl.AchievedCount)/float32(sl.MilestoneTotal))), s.Radius(radiusFull), s.Background(replayWhite))
					})
				})
			})
			c.line(fmt.Sprintf("%d / %d", sl.AchievedCount, sl.MilestoneTotal), 21, .85, .11, true)
		})
	}
}

func (c replayScene) streak() {
	sl, l := c.slide, c.layout
	w, x, y := l.w*.4, l.w*.276, l.h*.485
	if !l.wide {
		w, x, y = l.w*.78, l.w*.47, l.h*.346
	}
	if len(sl.GenreBars) == 0 {
		x = l.w * .48
		y = l.h * .48
		w = l.w * .75
	}
	if st := sl.Streak; st != nil {
		c.stack(x, y, w, 8, func() {
			c.line(locales.ReplayReelStreakLabel(), 23, .84, 0, true)
			c.heading(locales.ReplayCountDays(st.LengthInDays), 110, w, .04, true)
			c.line(strings.Join(nonEmptyReplayParts(st.StartDate, st.EndDate), " – "), 18, .84, .11, true)
		})
	}
	if len(sl.GenreBars) == 0 {
		return
	}
	x, y, w = l.w*.687, l.h*.492, l.w*.348
	if !l.wide {
		x, y, w = l.w*.47, l.h*.675, l.w*.7
	}
	if sl.Streak == nil {
		x, y, w = l.w*.48, l.h*.49, l.w*.65
	}
	c.stack(x, y, w, 18, func() {
		c.line(locales.ReplaySectionTopGenres(), 18, .78, .01, false)
		for i, g := range sl.GenreBars {
			c.beat(.026*float32(i), func() {
				ui.Column().Style(s.Width(s.Fill), s.Gap(9*l.unit)).Children(func() {
					ui.Row().Style(s.Width(s.Fill), s.Justify(s.SpaceBetween), s.Align(s.Center), s.Gap(12)).Children(func() {
						ui.Text(g.Name).Style(s.FontSize(c.font(21)), s.FontWeight(620), s.TextColor(replayWhite), s.Shrink(1), s.SingleLine(true), s.Ellipsis("…"))
						if g.Minutes > 0 {
							ui.Text(replayFormatMinutes(g.Minutes)).Style(s.FontSize(c.font(16)), s.FontWeight(550), s.TextColor(replayWhite.Alpha(.78)), s.SingleLine(true))
						}
					})
					if g.Minutes > 0 {
						ui.Box().Style(s.Width(s.Fill), s.Height(5), s.Radius(radiusFull), s.Background(replayWhite.Alpha(.13))).Children(func() {
							ui.Box().Style(s.Height(s.Fill), s.Width(s.Percent(g.Ratio*100)), s.Radius(radiusFull), s.Background(replayWhite.Alpha(.9)))
						})
					}
				})
			})
		}
	})
}

func nonEmptyReplayParts(values ...string) []string {
	var parts []string
	for _, value := range values {
		if value != "" {
			parts = append(parts, value)
		}
	}
	return parts
}

func (c replayScene) finale() {
	sl, l := c.slide, c.layout
	title := locales.ReplayReelOutroTitle(sl.YearLabel)
	if sl.Playlist != nil {
		title = cmp.Or(strings.TrimSpace(sl.Playlist.Title), strings.TrimSpace(sl.Playlist.Name), title)
	}
	y := l.h * .70
	if len(sl.OutroArtworks) == 0 {
		y = l.h * .5
	}
	w := l.w * .8
	c.stack(l.w*.48, y, w, 22, func() {
		c.heading(title, 56, w, .025, true)
		c.beat(.115, func() {
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.Center), s.Gap(12), s.Wrap(true)).Children(func() {
				a := c.app
				if sl.Playlist != nil && sl.Playlist.ID != "" {
					uikit.ButtonRooms(uikit.ButtonPill, locales.PlayerPlay(), icPlayerPlay, false).Label(locales.PlayerPlay()+" "+title).Key("replay-outro-play-playlist").
						Style(s.Height(40), s.Padding(0, 22), s.Radius(radiusFull)).OnClick(func() {
						p, _, _ := a.activeHighlightSlide()
						a.playReplayHighlightPlaylist(p)
					})
				}
				ui.DynamicOn(func() bool { a.watchReplayRevs(); return a.replay.shareLoading }, func(wait bool) {
					label := locales.ReplayExportCard()
					if wait {
						label = locales.ReplayExporting()
					}
					replayFrostedPill("replay-outro-export", label, icUpload, func() {
						p, _, _ := a.activeHighlightSlide()
						a.requestReplayHighlightShare(p, *sl)
					}, locales.ReplayExportCard(), locales.ReplayExporting()).Disabled(wait)
				})
			})
		})
	})
}

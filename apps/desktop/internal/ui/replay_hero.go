package ui

import (
	"fmt"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/ui/uikit"
	"amdl/apps/desktop/locales"
	"amdl/internal/domain"
)

func (a *App) replayHeroBand(p *domain.ReplayPeriod, idx *domain.ReplayIndex) {
	if p.ListenTimeInMinutes == 0 && !replayPeriodHasContent(p) {
		empty := ui.Column().Key("replay-hero-empty").Style(
			s.Width(s.Fill), s.Padding(24, 0), s.Gap(10),
			s.BorderColor(adaptiveInk.Line), s.BorderWidth(0, 0, 1, 0),
		)
		a.replayPeriodBlur(empty, p.ID)
		empty.Children(func() {
			uikit.Label(replayPeriodEyebrow(p, idx))
			uikit.Display(replayPeriodTitleText(p), 34)
			msg := strings.TrimSpace(p.Description)
			if msg == "" {
				msg = locales.ReplayEmptyNoSummary()
			}
			ui.Text(msg).Style(s.FontSize(13.5), s.TextColor(adaptiveInk.Muted), s.SingleLine(true), s.Ellipsis("…"), s.MaxWidth(s.Fill))
		})
		return
	}
	a.replaySummary(p, idx, p.ID)
}

// The same slots hold a skeleton, a month, a year or all-time. Optional
// captions and missing fields cannot push the first shelf down the page.
func (a *App) replaySummary(p *domain.ReplayPeriod, idx *domain.ReplayIndex, id string) {
	key := "replay-hero"
	if p == nil {
		key += "-skeleton"
	}
	hero := ui.Row().Key(key).Style(s.Width(s.Fill), s.Align(s.Center),
		s.BorderColor(adaptiveInk.Line), s.BorderWidth(0, 0, 1, 0))
	a.replayPeriodBlur(hero, id)
	a.noteReplayLayoutEl(key, hero)
	hero.Children(func() {
		ui.DynamicOn(func() int {
			switch w := a.pageWidth(); {
			case w >= 960:
				return 2
			case w >= 760:
				return 1
			default:
				return 0
			}
		}, func(layout int) {
			wide, compact := layout == 2, layout == 0
			var stats []replayHeroStat
			var art []string
			var moods string
			canPlay := strings.HasPrefix(id, "year-")
			if p != nil {
				stats = buildReplayHeroStats(p)
				art = collectCoverCollage(viewItems(p.TopAlbums), viewItems(p.TopSongs), viewItems(p.TopArtists), 3)
				moods = formatReplayEditorialTags(p.EditorialTags, ui.Current().Locale())
				canPlay = canPlay && (p.HighlightReel != nil || p.ListenTimeInMinutes > 0)
			}
			ui.Column().Style(s.Grow(1), s.Basis(0), s.MinWidth(0), s.Height(248), s.Justify(s.Center)).Children(func() {
				ui.Row().Style(s.Height(22), s.Align(s.Center), s.Gap(8)).Children(func() {
					if p == nil {
						uikit.Skeleton(76, 13)
						return
					}
					accent := replayAccentColor(p.ID, p.Year, a.isDark(ui.Current()))
					ui.Box().Style(s.Width(7), s.Height(7), s.Radius(radiusFull), s.Background(accent))
					uikit.Label(replayPeriodEyebrow(p, idx))
				})
				numSize := float32(72)
				if !wide {
					numSize = 58
				}
				if compact {
					numSize = 44
				}
				ui.Column().Style(s.Height(86), s.Justify(s.Center), s.Width(s.Fill)).Children(func() {
					ui.Row().Style(s.Align(s.Baseline), s.Gap(10), s.MaxWidth(s.Fill)).Children(func() {
						if p == nil {
							uikit.Skeleton(numSize*3.55, numSize*.85).Style(s.Radius(radiusMenu))
							uikit.Skeleton(36, 18)
							return
						}
						if p.ListenTimeInMinutes <= 0 {
							uikit.Display(replayPeriodTitleText(p), 32).Style(s.SingleLine(true), s.Ellipsis("…"))
							return
						}
						uikit.Display(formatCommaInt(p.ListenTimeInMinutes), numSize).Style(s.FontFeatures("tnum"), s.SingleLine(true), s.NoShrink(true))
						ui.Text(locales.ReplayUnitMin()).Style(s.FontSize(19), s.FontWeight(600), s.TextColor(adaptiveInk.Muted), s.SingleLine(true))
						if hours := (p.ListenTimeInMinutes + 30) / 60; hours > 0 && !compact {
							uikit.MetaText(fmt.Sprintf("≈ %s %s", formatCommaInt(hours), locales.ReplayUnitHr()), 14).Style(s.TextColor(adaptiveInk.Faint), s.SingleLine(true))
						}
					})
				})
				ui.Row().Style(s.Height(30), s.Align(s.Center), s.Width(s.Fill)).Children(func() {
					if p == nil {
						uikit.Skeleton(216, 14)
						return
					}
					if moods != "" {
						ui.Text(moods).Style(s.FontSize(13), s.TextColor(adaptiveInk.Muted), s.SingleLine(true), s.Ellipsis("…"), s.Shrink(1))
					}
				})
				ui.Row().Style(s.Height(76), s.Width(s.Fill), s.Gap(10), s.Padding(14, 0, 0, 0), s.Align(s.Start)).Children(func() {
					count := len(stats)
					if p == nil {
						count = 4
						if id == "all-time" {
							count = 3
						}
					}
					for i := range count {
						ui.Column().Key(i).Style(s.Grow(1), s.Basis(0), s.MinWidth(0), s.Gap(3)).Children(func() {
							if p == nil {
								uikit.Skeleton(54, 13)
								uikit.Skeleton(68, 25)
								return
							}
							stat := stats[i]
							uikit.Label(stat.label).Style(s.SingleLine(true), s.Ellipsis("…"))
							ui.Row().Style(s.Align(s.Baseline), s.Gap(4), s.Width(s.Fill)).Children(func() {
								size := float32(23)
								if compact {
									size = 18
								}
								uikit.MetaText(stat.value, size).Style(s.FontWeight(650), s.TextColor(adaptiveInk.Fg), s.FontFeatures("tnum"), s.SingleLine(true))
								if stat.unit != "" {
									uikit.MetaText(stat.unit, 12).Style(s.TextColor(adaptiveInk.Muted), s.SingleLine(true), s.Ellipsis("…"), s.MinWidth(0), s.Shrink(1))
								}
							})
							if stat.caption != "" {
								uikit.MetaText(stat.caption, 11).Style(s.TextColor(adaptiveInk.Faint), s.SingleLine(true), s.Ellipsis("…"))
							}
						})
					}
				})
			})
			if !compact {
				side := float32(150)
				if !wide {
					side = 112
				}
				a.replayFan(id, art, side, p == nil, canPlay)
			} else if canPlay && p != nil {
				ui.Row().Style(s.Position(s.Absolute), s.Right(0), s.Top(12)).Children(func() { a.replayWatchButton(id) })
			}
		})
	})
}

func (a *App) replayWatchButton(id string) {
	ui.DynamicOn(func() string {
		_ = a.sig.revReplayUI.Get()
		saved := a.replayBookmarkFor(id)
		if saved.chapter == slideOutro {
			return locales.ReplayWatchAgain()
		}
		if saved.chapter != "" {
			return locales.ReplayResumeReel()
		}
		return locales.ReplayWatchReel()
	}, func(label string) {
		uikit.ButtonRooms(uikit.ButtonPill, label, icPlayerPlay, false,
			locales.ReplayWatchReel(), locales.ReplayResumeReel(), locales.ReplayWatchAgain()).
			Key("replay-watch-reel").Label(label).
			Style(s.Height(36), s.Padding(0, 18)).
			OnClick(func() { a.openReplayHighlights(id, true) })
	})
}

// The fan reuses the opening composition at a smaller scale. Register a
// single untransformed origin so the overlay can take all sleeves with it.
func (a *App) replayFan(id string, art []string, side float32, loading, playable bool) {
	ui.Column().Key("replay-fan").Style(s.Width(2.4*side), s.Height(228), s.NoShrink(true), s.Align(s.Center), s.Justify(s.Center), s.Gap(10)).Children(func() {
		var source ui.Element
		if playable && !loading {
			source = ui.ButtonBase().Label(locales.ReplayReelCoverKicker()).TabStop(false).Style(uikit.StPointerCursor).
				OnClick(func() { a.openReplayHighlights(id, true) })
		} else {
			source = ui.Box()
		}
		source.Style(s.Width(2.3*side), s.Height(side+20), s.NoShrink(true))
		if playable && !loading {
			ui.Effect(func() {
				a.watchReplayRevs()
				if a.activeReplayPeriodID() == id {
					a.replay.fanSource = source
				}
			})
			ui.OnCleanup(func() {
				if a.replay.fanSource == source {
					a.replay.fanSource = ui.Element{}
				}
			})
			source.Style(s.Invisible(func() bool {
				a.watchReplayRevs()
				return a.replay.fanSource == source && a.replay.stage != nil && a.replay.stage.Get() > 0 && a.replay.periodID == id
			}))
		}
		source.Children(func() {
			n := len(art)
			if loading {
				n = 3
			}
			for _, i := range []int{1, 2, 0} {
				if i >= n {
					continue
				}
				pos := replayFanPose(i, n, side)
				ui.Box().Key(i).Style(s.Position(s.Absolute), s.Top((side+20-pos.size)/2+pos.y), s.Left((side*2.3-pos.size)/2+pos.x),
					s.Width(pos.size), s.Height(pos.size), s.Rotate(pos.angle)).Children(func() {
					if loading {
						uikit.Skeleton(pos.size, pos.size).Style(s.Radius(pos.radius))
						return
					}
					a.replaySleeve(art[i], nil, pos.size, 320, func() float32 { return pos.radius })
				})
			}
		})
		if playable {
			if loading {
				uikit.Skeleton(144, 36).Style(s.Radius(radiusFull))
			} else {
				a.replayWatchButton(id)
			}
		}
	})
}

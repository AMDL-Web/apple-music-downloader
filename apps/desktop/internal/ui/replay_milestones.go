package ui

import (
	"cmp"
	"fmt"
	"strconv"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/ui/uikit"
	"amdl/apps/desktop/locales"
	"amdl/internal/domain"
)

// formatReplayMilestoneTitle formats a Replay milestone's threshold value with
// comma separators and localized unit labels across all shipped locales.
func formatReplayMilestoneTitle(m domain.ReplayMilestone) string {
	rawVal := strings.TrimSpace(m.Value)
	name := strings.TrimSpace(m.Name)
	kind := strings.ToLower(strings.TrimSpace(m.Kind))
	n, err := strconv.Atoi(strings.ReplaceAll(rawVal, ",", ""))
	if err != nil || n <= 0 {
		if (kind == "listen-time" || kind == "minutes") && m.ListenTimeInMinutes > 0 {
			return locales.ReplayCountMinutes(m.ListenTimeInMinutes)
		}
		return cmp.Or(name, rawVal)
	}
	switch kind {
	case "listen-time", "minutes":
		return locales.ReplayCountMinutes(n)
	case "song", "songs":
		return locales.CountSongs(n)
	case "artist", "artists":
		return locales.CountArtists(n)
	case "album", "albums":
		return locales.CountAlbums(n)
	default:
		return cmp.Or(name, formatCommaInt(n), rawVal)
	}
}

// replayMilestonesScreen renders the chronological Milestones Timeline and
// 3-column historical Top-3 snapshot (Artists / Songs / Albums at the exact
// moment each milestone was crossed) for #/replay/{periodId}/milestones.
func (a *App) replayMilestonesScreen(periodID string) {
	year := parseReplayPeriodYear(periodID)
	a.replayDrillInHeader(locales.ReplaySectionMilestones(), periodID)

	if year <= 0 {
		a.replayEmptyState(locales.ReplayEmptyNoSummary(), false)
		return
	}

	ui.DynamicOn(func() struct {
		loaded  bool
		loading bool
		err     string
		count   int
	} {
		_ = a.sig.revReplay.Get()
		_ = a.sig.revReplayUI.Get()
		if a.Store == nil {
			return struct {
				loaded, loading bool
				err             string
				count           int
			}{}
		}
		msSt := a.Store.Replay.Milestones[year]
		count := 0
		if msSt.Data != nil {
			count = len(msSt.Data.Milestones)
		}
		return struct {
			loaded, loading bool
			err             string
			count           int
		}{
			loaded:  msSt.Loaded,
			loading: msSt.Loading,
			err:     msSt.Err,
			count:   count,
		}
	}, func(st struct {
		loaded, loading bool
		err             string
		count           int
	}) {
		if a.Store == nil {
			return
		}
		msSt := a.Store.ReplayState().MilestonesYear(year)
		if st.loading && msSt.Data == nil {
			a.replayMilestonesSkeleton()
			return
		}
		if st.err != "" && msSt.Data == nil {
			a.replayErrorState(st.err)
			return
		}
		if msSt.Data == nil || len(msSt.Data.Milestones) == 0 {
			a.replayEmptyState(locales.LibraryNothingHere(), false)
			return
		}
		c := ui.Current()
		accent := replayAccentColor(periodID, year, a.isDark(c))
		sf := msSt.Data.Storefront

		ui.Column().Key("replay-milestones-timeline").Style(style.Width(style.Fill), style.Gap(0)).Children(func() {
			for i, snap := range msSt.Data.Milestones {
				isLast := i == len(msSt.Data.Milestones)-1
				a.replayMilestoneTimelineItem(periodID, year, sf, snap, i, isLast, accent)
			}
		})
	})
}

func (a *App) replayMilestoneTimelineItem(
	periodID string,
	year int,
	storefront string,
	snap domain.ReplayMilestoneSnapshot,
	idx int,
	isLast bool,
	accent style.Color,
) {
	inProgress := strings.Contains(strings.ToLower(snap.Status), "progress") || snap.DateReached == ""

	ui.Row().Key(fmt.Sprintf("ms-node-%d-%s", idx, snap.ID)).Style(
		style.Width(style.Fill),
		style.Gap(18),
		style.Align(style.Stretch),
	).Children(func() {
		// Left timeline rail (dot + vertical hairline spine).
		ui.Column().Style(style.Width(16), style.Align(style.Center), style.NoShrink(true)).Children(func() {
			dotCol := accent
			if inProgress {
				dotCol = adaptiveInk.Faint
			}
			ui.Box().Style(
				style.Width(10), style.Height(10),
				style.Margin(26, 0, 0, 0),
				style.Radius(radiusFull),
				style.Background(dotCol),
				style.NoShrink(true),
			)
			if !isLast {
				ui.Box().Style(
					style.Width(1),
					style.Grow(1),
					style.Margin(6, 0, 0, 0),
					style.Background(adaptiveInk.Line2),
				)
			}
		})

		// Right milestone content + 3-column historical snapshot.
		ui.Column().Style(
			style.Grow(1), style.Shrink(1), style.MinWidth(0),
			style.Padding(12, 0, 28, 0),
			style.Gap(14),
			style.When(func() bool { return !isLast }, style.BorderColor(adaptiveInk.Line), style.BorderWidth(0, 0, 1, 0)),
		).Children(func() {
			// Milestone header row.
			ui.Row().Style(style.Width(style.Fill), style.Gap(14), style.Align(style.Center)).Children(func() {
				a.replayMilestoneArtwork(snap.ReplayMilestone, 64, periodID, year)
				ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(4)).Children(func() {
					ui.Text(formatReplayMilestoneTitle(snap.ReplayMilestone)).Style(
						style.FontSize(17), style.FontWeight(700),
						style.TextColor(adaptiveInk.Fg),
						style.SingleLine(true), style.Ellipsis("…"),
					)
					ui.Row().Style(style.Gap(10), style.Align(style.Center), style.Wrap(true)).Children(func() {
						status := locales.ReplayMilestoneInProgress()
						if !inProgress {
							status = locales.ReplayMilestoneReached(snap.DateReached)
						}
						uikit.MetaText(status, 12).Style(style.TextColor(adaptiveInk.Muted))
						if snap.ListenTimeInMinutes > 0 {
							ui.Text("·").Style(style.FontSize(11), style.TextColor(adaptiveInk.Faint))
							uikit.MetaText(locales.ReplayCountMinutes(snap.ListenTimeInMinutes), 12).Style(style.TextColor(adaptiveInk.Faint))
						}
					})
				})
			})

			// 3-column historical Top-3 snapshot at milestone attainment.
			if len(snap.TopArtists) > 0 || len(snap.TopSongs) > 0 || len(snap.TopAlbums) > 0 {
				ui.Row().Style(style.Width(style.Fill), style.Gap(20), style.Align(style.Start), style.Wrap(true)).Children(func() {
					if len(snap.TopArtists) > 0 {
						a.replaySnapshotColumn(periodID, year, storefront, locales.ReplaySectionTopArtists(), "artist", snap.TopArtists)
					}
					if len(snap.TopSongs) > 0 {
						a.replaySnapshotColumn(periodID, year, storefront, locales.ReplaySectionTopSongs(), "song", snap.TopSongs)
					}
					if len(snap.TopAlbums) > 0 {
						a.replaySnapshotColumn(periodID, year, storefront, locales.ReplaySectionTopAlbums(), "album", snap.TopAlbums)
					}
				})
			}
		})
	})
}

func (a *App) replaySnapshotColumn(
	periodID string,
	year int,
	storefront string,
	heading string,
	kind string,
	refs []domain.ReplayMediaRef,
) {
	limit := min(len(refs), 3)
	radius := float32(radiusInner)
	if kind == "artist" {
		radius = radiusFull
	}
	ui.Column().Style(style.Grow(1), style.Basis(0), style.MinWidth(200), style.Gap(6)).Children(func() {
		uikit.Label(heading)
		for i := range limit {
			ref := refs[i]
			row := ui.ButtonBase().Key(fmt.Sprintf("snap-%s-%d-%s", kind, i, ref.ID)).
				Label(ref.Name).
				Style(
					style.Width(style.Fill),
					style.Padding(5, 6),
					style.Gap(8),
					style.Radius(radiusControl),
					style.Align(style.Center),
					uikit.StPointerCursor,
					style.Hover(style.Background(adaptiveInk.Wash)),
				)
			row.OnClick(func() {
				switch kind {
				case "artist":
					a.openReplayArtist(ref, storefront)
				case "song":
					a.playReplaySong(ref, storefront)
				default:
					a.openReplayAlbum(ref, storefront)
				}
			})
			row.Children(func() {
				a.replayArtwork(ref, 30, radius, periodID, year, "")
				ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(1)).Children(func() {
					ui.Text(ref.Name).Style(
						style.FontSize(12.5), style.FontWeight(600),
						style.TextColor(adaptiveInk.Fg),
						style.SingleLine(true), style.Ellipsis("…"),
					)
					if ref.ArtistName != "" && kind != "artist" {
						ui.Text(ref.ArtistName).Style(
							style.FontSize(11),
							style.TextColor(adaptiveInk.Muted),
							style.SingleLine(true), style.Ellipsis("…"),
						)
					}
				})
			})
		}
	})
}

func (a *App) replayMilestonesSkeleton() {
	ui.Column().Key("replay-milestones-skeleton").Style(style.Width(style.Fill), style.Gap(0)).Children(func() {
		for i := range 3 {
			isLast := i == 2
			ui.Row().Key(i).Style(style.Width(style.Fill), style.Gap(18), style.Align(style.Stretch)).Children(func() {
				// Left timeline rail matching replayMilestoneTimelineItem (16px wide, 10x10 dot + hairline spine).
				ui.Column().Style(style.Width(16), style.Align(style.Center), style.NoShrink(true)).Children(func() {
					uikit.Skeleton(10, 10).Style(
						style.Margin(26, 0, 0, 0),
						style.Radius(radiusFull),
						style.NoShrink(true),
					)
					if !isLast {
						ui.Box().Style(
							style.Width(1),
							style.Grow(1),
							style.Margin(6, 0, 0, 0),
							style.Background(adaptiveInk.Line2),
						)
					}
				})
				// Right milestone content + 3-column historical Top-3 snapshot.
				ui.Column().Style(
					style.Grow(1), style.Shrink(1), style.MinWidth(0),
					style.Padding(12, 0, 28, 0),
					style.Gap(14),
					style.When(func() bool { return !isLast }, style.BorderColor(adaptiveInk.Line), style.BorderWidth(0, 0, 1, 0)),
				).Children(func() {
					ui.Row().Style(style.Width(style.Fill), style.Gap(14), style.Align(style.Center)).Children(func() {
						uikit.Skeleton(64, 64).Style(style.Radius(radiusControl), style.NoShrink(true))
						ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(6)).Children(func() {
							uikit.Skeleton(180, 20)
							uikit.Skeleton(132, 14)
						})
					})
					ui.Row().Style(style.Width(style.Fill), style.Gap(20), style.Align(style.Start), style.Wrap(true)).Children(func() {
						for j := range 3 {
							ui.Column().Key(j).Style(style.Grow(1), style.Basis(0), style.MinWidth(200), style.Gap(6)).Children(func() {
								uikit.Skeleton(76, 13)
								for k := range 3 {
									artRad := float32(radiusInner)
									if j == 0 {
										artRad = radiusFull
									}
									ui.Row().Key(k).Style(style.Width(style.Fill), style.Padding(5, 6), style.Gap(8), style.Align(style.Center)).Children(func() {
										uikit.Skeleton(30, 30).Style(style.Radius(artRad), style.NoShrink(true))
										ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(3)).Children(func() {
											uikit.Skeleton(float32(92+(k*23)%44), 14)
											if j != 0 {
												uikit.Skeleton(float32(64+(k*19)%32), 12)
											}
										})
									})
								}
							})
						}
					})
				})
			})
		}
	})
}

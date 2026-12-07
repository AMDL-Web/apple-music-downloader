package ui

import (
	"fmt"
	"strings"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/widgets"
	"amdl/apps/desktop/locales"
	"amdl/internal/domain"
	"amdl/internal/format"
	"github.com/egoist/mygo/ui"
)

// hero is the band of the download under way: the cover, the album in big
// type, its album bar and the percent, all in the album's colors.
func (a *App) hero(c *ui.Context, k *Tokens, j *store.Job, compact bool) {
	size := float32(heroCover)
	var video *ui.VideoPlayer
	if compact {
		size = heroCoverBarred
	} else {
		video = a.motionPlayer(c, j.MotionArtworkURL)
	}
	pal := jobPalette(j, video != nil)
	hc := a.heroInk(c, pal, k)
	// The words line up with the cover at its top and its bottom: the names
	// at the top, the bar at the bottom, the percent and the buttons as well.
	ui.Row(c).Padding(18, 28, 24, 28).Gap(28).AlignItems(ui.Stretch).Children(func() {
		a.heroCover(c, j, func() ui.Element {
			return widgets.Cover{Image: a.Art.Get(j.ArtworkURL, int(size*2)), Placeholder: pal.Bg, Size: size, Radius: radiusCover, Color: 1, Shadow: 1, Video: video}.Show(c)
		})
		// A compact cover is as tall as the words beside it need, with room
		// to spare: they spread over its height.
		names := ui.Column(c).Grow(1).Shrink(1).MinWidth(0).Gap(10).Justify(ui.SpaceBetween)
		if w := names.LayoutBounds().W; w > 0 {
			a.heroNamesW[heroNow] = w
		}
		if compact {
			names.Height(size)
		}
		names.Children(func() {
			ui.Column(c).Gap(10).MinWidth(0).Children(func() { a.heroNames(c, k, j, "", hc, compact, a.heroNamesW[heroNow]) })
			ui.Column(c).MaxWidth(600).Gap(6).Margin(6, 0, 0, 0).Children(func() {
				al, resolving := a.jobAlbum(j)
				widgets.AlbumBar{Album: al, Completed: k.OK, Skipped: k.Skip, Failed: k.Bad, Cancelled: k.Muted, Working: hc.accent,
					Live: hc.title.Alpha(0.38), Track: hc.title.Alpha(0.16), Resolving: resolving, Still: a.scrolling(c), Height: 10}.Show(c, "hero-bar")
				ui.Row(c).Children(func() {
					metaText(c, a.heroProgressText(j), 11.5).TextColor(hc.meta)
					ui.Spacer(c)
					metaText(c, a.heroRateText(c, j), 11.5).TextColor(hc.meta)
				})
			})
		})
		// A narrow page has no room for the percent and the buttons: the
		// cover opens the page, and the row's menu pauses.
		if a.compact {
			return
		}
		ui.Column(c).AlignItems(ui.End).Gap(10).Justify(ui.SpaceBetween).Shrink(0).Children(func() {
			// The number keeps the room of three digits, so reaching 100
			// takes nothing from the title beside it.
			ui.Box(c).Children(func() {
				percent := func(digits string, shown bool) {
					row := ui.Row(c).AlignItems(ui.Baseline)
					if !shown {
						row.Invisible()
					} else {
						row.Absolute().Top(0).Right(0)
					}
					row.Children(func() {
						display(c, digits, 64).LetterSpacing(-1.9).TextColor(hc.title).FontFeatures("tnum")
						ui.Text(c, "%").FontSize(26).FontWeight(700).TextColor(hc.meta)
					})
				}
				percent("100", false)
				percent(fmt.Sprint(j.Percent()), true)
			})
			ui.Row(c).Gap(8).Children(func() {
				if button(c, k, buttonOnArt, cancelWord(j), nil).Clicked() {
					a.Store.Cancel(j.ID)
				}
				if artButton(c, locales.ActionDetails(), hc.title, hc.ink).Clicked() {
					a.openingFrom(heroFrom(j))
					a.OpenJob(j.ID)
				}
			})
		})
	})
}

// The queue hero's cover and title, each at its size in a narrow window.
// heroCoverBarred is the compact cover of the hero with a stage bar under
// its names, as tall as they are on the systems' fonts with room to spare:
// they spread over its height.
const (
	heroCover, heroCoverCompact = 196, 88
	heroCoverBarred             = 132
	heroTitle, heroTitleCompact = 42, 24
	heroBy                      = 15
)

// The queue's two heroes: the download running now and, while nothing
// runs, the latest one that finished (heroNamesW).
const (
	heroNow = iota
	heroLatest
)

// heroFrom names the queue hero showing j, which the album page opens from
// (openingFrom).
func heroFrom(j *store.Job) string { return "hero:" + j.ID }

// heroInk is the queue hero's text colors over pal, easing from the last
// palette while the queue is the screen shown, not the one the album page
// moves over.
func (a *App) heroInk(c *ui.Context, pal Palette, k *Tokens) heroColors {
	hc := heroColorsFor(pal, k)
	if a.Screen == ScreenQueue {
		hc = hc.eased(c)
	}
	return hc
}

// heroNames are the queue hero's label, if it has one, title, artists and
// tags, which fly to the album page's as it opens from the hero
// (flySource); the title breaks at width (titleBreak).
func (a *App) heroNames(c *ui.Context, k *Tokens, j *store.Job, kicker string, hc heroColors, compact bool, width float32) {
	from := heroFrom(j)
	if kicker != "" {
		a.flySourceLabel(label(c, k, kicker).TextColor(hc.label), from, partKicker, kicker, hc.label)
	}
	size, lines, title := float32(heroTitle), 2, titleBreak(c, j.Name(), heroTitle, width)
	if width <= 0 {
		// Not laid out yet: the title breaks once it is, and a hero with
		// nothing moving would else not be built again.
		c.AnimationFrame()
	}
	if compact {
		size, lines, title = heroTitleCompact, 1, j.Name()
	}
	a.flySourceText(c, func() ui.Element {
		return display(c, title, size).TextColor(hc.title).MaxLines(lines).Ellipsis("…")
	}, displaySpan(j.Name(), size), from, partTitle, hc.title, lines)
	ui.Row(c).Gap(10).AlignItems(ui.Center).MinWidth(0).Children(func() {
		a.flySourceText(c, func() ui.Element {
			return ui.Text(c, j.By()).FontSize(heroBy).TextColor(hc.meta).SingleLine().Ellipsis("…").Shrink(1).MinWidth(0)
		}, ui.Span{Text: j.By(), Size: heroBy}, from, partArtist, hc.meta, 1)
		ui.Row(c).Gap(10).AlignItems(ui.Center).Shrink(0).Children(func() {
			if q := jobQuality(j); q != "" {
				a.flySourceTag(tag(c, k, q, isHiRes(q), hc.meta), from, q, isHiRes(q), hc.meta)
			}
			if n := a.heroTrackCount(j); n > 0 {
				// The page has no place for it: it fades with the queue.
				tag(c, k, locales.CountTracks(n), false, hc.meta)
			}
			if badge := jobALACWarningBadge(j); badge != "" {
				warnTag(c, k, badge)
			}
		})
	})
}

func jobALACWarningBadge(j *store.Job) string {
	if j == nil {
		return ""
	}
	patchedOnly := false
	for i := range j.Items {
		if j.Items[i].Status != domain.ItemCompleted {
			continue
		}
		if j.Items[i].ALACDamage.HasEscapeDamage() {
			return locales.AlbumBadgeALACDamaged()
		}
		if j.Items[i].ALACDamage.HasDamage() {
			patchedOnly = true
		}
	}
	if patchedOnly {
		return locales.AlbumBadgeALACPatched()
	}
	return ""
}

// heroTrackCount returns the track count shown on the hero tag: for a completed
// record run (such as a "Download the rest" follow-up run), prefer the full
// record track count so the hero agrees with the queue row below it.
func (a *App) heroTrackCount(j *store.Job) int {
	n := j.TotalItems
	if j.Status == domain.JobCompleted && j.ResourceID != "" {
		if r := a.rowRecord(j); r != nil {
			n = max(n, r.TrackCount(), r.TracksDone)
		}
	}
	return n
}

func (a *App) heroProgressText(j *store.Job) string {
	parts := []string{locales.QueueHeroProgress(j.Done(), locales.CountTracks(j.TotalItems))}
	var down, dec int
	for _, it := range j.Items {
		switch it.Status {
		case domain.ItemDownloading:
			down++
		case domain.ItemDecrypting:
			dec++
		}
	}
	if down > 0 {
		parts = append(parts, locales.QueueHeroDownloadingCount(down))
	}
	if dec > 0 {
		parts = append(parts, locales.QueueHeroDecryptingCount(dec))
	}
	if j.TotalItems == 0 {
		return locales.QueueHeroResolvingLink()
	}
	return strings.Join(parts, " · ")
}

func (a *App) heroRateText(c *ui.Context, j *store.Job) string {
	var parts []string
	if sp := j.ShownSpeed(c.Now()); sp > 0 {
		parts = append(parts, locales.QueueHeroAvgRate(format.Rate(sp)))
	}
	if r := locales.FormatRemaining(j.Remaining); r != "" {
		parts = append(parts, locales.PanelTimeLeft(r))
	}
	return strings.Join(parts, " · ")
}

// heroCover makes a hero's cover open the job's detail, as its Details
// button does, lifting a little under the pointer; the cover flies to the
// album page's. Another job's cover is another element, which takes
// nothing over from this one, as its motion cover fading out.
func (a *App) heroCover(c *ui.Context, j *store.Job, show func() ui.Element) {
	b := ui.ButtonBase(c.Key("hero-cover:" + j.ID)).Label(locales.TileOpenItem(j.Name()))
	scale := float32(1)
	if b.Hovered() {
		scale = 1.02
	}
	if b.Clicked() {
		a.openingFrom(heroFrom(j))
		a.OpenJob(j.ID)
	}
	b.AlignSelf(ui.Center).Cursor(ui.CursorPointer).AnimatePose(ui.Pose{Scale: scale}, ui.Snappy).Children(func() {
		a.flySourceCover(show(), heroFrom(j), radiusCover, 1, 0, 1)
	})
}

package ui

import (
	"fmt"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/widgets"
	"amdl/apps/desktop/locales"
	"amdl/internal/domain"
	"amdl/internal/format"
)

// hero is the band of the download under way: the cover, the album in big
// type, its album bar and the percent, all in the album's colors.
func (a *App) hero(initial *store.Job, compact bool) {
	jobID := initial.ID
	curJob := func() *store.Job {
		if j := a.Store.Job(jobID); j != nil {
			return j
		}
		return initial
	}
	phone := ui.Untrack(a.isPhone)
	size := float32(heroCover)
	if phone {
		size = heroCoverPhone
	} else if compact {
		size = heroCoverBarred
	}
	c := ui.Current()
	hcLive := a.newHeroColorsLive(c, func() heroColors {
		_ = a.sig.revJobStatus.Get()
		j := curJob()
		hasVideo := !compact && a.motionShown(j.MotionArtworkURL)
		return heroColorsFor(jobPalette(j, hasVideo), a.rawTokens(c))
	})
	renderCover := func() {
		a.heroCover(curJob, size, compact, func() ui.Element {
			return widgets.ShowCover(func() widgets.Cover {
				_ = a.sig.revJobStatus.Get()
				j := curJob()
				var video *ui.VideoPlayer
				if !compact {
					video = a.motionPlayer(j.MotionArtworkURL)
				}
				pal := jobPalette(j, video != nil)
				return widgets.Cover{
					ArtTemplate: j.ArtworkURL,
					ArtPx:       int(size * 2),
					HoldArt:     a.holdArt,
					ArtKey:      artKey,
					Placeholder: pal.Bg,
					Size:        size,
					Radius:      radiusCover,
					Color:       1,
					Shadow:      1,
					Video:       video,
					HoldVideo:   a.holdMotion,
				}
			})
		})
	}
	renderProgress := func(fullWidth bool) {
		colAttrs := []s.Attr{s.Gap(6), s.Margin(6, 0, 0, 0), s.MaxWidth(600)}
		if fullWidth {
			colAttrs = []s.Attr{s.Width(s.Fill), s.Gap(8)}
		}
		ui.Column().Style(colAttrs...).Children(func() {
			widgets.ShowAlbumBar("hero-bar", func() widgets.AlbumBar {
				_ = a.jobRev(jobID)
				_ = a.sig.revJobStatus.Get()
				j := curJob()
				al, resolving := a.jobAlbum(j)
				workCol := hcLive.accent.Get()
				if jobWaitSummary(j, a.uiCtx().Now()) != "" {
					workCol = adaptiveInk.Warn
				}
				return widgets.AlbumBar{
					Album:     al,
					Completed: adaptiveInk.OK,
					Skipped:   adaptiveInk.Skip,
					Failed:    adaptiveInk.Bad,
					Cancelled: adaptiveInk.Muted,
					Working:   workCol,
					Live:      hcLive.title.Get().Alpha(0.38),
					Track:     hcLive.title.Get().Alpha(0.16),
					Resolving: resolving,
					Still:     a.scrolling(),
					Height:    10,
				}
			})
			// Single-line caption row (0px height change): append active
			// slow/timeout summary inline beside finished count with
			// single-line ellipsis.
			type progressLine struct {
				text string
				warn bool
			}
			progMemo := ui.NewMemo(func() progressLine {
				_ = a.jobRev(jobID)
				_ = a.sig.revJobStatus.Get()
				_ = a.sig.etaTick.Get()
				j := curJob()
				return progressLine{
					text: a.heroProgressText(j),
					warn: jobWaitSummary(j, a.uiCtx().Now()) != "",
				}
			})
			rateMemo := ui.NewMemo(func() string {
				_ = a.jobRev(jobID)
				_ = a.sig.revJobStatus.Get()
				_ = a.sig.etaTick.Get()
				return a.heroRateText(curJob())
			})
			ui.Row().Style(s.Width(s.Fill), s.Gap(8), s.Align(s.Center)).Children(func() {
				metaTextFn(func() string {
					return progMemo.Get().text
				}, 11.5).Style(
					s.TextColor(func() s.Color {
						if progMemo.Get().warn {
							return adaptiveInk.Warn
						}
						return hcLive.meta.Get()
					}),
					s.SingleLine(true), s.Ellipsis("…"), s.Shrink(1), s.MinWidth(0),
				)
				ui.Spacer()
				metaTextFn(rateMemo.Get, 11.5).Style(s.TextColor(hcLive.meta.Get), s.SingleLine(true), s.NoShrink(true))
			})
		})
	}
	if phone {
		// On phones, pair the cover with title/artist/tags above a full-width
		// progress band so neither the metadata nor the ETA row feels cramped.
		ui.Column().Style(s.Width(s.Fill), s.Padding(20, 16, 18, 16), s.Gap(14)).Children(func() {
			ui.Row().Style(s.Width(s.Fill), s.Gap(14), s.Align(s.Center)).Children(func() {
				renderCover()
				names := ui.Column().Style(s.Grow(1), s.Shrink(1), s.MinWidth(0), s.Gap(8))
				namesW := ui.NewSignal(a.heroNamesW[heroNow])
				namesSize := names.Size()
				ui.Watch(namesSize.Get, func(sz ui.Size, _ ui.Size) {
					if sz.Width > 0 {
						a.heroNamesW[heroNow] = sz.Width
						namesW.Set(sz.Width)
					}
				})
				names.Children(func() {
					a.heroNames(curJob, func() string { return "" }, hcLive, compact, namesW)
				})
			})
			renderProgress(true)
		})
		return
	}
	padTop, padX, padBot, gap := float32(18), float32(28), float32(24), float32(28)
	// The words line up with the cover at its top and its bottom: the names
	// at the top, the bar at the bottom, the percent and the buttons as well.
	ui.Row().Style(s.Padding(padTop, padX, padBot, padX), s.Gap(gap), s.Align(s.Stretch)).Children(func() {
		renderCover()
		// A compact cover is as tall as the words beside it need, with room
		// to spare: they spread over its height.
		attrs := []s.Attr{s.Grow(1), s.Shrink(1), s.MinWidth(0), s.Gap(10), s.Justify(s.SpaceBetween)}
		if compact {
			attrs = append(attrs, s.Height(size))
		}
		names := ui.Column().Style(attrs...)
		namesW := ui.NewSignal(a.heroNamesW[heroNow])
		namesSize := names.Size()
		ui.Watch(namesSize.Get, func(sz ui.Size, _ ui.Size) {
			if sz.Width > 0 {
				a.heroNamesW[heroNow] = sz.Width
				namesW.Set(sz.Width)
			}
		})
		names.Children(func() {
			ui.Column().Style(s.Gap(10), s.MinWidth(0)).Children(func() {
				a.heroNames(curJob, func() string { return "" }, hcLive, compact, namesW)
			})
			renderProgress(false)
		})
		// A narrow page has no room for the percent and the buttons: the
		// cover opens the page, and the row's menu pauses.
		ui.Show(func() bool {
			return !a.isCompact()
		}, func() {
			pctMemo := ui.NewMemo(func() int {
				_ = a.jobRev(jobID)
				_ = a.sig.revJobStatus.Get()
				return curJob().Percent()
			})
			ui.Column().Style(s.Align(s.End), s.Gap(10), s.Justify(s.SpaceBetween), s.NoShrink(true), a.heroSideOpacity(heroFrom(initial))).Children(func() {
				// The number keeps the room of three digits, so reaching 100
				// takes nothing from the title beside it.
				ui.Box().Children(func() {
					ui.Row().Style(s.Align(s.Baseline), s.Invisible(true)).Children(func() {
						display("100", 64).Style(s.LetterSpacing(-1.9), s.FontFeatures("tnum"))
						ui.Text("%").Style(s.FontSize(26), s.FontWeight(700))
					})
					ui.Row().Style(s.Align(s.Baseline), s.Position(s.Absolute), s.Top(0), s.Right(0)).Children(func() {
						ui.Textf("%d", pctMemo).Style(displayStyle(64), s.LetterSpacing(-1.9), s.TextColor(hcLive.title.Get), s.FontFeatures("tnum"))
						ui.Text("%").Style(s.FontSize(26), s.FontWeight(700), s.TextColor(hcLive.meta.Get))
					})
				})
				ui.Row().Style(s.Gap(8)).Children(func() {
					ui.DynamicOn(func() string {
						_ = a.sig.revJobStatus.Get()
						return cancelWord(curJob())
					}, func(word string) {
						button(buttonOnArt, word, nil).OnClick(func() {
							a.Store.Cancel(jobID)
							a.Sync()
						})
					})
					b := ui.ButtonBase().Style(
						s.Height(30), s.Padding(0, 12, 0, 12), s.Radius(radiusControl),
						s.Align(s.Center), s.Justify(s.Center),
						s.Background(hcLive.title.Get), s.Hover(s.Opacity(0.92)), s.Cursor(s.CursorPointer),
					).OnClick(func() {
						a.openingFrom(heroFrom(curJob()))
						a.OpenJob(jobID)
					})
					b.Children(func() {
						ui.Text(locales.ActionDetails()).Style(s.FontSize(12.5), s.FontWeight(650), s.TextColor(hcLive.ink.Get), s.SingleLine(true))
					})
				})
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
	heroCoverPhone              = 88
	heroCoverLatestPhone        = 84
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

// The progress/size column has no counterpart in the detail header.
// A title unwrapping into that space has to clear it in both directions,
// even on return when the queue is revealed earlier in the crossfade.
func (a *App) heroSideOpacity(from string) s.Attr {
	return ui.LiveOpacity(func() float32 {
		_ = a.sig.fly.Get()
		f := &a.fly
		if !f.moving || f.still || f.from != from || !f.words[partTitle].joinsLine() {
			return 1
		}
		return 1 - smoothstep(0, crossover+.10, f.q)
	})
}

// heroNames are the queue hero's label, if it has one, title, artists and
// tags, which fly to the album page's as it opens from the hero
// (flySource); the title breaks at width (titleBreak).
func (a *App) heroNames(curJob func() *store.Job, kickerFn func() string, hc heroColorsLive, compact bool, widthSig *ui.Signal[float32]) {
	from := heroFrom(curJob())
	if a.PageMotion {
		// A cold title can need several font matches. Space those out
		// after the queue paints, stopping when the user moves on.
		c := a.uiCtx()
		step := 0
		ui.OnFrame(func(ui.Frame) bool {
			if a.Screen != ScreenQueue || c.WindowHidden().Peek() || a.scrolling() {
				return false
			}
			step++
			if step <= 2 {
				return true
			}
			j := curJob()
			head := pageHero(a.pageWidth(), compact)
			title := j.Name()
			switch step {
			case 3:
				c.ShapeText(title, displayStyleFor(title, head.titleFor(title)), 0)
			case 4:
				head.artistHeight(c, j.By())
			case 5:
				head.titleHeightBudget(c, j.By())
			case 6:
				size := head.titleSizeForWidth(c, title)
				c.ShapeText(title, displayStyleFor(title, size), 0)
			default:
				head.titleSize(c, title, j.By())
				return false
			}
			return true
		})
	}
	ui.Show(func() bool {
		_ = a.sig.revJobStatus.Get()
		return kickerFn() != ""
	}, func() {
		el := labelFn(func() string {
			_ = a.sig.revJobStatus.Get()
			return kickerFn()
		}).Style(s.TextColor(hc.label.Get))
		a.inScreen(ScreenQueue, func() {
			a.flySourceLabelFn(el, from, partKicker, kickerFn, hc.label.Get)
		})
	})
	size, lines := float32(heroTitle), 2
	if compact {
		size, lines = heroTitleCompact, 1
	}
	a.inScreen(ScreenQueue, func() {
		a.flySourceTextFn(func() ui.Element {
			return ui.Text(func() string {
				_ = a.sig.revJobStatus.Get()
				name := curJob().Name()
				if compact {
					return name
				}
				return titleBreakWith(a.uiCtx(), name, heroTitle, widthSig.Get())
			}).Style(
				s.Dynamic(func() s.Attr {
					_ = a.sig.revJobStatus.Get()
					return displayStyleFor(curJob().Name(), size)
				}),
				s.TextColor(hc.title.Get), s.MaxLines(lines), s.Ellipsis("…"),
			)
		}, func() ui.Span {
			return displaySpan(curJob().Name(), size)
		}, from, partTitle, hc.title.Get, lines)
	})
	renderArtist := func() {
		a.inScreen(ScreenQueue, func() {
			byline := a.jobByline(curJob)
			// Resolve the inline link color at paint time. Binding animated
			// palette values per run invalidates shaping on each color change.
			c := ui.Current()
			ui.Themed(func() *ui.Theme { return c.Theme().WithAccent(hc.meta.Get()) }).
				Style(s.Background(s.Transparent), s.Shrink(1), s.MinWidth(0)).Children(func() {
				a.flySourceTextFn(func() ui.Element {
					return a.artistText(byline, func() s.Color { return s.Palette.Accent }).Style(s.FontSize(heroBy))
				}, func() ui.Span {
					return ui.Span{Text: byline().text, Style: s.FontSize(heroBy)}
				}, from, partArtist, hc.meta.Get, 1)
			})
		})
	}
	renderTags := func(wrap bool) {
		tagGap := float32(10)
		attrs := []s.Attr{s.Align(s.Center)}
		if wrap {
			tagGap = 6
			attrs = append(attrs, s.Wrap(true), s.MaxWidth(s.Fill))
		} else {
			attrs = append(attrs, s.NoShrink(true))
		}
		attrs = append(attrs, s.Gap(tagGap))
		ui.Row().Style(attrs...).Children(func() {
			type heroTagsKey struct {
				quality, tracks, alac, fb string
				fbWarn                    bool
			}
			ui.DynamicOn(func() heroTagsKey {
				_ = a.sig.revJobStatus.Get()
				_ = a.sig.revRecords.Get()
				j := curJob()
				fb, fbWarn := jobFallbackBadge(j)
				return heroTagsKey{
					quality: jobQuality(j),
					tracks:  fmt.Sprint(a.heroTrackCount(j)),
					alac:    jobALACWarningBadge(j),
					fb:      fb,
					fbWarn:  fbWarn,
				}
			}, func(vals heroTagsKey) {
				j := curJob()
				if q := vals.quality; q != "" {
					hi := isHiRes(q)
					a.inScreen(ScreenQueue, func() {
						a.flySourceTagFn(tagFn(q, hi, hc.meta.Get), from, func() string { return q }, func() bool { return hi }, hc.meta.Get)
					})
				}
				if badge := vals.alac; badge != "" {
					el := warnTag(badge)
					a.inScreen(ScreenQueue, func() {
						a.flySourcePillFn(el, from, partALAC, func() string { return badge }, func() bool { return true }, hc.meta.Get)
					})
					a.flyHeroUnpairedPill(el, from, partALAC)
				}
				if badge := vals.fb; badge != "" {
					var el ui.Element
					if vals.fbWarn {
						el = warnTag(badge)
					} else {
						el = tagFn(badge, false, hc.meta.Get)
					}
					fbWarn := vals.fbWarn
					a.inScreen(ScreenQueue, func() {
						a.flySourcePillFn(el, from, partFallback, func() string { return badge }, func() bool { return fbWarn }, hc.meta.Get)
					})
					a.flyHeroUnpairedPill(el, from, partFallback)
				}
				n := a.heroTrackCount(j)
				if n > 0 {
					trail := ui.Row().Key("hero-tags-trail").Style(s.Gap(tagGap), s.Align(s.Center), s.NoShrink(true))
					a.flyHeroTrailTags(trail, from)
					trail.Children(func() {
						// The page has no place for it: it rides beside the
						// preceding status pills and fades with the queue.
						tagFn(locales.CountTracks(n), false, hc.meta.Get)
					})
				}
			})
		})
	}
	ui.DynamicOn(a.isPhone, func(phone bool) {
		if phone {
			// Give the artist its own full-width line above wrapped badges so
			// codec/count pills never crush the artist name on narrow phones.
			ui.Column().Style(s.Gap(6), s.MinWidth(0), s.Width(s.Fill)).Children(func() {
				renderArtist()
				renderTags(true)
			})
			return
		}
		ui.Row().Style(s.Gap(10), s.Align(s.Center), s.MinWidth(0)).Children(func() {
			renderArtist()
			renderTags(false)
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

func jobFallbackBadge(j *store.Job) (string, bool) {
	if j == nil {
		return "", false
	}
	var downCodecs, latCodecs []string
	for i := range j.Items {
		it := &j.Items[i]
		if it.Status != domain.ItemCompleted || !it.CodecFallback.HasFallback() {
			continue
		}
		if it.CodecFallback.IsLossyDowngrade() {
			downCodecs = append(downCodecs, it.CodecFallback.ActualCodec)
		} else {
			latCodecs = append(latCodecs, it.CodecFallback.ActualCodec)
		}
	}
	return formatFallbackBadge(downCodecs, latCodecs)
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
	if j.TotalItems == 0 {
		return locales.QueueHeroResolvingLink()
	}
	parts := []string{locales.QueueHeroProgress(j.Done(), locales.CountTracks(j.TotalItems))}
	if wait := jobWaitSummary(j, a.uiCtx().Now()); wait != "" {
		parts = append(parts, wait)
		return strings.Join(parts, " · ")
	}
	down, dec := j.ActiveCounts()
	if down > 0 {
		parts = append(parts, locales.QueueHeroDownloadingCount(down))
	}
	if dec > 0 {
		parts = append(parts, locales.QueueHeroDecryptingCount(dec))
	}
	return strings.Join(parts, " · ")
}

func (a *App) heroRateText(j *store.Job) string {
	c := a.uiCtx()
	var parts []string
	if sp := j.ShownSpeed(c.Now()); sp > 0 {
		parts = append(parts, locales.QueueHeroAvgRate(format.Rate(sp)))
	}
	if r := locales.FormatRemaining(j.RemainingAt(c.Now())); r != "" {
		parts = append(parts, locales.PanelTimeLeft(r))
	}
	return strings.Join(parts, " · ")
}

// heroCover makes a hero's cover open the job's detail, as its Details
// button does, lifting a little under the pointer; the cover flies to the
// album page's. Another job's cover is another element, which takes
// nothing over from this one, as its motion cover fading out.
func (a *App) heroCover(curJob func() *store.Job, size float32, compact bool, show func() ui.Element) {
	j0 := curJob()
	jobID := j0.ID
	from := heroFrom(j0)
	b := ui.ButtonBase().Key("hero-cover:"+jobID).Label(func() string {
		_ = a.sig.revJobStatus.Get()
		return locales.TileOpenItem(curJob().Name())
	}).Style(
		s.AlignSelf(s.Center), s.Cursor(s.CursorPointer),
		s.Hover(s.Scale(1.02)),
		ui.Animate(&ui.Transition{Pose: true, Animation: ui.Snappy}),
	)
	b.OnClick(func() {
		a.openingFrom(from)
		a.OpenJob(jobID)
	})
	b.Children(func() {
		// While ScreenAlbum flies to/from a single-job hero without recentWall,
		// keep the resting cover shadow behind queue-toolbar (matching rest
		// paint order) as ScreenAlbum's flying cover hands its shadow back, so
		// the bright active tab pill never darkens and flashes on unmount.
		ui.Box().Key("hero-cover-shadow").PassThrough(true).Style(
			s.Position(s.Absolute), s.Top(0), s.Left(0), s.Right(0), s.Bottom(0),
			s.Radius(radiusCover),
			s.Shadow(func() []s.BoxShadow {
				_ = a.sig.fly.Get()
				_ = a.sig.revThemes.Get()
				_ = a.sig.revThemeDraft.Get()
				f := &a.fly
				if !f.moving || f.still || !f.ready || f.from != from || f.paired[partCover] != flies {
					return nil
				}
				active, over := f.queueToolbarShadowHandoff(ThemeHasWallpaper(a.activeThemeDef()))
				if !active {
					return nil
				}
				k := 1 - over
				if k <= 0.001 {
					return nil
				}
				return []s.BoxShadow{{Y: k * size / 8, Blur: k * size / 3, Color: s.RGBA(0, 0, 0, 0.45*k)}}
			}),
		)
		a.inScreen(ScreenQueue, func() {
			a.flySourceCoverFn(show(), from, radiusCover, nil, nil, func() float32 { return 1 }, func() bool {
				return !compact && a.motionActive(curJob().MotionArtworkURL)
			})
		})
	})
}

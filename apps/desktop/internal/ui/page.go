package ui

import (
	"cmp"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/region"
	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/widgets"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/domain"
	"amdl/internal/format"
)

// OpenAlbum shows the page of the record an album or playlist hit stands
// for, which reads its songs; Back returns to the screen it was opened from.
// The page is its record's from wherever it opens: its state, track counts
// and region come from the record, and a run of it only adds the figures
// that are live while it works.
func (a *App) OpenAlbum(h client.SearchHit) { a.openAlbumFrom(h, store.PageSource{}) }

// openAlbumFrom is OpenAlbum reading the songs from from.
func (a *App) openAlbumFrom(h client.SearchHit, from store.PageSource) {
	s := a.Store
	a.openedByJob = false
	a.fromLibraryAlbum = false
	ref := domain.ResourceRef{Kind: store.PageKind(h), ID: h.ID}
	s.OpenAlbumFrom(h, from)
	job := s.AlbumJob(ref.Kind, ref.ID)
	// A run is the page only of an album whose record wants it whole: of one
	// downloaded in part (!WantedAll), the run holds just the songs added by
	// hand, queued or finished (1 of 1), so the page shows the album and its
	// record's share, with the rest to add. A whole-album record whose run
	// partially failed keeps its run so failed tracks, progress, activity, and
	// Retry/Remove remain visible.
	if s.Job(job) != nil {
		hit := a.albumPageHit(&s.Search.Album)
		if r := s.HitRecord(hit); r != nil && !r.WantedAll {
			if mark, _ := s.HitMark(hit); mark == store.MarkPartial {
				job = ""
			}
		}
	}
	a.openPage(ref, job)
	if job != "" {
		s.OpenDetail(job)
	} else {
		s.CloseDetail()
	}
	a.push(ScreenAlbum)
}

// OpenJob shows the page of the record run id is a run of: an album's or a
// playlist's with its songs, else the run's own page. Back returns to the
// screen it was opened from.
func (a *App) OpenJob(id string) {
	s := a.Store
	a.openedByJob = true
	a.fromLibraryAlbum = false
	j := s.Job(id)
	h, album := s.JobAlbum(j)
	if j.IsMusicVideo() && a.fly.next != heroFrom(j) {
		// The queue thumbnail is cropped square; don't stretch it into
		// the full poster during a shared-element transition.
		a.fly.next = ""
	}
	a.openPage(domain.ResourceRef{Kind: store.PageKind(h), ID: h.ID}, id)
	if album {
		s.OpenAlbum(h)
	} else {
		s.CloseAlbum()
	}
	s.OpenDetail(id)
	a.push(ScreenAlbum)
}

// openPage notes the album and the download the page opens on: another
// pair opens at the top of its songs, and a download of the album that
// starts later takes the page (followAlbumJob).
func (a *App) openPage(album domain.ResourceRef, job string) {
	f := &a.fly
	f.from, f.next, f.closeDetail = f.next, "", false
	if a.Screen != ScreenAlbum {
		// Setup leaves the window to the page at once.
		f.under, f.instant = a.Screen, a.Screen == ScreenSetup
		f.grow = a.growsFromPage(f.from) && a.PageMotion && !f.still && !f.instant
		f.growFrom, f.growRadius = ui.Rect{}, 0
		a.discReveal.reset()
		if a.PageMotion && !f.instant {
			a.beginMotionCapture("Album open", max(650*time.Millisecond, time.Duration(a.tune.In*2.2)*time.Millisecond))
		}
	}
	if key := album.ID + "\x00" + job; key != a.pageKey {
		a.pageKey = key
		a.discReveal.reset()
		if st := a.scrolls["album"]; st != nil {
			st.ScrollTo(0, 0)
			a.scrollSeen["album"] = 0
		}
		if a.albumList != nil {
			a.albumList.ScrollTo(0, 0)
		}
	}
	a.albumSeen = ""
	if album.ID != "" {
		a.albumSeen = a.Store.AlbumJob(album.Kind, album.ID)
	}
}

// followAlbumJob moves the page to the album's download when that changes:
// one started from the page, or the next one after the shown one was
// deleted. The download the page opened on stays beside a newer one that
// already ran.
func (a *App) followAlbumJob() {
	s := a.Store
	p := &s.Search.Album
	if p.ID == "" {
		return
	}
	if !a.openedByJob && p.Status == store.SearchReady {
		if j := s.Detail(); j != nil && j.Status == domain.JobCompleted {
			hit := a.albumPageHit(p)
			if r := s.HitRecord(hit); r != nil && !r.WantedAll {
				if mark, _ := s.HitMark(hit); mark == store.MarkPartial {
					s.CloseDetail()
					return
				}
			}
		}
	}
	if id := s.AlbumJob(p.Kind(), p.ID); id != a.albumSeen {
		a.albumSeen = id
		if id != "" {
			s.OpenDetail(id)
		}
	}
}

// revealAlbum chooses, back on home, the album the page showed, so the
// keys go on from it. The results keep the place they were left at, where
// it was in view when it opened.
func (a *App) revealAlbum() {
	h := a.Store.Search.Album.Hit
	for _, x := range a.Store.Search.ShownHits() {
		if store.HitKey(x) == store.HitKey(h) {
			a.searchSel, a.searchReveal, a.searchKeyed = store.HitKey(h), false, false
			return
		}
	}
}

// backLabel names the screen Back returns to.
func (a *App) backLabel() string {
	s := a.Store
	switch a.backTo() {
	case ScreenHome:
		if s.Search.Artist.ID != "" && s.Search.Artist.Artist.Name != "" {
			return clip(s.Search.Artist.Artist.Name, 28)
		}
		if s.Search.Term != "" {
			return locales.NavResults()
		}
		return locales.NavHome()
	case ScreenSettings:
		return locales.NavSettings()
	case ScreenLibrary:
		return locales.NavLibrary()
	}
	return locales.NavQueue()
}

// clip cuts s to n characters, an ellipsis last.
func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n-1]) + "…"
}

// pagePalette lights the album screen: the motion cover's palette while
// that plays, else its download's, else the album's.
func (a *App) pagePalette() Palette {
	s := a.Store
	if master, pal := a.pageMotion(); pal.OK && a.motionShown(master) {
		return pal
	}
	if j := s.Detail(); j != nil {
		if pal := jobPalette(j, false); pal.OK {
			return pal
		}
	}
	return albumOf(&s.Search.Album).pal
}

// pageMotion is the album screen's motion cover and its palette: its
// download's, else the album's, which an album not downloaded yet is read
// with.
func (a *App) pageMotion() (string, Palette) {
	s := a.Store
	if j := s.Detail(); j != nil && j.MotionArtworkURL != "" {
		return j.MotionArtworkURL, jobPalette(j, true)
	}
	al := albumOf(&s.Search.Album)
	return al.motion, al.motionPal
}

// albumScreen is the one page of an album's or a playlist's record, or of a
// run that belongs to no record. The head is the cover and title over the
// palette, four figures and, while a run holds the page, its bar, and what
// can be done; the lower panel lists the songs, with the run's activity
// beside them.
func (a *App) albumScreen(_ float32) {
	a.ensureSignals()
	c := ui.Current()
	a.attachCtx(c)
	s := a.Store
	winSize := c.Size()

	// Synchronize store watches and back-navigation when detail/album disappears.
	if a.Screen == ScreenAlbum {
		a.followAlbumJob()
	}
	if p, j := &s.Search.Album, s.Detail(); p.ID != "" || j != nil {
		s.WatchRun(a.pageNeedsRun(p, j))
		s.WatchConfig()
	}
	ui.Watch(func() uint64 {
		_ = a.sig.screen.Get()
		return a.sig.revJobStatus.Get() ^ (a.sig.revAlbum.Get() << 16) ^ (a.sig.revRecords.Get() << 32)
	}, func(_, _ uint64) {
		in := a.Screen == ScreenAlbum
		if in {
			a.followAlbumJob()
		}
		p, j := &s.Search.Album, s.Detail()
		s.WatchRun(a.pageNeedsRun(p, j))
		if p.ID == "" && j == nil {
			if in {
				a.Back()
			}
			return
		}
		s.WatchConfig()
	})

	hcLive := a.newHeroColorsLive(c, func() heroColors {
		_ = a.sig.revJobStatus.Get()
		_ = a.sig.revAlbum.Get()
		_ = a.sig.revRecords.Get()
		_ = a.sig.fly.Get()
		return heroColorsFor(a.pagePalette(), a.rawTokens(c))
	})

	isVideo := func() bool {
		_ = a.sig.revJobStatus.Get()
		_ = a.sig.revAlbum.Get()
		return s.Search.Album.ID == "" && s.Detail().IsMusicVideo()
	}
	layoutFn := func() heroLayout {
		l := pageHero(a.pageWidth(), a.heroCompact())
		if isVideo() {
			l.posterWidth = 440
			if l.compact || a.pageWidth() < 900 {
				l.posterWidth = 256
			}
			l.width -= l.posterWidth - l.cover
		}
		return l
	}

	// The head is as tall whatever its title (collectionHero), so the lower
	// panel is placed under it, and built first: absolute layers paint in
	// the order they are built, and the head's parts fly over the panel.
	// Opaque, so the backdrop, which lights the head, ends under it.
	lower := ui.Row().Style(
		style.Position(style.Absolute),
		style.Top(func() style.Length { return style.Px(layoutFn().height()) }),
		style.Left(0), style.Right(0), style.Bottom(0),
		style.Align(style.Stretch),
		style.BorderColor(adaptiveInk.Line), style.BorderWidth(1, 0, 0, 0),
	).Label(func() string {
		if isVideo() {
			return locales.LinkMusicVideo()
		}
		return locales.AlbumTracksLabel()
	})
	a.flyPanel(lower)
	lower.Children(func() {
		rows := ui.Row().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Align(style.Stretch))
		a.flyRows(rows)
		rows.Children(func() {
			ui.DynamicOn(isVideo, func(video bool) {
				if video {
					a.videoPanel(hcLive.accent.Get)
				} else {
					a.pageTracks(hcLive.accent.Get)
				}
			})
			ui.DynamicOn(func() string {
				_ = a.sig.revJobStatus.Get()
				if j := s.Detail(); j != nil {
					return j.ID
				}
				return ""
			}, func(jobID string) {
				if jobID == "" {
					return
				}
				a.activity(jobID, func() float32 {
					if a.pageWidth() < 1000 {
						return 240
					}
					return 280
				})
			})
		})
	})

	type pageHeroMountKey struct {
		albumID     string
		jobID       string
		compact     bool
		posterWidth float32
	}

	ui.Box().Style(style.Position(style.Absolute), style.Top(0), style.Left(0), style.Right(0)).Children(func() {
		ui.DynamicOn(func() pageHeroMountKey {
			_ = a.sig.revJobStatus.Get()
			_ = a.sig.revAlbum.Get()
			_ = a.sig.screen.Get()
			_ = winSize.Get()
			p, j := &s.Search.Album, s.Detail()
			if p.ID == "" && j == nil {
				return pageHeroMountKey{}
			}
			jid := ""
			if p.ID == "" && j != nil {
				jid = j.ID
			}
			l := layoutFn()
			return pageHeroMountKey{albumID: p.ID, jobID: jid, compact: l.compact, posterWidth: l.posterWidth}
		}, func(mk pageHeroMountKey) {
			if mk.albumID == "" && mk.jobID == "" {
				return
			}
			var jobLine func() artistByline
			if mk.albumID == "" {
				jobLine = a.jobByline(s.Detail)
			}
			specFn := func() heroSpec {
				_ = a.sig.revJobStatus.Get()
				_ = a.sig.revAlbum.Get()
				_ = a.sig.revRecords.Get()
				_ = a.sig.revSearch.Get()
				p, j := &s.Search.Album, s.Detail()
				if p.ID == "" && j == nil {
					return heroSpec{live: &hcLive}
				}
				pal := a.pagePalette()
				hc := heroColorsFor(pal, a.rawTokens(c))
				h := a.pageHead(ui.Untrack(layoutFn), p, j, pal, hc, &hcLive)
				if jobLine != nil {
					h.byline = jobLine()
				}
				return h
			}
			coverFn := func(size float32) ui.Element {
				holdArt, holdMotion, place := a.holdArt, a.holdMotion, a.placeCover
				buildCover := func() ui.Element {
					el := widgets.ShowCover(func() widgets.Cover {
						_ = a.sig.revJobStatus.Get()
						_ = a.sig.revAlbum.Get()
						_ = a.sig.fly.Get()
						p, j := &s.Search.Album, s.Detail()
						artwork := albumOf(p).artwork
						if j != nil && j.ArtworkURL != "" {
							artwork = j.ArtworkURL
						}
						master, _ := a.pageMotion()
						video := a.motionPlayer(master)
						tone, dim, _, border, videoFade, jump := a.flyCover()
						return widgets.Cover{
							ArtTemplate:  artwork,
							ArtPx:        max(512, int(size*2)),
							Wide:         mk.posterWidth > 0,
							Image:        a.Art.Preview(artwork),
							HoldArt:      holdArt,
							ArtKey:       artKey,
							Placeholder:  a.pagePalette().Bg,
							Size:         size,
							Radius:       radiusCover,
							Color:        tone,
							Dim:          dim,
							Jump:         jump,
							Shadow:       0,
							Border:       border,
							Video:        video,
							VideoFadeOut: videoFade,
							HoldVideo:    holdMotion,
							Place:        place,
						}
					}).Label(locales.AlbumArtworkLabel())
					a.flyCoverSlot(el)
					return el
				}
				if mk.posterWidth <= 0 {
					return buildCover()
				}
				wrap := ui.Box().Style(style.NoShrink(true))
				wrap.Children(func() {
					buildCover()
					ui.DynamicOn(func() string {
						_ = a.sig.revJobStatus.Get()
						j := s.Detail()
						if j == nil || !j.IsMusicVideo() {
							return ""
						}
						if j.ResourceID != "" {
							return j.ResourceID
						}
						if it := videoItem(j); it != nil {
							return it.AdamID
						}
						return ""
					}, func(vidID string) {
						if vidID == "" {
							return
						}
						a.videoPosterPlayButton(vidID, true, func() {
							if j := s.Detail(); j != nil {
								a.playVideoJob(j)
							}
						})
					})
				})
				return wrap
			}
			bandFn := func() {
				a.pageBand(layoutFn, &hcLive)
			}
			a.collectionHero(layoutFn, &hcLive, specFn, coverFn, bandFn)
		})
	})
	a.flightCopies()
}

// placeCover places the album page's cover as this frame of a flight has
// it (flyPage), before its picture is built (widgets.Cover's Place).
func (a *App) placeCover(el ui.Element) widgets.Placement {
	return a.flyPage(el, partCover, "", radiusCover)
}

// pageBand renders the four stat figures and optional progress bar under the
// hero title, retaining each stat slot so unchanged figures stay steady across
// SearchReady while changed figures fade in cleanly.
func (a *App) pageBand(layoutFn func() heroLayout, hcLive *heroColorsLive) {
	s := a.Store
	l0 := ui.Untrack(layoutFn)
	type bandFigs struct {
		figs [4]figure
		n    int
		live bool
	}
	widthCache := &figWidthCache{}
	figsMemo := ui.NewMemo(func() bandFigs {
		_ = a.sig.revJobStatus.Get()
		_ = a.sig.revAlbum.Get()
		_ = a.sig.revRecords.Get()
		_ = a.sig.revServer.Get()
		_ = a.sig.etaTick.Get()
		_ = a.sig.appRuntime.Get()
		p, j := &s.Search.Album, s.Detail()
		if j != nil {
			_ = a.jobRev(j.ID)
		}
		if p.ID == "" && j == nil {
			return bandFigs{}
		}
		list := a.pageFiguresWith(layoutFn(), p, j, albumOf(p), widthCache)
		var out bandFigs
		out.n = min(len(list), 4)
		for idx := range out.n {
			out.figs[idx] = list[idx]
		}
		out.live = j != nil && !j.Status.IsTerminal()
		return out
	})
	statSize := float32(22)
	if l0.compact {
		statSize = 18
	}
	type statValKey struct {
		key  string
		unit string
	}
	ui.Row().Style(style.Gap(heroGap), style.MaxWidth(heroBand)).Children(func() {
		slots := 4
		if l0.posterWidth > 0 {
			slots = 3
		}
		for idx := range slots {
			i := idx
			nameMemo := ui.NewMemo(func() string {
				bf := figsMemo.Get()
				if i >= bf.n {
					return ""
				}
				return bf.figs[i].name
			})
			valKeyMemo := ui.NewMemo(func() statValKey {
				bf := figsMemo.Get()
				if i >= bf.n {
					return statValKey{}
				}
				f := bf.figs[i]
				if bf.live {
					return statValKey{key: "live", unit: f.unit}
				}
				return statValKey{key: f.value, unit: f.unit}
			})
			suffixMemo := ui.NewMemo(func() string {
				bf := figsMemo.Get()
				if i >= bf.n || bf.live {
					return ""
				}
				return bf.figs[i].suffix
			})
			fullTextMemo := ui.NewMemo(func() string {
				bf := figsMemo.Get()
				if i >= bf.n {
					return ""
				}
				f := bf.figs[i]
				return f.value + f.suffix + f.unit
			})
			liveValMemo := ui.NewMemo(func() string {
				bf := figsMemo.Get()
				if i >= bf.n {
					return ""
				}
				return bf.figs[i].value
			})
			toggleMemo := ui.NewMemo(func() bool {
				bf := figsMemo.Get()
				if i >= bf.n {
					return false
				}
				return bf.figs[i].toggle
			})
			tooltipMemo := ui.NewMemo(func() string {
				bf := figsMemo.Get()
				if i >= bf.n {
					return ""
				}
				return bf.figs[i].tooltip
			})
			renderVal := func(fg func() style.Color, fillWidth bool) {
				boxAttrs := []style.Attr{style.MaxWidth(style.Fill)}
				if fillWidth {
					boxAttrs = []style.Attr{style.Width(style.Fill)}
				}
				box := ui.Box().Key("val").Style(boxAttrs...)
				if fillWidth {
					box.Tooltip(tooltipMemo.Get)
				}
				box.Children(func() {
					ui.DynamicOn(valKeyMemo.Get, func(vk statValKey) {
						if vk.key == "" {
							return
						}
						row := ui.Row().Key(vk.key + "\x00" + vk.unit).Style(style.Align(style.Baseline))
						a.restFadeTransition(row)
						row.Children(func() {
							if vk.key == "live" {
								ui.Text(liveValMemo.Get).Style(metaTextStyle(statSize), style.FontWeight(600), style.TextColor(fg), style.SingleLine(true), style.Ellipsis("…"), style.Shrink(1))
							} else {
								metaText(vk.key, statSize).Style(style.FontWeight(600), style.TextColor(fg), style.SingleLine(true), style.Ellipsis("…"), style.Shrink(1))
								ui.DynamicOn(suffixMemo.Get, func(suffix string) {
									if suffix == "" {
										return
									}
									el := metaText(suffix, statSize).Key("sfx:"+suffix).Style(
										style.FontWeight(600),
										style.TextColor(fg),
										style.SingleLine(true),
										style.NoShrink(true),
									)
									a.statSuffixTransition(el)
								})
							}
							if vk.unit != "" {
								metaText(vk.unit, 14).Style(style.TextColor(func() style.Color {
									return hcLive.meta.Get().Alpha(0.8)
								}))
							}
						})
					})
				})
			}
			ui.Column().Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.Gap(2)).Children(func() {
				ui.DynamicOn(nameMemo.Get, func(name string) {
					if name == "" {
						return
					}
					lbl := label(name).Key("lbl:" + name).Style(style.TextColor(func() style.Color {
						return hcLive.meta.Get().Alpha(0.8)
					}))
					a.restFadeTransition(lbl)
				})
				ui.DynamicOn(toggleMemo.Get, func(toggle bool) {
					if !toggle {
						renderVal(hcLive.title.Get, true)
						return
					}
					hot := ui.NewSignal(false)
					var hotFade *ui.Animated
					if a.PageMotion {
						hotFade = ui.AnimateTo(func() float32 {
							if hot.Get() {
								return 1
							}
							return 0
						}, ui.Animation{Duration: 120 * time.Millisecond, Ease: ui.EaseOut})
					}
					fg := func() style.Color {
						col := hcLive.title.Get()
						var t float32
						if hotFade != nil {
							t = hotFade.Get()
						} else if hot.Get() {
							t = 1
						}
						if t > 0 {
							return col.Alpha(1 - 0.24*t)
						}
						return col
					}
					btn := ui.ButtonBase().Key("val-toggle").Style(
						style.Radius(radiusInner),
						style.Cursor(style.CursorPointer),
						style.AlignSelf(style.Start),
						style.MaxWidth(style.Fill),
					).Label(fullTextMemo.Get).Tooltip(tooltipMemo.Get)
					btn.OnHover(func(in bool) { hot.Set(in) })
					btn.OnClick(a.ToggleReleaseDateFormat)
					btn.Children(func() {
						renderVal(fg, false)
					})
				})
			})
		}
	})
	if l0.posterWidth > 0 {
		return // the standalone video panel owns progress
	}
	ui.Show(func() bool {
		_ = a.sig.revJobStatus.Get()
		return s.Detail() != nil
	}, func() {
		barAttrs := []style.Attr{style.Width(style.Fill), style.MaxWidth(heroBand)}
		if a.PageMotion {
			barAttrs = append(barAttrs, style.Dynamic(func() style.Attr {
				_ = a.sig.fly.Get()
				if a.fly.moving {
					return ui.Animate(nil)
				}
				return a.barMotion()
			}))
		}
		bar := ui.Column().Key("bar").Style(barAttrs...)
		bar.Children(func() {
			// Key by job ID so widgets.ShowAlbumBar retains its Animated
			// springs across SSE progress updates and eases smoothly.
			ui.DynamicOn(func() string {
				_ = a.sig.revJobStatus.Get()
				if j := s.Detail(); j != nil {
					return j.ID
				}
				return ""
			}, func(jobID string) {
				if jobID == "" {
					return
				}
				albumProgressFn(

					func() *store.Job {
						_ = a.jobRev(jobID)
						_ = a.sig.revJobStatus.Get()
						_ = a.sig.etaTick.Get()
						return s.Detail()
					},
					"album",
					8,
					hcLive.title.Get,
					func() style.Color { return hcLive.title.Get().Alpha(0.16) },
					hcLive.accent.Get,
					hcLive.meta.Get,
					12,
					true,
				)
			})
		})
	})
}

// pageHead is the album screen's head: the record's names once read, else
// what its run holds; the run's cover, which stays while the album is read
// under another address of the same picture. Its kicker is the type alone;
// the four figures are pageFigures.
func (a *App) pageHead(l heroLayout, p *store.AlbumPage, j *store.Job, pal Palette, hc heroColors, hcLive *heroColorsLive) heroSpec {
	album := p.ID != ""
	f := albumOf(p)
	h := heroSpec{colors: hc, live: hcLive}
	var kind string
	switch {
	case album && p.Kind() == domain.ResourcePlaylist:
		kind, h.title, h.byline.text = "Playlist", f.title, f.artist
	case album:
		kind, h.title = store.AlbumKind(f.title)
		h.byline.text = f.artist
		if p.Status == store.SearchReady {
			al := p.Album
			h.byline.storefront = cmp.Or(al.Storefront, p.Storefront, store.LinkStorefront(al.ArtistURL))
			h.byline = h.byline.withCredits(al.ArtistCredits)
		}
	default:
		kind, h.title, h.byline.text = j.Kind(), j.Name(), j.By()
	}
	h.kicker = locales.MediaKind(kind)
	if !album && j.IsMusicVideo() {
		_ = a.jobRev(j.ID)
		_, year := releaseDateForms(j.ReleaseDate)
		h.kicker = videoFacts(locales.LinkMusicVideo(), year, a.videoDuration(a.videoRecord(j), j))
		return h
	}
	// What the download made of it, once known, stands for what the album
	// offers.
	var it *domain.JobItem
	if j != nil {
		it = firstWithSpec(j)
	}
	if it != nil {
		h.quality, h.hi = qualitySpec(it.Codec, it.BitDepth, it.SampleRate, it.Bitrate)
	} else if hints := qualityHints(f.traits); len(hints) > 0 {
		h.quality, h.hi, h.hints = localizeQualityHint(hints[0]), hints[0] == "Hi-Res Lossless", hints[1:]
	}
	h.alacBadge = albumALACWarningBadge(p, j)
	h.fallbackBadge, h.fallbackWarn = albumFallbackBadge(p, j)
	h.explicit = f.explicit
	return h
}

// heroBand is the widest the head's figures and bar run, in a wide window,
// and heroGap the room between figures.
const (
	heroBand = 900
	heroGap  = 12
)

// figure is one figure of the head's band: its name, value, optional animated
// suffix (such as .MM.DD beside YYYY), unit, and optional inline toggle
// metadata (used by Released to switch YYYY.MM.DD <-> YYYY).
type figure struct {
	name, value, suffix, unit string
	toggle                    bool
	tooltip                   string
}

// pageFigures are the four figures under the head's title, in four equal
// columns whatever the state: the fourth is always the tracks. The record
// decides the state: with no run live, an album or playlist shows what it
// is (when it came out, its genre, its length) until its record is whole,
// and then what it made (its size, how long it took, its region). A run
// adds only what is live while it works: the bytes moved, its speed and
// the time it has left.
type figWidthKey struct {
	kind   uint8 // 0 release, 1 region
	text   string
	suffix string
	size   float32
	colW   float32
	cjk    bool
}

type figWidthCache struct {
	entries map[figWidthKey]bool
}

func (c *figWidthCache) fitsRelease(full, year, suffix string, size, colW float32) bool {
	if colW <= 0 {
		return false
	}
	k := figWidthKey{kind: 0, text: full, suffix: suffix, size: size, colW: colW, cjk: isCJK()}
	if c != nil {
		if ok, found := c.entries[k]; found {
			return ok
		}
	}
	st := style.Of(metaStyle(size), style.FontWeight(600), style.SingleLine(true))
	fullW := max(
		ui.ShapeText(full, st, 0).Width,
		ui.ShapeText(year, st, 0).Width+ui.ShapeText(suffix, st, 0).Width,
	)
	fits := fullW <= colW
	if c != nil {
		if c.entries == nil {
			c.entries = map[figWidthKey]bool{}
		} else if len(c.entries) >= 32 {
			clear(c.entries)
		}
		c.entries[k] = fits
	}
	return fits
}

func (c *figWidthCache) fitsRegion(name string, size, colW float32) bool {
	if colW <= 0 {
		return false
	}
	k := figWidthKey{kind: 1, text: name, size: size, colW: colW, cjk: isCJK()}
	if c != nil {
		if ok, found := c.entries[k]; found {
			return ok
		}
	}
	st := style.Of(style.FontSize(size), style.FontWeight(600))
	if !k.cjk {
		st = style.Of(style.Font(MonoFont), style.FontSize(size), style.FontWeight(600))
	}
	fits := ui.ShapeText(name, st, 0).Width <= colW
	if c != nil {
		if c.entries == nil {
			c.entries = map[figWidthKey]bool{}
		} else if len(c.entries) >= 32 {
			clear(c.entries)
		}
		c.entries[k] = fits
	}
	return fits
}

func (a *App) pageFiguresWith(l heroLayout, p *store.AlbumPage, j *store.Job, f albumFacts, wc *figWidthCache) []figure {
	c := a.uiCtx()
	s := a.Store
	size := func(n int64) figure {
		if n <= 0 {
			return figure{name: locales.AlbumFigureSize(), value: "—"}
		}
		num, unit, _ := strings.Cut(format.Bytes(n), " ")
		return figure{name: locales.AlbumFigureSize(), value: num, unit: " " + unit}
	}
	took := func(d time.Duration) figure {
		if d <= 0 {
			return figure{name: locales.AlbumFigureTotalTime(), value: "—"}
		}
		return figure{name: locales.AlbumFigureTotalTime(), value: format.Duration(d)}
	}
	where := a.regionFigureWith(l, a.pageRegion(p, j), wc)
	count := func(done, total int) figure {
		if total <= 0 {
			if done > 0 {
				return figure{name: locales.AlbumFigureTracks(), value: fmt.Sprintf("%d / —", done)}
			}
			return figure{name: locales.AlbumFigureTracks(), value: "—"}
		}
		if done >= total {
			return figure{name: locales.AlbumFigureTracks(), value: strconv.Itoa(total)}
		}
		return figure{name: locales.AlbumFigureTracks(), value: fmt.Sprintf("%d / %d", done, max(total, done))}
	}
	switch {
	case j != nil && !j.Status.IsTerminal():
		b := j.Transferred()
		out := []figure{size(b), {name: locales.AlbumFigureSpeed(), value: "—"}, {name: locales.AlbumFigureLeft(), value: "—"}}
		if sp := j.ShownSpeed(c.Now()); sp > 0 {
			v, u := format.Scale(sp)
			out[1] = figure{name: locales.AlbumFigureSpeed(), value: format.Number(v, 1), unit: " " + u + "/s"}
		}
		if r := locales.FormatRemaining(j.RemainingAt(c.Now())); r != "" {
			out[2] = figure{name: locales.AlbumFigureLeft(), value: r}
		}
		if p.ID == "" && j.IsMusicVideo() {
			return out
		}
		done, total := jobTracks(j)
		return append(out, count(done, total))
	case j != nil:
		var d time.Duration
		if j.StartedAt != nil && j.FinishedAt != nil {
			d = j.FinishedAt.Sub(*j.StartedAt)
		}
		if p.ID == "" && j.IsMusicVideo() {
			file := videoFile(a.videoRecord(j), j)
			out := []figure{}
			if file.QualityLabel != "" {
				out = append(out, figure{name: locales.VideoQuality(), value: file.QualityLabel})
			}
			return append(out, size(file.FileSize), took(d))
		}
		done, total := jobTracks(j)
		if j.Status == domain.JobCompleted && p.ID != "" {
			hit := a.albumPageHit(p)
			if r := s.HitRecord(hit); r != nil {
				if full := store.MarkTotal(r, hit.TrackCount); full > total {
					done, total = r.TracksDone, full
				}
			}
		}
		return []figure{size(j.Bytes()), took(d), where, count(done, total)}
	case p.ID == "":
		return []figure{size(0), took(0), where, count(0, 0)}
	}
	hit := a.albumPageHit(p)
	mark, _ := s.HitMark(hit)
	displayTracks := max(f.tracks, p.Hit.TrackCount)
	if a.fromLibraryAlbum && p.Status != store.SearchReady {
		displayTracks = 0
	}
	total := displayTracks
	r := s.HitRecord(hit)
	unknownAlbumTotal := r != nil && r.Kind == domain.ResourceAlbum && !r.WantedAll && displayTracks == 0
	if mark == store.MarkDone && r != nil {
		doneTotal := store.MarkTotal(r, hit.TrackCount)
		if unknownAlbumTotal {
			doneTotal = 0
		}
		return []figure{size(p.Run.Size), took(p.Run.Took), where, count(r.TracksDone, doneTotal)}
	}
	tracksVal := "—"
	if total > 0 {
		tracksVal = strconv.Itoa(total)
	}
	n := figure{name: locales.AlbumFigureTracks(), value: tracksVal}
	if mark == store.MarkPartial && r != nil {
		partialTotal := store.MarkTotal(r, hit.TrackCount)
		if unknownAlbumTotal {
			partialTotal = 0
		}
		n = count(r.TracksDone, partialTotal)
	}
	// Only a catalog band's duration and playlist count need the tracks.
	// Cover and palette reads run throughout a flight.
	var duration time.Duration
	playlist := p.Kind() == domain.ResourcePlaylist
	artists := map[string]bool{}
	if p.Status == store.SearchReady {
		for i := range p.Album.Tracks {
			t := &p.Album.Tracks[i]
			duration += time.Duration(t.DurationMS) * time.Millisecond
			if playlist {
				artists[t.ArtistName] = true
			}
		}
	}
	length := figure{name: locales.AlbumFigureLength(), value: "—"}
	if m := int(duration.Round(time.Minute) / time.Minute); m > 0 {
		length = figure{name: locales.AlbumFigureLength(), value: strconv.Itoa(m), unit: locales.AlbumFigureMinUnit()}
	}
	if playlist {
		count := "—"
		if len(artists) > 0 {
			count = strconv.Itoa(len(artists))
		}
		return []figure{{name: locales.AlbumFigureArtists(), value: count}, length, where, n}
	}
	return []figure{a.releaseFigureWith(l, f.releaseDate, wc), {name: locales.AlbumFigureGenre(), value: firstNonEmptyStr(f.genre, "—")}, length, n}
}

// jobTracks is how many of a run's tracks are on disk and how many it
// holds, from its album bar, or its counters before all tracks arrive.
func jobTracks(j *store.Job) (done, total int) {
	al := j.Album()
	if al.Total == 0 || len(j.Items) < j.TotalItems {
		return j.Done(), j.TotalItems
	}
	return al.OnDisk, al.Total
}

// trackALACDamage returns the effective ALAC damage warning and sample rate for
// a track on an album page, preferring a completed item's own damage report and
// otherwise keeping persisted record file damage (from SQLite files across all
// slots, refreshed by WatchRun whenever the selected run finishes). This ensures
// "Lyrics again", clean "Add quality" extra-slot runs, and "Download the rest"
// follow-up runs never hide an existing damaged copy still on disk.
func trackALACDamage(p *store.AlbumPage, songID string, it *domain.JobItem) (*domain.ALACDamage, int) {
	if it != nil && it.Status == domain.ItemCompleted && it.ALACDamage.HasDamage() {
		return it.ALACDamage, it.SampleRate
	}
	if p != nil && songID != "" {
		if rf, ok := p.Run.ALACDamage[songID]; ok && rf.Damage.HasDamage() {
			return rf.Damage, rf.SampleRate
		}
	}
	return nil, 0
}

// albumALACWarningBadge returns the header warning tag text for an album page,
// merging completed items from the selected run with persisted file metadata
// across all slots on disk. Confirmed escape-frame damage takes precedence over
// patched-only repairs.
func albumALACWarningBadge(p *store.AlbumPage, j *store.Job) string {
	var confirmedEscape, patchedOnly bool
	record := func(dmg *domain.ALACDamage) {
		if dmg.HasEscapeDamage() {
			confirmedEscape = true
		} else if dmg.HasDamage() {
			patchedOnly = true
		}
	}
	if j != nil {
		for i := range j.Items {
			it := &j.Items[i]
			if it.Status == domain.ItemCompleted {
				record(it.ALACDamage)
			}
		}
	}
	if p != nil && !confirmedEscape {
		for _, rf := range p.Run.ALACDamage {
			record(rf.Damage)
			if confirmedEscape {
				break
			}
		}
	}
	if confirmedEscape {
		return locales.AlbumBadgeALACDamaged()
	}
	if patchedOnly {
		return locales.AlbumBadgeALACPatched()
	}
	return ""
}

// trackCodecFallback returns the effective persisted codec fallback for a
// track on an album page, preferring a completed item's own fallback metadata
// and otherwise keeping persisted record file metadata across all slots on disk.
func trackCodecFallback(p *store.AlbumPage, songID string, it *domain.JobItem) *domain.CodecFallback {
	if it != nil && it.Status == domain.ItemCompleted && it.CodecFallback.HasFallback() {
		return it.CodecFallback
	}
	if p != nil && songID != "" {
		if fb, ok := p.Run.CodecFallback[songID]; ok && fb.HasFallback() {
			return fb
		}
	}
	return nil
}

// albumFallbackBadge returns the header fallback/downgrade badge text and
// whether it warrants amber warning styling (lossy downgrade vs calm lateral
// fallback), merging completed items from the selected run with persisted file
// metadata across all slots on disk.
func albumFallbackBadge(p *store.AlbumPage, j *store.Job) (badge string, warn bool) {
	var downCodecs, latCodecs []string
	add := func(fb *domain.CodecFallback) {
		if !fb.HasFallback() {
			return
		}
		if fb.IsLossyDowngrade() {
			downCodecs = append(downCodecs, fb.ActualCodec)
		} else {
			latCodecs = append(latCodecs, fb.ActualCodec)
		}
	}
	if j != nil {
		for i := range j.Items {
			it := &j.Items[i]
			if it.Status == domain.ItemCompleted {
				add(it.CodecFallback)
			}
		}
	}
	if p != nil {
		for _, fb := range p.Run.CodecFallback {
			add(fb)
		}
	}
	return formatFallbackBadge(downCodecs, latCodecs)
}

func formatFallbackBadge(downCodecs, latCodecs []string) (badge string, warn bool) {
	uniform := func(list []string) string {
		if len(list) == 0 {
			return ""
		}
		first := list[0]
		for _, c := range list[1:] {
			if c != first {
				return ""
			}
		}
		return first
	}
	if len(downCodecs) > 0 {
		if c := uniform(downCodecs); c != "" {
			return locales.AlbumBadgeDowngradedCodec(locales.CodecName(c)), true
		}
		return locales.AlbumBadgeDowngraded(), true
	}
	if len(latCodecs) > 0 {
		if c := uniform(latCodecs); c != "" {
			return locales.AlbumBadgeFallbackCodec(locales.CodecName(c)), false
		}
		return locales.AlbumBadgeFallback(), false
	}
	return "", false
}

// pageNeedsRun reports a page whose record has saved tracks, so WatchRun loads
// its persisted file sizes, storefront, and any persisted ALAC damage warnings
// (including earlier tracks outside a follow-up "Download the rest" run).
func (a *App) pageNeedsRun(p *store.AlbumPage, _ *store.Job) bool {
	if p.ID == "" || p.Status != store.SearchReady {
		return false
	}
	mark, _ := a.Store.HitMark(a.albumPageHit(p))
	return mark == store.MarkDone || mark == store.MarkPartial
}

// pageRegion is the region the page's record was read in, by name: a run's
// storefront, else the record's (read with its size), else the one the page
// was read from, else the default account's; "—" when none is known.
func (a *App) pageRegion(p *store.AlbumPage, j *store.Job) string {
	sf := ""
	if j != nil {
		sf = j.Storefront
	}
	if sf == "" {
		sf = p.Run.Storefront
	}
	if sf == "" {
		sf = p.Storefront
	}
	if rs := a.Store.SearchRegions(); sf == "" && len(rs) > 0 {
		sf = rs[0]
	}
	return sf
}

// ToggleReleaseDateFormat switches the album screen's Released figure between
// the default four-digit year (YYYY) and the dot-separated full date
// (YYYY.MM.DD), persisting the preference without disturbing pending Settings
// form drafts.
func (a *App) ToggleReleaseDateFormat() {
	next := a.Settings
	next.ReleaseDateFull = !next.ReleaseDateFull
	a.Settings = next
	a.set.draft.ReleaseDateFull = next.ReleaseDateFull
	if a.PageMotion {
		a.beginMotionCapture("Release date", max(260*time.Millisecond, a.tune.scaleDuration(statSuffixTransitionSpec.Animation.Duration)+80*time.Millisecond))
	}
	if a.Act != nil {
		a.Act.ApplySettings(next)
	}
	a.Sync()
}

// releaseFigureWith formats an album's release date as its four-digit year (YYYY)
// by default, expanding to dot-separated YYYY.MM.DD (or YYYY.MM when day is
// absent) once toggled on while it fits the column. Only dates carrying
// month/day detail that fit the current column act as toggles: collapsed years
// show the full date directly on hover, expanded dates prompt to show year
// only, and narrow fallbacks degrade cleanly to YYYY with a full-date tooltip.
func (a *App) releaseFigureWith(l heroLayout, raw string, wc *figWidthCache) figure {
	full, year := releaseDateForms(raw)
	if year == "" {
		return figure{name: locales.AlbumFigureReleased(), value: "—"}
	}
	suffix, hasDetail := strings.CutPrefix(full, year)
	if !hasDetail || suffix == "" {
		return figure{name: locales.AlbumFigureReleased(), value: year}
	}
	size, band := float32(22), min(float32(heroBand), l.width)
	if l.compact {
		size = 18
	}
	colW := (band - 3*heroGap) / 4
	if !wc.fitsRelease(full, year, suffix, size, colW) {
		return figure{name: locales.AlbumFigureReleased(), value: year, tooltip: full}
	}
	if a.Settings.ReleaseDateFull {
		return figure{
			name:    locales.AlbumFigureReleased(),
			value:   year,
			suffix:  suffix,
			toggle:  true,
			tooltip: locales.AlbumReleaseDateShowYear(),
		}
	}
	return figure{
		name:    locales.AlbumFigureReleased(),
		value:   year,
		toggle:  true,
		tooltip: full,
	}
}

// regionFigureWith is the Region figure for storefront sf: its name where the
// name fits its column at the figure's size, else its code in capitals, and
// "—" for none; never an ellipsis.
func (a *App) regionFigureWith(l heroLayout, sf string, wc *figWidthCache) figure {
	if sf == "" {
		return figure{name: locales.AlbumFigureRegion(), value: "—"}
	}
	size, band := float32(22), min(float32(heroBand), l.width)
	if l.compact {
		size = 18
	}
	name := region.Name(sf)
	colW := (band - 3*heroGap) / 4
	if !wc.fitsRegion(name, size, colW) {
		name = strings.ToUpper(sf)
	}
	return figure{name: locales.AlbumFigureRegion(), value: name}
}

// pageActions are what the record's state lets be done, at the title bar's
// end, as a toolbar's: a download of it, or the rest of it, or a download
// again once it is whole; and, while a run of it is in the store, that
// run's folder, cancel or retry, and delete once it ended. They act only
// while live: the page going out shows them as they were.
func (a *App) pageActions(p *store.AlbumPage, j *store.Job, hc *ui.Memo[heroColors], live bool) {
	c := ui.Current()
	s := a.Store
	h := p.Hit
	if j == nil {
		h = a.albumPageHit(p)
	}
	curHit := func() client.SearchHit {
		p, j := &s.Search.Album, s.Detail()
		if j == nil {
			return a.albumPageHit(p)
		}
		ch := p.Hit
		if p.Status == store.SearchReady && len(ch.AudioTraits) == 0 && len(p.Album.AudioTraits) > 0 {
			ch.AudioTraits = p.Album.AudioTraits
		}
		return ch
	}
	if link := a.pageURL(p, j); link != "" {
		copied := a.copiedURL == link && !a.copiedAt.IsZero() && c.Now().Sub(a.copiedAt) < 1500*time.Millisecond
		ic, lbl := icLink, locales.ActionCopyLink()
		if copied {
			ic, lbl = icCheck, locales.ActionCopied()
		}
		button(buttonOnArt, "", ic).Label(lbl).Tooltip(lbl).OnClick(func() {
			if !live {
				return
			}
			curLink := a.pageURL(&s.Search.Album, s.Detail())
			if curLink == "" {
				return
			}
			a.Act.CopyText(curLink)
			a.copiedURL, a.copiedAt = curLink, c.Now()
			a.Sync()
			c.After(1500*time.Millisecond, func() {
				if a.copiedURL == curLink {
					a.copiedURL = ""
					a.copiedAt = time.Time{}
					a.Sync()
				}
			})
		})
	}
	a.playerCollection(live)
	// A start that answers within a frame keeps the buttons as they were.
	since, starting := s.Search.Starting[store.HitKey(h)]
	wait := p.ID != "" && a.waited(starting, since)
	downloadLive := func(forceAgain bool) func() {
		return func() {
			if !live {
				return
			}
			ch := curHit()
			if _, busy := s.Search.Starting[store.HitKey(ch)]; busy {
				return
			}
			if forceAgain {
				a.downloadAgain(ch)
			} else {
				a.download(ch)
			}
		}
	}
	again := func() {
		buttonOff(buttonOnArt, locales.ActionDownloadAgain(), nil, wait).Label(locales.AlbumDownloadAgainLabel(h.Name)).OnClick(downloadLive(true))
	}
	if j == nil && h.URL == "" {
		// A playlist only the Apple library has downloads song by song.
		return
	}
	if j == nil {
		ui.Row().Style(style.Height(30), style.Align(style.Center), style.NoShrink(true)).Children(func() {
			switch mark, _ := s.HitMark(h); {
			case mark == store.MarkDone:
				again()
			case mark == store.MarkPartial:
				artButtonFn(locales.AlbumDownloadRest(), func() style.Color { return hc.Get().title }, func() style.Color { return hc.Get().ink }).Label(locales.AlbumDownloadRestLabel(h.Name)).OnClick(downloadLive(false))
			case mark == store.MarkActive:
				// The record names a run the store does not hold.
				pill(pillRun, icDown, locales.TileInQueue())
			case mark == store.MarkPaused:
				button(buttonOnArt, locales.ActionResume(), nil).Label(locales.AlbumResumeLabel(h.Name)).OnClick(func() {
					if !live {
						return
					}
					a.download(curHit())
				})
			case wait:
				pill(pillWait, nil, locales.LinkStarting())
			default:
				artButtonFn(locales.ActionDownload(), func() style.Color { return hc.Get().title }, func() style.Color { return hc.Get().ink }).Label(locales.TileDownloadItem(h.Name)).OnClick(downloadLive(false))
			}
		})
		return
	}
	if dir := a.revealDir(j); dir != "" {
		button(buttonOnArt, revealLabel(), nil).OnClick(func() {
			if !live {
				return
			}
			if cur := s.Detail(); cur != nil {
				if d := a.revealDir(cur); d != "" {
					a.Act.Reveal(d)
				}
			}
		})
	}
	switch j.Status {
	case domain.JobQueued, domain.JobRunning:
		button(buttonOnArt, cancelWord(j), nil).OnClick(func() {
			if !live {
				return
			}
			if cur := s.Detail(); cur != nil {
				s.Cancel(cur.ID)
				a.Sync()
			}
		})
	case domain.JobFailed, domain.JobCancelled:
		if j.Status == domain.JobFailed {
			if issue, acctName := store.ClassifyJobAccountIssue(j); issue != store.AccountIssueNone {
				targetAcct := acctName
				button(buttonOnArt, locales.AccountManageDevices(), nil).OnClick(func() {
					if !live {
						return
					}
					a.openAccountDevicesForJob(s.Detail(), targetAcct)
				})
			}
		}
		if p.ID != "" || !j.IsMusicVideo() {
			button(buttonOnArt, retryWord(j), nil).OnClick(func() {
				if !live {
					return
				}
				if cur := s.Detail(); cur != nil {
					s.Retry(cur.ID)
					a.Sync()
				}
			})
		}
	case domain.JobCompleted:
		if files := a.BrowserFiles; files != nil && files.RetryZip != nil {
			if retry := files.RetryZip(j.ID); retry != nil {
				button(buttonOnArt, locales.BrowserFilesZip(), nil).OnClick(func() {
					if live {
						retry()
					}
				})
			}
		}
		if p.ID != "" {
			again()
		}
	}
	if j.Status.IsTerminal() {
		word, lbl := locales.ActionDelete(), locales.AlbumDeleteDownloadLabel()
		if j.ResourceID != "" {
			word, lbl = locales.ActionRemove(), locales.AlbumRemoveFromAMDLLabel()
		}
		button(buttonOnArt, word, nil).Label(lbl).OnClick(func() {
			if !live {
				return
			}
			if cur := s.Detail(); cur != nil {
				a.askDeleteRun(cur)
			}
		})
	}
}

// titleActionsBar mounts the album page's title bar buttons inside a keyed
// ui.DynamicOn so 30 Hz download progress ticks never rebuild the buttons.
func (a *App) titleActionsBar(liveFn func() bool) {
	c := ui.Current()
	type actionsKey struct {
		show         bool
		live         bool
		pageID       string
		hitURL       string
		hitName      string
		jobID        string
		jobStatus    domain.JobStatus
		accountIssue store.AccountIssueKind
		accountName  string
		hasRes       bool
		revealDir    string
		link         string
		copied       bool
		wait         bool
		mark         store.MarkState
	}
	hcMemo := ui.NewMemo(func() heroColors {
		_ = a.sig.revJobStatus.Get()
		_ = a.sig.revAlbum.Get()
		_ = a.sig.revRecords.Get()
		return heroColorsFor(a.pagePalette(), a.rawTokens(c))
	})
	ui.DynamicOn(func() actionsKey {
		_ = a.sig.revJobStatus.Get()
		_ = a.sig.revAlbum.Get()
		_ = a.sig.revRecords.Get()
		_ = a.sig.revSearch.Get()
		_ = a.sig.copiedURL.Get()
		live := liveFn()
		s := a.Store
		p, j := &s.Search.Album, s.Detail()
		if p.ID == "" && j == nil {
			return actionsKey{}
		}
		h := p.Hit
		if j == nil {
			h = a.albumPageHit(p)
		}
		link := a.pageURL(p, j)
		copied := link != "" && a.copiedURL == link && !a.copiedAt.IsZero() && c.Now().Sub(a.copiedAt) < 1500*time.Millisecond
		since, starting := s.Search.Starting[store.HitKey(h)]
		wait := p.ID != "" && a.waited(starting, since)
		ak := actionsKey{
			show:    true,
			live:    live,
			pageID:  p.ID,
			hitURL:  h.URL,
			hitName: h.Name,
			link:    link,
			copied:  copied,
			wait:    wait,
		}
		if j != nil {
			ak.jobID = j.ID
			ak.jobStatus = j.Status
			if j.Status == domain.JobFailed {
				ak.accountIssue, ak.accountName = store.ClassifyJobAccountIssue(j)
			}
			ak.hasRes = j.ResourceID != ""
			ak.revealDir = a.revealDir(j)
		} else {
			ak.mark, _ = s.HitMark(h)
		}
		return ak
	}, func(ak actionsKey) {
		if !ak.show {
			return
		}
		a.titleActions(hcMemo, ak.live)
	})
}

// titleActions are the album page's buttons in the title bar, while the
// page shows.
func (a *App) titleActions(hc *ui.Memo[heroColors], live bool) {
	s := a.Store
	p, j := &s.Search.Album, s.Detail()
	if p.ID == "" && j == nil {
		return
	}
	a.pageActions(p, j, hc, live)
}

// pageURL returns the Apple Music URL of the open album/playlist/job, or "".
func (a *App) pageURL(p *store.AlbumPage, j *store.Job) string {
	if p != nil && p.Hit.URL != "" {
		return p.Hit.URL
	}
	if j != nil && strings.HasPrefix(j.Input, "http") {
		return j.Input
	}
	if p != nil && p.Status == store.SearchReady && p.Album.URL != "" {
		return p.Album.URL
	}
	return ""
}

// openArtistDirect jumps to Home and opens artist h directly by its exact
// Apple Music catalog ID, without overwriting Omni or running a name search.
func (a *App) openArtistDirect(h client.SearchHit, storefront string) {
	if h.ID == "" {
		return
	}
	a.searchSel, a.searchReveal, a.searchKeyed = "", false, false
	a.backKeyed, a.focusArtistBack = false, false
	if st := a.scrolls["home-artist"]; st != nil {
		st.ScrollTo(0, 0)
	}
	a.artistFly.reset()
	a.artistFly.instant = true
	a.Store.OpenArtistIn(h, storefront)
	a.goScreen(ScreenHome, false)
}

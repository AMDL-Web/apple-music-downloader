package ui

import (
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
)

// libraryForm is the Library screen's own state: its Apple list as the
// segmented control holds it.
type libraryForm struct {
	apple     int
	filter    string
	appleSig  *ui.Signal[int]
	filterSig *ui.Signal[string]
	bulkOpen  *ui.Signal[bool]
	// slideDir and slideAt track the active directional capsule switch for
	// apple-stage's shared blur-out / crisp-slide-in stage transition.
	slideDir int
	slideAt  time.Time
	// appleLists are the scroll states of the Apple lists, by account and kind,
	// and addedAt when each Apple item's Add was clicked, by URL.
	appleLists map[string]*ui.ScrollState
	addedAt    map[string]time.Time
}

func (f *libraryForm) ensureSignals() {
	if f.appleSig == nil {
		f.appleSig = ui.NewSignal(f.apple)
	}
	if f.filterSig == nil {
		f.filterSig = ui.NewSignal(f.filter)
	}
	if f.bulkOpen == nil {
		f.bulkOpen = ui.NewSignal(false)
	}
}

// libraryScreen shows the Apple account lists and the local MV downloads.
func (a *App) libraryScreen(_ bool) {
	a.ensureSignals()
	c := ui.Current()
	s := a.Store
	winSize := c.Size()
	isCompact := func() bool {
		w := winSize.Get().Width
		target := float32(0)
		if a.sig.sidebar.Get() && a.sig.screen.Get() != ScreenSetup {
			target = sidebarWidth
		}
		return w-target < compactContent
	}
	if !s.Library.Open() {
		s.OpenLibrary()
	}
	ui.Effect(func() {
		if a.sig.screen.Get() == ScreenLibrary && !s.Library.Open() {
			s.OpenLibrary()
		}
	})
	ui.Show(func() bool {
		_ = a.sig.revConn.Get()
		return s.Conn.Phase == client.Offline
	}, func() {
		a.offlineBanner()
	})
	// The Library paints no ground of its own, the main column's shows: the
	// light of the screen left fades over it as over the title bar, with no
	// edge where the bar ends.
	ui.Row().Style(style.Padding(14, 18, 10, 18), style.Gap(12), style.Align(style.Center)).Children(func() {
		display(locales.NavLibrary(), 22).Style(style.SingleLine(true))
		ui.Spacer()
		ui.Show(a.videoLibrarySelected, a.videoLibraryHeader, func() { a.appleSyncBar(isCompact) })
	})
	a.appleList()
	a.libraryBulkDownloadDialog()
}

func (a *App) videoLibrarySelected() bool {
	_ = a.sig.revLibrary.Get()
	return a.Store.Library.Videos.Selected
}

func (a *App) videoLibraryHeader() {
	v := &a.Store.Library.Videos
	ui.Text(locales.LibraryDownloadedVideos()).Style(style.FontSize(12), style.TextColor(adaptiveInk.Muted), style.SingleLine(true))
	order := ui.NewSignal(v.Sort)
	settingsSelect("video-sort", locales.LibraryDownloadedVideos(), 130, order, []settingsChoice{
		{value: "", label: locales.LibrarySortAdded()},
		{value: "name", label: locales.LibrarySortName()},
		{value: "artist", label: locales.LibrarySortArtist()},
	}).Style(style.Background(style.Color{}), style.BorderWidth(0), style.Justify(style.End))
	ui.Watch(order.Get, func(next, _ string) {
		if v.Sort != next {
			a.appleListState("", "music-videos").ScrollTo(0, 0)
			a.Store.FilterVideos(a.lib.filter, next)
			a.Sync()
		}
	})
}

func (a *App) watchVideoLibrary(filter *ui.Signal[string]) {
	c := ui.Current()
	v := &a.Store.Library.Videos
	ui.Watch(filter.Get, func(query, _ string) {
		if v.Selected && strings.TrimSpace(query) != v.Query {
			ui.OnCleanup(c.After(160*time.Millisecond, func() {
				a.appleListState("", "music-videos").ScrollTo(0, 0)
				a.Store.FilterVideos(query, v.Sort)
				a.Sync()
			}))
		}
	})
	// A feed update can arrive while a page is in flight. Refresh once
	// after that read; a failed read waits for the explicit retry.
	ui.Watch(func() bool {
		return a.videoLibrarySelected() && v.Stale && v.Status == store.SearchReady
	}, func(stale, _ bool) {
		if stale {
			a.Store.MoreVideos()
			a.Sync()
		}
	})
}

const videoRowChrome = videoCaptionGap + videoCaptionHeight + appleGridGapY

func videoLibrarySize(width float32) (int, float32) {
	w := max(1, width-2*libraryPadX)
	cols := groupColumns("music-videos", w, 0)
	return cols, gridCellWidth(w, tileGap, cols)
}

type videoLibraryRow struct {
	start, count int
	size         float32
	placeholder  bool
}

func (a *App) videoLibrary() {
	c := ui.Current()
	v := &a.Store.Library.Videos
	st := a.appleListState("", "music-videos")
	rows := func() []videoLibraryRow {
		_ = a.sig.revLibrary.Get()
		cols, size := videoLibrarySize(a.pageWidth())
		n := len(v.Items)
		loading := v.Status != store.SearchFailed && (v.HasMore() || n == 0 && v.Status == store.SearchLoading)
		if loading && n > cols {
			n -= n % cols
		}
		out := make([]videoLibraryRow, 0, n/cols+3)
		for i := 0; i < n; i += cols {
			out = append(out, videoLibraryRow{start: i, count: min(cols, n-i), size: size})
		}
		if loading {
			for i := range 2 {
				out = append(out, videoLibraryRow{start: n + i*cols, count: cols, size: size, placeholder: true})
			}
		}
		return out
	}
	ui.Show(func() bool {
		_ = a.sig.revLibrary.Get()
		return v.Status == store.SearchFailed
	}, func() {
		ui.Row().Style(style.Padding(0, libraryPadX, 8, libraryPadX), style.Gap(10), style.Align(style.Center), a.revealMotion()).Children(func() {
			ui.Text(func() string {
				_ = a.sig.revLibrary.Get()
				return v.Err
			}).Style(style.FontSize(12), style.TextColor(adaptiveInk.Bad), style.SingleLine(true), style.Shrink(1), style.Ellipsis("…"))
			button(buttonPlain, locales.ActionRetry(), nil).OnClick(func() {
				a.Store.MoreVideos()
				a.Sync()
			})
		})
	})
	ui.Show(func() bool {
		_ = a.sig.revLibrary.Get()
		return v.Status == store.SearchReady && len(v.Items) == 0
	}, func() {
		if v.Query == "" {
			searchMessage(icVideo, locales.LibraryNothingHere(), "")
		} else {
			searchMessage(icSearch, locales.LibraryNoMatches(v.Query), "")
		}
	})
	ui.Box().Key("video-area").Style(style.Grow(1), style.MinHeight(0)).Children(func() {
		rowHeight := func(width float32) float32 {
			_, size := videoLibrarySize(width)
			return size*9/16 + videoRowChrome
		}
		list := ui.List(rows, func(r videoLibraryRow) int { return r.start }, func(r videoLibraryRow, _ ui.ListRow) {
			ui.Row().Style(style.Padding(0, libraryPadX, appleGridGapY, libraryPadX), style.Gap(tileGap)).Children(func() {
				for i := range r.count {
					if r.placeholder {
						videoSkeleton(i, func() float32 { return r.size })
						continue
					}
					index := r.start + i
					ui.DynamicOn(func() *store.Record {
						_ = a.sig.revLibrary.Get()
						if index >= len(v.Items) {
							return nil
						}
						return v.Items[index]
					}, func(rec *store.Record) {
						if rec != nil {
							a.libraryVideoTile(rec, r.size)
						}
					})
				}
			})
		}).EstimatedRowHeight(rowHeight(ui.Untrack(a.pageWidth)))
		prepareAppleRows(list)
		list.OnWidth(func(w float32) { list.EstimatedRowHeight(rowHeight(w)) })
		el := list.Style(style.Position(style.Absolute), style.Top(0), style.Left(0), style.Right(0), style.Bottom(0)).Key("library-videos").TrackScroll(st)
		a.bindScrollbar(el)
		a.watchScroll("library-videos", st)
		a.fadeEdgesSolid("library-videos", el, st, func() style.Color { return adaptiveInk.Ground }, nil)
		a.noteView(el)
		ui.Effect(func() {
			if a.videoLibrarySelected() && v.Status == store.SearchReady && v.HasMore() && st.MaxY()-st.Y() < loadAhead+2*rowHeight(a.pageWidth()) {
				a.Store.MoreVideos()
				c.After(0, a.Sync)
			}
		})
	})
}

func (a *App) libraryVideoTile(r *store.Record, size float32) {
	h := recordHit(*r)
	h.DurationMS = r.DurationMS
	menu := func(m *ui.Menu) { a.rowMenu(m, r, nil) }
	tile := ui.Column().Key(r.Ref.ID).Style(style.Width(size), style.Gap(videoCaptionGap))
	tile.ContextMenu(menu)
	tile.Children(func() {
		a.videoPoster(h, func() float32 { return size }, func() { a.showDetails(r, nil, "") })
		videoCaption(h, func() string {
			if r.VideoFile != nil {
				return videoFacts(r.By, a.videoFileText(r, nil))
			}
			_ = a.sig.revJobStatus.Get()
			return videoFacts(r.By, a.videoFileText(r, a.Store.LastRun(r.Ref)))
		}, func() {
			moreIconButton("more", menu).Label(locales.ActionMoreActions()).Style(style.Width(tileControlSize), style.Height(tileControlSize))
		})
	})
}

func joinParts(parts []string) string {
	out := ""
	for i, p := range parts {
		if i > 0 {
			out += " · "
		}
		out += p
	}
	return out
}

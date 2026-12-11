package ui

import (
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/widgets"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/domain"
)

// artistShelfOption is one pill in an artist's native Apple Music shelf bar
// and one choice in the download dropdown.
type artistShelfOption struct {
	id, label string
	count     int
}

// artistDownloadConfirm holds the pending confirmation for a batch artist
// download so a single click on the split button cannot accidentally queue
// dozens of releases.
type artistDownloadConfirm struct {
	artist       client.SearchHit
	include      string
	count        int
	hasAppearsOn bool
}

type searchSlideState struct {
	gen              int
	slideDir         int
	markExiting      func()
	wasLoading       bool
	loadedAt         time.Time
	shownTerm        string
	shownRegion      string
	shownResult      *client.SearchResult
	pendingGroupDir  int
	pendingGroupTerm string
	pendingRegionDir int
	pendingRegion    string
	pendingRegionRes *client.SearchResult
	pendingRegionTrm string
}

func (s *searchSlideState) clearKeepingSignal() {
	gen := s.gen
	*s = searchSlideState{gen: gen}
}

type searchCurKey int

// overviewGlideState scopes Overview <-> single-group shared-element glide
// transitions to active tab switches so window resizes, sidebar slides, and
// subtab <-> subtab switches never run lingering card/group transitions.
type overviewGlideState struct {
	gen                 uint64
	startedAt           time.Time
	cancel              func()
	focusGroup          string
	returningToOverview bool
	snugGroup           string
	snugFromCols        int
	snugOldSize         float32
	snugNewSize         float32
}

const overviewGlideWindow = 850 * time.Millisecond

func (a *App) overviewGlideActive() bool {
	if !a.PageMotion || !a.sig.ready {
		return false
	}
	return a.sig.overviewGlide.Get()
}

func (a *App) beginOverviewGlide(focusGroup string, returningToOverview bool, snugGroup string, snugFromCols int, snugOldSize, snugNewSize float32) {
	a.ensureSignals()
	if a.overviewGlide.cancel != nil {
		a.overviewGlide.cancel()
		a.overviewGlide.cancel = nil
	}
	c := a.uiCtx()
	if !a.PageMotion || (c != nil && c.Preferences().ReduceMotion) {
		a.stopOverviewGlide()
		return
	}
	a.overviewGlide.gen++
	gen := a.overviewGlide.gen
	if c != nil {
		a.overviewGlide.startedAt = c.Now()
	} else {
		a.overviewGlide.startedAt = time.Time{}
	}
	a.overviewGlide.focusGroup = focusGroup
	a.overviewGlide.returningToOverview = returningToOverview
	a.overviewGlide.snugGroup = snugGroup
	a.overviewGlide.snugFromCols = snugFromCols
	a.overviewGlide.snugOldSize = snugOldSize
	a.overviewGlide.snugNewSize = snugNewSize
	a.sig.overviewGlide.Set(true)
	if c != nil {
		a.overviewGlide.cancel = c.After(a.tune.scaleDuration(overviewGlideWindow), func() {
			a.finishOverviewGlide(gen)
		})
	}
}

func (a *App) finishOverviewGlide(gen uint64) {
	if a.overviewGlide.gen != gen {
		return
	}
	a.overviewGlide.cancel = nil
	a.overviewGlide.focusGroup = ""
	a.overviewGlide.returningToOverview = false
	a.overviewGlide.snugGroup = ""
	a.overviewGlide.snugFromCols = 0
	a.overviewGlide.snugOldSize = 0
	a.overviewGlide.snugNewSize = 0
	if a.sig.ready && a.sig.overviewGlide.Peek() {
		a.sig.overviewGlide.Set(false)
	}
}

func (a *App) stopOverviewGlide() {
	if a.overviewGlide.cancel != nil {
		a.overviewGlide.cancel()
		a.overviewGlide.cancel = nil
	}
	a.overviewGlide.gen++
	a.overviewGlide.focusGroup = ""
	a.overviewGlide.returningToOverview = false
	a.overviewGlide.snugGroup = ""
	a.overviewGlide.snugFromCols = 0
	a.overviewGlide.snugOldSize = 0
	a.overviewGlide.snugNewSize = 0
	if a.sig.ready && a.sig.overviewGlide.Peek() {
		a.sig.overviewGlide.Set(false)
	}
}

type artistSlideState struct {
	gen            int
	wasLoading     bool
	loadedAt       time.Time
	shownArtistID  string
	shownInclude   string
	pendingArtist  string
	pendingInclude string
	pendingDir     int
	switchSent     time.Time
	slide          switchSlide
}

func (s *artistSlideState) clearKeepingSignal() {
	s.slide.reset()
	slide := s.slide
	gen := s.gen
	*s = artistSlideState{gen: gen, slide: slide}
}

type artistCurKey int

func (a *App) beginSearchRegionSlide(dir int) {
	c := a.uiCtx()
	a.stopOverviewGlide()
	a.searchSlide.pendingGroupDir = 0
	if !a.PageMotion || c.Preferences().ReduceMotion || dir == 0 || a.searchSlide.shownResult == nil {
		a.searchSlide.pendingRegionDir = 0
		a.searchSlide.slideDir = 0
		return
	}
	a.searchSlide.pendingRegionDir = dir
	a.searchSlide.pendingRegion = a.searchSlide.shownRegion
	a.searchSlide.pendingRegionRes = a.searchSlide.shownResult
	a.searchSlide.pendingRegionTrm = a.searchSlide.shownTerm
}

// searchText is what the field searches for, and whether it is too long to.
func (a *App) searchText() (term string, tooLong bool) {
	o := &a.Store.Omni
	return store.SearchTerm(o.Text, len(o.Links) > 0)
}

// searchStage hosts the search results and the inline artist view inside
// home's scroll area, flying the artist's avatar between them on open/close.
func (a *App) searchStage(width, bottom func() float32) {
	q := &a.Store.Search
	stage := ui.Box().Key("search-stage").Style(
		style.Grow(1), style.Width(style.Fill), style.Overflow(style.Clip),
		a.dockMotion(),
	)
	a.flyEdge(stage)
	a.artistFlightQ(stage)
	stage.Children(func() {
		grid := ui.Box().Key("grid-focus").Style(
			style.Position(style.Absolute), style.Top(0), style.Left(0),
			style.Width(0), style.Height(0),
		).TabStop(false).FocusRing(false).Ref(&a.gridFocus)
		a.bindGridKeys(grid)
		grid.OnFocusLeave(func() {
			a.searchKeyed = false
			a.syncSearchSel()
		})
		ui.Effect(func() {
			_ = a.sig.gridFocusReq.Get()
			if a.focusGrid && a.gridFocus.Valid() {
				a.focusGrid = false
				a.gridFocus.Focus()
			}
		})

		ui.Show(func() bool {
			_ = a.sig.revSearch.Get()
			_ = a.sig.revArtist.Get()
			_ = a.sig.revJobStatus.Get()
			_ = a.sig.revRecords.Get()
			_ = a.sig.revServer.Get()
			_ = a.sig.revSearchUI.Get()
			_ = a.sig.fly.Get()
			return a.artistFly.showResults(q.Artist.ID != "") && q.Term != ""
		}, func() {
			layer := a.scrollArea("home-body", 0, func() {
				ui.Column().Style(
					style.Width(style.Fill), style.Align(style.Center),
					style.Padding(func() style.Edges { return style.Pad(32, 0, bottom(), 0) }),
				).Children(func() {
					a.resultsBody(width)
				})
			}).Style(style.Position(style.Absolute), style.Top(0), style.Left(0), style.Right(0), style.Bottom(0))
			a.styleArtistResults(layer)
		})

		ui.Show(func() bool {
			_ = a.sig.revSearch.Get()
			_ = a.sig.revArtist.Get()
			_ = a.sig.revJobStatus.Get()
			_ = a.sig.revRecords.Get()
			_ = a.sig.revServer.Get()
			_ = a.sig.revSearchUI.Get()
			_ = a.sig.fly.Get()
			return a.artistFly.showArtist(q.Artist.ID != "")
		}, func() {
			layer := a.scrollArea("home-artist", 0, func() {
				ui.Column().Style(
					style.Width(style.Fill), style.Align(style.Center),
					style.Padding(func() style.Edges { return style.Pad(32, 0, bottom(), 0) }),
				).Children(func() {
					a.artistBody(width)
				})
			}).Style(style.Position(style.Absolute), style.Top(0), style.Left(0), style.Right(0), style.Bottom(0))
			a.styleArtistView(layer)
		})

		a.artistFlyOverlay(stage)
	})
}

type resultsMode int

const (
	resultsFailed resultsMode = iota
	resultsEmpty
	resultsStage
)

// resultsBody is home's answer to words: the tabs, Overview and the four
// groups, over the first of the catalog's albums, songs, playlists and
// artists, or one group of them page after page, or the state that stands
// for them. A group shown alone with no hits answers inside its tab, never
// as the whole search, so the tabs stay to leave it by; "Nothing found" is
// for every group empty.
func (a *App) resultsBody(width func() float32) {
	c := ui.Current()
	s := a.Store
	q := &s.Search

	if q.Result != nil && !q.Stale {
		a.searchSlide.shownTerm = q.Term
		a.searchSlide.shownRegion = s.SearchRegion()
		a.searchSlide.shownResult = q.Result
		a.searchSlide.wasLoading = false
	} else if q.Result == nil && q.Status != store.SearchFailed {
		a.searchSlide.wasLoading = true
	}
	searchGen := ui.NewSignal(a.searchSlide.gen)
	ui.OnCleanup(a.stopOverviewGlide)
	winSize := c.Size()
	lastWinW := winSize.Peek().Width
	lastWidth := ui.Untrack(width)
	ui.Watch(func() [2]float32 {
		return [2]float32{winSize.Get().Width, width()}
	}, func(cur, _ [2]float32) {
		if cur[0] != lastWinW || cur[1] != lastWidth {
			lastWinW, lastWidth = cur[0], cur[1]
			a.stopOverviewGlide()
		}
	})
	ui.Watch(func() uint64 {
		return a.sig.revSearch.Get() ^ (a.sig.revArtist.Get() << 16) ^ (a.sig.revSearchUI.Get() << 32)
	}, func(_, _ uint64) {
		switch {
		case q.Status == store.SearchFailed || (q.Result != nil && store.NoHits(q.Result)):
			a.stopOverviewGlide()
			a.searchSlide.clearKeepingSignal()
			return
		case q.Result == nil:
			a.stopOverviewGlide()
			a.searchSlide.wasLoading = true
			a.searchSlide.loadedAt = time.Time{}
			a.searchSlide.shownResult = nil
			a.searchSlide.pendingGroupDir = 0
			a.searchSlide.slideDir = 0
			return
		}
		if a.searchSlide.wasLoading {
			a.searchSlide.wasLoading = false
			a.searchSlide.loadedAt = c.Now()
			if a.PageMotion {
				a.beginMotionCapture("Search loaded", 280*time.Millisecond)
			}
		}
		curRegion := s.SearchRegion()
		if dir := a.searchSlide.pendingGroupDir; dir != 0 {
			if a.searchSlide.pendingGroupTerm == q.Term {
				if a.searchSlide.markExiting != nil {
					a.searchSlide.markExiting()
				}
				a.searchSlide.slideDir = dir
				a.searchSlide.gen++
				searchGen.Set(a.searchSlide.gen)
			}
			a.searchSlide.pendingGroupDir = 0
		}
		regionBumped := false
		if dir := a.searchSlide.pendingRegionDir; dir != 0 {
			switch {
			case a.searchSlide.pendingRegionTrm != q.Term:
				a.searchSlide.pendingRegionDir = 0
			case !q.Stale && (q.Result != a.searchSlide.pendingRegionRes || curRegion != a.searchSlide.pendingRegion):
				if a.PageMotion {
					a.beginMotionCapture("Region → "+strings.ToUpper(curRegion), 260*time.Millisecond)
				}
				if a.searchSlide.markExiting != nil {
					a.searchSlide.markExiting()
				}
				a.searchSlide.slideDir = dir
				a.searchSlide.gen++
				searchGen.Set(a.searchSlide.gen)
				a.searchSlide.pendingRegionDir = 0
				regionBumped = true
			}
		}
		if a.searchSlide.shownTerm != "" && a.searchSlide.shownTerm != q.Term {
			a.stopOverviewGlide()
			a.searchSlide.slideDir = 0
			if st := a.scrolls["home-body"]; st != nil {
				st.ScrollTo(0, 0)
			}
		}
		if !q.Stale {
			// When Reduce Motion or PageMotion=false skips pendingRegionDir,
			// a committed storefront switch still needs to remount retained
			// tiles/song cards so localized titles and storefront URLs update.
			if !regionBumped && a.searchSlide.shownRegion != "" && a.searchSlide.shownRegion != curRegion {
				a.stopOverviewGlide()
				a.searchSlide.slideDir = 0
				a.searchSlide.gen++
				searchGen.Set(a.searchSlide.gen)
			}
			a.searchSlide.shownTerm = q.Term
			a.searchSlide.shownRegion = curRegion
			a.searchSlide.shownResult = q.Result
		}
	})

	mode := func() resultsMode {
		_ = a.sig.revSearch.Get()
		_ = a.sig.revArtist.Get()
		_ = a.sig.revJobStatus.Get()
		_ = a.sig.revRecords.Get()
		_ = a.sig.revServer.Get()
		_ = a.sig.revSearchUI.Get()
		switch {
		case q.Status == store.SearchFailed:
			return resultsFailed
		case q.Result != nil && store.NoHits(q.Result):
			return resultsEmpty
		default:
			return resultsStage
		}
	}

	// A quick answer shows in place of the last: the results dim only once
	// the read is slow. The first search's skeleton lives inside the same
	// results stage so skeletons dissolve with fade+blur in place when real
	// results arrive rather than hard-swapping containers.
	body := ui.Column().Style(
		style.Width(func() style.Length { return style.Px(width()) }),
		style.Gap(32),
		ui.LiveOpacity(func() float32 {
			_ = a.sig.revSearch.Get()
			_ = a.sig.revArtist.Get()
			_ = a.sig.revJobStatus.Get()
			_ = a.sig.revRecords.Get()
			_ = a.sig.revServer.Get()
			_ = a.sig.revSearchUI.Get()
			if q.Stale && !q.Sent.IsZero() && a.waited(q.Status == store.SearchLoading, q.Sent) {
				return 0.5
			}
			return 1
		}),
	)
	body.Children(func() {
		ui.DynamicOn(func() bool {
			return mode() == resultsStage
		}, func(showTabs bool) {
			if showTabs {
				a.groupTabs()
			} else {
				a.regionRow()
			}
		})

		ui.DynamicOn(mode, func(m resultsMode) {
			switch m {
			case resultsFailed:
				ui.DynamicOn(func() string {
					_ = a.sig.revSearch.Get()
					_ = a.sig.revArtist.Get()
					_ = a.sig.revJobStatus.Get()
					_ = a.sig.revRecords.Get()
					_ = a.sig.revServer.Get()
					_ = a.sig.revSearchUI.Get()
					return q.Err
				}, func(why string) {
					searchFailed(why, func() {
						s.RetrySearch()
						a.Sync()
					})
				})
			case resultsEmpty:
				ui.DynamicOn(func() string {
					_ = a.sig.revSearch.Get()
					_ = a.sig.revArtist.Get()
					_ = a.sig.revJobStatus.Get()
					_ = a.sig.revRecords.Get()
					_ = a.sig.revServer.Get()
					_ = a.sig.revSearchUI.Get()
					return q.Term
				}, func(term string) {
					searchMessage(icSearch, locales.SearchNothingFound(term), "")
				})
			case resultsStage:
				stage := ui.Box().Key("search-results-stage").Style(
					style.Width(func() style.Length { return style.Px(width()) }),
				)
				if a.PageMotion {
					// Keep stage ChildExit to Opacity + X only (never Blur on the
					// unbounded scrollable cur column, which can exceed MyGo's
					// 8192 px maxEffectLayer on tall paginated lists at 2x DPR);
					// visible cards inside cur animate Blur(0 -> 6) individually.
					stage.ChildExit(style.Dynamic(func() style.Attr {
						dir := a.searchSlide.slideDir
						if dir == 0 {
							return style.Opacity(0)
						}
						return style.Of(
							style.Opacity(0),
							style.X(-float32(dir)*switchSlideOffset),
						)
					}))
				}
				stage.Children(func() {
					ui.DynamicOn(searchGen.Get, func(gen int) {
						exiting := ui.NewSignal(false)
						a.searchSlide.markExiting = func() {
							exiting.Set(true)
						}
						curAttrs := []style.Attr{
							style.Width(func() style.Length { return style.Px(width()) }),
							style.Gap(32),
						}
						if a.PageMotion {
							curAttrs = append(curAttrs, a.searchStageMotion(a.searchSlide.slideDir))
						}
						cur := ui.Column().Key(searchCurKey(gen)).Style(curAttrs...)
						cur.Children(func() {
							a.searchGroups(width, exiting)
						})
					})
				})
			}
		})
	})
}

func (a *App) artistBody(width func() float32) {
	ui.Column().Style(
		style.Width(func() style.Length { return style.Px(width()) }),
		style.Gap(32),
	).Children(func() {
		a.artistView(width)
	})
}

// groupRow is the height of a group's title row and of the tabs; loadAhead
// is how far from the end of a group shown alone its next page is read.
const groupRow, loadAhead = 30, 600

func groupTitle(g string) string {
	switch g {
	case "albums":
		return locales.SearchGroupAlbums()
	case "songs":
		return locales.SearchGroupSongs()
	case "playlists":
		return locales.SearchGroupPlaylists()
	case "artists":
		return locales.SearchGroupArtists()
	default:
		if g == "" {
			return ""
		}
		return strings.ToUpper(g[:1]) + g[1:]
	}
}

// The fade animation for initial async content loads; Overview <-> single-group
// switches use scoped shared-element glide (groupMotion/titleMotion/hitMotion)
// while independent segmented switches use switchSlide (switch_motion.go).
var groupFade = ui.Animation{Duration: 160 * time.Millisecond, Ease: ui.EaseOut}

var (
	// searchExitBlur is the dissolved state for departing search layers,
	// headings, and cards (fade out + progressive blur). Entering layers stay
	// crisp (Opacity(0) only, no blur) and start after a 55 ms delay once the
	// exiting layer is already blurred out.
	searchExitBlur = style.Of(style.Opacity(0), style.Blur(searchSwitchBlur))

	searchStageExitTransition = ui.Transition{
		Animation:    searchSwitchOut,
		Opacity:      true,
		Pose:         true,
		ExitDuration: searchSwitchOut.Duration,
		ExitEase:     searchSwitchOut.Ease,
		ExitDelay:    -1,
	}
	searchStageEnterTransition = ui.Transition{
		Animation:    searchSlideIn,
		Opacity:      true,
		Pose:         true,
		ExitDuration: searchSwitchOut.Duration,
		ExitEase:     searchSwitchOut.Ease,
		ExitDelay:    -1,
	}
	searchStageExitAttr = style.Of(
		style.Exit(style.Opacity(0)),
		ui.Animate(&searchStageExitTransition),
	)
	searchStageEnterLeftAttr = style.Of(
		style.Enter(style.Of(style.Opacity(0), style.X(-switchSlideOffset))),
		style.Exit(style.Opacity(0)),
		ui.Animate(&searchStageEnterTransition),
	)
	searchStageEnterRightAttr = style.Of(
		style.Enter(style.Of(style.Opacity(0), style.X(switchSlideOffset))),
		style.Exit(style.Opacity(0)),
		ui.Animate(&searchStageEnterTransition),
	)
	// hitBlurOutAttr blurs individual visible cards (each well under
	// maxEffectLayer) as their parent subtab cur slides and fades out.
	hitBlurOutTransition = ui.Transition{
		Animation: searchSwitchOut,
		Opacity:   true,
	}
	hitBlurOutAttr = style.Of(
		style.Blur(searchSwitchBlur),
		ui.Animate(&hitBlurOutTransition),
	)

	// groupRestExitAttr keeps Exit(Opacity(0), Blur) resolved at rest so
	// Overview -> single-group switches dissolve departing sibling groups
	// smoothly over searchSwitchOut (140 ms) even before style.Dynamic flushes,
	// without animating Position/Size during window resizes and sidebar slides.
	groupRestExitTransition = ui.Transition{
		Animation:    searchSwitchOut,
		Opacity:      true,
		ExitDuration: searchSwitchOut.Duration,
		ExitEase:     searchSwitchOut.Ease,
		ExitDelay:    -1,
	}
	groupRestExitAttr = style.Of(
		style.Exit(searchExitBlur),
		ui.Animate(&groupRestExitTransition),
	)
	// groupGlideAttr glides the retained shared group and its grid immediately
	// on switchGlide during Overview <-> single-group switches while keeping a
	// smooth fade+blur Exit for rapid reverse switches.
	groupGlideTransition = ui.Transition{
		Animation:    switchGlide,
		Position:     true,
		Opacity:      true,
		ExitDuration: searchSwitchOut.Duration,
		ExitEase:     searchSwitchOut.Ease,
		ExitDelay:    -1,
	}
	groupGlideAttr = style.Of(
		style.Enter(style.Opacity(0)),
		style.Exit(searchExitBlur),
		ui.Animate(&groupGlideTransition),
	)
	// groupEnterAttr fades newly appearing sibling groups in crisp (no blur)
	// over searchSwitchIn (55 ms delay, matching groupHead) once departing
	// content is already blurred, and blurs them out on reverse switches.
	groupEnterTransition = ui.Transition{
		Animation:    searchSwitchIn,
		Opacity:      true,
		ExitDuration: searchSwitchOut.Duration,
		ExitEase:     searchSwitchOut.Ease,
		ExitDelay:    -1,
	}
	groupEnterAttr = style.Of(
		style.Enter(style.Opacity(0)),
		style.Exit(searchExitBlur),
		ui.Animate(&groupEnterTransition),
	)
	// groupEnterBlurAttr brings newly appearing Overview groups ABOVE a
	// downward-gliding focus group (e.g. Albums appearing while crisp Songs
	// glides down across it) into focus from soft blur (Blur(6) -> 0) so
	// crisp moving elements never collide with crisp background cards.
	groupEnterBlurTransition = ui.Transition{
		Animation:    ui.Animation{Duration: 220 * time.Millisecond, Ease: ui.EaseOut, Delay: 55 * time.Millisecond},
		Opacity:      true,
		ExitDuration: searchSwitchOut.Duration,
		ExitEase:     searchSwitchOut.Ease,
		ExitDelay:    -1,
	}
	groupEnterBlurAttr = style.Of(
		style.Enter(searchExitBlur),
		style.Exit(searchExitBlur),
		ui.Animate(&groupEnterBlurTransition),
	)
	titleMotionEnterTransition = ui.Transition{
		Animation: searchSwitchIn,
		Opacity:   true,
	}
	titleMotionEnterAttr = style.Of(
		style.Enter(style.Opacity(0)),
		ui.Animate(&titleMotionEnterTransition),
	)
	// titleMotionBothAttr dissolves a focused group's Overview heading with
	// opacity + progressive blur over searchSwitchOut (140 ms, starting at t=0
	// via ExitDelay: -1) and fades it back in crisp over searchSwitchIn.
	titleMotionBothTransition = ui.Transition{
		Animation:    searchSwitchIn,
		Opacity:      true,
		ExitDuration: searchSwitchOut.Duration,
		ExitEase:     searchSwitchOut.Ease,
		ExitDelay:    -1,
	}
	titleMotionBothAttr = style.Of(
		style.Enter(style.Opacity(0)),
		style.Exit(searchExitBlur),
		ui.Animate(&titleMotionBothTransition),
	)
	// hitMotionTransition animates shared tiles/song cards in lockstep with
	// switchGlide using ScaleContent so layout immediately receives final widths
	// (preventing 6-up snug flex-wrap jumps and cover overflows). Overview tiles
	// omit Exit so window resizes and sidebar slides drop columns at 0 ms.
	hitMotionTransition = ui.Transition{
		Animation:    switchGlide,
		Position:     true,
		Size:         true,
		ScaleContent: true,
		Opacity:      true,
	}
	hitMotionAttr = style.Of(
		style.Enter(style.Opacity(0)),
		ui.Animate(&hitMotionTransition),
	)
	// hitMotionExitTransition adds a fade+blur Exit for retained tiles/cards in
	// a single-group subtab so returning to Overview dissolves departing rows
	// smoothly instead of popping them out on frame 0.
	hitMotionExitTransition = ui.Transition{
		Animation:    switchGlide,
		Position:     true,
		Size:         true,
		ScaleContent: true,
		Opacity:      true,
		ExitDuration: searchSwitchOut.Duration,
		ExitEase:     searchSwitchOut.Ease,
		ExitDelay:    -1,
	}
	hitMotionExitAttr = style.Of(
		style.Enter(style.Opacity(0)),
		style.Exit(searchExitBlur),
		ui.Animate(&hitMotionExitTransition),
	)
	// hitEnterDelayExitAttr delays newly entering extra rows during Overview ->
	// Subtab by 55 ms (searchSwitchIn) so crisp incoming rows never overlap
	// crisp departing sibling groups, while keeping a 0-delay fade+blur Exit.
	hitEnterDelayExitTransition = ui.Transition{
		Animation:    searchSwitchIn,
		Opacity:      true,
		ExitDuration: searchSwitchOut.Duration,
		ExitEase:     searchSwitchOut.Ease,
		ExitDelay:    -1,
	}
	hitEnterDelayExitAttr = style.Of(
		style.Enter(style.Opacity(0)),
		style.Exit(searchExitBlur),
		ui.Animate(&hitEnterDelayExitTransition),
	)
	// hitEnterDelayOnlyAttr fades Overview cards arriving from cache-miss
	// loading skeletons in crisp after a 55 ms delay (no blur, no Exit or
	// Position/Size so Overview window resizes stay 0 ms instant).
	hitEnterDelayOnlyTransition = ui.Transition{
		Animation: searchSwitchIn,
		Opacity:   true,
	}
	hitEnterDelayOnlyAttr = style.Of(
		style.Enter(style.Opacity(0)),
		ui.Animate(&hitEnterDelayOnlyTransition),
	)
	// hitRestExitAttr keeps crisp Enter + blur Exit resolved while viewing a
	// single-group subtab at rest: paginated rows fade in cleanly when loaded,
	// returning to Overview blurs departing rows out smoothly, and omitting
	// Position/Size keeps window resizes free of card-reflow lag.
	hitRestExitTransition = ui.Transition{
		Animation:    groupFade,
		Opacity:      true,
		ExitDuration: searchSwitchOut.Duration,
		ExitEase:     searchSwitchOut.Ease,
		ExitDelay:    -1,
	}
	hitRestExitAttr = style.Of(
		style.Enter(style.Opacity(0)),
		style.Exit(searchExitBlur),
		ui.Animate(&hitRestExitTransition),
	)
)

func (a *App) scaledAttr(base style.Attr, tr ui.Transition, prefix ...style.Attr) style.Attr {
	if a.tune.slow() == 1 {
		return base
	}
	scaled := a.tune.slowedTransition(tr)
	attrs := make([]style.Attr, 0, len(prefix)+1)
	attrs = append(attrs, prefix...)
	attrs = append(attrs, ui.Animate(&scaled))
	return style.Of(attrs...)
}

func (a *App) searchStageMotion(dir int) style.Attr {
	return style.Dynamic(func() style.Attr {
		_ = a.sig.revTune.Get()
		switch {
		case dir > 0:
			return a.scaledAttr(
				searchStageEnterRightAttr,
				searchStageEnterTransition,
				style.Enter(style.Of(style.Opacity(0), style.X(switchSlideOffset))),
				style.Exit(style.Opacity(0)),
			)
		case dir < 0:
			return a.scaledAttr(
				searchStageEnterLeftAttr,
				searchStageEnterTransition,
				style.Enter(style.Of(style.Opacity(0), style.X(-switchSlideOffset))),
				style.Exit(style.Opacity(0)),
			)
		default:
			return a.scaledAttr(
				searchStageExitAttr,
				searchStageExitTransition,
				style.Exit(style.Opacity(0)),
			)
		}
	})
}

func (a *App) hitBlurOutStyle() style.Attr {
	return a.scaledAttr(hitBlurOutAttr, hitBlurOutTransition, style.Blur(searchSwitchBlur))
}

func (a *App) overviewMotionAttr(attr style.Attr, tr ui.Transition, prefix ...style.Attr) style.Attr {
	if !a.PageMotion {
		return style.Attr{}
	}
	return style.Dynamic(func() style.Attr {
		_ = a.sig.revTune.Get()
		if !a.overviewGlideActive() {
			return ui.Animate(nil)
		}
		return a.scaledAttr(attr, tr, prefix...)
	})
}

func (a *App) fromSearchLoad() bool {
	c := a.uiCtx()
	if c == nil {
		return false
	}
	if a.searchSlide.wasLoading && a.Store != nil && a.Store.Search.Result != nil && !store.NoHits(a.Store.Search.Result) {
		a.searchSlide.wasLoading = false
		a.searchSlide.loadedAt = c.Now()
		if a.PageMotion {
			a.beginMotionCapture("Search loaded", 280*time.Millisecond)
		}
	}
	if a.searchSlide.loadedAt.IsZero() {
		return false
	}
	return c.Now().Sub(a.searchSlide.loadedAt) < a.tune.scaleDuration(120*time.Millisecond)
}

func (a *App) fromArtistLoad() bool {
	c := a.uiCtx()
	if c == nil {
		return false
	}
	if a.artistSlide.wasLoading && a.Store != nil {
		ar := &a.Store.Search.Artist
		if ar.Status != store.SearchFailed && ar.Status != store.SearchLoading && len(ar.Albums.Items) > 0 {
			a.artistSlide.wasLoading = false
			a.artistSlide.loadedAt = c.Now()
			if a.PageMotion {
				a.beginMotionCapture("Artist loaded", 280*time.Millisecond)
			}
		}
	}
	if a.artistSlide.loadedAt.IsZero() {
		return false
	}
	return c.Now().Sub(a.artistSlide.loadedAt) < a.tune.scaleDuration(120*time.Millisecond)
}

func (a *App) stageBlurOutMotion(stageExiting *ui.Signal[bool]) style.Attr {
	if !a.PageMotion || stageExiting == nil {
		return style.Attr{}
	}
	return style.Dynamic(func() style.Attr {
		_ = a.sig.revTune.Get()
		if stageExiting.Get() {
			return a.hitBlurOutStyle()
		}
		return style.Attr{}
	})
}

// headRowEnterMotion fades a newly mounted head-row in crisp after the 55 ms
// enter delay when real hits replace cache-miss loading skeletons (head-sk).
// Attached to head-row itself (whose parent visible is already laid out) so
// MyGo's enters() fires reliably.
func (a *App) headRowEnterMotion(inArtistLayer bool) style.Attr {
	if !a.PageMotion {
		return style.Attr{}
	}
	fromLoad := a.fromSearchLoad()
	if inArtistLayer {
		fromLoad = a.fromArtistLoad()
	}
	if !fromLoad {
		return style.Attr{}
	}
	return style.Dynamic(func() style.Attr {
		_ = a.sig.revTune.Get()
		return a.scaledAttr(hitEnterDelayOnlyAttr, hitEnterDelayOnlyTransition, style.Enter(style.Opacity(0)))
	})
}

func (a *App) nearExtraMotion() style.Attr {
	if !a.PageMotion {
		return style.Attr{}
	}
	mountedFromLoad := a.fromSearchLoad()
	var mountGlideGen uint64
	if ui.Untrack(a.overviewGlideActive) {
		c := a.uiCtx()
		if c == nil || a.overviewGlide.startedAt.IsZero() || c.Now().Sub(a.overviewGlide.startedAt) < a.tune.scaleDuration(60*time.Millisecond) {
			mountGlideGen = a.overviewGlide.gen
		}
	}
	return style.Dynamic(func() style.Attr {
		_ = a.sig.revTune.Get()
		if mountedFromLoad || (a.overviewGlideActive() && mountGlideGen != 0 && mountGlideGen == a.overviewGlide.gen) {
			return a.scaledAttr(hitEnterDelayExitAttr, hitEnterDelayExitTransition, style.Enter(style.Opacity(0)), style.Exit(searchExitBlur))
		}
		return a.scaledAttr(hitRestExitAttr, hitRestExitTransition, style.Enter(style.Opacity(0)), style.Exit(searchExitBlur))
	})
}

func (a *App) skeletonBlockMotion() style.Attr {
	if !a.PageMotion {
		return style.Attr{}
	}
	var mountGlideGen uint64
	if ui.Untrack(a.overviewGlideActive) {
		c := a.uiCtx()
		if c == nil || a.overviewGlide.startedAt.IsZero() || c.Now().Sub(a.overviewGlide.startedAt) < a.tune.scaleDuration(60*time.Millisecond) {
			mountGlideGen = a.overviewGlide.gen
		}
	}
	return style.Dynamic(func() style.Attr {
		_ = a.sig.revTune.Get()
		if a.overviewGlideActive() && mountGlideGen != 0 && mountGlideGen == a.overviewGlide.gen {
			return a.scaledAttr(hitEnterDelayExitAttr, hitEnterDelayExitTransition, style.Enter(style.Opacity(0)), style.Exit(searchExitBlur))
		}
		return a.scaledAttr(hitRestExitAttr, hitRestExitTransition, style.Enter(style.Opacity(0)), style.Exit(searchExitBlur))
	})
}

func (a *App) groupColumnMotion(g string) style.Attr {
	if !a.PageMotion {
		return style.Attr{}
	}
	mountedFromLoad := a.fromSearchLoad()
	return style.Dynamic(func() style.Attr {
		_ = a.sig.revTune.Get()
		if !a.overviewGlideActive() {
			if mountedFromLoad {
				return a.scaledAttr(groupEnterAttr, groupEnterTransition, style.Enter(style.Opacity(0)), style.Exit(searchExitBlur))
			}
			return a.scaledAttr(groupRestExitAttr, groupRestExitTransition, style.Exit(searchExitBlur))
		}
		if a.overviewGlide.focusGroup != "" && a.overviewGlide.focusGroup != g {
			if a.overviewGlide.returningToOverview && searchGroupTabIndex(g) < searchGroupTabIndex(a.overviewGlide.focusGroup) {
				return a.scaledAttr(groupEnterBlurAttr, groupEnterBlurTransition, style.Enter(searchExitBlur), style.Exit(searchExitBlur))
			}
			return a.scaledAttr(groupEnterAttr, groupEnterTransition, style.Enter(style.Opacity(0)), style.Exit(searchExitBlur))
		}
		return a.scaledAttr(groupGlideAttr, groupGlideTransition, style.Enter(style.Opacity(0)), style.Exit(searchExitBlur))
	})
}

func (a *App) groupMotion() style.Attr {
	return a.overviewMotionAttr(groupGlideAttr, groupGlideTransition, style.Enter(style.Opacity(0)), style.Exit(searchExitBlur))
}

// titleMotion attaches opacity-only Enter/Exit to groupHead (and Enter-only to
// groupMore). Keeping titleMotionBothAttr directly attached (not gated on the
// overviewGlide signal) ensures the heading's Exit is already resolved when
// ui.Show removes it inside a batched focusGroup watch, while departing groups
// and searchGen remounts unmount their parents at 0 ms without firing it.
func (a *App) titleMotion(withExit bool) style.Attr {
	if !a.PageMotion {
		return style.Attr{}
	}
	if withExit {
		return style.Dynamic(func() style.Attr {
			_ = a.sig.revTune.Get()
			return a.scaledAttr(titleMotionBothAttr, titleMotionBothTransition, style.Enter(style.Opacity(0)), style.Exit(searchExitBlur))
		})
	}
	return a.overviewMotionAttr(titleMotionEnterAttr, titleMotionEnterTransition, style.Enter(style.Opacity(0)))
}

func (a *App) hitMotion(enterX float32) style.Attr {
	if !a.PageMotion {
		return style.Attr{}
	}
	mountedFromLoad := a.fromSearchLoad()
	var snugBase style.Attr
	var snugTr ui.Transition
	if enterX != 0 {
		snugAnim := switchGlide
		snugAnim.Delay = 35 * time.Millisecond
		snugTr = hitMotionExitTransition
		snugTr.Animation = snugAnim
		snugBase = style.Of(
			style.Enter(style.Of(style.Opacity(0), style.X(enterX))),
			style.Exit(searchExitBlur),
			ui.Animate(&snugTr),
		)
	}
	return style.Dynamic(func() style.Attr {
		_ = a.sig.revTune.Get()
		_ = a.sig.revSearch.Get()
		_ = a.sig.revSearchUI.Get()
		inSubtab := a.Store.Search.Focus != ""
		if a.overviewGlideActive() {
			if enterX != 0 {
				return a.scaledAttr(snugBase, snugTr, style.Enter(style.Of(style.Opacity(0), style.X(enterX))), style.Exit(searchExitBlur))
			}
			if inSubtab {
				return a.scaledAttr(hitMotionExitAttr, hitMotionExitTransition, style.Enter(style.Opacity(0)), style.Exit(searchExitBlur))
			}
			return a.scaledAttr(hitMotionAttr, hitMotionTransition, style.Enter(style.Opacity(0)))
		}
		if inSubtab {
			if mountedFromLoad {
				return a.scaledAttr(hitEnterDelayExitAttr, hitEnterDelayExitTransition, style.Enter(style.Opacity(0)), style.Exit(searchExitBlur))
			}
			return a.scaledAttr(hitRestExitAttr, hitRestExitTransition, style.Enter(style.Opacity(0)), style.Exit(searchExitBlur))
		}
		if mountedFromLoad {
			return a.scaledAttr(hitEnterDelayOnlyAttr, hitEnterDelayOnlyTransition, style.Enter(style.Opacity(0)))
		}
		return ui.Animate(nil)
	})
}

func (a *App) artistHitMotion() style.Attr {
	if !a.PageMotion || !a.fromArtistLoad() {
		return style.Attr{}
	}
	return style.Dynamic(func() style.Attr {
		_ = a.sig.revTune.Get()
		return a.scaledAttr(hitEnterDelayOnlyAttr, hitEnterDelayOnlyTransition, style.Enter(style.Opacity(0)))
	})
}

type groupContentMode int

const (
	groupContentGrid groupContentMode = iota
	groupContentEmpty
)

// searchGroups are the overview, every group with hits cut to what one row
// of tiles or rows of song cards hold at width (overviewCount) under its
// title, which opens its tab; or the focused group alone, its next page
// read as the end comes near. While q.Result is nil (cache miss), the same
// groups host inline skeleton cards that dissolve with fade+blur in place
// when real hits arrive.
func (a *App) searchGroups(width func() float32, stageExiting *ui.Signal[bool]) {
	q := &a.Store.Search
	shownGroups := func() []string {
		_ = a.sig.revSearch.Get()
		_ = a.sig.revArtist.Get()
		_ = a.sig.revJobStatus.Get()
		_ = a.sig.revRecords.Get()
		_ = a.sig.revServer.Get()
		_ = a.sig.revSearchUI.Get()
		focus := q.Focus
		if q.Result == nil {
			if focus != "" {
				return []string{focus}
			}
			return []string{"albums", "songs"}
		}
		var out []string
		for _, g := range store.SearchGroups {
			hg := store.HitGroup(q.Result, g)
			if focus != "" && focus != g || focus == "" && (hg == nil || len(hg.Items) == 0) {
				continue
			}
			out = append(out, g)
		}
		return out
	}

	ui.For(shownGroups, func(g string) string {
		return g
	}, func(g string) {
		alone := func() bool {
			_ = a.sig.revSearch.Get()
			_ = a.sig.revArtist.Get()
			_ = a.sig.revJobStatus.Get()
			_ = a.sig.revRecords.Get()
			_ = a.sig.revServer.Get()
			_ = a.sig.revSearchUI.Get()
			return q.Focus == g
		}
		hasResult := func() bool {
			_ = a.sig.revSearch.Get()
			_ = a.sig.revArtist.Get()
			_ = a.sig.revJobStatus.Get()
			_ = a.sig.revRecords.Get()
			_ = a.sig.revServer.Get()
			_ = a.sig.revSearchUI.Get()
			return q.Result != nil
		}

		// Keep q.Overview[g] and q.FocusedCount[g] synced with the rendered
		// counts so q.ShownHits() matches the visible cards.
		syncCount := func(w float32, isAlone bool) {
			if !isAlone {
				q.SetOverview(g, overviewCount(g, w))
				q.SetFocusedCount(g, 0)
				return
			}
			hg := store.HitGroup(q.Result, g)
			if hg == nil || len(hg.Items) == 0 {
				q.SetFocusedCount(g, 0)
				return
			}
			hasMore := hg.NextOffset > 0 && q.More[g] != store.PageFailed
			q.SetFocusedCount(g, focusedGroupCount(g, len(hg.Items), hasMore, w))
		}
		syncCount(ui.Untrack(width), ui.Untrack(alone))
		ui.Effect(func() {
			_ = a.sig.revSearch.Get()
			_ = a.sig.revSearchUI.Get()
			syncCount(width(), alone())
		})

		contentMode := func() groupContentMode {
			_ = a.sig.revSearch.Get()
			_ = a.sig.revArtist.Get()
			_ = a.sig.revJobStatus.Get()
			_ = a.sig.revRecords.Get()
			_ = a.sig.revServer.Get()
			_ = a.sig.revSearchUI.Get()
			if q.Result == nil || !alone() {
				return groupContentGrid
			}
			hg := store.HitGroup(q.Result, g)
			if hg != nil && (len(hg.Items) > 0 || hg.NextOffset > 0) {
				return groupContentGrid
			}
			return groupContentEmpty
		}

		hitsFn := func() []client.SearchHit {
			_ = a.sig.revSearch.Get()
			_ = a.sig.revArtist.Get()
			_ = a.sig.revJobStatus.Get()
			_ = a.sig.revRecords.Get()
			_ = a.sig.revServer.Get()
			_ = a.sig.revSearchUI.Get()
			hg := store.HitGroup(q.Result, g)
			if hg == nil || len(hg.Items) == 0 {
				return nil
			}
			if !alone() {
				n := overviewCount(g, width())
				return hg.Items[:min(n, len(hg.Items))]
			}
			hasMore := hg.NextOffset > 0 && q.More[g] != store.PageFailed
			n := focusedGroupCount(g, len(hg.Items), hasMore, width())
			return hg.Items[:min(n, len(hg.Items))]
		}
		wholeFn := func() bool {
			_ = a.sig.revSearch.Get()
			_ = a.sig.revArtist.Get()
			_ = a.sig.revJobStatus.Get()
			_ = a.sig.revRecords.Get()
			_ = a.sig.revServer.Get()
			_ = a.sig.revSearchUI.Get()
			if !alone() {
				return false
			}
			hg := store.HitGroup(q.Result, g)
			return hg != nil && hg.NextOffset == 0
		}

		skelCountFn := func() int {
			_ = a.sig.revSearch.Get()
			_ = a.sig.revArtist.Get()
			_ = a.sig.revJobStatus.Get()
			_ = a.sig.revRecords.Get()
			_ = a.sig.revServer.Get()
			_ = a.sig.revSearchUI.Get()
			w := width()
			if q.Result == nil {
				if !alone() {
					return overviewCount(g, w)
				}
				if g == "songs" {
					return skeletonMoreRows(g) * songColumns(w)
				}
				return skeletonMoreRows(g) * tileColumns(w)
			}
			if !alone() || q.More[g] == store.PageFailed {
				return 0
			}
			hg := store.HitGroup(q.Result, g)
			if hg == nil || hg.NextOffset == 0 {
				return 0
			}
			if g == "songs" {
				return skeletonMoreRows(g) * songColumns(w)
			}
			return skeletonMoreRows(g) * tileColumns(w)
		}

		ui.Column().Key(g).Style(style.Gap(14), a.groupColumnMotion(g)).Children(func() {
			ui.Show(func() bool { return !alone() }, func() {
				ui.Box().Key("head-slot").Style(
					style.Height(groupRow), style.Width(style.Fill),
					a.titleMotion(true),
				).Children(func() {
					ui.Show(func() bool { return !hasResult() }, func() {
						sw := float32(72)
						if g == "songs" {
							sw = 64
						}
						ui.Box().Key("head-sk").Style(
							style.Position(style.Absolute), style.Left(0), style.Top(8),
							a.skeletonBlockMotion(),
						).Children(func() {
							skeleton(sw, 14)
						})
					})
					ui.Show(hasResult, func() {
						a.groupHead(g)
					})
				})
			})
			ui.DynamicOn(contentMode, func(cm groupContentMode) {
				switch cm {
				case groupContentGrid:
					a.groupGrid(g, hitsFn, wholeFn, skelCountFn, width, stageExiting)
				case groupContentEmpty:
					ui.DynamicOn(func() string {
						_ = a.sig.revSearch.Get()
						_ = a.sig.revArtist.Get()
						_ = a.sig.revJobStatus.Get()
						_ = a.sig.revRecords.Get()
						_ = a.sig.revServer.Get()
						_ = a.sig.revSearchUI.Get()
						return q.Term
					}, func(term string) {
						searchMessage(icSearch, locales.SearchNoGroupForTerm(strings.ToLower(groupTitle(g)), term), "")
					})
				}
			})
			ui.Show(func() bool {
				_ = a.sig.revSearch.Get()
				_ = a.sig.revArtist.Get()
				_ = a.sig.revJobStatus.Get()
				_ = a.sig.revRecords.Get()
				_ = a.sig.revServer.Get()
				_ = a.sig.revSearchUI.Get()
				if !alone() {
					return false
				}
				hg := store.HitGroup(q.Result, g)
				return hg != nil && hg.NextOffset > 0
			}, func() {
				a.groupMore(g, width)
			})
		})
	})
}

// overviewCount is how many hits of group the overview shows at width: a
// row of tiles, or two rows of song cards, four when a row holds one.
func overviewCount(g string, width float32) int {
	if g == "songs" {
		return max(4, 2*songColumns(width))
	}
	return tileColumns(width)
}

// focusedGroupCount returns how many loaded hits of a focused single-group
// subtab to show at width. While more pages remain (hasMore), trailing partial
// rows (such as a lone 6th album from an initial overview fetch wrapping onto
// row 2 of a 5-column grid) are held back until the next page arrives so full
// rows appear together.
func focusedGroupCount(g string, total int, hasMore bool, width float32) int {
	if !hasMore {
		return total
	}
	cols := tileColumns(width)
	if g == "songs" {
		cols = songColumns(width)
	}
	if cols <= 1 || total <= cols {
		return total
	}
	return (total / cols) * cols
}

// groupHead is a group's title in the overview, which opens its tab.
func (a *App) groupHead(g string) {
	headAttrs := []style.Attr{
		style.Position(style.Absolute), style.Left(0), style.Top(0),
		style.Height(groupRow), style.Gap(4), style.Align(style.Center),
		style.Cursor(style.CursorPointer),
	}
	if a.PageMotion && a.fromSearchLoad() {
		headAttrs = append(headAttrs, style.Dynamic(func() style.Attr {
			_ = a.sig.revTune.Get()
			return a.scaledAttr(titleMotionEnterAttr, titleMotionEnterTransition, style.Enter(style.Opacity(0)))
		}))
	}
	head := ui.ButtonBase().Key("head").Style(headAttrs...).Label(locales.SearchSeeAllGroup(strings.ToLower(groupTitle(g)))).Group()
	head.OnClick(func() {
		a.focusGroup(g)
	})
	head.Children(func() {
		display(groupTitle(g), 18)
		ui.Icon(icForward).Style(stForwardChevron)
	})
}

// groupMore drives automatic pagination under a focused group (counting the
// inline skeleton rows in lookahead) and renders only the retry row if loading
// the next page fails; trailing skeleton placeholders live directly inside
// tileGrid/songGrid so they glide with the grid and crossfade in place.
func (a *App) groupMore(g string, width func() float32) {
	c := ui.Current()
	s := a.Store
	q := &s.Search
	st := a.scrollState("home-body")

	// Automatically load the next page as the user approaches the bottom of
	// the loaded results (accounting for the trailing skeleton block height).
	ui.Effect(func() {
		_ = a.sig.revSearch.Get()
		_ = a.sig.revArtist.Get()
		_ = a.sig.revJobStatus.Get()
		_ = a.sig.revRecords.Get()
		_ = a.sig.revServer.Get()
		_ = a.sig.revSearchUI.Get()
		_ = a.sig.fly.Get()
		y, maxY := st.Y(), st.MaxY()
		if q.More[g] == store.PageIdle && !q.Stale && q.Artist.ID == "" && !a.artistFly.moving {
			if maxY-y < loadAhead+skeletonMoreHeight(g, ui.Untrack(width)) {
				s.MoreSearch(g)
				if q.More[g] == store.PageLoading {
					c.After(0, a.Sync)
				}
			}
		}
	})

	ui.Show(func() bool {
		_ = a.sig.revSearch.Get()
		_ = a.sig.revArtist.Get()
		_ = a.sig.revJobStatus.Get()
		_ = a.sig.revRecords.Get()
		_ = a.sig.revServer.Get()
		_ = a.sig.revSearchUI.Get()
		return q.More[g] == store.PageFailed
	}, func() {
		ui.Row().Key("more-failed").Style(
			style.Height(groupRow), style.Gap(10),
			style.Justify(style.Center), style.Align(style.Center),
			a.titleMotion(false),
		).Children(func() {
			ui.Text(locales.SearchCouldNotLoadMore()).Style(style.FontSize(12), style.TextColor(adaptiveInk.Bad))
			button(buttonGhost, locales.ActionTryAgain(), nil).OnClick(func() {
				s.MoreSearch(g)
				a.Sync()
			})
		})
	})
}

// groupGrid lays a group's hits out: songs as cards, the rest as tiles,
// whole when they are all the group has (tileGrid). It moves as its group
// does when the title over it fades away.
func (a *App) groupGrid(g string, hits func() []client.SearchHit, whole func() bool, skelCount func() int, width func() float32, stageExiting *ui.Signal[bool]) {
	grid := ui.Column().Key("grid").Style(a.groupMotion())
	grid.Children(func() {
		if g == "songs" {
			a.songGrid(hits, skelCount, width, false, stageExiting)
			return
		}
		a.tileGrid(g, hits, whole, skelCount, width, false, stageExiting)
	})
}

func searchGroupTabIndex(group string) int {
	if group == "" {
		return 0
	}
	if i := slices.Index(store.SearchGroups, group); i >= 0 {
		return i + 1
	}
	return 0
}

// groupGlideMax is how far down, in DIPs, the search glides back to its
// top as a tab opens from Overview; from further it jumps there.
const groupGlideMax = 400

// focusGroup shows group alone from its top, or the overview for "".
// Overview <-> single-group switches keep scoped shared-element glide so the
// focused group's heading fades away and shared elements glide into place;
// switches between two distinct single groups keep the unified directional
// micro-slide (switchSlide).
func searchGroupDebugName(g string) string {
	if g == "" {
		return locales.SearchOverview()
	}
	return groupTitle(g)
}

func (a *App) focusGroup(group string) {
	prev := a.Store.Search.Focus
	if prev == group {
		return
	}
	if prev != "" && group != "" {
		if a.PageMotion && a.Store.Search.Result != nil {
			a.beginMotionCapture(searchGroupDebugName(prev)+" → "+searchGroupDebugName(group), 360*time.Millisecond)
		}
		a.stopOverviewGlide()
		a.Store.FocusGroup(group)
		a.searchSel = ""
		a.searchKeyed = false
		a.searchSlide.pendingRegionDir = 0
		if a.Store.Search.Result != nil {
			a.searchSlide.pendingGroupDir = switchDir(searchGroupTabIndex(prev), searchGroupTabIndex(group))
			a.searchSlide.pendingGroupTerm = a.Store.Search.Term
		} else {
			a.searchSlide.pendingGroupDir = 0
			a.searchSlide.slideDir = 0
		}
		if st := a.scrolls["home-body"]; st != nil {
			st.ScrollTo(0, 0)
		}
		a.Sync()
		return
	}
	if a.PageMotion && a.Store.Search.Result != nil {
		a.beginMotionCapture(searchGroupDebugName(prev)+" → "+searchGroupDebugName(group), 420*time.Millisecond)
	}
	a.searchSlide.slideDir = 0
	a.searchSlide.pendingGroupDir = 0
	a.searchSlide.pendingRegionDir = 0
	if a.Store.Search.Result != nil {
		focusGroup := group
		if focusGroup == "" {
			focusGroup = prev
		}
		var snugGroup string
		var snugFromCols int
		var snugOldSize, snugNewSize float32
		if prev == "" && group != "" && group != "songs" && a.searchWidth > 0 {
			if hg := store.HitGroup(a.Store.Search.Result, group); hg != nil && hg.NextOffset == 0 && len(hg.Items) > 0 {
				oldCols := tileColumns(a.searchWidth)
				newCols := tileGridColumns(a.searchWidth, len(hg.Items))
				if newCols > oldCols {
					snugGroup = group
					snugFromCols = oldCols
					snugOldSize = tileSize(a.searchWidth, 0)
					snugNewSize = tileSize(a.searchWidth, len(hg.Items))
				}
			}
		}
		a.beginOverviewGlide(focusGroup, group == "", snugGroup, snugFromCols, snugOldSize, snugNewSize)
	} else {
		a.stopOverviewGlide()
	}
	a.Store.FocusGroup(group)
	a.searchSel = ""
	a.searchKeyed = false
	if st := a.scrolls["home-body"]; st != nil {
		if a.PageMotion && group != "" && st.Y() <= groupGlideMax {
			st.ScrollTo(0, 0, a.tune.slowed(switchGlide))
		} else {
			st.ScrollTo(0, 0)
		}
	}
	a.Sync()
}

// groupTabs are Overview and the four groups as one segmented track, and
// the search's region at the right (searchRegion).
func (a *App) groupTabs() {
	q := &a.Store.Search
	ui.Row().Key("tabs-row").Style(style.Width(style.Fill), style.Height(groupRow), style.Gap(8), style.Align(style.Center)).Children(func() {
		a.groupPills(q)
		ui.Spacer()
		a.searchRegion()
	})
}

// regionRow is the region alone at the right of where the tabs go, for a
// search with no results to show: another region may have them.
func (a *App) regionRow() {
	ui.Show(func() bool {
		_ = a.sig.revSearch.Get()
		_ = a.sig.revArtist.Get()
		_ = a.sig.revJobStatus.Get()
		_ = a.sig.revRecords.Get()
		_ = a.sig.revServer.Get()
		_ = a.sig.revSearchUI.Get()
		return store.SearchTermStorefront(a.Store.Search.Term) == "" && len(a.Store.SearchRegions()) >= 2
	}, func() {
		ui.Row().Key("tabs-row").Style(style.Width(style.Fill), style.Height(groupRow), style.Align(style.Center)).Children(func() {
			ui.Spacer()
			a.searchRegion()
		})
	})
}

// groupPills are the tabs of groupTabs, one horizontal segmented track:
// Left/Right switch tabs, Up returns to the search field, and Down/Enter
// enter the active tab's results grid.
func (a *App) groupPills(q *store.Search) {
	groups := append([]string{""}, store.SearchGroups...)
	names := make([]string, len(groups))
	for i, g := range groups {
		names[i] = locales.SearchOverview()
		if g != "" {
			names[i] = groupTitle(g)
		}
	}
	sel := ui.NewSignal(max(slices.Index(groups, q.Focus), 0))
	ui.Watch(func() int {
		_ = a.sig.revSearch.Get()
		_ = a.sig.revArtist.Get()
		_ = a.sig.revJobStatus.Get()
		_ = a.sig.revRecords.Get()
		_ = a.sig.revServer.Get()
		_ = a.sig.revSearchUI.Get()
		return max(slices.Index(groups, q.Focus), 0)
	}, func(idx, _ int) {
		if sel.Peek() != idx {
			sel.Set(idx)
		}
	})
	ui.Watch(sel.Get, func(idx, prev int) {
		if idx >= 0 && idx < len(groups) && groups[idx] != q.Focus {
			a.tabsKeyed = false
			a.focusGroup(groups[idx])
		} else if idx != prev {
			a.tabsKeyed = false
		}
	})

	parts := ui.SegmentedBase(sel)
	track := parts.Group.Key("tabs").Style(
		style.Height(groupRow), style.Padding(3), style.Gap(4),
		style.Radius(radiusFull), style.Background(adaptiveInk.Wash), style.Align(style.Center),
	).FocusGroup(ui.Horizontal).Ref(&a.tabsTrack)
	track.OnShortcut(0, ui.KeyUp, a.requestFieldFocus)
	track.OnShortcut(0, ui.KeyDown, func() { a.enterResults(false) })
	track.OnShortcut(0, ui.KeyEnter, func() { a.enterResults(false) })
	track.OnFocusLeave(func() {
		a.tabsKeyed = false
		a.Sync()
	})

	segs := make([]ui.Element, len(names))
	pillX := ui.NewAnimated(0, segmentSlide)
	pillW := ui.NewAnimated(0, segmentSlide)
	var pillY, pillH float32
	pillReady := ui.NewSignal(false)

	selIdx := ui.NewSelector(sel)
	track.Children(func() {
		for i, name := range names {
			idx := i
			isSel := func() bool { return selIdx.Is(idx) }
			seg := parts.Segment().Style(
				style.Height(groupRow-6), style.Padding(0, 12), style.Radius(radiusFull),
				style.Align(style.Center), style.Cursor(style.CursorPointer),
				style.When(func() bool { return isSel() && !pillReady.Get() }, style.Background(adaptiveInk.Pill)),
				style.When(func() bool { return !isSel() }, style.Hover(style.Background(adaptiveInk.Track))),
			)
			seg.OnPress(func(down bool) {
				if down {
					a.tabsKeyed = false
					a.Sync()
				}
			})
			focusRingWhen(seg, radiusFull, func() bool {
				_ = a.sig.revSearch.Get()
				_ = a.sig.revArtist.Get()
				_ = a.sig.revJobStatus.Get()
				_ = a.sig.revRecords.Get()
				_ = a.sig.revServer.Get()
				_ = a.sig.revSearchUI.Get()
				return isSel() && seg.Focused() && !seg.FocusVisible() && a.tabsKeyed
			})
			segs[idx] = seg
			targetInk := func() style.Color {
				if isSel() {
					return adaptiveInk.PillInk
				}
				return adaptiveInk.Muted
			}
			ink := ui.NewAnimatedColor(ui.Untrack(targetInk), segmentSlide)
			ui.Watch(targetInk, func(col, _ style.Color) {
				ink.Animate(col, a.tune.slowed(segmentSlide))
			})
			seg.Children(func() {
				ui.Text(name).Style(
					style.FontSize(13.5), style.FontWeight(600), style.FontFeatures("tnum"),
					style.TextColor(ink.Get), style.SingleLine(true), style.TextAlign(style.Center),
				)
			})
		}
	})

	if idx := sel.Peek(); idx >= 0 && idx < len(segs) {
		a.activeTab = segs[idx]
	}

	trackSize := track.Size()
	ui.Watch(func() [2]float32 {
		idx := sel.Get()
		_ = trackSize.Get()
		if idx < 0 || idx >= len(segs) {
			return [2]float32{}
		}
		at := track.LayoutBounds()
		chosen := segs[idx].LayoutBounds()
		if chosen.W <= 0 || at.W <= 0 {
			return [2]float32{}
		}
		pillY, pillH = chosen.Y-at.Y, chosen.H
		return [2]float32{chosen.X - at.X, chosen.W}
	}, func(v, _ [2]float32) {
		if v[1] <= 0 {
			return
		}
		if !pillReady.Peek() {
			pillReady.Set(true)
			pillX.Jump(v[0])
			pillW.Jump(v[1])
		} else {
			anim := a.tune.slowed(segmentSlide)
			pillX.Animate(v[0], anim)
			pillW.Animate(v[1], anim)
		}
	})

	ui.Effect(func() {
		_ = pillX.Get()
		_ = pillW.Get()
		idx := sel.Get()
		if idx >= 0 && idx < len(segs) {
			a.activeTab = segs[idx]
		}
		track.Repaint()
	})

	ui.Effect(func() {
		_ = a.sig.revSearch.Get()
		_ = a.sig.revArtist.Get()
		_ = a.sig.revJobStatus.Get()
		_ = a.sig.revRecords.Get()
		_ = a.sig.revServer.Get()
		_ = a.sig.revSearchUI.Get()
		if a.focusTabs {
			idx := max(slices.Index(groups, q.Focus), 0)
			if idx >= 0 && idx < len(segs) && segs[idx].Valid() {
				a.focusTabs = false
				a.activeTab = segs[idx]
				a.activeTab.Focus()
			}
		}
	})

	track.Draw(func(p *ui.Painter, r ui.Rect) {
		if !pillReady.Peek() {
			idx := sel.Peek()
			if idx >= 0 && idx < len(segs) {
				at := track.LayoutBounds()
				chosen := segs[idx].LayoutBounds()
				if chosen.W > 0 && at.W > 0 {
					pillY, pillH = chosen.Y-at.Y, chosen.H
					p.Fill(ui.Rect{X: r.X + chosen.X - at.X, Y: r.Y + pillY, W: chosen.W, H: pillH}, adaptiveInk.Pill, radiusFull)
				}
			}
			return
		}
		p.Fill(ui.Rect{X: r.X + pillX.Peek(), Y: r.Y + pillY, W: pillW.Peek(), H: pillH}, adaptiveInk.Pill, radiusFull)
	})
}

type artistContentMode int

const (
	artistContentFailed artistContentMode = iota
	artistContentEmpty
	artistContentGrid
)

type artistBackCopy struct {
	text, label string
}

// artistView is the open artist: its round cover, name and Download all
// over its albums.
func (a *App) artistView(width func() float32) {
	c := ui.Current()
	s := a.Store
	q := &s.Search
	a.artistSlide.slide.bind(c)

	currentArtist := func() *store.ArtistPages {
		ar := &q.Artist
		if ar.ID == "" && a.artistFly.leaving.ID != "" {
			ar = &a.artistFly.leaving
		}
		return ar
	}

	if cur := ui.Untrack(currentArtist); cur.Status == store.SearchLoading {
		a.artistSlide.wasLoading = true
	}

	artistGen := ui.NewSignal(a.artistSlide.gen)
	ui.Watch(func() uint64 {
		return a.sig.revSearch.Get() ^ (a.sig.revArtist.Get() << 16) ^ (a.sig.revSearchUI.Get() << 32)
	}, func(_, _ uint64) {
		ar := currentArtist()
		if a.artistSlide.shownArtistID != "" && a.artistSlide.shownArtistID != ar.ID {
			a.artistSlide.clearKeepingSignal()
		}
		if ar.Status == store.SearchFailed {
			a.artistSlide.clearKeepingSignal()
			return
		}
		if ar.Status == store.SearchLoading {
			a.artistSlide.clearKeepingSignal()
			a.artistSlide.wasLoading = true
			return
		}
		if a.artistSlide.wasLoading && len(ar.Albums.Items) > 0 {
			a.artistSlide.wasLoading = false
			a.artistSlide.loadedAt = c.Now()
			if a.PageMotion {
				a.beginMotionCapture("Artist loaded", 280*time.Millisecond)
			}
		}
		opts := artistShelfOptions(ar)
		curInclude := activeArtistInclude(ar, opts)
		if dir := a.artistSlide.pendingDir; dir != 0 {
			switch {
			case a.artistSlide.pendingArtist != ar.ID:
				a.artistSlide.pendingDir = 0
			case !ar.Switching && curInclude != a.artistSlide.pendingInclude:
				a.artistSlide.gen++
				a.startSwitchSlide(&a.artistSlide.slide, dir, "Artist shelf")
				artistGen.Set(a.artistSlide.gen)
				a.artistSlide.pendingDir = 0
			}
		}
		if len(ar.Albums.Items) == 0 {
			a.artistSlide.slide.reset()
			if !ar.Switching {
				a.artistSlide.shownArtistID = ""
				a.artistSlide.shownInclude = ""
			}
			return
		}
		if ar.Switching {
			a.artistSlide.slide.reset()
			return
		}
		a.artistSlide.shownArtistID = ar.ID
		a.artistSlide.shownInclude = curInclude
	})

	ui.Column().Style(style.Gap(16)).Children(func() {
		ui.DynamicOn(func() artistBackCopy {
			_ = a.sig.revSearch.Get()
			_ = a.sig.revArtist.Get()
			_ = a.sig.revJobStatus.Get()
			_ = a.sig.revRecords.Get()
			_ = a.sig.revServer.Get()
			_ = a.sig.revSearchUI.Get()
			if s.Search.Term == "" {
				if len(s.Omni.Links) > 0 {
					return artistBackCopy{locales.NavLinks(), locales.SearchBackToLinks()}
				}
				return artistBackCopy{locales.NavHome(), locales.SearchBackToHome()}
			}
			return artistBackCopy{locales.NavResults(), locales.SearchBackToResults()}
		}, func(bc artistBackCopy) {
			back := button(buttonGhost, bc.text, icBack).Label(bc.label).Style(style.AlignSelf(style.Start)).Ref(&a.artistBack)
			back.OnShortcut(0, ui.KeyUp, a.requestFieldFocus)
			back.OnShortcut(0, ui.KeyDown, func() { a.enterResults(false) })
			back.OnPress(func(down bool) {
				if down {
					a.backKeyed = false
					a.Sync()
				}
			})
			back.OnFocusLeave(func() {
				a.backKeyed = false
				a.Sync()
			})
			focusRingWhen(back, radiusControl, func() bool {
				_ = a.sig.revSearch.Get()
				_ = a.sig.revArtist.Get()
				_ = a.sig.revJobStatus.Get()
				_ = a.sig.revRecords.Get()
				_ = a.sig.revServer.Get()
				_ = a.sig.revSearchUI.Get()
				return back.Focused() && !back.FocusVisible() && a.backKeyed
			})
			ui.Effect(func() {
				_ = a.sig.revSearch.Get()
				_ = a.sig.revArtist.Get()
				_ = a.sig.revJobStatus.Get()
				_ = a.sig.revRecords.Get()
				_ = a.sig.revServer.Get()
				_ = a.sig.revSearchUI.Get()
				if a.focusArtistBack && a.artistBack.Valid() {
					a.focusArtistBack = false
					a.artistBack.Focus()
				}
			})
			back.OnClick(func() {
				if s.Search.Artist.ID != "" {
					keyed := back.FocusVisible() || a.backKeyed
					a.backKeyed = false
					a.closeArtist(keyed)
					a.Sync()
				}
			})
		})

		ui.Row().Style(style.Gap(20), style.Align(style.Center)).Children(func() {
			cover := widgets.ShowCover(func() widgets.Cover {
				_ = a.sig.revSearch.Get()
				_ = a.sig.revArtist.Get()
				_ = a.sig.revJobStatus.Get()
				_ = a.sig.revRecords.Get()
				_ = a.sig.revServer.Get()
				_ = a.sig.revSearchUI.Get()
				_ = a.sig.fly.Get()
				h := currentArtist().Artist
				return widgets.Cover{
					ArtTemplate: h.ArtworkURL,
					ArtPx:       192,
					HoldArt:     a.holdArt,
					ArtKey:      artKey,
					Image:       a.artistAvatarFallback(h),
					Placeholder: hitPalette(h).Bg,
					Size:        96,
					Radius:      radiusFull,
					Color:       1,
				}
			})
			a.artistFlyDest(cover)
			ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(4)).Children(func() {
				nameStyle := style.Of(style.FontSize(26), style.FontWeight(800), style.LetterSpacing(-0.02*26), style.LineHeight(1.05))
				if isCJK() {
					nameStyle = style.Of(style.FontSize(26), style.FontWeight(700), style.LineHeight(1.12))
				}
				ui.Text(func() string {
					_ = a.sig.revSearch.Get()
					_ = a.sig.revArtist.Get()
					_ = a.sig.revJobStatus.Get()
					_ = a.sig.revRecords.Get()
					_ = a.sig.revServer.Get()
					_ = a.sig.revSearchUI.Get()
					return firstNonEmptyStr(currentArtist().Artist.Name, locales.ArtistDefaultName())
				}).Style(nameStyle, style.SingleLine(true), style.Ellipsis("…"))
				ui.Text(func() string {
					_ = a.sig.revSearch.Get()
					_ = a.sig.revArtist.Get()
					_ = a.sig.revJobStatus.Get()
					_ = a.sig.revRecords.Get()
					_ = a.sig.revServer.Get()
					_ = a.sig.revSearchUI.Get()
					ar := currentArtist()
					facts := []string{}
					if ar.Artist.Genre != "" {
						facts = append(facts, ar.Artist.Genre)
					}
					if ar.Status == store.SearchReady {
						facts = append(facts, albumCount(ar))
					}
					return strings.Join(facts, " · ")
				}).Style(style.FontSize(13), style.TextColor(adaptiveInk.Muted), style.SingleLine(true), style.Ellipsis("…"))
			})
			ui.DynamicOn(func() int {
				_ = a.sig.revSearch.Get()
				_ = a.sig.revArtist.Get()
				_ = a.sig.revJobStatus.Get()
				_ = a.sig.revRecords.Get()
				_ = a.sig.revServer.Get()
				_ = a.sig.revSearchUI.Get()
				ar := currentArtist()
				if ar.Status != store.SearchReady {
					return 0
				}
				if len(artistShelfOptions(ar)) > 1 {
					return 2
				}
				return 1
			}, func(rightMode int) {
				switch rightMode {
				case 2:
					ui.Column().Style(style.Height(96), style.Align(style.End), style.Justify(style.End), style.Gap(10)).Children(func() {
						a.downloadAll(currentArtist)
						a.artistShelfPills(currentArtist)
					})
				case 1:
					a.downloadAll(currentArtist)
				}
			})
		})
	})

	contentMode := func() artistContentMode {
		_ = a.sig.revSearch.Get()
		_ = a.sig.revArtist.Get()
		_ = a.sig.revJobStatus.Get()
		_ = a.sig.revRecords.Get()
		_ = a.sig.revServer.Get()
		_ = a.sig.revSearchUI.Get()
		ar := currentArtist()
		switch ar.Status {
		case store.SearchFailed:
			return artistContentFailed
		case store.SearchLoading:
			return artistContentGrid
		}
		if len(ar.Albums.Items) == 0 && !ar.Switching {
			return artistContentEmpty
		}
		return artistContentGrid
	}

	ui.DynamicOn(contentMode, func(cm artistContentMode) {
		switch cm {
		case artistContentFailed:
			ui.DynamicOn(func() string {
				_ = a.sig.revSearch.Get()
				_ = a.sig.revArtist.Get()
				_ = a.sig.revJobStatus.Get()
				_ = a.sig.revRecords.Get()
				_ = a.sig.revServer.Get()
				_ = a.sig.revSearchUI.Get()
				return currentArtist().Err
			}, func(why string) {
				searchFailed(why, func() {
					s.RetryArtist()
					a.Sync()
				})
			})
		case artistContentEmpty:
			ui.DynamicOn(func() string {
				_ = a.sig.revSearch.Get()
				_ = a.sig.revArtist.Get()
				_ = a.sig.revJobStatus.Get()
				_ = a.sig.revRecords.Get()
				_ = a.sig.revServer.Get()
				_ = a.sig.revSearchUI.Get()
				ar := currentArtist()
				return activeArtistInclude(ar, artistShelfOptions(ar))
			}, func(inc string) {
				searchMessage(icLibrary, locales.ArtistNoReleasesIn(locales.ArtistSectionLabel(inc, domain.ArtistSectionLabel(inc))), "")
			})
		case artistContentGrid:
			ui.Box().Key("artist-shelf-stage").Style(
				style.Width(func() style.Length { return style.Px(width()) }),
			).Children(func() {
				ui.DynamicOn(artistGen.Get, func(gen int) {
					gridWrap := ui.Column().Key(artistCurKey(gen)).Style(
						style.Gap(14),
						style.Width(func() style.Length { return style.Px(width()) }),
						ui.LiveOpacity(func() float32 {
							_ = a.sig.revSearch.Get()
							_ = a.sig.revArtist.Get()
							_ = a.sig.revJobStatus.Get()
							_ = a.sig.revRecords.Get()
							_ = a.sig.revServer.Get()
							_ = a.sig.revSearchUI.Get()
							sliding, alpha, _ := a.artistSlide.slide.eval(a.PageMotion)
							if sliding {
								return alpha
							}
							if currentArtist().Switching && a.waited(true, a.artistSlide.switchSent) {
								return 0.5
							}
							return 1
						}),
						ui.LivePose(func() style.Transform {
							sliding, _, offsetX := a.artistSlide.slide.eval(a.PageMotion)
							if sliding {
								return style.Transform{X: offsetX}
							}
							return style.Transform{}
						}),
					)
					gridWrap.Children(func() {
						a.tileGrid("album", func() []client.SearchHit {
							_ = a.sig.revSearch.Get()
							_ = a.sig.revArtist.Get()
							_ = a.sig.revJobStatus.Get()
							_ = a.sig.revRecords.Get()
							_ = a.sig.revServer.Get()
							_ = a.sig.revSearchUI.Get()
							ar := currentArtist()
							if ar.Status == store.SearchLoading {
								return nil
							}
							return ar.Albums.Items
						}, func() bool {
							_ = a.sig.revSearch.Get()
							_ = a.sig.revArtist.Get()
							_ = a.sig.revJobStatus.Get()
							_ = a.sig.revRecords.Get()
							_ = a.sig.revServer.Get()
							_ = a.sig.revSearchUI.Get()
							ar := currentArtist()
							return ar.Status != store.SearchLoading && ar.Albums.NextOffset == 0
						}, func() int {
							_ = a.sig.revSearch.Get()
							_ = a.sig.revArtist.Get()
							_ = a.sig.revJobStatus.Get()
							_ = a.sig.revRecords.Get()
							_ = a.sig.revServer.Get()
							_ = a.sig.revSearchUI.Get()
							ar := currentArtist()
							if ar.Status == store.SearchLoading {
								return tileColumns(width())
							}
							if len(ar.Albums.Items) == 0 && ar.Switching && a.waited(true, a.artistSlide.switchSent) {
								return tileColumns(width())
							}
							return 0
						}, width, true, nil)
						type moreKey struct {
							more bool
							st   store.PageState
						}
						ui.DynamicOn(func() moreKey {
							_ = a.sig.revSearch.Get()
							_ = a.sig.revArtist.Get()
							_ = a.sig.revJobStatus.Get()
							_ = a.sig.revRecords.Get()
							_ = a.sig.revServer.Get()
							_ = a.sig.revSearchUI.Get()
							ar := currentArtist()
							return moreKey{more: ar.Albums.NextOffset > 0, st: ar.More}
						}, func(mk moreKey) {
							morePage("artist", mk.more, mk.st, func() {
								s.MoreArtist()
								a.Sync()
							})
						})
					})
				})
			})
		}
	})
}

func (a *App) artistShelfPills(currentArtist func() *store.ArtistPages) {
	c := ui.Current()
	s := a.Store
	ui.DynamicOn(func() string {
		_ = a.sig.revSearch.Get()
		_ = a.sig.revArtist.Get()
		_ = a.sig.revJobStatus.Get()
		_ = a.sig.revRecords.Get()
		_ = a.sig.revServer.Get()
		_ = a.sig.revSearchUI.Get()
		ar := currentArtist()
		opts := artistShelfOptions(ar)
		if len(opts) <= 1 {
			return ""
		}
		var b strings.Builder
		b.WriteString(ar.ID)
		for _, o := range opts {
			b.WriteByte('|')
			b.WriteString(o.id)
		}
		return b.String()
	}, func(key string) {
		if key == "" {
			return
		}
		ar0 := currentArtist()
		opts := artistShelfOptions(ar0)
		labels := make([]string, len(opts))
		for i, o := range opts {
			labels[i] = o.label
		}
		indexFor := func(inc string) int {
			for i, o := range opts {
				if o.id == inc {
					return i
				}
			}
			return 0
		}
		selIdx := ui.NewSignal(indexFor(activeArtistInclude(ar0, opts)))
		ui.Watch(func() int {
			_ = a.sig.revSearch.Get()
			_ = a.sig.revArtist.Get()
			_ = a.sig.revJobStatus.Get()
			_ = a.sig.revRecords.Get()
			_ = a.sig.revServer.Get()
			_ = a.sig.revSearchUI.Get()
			ar := currentArtist()
			return indexFor(activeArtistInclude(ar, opts))
		}, func(idx, _ int) {
			if selIdx.Peek() != idx {
				selIdx.Set(idx)
			}
		})
		ui.Watch(selIdx.Get, func(idx, prev int) {
			if idx < 0 || idx >= len(opts) || s.Search.Artist.ID == "" {
				return
			}
			cur := activeArtistInclude(&s.Search.Artist, opts)
			if opts[idx].id == cur {
				return
			}
			a.searchSel = ""
			if dir := switchDir(prev, idx); a.PageMotion && !c.Preferences().ReduceMotion && dir != 0 && a.artistSlide.shownArtistID == s.Search.Artist.ID {
				a.artistSlide.pendingArtist = a.artistSlide.shownArtistID
				a.artistSlide.pendingInclude = a.artistSlide.shownInclude
				a.artistSlide.pendingDir = dir
			} else {
				a.artistSlide.pendingDir = 0
				a.artistSlide.slide.reset()
			}
			a.artistSlide.switchSent = c.Now()
			s.SelectArtistInclude(opts[idx].id)
			a.Sync()
		})
		segmented("artist-shelf", selIdx, labels, nil)
	})
}

// chosenHit is the hit Return acts on: the one picked with the arrows or a
// click, while it is still shown.
func (a *App) chosenHit(hits []client.SearchHit) *client.SearchHit {
	for i := range hits {
		if store.HitKey(hits[i]) == a.searchSel {
			return &hits[i]
		}
	}
	return nil
}

// keyedRing reports whether the hit the keys chose shows its ring: only
// while the results grid itself holds keyboard focus and no artist flight
// is in progress, so at most one focus ring is ever shown.
func (a *App) keyedRing() bool {
	return a.sig.searchKeyed.Get() && !a.artistFly.moving && a.gridFocus.Valid() && a.gridFocus.Focused()
}

// requestFieldFocus moves keyboard focus to home's search field and clears
// competing search-bar/grid focus flags.
func (a *App) requestFieldFocus() {
	a.focusField = true
	a.focusGrid = false
	a.focusTabs = false
	a.focusArtistBack = false
	a.tabsKeyed = false
	a.backKeyed = false
	a.Sync()
}

// requestGridFocus moves keyboard focus into the results grid browsing
// anchor so only the chosen result card shows a focus ring.
func (a *App) requestGridFocus() {
	a.focusGrid = true
	a.focusField = false
	a.focusTabs = false
	a.focusArtistBack = false
	a.tabsKeyed = false
	a.backKeyed = false
	a.syncSearchSel()
	if a.gridFocus.Valid() {
		a.focusGrid = false
		if !a.gridFocus.Focused() {
			a.gridFocus.Focus()
		}
		return
	}
	a.sig.gridFocusReq.Set(a.sig.gridFocusReq.Peek() + 1)
}

// enterTabs moves keyboard focus up from the first row of results to the
// active group tab.
func (a *App) enterTabs() {
	a.searchSel = ""
	a.searchKeyed = false
	a.focusTabs = true
	a.tabsKeyed = true
	a.focusField = false
	a.focusGrid = false
	a.focusArtistBack = false
	a.backKeyed = false
	a.Sync()
}

// enterArtistBack moves keyboard focus up from the first row of an artist's
// albums to the Results back button.
func (a *App) enterArtistBack() {
	a.searchSel = ""
	a.searchKeyed = false
	a.focusArtistBack = true
	a.backKeyed = true
	a.focusField = false
	a.focusGrid = false
	a.focusTabs = false
	a.tabsKeyed = false
	a.Sync()
}

// enterResults focuses the results grid and picks either the remembered hit
// (when keepChosen is true and it is still shown) or the first shown hit.
func (a *App) enterResults(keepChosen bool) bool {
	hits := a.Store.Search.ShownHits()
	if len(hits) == 0 {
		return false
	}
	if !keepChosen || a.chosenHit(hits) == nil {
		a.searchSel = store.HitKey(hits[0])
	}
	a.searchReveal, a.searchKeyed = true, true
	a.requestGridFocus()
	return true
}

// downFromField handles Down while the search field has focus: enters the
// results grid when hits are shown, or moves to the top bar when the active
// tab has no hits.
func (a *App) downFromField() bool {
	q := &a.Store.Search
	if q.Artist.ID != "" {
		if a.enterResults(true) {
			return true
		}
		a.enterArtistBack()
		return true
	}
	if a.enterResults(true) {
		return true
	}
	if q.Result != nil && !store.NoHits(q.Result) {
		a.enterTabs()
		return true
	}
	return false
}

// searchSection describes one rendered grid of hits and its exact column
// count at the current results width.
type searchSection struct {
	items []client.SearchHit
	cols  int
}

func (a *App) resultsWidth() float32 {
	if a.searchWidth > 0 {
		return a.searchWidth
	}
	return homeMaxWidth
}

// searchSections returns the currently rendered result grids in vertical
// order with the exact column counts matching tileGrid and songGrid.
func (a *App) searchSections() []searchSection {
	q := &a.Store.Search
	w := a.resultsWidth()
	if q.Artist.ID != "" {
		items := q.Artist.Albums.Items
		if len(items) == 0 {
			return nil
		}
		count := 0
		if q.Artist.Albums.NextOffset == 0 {
			count = len(items)
		}
		return []searchSection{{items: items, cols: tileGridColumns(w, count)}}
	}
	if q.Result == nil {
		return nil
	}
	if q.Focus != "" {
		hg := store.HitGroup(q.Result, q.Focus)
		if hg == nil || len(hg.Items) == 0 {
			return nil
		}
		items := hg.Items
		if n := q.FocusedCount[q.Focus]; n > 0 && n < len(items) {
			items = items[:n]
		}
		cols := songColumns(w)
		if q.Focus != "songs" {
			count := 0
			if hg.NextOffset == 0 {
				count = len(items)
			}
			cols = tileGridColumns(w, count)
		}
		return []searchSection{{items: items, cols: cols}}
	}
	var out []searchSection
	for _, g := range store.SearchGroups {
		hg := store.HitGroup(q.Result, g)
		if hg == nil || len(hg.Items) == 0 {
			continue
		}
		items := hg.Items
		if n, ok := q.Overview[g]; ok && n < len(items) {
			items = items[:n]
		}
		cols := tileColumns(w)
		if g == "songs" {
			cols = songColumns(w)
		}
		out = append(out, searchSection{items: items, cols: cols})
	}
	return out
}

// mapGridCol projects column col in a fromCols-wide grid onto the
// horizontally aligned column in a toCols-wide grid.
func mapGridCol(col, fromCols, toCols int) int {
	if fromCols <= 1 || toCols <= 1 {
		return 0
	}
	if fromCols == toCols {
		return min(max(col, 0), toCols-1)
	}
	return min(((2*col+1)*toCols)/(2*fromCols), toCols-1)
}

func (a *App) selectHit(h client.SearchHit) {
	a.searchSel = store.HitKey(h)
	a.searchReveal, a.searchKeyed = true, true
	a.requestGridFocus()
}

// moveHitX steps horizontally through shown results in reading order.
func (a *App) moveHitX(dx int) {
	hits := a.Store.Search.ShownHits()
	if len(hits) == 0 {
		return
	}
	i := -1
	for j := range hits {
		if store.HitKey(hits[j]) == a.searchSel {
			i = j
			break
		}
	}
	switch {
	case i < 0 && dx < 0:
		i = len(hits) - 1
	case i < 0:
		i = 0
	default:
		i = min(max(i+dx, 0), len(hits)-1)
	}
	a.selectHit(hits[i])
}

// moveHitY steps vertically by the rendered grid's column count, crossing
// between stacked overview groups with aligned columns and moving up from
// the first row into the top group tabs (or the artist view's Results button).
func (a *App) moveHitY(dy int) {
	q := &a.Store.Search
	sections := a.searchSections()
	if len(sections) == 0 {
		if dy < 0 {
			if q.Artist.ID != "" {
				a.enterArtistBack()
			} else if q.Result != nil && !store.NoHits(q.Result) {
				a.enterTabs()
			}
		}
		return
	}
	secIdx, itemIdx := -1, -1
	for si, sec := range sections {
		for ii := range sec.items {
			if store.HitKey(sec.items[ii]) == a.searchSel {
				secIdx, itemIdx = si, ii
				break
			}
		}
		if secIdx >= 0 {
			break
		}
	}
	if secIdx < 0 {
		if dy > 0 {
			a.selectHit(sections[0].items[0])
			return
		}
		if q.Artist.ID != "" {
			a.enterArtistBack()
			return
		}
		last := sections[len(sections)-1]
		a.selectHit(last.items[len(last.items)-1])
		return
	}
	sec := sections[secIdx]
	row, col := itemIdx/sec.cols, itemIdx%sec.cols
	rows := (len(sec.items) + sec.cols - 1) / sec.cols
	if dy > 0 {
		if row+1 < rows {
			nextIdx := min((row+1)*sec.cols+col, len(sec.items)-1)
			a.selectHit(sec.items[nextIdx])
			return
		}
		if secIdx+1 < len(sections) {
			next := sections[secIdx+1]
			targetCol := mapGridCol(col, sec.cols, next.cols)
			rowLen := min(next.cols, len(next.items))
			a.selectHit(next.items[min(targetCol, rowLen-1)])
			return
		}
		a.selectHit(sec.items[itemIdx])
		return
	}
	if row > 0 {
		a.selectHit(sec.items[(row-1)*sec.cols+col])
		return
	}
	if secIdx > 0 {
		prev := sections[secIdx-1]
		prevLastRow := (len(prev.items) - 1) / prev.cols
		rowStart := prevLastRow * prev.cols
		rowLen := len(prev.items) - rowStart
		targetCol := mapGridCol(col, sec.cols, prev.cols)
		a.selectHit(prev.items[rowStart+min(targetCol, rowLen-1)])
		return
	}
	if q.Artist.ID != "" {
		a.enterArtistBack()
		return
	}
	a.enterTabs()
}

// jumpHit jumps to the first (last == false) or last (last == true) shown hit.
func (a *App) jumpHit(last bool) {
	hits := a.Store.Search.ShownHits()
	if len(hits) == 0 {
		return
	}
	if last {
		a.selectHit(hits[len(hits)-1])
		return
	}
	a.selectHit(hits[0])
}

// bindGridKeys attaches 2D grid navigation shortcuts to the results grid
// focus anchor so they only run while browsing results, never competing
// with text inputs, group tabs, region selects, or popover menus.
func (a *App) bindGridKeys(grid ui.Element) {
	grid.OnShortcut(0, ui.KeyDown, func() { a.moveHitY(1) })
	grid.OnShortcut(0, ui.KeyUp, func() { a.moveHitY(-1) })
	grid.OnShortcut(0, ui.KeyRight, func() { a.moveHitX(1) })
	grid.OnShortcut(0, ui.KeyLeft, func() { a.moveHitX(-1) })
	grid.OnShortcut(0, ui.KeyHome, func() { a.jumpHit(false) })
	grid.OnShortcut(0, ui.KeyEnd, func() { a.jumpHit(true) })
	grid.OnShortcut(0, ui.KeyEnter, a.actOnHit)
}

// searchKeys are the search's window keys: layered Escape unwind from
// anywhere (behind overlays/menus), plus grid entry shortcuts when nothing
// in the window currently has focus.
func (a *App) searchKeys() {
	c := ui.Current()
	s := a.Store
	ui.Show(func() bool {
		return !c.Root().FocusWithin()
	}, func() {
		ui.Shortcut(0, ui.KeyDown, func() { a.moveHitY(1) })
		ui.Shortcut(0, ui.KeyUp, func() { a.moveHitY(-1) })
		ui.Shortcut(0, ui.KeyRight, func() { a.moveHitX(1) })
		ui.Shortcut(0, ui.KeyLeft, func() { a.moveHitX(-1) })
		ui.Shortcut(0, ui.KeyHome, func() { a.jumpHit(false) })
		ui.Shortcut(0, ui.KeyEnd, func() { a.jumpHit(true) })
		ui.Shortcut(0, ui.KeyEnter, a.actOnHit)
	})
	ui.Shortcut(0, ui.KeyEscape, func() {
		switch {
		case s.Search.Artist.ID != "":
			a.closeArtist(a.artistOpenedByKeys)
			a.Sync()
		case s.Search.Focus != "":
			a.focusGroup("")
			a.requestFieldFocus()
		case a.searchSel != "":
			a.searchSel = ""
			a.searchKeyed = false
			a.requestFieldFocus()
		case a.tabsTrack.Valid() && a.tabsTrack.FocusWithin():
			a.requestFieldFocus()
		default:
			a.clearField()
		}
	})
}

// actOnHit is Return: the first press picks the first hit and enters the
// results grid, then an album, a playlist or an artist opens, as a click
// does, and a song downloads.
func (a *App) actOnHit() {
	s := a.Store
	hits := s.Search.ShownHits()
	h := a.chosenHit(hits)
	if h == nil {
		if len(hits) > 0 {
			a.selectHit(hits[0])
		}
		return
	}
	switch h.Type {
	case "artist":
		a.artistOpenedByKeys = true
		a.openArtist(*h, ui.Rect{}, 0)
		a.Sync()
		return
	case "album", "playlist":
		a.openingFrom("hit:" + store.HitKey(*h))
		a.OpenAlbum(*h)
		return
	}
	if m, _ := s.HitMark(*h); m != store.MarkActive {
		a.download(*h)
		a.Sync()
	}
}

// artistShelfOptions builds the dynamic, non-empty shelf options for an artist:
// "All" (the four primary shelves) followed by each non-empty native Apple Music
// shelf returned by the backend. Empty shelves are omitted.
func artistShelfOptions(ar *store.ArtistPages) []artistShelfOption {
	if len(ar.Sections) == 0 {
		return nil
	}
	opts := make([]artistShelfOption, 0, len(ar.Sections)+1)
	if ar.PrimaryTotal > 0 {
		opts = append(opts, artistShelfOption{
			id:    domain.ArtistIncludeAll,
			label: locales.ArtistSectionLabel(domain.ArtistIncludeAll, domain.ArtistSectionLabel(domain.ArtistIncludeAll)),
			count: ar.PrimaryTotal,
		})
	}
	for _, sec := range ar.Sections {
		if sec.Count <= 0 {
			continue
		}
		fallback := sec.Label
		if fallback == "" {
			fallback = domain.ArtistSectionLabel(sec.ID)
		}
		label := locales.ArtistSectionLabel(sec.ID, fallback)
		opts = append(opts, artistShelfOption{
			id:    sec.ID,
			label: label,
			count: sec.Count,
		})
	}
	return opts
}

func activeArtistInclude(ar *store.ArtistPages, opts []artistShelfOption) string {
	inc := ar.Include
	if inc == "" {
		inc = domain.ArtistIncludeAll
	}
	if len(opts) == 0 {
		return inc
	}
	for _, o := range opts {
		if o.id == inc {
			return inc
		}
	}
	return opts[0].id
}

func artistHasAppearsOn(ar *store.ArtistPages) bool {
	for _, sec := range ar.Sections {
		if sec.ID == domain.ArtistIncludeAppearsOn && sec.Count > 0 {
			return true
		}
	}
	return false
}

func shelfCountText(include string, n int) string {
	switch include {
	case domain.ArtistIncludeAlbums:
		return locales.CountAlbums(n)
	case domain.ArtistIncludeSingles:
		return locales.CountSinglesAndEPs(n)
	case domain.ArtistIncludeLive:
		return locales.CountLiveAlbums(n)
	case domain.ArtistIncludeCompilations:
		return locales.CountCompilations(n)
	case domain.ArtistIncludeAppearsOn:
		return locales.CountAppearances(n)
	default:
		return locales.CountReleases(n)
	}
}

// albumCount describes the number of releases in the artist's currently active
// shelf (or loaded pages when section metadata is absent).
func albumCount(ar *store.ArtistPages) string {
	opts := artistShelfOptions(ar)
	cur := activeArtistInclude(ar, opts)
	for _, o := range opts {
		if o.id == cur && o.count > 0 {
			return shelfCountText(cur, o.count)
		}
	}
	n := len(ar.Albums.Items)
	if ar.Albums.NextOffset > 0 {
		return locales.CountReleasesPlus(n)
	}
	return locales.CountReleases(n)
}

func artistActionLabel(include string) string {
	switch include {
	case domain.ArtistIncludeAlbums:
		return locales.ArtistDownloadAlbums()
	case domain.ArtistIncludeSingles:
		return locales.ArtistDownloadSingles()
	case domain.ArtistIncludeLive:
		return locales.ArtistDownloadLive()
	case domain.ArtistIncludeCompilations:
		return locales.ArtistDownloadCompilations()
	case domain.ArtistIncludeAppearsOn:
		return locales.ArtistDownloadAppearsOn()
	default:
		return locales.ArtistDownloadAll()
	}
}

type downloadAllState struct {
	inQueue      bool
	waiting      bool
	cur          string
	curCount     int
	hasAppearsOn bool
}

// downloadAll renders the artist header download button following the currently
// active shelf pill and opening a confirmation dialog before queuing bulk work.
func (a *App) downloadAll(currentArtist func() *store.ArtistPages) {
	s := a.Store
	ui.DynamicOn(func() downloadAllState {
		_ = a.sig.revSearch.Get()
		_ = a.sig.revArtist.Get()
		_ = a.sig.revJobStatus.Get()
		_ = a.sig.revRecords.Get()
		_ = a.sig.revServer.Get()
		_ = a.sig.revSearchUI.Get()
		ar := currentArtist()
		if m, _ := s.HitMark(ar.Artist); m == store.MarkActive {
			return downloadAllState{inQueue: true}
		}
		since, starting := s.Search.Starting[store.HitKey(ar.Artist)]
		if a.waited(starting, since) {
			return downloadAllState{waiting: true}
		}
		opts := artistShelfOptions(ar)
		cur := activeArtistInclude(ar, opts)
		curCount := 0
		for _, o := range opts {
			if o.id == cur {
				curCount = o.count
				break
			}
		}
		return downloadAllState{
			cur:          cur,
			curCount:     curCount,
			hasAppearsOn: artistHasAppearsOn(ar),
		}
	}, func(st downloadAllState) {
		ui.Row().Style(style.Height(30), style.Align(style.Center), style.NoShrink(true)).Children(func() {
			switch {
			case st.inQueue:
				pill(pillRun, icDown, locales.TileInQueue())
			case st.waiting:
				pill(pillWait, nil, locales.LinkStarting())
			default:
				button(buttonPlain, artistActionLabel(st.cur), nil).OnClick(func() {
					ar := currentArtist()
					a.askArtistDownload(ar.Artist, st.cur, st.curCount, st.hasAppearsOn)
				})
			}
		})
	})
}

func (a *App) askArtistDownload(artist client.SearchHit, include string, count int, hasAppearsOn bool) {
	if include == "" {
		include = domain.ArtistIncludeAll
	}
	a.artistConfirm = artistDownloadConfirm{
		artist:       artist,
		include:      include,
		count:        count,
		hasAppearsOn: hasAppearsOn,
	}
	a.artistConfirmOpen = true
	a.Sync()
}

func artistConfirmCopy(d artistDownloadConfirm) (title, body, confirmBtn string) {
	name := firstNonEmptyStr(d.artist.Name, locales.ArtistThisArtist())
	switch d.include {
	case domain.ArtistIncludeAlbums:
		if d.count > 0 {
			title = locales.ArtistConfirmCountTitle(shelfCountText(d.include, d.count), name)
		} else {
			title = locales.ArtistConfirmAlbumsAllTitle(name)
		}
		body = locales.ArtistConfirmAlbumsBody()
		confirmBtn = locales.ArtistDownloadAlbums()
	case domain.ArtistIncludeSingles:
		if d.count > 0 {
			title = locales.ArtistConfirmCountTitle(shelfCountText(d.include, d.count), name)
		} else {
			title = locales.ArtistConfirmSinglesAllTitle(name)
		}
		body = locales.ArtistConfirmSinglesBody()
		confirmBtn = locales.ArtistDownloadSingles()
	case domain.ArtistIncludeLive:
		if d.count > 0 {
			title = locales.ArtistConfirmCountTitle(shelfCountText(d.include, d.count), name)
		} else {
			title = locales.ArtistConfirmLiveAllTitle(name)
		}
		body = locales.ArtistConfirmLiveBody()
		confirmBtn = locales.ArtistDownloadLive()
	case domain.ArtistIncludeCompilations:
		if d.count > 0 {
			title = locales.ArtistConfirmCountTitle(shelfCountText(d.include, d.count), name)
		} else {
			title = locales.ArtistConfirmCompilationsAllTitle(name)
		}
		body = locales.ArtistConfirmCompilationsBody()
		confirmBtn = locales.ArtistDownloadCompilations()
	case domain.ArtistIncludeAppearsOn:
		if d.count > 0 {
			title = locales.ArtistConfirmCountTitle(shelfCountText(d.include, d.count), name)
		} else {
			title = locales.ArtistConfirmAppearsOnAllTitle(name)
		}
		body = locales.ArtistConfirmAppearsOnBody()
		confirmBtn = locales.ArtistDownloadAppearsOn()
	default:
		if d.count > 0 {
			title = locales.ArtistConfirmAllCountTitle(shelfCountText(domain.ArtistIncludeAll, d.count), name)
		} else {
			title = locales.ArtistConfirmEverythingTitle(name)
		}
		if d.hasAppearsOn {
			body = locales.ArtistConfirmAllBodyExcluding()
		} else {
			body = locales.ArtistConfirmAllBodyAll()
		}
		confirmBtn = locales.ArtistDownloadAll()
	}
	return title, body, confirmBtn
}

// artistConfirmDialog confirms a batch artist download before queuing it.
func (a *App) artistConfirmDialog() {
	a.ensureSignals()
	ui.Watch(a.sig.artistConfirmOpen.Get, func(open, _ bool) {
		if a.artistConfirmOpen != open {
			a.artistConfirmOpen = open
		}
	})
	ui.DialogBase(a.sig.artistConfirmOpen, func(back, panel ui.Element) {
		d := a.artistConfirm
		if d.artist.ID == "" {
			return
		}
		title, body, confirmBtn := artistConfirmCopy(d)
		back.Style(style.Background(style.RGBA(0, 0, 0, 0.45)))
		panel.Key("artist-confirm").Style(
			style.Width(440), style.Padding(padCard), style.Gap(12),
			style.Radius(radiusCard), style.Background(adaptiveInk.Raise),
			style.BorderWidth(1), style.BorderColor(adaptiveInk.Line2),
			style.Shadow(style.BoxShadow{X: 0, Y: 18, Blur: 48, Spread: 0, Color: style.RGBA(0, 0, 0, 0.4)}),
		)
		ui.Text(title).Style(style.FontSize(15), style.FontWeight(650), style.MaxLines(2), style.Ellipsis("…"))
		ui.Text(body).Style(style.FontSize(12.5), style.TextColor(adaptiveInk.Muted), style.LineHeight(1.5))
		ui.Row().Style(style.Gap(8), style.Justify(style.End), style.Padding(6, 0, 0, 0)).Children(func() {
			button(buttonPlain, locales.ActionCancel(), nil).OnClick(func() {
				a.artistConfirmOpen = false
				a.Sync()
			})
			button(buttonPrimary, confirmBtn, nil).OnClick(func() {
				a.Store.SubmitHitWith(d.artist, nil, d.include)
				a.artistConfirmOpen = false
				a.Sync()
			})
		})
	})
}

// morePage is a group's "Show more", its loading line or its retry, one
// height in every state.
func morePage(key string, more bool, st store.PageState, load func()) {
	if !more {
		return
	}
	ui.Row().Key(key+"-more").Style(style.Height(30), style.Gap(10), style.Align(style.Center)).Children(func() {
		switch st {
		case store.PageLoading:
			ui.Text(locales.SearchLoadingMore()).Style(style.FontSize(12), style.TextColor(adaptiveInk.Muted))
		case store.PageFailed:
			ui.Text(locales.SearchCouldNotLoadMore()).Style(style.FontSize(12), style.TextColor(adaptiveInk.Bad))
			button(buttonGhost, locales.ActionTryAgain(), nil).OnClick(func() {
				load()
			})
		default:
			button(buttonGhost, locales.ActionShowMore(), nil).OnClick(func() {
				load()
			})
		}
	})
}

// searchMessage stands for the results when there are none to show.
func searchMessage(ic *ui.SVG, title, help string) {
	ui.Column().Style(style.Height(260), style.Align(style.Center), style.Justify(style.Center), style.Gap(8)).Children(func() {
		ui.Icon(ic).Style(style.FontSize(26), style.TextColor(adaptiveInk.Faint))
		ui.Text(title).Style(style.FontSize(15), style.FontWeight(650), style.TextAlign(style.Center))
		if help != "" {
			ui.Text(help).Style(style.FontSize(12.5), style.TextColor(adaptiveInk.Muted), style.MaxWidth(420), style.TextAlign(style.Center))
		}
	})
}

// searchFailed stands for the results when their read failed, with a retry.
func searchFailed(why string, retry func()) {
	ui.Column().Style(style.Height(260), style.Align(style.Center), style.Justify(style.Center), style.Gap(8)).Children(func() {
		ui.Icon(icWarn).Style(style.FontSize(26), style.TextColor(adaptiveInk.Bad))
		ui.Text(locales.SearchAppleNoAnswer()).Style(style.FontSize(15), style.FontWeight(650))
		ui.Text(why).Style(style.FontSize(12.5), style.TextColor(adaptiveInk.Muted), style.MaxWidth(420), style.TextAlign(style.Center), style.MaxLines(3), style.Ellipsis("…"))
		button(buttonPlain, locales.ActionTryAgain(), nil).OnClick(func() {
			retry()
		})
	})
}

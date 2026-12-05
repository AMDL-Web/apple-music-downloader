package ui

import (
	"slices"
	"strings"
	"time"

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

type searchSnap struct {
	term   string
	focus  string
	region string
	result *client.SearchResult
}

type searchCrossfade struct {
	gen           int
	shown         *searchSnap
	pendingGroup  *searchSnap
	pendingRegion *searchSnap
	leave         *searchSnap
	leaveAt       time.Time
	active        bool
}

type searchCurKey int

type artistShelfSnap struct {
	artistID string
	include  string
	items    []client.SearchHit
	whole    bool
}

type artistCrossfade struct {
	gen        int
	shown      *artistShelfSnap
	pending    *artistShelfSnap
	leave      *artistShelfSnap
	leaveAt    time.Time
	switchSent time.Time
	active     bool
}

type artistCurKey int

func (a *App) beginSearchRegionCrossfade(c *ui.Context) {
	a.groupsMoved = false
	a.groupsAt = time.Time{}
	a.searchCF.pendingGroup = nil
	if !a.PageMotion || c.Preferences().ReduceMotion || a.searchCF.shown == nil || a.searchCF.shown.result == nil {
		a.searchCF.pendingRegion = nil
		a.searchCF.leave = nil
		return
	}
	snap := *a.searchCF.shown
	a.searchCF.pendingRegion = &snap
}

// searchText is what the field searches for, and whether it is too long to.
func (a *App) searchText() (term string, tooLong bool) {
	o := &a.Store.Omni
	return store.SearchTerm(o.Text, len(o.Links) > 0)
}

// searchStage hosts the search results and the inline artist view inside
// home's scroll area, flying the artist's avatar between them on open/close.
func (a *App) searchStage(c *ui.Context, k *Tokens, width, bottom float32) {
	q := &a.Store.Search
	stage := ui.Box(c.Key("search-stage")).Grow(1).FillWidth().Clip()
	stage.Transition(a.dockMotion(c))
	a.flyEdge(stage)
	a.artistFlightQ(c, stage)
	inArtist := q.Artist.ID != ""
	stage.Children(func() {
		grid := ui.Box(c.Key("grid-focus")).Absolute().Top(0).Left(0).Size(0, 0).TabStop(false).FocusRing(false).Bind(&a.gridFocus)
		a.bindGridKeys(grid)
		if a.focusGrid {
			a.focusGrid = false
			a.gridFocus.Focus(c)
		} else if grid.FocusLeft() {
			a.searchKeyed = false
		}
		if a.artistFly.showResults(inArtist) && q.Term != "" {
			layer := a.scrollArea(c, "home-body", 0, func() {
				ui.Column(c).FillWidth().AlignItems(ui.Center).Padding(32, 0, bottom, 0).Children(func() {
					a.resultsBody(c, k, width)
				})
			}).Absolute().Top(0).Left(0).Right(0).Bottom(0)
			a.styleArtistResults(layer)
		}
		if a.artistFly.showArtist(inArtist) {
			layer := a.scrollArea(c, "home-artist", 0, func() {
				ui.Column(c).FillWidth().AlignItems(ui.Center).Padding(32, 0, bottom, 0).Children(func() {
					a.artistBody(c, k, width)
				})
			}).Absolute().Top(0).Left(0).Right(0).Bottom(0)
			a.styleArtistView(layer)
		}
		a.artistFlyOverlay(c, stage)
	})
}

// resultsBody is home's answer to words: the tabs, Overview and the four
// groups, over the first of the catalog's albums, songs, playlists and
// artists, or one group of them page after page, or the state that stands
// for them. A group shown alone with no hits answers inside its tab, never
// as the whole search, so the tabs stay to leave it by; "Nothing found" is
// for every group empty.
func (a *App) resultsBody(c *ui.Context, k *Tokens, width float32) {
	s := a.Store
	q := &s.Search
	var sel *client.SearchHit
	if q.Artist.ID == "" {
		sel = a.chosenHit(q.ShownHits())
	}
	if a.groupsMoved {
		a.groupsAt, a.groupsMoved = c.Now(), false
	}
	switching(c, a.groupsAt)
	// With motion, the tab the frame before showed is shown for the whole
	// of this frame, its groups leaving (searchGroups), however its change
	// reached the store: a frame may build more than once, and a copy that
	// goes fades as the frame's last build laid it out.
	if now := c.Now(); !now.Equal(a.groupsFrame) {
		a.groupsFrame, a.groupsLast = now, a.groupsShown
	}
	focus := q.Focus
	if a.PageMotion {
		focus = a.groupsLast
	}
	defer func() {
		a.groupsShown = q.Focus
		if focus != q.Focus {
			// The next frame shows the tab now chosen.
			c.After(time.Millisecond)
		}
	}()
	// A quick answer shows in place of the last: the results dim only once
	// the read is slow. The first search's skeleton is the screen's layout,
	// there from the frame the field rises (dockMotion).
	body := ui.Column(c).Width(width).Gap(32)
	if q.Stale && !q.Sent.IsZero() && waited(c, q.Status == store.SearchLoading, q.Sent) {
		body.Opacity(0.5)
	}
	body.Children(func() {
		switch {
		case q.Status == store.SearchFailed:
			a.searchCF.shown = nil
			a.searchCF.leave = nil
			a.searchCF.pendingGroup = nil
			a.searchCF.pendingRegion = nil
			a.regionRow(c, k)
			searchFailed(c, k, q.Err, s.RetrySearch)
		case q.Result == nil:
			a.searchCF.shown = nil
			a.searchCF.leave = nil
			a.searchCF.pendingGroup = nil
			a.groupTabs(c, k)
			skeletonGroups(c, k, width)
		case store.NoHits(q.Result):
			a.searchCF.shown = nil
			a.searchCF.leave = nil
			a.searchCF.pendingGroup = nil
			a.searchCF.pendingRegion = nil
			a.regionRow(c, k)
			searchMessage(c, k, icSearch, locales.SearchNothingFound(q.Term), "")
		default:
			a.groupTabs(c, k)
			if q.Result == nil {
				a.searchCF.leave = nil
				skeletonGroups(c, k, width)
				return
			}
			if store.NoHits(q.Result) {
				a.searchCF.shown = nil
				a.searchCF.leave = nil
				a.searchCF.pendingGroup = nil
				a.searchCF.pendingRegion = nil
				searchMessage(c, k, icSearch, locales.SearchNothingFound(q.Term), "")
				return
			}
			curRegion := s.SearchRegion()
			if pg := a.searchCF.pendingGroup; pg != nil {
				if a.PageMotion && !c.Preferences().ReduceMotion && pg.term == q.Term && pg.focus != q.Focus && pg.result != nil {
					a.searchCF.gen++
					a.searchCF.leave = pg
					a.searchCF.leaveAt = c.Now()
					focus = q.Focus
					a.groupsLast, a.groupsShown = q.Focus, q.Focus
				}
				a.searchCF.pendingGroup = nil
			}
			if pr := a.searchCF.pendingRegion; pr != nil {
				switch {
				case pr.term != q.Term:
					a.searchCF.pendingRegion = nil
				case !q.Stale && (q.Result != pr.result || curRegion != pr.region):
					if a.PageMotion && !c.Preferences().ReduceMotion && pr.result != nil {
						a.searchCF.gen++
						a.searchCF.leave = pr
						a.searchCF.leaveAt = c.Now()
						focus = q.Focus
						a.groupsLast, a.groupsShown = q.Focus, q.Focus
					}
					a.searchCF.pendingRegion = nil
				}
			}
			var leaving bool
			var inAlpha, outAlpha float32
			if lv := a.searchCF.leave; lv != nil {
				if lv.term != q.Term || (lv.focus == focus && lv.region == curRegion && lv.result == q.Result) {
					a.searchCF.leave = nil
				} else {
					leaving, inAlpha, outAlpha = a.crossfadeAlphas(c, a.searchCF.leaveAt)
					if !leaving {
						a.searchCF.leave = nil
					}
				}
			}
			if !q.Stale {
				a.searchCF.shown = &searchSnap{
					term:   q.Term,
					focus:  focus,
					region: curRegion,
					result: q.Result,
				}
			}
			ui.Box(c.Key("search-results-stage")).Width(width).Children(func() {
				if leaving {
					lv := a.searchCF.leave
					ui.Column(c.Key("search-leave/" + lv.region + "/" + lv.focus)).
						Absolute().Top(0).Left(0).Right(0).PassThrough().Opacity(outAlpha).Gap(32).Children(func() {
						a.searchGroupsUnderlay(c, k, lv, width)
					})
				}
				cur := ui.Column(c.Key(searchCurKey(a.searchCF.gen))).Width(width).Gap(32)
				if leaving {
					cur.Opacity(inAlpha)
				}
				cur.Children(func() {
					a.searchCF.active = leaving
					defer func() { a.searchCF.active = false }()
					a.searchGroups(c, k, focus, sel, width)
				})
			})
		}
	})
}

func (a *App) artistBody(c *ui.Context, k *Tokens, width float32) {
	q := &a.Store.Search
	ar := &q.Artist
	if ar.ID == "" && a.artistFly.leaving.ID != "" {
		ar = &a.artistFly.leaving
	}
	var sel *client.SearchHit
	if q.Artist.ID != "" {
		sel = a.chosenHit(ar.Albums.Items)
	}
	ui.Column(c).Width(width).Gap(32).Children(func() {
		a.artistView(c, k, ar, sel, width)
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

// The motion of a new answer in the same tab; a change of tab is a
// switch (switch_motion.go).
var (
	groupFade = ui.Animation{Duration: 160 * time.Millisecond, Ease: ui.EaseOut}
	fadeOut   = ui.Motion{}
)

// tabChange reports whether the search changed tab within switchSettle.
func (a *App) tabChange(c *ui.Context) bool { return switching(c, a.groupsAt) }

// tabLeaving reports whether this frame shows the tab left, its parts
// going: the next shows the one chosen (searchBody).
func (a *App) tabLeaving() bool { return a.PageMotion && a.groupsLast != a.Store.Search.Focus }

// groupMotion is the Transition of el, a group of the search or its grid,
// as an Overview <-> single-group switch goes (switch_motion.go): a group the
// tab left leaves goes out; one the tab chosen brings comes in; the one both
// show glides. It is none without page motion or during a crossfade.
func (a *App) groupMotion(c *ui.Context, el ui.Element, leaving bool) ui.ElementTransition {
	switch {
	case !a.PageMotion || a.renderUnderlay || a.searchCF.active || a.artistCF.active:
		return ui.ElementTransition{}
	case leaving:
		return ui.ElementTransition{Animation: &switchOut, Exit: &fadeOut}
	case a.tabChange(c) && fresh(el):
		return ui.ElementTransition{Animation: &switchIn, Enter: &fadeOut, Exit: &fadeOut}
	}
	return ui.ElementTransition{Animation: &switchGlide, Position: true, Exit: &fadeOut}
}

// titleMotion is the Transition of el, a group's title or the row under a
// group alone, which go out with the tab left and come in with the tab
// chosen.
func (a *App) titleMotion(c *ui.Context, el ui.Element) ui.ElementTransition {
	switch {
	case !a.PageMotion || a.renderUnderlay || a.searchCF.active || a.artistCF.active:
		return ui.ElementTransition{}
	case a.tabLeaving():
		return ui.ElementTransition{Animation: &switchOut, Exit: &fadeOut}
	case a.tabChange(c) && fresh(el):
		return ui.ElementTransition{Animation: &switchIn, Enter: &fadeOut, Exit: &fadeOut}
	}
	return ui.ElementTransition{Animation: &groupFade, Exit: &fadeOut}
}

// hitMotion is the Transition of el, a hit of the search: it settles as
// its row lays out again and fades out when its group no longer shows it.
// As an Overview <-> single-group tab changes, one the tab left leaves goes
// out, one the tab chosen brings comes in, and one both show glides.
func (a *App) hitMotion(c *ui.Context, el ui.Element) ui.ElementTransition {
	t := ui.ElementTransition{Animation: &groupFade, Position: true, Size: true, Exit: &fadeOut}
	switch {
	case !a.PageMotion || a.renderUnderlay || a.searchCF.active || a.artistCF.active:
		return ui.ElementTransition{}
	case a.tabLeaving():
		t.Animation = &switchOut
	case a.tabChange(c) && fresh(el):
		t.Animation, t.Enter = &switchIn, &fadeOut
	case a.tabChange(c):
		t.Animation = &switchGlide
	}
	return t
}

// searchGroups are the overview, every group with hits cut to what one row
// of tiles or rows of song cards hold at width (overviewCount) under its
// title, which opens its tab; or the focused group alone, its next page
// read as the end comes near. The frame shows focus, the tab it started
// with: one a click in it opens is the next frame's, and the groups that
// one leaves are given the quicker fade they go with.
func (a *App) searchGroups(c *ui.Context, k *Tokens, focus string, sel *client.SearchHit, width float32) {
	s := a.Store
	q := &s.Search
	var groupEls [4]ui.Element
	var groupLeaving [4]bool
	n := 0
	for _, g := range store.SearchGroups {
		hg := store.HitGroup(q.Result, g)
		alone := focus == g
		if focus != "" && !alone || focus == "" && (hg == nil || len(hg.Items) == 0) {
			continue
		}
		// A group goes with the tab left unless the tab chosen shows it:
		// the overview shows no group without hits.
		leaving := q.Focus != focus && (q.Focus != "" && g != q.Focus || q.Focus == "" && (hg == nil || len(hg.Items) == 0))
		el := ui.Column(c.Key(g)).Gap(14).Children(func() {
			if !alone {
				n := overviewCount(g, width)
				q.SetOverview(g, n)
				a.groupHead(c, k, g)
				a.groupGrid(c, k, g, hg.Items[:min(n, len(hg.Items))], false, leaving, sel, width)
				return
			}
			switch {
			case hg != nil && len(hg.Items) > 0:
				a.groupGrid(c, k, g, hg.Items, hg.NextOffset == 0, leaving, sel, width)
			case hg != nil && hg.NextOffset > 0:
				skeletonTiles(c, k, width, 5)
			default:
				searchMessage(c, k, icSearch, locales.SearchNoGroupForTerm(strings.ToLower(groupTitle(g)), q.Term), "")
			}
			if hg != nil && hg.NextOffset > 0 {
				a.groupMore(c, k, g)
			}
		})
		groupEls[n], groupLeaving[n] = el, leaving
		n++
	}
	for i := range n {
		groupEls[i].Transition(a.groupMotion(c, groupEls[i], groupLeaving[i]))
	}
}

// searchGroupsUnderlay renders a previously displayed search result snapshot as
// a non-interactive crossfade underlay without mutating overview counts,
// pagination, or hero flight sources.
func (a *App) searchGroupsUnderlay(c *ui.Context, k *Tokens, lv *searchSnap, width float32) {
	if lv == nil || lv.result == nil {
		return
	}
	a.renderUnderlay = true
	defer func() { a.renderUnderlay = false }()
	for _, g := range store.SearchGroups {
		hg := store.HitGroup(lv.result, g)
		alone := lv.focus == g
		if lv.focus != "" && !alone || lv.focus == "" && (hg == nil || len(hg.Items) == 0) {
			continue
		}
		ui.Column(c.Key(g)).Gap(14).Children(func() {
			if !alone {
				n := overviewCount(g, width)
				a.groupHead(c, k, g)
				a.groupGrid(c, k, g, hg.Items[:min(n, len(hg.Items))], false, false, nil, width)
				return
			}
			switch {
			case hg != nil && len(hg.Items) > 0:
				a.groupGrid(c, k, g, hg.Items, hg.NextOffset == 0, false, nil, width)
			case hg != nil && hg.NextOffset > 0:
				skeletonTiles(c, k, width, 5)
			default:
				searchMessage(c, k, icSearch, locales.SearchNoGroupForTerm(strings.ToLower(groupTitle(g)), lv.term), "")
			}
		})
	}
}

// overviewCount is how many hits of group the overview shows at width: a
// row of tiles, or two rows of song cards, four when a row holds one.
func overviewCount(g string, width float32) int {
	if g == "songs" {
		return max(4, 2*songColumns(width))
	}
	return tileColumns(width)
}

// groupHead is a group's title in the overview, which opens its tab.
func (a *App) groupHead(c *ui.Context, k *Tokens, g string) {
	head := ui.ButtonBase(c.Key("head")).Height(groupRow).Gap(4).AlignItems(ui.Center).AlignSelf(ui.Start).
		Label(locales.SearchSeeAllGroup(strings.ToLower(groupTitle(g))))
	head.Transition(a.titleMotion(c, head))
	col := k.Faint
	if head.Hovered() {
		col = k.Fg
	}
	if head.Clicked() {
		a.focusGroup(g)
	}
	head.Cursor(ui.CursorPointer).Children(func() {
		display(c, groupTitle(g), 18)
		ui.Icon(c, icForward).FontSize(15).TextColor(col)
	})
}

// groupMore is the row under a group alone while its next page loads or
// after it failed; it keeps one height whether it loads, failed or waits.
func (a *App) groupMore(c *ui.Context, k *Tokens, g string) {
	s := a.Store
	q := &s.Search
	more := ui.Row(c.Key("more")).Height(groupRow).Gap(10).Justify(ui.Center).AlignItems(ui.Center)
	t := a.titleMotion(c, more)
	if !a.tabLeaving() {
		// The page it waited for takes its place at once: fading, it would
		// show over the first of the page's rows.
		t.Exit = nil
	}
	// It says the next page loads only once that is slow, as every wait.
	if q.More[g] != store.PageLoading {
		delete(a.groupsMoreAt, g)
	} else if _, ok := a.groupsMoreAt[g]; !ok {
		if a.groupsMoreAt == nil {
			a.groupsMoreAt = map[string]time.Time{}
		}
		a.groupsMoreAt[g] = c.Now()
	}
	more.Transition(t).Children(func() {
		switch q.More[g] {
		case store.PageLoading:
			if waited(c, true, a.groupsMoreAt[g]) {
				ui.Text(c, locales.SearchLoadingMore()).FontSize(12).TextColor(k.Muted)
			}
		case store.PageFailed:
			ui.Text(c, locales.SearchCouldNotLoadMore()).FontSize(12).TextColor(k.Bad)
			if button(c, k, buttonGhost, locales.ActionTryAgain(), nil).Clicked() {
				s.MoreSearch(g)
			}
		}
	})
	if q.More[g] == store.PageIdle && !q.Stale && q.Artist.ID == "" && !a.artistFly.moving {
		if st := a.scrolls["home-body"]; st == nil || st.MaxY-st.Y < loadAhead {
			s.MoreSearch(g)
		}
	}
}

// groupGrid lays a group's hits out: songs as cards, the rest as tiles,
// whole when they are all the group has (tileGrid). It moves as its group
// does when the title over it goes, and goes as quickly as its group when
// that leaves.
func (a *App) groupGrid(c *ui.Context, k *Tokens, g string, hits []client.SearchHit, whole, leaving bool, sel *client.SearchHit, width float32) {
	grid := ui.Column(c.Key("grid"))
	grid.Transition(a.groupMotion(c, grid, leaving)).Children(func() {
		if g == "songs" {
			a.songGrid(c, k, hits, sel, width)
			return
		}
		a.tileGrid(c, k, g, hits, whole, sel, width)
	})
}

// focusGroup shows group alone from its top, or the overview for "".
// Overview <-> single-group switches keep the shared-element glide; switches
// between two distinct single groups dissolve via the unified crossfade.
func (a *App) focusGroup(group string) {
	prev := a.Store.Search.Focus
	if prev == group {
		return
	}
	a.Store.FocusGroup(group)
	a.searchSel = ""
	a.searchKeyed = false
	if prev != "" && group != "" {
		a.groupsMoved = false
		a.groupsAt = time.Time{}
		a.groupsLast, a.groupsShown = group, group
		a.searchCF.pendingRegion = nil
		if a.searchCF.shown != nil && a.searchCF.shown.result != nil {
			snap := *a.searchCF.shown
			a.searchCF.pendingGroup = &snap
		}
		if st := a.scrolls["home-body"]; st != nil {
			st.Y = 0
		}
		return
	}
	a.searchCF.leave = nil
	a.searchCF.leaveAt = time.Time{}
	a.searchCF.pendingGroup = nil
	a.searchCF.pendingRegion = nil
	a.groupsMoved = true
	if st := a.scrolls["home-body"]; st != nil {
		// Into a tab from near the top, the page glides there as the group
		// does. Out to the overview, or from further down, it starts at
		// its top and only the groups move: a glide up while the group
		// moves down would carry it and the tabs in from above the window.
		if a.PageMotion && group != "" && st.Y <= groupGlideMax {
			st.ScrollTo(0, 0, switchGlide)
		} else {
			st.Y = 0
		}
	}
}

// groupGlideMax is how far down, in DIPs, the search glides back to its
// top as a tab opens; from further it jumps there.
const groupGlideMax = 400

// groupTabs are Overview and the four groups as one segmented track, and
// the search's region at the right (searchRegion).
func (a *App) groupTabs(c *ui.Context, k *Tokens) {
	q := &a.Store.Search
	ui.Row(c.Key("tabs-row")).FillWidth().Height(groupRow).Gap(8).AlignItems(ui.Center).Children(func() {
		a.groupPills(c, k, q)
		ui.Spacer(c)
		a.searchRegion(c, k)
	})
}

// regionRow is the region alone at the right of where the tabs go, for a
// search with no results to show: another region may have them.
func (a *App) regionRow(c *ui.Context, k *Tokens) {
	if store.SearchTermStorefront(a.Store.Search.Term) != "" || len(a.Store.SearchRegions()) < 2 {
		return
	}
	ui.Row(c.Key("tabs-row")).FillWidth().Height(groupRow).AlignItems(ui.Center).Children(func() {
		ui.Spacer(c)
		a.searchRegion(c, k)
	})
}

// groupPills are the tabs of groupTabs, one horizontal segmented track:
// Left/Right switch tabs, Up returns to the search field, and Down/Enter
// enter the active tab's results grid.
func (a *App) groupPills(c *ui.Context, k *Tokens, q *store.Search) {
	groups := append([]string{""}, store.SearchGroups...)
	names := make([]string, len(groups))
	for i, g := range groups {
		names[i] = locales.SearchOverview()
		if g != "" {
			names[i] = groupTitle(g)
		}
	}
	sel := max(slices.Index(groups, q.Focus), 0)
	prev := sel
	track, active := segmented(c, k, "tabs", &sel, names, nil)
	track.FocusGroup(ui.Horizontal).Bind(&a.tabsTrack)
	track.OnShortcut(0, ui.KeyUp, a.requestFieldFocus)
	track.OnShortcut(0, ui.KeyDown, func() { a.enterResults(false) })
	track.OnShortcut(0, ui.KeyEnter, func() { a.enterResults(false) })
	if active.Valid() {
		active.Bind(&a.activeTab)
		if a.focusTabs {
			a.focusTabs = false
			a.activeTab.Focus(c)
		} else if sel != prev || !track.FocusWithin() || active.Pressed() || active.Clicked() {
			a.tabsKeyed = false
		}
		if active.Focused() && !active.FocusVisible() && a.tabsKeyed {
			focusRing(active, radiusFull)
		}
	}
	if sel != prev {
		a.focusGroup(groups[sel])
	}
}

// artistView is the open artist: its round cover, name and Download all
// over its albums.
func (a *App) artistView(c *ui.Context, k *Tokens, ar *store.ArtistPages, sel *client.SearchHit, width float32) {
	s := a.Store
	var opts []artistShelfOption
	var curInclude string
	if ar.Status == store.SearchReady {
		opts = artistShelfOptions(ar)
		curInclude = activeArtistInclude(ar, opts)
	}
	ui.Column(c).Gap(16).Children(func() {
		backText, backLabel := locales.NavResults(), locales.SearchBackToResults()
		if s.Search.Term == "" {
			if len(s.Omni.Links) > 0 {
				backText, backLabel = locales.NavLinks(), locales.SearchBackToLinks()
			} else {
				backText, backLabel = locales.NavHome(), locales.SearchBackToHome()
			}
		}
		back := button(c, k, buttonGhost, backText, icBack).Label(backLabel).AlignSelf(ui.Start).Bind(&a.artistBack)
		back.OnShortcut(0, ui.KeyUp, a.requestFieldFocus)
		back.OnShortcut(0, ui.KeyDown, func() { a.enterResults(false) })
		if a.focusArtistBack {
			a.focusArtistBack = false
			a.artistBack.Focus(c)
		} else if !back.Focused() || back.Pressed() {
			a.backKeyed = false
		}
		if back.Focused() && !back.FocusVisible() && a.backKeyed {
			focusRing(back, radiusControl)
		}
		if back.Clicked() && s.Search.Artist.ID != "" {
			keyed := back.FocusVisible() || a.backKeyed
			a.backKeyed = false
			a.closeArtist(keyed)
			return
		}
		ui.Row(c).Gap(20).AlignItems(ui.Center).Children(func() {
			h := ar.Artist
			cover := widgets.Cover{Image: a.artistAvatarImage(h), Placeholder: hitPalette(h).Bg, Size: 96, Radius: radiusFull, Color: 1}.Show(c)
			a.artistFlyDest(cover)
			ui.Column(c).Grow(1).Shrink(1).MinWidth(0).Gap(4).Children(func() {
				name := firstNonEmptyStr(h.Name, locales.ArtistDefaultName())
				display(c, name, 26).SingleLine().Ellipsis("…")
				facts := []string{}
				if h.Genre != "" {
					facts = append(facts, h.Genre)
				}
				if ar.Status == store.SearchReady {
					facts = append(facts, albumCount(ar))
				}
				ui.Text(c, strings.Join(facts, " · ")).FontSize(13).TextColor(k.Muted).SingleLine().Ellipsis("…")
			})
			if ar.Status == store.SearchReady {
				if len(opts) > 1 {
					ui.Column(c).Height(96).AlignItems(ui.End).Justify(ui.End).Gap(10).Children(func() {
						a.downloadAll(c, k, ar)
						a.artistShelfPills(c, k, opts, curInclude)
					})
				} else {
					a.downloadAll(c, k, ar)
				}
			}
		})
	})
	if a.artistCF.shown != nil && a.artistCF.shown.artistID != ar.ID {
		a.artistCF = artistCrossfade{}
	}
	switch ar.Status {
	case store.SearchFailed:
		a.artistCF = artistCrossfade{}
		searchFailed(c, k, ar.Err, s.RetryArtist)
		return
	case store.SearchLoading:
		a.artistCF = artistCrossfade{}
		skeletonTiles(c, k, width, 5)
		return
	}
	// Refresh active shelf after artistShelfPills may have switched it on this frame.
	opts = artistShelfOptions(ar)
	curInclude = activeArtistInclude(ar, opts)
	if pr := a.artistCF.pending; pr != nil {
		switch {
		case pr.artistID != ar.ID:
			a.artistCF.pending = nil
		case !ar.Switching && curInclude != pr.include:
			if a.PageMotion && !c.Preferences().ReduceMotion && len(pr.items) > 0 {
				a.artistCF.gen++
				a.artistCF.leave = pr
				a.artistCF.leaveAt = c.Now()
			}
			a.artistCF.pending = nil
		}
	}
	if len(ar.Albums.Items) == 0 {
		a.artistCF.leave = nil
		if ar.Switching {
			if waited(c, true, a.artistCF.switchSent) {
				skeletonTiles(c, k, width, 5)
			}
			return
		}
		a.artistCF.shown = nil
		searchMessage(c, k, icLibrary, locales.ArtistNoReleasesIn(locales.ArtistSectionLabel(curInclude, domain.ArtistSectionLabel(curInclude))), "")
		return
	}
	var leaving bool
	var inAlpha, outAlpha float32
	if lv := a.artistCF.leave; lv != nil && !ar.Switching {
		if lv.artistID != ar.ID || lv.include == curInclude {
			a.artistCF.leave = nil
		} else {
			leaving, inAlpha, outAlpha = a.crossfadeAlphas(c, a.artistCF.leaveAt)
			if !leaving {
				a.artistCF.leave = nil
			}
		}
	} else if !a.PageMotion || c.Preferences().ReduceMotion {
		a.artistCF.leave = nil
	}
	if !ar.Switching {
		a.artistCF.shown = &artistShelfSnap{
			artistID: ar.ID,
			include:  curInclude,
			items:    ar.Albums.Items,
			whole:    ar.Albums.NextOffset == 0,
		}
	}
	ui.Box(c.Key("artist-shelf-stage")).Width(width).Children(func() {
		if leaving {
			lv := a.artistCF.leave
			ui.Column(c.Key("artist-leave/" + lv.include)).
				Absolute().Top(0).Left(0).Right(0).PassThrough().Opacity(outAlpha).Gap(14).Children(func() {
				a.renderUnderlay = true
				defer func() { a.renderUnderlay = false }()
				a.tileGrid(c, k, "album", lv.items, lv.whole, nil, width)
			})
		}
		gridWrap := ui.Column(c.Key(artistCurKey(a.artistCF.gen))).Gap(14).Width(width)
		switch {
		case leaving:
			gridWrap.Opacity(inAlpha)
		case ar.Switching && waited(c, true, a.artistCF.switchSent):
			gridWrap.Opacity(0.5)
		}
		gridWrap.Children(func() {
			a.artistCF.active = leaving
			defer func() { a.artistCF.active = false }()
			a.tileGrid(c, k, "album", ar.Albums.Items, ar.Albums.NextOffset == 0, sel, width)
			morePage(c, k, "artist", ar.Albums.NextOffset > 0, ar.More, s.MoreArtist)
		})
	})
}

func (a *App) artistShelfPills(c *ui.Context, k *Tokens, opts []artistShelfOption, curInclude string) {
	s := a.Store
	labels := make([]string, len(opts))
	selIdx := 0
	for i, o := range opts {
		labels[i] = o.label
		if o.id == curInclude {
			selIdx = i
		}
	}
	prev := selIdx
	segmented(c, k, "artist-shelf", &selIdx, labels, nil)
	if selIdx != prev && selIdx >= 0 && selIdx < len(opts) && s.Search.Artist.ID != "" {
		a.searchSel = ""
		if a.PageMotion && !c.Preferences().ReduceMotion && a.artistCF.shown != nil && len(a.artistCF.shown.items) > 0 {
			snap := *a.artistCF.shown
			a.artistCF.pending = &snap
		} else {
			a.artistCF.pending = nil
			a.artistCF.leave = nil
		}
		a.artistCF.switchSent = c.Now()
		s.SelectArtistInclude(opts[selIdx].id)
	}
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
func (a *App) keyedRing(c *ui.Context) bool {
	return a.searchKeyed && !a.artistFly.moving && a.gridFocus.Focused(c)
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
		cols := songColumns(w)
		if q.Focus != "songs" {
			count := 0
			if hg.NextOffset == 0 {
				count = len(hg.Items)
			}
			cols = tileGridColumns(w, count)
		}
		return []searchSection{{items: hg.Items, cols: cols}}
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
func (a *App) searchKeys(c *ui.Context) {
	s := a.Store
	if !c.Root().FocusWithin() {
		c.OnShortcut(0, ui.KeyDown, func() { a.moveHitY(1) })
		c.OnShortcut(0, ui.KeyUp, func() { a.moveHitY(-1) })
		c.OnShortcut(0, ui.KeyRight, func() { a.moveHitX(1) })
		c.OnShortcut(0, ui.KeyLeft, func() { a.moveHitX(-1) })
		c.OnShortcut(0, ui.KeyHome, func() { a.jumpHit(false) })
		c.OnShortcut(0, ui.KeyEnd, func() { a.jumpHit(true) })
		c.OnShortcut(0, ui.KeyEnter, a.actOnHit)
	}
	c.OnShortcut(0, ui.KeyEscape, func() {
		switch {
		case s.Search.Artist.ID != "":
			a.closeArtist(a.artistOpenedByKeys)
		case s.Search.Focus != "":
			a.focusGroup("")
			a.requestFieldFocus()
		case a.searchSel != "":
			a.searchSel = ""
			a.searchKeyed = false
			a.requestFieldFocus()
		case a.tabsTrack.FocusWithin(c):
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
		return
	case "album", "playlist":
		a.openingFrom("hit:" + store.HitKey(*h))
		a.OpenAlbum(*h)
		return
	}
	if m, _ := s.HitMark(*h); m != store.MarkActive {
		a.download(*h)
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

// downloadAll renders the artist header download button following the currently
// active shelf pill and opening a confirmation dialog before queuing bulk work.
func (a *App) downloadAll(c *ui.Context, k *Tokens, ar *store.ArtistPages) {
	s := a.Store
	if m, _ := s.HitMark(ar.Artist); m == store.MarkActive {
		pill(c, k, pillRun, icDown, locales.TileInQueue())
		return
	}
	// A start that answers within a frame keeps the button as it was.
	since, starting := s.Search.Starting[store.HitKey(ar.Artist)]
	if waited(c, starting, since) {
		pill(c, k, pillWait, nil, locales.LinkStarting())
		return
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
	hasAppearsOn := artistHasAppearsOn(ar)

	primaryLabel := artistActionLabel(cur)
	if button(c, k, buttonPlain, primaryLabel, nil).Clicked() {
		a.askArtistDownload(ar.Artist, cur, curCount, hasAppearsOn)
	}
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
func (a *App) artistConfirmDialog(c *ui.Context, k *Tokens) {
	if !a.artistConfirmOpen || a.artistConfirm.artist.ID == "" {
		return
	}
	d := a.artistConfirm
	title, body, confirmBtn := artistConfirmCopy(d)
	ui.DialogBase(c.Key("artist-confirm"), &a.artistConfirmOpen, func(back, panel ui.Element) {
		back.Background(ui.RGBA(0, 0, 0, 0.45))
		panel.Width(440).Padding(padCard).Gap(12).Radius(radiusCard).Background(k.Raise).Border(1, k.Line2).Shadow(0, 18, 48, 0, ui.RGBA(0, 0, 0, 0.4))
		ui.Text(c, title).FontSize(15).FontWeight(650).MaxLines(2).Ellipsis("…")
		ui.Text(c, body).FontSize(12.5).TextColor(k.Muted).LineHeight(1.5)
		ui.Row(c).Gap(8).Justify(ui.End).Padding(6, 0, 0, 0).Children(func() {
			if button(c, k, buttonPlain, locales.ActionCancel(), nil).Clicked() {
				a.artistConfirmOpen = false
			}
			if button(c, k, buttonPrimary, confirmBtn, nil).Clicked() {
				a.Store.SubmitHitWith(d.artist, nil, d.include)
				a.artistConfirmOpen = false
			}
		})
	})
}

// morePage is a group's "Show more", its loading line or its retry, one
// height in every state.
func morePage(c *ui.Context, k *Tokens, key string, more bool, st store.PageState, load func()) {
	if !more {
		return
	}
	ui.Row(c.Key(key + "-more")).Height(30).Gap(10).AlignItems(ui.Center).Children(func() {
		switch st {
		case store.PageLoading:
			ui.Text(c, locales.SearchLoadingMore()).FontSize(12).TextColor(k.Muted)
		case store.PageFailed:
			ui.Text(c, locales.SearchCouldNotLoadMore()).FontSize(12).TextColor(k.Bad)
			if button(c, k, buttonGhost, locales.ActionTryAgain(), nil).Clicked() {
				load()
			}
		default:
			if button(c, k, buttonGhost, locales.ActionShowMore(), nil).Clicked() {
				load()
			}
		}
	})
}

// searchMessage stands for the results when there are none to show.
func searchMessage(c *ui.Context, k *Tokens, ic *ui.SVG, title, help string) {
	ui.Column(c).Height(260).Center().Gap(8).Children(func() {
		ui.Icon(c, ic).FontSize(26).TextColor(k.Faint)
		ui.Text(c, title).FontSize(15).FontWeight(650).TextAlign(ui.Center)
		if help != "" {
			ui.Text(c, help).FontSize(12.5).TextColor(k.Muted).MaxWidth(420).TextAlign(ui.Center)
		}
	})
}

// searchFailed stands for the results when their read failed, with a retry.
func searchFailed(c *ui.Context, k *Tokens, why string, retry func()) {
	ui.Column(c).Height(260).Center().Gap(8).Children(func() {
		ui.Icon(c, icWarn).FontSize(26).TextColor(k.Bad)
		ui.Text(c, locales.SearchAppleNoAnswer()).FontSize(15).FontWeight(650)
		ui.Text(c, why).FontSize(12.5).TextColor(k.Muted).MaxWidth(420).TextAlign(ui.Center).MaxLines(3).Ellipsis("…")
		if button(c, k, buttonPlain, locales.ActionTryAgain(), nil).Clicked() {
			retry()
		}
	})
}

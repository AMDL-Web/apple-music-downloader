package ui

import (
	"cmp"
	"net/url"
	"strings"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/internal/client"
	"amdl/internal/domain"
)

// RouteKind identifies a shareable, history-addressable screen in the desktop
// and js/wasm UI.
type RouteKind string

const (
	RouteHome      RouteKind = "home"
	RouteQueue     RouteKind = "queue"
	RouteQueueJob  RouteKind = "queue_job"
	RouteLibrary   RouteKind = "library"
	RouteRecognize RouteKind = "recognize"
	RouteSettings  RouteKind = "settings"
	RouteAlbum     RouteKind = "album"
	RoutePlaylist  RouteKind = "playlist"
	RouteArtist    RouteKind = "artist"
)

// Route is the canonical URL-hash representation of the active UI screen and
// entity context, used by js/wasm browser history routing.
type Route struct {
	Kind       RouteKind
	Storefront string
	ID         string
	Section    string
	Query      string
	Include    string
}

// RouteApplyResult describes the immediate outcome of applying a browser route.
type RouteApplyResult int

const (
	// RouteApplied means the UI state now reflects the requested route.
	RouteApplied RouteApplyResult = iota
	// RoutePending means setup or a disconnected client prevented applying the
	// route yet; the caller should retain it and retry once ready.
	RoutePending
	// RouteAsync means an asynchronous lookup (e.g. fetching a job by ID) is in
	// flight and will complete navigation on the UI thread.
	RouteAsync
)

// ParseRouteHash decodes a browser location.hash string into a canonical Route.
// Returns ok=false only for reserved non-route fragments (such as
// "#wrapper-connect?...") so deep-link consumers keep handling them untouched.
// Empty and unrecognized paths fall back cleanly to RouteHome.
func ParseRouteHash(rawHash string) (Route, bool) {
	h := strings.TrimSpace(rawHash)
	h = strings.TrimPrefix(h, "#")
	if h == "" || h == "/" {
		return Route{Kind: RouteHome}, true
	}
	lower := strings.ToLower(h)
	if strings.HasPrefix(lower, "wrapper-connect?") || strings.HasPrefix(lower, "wrapper/connect?") {
		return Route{}, false
	}

	pathPart, rawQuery, _ := strings.Cut(h, "?")
	queryVals, _ := url.ParseQuery(rawQuery)
	trimmedPath := strings.Trim(pathPart, "/")
	if trimmedPath == "" {
		q := strings.TrimSpace(queryVals.Get("q"))
		return Route{Kind: RouteHome, Query: q}, true
	}

	rawSegs := strings.Split(trimmedPath, "/")
	segs := make([]string, 0, len(rawSegs))
	for _, seg := range rawSegs {
		if seg == "" {
			continue
		}
		unescaped, err := url.PathUnescape(seg)
		if err != nil {
			unescaped = seg
		}
		segs = append(segs, unescaped)
	}
	if len(segs) == 0 {
		q := strings.TrimSpace(queryVals.Get("q"))
		return Route{Kind: RouteHome, Query: q}, true
	}

	switch strings.ToLower(segs[0]) {
	case "home":
		q := strings.TrimSpace(queryVals.Get("q"))
		return Route{Kind: RouteHome, Query: q}, true
	case "queue":
		if len(segs) >= 2 && strings.TrimSpace(segs[1]) != "" {
			return Route{Kind: RouteQueueJob, ID: strings.TrimSpace(segs[1])}, true
		}
		return Route{Kind: RouteQueue}, true
	case "library":
		return Route{Kind: RouteLibrary}, true
	case "recognize":
		return Route{Kind: RouteRecognize}, true
	case "settings":
		sec := ""
		if len(segs) >= 2 {
			sec = normalizeSettingsRouteSection(segs[1])
		}
		return Route{Kind: RouteSettings, Section: sec}, true
	case "album":
		sf, id, ok := parseStorefrontEntitySegments(segs[1:])
		if !ok {
			return Route{Kind: RouteHome}, true
		}
		return Route{Kind: RouteAlbum, Storefront: sf, ID: id}, true
	case "playlist":
		sf, id, ok := parseStorefrontEntitySegments(segs[1:])
		if !ok {
			return Route{Kind: RouteHome}, true
		}
		return Route{Kind: RoutePlaylist, Storefront: sf, ID: id}, true
	case "artist":
		sf, id, ok := parseStorefrontEntitySegments(segs[1:])
		if !ok {
			return Route{Kind: RouteHome}, true
		}
		inc := strings.ToLower(strings.TrimSpace(queryVals.Get("include")))
		if inc == domain.ArtistIncludeAll || !domain.ValidArtistPageInclude(inc) {
			inc = ""
		}
		return Route{Kind: RouteArtist, Storefront: sf, ID: id, Include: inc}, true
	default:
		return Route{Kind: RouteHome}, true
	}
}

func isStorefrontCode(s string) bool {
	if len(s) != 2 {
		return false
	}
	return s[0] >= 'a' && s[0] <= 'z' && s[1] >= 'a' && s[1] <= 'z'
}

func normalizeRouteStorefront(raw string) string {
	sf := strings.ToLower(strings.TrimSpace(raw))
	if isStorefrontCode(sf) {
		return sf
	}
	return ""
}

func routeStorefrontMatches(existing, requested string) bool {
	req := normalizeRouteStorefront(requested)
	if req == "" {
		return true
	}
	cur := normalizeRouteStorefront(existing)
	return cur != "" && cur == req
}

func navEntryStorefront(e navEntry) string {
	if sf := normalizeRouteStorefront(e.storefront); sf != "" {
		return sf
	}
	switch e.kind {
	case navEntryAlbum:
		return normalizeRouteStorefront(store.LinkStorefront(e.hit.URL))
	case navEntryArtist:
		return normalizeRouteStorefront(store.LinkStorefront(e.artist.URL))
	default:
		return ""
	}
}

func parseStorefrontEntitySegments(segs []string) (storefront, id string, ok bool) {
	switch len(segs) {
	case 1:
		id = strings.TrimSpace(segs[0])
		return "", id, id != ""
	case 2:
		sf := strings.ToLower(strings.TrimSpace(segs[0]))
		id = strings.TrimSpace(segs[1])
		if id == "" || !isStorefrontCode(sf) {
			return "", "", false
		}
		return sf, id, true
	default:
		return "", "", false
	}
}

func normalizeSettingsRouteSection(raw string) string {
	sec := strings.ToLower(strings.TrimSpace(raw))
	if sec == "" || sec == "status" {
		return ""
	}
	for _, g := range settingsNav {
		for _, p := range g.pages {
			if p.id == sec {
				return sec
			}
		}
	}
	return ""
}

// Hash formats r into its canonical URL hash fragment starting with "#/".
func (r Route) Hash() string {
	switch r.Kind {
	case RouteQueue:
		return "#/queue"
	case RouteQueueJob:
		if id := strings.TrimSpace(r.ID); id != "" {
			return "#/queue/" + url.PathEscape(id)
		}
		return "#/queue"
	case RouteLibrary:
		return "#/library"
	case RouteRecognize:
		return "#/recognize"
	case RouteSettings:
		if sec := normalizeSettingsRouteSection(r.Section); sec != "" {
			return "#/settings/" + url.PathEscape(sec)
		}
		return "#/settings"
	case RouteAlbum:
		return formatEntityHash("album", r.Storefront, r.ID, "")
	case RoutePlaylist:
		return formatEntityHash("playlist", r.Storefront, r.ID, "")
	case RouteArtist:
		inc := strings.ToLower(strings.TrimSpace(r.Include))
		if inc == domain.ArtistIncludeAll || !domain.ValidArtistPageInclude(inc) {
			inc = ""
		}
		return formatEntityHash("artist", r.Storefront, r.ID, inc)
	default:
		if q := strings.TrimSpace(r.Query); q != "" {
			v := url.Values{}
			v.Set("q", q)
			return "#/?q=" + url.QueryEscape(q)
		}
		return "#/"
	}
}

func formatEntityHash(kind, storefront, id, include string) string {
	id = strings.TrimSpace(id)
	if id == "" {
		return "#/"
	}
	sf := strings.ToLower(strings.TrimSpace(storefront))
	var base string
	if isStorefrontCode(sf) {
		base = "#/" + kind + "/" + sf + "/" + url.PathEscape(id)
	} else {
		base = "#/" + kind + "/" + url.PathEscape(id)
	}
	if include != "" {
		v := url.Values{}
		v.Set("include", include)
		return base + "?" + v.Encode()
	}
	return base
}

// ShouldReplaceRoute reports whether moving from prev to next should update the
// current browser history entry in place (replaceState) rather than pushing a
// new entry (pushState). Same-screen sub-state updates (typing search text,
// scrolling settings sections, switching artist shelves, or filling in a
// storefront after metadata arrives) use replaceState so browser Back steps
// across pages instead of per-keystroke or per-scroll noise.
func ShouldReplaceRoute(prev, next Route) bool {
	if prev == next {
		return true
	}
	if prev.Kind != next.Kind {
		return false
	}
	switch next.Kind {
	case RouteHome, RouteSettings:
		return true
	case RouteArtist, RouteAlbum, RoutePlaylist:
		return prev.ID == next.ID
	default:
		return false
	}
}

func catalogEntityURL(kind, storefront, id string) string {
	sf := strings.ToLower(strings.TrimSpace(storefront))
	id = strings.TrimSpace(id)
	if !isStorefrontCode(sf) || id == "" {
		return ""
	}
	return "https://music.apple.com/" + sf + "/" + kind + "/" + id
}

// CurrentRoute computes the canonical Route for the currently active view.
// Returns ok=false while ScreenSetup is active so first-run setup and upgrade
// flows never overwrite a deep-linked browser hash.
func (a *App) CurrentRoute() (Route, bool) {
	a.ensureSignals()
	a.set.ensureSignals()
	screen := a.sig.screen.Get()
	if screen == ScreenSetup {
		return Route{}, false
	}
	if a.set.warming {
		sec := normalizeSettingsRouteSection(cmp.Or(a.mobileSettingsPending, a.set.pageSig.Get()))
		return Route{Kind: RouteSettings, Section: sec}, true
	}
	switch screen {
	case ScreenQueue:
		return Route{Kind: RouteQueue}, true
	case ScreenLibrary:
		return Route{Kind: RouteLibrary}, true
	case ScreenRecognize:
		return Route{Kind: RouteRecognize}, true
	case ScreenSettings:
		sec := a.set.pageSig.Get()
		if a.isPhone() {
			sec = a.sig.mobileSettingsSection.Get()
		}
		return Route{Kind: RouteSettings, Section: normalizeSettingsRouteSection(sec)}, true
	case ScreenAlbum:
		_ = a.sig.revAlbum.Get()
		_ = a.sig.revJobStatus.Get()
		s := a.Store
		if s == nil {
			return Route{Kind: RouteQueue}, true
		}
		if (a.openedByJob || s.Search.Album.ID == "") && s.DetailID != "" {
			return Route{Kind: RouteQueueJob, ID: s.DetailID}, true
		}
		if p := &s.Search.Album; p.ID != "" {
			sf := cmp.Or(p.Storefront, store.LinkStorefront(p.Hit.URL), s.SearchRegion())
			kind := RouteAlbum
			if p.Kind() == domain.ResourcePlaylist {
				kind = RoutePlaylist
			}
			return Route{Kind: kind, Storefront: sf, ID: p.ID}, true
		}
		return Route{Kind: RouteQueue}, true
	default:
		_ = a.sig.revArtist.Get()
		_ = a.sig.artistActive.Get()
		_ = a.sig.revSearch.Get()
		_ = a.sig.revOmni.Get()
		s := a.Store
		if s == nil {
			return Route{Kind: RouteHome}, true
		}
		if ar := &s.Search.Artist; ar.ID != "" {
			sf := cmp.Or(ar.Storefront, store.LinkStorefront(ar.Artist.URL), s.SearchRegion())
			inc := ar.Include
			if inc == domain.ArtistIncludeAll {
				inc = ""
			}
			return Route{Kind: RouteArtist, Storefront: sf, ID: ar.ID, Include: inc}, true
		}
		q := ""
		if len(s.Omni.Links) == 0 {
			q = strings.TrimSpace(s.Search.Term)
		}
		return Route{Kind: RouteHome, Query: q}, true
	}
}

type routeWatchSnapshot struct {
	route           Route
	ok              bool
	connected       bool
	setupBlocked    bool
	routeResolveSeq uint64
	dbEpoch         uint64
}

// WatchRoute observes navigation, entity, connection, and setup state changes
// and invokes fn whenever the browser route or readiness changes.
func (a *App) WatchRoute(fn func(Route, bool)) {
	a.ensureSignals()
	a.set.ensureSignals()
	ui.Watch(func() routeWatchSnapshot {
		r, ok := a.CurrentRoute()
		_ = a.sig.revConn.Get()
		_ = a.sig.revJobs.Get()
		_ = a.sig.setupBlocks.Get()
		resolveSeq := a.sig.revRoute.Get()
		var dbEpoch uint64
		if a.Store != nil {
			dbEpoch = a.Store.DBEpoch()
		}
		return routeWatchSnapshot{
			route:           r,
			ok:              ok,
			connected:       a.Store != nil && a.Store.Client() != nil,
			setupBlocked:    a.SetupBlocksNavigation(),
			routeResolveSeq: resolveSeq,
			dbEpoch:         dbEpoch,
		}
	}, func(next, _ routeWatchSnapshot) {
		a.settleRouteJobEpoch()
		fn(next.route, next.ok)
	})
}

func (a *App) matchNavEntryRoute(e navEntry, r Route) bool {
	switch r.Kind {
	case RouteArtist:
		return e.kind == navEntryArtist && e.artist.ID != "" && e.artist.ID == r.ID &&
			routeStorefrontMatches(navEntryStorefront(e), r.Storefront)
	case RouteAlbum, RoutePlaylist:
		wantKind := domain.ResourceAlbum
		if r.Kind == RoutePlaylist {
			wantKind = domain.ResourcePlaylist
		}
		return e.kind == navEntryAlbum && !e.openedByJob && e.hit.ID != "" && e.hit.ID == r.ID &&
			store.PageKind(e.hit) == wantKind &&
			routeStorefrontMatches(navEntryStorefront(e), r.Storefront)
	default:
		return false
	}
}

// restoreSavedHomeRoute checks whether browser navigation to a detail route
// matches the kept-alive Home detail view (or an ancestor in its saved return
// stack). When matched, it consumes savedHomeView and restores the original
// Home return stack and scroll state instead of recording the current tab
// (e.g. Queue) as a bogus new origin.
func (a *App) restoreSavedHomeRoute(r Route, artistInclude string) bool {
	saved := a.savedHomeView
	if saved == nil {
		return false
	}
	if a.matchNavEntryRoute(saved.current, r) {
		a.savedHomeView = nil
		a.restoreHomeKeepalive(saved)
		if r.Kind == RouteArtist && artistInclude != "" && a.Store != nil && a.Store.Search.Artist.Include != artistInclude {
			a.Store.SelectArtistInclude(artistInclude)
			a.Sync()
		}
		return true
	}
	for i := len(saved.stack) - 1; i >= 0; i-- {
		if a.matchNavEntryRoute(saved.stack[i], r) {
			target := saved.stack[i]
			trimmed := &savedNavState{
				current: target,
				stack:   saved.stack[:i],
			}
			a.savedHomeView = nil
			a.restoreHomeKeepalive(trimmed)
			if r.Kind == RouteArtist && artistInclude != "" && a.Store != nil && a.Store.Search.Artist.Include != artistInclude {
				a.Store.SelectArtistInclude(artistInclude)
				a.Sync()
			}
			return true
		}
	}
	return false
}

// ApplyRoute navigates the app to r (typically from browser hashchange/popstate
// or cold-start restoration). When fromBrowser is true and Back() lands on r,
// it reuses Back() to preserve scroll state and transitions cleanly.
func (a *App) ApplyRoute(r Route, fromBrowser bool) RouteApplyResult {
	if a.SetupBlocksNavigation() {
		return RoutePending
	}
	a.cancelPendingRouteJob()
	s := a.Store

	switch r.Kind {
	case RouteQueue:
		if a.Screen == ScreenQueue {
			return RouteApplied
		}
		if fromBrowser && a.Screen == ScreenAlbum && a.backTo() == ScreenQueue {
			a.fly.instant = true
			a.Back()
			return RouteApplied
		}
		a.goScreen(ScreenQueue, false)
		return RouteApplied

	case RouteLibrary:
		if a.Screen == ScreenLibrary {
			return RouteApplied
		}
		if fromBrowser && a.Screen == ScreenAlbum && a.backTo() == ScreenLibrary {
			a.fly.instant = true
			a.Back()
			return RouteApplied
		}
		a.goScreen(ScreenLibrary, false)
		return RouteApplied

	case RouteRecognize:
		if a.Screen == ScreenRecognize {
			return RouteApplied
		}
		if fromBrowser && a.Screen == ScreenAlbum && a.backTo() == ScreenRecognize {
			a.fly.instant = true
			a.Back()
			return RouteApplied
		}
		a.goScreen(ScreenRecognize, false)
		return RouteApplied

	case RouteSettings:
		sec := normalizeSettingsRouteSection(r.Section)
		a.showSection(sec)
		target := sec
		if target == "" && a.isPhoneNow() && a.Settings.Mode == "" {
			target = "connection"
		}
		a.setMobileSettingsSection(target)
		a.cancelSettingsWarm()
		a.warmSettings()
		if a.Screen != ScreenSettings {
			a.enterScreenNow(ScreenSettings, false)
		} else {
			a.Sync()
		}
		return RouteApplied

	case RouteHome:
		q := strings.TrimSpace(r.Query)
		if q != "" && (s == nil || s.Client() == nil) {
			return RoutePending
		}
		if s == nil {
			a.goHomeRoot(false)
			return RouteApplied
		}
		if a.Screen == ScreenAlbum && fromBrowser {
			if top, ok := a.peekNavEntry(); ok && top.kind == navEntryScreen && top.screen == ScreenHome && strings.TrimSpace(s.Search.Term) == q {
				a.fly.instant = true
				a.Back()
				return RouteApplied
			}
		}
		if a.Screen == ScreenHome && s.Search.Artist.ID != "" {
			top, ok := a.peekNavEntry()
			if (!ok || (top.kind == navEntryScreen && top.screen == ScreenHome)) && strings.TrimSpace(s.Search.Term) == q {
				a.artistFly.instant = true
				a.closeArtist(false)
				return RouteApplied
			}
		}
		a.goHomeRoot(false)
		if q != "" {
			s.SetOmniText(q)
			s.SearchNow(q)
		} else if strings.TrimSpace(s.Search.Term) != "" || len(s.Omni.Links) > 0 {
			s.SetOmniText("")
			s.WantSearch("")
		}
		a.Sync()
		return RouteApplied

	case RouteArtist:
		if s == nil || s.Client() == nil {
			return RoutePending
		}
		if r.ID == "" {
			return a.ApplyRoute(Route{Kind: RouteHome}, fromBrowser)
		}
		inc := strings.ToLower(strings.TrimSpace(r.Include))
		if inc == "" || !domain.ValidArtistPageInclude(inc) {
			inc = domain.ArtistIncludeAll
		}
		curArtistSF := cmp.Or(s.Search.Artist.Storefront, store.LinkStorefront(s.Search.Artist.Artist.URL))
		if a.Screen == ScreenHome && s.Search.Artist.ID == r.ID && routeStorefrontMatches(curArtistSF, r.Storefront) {
			if s.Search.Artist.Include != inc {
				s.SelectArtistInclude(inc)
				a.Sync()
			}
			return RouteApplied
		}
		if a.Screen == ScreenAlbum && fromBrowser {
			if top, ok := a.peekNavEntry(); ok && a.matchNavEntryRoute(top, r) {
				a.fly.instant = true
				a.Back()
				if s.Search.Artist.Include != inc {
					s.SelectArtistInclude(inc)
					a.Sync()
				}
				return RouteApplied
			}
		}
		if fromBrowser && a.restoreSavedHomeRoute(r, inc) {
			return RouteApplied
		}
		hit := client.SearchHit{
			Type: "artist",
			ID:   r.ID,
			URL:  catalogEntityURL("artist", r.Storefront, r.ID),
		}
		a.searchSel, a.searchReveal, a.searchKeyed = "", false, false
		a.backKeyed, a.focusArtistBack = false, false
		a.artistFly.reset()
		a.artistFly.instant = true
		a.goHomeRoot(false)
		a.pushNavEntry(navEntry{kind: navEntryScreen, screen: ScreenHome})
		s.OpenArtistIn(hit, r.Storefront)
		if inc != domain.ArtistIncludeAll {
			s.SelectArtistInclude(inc)
		}
		a.Sync()
		return RouteApplied

	case RouteAlbum, RoutePlaylist:
		if s == nil || s.Client() == nil {
			return RoutePending
		}
		if r.ID == "" {
			return a.ApplyRoute(Route{Kind: RouteHome}, fromBrowser)
		}
		typ := "album"
		wantKind := domain.ResourceAlbum
		if r.Kind == RoutePlaylist {
			typ = "playlist"
			wantKind = domain.ResourcePlaylist
		}
		curAlbumSF := cmp.Or(s.Search.Album.Storefront, store.LinkStorefront(s.Search.Album.Hit.URL))
		if a.Screen == ScreenAlbum && !a.openedByJob && s.Search.Album.ID == r.ID && s.Search.Album.Kind() == wantKind &&
			routeStorefrontMatches(curAlbumSF, r.Storefront) {
			return RouteApplied
		}
		if fromBrowser {
			if top, ok := a.peekNavEntry(); ok && a.matchNavEntryRoute(top, r) {
				if a.Screen == ScreenHome && s.Search.Artist.ID != "" {
					a.artistFly.instant = true
					a.closeArtist(false)
					return RouteApplied
				}
				if a.Screen == ScreenAlbum {
					a.fly.instant = true
					a.Back()
					return RouteApplied
				}
			}
		}
		if fromBrowser && a.restoreSavedHomeRoute(r, "") {
			return RouteApplied
		}
		hit := client.SearchHit{
			Type: typ,
			ID:   r.ID,
			URL:  catalogEntityURL(typ, r.Storefront, r.ID),
		}
		if a.Screen != ScreenHome && a.Screen != ScreenLibrary && a.Screen != ScreenQueue && a.Screen != ScreenAlbum {
			a.goHomeRoot(false)
		}
		if a.Screen == ScreenAlbum && len(a.navStack) == 0 && len(a.trail) == 0 {
			a.pushNavEntry(navEntry{kind: navEntryScreen, screen: ScreenHome})
		}
		a.fly.instant = true
		a.OpenAlbum(hit)
		a.fly.instant = true
		a.Sync()
		return RouteApplied

	case RouteQueueJob:
		if s == nil || s.Client() == nil {
			return RoutePending
		}
		if r.ID == "" {
			return a.ApplyRoute(Route{Kind: RouteQueue}, fromBrowser)
		}
		if a.Screen == ScreenAlbum && a.openedByJob && s.DetailID == r.ID {
			return RouteApplied
		}
		openLoadedJob := func() {
			if a.Screen != ScreenQueue {
				a.enterScreenNow(ScreenQueue, false)
			}
			a.fly.instant = true
			a.OpenJob(r.ID)
			a.fly.instant = true
			a.Sync()
		}
		if s.Job(r.ID) != nil {
			openLoadedJob()
			return RouteApplied
		}
		seq := a.routeJobSeq
		a.routeJobPending = true
		a.routeJobEpoch = s.DBEpoch()
		if !s.LoadJob(r.ID, func(found bool) {
			if a.routeJobSeq != seq || a.SetupBlocksNavigation() {
				return
			}
			a.routeJobPending = false
			a.routeResolveSeq++
			if found {
				openLoadedJob()
				return
			}
			if a.Screen != ScreenQueue {
				a.goScreen(ScreenQueue, false)
				return
			}
			a.Sync()
		}) {
			a.routeJobPending = false
			return RoutePending
		}
		return RouteAsync

	default:
		return a.ApplyRoute(Route{Kind: RouteHome}, fromBrowser)
	}
}

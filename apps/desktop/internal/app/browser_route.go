package app

import (
	"crypto/rand"
	"strings"

	appui "amdl/apps/desktop/internal/ui"
)

// browserRouteHooks keeps the controller independent of syscall/js so the
// same history transitions can be tested natively under -race.
type browserRouteHooks struct {
	pushStateWithEntry    func(hash, entryID string)
	replaceStateWithEntry func(hash, entryID string)
	currentRoute          func() (appui.Route, bool)
	applyRouteWithState   func(r appui.Route, fromBrowser bool, stateKey string) appui.RouteApplyResult
	bindRouteState        func(stateKey string)
	isSetupBlocked        func() bool
	isRouteAsyncPending   func() bool
	deferPost             func(fn func())
}

type browserEntry struct {
	route    appui.Route
	hash, id string
}

type browserRouteController struct {
	hooks                 browserRouteHooks
	last                  browserEntry
	pending               *browserEntry
	flushQueued, applying bool
	async                 bool
	asyncStart            appui.Route
}

func newBrowserRouteController(hooks browserRouteHooks) *browserRouteController {
	return &browserRouteController{hooks: hooks}
}

// CaptureInitial holds the cold-start route until setup and connect finish.
// Existing history entries outlive the document and retain their IDs.
func (c *browserRouteController) CaptureInitial(rawHash, entryID string) {
	if _, isDeepLink := parseBrowserHashDeepLink(rawHash); isDeepLink {
		return
	}
	h := strings.TrimSpace(rawHash)
	if h == "" || h == "#" || h == "#/" {
		c.last.id = entryID
		return
	}
	if r, ok := appui.ParseRouteHash(h); ok {
		c.pending = &browserEntry{route: r, hash: h, id: entryID}
	}
}

func (c *browserRouteController) Start() {
	if c.pending != nil {
		c.FlushPending()
	} else if c.hooks.currentRoute != nil {
		c.OnViewRoute(c.hooks.currentRoute())
	}
}

// commit assigns IDs only after resolving unkeyed URLs as public routes.
// Random IDs keep retained entries distinct across reloads and documents.
func (c *browserRouteController) commit(r appui.Route, entry browserEntry, push bool) {
	h := r.Hash()
	if push || entry.id == "" {
		entry.id = rand.Text()
		entry.hash = ""
	}
	if push {
		c.hooks.pushStateWithEntry(h, entry.id)
	} else if entry.hash != h {
		c.hooks.replaceStateWithEntry(h, entry.id)
	}
	c.last = browserEntry{route: r, hash: h, id: entry.id}
	if c.hooks.bindRouteState != nil {
		c.hooks.bindRouteState(entry.id)
	}
}

// OnBrowserNav receives both popstate and hashchange. Only a matching history
// entry can identify a duplicate. A freshly typed URL has no entry ID.
func (c *browserRouteController) OnBrowserNav(rawHash, entryID string) {
	if _, isDeepLink := parseBrowserHashDeepLink(rawHash); isDeepLink {
		return
	}
	r, ok := appui.ParseRouteHash(rawHash)
	if !ok {
		return
	}
	target := browserEntry{route: r, hash: strings.TrimSpace(rawHash), id: entryID}
	if c.pending == nil && c.last == target {
		return
	}
	c.async = false
	c.pending = &target
	c.FlushPending()
}

func (c *browserRouteController) scheduleFlushPending() {
	if c.hooks.deferPost == nil {
		c.FlushPending()
		return
	}
	if c.flushQueued {
		return
	}
	c.flushQueued = true
	c.hooks.deferPost(func() {
		c.flushQueued = false
		c.FlushPending()
	})
}

// FlushPending handles both browser events and deferred startup routes.
func (c *browserRouteController) FlushPending() bool {
	if c.pending == nil || c.hooks.isSetupBlocked != nil && c.hooks.isSetupBlocked() {
		return false
	}
	target := *c.pending
	c.asyncStart, _ = c.hooks.currentRoute()
	c.applying = true
	res := c.hooks.applyRouteWithState(target.route, true, target.id)
	c.applying = false
	if res == appui.RoutePending {
		return false
	}
	c.pending = nil
	if res == appui.RouteAsync {
		c.last, c.async = target, true
		return true
	}
	actual, ok := c.hooks.currentRoute()
	if !ok {
		actual = target.route
	}
	c.commit(actual, target, false)
	return true
}

// OnViewRoute observes in-app navigation. Resolving an async lookup (including
// a dead-link fallback) replaces its own entry, never the one it came from.
func (c *browserRouteController) OnViewRoute(r appui.Route, ok bool) {
	if c.applying {
		return
	}
	if c.pending != nil {
		c.scheduleFlushPending()
		return
	}
	if !ok {
		return
	}
	prev := c.last.route
	if c.async {
		if r == c.asyncStart && c.hooks.isRouteAsyncPending != nil && c.hooks.isRouteAsyncPending() {
			return
		}
		c.async = false
		if r == prev || r == c.asyncStart ||
			prev.Kind == appui.RouteMusicVideo && (r.Kind == appui.RouteHome || r.Kind == appui.RouteMusicVideo && r.ID == prev.ID) ||
			prev.Kind == appui.RouteQueueJob && r.Kind == appui.RouteQueue {
			c.commit(r, c.last, false)
			return
		}
	}
	if r.Hash() == c.last.hash {
		return
	}
	c.commit(r, c.last, prev.Kind != "" && !appui.ShouldReplaceRoute(prev, r))
}

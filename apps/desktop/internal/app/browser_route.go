package app

import (
	"strings"

	appui "amdl/apps/desktop/internal/ui"
)

// browserRouteHooks decouples the pure-Go browser hash routing state machine
// from syscall/js so every transition can be unit-tested natively under -race.
type browserRouteHooks struct {
	pushState           func(hash string)
	replaceState        func(hash string)
	currentRoute        func() (appui.Route, bool)
	applyRoute          func(r appui.Route, fromBrowser bool) appui.RouteApplyResult
	isSetupBlocked      func() bool
	isRouteAsyncPending func() bool
	deferPost           func(fn func())
}

// browserRouteController synchronizes in-app UI navigation with the browser's
// URL hash and History API without emitting duplicate stack entries or
// clobbering cold-start deep links before setup/connection completes.
type browserRouteController struct {
	hooks browserRouteHooks

	hasLast             bool
	lastRoute           appui.Route
	lastHash            string
	applyingFromBrowser bool
	pendingRoute        *appui.Route
	flushQueued         bool
	asyncHash           string
	hasAsyncStart       bool
	asyncStartRoute     appui.Route
}

func newBrowserRouteController(hooks browserRouteHooks) *browserRouteController {
	return &browserRouteController{hooks: hooks}
}

// CaptureInitial parses rawHash before the first view frame so OnViewRoute does
// not overwrite a deep-linked cold-start hash with "#/" before Connect runs.
func (c *browserRouteController) CaptureInitial(rawHash string) {
	if _, isDeepLink := parseBrowserHashDeepLink(rawHash); isDeepLink {
		return
	}
	trimmed := strings.TrimSpace(rawHash)
	if trimmed == "" || trimmed == "#" || trimmed == "#/" {
		return
	}
	r, ok := appui.ParseRouteHash(trimmed)
	if !ok {
		return
	}
	c.pendingRoute = &r
	c.lastRoute = r
	c.lastHash = r.Hash()
	c.hasLast = true
}

// Start finishes startup sync after connect() and deep-link startup ran.
func (c *browserRouteController) Start() {
	if c.pendingRoute != nil {
		_ = c.FlushPending()
		return
	}
	if c.hooks.currentRoute == nil {
		return
	}
	if cur, ok := c.hooks.currentRoute(); ok {
		h := cur.Hash()
		if !c.hasLast || c.lastHash != h {
			c.hasLast, c.lastRoute, c.lastHash = true, cur, h
			if c.hooks.replaceState != nil {
				c.hooks.replaceState(h)
			}
		}
	}
}

// OnBrowserHash handles window popstate and hashchange events.
func (c *browserRouteController) OnBrowserHash(rawHash string) {
	if _, isDeepLink := parseBrowserHashDeepLink(rawHash); isDeepLink {
		return
	}
	r, ok := appui.ParseRouteHash(rawHash)
	if !ok {
		return
	}
	canon := r.Hash()
	if c.hasLast && canon == c.lastHash && c.pendingRoute == nil {
		// Deduplicate back-to-back popstate + hashchange for the same entry.
		if trimmed := strings.TrimSpace(rawHash); trimmed != canon && c.hooks.replaceState != nil {
			c.hooks.replaceState(canon)
		}
		return
	}
	c.pendingRoute = nil
	c.asyncHash = ""
	c.hasAsyncStart = false
	var preRoute appui.Route
	var hasPre bool
	if c.hooks.currentRoute != nil {
		preRoute, hasPre = c.hooks.currentRoute()
	}
	c.applyingFromBrowser = true
	res := appui.RouteApplied
	if c.hooks.applyRoute != nil {
		res = c.hooks.applyRoute(r, true)
	}
	c.applyingFromBrowser = false

	switch res {
	case appui.RoutePending:
		c.pendingRoute = &r
		c.hasLast, c.lastRoute, c.lastHash = true, r, canon
		return
	case appui.RouteAsync:
		c.asyncHash = canon
		c.asyncStartRoute, c.hasAsyncStart = preRoute, hasPre
		c.hasLast, c.lastRoute, c.lastHash = true, r, canon
		if trimmed := strings.TrimSpace(rawHash); trimmed != canon && c.hooks.replaceState != nil {
			c.hooks.replaceState(canon)
		}
		return
	default:
		c.hasLast, c.lastRoute, c.lastHash = true, r, canon
		if c.hooks.currentRoute != nil {
			if actual, ok := c.hooks.currentRoute(); ok {
				actualHash := actual.Hash()
				c.lastRoute, c.lastHash = actual, actualHash
				if strings.TrimSpace(rawHash) != actualHash && c.hooks.replaceState != nil {
					c.hooks.replaceState(actualHash)
				}
				return
			}
		}
		if strings.TrimSpace(rawHash) != canon && c.hooks.replaceState != nil {
			c.hooks.replaceState(canon)
		}
	}
}

// OnViewRoute handles reactive route/readiness notifications from ui.App.
func (c *browserRouteController) OnViewRoute(r appui.Route, ok bool) {
	if c.applyingFromBrowser {
		return
	}
	if c.pendingRoute != nil {
		c.scheduleFlushPending()
		return
	}
	if !ok {
		// Setup / upgrade wizard is showing: keep the browser hash untouched.
		return
	}
	hash := r.Hash()
	if c.asyncHash != "" {
		if hash == c.asyncHash {
			c.asyncHash = ""
			c.hasAsyncStart = false
			c.hasLast, c.lastRoute, c.lastHash = true, r, hash
			return
		}
		stillPending := false
		if c.hooks.isRouteAsyncPending != nil {
			stillPending = c.hooks.isRouteAsyncPending()
		} else {
			stillPending = r.Kind == appui.RouteHome && c.lastRoute.Kind == appui.RouteQueueJob && (!c.hasAsyncStart || r == c.asyncStartRoute)
		}
		if stillPending && (!c.hasAsyncStart || r == c.asyncStartRoute) {
			// While an async job load is genuinely still in flight (e.g. cold-start
			// #/queue/<jobID>), ignore unrelated re-emissions of the pre-load route.
			return
		}
		c.asyncHash = ""
		wasSameStart := c.hasAsyncStart && r == c.asyncStartRoute
		c.hasAsyncStart = false
		// A missing job falls back to Queue (or stays on Queue when already
		// there): replace the dead job hash rather than pushing a second entry
		// over it or leaving the address bar stuck.
		if c.lastRoute.Kind == appui.RouteQueueJob && (r.Kind == appui.RouteQueue || wasSameStart) {
			c.hasLast, c.lastRoute, c.lastHash = true, r, hash
			if c.hooks.replaceState != nil {
				c.hooks.replaceState(hash)
			}
			return
		}
	}
	if !c.hasLast {
		c.hasLast, c.lastRoute, c.lastHash = true, r, hash
		if c.hooks.replaceState != nil {
			c.hooks.replaceState(hash)
		}
		return
	}
	if hash == c.lastHash {
		c.lastRoute = r
		return
	}
	if appui.ShouldReplaceRoute(c.lastRoute, r) {
		if c.hooks.replaceState != nil {
			c.hooks.replaceState(hash)
		}
	} else if c.hooks.pushState != nil {
		c.hooks.pushState(hash)
	}
	c.hasLast, c.lastRoute, c.lastHash = true, r, hash
}

func (c *browserRouteController) scheduleFlushPending() {
	if c.hooks.deferPost == nil {
		_ = c.FlushPending()
		return
	}
	if c.flushQueued {
		return
	}
	c.flushQueued = true
	c.hooks.deferPost(func() {
		c.flushQueued = false
		_ = c.FlushPending()
	})
}

// FlushPending attempts to apply any cold-start or deferred route once setup
// clears and the backend client connects.
func (c *browserRouteController) FlushPending() bool {
	if c.pendingRoute == nil {
		return false
	}
	if c.hooks.isSetupBlocked != nil && c.hooks.isSetupBlocked() {
		return false
	}
	target := *c.pendingRoute
	canon := target.Hash()
	var preRoute appui.Route
	var hasPre bool
	if c.hooks.currentRoute != nil {
		preRoute, hasPre = c.hooks.currentRoute()
	}
	c.applyingFromBrowser = true
	res := appui.RouteApplied
	if c.hooks.applyRoute != nil {
		res = c.hooks.applyRoute(target, true)
	}
	c.applyingFromBrowser = false

	switch res {
	case appui.RoutePending:
		return false
	case appui.RouteAsync:
		c.pendingRoute = nil
		c.asyncHash = canon
		c.asyncStartRoute, c.hasAsyncStart = preRoute, hasPre
		c.hasLast, c.lastRoute, c.lastHash = true, target, canon
		if c.hooks.replaceState != nil {
			c.hooks.replaceState(canon)
		}
		return true
	default:
		c.pendingRoute = nil
		c.asyncHash = ""
		c.hasAsyncStart = false
		c.hasLast, c.lastRoute, c.lastHash = true, target, canon
		if c.hooks.currentRoute != nil {
			if actual, ok := c.hooks.currentRoute(); ok {
				actualHash := actual.Hash()
				c.lastRoute, c.lastHash = actual, actualHash
				if c.hooks.replaceState != nil {
					c.hooks.replaceState(actualHash)
				}
				return true
			}
		}
		if c.hooks.replaceState != nil {
			c.hooks.replaceState(canon)
		}
		return true
	}
}

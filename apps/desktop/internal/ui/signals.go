package ui

import (
	"github.com/egoist/mygo/ui"
)

// appSignals holds the reactive MyGo 1.0 signals driving App's retained view.
// Lazily initialized on first use so struct-literal &App{} construction in
// tests and app.go works without a separate constructor.
type appSignals struct {
	ready bool
	ctx   *ui.Context

	// rev bumps whenever store, artwork, motion, setup, updater, or local UI
	// state changes from a handler, background post, or test Sync().
	rev *ui.Signal[uint64]
	// fly bumps during shared-element flight and slide animation frames.
	fly *ui.Signal[uint64]
	// scrolled bumps when scrollbar hold/fade transitions need to run.
	scrolled *ui.Signal[uint64]
	// scrolling tracks whether any scroll container moved within scrollHold,
	// avoiding per-frame wakeups on stage/album bars while scrolling continues.
	scrolling *ui.Signal[bool]
	// scrollAlpha drives per-container Element.ScrollbarStyle opacity during
	// overlay scrollbar hold/fade without invoking window-wide SetTheme.
	scrollAlpha *ui.Signal[float32]
	// edgeFades mirrors App.EdgeFades so fadeEdges effects only wake when the
	// setting toggles rather than on every store revision tick.
	edgeFades *ui.Signal[bool]
	// etaTick bumps periodically while a job runs so speed and ETA age cleanly
	// during stalls without rebuilding the rest of the window.
	etaTick *ui.Signal[uint64]

	screen   *ui.Signal[Screen]
	tab      *ui.Signal[int]
	theme    *ui.Signal[string]
	opaque   *ui.Signal[bool]
	sidebar  *ui.Signal[bool]
	mainSize *ui.Signal[ui.Size]
	linkOver *ui.Signal[bool]

	deleteOpen        *ui.Signal[bool]
	removeOpen        *ui.Signal[bool]
	clearOpen         *ui.Signal[bool]
	artistConfirmOpen *ui.Signal[bool]
	downloadOpen      *ui.Signal[bool]
	hookOpen          *ui.Signal[bool]
	tuneOpen          *ui.Signal[bool]

	fieldTxt     *ui.Signal[string]
	searchSel    *ui.Signal[string]
	searchSelIdx *ui.Selector[string]
	searchKeyed  *ui.Signal[bool]
	searchReveal *ui.Signal[uint64]
	artistActive *ui.Signal[bool]
	gridFocusReq *ui.Signal[uint64]
}

func (a *App) ensureSignals() {
	if a.sig.ready {
		return
	}
	a.sig.ready = true
	a.sig.rev = ui.NewSignal(uint64(1))
	a.sig.fly = ui.NewSignal(uint64(1))
	a.sig.scrolled = ui.NewSignal(uint64(1))
	a.sig.scrolling = ui.NewSignal(false)
	initScrollAlpha := float32(0)
	if a.ScrollbarsAlways {
		initScrollAlpha = 0.34
	}
	a.sig.scrollAlpha = ui.NewSignal(initScrollAlpha)
	a.sig.edgeFades = ui.NewSignal(a.EdgeFades)
	a.sig.etaTick = ui.NewSignal(uint64(1))

	a.sig.screen = ui.NewSignal(a.Screen)
	a.sig.tab = ui.NewSignal(a.Tab)
	a.sig.theme = ui.NewSignal(a.effectiveTheme())
	a.sig.opaque = ui.NewSignal(a.Opaque)
	a.sig.sidebar = ui.NewSignal(a.SidebarShown())
	a.sig.mainSize = ui.NewSignal(ui.Size{})
	a.sig.linkOver = ui.NewSignal(a.linkOver)

	a.sig.deleteOpen = ui.NewSignal(a.deleteOpen)
	a.sig.removeOpen = ui.NewSignal(a.removeOpen)
	a.sig.clearOpen = ui.NewSignal(a.clearOpen)
	a.sig.artistConfirmOpen = ui.NewSignal(a.artistConfirmOpen)
	a.sig.downloadOpen = ui.NewSignal(a.asking != nil && a.asking.open)
	a.sig.hookOpen = ui.NewSignal(a.hookAsk != nil && a.hookAsk.open)
	a.sig.tuneOpen = ui.NewSignal(a.tune.open)

	txt := a.fieldTxt
	if a.Store != nil && txt == "" {
		txt = a.Store.Omni.Text
	}
	a.sig.fieldTxt = ui.NewSignal(txt)
	a.sig.searchSel = ui.NewSignal(a.searchSel)
	a.sig.searchSelIdx = ui.NewSelector(a.sig.searchSel)
	a.sig.searchKeyed = ui.NewSignal(a.searchKeyed)
	a.sig.searchReveal = ui.NewSignal(uint64(0))
	a.sig.artistActive = ui.NewSignal(a.Store != nil && a.Store.Search.Artist.ID != "")
	a.sig.gridFocusReq = ui.NewSignal(uint64(0))
	a.set.order.ensureSignals()
	a.qd.ensureSignals()
}

func (a *App) effectiveTheme() string {
	if a.Theme != "" {
		return a.Theme
	}
	return a.Settings.Theme
}

// Sync mirrors plain fields of App into its reactive signals and wakes any
// view bindings reading store or UI state. Safe to call from event handlers,
// posted callbacks, and tests (never from inside a view body or Effect).
func (a *App) Sync() {
	a.ensureSignals()
	if a.Screen == ScreenAlbum && a.Store != nil {
		a.followAlbumJob()
	}
	a.sig.screen.Set(a.Screen)
	a.sig.tab.Set(a.Tab)
	a.sig.theme.Set(a.effectiveTheme())
	a.sig.opaque.Set(a.Opaque)
	a.sig.edgeFades.Set(a.EdgeFades)
	a.sig.sidebar.Set(a.SidebarShown())
	a.sig.linkOver.Set(a.linkOver)
	a.sig.deleteOpen.Set(a.deleteOpen)
	a.sig.removeOpen.Set(a.removeOpen)
	a.sig.clearOpen.Set(a.clearOpen)
	a.sig.artistConfirmOpen.Set(a.artistConfirmOpen)
	a.sig.downloadOpen.Set(a.asking != nil && a.asking.open)
	a.sig.hookOpen.Set(a.hookAsk != nil && a.hookAsk.open)
	a.sig.tuneOpen.Set(a.tune.open)
	if a.Store != nil && a.fieldTxt != a.Store.Omni.Text {
		a.fieldTxt = a.Store.Omni.Text
	}
	if a.sig.fieldTxt.Peek() != a.fieldTxt {
		a.sig.fieldTxt.Set(a.fieldTxt)
	}
	a.syncSearchSel()
	a.sig.rev.Set(a.sig.rev.Peek() + 1)
}

// syncSearchSel mirrors search selection and artist-layer state into targeted
// signals + O(1) Selector without bumping global sig.rev.
func (a *App) syncSearchSel() {
	a.ensureSignals()
	a.sig.searchSel.Set(a.searchSel)
	a.sig.searchKeyed.Set(a.searchKeyed)
	a.sig.artistActive.Set(a.Store != nil && a.Store.Search.Artist.ID != "")
	if a.searchReveal {
		a.sig.searchReveal.Set(a.sig.searchReveal.Peek() + 1)
	}
}

// Bump wakes reactive readers after a store, artwork, motion, setup, updater,
// or handler state mutation.
func (a *App) Bump() { a.Sync() }

// bumpFly wakes flight-bound styles and layers on an animation frame.
func (a *App) bumpFly() {
	a.ensureSignals()
	a.sig.fly.Set(a.sig.fly.Peek() + 1)
}

// bumpScrolled wakes scrollbar fade and edge-fade listeners.
func (a *App) bumpScrolled() {
	a.ensureSignals()
	a.sig.scrolled.Set(a.sig.scrolled.Peek() + 1)
}

// bumpETA wakes running-job speed and remaining-time readers without bumping rev.
func (a *App) bumpETA() {
	a.ensureSignals()
	a.sig.etaTick.Set(a.sig.etaTick.Peek() + 1)
}

// SetOpaque updates a.Opaque and notifies the view.
func (a *App) SetOpaque(opaque bool) {
	a.Opaque = opaque
	a.ensureSignals()
	a.sig.opaque.Set(opaque)
}

// attachCtx records the mounted window context on App for reactive helpers
// evaluated during synchronous signal flushes.
func (a *App) attachCtx(c *ui.Context) {
	a.ensureSignals()
	prev := a.sig.ctx
	a.sig.ctx = c
	ui.OnCleanup(func() {
		if a.sig.ctx == c {
			a.sig.ctx = prev
		}
	})
}

func (a *App) uiCtx() *ui.Context {
	if a.sig.ctx != nil {
		return a.sig.ctx
	}
	return ui.Current()
}

// sidebarOpen reports whether the sidebar is open for the current window width,
// subscribing reactive callers to both user toggles and window resizes.
func (a *App) sidebarOpen() bool {
	if a.sig.ready {
		_ = a.sig.sidebar.Get()
		if c := a.uiCtx(); c != nil {
			if w := c.Size().Get().Width; w > 0 && a.winW != w {
				a.followWidth(w)
			}
		}
	}
	return a.SidebarShown()
}

// isCompact reports whether the content column is narrower than compactContent,
// subscribing reactive callers to width, sidebar, and screen changes.
func (a *App) isCompact() bool {
	if a.sig.ready {
		if c := a.uiCtx(); c != nil {
			w := c.Size().Get().Width
			target := float32(0)
			if a.sidebarOpen() && a.sig.screen.Get() != ScreenSetup {
				target = sidebarWidth
			}
			a.compact = w-target < compactContent
			return a.compact
		}
	}
	return a.compact
}

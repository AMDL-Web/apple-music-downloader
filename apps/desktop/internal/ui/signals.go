package ui

import (
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/internal/domain"
)

// appSignals holds the reactive MyGo 1.0 signals driving App's retained view.
// Lazily initialized on first use so struct-literal &App{} construction in
// tests and app.go works without a separate constructor.
type appSignals struct {
	ready bool
	ctx   *ui.Context
	batch *ui.Store[struct{}]

	// Domain revision signals driven by Store.TakeDirty() in SyncStore().
	revJobs      *ui.Signal[uint64]
	revJobStatus *ui.Signal[uint64]
	revQueue     *ui.Signal[uint64]
	revRecords   *ui.Signal[uint64]
	revSummary   *ui.Signal[uint64]
	revConn      *ui.Signal[uint64]
	revSearch    *ui.Signal[uint64]
	revArtist    *ui.Signal[uint64]
	revAlbum     *ui.Signal[uint64]
	revOmni      *ui.Signal[uint64]
	revLibrary   *ui.Signal[uint64]
	revServer    *ui.Signal[uint64]
	revConfig    *ui.Signal[uint64]
	revLogin     *ui.Signal[uint64]
	revHooks     *ui.Signal[uint64]
	revNotice    *ui.Signal[uint64]
	revActivity  *ui.Signal[uint64]

	// Non-store domain revisions: Setup, Updater, and remaining local UI state
	// (revLocal is scheduled for elimination in Phase 4).
	revSetup   *ui.Signal[uint64]
	revUpdater *ui.Signal[uint64]
	revLocal   *ui.Signal[uint64]

	// Entity-level revision signals driven by Store.TakeDirty() delta maps
	// so ticking one job or one track wakes only readers of that entity.
	jobRevs    map[string]*ui.Signal[uint64]
	itemRevs   map[store.ItemKey]*ui.Signal[uint64]
	recordRevs map[domain.ResourceRef]*ui.Signal[uint64]

	// Bounded reactive stores reconciled via ui.Reconcile + ui.ForStore.
	hooksStore         *ui.Store[[]hookSnap]
	accountsStore      *ui.Store[[]accountSnap]
	failedAddsStore    *ui.Store[[]failedAddSnap]
	omniLinksStore     *ui.Store[[]omniLinkSnap]
	panelMiniStore     *ui.Store[[]panelMiniSnap]
	upNextRunningStore *ui.Store[[]upNextJobSnap]
	upNextQueuedStore  *ui.Store[[]upNextJobSnap]

	// Hidden-window deferral: while the main window is hidden and the tray
	// panel is closed, background Store domain + entity deltas accumulate here
	// and flush in a single batch when either window becomes visible.
	mainHidden    bool
	panelOpen     bool
	deferredDelta store.DirtyDelta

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
	a.sig.batch = ui.NewStore(struct{}{})
	a.sig.revJobs = ui.NewSignal(uint64(1))
	a.sig.revJobStatus = ui.NewSignal(uint64(1))
	a.sig.revQueue = ui.NewSignal(uint64(1))
	a.sig.revRecords = ui.NewSignal(uint64(1))
	a.sig.revSummary = ui.NewSignal(uint64(1))
	a.sig.revConn = ui.NewSignal(uint64(1))
	a.sig.revSearch = ui.NewSignal(uint64(1))
	a.sig.revArtist = ui.NewSignal(uint64(1))
	a.sig.revAlbum = ui.NewSignal(uint64(1))
	a.sig.revOmni = ui.NewSignal(uint64(1))
	a.sig.revLibrary = ui.NewSignal(uint64(1))
	a.sig.revServer = ui.NewSignal(uint64(1))
	a.sig.revConfig = ui.NewSignal(uint64(1))
	a.sig.revLogin = ui.NewSignal(uint64(1))
	a.sig.revHooks = ui.NewSignal(uint64(1))
	a.sig.revNotice = ui.NewSignal(uint64(1))
	a.sig.revActivity = ui.NewSignal(uint64(1))
	a.sig.revSetup = ui.NewSignal(uint64(1))
	a.sig.revUpdater = ui.NewSignal(uint64(1))
	a.sig.revLocal = ui.NewSignal(uint64(1))
	a.sig.jobRevs = map[string]*ui.Signal[uint64]{}
	a.sig.itemRevs = map[store.ItemKey]*ui.Signal[uint64]{}
	a.sig.recordRevs = map[domain.ResourceRef]*ui.Signal[uint64]{}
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

// jobRev subscribes the caller to mutations of a single job ID without waking
// on other jobs' progress ticks.
func (a *App) jobRev(id string) uint64 {
	if id == "" {
		return 0
	}
	a.ensureSignals()
	sig := a.sig.jobRevs[id]
	if sig == nil {
		sig = ui.NewSignal(uint64(1))
		a.sig.jobRevs[id] = sig
	}
	return sig.Get()
}

// itemRev subscribes the caller to mutations of a single track item within a
// job so progress ticks on track i never wake sibling track rows.
func (a *App) itemRev(jobID, itemID string) uint64 {
	if jobID == "" || itemID == "" {
		return 0
	}
	a.ensureSignals()
	k := store.ItemKey{JobID: jobID, ItemID: itemID}
	sig := a.sig.itemRevs[k]
	if sig == nil {
		sig = ui.NewSignal(uint64(1))
		a.sig.itemRevs[k] = sig
	}
	return sig.Get()
}

// recordRev subscribes the caller to mutations of a single ResourceRef record.
func (a *App) recordRev(ref domain.ResourceRef) uint64 {
	if ref.ID == "" {
		return 0
	}
	a.ensureSignals()
	sig := a.sig.recordRevs[ref]
	if sig == nil {
		sig = ui.NewSignal(uint64(1))
		a.sig.recordRevs[ref] = sig
	}
	return sig.Get()
}

// Sync mirrors plain fields of App into its reactive signals and wakes view
// bindings across domains. Safe to call from event handlers, setup/update
// callers, and tests (never from inside a view body or Effect). Background
// Store posts use SyncStore() instead to wake only dirty domains.
func (a *App) Sync() {
	a.ensureSignals()
	if a.Store != nil {
		_ = a.Store.TakeDirty()
		if a.Screen == ScreenAlbum {
			a.followAlbumJob()
			_ = a.Store.TakeDirty()
		}
	}
	a.batch(func() {
		a.syncAppFields()
		a.flushStoreDelta(store.DirtyDelta{Domains: store.DirtyAll, AllJobs: true, Reset: true})
		bumpSignal(a.sig.revSetup)
		bumpSignal(a.sig.revUpdater)
		bumpSignal(a.sig.revLocal)
	})
}

func (a *App) batch(fn func()) {
	a.sig.batch.Update(func(*struct{}) { fn() })
}

// SyncStore drains Store.TakeDirty() and bumps only the domain and entity
// signals that changed, deferring updates while the main window is hidden and
// the tray panel is closed.
func (a *App) SyncStore() {
	a.ensureSignals()
	if a.Store == nil {
		return
	}
	delta := a.Store.TakeDirty()
	if delta.Empty() {
		return
	}
	if a.Screen == ScreenAlbum && (delta.Domains&(store.DirtyJobs|store.DirtyJobStatus|store.DirtyRecords|store.DirtyAlbum) != 0) {
		a.followAlbumJob()
		if extra := a.Store.TakeDirty(); !extra.Empty() {
			delta.Merge(extra)
		}
	}
	if a.sig.mainHidden && !a.sig.panelOpen {
		a.sig.deferredDelta.Merge(delta)
		return
	}
	a.flushStoreDelta(delta)
}

// SyncSetup wakes views observing setup.Flow state.
func (a *App) SyncSetup() {
	a.ensureSignals()
	bumpSignal(a.sig.revSetup)
}

// SyncUpdater wakes views observing updater.Updater state.
func (a *App) SyncUpdater() {
	a.ensureSignals()
	bumpSignal(a.sig.revUpdater)
}

// SyncLocal mirrors plain App fields into their targeted signals, flushes any
// dirty Store domains, and bumps revLocal for remaining unsplit local state.
func (a *App) SyncLocal() {
	a.ensureSignals()
	var delta store.DirtyDelta
	if a.Store != nil {
		delta = a.Store.TakeDirty()
		if a.Screen == ScreenAlbum && (delta.Domains&(store.DirtyJobs|store.DirtyJobStatus|store.DirtyRecords|store.DirtyAlbum) != 0) {
			a.followAlbumJob()
			if extra := a.Store.TakeDirty(); !extra.Empty() {
				delta.Merge(extra)
			}
		}
	}
	a.batch(func() {
		a.syncAppFields()
		if !delta.Empty() {
			a.flushStoreDelta(delta)
		}
		a.reconcileUpNext()
		bumpSignal(a.sig.revLocal)
	})
}

// SetWindowHidden updates whether the main window is hidden; restoring
// visibility flushes any Store deltas deferred while hidden.
func (a *App) SetWindowHidden(hidden bool) {
	a.ensureSignals()
	a.sig.mainHidden = hidden
	if !hidden && !a.sig.deferredDelta.Empty() {
		delta := a.sig.deferredDelta
		a.sig.deferredDelta = store.DirtyDelta{}
		a.flushStoreDelta(delta)
	}
}

// PanelOpened marks the tray flyout panel open and flushes any Store deltas
// deferred while both windows were hidden.
func (a *App) PanelOpened() {
	a.ensureSignals()
	a.sig.panelOpen = true
	if !a.sig.deferredDelta.Empty() {
		delta := a.sig.deferredDelta
		a.sig.deferredDelta = store.DirtyDelta{}
		a.flushStoreDelta(delta)
	}
	if a.sig.panelMiniStore != nil {
		fresh := a.snapshotPanelMini()
		a.sig.panelMiniStore.Update(func(dst *[]panelMiniSnap) {
			ui.Reconcile(dst, fresh, func(s panelMiniSnap) string { return s.ID })
		})
	}
}

func (a *App) syncAppFields() {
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
}

func bumpSignal(sig *ui.Signal[uint64]) {
	sig.Set(sig.Peek() + 1)
}

func (a *App) flushStoreDelta(delta store.DirtyDelta) {
	if delta.Empty() {
		return
	}
	mask := delta.Domains
	a.batch(func() {
		if mask&store.DirtyJobs != 0 {
			bumpSignal(a.sig.revJobs)
		}
		if mask&store.DirtyJobStatus != 0 {
			bumpSignal(a.sig.revJobStatus)
		}
		if mask&store.DirtyQueue != 0 {
			bumpSignal(a.sig.revQueue)
		}
		if mask&store.DirtyRecords != 0 {
			bumpSignal(a.sig.revRecords)
		}
		if mask&store.DirtySummary != 0 {
			bumpSignal(a.sig.revSummary)
		}
		if mask&store.DirtyConn != 0 {
			bumpSignal(a.sig.revConn)
		}
		if mask&store.DirtySearch != 0 {
			bumpSignal(a.sig.revSearch)
		}
		if mask&store.DirtyArtist != 0 {
			bumpSignal(a.sig.revArtist)
			a.sig.artistActive.Set(a.Store != nil && a.Store.Search.Artist.ID != "")
		}
		if mask&store.DirtyAlbum != 0 {
			bumpSignal(a.sig.revAlbum)
		}
		if mask&store.DirtyOmni != 0 {
			bumpSignal(a.sig.revOmni)
			if a.Store != nil && a.fieldTxt != a.Store.Omni.Text {
				a.fieldTxt = a.Store.Omni.Text
			}
			if a.sig.fieldTxt.Peek() != a.fieldTxt {
				a.sig.fieldTxt.Set(a.fieldTxt)
			}
		}
		if mask&store.DirtyLibrary != 0 {
			bumpSignal(a.sig.revLibrary)
		}
		if mask&store.DirtyServer != 0 {
			bumpSignal(a.sig.revServer)
		}
		if mask&store.DirtyConfig != 0 {
			bumpSignal(a.sig.revConfig)
		}
		if mask&store.DirtyLogin != 0 {
			bumpSignal(a.sig.revLogin)
		}
		if mask&store.DirtyHooks != 0 {
			bumpSignal(a.sig.revHooks)
		}
		if mask&store.DirtyNotice != 0 {
			bumpSignal(a.sig.revNotice)
		}
		if mask&store.DirtyActivity != 0 {
			bumpSignal(a.sig.revActivity)
		}

		// Entity-level signals: wake only mutated jobs, items, and records.
		if delta.AllJobs || delta.Reset {
			for id, sig := range a.sig.jobRevs {
				bumpSignal(sig)
				if a.Store != nil && a.Store.Job(id) == nil && a.Store.Queue.FindRun(id) == nil {
					delete(a.sig.jobRevs, id)
				}
			}
			for ik, sig := range a.sig.itemRevs {
				bumpSignal(sig)
				if a.Store != nil && a.Store.Job(ik.JobID) == nil && a.Store.DetailID != ik.JobID {
					delete(a.sig.itemRevs, ik)
				}
			}
		} else {
			for id := range delta.Jobs {
				if sig := a.sig.jobRevs[id]; sig != nil {
					bumpSignal(sig)
					if a.Store != nil && a.Store.Job(id) == nil && a.Store.Queue.FindRun(id) == nil {
						delete(a.sig.jobRevs, id)
					}
				}
			}
			for ik := range delta.Items {
				if sig := a.sig.itemRevs[ik]; sig != nil {
					bumpSignal(sig)
				}
			}
		}
		if delta.Reset {
			for ref, sig := range a.sig.recordRevs {
				bumpSignal(sig)
				if a.Store != nil && a.Store.Queue.Find(ref) == nil && a.Store.RecordMark(ref.Kind, ref.ID) == nil {
					delete(a.sig.recordRevs, ref)
				}
			}
		} else {
			for ref := range delta.Records {
				if sig := a.sig.recordRevs[ref]; sig != nil {
					bumpSignal(sig)
				}
			}
		}

		// Reconcile mounted bounded ui.Store lists only for their dirty domains.
		a.reconcileBoundedLists(mask, delta.AllJobs || delta.Reset)
	})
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

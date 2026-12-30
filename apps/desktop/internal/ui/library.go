package ui

import (
	"slices"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/ui/uikit"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
)

const libraryTabReplay = "replay"

// libraryForm is the Library screen's own state: its Apple list or Replay tab
// as the segmented control holds it.
type libraryForm struct {
	apple            int
	replay           bool
	filter           string
	lastSyncedFilter string
	appleSig         *ui.Signal[int]
	filterSig        *ui.Signal[string]
	bulkOpen         *ui.Signal[bool]
	// slideDir and slideAt track the active directional capsule switch for
	// apple-stage's shared blur-out / crisp-slide-in stage transition.
	slideDir int
	slideAt  time.Time
	// appleLists are the scroll states of the Apple lists, by account and kind,
	// and addedAt when each Apple item's Add was clicked, by URL.
	appleLists map[string]*ui.ScrollState
	addedAt    map[string]time.Time
}

func (a *App) isLibraryReplay() bool {
	return a.lib.replay
}

func (a *App) isLibraryReplayTracked() bool {
	if a.sig.ready && a.sig.revLibraryUI != nil {
		_ = a.sig.revLibraryUI.Get()
	}
	return a.lib.replay
}

func (a *App) libraryReplayActive() bool {
	return a.Screen == ScreenLibrary && a.lib.replay
}

func (a *App) leaveReplayTabState() {
	a.closeReplayShare()
	if a.replay.highlightsOpen {
		a.closeReplayHighlights(false)
	}
}

func (a *App) selectLibraryReplayTab(animate bool) {
	f := &a.lib
	replayIdx := len(libraryKinds)
	prev := f.apple
	if !f.replay {
		prevKind := ""
		if a.Store != nil {
			prevKind = a.Store.Library.Kind()
		}
		if prev >= 0 && prev < len(libraryKinds) {
			prevKind = libraryKinds[prev]
		}
		f.replay = true
		f.apple = replayIdx
		if f.appleSig != nil && f.appleSig.Peek() != replayIdx {
			f.appleSig.Set(replayIdx)
		}
		if animate {
			a.beginAppleStageSwitch(uikit.SwitchDir(prev, replayIdx), appleKindDebugName(prevKind)+" → "+locales.NavReplay())
		}
	} else if f.apple != replayIdx {
		f.apple = replayIdx
		if f.appleSig != nil && f.appleSig.Peek() != replayIdx {
			f.appleSig.Set(replayIdx)
		}
	}
	if a.Store != nil {
		if acct := a.Store.Library.AppleAccount; acct != "" && acct != a.activeReplayAccount() {
			for _, ac := range a.Store.ReplayAccounts() {
				if ac.ID == acct {
					a.switchReplayAccount(acct)
					break
				}
			}
		}
	}
	a.ensureReplayLoaded()
	a.Sync()
}

func (a *App) selectLibraryMediaTab(idx int, animate bool) {
	if idx < 0 || idx >= len(libraryKinds) {
		idx = 0
	}
	f := &a.lib
	wantKind := libraryKinds[idx]
	prev := f.apple
	wasReplay := f.replay
	if !wasReplay && idx == f.apple && a.Store != nil && a.Store.Library.Kind() == wantKind {
		return
	}
	prevLabel := locales.NavReplay()
	if !wasReplay {
		prevKind := ""
		if a.Store != nil {
			prevKind = a.Store.Library.Kind()
		}
		if prev >= 0 && prev < len(libraryKinds) {
			prevKind = libraryKinds[prev]
		}
		prevLabel = appleKindDebugName(prevKind)
	} else {
		a.leaveReplayTabState()
	}
	f.replay = false
	f.apple = idx
	if f.appleSig != nil && f.appleSig.Peek() != idx {
		f.appleSig.Set(idx)
	}
	if animate {
		a.beginAppleStageSwitch(uikit.SwitchDir(prev, idx), prevLabel+" → "+appleKindDebugName(wantKind))
	}
	f.setFilter("")
	if a.Store != nil {
		if wasReplay {
			if acct := a.activeReplayAccount(); acct != "" && acct != a.Store.Library.AppleAccount {
				for _, e := range a.Store.Library.AppleAccounts() {
					if e.AccountID == acct {
						a.Store.SetAppleAccount(acct)
						break
					}
				}
			}
		}
		a.Store.SetAppleKind(wantKind)
	}
	a.Sync()
}

// openReplayScreen opens Library on the Replay tab (used by routes & tests).
func (a *App) openReplayScreen() {
	a.selectLibraryReplayTab(false)
	a.goScreen(ScreenLibrary, false)
}

func (f *libraryForm) ensureSignals() {
	if f.appleSig == nil {
		f.appleSig = ui.NewSignal(f.apple)
	}
	if f.filterSig == nil {
		f.filterSig = ui.NewSignal(f.filter)
		f.lastSyncedFilter = f.filter
	}
	if f.bulkOpen == nil {
		f.bulkOpen = ui.NewSignal(false)
	}
}

func (f *libraryForm) updateFilter(q string) {
	if q != f.lastSyncedFilter {
		f.slideDir, f.slideAt = 0, time.Time{}
	}
	f.setFilter(q)
}

func (f *libraryForm) setFilter(q string) {
	f.filter = q
	f.lastSyncedFilter = q
	if f.filterSig != nil && f.filterSig.Peek() != q {
		f.filterSig.Set(q)
	}
}

// currentFilter returns the active Apple library filter query, keeping
// external plain-field mutations (including clears) in sync with filterSig.
func (f *libraryForm) currentFilter(track bool) string {
	var sigVal string
	if f.filterSig != nil {
		if track {
			sigVal = f.filterSig.Get()
		} else {
			sigVal = f.filterSig.Peek()
		}
	}
	if f.filter != f.lastSyncedFilter || f.filterSig == nil {
		return f.filter
	}
	return sigVal
}

// libraryScreen shows the signed-in Apple Music account library lists.
func (a *App) libraryScreen(_ bool) {
	a.ensureSignals()
	c := ui.Current()
	s := a.Store
	winSize := c.Size()
	isCompact := func() bool {
		w := winSize.Get().Width
		target := float32(0)
		if a.sidebarPushOpen() {
			target = sidebarWidth
		}
		limit := float32(compactContent)
		if a.cloudAvailable() {
			limit = 920
		}
		return w-target < limit
	}
	if !s.Library.Open() {
		s.OpenLibrary()
	}
	// The header and the list must observe the same signals after remount.
	f := &a.lib
	if f.replay {
		f.apple = len(libraryKinds)
	} else if idx := slices.Index(libraryKinds, s.Library.Kind()); idx >= 0 {
		f.apple = idx
	}
	f.ensureSignals()
	appleSig, filterSig := f.appleSig, f.filterSig
	ui.OnCleanup(func() {
		if f.appleSig == appleSig {
			f.appleSig = nil
		}
		if f.filterSig == filterSig {
			f.filterSig = nil
			f.lastSyncedFilter = f.filter
		}
	})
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
	hdr := ui.Row().Key("library-header").Style(style.Dynamic(func() style.Attr {
		if a.isPhone() {
			return style.Of(style.Padding(12, 16, 8, 16), style.GapX(8), style.GapY(8), style.MinHeight(58))
		}
		return style.Of(style.Padding(14, 18, 10, 18), style.GapX(12), style.GapY(8), style.MinHeight(54))
	}), style.Align(style.Center), style.AlignContent(style.Center), style.Justify(style.SpaceBetween), style.Wrap(true))
	a.noteReplayLayoutEl("replay-header", hdr)
	hdr.Children(func() {
		uikit.Display(locales.NavLibrary(), 22).Style(style.SingleLine(true), style.NoShrink(true))
		ui.Row().Style(style.Align(style.Center), style.Wrap(true), style.NoShrink(true), style.MaxWidth(style.Percent(100)), style.Dynamic(func() style.Attr {
			if a.isPhone() {
				return style.Of(style.GapX(8), style.GapY(8))
			}
			return style.Of(style.GapX(12), style.GapY(8))
		})).Children(func() {
			ui.DynamicOn(a.isLibraryReplayTracked, func(inReplay bool) {
				if inReplay {
					a.replayShareHeaderAction()
					return
				}
				a.appleSyncBar(isCompact)
			})
		})
	})
	ui.Show(func() bool { return a.isPhone() && !a.isLibraryReplayTracked() }, func() {
		ui.Box().Style(style.Padding(0, 16, 0, 16)).Children(a.cloudNowSlot)
	})
	a.appleList()
	a.libraryBulkDownloadDialog()
}

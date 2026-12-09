package ui

import (
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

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
	// lastState is the previous rendered state ("reading", "list", ...) so
	// only an initial async load ("reading" -> "list") fades in.
	lastState string
	fadeInAt  time.Time
	// slide drives the single-layer directional micro-slide on kind/account
	// switches without keeping an overlapping underlay.
	slide switchSlide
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

// libraryScreen is the Apple Music account library to add from. What amdl
// keeps is in the queue.
func (a *App) libraryScreen(k *Ink, _ bool) {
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
	ui.Show(func() bool {
		_ = a.sig.revConn.Get()
		return s.Conn.Phase == client.Offline
	}, func() {
		a.offlineBanner(k)
	})
	// The Library paints no ground of its own, the main column's shows: the
	// light of the screen left fades over it as over the title bar, with no
	// edge where the bar ends.
	ui.Row().Style(style.Padding(14, 18, 10, 18), style.Gap(12), style.Align(style.Center)).Children(func() {
		display(locales.NavLibrary(), 22).Style(style.SingleLine(true))
		ui.Spacer()
		a.appleSyncBar(k, isCompact)
	})
	a.appleList(k)
	a.libraryBulkDownloadDialog(k)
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

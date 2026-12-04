package ui

import (
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/domain"
)

// libraryForm is the Library screen's own state: its Apple list as the
// segmented control holds it.
type libraryForm struct {
	apple  int
	filter string
	// lastState is the previous rendered state ("reading", "list", ...) so
	// only an initial async load ("reading" -> "list") fades in.
	lastState string
	fadeInAt  time.Time
	// shown* records the last rendered list so switching tabs or accounts can
	// crossfade from a live underlay (leave*) without MyGo's exit ghost
	// resetting ui.List scroll state.
	shownAccount string
	shownKind    string
	shownItems   []domain.AppleLibraryItem
	leaveAccount string
	leaveKind    string
	leaveItems   []domain.AppleLibraryItem
	leaveAt      time.Time
	// appleLists are the places of the Apple lists, by account and kind,
	// and addedAt when each Apple item's Add was clicked, by URL.
	appleLists map[string]*ui.ListState
	addedAt    map[string]time.Time
}

// libraryScreen is the Apple Music account library to add from. What amdl
// keeps is in the queue.
func (a *App) libraryScreen(c *ui.Context, k *Tokens, compact bool) {
	s := a.Store
	if !s.Library.Open() {
		s.OpenLibrary()
	}
	if s.Conn.Phase == client.Offline {
		a.offlineBanner(c, k)
	}
	// The Library paints no ground of its own, the main column's shows: the
	// light of the screen left fades over it as over the title bar, with no
	// edge where the bar ends.
	ui.Row(c).Padding(14, 18, 10, 18).Gap(12).AlignItems(ui.Center).Children(func() {
		display(c, locales.NavLibrary(), 22).SingleLine()
		ui.Spacer(c)
		a.appleSyncBar(c, k, compact)
	})
	a.appleList(c, k)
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

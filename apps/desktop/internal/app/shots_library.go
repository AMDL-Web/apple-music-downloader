package app

import (
	"time"

	"amdl/apps/desktop/internal/store"
	appui "amdl/apps/desktop/internal/ui"
)

// libraryShots captures the Library: the Apple Music library's albums,
// songs and playlists.
func (a *App) libraryShots(shot func(name string, setup func(), settle time.Duration)) {
	if !a.shotOnly.matchAny("42-library-apple", "43-library-apple-songs", "44-library-apple-playlists", "45-library-light") {
		return
	}
	shot("42-library-apple", func() {
		a.view.Theme = a.opts.Theme
		a.setShotSize(a.shotW, a.shotH)
		a.view.Go(appui.ScreenLibrary)
	}, 3*time.Second)
	for i, kind := range store.AppleKinds[1:] {
		k := kind
		shot([]string{"43-library-apple-songs", "44-library-apple-playlists"}[i], func() {
			a.view.Theme = a.opts.Theme
			a.setShotSize(a.shotW, a.shotH)
			a.view.Go(appui.ScreenLibrary)
			a.view.AppleKind(k)
		}, 2*time.Second)
	}
	shot("45-library-light", func() {
		a.view.Theme = "light"
		a.setShotSize(a.shotW, a.shotH)
		a.view.Go(appui.ScreenLibrary)
		a.view.AppleKind(store.AppleKinds[0])
	}, 2*time.Second)
	a.post(func() { a.view.Theme = a.opts.Theme })
}

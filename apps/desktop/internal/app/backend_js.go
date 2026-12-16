//go:build js

package app

import (
	"context"

	"amdl/apps/desktop/internal/mode"
)

// A browser runs no backend of its own: it offers no standalone mode, and
// connects either to the in-memory demo (default) or to a remote backend named
// by ?remote=. Asking for standalone mode says so.

type standaloneBackend struct{ backend *ownBackend }

type ownBackend struct{}

type playerHost struct{}

func (a *App) initPlayer()       {}
func (a *App) updatePlayer()     {}
func (a *App) disconnectPlayer() {}

func (a *App) startLocal(int, *ownBackend) {
	a.startErr = "this computer's backend does not run in a browser"
}

func (a *App) stopBackend(*ownBackend) {}

func (a *App) wrapperDir() string { return "" }

func (a *App) detectLegacyWrapper() (*mode.LegacyWrapper, error) { return nil, nil }

func (a *App) clearLegacyWrapper(context.Context) error { return nil }

// Shared reports no backend of another program: a browser has none.
func (a *App) Shared() string { return "" }

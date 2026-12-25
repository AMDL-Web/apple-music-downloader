//go:build !js

package app

import (
	"context"

	"amdl/apps/desktop/internal/listening"
	"amdl/apps/desktop/internal/mode"
	"amdl/internal/hooks"
)

func (a *App) CanEditLocalExecHooks() bool {
	if a.settings.Mode != mode.Standalone || !a.CanManageLocalCredentials() {
		return false
	}
	return a.localPlayer.BorrowLocalHooks(a.localPlayer.BindingID(), func(_ context.Context, ed *hooks.Editor) error {
		if !ed.CanEditLocalExec() {
			return hooks.ErrReadOnly
		}
		return nil
	}) == nil
}

func (a *App) LocalExecHook(name string) (hooks.Entry, error) {
	if !a.CanEditLocalExecHooks() {
		return hooks.Entry{}, hooks.ErrReadOnly
	}
	var entry hooks.Entry
	err := a.localPlayer.BorrowLocalHooks(a.localPlayer.BindingID(), func(_ context.Context, ed *hooks.Editor) error {
		var err error
		entry, err = ed.LocalExec(name)
		return err
	})
	return entry, err
}

func (a *App) EditLocalExecHook(name string, next *hooks.Entry, done func(error)) {
	if !a.CanEditLocalExecHooks() {
		done(hooks.ErrReadOnly)
		return
	}
	lib, gen := a.localPlayer, a.gen
	id := lib.BindingID()
	go func() {
		err := lib.BorrowLocalHooks(id, func(ctx context.Context, ed *hooks.Editor) error {
			return ed.EditLocalExec(ctx, name, next)
		})
		a.post(func() {
			if gen != a.gen || lib.BindingID() != id {
				done(listening.ErrBackendChanged)
				return
			}
			done(err)
		})
	}()
}

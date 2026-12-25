//go:build !js

package app

import (
	"path/filepath"
	"testing"

	"amdl/apps/desktop/internal/listening"
	"amdl/apps/desktop/internal/mode"
	"amdl/internal/hooks"
	"amdl/internal/server"
)

func TestCommandEditorRequiresWritableOwnedStandaloneBinding(t *testing.T) {
	t.Parallel()
	lib := &listening.Library{}
	a := &App{standaloneBackend: standaloneBackend{backend: &ownBackend{}, localPlayer: lib}}
	a.settings.Mode = mode.Standalone
	ed := hooks.NewEditor(nil, nil, nil)
	release := lib.Attach(server.LocalLibrary{LocalHooks: ed})
	if a.CanEditLocalExecHooks() {
		t.Fatal("no path configured")
	}
	ed.SetHooksPath(filepath.Join(t.TempDir(), "hooks.yaml"))
	if !a.CanEditLocalExecHooks() {
		t.Fatal("missing file in writable directory should be creatable")
	}
	a.settings.Mode = mode.Remote
	if a.CanEditLocalExecHooks() {
		t.Fatal("remote exposed a local command")
	}
	a.settings.Mode = mode.Standalone
	a.backend = nil
	if a.CanEditLocalExecHooks() {
		t.Fatal("shared service exposed a local command")
	}
	a.backend = &ownBackend{}
	release()
	if a.CanEditLocalExecHooks() {
		t.Fatal("detached backend retained command access")
	}
}

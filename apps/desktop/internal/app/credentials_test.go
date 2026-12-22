//go:build !js

package app

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"amdl/apps/desktop/internal/listening"
)

func TestCanManageLocalCredentialsOnlyWhenEmbeddedOwned(t *testing.T) {
	t.Parallel()
	lp := &listening.Library{}

	// Remote / shared backend (backend == nil) -> false.
	aRemote := &App{localPlayer: lp}
	if aRemote.CanManageLocalCredentials() {
		t.Fatal("CanManageLocalCredentials = true when backend is nil")
	}

	// Demo mode -> false even if backend non-nil.
	aDemo := &App{standaloneBackend: standaloneBackend{backend: &ownBackend{}, localPlayer: lp}, demo: &demoBackend{}}
	if aDemo.CanManageLocalCredentials() {
		t.Fatal("CanManageLocalCredentials = true in demo mode")
	}

	// Owned embedded backend -> true.
	aOwn := &App{standaloneBackend: standaloneBackend{backend: &ownBackend{}, localPlayer: lp}}
	if !aOwn.CanManageLocalCredentials() {
		t.Fatal("CanManageLocalCredentials = false when Desktop owns its embedded backend")
	}
}

func TestCredentialExportFilenameAndPrivatePermissions(t *testing.T) {
	t.Parallel()
	if got := credentialExportFilename("alice@example.com", "id1"); got != "amdl-account-alice-example.com.zip" {
		t.Fatalf("filename = %q", got)
	}
	if got := credentialExportFilename("", ""); got != "amdl-account.zip" {
		t.Fatalf("empty filename = %q", got)
	}

	dest := filepath.Join(t.TempDir(), "export.zip")
	// Pre-create with broad permissions to confirm writePrivateFile tightens mode to 0600.
	if err := os.WriteFile(dest, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writePrivateFile(dest, []byte("PK\x05\x06")); err != nil {
		t.Fatalf("writePrivateFile: %v", err)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(dest)
		if err != nil {
			t.Fatal(err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Fatalf("exported file perm = %04o, want 0600", perm)
		}

		// Atomic writePrivateFile must replace a symlink at dest instead of
		// following it and overwriting the target file.
		victim := filepath.Join(t.TempDir(), "victim.txt")
		if err := os.WriteFile(victim, []byte("DO_NOT_OVERWRITE"), 0o600); err != nil {
			t.Fatal(err)
		}
		linkPath := filepath.Join(t.TempDir(), "link.zip")
		if err := os.Symlink(victim, linkPath); err != nil {
			t.Fatal(err)
		}
		if err := writePrivateFile(linkPath, []byte("NEW_ZIP")); err != nil {
			t.Fatalf("writePrivateFile(over symlink): %v", err)
		}
		victimBytes, err := os.ReadFile(victim)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(victimBytes, []byte("DO_NOT_OVERWRITE")) {
			t.Fatalf("writePrivateFile followed symlink and clobbered victim: %q", victimBytes)
		}
		linfo, err := os.Lstat(linkPath)
		if err != nil {
			t.Fatal(err)
		}
		if linfo.Mode()&os.ModeSymlink != 0 {
			t.Fatal("destination remained a symlink after writePrivateFile")
		}
	}
}

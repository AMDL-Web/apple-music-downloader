//go:build unix

package credstore

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSharedVaultLockPathPrefersPrivateXDGRuntimeDir(t *testing.T) {
	runtimeDir := filepath.Join(t.TempDir(), "runtime")
	if err := os.Mkdir(runtimeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(runtimeDir, 0o700); err != nil {
		t.Fatal(err)
	}

	// Simulate stripped environment where os.UserCacheDir fails.
	t.Setenv("HOME", "")
	t.Setenv("XDG_CACHE_HOME", "")
	t.Setenv("XDG_RUNTIME_DIR", runtimeDir)

	got, err := sharedVaultLockPath(ModeLinuxSecretService, "amdl-test", DefaultKeyName)
	if err != nil {
		t.Fatalf("sharedVaultLockPath: %v", err)
	}
	wantPrefix := filepath.Join(runtimeDir, "amdl-credstore") + string(filepath.Separator)
	if !strings.HasPrefix(got, wantPrefix) {
		t.Fatalf("sharedVaultLockPath = %q, want prefix %q (must prefer XDG_RUNTIME_DIR over /tmp)", got, wantPrefix)
	}

	// Loose permissions on XDG_RUNTIME_DIR must not be trusted.
	if err := os.Chmod(runtimeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	gotLoose, err := sharedVaultLockPath(ModeLinuxSecretService, "amdl-test", DefaultKeyName)
	if err != nil {
		t.Fatalf("sharedVaultLockPath(loose XDG_RUNTIME_DIR): %v", err)
	}
	if strings.HasPrefix(gotLoose, wantPrefix) {
		t.Fatalf("sharedVaultLockPath trusted non-0700 XDG_RUNTIME_DIR: %q", gotLoose)
	}
}

func TestAcquireVaultLocksRejectsSymlinkAndLooseSharedLockDir(t *testing.T) {
	// Symlinked lock dir in fallback TMPDIR must be rejected instead of followed.
	tmpBase := t.TempDir()
	targetDir := filepath.Join(tmpBase, "real-target")
	if err := os.Mkdir(targetDir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", "")
	t.Setenv("XDG_CACHE_HOME", "")
	t.Setenv("XDG_RUNTIME_DIR", "")
	t.Setenv("TMPDIR", tmpBase)

	lockPath, err := sharedVaultLockPath(ModeLinuxSecretService, "symlink-scope", DefaultKeyName)
	if err != nil {
		t.Fatalf("sharedVaultLockPath: %v", err)
	}
	fallbackDir := filepath.Dir(lockPath)
	if err := os.Symlink(targetDir, fallbackDir); err != nil {
		t.Fatal(err)
	}

	v := &scopedStubVault{stubVault: newStubVault(ModeLinuxSecretService), scope: "symlink-scope"}
	if unlock, err := acquireVaultLocks(t.TempDir(), v, DefaultKeyName); err == nil {
		unlock()
		t.Fatalf("acquireVaultLocks followed symlink fallback lock dir %q, want error", fallbackDir)
	}

	// Replace symlink with a 0777 directory: must be rejected as insecure mode.
	if err := os.Remove(fallbackDir); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(fallbackDir, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(fallbackDir, 0o777); err != nil {
		t.Fatal(err)
	}
	if unlock, err := acquireVaultLocks(t.TempDir(), v, DefaultKeyName); err == nil {
		unlock()
		t.Fatalf("acquireVaultLocks accepted 0777 fallback lock dir %q, want error", fallbackDir)
	}

	// Remove loose dir: clean creation must succeed with 0700 dir mode.
	if err := os.Remove(fallbackDir); err != nil {
		t.Fatal(err)
	}
	unlock, err := acquireVaultLocks(t.TempDir(), v, DefaultKeyName)
	if err != nil {
		t.Fatalf("acquireVaultLocks(clean): %v", err)
	}
	defer unlock()
	info, err := os.Lstat(fallbackDir)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o700 {
		t.Fatalf("created fallback lock dir perm = %04o, want 0700", info.Mode().Perm())
	}
}

func TestAcquireLockAtRejectsSymlinkLockFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim.txt")
	if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	lockLink := filepath.Join(dir, "credstore.lock")
	if err := os.Symlink(victim, lockLink); err != nil {
		t.Fatal(err)
	}
	if unlock, err := acquireLockAt(lockLink); err == nil {
		unlock()
		t.Fatalf("acquireLockAt followed symlink lock file %q, want error", lockLink)
	}
}

package wrapper

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolveWrapperDir(t *testing.T) {
	t.Parallel()

	direct := t.TempDir()
	if err := os.WriteFile(filepath.Join(direct, "ANDROID_ID"), []byte("0123456789abcdef"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := ResolveWrapperDir(direct); got != direct {
		t.Fatalf("direct ResolveWrapperDir = %q, want %q", got, direct)
	}

	parentData := t.TempDir()
	dataDir := filepath.Join(parentData, "data")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "ANDROID_ID"), []byte("0123456789abcdef"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := ResolveWrapperDir(parentData); got != dataDir {
		t.Fatalf("data subdir ResolveWrapperDir = %q, want %q", got, dataDir)
	}

	parentRootfs := t.TempDir()
	rootfsData := filepath.Join(parentRootfs, "rootfs", "data")
	if err := os.MkdirAll(rootfsData, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rootfsData, "ANDROID_ID"), []byte("0123456789abcdef"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := ResolveWrapperDir(parentRootfs); got != rootfsData {
		t.Fatalf("rootfs/data ResolveWrapperDir = %q, want %q", got, rootfsData)
	}

	empty := t.TempDir()
	if got := ResolveWrapperDir(empty); got != empty {
		t.Fatalf("fallback ResolveWrapperDir = %q, want %q", got, empty)
	}
}

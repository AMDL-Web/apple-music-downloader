//go:build windows

package media

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestIsCrossDeviceRenameErrorWindows(t *testing.T) {
	t.Parallel()

	// Win32 ERROR_NOT_SAME_DEVICE (17 / 0x11) wrapped in *os.LinkError, matching
	// what MoveFileExW returns when moving between drive letters or volumes.
	notSameDevice := &os.LinkError{
		Op:  "rename",
		Old: `C:\Users\alice\AppData\Local\AMDL\tmp\flat-1.m4a`,
		New: `D:\Music\01. Track.m4a`,
		Err: syscall.Errno(0x11),
	}
	if !isCrossDeviceRenameError(notSameDevice) {
		t.Fatalf("isCrossDeviceRenameError(%v) = false, want true", notSameDevice)
	}

	// Unrelated Win32 errors (e.g. ERROR_FILE_NOT_FOUND = 2) must not trigger copy fallback.
	notFound := &os.LinkError{
		Op:  "rename",
		Old: `C:\missing.m4a`,
		New: `D:\Music\01. Track.m4a`,
		Err: syscall.Errno(0x2),
	}
	if isCrossDeviceRenameError(notFound) {
		t.Fatalf("isCrossDeviceRenameError(%v) = true, want false", notFound)
	}
}

func TestFinalizeToOutputWindowsNotSameDeviceFallback(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	src := filepath.Join(dir, "flat-win.m4a")
	dst := filepath.Join(dir, "out", "01. Track.m4a")
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		t.Fatal(err)
	}
	want := []byte("windows cross-drive payload")
	if err := os.WriteFile(src, want, 0o600); err != nil {
		t.Fatal(err)
	}

	err := finalizeToOutputWithRename(src, dst, nil, func(oldPath, newPath string) error {
		return &os.LinkError{Op: "rename", Old: oldPath, New: newPath, Err: syscall.Errno(0x11)}
	})
	if err != nil {
		t.Fatalf("finalizeToOutputWithRename with ERROR_NOT_SAME_DEVICE: %v", err)
	}
	got, err := os.ReadFile(dst)
	if err != nil {
		t.Fatalf("read dst: %v", err)
	}
	if string(got) != string(want) {
		t.Fatalf("dst content = %q, want %q", got, want)
	}
}

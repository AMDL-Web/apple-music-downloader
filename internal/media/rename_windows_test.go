//go:build windows

package media

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestRenameReplaceRetriesTransientWindowsContention(t *testing.T) {
	t.Parallel()

	for _, errno := range []syscall.Errno{errAccessDenied, errSharingViolation} {
		calls := 0
		var slept []time.Duration
		err := renameReplaceWith("src.part", "dst.m4a", func(oldPath, newPath string) error {
			calls++
			if calls <= 3 {
				return &os.LinkError{Op: "rename", Old: oldPath, New: newPath, Err: errno}
			}
			return nil
		}, func(d time.Duration) {
			slept = append(slept, d)
		})
		if err != nil || calls != 4 || len(slept) != 3 {
			t.Fatalf("errno=%#x: err=%v calls=%d slept=%v", errno, err, calls, slept)
		}
	}

	// Persistent permission failure still surfaces after 5 bounded retries.
	calls := 0
	err := renameReplaceWith("src.part", "dst.m4a", func(oldPath, newPath string) error {
		calls++
		return &os.LinkError{Op: "rename", Old: oldPath, New: newPath, Err: errAccessDenied}
	}, func(time.Duration) {})
	if !errors.Is(err, errAccessDenied) || calls != 6 {
		t.Fatalf("persistent ERROR_ACCESS_DENIED: err=%v calls=%d, want 6", err, calls)
	}
}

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

//go:build windows

package media

import (
	"errors"
	"os"
	"syscall"
	"time"
)

// errNotSameDevice is Win32 ERROR_NOT_SAME_DEVICE (0x11 / 17), returned by
// MoveFileExW when os.Rename crosses drive letters or volumes. Go's
// syscall.EXDEV on Windows is an invented POSIX placeholder that the OS never
// returns, so finalizeToOutput must match ERROR_NOT_SAME_DEVICE explicitly.
const errNotSameDevice = syscall.Errno(0x11)

const (
	errAccessDenied     = syscall.Errno(0x5)
	errSharingViolation = syscall.Errno(0x20)
)

func isCrossDeviceRenameError(err error) bool {
	return errors.Is(err, errNotSameDevice) || errors.Is(err, syscall.EXDEV)
}

func isTransientWindowsReplaceError(err error) bool {
	return errors.Is(err, errAccessDenied) || errors.Is(err, errSharingViolation)
}

// renameReplace wraps os.Rename with a short bounded backoff on Windows
// ERROR_ACCESS_DENIED (5) and ERROR_SHARING_VIOLATION (32). Unlike POSIX
// rename(2), MoveFileExW(..., MOVEFILE_REPLACE_EXISTING) transiently fails when
// another writer, Windows Defender, or the shell indexer briefly holds a handle
// on newPath during concurrent replacement.
func renameReplace(oldPath, newPath string) error {
	return renameReplaceWith(oldPath, newPath, os.Rename, time.Sleep)
}

func renameReplaceWith(oldPath, newPath string, rename func(string, string) error, sleep func(time.Duration)) error {
	delay := time.Millisecond
	for attempt := 0; ; attempt++ {
		err := rename(oldPath, newPath)
		if err == nil || attempt >= 5 || !isTransientWindowsReplaceError(err) {
			return err
		}
		sleep(delay)
		delay *= 2
	}
}

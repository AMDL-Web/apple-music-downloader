//go:build windows

package media

import (
	"errors"
	"syscall"
)

// errNotSameDevice is Win32 ERROR_NOT_SAME_DEVICE (0x11 / 17), returned by
// MoveFileExW when os.Rename crosses drive letters or volumes. Go's
// syscall.EXDEV on Windows is an invented POSIX placeholder that the OS never
// returns, so finalizeToOutput must match ERROR_NOT_SAME_DEVICE explicitly.
const errNotSameDevice = syscall.Errno(0x11)

func isCrossDeviceRenameError(err error) bool {
	return errors.Is(err, errNotSameDevice) || errors.Is(err, syscall.EXDEV)
}

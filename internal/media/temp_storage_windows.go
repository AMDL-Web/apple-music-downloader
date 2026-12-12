//go:build windows

package media

import (
	"path/filepath"

	"golang.org/x/sys/windows"
)

func tempDirIsFastLocal(dir string) bool {
	target := existingTempAncestor(dir)
	if target == "" {
		return false
	}
	if abs, err := filepath.Abs(target); err == nil {
		target = abs
	}
	p, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return false
	}
	volRootBuf := make([]uint16, windows.MAX_LONG_PATH)
	if err := windows.GetVolumePathName(p, &volRootBuf[0], uint32(len(volRootBuf))); err != nil {
		return false
	}
	volRootPtr, err := windows.UTF16PtrFromString(windows.UTF16ToString(volRootBuf))
	if err != nil {
		return false
	}
	return windows.GetDriveType(volRootPtr) == windows.DRIVE_FIXED
}

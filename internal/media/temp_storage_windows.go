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

func sameFilesystem(dirA, dirB string) (same, known bool) {
	serialA, okA := windowsDirVolumeSerial(dirA)
	if !okA {
		return false, false
	}
	serialB, okB := windowsDirVolumeSerial(dirB)
	if !okB {
		return false, false
	}
	return serialA == serialB, true
}

func windowsDirVolumeSerial(dir string) (uint32, bool) {
	if dir == "" {
		return 0, false
	}
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return 0, false
	}
	// FILE_FLAG_BACKUP_SEMANTICS is required to open a directory handle;
	// omitting FILE_FLAG_OPEN_REPARSE_POINT resolves junctions and symlinks to
	// their target volume just like MoveFileExW.
	h, err := windows.CreateFile(
		p,
		0,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS,
		0,
	)
	if err != nil {
		return 0, false
	}
	defer windows.CloseHandle(h)
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil ||
		info.VolumeSerialNumber == 0 ||
		info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		return 0, false
	}
	return info.VolumeSerialNumber, true
}

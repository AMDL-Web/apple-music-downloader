//go:build windows

package media

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/windows"
)

func isPlatformStorageFatalError(err error) bool {
	return errors.Is(err, syscall.EACCES) ||
		errors.Is(err, syscall.EPERM) ||
		errors.Is(err, syscall.ENOTDIR) ||
		errors.Is(err, syscall.ENOSPC) ||
		errors.Is(err, syscall.ENAMETOOLONG) ||
		errors.Is(err, windows.ERROR_ACCESS_DENIED) ||
		errors.Is(err, windows.ERROR_WRITE_PROTECT) ||
		errors.Is(err, windows.ERROR_DIRECTORY) ||
		errors.Is(err, windows.ERROR_DISK_FULL) ||
		errors.Is(err, windows.ERROR_HANDLE_DISK_FULL) ||
		errors.Is(err, windows.ERROR_FILENAME_EXCED_RANGE)
}

func checkDirWritable(dir string) error {
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return &fs.PathError{Op: "access", Path: dir, Err: err}
	}
	h, err := windows.CreateFile(
		p,
		windows.FILE_WRITE_DATA|windows.FILE_APPEND_DATA,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS,
		0,
	)
	if err != nil {
		if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			return &fs.PathError{Op: "access", Path: dir, Err: os.ErrPermission}
		}
		return &fs.PathError{Op: "access", Path: dir, Err: err}
	}
	_ = windows.CloseHandle(h)
	return nil
}

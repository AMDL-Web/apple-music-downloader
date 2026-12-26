//go:build unix

package media

import (
	"errors"
	"io/fs"
	"syscall"

	"golang.org/x/sys/unix"
)

func isPlatformStorageFatalError(err error) bool {
	return errors.Is(err, syscall.EACCES) ||
		errors.Is(err, syscall.EPERM) ||
		errors.Is(err, syscall.EROFS) ||
		errors.Is(err, syscall.ENOTDIR) ||
		errors.Is(err, syscall.ENOSPC) ||
		errors.Is(err, syscall.ENAMETOOLONG)
}

func checkDirWritable(dir string) error {
	if err := unix.Access(dir, unix.W_OK|unix.X_OK); err != nil {
		return &fs.PathError{Op: "access", Path: dir, Err: err}
	}
	return nil
}

//go:build windows

package credstore

import (
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

func privateRuntimeLockDir() string { return "" }

func openLockFile(lockPath string, _ bool) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o700); err != nil {
		return nil, err
	}
	return os.OpenFile(lockPath, os.O_RDWR|os.O_CREATE, 0o600)
}

func lockFileExclusive(f *os.File) error {
	return windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK, 0, 1, 0, new(windows.Overlapped))
}

func unlockFile(f *os.File) error {
	return windows.UnlockFileEx(windows.Handle(f.Fd()), 0, 1, 0, new(windows.Overlapped))
}

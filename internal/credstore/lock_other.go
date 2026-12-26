//go:build !unix && !windows

package credstore

import (
	"os"
	"path/filepath"
)

func privateRuntimeLockDir() string { return "" }

func openLockFile(lockPath string, _ bool) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o700); err != nil {
		return nil, err
	}
	return os.OpenFile(lockPath, os.O_RDWR|os.O_CREATE, 0o600)
}

func lockFileExclusive(*os.File) error { return nil }
func unlockFile(*os.File) error        { return nil }

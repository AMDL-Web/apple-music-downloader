//go:build !windows

package media

import (
	"errors"
	"os"
	"syscall"
)

func isCrossDeviceRenameError(err error) bool {
	return errors.Is(err, syscall.EXDEV)
}

func renameReplace(oldPath, newPath string) error {
	return os.Rename(oldPath, newPath)
}
